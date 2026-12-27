import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { userEvent } from '@testing-library/user-event'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { deferNext } from '@/test/async'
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

const endpoint = { provider_id: 3, protocol: 'chat', base_url: 'https://example.org' }
const team = [{ ...endpoint, domain: 'team' }]
const deepLink = '/privacy?version=3&index=1'
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  user = userEvent.setup()
  request.mockReset()
  vi.mocked(copyMarkedAudits).mockReset()
  const i18n = (await import('@/i18n')).default
  await i18n.changeLanguage('zh-CN')
})

function renderPage(entry = '/privacy') {
  window.history.replaceState({}, '', entry)
  const router = createMemoryRouter([{ path: '/privacy', element: <PrivacyPage /> }], { initialEntries: [entry] })
  return render(<RouterProvider router={router} />)
}

function queuePage(current: unknown) {
  return request.mockResolvedValueOnce(current).mockResolvedValueOnce(health)
}

function servePage(current: () => unknown, respond?: (url: string) => unknown) {
  request.mockImplementation(async url => {
    if (url === '/privacy/policies') return current()
    if (url === '/privacy/health') return health
    const data = respond?.(url)
    if (data === undefined) throw new Error('unexpected ' + url)
    return data
  })
}

function withDomains(current: ReturnType<typeof snapshot>, destinations = team) {
  return { ...current, destinations, config: { ...current.config, destinations } }
}

function historyPage(current: ReturnType<typeof snapshot>, destinations: number) {
  return queuePage({ ...withDomains(current), history: [
    { version: 5, created_at: '2026-01-01', policies: 1, destinations },
  ] })
}

const button = (name: string | RegExp) => screen.getByRole('button', { name })
const headerButton = (name: string) => within(screen.getByRole('banner')).getByRole('button', { name })
const publishButton = () => headerButton('发布策略')
const textbox = (name: string) => screen.getByRole('textbox', { name })
const tab = async (name: string) => user.click(await screen.findByRole('tab', { name }))
const confirm = (name: string) => user.click(within(screen.getByRole('alertdialog')).getByRole('button', { name }))
const pickDomain = (name: string) => user.click(within(screen.getByRole('dialog')).getByRole('button', { name }))

async function expandSection(name: string | RegExp) {
  const trigger = await screen.findByRole('button', { name, expanded: false })
  await user.click(trigger)
  const id = trigger.getAttribute('aria-controls')
  const section = id && document.getElementById(id)
  if (!section) throw new Error(`未找到展开的区域：${name}`)
  return within(section)
}

async function publishDraft() {
  await user.click(publishButton())
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: '发布策略' }))
}

function calls(endpoint: string) {
  return request.mock.calls.filter(([url]) => {
    const value = String(url)
    return value === endpoint || value.startsWith(endpoint + '?')
  }).length
}

async function eventsPage(checked: number, events: (url: string) => unknown[], version = 1) {
  const current = snapshot(version, ['default'])
  current.config.policies[0].mode = 'off'
  servePage(() => current, url => {
    if (url.startsWith('/privacy/stats?')) return { ...stats, checked }
    if (url.startsWith('/privacy/events?')) return events(url)
  })
  const view = renderPage()
  await tab('审计记录')
  return view
}

async function markedPage(count = 2) {
  const view = await eventsPage(101, url => {
    if (!url.includes('feedback=1')) return [{ trace: 'ordinary' }]
    if (url.includes('before=')) return [{ trace: 'last' }]
    return Array.from({ length: count }, (_, i) => ({ trace: `trace-${i}`, details_until: '2099-01-01' }))
  })
  await screen.findByText('ordinary')
  expect(screen.queryByRole('checkbox')).toBeNull()
  expect(screen.queryByText(/复制所选误报/)).toBeNull()
  await user.click(button('仅看已标记误报'))
  const boxes = await screen.findAllByRole('checkbox', { name: /选择审计 trace-/ })
  return { boxes, view }
}

