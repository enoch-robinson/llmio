import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import AuthKeysPage from "@/routes/auth-keys"
import { advanceTime, deferNext, deferNextInAct, runDebounced } from "@/test/async"
import { model } from "@/test/routing-fixtures"
import { formatNumber } from "@/lib/format"
import { copyToClipboard } from "@/lib/utils"
import { formatExpiryMoment, localEndOfDayIso } from "@/routes/auth-key-expiry"
import {
  createAuthKey,
  getAuthKeys,
  getModelOptions,
  getOpenCodeModels,
  toggleAuthKeyStatus,
  updateAuthKey,
  type AuthKey,
} from "@/lib/api"

// 这一页的数据全部经过 api.ts，切断它就断开了本页的全部 IO。
// 清单要完整（含对话框与表单用到的写入端点）——漏一个会让它在运行时是
// undefined，而不是"没被调用"。
vi.mock("@/lib/api", () => ({
  apiRequest: vi.fn(async (path: string) => path === "/privacy/policies"
    ? { config: { policies: [] }, version: 1, routes: [] }
    : { items: {}, version: 0 }),
  createAuthKey: vi.fn(),
  deleteAuthKey: vi.fn(),
  getAuthKeys: vi.fn(),
  getModelOptions: vi.fn(),
  getOpenCodeModels: vi.fn(),
  toggleAuthKeyStatus: vi.fn(),
  updateAuthKey: vi.fn(),
}))

vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>()
  return { ...actual, copyToClipboard: vi.fn() }
})

const mocked = {
  getAuthKeys: vi.mocked(getAuthKeys),
  getModelOptions: vi.mocked(getModelOptions),
  getOpenCodeModels: vi.mocked(getOpenCodeModels),
  copyToClipboard: vi.mocked(copyToClipboard),
}

/**
 * 密钥页的四态测试（方案 §5.2 的 C 层）。
 *
 * 与模型路由页、供应商页同一处缺陷、同一组钉子：`fetchAuthKeys` 原先失败
 * 只 console.error，正文照旧说"暂无 API Key"。这一组里"取数失败不说没有数据"
 * 是核心断言，其余三态顺带覆盖。
 *
 * 与另两页一样，这一页是桌面表格 + 手机卡片两套并行实现，同一个名字在 DOM
 * 里出现两次，按文字找的地方一律限定在 `within(table())` 内。
 */
function key(over: Partial<AuthKey> = {}): AuthKey {
  return {
    ID: 7,
    CreatedAt: "2026-01-01T00:00:00Z",
    UpdatedAt: "2026-01-01T00:00:00Z",
    Name: "team-a",
    Key: "sk-abcdef123456",
    Status: true,
    IOLog: false,
    AllowAll: true,
    Models: null,
    ExpiresAt: null,
    UsageCount: 3,
    LastUsedAt: null,
    ...over,
  }
}

function page(items: AuthKey[], over: Partial<{ total: number; pages: number }> = {}) {
  return {
    data: items,
    total: over.total ?? items.length,
    page: 1,
    page_size: 20,
    pages: over.pages ?? 1,
  }
}

function renderPage() {
  return render(
    <MemoryRouter>
      <AuthKeysPage />
    </MemoryRouter>
  )
}

/** 唯一的那张表（桌面表格；手机卡片不是 table） */
function table(): Promise<HTMLElement> {
  return screen.findByRole("table")
}

function desktopMaskedKey(list: HTMLElement): HTMLElement {
  const node = list.querySelector<HTMLElement>('[data-slot="masked-key"]')
  if (!node) throw new Error("missing desktop masked key")
  return node
}

