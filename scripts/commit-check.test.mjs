import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { delimiter, dirname, join, win32 } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { affected, select } from './commit-check.mjs'
import { checkedDocs } from './checked-docs.mjs'

const change = (path, status = 'M') => ({ path, status, mode: '100644' })
const protectedServices = ['routes.go', 'selfheal.go', 'discovery.go']

test('ordinary code stays incremental; shared entry points, unknowns and deletions go full', () => {
  const plan = select([change('docs/a b.md'), change('webui/src/routes/logs.tsx'), change('balancers/breaker.go')])
  assert.equal(plan.full, false)
  assert.deepEqual(plan.web, ['src/routes/logs.tsx'])
  assert.deepEqual(plan.go, ['balancers/breaker.go'])
  for (const file of ['go.sum', 'webui/bun.lock', 'webui/bunfig.toml', 'scripts/ci.sh', 'webui/src/test/setup.ts',
    'webui/src/components/ui/button.tsx', 'webui/src/lib/api.ts', 'webui/src/lib/api/request.ts',
    'webui/src/lib/api/logs.test.ts', 'webui/src/lib/api/nested/example.ts', 'webui/src/lib/api/README.md',
    'webui/src/index.css', '.impeccable.md', 'unknown']) {
    assert.equal(select([change(file)]).full, true, file)
  }
  assert.equal(select([change('balancers/breaker.go', 'D')]).full, true)
  assert.equal(select([change('webui/src/lib/api-client.ts')]).full, false)
})

test('protected Go sources and their tests require both full and race checks', () => {
  const services = protectedServices.flatMap(file => ['service/' + file, 'service/' + file.replace('.go', '_test.go')])
  for (const file of [...services, 'handler/auth.go', 'handler/test.go', 'service/stream.go', 'handler/chat.go',
    'service/chat.go', 'service/process.go', 'service/storage.go', 'pkg/compress/io.go', 'bridge/forward.go',
    'providers/example.go', 'internal/planbridge/adapt.go', 'models/log.go']) {
    for (const status of ['A', 'M', 'D']) {
      const risk = select([change(file, status)])
      assert.equal(risk.full, true, file)
      assert.deepEqual(risk.race, [file], `${status} ${file}`)
    }
  }
})

test('Go includes reverse dependencies, not unrelated packages or consumers of test-only edits', () => {
  const list = 'a b|a|a.go a_test.go|fmt\nb|b|b.go|a\nc|c|c.go|b\nd|d|d.go|fmt'
  assert.deepEqual(affected(['a b/a.go'], list), ['a', 'b', 'c'])
  assert.deepEqual(affected(['a b/a_test.go'], list), ['a'])
  assert.deepEqual(affected(['a b/a.go', 'a b/ignored.go'], list), [])
})

test('Win32 go list paths match Git paths across CRLF records', () => {
  const list = 'C:\\work dir\\app\\a|a|a.go a_test.go|fmt\r\nC:\\work dir\\app\\b|b|b.go|a\r\n'
  const packages = file => affected([file], list, 'C:\\work dir\\app', win32)
  assert.deepEqual(packages('a/a.go'), ['a', 'b'])
  assert.deepEqual(packages('a/a_test.go'), ['a'])
  assert.deepEqual(packages('a/ignored.go'), [])
})

const script = new URL('./commit-check.mjs', import.meta.url)

