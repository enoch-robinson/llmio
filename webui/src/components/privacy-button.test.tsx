import { render, screen, within } from '@testing-library/react'
import { userEvent } from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import privacy from '@/i18n/locales/zh-CN/privacy.json'
import { apiRequest } from '@/lib/api'
import { PrivacyButton } from './privacy-button'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))

const request = vi.mocked(apiRequest)
const base = { mode: 'enforce', secrets: true, personal: true }
const shared = { ...base, name: 'shared', bind: { auth_key_ids: [3, 4] } }
const combined = { ...base, name: 'combined', bind: { auth_key_ids: [3], models: ['support'] } }
const own = {
  ...base, name: 'key', bind: { auth_key_ids: [3] }, mode: 'observe',
  rules: [{ kind: 'ORG', word: '••••' }], actions: { TOKEN: { action: 'block' } },
}

async function translatedPrivacy() {
  const i18n = createInstance()
  await i18n.init({ lng: 'zh-CN', resources: { 'zh-CN': { privacy } } })
  return i18n
}

it.each(['auth_key_ids', 'provider_ids'] as const)('keeps overlapping key conditions separate from published coverage for %s', async kind => {
  const user = userEvent.setup()
  const i18n = await translatedPrivacy()
  const coverage = { total: 4, enforce: 2, observe: 1, conditional: 2, direct: false, shared: true }
  request.mockReset().mockResolvedValueOnce({ config: { policies: [shared], audit: { level: 'original' } }, routes: [], version: 5 })
  render(<I18nextProvider i18n={i18n}>
    <PrivacyButton target={{ kind, id: 3, name: 'QA' }} summary={{ coverage, version: 5, failed: false, refresh: vi.fn() }} />
  </I18nextProvider>)
  await user.click(screen.getByRole('button'))
  const drawer = within(await screen.findByRole('dialog'))
  const missing = kind === 'auth_key_ids' ? 'noKeyCoverage' : 'noBaselineCoverage'
  expect(await drawer.findByText(i18n.t(`privacy:${missing}`, { n: 1 }))).toBeVisible()
  expect(drawer.getByText(i18n.t('privacy:keyDependent', { n: 2 }))).toBeVisible()
  expect(drawer.getByText(privacy.originalAuditActive)).toBeVisible()
  expect(drawer.getByRole('button', { name: privacy.ifEnforced })).toHaveAttribute('aria-expanded', 'false')
  expect(request).toHaveBeenCalledTimes(1)
})

it.each([['privacy_blocked', privacy.outcomes.privacy_blocked], ['future_result', 'future_result']])('renders audit outcome %s', async (outcome, label) => {
  const user = userEvent.setup()
  request.mockReset().mockResolvedValueOnce([{ trace: 'future', outcome, version: 2 }])
  render(<I18nextProvider i18n={await translatedPrivacy()}><PrivacyButton target={{ kind: 'trace', name: 'future' }} /></I18nextProvider>)
  await user.click(screen.getByRole('button'))
  expect(await screen.findByText(`${label} · v2`)).toBeVisible()
})

it('changes only the dedicated policy, preserving shared scopes, hidden rules and version checks', async () => {
  const user = userEvent.setup()
  const config = { policies: [shared, combined, own], retention_days: 7, destinations: [] }
  request.mockReset().mockResolvedValueOnce({ config, routes: [], version: 7 })
    .mockRejectedValueOnce(new Error('API request failed: 409 Conflict'))
  render(<PrivacyButton target={{ kind: 'auth_key_ids', id: 3, name: 'QA' }} />)
  expect(request).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button'))
  const mode = await screen.findByRole('combobox', { name: /mode|执行方式|Mode/ })
  expect(mode).toHaveTextContent(/observe|观察|Observe/)
  await user.click(mode)
  await user.click(await screen.findByRole('option', { name: /enforce|保护|Enforce/ }))
  const restore = screen.getByRole('switch', { name: /no_restore|回复还原|Restore reply text/ })
  expect(restore).toBeChecked()
  await user.click(restore)
  await user.click(screen.getByRole('button', { name: /logOnly|仅日志或显示|Logs and display/ }))
  const names = screen.getByRole('switch', { name: /names|姓名|Names/ })
  expect(names).toBeChecked()
  await user.click(names)
  expect(screen.getByRole('switch', { name: /addresses|街道/ })).toBeChecked()
  const publish = screen.getByRole('button', { name: /发布策略|Publish|publish/ })
  await user.click(publish)
  const [url, options] = request.mock.calls[1]
  expect(url).toBe('/privacy/policies/current')
  expect(options?.headers).toEqual({ 'If-Match': '"7"' })
  expect(JSON.parse(String(options?.body)).config).toEqual({
    ...config, policies: [shared, combined, { ...own, mode: 'enforce', no_restore: true, omit_names: true }],
  })
  expect(await screen.findByRole('alert')).toBeVisible()
  expect(mode).toBeDisabled()
  expect(request).toHaveBeenCalledTimes(2)
})

