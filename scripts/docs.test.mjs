import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { test } from 'node:test'
import { checkedDocs } from './checked-docs.mjs'

const root = new URL('../', import.meta.url)
const read = file => readFileSync(new URL(file, root), 'utf8')

function checkFork(line) {
  for (const [, repo, action] of line.matchAll(/github\.com[/:]([\w.-]+\/llmio)\b(\.git|\/(?:releases|issues)\b)?/gi)) {
    if (action || /\bgit\s+clone\b/.test(line)) assert.equal(repo, 'enoch-robinson/llmio')
  }
  for (const [, image, tag] of line.matchAll(/(?:^|[\s'"`])((?:[\w.-]+\/){1,2}llmio)\b([:@])?/gi)) {
    if (tag || /\b(?:image:|docker\s+(?:run|pull)\b)/.test(line)) assert.equal(image, 'ghcr.io/enoch-robinson/llmio')
  }
}

function testSources(pkg) {
  return readdirSync(new URL(pkg, root)).filter(file => file.endsWith('_test.go'))
    .map(file => read(`${pkg}/${file}`))
}

function checkGoTest(line, sources = testSources) {
  const name = line.match(/\bgo test\b.*?\s-run[=\s]+['"]?\^?(Test\w+)\$?['"]?(?=[\s`]|$)/)?.[1]
  if (!name) return
  const pkg = line.match(/\s\.\/([\w-]+(?:\/[\w-]+)*)\/?(?=[\s`]|$)/)?.[1]
  assert.ok(pkg, `Missing local package for ${name}`)
  const declaration = new RegExp(`^func\\s+${name}\\(\\s*\\w+\\s+\\*testing\\.T\\s*\\)`, 'm')
  assert.ok(sources(pkg).some(source => declaration.test(source)), `Missing ${name} in ${pkg}`)
}

function checkMethod(line) {
  const postOnly = /\/v1\/(?:messages(?:\/count_tokens)?|chat\/completions|responses|decisions)\/?$/
  if (/^\s*curl\s/.test(line)) {
    const url = line.match(/https?:\/\/[^\s'"?]+/)?.[0]
    if (!postOnly.test(url)) return
    const explicit = line.match(/\s(?:-X\s*|--request[=\s]+)['"]?(\w+)/)?.[1]
    const data = /\s(?:-d|--data(?:-\w+)?|--json)(?:[=\s]|$)/.test(line)
    const get = /\s(?:-G|--get)\b/.test(line)
    assert.equal(explicit ?? (data && !get ? 'POST' : 'GET'), 'POST', 'curl requires POST')
    return
  }
  for (const [, inline, table] of line.matchAll(/\bGET\s+`?([\w/]+)|`([^`]+)`\s*\|\s*GET\s*\|/g)) {
    assert.doesNotMatch(inline ?? table, postOnly, 'POST-only endpoint')
  }
}

for (const file of checkedDocs) {
  test(`${file}: fork, named Go tests and request methods`, () => {
    for (const line of read(file).replace(/\\\r?\n/g, ' ').split(/\r?\n/)) {
      checkFork(line)
      checkGoTest(line)
      checkMethod(line)
    }
  })
}

test('upstream credits are not deployment targets', () => {
  checkFork('上游仓库：<https://github.com/atopos31/llmio>')
  checkFork('https://starchart.cc/atopos31/llmio.svg')
  for (const line of ['image: atopos31/llmio:latest', 'docker run ghcr.io/atopos31/llmio:latest',
    'git clone https://github.com/atopos31/llmio', 'https://github.com/atopos31/llmio/releases/download/v1']) {
    assert.throws(() => checkFork(line), { actual: /atopos31\/llmio$/ })
  }
})

test('named examples require an exact test declaration in the selected package', () => {
  const sources = pkg => pkg === 'balancers' ? ['func TestExampleSingle(t *testing.T) {}'] : []
  checkGoTest("go test ./balancers -run '^TestExampleSingle$'", sources)
  checkGoTest("`go test ./balancers -run 'Test(Example|Other)'`", sources)
  assert.throws(() => checkGoTest("运行 `go test -tags=devui ./balancers -run '^TestMissing$'`。", sources), /Missing TestMissing in balancers/)
  assert.throws(() => checkGoTest('go test -run TestExample ./balancers/', sources), /Missing TestExample in balancers/)
})

test('curl defaults to GET unless data or a method selects POST', () => {
  checkMethod('curl http://localhost/anthropic/v1/models')
  checkMethod('curl http://localhost/v1/models?endpoints=/v1/responses')
  checkMethod('curl http://localhost/v1/messages -d "{}"')
  checkMethod('curl -X POST http://localhost/anthropic/v1/messages')
  for (const line of ['curl -H "x-api-key: example" http://localhost/anthropic/v1/messages',
    'curl -X GET http://localhost/v1/messages -d "{}"', 'GET /v1/responses', '| `/v1/messages` | GET |']) {
    assert.throws(() => checkMethod(line), /POST/)
  }
})
