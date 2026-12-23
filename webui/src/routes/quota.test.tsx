import { render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"

import QuotaPage from "@/routes/quota"
import { getChatgptQuota, setChatgptDiagnostics } from "@/routes/providers/chatgpt-api"
import { QuotaEditorDialog } from "@/routes/quota-editor"
import { QuotaItemDialog } from "@/routes/quota-item-dialog"
import { QuotaSettingsDialog } from "@/routes/quota-settings"
import { QuotaSourceViewDialog } from "@/routes/quota-source-view"
import { getQuotaConfig, runQuotaSources, updateQuotaSource } from "@/lib/api"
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

// 列表里既有本页自己用的两个取数，也有子对话框（编辑器 / 导入 / 全局设置）
// 在模块加载时就绑定走的写接口：这里少写一个，那些子模块拿到的就是 undefined。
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

vi.mock("@/routes/providers/chatgpt-api", () => ({
  getChatgptQuota: vi.fn(),
  setChatgptDiagnostics: vi.fn(),
  CHATGPT_USAGE_URL: "https://chatgpt.com/settings/usage",
}))

const mocked = {
  getQuotaConfig: vi.mocked(getQuotaConfig),
  runQuotaSources: vi.mocked(runQuotaSources),
  updateQuotaSource: vi.mocked(updateQuotaSource),
}

/**
 * 额度页的四态测试（方案 §5.2 的 C 层）。
 *
 * 这一页原先有两处"两态长得一样"的毛病，都由四态断言钉住：加载中的骨架在
 * 无障碍树上没有 role="status"，与"没有配置数据源"无从区分；读取失败被塞进
 * 空态里，于是"没取到"被读成了"这里本来就没有"。断言的是页面在什么条件下
 * 说什么话，不是排版。
 */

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

function config(over: Partial<QuotaConfigResponse> = {}): QuotaConfigResponse {
  return {
    config: { refreshInterval: 60, warningAt: 80, sources: [] },
    builtins: [],
    configPath: "/data/quota.config.json",
    writeEnabled: true,
    defaultRefresh: 60,
    defaultWarning: 80,
    ...over,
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

beforeEach(async () => {
  vi.clearAllMocks()
  vi.mocked(getChatgptQuota).mockResolvedValue({ authorized_at: null, quota: { windows: [] } })
  // 展示偏好存在 localStorage 里，用例之间不清会互相串味
  localStorage.clear()
  mocked.getQuotaConfig.mockResolvedValue(config())
  mocked.runQuotaSources.mockResolvedValue(runResult([source()]))
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("ChatGPT 订阅余量", () => {
  it("没有其他源也能查看真实窗口，更新后不保留已失效的额度", async () => {
    const user = userEvent.setup()
    const now = new Date().toISOString()
    mocked.runQuotaSources.mockResolvedValue(runResult([]))
    vi.mocked(getChatgptQuota).mockResolvedValue({
      authorized_at: now,
      quota: { windows: [
        { minutes: 10080, used_percent: 36.2, observed_at: now, source: "sse" },
        { minutes: 300, used_percent: 0, observed_at: now, source: "header" },
      ] },
    })
    render(<QuotaPage />)
    expect(await screen.findByText("剩余 63.8%")).toBeVisible()
    expect(screen.getByText("剩余 100%")).toBeVisible()
    expect(screen.getByRole("link", { name: "官方用量" })).toHaveAttribute("href", "https://chatgpt.com/settings/usage")
    const priorRuns = mocked.runQuotaSources.mock.calls.length
    vi.mocked(getChatgptQuota).mockResolvedValue({ authorized_at: now, quota: { windows: [] } })
    await user.click(screen.getByRole("button", { name: "更新 ChatGPT 本地快照" }))
    await waitFor(() => expect(screen.queryByText("剩余 63.8%")).toBeNull())
    expect(mocked.runQuotaSources).toHaveBeenCalledTimes(priorRuns)
  })

  it("缺失窗口不画进度条，诊断绑定本次授权，不调用配置源", async () => {
    const user = userEvent.setup()
    const now = new Date().toISOString()
    mocked.runQuotaSources.mockResolvedValue(runResult([]))
    vi.mocked(getChatgptQuota).mockResolvedValue({ authorized_at: now, quota: { windows: [] } })
    render(<QuotaPage />)
    await user.click(await screen.findByText("额度诊断"))
    expect(screen.getByText("上游暂未返回有效额度")).toBeVisible()
    expect(screen.queryByRole("meter")).toBeNull()
    vi.mocked(getChatgptQuota).mockResolvedValueOnce({ authorized_at: now, quota: {
      windows: [], diagnostics: {
        expires_at: new Date(Date.now() + 300000).toISOString(),
        responses: 2, header_hits: 1, events: 14, sse_hits: 0,
      },
    } })
    await user.click(screen.getByRole("button", { name: "开始诊断（5 分钟）" }))
    expect(await screen.findByText("0 / 14")).toBeVisible()
    await user.click(screen.getByRole("button", { name: "停止诊断" }))
    expect(vi.mocked(setChatgptDiagnostics).mock.calls).toEqual([
      [{ authorized_at: now, enabled: true }], [{ authorized_at: now, enabled: false }],
    ])
    expect(mocked.runQuotaSources).toHaveBeenCalledTimes(1)
  })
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

describe("额度页 · 加载", () => {
  it("余量还没落地时不宣称「没有配置数据源」，并声明正在读取", () => {
    mocked.runQuotaSources.mockReturnValue(new Promise(() => {}))
    render(<QuotaPage />)

    expect(screen.getByRole("status")).toHaveTextContent("正在读取余量")
    expect(screen.queryByText("还没有配置数据源")).not.toBeInTheDocument()
  })
})

describe("额度页 · 空", () => {
  it("没有数据源时给出去处，而不是一片空白", async () => {
    mocked.runQuotaSources.mockResolvedValue(runResult([]))
    render(<QuotaPage />)

    expect(await screen.findByText("还没有配置数据源")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "手动添加" })).toBeInTheDocument()
    // 一条余量都没有，摘要条就没有可说的
    expect(screen.queryByText("最紧张")).not.toBeInTheDocument()
  })
})

describe("额度页 · 错误", () => {
  it("取数失败给出原文，而不是装成空态", async () => {
    mocked.runQuotaSources.mockRejectedValue(new Error("上游 502"))
    render(<QuotaPage />)

    expect(await screen.findByText("读取余量失败")).toBeInTheDocument()
    expect(screen.getByText("上游 502")).toBeInTheDocument()
    // 失败与空态必须分得开：文案一样时，"没取到"会被读成"没有配置"
    expect(screen.queryByText("还没有配置数据源")).not.toBeInTheDocument()
  })

  it("重试按钮再跑一轮，且是强制取数（不走缓存）", async () => {
    mocked.runQuotaSources.mockRejectedValue(new Error("网络不可达"))
    const user = userEvent.setup()
    render(<QuotaPage />)

    // 工具栏上也有一个"刷新"，这里要的是失败卡片里的那一个
    const card = (await screen.findByText("读取余量失败")).parentElement!
    mocked.runQuotaSources.mockResolvedValue(runResult([source()]))
    mocked.runQuotaSources.mockClear()

    await user.click(within(card).getByRole("button", { name: "刷新" }))

    await waitFor(() => expect(mocked.runQuotaSources).toHaveBeenCalledWith({ force: true }))
    expect(await screen.findByText("最紧张")).toBeInTheDocument()
  })
})

describe("额度页 · 有数据", () => {
  it("摘要条把最紧张那条的名字与状态都写出来，状态不只靠颜色", async () => {
    mocked.runQuotaSources.mockResolvedValue(
      runResult([
        source({
          items: [
            item({ id: "plan", label: "套餐", status: "ok", percent: 10 }),
            item({ id: "card", label: "信用卡", status: "warning", percent: 85 }),
          ],
        }),
      ])
    )
    render(<QuotaPage />)

    const bar = (await screen.findByText("最紧张")).parentElement!
    // 徽标里必须有一个可读的字：只换颜色的小圆点对色盲用户不可用
    expect(within(bar).getByText("告警")).toBeInTheDocument()
    expect(bar).toHaveTextContent("测试源 · 信用卡")
    expect(bar).toHaveTextContent("85%")
  })

  it("数据源照常渲染，条数与正常源数写进摘要", async () => {
    render(<QuotaPage />)

    // 这两句前面都带一个"· "分隔符，因此按子串匹配
    expect(await screen.findByText(/共 1 条余量/)).toBeInTheDocument()
    expect(screen.getByText(/1\/1 个数据源正常/)).toBeInTheDocument()
    // 卡片自己的读数：摘要条上没有它，能证明卡片确实渲染了
    expect(screen.getByText("12ms")).toBeInTheDocument()
  })
})

describe("额度页 · 用量环卡片", () => {
  /** 一份"卡片用环"的展示偏好，条目样式由调用方给。 */
  function seedView(overrides: QuotaViewPrefs["overrides"]) {
    localStorage.setItem(
      QUOTA_VIEW_STORAGE_KEY,
      saveQuotaView({
        chartStyle: "ring",
        showMeta: false,
        version: QUOTA_VIEW_VERSION,
        overrides,
      })
    )
  }

  function twoItems() {
    return runResult([
      source({
        items: [
          item({ id: "plan", label: "套餐", percent: 10, status: "ok" }),
          item({ id: "card", label: "信用卡", percent: 85, status: "warning" }),
        ],
      }),
    ])
  }

  it("指定了环的那条画环，其余画进度条而不是退化成文字", async () => {
    // 用户要的是"选定哪几个显示用量环，其他进度条"。旧版只有固定的
    // "最紧张的那条画环、其余只列文字"，既选不了，也没有条可看。
    seedView({ "s1::plan": { chartStyle: "ring" } })
    mocked.runQuotaSources.mockResolvedValue(twoItems())
    const { container } = render(<QuotaPage />)

    await screen.findByText(/共 2 条余量/)
    expect(container.querySelectorAll('[data-slot="usage-ring"]')).toHaveLength(1)
    const meters = screen.getAllByRole("meter")
    expect(meters).toHaveLength(1)
    // 画条的那条是没被选中的"信用卡"，不是被选中的"套餐"
    expect(meters[0]).toHaveAccessibleName(/信用卡/)
  })

  it("一条都没指定时回落到最紧张的那条，与旧版行为一致", async () => {
    seedView({})
    mocked.runQuotaSources.mockResolvedValue(twoItems())
    const { container } = render(<QuotaPage />)

    await screen.findByText(/共 2 条余量/)
    expect(container.querySelectorAll('[data-slot="usage-ring"]')).toHaveLength(1)
    // 环画的是最紧张的"信用卡"（85%），"套餐"让出位置去画进度条。
    // 按环的读屏文本断言：页面上"信用卡"与"85%"各出现不止一次（摘要条也有），
    // 只有环里那一条带得上这个组合。
    expect(container.querySelector('[data-slot="usage-ring"]')).toHaveTextContent("信用卡 85%")
    expect(screen.getAllByRole("meter")).toHaveLength(1)
  })

  it("条目被指定为纯文字时不摆进度条", async () => {
    seedView({ "s1::plan": { chartStyle: "text" } })
    mocked.runQuotaSources.mockResolvedValue(twoItems())
    const { container } = render(<QuotaPage />)

    await screen.findByText(/共 2 条余量/)
    // "套餐"被指定成纯文字，于是既不是环、也不该有进度条
    expect(container.querySelectorAll('[data-slot="usage-ring"]')).toHaveLength(1)
    expect(screen.queryAllByRole("meter")).toHaveLength(0)
  })
})

describe("额度页 · 重置时间", () => {
  it("报告还有多久重置——这是唯一会随时间变旧的读数", async () => {
    // opencode 这类套餐按 5 小时/周/月三档放量，接口本来就回了 resetsAt，
    // 但整条链路上没有一处渲染它，卡片上只有用量。用户看这一页最想知道的
    // 恰恰是"还要等多久"。
    mocked.runQuotaSources.mockResolvedValue(
      runResult([
        source({
          items: [
            item({
              id: "fiveHour",
              label: "5 小时限额",
              window: "5h",
              resetAt: new Date(Date.now() + 2 * 3600_000).toISOString(),
            }),
          ],
        }),
      ])
    )
    render(<QuotaPage />)

    expect(await screen.findByText(/2 小时后重置/)).toBeInTheDocument()
  })

  it("重置时间已过时说「已到重置时间」，而不是负数或空白", async () => {
    // 到点却没刷新是常态（缓存窗口内的读数就是旧的）。这时报"还有 -3 分钟"
    // 或干脆不报，用户都无从判断手上这份数据是不是过期的。
    mocked.runQuotaSources.mockResolvedValue(
      runResult([
        source({
          items: [item({ resetAt: new Date(Date.now() - 60_000).toISOString() })],
        }),
      ])
    )
    render(<QuotaPage />)

    expect(await screen.findByText(/已到重置时间/)).toBeInTheDocument()
  })

  it("没给重置时间的源不显示这一段，也不显示成 0", async () => {
    mocked.runQuotaSources.mockResolvedValue(runResult([source()]))
    render(<QuotaPage />)

    await screen.findByText(/共 1 条余量/)
    expect(screen.queryByText(/重置/)).not.toBeInTheDocument()
  })
})

describe("额度页 · 图表样式的说明", () => {
  // 这一组钉的是**说明里那句点明回落目标的话**，不是整段措辞：原先两处
  // 都只写"跟随卡片 / 跟随全局"，没说跟的是三层偏好里的哪一层，用户读到
  // 的是"卡片样式是定死的"。断言因此落在说明元素上——把话改回去就红。
  // 必须按 data-slot 取元素而不是按文字搜：占位符本身就写着"跟随本数据源"，
  // 全文搜的话说明整段删掉也照样通过。
  function hint() {
    return document.querySelector('[data-slot="chart-style-hint"]')
  }

  it("条目对话框说明「跟随本数据源」是回落到这个数据源那一档", async () => {
    const user = userEvent.setup()
    render(<QuotaPage />)

    await user.click(await screen.findByRole("button", { name: "自定义这一条" }))
    expect(hint()).toHaveTextContent("跟随本数据源")
  })

  it("数据源展示设置说明条目自己设置过时以条目为准", async () => {
    const user = userEvent.setup()
    render(<QuotaPage />)

    await user.click(
      await screen.findByRole("button", { name: "展示设置（名称 / 样式 / 格式）" })
    )
    expect(hint()).toHaveTextContent("以条目为准")
  })
})

describe("额度页 · 编辑入口", () => {
  it("交给编辑器的是配置里那份完整源，而不是卡片上的取数结果", async () => {
    // 这一条钉的是**接线**：卡片手里只有取数结果（id / 名称 / 类型），
    // 配置那一份才有 url、超时、请求头。保存是整份替换，接错了线就等于
    // 让用户每次编辑都把这些字段重填一遍，不填就没了——而且没有任何提示。
    // 类型系统拦不住这种错：QuotaSourceResult 在结构上满足 QuotaSource。
    mocked.getQuotaConfig.mockResolvedValue(
      config({
        config: {
          refreshInterval: 60,
          warningAt: 80,
          sources: [
            {
              id: "s1",
              name: "测试源",
              enabled: true,
              type: "http",
              url: "https://api.example.com/usage",
              timeout: 45,
            },
          ],
        },
      })
    )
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
  /** 配置里的一条源。默认就是"停用"，这一组用例关心的正是这种。 */
  function configSource(over: Partial<QuotaSource> = {}): QuotaSource {
    return {
      id: "s2",
      name: "备用的超算",
      enabled: false,
      type: "http",
      url: "https://api.example.com/usage",
      timeout: 45,
      ...over,
    }
  }

  /** 一个停用源的配置（默认没有启用的源，取数结果为空）。 */
  function withDisabled(...sources: QuotaSource[]): QuotaConfigResponse {
    return config({ config: { refreshInterval: 60, warningAt: 80, sources } })
  }

  it("停用源仍然是一张卡，而不是从页面上消失", async () => {
    // 修的就是这一条：停用源不进取数结果（服务端只跑启用源），原先卡片
    // 是从结果渲染的，于是它整个从页面上消失——看不见也就点不开，
    // 想再启用只能去 shell 里改 db/quota.config.json。
    mocked.getQuotaConfig.mockResolvedValue(withDisabled(configSource()))
    mocked.runQuotaSources.mockResolvedValue(runResult([]))
    render(<QuotaPage />)

    expect(await screen.findByText("备用的超算")).toBeInTheDocument()
    expect(screen.getByText("已停用")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "启用" })).toBeInTheDocument()
    // 空态会说"还没有配置数据源"，可这里明明有一个，只是关着
    expect(screen.queryByText("还没有配置数据源")).not.toBeInTheDocument()
  })

  it("一个都没启用时说清是「全停了」，而不是说「还没配置」", async () => {
    mocked.getQuotaConfig.mockResolvedValue(withDisabled(configSource()))
    mocked.runQuotaSources.mockResolvedValue(runResult([]))
    render(<QuotaPage />)

    expect(await screen.findByText(/所有数据源都已停用/)).toBeInTheDocument()
    // 0/0 个数据源正常这种读数没有意义，摘要条整条不出现
    expect(screen.queryByText(/个数据源正常/)).not.toBeInTheDocument()
  })

  it("点「启用」发出的是配置里那一份完整源，而不是只有 id 与开关", async () => {
    // 更新端点是整份替换：只发 id + enabled 会把 url、超时、密钥一并抹掉，
    // 而且服务端不会报错——用户再打开编辑器才会发现配置没了。
    const src = configSource()
    mocked.getQuotaConfig.mockResolvedValue(withDisabled(src))
    mocked.runQuotaSources.mockResolvedValue(runResult([]))
    mocked.updateQuotaSource.mockResolvedValue({ ...src, enabled: true })
    const user = userEvent.setup()
    render(<QuotaPage />)

    await user.click(await screen.findByRole("button", { name: "启用" }))

    await waitFor(() =>
      expect(mocked.updateQuotaSource).toHaveBeenCalledWith({ ...src, enabled: true })
    )
  })

  it("启用后连配置一起重取，卡片当场变成正常卡", async () => {
    // 只重取结果不够：enabled 在配置与结果里各有一份，配置还是旧的
    // 就仍会把它当成停用，这个开关会看起来时灵时不灵。
    const src = configSource()
    mocked.getQuotaConfig
      .mockResolvedValueOnce(withDisabled(src))
      .mockResolvedValue(withDisabled({ ...src, enabled: true }))
    mocked.runQuotaSources
      .mockResolvedValueOnce(runResult([]))
      .mockResolvedValue(runResult([source({ id: "s2", name: "备用的超算" })]))
    mocked.updateQuotaSource.mockResolvedValue({ ...src, enabled: true })
    const user = userEvent.setup()
    render(<QuotaPage />)

    await user.click(await screen.findByRole("button", { name: "启用" }))

    // 变成正常卡：读数与"只刷新这一个数据源"的入口都在了
    expect(await screen.findByText("12ms")).toBeInTheDocument()
    expect(screen.queryByText("已停用")).not.toBeInTheDocument()
    // 重取走的是缓存口径（不带 force）：其余源不该因为这一次开关被重打
    expect(mocked.runQuotaSources).toHaveBeenLastCalledWith({ force: undefined })
  })

  it("停用源的展示自定义不会被取数那一轮顺手清掉", async () => {
    // 清理覆盖原先按"取数结果里的 id"算，停用源不在结果里，于是它一停用，
    // 用户给起的显示名与挑的样式就一起没了——再启用也回不来。
    localStorage.setItem(
      QUOTA_VIEW_STORAGE_KEY,
      saveQuotaView({
        chartStyle: "progress",
        showMeta: true,
        version: QUOTA_VIEW_VERSION,
        overrides: { s2: { name: "我的超算" } },
      })
    )
    mocked.getQuotaConfig.mockResolvedValue(withDisabled(configSource()))
    mocked.runQuotaSources.mockResolvedValue(runResult([]))
    render(<QuotaPage />)

    // 卡片上就用的改名，说明这一份覆盖还在
    expect(await screen.findByText("我的超算")).toBeInTheDocument()
    const saved = JSON.parse(localStorage.getItem(QUOTA_VIEW_STORAGE_KEY)!)
    expect(saved.overrides.s2).toEqual({ name: "我的超算" })
  })

  it("摘要条把停用的数量一并报出来", async () => {
    mocked.getQuotaConfig.mockResolvedValue(withDisabled(configSource()))
    render(<QuotaPage />)

    // 默认那个 mock 会返回一个启用的源 s1，于是摘要条在、停用数也在
    expect(await screen.findByText(/1 个数据源已停用/)).toBeInTheDocument()
  })

  it("只读模式下停用卡不摆启用按钮：改了也不会生效", async () => {
    mocked.getQuotaConfig.mockResolvedValue({
      ...withDisabled(configSource()),
      writeEnabled: false,
    })
    mocked.runQuotaSources.mockResolvedValue(runResult([]))
    render(<QuotaPage />)

    expect(await screen.findByText("备用的超算")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "启用" })).not.toBeInTheDocument()
  })
})