it('starts a dedicated rule with explicit credentials, metadata and no unchecked exemptions', async () => {
  const user = userEvent.setup()
  const config = { policies: [shared], retention_days: 7, destinations: [] }
  request.mockReset().mockResolvedValueOnce({ config, destinations: [], routes: [], version: 1 }).mockResolvedValueOnce({})
  render(<PrivacyButton target={{ kind: 'auth_key_ids', id: 3, name: 'QA' }} />)
  await user.click(screen.getByRole('button'))
  await user.click(await screen.findByRole('combobox', { name: 'mode' }))
  await user.click(await screen.findByRole('option', { name: 'enforce' }))
  expect(screen.getByRole('combobox', { name: 'preset' })).toHaveTextContent('recommended')
  expect(screen.getByRole('button', { name: 'domains' })).toBeDisabled()
  expect(screen.getByText('registerFirst')).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'publish' }))
  const { policies } = JSON.parse(String(request.mock.calls[1][1]?.body)).config
  expect(policies[0]).toEqual(shared)
  expect(policies[1]).toMatchObject({ credential_scope: 'focused', retention: 'metadata', personal: false, secrets: true, infrastructure: false })
  expect(policies[1]).not.toHaveProperty('allow_unchecked')
})

it.each(['observe', 'off'])('links to the advanced editor for a stale unchecked domain in %s mode', async mode => {
  const user = userEvent.setup()
  const policy = { ...base, name: 'key', bind: { auth_key_ids: [3] }, mode, unchecked_domains: ['retired'] }
  const config = { policies: [shared, policy], destinations: [], retention_days: 7 }
  request.mockReset().mockResolvedValueOnce({ config, destinations: [], routes: [], version: 7 })
  render(<PrivacyButton target={{ kind: 'auth_key_ids', id: 3, name: 'QA' }} />)
  await user.click(screen.getByRole('button'))
  expect(await screen.findByRole('alert')).toHaveTextContent('invalidDomains')
  expect(screen.getByRole('link', { name: 'advancedSettings' })).toHaveAttribute('href', '/privacy?version=7&index=1')
})

it('does not claim custom blocking and confirms switching the only restricted rule to observe', async () => {
  const user = userEvent.setup()
  const policy = { ...own, personal: false, mode: 'enforce', actions: { CUSTOM: { action: 'block' } },
    unchecked_domains: ['team'], allow_unchecked: ['image'] }
  const destinations = [{ provider_id: 3, protocol: 'chat', base_url: 'https://example.org', domain: 'team' }]
  const config = { policies: [policy], retention_days: 7, destinations }
  request.mockReset().mockResolvedValueOnce({ config, destinations, routes: [], version: 7 })
  render(<PrivacyButton target={{ kind: 'auth_key_ids', id: 3, name: 'QA' }} />)
  await user.click(screen.getByRole('button'))
  expect(await screen.findByText('inactiveSettings')).toBeVisible()
  expect(screen.queryByText(/CUSTOM: block/)).toBeNull()
  await user.click(screen.getByRole('combobox', { name: 'mode' }))
  await user.click(await screen.findByRole('option', { name: 'observe' }))
  await user.click(screen.getByRole('button', { name: 'publish' }))
  expect(within(screen.getByRole('alertdialog')).getByText('uncheckedRisk')).toBeVisible()
  expect(request).toHaveBeenCalledTimes(1)
})

it('requires a separate publish confirmation for a scoped gap losing its trusted domain', async () => {
  const user = userEvent.setup()
  const policy = { ...own, mode: 'enforce', unchecked_domains: ['team'], allow_unchecked: ['image'] }
  const destinations = [{ provider_id: 3, protocol: 'chat', base_url: 'https://example.org', domain: 'team' }]
  const config = { policies: [policy], retention_days: 7, destinations }
  request.mockReset().mockResolvedValueOnce({ config, destinations, routes: [], version: 7 }).mockResolvedValueOnce({})
  render(<PrivacyButton target={{ kind: 'auth_key_ids', id: 3, name: 'QA' }} />)
  await user.click(screen.getByRole('button'))
  await user.click(await screen.findByRole('button', { name: /unchecked.*team/ }))
  await user.click(screen.getByRole('button', { name: 'uncheckedDomains' }))
  await user.click(screen.getByRole('button', { name: 'noExtraLimit' }))
  await user.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'removeLimit' }))
  await user.click(screen.getByRole('button', { name: 'publish' }))
  const confirmation = within(screen.getByRole('alertdialog'))
  expect(confirmation.getByText('uncheckedRisk')).toBeVisible()
  expect(request).toHaveBeenCalledTimes(1)
  await user.click(confirmation.getByRole('button', { name: 'publish' }))
  expect(JSON.parse(String(request.mock.calls[1][1]?.body))).toEqual({
    config: { ...config, policies: [{ ...policy, unchecked_domains: [] }] }, supports_unchecked_domains: true,
  })
})

