import { act, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { toast } from "sonner"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import i18n from "@/i18n"
import { copyToClipboard } from "@/lib/utils"
import { advanceTime, deferNextInAct } from "@/test/async"
import { chatgptStatus } from "@/test/routing-fixtures"
import * as chatgpt from "./chatgpt-api"
import { ChatGptOAuthPanel } from "./chatgpt-oauth-panel"

vi.mock("@/routes/providers/chatgpt-api")
vi.mock("@/lib/utils", async (importOriginal) => ({
  ...await importOriginal<typeof import("@/lib/utils")>(),
  copyToClipboard: vi.fn(),
}))
vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

const api = vi.mocked(chatgpt, true)
const read = api.getChatgptStatus
const model = { id: "gpt-5", name: "GPT-5" }
const email = "a***@example.com"
const zero = "0001-01-01T00:00:00Z"
const authorizedAt = "2026-12-22T09:00:00Z"
const officialUrl = "https://auth.openai.com/oauth/authorize?state=ok"
const openOfficial = "在新标签页打开官方授权"
const connect = "连接 ChatGPT"
const connected = "ChatGPT 账号已连接"
const incomplete = "授权未完成（已取消或已过期），请重新发起授权。"
const quickSetup = "快速创建模型与密钥"
const statsButton = "最近 24 小时统计"
const noStats = "最近 24 小时没有可统计的档位记录。"
const stats = {
  requests: 10,
  fast_requests: 4,
  verified: 3,
  downgraded: 1,
  fast_tokens: 120,
  fast_first_ms: 0,
  standard_first_ms: 222,
  fast_tps: 12,
  standard_tps: 8,
}

type Status = chatgpt.ChatgptStatus
type Label = string | RegExp

function status(over: Partial<Status> = {}): Status {
  return chatgptStatus({
    local_pending: false,
    key_mode: "auto",
    disabled_reason: "disabled",
    local_login: false,
    helpers: [],
    ...over,
  })
}

function account(over: Partial<Status> = {}) {
  return status({ connected: true, provider_id: 42, status: "connected", ...over })
}

const fastAccount = account({ authorized_at: authorizedAt, models: [{ id: "test", name: "Model" }] })
const reauthorize = account({ status: "reauthorize", authorized_at: "2026-01-01T00:00:00Z" })
const authorized = account({ authorized_at: "2026-12-22T10:00:00Z", email })
const claimed = status({ pairing: true, pairing_started: true })

const nextRead = () => deferNextInAct(read).resolve

let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  vi.resetAllMocks()
  user = userEvent.setup()
  api.getChatgptSessionAffinity.mockResolvedValue({ count: 0, revision: "" })
  api.createChatgptPairing.mockResolvedValue({ code: "PAIR-1" })
  api.createChatgptLocalLogin.mockResolvedValue({ url: officialUrl })
  api.cancelChatgptPairing.mockResolvedValue(undefined)
  api.refreshChatgpt.mockResolvedValue(undefined)
  api.syncChatgpt.mockResolvedValue(undefined)
  api.disconnectChatgpt.mockResolvedValue(undefined)
  api.fetchChatgptHelper.mockResolvedValue(new Blob(["helper"]))
  vi.mocked(copyToClipboard).mockResolvedValue(undefined)
  await i18n.changeLanguage("zh-CN")
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function panel(initial: Partial<Status> = {}, open?: boolean) {
  read.mockResolvedValue(status(initial))
  const callbacks = { onStatusChange: vi.fn(), onProvidersChanged: vi.fn(), onOpenChange: vi.fn() }
  const view = render(<ChatGptOAuthPanel {...callbacks} open={open} />)
  return {
    ...callbacks,
    unmount: view.unmount,
    setOpen: (open: boolean) => view.rerender(<ChatGptOAuthPanel {...callbacks} open={open} />),
  }
}

const button = (name: Label) => screen.getByRole("button", { name })
const findButton = (name: Label) => screen.findByRole("button", { name })
const click = async (name: Label) => user.click(await findButton(name))
const after = (ms: number) => new Date(Date.now() + ms).toISOString()

function noButtons(...names: Label[]) {
  for (const name of names) expect(screen.queryByRole("button", { name })).not.toBeInTheDocument()
}

function present(...labels: Label[]) {
  for (const label of labels) expect(screen.getByText(label)).toBeInTheDocument()
}

function absent(...labels: Label[]) {
  for (const label of labels) expect(screen.queryByText(label)).not.toBeInTheDocument()
}

function externalLink(name: string, href: string) {
  const link = screen.getByRole("link", { name })
  expect(link).toHaveAttribute("href", href)
  expect(link).toHaveAttribute("target", "_blank")
  expect(link).toHaveAttribute("rel", "noopener noreferrer")
}

describe("ChatGPT OAuth 面板 · 已有线路自动关联会话", () => {
  const preview = api.getChatgptSessionAffinity
  const enable = api.enableChatgptSessionAffinity
  const suggestion = { count: 3, revision: "revision-a" }
  const keep = "保持现状"
  const all = "全部开启"
  const confirmAll = "确认全部开启"

  beforeEach(() => {
    preview.mockResolvedValue(suggestion)
  })

  it("仅在打开并核对当前连接后读取，关闭前的旧结果不能覆盖重开的零条结果", async () => {
    const { onStatusChange, setOpen } = panel(authorized, false)
    await waitFor(() => expect(onStatusChange).toHaveBeenCalled())
    expect(preview).not.toHaveBeenCalled()
    const disconnected = nextRead()
    setOpen(true)
    await disconnected(status())
    expect(preview).not.toHaveBeenCalled()
    setOpen(false)
    const stale = deferNextInAct(preview)
    setOpen(true)
    await waitFor(() => expect(preview).toHaveBeenCalledWith(authorized.authorized_at))
    setOpen(false)
    const current = nextRead()
    preview.mockResolvedValueOnce({ count: 0, revision: "" })
    setOpen(true)
    expect(preview).toHaveBeenCalledTimes(1)
    await current(fastAccount)
    expect(preview.mock.calls).toEqual([[authorized.authorized_at], [authorizedAt]])
    await stale.resolve(suggestion)
    noButtons(all, keep)
  })

  it("保持现状只按供应商保存标记，同一供应商换授权也不再打扰", async () => {
    const stored = vi.spyOn(Storage.prototype, "setItem")
    const { setOpen } = panel(authorized, true)
    await click(keep)
    noButtons(all, keep)
    expect(enable).not.toHaveBeenCalled()
    expect(stored.mock.calls).toEqual([["llmio:chatgpt:session-affinity:dismissed:42", "1"]])
    setOpen(false)
    const same = nextRead()
    setOpen(true)
    await same(fastAccount)
    noButtons(all, keep)
    expect(preview).toHaveBeenCalledTimes(1)
    setOpen(false)
    read.mockResolvedValueOnce({ ...fastAccount, provider_id: 43 })
    setOpen(true)
    expect(await findButton(all)).toBeEnabled()
  })

  it("不能保存偏好时仍可关闭本次建议，并提示下次可能再次显示", async () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("blocked") })
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("blocked") })
    panel(authorized)
    await click(keep)
    noButtons(all, keep)
    expect(enable).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining("无法保存偏好"))
  })

  it("说明全部范围和缓存限制，取消不提交，确认只发送一次并显示实际更新数", async () => {
    const pending = deferNextInAct(enable)
    panel(authorized)
    await findButton(all)
    present(/该供应商有 3 条线路.*曾手动关闭.*不保证缓存命中/, /此浏览器不再为该供应商/)
    await click(all)
    expect(screen.getByRole("alertdialog")).toHaveTextContent(/3 条线路.*曾手动关闭.*停用线路.*不会重新启用/)
    await user.keyboard("{Escape}")
    expect(enable).not.toHaveBeenCalled()
    await click(all)
    const submit = await findButton(confirmAll)
    act(() => { submit.click(); submit.click() })
    expect(enable.mock.calls).toEqual([[authorized.authorized_at, suggestion.revision]])
    expect(button(all)).toBeDisabled()
    expect(button(keep)).toBeDisabled()
    await pending.resolve({ updated: 2 })
    expect(toast.success).toHaveBeenCalledWith("已为 2 条线路开启自动关联会话。")
    noButtons(all, keep)
  })

  it("读取失败可重试，写入失败必须重读版本并重新确认", async () => {
    preview.mockRejectedValueOnce(new Error("offline"))
    enable.mockRejectedValueOnce(new Error("conflict")).mockResolvedValueOnce({ updated: 1 })
    panel(authorized)
    expect(await screen.findByText(/无法核对线路/)).toBeVisible()
    noButtons(all, keep)
    await click("重试")
    await click(all)
    const reload = deferNextInAct(preview)
    await click(confirmAll)
    noButtons(all, keep, confirmAll)
    await reload.resolve({ count: 1, revision: "revision-b" })
    present(/该供应商有 1 条线路/)
    expect(enable).toHaveBeenCalledTimes(1)
    await click(all)
    await click(confirmAll)
    expect(enable.mock.calls).toEqual([
      [authorized.authorized_at, suggestion.revision],
      [authorized.authorized_at, "revision-b"],
    ])
  })

  it("提交中重开并切换账号，忽略旧回执并为新账号重新核对", async () => {
    const pending = deferNextInAct(enable)
    const { setOpen } = panel(fastAccount, true)
    await click(all)
    await click(confirmAll)
    setOpen(false)
    const next = nextRead()
    setOpen(true)
    await next(authorized)
    noButtons(all, keep)
    expect(preview).toHaveBeenCalledTimes(1)
    await pending.resolve({ updated: 3 })
    expect(toast.success).not.toHaveBeenCalled()
    expect(preview.mock.calls).toEqual([[authorizedAt], [authorized.authorized_at]])
    expect(button(all)).toBeEnabled()
  })

  it("授权变化时丢弃旧确认框，新账号只能确认自己的线路版本", async () => {
    await timedPanel({ ...fastAccount, syncing: true })
    await press(all)
    expect(button(confirmAll)).toBeEnabled()
    preview.mockResolvedValueOnce({ count: 1, revision: "revision-b" })
    await poll(authorized)
    noButtons(confirmAll)
    expect(enable).not.toHaveBeenCalled()
    expect(preview.mock.calls).toEqual([[authorizedAt], [authorized.authorized_at]])
    enable.mockResolvedValueOnce({ updated: 1 })
    await press(all)
    await press(confirmAll)
    expect(enable.mock.calls).toEqual([[authorized.authorized_at, "revision-b"]])
  })
})

