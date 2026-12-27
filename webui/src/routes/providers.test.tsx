import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { toast } from "sonner"
import i18n from "@/i18n"
import { beforeEach, describe, expect, it, vi } from "vitest"

import ProvidersPage from "@/routes/providers"
import {
  createProvider,
  deleteProvider,
  getProviderModels,
  getProviders,
  getProviderTemplates,
  updateProvider,
  type Provider,
  type ProviderModel,
  type ProviderTemplate,
} from "@/lib/api"
import {
  getChatgptStatus,
  type ChatgptStatus,
} from "@/routes/providers/chatgpt-api"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/api", () => ({
  apiRequest: vi.fn(async (path: string) => {
    if (path === "/privacy/policies") {
      return {
        version: 1,
        routes: [],
        history: [],
        destinations: [],
        config: { policies: [], destinations: [], retention_days: 7 },
      }
    }
    return { items: {}, version: 0 }
  }),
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
  deleteProvider: vi.mocked(deleteProvider),
  getProviders: vi.mocked(getProviders),
  getProviderModels: vi.mocked(getProviderModels),
  getProviderTemplates: vi.mocked(getProviderTemplates),
  updateProvider: vi.mocked(updateProvider),
  getChatgptStatus: vi.mocked(getChatgptStatus),
}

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

function model(id: string): ProviderModel {
  return { id, object: "model", created: 0, owned_by: "demo" }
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

const template: ProviderTemplate = {
  type: "openai",
  template: '{"base_url":"https://default.example.com","api_key":""}',
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: Error) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function openEdit(user: ReturnType<typeof userEvent.setup>) {
  const trigger = within(await table()).getByRole("button", { name: "编辑" })
  await user.click(trigger)
  return within(await screen.findByRole("dialog"))
}

function renderPage() {
  return render(
    <MemoryRouter>
      <ProvidersPage />
    </MemoryRouter>
  )
}

// 桌面表格和手机卡片同时渲染，同名行操作需限定查询范围。
function table(): Promise<HTMLElement> {
  return screen.findByRole("table")
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.createProvider.mockReset()
  mocked.getProviders.mockResolvedValue([provider()])
  mocked.getProviderTemplates.mockResolvedValue([template])
  mocked.getChatgptStatus.mockResolvedValue(chatgptStatus({ enabled: false, status: "disabled" }))
  await i18n.changeLanguage("zh-CN")
})

