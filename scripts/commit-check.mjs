import { execFileSync } from 'node:child_process'
import { lstatSync, readFileSync } from 'node:fs'
import { homedir } from 'node:os'
import path, { delimiter, join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { checkedDocs } from './checked-docs.mjs'
import { withEvidence } from './checks.mjs'

const output = (cmd, ...args) => execFileSync(cmd, args, {
  encoding: 'utf8', maxBuffer: 32 * 1024 * 1024, stdio: ['ignore', 'pipe', 'inherit'],
})
const git = (...args) => output('git', '--no-optional-locks', ...args)
function run(report, cmd, args) {
  console.log('+', cmd, ...args)
  const env = cmd === 'make' ? { ...process.env, LLMIO_PARENT_CHECK: report.id } : process.env
  execFileSync(cmd, args, { stdio: 'inherit', env })
}

const sharedAPI = /^webui\/src\/lib\/api[./]/
// design-tokens.test.ts reads .impeccable.md directly from disk.
const ordinaryMarkdown = path => /\.md$/i.test(path) && path !== '.impeccable.md'
  && !sharedAPI.test(path) && !checkedDocs.has(path)
const sensitive = /auth|privacy|stream|credential|token|session|login|secret|encrypt|migrat|sqlite|database|(?:^|\/)(?:db|models|middleware|siwc|chatgpt)(?:\/|[_.])/i
const criticalGo = /^(?:bridge\/|providers\/|internal\/planbridge\/|pkg\/compress\/|handler\/(?:chat|log_compress|test\.go$))/
const criticalService = /^service\/(?:before|bridge|chat|log|process|recorder|storage|zerocopy|(?:discovery|routes|selfheal)(?:_test)?\.go$)/

export function select(changes) {
  const plan = {
    web: [], go: [], race: [], reasons: [], docs: false,
    get full() { return this.reasons.length > 0 },
    get needsSnapshot() { return this.full || this.docs || this.go.length > 0 || this.web.length > 0 },
    get goTargets() { return this.full ? this.race : this.go },
  }
  for (const { path, status, mode } of changes) {
    const go = /^\w[\w/-]*\/[\w-]+\.go$/.test(path)
    const risk = sensitive.test(path) || criticalGo.test(path) || criticalService.test(path)
    if (risk && path.endsWith('.go')) plan.race.push(path)
    if (mode !== '100644' && mode !== '100755' && status !== 'D') {
      plan.reasons.push(`特殊文件：${path}`)
    } else if (checkedDocs.has(path)) {
      plan.docs = true
    } else if (ordinaryMarkdown(path)) {
      continue
    } else if (risk) {
      plan.reasons.push(`高风险：${path}`)
    } else if (!['A', 'M'].includes(status)) {
      plan.reasons.push(`删除、改名或状态异常：${path}`)
    } else if (path.startsWith('tools/')) {
      plan.reasons.push(`工具：${path}`)
    } else if (go) {
      plan.go.push(path)
      if (path.endsWith('_test.go')) plan.docs = true
    } else if (sharedAPI.test(path) || /^webui\/src\/(?:components\/ui\/|routes\/layout\.)/.test(path)) {
      plan.reasons.push(`共享入口：${path}`)
    } else if (/^webui\/src\/(routes|components|hooks|lib)\/[\w/-]+(?:\.(?:test|spec))?\.tsx?$/.test(path)) {
      plan.web.push(path.slice('webui/'.length))
    } else {
      plan.reasons.push(`配置或未知路径：${path}`)
    }
  }
  return plan
}

// Include test-only imports. Ignore dependencies outside this module.
export function affected(files, list, root = '.', paths = path) {
  const packages = list.trim().split(/\r?\n/).map(line => {
    const [dir, name, sources, imports] = line.split('|')
    return {
      name, imports: imports.split(' '),
      sources: sources.trim().split(' ').map(file =>
        paths.relative(root, paths.join(dir, file)).split(paths.sep).join('/')),
    }
  })
  const changed = new Set()
  const tests = new Set()
  for (const path of files) {
    const pkg = packages.find(p => p.sources.includes(path))
    if (!pkg) return [] // excluded by build tags, deleted or outside the module
    tests.add(pkg.name)
    if (!path.endsWith('_test.go')) changed.add(pkg.name)
  }
  for (let size = -1; size !== changed.size; ) {
    size = changed.size
    for (const pkg of packages) {
      if (pkg.imports.some(name => changed.has(name))) changed.add(pkg.name)
    }
  }
  return [...new Set([...tests, ...changed])]
}

function prepareWeb() {
  const { packageManager } = JSON.parse(readFileSync('webui/package.json', 'utf8'))
  const match = /^bun@(\d+\.\d+\.\d+)$/.exec(packageManager ?? '')
  if (!match) {
    throw new Error(`webui/package.json 的 packageManager 需要 bun@<version>，当前为 ${packageManager}，请运行 make doctor`)
  }
  const bin = join(homedir(), '.bun', 'bin')
  process.env.PATH = [process.env.PATH, bin].filter(Boolean).join(delimiter)
  let version = ''
  try { version = output('bun', '--version').trim() } catch {}
  if (version !== match[1]) {
    throw new Error(`需要 ${packageManager}，当前 bun ${version || '未知'}，请运行 make doctor`)
  }
}

function diff(...args) {
  const raw = git('diff', ...args, '--raw', '--no-renames', '--no-ext-diff', '--no-textconv', '-z').split('\0')
  const changes = []
  for (let i = 0; i < raw.length - 1; i += 2) {
    const [, mode, , , status] = raw[i].split(' ')
    changes.push({ path: raw[i + 1], mode, status })
  }
  return changes
}

function regular(file) {
  return lstatSync(file, { throwIfNoEntry: false })?.isFile()
}

const pageTests = {
  'routes/quickstart': ['routes/quickstart/ApiExamples.tsx', 'routes/quickstart/CopyButton.tsx', 'lib/quickstart-snippet.ts'],
  'routes/quickstart/OpenCodeSetup': ['routes/quickstart/OpenCodeLocalMerge.tsx', 'routes/quickstart/CopyButton.tsx'],
  'routes/analytics': ['routes/analytics-filters.tsx', 'routes/analytics-test-fixtures.tsx'],
  'routes/analytics-views': ['routes/analytics-test-fixtures.tsx'],
  'routes/compare': ['routes/logs-test-fixtures.tsx'],
  'routes/config': ['routes/compression-card.tsx', 'routes/model-autofill-card.tsx', 'routes/config/ConfigRow.tsx'],
  'routes/home': ['routes/home/HomeEmpty.tsx'],
  'routes/logs': ['routes/logs-test-fixtures.tsx'],
  'routes/quota': ['routes/quota-card.tsx', 'routes/quota-item-dialog.tsx', 'routes/quota-settings.tsx', 'routes/quota-source-view.tsx'],
  'routes/providers': [
    'routes/providers/provider-form-dialog.tsx', 'routes/providers/provider-models-dialog.tsx',
    'routes/providers/provider-form-utils.ts', 'routes/providers/use-provider-form.ts',
  ],
  'routes/model-providers': [
    'routes/model-providers/association-list.tsx', 'routes/model-providers/model-list.tsx',
    'routes/model-providers/model-dialogs.tsx', 'routes/model-providers/model-provider-form-dialog.tsx',
    'routes/model-providers/model-provider-test-dialog.tsx', 'routes/model-providers/peak-terms-editor.tsx',
    'routes/model-providers/use-model-editor.ts', 'routes/model-providers/use-model-order.ts',
    'routes/model-providers/use-associations.ts', 'routes/model-providers/use-model-provider-form.ts',
  ],
  'routes/model-providers/model-discovery-dialog': [
    'routes/model-providers/model-dialogs.tsx', 'routes/model-providers/model-discovery-fields.tsx',
    'routes/model-providers/use-model-editor.ts', 'routes/model-providers/use-model-metadata-preview.ts',
  ],
  'routes/model-providers/model-provider-form.regression': [
    'routes/model-providers/model-provider-form-dialog.tsx', 'routes/model-providers/use-model-provider-form.ts',
  ],
}

function planChecks(changes) {
  const plan = select(changes)
  plan.go = [...new Set(plan.go)]
  plan.race = [...new Set(plan.race)]
  const related = new Set(plan.web)
  // This suite scans src/ via fs, outside Vitest's import graph.
  if (plan.web.length) related.add('src/lib/design-tokens.test.ts')
  for (const file of plan.web) {
    if (/\.(test|spec)\.tsx?$/.test(file)) continue
    const tests = ['test.ts', 'test.tsx', 'spec.ts', 'spec.tsx']
      .map(ext => file.replace(/tsx?$/, ext))
      .filter(test => regular('webui/' + test))
    for (const [page, sources] of Object.entries(pageTests)) {
      if (!sources.includes(file.slice('src/'.length))) continue
      const test = `src/${page}.test.tsx`
      if (!regular('webui/' + test)) plan.reasons.push(`映射测试缺失：${test}`)
      tests.push(test)
    }
    if (!tests.length) plan.reasons.push(`未匹配测试：${file}`)
    for (const test of tests) related.add(test)
  }
  plan.related = related
  return plan
}

function commands(plan, packages) {
  const steps = []
  if (plan.race.length) steps.push(['go', 'test', '-race', '-tags=devui', ...packages])
  if (plan.full) return [...steps, ['make', 'ci']]
  if (plan.docs) steps.push(['bun', 'test', 'scripts/docs.test.mjs'])
  if (plan.go.length) {
    steps.push(['gofmt', '-l', ...plan.go],
      ['go', 'vet', '-tags=devui', ...packages], ['go', 'test', '-tags=devui', ...packages])
  }
  if (plan.web.length) {
    const bun = ['bun', 'run', '--cwd', 'webui']
    steps.push([...bun, 'lint:changed'], [...bun, 'typecheck', '--incremental'],
      [...bun, 'vitest', 'related', '--run', '--passWithNoTests=false', ...plan.related])
  }
  return steps
}

function workspace() {
  const untracked = git('ls-files', '--others', '--exclude-standard', '-z').split('\0').filter(Boolean)
  const groups = [
    ['staged', diff('--cached')], ['unstaged', diff()],
    ['untracked', untracked.map(path => ({ path, status: 'A', mode: regular(path) ? '100644' : '120000' }))],
  ]
  return groups.flatMap(([source, entries]) => entries.map(entry => ({ source, ...entry })))
}

function scopeOf(plan) {
  return plan.full ? 'full' : plan.needsSnapshot ? 'incremental' : 'diff-only'
}

function preview() {
  const intent = process.env.INTENT || 'work'
  const format = process.env.FORMAT || 'text'
  if (!['work', 'commit'].includes(intent) || !['text', 'json'].includes(format)) throw new Error('需要 INTENT=work|commit，FORMAT=text|json')
  const changes = workspace()
  const staged = changes.filter(c => c.source === 'staged')
  const stagedOnly = intent === 'commit' && staged.length > 0
  const plan = planChecks(stagedOnly ? staged : changes)
  const blockers = []
  if (intent === 'commit' && !stagedOnly) blockers.push('尚未暂存，先核对并只暂存本次文件；当前为工作区估算')
  if (stagedOnly && plan.needsSnapshot && changes.some(c => c.source !== 'staged' && !ordinaryMarkdown(c.path))) {
    blockers.push('有未暂存或未跟踪的检查输入，请先隔离')
  }
  const files = plan.goTargets
  const deleted = changes.some(c => c.status === 'D' && files.includes(c.path))
  const target = files.every(file => file.endsWith('_test.go')) ? '所在包' : '所在包及反向依赖'
  const packages = [deleted ? './...' : `<${target}，执行时由 go list 解析>`]
  const steps = commands(plan, packages)
  const next = !changes.length ? null : intent === 'commit' ? 'make commit-check' : plan.needsSnapshot ? 'make check-affected' : null
  const reasons = [...new Set(plan.reasons)]
  const advice = intent === 'commit' && changes.length ? '正式检查包含暂存范围的验证，无需先跑 make check-affected；另按需补专项测试' : null
  if (format === 'json') return console.log(JSON.stringify({ intent, changes, basis: stagedOnly ? 'staged' : 'workspace',
    scope: changes.length ? scopeOf(plan) : 'none', reasons, steps, blockers, next, advice, certified: false }))
  if (!changes.length) return console.log('无变更')
  const labels = { staged: '已暂存', unstaged: '未暂存', untracked: '未跟踪' }
  for (const entry of changes) console.log(labels[entry.source], entry.status, JSON.stringify(entry.path))
  if (intent === 'commit') console.log(stagedOnly ? '仅预览暂存范围' : '预览工作区', advice)
  for (const blocker of blockers) console.log('阻断：', blocker)
  if (next) console.log(blockers.length ? '解除阻断后：' : '建议：', next)
  if (plan.full) {
    console.log('全量：make check-workflows、make test-tools、前端 test:coverage、Go make cover 及构建检查')
    for (const reason of reasons) console.log('原因：', JSON.stringify(reason))
  } else if (plan.needsSnapshot) {
    console.log('增量：', [
      plan.docs && '受检文档或示例引用的 Go 测试声明',
      files.length && '普通 Go 包', plan.web.length && '前端测试或已匹配的源码',
    ].filter(Boolean).join('、'))
  } else {
    return console.log('仅文档：提交时只检查暂存差异')
  }
  for (const step of steps) console.log(...step)
  if (!deleted && plan.race.length) console.log('敏感 Go 文件无法定位时改跑全仓 -race')
  else if (!plan.full && files.length) console.log('Go 文件无法定位时改跑 make ci')
}

function check(report, step) {
  const tree = git('write-tree').trim()
  const changes = diff('--cached')
  if (!changes.length) throw new Error('没有暂存变更')
  try { git('diff', '--cached', '--check') } catch {
    throw new Error('暂存差异检查失败，请在本地查看 git diff --cached --check')
  }
  const patch = git('diff', '--cached', '--no-ext-diff', '--no-textconv', '--no-renames', '-U0')
  if (changes.some(({ path, status }) => status !== 'D' && /(^|\/)(\.env(?:\..+)?|[^/]+\.(pem|key|p12))$/i.test(path))
      || /^\+.*(?:-----BEGIN [\w ]*PRIVATE KEY-----|sk-[\w-]{24,}|gh[pousr]_[\w]{30,}|github_pat_[\w]{30,}|AKIA[A-Z0-9]{16})/m.test(patch)) {
    throw new Error('暂存内容疑似包含凭据，请人工核查（不打印原文）')
  }
  const plan = planChecks(changes)
  function verifySnapshot() {
    if (tree !== git('write-tree').trim()) throw new Error('检查期间暂存内容已改变，请重新检查')
    if (!plan.needsSnapshot) return
    const dirty = git('diff', '--name-only', '-z') + git('ls-files', '--others', '--exclude-standard', '-z')
    if (dirty.split('\0').some(path => path && !ordinaryMarkdown(path))) {
      throw new Error('工作区有未暂存或未跟踪的检查输入，请隔离后检查，不能用工作区结果代替暂存版本')
    }
  }
  report.tree = tree
  verifySnapshot()
  execute(plan, report, step)
  verifySnapshot()
  return tree
}

function execute(plan, report, step) {
  let packages = []
  if (plan.goTargets.length) {
    const format = '{{.Dir}}|{{.ImportPath}}|' +
      '{{join .GoFiles " "}} {{join .CgoFiles " "}} {{join .TestGoFiles " "}} {{join .XTestGoFiles " "}}|' +
      '{{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}'
    packages = step('go list', () => affected(plan.goTargets, output('go', 'list', '-tags=devui', '-f', format, './...')))
    if (!packages.length) plan.reasons.push('Go 文件无法定位')
  }
  report.scope = scopeOf(plan)
  if (plan.full || plan.web.length) prepareWeb()
  for (const [cmd, ...args] of commands(plan, packages.length ? packages : ['./...'])) {
    const name = cmd === 'go' && args[1] === '-race' ? 'race' : cmd === 'bun' && args[0] === 'run' ? args[3] : cmd === 'gofmt' ? cmd : `${cmd} ${args[0]}`
    step(name, () => {
      if (cmd !== 'gofmt') return run(report, cmd, args)
      const bad = output(cmd, ...args)
      if (bad) throw new Error(`需要 gofmt：\n${bad}`)
    })
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    const mode = process.argv[2]
    if (mode === '--plan') preview()
    else if (mode === '--affected') {
      const changes = workspace()
      if (!changes.length) console.log('无变更')
      else {
        const plan = planChecks(changes)
        if (!plan.needsSnapshot) console.log('仅普通文档，无受影响测试')
        else {
          withEvidence('check-affected', (report, step) => execute(plan, report, step))
          console.log('工作区检查通过；提交前仍需 make commit-check')
        }
      }
    } else if (!mode) console.log('commit-check OK:', withEvidence('commit-check', check))
    else throw new Error('使用 --plan、--affected 或不传参数执行提交检查')
  } catch (err) {
    if (process.argv[2] === '--plan' && process.env.FORMAT === 'json') {
      console.log(JSON.stringify({ error: '无法生成计划，请检查 Git 工作区和 INTENT=work|commit', certified: false }))
    } else console.error(err.message)
    process.exitCode = 1
  }
}
