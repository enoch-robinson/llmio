import { render, screen, waitFor, within } from '@testing-library/react'
import { userEvent } from '@testing-library/user-event'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { apiRequest } from '@/lib/api'
import PrivacyPage from './privacy'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))

const request = vi.mocked(apiRequest)
const policy = (name: string) => ({
  name, mode: 'enforce', bind: {}, secrets: true, personal: true,
  omit_names: true, omit_addresses: true, infrastructure: false, no_restore: false,
})
const snapshot = (version: number, names: string[]) => ({
  version,
  routes: [{ id: 7, provider_id: 3, provider: 'edge', model: 'chat', backup: false, enabled: true }],
  history: [],
  destinations: [],
  config: { policies: names.map(policy), destinations: [], retention_days: 7 },
})
const health = { ner: false, ocr: false, enabled: true, detector_socket: false, audit_lost: 0 }
const stats = {
  checked: 0, sensitive: 0, masked: 0, blocked: 0, uninspectable: 0, partial: 0, restored: 0,
  audit_lost: 0, log_queue_drops: 0, log_write_failures: 0, inspect_total: 0, inspect_samples: 0,
  peak: 0, fast: 0, medium: 0, slow: 0, until: '2026-01-01T00:00:00Z', daily: [], ranking: [], kinds: [],
}
const coverage = {
  version: 1,
  items: { 7: { total: 1, enforce: 1, observe: 0, conditional: 0, direct: true, shared: false } },
}

beforeEach(async () => {
  request.mockReset()
  window.history.replaceState({}, '', '/privacy')
  const i18n = (await import('@/i18n')).default
  await i18n.changeLanguage('zh-CN')
})

function renderPage(entry = '/privacy') {
  const router = createMemoryRouter([{ path: '/privacy', element: <PrivacyPage /> }], { initialEntries: [entry] })
  return render(<RouterProvider router={router} />)
}

function calls(endpoint: string) {
  return request.mock.calls.filter(([url]) => {
    const value = String(url)
    return value === endpoint || value.startsWith(endpoint + '?')
  }).length
}

it('skips observed images when choosing audit reasons but keeps partial status and prioritizes rejection', async () => {
  const user = userEvent.setup()
  const image = { reason: 'image', decision: 'observe' }
  const decode = { reason: 'image_decode', decision: 'observe' }
  const events = [
    { trace: 'pictures', partial: true, issues: [image] },
    { trace: 'decode', issues: [image, decode] },
    { trace: 'allowed', partial: true, issues: [{ reason: 'image', decision: 'partial' }] },
    { trace: 'blocked', issues: [image, decode, { reason: 'image', decision: 'reject' }] },
  ]
  request.mockImplementation(async (url: string) => {
    if (url === '/privacy/policies') return snapshot(1, ['default'])
    if (url === '/privacy/health') return health
    if (url.startsWith('/privacy/stats?')) return { ...stats, checked: events.length }
    if (url.startsWith('/privacy/events?')) return events.map(event => ({ ...event, outcome: 'result', version: 1 }))
    throw new Error('unexpected ' + url)
  })
  renderPage()
  await user.click(await screen.findByRole('tab', { name: '审计记录' }))
  await screen.findByText('pictures')
  const row = (name: string) => screen.getByRole('row', { name: new RegExp(name) })
  expect(row('pictures')).toHaveTextContent('result 部分检查 · v1')
  expect(row('decode')).toHaveTextContent('result 图片解析或 OCR 结果异常 · v1')
  expect(row('allowed')).toHaveTextContent('result 图片（远程或未启用 OCR） 部分检查 · v1')
  expect(row('blocked')).toHaveTextContent('result 图片（远程或未启用 OCR） · v1')
})