describe("供应商页 · 表单", () => {
  const config = '{ "base_url": "https://draft.example.com", "extra": 42 }'

  it.each([
    ["zh-CN", "提供商模板加载失败", "重试加载模板", "添加提供商"],
    ["zh-TW", "供應商範本載入失敗", "重試載入範本", "新增供應商"],
    ["en-US", "Failed to load provider templates", "Retry loading templates", "Add Provider"],
  ])("%s 模板失败时保留列表，重试成功后恢复创建", async (language, failed, retry, add) => {
    await i18n.changeLanguage(language)
    mocked.getProviderTemplates.mockRejectedValueOnce(new Error("offline"))
    const user = userEvent.setup()
    renderPage()
    expect(within(await table()).getByText("prov-a")).toBeVisible()
    expect(screen.queryByRole("alert")).toHaveTextContent(failed)
    const trigger = screen.getByRole("button", { name: add })
    expect(trigger).toBeDisabled()
    await user.click(screen.getByRole("button", { name: retry }))
    await waitFor(() => expect(trigger).toBeEnabled())
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    expect(mocked.getProviderTemplates).toHaveBeenCalledTimes(2)
    expect(mocked.getProviders).toHaveBeenCalledTimes(1)
  })

  it("在编辑框中重试模板时保留原始配置和重试期间的修改", async () => {
    const retry = deferred<ProviderTemplate[]>()
    mocked.getProviderTemplates.mockRejectedValueOnce(new Error("offline")).mockReturnValueOnce(retry.promise)
    const user = userEvent.setup()
    renderPage()
    const dialog = await openEdit(user)
    const raw = dialog.getByRole("textbox", { name: "配置" })
    expect(raw).toHaveValue(provider().Config)
    fireEvent.change(raw, { target: { value: "{" } })
    await user.click(dialog.getByRole("button", { name: "重试加载模板" }))
    expect(raw).toHaveValue("{")
    fireEvent.change(raw, { target: { value: config } })
    await act(async () => retry.resolve([template]))
    expect(dialog.getByRole("textbox", { name: "配置" })).toHaveValue(config)
    expect(dialog.queryByRole("alert")).not.toBeInTheDocument()
    mocked.getProviders.mockResolvedValueOnce([])
    await user.click(dialog.getByRole("button", { name: "更新" }))
    await waitFor(() => expect(mocked.updateProvider).toHaveBeenCalledWith(11, expect.objectContaining({ config })))
    expect(toast.success).toHaveBeenCalledWith("提供商 prov-a 更新成功")
    await waitFor(() => expect(screen.getByRole("textbox", { name: "提供商名称" })).toHaveFocus())
  })

  it.each([
    ["编辑", "Escape"],
    ["编辑", "取消"],
    ["添加提供商", "Escape"],
    ["添加提供商", "关闭"],
  ])("%s 对话框通过 %s 退出后焦点返回原按钮", async (name, close) => {
    const user = userEvent.setup()
    renderPage()
    const list = await table()
    const trigger = (name === "编辑" ? within(list) : screen).getByRole("button", { name })
    trigger.focus()
    await user.keyboard("{Enter}")
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByRole("textbox", { name: "名称" })).toHaveFocus()
    if (close === "Escape") {
      await user.keyboard("{Escape}")
    } else {
      await user.click(within(dialog).getByRole("button", { name: close }))
    }
    expect(dialog).not.toBeInTheDocument()
    await waitFor(() => expect(trigger).toHaveFocus())
  })

  it("移动卡片关闭后返回卡片按钮，重新编辑时不沿用已取消的草稿", async () => {
    const user = userEvent.setup()
    renderPage()
    const list = await table()
    const trigger = screen.getAllByRole("button", { name: "编辑" }).find(button => !list.contains(button))
    expect(trigger).toBeEnabled()
    await user.click(trigger!)
    const dialog = within(await screen.findByRole("dialog"))
    await user.type(dialog.getByRole("textbox", { name: "api_key" }), "unsaved")
    await user.keyboard("{Escape}")
    await waitFor(() => expect(trigger).toHaveFocus())
    const reopened = await openEdit(user)
    expect(reopened.getByRole("textbox", { name: "api_key" })).toHaveValue("")
    expect(mocked.updateProvider).not.toHaveBeenCalled()
  })

  it("更新期间不能关闭或重复提交，随后列表刷新不影响新建草稿", async () => {
    const save = deferred<Provider>()
    const refresh = deferred<Provider[]>()
    mocked.updateProvider.mockReturnValueOnce(save.promise)
    mocked.getProviderTemplates.mockRejectedValueOnce(new Error("offline"))
    const user = userEvent.setup()
    renderPage()
    const edit = await openEdit(user)
    const raw = edit.getByRole("textbox", { name: "配置" })
    fireEvent.change(raw, { target: { value: config } })
    await user.click(edit.getByRole("button", { name: "重试加载模板" }))
    await user.click(edit.getByRole("button", { name: "更新" }))
    await waitFor(() => expect(mocked.updateProvider).toHaveBeenCalledTimes(1))
    await user.keyboard("{Escape}")
    expect(raw).toBeInTheDocument()
    expect(raw).toBeDisabled()
    expect(raw).toHaveValue(config)
    for (const name of ["取消", "关闭", "保存中..."]) {
      const button = edit.getByRole("button", { name })
      expect(button).toBeDisabled()
      await user.click(button)
    }
    const overlay = document.querySelector<HTMLElement>('[data-slot="dialog-overlay"]')!
    await user.click(overlay)
    expect(raw).toBeInTheDocument()
    fireEvent.submit(raw.closest("form")!)
    mocked.getProviders.mockReturnValueOnce(refresh.promise)
    await act(async () => save.resolve(provider()))
    expect(mocked.updateProvider).toHaveBeenCalledExactlyOnceWith(11, expect.objectContaining({ config }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(mocked.getProviders).toHaveBeenCalledTimes(2)

    await user.click(screen.getByRole("button", { name: "添加提供商" }))
    const next = await screen.findByRole("dialog", { name: "添加提供商" })
    const name = within(next).getByRole("textbox", { name: "名称" })
    expect(name).toBeEnabled()
    await user.type(name, "prov-b")
    mocked.createProvider.mockRejectedValueOnce(new Error("offline"))
    await user.click(within(next).getByRole("button", { name: "创建" }))
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("创建提供商失败：offline"))
    expect(mocked.createProvider).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ name: "prov-b" }))
    await act(async () => refresh.resolve([provider()]))
    expect(next).toBeInTheDocument()
    expect(name).toHaveValue("prov-b")
    expect(within(next).getByRole("button", { name: "创建" })).toBeEnabled()
  })

  it("创建时连续提交只写一次，保存失败后恢复编辑、隐私选项和重试", async () => {
    const save = deferred<Provider>()
    mocked.createProvider.mockReturnValue(save.promise)
    const user = userEvent.setup()
    renderPage()
    await table()
    await user.click(screen.getByRole("button", { name: "添加提供商" }))
    const dialog = within(await screen.findByRole("dialog"))
    const name = dialog.getByRole("textbox", { name: "名称" })
    const apiKey = dialog.getByRole("textbox", { name: "api_key" })
    const privacy = dialog.getByRole("switch", { name: "创建后打开隐私设置" })
    await user.type(name, "prov-b")
    await user.type(apiKey, "draft")
    await user.click(privacy)
    const form = name.closest("form")!
    await act(async () => {
      fireEvent.submit(form)
      fireEvent.submit(form)
    })
    expect(mocked.createProvider).toHaveBeenCalledTimes(1)
    await user.keyboard("{Escape}")
    expect(name).toBeInTheDocument()
    expect(dialog.getByRole("button", { name: "保存中..." })).toBeDisabled()
    expect(name).toBeDisabled()
    expect(apiKey).toBeDisabled()
    expect(privacy).toBeDisabled()
    expect(dialog.getByRole("radio", { name: "ChatGPT" })).toBeDisabled()
    fireEvent.click(dialog.getByText("ChatGPT"))
    expect(dialog.queryByRole("button", { name: "管理账号" })).not.toBeInTheDocument()

    await act(async () => save.reject(new Error("offline")))
    expect(toast.error).toHaveBeenCalledWith("创建提供商失败：offline")
    expect(name).toBeEnabled()
    expect(name).toHaveValue("prov-b")
    expect(apiKey).toBeEnabled()
    expect(apiKey).toHaveValue("draft")
    expect(privacy).toBeEnabled()
    expect(privacy).toBeChecked()
    expect(dialog.getByRole("button", { name: "关闭" })).toBeEnabled()
    expect(dialog.getByRole("button", { name: "取消" })).toBeEnabled()
    await user.type(name, "2")
    mocked.createProvider.mockResolvedValueOnce(provider({ ID: 12, Name: "prov-b2" }))
    await user.click(dialog.getByRole("button", { name: "创建" }))
    expect(mocked.createProvider).toHaveBeenCalledTimes(2)
    expect(mocked.createProvider).toHaveBeenLastCalledWith(expect.objectContaining({ name: "prov-b2" }))
    expect(await screen.findByText("#12 · prov-b2")).toBeInTheDocument()
  })

  it("英文创建校验和操作反馈使用当前语言，失败后保留输入", async () => {
    await i18n.changeLanguage("en-US")
    mocked.createProvider.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(provider())
    const user = userEvent.setup()
    renderPage()
    await table()
    await user.click(screen.getByRole("button", { name: "Add Provider" }))
    const dialog = within(await screen.findByRole("dialog"))
    const create = dialog.getByRole("button", { name: "Create" })
    await user.click(create)
    expect(await dialog.findByText("Enter a provider name")).toBeVisible()
    expect(mocked.createProvider).not.toHaveBeenCalled()
    const name = dialog.getByRole("textbox", { name: "Name" })
    await user.type(name, "prov-a")
    await user.click(create)
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Failed to create provider: offline"))
    expect(name).toHaveValue("prov-a")
    await user.click(create)
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Provider prov-a created successfully"))
  })

  it("未改动时合并模板与原有字段，按名称编辑并在切换类型后恢复各自草稿", async () => {
    const pending = deferred<ProviderTemplate[]>()
    mocked.getProviderTemplates.mockReturnValueOnce(pending.promise)
    mocked.getProviders.mockResolvedValue([provider({ Config: '{"base_url":"original","extra":"keep"}' })])
    const user = userEvent.setup()
    renderPage()
    const dialog = await openEdit(user)
    await act(async () => pending.resolve([template, { type: "other", template: "nested" }]))

    const field = (name: string) => dialog.getByRole("textbox", { name })
    expect(field("base_url")).toHaveValue("original")
    expect(field("extra")).toHaveValue("keep")
    await user.type(field("api_key"), "draft")
    await user.click(dialog.getByText("other"))
    fireEvent.change(field("配置"), { target: { value: "{" } })
    await user.click(dialog.getByText("openai"))
    expect(field("api_key")).toHaveValue("draft")
    await user.click(dialog.getByText("other"))
    expect(field("配置")).toHaveValue("{")
    await user.click(dialog.getByText("openai"))
    await user.click(dialog.getByRole("button", { name: "更新" }))
    await waitFor(() => expect(mocked.updateProvider).toHaveBeenCalledTimes(1))
    expect(JSON.parse(mocked.updateProvider.mock.calls[0][1].config!)).toEqual({
      base_url: "original",
      api_key: "draft",
      extra: "keep",
    })
  })

  it("嵌套配置无法结构化时保留原文，更新失败后仍可继续编辑", async () => {
    const original = '{ "nested": {"enabled": true} }'
    mocked.getProviders.mockResolvedValue([provider({ Config: original })])
    mocked.updateProvider.mockRejectedValueOnce(new Error("offline"))
    const user = userEvent.setup()
    renderPage()
    const dialog = await openEdit(user)
    const raw = dialog.getByRole("textbox", { name: "配置" })
    expect(raw).toHaveValue(original)
    await user.click(dialog.getByRole("button", { name: "更新" }))
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("更新提供商失败：offline"))
    expect(mocked.updateProvider).toHaveBeenCalledWith(11, expect.objectContaining({ config: original }))
    expect(raw).toHaveValue(original)
    expect(raw).toBeEnabled()
  })

  it.each([config, '{"base_url":', ""])("模板迟到不覆盖 JSON 草稿 %s，提交以当前输入为准", async draft => {
    const pending = deferred<ProviderTemplate[]>()
    mocked.getProviderTemplates.mockReturnValueOnce(pending.promise)
    const user = userEvent.setup()
    renderPage()
    const dialog = await openEdit(user)
    const raw = dialog.getByRole("textbox", { name: "配置" })
    expect(raw).toHaveValue(provider().Config)
    fireEvent.change(raw, { target: { value: draft } })

    await act(async () => pending.resolve([template]))
    expect(dialog.getByText("openai")).toBeVisible()
    expect(dialog.queryByRole("textbox", { name: "配置" })).toHaveValue(draft)
    if (draft !== config) {
      fireEvent.change(raw, { target: { value: config } })
    }
    await user.click(dialog.getByRole("button", { name: "更新" }))
    await waitFor(() => expect(mocked.updateProvider).toHaveBeenCalledWith(11, {
      name: "prov-a",
      type: "openai",
      config,
      console: "https://console.example.com",
      proxy: "",
      error_matcher: "",
    }))
  })
})

