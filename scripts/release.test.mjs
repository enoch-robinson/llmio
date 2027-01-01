import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { format, inspect } from './release.mjs'

const repo = 'enoch-robinson/llmio'
const base = 'a'.repeat(40)
const main = 'b'.repeat(40)
const other = 'c'.repeat(40)
const current = 'v1.3.0'
const prior = 'v1.2.0'
const rc = 'v1.4.0-rc.1'
const hash = text => 'sha256:' + createHash('sha256').update(text).digest('hex')
const success = { status: 'completed', conclusion: 'success' }
const release = (tag_name, day) => ({ tag_name, id: day, published_at: `2026-12-${day}T00:00:00Z`, draft: false, prerelease: tag_name.includes('-rc.') })
const pkg = (v, ...extra) => ({ name: hash(v), metadata: { container: { tags: [v, v.slice(1), ...extra] } } })
const failed = report => report.checks.filter(c => !c.ok).map(c => c.name)

function fixture(v = current) {
  const head = v === prior ? other : v === rc ? main : base
  const run = (file, ref = v, commit = head) => ({ ...success, path: `.github/workflows/${file}.yml`, head_branch: ref, head_sha: commit,
    event: 'push', id: 123, run_attempt: 1 })
  const job = { ...success, name: 'build-image', id: 42, run_id: 123, run_attempt: 1, head_sha: head,
    steps: [{ ...success, name: 'Verify both revisions and promote the verified index' }] }
  const archives = ['darwin_amd64', 'darwin_arm64', 'linux_386', 'linux_amd64', 'linux_arm64', 'windows_386', 'windows_amd64', 'windows_arm64']
    .map(p => ({ name: `llmio_${v.slice(1)}_${p}.tar.gz`, size: 200, state: 'uploaded', digest: hash(p) }))
  const text = archives.map(a => `${a.digest.slice(7)}  ${a.name}\n`).join('')
  const manifest = { id: 33, name: `llmio_${v.slice(1)}_checksums.txt`, state: 'uploaded', size: text.length, digest: hash(text) }
  const page = { status: 'ahead', base_commit: { sha: base }, total_commits: 2 }
  const f = {
    origin: `git@github.com:${repo}.git`, local: [], main, text, archives, job,
    log: `build-image\t${job.steps[0].name}\t2027-01-01T06:16:24Z   DIGEST: ${hash(v)}\n`,
    assets: [[manifest], archives],
    releases: [[{ ...release('v8.0.0', 28), draft: true }, release('auth-v9.0.0', 27), release(rc, 26), release(prior, 20)],
      [release('v1.1.0', 15), { ...release('v7.0.0', 29), prerelease: true }, release(current, 25)]],
    packages: [[pkg('v1.1.0'), pkg(prior)], [pkg(current, 'latest')]],
    tags: [[{ name: prior, commit: { sha: other } }], [{ name: current, commit: { sha: base } }]],
    compare: [{ ...page, commits: [{ sha: other, commit: { message: 'fix: token=private\nprivate body' } }],
      files: [{ filename: 'models/new.go', previous_filename: 'handler/old.go', status: 'renamed' }] },
    { ...page, commits: [{ sha: main, commit: { message: 'feat: second' } }] }],
    workflows: { test: run('test', 'main', main), releaser: run('releaser'), cicd: run('cicd') },
    calls: [],
  }
  if (v === rc) {
    f.packages[1].push(pkg(rc))
    f.tags[1].push({ name: rc, commit: { sha: main } })
  }
  function mock(cmd, args) {
    f.calls.push([cmd, ...args])
    if (cmd === 'git') {
      assert.deepEqual(args.slice(0, 2), ['--no-pager', '--no-optional-locks'])
      const action = args.slice(2).join(' ')
      if (action === 'remote get-url --all origin') return f.origin
      if (action === 'remote get-url --push --all origin') return f.push ?? f.origin
      assert.equal(action, 'tag --list')
      return f.local.join('\n')
    }
    assert.equal(cmd, 'gh')
    if (args[0] === 'run') {
      assert.deepEqual(args, ['run', 'view', '--repo', repo, '--job', '42', '--log'])
      return f.log
    }
    assert.deepEqual(args.slice(0, 5), ['api', '--hostname', 'github.com', '--method', 'GET'])
    const url = args.at(-1)
    if (url === `repos/${repo}`) return JSON.stringify({ full_name: repo })
    if (url === `repos/${repo}/commits/heads/main`) return JSON.stringify({ sha: f.heads?.shift() ?? f.main })
    if (url === `repos/${repo}/releases/assets/33`) {
      assert.deepEqual(args.slice(5, -1), ['-H', 'Accept: application/octet-stream'])
      return f.text
    }
    assert.deepEqual(args.slice(5, -1), ['--paginate', '--slurp'])
    assert.match(url, /[?&]per_page=100$/)
    if (url === 'users/enoch-robinson/packages/container/llmio/versions?per_page=100') return JSON.stringify(f.packages)
    assert.ok(url.startsWith(`repos/${repo}/`))
    const path = url.slice(`repos/${repo}/`.length).split('?')[0]
    if (path === 'releases' || path === 'tags') return JSON.stringify(f[path])
    if (path === `compare/${base}...${f.main}`) return JSON.stringify(f.compare)
    if (path === `releases/${v === rc ? 26 : v === prior ? 20 : 25}/assets`) return JSON.stringify(f.assets)
    if (path === 'actions/runs/123/jobs') return JSON.stringify([{ total_count: 1, jobs: [job] }])
    const file = path.match(/^actions\/workflows\/(test|releaser|cicd)\.yml\/runs$/)?.[1]
    assert.ok(file)
    assert.ok(url.includes(`?head_sha=${file === 'test' ? f.main : head}&`))
    const runs = [f.workflows[file], ...(f.extra?.[file] ?? [])]
    return JSON.stringify(runs.map(r => ({ total_count: f.count ?? runs.length, workflow_runs: [r] })))
  }
  f.plan = version => inspect('plan', version, mock)
  f.verify = () => inspect('verify', v, mock)
  return f
}

