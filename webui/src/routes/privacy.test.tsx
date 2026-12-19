import { render, screen, waitFor, within } from '@testing-library/react'
import { userEvent } from '@testing-library/user-event'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { apiRequest } from '@/lib/api'
import { copyMarkedAudits } from '@/lib/privacy-audit-copy'
import PrivacyPage from './privacy'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))
vi.mock('@/lib/privacy-audit-copy', async importOriginal => ({
  ...await importOriginal<typeof import('@/lib/privacy-audit-copy')>(), copyMarkedAudits: vi.fn(),
}))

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
  vi.mocked(copyMarkedAudits).mockReset()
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

async function markedPage() {
  const user = userEvent.setup()
  request.mockImplementation(async (url: string) => {
    if (url === '/privacy/policies') return snapshot(1, ['default'])
    if (url === '/privacy/health') return health
    if (url.startsWith('/privacy/stats?')) return { ...stats, checked: 101 }
    if (url.startsWith('/privacy/events?')) {
      if (!url.includes('feedback=1')) return [{ trace: 'ordinary' }]
      if (url.includes('before=')) return [{ trace: 'last' }]
      return Array.from({ length: 11 }, (_, i) => ({ trace: `trace-${i}` }))
    }
    throw new Error('unexpected ' + url)
  })
  const view = renderPage()
  await user.click(await screen.findByRole('tab', { name: '审计记录' }))
  await screen.findByText('ordinary')
  expect(screen.queryByRole('checkbox')).toBeNull()
  expect(screen.queryByText(/复制所选误报/)).toBeNull()
  await user.click(screen.getByRole('button', { name: '仅看已标记误报' }))
  const boxes = await screen.findAllByRole('checkbox', { name: /选择审计 trace-/ })
  return { user, boxes, view }
}

it('copies only explicit marked selections, limits them to ten and reports clipboard results', async () => {
  const { user, boxes } = await markedPage()
  const copy = screen.getByRole('button', { name: '复制所选误报（0）' })
  expect(copy).toBeDisabled()
  for (const box of boxes.slice(0, 10)) await user.click(box)
  expect(boxes[10]).toBeDisabled()
  await user.click(boxes[1])
  expect(boxes[10]).toBeEnabled()
  expect(copy).toHaveTextContent('复制所选误报（9）')
  expect(copyMarkedAudits).not.toHaveBeenCalled()
  vi.mocked(copyMarkedAudits).mockResolvedValueOnce('copyMasked').mockRejectedValueOnce(new Error('clipboard'))
  await user.click(copy)
  expect(copyMarkedAudits).toHaveBeenCalledWith(
    [0, 2, 3, 4, 5, 6, 7, 8, 9].map(i => `trace-${i}`), expect.stringContaining('请分析隐私审计命中'), expect.any(AbortSignal))
  await screen.findByText('已复制，仅含脱敏信息。')
  await user.click(copy)
  await screen.findByText(/复制失败。/)
})

it('cancels pending copies and forgets selections on refresh, pagination, filtering and close', async () => {
  const { user, view } = await markedPage()
  const copy = vi.mocked(copyMarkedAudits).mockImplementation(() => new Promise(() => {}))
  async function start(trace: string) {
    const box = await screen.findByRole('checkbox', { name: `选择审计 ${trace}` })
    expect(box).not.toBeChecked()
    await user.click(box)
    const button = screen.getByRole('button', { name: '复制所选误报（1）' })
    await user.click(button)
    expect(button).toBeDisabled()
    expect(box).toBeDisabled()
    return copy.mock.calls.at(-1)![2]
  }
  const refresh = await start('trace-0')
  await user.click(within(screen.getByRole('tabpanel')).getByRole('button', { name: '重新加载' }))
  expect(refresh.aborted).toBe(true)
  const page = await start('trace-0')
  await user.click(screen.getByRole('button', { name: '下一页' }))
  expect(page.aborted).toBe(true)
  const filter = await start('last')
  await user.type(screen.getByRole('textbox', { name: '筛选字段' }), 'a')
  expect(filter.aborted).toBe(true)
  const close = await start('trace-0')
  view.unmount()
  expect(close.aborted).toBe(true)
  expect(copy).toHaveBeenCalledTimes(4)
})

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

it('retains legacy settings but only warns about an unavailable worker for OCR', async () => {
  const user = userEvent.setup()
  const current = snapshot(3, ['default'])
  const legacy = {
    ner: 'required', threshold: 0.8, unlabeled_credentials: true, hex_credential_fields: ['ticket'],
    rules: [{ kind: 'TERM', word: 'sample' }], actions: { PERSON: { action: 'block' } },
  }
  Object.assign(current.config.policies[0], legacy)
  request.mockImplementation(async url => {
    if (url === '/privacy/policies') return current
    if (url === '/privacy/health') return health
    if (url === '/privacy/policies/current') return {}
    throw new Error('unexpected ' + url)
  })
  renderPage()
  expect(await screen.findByText(/包括已有策略.*不回退.*NER 已停用/)).toBeVisible()
  await user.click(screen.getByRole('tab', { name: '高级策略' }))
  await user.click(screen.getByRole('button', { name: /OCR 与日志保护/ }))
  expect(screen.queryByRole('combobox', { name: /实体识别|NER/ })).toBeNull()
  expect(screen.queryByText(/OCR 服务未配置/)).toBeNull()
  await user.click(screen.getByRole('switch', { name: /图片 OCR/ }))
  expect(screen.getByText(/OCR 服务未配置/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: '发布策略' }))
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: '发布策略' }))
  const put = request.mock.calls.find(([url]) => url === '/privacy/policies/current')
  expect(JSON.parse(String(put?.[1]?.body)).config.policies[0]).toMatchObject({ ...legacy, ocr: true })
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