function mobileMaskedKey(list: HTMLElement): HTMLElement {
  const nodes = Array.from(
    document.querySelectorAll<HTMLElement>('[data-slot="masked-key"]'),
  ).filter((node) => !list.contains(node))
  if (nodes.length !== 1) {
    throw new Error(`expected 1 mobile masked key, got ${nodes.length}`)
  }
  return nodes[0]
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.copyToClipboard.mockReset().mockResolvedValue(undefined)
  mocked.getAuthKeys.mockReset().mockResolvedValue(page([key()]))
  mocked.getModelOptions.mockResolvedValue([model()])
  mocked.getOpenCodeModels.mockResolvedValue({
    responses: ["gpt-test", "other-model"],
    chat: ["gpt-test", "other-model"],
  })
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

async function newDraft(user: ReturnType<typeof userEvent.setup>, name?: string) {
  const header = within(screen.getByRole("banner"))
  await user.click(header.getByRole("button", { name: "新建 API Key" }))
  const dialog = await screen.findByRole("dialog")
  if (name) {
    await user.click(within(dialog).getByLabelText("项目名称"))
    await user.paste(name)
  }
  return dialog
}

describe("密钥页 · 加载", () => {
  it("筛选器可按名称操作，旧查询不能覆盖新的空结果", async () => {
    const user = userEvent.setup()
    const initial = deferNext(mocked.getAuthKeys)
    mocked.getAuthKeys.mockResolvedValue(page([]))
    renderPage()
    expect(screen.getByRole("textbox", { name: "搜索" })).toBeInTheDocument()
    expect(screen.getByRole("combobox", { name: "访问范围" })).toBeInTheDocument()
    expect(screen.getByRole("combobox", { name: "条数" })).toBeInTheDocument()
    await user.click(screen.getByRole("combobox", { name: "状态" }))
    await user.click(screen.getByRole("option", { name: "禁用" }))
    await screen.findByText("没有符合筛选条件的 API Key")

    await act(async () => initial.resolve(page([key()])))
    expect(screen.getByText("没有符合筛选条件的 API Key")).toBeInTheDocument()
    expect(screen.queryByRole("table")).not.toBeInTheDocument()
  })

  it("首屏没有输入搜索词时，防抖计时不会把刚翻到的第二页重置", async () => {
    vi.useFakeTimers()
    try {
      const first = deferNextInAct(mocked.getAuthKeys)
      const second = deferNextInAct(mocked.getAuthKeys)
      renderPage()
      await first.resolve(page([key()], { total: 21, pages: 2 }))
      fireEvent.click(screen.getByRole("button", { name: "下一页" }))
      await advanceTime(400)
      expect(mocked.getAuthKeys.mock.calls.map(([query]) => query?.page)).toEqual([1, 2])
      await second.resolve({ ...page([key({ Name: "second" })], { total: 21, pages: 2 }), page: 2 })
      expect(screen.getByText("共 21 条，第 2 / 2 页")).toBeInTheDocument()
      expect(within(screen.getByRole("table")).getByText("second")).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it("越界只补查最后一页，纠偏和失败期间保留旧分页但不展示无效列表", async () => {
    const user = userEvent.setup()
    mocked.getAuthKeys.mockResolvedValueOnce(page([key()], { total: 21, pages: 2 }))
    const second = deferNextInAct(mocked.getAuthKeys)
    const correction = deferNextInAct(mocked.getAuthKeys)
    renderPage()
    await table()
    await user.click(screen.getByRole("button", { name: "下一页" }))
    expect(screen.getByText("共 21 条，第 2 / 2 页")).toBeInTheDocument()
    expect(screen.queryByText("team-a")).not.toBeInTheDocument()

    await second.resolve(page([], { pages: 0 }))
    expect(screen.getByRole("status")).toHaveTextContent("加载 API Key 列表")
    expect(screen.queryByText("暂无 API Key")).not.toBeInTheDocument()
    expect(screen.getByText("共 21 条，第 1 / 2 页")).toBeInTheDocument()
    await correction.reject(new Error(""))
    expect(screen.getByText("API Key 列表加载失败")).toBeInTheDocument()
    expect(screen.getByText("共 21 条，第 1 / 2 页")).toBeInTheDocument()
    expect(screen.queryByRole("table")).not.toBeInTheDocument()
    expect(screen.queryByText("team-a")).not.toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: /重试/ }))
    expect(within(await table()).getByText("team-a")).toBeInTheDocument()
    expect(screen.getByText("共 1 条，第 1 / 1 页")).toBeInTheDocument()
    expect(mocked.getAuthKeys.mock.calls.map(([query]) => query?.page)).toEqual([1, 2, 1, 1])
  })

  it("旧开关写入完成只刷新当前筛选，忽略被刷新取代的响应", async () => {
    const user = userEvent.setup()
    const write = deferNextInAct(vi.mocked(toggleAuthKeyStatus))
    renderPage()
    const toggle = within(await table()).getByRole("switch", { name: "切换启用状态" })
    await user.click(toggle)
    expect(toggle).not.toBeChecked()
    expect(toggle).toBeDisabled()
    const stale = deferNextInAct(mocked.getAuthKeys)
    await user.click(screen.getByRole("combobox", { name: "状态" }))
    await user.click(screen.getByRole("option", { name: "禁用" }))
    mocked.getAuthKeys.mockResolvedValue(page([]))
    await write.resolve(key({ Status: false }))
    await stale.resolve(page([key()]))
    expect(screen.getByText("没有符合筛选条件的 API Key")).toBeInTheDocument()
    expect(mocked.getAuthKeys.mock.calls.map(([query]) => query?.status)).toEqual([undefined, "inactive", "inactive"])
  })

  it("启用筛选下禁用密钥后，按当前筛选同步列表和条数", async () => {
    const user = userEvent.setup()
    renderPage()
    await table()
    await user.click(screen.getByRole("combobox", { name: "状态" }))
    await user.click(screen.getByRole("option", { name: "启用" }))
    const list = await table()
    vi.mocked(toggleAuthKeyStatus).mockResolvedValueOnce(key({ Status: false }))
    mocked.getAuthKeys.mockResolvedValue(page([], { pages: 0 }))
    await user.click(within(list).getByRole("switch", { name: "切换启用状态" }))

    expect(await screen.findByText("没有符合筛选条件的 API Key")).toBeInTheDocument()
    expect(screen.getByText("共 0 个")).toBeInTheDocument()
    expect(mocked.getAuthKeys).toHaveBeenLastCalledWith(expect.objectContaining({ status: "active" }))
  })

  it("禁用失败时恢复原状态和操作能力，不刷新列表", async () => {
    const user = userEvent.setup()
    renderPage()
    const list = await table()
    const toggle = within(list).getByRole("switch", { name: "切换启用状态" })
    vi.mocked(toggleAuthKeyStatus).mockRejectedValueOnce(new Error("无法保存"))
    const count = mocked.getAuthKeys.mock.calls.length
    await user.click(toggle)
    expect(toggleAuthKeyStatus).toHaveBeenCalledWith(7)
    await waitFor(() => expect(toggle).toBeChecked())
    expect(toggle).toBeEnabled()
    expect(mocked.getAuthKeys).toHaveBeenCalledTimes(count)
  })

  it("请求未落地时声明正在加载，不说没有数据", async () => {
    mocked.getAuthKeys.mockReturnValue(new Promise(() => {}))

    renderPage()

    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("加载 API Key 列表"))
    expect(screen.queryByText("暂无 API Key")).not.toBeInTheDocument()
  })
})

