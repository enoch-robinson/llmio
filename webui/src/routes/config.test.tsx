import { act, fireEvent, render, screen, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { toast } from "sonner"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { deferred, deferNext, deferNextInAct } from "@/test/async"
import { CompressionCard } from "@/routes/compression-card"
import ConfigPage from "@/routes/config"
import { ModelAutofillCard } from "@/routes/model-autofill-card"
import {
  estimateReclaim,
  estimateVacuumSec,
  hasRoomForVacuum,
  RECLAIM_BUDGET_SEC,
  RECLAIM_PAGES_PER_BATCH,
  RECLAIM_PAGES_PER_SEC,
  vacuumNeedBytes,
  VACUUM_BYTES_PER_SEC,
  VACUUM_DISK_MARGIN,
} from "@/lib/compression"
import * as api from "@/lib/api"
import {
  type AnthropicCountTokens,
  type CompressionDBStats,
  type CompressionStatus,
  type LogCleanupPolicy,
  type LogCleanupRecord,
  type ModelAutofillPolicy,
  type ReclaimState,
} from "@/lib/api"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

vi.mock("@/lib/api", () => ({
  configAPI: {
    getConfig: vi.fn(),
    updateConfig: vi.fn(),
  },
  // 自动填写在初始化时读取模块常量，整模块 mock 也要提供它。
  defaultModelAutofillPolicy: {
    enabled: true,
    overwrite: false,
    allow_deprecated: false,
    sources: ["vercel", "huggingface", "models.dev", "litellm"],
  },
  getCleanupHistory: vi.fn(),
  testCountTokens: vi.fn(),
  getPeakCalendar: vi.fn(),
  getCompression: vi.fn(),
  runCompression: vi.fn(),
  pauseCompression: vi.fn(),
  rollbackCompression: vi.fn(),
  updateCompressionPolicy: vi.fn(),
  reclaimStorage: vi.fn(),
  stopReclaim: vi.fn(),
  updateReclaimPolicy: vi.fn(),
  vacuumStorage: vi.fn(),
}))

const mocked = vi.mocked({ ...api, ...api.configAPI })

const connection = {
  base_url: "https://saved.example.com",
  api_key: "test-key",
  version: "2023-06-01",
}

function row(name: string) {
  return within(screen.getByRole("group", { name }))
}

function config(value: unknown) {
  return { key: "k", value: value === "" ? "" : JSON.stringify(value) }
}

function historyRecord(over: Partial<LogCleanupRecord> = {}): LogCleanupRecord {
  return {
    ID: 1,
    CreatedAt: "2026-09-01T03:00:00Z",
    Source: "scheduled",
    Type: "days",
    RetentionDays: 30,
    DeletedCount: 12,
    DurationMs: 42,
    ...over,
  }
}

function historyPage(records: LogCleanupRecord[]) {
  return { data: records, total: records.length, page: 1, page_size: 10, pages: 1 }
}

function renderPage() {
  return render(
    <MemoryRouter>
      <ConfigPage />
    </MemoryRouter>
  )
}

const idleState: CompressionStatus["state"] = {
  status: "idle",
  last_id: 0,
  max_id: 0,
  total_rows: 0,
  scanned: 0,
  packed: 0,
  skipped: 0,
  bytes_before: 0,
  bytes_after: 0,
  bytes_total: 0,
  attempts: 0,
  last_error: "",
  started_at: "",
  finished_at: "",
}

const sqlite: NonNullable<CompressionStatus["sqlite"]> = {
  journal: "wal",
  wal_bytes: 1048576,
  auto_checkpoint_pages: 1000,
  connections: 4,
  waiting: 0,
  billing_queue: 0,
  samples: 512,
  wait_p99_us: 1250,
  hold_p99_us: 8750,
  busy: 2,
  retries: 1,
  billing_retries: 2,
  billing_failures: 0,
}

const reclaimable = { auto_vacuum: 2, freelist_count: 336_000 }

type CompressionFixture = Omit<Partial<CompressionStatus>, "db" | "state" | "reclaim"> & {
  db?: Partial<CompressionDBStats> | null
  state?: Partial<CompressionStatus["state"]>
  reclaim?: Partial<ReclaimState>
}

// 其他卡片的断言不应碰巧命中压缩读数，默认用空库。
function compressionStatus({ db, state, reclaim, ...over }: CompressionFixture = {}): CompressionStatus {
  return {
    policy: {
      enabled: false,
      batch_rows: 64,
      batch_bytes: 32 * 1024 * 1024,
      quiesce_sec: 60,
      batch_interval_ms: 0,
    },
    state: { ...idleState, ...state },
    decompress_state: { ...idleState },
    backup: { path: "", size: 0, mtime: "", at: "", source: "missing" },
    db: db === null ? null : {
      path: "/tmp/llmio.db",
      file_size: 0,
      page_size: 4096,
      page_count: 0,
      freelist_count: 0,
      // 0 表示未知，会触发重整的空间保护。
      disk_free_bytes: 2 ** 40,
      auto_vacuum: 0,
      rows: 0,
      pending_rows: 0,
      framed_rows: 0,
      block_rows: 0,
      block_group_rows: 0,
      block_group_bytes: 0,
      stats_at: 0,
      stale: false,
      ...db,
    },
    running: false,
    reclaiming: false,
    reclaiming_kind: "",
    reclaim_stopping: false,
    // 定时回收占写锁，默认关闭。
    reclaim_policy: { enabled: false, min_bytes: 256 * 1024 ** 2, check_interval_sec: 3600 },
    reclaim: {
      status: "idle",
      kind: "",
      source: "",
      continuous: false,
      rounds: 0,
      page_size: 0,
      freed_pages: 0,
      freed_bytes: 0,
      file_size_before: 0,
      file_size_after: 0,
      freelist_before: 0,
      freelist_after: 0,
      calls: 0,
      batch_size: 0,
      duration_ms: 0,
      started_at: "",
      finished_at: "",
      stop_reason: "",
      last_error: "",
      ...reclaim,
    },
    ...over,
  }
}

function configReplies(values: {
  anthropic_count_tokens?: Partial<AnthropicCountTokens> | Error
  log_cleanup_policy?: Partial<LogCleanupPolicy> | Error
  model_autofill_policy?: Partial<ModelAutofillPolicy> | Error
} = {}) {
  const replies: Record<string, unknown> = values
  mocked.getConfig.mockImplementation(async key => {
    const value = replies[key] ?? ""
    if (value instanceof Error) throw value
    return config(value)
  })
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.updateConfig.mockResolvedValue(config(""))
  configReplies()
  mocked.getCleanupHistory.mockResolvedValue(historyPage([]))
  mocked.getPeakCalendar.mockResolvedValue({
    timezone: "Asia/Shanghai",
    weekdays: [1, 2, 3, 4, 5],
    dateOverrides: {},
  })
  mocked.getCompression.mockResolvedValue(compressionStatus())
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("系统配置页 · 加载", () => {
  it("慢请求不阻塞另一项，旧清理策略缺少天数时沿用后端默认值", async () => {
    const pending = deferred<ReturnType<typeof config>>()
    mocked.getConfig.mockImplementation(async key => {
      if (key === "anthropic_count_tokens") return pending.promise
      return config(key === "log_cleanup_policy" ? { enabled: true } : "")
    })
    renderPage()
    expect(await screen.findByText("已启用 · 保留最近 30 天")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "编辑清理" })).toBeEnabled()
    const anthropic = row("Anthropic 令牌计数")
    expect(anthropic.getByRole("status")).toHaveTextContent("加载中")
    expect(anthropic.getByRole("button", { name: "编辑配置" })).toBeDisabled()
    await act(async () => pending.resolve(config("")))
    expect(anthropic.getByText("未配置")).toBeInTheDocument()
    expect(anthropic.getByRole("button", { name: "编辑配置" })).toBeEnabled()
  })
  it("读取未落地时声明正在加载，不说未配置", async () => {
    mocked.getConfig.mockReturnValue(new Promise(() => {}))

    renderPage()

    for (const [title, edit] of [["Anthropic 令牌计数", "编辑配置"], ["日志定时清理", "编辑清理"]]) {
      expect(row(title).getByRole("status")).toHaveTextContent("加载中")
      expect(row(title).getByRole("button", { name: edit })).toBeDisabled()
    }
    await screen.findByText("自动迁移：未启用")
    expect(screen.queryByText("未配置")).not.toBeInTheDocument()
  })
})

