import { fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import ProvidersPage from "@/routes/providers"
import {
  createProvider,
  getProviderModels,
  getProviders,
  getProviderTemplates,
  updateProvider,
  type Provider,
  type ProviderTemplate,
} from "@/lib/api"
import {
  getChatgptStatus,
  type ChatgptStatus,
} from "@/routes/providers/chatgpt-api"

// 这一页的数据全部经过 api.ts，切断它就断开了本页的全部 IO。
// 子组件（表单对话框、模型列表对话框、useProviderForm）也从这里取函数，
// 清单必须完整——漏一个会让它在运行时是 undefined 而不是"没被调用"。
vi.mock("@/lib/api", () => ({
  apiRequest: vi.fn().mockResolvedValue({ items: {}, version: 0 }),
  createProvider: vi.fn(),
  deleteProvider: vi.fn(),
  getProviderModels: vi.fn(),
  getProviderTemplates: vi.fn(),
  getProviders: vi.fn(),
  updateProvider: vi.fn(),
}))

vi.mock("@/routes/providers/chatgpt-api", () => ({
  CHATGPT_OAUTH_PROVIDER_TYPE: "chatgpt-oauth",
  CHATGPT_USAGE_URL: "https://chatgpt.com/settings/usage",
  getChatgptStatus: vi.fn(),
  createChatgptPairing: vi.fn(),
  createChatgptLocalLogin: vi.fn(),
  cancelChatgptPairing: vi.fn(),
  refreshChatgpt: vi.fn(),
  syncChatgpt: vi.fn(),
  disconnectChatgpt: vi.fn(),
  fetchChatgptHelper: vi.fn(),
  setupChatgpt: vi.fn(),
}))

const mocked = {
  createProvider: vi.mocked(createProvider),
  getProviders: vi.mocked(getProviders),
  getProviderTemplates: vi.mocked(getProviderTemplates),
  updateProvider: vi.mocked(updateProvider),
  getChatgptStatus: vi.mocked(getChatgptStatus),
}

/**
 * 供应商页的四态测试（方案 §5.2 的 C 层）。
 *
 * 与模型路由页同一套理由：断言"什么条件下说什么话"。原先取数失败只弹一条
 * 提示、正文照旧说"暂无提供商数据"，也就是失败与空态长得一样——这一组把
 * 那条界线钉住。
 *
 * 这一页同样是桌面表格 + 手机卡片两套并行实现，名字在 DOM 里出现两次，
 * 因此凡按文字找的地方都限定在表内。
 */
function provider(over: Partial<Provider> = {}): Provider {
  return {
    ID: 11,
    Name: "prov-a",
    Type: "openai",
    Config: '{"base_url":"https://api.example.com"}',
    Console: "https://console.example.com",
    Proxy: "",
    ErrorMatcher: "",
    ...over,
  }
}

function chatgptStatus(over: Partial<ChatgptStatus> = {}): ChatgptStatus {
  return {
    enabled: true,
    connected: false,
    pairing: false,
    pairing_started: false,
    syncing: false,
    provider_id: 0,
    email: "",
    authorized_at: "",
    expires_at: "",
    last_refresh: "",
    status: "disconnected",
    models: [],
    events: [],
    retry_at: "",
    ...over,
  }
}

function template(over: Partial<ProviderTemplate> = {}): ProviderTemplate {
  return { type: "openai", name: "OpenAI", config: {}, ...over } as ProviderTemplate
}

function renderPage() {
  return render(
    <MemoryRouter>
      <ProvidersPage />
    </MemoryRouter>
  )
}

/** 唯一的那张表（桌面表格；手机卡片不是 table） */
function table(): Promise<HTMLElement> {
  return screen.findByRole("table")
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.getProviders.mockResolvedValue([provider()])
  mocked.getProviderTemplates.mockResolvedValue([template()])
  mocked.getChatgptStatus.mockResolvedValue(chatgptStatus({ enabled: false, status: "disabled" }))
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("供应商页 · 加载", () => {
  it("长模型列表在弹窗内滚动，筛选后仍可定位复制按钮和关闭操作", async () => {
    const user = userEvent.setup({ delay: null })
    vi.mocked(getProviderModels).mockResolvedValueOnce(
      Array.from({ length: 20 }, (_, i) => ({ id: `model-${i}`, object: "model", created: 0, owned_by: "demo" }))
    )
    renderPage()
    await user.click(within(await table()).getByRole("button", { name: /模型列表$/ }))
    const dialog = await screen.findByRole("dialog")
    expect(dialog).toHaveClass("max-h-[90dvh]", "overflow-y-auto")
    expect(dialog).not.toHaveClass("max-w-2xl")
    const search = await within(dialog).findByRole("textbox", { name: "搜索模型 ID" })
    await user.type(search, "MODEL-19")
    expect(within(dialog).queryByText("model-0")).not.toBeInTheDocument()
    expect(within(dialog).getByRole("button", { name: "复制 model-19" })).toBeEnabled()
    await user.click(within(dialog).getByRole("button", { name: "关闭" }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
  })

  it("请求未落地时声明正在加载，不说没有数据", async () => {
    mocked.getProviders.mockReturnValue(new Promise(() => {}))

    renderPage()

    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("加载提供商列表"))
    expect(screen.queryByText("暂无提供商数据")).not.toBeInTheDocument()
  })
})

describe("供应商页 · 空", () => {
  it("一开始就没有时给出空态与添加入口，而不是一条死路", async () => {
    mocked.getProviders.mockResolvedValue([])

    renderPage()

    expect(await screen.findByText("暂无提供商数据")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "添加提供商" })).toBeInTheDocument()
  })

  it("筛选筛空与本来就没有，说法不同", async () => {
    const user = userEvent.setup()
    renderPage()
    await within(await table()).findByText("prov-a")

    // 先让后续的筛选请求返回空，再输入——顺序反过来的话，
    // 防抖那次请求早已用旧值落地，改 mock 改的是已经过去的那个 Promise
    mocked.getProviders.mockResolvedValue([])
    await user.type(screen.getByPlaceholderText("输入名称"), "不存在的名字")

    // 防抖 300ms 之后才真的按名字去取
    await waitFor(() => expect(mocked.getProviders).toHaveBeenLastCalledWith({ name: "不存在的名字", type: undefined }))
    expect(await screen.findByText("未找到匹配的提供商")).toBeInTheDocument()
    expect(screen.queryByText("暂无提供商数据")).not.toBeInTheDocument()
  })
})

describe("供应商页 · 错误", () => {
  it("取数失败时给出原文与重试入口，而不是说没有数据", async () => {
    mocked.getProviders.mockRejectedValueOnce(new Error("网关超时"))

    renderPage()

    expect(await screen.findByText("提供商列表加载失败")).toBeInTheDocument()
    expect(screen.getByText("网关超时")).toBeInTheDocument()
    expect(screen.queryByText("暂无提供商数据")).not.toBeInTheDocument()
  })

  it("重试后就地恢复成列表", async () => {
    const user = userEvent.setup()
    mocked.getProviders.mockRejectedValueOnce(new Error("网关超时"))
    renderPage()
    await screen.findByText("提供商列表加载失败")

    mocked.getProviders.mockResolvedValue([provider()])
    await user.click(screen.getByRole("button", { name: /重试/ }))

    expect(await within(await table()).findByText("prov-a")).toBeInTheDocument()
    expect(screen.queryByText("提供商列表加载失败")).not.toBeInTheDocument()
  })
})

describe("供应商页 · 有数据", () => {
  it("按可见标签定位名称与类型筛选框", async () => {
    renderPage()
    await table()
    expect(screen.getByRole("textbox", { name: "提供商名称" })).toBeVisible()
    expect(screen.getByRole("combobox", { name: "类型" })).toBeVisible()
  })

  it("列出提供商，并在面板上交代这是几条", async () => {
    renderPage()

    const list = await table()
    expect(within(list).getByText("prov-a")).toBeInTheDocument()
    expect(within(list).getByText("openai")).toBeInTheDocument()
    // 口径说明不是装饰：条数就是"看全了没有"的依据
    expect(screen.getByText("共 1 个")).toBeInTheDocument()
  })

  it("名称筛选有防抖：连打三个字符只按最终值取一次", async () => {
    const user = userEvent.setup()
    renderPage()
    await within(await table()).findByText("prov-a")
    mocked.getProviders.mockClear()

    await user.type(screen.getByPlaceholderText("输入名称"), "abc")

    await waitFor(() => expect(mocked.getProviders).toHaveBeenCalledWith({ name: "abc", type: undefined }))
    expect(mocked.getProviders).toHaveBeenCalledTimes(1)
  })

  it("删除前说明会同时移除该提供商关联的模型路由", async () => {
    const user = userEvent.setup()
    renderPage()
    const list = await table()
    await within(list).findByText("prov-a")

    await user.click(within(list).getByRole("button", { name: "删除" }))
    const dialog = await screen.findByRole("alertdialog")

    expect(within(dialog).getByText(/prov-a/)).toBeInTheDocument()
    expect(within(dialog).getByText(/关联/)).toHaveTextContent(/模型路由/)
    await user.click(within(dialog).getByRole("button", { name: "取消" }))
  })
})

describe("供应商页 · ChatGPT OAuth 供应商", () => {
  it("禁用通用编辑和删除，保留模型列表入口与账号管理入口", async () => {
    mocked.getProviders.mockResolvedValue([
      provider({ Name: "ChatGPT OAuth", Type: "chatgpt-oauth" }),
    ])
    mocked.getChatgptStatus.mockResolvedValue(
      chatgptStatus({ connected: true, provider_id: 11, status: "connected" })
    )

    renderPage()

    const list = await table()
    await within(list).findByText("ChatGPT OAuth")
    expect(within(list).getByRole("button", { name: "编辑" })).toBeDisabled()
    expect(within(list).getByRole("button", { name: "删除" })).toBeDisabled()
    expect(within(list).getByRole("button", { name: "ChatGPT OAuth 模型列表" })).toBeEnabled()
    expect(within(list).getByRole("button", { name: "管理账号" })).toBeEnabled()
  })

  it("添加提供商类型选择包含 ChatGPT，选中后不开放普通创建、阻止 Enter 提交并可打开账号管理", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValue(chatgptStatus({ status: "disconnected" }))

    renderPage()
    await table()
    await user.click(screen.getByRole("button", { name: "添加提供商" }))
    const formDialog = await screen.findByRole("dialog")
    expect(within(formDialog).queryByText("ChatGPT OAuth")).not.toBeInTheDocument()
    await user.click(within(formDialog).getByText("ChatGPT"))

    expect(within(formDialog).queryByLabelText("名称")).not.toBeInTheDocument()
    expect(within(formDialog).queryByLabelText("配置")).not.toBeInTheDocument()
    expect(within(formDialog).queryByRole("button", { name: "创建" })).not.toBeInTheDocument()

    const form = formDialog.querySelector("form")
    expect(form).not.toBeNull()
    fireEvent.submit(form!)
    await waitFor(() => expect(mocked.createProvider).not.toHaveBeenCalled())
    expect(mocked.updateProvider).not.toHaveBeenCalled()

    await user.click(within(formDialog).getByRole("button", { name: "管理账号" }))
    expect(await screen.findByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()
    expect(screen.getByRole("dialog")).toBeInTheDocument()
  })

  it("普通提供商编辑不出现 ChatGPT 类型选项", async () => {
    const user = userEvent.setup()
    renderPage()

    const list = await table()
    await within(list).findByText("prov-a")
    await user.click(within(list).getByRole("button", { name: "编辑" }))
    const formDialog = await screen.findByRole("dialog")
    expect(within(formDialog).queryByText("ChatGPT")).not.toBeInTheDocument()
    expect(within(formDialog).getByText("openai")).toBeInTheDocument()
  })

  it("列表行管理打开账号弹窗，展示主要入口与简洁跳转", async () => {
    const user = userEvent.setup()
    mocked.getProviders.mockResolvedValue([
      provider({ Name: "ChatGPT OAuth", Type: "chatgpt-oauth" }),
    ])
    mocked.getChatgptStatus.mockResolvedValue(
      chatgptStatus({
        connected: true,
        provider_id: 11,
        status: "connected",
        email: "a***@example.com",
        models: [{ id: "gpt-5", name: "GPT-5" }],
      })
    )

    renderPage()

    const list = await table()
    await within(list).findByText("ChatGPT OAuth")
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "连接 ChatGPT" })).not.toBeInTheDocument()

    await user.click(within(list).getByRole("button", { name: "管理账号" }))
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByText("a***@example.com")).toBeInTheDocument()
    expect(within(dialog).getByRole("button", { name: "快速创建模型与密钥" })).toBeInTheDocument()
    expect(within(dialog).getByRole("link", { name: "官方用量" })).toHaveAttribute(
      "href",
      "https://chatgpt.com/settings/usage"
    )
    expect(within(dialog).getByRole("link", { name: "用量分析" })).toHaveAttribute(
      "href",
      "/analytics/chatgpt"
    )
  })

  it("关闭弹窗后状态获取仍有效，重新打开会刷新状态", async () => {
    const user = userEvent.setup()
    mocked.getProviders.mockResolvedValue([
      provider({ Name: "ChatGPT OAuth", Type: "chatgpt-oauth" }),
    ])
    mocked.getChatgptStatus.mockResolvedValue(chatgptStatus({ status: "disconnected" }))

    renderPage()

    const list = await table()
    await within(list).findByText("ChatGPT OAuth")
    await waitFor(() => expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(1))
    await user.click(within(list).getByRole("button", { name: "管理账号" }))
    expect(await screen.findByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()
    expect(screen.queryByText(/连接后将使用/)).not.toBeInTheDocument()
    await waitFor(() => expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(2))

    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())

    mocked.getChatgptStatus.mockResolvedValue(
      chatgptStatus({
        connected: true,
        provider_id: 11,
        status: "connected",
        email: "a***@example.com",
      })
    )
    await user.click(within(list).getByRole("button", { name: "管理账号" }))
    expect(await screen.findByText("a***@example.com")).toBeInTheDocument()
    expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(3)
  })

  it("解除授权后允许删除该供应商", async () => {
    mocked.getProviders.mockResolvedValue([
      provider({ Name: "ChatGPT OAuth", Type: "chatgpt-oauth" }),
    ])
    mocked.getChatgptStatus.mockResolvedValue(chatgptStatus({ status: "disconnected" }))

    renderPage()

    const list = await table()
    await within(list).findByText("ChatGPT OAuth")
    await waitFor(() =>
      expect(within(list).getByRole("button", { name: "删除" })).toBeEnabled()
    )
    expect(within(list).getByRole("button", { name: "编辑" })).toBeDisabled()
  })

  it("集成禁用时仍锁定删除，并提示恢复加密配置后解除授权与未配置原因", async () => {
    const user = userEvent.setup()
    mocked.getProviders.mockResolvedValue([
      provider({ Name: "ChatGPT OAuth", Type: "chatgpt-oauth" }),
    ])
    mocked.getChatgptStatus.mockResolvedValue(
      chatgptStatus({ enabled: false, status: "disabled" })
    )

    renderPage()

    const list = await table()
    await within(list).findByText("ChatGPT OAuth")
    const deleteButton = within(list).getByRole("button", { name: "删除" })
    expect(deleteButton).toBeDisabled()
    expect(within(list).getByRole("button", { name: "编辑" })).toBeDisabled()

    await user.hover(deleteButton)
    expect(
      (await screen.findAllByText(/恢复加密密钥/)).length
    ).toBeGreaterThan(0)
    expect(screen.getAllByText(/\.credential\.key/).length).toBeGreaterThan(0)

    await user.click(deleteButton)
    expect(screen.queryByText("确定要删除这个提供商吗？")).not.toBeInTheDocument()

    await user.click(within(list).getByRole("button", { name: "管理账号" }))
    expect(await screen.findByText(/ChatGPT OAuth 当前未启用/)).toBeInTheDocument()
  })
})
