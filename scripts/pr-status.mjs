import { cli, github, repo, run } from './doctor.mjs'

const required = ['test', 'web-tests']
const sha = value => typeof value === 'string' && /^[a-f0-9]{40}$/.test(value) ? value : null
const label = value => typeof value === 'string' && value.length <= 150 && !/[\p{Cc}\p{Cf}]/u.test(value) ? value : null
const code = value => typeof value === 'string' && /^[A-Z_]{1,40}$/.test(value) ? value : 'UNKNOWN'
const validNumber = value => Number.isInteger(value) && value > 0 && value <= 2147483647

const fields = `fragment Status on PullRequest {
  number state isDraft baseRefName baseRefOid headRefName headRefOid headRepository { nameWithOwner }
  mergeable mergeStateStatus reviewDecision mergeCommit { oid }
  reviewThreads(first: 100) { totalCount nodes { isResolved isOutdated } }
  commits(last: 1) { nodes { commit {
    oid statusCheckRollup { state contexts(first: 100) { totalCount nodes {
      __typename
      ... on CheckRun {
        name status conclusion checkSuite { app { slug } workflowRun { event workflow { name } } }
      }
      ... on StatusContext { context state }
    } } }
  } } }
}`

function snapshot(exec, number, branch) {
  const selector = number ? 'pullRequest(number: $number) { ...Status }'
    : 'pullRequests(first: 2, states: OPEN, baseRefName: "main", headRefName: $branch) { nodes { ...Status } }'
  const response = github(exec, 'graphql', {
    query: `query(${number ? '$number: Int!' : '$branch: String!'}) {
      repository(owner: "enoch-robinson", name: "llmio") {
        nameWithOwner ref(qualifiedName: "refs/heads/main") { target { oid } }
        ${selector}
      }
    } ${fields}`,
    variables: number ? { number } : { branch },
  })
  const target = response?.data?.repository
  if (target?.nameWithOwner !== repo) return { error: `无法查询 ${repo}，请检查 gh 登录、网络和读取权限` }
  const matches = target.pullRequests?.nodes
  const pr = number ? target.pullRequest : matches?.length === 1 ? matches[0] : null
  if (!validNumber(pr?.number) || (number ? pr.number !== number : pr.headRefName !== branch
    || pr.headRepository?.nameWithOwner !== repo || pr.state !== 'OPEN')) {
    return { error: '未找到唯一匹配的 PR，请确认当前分支，或通过 PR 指定编号' }
  }
  return { pr, mainSha: sha(target.ref?.target?.oid) }
}

function complete(connection) {
  return Array.isArray(connection?.nodes) && connection.nodes.length === connection.totalCount
}

function checkStatus(node) {
  if (node?.__typename === 'StatusContext') return { name: label(node.context), source: 'status', status: code(node.state) }
  if (node?.__typename !== 'CheckRun') return { name: null, source: null, status: 'UNKNOWN' }
  const workflow = node.checkSuite?.workflowRun
  const actions = node.checkSuite?.app?.slug === 'github-actions' && workflow?.workflow?.name === 'test'
  const status = node.status === 'COMPLETED' ? code(node.conclusion)
    : ['QUEUED', 'IN_PROGRESS', 'WAITING', 'PENDING', 'REQUESTED'].includes(node.status) ? node.status : 'UNKNOWN'
  return {
    name: label(node.name), source: actions ? label(workflow.event) : label(node.checkSuite?.app?.slug),
    status,
    required: actions && workflow.event === 'pull_request' && required.includes(node.name),
  }
}

function compare(exec, base, head) {
  const diff = github(exec, `repos/${repo}/compare/${base}...${head}?per_page=1`)
  if (diff?.base_commit?.sha !== base || !Number.isInteger(diff.ahead_by) || !Number.isInteger(diff.behind_by)) return null
  return {
    ahead: diff.ahead_by, behind: diff.behind_by,
    current: diff.status === 'ahead' && diff.ahead_by > 0 && diff.behind_by === 0 && diff.merge_base_commit?.sha === base,
  }
}

function mainPush(exec, commit) {
  const result = github(exec, `repos/${repo}/actions/workflows/test.yml/runs?branch=main&event=push&head_sha=${commit}&per_page=1`)
  const run = result?.workflow_runs?.[0]
  if (run?.head_sha !== commit || run.event !== 'push' || run.head_branch !== 'main' || run.path !== '.github/workflows/test.yml') return null
  const status = run.status === 'completed' ? run.conclusion : run.status
  return { sha: commit, status: code(status?.toUpperCase()), id: Number.isSafeInteger(run.id) ? run.id : null }
}