function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), 'commit-check-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const cwd = join(root, 'repo')
  mkdirSync(cwd)
  const env = { ...process.env, HOME: root, PATH: root + delimiter + process.env.PATH }
  for (const key of Object.keys(env)) if (/^(GIT_|MAKEFLAGS|MAKELEVEL|MFLAGS)/.test(key)) delete env[key]
  const options = { cwd, env, encoding: 'utf8' }
  const git = (...args) => execFileSync('git', args, options)
  const check = (...args) => spawnSync(process.execPath, [fileURLToPath(script), ...args], options)
  const write = (file, text = 'fixture\n') => {
    mkdirSync(dirname(join(cwd, file)), { recursive: true })
    writeFileSync(join(cwd, file), text)
  }
  const tool = (name, body) => {
    const file = join(root, name)
    mkdirSync(dirname(file), { recursive: true })
    writeFileSync(file, `#!/bin/sh\n${body}\n`, { mode: 0o755 })
  }
  const web = (bin = 'bun') => {
    write('webui/package.json', '{"packageManager":"bun@1.5.0"}')
    env.TEST_BUN = process.execPath
    tool(bin, `case "$1" in
      --version) echo 1.5.0 ;;
      run) exit 0 ;;
      *) exec "$TEST_BUN" "$@" ;;
    esac`)
  }
  const commit = () => git('-c', 'user.name=test', '-c', 'user.email=test@localhost', 'commit', '-qm', 'fixture')
  git('init', '-q')
  return { cwd, env, git, check, write, tool, web, commit, options }
}

test('local CI overlaps independent checks and requires both before building', t => {
  const { cwd, options, tool } = fixture(t)
  const ci = fileURLToPath(new URL('./ci.sh', script))
  tool('bun', `await_file() {
    for delay in 0.01 0.02 0.04 0.08 0.16 0.32 0.64; do test -f "$1" && return; sleep "$delay"; done
    exit 9
  }
  case "$4" in
    test:coverage) touch testing; await_file bundle; exit "$WEB_STATUS" ;;
    build) await_file testing; touch bundle ;;
  esac`)
  tool('make', 'if [ "$1" = cover ]; then test -f vetted || exit 9; exit "$GO_STATUS"; fi')
  tool('go', 'case "$1" in vet) test -f bundle && touch vetted ;; build) touch binary ;; esac')
  for (const [WEB_STATUS, GO_STATUS] of [['0', '0'], ['7', '0'], ['0', '8']]) {
    for (const file of ['testing', 'bundle', 'vetted', 'binary']) rmSync(join(cwd, file), { force: true })
    const run = spawnSync('bash', [ci], { ...options, timeout: 5000, env: { ...options.env, WEB_STATUS, GO_STATUS } })
    assert.ifError(run.error)
    const ok = WEB_STATUS === '0' && GO_STATUS === '0'
    assert.equal(run.status === 0, ok, run.stderr)
    assert.equal(existsSync(join(cwd, 'binary')), ok)
    const rows = readFileSync(join(cwd, '.artifacts/checks.jsonl'), 'utf8').trim().split('\n').map(JSON.parse)
    assert.equal(rows.find(row => row.check === 'web-tests')?.exit, Number(WEB_STATUS))
    assert.equal(rows.find(row => row.check === 'go-tests')?.exit, Number(GO_STATUS))
    assert.equal(rows[1].check, 'workflows')
    assert.equal(rows.length, ok ? 9 : 8)
  }
})

test('workflow validation failures stop CI before tests or builds', t => {
  const { cwd, options, tool } = fixture(t)
  tool('make', 'if [ "$1" = check-workflows ]; then exit 7; fi')
  tool('bun', 'exit 9')
  const result = spawnSync('bash', [fileURLToPath(new URL('./ci.sh', script))], { ...options, timeout: 5000 })
  assert.equal(result.status, 7)
  const rows = readFileSync(join(cwd, '.artifacts/checks.jsonl'), 'utf8').trim().split('\n').map(JSON.parse)
  assert.deepEqual(rows.map(row => [row.check, row.exit]), [['format', 0], ['workflows', 7]])
})

test('import without process.argv[1] does not start a check', t => {
  const { options } = fixture(t)
  const result = spawnSync(process.execPath, ['--input-type=module', '-e', `await import('${script.href}')`], options)
  assert.equal(result.status, 0, result.stderr)
  assert.equal(result.stdout, '')
})