it('never presents a different trace as the audit for the selected request', async () => {
  const user = userEvent.setup()
  request.mockReset().mockResolvedValueOnce([{ trace: 'other', model: 'unrelated-model' }])
  render(<PrivacyButton target={{ kind: 'trace', name: 'a&b' }} />)
  await user.click(screen.getByRole('button'))
  await screen.findByRole('button', { name: /重新加载|Reload|reload/ })
  expect(request.mock.calls[0][0]).toBe('/privacy/events?trace=a%26b')
  expect(screen.queryByText('unrelated-model')).toBeNull()
})

it('keeps partial status without alerts or paths for observed images alone', async () => {
  const user = userEvent.setup()
  request.mockReset().mockResolvedValueOnce([{
    trace: 'pictures', partial: true,
    issues: ['/first', '/second'].map(path => ({ reason: 'image', decision: 'observe', stage: 'input', path })),
  }])
  render(<PrivacyButton target={{ kind: 'trace', name: 'pictures' }} />)
  await user.click(screen.getByRole('button'))
  expect(await screen.findByText('partial')).toBeVisible()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('list')).toBeNull()
})

it('keeps image failures, rejections and allowed partial checks in mixed audits', async () => {
  const user = userEvent.setup()
  request.mockReset().mockResolvedValueOnce([{
    trace: 'mixed', partial: true, enforced: true, issues: [
      { reason: 'image', decision: 'observe', stage: 'input', path: '/quiet' },
      { reason: 'image_decode', decision: 'observe', stage: 'input', path: '/decode' },
      { reason: 'image', decision: 'partial', stage: 'input', path: '/allowed' },
      { reason: 'image', decision: 'reject', stage: 'recheck', path: '/blocked' },
    ],
  }])
  render(<PrivacyButton target={{ kind: 'trace', name: 'mixed' }} />)
  await user.click(screen.getByRole('button'))
  expect(await screen.findByRole('alert')).toHaveTextContent('partial')
  expect(screen.queryByText('/quiet')).toBeNull()
  for (const path of ['/decode', '/allowed', '/blocked']) expect(screen.getByText(path)).toBeVisible()
})

it('expands grouped masked matches using only the trace audit', async () => {
  const user = userEvent.setup()
  request.mockReset().mockResolvedValueOnce([{
    profile: { credentials_ns: 1200000, personal_ns: 24000, other_ns: 0, reused: 3, eligible: 5, reused_bytes: 8192, local: 0 },
    trace: 'audit-example', details_until: '2099-01-01', counts: '{"EMAIL":2,"USCC":1}', details: [{
      kind: 'EMAIL', rule: 'personal', action: 'observe', policy: 'team-policy', path: '/messages/2/content',
      preview: '•••@•••', context: 'email=[EMAIL]', count: 2, value: 1, offset: 6,
    }, {
      kind: 'USCC', rule: 'cn_uscc', action: 'mask', policy: 'team-policy', path: '/input',
      score: 6, evidence: ['format', 'label', 'checksum'], preview: '•••', count: 1, value: 2, offset: 0,
    }],
  }])
  render(<PrivacyButton target={{ kind: 'trace', name: 'audit-example' }} />)
  await user.click(screen.getByRole('button'))
  const category = await screen.findByText('EMAIL × 2')
  expect(screen.getByText('1.20 ms')).toBeVisible()
  expect(screen.getByText('24 µs')).toBeVisible()
  expect(screen.getByText('3 / 5 · 8.0 KiB')).toBeVisible()
  expect(screen.queryByText('email=[EMAIL]')).toBeNull()
  await user.click(category)
  expect(screen.getByText('/messages/2/content')).toBeVisible()
  expect(screen.getByText('email=[EMAIL]')).toBeVisible()
  await user.click(screen.getByText('USCC × 1'))
  expect(screen.getByText('evidenceScore')).toBeVisible()
  expect(screen.getByText('checksum')).toBeVisible()
  expect(request.mock.calls.map(([url]) => url)).toEqual(['/privacy/events?trace=audit-example'])
  await user.click(screen.getAllByText('markFeedback')[1])
  expect(request.mock.calls[1]).toEqual(['/privacy/events/audit-example/feedback/1',
    { method: 'PUT', body: '{"false_positive":true}' }])
  await user.click(await screen.findByText('undoFeedback'))
  expect(request.mock.calls[2][1]?.body).toBe('{"false_positive":false}')
})

