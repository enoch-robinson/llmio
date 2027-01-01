import assert from 'node:assert/strict'
import { test } from 'node:test'
import { prStatus, prText } from './pr-status.mjs'

const repo = 'enoch-robinson/llmio'
const main = 'a'.repeat(40)
const head = 'b'.repeat(40)
const merge = 'c'.repeat(40)
const branch = 'feat/example'
const connection = (...nodes) => ({ totalCount: nodes.length, nodes })
const check = (name, event = 'pull_request') => ({
  __typename: 'CheckRun', name, status: 'COMPLETED', conclusion: 'SUCCESS',
  checkSuite: { app: { slug: 'github-actions' }, workflowRun: { event, workflow: { name: 'test' } } },
})
const testRun = check('test')
const web = check('web-tests')
const extra = { __typename: 'StatusContext', context: 'preview', state: 'SUCCESS' }
const commits = (contexts, oid = head, state = 'SUCCESS') => connection({ commit: { oid, statusCheckRollup: { state, contexts } } })
const open = {
  number: 20, state: 'OPEN', baseRefName: 'main', baseRefOid: main, headRefName: branch, headRefOid: head,
  headRepository: { nameWithOwner: repo }, mergeable: 'MERGEABLE', mergeStateStatus: 'CLEAN', isDraft: false,
  reviewDecision: null, reviewThreads: connection({ isResolved: true, isOutdated: false }),
  commits: commits(connection(testRun, web, check('test', 'push'), extra)),
}
const comparison = { base_commit: { sha: main }, merge_base_commit: { sha: main }, status: 'ahead', ahead_by: 2, behind_by: 0 }
const push = { head_branch: 'main', event: 'push', head_sha: merge, path: '.github/workflows/test.yml', status: 'completed', conclusion: 'success', id: 42 }