describe("系统配置页 · 空", () => {
  it("未配置时不显示连接测试，清理未启用时不显示保留期", async () => {
    renderPage()

    expect(await screen.findByText("未配置")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "测试连接" })).not.toBeInTheDocument()
    expect(screen.getByText("未启用")).toBeInTheDocument()
    expect(screen.queryByText(/保留最近 30 天/)).not.toBeInTheDocument()
    await userEvent.setup().click(row("日志定时清理").getByRole("button", { name: "编辑清理" }))
    expect(await screen.findByText(/永久删除/)).toBeInTheDocument()
  })
})

describe("系统配置页 · 存量兼容", () => {
  it.each([
    [{}, false, 30],
    [{ retention_days: 9 }, false, 9],
    [{ enabled: true, retention_days: 0 }, true, 30],
    [{ enabled: true, retention_days: -7 }, true, 30],
  ] as const)("清理策略 %j 按服务端规则补齐，不自动写回", async (policy, enabled, days) => {
    const user = userEvent.setup()
    configReplies({ log_cleanup_policy: policy })
    renderPage()
    const cleanup = row("日志定时清理")
    const summary = enabled ? "已启用 · 保留最近 30 天" : "未启用"
    expect(await cleanup.findByText(summary)).toBeInTheDocument()
    await user.click(cleanup.getByRole("button", { name: "编辑清理" }))
    const dialog = within(await screen.findByRole("dialog"))
    expect(dialog.getByRole("switch")).toHaveAttribute("aria-checked", String(enabled))
    expect(dialog.getByRole("spinbutton")).toHaveValue(days)
    expect(mocked.updateConfig).not.toHaveBeenCalled()
    await user.click(dialog.getByRole("button", { name: "保存" }))
    expect(mocked.updateConfig).toHaveBeenCalledWith("log_cleanup_policy", { enabled, retention_days: days })
  })

  it("清理提交只接受正整数天数，修正后才提交", async () => {
    const user = userEvent.setup()
    renderPage()
    const cleanup = row("日志定时清理")
    await cleanup.findByText("未启用")
    await user.click(cleanup.getByRole("button", { name: "编辑清理" }))
    const dialog = within(await screen.findByRole("dialog"))
    const input = dialog.getByRole("spinbutton")
    const save = dialog.getByRole("button", { name: "保存" })
    for (const days of ["1.5", "0", "-1", ""]) {
      fireEvent.change(input, { target: { value: days } })
      await user.click(save)
      expect(await dialog.findByText("保留天数必须是正整数")).toBeInTheDocument()
      expect(input).toHaveAttribute("aria-invalid", "true")
      expect(mocked.updateConfig).not.toHaveBeenCalled()
    }
    await user.type(input, "1")
    await user.click(save)
    expect(mocked.updateConfig).toHaveBeenCalledTimes(1)
    expect(mocked.updateConfig).toHaveBeenCalledWith("log_cleanup_policy", { enabled: false, retention_days: 1 })
  })

  it.each([
    { base_url: connection.base_url },
    { base_url: connection.base_url, api_key: connection.api_key },
    { ...connection, api_key: "" },
    { api_key: connection.api_key, version: connection.version },
  ])("旧令牌配置缺字段或有空串时能补齐，未补齐前不提交 #%#", async (stored: Partial<AnthropicCountTokens>) => {
    const user = userEvent.setup()
    configReplies({ anthropic_count_tokens: stored })
    renderPage()
    const anthropic = row("Anthropic 令牌计数")
    expect(await anthropic.findByText("连接信息不完整，请编辑补齐。")).toBeInTheDocument()
    const edit = anthropic.getByRole("button", { name: "编辑配置" })
    expect(edit).toBeEnabled()
    expect(anthropic.queryByRole("button", { name: "测试连接" })).not.toBeInTheDocument()
    await user.click(edit)
    const dialog = within(await screen.findByRole("dialog"))
    const save = dialog.getByRole("button", { name: "保存" })
    await user.click(save)
    expect(mocked.updateConfig).not.toHaveBeenCalled()
    const fields = [
      ["base_url", "Base URL"],
      ["api_key", "API Key"],
      ["version", "API Version"],
    ] as const
    for (const [name, label] of fields) {
      const field = dialog.getByLabelText(label)
      expect(field).toHaveValue(stored[name] ?? "")
      if (!stored[name]) fireEvent.change(field, { target: { value: connection[name] } })
    }
    await user.click(save)
    expect(mocked.updateConfig).toHaveBeenCalledWith("anthropic_count_tokens", connection)
  })
})

