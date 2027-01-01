import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'

const repo = 'enoch-robinson/llmio'
const web = `https://github.com/${repo}`
const versionPattern = /^v[1-9]\d*\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-rc\.[1-9]\d*)?$/
const validVersion = v => typeof v === 'string' && v.length <= 128 && versionPattern.test(v)
const sha = value => typeof value === 'string' && /^[a-f0-9]{40}$/.test(value)
const digest = value => typeof value === 'string' && /^sha256:[a-f0-9]{64}$/.test(value)
const id = value => Number.isSafeInteger(value) && value > 0
const success = item => item.status === 'completed' && item.conclusion === 'success'
const aliases = v => [v, v.slice(1)]
const image = hash => `ghcr.io/${repo}@${hash}`
const verifyStep = 'Verify both revisions and promote the verified index'

class Problem extends Error {}
function requireThat(condition, message = '响应不完整或格式异常') {
  if (!condition) throw new Problem(message)
}

function execute(cmd, args) {
  return execFileSync(cmd, args, {
    encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], timeout: 60000, maxBuffer: 64 * 1024 * 1024,
    env: { ...process.env, GH_HOST: 'github.com', GH_PROMPT_DISABLED: '1', GH_NO_UPDATE_NOTIFIER: '1', GH_DEBUG: '' },
  })
}

function reader(run) {
  const gh = (path, ...flags) => run('gh', ['api', '--hostname', 'github.com', '--method', 'GET', ...flags, path])
  const git = (...args) => run('git', ['--no-pager', '--no-optional-locks', ...args]).trim().split(/\r?\n/)
  const root = `repos/${repo}/`
  const get = path => JSON.parse(gh(root + path))
  function pages(path) {
    const url = path.startsWith('users/') ? path : root + path
    const result = JSON.parse(gh(url + (url.includes('?') ? '&' : '?') + 'per_page=100', '--paginate', '--slurp'))
    requireThat(Array.isArray(result) && result.length)
    return result
  }
  function list(path, key) {
    const data = pages(path)
    const rows = data.flatMap(page => {
      const items = key ? page[key] : page
      requireThat(Array.isArray(items))
      return items
    })
    if (key) requireThat(data.every(p => p.total_count === rows.length) && new Set(rows.map(r => r.id)).size === rows.length,
      '工作流分页不完整或重复')
    return rows
  }
  function repository() {
    for (const flags of [[], ['--push']]) {
      const urls = git('remote', 'get-url', ...flags, '--all', 'origin')
      requireThat(urls.length === 1 && /^(https:\/\/github\.com\/|git@github\.com:|ssh:\/\/git@github\.com\/)enoch-robinson\/llmio(\.git)?\/?$/.test(urls[0]),
        'origin 获取或推送地址不匹配')
    }
    requireThat(JSON.parse(gh(`repos/${repo}`)).full_name === repo, '远端仓库不匹配')
    return repo
  }
  const checksum = asset => gh(`${root}releases/assets/${asset}`, '-H', 'Accept: application/octet-stream')
  function verifiedDigest(build, version) {
    const job = build.id
    const step = build.steps.find(s => s.name === verifyStep && success(s))
    requireThat(id(job) && step, '缺少镜像构建任务编号或验证步骤')
    let log
    try {
      log = run('gh', ['run', 'view', '--repo', repo, '--job', String(job), '--log'])
    } catch {
      throw new Problem('无法读取构建日志，可能已过期或权限不足；请按摘要直接核验镜像')
    }
    const lines = log.split(/\r?\n/)
    const fields = []
    for (const line of lines) {
      const match = /^build-image\t([^\t]+)\t(\S+)\s+((?:IMAGE|TAG|STABLE|DIGEST): \S+)\s*$/.exec(line)
      if (!match) continue
      const [, name, time, field] = match
      if (name === 'UNKNOWN STEP') {
        const stamp = Date.parse(time)
        if (!(stamp >= Date.parse(step.started_at) && stamp < Date.parse(step.completed_at) + 1000)) continue
        if (field.startsWith('DIGEST: ') && (fields.at(-3) !== `IMAGE: ghcr.io/${repo}` || fields.at(-2) !== `TAG: ${version}`
          || fields.at(-1) !== `STABLE: ${!version.includes('-')}`)) continue
      } else if (name !== verifyStep) continue
      fields.push(field)
    }
    const matches = fields.filter(f => f.startsWith('DIGEST: ')).map(f => f.slice(8)).filter(digest)
    requireThat(matches.length === 1, '无法从双架构验证步骤唯一确定镜像摘要')
    return matches[0]
  }
  return { git, get, list, pages, repository, checksum, verifiedDigest }
}