describe("密钥页 · 空", () => {
  it("一个 Key 都没有时给出新建入口，而不是一条死路", async () => {
    mocked.getAuthKeys.mockResolvedValue(page([]))

    renderPage()

    expect(await screen.findByText("暂无 API Key")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "新建 API Key" })).toBeInTheDocument()
  })

  it("筛选筛空与本来就没有，说法不同", async () => {
    renderPage()
    await within(await table()).findByText("team-a")

    mocked.getAuthKeys.mockResolvedValue(page([]))
    const search = screen.getByPlaceholderText("名称或 API Key")
    await runDebounced(400, () => fireEvent.change(search, { target: { value: "没有这个" } }))
    expect(await screen.findByText("没有符合筛选条件的 API Key", {}, { timeout: 2000 })).toBeInTheDocument()
    expect(screen.queryByText("暂无 API Key")).not.toBeInTheDocument()
  })
})

describe("密钥页 · 错误", () => {
  it("取数失败时给出原文与重试入口，而不是说没有数据", async () => {
    mocked.getAuthKeys.mockRejectedValueOnce(new Error("500 internal error"))

    renderPage()

    expect(await screen.findByText("API Key 列表加载失败")).toBeInTheDocument()
    expect(screen.getByText("500 internal error")).toBeInTheDocument()
    expect(screen.queryByText("暂无 API Key")).not.toBeInTheDocument()
  })

  it("重试后就地恢复成列表，并按当前分页参数重取", async () => {
    const user = userEvent.setup()
    mocked.getAuthKeys.mockRejectedValueOnce(new Error("500 internal error"))
    renderPage()
    await screen.findByText("API Key 列表加载失败")

    mocked.getAuthKeys.mockResolvedValue(page([key()]))
    await user.click(screen.getByRole("button", { name: /重试/ }))

    expect(await within(await table()).findByText("team-a")).toBeInTheDocument()
    expect(mocked.getAuthKeys).toHaveBeenLastCalledWith({
      page: 1,
      page_size: 20,
      status: undefined,
      allow_all: undefined,
      search: undefined,
    })
  })

  it("模型列表取数失败时，模型选择区说失败，而不是说无匹配模型", async () => {
    const user = userEvent.setup()
    mocked.getModelOptions.mockRejectedValueOnce(new Error("模型服务不可用"))
    renderPage()
    await table()
    const dialog = await newDraft(user)

    expect(await within(dialog).findByText("模型列表加载失败")).toBeInTheDocument()
    expect(within(dialog).getByText("模型服务不可用")).toBeInTheDocument()
    expect(within(dialog).queryByText("无匹配模型")).not.toBeInTheDocument()
  })

  it("模型选择区就地重试，恢复后列出模型", async () => {
    const user = userEvent.setup()
    mocked.getModelOptions.mockRejectedValueOnce(new Error("模型服务不可用"))
    renderPage()
    await table()
    const dialog = await newDraft(user)
    await within(dialog).findByText("模型列表加载失败")
    // A tall form must scroll inside the viewport, including the retry state.
    expect(dialog).toHaveClass("max-h-[90dvh]", "overflow-y-auto")

    // 新 Key 默认"无限制"，那一区是 pointer-events-none，先解开再点重试
    expect(within(dialog).getByText(/ChatGPT 订阅额度/)).toBeInTheDocument()
    await user.click(within(dialog).getByRole("checkbox", { name: "无限制" }))
    expect(within(dialog).queryByText(/ChatGPT 订阅额度/)).not.toBeInTheDocument()
    mocked.getModelOptions.mockResolvedValue([model()])
    await user.click(within(dialog).getByRole("button", { name: /重试/ }))

    expect(await within(dialog).findByText("gpt-test")).toBeInTheDocument()
    expect(within(dialog).queryByText("模型列表加载失败")).not.toBeInTheDocument()
  })
})