describe("系统配置页 · 错误", () => {
  it("令牌计数读取失败时保留已知清理策略，只禁止编辑未知项", async () => {
    configReplies({
      anthropic_count_tokens: new Error("500 internal error"),
      log_cleanup_policy: { enabled: true, retention_days: 7 },
    })
    renderPage()

    expect(await screen.findByText("500 internal error")).toBeInTheDocument()
    expect(screen.getByText("已启用 · 保留最近 7 天")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "编辑清理" })).toBeEnabled()
    expect(screen.getByText("Anthropic 令牌计数")).toBeInTheDocument()
    expect(screen.getByText("读取失败，状态未知")).toBeInTheDocument()
    expect(screen.queryByText("未配置")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "测试连接" })).not.toBeInTheDocument()
    const edit = row("Anthropic 令牌计数").getByRole("button", { name: "编辑配置" })
    expect(edit).toBeDisabled()
    await userEvent.setup().click(edit)
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(mocked.updateConfig).not.toHaveBeenCalled()
  })

  it("两项都失败时只重试目标项，成功后恢复编辑，另一项仍可重试", async () => {
    const user = userEvent.setup()
    configReplies({
      anthropic_count_tokens: new Error("count unavailable"),
      log_cleanup_policy: new Error("log_cleanup_policy"),
    })
    renderPage()
    const anthropic = row("Anthropic 令牌计数")
    const cleanup = row("日志定时清理")
    expect(await anthropic.findByRole("alert")).toHaveTextContent("请重试，读取成功后才能编辑。")
    expect(cleanup.getByRole("alert")).toHaveTextContent("log_cleanup_policy")
    expect(cleanup.getByRole("button", { name: "编辑清理" })).toBeDisabled()
    expect(cleanup.getByRole("button", { name: "查看清理历史" })).toBeEnabled()
    expect(cleanup.queryByText("未启用")).not.toBeInTheDocument()
    configReplies({
      anthropic_count_tokens: connection,
      log_cleanup_policy: { enabled: true, retention_days: 7 },
    })
    mocked.getConfig.mockClear()
    await user.click(anthropic.getByRole("button", { name: /重试/ }))
    expect(await anthropic.findByText("已配置 · saved.example.com")).toBeInTheDocument()
    expect(anthropic.queryByRole("alert")).not.toBeInTheDocument()
    expect(anthropic.getByRole("button", { name: "编辑配置" })).toBeEnabled()
    expect(mocked.getConfig.mock.calls).toEqual([["anthropic_count_tokens"]])
    await user.click(cleanup.getByRole("button", { name: /重试/ }))
    expect(await cleanup.findByText("已启用 · 保留最近 7 天")).toBeInTheDocument()
    expect(cleanup.queryByRole("alert")).not.toBeInTheDocument()
    expect(mocked.getConfig.mock.calls).toEqual([["anthropic_count_tokens"], ["log_cleanup_policy"]])
  })

  it.each([
    ["anthropic_count_tokens", "Anthropic 令牌计数", "编辑配置", "{bad-secret"],
    ["log_cleanup_policy", "日志定时清理", "编辑清理", "{bad-secret"],
    ["anthropic_count_tokens", "Anthropic 令牌计数", "编辑配置", "null"],
    ["log_cleanup_policy", "日志定时清理", "编辑清理", '{"enabled":"false"}'],
    ["log_cleanup_policy", "日志定时清理", "编辑清理", '{"retention_days":1.5}'],
    ["log_cleanup_policy", "日志定时清理", "编辑清理", '{"retention_days":"7"}'],
    ["log_cleanup_policy", "日志定时清理", "编辑清理", "null"],
    ["log_cleanup_policy", "日志定时清理", "编辑清理", '{"other":true}'],
    ["anthropic_count_tokens", "Anthropic 令牌计数", "编辑配置", '{"other":true}'],
    ["anthropic_count_tokens", "Anthropic 令牌计数", "编辑配置", '{"api_key":123}'],
  ])("%s 格式错误时不能用默认值覆盖：%s %s %s", async (broken, title, edit, value) => {
    mocked.getConfig.mockImplementation(async key => key === broken ? { key, value } : config(""))
    renderPage()
    expect(await row(title).findByRole("alert")).toHaveTextContent("已保存的配置格式无效。")
    expect(row(title).getByRole("button", { name: edit })).toBeDisabled()
    expect(document.body).not.toHaveTextContent("bad-secret")
    expect(screen.getByText(broken === "log_cleanup_policy" ? "未配置" : "未启用")).toBeInTheDocument()
  })

  it("清理重试期间可编辑连接，重试完成不覆盖草稿，保存失败后可再次提交", async () => {
    const user = userEvent.setup()
    configReplies({
      anthropic_count_tokens: connection,
      log_cleanup_policy: new Error("无法读取清理"),
    })
    renderPage()
    const cleanup = row("日志定时清理")
    await cleanup.findByRole("alert")
    expect(screen.getByRole("button", { name: "测试连接" })).toBeEnabled()
    const pending = deferNext(mocked.getConfig)
    await user.click(cleanup.getByRole("button", { name: /重试/ }))
    expect(cleanup.getByRole("status")).toHaveTextContent("加载中")
    expect(cleanup.getByRole("button", { name: "编辑清理" })).toBeDisabled()
    await user.click(row("Anthropic 令牌计数").getByRole("button", { name: "编辑配置" }))
    const dialog = within(await screen.findByRole("dialog"))
    const input = dialog.getByDisplayValue(connection.base_url)
    const base_url = "https://new.example.com"
    await user.clear(input)
    await user.paste(base_url)
    await act(async () => pending.resolve(config({ enabled: true, retention_days: 7 })))
    mocked.updateConfig.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(config(""))
    const save = dialog.getByRole("button", { name: "保存" })
    await user.click(save)
    expect(await dialog.findByRole("alert")).toHaveTextContent("Anthropic 令牌计数配置保存失败")
    expect(toast.error).toHaveBeenCalledWith("Anthropic 令牌计数配置保存失败，草稿已保留。")
    expect(toast.success).not.toHaveBeenCalled()
    expect(input).toHaveValue(base_url)
    expect(screen.getByText("已配置 · saved.example.com")).toBeInTheDocument()
    await user.click(save)
    expect(mocked.updateConfig).toHaveBeenLastCalledWith("anthropic_count_tokens", { ...connection, base_url })
    expect(await screen.findByText("已配置 · new.example.com")).toBeInTheDocument()
    expect(toast.success).toHaveBeenCalledWith("Anthropic 令牌计数配置已保存")
    expect(cleanup.getByText("已启用 · 保留最近 7 天")).toBeInTheDocument()
  })

  it("重新打开清理历史后，上一轮的迟到响应不能覆盖新记录", async () => {
    const user = userEvent.setup()
    const old = deferNextInAct(mocked.getCleanupHistory)
    mocked.getCleanupHistory.mockResolvedValueOnce(historyPage([historyRecord()]))
    renderPage()
    const history = row("日志定时清理").getByRole("button", { name: "查看清理历史" })
    await user.click(history)
    await user.keyboard("{Escape}")
    await user.click(history)
    const dialog = within(await screen.findByRole("dialog"))
    await dialog.findByText("12")
    await old.resolve(historyPage([]))
    expect(dialog.getByText("12")).toBeInTheDocument()
  })

  it("清理历史失败时保留原文而不显示空，重试就地恢复记录", async () => {
    const user = userEvent.setup()
    mocked.getCleanupHistory.mockRejectedValueOnce(new Error("历史服务不可用"))
    renderPage()
    await user.click(row("日志定时清理").getByRole("button", { name: "查看清理历史" }))
    const dialog = within(await screen.findByRole("dialog"))
    expect(await dialog.findByText("清理历史加载失败")).toBeInTheDocument()
    expect(dialog.getByText("历史服务不可用")).toBeInTheDocument()
    expect(dialog.queryByText("暂无数据")).not.toBeInTheDocument()

    mocked.getCleanupHistory.mockResolvedValue(historyPage([historyRecord(), historyRecord({
      ID: 2, DeletedCount: 128, DurationMs: 0,
    })]))
    await user.click(dialog.getByRole("button", { name: /重试/ }))
    expect(await dialog.findByText("12")).toBeInTheDocument()
    expect(dialog.queryByText("清理历史加载失败")).not.toBeInTheDocument()
    const record = within(dialog.getByRole("row", { name: /128/ }))
    expect(record.getByText("定时清理")).toBeInTheDocument()
    expect(record.getByText("128")).toBeInTheDocument()
    expect(record.getByText("-")).toBeInTheDocument()
  })
})