test('plan pins remote main, includes all pages and reports reviewable SemVer options without exposing bodies or credentials', () => {
  const f = fixture()
  const r = f.plan()
  assert.deepEqual(failed(r), [])
  assert.equal(r.base, current)
  assert.equal(r.main, main)
  assert.deepEqual(r.changes.commits.map(c => c.sha), [other, main])
  assert.deepEqual(r.candidates.map(c => c.version), ['v2.0.0', 'v1.4.0', 'v1.3.1'])
  assert.match(format(r), /人工审查/)
  assert.match(format(r), /handler\/old.go → models\/new.go/)
  assert.match(format(r), /存储结构/)
  assert.doesNotMatch(JSON.stringify(r), /private/)
  assert.equal(r.rollback.version, current)
  assert.equal(r.latest, r.rollback.image)
  f.packages[1][0].metadata.container.tags.pop()
  assert.ok(failed(f.plan()).includes('当前 GHCR latest'))
})

test('plan discourages identical main and docs/test-only changes', () => {
  const f = fixture()
  f.compare[0].files = ['docs/a.md', 'a_test.go', 'scripts/release.test.mjs'].map(filename => ({ filename, status: 'modified' }))
  assert.match(f.plan().recommendation, /不建议/)
  f.main = f.workflows.test.head_sha = base
  f.compare = [{ status: 'identical', base_commit: { sha: base }, total_commits: 0, files: [], commits: [] }]
  const r = f.plan()
  assert.equal(r.ok, true)
  assert.match(format(r), /无变更，不建议发版/)
  assert.deepEqual(r.candidates, [])
})

test('plan refuses wrong origin or push URL without echoing it or contacting GitHub', () => {
  for (const key of ['origin', 'push']) {
    const f = fixture()
    f[key] = 'https://private@github.com/atopos31/llmio.git'
    const r = f.plan()
    assert.equal(r.ok, false)
    assert.doesNotMatch(JSON.stringify(r), /private/)
    assert.ok(f.calls.every(([cmd]) => cmd === 'git'))
  }
})

test('plan covers local, remote, draft Release and both GHCR tag conflicts', () => {
  const f = fixture()
  const v = 'v1.3.1'
  f.local.push(v)
  f.tags[1].push({ name: v, commit: { sha: main } })
  f.releases[1].push({ ...release(v, 30), draft: true })
  f.packages[1].push(pkg(v))
  const r = f.plan(v)
  assert.equal(r.ok, false)
  assert.match(format(r), /已存在：本地标签、远端标签、Release（含草稿）、GHCR :v1.3.1、GHCR :1.3.1/)
  assert.equal(fixture().plan('v1.1.5').ok, false)
})

test('plan requires the next candidate number and rechecks main', () => {
  const f = fixture()
  assert.equal(f.plan('v1.4.0-rc.2').ok, true)
  assert.match(format(f.plan('v1.4.0-rc.3')), /下一候选版应为 v1.4.0-rc.2/)
  f.heads = [main, other]
  assert.deepEqual(failed(f.plan()), ['复核 main'])
})

test('plan fails closed on incomplete pages, file cap, diverged history, PR CI or newer failed push', () => {
  for (const breakIt of [f => f.compare.pop(), f => f.compare[0].files = Array(300).fill({}),
    f => f.compare[1].status = 'diverged', f => f.workflows.test.event = 'pull_request',
    f => f.extra = { test: [{ ...f.workflows.test, id: 200, conclusion: 'failure' }] },
    f => f.count = 2, f => f.packages = [{}], f => f.tags = [], f => f.releases.push(f.releases[0])]) {
    const f = fixture()
    breakIt(f)
    assert.equal(f.plan().ok, false)
  }
})