describe("供应商页 · 加载", () => {
  it.each(["成功", "失败"])("旧列表请求迟到（%s）不覆盖新筛选结果", async outcome => {
    const previous = deferred<Provider[]>()
    mocked.getProviders.mockReturnValueOnce(previous.promise)
    const user = userEvent.setup()
    renderPage()
    await user.type(screen.getByRole("textbox", { name: "提供商名称" }), "prov-a")
    expect(within(await table()).getByText("prov-a")).toBeVisible()
    expect(mocked.getProviders).toHaveBeenLastCalledWith({ name: "prov-a", type: undefined })

    await act(async () => {
      if (outcome === "成功") previous.resolve([provider({ Name: "old" })])
      else previous.reject(new Error("old error"))
    })
    expect(screen.queryByText("提供商列表加载失败")).not.toBeInTheDocument()
    expect(within(screen.getByRole("table")).getByText("prov-a")).toBeVisible()
  })

  it.each(["成功", "失败"])("已关闭的模型请求迟到（%s）不干扰新弹窗", async outcome => {
    const previous = deferred<ProviderModel[]>()
    mocked.getProviderModels.mockReturnValueOnce(previous.promise).mockResolvedValueOnce([model("current")])
    mocked.getProviders.mockResolvedValue([provider(), provider({ ID: 12, Name: "prov-b" })])
    const user = userEvent.setup()
    renderPage()
    const list = within(await table())
    await user.click(list.getByRole("button", { name: "prov-a 模型列表" }))
    expect(await screen.findByRole("status")).toHaveTextContent("加载模型列表")
    await user.keyboard("{Escape}")
    await user.click(list.getByRole("button", { name: "prov-b 模型列表" }))
    const dialog = within(await screen.findByRole("dialog", { name: "prov-b 模型列表" }))
    expect(await dialog.findByText("current")).toBeVisible()
    expect(mocked.getProviderModels.mock.calls).toEqual([[11], [12]])

    await act(async () => {
      if (outcome === "成功") previous.resolve([model("old")])
      else previous.reject(new Error("old error"))
    })
    expect(toast.error).not.toHaveBeenCalled()
    expect(dialog.queryByText("old")).not.toBeInTheDocument()
    expect(dialog.getByText("current")).toBeVisible()
  })

  it("长模型列表在弹窗内滚动，筛选后仍可定位复制按钮和关闭操作", async () => {
    const user = userEvent.setup({ delay: null })
    mocked.getProviderModels.mockResolvedValueOnce(
      Array.from({ length: 20 }, (_, i) => model(`model-${i}`))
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

    // 先设置返回值，避免防抖请求在输入期间已经发出。
    mocked.getProviders.mockResolvedValueOnce([])
    await user.type(screen.getByPlaceholderText("输入名称"), "不存在的名字")


    await waitFor(() => expect(mocked.getProviders).toHaveBeenLastCalledWith({ name: "不存在的名字", type: undefined }))
    expect(await screen.findByText("未找到匹配的提供商")).toBeInTheDocument()
    expect(screen.queryByText("暂无提供商数据")).not.toBeInTheDocument()
  })
})

// 方案 §5.2 的 C 层：原先只弹出短暂提示，加载失败后正文仍显示空态。
describe("供应商页 · 错误", () => {
  it("取数失败保留错误原文而非空态，重试后就地恢复列表", async () => {
    const user = userEvent.setup()
    mocked.getProviders.mockRejectedValueOnce(new Error("网关超时"))

    renderPage()

    expect(await screen.findByText("提供商列表加载失败")).toBeInTheDocument()
    expect(screen.getByText("网关超时")).toBeInTheDocument()
    expect(screen.queryByText("暂无提供商数据")).not.toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "重试" }))
    expect(mocked.getProviders).toHaveBeenCalledTimes(2)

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
    expect(mocked.deleteProvider).not.toHaveBeenCalled()
    await user.click(within(list).getByRole("button", { name: "删除" }))
    await user.click(screen.getByRole("button", { name: "确认删除" }))
    expect(mocked.deleteProvider).toHaveBeenCalledExactlyOnceWith(11)
    expect(toast.success).toHaveBeenCalledWith("提供商 prov-a 删除成功")
  })
})