describe("系统配置页 · 数据库压缩", () => {
  const MiB = 1024 ** 2
  const GiB = 1024 ** 3
  const roomy = { ...reclaimable, file_size: GiB, disk_free_bytes: 8 * GiB }
  const small = { auto_vacuum: 2, freelist_count: 1000 }
  const halfway = { pending_rows: 60, framed_rows: 40, file_size: MiB }
  const backup = { path: "/tmp/llmio.db.bak", size: 0, mtime: "", at: "", source: "missing" } as const
  type Text = string | RegExp

  function visible(...texts: Text[]) {
    for (const text of texts) expect(screen.getByText(text)).toBeInTheDocument()
  }

  function absent(...texts: Text[]) {
    for (const text of texts) expect(screen.queryByText(text)).not.toBeInTheDocument()
  }

  function button(name: Text) {
    return screen.getByRole("button", { name })
  }

  function withCompression(over: CompressionFixture) {
    mocked.getCompression.mockResolvedValue(compressionStatus(over))
  }

  async function show(over: CompressionFixture = {}) {
    const user = userEvent.setup()
    withCompression(over)
    await act(async () => { render(<CompressionCard />) })
    const header = document.querySelector<HTMLElement>('[data-slot="card-header"]')
    if (!header) throw new Error("缺少数据库压缩卡片标题栏")
    await within(header).findByRole("button", { name: "调整策略" })
    const click = (name: Text) => user.click(button(name))
    async function open(name: Text) {
      await click(name)
      return within(await screen.findByRole("dialog"))
    }
    async function tooltip(name: Text) {
      await user.hover(button(name))
      return screen.findByRole("tooltip")
    }
    return { user, click, open, tooltip }
  }

  afterEach(() => {
    vi.useRealTimers()
  })

  function usePollingClock() {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] })
    return () => act(() => vi.advanceTimersByTimeAsync(2000))
  }

  it.each([
    ["开始迁移", "确认无备份并继续", mocked.runCompression, "启动迁移失败"],
    ["回滚为明文", "确认回滚", mocked.rollbackCompression, "回滚失败"],
    [/^回收 /, "开始回收", mocked.reclaimStorage, "回收失败"],
    ["立即重整", "开始重整", mocked.vacuumStorage, "重整失败"],
    ["暂停", null, mocked.pauseCompression, "暂停失败"],
    ["停止", null, mocked.stopReclaim, "停止回收失败"],
  ] as const)("%s 请求失败保留操作入口，不刷新状态", async (name, confirm, request, failure) => {
    request.mockRejectedValueOnce(new Error("busy"))
    const { user, click, open } = await show({
      running: name === "暂停",
      reclaiming: name === "停止",
      db: { ...reclaimable, framed_rows: 1 },
    })
    if (name === "回滚为明文") await click("更多操作")
    if (confirm) {
      const dialog = await open(name)
      await user.click(dialog.getByRole("button", { name: confirm }))
    } else {
      await click(name)
    }
    expect(request).toHaveBeenCalledTimes(1)
    expect(toast.error).toHaveBeenCalledWith(`${failure}: busy`)
    expect(mocked.getCompression).toHaveBeenCalledTimes(1)
    expect(button(confirm ?? name)).toBeEnabled()
  })

  it.each([
    ["迁移", { running: true }, "暂停"],
    ["回收", { reclaiming: true, reclaim: { kind: "vacuum" } }, "停止"],
    ["重整", { reclaiming: true, reclaiming_kind: "vacuum" }, "重整中"],
    ["仅历史记录", { state: { status: "running" }, reclaim: { status: "running" } }, null],
  ] as const)("首次读取失败后重试：%s 按实际运行状态轮询", async (_, fixture, active) => {
    const tick = usePollingClock()
    const user = userEvent.setup()
    mocked.getCompression.mockRejectedValueOnce(new Error("locked"))
    withCompression(fixture)
    render(<CompressionCard />)
    await user.click(await screen.findByRole("button", { name: "重试" }))
    expect(mocked.getCompression).toHaveBeenCalledTimes(2)
    if (active) expect(button(active)).toBeInTheDocument()
    else visible("正在统计待迁移行…")
    withCompression({})
    await tick()
    expect(mocked.getCompression).toHaveBeenCalledTimes(active ? 3 : 2)
    if (active) expect(screen.queryByRole("button", { name: active })).not.toBeInTheDocument()
    await tick()
    expect(mocked.getCompression).toHaveBeenCalledTimes(active ? 3 : 2)
  })

  it("启动首刷尚未运行时继续轮询，读失败后重试，两类任务各自收尾", async () => {
    const tick = usePollingClock()
    const { user, open } = await show({ reclaiming: true })
    const dialog = await open("开始迁移")
    await user.click(dialog.getByRole("button", { name: "确认无备份并继续" }))
    expect(mocked.getCompression).toHaveBeenCalledTimes(2)
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    mocked.getCompression.mockRejectedValueOnce(new Error("locked"))
    await tick()
    visible("读取压缩状态失败", "locked")
    withCompression({ running: true })
    await tick()
    expect(button("暂停")).toBeEnabled()
    expect(screen.queryByRole("button", { name: "停止" })).not.toBeInTheDocument()
    withCompression({ state: { status: "running" } })
    await tick()
    expect(button("开始迁移")).toBeEnabled()
    visible("正在统计待迁移行…")
    await tick()
    expect(mocked.getCompression).toHaveBeenCalledTimes(5)
  })

  it.each([
    [10, "102.4×", "压缩比", "原始大小 ÷ 实际占用"],
    [512, "2.0×", "数据库占用", "库文件在磁盘上实际占用的大小"],
  ] as const)("原始 1 GiB ÷ 库文件 %i MiB = %s", async (size, ratio, label, tip) => {
    const { tooltip } = await show({
      state: { status: "done", bytes_total: GiB, bytes_before: GiB },
      db: { framed_rows: 100, file_size: size * MiB },
    })
    visible(ratio)
    if (size === 512) absent("102.4×")
    expect(await tooltip(label)).toHaveTextContent(tip)
  })

  it("有压不动而留成明文的行时，压缩比照常显示", async () => {
    await show({
      state: {
        status: "done",
        bytes_total: GiB,
        bytes_before: GiB,
        scanned: 12483,
        total_rows: 12483,
        skipped: 15,
      },
      db: { pending_rows: 15, framed_rows: 12468, file_size: 10 * MiB },
    })
    visible("102.4×")
    absent("还有未迁移的行，此比值不完整")
  })

  it("迁移中用原文总量而非已扫描字节算比值，并说明它还会涨", async () => {
    await show({
      state: { status: "running", bytes_total: 2 * GiB, bytes_before: GiB, scanned: 40, total_rows: 100 },
      db: { ...halfway, file_size: GiB },
    })
    visible("2.0×", "迁移进行中：随着更多数据被压缩，此值会继续上升（刚开始时约为 1.0×）")
    absent("1.0×")
  })

  it("原文未测量时不把迁移说成只读测量", async () => {
    await show({ db: { pending_rows: 12483, file_size: 5 * GiB } })
    visible("原始大小尚未测量。迁移会统计原始大小并改写历史请求体。", "尚未开始迁移：待迁移 12,483 行")
    absent(/只读取记录头部/, "0.0×")
  })

  it.each([
    ["无法读取", { db: null }, "数据库状态暂时无法读取，尚不能判断是否有待迁移行"],
    ["从未运行", {}, "无待迁移的历史行"],
    ["本轮为空", { state: { status: "done" } }, "已完成：本轮没有需要改写的行"],
    ["暂停", { state: { status: "paused" } }, "已暂停，尚无进度数据"],
    ["失败", { state: { status: "failed" } }, "上次迁移失败，尚无进度数据"],
  ] as const)("%s 时不显示虚假进度", async (scenario, fixture, message) => {
    const { tooltip } = await show(fixture)
    visible(message)
    absent("0 / 0 行")
    expect(screen.queryByRole("meter")).not.toBeInTheDocument()
    if (scenario === "无法读取") {
      visible("进度")
      absent("无待迁移的历史行", /当前数据库的 auto_vacuum 为 0/)
      expect((await tooltip("数据库占用")).textContent).toMatch(/本次读取被阻塞/)
    }
    if (scenario === "从未运行") {
      visible("执行「开始迁移」后，新日志将直接压缩保存。")
      expect(button("开始迁移")).toBeEnabled()
    }
  })

  it.each(["running", "paused", "failed"] as const)("%s 显示已有进度和失败原因", async status => {
    const details = status === "failed" ? { attempts: 3, last_error: "disk full" } : { bytes_total: MiB }
    await show({ state: { status, total_rows: 100, scanned: 40, ...details }, db: halfway })
    visible("40 / 100 行")
    expect(screen.getByRole("meter", { name: "迁移进度 40%" })).toBeInTheDocument()
    absent("0 / 0 行")
    if (status === "paused") visible("已暂停")
    if (status === "failed") visible(/连续失败 3 次后停止/, /disk full/)
  })

  it("库统计被阻塞时仍能区分写入排队、锁重试和实际丢失", async () => {
    const { click } = await show({ db: null, sqlite: { ...sqlite, waiting: 3, billing_queue: 12 } })
    visible("写入积压：等待中 3 · 待写入 计费 12")
    await click(/运行诊断/)
    visible(
      "3 个事务等待中",
      "待写入：计费 12",
      "1.25 / 8.75 ms",
      "遇锁 2 · 重试 3",
      "计费失败 0",
      /每 1000 页触发自动检查点/,
    )
  })

  it("旧读数标注测量时间", async () => {
    const at = new Date("2026-10-02T22:30:00").getTime()
    await show({ db: { stats_at: at, stale: true } })
    const hint = screen.getByText(/数据库状态为 .* 的读数（当前数据库繁忙，暂时无法重新读取）/)
    expect(hint.textContent).toContain(new Date(at).toLocaleTimeString())
  })

  it("auto_vacuum=0 时解释为何只有 VACUUM 才能归还磁盘空间", async () => {
    const { tooltip } = await show({ db: { freelist_count: 256 } })
    visible(/回收不会产生任何效果/)
    expect((await tooltip("可回收空间")).textContent).toMatch(
      /当前数据库的 auto_vacuum 为 0，文件不会自动缩小，需要执行 VACUUM 才能把空间真正归还磁盘/
    )
  })

  it("SQLite、分块表与上次回收记录仅在展开运行诊断后显示", async () => {
    const { click } = await show({
      db: {
        pending_rows: 10,
        framed_rows: 20,
        block_rows: 5,
        block_group_rows: 2,
        block_group_bytes: 4096,
        file_size: 8 * MiB,
      },
      sqlite,
      reclaim: { status: "done", kind: "reclaim", source: "manual", freed_bytes: MiB, stop_reason: "empty" },
    })
    const details = ["分块表", "P99 等待 / 持锁", /已释放 1/]
    visible("尚未开始迁移：待迁移 10 行")
    absent(...details)
    await click(/运行诊断/)
    visible(...details)
  })

  it("积压、写入失败与运行中状态在折叠外仍可见", async () => {
    await show({
      reclaiming: true,
      reclaiming_kind: "reclaim",
      db: small,
      sqlite: { ...sqlite, waiting: 2, billing_queue: 5, billing_failures: 3 },
    })
    visible("写入积压：等待中 2 · 待写入 计费 5", "写入失败：计费 3")
    expect(screen.getAllByText("回收中").length).toBeGreaterThan(0)
    absent("P99 等待 / 持锁")
  })

  it("备份路径收在可点击帮助里，卡片仍给出备份警告", async () => {
    const { click } = await show({ backup })
    visible("未找到备份")
    absent(/\/tmp\/llmio\.db\.bak/)
    await click("备份检测说明")
    expect(await screen.findByRole("dialog", { name: "备份检测说明" })).toHaveTextContent("/tmp/llmio.db.bak")
  })

  it("回收与重整按钮旁给出短风险提示，完整代价仍在确认窗里", async () => {
    const { open } = await show({ db: roomy })
    visible("回收：写入排队超过 5 秒会失败。", "重整：暂停读写，开始后无法中止。")
    const dialog = await open(/^回收 /)
    expect(dialog.getByText(/写入请求会排队并变慢，而不会失败/)).toBeInTheDocument()
  })

  it.each([
    ["manual", 999, "开始迁移", false],
    ["missing", 0, "确认无备份并继续", true],
    ["stale", 1, "确认无备份并继续", true],
  ] as const)("备份 %s：先确认再提交迁移", async (source, size, confirm, acknowledge) => {
    const detected = { ...backup, source, size }
    mocked.runCompression.mockResolvedValue({
      started: true,
      full: false,
      backup: acknowledge ? { ...detected, source: "forced", path: "" } : detected,
    })
    const { user, open } = await show({ backup: detected, db: source === "stale" ? { file_size: GiB } : {} })
    const dialog = await open("开始迁移")
    if (acknowledge) {
      expect(dialog.getByText("未检测到可用备份")).toBeInTheDocument()
      const reason = source === "stale" ? /可能是迁移前的旧备份——用它还原会丢失数据/ : /未找到备份 · \/tmp\/llmio\.db\.bak/
      expect(dialog.getByText(reason)).toBeInTheDocument()
    } else {
      expect(dialog.queryByText("未检测到可用备份")).not.toBeInTheDocument()
    }
    expect(mocked.runCompression).not.toHaveBeenCalled()
    await user.click(dialog.getByRole("button", { name: confirm }))
    expect(mocked.runCompression).toHaveBeenCalledTimes(1)
    expect(mocked.runCompression).toHaveBeenCalledWith({ full: false, acknowledge_no_backup: acknowledge })
  })

  it.each([
    ["调整策略", "批间暂停（毫秒）", 200, 50],
    ["回收策略", "检查周期（秒）", 1800, 600],
  ] as const)("%s：轮询不覆盖草稿，取消再打开取最新策略", async (edit, label, draft, latest) => {
    const tick = usePollingClock()
    const { user } = await show({ running: true })
    const trigger = button(edit)
    await user.click(trigger)
    const dialog = within(screen.getByRole("dialog"))
    const input = dialog.getByRole("spinbutton", { name: label })
    fireEvent.change(input, { target: { value: String(draft) } })
    const { policy, reclaim_policy } = compressionStatus()
    withCompression({
      policy: { ...policy, batch_interval_ms: latest },
      reclaim_policy: { ...reclaim_policy, check_interval_sec: latest },
    })
    await tick()
    expect(mocked.getCompression).toHaveBeenCalledTimes(2)
    expect(input).toHaveValue(draft)
    await user.click(dialog.getByRole("button", { name: "取消" }))
    await user.click(trigger)
    expect(screen.getByRole("spinbutton", { name: label })).toHaveValue(latest)
  })

  it("调整策略失败保留草稿，重提时把批间暂停和其他参数一起提交", async () => {
    mocked.updateCompressionPolicy
      .mockRejectedValueOnce(new Error("busy"))
      .mockResolvedValueOnce(compressionStatus().policy)
    const { user, open } = await show()
    const dialog = await open("调整策略")
    const interval = dialog.getByRole("spinbutton", { name: "批间暂停（毫秒）" })
    const save = dialog.getByRole("button", { name: "保存" })
    await user.clear(interval)
    await user.type(interval, "200")
    await user.click(save)
    expect(await dialog.findByRole("alert")).toHaveTextContent("保存策略失败: busy")
    expect(interval).toHaveValue(200)
    expect(mocked.getCompression).toHaveBeenCalledTimes(1)
    await user.click(save)
    expect(mocked.updateCompressionPolicy).toHaveBeenLastCalledWith({
      enabled: false,
      batch_rows: 64,
      batch_bytes: 32 * MiB,
      quiesce_sec: 60,
      batch_interval_ms: 200,
    })
    expect(mocked.updateReclaimPolicy).not.toHaveBeenCalled()
    expect(mocked.getCompression).toHaveBeenCalledTimes(2)
  })

  it.each([
    ["调整策略", "每批行数", "batch_rows", 1, 4096, ["", "0", "-1", "4097", "1.5", "abc"], mocked.updateCompressionPolicy],
    ["调整策略", "每批字节数", "batch_bytes", 1, 1073741824, ["", "0", "-1", "1073741825", "1.5", "abc"], mocked.updateCompressionPolicy],
    ["调整策略", "冷静期（秒）", "quiesce_sec", 0, 86400, ["", "-1", "86401", "1.5", "abc"], mocked.updateCompressionPolicy],
    ["调整策略", "批间暂停（毫秒）", "batch_interval_ms", 0, 5000, ["", "-1", "5001", "1.5", "abc"], mocked.updateCompressionPolicy],
    ["回收策略", "可回收空间门槛（字节）", "min_bytes", 0, 1099511627776, ["", "-1", "1099511627777", "1.5", "abc"], mocked.updateReclaimPolicy],
    ["回收策略", "检查周期（秒）", "check_interval_sec", 60, 86400, ["", "59", "0", "86401", "1.5", "abc"], mocked.updateReclaimPolicy],
  ] as const)("%s：%s 空值、非整数与越界行内报错并聚焦，合法值才提交", async (edit, label, key, min, max, invalids, update) => {
    const { user, open } = await show()
    const dialog = await open(edit)
    const input = dialog.getByRole("spinbutton", { name: label })
    const save = dialog.getByRole("button", { name: "保存" })
    for (const value of invalids) {
      fireEvent.change(input, { target: { value } })
      await user.click(save)
      const message = dialog.getByText(`请输入 ${min}–${max} 之间的整数`)
      expect(input).toHaveAttribute("aria-invalid", "true")
      expect(input).toHaveAttribute("aria-describedby", message.id)
      expect(input).toHaveFocus()
      expect(dialog.queryByRole("alert")).not.toBeInTheDocument()
      expect(update).not.toHaveBeenCalled()
    }
    fireEvent.change(input, { target: { value: String(min) } })
    expect(input).not.toHaveAttribute("aria-invalid")
    await user.click(save)
    expect(update).toHaveBeenCalledWith(expect.objectContaining({ [key]: min }))
  })

  it.each([0, 200])("批间暂停 %i 毫秒时卡片只留自动策略摘要", async interval => {
    const { open } = await show({ policy: { ...compressionStatus().policy, batch_interval_ms: interval } })
    visible("自动迁移：未启用")
    absent(/批间暂?停/, "批间暂停 200 毫秒", /每批 64 行/)
    const dialog = await open("调整策略")
    expect(dialog.getByLabelText("批间暂停（毫秒）", { selector: "input" })).toHaveValue(interval)
    expect(dialog.getByLabelText("每批行数", { selector: "input" })).toHaveValue(64)
  })

  it.each([
    ["调整策略", "每批行数", "1–4096"],
    ["调整策略", "每批字节数", "1–1073741824"],
    ["调整策略", "冷静期（秒）", "0–86400"],
    ["调整策略", "批间暂停（毫秒）", "0–5000"],
    ["回收策略", "可回收空间门槛（字节）", "0–1099511627776"],
    ["回收策略", "检查周期（秒）", "60–86400"],
  ])("%s：%s 帮助说明范围与越界被拒绝，不自动调整", async (edit, field, range) => {
    const { user, open } = await show()
    const dialog = await open(edit)
    await user.hover(dialog.getByRole("button", { name: field }))
    const tip = await screen.findByRole("tooltip")
    expect(tip).toHaveTextContent(range)
    expect(tip).toHaveTextContent("不会自动调整")
  })

  // jsdom 把程序聚焦也算作 :focus-visible，只替换该选择器，避免影响 Radix 其他判断。
  it("鼠标打开策略弹窗不自动展开帮助，随后悬停仍能展开", async () => {
    const realMatches = Element.prototype.matches
    const spy = vi.spyOn(Element.prototype, "matches").mockImplementation(function (this: Element, selector) {
      return selector !== ":focus-visible" && realMatches.call(this, selector)
    })
    try {
      const { user, open } = await show()
      const dialog = await open("调整策略")
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument()
      await user.hover(dialog.getByRole("button", { name: "每批行数" }))
      expect(await screen.findByRole("tooltip")).toHaveTextContent("1–4096")
    } finally {
      spy.mockRestore()
    }
  })

  it("迁移中禁用再次启动和回滚，暂停成功后刷新状态", async () => {
    const tick = usePollingClock()
    mocked.pauseCompression.mockResolvedValue({ ...idleState, status: "paused" })
    const { click } = await show({ running: true, db: { framed_rows: 20 } })
    expect(button("迁移中…")).toBeDisabled()
    await click("更多操作")
    expect(button("回滚为明文")).toBeDisabled()
    const stale = deferNextInAct(mocked.getCompression)
    await tick()
    withCompression({ state: { status: "paused" } })
    await click("暂停")
    expect(mocked.pauseCompression).toHaveBeenCalledTimes(1)
    await stale.resolve(compressionStatus({ running: true }))
    expect(button("开始迁移")).toBeEnabled()
    await tick()
    expect(mocked.getCompression).toHaveBeenCalledTimes(3)
  })

  it("一行都没压过时回滚项在更多操作里是禁用的", async () => {
    const { click } = await show()
    expect(button("更多操作")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "回滚为明文" })).not.toBeInTheDocument()
    await click("更多操作")
    expect(button("回滚为明文")).toBeDisabled()
  })

  it("已有压缩行时回滚要先过一道明确警告", async () => {
    mocked.rollbackCompression.mockResolvedValue({ started: true })
    const { user, click, open } = await show({
      state: { status: "done", bytes_before: GiB },
      db: { framed_rows: 12468 },
    })
    await click("更多操作")
    const dialog = await open("回滚为明文")
    expect(dialog.getByText(/库文件会明显变大/)).toBeInTheDocument()
    expect(dialog.getByText(/迁移进度会被重置/)).toBeInTheDocument()
    expect(dialog.getByText(/12,468 行为压缩形态/)).toBeInTheDocument()
    expect(mocked.rollbackCompression).not.toHaveBeenCalled()
    await user.click(dialog.getByRole("button", { name: "确认回滚" }))
    expect(mocked.rollbackCompression).toHaveBeenCalledTimes(1)
  })

  it.each([
    [{ db: { freelist_count: 1_374_982 } }, /^回收 /, [/回收不会产生任何效果/, /DB_AUTO_VACUUM_REBUILD=on/]],
    [{ db: { auto_vacuum: 2 } }, /^回收空间$/, [/数据库中已不存在空闲页/]],
    [{ running: true, db: reclaimable }, /^回收 /, [/两者使用同一把维护锁/]],
    [{ db: null }, "立即重整", [/無法確認磁碟空間是否夠用|无法确认磁盘空间是否够用/]],
  ] as const)("维护条件 %j：禁用对应按钮并解释原因", async (fixture, name, reasons) => {
    await show(fixture)
    expect(button(name)).toBeDisabled()
    visible(...reasons)
  })

  it.each([
    [{ ...roomy, auto_vacuum: 0 }, /^回收 /, "立即重整", /回收不會產生任何效果|回收不会产生任何效果/],
    [{ ...roomy, file_size: 6 * GiB }, "立即重整", /^回收 /, /重整空间不足/],
  ] as const)("回收与重整的前置条件独立：%j", async (db, blocked, allowed, reason) => {
    await show({ db })
    visible(reason)
    expect(button(blocked)).toBeDisabled()
    expect(button(allowed)).toBeEnabled()
  })

  it.each([true, false])("确认前说明写锁代价，按选项提交一次 continuous=%s", async continuous => {
    mocked.reclaimStorage.mockResolvedValue({ started: true, continuous })
    const { user, open } = await show({ db: reclaimable })
    const dialog = await open(/^回收 /)
    const toggle = dialog.getByRole("switch")
    expect(toggle).toBeChecked()
    expect(dialog.getByText(/批與批之間暫停 0\.1 秒|批与批之间暂停 0\.1 秒/)).toBeInTheDocument()
    expect(dialog.getByText(/写入请求会排队并变慢，而不会失败/)).toBeInTheDocument()
    if (!continuous) {
      await user.click(toggle)
      expect(toggle).not.toBeChecked()
      expect(dialog.getByText(/超过 5 秒仍未获得写入权限的请求会失败/)).toBeInTheDocument()
    }
    expect(mocked.reclaimStorage).not.toHaveBeenCalled()
    await user.click(dialog.getByRole("button", { name: "开始回收" }))
    expect(mocked.reclaimStorage).toHaveBeenCalledTimes(1)
    expect(mocked.reclaimStorage).toHaveBeenCalledWith(continuous)
  })

  it("点重整要过一次确认，代价与回收分开说清", async () => {
    const db = { ...reclaimable, file_size: 7 * GiB, disk_free_bytes: 32 * GiB }
    mocked.vacuumStorage.mockResolvedValue({
      started: true,
      plan: { file_size: db.file_size, free_bytes: db.disk_free_bytes, need_bytes: 14 * GiB },
    })
    const { user, open } = await show({ db })
    const dialog = await open("立即重整")
    expect(dialog.getByText(/不是「變慢」|不是「变慢」/)).toBeInTheDocument()
    expect(dialog.getByText(/無法中途停止|无法中途停止/)).toBeInTheDocument()
    expect(mocked.vacuumStorage).not.toHaveBeenCalled()
    await user.click(dialog.getByRole("button", { name: "开始重整" }))
    expect(mocked.vacuumStorage).toHaveBeenCalledTimes(1)
  })

  it("回收中不能再次开始，停止只请求一次并轮询到批次结束", async () => {
    const tick = usePollingClock()
    mocked.stopReclaim.mockResolvedValue({ stopping: true })
    const { click } = await show({ reclaiming: true, db: reclaimable })
    expect(screen.getAllByText("回收中").length).toBeGreaterThanOrEqual(2)
    expect(button("回收中")).toBeDisabled()
    withCompression({ reclaiming: true, reclaim_stopping: true, db: reclaimable })
    await click("停止")
    expect(mocked.stopReclaim).toHaveBeenCalledTimes(1)
    expect(button(/正在停/)).toBeDisabled()
    withCompression({ db: reclaimable })
    await tick()
    expect(button(/^回收 /)).toBeEnabled()
    await tick()
    expect(mocked.getCompression).toHaveBeenCalledTimes(3)
  })

  it("按了停止但那一批还没跑完时，如实说自己正在停", async () => {
    await show({ reclaiming: true, reclaim_stopping: true, db: reclaimable })
    expect(button(/正在停/)).toBeDisabled()
  })

  it.each([
    ["vacuum", "重整中", "reclaim", "empty"],
    ["reclaim", "回收中", "vacuum", "vacuumed"],
  ] as const)("%s 的状态和停止入口不取上一次回执", async (active, text, kind, stop_reason) => {
    await show({
      reclaiming: true,
      reclaiming_kind: active,
      reclaim: { status: "done", kind, stop_reason },
      db: reclaimable,
    })
    expect(screen.getAllByText(text).length).toBeGreaterThanOrEqual(2)
    expect(button(text)).toBeDisabled()
    if (active === "vacuum") {
      expect(screen.queryByRole("button", { name: "停止" })).not.toBeInTheDocument()
      expect(button(/^回收 /)).toBeDisabled()
    } else {
      expect(button("停止")).toBeInTheDocument()
      expect(button("立即重整")).toBeDisabled()
    }
  })

  it("关掉定时回收仍提交原门槛与周期", async () => {
    const { user, open } = await show({
      db: reclaimable,
      reclaim_policy: { enabled: true, min_bytes: 512 * MiB, check_interval_sec: 1800 },
    })
    mocked.updateReclaimPolicy.mockResolvedValue({ enabled: false, min_bytes: 0, check_interval_sec: 60 })
    visible(/可回收空間超過 512 MB 時，每 30 分鐘檢查一次|可回收空间超过 512 MB 时，每 30 分钟检查一次/)
    const dialog = await open("回收策略")
    await user.click(dialog.getByRole("switch"))
    await user.click(dialog.getByRole("button", { name: "保存" }))
    expect(mocked.updateReclaimPolicy).toHaveBeenCalledWith({
      enabled: false,
      min_bytes: 512 * MiB,
      check_interval_sec: 1800,
    })
  })

  async function history(reclaim: Partial<ReclaimState>, db: Partial<CompressionDBStats> = small) {
    const { click } = await show({ db, reclaim: { status: "done", ...reclaim } })
    return () => click(/运行诊断/)
  }

  it("回收记录包含释放量、来源、停止原因与文件变化", async () => {
    const expand = await history({
      source: "startup",
      freed_pages: 1_374_982,
      freed_bytes: 5 * GiB,
      file_size_before: 7.05 * GiB,
      file_size_after: 1.46 * GiB,
      calls: 336,
      duration_ms: 793_000,
      stop_reason: "empty",
    }, { ...reclaimable, file_size: 7.05 * GiB })
    await expand()
    visible(/已释放 5/, /空闲空间已全部回收/, /服务启动时执行/, /文件大小 7\.1 GB → 1\.5 GB/)
  })

  it("回收原地踏步时即使已完成也在折叠外显示具体错误", async () => {
    const expand = await history({ stop_reason: "stalled", last_error: "这批放完 freelist 反而没减少：1000 → 1000" })
    visible(/1000 → 1000/)
    await expand()
    visible(/本批未释放任何空闲页/)
  })

  it.each([
    ["empty", 2_628, /按计划自动触发/],
    ["budget", 1, /本轮时间已到/],
    ["stopped", 12, /已手动停止/],
    ["busy", 3, /回收已讓出資料庫維護鎖|回收已让出数据库维护锁/],
  ] as const)("回执区分结束原因 %s，仅持续模式显示批数", async (reason, rounds, text) => {
    const continuous = reason !== "budget"
    const expand = await history({
      source: reason === "empty" ? "scheduled" : "manual",
      continuous,
      rounds,
      freed_pages: reason === "empty" ? 1_345_736 : 512,
      stop_reason: reason,
    })
    await expand()
    visible(text)
    if (reason === "empty") visible(/2,628 批/)
    if (!continuous) absent(/1 批/)
  })

  it("重整的回执不说执行了几条语句", async () => {
    const expand = await history({
      kind: "vacuum",
      source: "manual",
      stop_reason: "vacuumed",
      file_size_before: 7 * GiB,
      file_size_after: 128 * MiB,
      duration_ms: 57_000,
      calls: 0,
    }, { auto_vacuum: 2 })
    await expand()
    visible(/耗[時时] 57s/)
    absent(/執行 0 條語句|执行 0 条语句/, /條語句$|条语句$/)
  })

  describe("回收与重整的估算", () => {
    it("单轮按轮算、持续按批算，松手的等待也要计进去", () => {
      const single = estimateReclaim(RECLAIM_PAGES_PER_SEC * RECLAIM_BUDGET_SEC * 3, false)
      expect(single).toEqual({ rounds: 3, seconds: 3 * RECLAIM_BUDGET_SEC })

      expect(estimateReclaim(1, false)).toEqual({ rounds: 1, seconds: RECLAIM_BUDGET_SEC })

      const pages = RECLAIM_PAGES_PER_BATCH * 10
      const continuous = estimateReclaim(pages, true)
      expect(continuous.rounds).toBe(10)
      expect(continuous.seconds).toBeGreaterThan(pages / RECLAIM_PAGES_PER_SEC)
      expect(continuous.seconds).toBe(Math.round(pages / RECLAIM_PAGES_PER_SEC + 10 * 0.1))
    })

    it("没东西可放时不做估算，给 0 而不是给一个假的时间", () => {
      for (const continuous of [false, true]) {
        expect(estimateReclaim(0, continuous)).toEqual({ rounds: 0, seconds: 0 })
        expect(estimateReclaim(Number.NaN, continuous)).toEqual({ rounds: 0, seconds: 0 })
      }
    })

    it("耗时按库文件大小折算，实测基准是 7.06 GiB / 57 秒", () => {
      const sevenGiB = 7.06 * GiB
      const sec = estimateVacuumSec(sevenGiB)
      expect(sec).toBeGreaterThanOrEqual(55)
      expect(sec).toBeLessThanOrEqual(59)
      expect(VACUUM_BYTES_PER_SEC).toBeCloseTo(sevenGiB / 57, -6)

      expect(estimateVacuumSec(0)).toBe(0)
      expect(estimateVacuumSec(Number.NaN)).toBe(0)
      expect(estimateVacuumSec(1)).toBe(1)
    })

    it("要的磁盘是 2 倍库大小加余量，与后端 enoughDisk 同一套算术", () => {
      expect(vacuumNeedBytes(GiB)).toBe(2 * GiB + VACUUM_DISK_MARGIN)
      expect(vacuumNeedBytes(0)).toBe(0)

      expect(hasRoomForVacuum(GiB, 2 * GiB + VACUUM_DISK_MARGIN)).toBe(true)
      expect(hasRoomForVacuum(GiB, 2 * GiB + VACUUM_DISK_MARGIN - 1)).toBe(false)
    })

    it("空闲磁盘量不到（0）时一律算不够，不把未知当充足", () => {
      expect(hasRoomForVacuum(MiB, 0)).toBe(false)
      expect(hasRoomForVacuum(MiB, -1)).toBe(false)
      expect(hasRoomForVacuum(MiB, Number.NaN)).toBe(false)
    })
  })
})