describe("ChatGPT OAuth 面板 · 并发", () => {
  it.each([
    [0, 0, "网关并发 3（未限制）", "Fast 并发 2（未限制）"],
    [0, 4, "网关并发 3（未限制）", "Fast 并发 2/4"],
    [8, 0, "网关并发 3/8 · 排队 1/5", "Fast 并发 2（未限制）"],
    [8, 4, "网关并发 3/8 · 排队 1/5", "Fast 并发 2/4"],
  ] as const)("分别显示网关和 Fast 并发上限（%i、%i）", async (concurrency, fast_concurrency, gateway, fast) => {
    panel({ ...fastAccount, active: 3, concurrency, queued: 1, queue_size: 5, fast_active: 2, fast_concurrency })
    await screen.findByText("Fast")
    present(gateway, fast)
    if (concurrency === 0) absent(/排队/)
  })

  it("上限缺失时不显示并发或排队信息", async () => {
    panel({ ...fastAccount, active: 3, fast_active: 2 })
    await screen.findByText("Fast")
    absent(/网关并发/, /Fast 并发/, /排队/)
  })
})

describe("ChatGPT OAuth 面板 · 并发设置", () => {
  const settings = { concurrency: 8, fast_concurrency: 0, device_concurrency: 2, queue_size: 32, queue_seconds: 90 }
  const initial = { ...fastAccount, concurrency: 8, fast_concurrency: 8, queue_size: 32, concurrency_settings: settings }
  const save = api.saveChatgptConcurrency
  const entry = "并发设置"
  const field = (name: string) => screen.getByLabelText(name)
  const change = (name: string, value: string) => fireEvent.change(field(name), { target: { value } })

  it.each([
    { ...initial, connected: false },
    { ...initial, authorized_at: "" },
    { ...initial, authorized_at: zero },
    { ...initial, concurrency_settings: undefined },
  ])("缺少连接、有效授权时间或配置时不提供入口 %#", async state => {
    panel(state)
    await screen.findByText(/网关并发/)
    noButtons(entry)
  })

  it("读取配置而非有效值，清空总上限保留队列，保存一次后刷新有效值", async () => {
    const pending = deferNextInAct(save)
    panel(initial, true)
    await click(entry)
    expect(screen.getByRole("dialog", { name: entry })).toBeVisible()
    expect(field("总并发上限")).toHaveValue("8")
    expect(field("Fast 并发上限")).toHaveValue("")
    expect(field("单设备并发上限")).toHaveValue("2")
    expect(field("排队容量")).toHaveValue("32")
    expect(field("最长排队时间（秒）")).toHaveValue("90")
    change("总并发上限", "")
    change("Fast 并发上限", "1024")
    change("单设备并发上限", "")
    expect(field("排队容量")).toBeDisabled()
    expect(field("最长排队时间（秒）")).toBeDisabled()
    const submit = button("保存")
    act(() => { submit.click(); submit.click() })
    const updated = { ...settings, concurrency: 0, fast_concurrency: 1024, device_concurrency: 0 }
    expect(save.mock.calls).toEqual([[authorizedAt, updated]])
    expect(submit).toBeDisabled()
    await user.keyboard("{Escape}")
    expect(submit).toBeInTheDocument()
    read.mockResolvedValueOnce({ ...initial, concurrency: 0, active: 3, fast_concurrency: 1024, concurrency_settings: updated })
    await pending.resolve(updated)
    expect(await screen.findByText("网关并发 3（未限制）")).toBeVisible()
    present("Fast 并发 0/1024")
    expect(read).toHaveBeenCalledTimes(2)
    expect(screen.queryByRole("dialog", { name: entry })).not.toBeInTheDocument()
  })

  it("拒绝非法整数并定位错误，允许 Fast 配置高于总上限，写入失败保留草稿", async () => {
    panel(initial)
    await click(entry)
    change("总并发上限", "-1")
    change("Fast 并发上限", "1.5")
    change("单设备并发上限", "1025")
    change("排队容量", "0")
    change("最长排队时间（秒）", "")
    await click("保存")
    expect(save).not.toHaveBeenCalled()
    expect(field("总并发上限")).toHaveFocus()
    for (const name of ["总并发上限", "Fast 并发上限", "单设备并发上限", "排队容量", "最长排队时间（秒）"]) {
      expect(field(name)).toBeInvalid()
      expect(field(name)).toHaveAccessibleDescription(/1024/)
    }
    change("总并发上限", "1")
    change("Fast 并发上限", "4")
    change("单设备并发上限", "0")
    change("排队容量", "1024")
    change("最长排队时间（秒）", "1")
    save.mockRejectedValueOnce(new Error("offline"))
    await click("保存")
    expect(await screen.findByRole("alert")).toHaveTextContent(/保存/)
    expect(field("Fast 并发上限")).toHaveValue("4")
    expect(field("排队容量")).toHaveValue("1024")
    expect(save).toHaveBeenCalledWith(authorizedAt, {
      concurrency: 1, fast_concurrency: 4, device_concurrency: 0, queue_size: 1024, queue_seconds: 1,
    })
    expect(button("保存")).toBeEnabled()
  })

  it("恢复默认只修改草稿，取消后重新读取，保存时提交默认排队值", async () => {
    panel(initial)
    await click(entry)
    await click("恢复默认")
    expect(field("总并发上限")).toHaveValue("")
    expect(field("排队容量")).toHaveValue("20")
    await click("取消")
    expect(save).not.toHaveBeenCalled()
    await click(entry)
    expect(field("总并发上限")).toHaveValue("8")
    await click("恢复默认")
    const defaults = { concurrency: 0, fast_concurrency: 0, device_concurrency: 0, queue_size: 20, queue_seconds: 60 }
    save.mockResolvedValueOnce(defaults)
    await click("保存")
    expect(save.mock.calls).toEqual([[authorizedAt, defaults]])
  })

  it("保存后较新的轮询先返回时仍关闭表单，不用迟到的刷新覆盖新状态", async () => {
    await timedPanel({ ...initial, syncing: true })
    await press(entry)
    change("总并发上限", "7")
    const updated = { ...settings, concurrency: 7 }
    save.mockResolvedValueOnce(updated)
    const refresh = nextRead()
    await press("保存")
    await poll({ ...initial, concurrency_settings: updated, concurrency: 7, active: 3 })
    await refresh(initial)
    expect(screen.queryByRole("dialog", { name: entry })).not.toBeInTheDocument()
    present(/网关并发 3\/7/)
  })

  it("同一授权的轮询保留草稿，切换授权后忽略旧保存回执", async () => {
    const pending = deferNextInAct(save)
    await timedPanel({ ...initial, syncing: true })
    await press(entry)
    change("总并发上限", "7")
    await poll({ ...initial, syncing: true, active: 1 })
    expect(field("总并发上限")).toHaveValue("7")
    await press("保存")
    await poll({ ...initial, authorized_at: authorized.authorized_at })
    expect(screen.queryByRole("dialog", { name: entry })).not.toBeInTheDocument()
    await press(entry)
    expect(field("总并发上限")).toHaveValue("8")
    await pending.resolve({ ...settings, concurrency: 7 })
    expect(field("总并发上限")).toHaveValue("8")
    expect(toast.success).not.toHaveBeenCalled()
    expect(read).toHaveBeenCalledTimes(3)
  })
})