function makeFixture(t) {
  const repo = fixture(t)
  for (const file of ['makefile', 'scripts/commit-check.mjs', 'scripts/checked-docs.mjs']) {
    repo.write(file, readFileSync(new URL('../' + file, script)))
  }
  repo.git('add', 'makefile', 'scripts')
  repo.commit()
  const make = target => spawnSync('make', [target], repo.options)
  const preview = () => {
    const result = make('check-plan')
    assert.equal(result.status, 0, result.stderr)
    assert.doesNotMatch(result.stdout + result.stderr, /private-text|commit-check OK/)
    return result.stdout
  }
  return { ...repo, make, preview }
}

for (const target of ['dev', 'preview']) {
  for (const scenario of ['default paths', 'inherited paths', 'Vite failure']) {
    test(`make ${target} isolates quota and database paths: ${scenario}`, t => {
      const { cwd, env, write, tool } = fixture(t)
      for (const file of ['makefile', 'scripts/dev.sh']) write(file, readFileSync(new URL('../' + file, script)))
      mkdirSync(join(cwd, 'webui'))
      write('db/quota.config.json', 'default fixture')
      const dev = join(cwd, '.artifacts')
      const devQuota = join(dev, 'dev-quota.json')
      if (scenario !== 'default paths') write('.artifacts/dev-quota.json', 'existing dev data')
      tool('go', 'cp "$HOME/api" "$4"')
      tool('api', `printf '%s\\n' "$0" "$LLMIO_DB_PATH" "$LLMIO_QUOTA_CONFIG" > api.paths
exec sleep 5`)
      tool('bun', `printf '%s\\n' "$LLMIO_DB_PATH" "$LLMIO_QUOTA_CONFIG" > ../vite.paths
while [ ! -s ../api.paths ]; do sleep 0.01; done
exit "$VITE_STATUS"`)

      const fail = scenario === 'Vite failure'
      const child = { HOME: env.HOME, PATH: env.PATH, VITE_STATUS: fail ? '7' : '0' }
      if (scenario !== 'default paths') {
        child.LLMIO_DB_PATH = join(cwd, 'private-db')
        child.LLMIO_QUOTA_CONFIG = join(cwd, 'private-quota')
      }
      const result = spawnSync('make', [target], { cwd, env: child, encoding: 'utf8', timeout: 10000 })
      assert.ifError(result.error)
      if (fail) assert.ok(result.status > 0)
      else assert.equal(result.status, 0, result.stderr)
      assert.doesNotMatch(result.stdout + result.stderr, /private-quota|private-db/)

      const [binary, db, quota] = readFileSync(join(cwd, 'api.paths'), 'utf8').split('\n')
      const tmp = dirname(join(cwd, binary))
      assert.equal(dirname(tmp), dev)
      assert.equal(db, target === 'dev' ? join(dev, 'dev.db') : join(tmp, 'preview.db'))
      assert.equal(quota, target === 'dev' ? devQuota : join(tmp, 'preview-quota.json'))
      assert.equal(readFileSync(join(cwd, 'vite.paths'), 'utf8'), `${db}\n${quota}\n`)
      assert.equal(existsSync(tmp), false)
      if (scenario === 'default paths') assert.equal(existsSync(devQuota), false)
      else assert.equal(readFileSync(devQuota, 'utf8'), 'existing dev data')
    })
  }
}

const toolTests = ['scripts/commit-check.test.mjs', 'scripts/docs.test.mjs',
  'tools/privacy/test_evaluate.py', 'e2e/test_run_matrix.py']

for (const file of toolTests) {
  test(`test-tools requires ${file} and propagates its failure`, t => {
    const { write, make } = makeFixture(t)
    const python = body => `import unittest\nclass Example(unittest.TestCase):\n    def test_example(self): ${body}\n`
    const pass = path => write(path, path.endsWith('.py') ? python('self.assertTrue(True)') : 'export {}')
    for (const other of toolTests) if (other !== file) pass(other)
    const missing = make('test-tools')
    assert.notEqual(missing.status, 0)
    assert.ok((missing.stdout + missing.stderr).includes(file), file)
    write(file, file.endsWith('.py') ? python('self.fail("python fixture")') : 'throw Error("bun fixture")')
    const failed = make('test-tools')
    assert.notEqual(failed.status, 0)
    assert.match(failed.stdout + failed.stderr, file.endsWith('.py') ? /python fixture/ : /bun fixture/)
    pass(file)
    const ok = make('test-tools')
    assert.equal(ok.status, 0, ok.stderr)
  })
}

