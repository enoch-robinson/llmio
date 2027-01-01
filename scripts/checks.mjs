import { execFileSync, spawnSync } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import { appendFileSync, closeSync, lstatSync, mkdirSync, openSync, readFileSync, readlinkSync, readSync, renameSync, writeFileSync } from 'node:fs'

const latest = '.artifacts/latest-check.json'
const hash = data => createHash('sha256').update(data).digest('hex')
const git = (...args) => execFileSync('git', ['--no-pager', '--no-optional-locks', ...args], {
  encoding: 'utf8', maxBuffer: 32 * 1024 * 1024, stdio: 'pipe',
})

function optional(file) {
  try { return readFileSync(file, 'utf8') } catch (error) {
    if (error.code !== 'ENOENT') throw error
    return null
  }
}

function atomic(file, data) {
  const temp = `${file}.${randomUUID()}`
  writeFileSync(temp, data, { mode: 0o600, flag: 'wx' })
  renameSync(temp, file)
}

function revision(ref) {
  const value = git('rev-parse', '--revs-only', '--quiet', ref).trim()
  return value || null
}

function tools() {
  const go = spawnSync('go', ['version'], {
    env: { ...process.env, GOPROXY: 'off', GONOPROXY: 'none', GOVCS: '*:off' },
    encoding: 'utf8', timeout: 5000,
  })
  return { go: /^go version go(\S+)/.exec(go.stdout)?.[1] ?? null, bun: Bun.version }
}

export function status() {
  const branch = git('branch', '--show-current').trim() || null
  const head = revision('HEAD')
  const main = revision('refs/remotes/origin/main')
  const entries = git('status', '--porcelain=v1', '--no-renames', '-uall', '-z').split('\0').filter(Boolean)
  const count = regex => entries.filter(entry => regex.test(entry.slice(0, 2))).length
  const changes = { staged: count(/^[^ ?]/), modified: count(/^.[^ ?]/), untracked: count(/^\?\?/) }
  const [ahead, behind] = main && head ? git('rev-list', '--left-right', '--count', `${head}...${main}`).trim().split(/\s+/).map(Number) : [null, null]
  const next = entries.length ? 'review_changes' : !main || !head ? 'check_refs'
    : !branch || ['main', 'master'].includes(branch) || ahead === 0 && behind > 0 ? 'start_from_origin_main'
    : behind > 0 ? 'review_divergence' : 'continue_on_branch'
  return { branch, head, local_main: revision('refs/heads/main'), origin_main: main, remote_freshness: 'not_checked',
    ahead, behind, merged_into_origin_main: ahead === null ? null : ahead === 0,
    working_tree_clean: !entries.length, changes, tools: tools(), next_action: next }
}

function statusText(s) {
  const next = { review_changes: '先核对现有改动；make check-plan', check_refs: '检查 HEAD 和 origin/main 引用',
    start_from_origin_main: '新任务从最新 origin/main 开始', review_divergence: '核对与 main 的分歧', continue_on_branch: '在当前工作分支继续' }
  return [
    `分支 ${s.branch ? JSON.stringify(s.branch) : '分离 HEAD'}　HEAD ${s.head ?? '尚无提交'}`,
    `本地 main ${s.local_main ?? '无'}　origin/main ${s.origin_main ?? '无'}（本地引用，未联网刷新）`,
    `相对 origin/main：领先 ${s.ahead ?? '?'}，落后 ${s.behind ?? '?'}${s.merged_into_origin_main ? '；HEAD 已包含在 origin/main' : ''}`,
    `已暂存 ${s.changes.staged}，未暂存 ${s.changes.modified}，未跟踪 ${s.changes.untracked}`,
    `Go ${s.tools.go ?? '未知'}　Bun ${s.tools.bun}　下一步：${next[s.next_action]}`,
  ].join('\n')
}

function fileHash(path, buffer) {
  const fd = openSync(path, 'r')
  try {
    const digest = createHash('sha256')
    let n
    while ((n = readSync(fd, buffer, 0, buffer.length, null))) digest.update(buffer.subarray(0, n))
    return digest.digest('hex')
  } finally {
    closeSync(fd)
  }
}

function inputs() {
  const buffer = Buffer.allocUnsafe(65536)
  const paths = [git('diff', '--name-only', '--no-renames', '--no-ext-diff', '--no-textconv', '-z'),
    git('ls-files', '--others', '--exclude-standard', '-z')].join('').split('\0').filter(Boolean)
  const work = paths.sort().map(path => {
    const stat = lstatSync(path, { throwIfNoEntry: false })
    if (!stat) return [path, 'deleted']
    if (stat.isSymbolicLink()) return [path, 'link', readlinkSync(path)]
    if (!stat.isFile()) throw new Error('无法核对特殊文件的工作区输入')
    return [path, stat.mode, fileHash(path, buffer)]
  })
  const env = ['GOFLAGS', 'GOTOOLCHAIN', 'GOOS', 'GOARCH', 'CGO_ENABLED', 'LLMIO_REQUIRE_CORPUS', 'LLMIO_COMPRESSED_CORPUS', 'LLMIO_COMPRESSED_CORPUS_MANIFEST']
  return { head: revision('HEAD'), index: hash(git('ls-files', '--stage', '-z')), work: hash(JSON.stringify(work)),
    ...tools(), platform: `${process.platform}/${process.arch}`, environment: hash(JSON.stringify(env.map(k => process.env[k]))) }
}