describe("ChatGPT OAuth 面板 · Fast", () => {
  it("只在确认额外消耗后测试，不重复发送，测试后刷新状态", async () => {
    const probe = deferNextInAct(api.testChatgptFast)
    const initial = {
      ...fastAccount,
      fast_active: 1,
      fast_concurrency: 2,
      models: [{ ...fastAccount.models[0], fast_status: "declared" as const }],
    }
    panel(initial)
    const test = await findButton("测试 Fast")
    expect(screen.getByText("Fast 并发 1/2")).toBeVisible()
    expect(screen.getByText(/上游声明支持/)).toBeVisible()
    await user.click(test)
    expect(screen.getByText(/额外订阅额度/)).toBeVisible()
    await user.keyboard("{Escape}")
    expect(api.testChatgptFast).not.toHaveBeenCalled()
    await user.click(test)
    await click("确认发送测试请求")
    expect(api.testChatgptFast).toHaveBeenCalledWith("test", authorizedAt)
    expect(test).toBeDisabled()
    await user.click(test)
    expect(api.testChatgptFast).toHaveBeenCalledTimes(1)
    read.mockResolvedValue({ ...initial, models: [{ ...initial.models[0], fast_status: "verified" }] })
    await probe.resolve({ fast_status: "verified" })
    expect(await screen.findByText("Fast: 已验证")).toBeVisible()
    expect(test).toBeEnabled()
  })

  it("Fast 测试失败后刷新账号退避状态，不再允许发送", async () => {
    api.testChatgptFast.mockRejectedValueOnce(new Error("Fast test unavailable"))
    panel(fastAccount)
    await click("测试 Fast")
    read.mockResolvedValue({ ...fastAccount, status: "limited", retry_at: after(60_000) })
    await click("确认发送测试请求")
    expect(await screen.findByText("请求受限")).toBeVisible()
    noButtons("测试 Fast")
    expect(api.testChatgptFast).toHaveBeenCalledTimes(1)
  })

  it("探测和状态刷新都失败时只允许重读，重开时发出的旧请求不能恢复测试入口", async () => {
    const probe = deferNextInAct(api.testChatgptFast)
    const { setOpen } = panel(fastAccount, true)
    await click("测试 Fast")
    await click("确认发送测试请求")
    setOpen(false)
    const stale = nextRead()
    read.mockRejectedValueOnce(new Error("offline"))
    setOpen(true)
    await probe.reject(new Error("Fast test unavailable"))
    expect(await screen.findByText("ChatGPT OAuth 状态加载失败")).toBeVisible()
    await stale(fastAccount)
    noButtons("测试 Fast")
    await click(/重试/)
    expect(await findButton("测试 Fast")).toBeEnabled()
    expect(api.testChatgptFast).toHaveBeenCalledTimes(1)
  })

  it("统计绑定面板授权，过期后清除旧数据并刷新账号，新账号需重新展开", async () => {
    const next = account({ authorized_at: "2026-12-23T10:00:00Z", email: "b***@example.com" })
    api.getFastStats.mockResolvedValueOnce(stats)
      .mockRejectedValueOnce(new Error("ChatGPT authorization changed"))
      .mockResolvedValueOnce({ ...stats, requests: 0 })
    read.mockResolvedValueOnce(account({ authorized_at: authorizedAt }))
    panel(next)
    const toggle = await findButton(statsButton)
    await user.click(toggle)
    expect(await screen.findByText("4 / 10 (40%)")).toBeVisible()
    await user.click(toggle)
    await user.click(toggle)
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2))
    expect(await screen.findByText(next.email)).toBeVisible()
    absent("4 / 10 (40%)")
    expect(api.getFastStats.mock.calls).toEqual([[authorizedAt], [authorizedAt]])
    await click(statsButton)
    expect(api.getFastStats).toHaveBeenLastCalledWith(next.authorized_at)
    expect(await screen.findByText(noStats)).toBeVisible()
  })

  it("受限时不允许测试，统计展开才读取，空日志不显示误导百分比", async () => {
    api.getFastStats.mockResolvedValueOnce({ ...stats, requests: 0 }).mockResolvedValueOnce(stats)
    panel({ ...fastAccount, status: "restricted" })
    const toggle = await findButton(statsButton)
    noButtons("测试 Fast")
    expect(api.getFastStats).not.toHaveBeenCalled()
    await user.click(toggle)
    expect(await screen.findByText(noStats)).toBeVisible()
    absent(/%/)
    await user.click(toggle)
    await user.click(toggle)
    expect(await screen.findByText("4 / 10 (40%)")).toBeVisible()
    for (const text of ["3 (75%)", "—", "222"]) expect(screen.getByText(text)).toBeVisible()
    expect(api.testChatgptFast).not.toHaveBeenCalled()
  })
})