describe("密钥页 · 有数据", () => {
  it("列表里只显示经遮蔽的 Key，整串要显式点开", async () => {
    const secret = "sk-abcdef123456"
    renderPage()

    const list = await table()
    // 整串不在列表里：肩窥一眼就是一把可用的钥匙
    expect(desktopMaskedKey(list).textContent).toBe("sk••••••56")
    expect(mobileMaskedKey(list).textContent).toBe("sk••••56")
    expect(screen.queryByText(secret)).not.toBeInTheDocument()
  })

  it("长密钥桌面显示前 8 后 6，手机显示前 6 后 4，且任何提示都不泄露整串", async () => {
    const user = userEvent.setup({ delay: null })
    const secret = "sk-1234567890abcdefghij"
    mocked.getAuthKeys.mockResolvedValue(page([key({ Key: secret })]))
    renderPage()

    const list = await table()
    const desktop = desktopMaskedKey(list)
    expect(desktop.textContent).toBe(
      `${secret.slice(0, 8)}••••••${secret.slice(-6)}`,
    )
    expect(desktop).toHaveClass("font-mono", "whitespace-nowrap")
    const dots = desktop.querySelector<HTMLElement>('[data-slot="key-dots"]')
    expect(dots).toHaveTextContent("••••••")
    expect(dots).toHaveClass("text-muted-foreground/60")

    const mobile = mobileMaskedKey(list)
    expect(mobile.textContent).toBe(
      `${secret.slice(0, 6)}••••${secret.slice(-4)}`,
    )
    expect(document.body.textContent).not.toContain(secret)
    for (const element of Array.from(document.querySelectorAll<HTMLElement>("[title], [aria-label]"))) {
      expect(element.getAttribute("title") ?? "").not.toContain(secret)
      expect(element.getAttribute("aria-label") ?? "").not.toContain(secret)
    }

    const copy = within(list).getByRole("button", { name: "复制 Key" })
    await runDebounced(300, () => Promise.all([user.hover(copy), vi.advanceTimersByTimeAsync(0)]))
    const tooltip = await screen.findByRole("tooltip")
    expect(tooltip).not.toHaveTextContent(secret)
  })

  it("长度 20 开始使用长格式", async () => {
    const long = "0123456789abcdefghij"
    mocked.getAuthKeys.mockResolvedValue(page([key({ Key: long })]))
    renderPage()
    const list = await table()
    expect(desktopMaskedKey(list).textContent).toBe(
      `${long.slice(0, 8)}••••••${long.slice(-6)}`,
    )
  })

  it("长度 19 仍按短密钥充分遮蔽", async () => {
    const short = "0123456789abcdefghij".slice(0, 19)
    mocked.getAuthKeys.mockResolvedValue(page([key({ Key: short })]))
    renderPage()
    const list = await table()
    expect(desktopMaskedKey(list).textContent).toBe(
      `${short.slice(0, 2)}••••••${short.slice(-2)}`,
    )
  })

  it.each([
    ["abcdefghijkl", "ab••••••kl", "ab••••kl"],
    ["abcdefghi", "a••••••i", "a••••i"],
    ["abcdef", "••••••", "••••"],
    ["z", "••••••", "••••"],
  ])("短密钥 %s 充分遮蔽，极短全部隐藏", async (secret, desktopExpected, mobileExpected) => {
    mocked.getAuthKeys.mockResolvedValue(page([key({ Key: secret })]))
    renderPage()

    const list = await table()
    expect(desktopMaskedKey(list).textContent).toBe(desktopExpected)
    expect(mobileMaskedKey(list).textContent).toBe(mobileExpected)
    expect(within(list).queryByText(secret)).not.toBeInTheDocument()
  })

  it("查看弹窗保留完整 Key，复制完整值；成功短暂显示 Check，失败不误报", async () => {
    const user = userEvent.setup()
    const secret = "sk-abcdef123456"
    renderPage()
    const list = await table()

    const showKey = within(list).getByRole("button", { name: "显示 Key" })
    await user.click(showKey)
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByText(secret)).toBeInTheDocument()
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
    await waitFor(() => expect(showKey).toHaveFocus())

    const clipboard = deferNextInAct(mocked.copyToClipboard)
    await user.click(within(list).getByRole("button", { name: "复制 Key" }))
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledWith(secret))
    await runDebounced(1500, async () => {
      await clipboard.resolve(undefined)
      const copied = within(list).getByRole("button", { name: "已复制 Key" })
      expect(copied.querySelector('[class*="lucide-check"]')).not.toBeNull()
    })

    const copy = await within(list).findByRole("button", { name: "复制 Key" }, { timeout: 2500 })
    expect(copy).toBeInTheDocument()
    mocked.copyToClipboard.mockRejectedValueOnce(new Error("clipboard denied"))
    await user.click(copy)
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledTimes(2))
    expect(
      within(list).queryByRole("button", { name: "已复制 Key" }),
    ).not.toBeInTheDocument()
    expect(within(list).getByRole("button", { name: "复制 Key" })).toBeInTheDocument()
  })

  it("表头与筛选统一名称、API Key 和访问范围，并说明 IO 记录的真实含义", async () => {
    const user = userEvent.setup()
    renderPage()
    const list = await table()

    expect(within(list).getByRole("columnheader", { name: "名称" })).toBeInTheDocument()
    expect(within(list).getByRole("columnheader", { name: "API Key" })).toBeInTheDocument()
    expect(within(list).getByRole("columnheader", { name: "访问范围" })).toBeInTheDocument()
    expect(screen.getByRole("combobox", { name: "访问范围" })).toBeInTheDocument()
    expect(screen.getByPlaceholderText("名称或 API Key")).toBeInTheDocument()

    await user.click(within(list).getByRole("button", { name: "了解 IO 记录" }))
    expect(await screen.findByText(/全局隐私策略/)).toBeInTheDocument()
    expect(screen.getByText(/失败的尝试可能保存请求体/)).toBeInTheDocument()
  })

  it("使用次数按本地数字格式显示，最后使用默认省秒并可查看完整时间", async () => {
    const user = userEvent.setup()
    const lastUsedAt = "2026-06-15T10:30:45.000Z"
    mocked.getAuthKeys.mockResolvedValue(
      page([key({ UsageCount: 1234, LastUsedAt: lastUsedAt })], { total: 1234 }),
    )
    renderPage()
    const list = await table()

    expect(screen.getByText(`共 ${formatNumber(1234)} 个`)).toBeInTheDocument()
    expect(
      screen.getByText(`共 ${formatNumber(1234)} 条，第 1 / 1 页`),
    ).toBeInTheDocument()
    const logLink = within(list).getByRole("link", {
      name: new RegExp(`${formatNumber(1234)} 次`),
    })
    expect(logLink).toHaveTextContent(formatNumber(1234))

    const date = new Date(lastUsedAt)
    const short = date.toLocaleString(undefined, {
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
    })
    const full = date.toLocaleString(undefined, {
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    })
    const shown = within(list).getByText(short)
    expect(shown.tagName).toBe("TIME")
    expect(shown.textContent).toBe(short)
    expect(shown.textContent).not.toBe(full)
    const trigger = shown.closest("button")
    expect(trigger).not.toBeNull()
    expect(trigger).toHaveAttribute("aria-label", full)

    await user.click(shown)
    expect(await screen.findByText(full)).toBeInTheDocument()
  })

  it("从未使用的 Key 明确说明从未使用", async () => {
    mocked.getAuthKeys.mockResolvedValue(page([key({ LastUsedAt: null })]))
    renderPage()

    const list = await table()
    expect(within(list).getByText("从未使用")).toBeInTheDocument()
    expect(screen.getAllByText("从未使用")).toHaveLength(2)
  })

  it("面板交代条数口径，分页另说页码", async () => {
    mocked.getAuthKeys.mockResolvedValue(page([key(), key({ ID: 8, Name: "team-b" })]))

    renderPage()

    await table()
    expect(screen.getByText("共 2 个")).toBeInTheDocument()
    expect(screen.getByText("共 2 条，第 1 / 1 页")).toBeInTheDocument()
  })

  it("过期的 Key 除了变色还写明已过期", async () => {
    mocked.getAuthKeys.mockResolvedValue(
      page([key({ ExpiresAt: "2020-01-01T00:00:00Z" })])
    )

    renderPage()

    // 颜色单独承载含义时色盲用户读不到，因此"已过期"这三个字是必须的
    // 桌面与手机两套实现都要有，故用 getAllByText
    expect(await within(await table()).findByText("已过期")).toBeInTheDocument()
    expect(screen.getAllByText("已过期")).toHaveLength(2)
  })

  it("永久有效的 Key 不显示已过期", async () => {
    renderPage()

    await table()
    expect(screen.getAllByText("永久有效").length).toBeGreaterThan(0)
    expect(screen.queryByText("已过期")).not.toBeInTheDocument()
  })

  it("列表显示精确到期时刻，而不只是日期", async () => {
    const expiresAt = "2026-06-15T10:30:45.000Z"
    mocked.getAuthKeys.mockResolvedValue(page([key({ ExpiresAt: expiresAt })]))

    renderPage()

    const list = await table()
    expect(within(list).getByText(formatExpiryMoment(expiresAt))).toBeInTheDocument()
    expect(screen.getAllByText(formatExpiryMoment(expiresAt)).length).toBeGreaterThan(0)
  })

  it("使用次数链接到按 Key ID 过滤的日志，不把 Key 写进地址", async () => {
    renderPage()
    const list = await table()
    const link = within(list).getByRole("link", { name: /查看该 Key 的请求日志/ })

    expect(link).toHaveAttribute("href", "/logs?authKey=7")
    expect(link).toHaveTextContent("3")
    expect(link).toHaveAccessibleName(/3 次/)
    expect(link.getAttribute("href")).not.toContain("sk-abcdef123456")
    expect(link).not.toHaveTextContent("sk-abcdef123456")
  })

  it("编辑未修改日期时保留原有到期时刻", async () => {
    const user = userEvent.setup()
    const expiresAt = "2026-06-15T10:30:45.000Z"
    mocked.getAuthKeys.mockResolvedValue(page([key({ ExpiresAt: expiresAt })]))
    renderPage()
    const list = await table()
    const row = within(list).getByText("team-a").closest("tr")!
    await user.click(within(row).getByRole("button", { name: "编辑" }))
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByText(/23:59:59/)).toBeInTheDocument()

    await user.click(within(dialog).getByRole("button", { name: "保存" }))

    await waitFor(() =>
      expect(updateAuthKey).toHaveBeenCalledWith(
        7,
        expect.objectContaining({ expires_at: expiresAt }),
      ),
    )
  })


  it("旧保存迟到时仍刷新列表，不关闭重开的草稿或弹出旧密钥隐私设置", async () => {
    const user = userEvent.setup()
    const old = deferNext(vi.mocked(createAuthKey))
    renderPage()
    await table()
    const first = within(await newDraft(user, "old"))
    await user.click(first.getByRole("switch", { name: "创建后打开隐私设置" }))
    await user.click(first.getByRole("button", { name: "保存" }))
    expect(createAuthKey).toHaveBeenCalledTimes(1)
    await user.click(first.getByRole("button", { name: "取消" }))
    const draft = await newDraft(user, "next")
    await act(async () => old.resolve(key({ ID: 8, Name: "old" })))
    expect(mocked.getAuthKeys).toHaveBeenCalledTimes(2)
    expect(draft).toBeVisible()
    expect(screen.getAllByRole("dialog")).toHaveLength(1)
    expect(within(draft).getByLabelText("项目名称")).toHaveValue("next")
    expect(within(draft).getByRole("button", { name: "保存" })).toBeEnabled()
  })

  it("重开可立即保存，旧保存迟到不解锁新请求，新请求失败可重试", async () => {
    const user = userEvent.setup()
    const old = deferNext(vi.mocked(updateAuthKey))
    const current = deferNext(vi.mocked(createAuthKey))
    renderPage()
    await user.click(within(await table()).getByRole("button", { name: "编辑" }))
    const editor = within(await screen.findByRole("dialog"))
    await user.click(editor.getByRole("button", { name: "保存" }))
    expect(updateAuthKey).toHaveBeenCalledOnce()
    await user.keyboard("{Escape}")
    const draft = within(await newDraft(user, "retry"))
    await user.click(draft.getByRole("button", { name: "保存" }))
    expect(createAuthKey).toHaveBeenCalledOnce()
    await act(async () => old.resolve(key()))
    expect(draft.getByRole("button", { name: /保存中/ })).toBeDisabled()
    await act(async () => current.reject(new Error("busy")))
    expect(draft.getByLabelText("项目名称")).toHaveValue("retry")
    expect(draft.getByRole("button", { name: "保存" })).toBeEnabled()
  })

  it("新选择日期时按本地日末保存到期时刻", async () => {
    const user = userEvent.setup()
    renderPage()
    await table()
    const dialog = await newDraft(user, "new-key")
    await user.click(within(dialog).getByRole("button", { name: /选择日期/ }))

    const cells = Array.from(
      document.querySelectorAll<HTMLElement>('[role="gridcell"][data-day]'),
    ).filter(
      (cell) =>
        !cell.hasAttribute("data-disabled") &&
        !cell.hasAttribute("data-hidden") &&
        !cell.hasAttribute("data-outside"),
    )
    const cell = cells[0]
    expect(cell).toBeDefined()
    const [year, month, day] = cell.dataset.day!.split("-").map(Number)
    const expected = localEndOfDayIso(new Date(year, month - 1, day))
    const dayButton = cell.querySelector("button")
    expect(dayButton).not.toBeNull()
    await user.click(dayButton!)

    await user.click(within(dialog).getByRole("button", { name: "保存" }))

    await waitFor(() =>
      expect(createAuthKey).toHaveBeenCalledWith(
        expect.objectContaining({ name: "new-key", expires_at: expected }),
      ),
    )
  })

  it("搜索按防抖后的词取数，连打三个字符只发一次请求", async () => {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await within(await table()).findByText("team-a")
    mocked.getAuthKeys.mockClear()

    const search = screen.getByPlaceholderText("名称或 API Key")
    await runDebounced(400, async () => {
      await Promise.all([user.type(search, "abc"), vi.advanceTimersByTimeAsync(0)])
      expect(mocked.getAuthKeys).not.toHaveBeenCalled()
    })

    await waitFor(
      () =>
        expect(mocked.getAuthKeys).toHaveBeenLastCalledWith({
          page: 1,
          page_size: 20,
          status: undefined,
          allow_all: undefined,
          search: "abc",
        }),
      { timeout: 2000 }
    )
    expect(mocked.getAuthKeys).toHaveBeenCalledTimes(1)
  })
})