it('copies only explicit marked selections, limits them to ten and reports clipboard results', async () => {
  const { boxes } = await markedPage(11)
  const copy = button('复制所选误报（0）')
  expect(copy).toBeDisabled()
  for (const box of boxes.slice(0, 10)) {
    expect(box).toBeEnabled()
    fireEvent.click(box)
  }
  expect(boxes[10]).toBeDisabled()
  await user.click(boxes[1])
  expect(boxes[10]).toBeEnabled()
  expect(copy).toHaveTextContent('复制所选误报（9）')
  expect(copyMarkedAudits).not.toHaveBeenCalled()
  vi.mocked(copyMarkedAudits).mockResolvedValueOnce('copyMasked').mockRejectedValueOnce(new Error('clipboard'))
  await user.click(copy)
  expect(copyMarkedAudits).toHaveBeenCalledWith(
    [0, 2, 3, 4, 5, 6, 7, 8, 9].map(i => `trace-${i}`), expect.stringContaining('请分析隐私审计命中'), expect.any(AbortSignal), false)
  await screen.findByText('已复制，仅含脱敏信息。')
  await user.click(copy)
  await screen.findByText(/复制失败。/)
})

it('requires separate one-time consent for batch originals and resets consent when the selection changes', async () => {
  const { boxes } = await markedPage()
  const choice = () => screen.queryByRole('checkbox', { name: '仅下次复制包含可用原文' })
  expect(choice()).toBeNull()
  await user.click(boxes[0])
  await user.click(choice()!)
  expect(screen.getByText(/命中原文和上下文可能包含密钥/)).toBeVisible()
  await user.click(boxes[1])
  expect(choice()).not.toBeChecked()
  await user.click(choice()!)
  const copy = button('复制所选误报（2）')
  vi.mocked(copyMarkedAudits).mockResolvedValueOnce('copyOriginalDone').mockResolvedValueOnce('copyMasked')
  await user.click(copy)
  expect(copyMarkedAudits).toHaveBeenLastCalledWith(['trace-0', 'trace-1'], expect.any(String), expect.any(AbortSignal), true)
  expect(choice()).not.toBeChecked()
  await user.click(copy)
  expect(copyMarkedAudits).toHaveBeenLastCalledWith(['trace-0', 'trace-1'], expect.any(String), expect.any(AbortSignal), false)
  vi.mocked(copyMarkedAudits).mockResolvedValueOnce('copyUnavailable')
  await user.click(choice()!)
  await user.click(copy)
  expect(await screen.findByText('原文已过期、未保存或读取失败。已复制脱敏信息。')).toBeVisible()
  expect(choice()).not.toBeChecked()
})

it('cancels pending copies and forgets selections on refresh, pagination, filtering and close', async () => {
  const { view } = await markedPage()
  const copy = vi.mocked(copyMarkedAudits).mockImplementation(() => new Promise(() => {}))
  async function start(trace: string) {
    const box = await screen.findByRole('checkbox', { name: `选择审计 ${trace}` })
    expect(box).not.toBeChecked()
    await user.click(box)
    const copyButton = button('复制所选误报（1）')
    await user.click(copyButton)
    expect(copyButton).toBeDisabled()
    expect(box).toBeDisabled()
    return copy.mock.calls.at(-1)![2]
  }
  const refresh = await start('trace-0')
  await user.click(within(screen.getByRole('tabpanel')).getByRole('button', { name: '重新加载' }))
  expect(refresh.aborted).toBe(true)
  const page = await start('trace-0')
  await user.click(button('下一页'))
  expect(page.aborted).toBe(true)
  const filter = await start('last')
  await user.type(textbox('筛选字段'), 'a')
  expect(filter.aborted).toBe(true)
  const close = await start('trace-0')
  view.unmount()
  expect(close.aborted).toBe(true)
  expect(copy).toHaveBeenCalledTimes(4)
})

it('skips observed images when choosing audit reasons but keeps partial status and prioritizes rejection', async () => {
  const image = { reason: 'image', decision: 'observe' }
  const decode = { reason: 'image_decode', decision: 'observe' }
  const events = [
    { trace: 'pictures', partial: true, issues: [image] },
    { trace: 'decode', issues: [image, decode] },
    { trace: 'allowed', partial: true, issues: [{ reason: 'image', decision: 'partial' }] },
    { trace: 'blocked', issues: [image, decode, { reason: 'image', decision: 'reject' }] },
  ]
  await eventsPage(events.length, () => events.map(event => ({ ...event, outcome: 'result', version: 1 })))
  await screen.findByText('pictures')
  const row = (name: string) => screen.getByRole('row', { name: new RegExp(name) })
  expect(row('pictures')).toHaveTextContent('result 部分检查 · v1')
  expect(row('decode')).toHaveTextContent('result 图片解析或 OCR 结果异常 · v1')
  expect(row('allowed')).toHaveTextContent('result 图片（远程或未启用 OCR） 部分检查 · v1')
  expect(row('blocked')).toHaveTextContent('result 图片（远程或未启用 OCR） · v1')
})

