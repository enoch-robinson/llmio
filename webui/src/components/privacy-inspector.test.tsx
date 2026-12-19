import { act, render, screen, within } from '@testing-library/react'
import { userEvent } from '@testing-library/user-event'
import { beforeEach, expect, it, vi } from 'vitest'
import { apiRequest } from '@/lib/api'
import type { Config, Preview, Scope } from '@/lib/privacy'
import { Inspector } from './privacy-inspector'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))
vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }))

const request = vi.mocked(apiRequest)
const config: Config = { policies: [], retention_days: 7, destinations: [], audit: { level: 'original' } }
const scope: Scope = { kind: 'association_ids', id: 1, name: 'Main' }
const main = { id: 1, model: 'chat', provider: 'Main', provider_id: 1, backup: false, enabled: true }
const routes = [
  main,
  { ...main, id: 2, provider: 'Fallback', provider_id: 2, backup: true },
  { ...main, id: 3, enabled: false },
  { ...main, id: 4, model: 'other' },
]
const props = { config, routes, scope }
const button = (name: string | RegExp) => screen.getByRole('button', { name })
const body = (index: number) => JSON.parse(String(request.mock.calls[index][1]?.body))

beforeEach(() => { request.mockReset() })

it('shows missing conditions, never echoes custom input and keeps settings queries sample-free', async () => {
  const user = userEvent.setup()
  request.mockResolvedValueOnce({ action: 'observe', masked: 'private string', eligible: [] })
    .mockResolvedValueOnce({ action: 'enforce', sanitized_log_allowed: false, restore_allowed: true })
  render(<Inspector config={config} routes={routes} scope={{ kind: 'models', id: 1, name: 'chat' }} />)
  expect(screen.getByText(/outbound.example keyName \/ previewRoute/)).toBeVisible()
  await user.type(screen.getByRole('textbox'), 'private string')
  expect(request).not.toHaveBeenCalled()
  await user.click(button('try'))
  const outcome = within(await screen.findByRole('status'))
  expect(outcome.getByText('outbound.noCandidate')).toBeVisible()
  expect(outcome.getByText('outbound.action.observe')).toBeVisible()
  expect(outcome.queryByText(/private string|outbound.maskedExample|verdict.observe/)).toBeNull()
  await user.click(button('viewSettings'))
  expect(body(1)).toMatchObject({ settings_only: true, model: 'chat', document: false })
  expect(body(1)).not.toHaveProperty('sample')
  expect(await screen.findByText('staticHint')).toBeVisible()
  expect(screen.getByText(/IO · metadataOnly/)).toBeVisible()
  expect(screen.getByText(/auditOriginal/)).toBeVisible()
  expect(screen.queryByText('outbound.noCandidate')).toBeNull()
})

it('compares just the requested backup and separates propagated rewrites from display masks', async () => {
  const user = userEvent.setup()
  request.mockResolvedValueOnce({
    action: 'mask', eligible: [1], replacements: 3, masked: 'safe projection',
    changes: [
      { path: '/password', kind: 'SECRET', origin: 'parsed', count: 1 },
      { path: '/copy', kind: 'SECRET', origin: 'copy', count: 1 },
    ], changes_omitted: 1,
  }).mockResolvedValueOnce({ action: 'block', error_code: 'blocked', http_status: 403, eligible: [] })
  render(<Inspector {...props} />)
  await user.click(button('outbound.development'))
  const doc = JSON.parse(body(0).sample)
  expect(doc).toMatchObject({ token: 'if', seed: 'test', note: 'diff gift latest test', copy: doc.password })
  expect(doc.password).toBeTruthy()
  expect(body(0)).toMatchObject({ document: true, association_id: 1, model: 'chat', config })
  expect(request).toHaveBeenCalledTimes(1)
  expect(screen.getByText('/copy')).toBeVisible()
  expect(screen.getByText('outbound.origin.copy')).toBeVisible()
  expect(screen.getByText('outbound.omitted 1')).toBeVisible()
  await user.click(button(/outbound.maskedExample/))
  expect(screen.getByText('safe projection')).toBeVisible()
  expect(screen.getAllByRole('button', { name: /outbound.compare/ })).toHaveLength(1)
  await user.click(button(/outbound.compare.*backup.*Fallback/))
  expect(body(1)).toEqual({ ...body(0), association_id: 2 })
  expect(request.mock.calls.map(([url]) => url)).toEqual(['/privacy/preview', '/privacy/preview'])
  expect(screen.getByText(/outbound.baseline.*outbound.primary.*Main/)).toBeVisible()
  expect(screen.getByText('outbound.action.mask')).toBeVisible()
  expect(screen.getByText(/outbound.comparison.*backup.*Fallback/)).toBeVisible()
  expect(screen.getByText('wouldReject')).toBeVisible()
})