test('full checks reject unstaged and untracked documentation inputs before running CI', t => {
  const { cwd, write, web, git, commit, check } = fixture(t)
  web()
  write('makefile', 'ci:\n\t@echo ok\n')
  write('README.md')
  git('add', 'webui', 'makefile', 'README.md')
  commit()
  write('go.sum')
  git('add', 'go.sum')
  write('docs/notes.md')
  assert.match(check().stdout, /\+ make ci/)
  for (const file of ['README.md', 'wiki/Development.md', 'balancers/extra_test.go']) {
    write(file, 'private-text\n')
    const result = check()
    assert.notEqual(result.status, 0, file)
    assert.match(result.stderr, /未暂存/)
    assert.doesNotMatch(result.stdout + result.stderr, /private-text|\+ make ci|commit-check OK/)
    if (file === 'README.md') write(file)
    else rmSync(join(cwd, file))
  }
})

test('checked docs run only the documentation suite and require the staged Go declarations', t => {
  const { write, git, commit, check, preview, tool } = makeFixture(t)
  const doc = 'wiki/Development.md'
  const go = 'balancers/example_test.go'
  const declaration = 'func TestExample(t *testing.T) {}\n'
  for (const file of checkedDocs) write(file)
  write('scripts/docs.test.mjs', readFileSync(new URL('./docs.test.mjs', script)))
  write(go, declaration)
  git('add', ...checkedDocs, 'scripts', 'balancers')
  commit()
  write(doc, "go test ./balancers -run '^TestExample$'\n")
  git('add', doc)
  write('notes.md')
  const plan = preview()
  assert.match(plan, /bun test scripts\/docs\.test\.mjs/)
  assert.doesNotMatch(plan, /make ci|go test|bun run/)
  const ok = check()
  assert.equal(ok.status, 0, ok.stderr)
  assert.match(ok.stdout, /\+ bun test scripts\/docs\.test\.mjs/)
  assert.match(ok.stdout, /commit-check OK/)
  write(go, 'func TestRenamed(t *testing.T) {}\n')
  const dirty = check()
  assert.notEqual(dirty.status, 0)
  assert.match(dirty.stderr, /未暂存/)
  assert.doesNotMatch(dirty.stdout, /\+ bun test|commit-check OK/)
  write(go, declaration)
  commit()
  tool('go', 'if [ "$1" = list ]; then echo "balancers|balancers|example_test.go|fmt"; fi')
  tool('gofmt', 'exit 0')
  write(go, 'func TestRenamed(t *testing.T) {}\n')
  git('add', go)
  const changed = check()
  assert.notEqual(changed.status, 0)
  assert.match(changed.stdout + changed.stderr, /Missing TestExample in balancers/)
  assert.doesNotMatch(changed.stdout, /commit-check OK/)
  write(doc, "go test ./balancers -run '^TestRenamed$'\n")
  assert.match(check().stderr, /未暂存/)
  git('add', doc)
  const both = check()
  assert.equal(both.status, 0, both.stderr)
  assert.equal(both.stdout.match(/\+ bun test scripts\/docs\.test\.mjs/g)?.length, 1)
  assert.match(both.stdout, /go test -tags=devui balancers/)
})

