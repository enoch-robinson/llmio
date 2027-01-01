import { execFileSync } from 'node:child_process'
import { readFileSync, statSync } from 'node:fs'
import { resolve } from 'node:path'

export const repo = 'enoch-robinson/llmio'
const root = resolve(import.meta.dir, '..')

export function run(command, args, input) {
  try {
    return execFileSync(command, args, {
      cwd: root, encoding: 'utf8', input, stdio: ['pipe', 'pipe', 'ignore'], timeout: 15000,
      maxBuffer: 8 * 1024 * 1024,
      env: {
        ...process.env, GOFLAGS: '', GOWORK: 'off', GOPROXY: 'off', GONOPROXY: 'none', GOVCS: '*:off',
        GH_HOST: 'github.com', GH_PROMPT_DISABLED: '1', GH_NO_UPDATE_NOTIFIER: '1', GIT_OPTIONAL_LOCKS: '0',
      },
    }).trim()
  } catch {
    return null
  }
}

export function github(run, endpoint, body) {
  const args = ['api', '--hostname', 'github.com', endpoint]
  if (body) args.push('--input', '-')
  try {
    const result = JSON.parse(run('gh', args, JSON.stringify(body)))
    return result?.errors ? null : result
  } catch {
    return null
  }
}

const local = {
  run, bun: Bun.version, which: name => Bun.which(name),
  read: file => readFileSync(resolve(root, file), 'utf8'),
  present(file) {
    const stat = statSync(resolve(root, file), { throwIfNoEntry: false })
    return stat?.isFile() && stat.size > 0
  },
}

function releaseChecks(io, check) {
  const origin = /^(?:https:\/\/github\.com\/|git@github\.com:|ssh:\/\/git@github\.com\/)enoch-robinson\/llmio(?:\.git)?\/?$/i
  const urls = [[], ['--push']].map(flags => io.run('git', ['remote', 'get-url', '--all', ...flags, 'origin']))
  check('origin', urls.every(url => origin.test(url)), `origin 的拉取和推送地址都应指向 github.com/${repo}`)
  const gh = io.which('gh')
  check('gh', gh, 'release 需要 GitHub CLI，请检查 PATH')
  const data = gh && github(io.run, 'graphql', { query: `query {
    viewer { login }
    repository(owner: "enoch-robinson", name: "llmio") {
      nameWithOwner defaultBranchRef { name } viewerPermission isArchived isDisabled
    }
  }` })?.data
  const login = data?.viewer?.login
  const target = data?.repository
  const permission = target?.viewerPermission
  check('gh.identity', typeof login === 'string' && /^[a-z\d-]{1,39}$/i.test(login),
    '请确认 gh 已登录 github.com 且可以查询当前用户', login)
  check('gh.repo', target?.nameWithOwner === repo && target.defaultBranchRef?.name === 'main'
    && target.isArchived === false && target.isDisabled === false, `请确认 ${repo} 可用且默认分支为 main`)
  check('gh.permission', ['ADMIN', 'MAINTAIN', 'WRITE'].includes(permission),
    '无法确认当前用户有仓库写权限', permission)
  check('docker', io.which('docker'), '本地未找到 Docker；镜像由 GitHub Actions 构建', '', true)
}

export function doctor(env, io = local) {
  const profile = env.PROFILE || 'dev'
  if (!['dev', 'ci', 'release'].includes(profile)) return { error: 'PROFILE 只能是 dev、ci 或 release' }
  const checks = []
  function check(name, passed, failure, detail = '', optional = false) {
    const status = passed ? 'ok' : optional ? 'warn' : 'fail'
    checks.push({ name, status, message: passed ? detail : failure })
  }
  const dev = profile === 'dev'
  let go, pkg
  try {
    go = io.read('go.mod').match(/^go\s+(\d+\.\d+\.\d+)\s*(?:\/\/.*)?$/m)?.[1]
    pkg = JSON.parse(io.read('webui/package.json'))
  } catch {
    return { error: '无法读取 go.mod 或解析 webui/package.json' }
  }
  const bun = /^bun@(\d+\.\d+\.\d+)$/.exec(pkg?.packageManager)?.[1]
  if (!go || !bun) return { error: '请检查 go.mod 的 go 版本和 webui/package.json 的 packageManager' }
  const version = /^go version go(\d+\.\d+\.\d+)\s/.exec(io.run('go', ['version']))?.[1]
  check('go', go === version, `go.mod 要求 Go ${go}，离线可用版本：${version ?? '未找到'}`, go)
  check('bun', bun === io.bun, `webui/package.json 要求 Bun ${bun}，当前为 ${io.bun}`, bun)
  for (const tool of ['git', 'make', 'bash']) check(tool, io.which(tool), `请安装 ${tool} 并加入 PATH`)
  check('go.sum', io.present('go.sum'), '请恢复 go.sum')
  check('webui/bun.lock', io.present('webui/bun.lock'), '请恢复 webui/bun.lock')
  const deps = io.run('go', ['list', '-mod=readonly', '-deps', '-test', '-tags=devui,nomsgpack', './...'])
  check('go.deps', deps, '无法离线列出 Go 依赖，请先运行 make setup 或检查 go list', '', dev)
  const packages = Object.keys({ ...pkg.dependencies, ...pkg.devDependencies })
  const installed = packages.length > 0 && packages.every(name => /^(@[\w.-]+\/)?[\w-][\w.-]*$/.test(name)
    && io.present(`webui/node_modules/${name}/package.json`))
  check('web.deps', installed, 'webui/node_modules 依赖不完整，请运行 make setup', '', dev)
  if (!dev) {
    for (const tool of ['gofmt', 'xargs', 'awk', 'python3', 'shellcheck']) {
      check(tool, io.which(tool), `make ci 需要 ${tool}，请检查 PATH`)
    }
    check('actionlint', io.which('actionlint'), '未找到 actionlint，make check-workflows 会回退到 go run，可能需要联网', '', true)
    const corpus = resolve(root, 'models', env.LLMIO_COMPRESSED_CORPUS || 'testdata/cdc_corpus.db')
    check('corpus', io.present(corpus), '请检查压缩测试语料 models/testdata/cdc_corpus.db 或 LLMIO_COMPRESSED_CORPUS')
    check('corpus.manifest', io.present(resolve(root, 'models', env.LLMIO_COMPRESSED_CORPUS_MANIFEST || `${corpus}.manifest.json`)),
      '缺少语料指纹清单，测试将只检查解码', '', true)
  }
  if (profile === 'release') releaseChecks(io, check)
  return { profile, ok: !checks.some(c => c.status === 'fail'), checks }
}

export function doctorText({ profile, ok, checks }) {
  const labels = { ok: '通过', warn: '提示', fail: '失败' }
  return [`环境检查 ${profile}：${ok ? '通过' : '未通过'}`,
    ...checks.map(c => `[${labels[c.status]}] ${c.name}${c.message ? '：' + c.message : ''}`)].join('\n')
}

export function cli(inspect, text) {
  const format = process.env.FORMAT || 'text'
  let report
  try {
    report = !['text', 'json'].includes(format) || process.argv.length > 2
      ? { error: '请用环境变量传参，FORMAT 只能是 text 或 json' } : inspect(process.env)
  } catch {
    report = { error: '检查失败，请核对本地环境和查询结果' }
  }
  if (report.error) report.ok = false
  console.log(format === 'json' ? JSON.stringify(report) : report.error || text(report))
  process.exitCode = report.error ? 2 : report.ok ? 0 : 1
}

if (import.meta.main) cli(doctor, doctorText)