it('loads the requested original only on reveal and removes it on hide', async () => {
  const user = userEvent.setup()
  const hit = { rule: 'personal', action: 'observe', policy: 'team', path: '/input', count: 1, offset: 0 }
  request.mockReset().mockResolvedValueOnce([{
    trace: 'private', counts: '{"EMAIL":1,"SECRET":1}', original_count: 2,
    original_until: new Date(Date.now() + 3600000).toISOString(),
    details: [{ ...hit, kind: 'SECRET', value: 1 }, { ...hit, kind: 'EMAIL', value: 2 }],
  }]).mockResolvedValueOnce({ before: 'Hello ', match: 'example@example.org', after: '!' })
  render(<PrivacyButton target={{ kind: 'trace', name: 'private' }} />)
  await user.click(screen.getByRole('button'))
  await user.click(await screen.findByText('EMAIL × 1'))
  expect(request).toHaveBeenCalledTimes(1)
  await user.click(screen.getByRole('button', { name: /showOriginal|查看原文|Show original/ }))
  expect((await screen.findByText('example@example.org')).tagName).toBe('MARK')
  expect(request.mock.calls[1][0]).toBe('/privacy/events/private/original/1')
  await user.click(screen.getByRole('button', { name: /hideOriginal|隐藏原文|Hide original/ }))
  expect(screen.queryByText('example@example.org')).toBeNull()
})

it('publishes a scoped image exception and tests the same draft without publishing it first', async () => {
  const user = userEvent.setup()
  const policy = { ...base, name: 'pictures', bind: { auth_key_ids: [3] } }
  const config = { policies: [policy], retention_days: 7, destinations: [] }
  request.mockReset().mockResolvedValueOnce({ config, routes: [], version: 7 })
    .mockResolvedValueOnce({ action: 'mask', partial: true, replacements: 1,
      issues: [{ reason: 'image', stage: 'input', decision: 'partial', path: '/messages/0/content/1/image_url/url' }] })
    .mockResolvedValueOnce({})
  render(<PrivacyButton target={{ kind: 'auth_key_ids', id: 3, name: 'QA' }} />)
  await user.click(screen.getByRole('button'))
  await user.click(await screen.findByRole('button', { name: /unchecked|无法检查|Unchecked/ }))
  await user.click(screen.getByRole('switch', { name: /reason.image|图片|Images/ }))
  await user.click(screen.getByRole('button', { name: /example.picture|图片与邮箱|Image and email/ }))
  expect(await screen.findByText('/messages/0/content/1/image_url/url')).toBeVisible()
  const [url, options] = request.mock.calls[1]
  expect(url).toBe('/privacy/preview')
  const draft = JSON.parse(String(options?.body))
  expect(draft).toMatchObject({ key_id: 3, document: true, config: { policies: [{ ...policy, allow_unchecked: ['image'] }] } })
  expect(JSON.parse(draft.sample).messages[0].content[1].type).toBe('image_url')
  await user.click(screen.getByRole('button', { name: /发布策略|Publish|publish/ }))
  expect(JSON.parse(String(request.mock.calls[2][1]?.body)).config).toEqual(draft.config)
})

it('shows preview-only redactions separately and invalidates results on edits', async () => {
  const user = userEvent.setup()
  const config = { policies: [{ ...base, name: 'team', bind: { auth_key_ids: [3] } }], retention_days: 7, destinations: [] }
  request.mockReset().mockResolvedValueOnce({ config, routes: [], version: 7 })
    .mockResolvedValueOnce({ action: 'mask', replacements: 1, decisions: [
      { kind: 'PERSON', action: 'display_only' },
      { kind: 'ADDRESS', action: 'display_only' },
      { kind: 'EMAIL', action: 'mask', sources: [{ policy: 'team', action: 'mask' }] },
    ] })
  render(<PrivacyButton target={{ kind: 'auth_key_ids', id: 3, name: 'QA' }} />)
  await user.click(screen.getByRole('button'))
  await user.click(await screen.findByRole('button', { name: /example.contact|姓名与地址|Name and address/ }))
  expect(await screen.findByText('combinedHint')).toBeVisible()
  const details = screen.getByRole('button', { name: 'outbound.details' })
  expect(details).toHaveAttribute('aria-expanded', 'false')
  expect(screen.queryByText('sending.display_only')).toBeNull()
  await user.click(details)
  expect(await screen.findAllByText('sending.display_only')).toHaveLength(2)
  expect(screen.getByText('team · mask')).toBeVisible()
  expect(JSON.parse(String(request.mock.calls[1][1]?.body)).document).toBe(false)
  await user.clear(screen.getByRole('textbox', { name: 'sample' }))
  expect(screen.queryByText('combinedHint')).toBeNull()
  expect(screen.queryByRole('button', { name: 'outbound.details' })).toBeNull()
  expect(screen.queryByText('sending.display_only')).toBeNull()
})