test('check-plan previews staged, unstaged and new files without checks, contents or index writes', t => {
  const { env, cwd, git, write, preview: plan } = makeFixture(t)
  assert.match(plan(), /无变更/)
  write('docs/a b.md', 'private-text   \n')
  git('add', 'docs')
  assert.match(plan(), /仅文档/)
  write('docs/a b.md', 'changed\n')
  write('balancers/breaker.go', 'private-text\n')
  write('webui/src/routes/example.test.ts')
  const index = () => readFileSync(join(cwd, '.git/index'))
  const before = index()
  const trace = join(env.HOME, 'trace')
  env.GIT_TRACE = trace
  const mixed = plan()
  assert.deepEqual(index(), before)
  assert.doesNotMatch(readFileSync(trace, 'utf8'), /write-tree|--check|-U0|update-index/)
  assert.match(mixed, /已暂存.*docs\/a b.md/)
  assert.match(mixed, /未暂存.*docs\/a b.md/)
  assert.match(mixed, /未跟踪.*balancers\/breaker.go/)
  assert.match(mixed, /增量/)
  assert.match(mixed, /go vet/)
  assert.match(mixed, /go test.*反向依赖/)
  assert.match(mixed, /lint:changed/)
  assert.match(mixed, /typecheck --incremental/)
  assert.match(mixed, /vitest related.*design-tokens.test.ts/)
  write('handler/chat.go', 'private-text\n')
  const risky = plan()
  assert.match(risky, /全量/)
  assert.match(risky, /高风险.*handler\/chat.go/)
  assert.match(risky, /go test -race/)
  assert.match(risky, /make ci/)
  assert.match(risky, /test-tools.*test:coverage.*make cover/)
  assert.doesNotMatch(risky, /vitest related/)
  git('add', 'handler')
  rmSync(join(cwd, 'handler/chat.go'))
  assert.match(plan(), /go test -race.*\.\/\.\.\./)
})

test('working tree formatting skips deleted Go files but includes untracked files', t => {
  const { cwd, git, write, commit, make, tool } = makeFixture(t)
  write('old.go')
  git('add', 'old.go')
  commit()
  rmSync(join(cwd, 'old.go'))
  write('new file.go')
  tool('gofmt', 'test "$#" = 2 && test "$2" = "new file.go"')
  assert.equal(make('fmt-check').status, 0)
  tool('gofmt', 'echo "new file.go"')
  assert.notEqual(make('fmt-check').status, 0)
})

test('check-affected runs the working tree without staging or certifying it', t => {
  const { cwd, git, write, tool, web, commit, make } = makeFixture(t)
  const check = () => make('check-affected')
  assert.match(check().stdout, /无变更/)
  web()
  write('a/a.go')
  write('b/b.go')
  git('add', 'a', 'b', 'webui')
  commit()
  write('a/a.go', 'staged')
  git('add', 'a')
  write('a/a.go', 'working')
  write('b/b.go', 'unstaged')
  write('webui/src/routes/demo.test.ts')
  tool('go', 'if [ "$1" = list ]; then echo "a|a|a.go|fmt"; echo "b|b|b.go|fmt"; fi')
  tool('gofmt', 'test "$(cat a/a.go)" = working')
  const index = () => readFileSync(join(cwd, '.git/index'))
  const before = index()
  const result = check()
  assert.equal(result.status, 0, result.stderr)
  assert.match(result.stdout, /go test -tags=devui a b/)
  assert.match(result.stdout, /vitest related.*demo.test.ts/)
  assert.doesNotMatch(result.stdout, /commit-check OK/)
  assert.deepEqual(index(), before)
  tool('gofmt', 'echo b/b.go')
  assert.notEqual(check().status, 0)
  write('handler/chat.go')
  write('makefile', readFileSync(new URL('../makefile', script), 'utf8').replace('bash scripts/ci.sh', 'exit 7'))
  const failed = check()
  assert.match(failed.stdout, /go test -race -tags=devui \.\/\.\.\.\n\+ make ci/)
  assert.notEqual(failed.status, 0)
  assert.deepEqual(index(), before)
})