function evaluate({ pr, mainSha }, localSha, sync) {
  const blockers = []
  const headSha = sha(pr.headRefOid)
  if (pr.state !== 'OPEN') blockers.push(pr.state === 'MERGED' ? 'PR 已合并' : 'PR 未开放')
  if (pr.baseRefName !== 'main') blockers.push('目标分支不是 main')
  if (!headSha || !mainSha || !label(pr.headRefName)) blockers.push('无法确认分支或 SHA')
  if (localSha && localSha !== headSha) blockers.push('本地 HEAD 与 PR head 不一致')
  if (pr.state === 'OPEN') {
    if (!label(pr.headRepository?.nameWithOwner)) blockers.push('无法确认来源仓库')
    if (pr.isDraft !== false) blockers.push('草稿或草稿状态未知')
    if (pr.baseRefOid !== mainSha || !sync?.current) blockers.push('分支未跟上 main 或同步状态未知')
    if (pr.mergeable !== 'MERGEABLE' || pr.mergeStateStatus !== 'CLEAN') blockers.push('GitHub 未确认可以无阻碍合并')
    if (pr.reviewDecision !== null && pr.reviewDecision !== 'APPROVED') blockers.push('审查未通过或状态未知')
  }
  const commit = pr.commits?.nodes?.[0]?.commit
  const checksSha = sha(commit?.oid)
  const rollup = commit?.statusCheckRollup
  if (!checksSha || checksSha !== headSha) blockers.push('检查的提交不是当前 head')
  if (!complete(rollup?.contexts) || rollup.state !== 'SUCCESS') blockers.push('检查汇总不完整或未通过')
  const checks = Array.isArray(rollup?.contexts?.nodes) ? rollup.contexts.nodes.map(checkStatus) : []
  const requiredChecks = required.map(name => {
    const matches = checks.filter(c => c.required && c.name === name)
    const status = matches.find(c => c.status !== 'SUCCESS')?.status ?? (matches.length ? 'SUCCESS' : 'MISSING')
    if (status !== 'SUCCESS') blockers.push(`必需检查 ${name}：${status}`)
    return { name, status }
  })
  const extraChecks = checks.filter(c => !c.required)
  for (const c of extraChecks) {
    if (!c.name || !c.source || c.status !== 'SUCCESS') blockers.push(`额外检查 ${c.name || '未知'}：${c.status}`)
  }
  const threads = pr.reviewThreads
  const known = complete(threads) && threads.nodes.every(t => typeof t?.isResolved === 'boolean')
  const unresolved = known ? threads.nodes.filter(t => !t.isResolved) : null
  if (!known) blockers.push('审查线程信息不完整')
  else if (unresolved.length) blockers.push(`还有 ${unresolved.length} 个未解决的审查线程`)
  const ready = blockers.length === 0
  return {
    ok: ready, ready, repo, number: pr.number, state: code(pr.state), base: label(pr.baseRefName), mainSha,
    head: label(pr.headRefName), headSha, localSha, sync, draft: typeof pr.isDraft === 'boolean' ? pr.isDraft : null,
    mergeable: code(pr.mergeable), mergeStateStatus: code(pr.mergeStateStatus),
    reviewDecision: pr.reviewDecision === null ? null : code(pr.reviewDecision),
    checksSha, requiredChecks, extraChecks, reviewThreads: {
      total: Number.isInteger(threads?.totalCount) ? threads.totalCount : null, unresolved: unresolved?.length ?? null,
      outdatedUnresolved: unresolved?.filter(t => t.isOutdated).length ?? null,
    }, blockers,
  }
}

export function prStatus(env, exec = run) {
  const input = env.PR || ''
  if (input && (!/^[1-9]\d{0,9}$/.test(input) || !validNumber(Number(input)))) return { error: 'PR 必须是正整数编号' }
  const number = Number(input)
  const branch = number ? null : label(exec('git', ['branch', '--show-current']))
  const localSha = number ? null : sha(exec('git', ['rev-parse', '--verify', 'HEAD']))
  if (!number && (!branch || !localSha)) return { error: '无法确认当前分支和 HEAD，请通过 PR 指定编号' }
  const first = snapshot(exec, number, branch)
  if (first.error) return first
  const { pr, mainSha } = first
  const headSha = sha(pr.headRefOid)
  const sync = pr.state === 'OPEN' && pr.baseRefName === 'main' && mainSha && headSha ? compare(exec, mainSha, headSha) : null
  const report = evaluate(first, localSha, sync)
  if (pr.state === 'MERGED' && pr.baseRefName === 'main') {
    report.mergeSha = sha(pr.mergeCommit?.oid)
    report.mainPush = report.mergeSha ? mainPush(exec, report.mergeSha) : null
  }
  if (!report.ready) return report
  const latest = snapshot(exec, pr.number)
  if (latest.error) return latest
  if (latest.mainSha !== mainSha || latest.pr.headRefOid !== headSha || latest.pr.headRefName !== pr.headRefName
    || (!number && (exec('git', ['branch', '--show-current']) !== branch || exec('git', ['rev-parse', '--verify', 'HEAD']) !== localSha))) {
    return { ...report, ok: false, ready: false, blockers: ['查询期间分支或 SHA 已变化，请重新检查'] }
  }
  return evaluate(latest, localSha, sync)
}

export function prText(r) {
  const lines = [
    `${repo} #${r.number} ${r.state}：${r.head ?? '未知'} → ${r.base ?? '未知'}`,
    `head：${r.headSha ?? '未知'}　main：${r.mainSha ?? '未知'}`,
    `分支同步：${r.sync ? `领先 ${r.sync.ahead}，落后 ${r.sync.behind}` : '未知或不适用'}`,
    `合并状态：${r.mergeable} / ${r.mergeStateStatus}　审查：${r.reviewDecision ?? '无决定'}`,
    ...r.requiredChecks.map(c => `必需检查（pull_request）${c.name}：${c.status}`),
    ...r.extraChecks.map(c => `额外检查（${c.source ?? '未知'}）${c.name ?? '未知'}：${c.status}`),
    `审查线程：共 ${r.reviewThreads.total ?? '未知'}，未解决 ${r.reviewThreads.unresolved ?? '未知'}`,
  ]
  if (r.checksSha !== r.headSha) lines.push(`检查对应提交：${r.checksSha ?? '未知'}`)
  if (r.localSha) lines.push(`本地 HEAD：${r.localSha}`)
  if ('mainPush' in r) lines.push(`main push CI（test.yml，${r.mergeSha ?? '未知'}）：${r.mainPush?.status ?? '未知'}`)
  return [...lines, ...r.blockers.map(b => `阻断：${b}`), `合并就绪：${r.ready ? '是' : '否'}`].join('\n')
}

if (import.meta.main) cli(prStatus, prText)