describe("系统配置页 · 有数据", () => {
  it("连接只显示主机名，不泄露 URL 参数、版本或密钥前缀", async () => {
    configReplies({
      anthropic_count_tokens: {
        ...connection,
        base_url: "https://user:pass@saved.example.com/v1?private=query",
        api_key: "sk-ant-api03-secret",
      },
      log_cleanup_policy: { enabled: true, retention_days: 7 },
    })

    renderPage()

    expect(await screen.findByText("已配置 · saved.example.com")).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent(/sk-ant-a|2023-06-01|private=query|user:pass/)
    expect(screen.getByRole("button", { name: "测试连接" })).toBeEnabled()
    expect(screen.getByText("已启用 · 保留最近 7 天")).toBeInTheDocument()
  })

  it("连接读取失败不影响清理保存，保存中不能重复提交或关闭草稿", async () => {
    const user = userEvent.setup()
    configReplies({
      anthropic_count_tokens: new Error("offline"),
      log_cleanup_policy: { enabled: true, retention_days: 7 },
    })
    const pending = deferNext(mocked.updateConfig)
    renderPage()
    await screen.findByText("已启用 · 保留最近 7 天")
    await user.click(row("日志定时清理").getByRole("button", { name: "编辑清理" }))
    const dialog = within(await screen.findByRole("dialog"))
    const days = dialog.getByRole("spinbutton")
    expect(days).toHaveValue(7)
    await user.clear(days)
    await user.type(days, "14")
    await user.click(dialog.getByRole("button", { name: "保存" }))
    expect(dialog.getByRole("button", { name: /保存中/ })).toBeDisabled()
    expect(days).toBeDisabled()
    await user.keyboard("{Escape}")
    expect(screen.getByRole("dialog")).toBeInTheDocument()
    expect(mocked.updateConfig).toHaveBeenCalledTimes(1)
    expect(mocked.updateConfig).toHaveBeenCalledWith("log_cleanup_policy", { enabled: true, retention_days: 14 })
    await act(async () => pending.resolve(config("")))
    expect(await screen.findByText("已启用 · 保留最近 14 天")).toBeInTheDocument()
    expect(toast.success).toHaveBeenCalledWith("日志定时清理配置已保存")
    expect(row("Anthropic 令牌计数").getByRole("alert")).toHaveTextContent("offline")
  })
})