test('split components and fixtures select their consumers, not the entire directory', t => {
  const { cwd, web, write, git, commit, check, preview } = makeFixture(t)
  const routes = 'webui/src/routes/'
  const consumers = {
    'model-providers/use-associations.ts': ['model-providers'],
    'config/ConfigRow.tsx': ['config'],
    'home/HomeEmpty.tsx': ['home'],
    'analytics-test-fixtures.tsx': ['analytics', 'analytics-views'],
    'logs-test-fixtures.tsx': ['compare', 'logs'],
    'analytics-filters.tsx': ['analytics'],
    'model-autofill-card.tsx': ['config'],
    'providers/provider-models-dialog.tsx': ['providers'],
    'model-providers/association-list.tsx': ['model-providers'],
    'model-providers/model-dialogs.tsx': ['model-providers', 'model-providers/model-discovery-dialog'],
    'model-providers/model-provider-form-dialog.tsx': ['model-providers', 'model-providers/model-provider-form.regression'],
    'quota-card.tsx': ['quota', 'quota-card'],
    'quota-settings.tsx': ['quota'],
  }
  function assertPages(output, expected, file) {
    const related = output.split('vitest related').at(-1)
    const tests = related.match(/src\/routes\/\S+\.test\.tsx/g) ?? []
    assert.deepEqual(tests.sort(), [...expected].map(page => `src/routes/${page}.test.tsx`).sort(), file)
  }
  const pages = new Set(Object.values(consumers).flat())
  for (const page of pages) write(routes + page + '.test.tsx')
  write('webui/src/components/opencode-config-dialog.test.tsx')
  web()
  git('add', 'webui')
  commit()
  for (const [file, expected] of Object.entries(consumers)) {
    write(routes + file)
    assertPages(preview(), expected, file)
    rmSync(join(cwd, routes, file))
  }
  for (const file of Object.keys(consumers)) write(routes + file)
  write('webui/src/components/opencode-local-merge.tsx')
  const planned = preview()
  assert.match(planned, /增量/)
  git('add', 'webui')
  const actual = check()
  assert.equal(actual.status, 0, actual.stderr)
  for (const out of [planned, actual.stdout]) {
    assert.doesNotMatch(out, /make ci/)
    assertPages(out, pages)
    assert.match(out, /vitest related.*opencode-config-dialog.test.tsx/)
    assert.match(out, /vitest related.*design-tokens.test.ts/)
  }
  write(routes + 'providers/unknown.tsx')
  assert.match(preview(), /未匹配测试.*unknown.tsx/)
  assert.match(check().stderr, /未暂存/)
  rmSync(join(cwd, routes, 'providers/unknown.tsx'))
  rmSync(join(cwd, routes, 'quota.test.tsx'))
  assert.match(preview(), /映射测试缺失.*quota.test.tsx/)
  write(routes + 'quota.test.tsx')
  write(routes + 'privacy.tsx')
  write(routes + 'privacy.test.tsx')
  assert.match(preview(), /高风险.*privacy.tsx/)
})

test('a shared API with sibling tests still runs CI; protected services add targeted race first', t => {
  const { write, git, tool, web, commit, check } = fixture(t)
  web()
  write('makefile', 'ci:\n\t@echo ok\n')
  write('webui/src/lib/api/request.test.ts')
  git('add', 'webui', 'makefile')
  commit()
  write('webui/src/lib/api/request.ts')
  git('add', 'webui')
  const api = check()
  assert.equal(api.status, 0, api.stderr)
  assert.match(api.stdout, /\+ make ci/)
  assert.doesNotMatch(api.stdout, /vitest related|go test -race/)
  commit()
  tool('go', `if [ "$1" = list ]; then echo "service|service|${protectedServices.join(' ')}|fmt"; echo "handler|handler|api.go|service"; fi`)
  for (const file of protectedServices) write('service/' + file)
  git('add', 'service')
  const services = check()
  assert.equal(services.status, 0, services.stderr)
  assert.match(services.stdout, /go test -race -tags=devui service handler\n\+ make ci/)
})