it('localizes outcomes while keeping known and unfamiliar filters on the wire', async () => {
  await eventsPage(2, () => ['privacy_blocked', 'custom'].map(outcome => ({
    trace: 'test-' + outcome, outcome, version: 3,
  })), 3)
  const blocked = '规则拦截'
  expect(await screen.findByText('test-privacy_blocked')).toBeVisible()
  expect(screen.getByRole('row', { name: /test-privacy_blocked/ })).toHaveTextContent(blocked)
  await user.click(screen.getByRole('combobox', { name: '筛选字段' }))
  await user.click(screen.getByRole('option', { name: '结果' }))
  for (const [name, code] of [[blocked, 'privacy_blocked'], ['custom', 'custom']]) {
    await user.click(screen.getByRole('combobox', { name: '结果' }))
    for (const label of ['请求格式无效', '超出检查上限', '保护或合规线路不可用', '回复还原失败']) {
      expect(screen.getByRole('option', { name: label })).toBeVisible()
    }
    await user.click(screen.getByRole('option', { name }))
    await waitFor(() => expect(request.mock.calls.some(([url]) => url.includes('outcome=' + code))).toBe(true))
  }
})

it.each(['version=2&index=1', 'version=3&index=', 'version=3&index=2', 'version=3&index=0.0'])(
  'requires manual selection for an invalid policy link: %s', async query => {
    queuePage(snapshot(3, ['default', 'beta']))
    renderPage('/privacy?' + query)
    const select = await screen.findByRole('combobox', { name: '策略' })
    expect(screen.getByRole('alert')).toHaveTextContent(/链接已失效.*重新选择/)
    expect(screen.queryByRole('textbox', { name: '策略名称' })).toBeNull()
    await user.click(select)
    await user.click(await screen.findByRole('option', { name: /beta/ }))
    expect(textbox('策略名称')).toHaveValue('beta')
    expect(screen.queryByRole('alert')).toBeNull()
  })

it('resolves a valid policy deep link when retrying a failed initial load', async () => {
  request.mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(health)
  queuePage(snapshot(3, ['default', 'beta']))
  renderPage(deepLink)
  const error = await screen.findByRole('alert')
  await user.click(within(error).getByRole('button', { name: '重新加载' }))
  expect(await screen.findByRole('textbox', { name: '策略名称' })).toHaveValue('beta')
  expect(screen.queryByRole('alert')).toBeNull()
})

it('keeps the selected policy by name across reload and honors a version-matched deep link', async () => {
  let current = snapshot(3, ['default', 'beta', 'alpha'])
  servePage(() => current)
  renderPage(deepLink)

  const select = await screen.findByRole('combobox', { name: '策略' })
  expect(select).toHaveTextContent('beta · 保护')

  current = snapshot(4, ['alpha', 'default', 'beta'])
  await user.click(headerButton('重新加载'))
  await waitFor(() => expect(calls('/privacy/policies')).toBe(2))
  await waitFor(() => expect(screen.getByRole('combobox', { name: '策略' })).toHaveTextContent('beta · 保护'))
})

it.each([false, true])('reloads B by its published name after deleting A (rename B: %s)', async rename => {
  queuePage(snapshot(3, ['A', 'B']))
  queuePage(snapshot(4, ['A', 'B']))
  renderPage()
  await tab('高级策略')
  await user.click(button('删除'))
  const name = textbox('策略名称')
  expect(name).toHaveValue('B')
  if (rename) {
    await user.clear(name)
    await user.type(name, 'A')
  }
  await user.click(headerButton('重新加载'))
  await confirm('重新加载')
  await screen.findByText('v4')
  expect(textbox('策略名称')).toHaveValue('B')
})