describe("ChatGPT OAuth 面板 · 状态", () => {
  it("未启用时按原因提示，不要求默认手填加密密钥", async () => {
    panel({ enabled: false, status: "disabled", disabled_reason: "admin_required" })
    expect(await screen.findByText(/需要管理员 Token/)).toBeInTheDocument()
    present(/设置 TOKEN 后重启/)
    absent(/LLMIO_CREDENTIAL_ENCRYPTION_KEY/)
    noButtons(connect)
  })

  it.each([
    ["auto", /自动加密/, /\.credential\.key/, /必须先恢复该文件，不能直接重新授权/],
    ["custom", /自定义加密/, /LLMIO_CREDENTIAL_ENCRYPTION_KEY/, /必须先恢复原密钥/],
  ] as const)("未连接时可展开与收起 %s 加密备份说明", async (key_mode, mode, key, hint) => {
    panel({ key_mode })
    expect(await screen.findByText("未连接")).toBeInTheDocument()
    noButtons("更多操作")
    absent(mode, key)
    await click(/备份说明/)
    if (key_mode === "auto") expect(await screen.findByText(mode)).toBeInTheDocument()
    else expect((await screen.findAllByText(mode)).length).toBeGreaterThan(0)
    present(key, hint)
    await click(/备份说明/)
    await waitFor(() => absent(mode, key))
  })

  it.each([
    ["disabled", "未启用", false],
    ["disconnected", "未连接", false],
    ["connected", "已连接", true],
    ["reauthorize", "需要重新授权", false],
    ["limited", "请求受限", true],
    ["refresh_failed", "刷新失败", true],
    ["sync_failed", "同步失败", true],
    ["restricted", "账号受限", false],
    ["exhausted", "已达用量上限", false],
    ["unknown_state", "unknown_state", undefined],
  ] as const)("有目录时 %s 的状态文案和快速配置入口", async (value, label, setup) => {
    const enabled = value !== "disabled"
    const linked = enabled && value !== "disconnected"
    panel({ ...fastAccount, enabled, connected: linked, status: value, provider_id: linked ? 11 : 0 })
    expect(await screen.findByText(label)).toBeInTheDocument()
    if (setup === true) expect(button(quickSetup)).toBeEnabled()
    if (setup === false) noButtons(quickSetup)
    if (value === "refresh_failed") expect(button("刷新凭据")).toBeVisible()
  })

  it("状态读取失败时显示原文与重试入口", async () => {
    read.mockRejectedValueOnce(new Error("网关超时"))
    panel()
    expect(await screen.findByText("ChatGPT OAuth 状态加载失败")).toBeInTheDocument()
    present("网关超时")
    await click(/重试/)
    expect(await findButton(connect)).toBeInTheDocument()
  })

  it("已连接时直接展示账号与模型，隐藏无关信息，操作收进更多操作菜单", async () => {
    panel(account({
      email,
      authorized_at: authorizedAt,
      expires_at: "2026-12-23T09:00:00Z",
      last_refresh: authorized.authorized_at,
      models: [model],
      events: [{ time: authorized.authorized_at, action: "authorized" }],
    }))
    expect(await screen.findByText("已连接")).toBeInTheDocument()
    present(email, "GPT-5")
    for (const name of [quickSetup, "同步模型", "更多操作"]) expect(button(name)).toBeInTheDocument()
    noButtons("详细信息", "刷新凭据", "备份说明", "解除授权")
    externalLink("官方用量", "https://chatgpt.com/settings/usage")
    expect(screen.getByRole("link", { name: "用量分析" })).toHaveAttribute("href", "/analytics/chatgpt")
    expect(screen.queryByRole("link", { name: /ChatGPT 设置/ })).not.toBeInTheDocument()
    absent(/AllowAll Key/, "供应商 ID 42", "最后授权时间", "凭据过期时间", "上次刷新", "authorized", "授权事件")

    await click("更多操作")
    expect(await findButton("刷新凭据")).toBeInTheDocument()
    expect(button("备份说明")).toBeInTheDocument()
    expect(button("解除授权")).toBeInTheDocument()
    await click("刷新凭据")
    await waitFor(() => expect(api.refreshChatgpt).toHaveBeenCalledTimes(1))
    noButtons("解除授权")
    await waitFor(() => expect(button("同步模型")).toBeEnabled())
    await click("同步模型")
    await waitFor(() => expect(api.syncChatgpt).toHaveBeenCalledTimes(1))
  })

  it.each([zero, undefined])("不显示零值或缺失的同步时间：%s", async time => {
    panel(account({
      authorized_at: time ?? "",
      expires_at: time ?? "",
      last_refresh: time ?? "",
      synced_at: time,
      models: [model],
    }))
    expect(await screen.findByText("已连接")).toBeInTheDocument()
    present("GPT-5")
    absent(/0001/, /上次同步/, "供应商 ID 42")
  })

  it("账号模型直接展示标题、数量和有效同步时间", async () => {
    panel(account({
      synced_at: "2026-12-22T09:30:00Z",
      models: [model, { id: "gpt-6", name: "GPT-6" }],
    }))
    expect(await screen.findByText("已连接")).toBeInTheDocument()
    const title = screen.getByText(/账号模型/)
    expect(title.closest("section") ?? title.parentElement).toHaveTextContent(/(^|\D)2(\D|$)/)
    present("GPT-5", "GPT-6", /上次同步：/)
  })

  it.each([
    ["limited", "请求受限", 600_000, true],
    ["limited", "请求受限", -600_000, false],
    ["connected", "已连接", 600_000, false],
    ["exhausted", "已达用量上限", 60_000, false],
    ["temporary", "订阅暂不可用", 60_000, true],
  ] as const)("%s（%s）重试时间偏移 %i 毫秒", async (value, label, offset, retry) => {
    const code = "subscription_sharing_usage_unavailable"
    panel(account({
      status: value,
      retry_at: after(offset),
      events: [{ time: authorized.authorized_at, action: "upstream_sse", code }],
    }))
    expect(await screen.findByText(label)).toBeInTheDocument()
    if (retry) present(/下次重试：/)
    else absent(/下次重试/)
    if (value === "limited") present("ChatGPT 暂时限制了请求，请稍后重试。")
    if (value === "exhausted") expect(button("同步模型")).toBeEnabled()
    present(/subscription_sharing_usage_unavailable/)
  })

  it.each([true, false])("解除授权需确认，成功与失败都重读并刷新供应商：成功 %s", async success => {
    const reason = "local credentials cleared; revoke access in ChatGPT settings"
    const { onProvidersChanged } = panel(account())
    await click("更多操作")
    await click("解除授权")
    expect(await screen.findByText("解除 ChatGPT OAuth 授权？")).toBeInTheDocument()
    expect(api.disconnectChatgpt).not.toHaveBeenCalled()
    if (!success) api.disconnectChatgpt.mockRejectedValueOnce(new Error(reason))
    read.mockResolvedValueOnce(status())
    await click("确认解除")
    expect(await findButton(connect)).toBeInTheDocument()
    expect(api.disconnectChatgpt).toHaveBeenCalledTimes(1)
    expect(read).toHaveBeenCalledTimes(2)
    expect(onProvidersChanged).toHaveBeenCalledTimes(1)
    if (!success) expect(toast.error).toHaveBeenCalledWith(`解除授权失败：${reason}`)
  })

  it.each([
    ["刷新凭据", "refresh", "刷新失败", /自动刷新凭据失败/],
    ["同步模型", "sync", "同步失败", /模型列表未更新/],
  ] as const)("%s 失败后仍重取实际状态", async (action, kind, label, hint) => {
    panel(account())
    const request = kind === "refresh" ? api.refreshChatgpt : api.syncChatgpt
    if (kind === "refresh") await click("更多操作")
    await findButton(action)
    request.mockRejectedValueOnce(new Error(`${kind} unavailable`))
    read.mockResolvedValueOnce(account({ status: `${kind}_failed` }))
    await click(action)
    expect(await screen.findByText(label)).toBeInTheDocument()
    expect(request).toHaveBeenCalledTimes(1)
    expect(read).toHaveBeenCalledTimes(2)
    present(hint)
    if (action === "同步模型") expect(toast.error).toHaveBeenCalledWith("同步 ChatGPT 模型失败：sync unavailable")
  })

  it("账号资格或策略受限时不引导循环登录，并保留手动同步入口", async () => {
    panel(account({ status: "restricted" }))
    expect(await screen.findByText("账号受限")).toBeInTheDocument()
    present(/核对账号资格/)
    noButtons("重新授权", connect)
    expect(button("同步模型")).toBeEnabled()
    await click("同步模型")
    await waitFor(() => expect(api.syncChatgpt).toHaveBeenCalledTimes(1))
  })
})

