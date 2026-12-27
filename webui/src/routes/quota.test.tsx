import { render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"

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
        builtins={[]} defaults={{ refresh: 60, warning: 80 }} onOpenChange={vi.fn()} onSaved={vi.fn()}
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
  it("余量还没落地时不宣称「没有配置数据源」，并声明正在读取", () => {
    run.mockReturnValue(new Promise(() => {}))
    render(<QuotaPage />)

    expect(screen.getByRole("status")).toHaveTextContent("正在读取余量")
    expect(screen.queryByText("还没有配置数据源")).not.toBeInTheDocument()
  })

  it("没有数据源时给出去处，而不是一片空白", async () => {
    run.mockResolvedValue(runResult([]))
    render(<QuotaPage />)

    expect(await screen.findByText("还没有配置数据源")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "手动添加" })).toBeInTheDocument()
    expect(screen.queryByText("最紧张")).not.toBeInTheDocument()
  })

  it("取数失败给出原文，而不是装成空态", async () => {
    run.mockRejectedValue(new Error("上游 502"))
    render(<QuotaPage />)

    expect(await screen.findByText("读取余量失败")).toBeInTheDocument()
    expect(screen.getByText("上游 502")).toBeInTheDocument()
    expect(screen.queryByText("还没有配置数据源")).not.toBeInTheDocument()
  })

  it("重试按钮再跑一轮，且是强制取数（不走缓存）", async () => {
    run.mockRejectedValueOnce(new Error("网络不可达"))
    const user = userEvent.setup()
    render(<QuotaPage />)
    const card = (await screen.findByText("读取余量失败")).parentElement!
    run.mockClear()
    await user.click(within(card).getByRole("button", { name: "刷新" }))

    await waitFor(() => expect(run).toHaveBeenCalledWith({ force: true }))
    expect(await screen.findByText("最紧张")).toBeInTheDocument()
  })

  it("单源刷新替换结果但不重读配置", async () => {
    vi.mocked(refreshQuotaSource).mockResolvedValue(runResult([source({ latencyMs: 77 })]))
    render(<QuotaPage />)
    await userEvent.setup().click(await screen.findByRole("button", { name: /只刷新/ }))
    expect(await screen.findByText("77ms")).toBeInTheDocument()
    expect(refreshQuotaSource).toHaveBeenCalledWith("s1")
    expect(getConfig).toHaveBeenCalledTimes(1)
    expect(run).toHaveBeenCalledTimes(1)
  })

  it("摘要条把最紧张那条的名字与状态都写出来，状态不只靠颜色", async () => {
    twoItems()
    const bar = (await screen.findByText("最紧张")).parentElement!
    expect(within(bar).getByText("告警")).toBeInTheDocument()
    expect(bar).toHaveTextContent("测试源 · 信用卡")
    expect(bar).toHaveTextContent("85%")
  })

  it("数据源照常渲染，条数与正常源数写进摘要", async () => {
    render(<QuotaPage />)

    expect(await screen.findByText(/共 1 条余量/)).toBeInTheDocument()
    expect(screen.getByText(/1\/1 个数据源正常/)).toBeInTheDocument()
    expect(screen.getByText("12ms")).toBeInTheDocument()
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

describe("额度页 · 重置时间", () => {
  it("报告还有多久重置——这是唯一会随时间变旧的读数", async () => {
    showItems(item({
      id: "fiveHour",
      label: "5 小时限额",
      window: "5h",
      resetAt: new Date(Date.now() + 2 * 3600_000).toISOString(),
    }))
    expect(await screen.findByText(/2 小时后重置/)).toBeInTheDocument()
  })

  it("重置时间已过时说「已到重置时间」，而不是负数或空白", async () => {
    showItems(item({ resetAt: new Date(Date.now() - 60_000).toISOString() }))
    expect(await screen.findByText(/已到重置时间/)).toBeInTheDocument()
  })

  it("没给重置时间的源不显示这一段，也不显示成 0", async () => {
    render(<QuotaPage />)

    await screen.findByText(/共 1 条余量/)
    expect(screen.queryByText(/重置/)).not.toBeInTheDocument()
  })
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
  it("交给编辑器的是配置里那份完整源，而不是卡片上的取数结果", async () => {
    getConfig.mockResolvedValue(config([{ ...disabled, id: "s1", name: "测试源", enabled: true }]))
    const user = userEvent.setup()
    render(<QuotaPage />)

    await user.click(
      await screen.findByRole("button", { name: "数据源配置（接口 / 脚本 / 密钥）" })
    )

    expect(screen.getByDisplayValue("https://api.example.com/usage")).toBeInTheDocument()
    expect(screen.getByDisplayValue("45")).toBeInTheDocument()
  })
})

describe("额度页 · 停用的数据源", () => {
  const enabled = { ...disabled, enabled: true }
  const enable = async () => userEvent.setup().click(await screen.findByRole("button", { name: "启用" }))

  beforeEach(() => {
    getConfig.mockResolvedValue(config([disabled]))
    run.mockResolvedValue(runResult([]))
    update.mockResolvedValue(enabled)
  })

  it("停用源仍然是一张卡，而不是从页面上消失", async () => {
    render(<QuotaPage />)

    expect(await screen.findByText("备用的超算")).toBeInTheDocument()
    expect(screen.getByText("已停用")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "启用" })).toBeInTheDocument()
    expect(screen.queryByText("还没有配置数据源")).not.toBeInTheDocument()
  })

  it("一个都没启用时说清是「全停了」，而不是说「还没配置」", async () => {
    render(<QuotaPage />)

    expect(await screen.findByText(/所有数据源都已停用/)).toBeInTheDocument()
    expect(screen.queryByText(/个数据源正常/)).not.toBeInTheDocument()
  })

  it("点「启用」发出的是配置里那一份完整源，而不是只有 id 与开关", async () => {
    render(<QuotaPage />)
    await enable()
    await waitFor(() => expect(update).toHaveBeenCalledWith({ ...disabled, enabled: true }))
  })

  it("启用后连配置一起重取，卡片当场变成正常卡", async () => {
    getConfig.mockResolvedValueOnce(config([disabled])).mockResolvedValue(config([enabled]))
    run.mockResolvedValueOnce(runResult([])).mockResolvedValue(
      runResult([source({ id: "s2", name: "备用的超算" })])
    )
    render(<QuotaPage />)
    await enable()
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