it('separates inactive request settings from parsed actions in global and advanced views', async () => {
  const current = snapshot(3, ['default'])
  Object.assign(current.config.policies[0], {
    personal: false, ner: 'optional', rules: [{ kind: 'CUSTOM', word: 'sample' }, { kind: 'TOKEN', word: 'test' }],
    field_allow: [{ id: 'test', kind: 'EMAIL', path: '/note', value: '••••' }, { id: 'other', kind: 'FUTURE', path: '/other', value: '••••' }],
    actions: Object.fromEntries(['CUSTOM', 'PERSON', 'EMAIL', 'INFRA', 'TOKEN', 'FUTURE'].map(k => [k, { action: 'block' }])),
  })
  queuePage(current)
  renderPage()
  for (const advanced of [false, true]) {
    if (advanced) await user.click(screen.getByRole('tab', { name: '高级策略' }))
    expect(await screen.findByText(/访问令牌: 拦截/)).not.toHaveTextContent(/CUSTOM|姓名|邮箱|IP 地址|FUTURE/)
    const inactive = screen.getByText(/请求.*未生效.*自定义.*NER.*CUSTOM.*姓名.*邮箱.*IP 地址.*FUTURE.*无法确认/)
    expect(inactive).toBeVisible()
    expect(inactive).not.toHaveTextContent('访问令牌')
  }
  await user.click(button(/处理规则/))
  expect(screen.getByRole('combobox', { name: '访问令牌 (TOKEN)' })).toHaveTextContent('拦截')
  expect(screen.getByRole('combobox', { name: 'FUTURE' })).toHaveTextContent('拦截')
  await user.click(button(/字段例外/))
  expect(screen.getByText('邮箱 (EMAIL) · /note')).toBeVisible()
  expect(screen.getByText('FUTURE · /other')).toBeVisible()
  expect(textbox('类型')).toHaveValue('EMAIL')
})

it('retains legacy settings but only warns about an unavailable worker for OCR', async () => {
  const current = snapshot(3, ['default'])
  const legacy = {
    ner: 'required', threshold: 0.8, unlabeled_credentials: true, hex_credential_fields: ['ticket'],
    rules: [{ kind: 'TERM', word: 'sample' }], actions: { PERSON: { action: 'block' } },
  }
  Object.assign(current.config.policies[0], legacy)
  servePage(() => current, url => url === '/privacy/policies/current' ? {} : undefined)
  renderPage()
  await user.click(await screen.findByRole('button', { name: /仅日志或显示/ }))
  await user.click(button('仅日志或显示 · 不改变外发内容说明'))
  expect(await screen.findByText(/包括已有策略.*不回退.*NER 已停用/)).toBeVisible()
  await user.keyboard('{Escape}')
  await user.click(screen.getByRole('tab', { name: '高级策略' }))
  await user.click(button(/图片文字识别（OCR）/))
  expect(screen.queryByRole('combobox', { name: /实体识别|NER/ })).toBeNull()
  expect(screen.queryByText(/OCR 服务未配置/)).toBeNull()
  await user.click(screen.getByRole('switch', { name: /图片 OCR/ }))
  expect(screen.getByText(/OCR 服务未配置/)).toBeVisible()
  await publishDraft()
  const put = request.mock.calls.find(([url]) => url === '/privacy/policies/current')
  expect(JSON.parse(String(put?.[1]?.body)).config.policies[0]).toMatchObject({ ...legacy, ocr: true })
})

it('keeps a conflicting draft until the latest version is successfully loaded with confirmation', async () => {
  let failReload = false
  request.mockImplementation(async url => {
    if (url === '/privacy/health') return health
    if (url === '/privacy/policies' && !failReload) {
      const current = snapshot(calls('/privacy/policies'), ['default'])
      Object.assign(current.config.policies[0], { mode: 'observe', secrets: false })
      return { ...current, routes: [] }
    }
    if (url === '/privacy/policies/current') throw new Error('API request failed: 409 Conflict')
    throw new Error('offline')
  })

  async function respond(trigger: HTMLElement, action: string) {
    fireEvent.click(trigger)
    const dialog = within(screen.getByRole('alertdialog'))
    await act(async () => { fireEvent.click(dialog.getByRole('button', { name: action })) })
  }

  renderPage()
  const personal = await screen.findByRole('switch', { name: '个人信息' })
  fireEvent.click(personal)
  const publish = publishButton()
  await respond(publish, '发布策略')
  const conflict = within(await screen.findByRole('alert'))
  const reload = conflict.getByRole('button', { name: '载入最新版本' })
  expect(publish).toBeDisabled()
  await respond(reload, '取消')
  expect(calls('/privacy/policies')).toBe(1)
  for (const fail of [true, false]) {
    failReload = fail
    await respond(reload, '重新加载')
    if (fail) {
      expect(reload).toBeVisible()
      expect(personal).not.toBeChecked()
      expect(publish).toBeDisabled()
    }
  }
  expect(await screen.findByText('v3')).toBeVisible()
  expect(screen.getByRole('switch', { name: '个人信息' })).toBeChecked()
  expect(screen.queryByText('载入最新版本')).toBeNull()
})