async function timedPanel(initial: Partial<Status> = {}, open?: boolean) {
  vi.useFakeTimers()
  vi.setSystemTime(new Date("2026-12-23T10:00:00Z"))
  const view = panel(initial, open)
  await act(async () => {})
  return view
}

async function press(name: Label) {
  await act(async () => {
    fireEvent.click(button(name))
  })
}

const advance = (ms = 2000) => advanceTime(ms)

async function poll(next: Status, ms = 2000) {
  read.mockResolvedValueOnce(next)
  await advance(ms)
}

async function pair(initial: Partial<Status> = {}, lifetime?: number) {
  const view = await timedPanel(initial)
  if (lifetime) api.createChatgptPairing.mockResolvedValueOnce({ code: "PAIR-1", expires_at: after(lifetime) })
  await press(initial.status === "reauthorize" ? "重新授权" : connect)
  present("PAIR-1")
  return view
}

function expectConnected(view: ReturnType<typeof panel>) {
  absent("PAIR-1")
  present(email)
  expect(view.onProvidersChanged).toHaveBeenCalledTimes(1)
  expect(toast.success).toHaveBeenCalledWith(connected)
}

describe("ChatGPT OAuth 面板 · 配对与轮询", () => {
  it("首次加载与打开时的静默读取都失败后仍可重试", async () => {
    const first = deferNextInAct(read)
    read.mockRejectedValueOnce(new Error("静默刷新失败"))
    const view = panel({}, false)
    view.setOpen(true)
    expect(read).toHaveBeenCalledTimes(2)
    await first.reject(new Error("初始状态不可用"))
    present("初始状态不可用")
    await click("重试")
    expect(await findButton(connect)).toBeEnabled()
  })
  it("关闭弹窗后继续配对，重新打开时静默重读", async () => {
    const view = await timedPanel({}, true)
    const dialog = screen.getByRole("dialog", { name: "ChatGPT OAuth" })
    expect(dialog).toHaveAccessibleDescription("查看连接状态，管理 ChatGPT 账号授权。")
    expect(dialog).toHaveClass("grid-cols-1")
    expect(button(connect)).toBeInTheDocument()
    await press(connect)
    present("PAIR-1")
    view.setOpen(false)
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    read.mockResolvedValue(authorized)
    await advance()
    expect(read).toHaveBeenCalledTimes(2)
    expect(view.onProvidersChanged).toHaveBeenCalledTimes(1)
    expect(toast.success).toHaveBeenCalledWith(connected)
    expect(view.onStatusChange).toHaveBeenLastCalledWith(expect.objectContaining({ status: "connected", email }))
    await act(async () => view.setOpen(true))
    expect(read).toHaveBeenCalledTimes(3)
    expect(screen.getByRole("dialog")).toBeInTheDocument()
    present(email)
  })

  it("发起配对后展示配对码与运行命令，取消时调用 DELETE /pair", async () => {
    panel()
    await screen.findByText("未连接")
    for (const name of ["官方用量", "用量分析"]) {
      expect(screen.queryByRole("link", { name })).not.toBeInTheDocument()
    }
    await click(connect)
    const code = await screen.findByText("PAIR-1")
    expect(code).toBeInTheDocument()
    expect(code).toHaveClass("break-all")
    present(`llmio-auth -server ${window.location.origin}`, /请从源码构建 llmio-auth/)
    absent(/剩余有效时间/, /即将过期/)
    noButtons("下载助手")
    await click("取消授权")
    await waitFor(() => expect(api.cancelChatgptPairing).toHaveBeenCalledTimes(1))
    await waitFor(() => absent("PAIR-1"))
  })

  it.each([true, false])("取消失败后按重读结果保留或清除配对：仍在等待 %s", async pairing => {
    await pair()
    api.cancelChatgptPairing.mockRejectedValueOnce(new Error("offline"))
    read.mockResolvedValueOnce(status({ pairing }))
    await press("取消授权")
    expect(toast.error).toHaveBeenCalledWith("取消授权失败：offline")
    if (pairing) present("PAIR-1")
    else absent("PAIR-1")
  })

  it.each([false, true])("重授权只在等待结束且授权时间更新时成功：到期确认 %s", async final => {
    const view = await pair(reauthorize, final ? 3000 : undefined)
    await poll(account({ pairing: true, authorized_at: reauthorize.authorized_at }))
    present("PAIR-1")
    expect(view.onProvidersChanged).not.toHaveBeenCalled()
    expect(toast.success).not.toHaveBeenCalledWith(connected)
    if (final) await poll({ ...authorized, authorized_at: after(1000) }, 1000)
    else await poll({ ...authorized, models: [model] })
    expectConnected(view)
    absent("配对码已过期")
    expect(toast.error).not.toHaveBeenCalledWith(incomplete)
  })

  it.each([reauthorize.authorized_at, zero, ""])("配对结束时授权时间未更新或无效：%s", async authorized_at => {
    const view = await pair(reauthorize)
    await poll({ ...authorized, authorized_at })
    absent("PAIR-1")
    expect(view.onProvidersChanged).not.toHaveBeenCalled()
    expect(toast.success).not.toHaveBeenCalledWith(connected)
    expect(toast.error).toHaveBeenCalledWith(incomplete)
  })

  it.each([undefined, 2000])("领取后隐藏一次性码、复制与倒计时，仍可取消：期限 %s", async lifetime => {
    await pair({}, lifetime)
    read.mockResolvedValue(claimed)
    await advance()
    absent("PAIR-1")
    noButtons("复制配对码")
    present(/请重新发起授权/)
    expect(button("取消授权")).toBeInTheDocument()
    await advance(5000)
    absent(/过期/, /剩余有效时间/)
    await poll(status())
    expect(toast.error).toHaveBeenCalledWith("授权未完成，请重新发起授权。")
  })

  it("授权完成后继续轮询至同步结束，成功只通知一次", async () => {
    const view = await pair(reauthorize)
    await poll({ ...authorized, syncing: true })
    expectConnected(view)
    present(/正在同步可用模型/)
    await poll({ ...authorized, models: [model] })
    present("GPT-5")
    await advance()
    expect(read).toHaveBeenCalledTimes(3)
    expect(toast.success).toHaveBeenCalledTimes(1)
  })

  it("较早的轮询结果不会覆盖较新的手动刷新", async () => {
    await timedPanel(account({ syncing: true }))
    const stale = nextRead()
    await advance()
    const newer = nextRead()
    await press("更多操作")
    await press("刷新凭据")
    expect(read).toHaveBeenCalledTimes(3)
    await newer(account({ models: [{ id: "new-model", name: "New Model" }] }))
    await stale(account({ syncing: true, models: [{ id: "old-model", name: "Old Model" }] }))
    present("New Model")
    absent("Old Model", /正在同步可用模型/)
  })

  it("离开页面后忽略账号操作的回执", async () => {
    const view = await timedPanel(account())
    const sync = deferNextInAct(api.syncChatgpt)
    await press("同步模型")
    view.unmount()
    await sync.resolve(undefined)
    expect(read).toHaveBeenCalledTimes(1)
    expect(toast.success).not.toHaveBeenCalled()
  })

  it.each(["挂起", "失败"])("一次轮询%s不会阻塞后续授权", async kind => {
    const view = await pair()
    const stale = kind === "挂起" ? nextRead() : null
    if (!stale) read.mockRejectedValueOnce(new Error("offline"))
    await advance()
    present("PAIR-1")
    await poll(authorized)
    expectConnected(view)
    expect(read).toHaveBeenCalledTimes(3)
    if (stale) await stale(claimed)
    expectConnected(view)
  })

  it("重复轮询相同状态时不重复通知状态变更", async () => {
    const { onStatusChange } = await timedPanel(account({ syncing: true }))
    expect(onStatusChange).toHaveBeenCalledTimes(1)
    await advance(4000)
    expect(read).toHaveBeenCalledTimes(3)
    expect(onStatusChange).toHaveBeenCalledTimes(1)
    await poll(account())
    expect(onStatusChange).toHaveBeenCalledTimes(2)
    expect(onStatusChange).toHaveBeenLastCalledWith(expect.objectContaining({ syncing: false }))
  })
})

