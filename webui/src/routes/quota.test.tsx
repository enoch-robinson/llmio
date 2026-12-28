import { render, screen, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"
import { deferNextInAct } from "@/test/async"

import QuotaPage from "@/routes/quota"
import { QuotaEditorDialog } from "@/routes/quota-editor"
import { QuotaItemDialog } from "@/routes/quota-item-dialog"
import { QuotaSettingsDialog } from "@/routes/quota-settings"
import { QuotaSourceViewDialog } from "@/routes/quota-source-view"
import { getQuotaConfig, refreshQuotaSource, runQuotaSources, updateQuotaSource } from "@/lib/api"
import {
  QUOTA_VIEW_STORAGE_KEY,
  QUOTA_VIEW_VERSION,
  saveQuotaView,
  type QuotaConfigResponse,
  type QuotaItem,
  type QuotaRunResult,
  type QuotaSource,
  type QuotaSourceResult,
  type QuotaViewPrefs,
} from "@/lib/quota"

vi.mock("@/lib/api", () => ({
  getQuotaConfig: vi.fn(),
  runQuotaSources: vi.fn(),
  refreshQuotaSource: vi.fn(),
  updateQuotaConfig: vi.fn(),
  createQuotaSource: vi.fn(),
  updateQuotaSource: vi.fn(),
  deleteQuotaSource: vi.fn(),
  testQuotaSource: vi.fn(),
}))

const getConfig = vi.mocked(getQuotaConfig)
const run = vi.mocked(runQuotaSources)
const update = vi.mocked(updateQuotaSource)

function item(over: Partial<QuotaItem> = {}): QuotaItem {
  return {
    id: "plan",
    label: "套餐",
    used: 80,
    total: 100,
    remaining: 20,
    percent: 80,
    unit: "CREDITS",
    window: "month",
    status: "ok",
    text: "80 / 100",
    ...over,
  }
}

function source(over: Partial<QuotaSourceResult> = {}): QuotaSourceResult {
  return {
    id: "s1",
    name: "测试源",
    type: "http",
    enabled: true,
    ok: true,
    items: [item()],
    status: "ok",
    latencyMs: 12,
    updatedAt: 1_700_000_000_000,
    cached: false,
    ...over,
  }
}

function config(sources: QuotaSource[] = [], writeEnabled = true): QuotaConfigResponse {
  return {
    config: { refreshInterval: 60, warningAt: 80, sources },
    builtins: [],
    configPath: "/data/quota.config.json",
    writeEnabled,
    defaultRefresh: 60,
    defaultWarning: 80,
  }
}

function runResult(sources: QuotaSourceResult[]): QuotaRunResult {
  const ok = sources.filter((s) => s.ok)
  return {
    generatedAt: 1_700_000_000_000,
    refreshInterval: 60,
    warningAt: 80,
    sources,
    summary: {
      totalSources: sources.length,
      okSources: ok.length,
      failSources: sources.length - ok.length,
      totalItems: ok.reduce((n, s) => n + (s.items?.length ?? 0), 0),
      worst: null,
    },
  }
}

function seedView(overrides: QuotaViewPrefs["overrides"], chartStyle: QuotaViewPrefs["chartStyle"] = "ring") {
  const prefs = { chartStyle, overrides, showMeta: chartStyle !== "ring", version: QUOTA_VIEW_VERSION }
  localStorage.setItem(QUOTA_VIEW_STORAGE_KEY, saveQuotaView(prefs))
}

function showItems(...items: QuotaItem[]) {
  run.mockResolvedValue(runResult([source({ items })]))
  return render(<QuotaPage />)
}

function twoItems() {
  return showItems(
    item({ percent: 10 }),
    item({ id: "card", label: "信用卡", percent: 85, status: "warning" })
  )
}

const disabled: QuotaSource = {
  id: "s2",
  name: "备用的超算",
  enabled: false,
  type: "http",
  url: "https://api.example.com/usage",
  timeout: 45,
}

beforeEach(async () => {
  vi.clearAllMocks()
  localStorage.clear()
  getConfig.mockResolvedValue(config())
  run.mockResolvedValue(runResult([source()]))
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe.each(["条目", "数据源"])("%s展示草稿", (kind) => {
  function setup() {
    const onChange = vi.fn()
    const onReset = vi.fn()
    const onOpenChange = vi.fn()
    const dialog = () => {
      const props = { open: true, source: source(), override: {}, onChange, onOpenChange }
      return kind === "条目"
        ? <QuotaItemDialog {...props} item={item()} />
        : <QuotaSourceViewDialog {...props} onReset={onReset} />
    }
    const { rerender } = render(dialog())
    return { onChange, onReset, onOpenChange, refresh: () => rerender(dialog()) }
  }

  it("切换隐藏和后台刷新都保留输入，取消不写入", async () => {
    const user = userEvent.setup()
    const { onChange, onReset, onOpenChange, refresh } = setup()
    const name = screen.getByPlaceholderText(kind === "条目" ? "套餐" : "留空用原名称")
    await user.type(name, "新标题")
    await user.click(screen.getByRole("switch"))
    refresh()
    expect(name).toHaveValue("新标题")
    expect(screen.getByRole("switch", { name: /^隐藏/ })).toBeChecked()
    await user.click(screen.getByRole("button", { name: "取消" }))
    expect(onOpenChange).toHaveBeenCalledWith(false)
    expect(onChange).not.toHaveBeenCalled()
    expect(onReset).not.toHaveBeenCalled()
  })

  it("保存一次提交全部字段", async () => {
    const user = userEvent.setup()
    const { onChange } = setup()
    await user.type(screen.getByRole("textbox", { name: "显示名称" }), "新标题")
    await user.type(screen.getByRole("textbox", { name: /显示格式|卡片备注/ }), "内容")
    await user.click(screen.getByRole("combobox", { name: "图表样式" }))
    await user.click(screen.getByRole("option", { name: "用量环" }))
    await user.click(screen.getByRole("switch"))
    expect(onChange).not.toHaveBeenCalled()
    await user.click(screen.getByRole("button", { name: "保存" }))
    expect(onChange).toHaveBeenCalledTimes(1)
    expect(onChange).toHaveBeenCalledWith({
      ...(kind === "条目" ? { label: "新标题", format: "内容" } : { name: "新标题", note: "内容" }),
      chartStyle: "ring",
      hidden: true,
    })
  })

  it("明确重置只走一次对应的清除动作", async () => {
    const { onChange, onReset } = setup()
    await userEvent.setup().click(screen.getByRole("button", { name: /^清除/ }))
    if (kind === "条目") {
      expect(onChange).toHaveBeenCalledTimes(1)
      expect(onChange).toHaveBeenCalledWith({ label: "", format: "", chartStyle: null, hidden: false })
    } else {
      expect(onChange).not.toHaveBeenCalled()
      expect(onReset).toHaveBeenCalledTimes(1)
    }
  })
})

describe("后台刷新配置", () => {
  it("保留全局设置草稿", async () => {
    const user = userEvent.setup()
    const dialog = () => <QuotaSettingsDialog open config={config()} onOpenChange={vi.fn()} onSaved={vi.fn()} />
    const { rerender } = render(dialog())
    const refresh = screen.getByDisplayValue("60")
    await user.clear(refresh)
    await user.type(refresh, "45")
    rerender(dialog())
    expect(refresh).toHaveValue(45)
    expect(refresh).toHaveAccessibleName("后端缓存（秒）")
    expect(screen.getByRole("spinbutton", { name: "告警阈值（%）" })).toHaveValue(80)
  })

  it("保留编辑器表单和多行文本", async () => {
    const user = userEvent.setup()
    const dialog = () => (
      <QuotaEditorDialog
        open source={{ id: "s1", type: "http", name: "源", enabled: true }}
        builtins={[]} onOpenChange={vi.fn()} onSaved={vi.fn()}
      />
    )
    const { rerender } = render(dialog())
    await user.type(screen.getByDisplayValue("源"), "草稿")
    await user.type(screen.getByPlaceholderText("JSON 请求体"), "123")
    rerender(dialog())
    expect(screen.getByDisplayValue("源草稿")).toHaveAccessibleName("数据源名称")
    expect(screen.getByDisplayValue("123")).toHaveAccessibleName("请求体")
    for (const role of ["combobox", "spinbutton", "switch"]) {
      for (const control of screen.getAllByRole(role)) expect(control).toHaveAccessibleName()
    }
  })
})

describe("额度页", () => {
  it("读取结束后才显示空态和手动添加入口", async () => {
    const pending = deferNextInAct(run)
    render(<QuotaPage />)
    expect(screen.getByRole("status")).toHaveTextContent("正在读取余量")
    expect(screen.queryByText("还没有配置数据源")).not.toBeInTheDocument()
    await pending.resolve(runResult([]))
    expect(screen.getByText("还没有配置数据源")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "手动添加" })).toBeInTheDocument()
    expect(screen.queryByText("最紧张")).not.toBeInTheDocument()
  })

  it("取数失败显示原文，重试强制刷新", async () => {
    run.mockRejectedValueOnce(new Error("上游 502"))
    render(<QuotaPage />)
    const card = (await screen.findByText("读取余量失败")).parentElement!
    expect(screen.getByText("上游 502")).toBeInTheDocument()
    expect(screen.queryByText("还没有配置数据源")).not.toBeInTheDocument()
    await userEvent.setup().click(within(card).getByRole("button", { name: "刷新" }))
    expect(run).toHaveBeenLastCalledWith({ force: true })
    expect(await screen.findByText("最紧张")).toBeInTheDocument()
  })

  it("单源刷新不重读配置，早发的全量刷新不能覆盖单源结果", async () => {
    const user = userEvent.setup()
    render(<QuotaPage />)
    const single = await screen.findByRole("button", { name: /只刷新/ })
    const slow = deferNextInAct(run)
    await user.click(screen.getByRole("button", { name: "刷新" }))
    vi.mocked(refreshQuotaSource).mockResolvedValueOnce(runResult([source({ latencyMs: 77 })]))
    await user.click(single)
    expect(refreshQuotaSource).toHaveBeenCalledWith("s1")
    expect(getConfig).toHaveBeenCalledTimes(2)
    expect(run).toHaveBeenCalledTimes(2)
    await slow.resolve(runResult([]))
    expect(screen.getByText("77ms")).toBeInTheDocument()
  })

  it("摘要条把最紧张那条的名字与状态都写出来，状态不只靠颜色", async () => {
    twoItems()
    const bar = (await screen.findByText("最紧张")).parentElement!
    expect(within(bar).getByText("告警")).toBeInTheDocument()
    expect(bar).toHaveTextContent("测试源 · 信用卡")
    expect(bar).toHaveTextContent("85%")
  })

  it("正常源写进摘要，未给重置时间时省略倒计时", async () => {
    render(<QuotaPage />)

    expect(await screen.findByText(/共 1 条余量/)).toBeInTheDocument()
    expect(screen.getByText(/1\/1 个数据源正常/)).toBeInTheDocument()
    expect(screen.getByText("12ms")).toBeInTheDocument()
    expect(screen.queryByText(/重置/)).not.toBeInTheDocument()
  })
})

describe("额度页 · 用量环卡片", () => {
  it.each([
    ["指定环，未选中的信用卡仍有进度条", "ring", "套餐 10%", /信用卡/],
    ["未指定时回落到最紧张的一条", undefined, "信用卡 85%", /套餐/],
    ["指定为纯文字的条目没有进度条", "text", "信用卡 85%", null],
  ] as const)("%s", async (_, chartStyle, ring, meter) => {
    seedView(chartStyle ? { "s1::plan": { chartStyle } } : {})
    const { container } = twoItems()
    await screen.findByText(/共 2 条余量/)
    const rings = container.querySelectorAll("[data-slot=usage-ring]")
    expect(rings).toHaveLength(1)
    expect(rings[0]).toHaveTextContent(ring)
    const meters = screen.queryAllByRole("meter")
    expect(meters).toHaveLength(meter ? 1 : 0)
    if (meter) expect(meters[0]).toHaveAccessibleName(meter)
  })
})

it.each([
  [2 * 3600_000, /2 小时后重置/],
  [-60_000, /已到重置时间/],
] as const)("重置时间偏移 %i 毫秒", async (offset, expected) => {
  showItems(item({ window: "5h", resetAt: new Date(Date.now() + offset).toISOString() }))
  expect(await screen.findByText(expected)).toBeInTheDocument()
})

it.each([
  ["自定义这一条", "跟随本数据源"],
  ["展示设置（名称 / 样式 / 格式）", "以条目为准"],
])("%s 的图表样式说明指出 %s", async (name, hint) => {
  render(<QuotaPage />)
  await userEvent.setup().click(await screen.findByRole("button", { name }))
  expect(document.querySelector("[data-slot=chart-style-hint]")).toHaveTextContent(hint)
})

describe("额度页 · 编辑入口", () => {
  it("用完整配置打开编辑器，旧保存回执不关闭重新打开的草稿", async () => {
    getConfig.mockResolvedValue(config([{ ...disabled, id: "s1", name: "测试源", enabled: true }]))
    const user = userEvent.setup()
    render(<QuotaPage />)

    const edit = () => screen.findByRole("button", { name: "数据源配置（接口 / 脚本 / 密钥）" })
    await user.click(await edit())

    expect(screen.getByDisplayValue("https://api.example.com/usage")).toBeInTheDocument()
    expect(screen.getByDisplayValue("45")).toBeInTheDocument()

    const saved = deferNextInAct(update)
    await user.click(screen.getByRole("button", { name: "保存" }))
    await user.click(screen.getByRole("button", { name: "取消" }))
    await user.click(await edit())
    await user.type(screen.getByDisplayValue("测试源"), "草稿")
    await saved.resolve({ ...disabled, id: "s1" })
    expect(screen.getByDisplayValue("测试源草稿")).toBeInTheDocument()
  })
})

describe("额度页 · 停用的数据源", () => {
  const enabled = { ...disabled, enabled: true }

  beforeEach(() => {
    getConfig.mockResolvedValue(config([disabled]))
    run.mockResolvedValue(runResult([]))
    update.mockResolvedValue(enabled)
  })

  it("全停时显示停用卡，启用提交完整配置并刷新为正常卡", async () => {
    getConfig.mockResolvedValueOnce(config([disabled])).mockResolvedValue(config([enabled]))
    run.mockResolvedValueOnce(runResult([])).mockResolvedValue(
      runResult([source({ id: "s2", name: "备用的超算" })])
    )
    render(<QuotaPage />)
    expect(await screen.findByText("备用的超算")).toBeInTheDocument()
    expect(screen.getByText("已停用")).toBeInTheDocument()
    expect(screen.getByText(/所有数据源都已停用/)).toBeInTheDocument()
    expect(screen.queryByText(/个数据源正常|还没有配置数据源/)).not.toBeInTheDocument()
    await userEvent.setup().click(screen.getByRole("button", { name: "启用" }))
    expect(update).toHaveBeenCalledWith(enabled)
    expect(getConfig).toHaveBeenCalledTimes(2)
    expect(await screen.findByText("12ms")).toBeInTheDocument()
    expect(screen.queryByText("已停用")).not.toBeInTheDocument()
    expect(run).toHaveBeenLastCalledWith({ force: undefined })
  })

  it("停用源的展示自定义不会被取数那一轮顺手清掉", async () => {
    seedView({ s2: { name: "我的超算" } }, "progress")
    render(<QuotaPage />)
    expect(await screen.findByText("我的超算")).toBeInTheDocument()
    const saved = JSON.parse(localStorage.getItem(QUOTA_VIEW_STORAGE_KEY)!)
    expect(saved.overrides.s2).toEqual({ name: "我的超算" })
  })

  it("摘要条把停用的数量一并报出来", async () => {
    run.mockResolvedValue(runResult([source()]))
    render(<QuotaPage />)
    expect(await screen.findByText(/1 个数据源已停用/)).toBeInTheDocument()
  })

  it("只读模式下停用卡不摆启用按钮：改了也不会生效", async () => {
    getConfig.mockResolvedValue(config([disabled], false))
    render(<QuotaPage />)

    expect(await screen.findByText("备用的超算")).toBeInTheDocument()
    const content = screen.getByText("备用的超算").closest(".overflow-y-auto")
    expect(content).toContainElement(screen.getByText(/LLMIO_QUOTA_ALLOW_WRITE=false/))
    expect(screen.queryByRole("button", { name: "启用" })).not.toBeInTheDocument()
  })
})