it('edits a legacy credential scope explicitly and never loses an existing unregistered choice', async () => {
  const current = snapshot(3, ['default'])
  Object.assign(current.config.policies[0], { domains: ['office'] })
  queuePage({ ...current, destinations: [endpoint] })
    .mockRejectedValueOnce(new Error('409'))
  renderPage()
  const detection = await expandSection('调整检测范围')
  const scope = detection.getByRole('combobox', { name: '凭据识别范围' })
  expect(scope).toHaveTextContent('扩展凭据识别')
  await user.click(scope)
  await user.click(screen.getByRole('option', { name: '仅明确凭据' }))
  expect(button('允许的域')).toHaveTextContent('office')
  expect(screen.getByText(/未登记或端点已变化：office/)).toBeVisible()
  const publish = publishButton()
  expect(publish).toBeDisabled()
  const baseline = within(screen.getByRole('tabpanel', { name: '全局默认' }))
  await user.click(baseline.getByRole('button', { name: '登记可信域' }))
  expect(button('可信目标')).toHaveFocus()
  const domain = textbox('可信域 #3')
  fireEvent.change(domain, { target: { value: 'office' } })
  expect(publish).toBeEnabled()
  await user.type(domain, '.')
  expect(domain).toHaveAttribute('aria-invalid', 'true')
  expect(publish).toBeDisabled()
  await user.keyboard('{Backspace}')
  await user.click(baseline.getByRole('button', { name: '试算请求' }))
  expect(screen.getByRole('region', { name: '试算请求' })).toHaveFocus()
  await user.click(publish)
  await confirm('发布策略')
  expect(JSON.parse(String(request.mock.calls[2][1]?.body)).config).toEqual({
    ...current.config, policies: [{ ...current.config.policies[0], credential_scope: 'focused' }],
    destinations: [{ ...endpoint, domain: 'office' }],
  })
})

it('keeps invalid destination labels actionable even with the section closed and no policy binding', async () => {
  queuePage({ ...snapshot(3, ['default']), destinations: [endpoint] })
  renderPage()
  const sidebar = within(await screen.findByRole('complementary'))
  const trusted = sidebar.getByRole('button', { name: '可信目标' })
  await user.click(trusted)
  fireEvent.change(textbox('可信域 #3'), { target: { value: '3team' } })
  await user.click(trusted)
  expect(button('发布策略')).toBeDisabled()
  const warning = screen.getByRole('alert')
  expect(warning).toHaveTextContent(/标签须以英文字母开头/)
  await user.click(within(warning).getByRole('button', { name: '可信域 #3' }))
  await waitFor(() => expect(trusted).toHaveFocus())
  const domain = textbox('可信域 #3')
  fireEvent.change(domain, { target: { value: 'team' } })
  expect(screen.queryByRole('alert')).toBeNull()
  expect(button('发布策略')).toBeEnabled()
})

