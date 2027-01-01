import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'

const read = file => readFileSync(new URL('../' + file, import.meta.url), 'utf8')
const yaml = file => Bun.YAML.parse(read(file))
const workflows = Object.fromEntries(readdirSync(new URL('../.github/workflows/', import.meta.url))
  .filter(file => /\.ya?ml$/.test(file)).map(file => [file, yaml('.github/workflows/' + file)]))
const gate = workflows['release-preflight.yml']
const ci = workflows['test.yml']

test('external actions are immutable and consistent across jobs and the web setup', () => {
  const pins = new Map()
  const steps = [...yaml('.github/actions/setup-web/action.yml').runs.steps]
  for (const [file, workflow] of Object.entries(workflows)) {
    for (const [name, job] of Object.entries(workflow.jobs)) {
      if (job['runs-on']) assert.ok(job['timeout-minutes'] > 0, `${file}: ${name} needs a timeout`)
      if (job.uses) steps.push(job)
      steps.push(...job.steps ?? [])
    }
  }
  for (const step of steps) {
    if (!step.uses || step.uses.startsWith('./')) continue
    assert.match(step.uses, /^[^@]+@[a-f0-9]{40}$/)
    const [action, sha] = step.uses.split('@')
    if (pins.has(action)) assert.equal(sha, pins.get(action), action)
    pins.set(action, sha)
    if (action === 'actions/checkout') assert.equal(step.with['persist-credentials'], false)
    if (action === 'actions/setup-go') assert.equal(step.with['go-version-file'], 'go.mod')
    if (action === 'oven-sh/setup-bun') assert.equal(step.with['bun-version-file'], 'webui/package.json')
    if (action === 'goreleaser/goreleaser-action') assert.match(step.with.version, /^v\d+\.\d+\.\d+$/)
  }
})

test('container and demo builds match the Go and Bun manifests', () => {
  const go = read('go.mod').match(/^go (\S+)/m)[1]
  const bun = JSON.parse(read('webui/package.json')).packageManager.match(/^bun@(\d+\.\d+\.\d+)$/)[1]
  const docker = read('Dockerfile')
  assert.equal(docker.match(/\bgolang:([^\s@]+)/)[1], go)
  assert.equal(docker.match(/oven\/bun:([^\s@]+)/)[1], bun)
  assert.ok(JSON.parse(read('vercel.json')).buildCommand.includes(`/bun-v${bun}/`))
})

test('GHCR builds both Linux architectures without target-platform execution', () => {
  const { steps } = workflows['cicd.yml'].jobs['build-image']
  const build = steps.find(step => step.id === 'build')
  assert.deepEqual(build.with.platforms.split(',').sort(), ['linux/amd64', 'linux/arm64'])
  const docker = read('Dockerfile')
  let stage = ''
  for (const line of docker.split('\n')) {
    if (/^\s*FROM\s/i.test(line)) stage = line
    if (/^\s*RUN\s/i.test(line)) assert.match(stage, /--platform=\$BUILDPLATFORM\s/, line)
  }
  assert.match(docker, /CGO_ENABLED=0\s+GOOS=\$\{TARGETOS\}\s+GOARCH=\$\{TARGETARCH\}\s+go build/)
  assert.ok(!steps.some(step => step.uses?.startsWith('docker/setup-qemu-action@')), 'unexpected QEMU setup')
})