test('verify checks latest only for latest stable, reports indirect evidence and previous digest', () => {
  for (const v of [current, prior, rc]) {
    const f = fixture(v)
    const r = f.verify()
    assert.deepEqual(failed(r), [])
    assert.equal(r.image, `ghcr.io/${repo}@${hash(v)}`)
    assert.equal(r.architectures.evidence, 'indirect')
    assert.equal(r.architectures.digest, hash(v))
    assert.match(format(r), /间接证据/)
    assert.match(format(r), /未下载归档重算/)
    assert.equal(r.rollback.version, v === current ? prior : v === prior ? 'v1.1.0' : current)
    f.packages[1][0].metadata.container.tags.pop()
    if (v === rc) f.packages[1][1].metadata.container.tags.push('latest')
    assert.equal(f.verify().ok, v === prior)
  }
})

test('historical UNKNOWN STEP requires the exact image, version and verification time window', () => {
  const f = fixture(prior)
  const step = f.job.steps[0]
  step.started_at = '2027-01-01T06:16:24Z'
  step.completed_at = '2027-01-01T06:16:35Z'
  f.log = [`IMAGE: ghcr.io/${repo}`, `TAG: ${prior}`, 'STABLE: true', `DIGEST: ${hash(prior)}`]
    .map(field => `build-image\tUNKNOWN STEP\t2027-01-01T06:16:24.123Z   ${field}\n`).join('')
  assert.equal(f.verify().ok, true)
  const log = f.log
  for (const invalid of [log.replace(repo, 'other/llmio'), log.replace(prior, current), log.replaceAll('06:16:24', '06:16:40')]) {
    f.log = invalid
    assert.equal(f.verify().ok, false)
  }
})

test('verify rejects aliases moved together to a different index after the workflow succeeded', () => {
  const f = fixture()
  f.packages[0][0].metadata.container.tags.push(current, current.slice(1), 'latest')
  f.packages[1][0].metadata.container.tags = []
  const report = f.verify()
  assert.equal(report.ok, false)
  assert.equal(report.architectures, undefined)
})

test('verify rejects mismatched tag, SHA, event, workflow, job or step, even with successful runs', () => {
  for (const breakIt of [f => f.workflows.cicd.head_branch = 'main', f => f.workflows.cicd.event = 'workflow_dispatch',
    f => f.workflows.releaser.head_sha = other, f => f.workflows.cicd.path = '.github/workflows/other.yml',
    f => f.job.head_sha = other, f => f.job.run_attempt++, f => f.job.name = 'other',
    f => f.log = '', f => f.log += f.log, f => f.log = f.log.replace('Verify both', 'Other'),
    f => f.job.steps[0].name += ' skipped', f => f.job.steps[0].conclusion = 'skipped',
    f => f.releases[1][2].target_commitish = other, f => f.releases[1][2].prerelease = true,
    f => f.packages[0][1].metadata.container.tags.pop()]) {
    const f = fixture()
    breakIt(f)
    assert.equal(f.verify().ok, false)
  }
  const candidate = fixture(rc)
  candidate.releases[0][2].prerelease = false
  assert.equal(candidate.verify().ok, false)
})

test('verify rejects missing archives, corrupt manifest or wrong archive digest without hiding published image', () => {
  for (const breakIt of [f => f.archives.pop(), f => f.text += 'x', f => f.archives[0].digest = hash('wrong')]) {
    const f = fixture()
    breakIt(f)
    const r = f.verify()
    assert.ok(failed(r).includes('SHA-256 校验和'))
    assert.ok(r.image)
    assert.match(r.recovery, /原标签/)
  }
})

test('verify reports independent failures and never echoes tool errors', () => {
  const f = fixture()
  f.workflows.releaser.conclusion = 'failure'
  f.packages[1][0].metadata.container.tags.splice(1, 1)
  Object.defineProperty(f, 'assets', { get() { throw Error('private credential') } })
  const r = f.verify()
  assert.match(format(r), /通过 · GitHub Release/)
  assert.match(format(r), /通过 · cicd.yml/)
  assert.match(format(r), /失败 · GHCR :v1.3.0/)
  assert.ok(failed(r).includes('releaser.yml'))
  assert.ok(failed(r).includes('Release 附件'))
  assert.doesNotMatch(JSON.stringify(r), /private/)
  assert.ok(r.rollback)
})

test('invalid version never runs a command; CLI JSON is a single object and exits nonzero', () => {
  for (const v of ['', 'v0.1.0', 'v1.02.0', 'v1.2.0-rc.0', 'v1.2.0-rc.01', 'auth-v1.2.0', 'v1.2.0;private', `v1.0.${'1'.repeat(124)}`]) {
    let calls = 0
    const r = inspect('verify', v, () => calls++)
    assert.equal(r.ok, false)
    assert.equal(calls, 0)
  }
  const cli = FORMAT => spawnSync(process.execPath, [fileURLToPath(new URL('./release.mjs', import.meta.url)), 'verify'], {
    encoding: 'utf8', env: { ...process.env, VERSION: 'private', FORMAT },
  })
  assert.equal(cli('unknown').status, 2)
  const result = cli('json')
  assert.equal(result.status, 1)
  assert.equal(JSON.parse(result.stdout).ok, false)
  assert.doesNotMatch(result.stdout + result.stderr, /private/)
})