describe("ChatGPT OAuth 面板 · 到期与重试", () => {
  it("最后 60 秒提醒，到期只做一次最终确认，重试使用新期限", async () => {
    await pair({}, 65_000)
    read.mockResolvedValue(status({ pairing: true }))
    present("配对码剩余有效时间：1:05")
    await advance(10_000)
    present("配对码即将过期：0:55")
    await advance(54_000)
    read.mockClear()
    await advance(1000)
    expect(read).toHaveBeenCalledTimes(1)
    present("配对码已过期", "配对码已过期，请重新发起授权。")
    absent("等待完成授权", "授权成功后，页面会自动刷新。")
    await advance(5000)
    expect(read).toHaveBeenCalledTimes(1)
    api.createChatgptPairing.mockResolvedValueOnce({ code: "PAIR-2", expires_at: after(300_000) })
    await press("重新发起授权")
    present("PAIR-2", "配对码剩余有效时间：5:00")
    await advance()
    expect(read).toHaveBeenCalledTimes(2)
  })

  it.each(["失败", "无新授权"])("最终确认%s时保留过期重试卡", async result => {
    await pair({}, 1000)
    if (result === "失败") read.mockRejectedValueOnce(new Error("offline"))
    await advance(1000)
    present("配对码已过期")
    expect(button("重新发起授权")).toBeEnabled()
    expect(toast.error).not.toHaveBeenCalled()
  })

  it.each([1000, 3000])("重试后忽略旧配对的回执：期限 %i", async lifetime => {
    const view = await pair({}, lifetime)
    const stale = nextRead()
    if (lifetime > 2000) {
      await advance()
      read.mockRejectedValueOnce(new Error("offline"))
    }
    await advance(1000)
    api.createChatgptPairing.mockResolvedValueOnce({ code: "PAIR-2", expires_at: after(60_000) })
    await press("重新发起授权")
    await stale(lifetime > 2000 ? authorized : claimed)
    expect(view.onStatusChange).toHaveBeenCalledTimes(1)
    expect(view.onProvidersChanged).not.toHaveBeenCalled()
    present("PAIR-2")
    expect(button("复制配对码")).toBeEnabled()
  })
})