test('release binaries and images embed the source version, full commit and tree state', () => {
  const mod = read('go.mod').match(/^module (\S+)/m)[1]
  const release = yaml('.goreleaser.yml').builds.find(b => b.id === 'llmio')
  const docker = read('Dockerfile')
  for (const [field, template, arg] of [
    ['Version', '{{ .Tag }}', '${VERSION}'],
    ['Commit', '{{ .FullCommit }}', '${COMMIT}'],
    ['Dirty', '{{ .IsGitDirty }}', '${DIRTY}'],
    ['BuildMode', 'goreleaser', 'docker'],
  ]) {
    const flag = `-X ${mod}/consts.${field}=`
    assert.ok(release.ldflags.includes(flag + template), field)
    assert.ok(docker.includes(flag + arg), field)
  }
  assert.match(docker, /^ARG DIRTY=unknown$/m)
  const { steps } = workflows['cicd.yml'].jobs['build-image']
  const build = steps.find(s => s.id === 'build')
  const verify = steps.find(s => s.run?.includes('git status --porcelain'))
  assert.ok(verify && steps.indexOf(verify) < steps.indexOf(build) && !verify.if && !verify['continue-on-error'])
  const git = `git() {
    case "$*" in
      'rev-parse HEAD') echo "$REV" ;;
      'status --porcelain') echo "$CHANGES"; return "$STATUS" ;;
      *) return 2 ;;
    esac
  }`
  for (const [rev, changes, status, allowed] of [
    ['abc', '', '0', true], ['def', '', '0', false], ['abc', ' M main.go', '0', false], ['abc', '', '1', false],
  ]) {
    const result = spawnSync('/bin/bash', ['-c', git + '\n' + verify.run], {
      timeout: 2000, env: { PATH: '/nonexistent', GITHUB_SHA: 'abc', REV: rev, CHANGES: changes, STATUS: status },
    })
    assert.ifError(result.error)
    assert.equal(result.status === 0, allowed)
  }
  assert.deepEqual(build.with['build-args'].trim().split('\n'), [
    'VERSION=${{ steps.source.outputs.tag }}', 'COMMIT=${{ github.sha }}', 'DIRTY=false',
  ])
})

test('PR, push and manual checks stay independent and run workflow validation before building', () => {
  assert.deepEqual(ci.permissions, { contents: 'read' })
  assert.ok(ci.concurrency.group.includes('github.event_name'))
  for (const event of ['pull_request', 'workflow_dispatch']) assert.equal(ci.on[event], null)
  for (const name of ['test', 'web-tests']) {
    assert.ok(ci.jobs[name])
    assert.equal(ci.jobs[name].if, undefined)
  }
  const steps = ci.jobs.test.steps
  const binary = steps.find(s => s.run?.includes('/tmp/llmio --version --format=json'))
  assert.ok(binary && !binary.if && !binary['continue-on-error'])
  assert.match(binary.run, /consts\.BuildMode=ci/)
  assert.ok(binary.run.includes('.commit == $sha') && binary.run.includes('"$GITHUB_SHA"'))
  const check = steps.findIndex(s => s.run === 'make check-workflows')
  assert.ok(check >= 0 && check < steps.findIndex(s => s.run?.endsWith(' build')))
  assert.ok(!steps[check].if && !steps[check]['continue-on-error'])
})

test('push CI runs on all branches and excludes only stable release tags', () => {
  assert.deepEqual(ci.on.push, {
    branches: ['**'],
    'tags-ignore': ['v[0-9]+.[0-9]+.[0-9]+'],
  }, 'Tag filters require explicit branch coverage, including main and nested work branches')
})

test('only preflight-gated jobs may publish', () => {
  const publishers = new Set(['cicd.yml:build-image', 'auth-helpers.yml:publish', 'releaser.yml:goreleaser'])
  assert.deepEqual(gate.permissions, { actions: 'read', contents: 'read' })
  for (const [file, workflow] of Object.entries(workflows)) {
    assert.notEqual(workflow.permissions, 'write-all', file)
    assert.ok(!Object.values(workflow.permissions).includes('write'), file)
    for (const [name, job] of Object.entries(workflow.jobs)) {
      assert.notEqual(job.permissions, 'write-all', name)
      if (!Object.values(job.permissions ?? {}).includes('write')) continue
      assert.ok(publishers.delete(`${file}:${name}`), file)
      assert.equal(workflow.jobs.preflight.uses, './.github/workflows/release-preflight.yml')
      assert.equal(job.needs, 'preflight')
      assert.equal(job.if, undefined)
      assert.equal(workflow.concurrency['cancel-in-progress'], false)
    }
  }
  assert.equal(publishers.size, 0)
  assert.equal(workflows['releaser.yml'].jobs.preflight.if, "github.ref_type == 'tag'")
  assert.equal(workflows['auth-helpers.yml'].jobs.preflight.if, "github.ref == 'refs/heads/main'")
})

test('GitHub Releases distinguish candidates from stable versions', () => {
  assert.equal(yaml('.goreleaser.yml').release.prerelease, 'auto')
})

