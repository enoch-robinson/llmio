import assert from 'node:assert/strict'
import { test } from 'node:test'
import { doctor, doctorText, repo } from './doctor.mjs'

const remote = `git@github.com:${repo}.git`
const repository = { nameWithOwner: repo, defaultBranchRef: { name: 'main' }, viewerPermission: 'WRITE', isArchived: false, isDisabled: false }
function fixture({ tools = [], missing = [], go = '1.27.2', bun = '1.6.0', deps = true, push = remote,
  target = repository, login = 'maintainer', response } = {}) {
  const calls = []
  const io = {
    bun, which: name => !tools.includes(name), present: file => !missing.some(path => file.endsWith(path)),
    read: file => file === 'go.mod' ? 'module example\r\n\r\ngo 1.27.2\r\n'
      : JSON.stringify({ packageManager: 'bun@1.6.0', dependencies: { '@a/b': '*' }, devDependencies: { vite: '*' } }),
    run(command, args, input) {
      calls.push([command, ...args])
      if (command === 'go' && args[0] === 'version') return `go version go${go} linux/amd64`
      if (command === 'go' && args[0] === 'list' && args.includes('-mod=readonly')) return deps ? 'example' : null
      if (command === 'git' && args[1] === 'get-url') return args.includes('--push') ? push : remote
      if (command === 'gh') {
        assert.deepEqual(args, ['api', '--hostname', 'github.com', 'graphql', '--input', '-'])
        assert.match(JSON.parse(input).query, /viewerPermission/)
        return response ?? JSON.stringify({ data: { viewer: { login }, repository: target } })
      }
      assert.fail('不应调用其他命令')
    },
  }
  return { io, calls }
}
const failed = result => result.checks.filter(c => c.status === 'fail').map(c => c.name)

test('首次 setup 不依赖已安装的包，dev 和 ci 均不访问 GitHub', () => {
  const { io, calls } = fixture({ deps: false, missing: ['vite/package.json'], tools: ['gh', 'docker', 'actionlint'] })
  const dev = doctor({}, io)
  assert.equal(dev.profile, 'dev')
  assert.equal(dev.ok, true)
  assert.equal(dev.checks.filter(c => c.status === 'warn').length, 2)
  assert.match(doctorText(dev), /提示.*make setup/)
  assert.deepEqual(failed(doctor({ PROFILE: 'ci' }, io)), ['go.deps', 'web.deps'])
  assert.ok(calls.every(([cmd]) => cmd === 'go'))
})

test('从清单取精确版本，缺工具、锁文件和语料分项报告', () => {
  const { io } = fixture({ go: '1.27.1', bun: '1.6.1', tools: ['bash', 'python3', 'shellcheck'], missing: ['bun.lock', 'cdc_corpus.db'] })
  assert.deepEqual(failed(doctor({}, io)), ['go', 'bun', 'bash', 'webui/bun.lock'])
  assert.deepEqual(failed(doctor({ PROFILE: 'ci' }, io)), ['go', 'bun', 'bash', 'webui/bun.lock', 'python3', 'shellcheck', 'corpus'])
  assert.ok(doctor({ PROFILE: 'ci', LLMIO_COMPRESSED_CORPUS: 'other.db' }, fixture({ missing: ['cdc_corpus.db'] }).io).ok)
  assert.ok(doctor({}, { ...io, read: () => '无效数据' }).error)
})

test('release 检查 origin、登录用户和仓库写权限，不需要 Docker 或预装 actionlint', () => {
  const inspect = options => doctor({ PROFILE: 'release' }, fixture(options).io)
  assert.ok(inspect({ tools: ['docker', 'actionlint'] }).ok)
  for (const options of [{ tools: ['gh'] }, { login: null }, { target: { ...repository, viewerPermission: 'READ' } },
    { target: { ...repository, isArchived: true } }, { target: { ...repository, nameWithOwner: 'atopos31/llmio' } },
    { push: 'https://token-secret@github.com/atopos31/llmio' }, { push: remote + '\n' + remote },
    { response: 'token-secret' }, { response: '{"errors":[{"message":"token-secret"}]}' }]) {
    const result = inspect(options)
    assert.equal(result.ok, false)
    assert.doesNotMatch(JSON.stringify(result) + doctorText(result), /token-secret/)
  }
})

test('非法 PROFILE 不执行命令，CLI 只返回一个脱敏 JSON', () => {
  const { io, calls } = fixture()
  assert.ok(doctor({ PROFILE: 'ci;token-secret' }, io).error)
  assert.deepEqual(calls, [])
  const result = Bun.spawnSync([process.execPath, 'scripts/doctor.mjs'], {
    env: { ...process.env, PROFILE: 'ci;token-secret', FORMAT: 'json' }, cwd: import.meta.dir + '/..',
  })
  assert.equal(result.exitCode, 2)
  assert.equal(result.stderr.length, 0)
  assert.match(JSON.parse(result.stdout).error, /PROFILE/)
  assert.doesNotMatch(result.stdout.toString(), /token-secret/)
})