it('keeps the selected policy by name across reload and honors a version-matched deep link', async () => {
  const user = userEvent.setup()
  let current = snapshot(3, ['default', 'beta', 'alpha'])
  request.mockImplementation(async (url: string) => {
    if (url === '/privacy/policies') return current
    if (url === '/privacy/health') return health
    throw new Error('unexpected ' + url)
  })
  window.history.replaceState({}, '', '/privacy?version=3&index=1')
  renderPage('/privacy?version=3&index=1')

  const select = await screen.findByRole('combobox', { name: '策略' })
  expect(select).toHaveTextContent('beta · 保护')

  current = snapshot(4, ['alpha', 'default', 'beta'])
  await user.click(screen.getByRole('button', { name: '重新加载' }))
  await waitFor(() => expect(calls('/privacy/policies')).toBe(2))
  await waitFor(() => expect(screen.getByRole('combobox', { name: '策略' })).toHaveTextContent('beta · 保护'))
})

it('publishes and selects the renamed draft policy by its draft name', async () => {
  const user = userEvent.setup()
  let current = snapshot(3, ['default', 'beta', 'alpha'])
  request.mockImplementation(async (url: string) => {
    if (url === '/privacy/policies') return current
    if (url === '/privacy/health') return health
    if (url === '/privacy/policies/current') {
      current = snapshot(4, ['default', 'beta-renamed', 'alpha'])
      return {}
    }
    throw new Error('unexpected ' + url)
  })
  window.history.replaceState({}, '', '/privacy?version=3&index=1')
  renderPage('/privacy?version=3&index=1')

  const name = await screen.findByRole('textbox', { name: '策略名称' })
  expect(name).toHaveValue('beta')
  await user.clear(name)
  await user.type(name, 'beta-renamed')
  await user.click(screen.getByRole('button', { name: '发布策略' }))
  const dialog = await screen.findByRole('alertdialog')
  await user.click(within(dialog).getByRole('button', { name: '发布策略' }))

  await waitFor(() => expect(calls('/privacy/policies')).toBe(2))
  await waitFor(() => expect(screen.getByRole('combobox', { name: '策略' })).toHaveTextContent('beta-renamed · 保护'))
})

it('publishes and selects a newly added policy by its draft name', async () => {
  const user = userEvent.setup()
  let current = snapshot(3, ['default', 'beta', 'alpha'])
  request.mockImplementation(async (url: string) => {
    if (url === '/privacy/policies') return current
    if (url === '/privacy/health') return health
    if (url === '/privacy/policies/current') {
      current = snapshot(4, ['default', 'beta', 'alpha', 'policy-4'])
      current.config.policies[3].mode = 'off'
      return {}
    }
    throw new Error('unexpected ' + url)
  })
  window.history.replaceState({}, '', '/privacy?version=3&index=1')
  renderPage('/privacy?version=3&index=1')

  await screen.findByRole('combobox', { name: '策略' })
  await user.click(screen.getByRole('button', { name: '添加策略' }))
  expect(screen.getByRole('textbox', { name: '策略名称' })).toHaveValue('policy-4')
  await user.click(screen.getByRole('button', { name: '发布策略' }))
  const dialog = await screen.findByRole('alertdialog')
  await user.click(within(dialog).getByRole('button', { name: '发布策略' }))

  await waitFor(() => expect(calls('/privacy/policies')).toBe(2))
  await waitFor(() => expect(screen.getByRole('combobox', { name: '策略' })).toHaveTextContent('policy-4 · 关闭'))
})

it('manual overview refresh also refreshes route coverage', async () => {
  const user = userEvent.setup()
  request.mockImplementation(async (url: string) => {
    if (url === '/privacy/policies') return snapshot(3, ['default'])
    if (url === '/privacy/health') return health
    if (url.startsWith('/privacy/stats')) return stats
    if (url.startsWith('/privacy/coverage')) return coverage
    throw new Error('unexpected ' + url)
  })
  renderPage()
  await screen.findByRole('button', { name: '重新加载' })
  await user.click(screen.getByRole('tab', { name: '概览' }))

  const panel = await screen.findByRole('tabpanel')
  await waitFor(() => expect(calls('/privacy/stats')).toBe(1))
  await waitFor(() => expect(calls('/privacy/coverage')).toBe(1))
  await waitFor(() => expect(within(panel).getByRole('button', { name: '重新加载' })).not.toBeDisabled())

  await user.click(within(panel).getByRole('button', { name: '重新加载' }))
  await waitFor(() => expect(calls('/privacy/stats')).toBe(2))
  await waitFor(() => expect(calls('/privacy/coverage')).toBe(2))
})