function drift(before) {
  const after = inputs()
  return Object.keys(after).filter(key => before[key] !== after[key])
}

function readStatus() {
  const last = optional(latest)
  if (last === null) return { ok: false, result: 'missing', reason: '尚无检查记录' }
  const report = JSON.parse(last)
  if (!report.inputs) return { ok: false, result: report.result, reason: '未能记录检查输入，请重新检查' }
  if (!/^[a-f0-9-]{36}$/.test(report.id) || !Array.isArray(report.checks)) throw new Error('无效的检查记录')
  if (report.result === 'running') {
    const rows = optional(`.artifacts/checks/${report.id}/checks.jsonl`) || ''
    report.checks = rows.split('\n').slice(0, -1).map(JSON.parse)
  }
  const changed = drift(report.inputs)
  const ok = report.result === 'passed' && Boolean(report.finished) && report.checks.every(row => row.exit === 0) && !changed.length
  return { ...report, changed, ok, reason: changed.length ? `输入已变化：${changed.join(', ')}` : '仅核对记录中的输入；不代替提交检查、环境复核或发版验证' }
}

function checkText(r) {
  if (!r.id) return r.reason
  const lines = [`${r.kind} · ${r.scope} · ${r.result} · ${r.started}`, `HEAD ${r.inputs.head ?? '无'}　暂存树 ${r.tree ?? '未认证'}`, r.reason]
  if (r.result === 'running') lines.push(`尚未完成或已中断；已记录阶段：${r.checks.map(c => c.check).join('、') || '无'}`)
  for (const row of r.checks) if (row.exit !== 0) lines.push(`失败：${row.check} ${row.log ?? ''}`)
  lines.push(`.artifacts/checks/${r.id}/summary.json`)
  return lines.join('\n')
}

export function withEvidence(kind, fn) {
  const id = randomUUID()
  const dir = `.artifacts/checks/${id}`
  mkdirSync(dir, { recursive: true, mode: 0o700 })
  const report = { id, kind, started: new Date().toISOString(), result: 'running', scope: kind === 'ci' ? 'full' : 'pending', checks: [] }
  function save() {
    const data = JSON.stringify(report) + '\n'
    atomic(`${dir}/summary.json`, data)
    atomic(latest, data)
  }
  const file = `${dir}/checks.jsonl`
  function step(check, run) {
    if (report.checks.length === 0) save()
    const start = Date.now()
    let exit = 1
    try {
      const value = run()
      exit = 0
      return value
    } catch (error) {
      if (Number.isInteger(error.status) && error.status > 0) exit = error.status
      throw error
    } finally {
      const row = { check, seconds: (Date.now() - start) / 1000, exit }
      appendFileSync(file, JSON.stringify(row) + '\n')
      report.checks.push(row)
    }
  }
  save()
  try {
    report.inputs = inputs()
    save()
    const value = fn(report, step)
    const changed = drift(report.inputs)
    if (changed.length) throw new Error(`检查期间输入已变化：${changed.join(', ')}，请重新检查`)
    report.result = 'passed'
    return value
  } finally {
    if (report.result === 'running') report.result = 'failed'
    report.finished = new Date().toISOString()
    const rows = optional(file) || ''
    report.checks = rows.trim().split('\n').filter(Boolean).map(JSON.parse)
    save()
    if (report.scope === 'full') atomic('.artifacts/checks.jsonl', rows)
  }
}

function ci(id) {
  if (!/^[a-f0-9-]{36}$/.test(id)) throw new Error('无效的检查编号')
  execFileSync('bash', ['scripts/ci.sh', id], { stdio: 'inherit' })
}

if (import.meta.main) {
  const cmd = process.argv[2]
  const json = process.env.FORMAT === 'json'
  try {
    if (cmd === 'ci') {
      const parent = process.env.LLMIO_PARENT_CHECK
      if (parent) ci(parent)
      else withEvidence('ci', run => ci(run.id))
    } else {
      if (!['status', 'check-status'].includes(cmd) || !['text', 'json'].includes(process.env.FORMAT || 'text')) throw new Error('无效的查询或输出格式')
      const data = cmd === 'status' ? status() : readStatus()
      console.log(json ? JSON.stringify(data) : cmd === 'status' ? statusText(data) : checkText(data))
      if (data.ok === false) process.exitCode = 1
    }
  } catch (error) {
    if (cmd === 'ci') console.error(error.message)
    else {
      const message = '无法读取状态，请核对工作区、检查记录和 FORMAT=text|json'
      console.log(json ? JSON.stringify({ ok: false, error: message }) : message)
    }
    process.exitCode = 1
  }
}