test('GHCR only promotes stable tags after verifying the built digest', t => {
  const dir = mkdtempSync(join(tmpdir(), 'image-tags-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const { steps } = workflows['cicd.yml'].jobs['build-image']
  const source = steps.find(step => step.id === 'source')
  for (const [tag, stable, ref = 'tag'] of [
    ['v1.0.0', true], ['v1.2.3-enoch.4', false], ['v1.2.3-rc.1', false], ['sha-0123456789ab', true, 'branch'],
  ]) {
    const result = spawnSync('/bin/bash', ['-c', source.run], {
      encoding: 'utf8', timeout: 2000,
      env: { PATH: '/nonexistent', GITHUB_REPOSITORY: 'enoch-robinson/llmio', GITHUB_SHA: '0123456789abcdef',
        GITHUB_REF_TYPE: ref, GITHUB_REF_NAME: ref === 'tag' ? tag : 'main', GITHUB_OUTPUT: join(dir, tag) },
    })
    assert.equal(result.status, 0, result.stderr)
    const output = readFileSync(join(dir, tag), 'utf8').split('\n')
    assert.ok(output.includes(`tag=${tag}`), tag)
    assert.ok(output.includes(`stable=${stable}`), tag)
  }
  const promote = steps.find(step => step.run?.includes('promote latest'))
  assert.equal(promote.if, "env.PUBLISH == 'true'")
  assert.match(promote.run, /if \[\[ \$STABLE == true \]\]; then[^]*check "\$TAG"\s+promote latest\s+echo[^]*fi/)
})

const mock = `gh() {
  case "$1" in
    api) test "$2" = repos/enoch-robinson/llmio/commits/main || return 2; echo "$MAIN" ;;
    run) [[ "$*" == *'--workflow test.yml --event push --branch main --commit abc --limit 1 '* ]] || return 2; echo "$RESULT" ;;
    *) return 2 ;;
  esac
}`
const main = { GITHUB_REF: 'refs/heads/main', GITHUB_REF_NAME: 'main', GITHUB_EVENT_NAME: 'workflow_dispatch' }
for (const [scenario, overrides, allowed] of [
  ['tested tag', {}, true], ['manual main', main, true], ['manual tag', { GITHUB_EVENT_NAME: 'workflow_dispatch' }, true],
  ['first independent release', { GITHUB_REF_NAME: 'v1.0.0' }, true],
  ['candidate', { GITHUB_REF_NAME: 'v10.20.30-rc.12' }, true],
  ...['v0.10.4-enoch.13', 'v1.0.0-enoch.1', 'v0.11.0', 'v01.0.0', 'v1.02.0', 'v1.0.03',
    'v1.0.0-rc.0', 'v1.0.0-rc.01', 'v1.0.0-beta.1'].map(tag => [`reject ${tag}`, { GITHUB_REF_NAME: tag }, false]),
  ['foreign repository', { GITHUB_REPOSITORY: 'other/repo' }, false], ['deleted tag', { DELETED: 'true' }, false],
  ['invalid version', { GITHUB_REF_NAME: 'v1.x.3' }, false], ['branch', { GITHUB_REF: 'refs/heads/topic' }, false],
  ['superseded commit', { MAIN: 'def' }, false], ['no push run', { RESULT: '' }, false],
  ['failed', { RESULT: 'failure' }, false], ['cancelled', { RESULT: 'cancelled' }, false], ['pending', { RESULT: 'null' }, false],
]) {
  test(`release preflight: ${scenario}`, () => {
    const [step] = gate.jobs.verify.steps
    const result = spawnSync('/bin/bash', ['-c', mock + '\n' + step.run], {
      encoding: 'utf8', timeout: 2000,
      env: { PATH: '/nonexistent', GITHUB_REPOSITORY: 'enoch-robinson/llmio', GITHUB_SHA: 'abc',
        GITHUB_EVENT_NAME: 'push', GITHUB_REF: 'refs/tags/v1.2.3', GITHUB_REF_NAME: 'v1.2.3',
        DELETED: 'false', MAIN: 'abc', RESULT: 'success', ...overrides },
    })
    assert.ifError(result.error)
    assert.equal(result.status, allowed ? 0 : 1, result.stderr + result.stdout)
  })
}