describe("系统配置页 · 自动填写", () => {
  const recommended = ["vercel", "huggingface", "models.dev", "litellm"]
  const custom = ["litellm", "models.dev"]

  async function openAutofill(sources?: string[]) {
    if (sources) configReplies({ model_autofill_policy: { enabled: true, sources } })
    const user = userEvent.setup()
    render(<ModelAutofillCard />)
    await screen.findByText(/仅补充空值/)
    await user.click(screen.getByRole("button", { name: "编辑配置" }))
    const dialog = within(await screen.findByRole("dialog"))
    const click = (name: string) => user.click(dialog.getByRole("button", { name }))

    async function expand() {
      await click("展开高级来源顺序")
      return dialog.getByLabelText("来源顺序（逗号分隔）")
    }

    async function save(expected: string[], enabled = true) {
      await click("保存")
      expect(mocked.updateConfig).toHaveBeenCalledTimes(1)
      expect(mocked.updateConfig).toHaveBeenCalledWith("model_autofill_policy", {
        enabled,
        overwrite: false,
        allow_deprecated: false,
        sources: expected,
      })
    }
    return { user, dialog, click, expand, save }
  }

  it("自动填写读取失败时不冒充默认值，也不能用默认值覆盖未知配置", async () => {
    configReplies({ model_autofill_policy: new Error("无法加载来源") })
    renderPage()
    expect(await screen.findByText(/无法加载来源/)).toBeInTheDocument()
    expect(screen.queryByText(/仅补充空值/)).not.toBeInTheDocument()
    expect(screen.getAllByRole("button", { name: "编辑配置" }).at(-1)).toBeDisabled()
  })

  it("关闭自动填写时不校验或保存已经隐藏的草稿", async () => {
    const { user, dialog, expand, save } = await openAutofill(["litellm"])
    expect(screen.getByText(/自定义来源：litellm/)).toBeInTheDocument()
    fireEvent.change(await expand(), { target: { value: "litellm, invalid" } })
    await user.click(dialog.getByRole("switch", { name: "自动填写" }))
    expect(dialog.queryByRole("textbox")).not.toBeInTheDocument()
    await save(["litellm"], false)
    expect(screen.queryByText(/自定义来源：litellm/)).not.toBeInTheDocument()
  })

  it("取消后保存回执仍更新已存策略，不影响新草稿", async () => {
    const pending = deferNextInAct(mocked.updateConfig)
    const { user, click, expand } = await openAutofill()
    fireEvent.change(await expand(), { target: { value: "litellm" } })
    await click("保存")
    await click("取消")
    await user.click(screen.getByRole("button", { name: "编辑配置" }))
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled()
    await pending.resolve(config(""))
    expect(screen.getByRole("dialog")).toHaveTextContent("推荐来源（自动匹配）")
    expect(screen.getByRole("alert")).toHaveTextContent("已保存的配置有更新")
    await user.keyboard("{Enter}")
    expect(mocked.updateConfig).toHaveBeenCalledTimes(1)
    await user.keyboard("{Escape}")
    expect(screen.getByText(/自定义来源：litellm/)).toBeInTheDocument()
  })

  it("未配置时展示推荐来源摘要，高级来源默认折叠", async () => {
    const { user, dialog, click, expand } = await openAutofill()
    expect(dialog.getByText("推荐来源（自动匹配）")).toBeInTheDocument()
    await click("数据源说明")
    expect(screen.getByText(
      "Vercel AI Gateway 与 Hugging Face 优先使用各自平台报价（分别仅官方主机生效），其他提供商自动查询通用目录。"
    )).toBeInTheDocument()
    expect(screen.getByText(/合法标识按推荐顺序为 vercel、huggingface、models\.dev、litellm/)).toBeInTheDocument()
    await user.keyboard("{Escape}")
    expect(dialog.queryByRole("button", { name: "使用推荐来源" })).not.toBeInTheDocument()
    expect(dialog.queryByRole("textbox")).not.toBeInTheDocument()
    expect(await expand()).toHaveValue("vercel, huggingface, models.dev, litellm")
  })

  it("保留旧配置的显式来源顺序，使用推荐来源只改表单，保存后才提交", async () => {
    const { dialog, click, expand, save } = await openAutofill(custom)
    expect(dialog.getByText("当前自定义来源顺序")).toBeInTheDocument()
    expect(dialog.getByText("按当前顺序尝试：litellm → models.dev")).toBeInTheDocument()
    expect(await expand()).toHaveValue("litellm, models.dev")
    await click("使用推荐来源")
    expect(dialog.getByText("推荐来源（自动匹配）")).toBeInTheDocument()
    expect(mocked.updateConfig).not.toHaveBeenCalled()
    await save(recommended)
  })

  it.each(["litellm", "legacy"])("未编辑来源时原样保存以 %s 开头的旧顺序", async first => {
    const sources = [first, "models.dev"]
    const { dialog, save } = await openAutofill(sources)
    expect(dialog.queryByRole("alert")).not.toBeInTheDocument()
    await save(sources)
  })

  it("高级来源支持中文逗号并去重，保存时按去重后的顺序提交", async () => {
    const { user, dialog, expand, save } = await openAutofill()
    const input = await expand()
    await user.clear(input)
    await user.paste("litellm， models.dev, litellm")
    expect(dialog.getByText("按当前顺序尝试：litellm → models.dev")).toBeInTheDocument()
    await save(custom)
  })

  it("编辑来源为不支持的名称时提示并阻止提交，修正后可保存", async () => {
    const { user, dialog, click, expand, save } = await openAutofill()
    const input = await expand()
    await user.clear(input)
    await user.paste("openrouter，models.dev")
    expect(dialog.getByRole("alert")).toHaveTextContent("不支持的数据源：openrouter")
    expect(input).toHaveAttribute("aria-invalid", "true")
    await click("保存")
    expect(mocked.updateConfig).not.toHaveBeenCalled()
    expect(screen.getByRole("dialog")).toBeInTheDocument()

    await user.clear(input)
    await user.paste("vercel，models.dev，models.dev")
    expect(dialog.queryByRole("alert")).not.toBeInTheDocument()
    await save(["vercel", "models.dev"])
  })
})