function releases(api) {
  const all = api.list('releases')
  const stable = []
  for (const r of all) {
    requireThat(typeof r.tag_name === 'string' && typeof r.draft === 'boolean' && typeof r.prerelease === 'boolean')
    if (r.draft || r.prerelease || !validVersion(r.tag_name) || r.tag_name.includes('-')) continue
    requireThat(Number.isFinite(Date.parse(r.published_at)))
    stable.push(r)
  }
  requireThat(new Set(all.map(r => r.id)).size === all.length, 'Release 分页重复')
  stable.sort((a, b) => Date.parse(b.published_at) - Date.parse(a.published_at))
  requireThat(stable.length, '未找到正式应用 Release')
  return { all, stable }
}

function packages(api) {
  const tags = new Map()
  for (const item of api.list('users/enoch-robinson/packages/container/llmio/versions')) {
    const names = item.metadata?.container?.tags
    requireThat(digest(item.name) && Array.isArray(names))
    for (const name of names) {
      requireThat(typeof name === 'string' && !tags.has(name), 'GHCR 标签数据异常或重复')
      tags.set(name, item.name)
    }
  }
  return tags
}

function indexFor(tags, version) {
  requireThat(tags && version, '缺少版本或 GHCR 数据')
  const [a, b] = aliases(version).map(name => tags.get(name))
  requireThat(a && b && a === b, `${version} 与 ${version.slice(1)} 缺失或摘要不一致`)
  return a
}

function workflow(api, file, ref, commit) {
  requireThat(sha(commit), '无法确认目标提交')
  const runs = api.list(`actions/workflows/${file}/runs?head_sha=${commit}`, 'workflow_runs')
  const matches = runs.filter(r => r.path === `.github/workflows/${file}` && r.head_sha === commit && r.head_branch === ref
    && (r.event === 'push' || (file === 'releaser.yml' && r.event === 'workflow_dispatch')))
  requireThat(matches.length && matches.every(r => id(r.id)), `没有匹配 ${ref} 和该提交的运行`)
  const run = matches.sort((a, b) => b.id - a.id)[0]
  const url = `${web}/actions/runs/${run.id}`
  requireThat(success(run) && id(run.run_attempt), `最新运行未成功或缺少运行轮次 ${url}`)
  return { url, id: run.id, attempt: run.run_attempt }
}

function clean(text) {
  return text.replace(/[\p{Cc}\p{Cf}]/gu, ' ')
    .replace(/\b(?:https?:\/\/|gh[pousr]_|github_pat_|sk-)\S+/gi, '[已隐藏]')
    .replace(/(?:\bbearer\s+|(?:password|token|secret|api[_-]?key)\s*[=:]\s*)\S+/gi, '[已隐藏]')
}

function compare(api, base, main) {
  requireThat(sha(base) && sha(main), '缺少基准或 main 提交')
  const pages = api.pages(`compare/${base}...${main}`)
  const first = pages[0]
  const commits = pages.flatMap(p => {
    requireThat(p.base_commit.sha === base && p.status === (base === main ? 'identical' : 'ahead')
      && p.total_commits === first.total_commits && Array.isArray(p.commits), '无法确认基准是 main 的祖先或分页不一致')
    return p.commits.map(c => {
      requireThat(sha(c.sha) && typeof c.commit.message === 'string')
      return { sha: c.sha, subject: clean(c.commit.message.split(/\r?\n/, 1)[0]) }
    })
  })
  requireThat(commits.length === first.total_commits && new Set(commits.map(c => c.sha)).size === commits.length
    && (commits.at(-1)?.sha ?? base) === main, '提交分页不完整或重复')
  requireThat(Array.isArray(first.files) && first.files.length < 300, '文件列表缺失或达到 GitHub 的 300 项上限，无法确认完整范围')
  const files = first.files.map(f => {
    requireThat(typeof f.filename === 'string' && typeof f.status === 'string')
    return { path: clean(f.filename), status: clean(f.status), ...(f.previous_filename && { from: clean(f.previous_filename) }) }
  })
  return { url: `${web}/compare/${base}...${main}`, commits, files }
}