function inspect({ pr = {}, second = {}, diff = comparison, mainAfter = main, local = head, current = branch,
  env = { PR: '20' }, run = push, matches, owner = repo } = {}) {
  let queries = 0
  function exec(command, args, input) {
    if (command === 'git') {
      assert.equal(env.PR, undefined)
      if (args[0] === 'branch') return current
      assert.deepEqual(args, ['rev-parse', '--verify', 'HEAD'])
      return local
    }
    assert.equal(command, 'gh')
    assert.deepEqual(args.slice(0, 3), ['api', '--hostname', 'github.com'])
    if (args[3] === 'graphql') {
      const { query, variables } = JSON.parse(input)
      assert.match(query, /^query\(/)
      assert.doesNotMatch(query, /mutation/)
      assert.match(query, /repository\(owner: "enoch-robinson", name: "llmio"\)/)
      assert.match(query, /refs\/heads\/main/)
      const byBranch = !env.PR && queries === 0
      assert.deepEqual(variables, byBranch ? { branch: current } : { number: 20 })
      const item = { ...open, ...pr, ...(queries ? second : {}) }
      const repository = { nameWithOwner: owner, ref: { target: { oid: queries++ ? mainAfter : main } } }
      if (byBranch) {
        assert.match(query, /baseRefName: "main"/)
        assert.ok(!query.includes(current))
        repository.pullRequests = { nodes: matches ?? [item] }
      } else repository.pullRequest = item
      return JSON.stringify({ data: { repository } })
    }
    assert.equal(args.length, 4)
    if (args[3] === `repos/${repo}/compare/${main}...${head}?per_page=1`) return JSON.stringify(diff)
    assert.equal(args[3], `repos/${repo}/actions/workflows/test.yml/runs?branch=main&event=push&head_sha=${merge}&per_page=1`)
    return JSON.stringify({ workflow_runs: [run] })
  }
  return prStatus(env, exec)
}

test('当前分支与编号两种查询都绑定仓库、main、head 和必需检查', () => {
  for (const env of [{}, { PR: '20' }]) {
    const report = inspect({ env })
    assert.equal(report.ready, true)
    assert.equal(report.localSha, env.PR ? null : head)
    assert.deepEqual(report.blockers, [])
    assert.deepEqual(report.requiredChecks.map(c => c.name), ['test', 'web-tests'])
    assert.deepEqual(report.extraChecks.map(c => c.source), ['push', 'status'])
    assert.match(prText(report), /合并就绪：是/)
  }
})

test('当前分支名不拼接到 GraphQL，拒绝分离 HEAD、歧义、同名 fork、本地未推送和错误仓库', () => {
  const current = 'feat/other;echo'
  assert.ok(inspect({ env: {}, current, pr: { headRefName: current } }).ready)
  for (const options of [{ current: '' }, { matches: [] }, { matches: [open, open] },
    { pr: { headRepository: { nameWithOwner: 'other/llmio' } } }, { owner: 'atopos31/llmio' }]) {
    assert.ok(inspect({ env: {}, ...options }).error)
  }
  assert.equal(inspect({ env: {}, local: merge }).ready, false)
})

test('草稿、错误 base、审查阻断、过期 head、未知或不完整数据均不可合并', () => {
  for (const pr of [{ state: 'CLOSED' }, { baseRefName: 'master' }, { baseRefOid: merge }, { headRefOid: 'bad' },
    { headRepository: null }, { isDraft: true }, { mergeable: 'UNKNOWN' }, { mergeStateStatus: 'BLOCKED' }, { mergeStateStatus: 'UNSTABLE' },
    { reviewDecision: 'CHANGES_REQUESTED' }, { reviewDecision: 'REVIEW_REQUIRED' }, { reviewDecision: undefined },
    { reviewThreads: null }, { reviewThreads: { nodes: [], totalCount: 1 } }, { reviewThreads: connection({}) },
    { commits: commits(connection(testRun, web), merge) }, { commits: null }, { commits: commits(connection(testRun, web), head, 'PENDING') }]) {
    assert.equal(inspect({ pr }).ready, false, JSON.stringify(pr))
  }
  const report = inspect({ pr: { reviewThreads: connection({ isResolved: false, isOutdated: true }) } })
  assert.deepEqual(report.reviewThreads, { total: 1, unresolved: 1, outdatedUnresolved: 1 })
  assert.equal(report.ready, false)
})

test('必需任务不可用 push、同名外部状态或旧成功替代，额外检查失败也报告阻断', () => {
  for (const contexts of [connection(testRun), connection(testRun, check('web-tests', 'push')),
    connection(testRun, { ...extra, context: 'web-tests' }), connection(testRun, { ...web, checkSuite: null }),
    connection(testRun, { ...web, conclusion: 'SKIPPED' }), connection(testRun, { ...web, status: 'QUEUED' }),
    connection(testRun, web, { ...testRun, conclusion: 'FAILURE' }), connection(testRun, web, { ...extra, state: 'PENDING' }),
    connection(testRun, web, null), connection(testRun, web, { ...web, checkSuite: null }),
    { nodes: {}, totalCount: 1 }, { ...connection(testRun, web), totalCount: 101 }]) {
    assert.equal(inspect({ pr: { commits: commits(contexts) } }).ready, false)
  }
})

test('比较和最终复查必须匹配同一组提交，检查或线程发生变化不能沿用旧结论', () => {
  for (const diff of [null, { ...comparison, behind_by: 1 }, { ...comparison, status: 'diverged' },
    { ...comparison, merge_base_commit: { sha: merge } }, { ...comparison, base_commit: { sha: head } }]) {
    assert.equal(inspect({ diff }).ready, false)
  }
  assert.equal(inspect({ mainAfter: merge }).ready, false)
  for (const second of [{ headRefOid: merge }, { reviewThreads: connection({ isResolved: false }) }, { commits: null }]) {
    assert.equal(inspect({ second }).ready, false)
  }
})

test('已合并只看合并 SHA 的 main push test.yml，绝不再报 ready', () => {
  const pr = { state: 'MERGED', mergeCommit: { oid: merge }, mergeable: 'UNKNOWN', mergeStateStatus: 'UNKNOWN' }
  const report = inspect({ pr })
  assert.equal(report.ready, false)
  assert.equal(report.mainPush.status, 'SUCCESS')
  assert.match(prText(report), /main push CI.*SUCCESS/)
  for (const run of [null, { ...push, head_sha: head }, { ...push, event: 'pull_request' }, { ...push, head_branch: 'other' }]) {
    assert.equal(inspect({ pr, run }).mainPush, null)
  }
})

test('非法编号不启动命令；查询失败、部分响应和 CLI 不回显输入或凭据', () => {
  for (const PR of ['0', '-1', '1.2', ' 20', '1e2', '2147483648', '@file', '20;token-secret']) {
    assert.ok(prStatus({ PR }, () => assert.fail()).error)
  }
  for (const body of [null, 'token-secret', '{"errors":[{"message":"token-secret"}]}']) {
    const report = prStatus({ PR: '20' }, () => body)
    assert.ok(report.error)
    assert.doesNotMatch(JSON.stringify(report), /token-secret/)
  }
  const result = Bun.spawnSync([process.execPath, 'scripts/pr-status.mjs'], {
    env: { ...process.env, PR: '20;token-secret', FORMAT: 'json' }, cwd: import.meta.dir + '/..',
  })
  assert.equal(result.exitCode, 2)
  assert.equal(result.stderr.length, 0)
  assert.match(JSON.parse(result.stdout).error, /PR/)
  assert.doesNotMatch(result.stdout.toString(), /token-secret/)
})