test('Go checks keep formatting, reverse dependencies, race fallback and snapshot guards', t => {
  const { write, git, tool, web, check } = fixture(t)
  tool('go', 'if [ "$1" = list ]; then echo "a|a|a.go|fmt"; echo "b|b|b.go|a"; fi')
  write('a/a.go')
  git('add', 'a')
  tool('gofmt', 'echo a/a.go')
  assert.match(check().stderr, /需要 gofmt/)
  tool('gofmt', 'exit 0')
  const ok = check()
  assert.equal(ok.status, 0, ok.stderr)
  assert.match(ok.stdout, /go vet -tags=devui a b\n\+ go test -tags=devui a b/)
  web()
  write('handler/chat.go')
  write('makefile', 'ci:\n\t@echo changed >> a/a.go\n')
  git('add', 'webui', 'handler', 'makefile')
  const changed = check()
  assert.match(changed.stdout, /go test -race -tags=devui \.\/\.\.\.\n\+ make ci/)
  assert.notEqual(changed.status, 0)
  assert.match(changed.stderr, /未暂存/)
  assert.doesNotMatch(changed.stdout, /commit-check OK/)
})

test('staged checks do not modify the index or print credentials; full fallback failures block', t => {
  const { write, web: setupWeb, git, check, commit } = fixture(t)
  assert.notEqual(check().status, 0)
  const file = 'doc with spaces.md'
  write(file, 'ok\n')
  git('add', file)
  const tree = git('write-tree')
  write('other.go', 'not staged')
  assert.equal(check().status, 0)
  assert.equal(git('write-tree'), tree)
  const secret = 'sk-' + 'x'.repeat(32)
  write(file, secret + '\n')
  git('add', file)
  const blocked = check()
  assert.notEqual(blocked.status, 0)
  assert.ok(!(blocked.stdout + blocked.stderr).includes(secret))
  write(file, 'ok\n')
  git('add', file, 'other.go')
  write('other.go', 'different')
  assert.match(check().stderr, /未暂存/)
  git('add', 'other.go')
  write('.impeccable.md', 'snapshot\n')
  git('add', '.impeccable.md')
  write('.impeccable.md', 'different\n')
  assert.match(check().stderr, /未暂存/)
  git('add', '.impeccable.md')
  const result = check()
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /package\.json/)

  setupWeb()
  write('makefile', 'ci:\n\t@exit 1\n')
  git('add', 'webui', 'makefile')
  const failed = check()
  assert.match(failed.stdout, /\+ make ci/)
  assert.notEqual(failed.status, 0)
  assert.doesNotMatch(failed.stdout, /commit-check OK/)
  write('makefile', 'ci:\n\t@echo ok\n')
  git('add', 'makefile')
  assert.equal(check().status, 0)

  commit()
  write('webui/src/routes/example.ts', 'export const value = 1\n')
  git('add', 'webui')
  assert.match(check().stdout, /\+ make ci/)
  write('webui/src/routes/example.test.ts')
  git('add', 'webui')
  const web = check()
  assert.equal(web.status, 0)
  assert.match(web.stdout, /\+ bun run --cwd webui lint:changed/)
  assert.match(web.stdout, /\+ bun run --cwd webui typecheck --incremental/)
  assert.match(web.stdout, /vitest related --run --passWithNoTests=false .*example\.test\.ts/)
  assert.match(web.stdout, /vitest related .*src\/lib\/design-tokens\.test\.ts/)
  assert.doesNotMatch(web.stdout, /\+ make ci/)
})

test('Bun lookup falls back to $HOME/.bun/bin and rejects version drift', t => {
  const { env, git, check, write, commit, tool, web } = fixture(t)
  const bun = '.bun/bin/bun'
  web(bun)

  env.PATH = (env.PATH || '').split(delimiter)
    .filter(dir => dir && !existsSync(join(dir, 'bun')) && !existsSync(join(dir, 'bun.exe')))
    .join(delimiter)
  write('webui/src/routes/example.ts', 'export const value = 1\n')
  write('webui/src/routes/example.test.ts')
  git('add', 'webui')
  commit()
  write('webui/src/routes/example.ts', 'export const value = 2\n')
  git('add', 'webui/src/routes/example.ts')
  const ok = check()
  assert.equal(ok.status, 0, ok.stderr)
  assert.match(ok.stdout, /\+ bun run --cwd webui lint:changed/)
  tool(bun, 'echo 0.0.0')
  const mismatch = check()
  assert.notEqual(mismatch.status, 0)
  assert.match(mismatch.stderr, /需要 bun@1\.5\.0/)
})