function assess(report) {
  const { files, commits } = report.changes
  const paths = files.flatMap(f => f.from ? [f.from, f.path] : [f.path])
  report.risks = ['人工核对旧客户端、配置、数据迁移与回滚限制；确认运行时和代理支持 OCI Zstd。']
  for (const [pattern, risk] of [
    [/auth|privacy|middleware|token|secret/i, '鉴权、权限和隐私'],
    [/db\/|models\/|schema|migrat|sqlite/i, '存储结构和降级兼容性'],
    [/config|\.env|docker|deploy/i, '配置和部署兼容性'],
    [/handler|bridge|provider|api|router|protocol/i, '接口、协议和供应商兼容性'],
  ]) if (paths.some(path => pattern.test(path))) report.risks.push(risk)
  if (files.some(f => ['removed', 'renamed'].includes(f.status))) report.risks.push('删除或改名可能破坏旧引用')
  if (!commits.length || !paths.length || paths.every(p => /^(docs|wiki|\.github|e2e)\/|\.md$|_test\.go$|\.(test|spec)\.[cm]?[jt]sx?$|^scripts\/(release|commit-check|checked-docs|doctor|checks|pr-status|build-info)\.mjs$/.test(p))) {
    report.recommendation = !commits.length ? '无变更，不建议发版。' : '无净变更或仅文档、测试、内部流程变更，不建议单独发版。'
    return []
  }
  report.recommendation = 'SemVer 候选须人工审查实际兼容性，不按提交前缀自动定版。'
  const [x, y, z] = report.base.slice(1).split('.').map(BigInt)
  return [
    { version: `v${x + 1n}.0.0`, reason: 'Major：旧契约不兼容' },
    { version: `v${x}.${y + 1n}.0`, reason: 'Minor：兼容新增功能或宣布弃用' },
    { version: `v${x}.${y}.${z + 1n}`, reason: 'Patch：仅兼容修复或性能优化' },
  ]
}

function checkVersion(version, baseline, used) {
  const [target, rc] = version.split('-rc.')
  const base = baseline.slice(1).split('.').map(BigInt)
  const parts = target.slice(1).split('.').map(BigInt)
  const i = base.findIndex((n, i) => n !== parts[i])
  requireThat(i >= 0 && parts[i] > base[i], '目标版本须高于基准')
  if (!rc) return
  let next = 1n
  for (const tag of used) {
    requireThat(tag !== target, '对应正式版已存在，不能再创建候选版')
    if (tag.startsWith(`${target}-rc.`) && validVersion(tag)) {
      const n = BigInt(tag.split('-rc.')[1])
      if (n >= next) next = n + 1n
    }
  }
  requireThat(BigInt(rc) === next, `下一候选版应为 ${target}-rc.${next}`)
}

function plan(api, report, check, history, tags, images) {
  const main = () => {
    const { sha: commit } = api.get('commits/heads/main')
    requireThat(sha(commit))
    return commit
  }
  report.main = check('远端 main', main)
  report.baseCommit = check('基准标签提交', () => {
    const commit = tags?.get(report.base)
    requireThat(sha(commit), '无法解析基准标签')
    return commit
  })
  check('完整变更', () => {
    report.changes = compare(api, report.baseCommit, report.main)
    report.candidates = assess(report)
    return `${report.changes.commits.length} 个提交，${report.changes.files.length} 个文件 ${report.changes.url}`
  })
  check('main push CI（test.yml）', () => workflow(api, 'test.yml', 'main', report.main).url)
  check('当前 GHCR latest', () => {
    const current = images?.get('latest')
    requireThat(current, '无法取得当前镜像摘要')
    report.latest = image(current)
    return report.latest
  })
  const local = check('本地标签', () => new Set(api.git('tag', '--list')), '已读取')
  const targets = report.version ? [report.version] : report.candidates?.map(c => c.version) ?? []
  for (const v of targets) {
    check(`${v} 冲突`, () => {
      requireThat(history && local && tags && images, '无法排除冲突')
      const conflicts = []
      if (local.has(v)) conflicts.push('本地标签')
      if (tags.has(v)) conflicts.push('远端标签')
      if (history.all.some(r => r.tag_name === v)) conflicts.push('Release（含草稿）')
      for (const name of aliases(v)) if (images.has(name)) conflicts.push(`GHCR :${name}`)
      requireThat(!conflicts.length, `已存在：${conflicts.join('、')}，禁止覆盖`)
      checkVersion(v, report.base, [...local, ...tags.keys(), ...history.all.map(r => r.tag_name),
        ...Array.from(images.keys(), tag => tag.startsWith('v') ? tag : `v${tag}`)])
      return `本地及远端标签、Release、GHCR 两个版本别名均无冲突；${v.includes('-') ? '预发布，不更新 latest' : '正式发布，更新 latest'}`
    })
  }
  check('复核 main', () => {
    requireThat(main() === report.main, 'main 已前进，请重新规划')
    return '提交未变'
  })
  report.notice = '只读计划，不代表发布授权。须人审版本、标签、GitHub Release 和 GHCR 范围，在同一干净提交运行完整 make ci，再确认 main 和授权。'
}

