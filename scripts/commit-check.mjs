// Local feedback only. Never stage files or infer permission to commit.
import { execFileSync } from 'node:child_process'
import { existsSync, readFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { delimiter, join, relative } from 'node:path'
import { pathToFileURL } from 'node:url'

const output = (cmd, ...args) => execFileSync(cmd, args, {
  encoding: 'utf8', maxBuffer: 32 * 1024 * 1024, stdio: ['ignore', 'pipe', 'inherit'],
})
const git = (...args) => output('git', ...args)
function run(cmd, ...args) {
  console.log('+', cmd, ...args)
  execFileSync(cmd, args, { stdio: 'inherit' })
}

// design-tokens.test.ts reads this file directly from disk.
const docs = path => /\.md$/i.test(path) && path !== '.impeccable.md'
const sensitive = /auth|privacy|stream|credential|token|session|login|secret|encrypt|migrat|sqlite|database|versiondb|(?:^|\/)(?:db|models|middleware|siwc|chatgpt)(?:\/|[_.])/i
const criticalGo = /^(?:bridge\/|providers\/|internal\/planbridge\/|pkg\/compress\/|handler\/(?:chat|log_compress|test\.go$)|service\/(?:before|bridge|chat|log|process|recorder|storage|zerocopy))/

export function select(changes) {
  const plan = { web: [], go: [], race: [], full: false }
  for (const { path, status, mode } of changes) {
    const go = /^\w[\w/-]*\/[\w-]+\.go$/.test(path)
    const risk = sensitive.test(path) || criticalGo.test(path)
    if (risk && path.endsWith('.go')) plan.race.push(path)
    if (mode !== '100644' && mode !== '100755' && status !== 'D') {
      plan.full = true
    } else if (docs(path)) {
      continue
    } else if (!['A', 'M'].includes(status) || risk || path.startsWith('tools/')) {
      plan.full = true
    } else if (go) {
      plan.go.push(path)
    } else if (/^webui\/src\/(routes|components|hooks|lib)\/[\w/-]+(?:\.(?:test|spec))?\.tsx?$/.test(path)
        && !/^webui\/src\/(?:components\/ui\/|lib\/api\.|routes\/layout\.)/.test(path)) {
      plan.web.push(path.slice('webui/'.length))
    } else {
      plan.full = true
    }
  }
  return plan
}

// Include test-only imports. Ignore dependencies outside this module.
export function affected(files, list) {
  const packages = list.trim().split('\n').map(line => {
    const [dir, name, sources, imports] = line.split('|')
    return {
      name, imports: imports.split(' '),
      sources: sources.trim().split(' ').map(file => relative('.', join(dir, file))),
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

function check() {
  const tree = git('write-tree').trim()
  const raw = git('diff', '--cached', '--raw', '--no-renames', '-z').split('\0')
  const changes = []
  for (let i = 0; i < raw.length - 1; i += 2) {
    const [, mode, , , status] = raw[i].split(' ')
    changes.push({ path: raw[i + 1], mode, status })
  }
  if (!changes.length) throw new Error('没有暂存变更')
  try { git('diff', '--cached', '--check') } catch {
    throw new Error('暂存差异检查失败，请在本地查看 git diff --cached --check')
  }
  const patch = git('diff', '--cached', '--no-ext-diff', '--no-textconv', '--no-renames', '-U0')
  if (changes.some(({ path, status }) => status !== 'D' && /(^|\/)(\.env(?:\..+)?|[^/]+\.(pem|key|p12))$/i.test(path))
      || /^\+.*(?:-----BEGIN [\w ]*PRIVATE KEY-----|sk-[\w-]{24,}|gh[pousr]_[\w]{30,}|github_pat_[\w]{30,}|AKIA[A-Z0-9]{16})/m.test(patch)) {
    throw new Error('暂存内容疑似包含凭据，请人工核查（不打印原文）')
  }
  const plan = select(changes)
  const code = plan.full || plan.go.length || plan.web.length
  function verifySnapshot() {
    if (tree !== git('write-tree').trim()) throw new Error('检查期间暂存内容已改变，请重新检查')
    if (!code) return
    const dirty = git('diff', '--name-only', '-z') + git('ls-files', '--others', '--exclude-standard', '-z')
    if (dirty.split('\0').some(path => path && !docs(path))) {
      throw new Error('工作区有未暂存代码，请隔离后检查，不能用工作区结果代替暂存版本')
    }
  }
  verifySnapshot()
  let packages = []
  if (plan.race.length || (!plan.full && plan.go.length)) {
    const format = '{{.Dir}}|{{.ImportPath}}|' +
      '{{join .GoFiles " "}} {{join .CgoFiles " "}} {{join .TestGoFiles " "}} {{join .XTestGoFiles " "}}|' +
      '{{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}'
    const files = plan.race.length ? plan.race : plan.go
    packages = affected(files, output('go', 'list', '-tags=devui', '-f', format, './...'))
    if (!packages.length) plan.full = true
  }
  // Explicitly include sibling tests: static import tracing misses file reads and mocks.
  const related = new Set(plan.web)
  // This suite scans src/ via fs, outside Vitest's import graph.
  if (plan.web.length) related.add('src/lib/design-tokens.test.ts')
  for (const file of plan.web) {
    if (/\.(test|spec)\.tsx?$/.test(file)) continue
    const tests = ['test.ts', 'test.tsx', 'spec.ts', 'spec.tsx']
      .map(ext => file.replace(/tsx?$/, ext))
      .filter(test => existsSync('webui/' + test))
    if (!tests.length) plan.full = true
    for (const test of tests) related.add(test)
  }
  if (plan.full || plan.web.length) prepareWeb()
  if (plan.race.length) {
    // A deleted package or an excluded file cannot be mapped to the current graph.
    run('go', 'test', '-race', '-tags=devui', ...(packages.length ? packages : ['./...']))
  }
  if (plan.full) {
    run('make', 'ci')
  } else {
    if (plan.go.length) {
      const bad = output('gofmt', '-l', ...plan.go)
      if (bad) throw new Error(`需要 gofmt：\n${bad}`)
      run('go', 'vet', '-tags=devui', ...packages)
      run('go', 'test', '-tags=devui', ...packages)
    }
    if (plan.web.length) {
      run('bun', 'run', '--cwd', 'webui', 'lint:changed')
      run('bun', 'run', '--cwd', 'webui', 'typecheck', '--incremental')
      run('bun', 'run', '--cwd', 'webui', 'vitest', 'related', '--run', '--passWithNoTests=false', ...related)
    }
  }
  verifySnapshot()
  console.log('commit-check OK:', tree)
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  try { check() } catch (err) {
    console.error(err.message)
    process.exitCode = 1
  }
}