it('keeps the sample through JSON edits but drops stale results after applying a new draft', async () => {
  const current = snapshot(1, ['default'])
  const config = { ...current.config, retention_days: 14 }
  queuePage(current)
    .mockResolvedValueOnce({ action: 'block', error_code: 'privacy_blocked', http_status: 400 })
    .mockResolvedValueOnce({ config })
  renderPage('/privacy?version=1&index=0')
  const preview = within(await screen.findByRole('region', { name: '试算请求' }))
  const sample = () => preview.getByRole('textbox', { name: '输入测试内容' })
  fireEvent.change(sample(), { target: { value: 'synthetic' } })
  await user.click(preview.getByRole('button', { name: '试算当前样本' }))
  expect(await screen.findByText('400 · privacy_blocked')).toBeVisible()
  const json = await expandSection('JSON 编辑器')
  const editor = json.getByRole('textbox', { name: 'JSON 编辑器' })
  await user.clear(editor)
  expect(screen.queryByRole('button', { name: '试算当前样本' })).toBeNull()
  expect(screen.getByText('400 · privacy_blocked')).not.toBeVisible()
  await user.click(json.getByRole('button', { name: '放弃 JSON 编辑' }))
  expect(sample()).toHaveValue('synthetic')
  expect(screen.getByText('400 · privacy_blocked')).toBeVisible()
  fireEvent.change(editor, { target: { value: JSON.stringify(config) } })
  await user.click(json.getByRole('button', { name: '应用到草稿' }))
  expect(sample()).toHaveValue('synthetic')
  expect(screen.queryByText('400 · privacy_blocked')).toBeNull()
  expect(calls('/privacy/preview')).toBe(1)
})

it('warns before publishing newly enabled original auditing from another tab', async () => {
  queuePage(snapshot(1, ['default']))
  renderPage()
  const [jump] = await screen.findAllByRole('button', { name: '高级审计与保留期限' })
  await user.click(jump)
  await user.click(screen.getByRole('combobox', { name: '审计记录级别' }))
  await user.click(screen.getByRole('option', { name: '命中原文及局部上下文（加密）' }))
  await user.click(screen.getByRole('tab', { name: '历史版本' }))
  await user.click(publishButton())
  expect(screen.getByRole('alertdialog')).toHaveTextContent(/命中原文和前后文字会加密保存.*敏感信息.*管理员可逐条查看/)
  expect(screen.getByRole('alertdialog')).toHaveTextContent('原文保留时长 · 24 小时')
  expect(calls('/privacy/policies/current')).toBe(0)
})

it('separates malformed JSON, rejected configuration and a failed validation request', async () => {
  queuePage(snapshot(1, ['default']))
    .mockRejectedValueOnce(new Error('API request failed: 400 Bad Request')).mockRejectedValueOnce(new Error('offline'))
  renderPage('/privacy?version=1&index=0')
  const json = await expandSection('JSON 编辑器')
  const editor = json.getByRole('textbox', { name: 'JSON 编辑器' })
  const apply = json.getByRole('button', { name: '应用到草稿' })
  await user.clear(editor)
  await user.type(editor, '{{')
  expect(screen.queryByRole('region', { name: '试算请求' })).toBeNull()
  await user.click(apply)
  expect(screen.getByRole('alert')).toHaveTextContent('JSON 语法错误')
  expect(calls('/privacy/validate')).toBe(0)
  await user.type(editor, '}')
  await user.click(apply)
  expect(screen.getByRole('alert')).toHaveTextContent('服务器未接受配置')
  await user.click(apply)
  expect(screen.getByRole('alert')).toHaveTextContent('未能完成服务器校验')
  expect(editor).toHaveValue('{}')
})

it('restricts registered destinations and explicitly allowed gaps independently, without dropping the last selection', async () => {
  const current = snapshot(1, ['default'])
  const destinations = ['office', 'internal'].map((domain, i) =>
    ({ provider_id: i + 1, protocol: 'chat', base_url: 'https://example.org', domain }))
  queuePage(withDomains(current, destinations)).mockRejectedValueOnce(new Error('409'))
  renderPage()
  const allowed = await screen.findByRole('button', { name: '允许的域' })
  await user.click(allowed)
  await pickDomain('office')
  await user.keyboard('{Escape}')
  await user.click(allowed)
  await pickDomain('不限制')
  await confirm('取消')
  expect(allowed).toHaveTextContent('office')
  const unchecked = await expandSection(/无法检查的内容/)
  const gaps = unchecked.getByRole('button', { name: /出现已允许/ })
  await user.click(gaps)
  await pickDomain('internal')
  await user.keyboard('{Escape}')
  for (const name of [/图片（远程/, /文件、音频/, /历史会话/, /加密内容/, /非 JSON 工具参数/]) {
    expect(screen.getByRole('switch', { name })).not.toBeChecked()
  }
  const image = screen.getByRole('switch', { name: /图片（远程/ })
  await user.click(image)
  await user.click(image)
  expect(gaps).toHaveTextContent('internal')
  await user.click(image)
  await publishDraft()
  const body = JSON.parse(String(request.mock.calls[2][1]?.body))
  expect(body).not.toHaveProperty('supports_unchecked_domains')
  expect(body.config.policies[0]).toEqual({ ...current.config.policies[0], domains: ['office'], unchecked_domains: ['internal'], allow_unchecked: ['image'] })
})