describe("ChatGPT OAuth 面板 · 本机直接授权", () => {
  async function localLogin() {
    const view = await timedPanel({ local_login: true })
    await press("本机直接授权")
    return view
  }

  it("只在新标签页打开校验过的官方地址，可取消，不显示查询参数", async () => {
    await localLogin()
    absent("未连接", /state=ok/, /oauth\/authorize/)
    expect(api.createChatgptLocalLogin).toHaveBeenCalledTimes(1)
    externalLink(openOfficial, officialUrl)
    present("官方授权域名：auth.openai.com")
    await press("取消授权")
    expect(api.cancelChatgptPairing).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole("link", { name: openOfficial })).not.toBeInTheDocument()
  })

  it.each([
    "https://evil.example/oauth/authorize",
    "http://auth.openai.com/",
    "https://user:pass@auth.openai.com/",
    "https://auth.openai.com:444/",
    "/oauth/authorize",
  ])("拒绝非官方授权地址 %s", async url => {
    api.createChatgptLocalLogin.mockResolvedValueOnce({ url })
    await localLogin()
    expect(toast.error).toHaveBeenCalledWith("服务端返回的授权地址无效，已拒绝打开。")
    expect(screen.queryByRole("link", { name: openOfficial })).not.toBeInTheDocument()
  })

  it("轮询本机授权直到完成并通知供应商刷新", async () => {
    const view = await localLogin()
    expect(screen.getByRole("link", { name: openOfficial })).toBeInTheDocument()
    await poll({ ...claimed, local_login: true, local_pending: true })
    expect(screen.getByRole("link", { name: openOfficial })).toBeInTheDocument()
    await poll({ ...authorized, local_login: true })
    expect(screen.queryByRole("link", { name: openOfficial })).not.toBeInTheDocument()
    expectConnected(view)
  })

  it("本机模式进入助手授权后才展开下载", async () => {
    await timedPanel({ local_login: true, helpers: ["llmio-auth-linux-amd64"] })
    expect(button("本机直接授权")).toBeInTheDocument()
    expect(button(/命令行助手授权/)).toBeInTheDocument()
    noButtons("下载助手")
    await press(/命令行助手授权/)
    present("PAIR-1")
    expect(button("下载助手")).toBeInTheDocument()
    await press("下载助手")
    expect(api.fetchChatgptHelper).toHaveBeenCalledWith("llmio-auth-linux-amd64")
  })
})