it.each([
  { action: 'select_route', eligible: [4, 5], initial: 0 },
  { action: 'unavailable', eligible: [], initial: 1 },
])('tests redirected primary and backup without changing the original request after $action', async ({ action, eligible, initial }) => {
  const user = userEvent.setup()
  const destinations = [
    ...routes,
    { ...main, id: 5, model: 'other', backup: true, provider: 'Standby' },
    { ...main, id: 6, model: 'other', enabled: !initial, provider: 'Excluded' },
  ]
  request.mockResolvedValueOnce({ action, eligible, route_to: 'other' })
    .mockResolvedValueOnce({ action: 'mask', eligible: [4], route_to: 'other' })
    .mockResolvedValueOnce({ action: 'warn', eligible: [5], route_to: 'other' })
    .mockResolvedValueOnce({ action: 'pass', eligible: [1] })
  render(<Inspector config={config} routes={routes.slice(0, 2)} allRoutes={destinations}
    scope={initial ? scope : { kind: 'models', id: 1, name: 'chat' }} />)
  await user.click(button('outbound.development'))
  expect(body(0)).toMatchObject({ model: 'chat', association_id: initial, document: true })
  expect(screen.getAllByRole('button', { name: /outbound.compare/ })).toHaveLength(2)
  await user.click(button(/outbound.compare.*primary.*other.*Main/))
  expect(body(1)).toEqual({ ...body(0), association_id: 4 })
  expect(screen.queryByRole('button', { name: /Excluded/ })).toBeNull()
  await user.click(button(/outbound.compare.*backup.*other.*Standby/))
  expect(body(2)).toEqual({ ...body(0), association_id: 5 })
  expect(screen.getByText(/outbound.baseline.*other.*Main/)).toBeVisible()
  expect(screen.getByText(/outbound.comparison.*other.*Standby/)).toBeVisible()
  await user.clear(screen.getByRole('textbox'))
  expect(screen.queryByRole('button', { name: /outbound.compare/ })).toBeNull()
  await user.click(button('example.email'))
  expect(body(3)).toMatchObject({ model: 'chat', association_id: initial, document: false })
  expect(screen.queryByRole('button', { name: /outbound.compare.*other/ })).toBeNull()
})

it('cancels on edit, draft changes and unmount, ignoring late responses even when input is restored', async () => {
  const user = userEvent.setup()
  let finish!: (value: Preview) => void
  request.mockResolvedValueOnce({ action: 'warn', eligible: [1] })
    .mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    .mockResolvedValueOnce({ action: 'pass', eligible: [1] })
    .mockImplementation(() => new Promise(() => {}))
  const { rerender, unmount } = render(<Inspector {...props} />)
  const field = screen.getByRole('textbox')
  await user.type(field, 'a')
  await user.click(button('try'))
  await user.click(button(/outbound.compare/))
  expect(button('try')).toBeDisabled()
  expect(button(/outbound.compare/)).toBeDisabled()
  await user.clear(field)
  expect(request.mock.calls[1][1]?.signal?.aborted).toBe(true)
  await user.type(field, 'a')
  await user.click(button('try'))
  await act(async () => finish({ action: 'block' }))
  expect(screen.getByText('outbound.action.pass')).toBeVisible()
  expect(screen.queryByText('wouldReject')).toBeNull()
  await user.click(button(/outbound.compare/))
  rerender(<Inspector {...props} config={{ ...config, retention_days: 8 }} />)
  expect(request.mock.calls[3][1]?.signal?.aborted).toBe(true)
  expect(screen.queryByText('outbound.action.pass')).toBeNull()
  await user.click(button('try'))
  unmount()
  expect(request.mock.calls[4][1]?.signal?.aborted).toBe(true)
})
