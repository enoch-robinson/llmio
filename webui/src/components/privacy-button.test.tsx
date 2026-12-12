import { render, screen } from '@testing-library/react'
import { userEvent } from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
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

it('changes only the dedicated policy, preserving shared scopes, hidden rules and version checks', async () => {
  const user = userEvent.setup()
  const config = { policies: [shared, combined, own], retention_days: 7, destinations: [] }
  request.mockReset().mockResolvedValueOnce({ config, routes: [], version: 7 })
    .mockRejectedValueOnce(new Error('API request failed: 409 Conflict'))
  render(<PrivacyButton target={{ kind: 'auth_key_ids', id: 3, name: 'QA' }} />)
  expect(request).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button'))
  const mode = await screen.findByRole('combobox')
  expect(mode).toHaveTextContent(/observe|观察|Observe/)
  await user.click(mode)
  await user.click(await screen.findByRole('option', { name: /enforce|保护|Enforce/ }))
  const restore = screen.getByRole('switch', { name: /no_restore|回复还原|Restore reply text/ })
  expect(restore).toBeChecked()
  await user.click(restore)
  const publish = screen.getByRole('button', { name: /发布策略|Publish|publish/ })
  await user.click(publish)
  const [url, options] = request.mock.calls[1]
  expect(url).toBe('/privacy/policies/current')
  expect(options?.headers).toEqual({ 'If-Match': '"7"' })
  expect(JSON.parse(String(options?.body)).config).toEqual({
    ...config, policies: [shared, combined, { ...own, mode: 'enforce', no_restore: true }],
  })
  expect(await screen.findByRole('alert')).toBeVisible()
  expect(screen.getByRole('combobox')).toBeDisabled()
  expect(request).toHaveBeenCalledTimes(2)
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