describe("密钥页 · OpenCode 配置", () => {
  async function openConfig() {
    const user = userEvent.setup()
    renderPage()
    await user.click(within(await table()).getByRole("button", { name: "OpenCode 配置" }))
    return { user, dialog: await screen.findByRole("dialog") }
  }

  it("按数据库 Key ID 获取发现结果，按当前协议只读列出模型", async () => {
    mocked.getAuthKeys.mockResolvedValue(
      page([key({ ID: 7, AllowAll: false, Models: ["plan", "responses-only", "chat-only"] })])
    )
    mocked.getOpenCodeModels.mockResolvedValue({
      responses: ["plan", "responses-only"],
      chat: ["plan", "chat-only"],
    })
    const { user, dialog } = await openConfig()

    expect(mocked.getOpenCodeModels).toHaveBeenCalledWith(7)
    expect(mocked.getModelOptions).not.toHaveBeenCalledWith(
      "openai",
      "openai-res",
      "anthropic",
      "chatgpt-oauth"
    )
    await user.click(await within(dialog).findByRole("button", { name: "2 个模型" }))
    expect(await within(dialog).findByText("plan")).toBeInTheDocument()
    expect(within(dialog).getByText("responses-only")).toBeInTheDocument()
    expect(within(dialog).queryByText("chat-only")).not.toBeInTheDocument()
    expect(within(dialog).queryByRole("checkbox")).not.toBeInTheDocument()

    await user.click(within(dialog).getByRole("radio", { name: "Chat Completions" }))
    expect(await within(dialog).findByText("chat-only")).toBeInTheDocument()
    expect(within(dialog).queryByText("responses-only")).not.toBeInTheDocument()
  })

  it("受限 Key 仍按设备白名单过滤端点返回的模型", async () => {
    mocked.getAuthKeys.mockResolvedValue(page([key({ AllowAll: false, Models: ["gpt-test"] })]))
    const { user, dialog } = await openConfig()

    await user.click(within(dialog).getByRole("button", { name: "1 个模型" }))
    expect(await within(dialog).findByText("gpt-test")).toBeInTheDocument()
    expect(within(dialog).queryByText("other-model")).not.toBeInTheDocument()
  })

  it("模型加载期间显示加载状态，不说没有模型", async () => {
    mocked.getOpenCodeModels.mockReturnValue(new Promise(() => {}))
    const { dialog } = await openConfig()

    expect(await within(dialog).findByRole("status")).toHaveTextContent("正在加载模型列表")
    expect(within(dialog).queryByText("当前 Key 没有可用的逻辑模型。")).not.toBeInTheDocument()
  })

  it("模型加载失败时就地重试并恢复列表", async () => {
    mocked.getOpenCodeModels.mockRejectedValueOnce(new Error("模型服务不可用"))
    const { user, dialog } = await openConfig()

    expect(await within(dialog).findByText("模型列表加载失败")).toBeInTheDocument()
    expect(within(dialog).getByText("模型服务不可用")).toBeInTheDocument()

    await user.click(within(dialog).getByRole("button", { name: /重试/ }))

    expect(await within(dialog).findByRole("button", { name: "2 个模型" })).toBeInTheDocument()
    expect(mocked.getOpenCodeModels).toHaveBeenCalledTimes(2)
    expect(mocked.getOpenCodeModels).toHaveBeenLastCalledWith(7)
  })

  it("在途的旧 Key 结果晚到时不会覆盖当前对话框", async () => {
    const user = userEvent.setup()
    mocked.getAuthKeys.mockResolvedValue(
      page([key({ ID: 7, Name: "team-a" }), key({ ID: 8, Name: "team-b" })])
    )
    const a = deferNext(mocked.getOpenCodeModels)
    const b = deferNext(mocked.getOpenCodeModels)
    renderPage()
    const list = await table()

    const buttons = within(list).getAllByRole("button", { name: "OpenCode 配置" })
    await user.click(buttons[0])
    const first = within(await screen.findByRole("dialog"))
    await user.click(first.getByRole("button", { name: "关闭" }))
    await user.click(buttons[1])
    const dialog = await screen.findByRole("dialog")

    await act(async () => b.resolve({ responses: ["model-b"], chat: ["model-b"] }))
    await user.click(await within(dialog).findByRole("button", { name: "1 个模型" }))
    expect(await within(dialog).findByText("model-b")).toBeInTheDocument()

    await act(async () => a.resolve({ responses: ["model-a"], chat: ["model-a"] }))
    expect(within(dialog).queryByText("model-a")).not.toBeInTheDocument()
    expect(within(dialog).getByText("model-b")).toBeInTheDocument()
  })

  it("从行操作打开配置对话框，生成提供商片段但不输出真实 Key", async () => {
    const { dialog } = await openConfig()

    const preview = dialog.querySelector("pre")?.textContent ?? ""
    expect(preview).toContain('"llmio-team-a":')
    expect(preview).toContain('"name": "team-a"')
    expect(preview).toContain('"LLMIO_TEAM_A_API_KEY"')
    expect(preview).toContain('"format": "litellm"')
    expect(preview).not.toContain('"gpt-test"')
    expect(preview).not.toContain("sk-abcdef123456")
    expect(within(dialog).queryByText("sk-abcdef123456")).not.toBeInTheDocument()
  })

  it("端点返回空结果时说明没有模型，仍可复制提供商片段", async () => {
    mocked.getOpenCodeModels.mockResolvedValue({ responses: [], chat: [] })
    const { dialog } = await openConfig()

    expect(await within(dialog).findByText("当前 Key 没有可用的逻辑模型。")).toBeInTheDocument()
    expect(dialog.querySelector("pre")?.textContent).toContain('"llmio-team-a":')
    expect(within(dialog).getByRole("button", { name: /复制提供商片段/ })).toBeEnabled()
  })
})