describe("供应商页 · ChatGPT OAuth 供应商", () => {
  async function renderChatgptList(status: Partial<ChatgptStatus> = {}) {
    mocked.getProviders.mockResolvedValue([
      provider({ Name: "ChatGPT OAuth", Type: "chatgpt-oauth" }),
    ])
    mocked.getChatgptStatus.mockResolvedValue(chatgptStatus(status))
    renderPage()
    const list = await table()
    await within(list).findByText("ChatGPT OAuth")
    return list
  }

  it("禁用通用编辑和删除，保留模型列表入口与账号管理入口", async () => {
    const list = await renderChatgptList({ connected: true, provider_id: 11, status: "connected" })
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
    await within(await table()).findByText("prov-a")
    const dialog = await openEdit(user)
    expect(dialog.queryByText("ChatGPT")).not.toBeInTheDocument()
    expect(dialog.getByText("openai")).toBeInTheDocument()
  })

  it("列表行管理打开账号弹窗，展示主要入口与简洁跳转", async () => {
    const user = userEvent.setup()
    const list = await renderChatgptList({
      connected: true,
      provider_id: 11,
      status: "connected",
      email: "a***@example.com",
      models: [{ id: "gpt-5", name: "GPT-5" }],
    })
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
    const list = await renderChatgptList()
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
    const list = await renderChatgptList()
    await waitFor(() =>
      expect(within(list).getByRole("button", { name: "删除" })).toBeEnabled()
    )
    expect(within(list).getByRole("button", { name: "编辑" })).toBeDisabled()
  })

  it("集成禁用时仍锁定删除，并提示恢复加密配置后解除授权与未配置原因", async () => {
    const user = userEvent.setup()
    const list = await renderChatgptList({ enabled: false, status: "disabled" })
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
