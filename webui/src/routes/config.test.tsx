import { act, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { toast } from "sonner"
import { beforeEach, describe, expect, it, vi } from "vitest"

import ConfigPage from "@/routes/config"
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
import {
  configAPI,
  getCleanupHistory,
  getCompression,
  getPeakCalendar,
  pauseCompression,
  reclaimStorage,
  rollbackCompression,
  runCompression,
  stopReclaim,
  updateCompressionPolicy,
  updateReclaimPolicy,
  vacuumStorage,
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

const mocked = {
  getConfig: vi.mocked(configAPI.getConfig),
  updateConfig: vi.mocked(configAPI.updateConfig),
  getCleanupHistory: vi.mocked(getCleanupHistory),
  getPeakCalendar: vi.mocked(getPeakCalendar),
  getCompression: vi.mocked(getCompression),
  runCompression: vi.mocked(runCompression),
  pauseCompression: vi.mocked(pauseCompression),
  rollbackCompression: vi.mocked(rollbackCompression),
  updateCompressionPolicy: vi.mocked(updateCompressionPolicy),
  reclaimStorage: vi.mocked(reclaimStorage),
  stopReclaim: vi.mocked(stopReclaim),
  updateReclaimPolicy: vi.mocked(updateReclaimPolicy),
  vacuumStorage: vi.mocked(vacuumStorage),
}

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
  audit_queue: 0,
  samples: 512,
  wait_p99_us: 1250,
  hold_p99_us: 8750,
  busy: 2,
  retries: 1,
  billing_retries: 2,
  audit_retries: 1,
  billing_failures: 0,
  audit_lost: 0,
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

function pendingConfig() {
  let resolve!: (reply: ReturnType<typeof config>) => void
  const promise = new Promise<ReturnType<typeof config>>(done => { resolve = done })
  return { promise, resolve }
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
    const pending = pendingConfig()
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
    await userEvent.setup().click(screen.getByRole("button", { name: "编辑清理" }))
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
    await screen.findByText("未启用")
    await user.click(screen.getByRole("button", { name: "编辑清理" }))
    const dialog = within(await screen.findByRole("dialog"))
    const input = dialog.getByRole("spinbutton")
    const save = dialog.getByRole("button", { name: "保存" })
    for (const days of ["1.5", "0", "-1", ""]) {
      await user.clear(input)
      if (days) await user.type(input, days)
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
      if (!stored[name]) await user.type(field, connection[name])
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
    const pending = pendingConfig()
    mocked.getConfig.mockReturnValueOnce(pending.promise)
    await user.click(cleanup.getByRole("button", { name: /重试/ }))
    expect(cleanup.getByRole("status")).toHaveTextContent("加载中")
    expect(cleanup.getByRole("button", { name: "编辑清理" })).toBeDisabled()
    await user.click(row("Anthropic 令牌计数").getByRole("button", { name: "编辑配置" }))
    const dialog = within(await screen.findByRole("dialog"))
    const input = dialog.getByDisplayValue(connection.base_url)
    const base_url = "https://new.example.com"
    await user.clear(input)
    await user.type(input, base_url)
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

  it("清理历史失败时保留原文而不显示空，重试就地恢复记录", async () => {
    const user = userEvent.setup()
    mocked.getCleanupHistory.mockRejectedValueOnce(new Error("历史服务不可用"))
    renderPage()
    await user.click(screen.getByRole("button", { name: "查看清理历史" }))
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
  function withCompression(over: CompressionFixture = {}) {
    mocked.getCompression.mockResolvedValue(compressionStatus(over))
  }

  function renderCompression(over: CompressionFixture) {
    withCompression(over)
    renderPage()
  }

  // 逐列求和曾漏掉响应体，补齐后又在 7.6 GiB 库上阻塞写入 4.24 秒。
  // 直接取 file_size，包含页头、索引和空闲页，不再引入整表读事务。
  it.each([
    [10, "102.4×", "压缩比", "原始大小 ÷ 实际占用"],
    [512, "2.0×", "数据库占用", "库文件在磁盘上实际占用的大小"],
  ] as const)("原始 1 GiB ÷ 库文件 %i MiB = %s", async (size, ratio, label, tip) => {
    const user = userEvent.setup()
    renderCompression({
      state: { status: "done", bytes_total: 1024 ** 3, bytes_before: 1024 ** 3 },
      db: { framed_rows: 100, file_size: size * 1024 ** 2 },
    })
    expect(await screen.findByText(ratio)).toBeInTheDocument()
    if (size === 512) expect(screen.queryByText("102.4×")).not.toBeInTheDocument()
    await user.hover(screen.getByRole("button", { name: label }))
    expect(await screen.findByRole("tooltip")).toHaveTextContent(tip)
  })

  // 帧比原文还大的行会保留为明文，迁移完成也不保证 pending_rows 归零。
  it("有压不动而留成明文的行时，压缩比照常显示", async () => {
    renderCompression({
      state: {
        status: "done",
        bytes_total: 1024 ** 3,
        bytes_before: 1024 ** 3,
        scanned: 12483,
        total_rows: 12483,
        skipped: 15,
      },
      db: {
        pending_rows: 15, // 压不动的那几行，永远还是明文
        framed_rows: 12468,
        file_size: 10 * 1024 ** 2,
      },
    })

    expect(await screen.findByText("102.4×")).toBeInTheDocument()
    expect(screen.queryByText("还有未迁移的行，此比值不完整")).not.toBeInTheDocument()
  })

  // bytes_before 只覆盖扫过的行，不能用它除以全库占用。
  it("迁移跑到一半就给出比值，并说明它还会涨", async () => {
    renderCompression({
      state: {
        status: "running",
        bytes_total: 2 * 1024 ** 3,
        bytes_before: 1024 ** 3, // 只扫了一半 —— 它**不是**分子
        scanned: 40,
        total_rows: 100,
      },
      db: {
        pending_rows: 60, // 还有 60 行是明文，占了分母的大半
        framed_rows: 40,
        file_size: 1024 ** 3,
      },
    })

    // 2 GiB ÷ 1 GiB = 2.0×（若误用 bytes_before 会得到 1.0×）
    expect(await screen.findByText("2.0×")).toBeInTheDocument()
    expect(screen.queryByText("1.0×")).not.toBeInTheDocument()
    expect(
      screen.getByText("迁移进行中：随着更多数据被压缩，此值会继续上升（刚开始时约为 1.0×）")
    ).toBeInTheDocument()
  })

  it("还没量过原文合计时如实说没量过，不把点击开始迁移说成只读测量", async () => {
    renderCompression({
      db: { pending_rows: 12483, file_size: 5 * 1024 ** 3 },
    })

    expect(
      await screen.findByText("原始大小尚未测量。迁移会统计原始大小并改写历史请求体。")
    ).toBeInTheDocument()
    expect(screen.queryByText(/只读取记录头部/)).not.toBeInTheDocument()
    expect(screen.queryByText("0.0×")).not.toBeInTheDocument()
    expect(screen.getByText("尚未开始迁移：待迁移 12,483 行")).toBeInTheDocument()
  })

  // 迁移期间 SQLITE_BUSY 会让 db 为 null；不能当成含义相反的 auto_vacuum=0。
  it("量不到库的现状时如实说量不到，不拿 0 冒充（更不整卡报错）", async () => {
    const user = userEvent.setup()
    renderCompression({ db: null })

    expect(
      await screen.findByText("数据库状态暂时无法读取，尚不能判断是否有待迁移行")
    ).toBeInTheDocument()
    expect(screen.queryByText("无待迁移的历史行")).not.toBeInTheDocument()
    // 进度照常显示：它是另一条读法（读 Config），不该被库现状拖下水
    expect(screen.getByText("进度")).toBeInTheDocument()
    expect(screen.queryByText("0 / 0 行")).not.toBeInTheDocument()
    expect(screen.queryByRole("meter")).not.toBeInTheDocument()
    // auto_vacuum 那条警告不能出现——我们并不知道它是多少
    expect(screen.queryByText(/当前数据库的 auto_vacuum 为 0/)).not.toBeInTheDocument()
    // 真正无法读取的详细原因收在「实际占用」的帮助里
    await user.hover(screen.getByRole("button", { name: "数据库占用" }))
    expect((await screen.findByRole("tooltip")).textContent).toMatch(/本次读取被阻塞/)
  })

  it("库统计被阻塞时仍能区分写入排队、锁重试和实际丢失", async () => {
    const user = userEvent.setup()
    renderCompression({
      db: null,
      sqlite: { ...sqlite, waiting: 3, billing_queue: 12, audit_queue: 7 },
    })

    // 积压默认可见，不要求先展开诊断
    expect(
      await screen.findByText("写入积压：等待中 3 · 待写入 计费 12 / 审计 7")
    ).toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: /运行诊断/ }))
    expect(screen.getByText("3 个事务等待中")).toBeInTheDocument()
    expect(screen.getByText("待写入：计费 12 · 审计 7")).toBeInTheDocument()
    expect(screen.getByText("1.25 / 8.75 ms")).toBeInTheDocument()
    expect(screen.getByText("遇锁 2 · 重试 4")).toBeInTheDocument()
    expect(screen.getByText("计费失败 0 · 审计丢失 0")).toBeInTheDocument()
    expect(screen.getByText(/每 1000 页触发自动检查点/)).toBeInTheDocument()
  })

  it("库的现状是上一次量到的时说清是几点量的", async () => {
    const at = new Date("2026-10-02T22:30:00").getTime()
    renderCompression({
      db: { stats_at: at, stale: true },
    })

    const hint = await screen.findByText(/数据库状态为 .* 的读数（当前数据库繁忙，暂时无法重新读取）/)
    expect(hint.textContent).toContain(new Date(at).toLocaleTimeString())
  })

  it("auto_vacuum=0 时说清省下的空间还在文件里，要 VACUUM 才能还给磁盘", async () => {
    const user = userEvent.setup()
    renderCompression({
      db: {
        auto_vacuum: 0,
        page_size: 4096,
        freelist_count: 256, // 1 MiB
      },
    })

    // 原因常显在回收按钮附近
    expect(await screen.findByText(/回收不会产生任何效果/)).toBeInTheDocument()
    // 完整概念收在「可回收空间」的帮助里
    await user.hover(screen.getByRole("button", { name: "可回收空间" }))
    expect((await screen.findByRole("tooltip")).textContent).toMatch(
      /当前数据库的 auto_vacuum 为 0，文件不会自动缩小，需要执行 VACUUM 才能把空间真正归还磁盘/
    )
  })

  it("从未运行且无待迁移行时不显示 0 / 0 或 100% 进度，并说明开始迁移仍有意义", async () => {
    renderCompression({ db: { pending_rows: 0, framed_rows: 0, file_size: 0 } })

    expect(await screen.findByText("无待迁移的历史行")).toBeInTheDocument()
    expect(
      screen.getByText("执行「开始迁移」后，新日志将直接压缩保存。")
    ).toBeInTheDocument()
    expect(screen.queryByText("0 / 0 行")).not.toBeInTheDocument()
    expect(screen.queryByRole("meter")).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "开始迁移" })).toBeEnabled()
  })

  it.each(["running", "paused"] as const)("%s 显示已有进度而不是 0 / 0", async status => {
    renderCompression({
      state: { status, total_rows: 100, scanned: 40, bytes_total: 1024 ** 2 },
      db: { pending_rows: 60, framed_rows: 40, file_size: 1024 ** 2 },
    })
    expect(await screen.findByText("40 / 100 行")).toBeInTheDocument()
    expect(screen.getByRole("meter", { name: "迁移进度 40%" })).toBeInTheDocument()
    expect(screen.queryByText("0 / 0 行")).not.toBeInTheDocument()
    if (status === "paused") expect(screen.getByText("已暂停")).toBeInTheDocument()
  })

  it("失败时连续失败次数与错误信息在折叠外可见", async () => {
    renderCompression({
      state: {
        status: "failed",
        total_rows: 100,
        scanned: 40,
        attempts: 3,
        last_error: "disk full",
      },
      db: { pending_rows: 60, framed_rows: 40, file_size: 1024 ** 2 },
    })
    expect(await screen.findByText(/连续失败 3 次后停止/)).toBeInTheDocument()
    expect(screen.getByText(/disk full/)).toBeInTheDocument()
    expect(screen.getByText("40 / 100 行")).toBeInTheDocument()
  })

  it("已完成但本轮没有任何待改写行时，不显示 0 / 0 的假进度", async () => {
    renderCompression({
      state: {
        status: "done",
        total_rows: 0,
        scanned: 0,
      },
      db: { pending_rows: 0, framed_rows: 0, file_size: 0 },
    })

    expect(await screen.findByText("已完成：本轮没有需要改写的行")).toBeInTheDocument()
    expect(screen.queryByText("0 / 0 行")).not.toBeInTheDocument()
    expect(screen.queryByRole("meter")).not.toBeInTheDocument()
  })

  it("默认把 SQLite、分块表与上次回收记录收进「运行诊断」，展开后才显示", async () => {
    const user = userEvent.setup()
    renderCompression({
      db: {
        pending_rows: 10,
        framed_rows: 20,
        block_rows: 5,
        block_group_rows: 2,
        block_group_bytes: 4096,
        file_size: 8 * 1024 ** 2,
      },
      sqlite,
      reclaim: {
        status: "done",
        kind: "reclaim",
        source: "manual",
        freed_bytes: 1024 ** 2,
        stop_reason: "empty",
      },
    })

    expect(await screen.findByText("尚未开始迁移：待迁移 10 行")).toBeInTheDocument()
    expect(screen.queryByText("分块表")).not.toBeInTheDocument()
    expect(screen.queryByText("P99 等待 / 持锁")).not.toBeInTheDocument()
    expect(screen.queryByText(/已释放 1/)).not.toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: /运行诊断/ }))
    expect(screen.getByText("分块表")).toBeInTheDocument()
    expect(screen.getByText("P99 等待 / 持锁")).toBeInTheDocument()
    expect(screen.getByText(/已释放 1/)).toBeInTheDocument()
  })

  it("积压、写入失败与运行中状态在折叠外仍可见", async () => {
    renderCompression({
      reclaiming: true,
      reclaiming_kind: "reclaim",
      db: { auto_vacuum: 2, freelist_count: 1000 },
      sqlite: {
        ...sqlite,
        waiting: 2,
        billing_queue: 5,
        audit_queue: 1,
        billing_failures: 3,
        audit_lost: 1,
      },
    })

    expect(
      await screen.findByText("写入积压：等待中 2 · 待写入 计费 5 / 审计 1")
    ).toBeInTheDocument()
    expect(screen.getByText("写入失败：计费 3 · 审计丢失 1")).toBeInTheDocument()
    expect(screen.getAllByText("回收中").length).toBeGreaterThan(0)
    expect(screen.queryByText("P99 等待 / 持锁")).not.toBeInTheDocument()
  })

  it("备份路径收在可点击帮助里，卡片仍给出备份警告", async () => {
    const user = userEvent.setup()
    renderCompression({
      backup: { path: "/tmp/llmio.db.bak", size: 0, mtime: "", at: "", source: "missing" },
    })

    expect(await screen.findByText("未找到备份")).toBeInTheDocument()
    expect(screen.queryByText(/\/tmp\/llmio\.db\.bak/)).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "备份检测说明" }))
    expect(await screen.findByRole("dialog", { name: "备份检测说明" })).toHaveTextContent("/tmp/llmio.db.bak")
  })

  it("回收与重整按钮旁给出短风险提示，完整代价仍在确认窗里", async () => {
    const user = userEvent.setup()
    renderCompression({
      db: {
        auto_vacuum: 2,
        freelist_count: 336_000,
        file_size: 1024 ** 3,
        disk_free_bytes: 8 * 1024 ** 3,
      },
    })

    expect(
      await screen.findByText("回收：写入排队超过 5 秒会失败。")
    ).toBeInTheDocument()
    expect(
      screen.getByText("重整：暂停读写，开始后无法中止。")
    ).toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: /^回收 / }))
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByText(/写入请求会排队并变慢，而不会失败/)).toBeInTheDocument()
  })

  // 备份不能替代操作确认；无备份时还须把明确的确认传给后端存证。
  it.each([
    ["manual", 999, "开始迁移", false],
    ["missing", 0, "确认无备份并继续", true],
  ] as const)("备份 %s：先确认再提交迁移", async (source, size, confirm, acknowledge) => {
    const user = userEvent.setup()
    const backup = { path: "/tmp/llmio.db.bak", size, mtime: "", at: "", source }
    mocked.runCompression.mockResolvedValue({
      started: true,
      full: false,
      backup: acknowledge ? { ...backup, source: "forced", path: "" } : backup,
    })
    renderCompression({ backup })
    await user.click(await screen.findByRole("button", { name: "开始迁移" }))
    const dialog = within(await screen.findByRole("dialog"))
    if (acknowledge) {
      expect(dialog.getByText("未检测到可用备份")).toBeInTheDocument()
      expect(dialog.getByText(/未找到备份 · \/tmp\/llmio\.db\.bak/)).toBeInTheDocument()
    } else {
      expect(dialog.queryByText("未检测到可用备份")).not.toBeInTheDocument()
    }
    expect(mocked.runCompression).not.toHaveBeenCalled()
    await user.click(dialog.getByRole("button", { name: confirm }))
    expect(mocked.runCompression).toHaveBeenCalledTimes(1)
    expect(mocked.runCompression).toHaveBeenCalledWith({ full: false, acknowledge_no_backup: acknowledge })
  })

  it("备份比库还小时不许直接开跑（旧备份盖回去会丢数据）", async () => {
    const user = userEvent.setup()
    renderCompression({
      backup: { path: "/tmp/llmio.db.bak", size: 1, mtime: "", at: "", source: "stale" },
      db: { file_size: 1024 ** 3 },
    })
    await user.click(await screen.findByRole("button", { name: "开始迁移" }))

    const dialog = await screen.findByRole("dialog")
    expect(
      within(dialog).getByText(/可能是迁移前的旧备份——用它还原会丢失数据/)
    ).toBeInTheDocument()
    expect(mocked.runCompression).not.toHaveBeenCalled()
  })

  it.each([
    ["调整策略", "批间暂停（毫秒）", 200, 50],
    ["回收策略", "检查周期（秒）", 1800, 600],
  ] as const)("%s：轮询不覆盖草稿，取消再打开取最新策略", async (edit, label, draft, latest) => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] })
    try {
      const user = userEvent.setup()
      withCompression({ running: true })
      renderPage()
      const trigger = await screen.findByRole("button", { name: edit })
      await user.click(trigger)
      const input = screen.getByRole("spinbutton", { name: label })
      await user.clear(input)
      await user.type(input, String(draft))
      withCompression({
        policy: { ...compressionStatus().policy, batch_interval_ms: latest },
        reclaim_policy: { ...compressionStatus().reclaim_policy, check_interval_sec: latest },
      })
      await act(() => vi.advanceTimersByTimeAsync(2000))
      expect(mocked.getCompression).toHaveBeenCalledTimes(2)
      expect(input).toHaveValue(draft)
      await user.click(screen.getByRole("button", { name: "取消" }))
      await user.click(trigger)
      expect(screen.getByRole("spinbutton", { name: label })).toHaveValue(latest)
    } finally {
      vi.useRealTimers()
    }
  })

  it("调整策略失败保留草稿，重提时把批间暂停和其他参数一起提交", async () => {
    const user = userEvent.setup()
    mocked.updateCompressionPolicy
      .mockRejectedValueOnce(new Error("busy"))
      .mockResolvedValueOnce(compressionStatus().policy)

    renderPage()
    await user.click(await screen.findByRole("button", { name: "调整策略" }))

    const dialog = await screen.findByRole("dialog")
    const interval = within(dialog).getByRole("spinbutton", { name: "批间暂停（毫秒）" })
    await user.clear(interval)
    await user.type(interval, "200")
    const save = within(dialog).getByRole("button", { name: "保存" })
    await user.click(save)
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("保存策略失败: busy")
    expect(interval).toHaveValue(200)
    expect(mocked.getCompression).toHaveBeenCalledTimes(1)
    await user.click(save)
    expect(mocked.updateCompressionPolicy).toHaveBeenLastCalledWith({
      enabled: false,
      batch_rows: 64,
      batch_bytes: 32 * 1024 * 1024,
      quiesce_sec: 60,
      batch_interval_ms: 200,
    })
    expect(mocked.updateReclaimPolicy).not.toHaveBeenCalled()
    expect(mocked.getCompression).toHaveBeenCalledTimes(2)
  })

  it("策略参数收进编辑窗：卡片只留自动策略摘要", async () => {
    const user = userEvent.setup()
    renderCompression({
      policy: { ...compressionStatus().policy, batch_interval_ms: 200 },
    })

    expect(
      await screen.findByText("自动迁移：未启用")
    ).toBeInTheDocument()
    expect(screen.queryByText("批间暂停 200 毫秒")).not.toBeInTheDocument()
    expect(screen.queryByText(/每批 64 行/)).not.toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "调整策略" }))
    const dialog = await screen.findByRole("dialog")
    expect(
      within(dialog).getByLabelText("批间暂停（毫秒）", { selector: "input" })
    ).toHaveValue(200)
    expect(within(dialog).getByLabelText("每批行数", { selector: "input" })).toHaveValue(64)
  })

  it("策略参数默认值（批间停顿为 0）时卡片上不出现这一项", async () => {
    renderPage()

    await screen.findByText("自动迁移：未启用")
    expect(screen.queryByText(/批间暂?停/)).not.toBeInTheDocument()
  })

  it.each([
    ["调整策略", "批间暂停（毫秒）", "0–5000", "自动调整"],
    ["回收策略", "检查周期（秒）", "60–86400", "3600"],
  ])("%s 的 %s 帮助说明范围与越界或默认行为", async (edit, field, range, detail) => {
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole("button", { name: edit }))
    const dialog = within(await screen.findByRole("dialog"))
    await user.hover(dialog.getByRole("button", { name: field }))
    const tip = await screen.findByRole("tooltip")
    expect(tip).toHaveTextContent(range)
    expect(tip).toHaveTextContent(detail)
  })

  // jsdom 把程序聚焦也算作 :focus-visible，只替换该选择器，避免影响 Radix 其他判断。
  it("鼠标打开策略弹窗不自动展开帮助，随后悬停仍能展开", async () => {
    const realMatches = Element.prototype.matches
    const spy = vi.spyOn(Element.prototype, "matches").mockImplementation(function (this: Element, selector) {
      return selector !== ":focus-visible" && realMatches.call(this, selector)
    })
    try {
      const user = userEvent.setup()
      renderPage()
      await user.click(await screen.findByRole("button", { name: "调整策略" }))
      const dialog = within(await screen.findByRole("dialog"))
      expect(screen.queryByRole("tooltip")).not.toBeInTheDocument()
      await user.hover(dialog.getByRole("button", { name: "每批行数" }))
      expect(await screen.findByRole("tooltip")).toHaveTextContent("1–4096")
    } finally {
      spy.mockRestore()
    }
  })

  it("迁移中禁用再次启动和回滚，暂停成功后刷新状态", async () => {
    const user = userEvent.setup()
    mocked.pauseCompression.mockResolvedValue({ ...idleState, status: "paused" })
    renderCompression({ running: true, db: { framed_rows: 20 } })
    const pause = await screen.findByRole("button", { name: "暂停" })
    expect(screen.getByRole("button", { name: "迁移中…" })).toBeDisabled()
    await user.click(screen.getByRole("button", { name: "更多操作" }))
    expect(screen.getByRole("button", { name: "回滚为明文" })).toBeDisabled()
    withCompression({ state: { status: "paused" } })
    await user.click(pause)
    expect(mocked.pauseCompression).toHaveBeenCalledTimes(1)
    expect(await screen.findByRole("button", { name: "开始迁移" })).toBeEnabled()
  })

  it("一行都没压过时回滚项在更多操作里是禁用的", async () => {
    const user = userEvent.setup()
    renderCompression({ db: { framed_rows: 0 } })

    expect(await screen.findByRole("button", { name: "更多操作" })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "回滚为明文" })).not.toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "更多操作" }))
    const item = await screen.findByRole("button", { name: "回滚为明文" })
    expect(item).toBeDisabled()
  })

  it("已有压缩行时回滚要先过一道明确警告", async () => {
    const user = userEvent.setup()
    renderCompression({
      state: { status: "done", bytes_before: 1024 ** 3 },
      db: { framed_rows: 12468, pending_rows: 0 },
    })
    mocked.rollbackCompression.mockResolvedValue({ started: true })
    await user.click(await screen.findByRole("button", { name: "更多操作" }))
    await user.click(await screen.findByRole("button", { name: "回滚为明文" }))

    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByText(/库文件会明显变大/)).toBeInTheDocument()
    // 回滚完会重置迁移进度——不说的话，用户回来看到"从未运行"会以为白跑了。
    expect(within(dialog).getByText(/迁移进度会被重置/)).toBeInTheDocument()
    expect(mocked.rollbackCompression).not.toHaveBeenCalled()

    await user.click(within(dialog).getByRole("button", { name: "确认回滚" }))
    await waitFor(() => expect(mocked.rollbackCompression).toHaveBeenCalled())
  })

  describe("空间回收", () => {
    it("如实说出上一轮放掉多少、为什么停的、文件变了多少", async () => {
      const user = userEvent.setup()
      renderCompression({
        db: {
          auto_vacuum: 2,
          freelist_count: 336_000,
          file_size: 7.05 * 1024 ** 3,
        },
        reclaim: {
          status: "done",
          source: "startup",
          freed_pages: 1_374_982,
          freed_bytes: 5 * 1024 ** 3,
          file_size_before: 7.05 * 1024 ** 3,
          file_size_after: 1.46 * 1024 ** 3,
          calls: 336,
          duration_ms: 793_000,
          stop_reason: "empty",
        },
      })

      await user.click(await screen.findByRole("button", { name: /运行诊断/ }))
      expect(screen.getByText(/已释放 5/)).toBeInTheDocument()
      expect(screen.getByText(/空闲空间已全部回收/)).toBeInTheDocument()
      expect(screen.getByText(/服务启动时执行/)).toBeInTheDocument()
      // formatBytes 只保留一位小数（7.05 → 7.1），所以这里跟着它写。
      expect(screen.getByText(/文件大小 7\.1 GB → 1\.5 GB/)).toBeInTheDocument()
    })

    /**
     * `stalled` 是唯一一个 status=done 却带着 last_error 的收工。
     * 它的存在理由是：真机上那个 pragma 曾经被驱动**静默忽略参数**（一次只放一页），
     * 下一次可能变成一页都不放——那时"到点收工、剩余下次再放"和正常收工长得一模一样，
     * 于是报错必须**跟着它一起显示**，不能因为 status 是 done 就藏起来。
     */
    it("原地踏步时：既报出这个理由，也把具体数字显示出来", async () => {
      const user = userEvent.setup()
      renderCompression({
        db: { auto_vacuum: 2, freelist_count: 1_000 },
        reclaim: {
          status: "done",
          freed_pages: 0,
          stop_reason: "stalled",
          last_error: "这批放完 freelist 反而没减少：1000 → 1000",
        },
      })

      // 关键：status 是 done，但这句话照样得看得见。
      expect(await screen.findByText(/1000 → 1000/)).toBeInTheDocument()
      await user.click(screen.getByRole("button", { name: /运行诊断/ }))
      expect(screen.getByText(/本批未释放任何空闲页/)).toBeInTheDocument()
    })

    it("库没开 auto_vacuum 时说明回收是空操作，不许人点一个注定没反应的按钮", async () => {
      renderCompression({
        // 有空洞，但库是 auto_vacuum=0：这种情况下 `PRAGMA incremental_vacuum`
        // 实测 0.000 秒返回、文件一字节不缩。按钮亮着才是骗人。
        db: { auto_vacuum: 0, freelist_count: 1_374_982 },
      })

      // 「回收 <量>」与旁边那个「回收策略」链接都含"回收"，按前缀取前者。
      const button = await screen.findByRole("button", { name: /^回收 / })
      expect(button).toBeDisabled()
      expect(screen.getByText(/回收不会产生任何效果/)).toBeInTheDocument()
      expect(screen.getByText(/DB_AUTO_VACUUM_REBUILD=on/)).toBeInTheDocument()
    })

    it("没有可回收的页时按钮禁用，并说清是没空洞而不是坏了", async () => {
      renderCompression({ db: { auto_vacuum: 2, freelist_count: 0 } })

      // 没东西可放时不报量，按钮退回"回收空间"——与旁边那个
      // 「回收策略」链接、以及有量可放时的「回收 <量>」都区分开。
      const button = await screen.findByRole("button", { name: /^回收空间$/ })
      expect(button).toBeDisabled()
      expect(screen.getByText(/数据库中已不存在空闲页/)).toBeInTheDocument()
    })

    it("迁移在跑时回收让路，并说明是同一把维护锁", async () => {
      renderCompression({
        running: true,
        db: reclaimable,
      })

      expect(await screen.findByText(/两者使用同一把维护锁/)).toBeInTheDocument()
    })

    /**
     * 持续回收与单轮回收的账**不是一回事**，估算法因此分成两支：
     *
     *   - **单轮**：一轮封顶 90 秒，一个 5 GiB 的洞要十轮。这个"轮数"必须说出来——
     *     不说的话，用户点一次、看到"到点收工、还剩一大截"，只会以为它坏了。
     *   - **持续**：一轮恒等于一批（512 条语句恰好放 512 页），所以度量单位是**批**，
     *     而耗时里必须算上每批之间松手的那 0.1 秒。真机那趟 2,628 批，光松手就 4 分多钟——
     *     把它当零头漏掉，估算会比实际快一整截。
     */
    it("单轮按轮算、持续按批算，松手的等待也要计进去", () => {
      const single = estimateReclaim(RECLAIM_PAGES_PER_SEC * RECLAIM_BUDGET_SEC * 3, false)
      expect(single).toEqual({ rounds: 3, seconds: 3 * RECLAIM_BUDGET_SEC })

      // 不足一轮的零头也占一整轮：一轮跑不满 90 秒就收工，剩下的得下次再点。
      expect(estimateReclaim(1, false)).toEqual({ rounds: 1, seconds: RECLAIM_BUDGET_SEC })

      const pages = RECLAIM_PAGES_PER_BATCH * 10
      const continuous = estimateReclaim(pages, true)
      expect(continuous.rounds).toBe(10)
      // 10 批的搬运时间 + 10 次松手（各 0.1 秒）⇒ 严格大于纯搬运的折算值。
      expect(continuous.seconds).toBeGreaterThan(pages / RECLAIM_PAGES_PER_SEC)
      expect(continuous.seconds).toBe(Math.round(pages / RECLAIM_PAGES_PER_SEC + 10 * 0.1))
    })

    it("没东西可放时不做估算，给 0 而不是给一个假的时间", () => {
      for (const continuous of [false, true]) {
        expect(estimateReclaim(0, continuous)).toEqual({ rounds: 0, seconds: 0 })
        expect(estimateReclaim(Number.NaN, continuous)).toEqual({ rounds: 0, seconds: 0 })
      }
    })

    it.each([true, false])("确认前说明写锁代价，按选项提交一次 continuous=%s", async continuous => {
      const user = userEvent.setup()
      mocked.reclaimStorage.mockResolvedValue({ started: true, continuous })
      renderCompression({ db: reclaimable })
      await user.click(await screen.findByRole("button", { name: /^回收 / }))
      const dialog = within(await screen.findByRole("dialog"))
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

    it("回收中读数与按钮同步，不能再次开始，按停止只请求一次", async () => {
      const user = userEvent.setup()
      mocked.stopReclaim.mockResolvedValue({ stopping: true })
      renderCompression({ reclaiming: true, db: reclaimable })
      expect((await screen.findAllByText("回收中")).length).toBeGreaterThanOrEqual(2)
      expect(screen.getByRole("button", { name: "回收中" })).toBeDisabled()
      await user.click(screen.getByRole("button", { name: "停止" }))
      expect(mocked.stopReclaim).toHaveBeenCalledTimes(1)
    })

    it("按了停止但那一批还没跑完时，如实说自己正在停", async () => {
      renderCompression({
        reclaiming: true,
        reclaim_stopping: true,
        db: reclaimable,
      })

      // 那一刻后端还在跑（reclaiming 仍为真），界面若继续显示"回收中"，
      // 用户会以为按钮没生效、再按一下——后端会把第二下挡掉，
      // 于是"按了没反应"。
      expect(await screen.findByRole("button", { name: /正在停/ })).toBeDisabled()
    })

    it.each([
      ["empty", 2_628, /按计划自动触发/],
      ["budget", 1, /本轮时间已到/],
      ["stopped", 12, /已手动停止/],
      ["busy", 3, /回收已讓出資料庫維護鎖|回收已让出数据库维护锁/],
    ] as const)("回执区分结束原因 %s，仅持续模式显示批数", async (reason, rounds, text) => {
      const user = userEvent.setup()
      const continuous = reason !== "budget"
      renderCompression({
        db: { auto_vacuum: 2, freelist_count: 1_000 },
        reclaim: {
          status: "done",
          source: reason === "empty" ? "scheduled" : "manual",
          continuous,
          rounds,
          freed_pages: reason === "empty" ? 1_345_736 : 512,
          stop_reason: reason,
        },
      })
      await user.click(await screen.findByRole("button", { name: /运行诊断/ }))
      expect(screen.getByText(text)).toBeInTheDocument()
      if (reason === "empty") expect(screen.getByText(/2,628 批/)).toBeInTheDocument()
      if (!continuous) expect(screen.queryByText(/1 批/)).not.toBeInTheDocument()
    })

    it("定时回收开着时在读数行上挂一个小标，并提交改过的门槛与周期", async () => {
      const user = userEvent.setup()
      renderCompression({
        db: reclaimable,
        reclaim_policy: { enabled: true, min_bytes: 512 * 1024 ** 2, check_interval_sec: 1800 },
      })
      mocked.updateReclaimPolicy.mockResolvedValue({
        enabled: false,
        min_bytes: 0,
        check_interval_sec: 60,
      })

      // 后台自己会动这件事必须显示出来：不说的话，用户只能从
      // "我没点过，它怎么跑过了"里反推。
      expect(
        await screen.findByText(/可回收空間超過 512 MB 時，每 30 分鐘檢查一次|可回收空间超过 512 MB 时，每 30 分钟检查一次/)
      ).toBeInTheDocument()

      await user.click(screen.getByRole("button", { name: "回收策略" }))
      const dialog = await screen.findByRole("dialog")
      // 关掉开关后保存：门槛与周期照旧带上去，不被开关连坐清零。
      await user.click(within(dialog).getByRole("switch"))
      await user.click(within(dialog).getByRole("button", { name: "保存" }))

      await waitFor(() =>
        expect(mocked.updateReclaimPolicy).toHaveBeenCalledWith({
          enabled: false,
          min_bytes: 512 * 1024 ** 2,
          check_interval_sec: 1800,
        })
      )
    })
  })

  describe("重整（VACUUM）", () => {
    /**
     * 重整与回收是同一个目标的**两条路**，判据完全独立：
     *
     *   - 回收要库开 auto_vacuum（否则是一条 0.000 秒的空操作），重整**不要求**；
     *   - 重整要 2 倍库大小的可用磁盘，回收不需要。
     *
     * 所以这张卡上不能只有一个"能不能点"的结论——最常见的现场恰好是
     * "回收点不动（no_auto_vacuum）但重整可以"。这条用例钉的就是两句话各说各的。
     */
    it("库没开 auto_vacuum 时回收点不动，但重整照常可点", async () => {
      renderCompression({
        db: {
          auto_vacuum: 0,
          freelist_count: 336_000,
          file_size: 1024 ** 3,
          disk_free_bytes: 8 * 1024 ** 3,
        },
      })

      // 回收那条路断在 auto_vacuum 上。
      expect(await screen.findByText(/回收不會產生任何效果|回收不会产生任何效果/)).toBeInTheDocument()
      expect(screen.getByRole("button", { name: /^回收 / })).toBeDisabled()
      // 重整这条路与它无关。空闲 8 GiB 对 1 GiB 的库绰绰有余（要 2 GiB + 余量）。
      expect(screen.getByRole("button", { name: "立即重整" })).toBeEnabled()
    })

    it("磁盘不够时说清差多少，并把按钮禁掉而不是让人白点", async () => {
      renderCompression({
        db: {
          auto_vacuum: 2,
          freelist_count: 336_000,
          file_size: 6 * 1024 ** 3,
          // 6 GiB 的库要 12 GiB + 余量，只给 8 GiB。
          disk_free_bytes: 8 * 1024 ** 3,
        },
      })

      // 理由要写出来：一个灰着的按钮不写原因，只会被当成故障。
      expect(await screen.findByText(/重整空间不足/)).toBeInTheDocument()
      expect(screen.getByRole("button", { name: "立即重整" })).toBeDisabled()
      // 同一条路走不通不该连坐另一条：回收不需要额外磁盘，照样可点。
      expect(screen.getByRole("button", { name: /^回收 / })).toBeEnabled()
    })

    it("状态量不到时不猜空间够不够，一律禁掉这条重路", async () => {
      renderCompression({ db: null })

      // 判据取重整自己那一句：库里另有两处"量不到"的说明，混在一起会找到多个。
      expect(await screen.findByText(/無法確認磁碟空間是否夠用|无法确认磁盘空间是否够用/)).toBeInTheDocument()
      expect(screen.getByRole("button", { name: "立即重整" })).toBeDisabled()
    })

    it("点重整要过一次确认，代价与回收分开说清", async () => {
      const user = userEvent.setup()
      renderCompression({
        db: {
          auto_vacuum: 2,
          freelist_count: 336_000,
          file_size: 7 * 1024 ** 3,
          disk_free_bytes: 32 * 1024 ** 3,
        },
      })
      mocked.vacuumStorage.mockResolvedValue({
        started: true,
        plan: { file_size: 7 * 1024 ** 3, free_bytes: 32 * 1024 ** 3, need_bytes: 14 * 1024 ** 3 },
      })
      await user.click(await screen.findByRole("button", { name: "立即重整" }))

      const dialog = await screen.findByRole("dialog")
      // 它的代价与回收**不是一回事**：回收期间写入排队但多半成功，重整期间读写
      // 都进不来。说成"变慢"就是把一次真实的不可用轻描淡写了。
      expect(within(dialog).getByText(/不是「變慢」|不是「变慢」/)).toBeInTheDocument()
      // 停不了这件事必须在按下之前说：它没有"批次之间"这个时机。
      expect(within(dialog).getByText(/無法中途停止|无法中途停止/)).toBeInTheDocument()
      expect(mocked.vacuumStorage).not.toHaveBeenCalled()

      await user.click(within(dialog).getByRole("button", { name: "开始重整" }))
      await waitFor(() => expect(mocked.vacuumStorage).toHaveBeenCalledTimes(1))
    })

    /**
     * 重整在跑时的界面与回收**必须分得开**：
     *
     *   - 文案是"重整中"（用户点了重整，看到"回收中"会以为点错了）；
     *   - **不画「停止」**——VACUUM 是一条语句，没有批间这个时机，后端也会明确
     *     拒绝。画一个按下去必然报错的按钮，不如不画。
     *
     * 判据取 `reclaiming_kind` 而**不是**回执里的 `reclaim.kind`：后者写的是上一次
     * 跑完的那趟（running 记录要等收工才落库），正在跑的时候它是张冠李戴的旧值。
     * 这条用例特意把两者**设成相反的**，谁用错了立刻就会红。
     */
    it("重整在跑时说的是重整中，而且不画「停止」", async () => {
      renderCompression({
        reclaiming: true,
        reclaiming_kind: "vacuum",
        // 回执是上一次**回收**留下的：拿它当"正在干什么"是错的。
        reclaim: { status: "done", kind: "reclaim", stop_reason: "empty" },
        db: reclaimable,
      })

      // 两处「重整中」：读数行一处、按钮一处。用 findAllByText 是因为它们说的是
      // 同一句话——这正是想要的形状（按钮自己报"我在重整中"，而不是回到"立即重整"）。
      expect((await screen.findAllByText("重整中")).length).toBeGreaterThan(0)
      expect(screen.queryByRole("button", { name: "停止" })).not.toBeInTheDocument()
      // 重整期间两条路都不该能再点：库被整个独占着。
      // 重整那颗按钮的文案此刻是「重整中」，所以判据取它而不是「立即重整」。
      expect(screen.getByRole("button", { name: "重整中" })).toBeDisabled()
      expect(screen.getByRole("button", { name: /^回收 / })).toBeDisabled()
    })

    it("回收在跑时照旧给「停止」，且不把上一次的重整回执说成正在重整", async () => {
      renderCompression({
        reclaiming: true,
        reclaiming_kind: "reclaim",
        reclaim: { status: "done", kind: "vacuum", stop_reason: "vacuumed" },
        db: reclaimable,
      })

      // 同上：读数行与按钮都写着「回收中」。
      expect((await screen.findAllByText("回收中")).length).toBeGreaterThan(0)
      expect(screen.getByRole("button", { name: "停止" })).toBeInTheDocument()
    })

    // 回执那一行按 kind 分两套说法：重整没有"执行了几条语句"这回事（它是整库重写），
    // 而回收那套里的批量读数正是它的诊断价值所在。混着说的话，一次重整会显示成
    // "执行 0 条语句"，看起来像什么事都没干。
    it("重整的回执不说「执行了几条语句」", async () => {
      const user = userEvent.setup()
      renderCompression({
        reclaim: {
          status: "done",
          kind: "vacuum",
          source: "manual",
          stop_reason: "vacuumed",
          file_size_before: 7 * 1024 ** 3,
          file_size_after: 128 * 1024 ** 2,
          duration_ms: 57_000,
          calls: 0,
        },
        db: { auto_vacuum: 2, freelist_count: 0 },
      })

      await user.click(await screen.findByRole("button", { name: /运行诊断/ }))
      // 耗时由 formatDurationMs 给，单位是**拉丁 s**（`57s` 而非「57 秒」）——
      // 那句 "实测 7 GiB 的库约 57 秒" 是估算行的说明文案，不是这里要判的读数。
      expect(screen.getByText(/耗[時时] 57s/)).toBeInTheDocument()
      expect(screen.queryByText(/執行 0 條語句|执行 0 条语句/)).not.toBeInTheDocument()
      expect(screen.queryByText(/條語句$|条语句$/)).not.toBeInTheDocument()
    })
  })

  // ── 重整那几个纯函数 ──
  //
  // 它们是"能被算错而不会报错"的那一类：算错了界面照样渲染，只是给出的
  // "约多久 / 够不够"是错的。所以判据单独钉一遍。
  describe("重整的估算", () => {
    it("耗时按库文件大小折算，实测基准是 7.06 GiB / 57 秒", () => {
      // 基准点自己：7.06 GiB 应当落在 55–59 秒那一档。
      const sevenGiB = 7.06 * 1024 ** 3
      const sec = estimateVacuumSec(sevenGiB)
      expect(sec).toBeGreaterThanOrEqual(55)
      expect(sec).toBeLessThanOrEqual(59)
      // 常量本身要贴着这个基准：取整到秒会差几百字节，所以用相对误差判，
      // 钉的是"它就是 7.06 GiB / 57 秒"这件事，不是某一位小数。
      expect(VACUUM_BYTES_PER_SEC).toBeCloseTo(sevenGiB / 57, -6)

      // 空库与坏值不给假时间。
      expect(estimateVacuumSec(0)).toBe(0)
      expect(estimateVacuumSec(Number.NaN)).toBe(0)
      // 再小也至少 1 秒：界面上给一个 0 秒的"预计"和没给一样。
      expect(estimateVacuumSec(1)).toBe(1)
    })

    it("要的磁盘是 2 倍库大小加余量，与后端 enoughDisk 同一套算术", () => {
      const oneGiB = 1024 ** 3
      expect(vacuumNeedBytes(oneGiB)).toBe(2 * oneGiB + VACUUM_DISK_MARGIN)
      expect(vacuumNeedBytes(0)).toBe(0)

      expect(hasRoomForVacuum(oneGiB, 2 * oneGiB + VACUUM_DISK_MARGIN)).toBe(true)
      // 差一个字节也算不够：这条判据错了的后果是 VACUUM 中途磁盘满，
      // 而那是唯一能把库留在说不清状态的做法。
      expect(hasRoomForVacuum(oneGiB, 2 * oneGiB + VACUUM_DISK_MARGIN - 1)).toBe(false)
    })

    it("空闲磁盘量不到（0）时一律算不够，不把未知当充足", () => {
      // 后端量不到时给 0。把它当"空间无限"的代价是让用户白点一次、
      // 甚至写盘写到一半满；反过来误禁的代价只是这条路暂时不能用。
      expect(hasRoomForVacuum(1024 ** 2, 0)).toBe(false)
      expect(hasRoomForVacuum(1024 ** 2, -1)).toBe(false)
      expect(hasRoomForVacuum(1024 ** 2, Number.NaN)).toBe(false)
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
    const pending = pendingConfig()
    mocked.updateConfig.mockReturnValueOnce(pending.promise)
    renderPage()
    await screen.findByText("已启用 · 保留最近 7 天")
    await user.click(screen.getByRole("button", { name: "编辑清理" }))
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
    renderPage()
    await screen.findByText(/仅补充空值/)
    await user.click(screen.getAllByRole("button", { name: "编辑配置" }).at(-1)!)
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
    await user.type(await expand(), ", invalid")
    await user.click(dialog.getByRole("switch", { name: "自动填写" }))
    expect(dialog.queryByRole("textbox")).not.toBeInTheDocument()
    await save(["litellm"], false)
    expect(screen.queryByText(/自定义来源：litellm/)).not.toBeInTheDocument()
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
    await user.type(input, "litellm， models.dev, litellm")
    expect(dialog.getByText("按当前顺序尝试：litellm → models.dev")).toBeInTheDocument()
    await save(custom)
  })

  it("编辑来源为不支持的名称时提示并阻止提交，修正后可保存", async () => {
    const { user, dialog, click, expand, save } = await openAutofill()
    const input = await expand()
    await user.clear(input)
    await user.type(input, "openrouter，models.dev")
    expect(dialog.getByRole("alert")).toHaveTextContent("不支持的数据源：openrouter")
    expect(input).toHaveAttribute("aria-invalid", "true")
    await click("保存")
    expect(mocked.updateConfig).not.toHaveBeenCalled()
    expect(screen.getByRole("dialog")).toBeInTheDocument()

    await user.clear(input)
    await user.type(input, "vercel，models.dev，models.dev")
    expect(dialog.queryByRole("alert")).not.toBeInTheDocument()
    await save(["vercel", "models.dev"])
  })
})