function verifyAssets(api, release, v, check) {
  const prefix = `llmio_${v.slice(1)}_`
  const names = ['darwin_amd64', 'darwin_arm64', 'linux_386', 'linux_amd64', 'linux_arm64', 'windows_386', 'windows_amd64', 'windows_arm64']
    .map(platform => `${prefix}${platform}.tar.gz`)
  const assets = check('Release 附件', () => {
    requireThat(id(release?.id), '缺少 Release')
    const rows = api.list(`releases/${release.id}/assets`)
    const byName = new Map(rows.map(a => [a.name, a]))
    requireThat(rows.length === byName.size && rows.length === names.length + 1, '应有 8 个归档和 1 份校验和清单，不能重复')
    for (const name of [...names, `${prefix}checksums.txt`]) {
      const a = byName.get(name)
      requireThat(a?.state === 'uploaded' && id(a.size) && digest(a.digest), `${name} 缺失、上传异常或无摘要`)
    }
    return byName
  }, '8 个归档和 1 份校验和清单已上传')
  check('SHA-256 校验和', () => {
    const file = assets?.get(`${prefix}checksums.txt`)
    requireThat(id(file?.id) && file.size <= 65536, '清单不可用')
    const text = api.checksum(file.id)
    requireThat(`sha256:${createHash('sha256').update(text).digest('hex')}` === file.digest, '清单本身摘要不符')
    const lines = text.trimEnd().split(/\r?\n/)
    requireThat(lines.length === names.length && names.every(name => lines.includes(`${assets.get(name).digest.slice(7)}  ${name}`)),
      '清单与归档摘要不符')
    return '直接校验清单，并逐项比对 GitHub 附件摘要；未下载归档重算'
  })
}

function verify(api, report, check, history, tags, images) {
  const v = report.version
  const rc = v.includes('-rc.')
  report.commit = check('远端标签提交', () => {
    const commit = tags?.get(v)
    requireThat(sha(commit), '标签不存在或无法解析')
    return commit
  })
  const release = history?.all.find(r => r.tag_name === v && !r.draft)
  check('GitHub Release', () => {
    requireThat(release && Number.isFinite(Date.parse(release.published_at)), '未发布或仍是草稿')
    requireThat(release.prerelease === rc, '正式版与候选预发布状态不符')
    requireThat(!sha(release.target_commitish) || release.target_commitish === report.commit, 'Release 目标提交不符')
    return `${rc ? '候选预发布' : '正式发布'} ${web}/releases/tag/${v}`
  })
  verifyAssets(api, release, v, check)
  check('releaser.yml', () => workflow(api, 'releaser.yml', v, report.commit).url)
  let run
  check('cicd.yml', () => {
    run = workflow(api, 'cicd.yml', v, report.commit)
    return run.url
  })
  report.aliases = images && Object.fromEntries([...aliases(v), 'latest'].map(name => [name, images.get(name) ?? null]))
  check(`GHCR :${v} 和 :${v.slice(1)}`, () => {
    report.image = image(indexFor(images, v))
    return report.image
  })
  check('GHCR latest', () => {
    requireThat(history && (rc || history.stable.includes(release)), '未确认正式发布，不能判定 latest 归属')
    if (!rc && report.base !== v) return '历史正式版，不要求 latest'
    const current = indexFor(images, v)
    const latest = images.get('latest')
    requireThat(latest && (rc ? latest !== current : latest === current), 'latest 缺失或指向不符合版本规则')
    return rc ? `未指向候选版 ${latest}` : `与最新正式版一致 ${latest}`
  })
  check('linux/amd64、linux/arm64 提交与版本（间接证据）', () => {
    requireThat(run && report.image, '缺少成功的镜像工作流或一致的镜像摘要')
    const jobs = api.list(`actions/runs/${run.id}/jobs`, 'jobs')
    const builds = jobs.filter(j => j.name === 'build-image' && j.run_id === run.id && j.run_attempt === run.attempt && j.head_sha === report.commit)
    requireThat(builds.length === 1 && success(builds[0]), '未确认双架构构建任务成功')
    const verified = api.verifiedDigest(builds[0], v)
    requireThat(image(verified) === report.image, '当前镜像摘要与双架构验证步骤核验的摘要不一致')
    report.architectures = { evidence: 'indirect', digest: verified, platforms: ['linux/amd64', 'linux/arm64'], run: run.url, step: verifyStep }
    return `build-image / ${verifyStep} 成功；未直接读取镜像配置`
  })
}