it('warns about a removed stacked limit in a validated JSON draft', async () => {
  const current = snapshot(8, ['A', 'B'])
  Object.assign(current.config.policies[0], { allow_unchecked: ['image'] })
  Object.assign(current.config.policies[1], { allow_unchecked: ['image'], domains: ['team'] })
  const config = { ...current.config, policies: [current.config.policies[0]], destinations: null }
  queuePage(withDomains(current)).mockResolvedValueOnce({ config })
  renderPage('/privacy?version=8&index=0')
  const json = await expandSection('JSON 编辑器')
  const editor = json.getByRole('textbox', { name: 'JSON 编辑器' })
  fireEvent.change(editor, { target: { value: JSON.stringify(config) } })
  await user.click(json.getByRole('button', { name: '应用到草稿' }))
  await user.click(publishButton())
  expect(await screen.findByRole('alertdialog')).toHaveTextContent(/放宽域限制.*B.*原样/)
  expect(calls('/privacy/policies/current')).toBe(0)
})

it('does not warn for identical rollback limits and blocks duplicate checks', async () => {
  const current = snapshot(8, ['A'])
  Object.assign(current.config.policies[0], { domains: ['team'] })
  const target = { version: 5, policies: [{ name: 'A', mode: 'enforce', bind: {}, domains: ['team'] }],
    destinations: [{ provider_id: 3, domain: 'team' }] }
  const limits = deferNext<typeof target>(historyPage(current, 1))
  renderPage()
  await tab('历史版本')
  const restore = button('恢复此版本')
  await user.click(restore)
  expect(restore).toBeDisabled()
  expect(button('重新加载')).toBeDisabled()
  limits.resolve(target)
  expect(await screen.findByRole('alertdialog')).not.toHaveTextContent(/放宽|原样/)
  expect(screen.getByRole('alertdialog')).toHaveTextContent('旧版摘要未记录审计设置，无法确认是否会保存原文。')
  expect(calls('/privacy/policies/5/limits')).toBe(1)
})

it('checks the requested rollback against published limits, retries safely and preserves the draft warning', async () => {
  const current = snapshot(8, ['A', 'B'])
  Object.assign(current.config.policies[0], { allow_unchecked: ['image'] })
  Object.assign(current.config.policies[1], { allow_unchecked: ['image'], unchecked_domains: ['team'] })
  const target = { version: 5, policies: [{ name: 'A', mode: 'enforce', bind: {}, allow_unchecked: ['image'] }], destinations: [],
    retention_days: 14, audit: { level: 'original', days: 4, original_hours: 12 } }
  historyPage(current, 0).mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce({ ...target, version: 6 }).mockResolvedValueOnce(target).mockRejectedValueOnce(new Error('409'))
  renderPage()
  await tab('高级策略')
  await user.click(button('添加策略'))
  const [jump, audit] = screen.getAllByRole('button', { name: '高级审计与保留期限' })
  await user.click(jump)
  expect(audit).toHaveFocus()
  await user.click(screen.getByRole('combobox', { name: '审计记录级别' }))
  await user.click(screen.getByRole('option', { name: '命中原文及局部上下文（加密）' }))
  await user.click(jump)
  expect(audit).toHaveAttribute('aria-expanded', 'true')
  await user.click(screen.getByRole('tab', { name: '历史版本' }))
  const restore = button('恢复此版本')
  expect(calls('/privacy/policies/5/limits')).toBe(0)
  for (let i = 1; i <= 2; i++) {
    await user.click(restore)
    expect(await screen.findByRole('alert')).toHaveTextContent(/无法核对.*重试/)
    expect(screen.queryByRole('alertdialog')).toBeNull()
    expect(calls('/privacy/policies/5/limits')).toBe(i)
  }
  await user.click(restore)
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog).toHaveTextContent(/B.*原样.*A/)
  expect(dialog).toHaveTextContent('未发布的修改将丢失。')
  expect(dialog).toHaveTextContent('恢复后将重新开启原文审计')
  expect(dialog).toHaveTextContent(/仅统计.*命中原文/)
  expect(dialog).toHaveTextContent('12 小时')
  expect(dialog).toHaveTextContent('7 天 → 14 天')
  expect(calls('/privacy/policies/5/limits')).toBe(3)
  await user.click(within(dialog).getByRole('button', { name: '恢复 v5 并发布' }))
  const put = request.mock.calls.find(([url]) => url === '/privacy/policies/current')!
  expect(put[1]?.headers).toEqual({ 'If-Match': '"8"' })
  expect(JSON.parse(String(put[1]?.body))).toEqual({ rollback: 5, supports_unchecked_domains: true })
})

