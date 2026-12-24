import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { delimiter, join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { affected, select } from './commit-check.mjs'

const change = (path, status = 'M') => ({ path, status, mode: '100644' })

test('Markdown, mixed code, unknown, deletion, protected paths', () => {
  const plan = select([change('docs/a b.md'), change('webui/src/routes/logs.tsx'), change('balancers/breaker.go')])
  assert.equal(plan.full, false)
  assert.deepEqual(plan.web, ['src/routes/logs.tsx'])
  assert.deepEqual(plan.go, ['balancers/breaker.go'])
  for (const file of ['go.sum', 'webui/bun.lock', 'webui/bunfig.toml', 'scripts/ci.sh', 'webui/src/test/setup.ts',
    'webui/src/components/ui/button.tsx', 'webui/src/lib/api.ts', 'webui/src/index.css', '.impeccable.md', 'unknown']) {
    assert.equal(select([change(file)]).full, true, file)
  }
  assert.equal(select([change('balancers/breaker.go', 'D')]).full, true)
  for (const file of ['handler/auth.go', 'handler/test.go', 'service/stream.go', 'handler/chat.go', 'service/chat.go',
    'service/process.go', 'service/storage.go', 'pkg/compress/io.go', 'bridge/forward.go',
    'providers/example.go', 'internal/planbridge/adapt.go', 'models/log.go']) {
    for (const status of ['M', 'D']) {
      const risk = select([change(file, status)])
      assert.equal(risk.full, true, file)
      assert.deepEqual(risk.race, [file])
    }
  }
})

test('Go includes reverse dependencies, not unrelated packages or consumers of test-only edits', () => {
  const list = 'a b|a|a.go a_test.go|fmt\nb|b|b.go|a\nc|c|c.go|b\nd|d|d.go|fmt'
  assert.deepEqual(affected(['a b/a.go'], list), ['a', 'b', 'c'])
  assert.deepEqual(affected(['a b/a_test.go'], list), ['a'])
  assert.deepEqual(affected(['a b/a.go', 'a b/ignored.go'], list), [])
})

test('staged checks do not modify the index or print credentials; full fallback failures block', t => {
  const cwd = mkdtempSync(join(tmpdir(), 'commit-check-'))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  const env = { ...process.env }
  for (const key of Object.keys(env)) if (key.startsWith('GIT_')) delete env[key]
  const git = (...args) => execFileSync('git', args, { cwd, env, encoding: 'utf8' })
  const script = fileURLToPath(new URL('./commit-check.mjs', import.meta.url))
  const check = () => spawnSync(process.execPath, [script], { cwd, env, encoding: 'utf8' })
  git('init', '-q')
  assert.notEqual(check().status, 0)
  const file = 'doc with spaces.md'
  writeFileSync(join(cwd, file), 'ok\n')
  git('add', file)
  const tree = git('write-tree')
  writeFileSync(join(cwd, 'other.go'), 'not staged')
  assert.equal(check().status, 0)
  assert.equal(git('write-tree'), tree)
  const secret = 'sk-' + 'x'.repeat(32)
  writeFileSync(join(cwd, file), secret + '\n')
  git('add', file)
  const blocked = check()
  assert.notEqual(blocked.status, 0)
  assert.ok(!(blocked.stdout + blocked.stderr).includes(secret))
  writeFileSync(join(cwd, file), 'ok\n')
  git('add', file, 'other.go')
  writeFileSync(join(cwd, 'other.go'), 'different')
  assert.match(check().stderr, /未暂存/)
  git('add', 'other.go')
  writeFileSync(join(cwd, '.impeccable.md'), 'snapshot\n')
  git('add', '.impeccable.md')
  writeFileSync(join(cwd, '.impeccable.md'), 'different\n')
  assert.match(check().stderr, /未暂存/)
  git('add', '.impeccable.md')
  const result = check()
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /package\.json/)

  mkdirSync(join(cwd, 'webui'))
  writeFileSync(join(cwd, 'webui/package.json'), '{"packageManager":"bun@1.5.0"}')
  writeFileSync(join(cwd, 'bun'), '#!/bin/sh\nif [ "$1" = "--version" ]; then echo 1.5.0; fi\n', { mode: 0o755 })
  env.PATH = `${cwd}:${env.PATH}`
  writeFileSync(join(cwd, 'makefile'), 'ci:\n\t@exit 1\n')
  git('add', 'webui', 'bun', 'makefile')
  const failed = check()
  assert.match(failed.stdout, /\+ make ci/)
  assert.notEqual(failed.status, 0)
  assert.doesNotMatch(failed.stdout, /commit-check OK/)
  writeFileSync(join(cwd, 'makefile'), 'ci:\n\t@echo ok\n')
  git('add', 'makefile')
  assert.equal(check().status, 0)

  git('-c', 'user.name=test', '-c', 'user.email=test@localhost', 'commit', '-qm', 'fixture')
  mkdirSync(join(cwd, 'webui/src/routes'), { recursive: true })
  writeFileSync(join(cwd, 'webui/src/routes/example.ts'), 'export const value = 1\n')
  git('add', 'webui')
  assert.match(check().stdout, /\+ make ci/)
  writeFileSync(join(cwd, 'webui/src/routes/example.test.ts'), '// test\n')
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
  const cwd = mkdtempSync(join(tmpdir(), 'commit-check-bun-'))
  const home = mkdtempSync(join(tmpdir(), 'commit-check-home-'))
  t.after(() => {
    rmSync(cwd, { recursive: true, force: true })
    rmSync(home, { recursive: true, force: true })
  })
  const env = { ...process.env }
  for (const key of Object.keys(env)) if (key.startsWith('GIT_')) delete env[key]
  const bin = join(home, '.bun', 'bin')
  mkdirSync(bin, { recursive: true })
  const bun = join(bin, 'bun')
  const writeBun = body => writeFileSync(bun, `#!/bin/sh\n${body}\n`, { mode: 0o755 })
  writeBun('if [ "$1" = "--version" ]; then echo 1.5.0; fi')
  env.HOME = home
  env.PATH = (env.PATH || '').split(delimiter)
    .filter(dir => dir && !existsSync(join(dir, 'bun')) && !existsSync(join(dir, 'bun.exe')))
    .join(delimiter)
  const git = (...args) => execFileSync('git', args, { cwd, env, encoding: 'utf8' })
  const script = fileURLToPath(new URL('./commit-check.mjs', import.meta.url))
  const check = () => spawnSync(process.execPath, [script], { cwd, env, encoding: 'utf8' })
  mkdirSync(join(cwd, 'webui/src/routes'), { recursive: true })
  writeFileSync(join(cwd, 'webui/package.json'), '{"packageManager":"bun@1.5.0"}')
  writeFileSync(join(cwd, 'webui/src/routes/example.ts'), 'export const value = 1\n')
  writeFileSync(join(cwd, 'webui/src/routes/example.test.ts'), '// test\n')
  git('init', '-q')
  git('add', 'webui')
  git('-c', 'user.name=test', '-c', 'user.email=test@localhost', 'commit', '-qm', 'fixture')
  writeFileSync(join(cwd, 'webui/src/routes/example.ts'), 'export const value = 2\n')
  git('add', 'webui/src/routes/example.ts')
  const ok = check()
  assert.equal(ok.status, 0, ok.stderr)
  assert.match(ok.stdout, /\+ bun run --cwd webui lint:changed/)
  writeBun('echo 0.0.0')
  const mismatch = check()
  assert.notEqual(mismatch.status, 0)
  assert.match(mismatch.stderr, /需要 bun@1\.5\.0/)
})