export function inspect(command, version = '', run = execute) {
  const report = { command, repository: repo, version: version || null, ok: true, checks: [] }
  function check(name, read, message) {
    try {
      const result = read()
      report.checks.push({ name, ok: true, detail: message ?? result })
      return result
    } catch (error) {
      report.ok = false
      report.checks.push({ name, ok: false, detail: error instanceof Problem ? error.message : '读取失败，请检查工具、网络、权限和 API 响应' })
    }
  }
  if (!check('参数', () => {
    requireThat(['plan', 'verify'].includes(command), '用法：bun scripts/release.mjs plan 或 verify')
    requireThat((command === 'plan' && !version) || validVersion(version), 'VERSION 须为 vX.Y.Z 或 vX.Y.Z-rc.N，主版本及候选序号从 1 开始，不允许前导零，最长 128 字符')
    return version || '未指定候选版本'
  })) {
    if (!['plan', 'verify'].includes(command)) report.command = null
    report.version = null
    return report
  }
  const api = reader(run)
  if (!check('仓库', api.repository)) return report
  let history
  check('最新正式应用 Release', () => {
    history = releases(api)
    report.base = history.stable[0].tag_name
    return `${report.base} ${web}/releases/tag/${report.base}`
  })
  const tags = check('远端标签', () => {
    const rows = api.list('tags')
    requireThat(rows.every(t => typeof t.name === 'string' && sha(t.commit?.sha)))
    const refs = new Map(rows.map(t => [t.name, t.commit.sha]))
    requireThat(refs.size === rows.length, '标签分页重复')
    return refs
  }, '已读取')
  const images = check('GHCR', () => packages(api), '已读取镜像标签及摘要')
  if (command === 'plan') plan(api, report, check, history, tags, images)
  else verify(api, report, check, history, tags, images)
  check('回滚摘要', () => {
    const released = history?.all.find(r => r.tag_name === version && !r.draft)
    const previous = history?.stable.find(r => command === 'plan' || (r.tag_name !== version && (!released || Date.parse(r.published_at) < Date.parse(released.published_at))))
    requireThat(previous, '无法确定上一正式版')
    const rollback = image(indexFor(images, previous.tag_name))
    requireThat(rollback !== report.image, '上一正式版与当前镜像摘要相同，不能确认可回滚')
    report.rollback = { version: previous.tag_name, image: rollback }
    return `${previous.tag_name} ${report.rollback.image}（双别名核对，回滚前复核数据兼容性）`
  })
  if (!report.ok) report.recovery = '先核对远端和失败项，不移动旧标签、不批量推送。仅在原标签仍指向当前 main 且获授权后才可按原标签重跑 Release；勿用 SHA 镜像覆盖 latest。'
  return report
}

export function format(report) {
  const lines = [`${report.command === 'plan' ? '发布计划' : '发布验收'}（只读）：${report.ok ? '检查通过' : '未通过'}`]
  for (const c of report.checks) lines.push(`${c.ok ? '通过' : '失败'} · ${c.name}：${c.detail}`)
  for (const c of report.changes?.commits ?? []) lines.push(`${c.sha} ${c.subject}`)
  for (const f of report.changes?.files ?? []) lines.push(`${f.status} ${f.from ? f.from + ' → ' : ''}${f.path}`)
  for (const risk of report.risks ?? []) lines.push(`兼容风险：${risk}`)
  for (const c of report.candidates ?? []) lines.push(`${c.version} ${c.reason}`)
  for (const [tag, hash] of Object.entries(report.aliases ?? {})) lines.push(`GHCR :${tag} ${hash ?? '缺失'}`)
  return [...lines, report.recommendation, report.notice, report.recovery].filter(Boolean).join('\n')
}

if (import.meta.main) {
  const mode = process.env.FORMAT || 'text'
  try {
    requireThat(['text', 'json'].includes(mode), 'FORMAT 只能是 text 或 json')
    const report = inspect(process.argv.length === 3 ? process.argv[2] : null, process.env.VERSION)
    console.log(mode === 'json' ? JSON.stringify(report) : format(report))
    if (!report.ok) process.exitCode = 1
  } catch (error) {
    const message = error instanceof Problem ? error.message : '检查失败，请核对本地环境和查询结果'
    console.log(mode === 'json' ? JSON.stringify({ ok: false, error: message }) : message)
    process.exitCode = 2
  }
}