describe("ChatGPT OAuth 面板 · 助手下载与平台命令", () => {
  const linux = "llmio-auth-linux-amd64"
  const mac = "llmio-auth-darwin-amd64"
  const command = (name: string) => `chmod +x ./${name} && ./${name} -server ${window.location.origin}`

  it("按受控平台生成 chmod 命令并下载对应文件", async () => {
    const createObjectURL = vi.fn(() => "blob:helper")
    const revokeObjectURL = vi.fn()
    vi.stubGlobal("URL", class extends URL {
      static createObjectURL = createObjectURL
      static revokeObjectURL = revokeObjectURL
    })
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {})
    await pair({ helpers: [linux, "../evil", "llmio-auth-linux-amd64.exe"] })
    present(command(linux))
    await press("下载助手")
    expect(api.fetchChatgptHelper).toHaveBeenCalledWith(linux)
    expect(createObjectURL).toHaveBeenCalledWith(expect.any(Blob))
    expect(clickSpy).toHaveBeenCalledTimes(1)
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:helper")
  })

  it("Windows 命令使用 PowerShell 的 .\\ 前缀", async () => {
    vi.spyOn(navigator, "platform", "get").mockReturnValue("Win32")
    await pair({ helpers: ["llmio-auth-windows-amd64.exe"] })
    present(`.\\llmio-auth-windows-amd64.exe -server ${window.location.origin}`)
  })

  it("配对步骤纵向排列，平台可切换，命令横滚不折词并显示复制反馈", async () => {
    panel({ helpers: [linux, mac] })
    await click(connect)
    absent("未连接")
    expect(screen.getAllByText(/^[123]\. /).map(node => node.textContent)).toEqual([
      "1. 下载命令行助手",
      "2. 运行命令",
      "3. 输入配对码",
    ])
    const code = screen.getByText(command(linux))
    expect(code).toHaveClass("overflow-x-auto", "whitespace-nowrap")
    expect(code).not.toHaveClass("break-all")
    await click("复制命令")
    await waitFor(() => expect(copyToClipboard).toHaveBeenCalledWith(command(linux)))
    expect(await findButton("已复制")).toBeInTheDocument()
    await user.click(screen.getByRole("combobox", { name: "系统" }))
    await user.click(await screen.findByRole("option", { name: "macOS" }))
    expect(await screen.findByText(command(mac))).toBeInTheDocument()
    await click("下载助手")
    await waitFor(() => expect(api.fetchChatgptHelper).toHaveBeenCalledWith(mac))
  })
})