it('warns before publishing removal of the last unchecked domain and marks the versioned write', async () => {
  const current = snapshot(8, ['default'])
  Object.assign(current.config.policies[0], { allow_unchecked: ['image'], unchecked_domains: ['team'] })
  queuePage(withDomains(current)).mockRejectedValueOnce(new Error('409'))
  renderPage()
  const unchecked = await expandSection(/无法检查的内容.*team/)
  await user.click(unchecked.getByRole('button', { name: /出现已允许/ }))
  await pickDomain('不额外限制目标')
  await confirm('取消此域限制')
  await user.click(publishButton())
  const confirmation = within(screen.getByRole('alertdialog'))
  expect(confirmation.getByText(/取消未检查内容的专用域限制：default.*原样发往原可信域以外/)).toBeVisible()
  expect(calls('/privacy/policies/current')).toBe(0)
  await user.click(confirmation.getByRole('button', { name: '发布策略' }))
  const options = request.mock.calls[2][1]
  expect(options?.headers).toEqual({ 'If-Match': '"8"' })
  expect(JSON.parse(String(options?.body))).toMatchObject({
    config: { policies: [{ allow_unchecked: ['image'], unchecked_domains: [] }] }, supports_unchecked_domains: true,
  })
})

it.each([
  { change: 'renamed', name: 'beta-renamed', mode: '保护' },
  { change: 'newly added', name: 'policy-4', mode: '关闭' },
])('publishes and selects the $change draft policy by its draft name', async ({ change, name, mode }) => {
  let current = snapshot(3, ['default', 'beta', 'alpha'])
  servePage(() => current, url => {
    if (url !== '/privacy/policies/current') return
    current = snapshot(4, change === 'renamed' ? ['default', name, 'alpha'] : ['default', 'beta', 'alpha', name])
    if (change === 'newly added') current.config.policies[3].mode = 'off'
    return {}
  })
  renderPage(deepLink)
  if (change === 'renamed') {
    const field = await screen.findByRole('textbox', { name: '策略名称' })
    expect(field).toHaveValue('beta')
    fireEvent.change(field, { target: { value: name } })
  } else {
    await screen.findByRole('combobox', { name: '策略' })
    await user.click(button('添加策略'))
    expect(textbox('策略名称')).toHaveValue(name)
  }
  await publishDraft()
  await waitFor(() => expect(calls('/privacy/policies')).toBe(2))
  await waitFor(() => expect(screen.getByRole('combobox', { name: '策略' })).toHaveTextContent(name + ' · ' + mode))
})

it('manual overview refresh also refreshes route coverage', async () => {
  servePage(() => snapshot(3, ['default']), url => {
    if (url.startsWith('/privacy/stats')) return stats
    if (url.startsWith('/privacy/coverage')) return coverage
  })
  renderPage()
  within(await screen.findByRole('banner')).getByRole('button', { name: '重新加载' })
  await user.click(screen.getByRole('tab', { name: '概览' }))
  await act(() => vi.dynamicImportSettled())

  const panel = await screen.findByRole('tabpanel')
  await waitFor(() => expect(calls('/privacy/stats')).toBe(1))
  await waitFor(() => expect(calls('/privacy/coverage')).toBe(1))
  await waitFor(() => expect(within(panel).getByRole('button', { name: '重新加载' })).not.toBeDisabled())

  await user.click(within(panel).getByRole('button', { name: '重新加载' }))
  await waitFor(() => expect(calls('/privacy/stats')).toBe(2))
  await waitFor(() => expect(calls('/privacy/coverage')).toBe(2))
})
