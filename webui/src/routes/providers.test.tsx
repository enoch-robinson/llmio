import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { toast } from "sonner"
import i18n from "@/i18n"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { deferNextInAct, runDebounced } from "@/test/async"
import { chatgptStatus, provider as makeProvider } from "@/test/routing-fixtures"
import ProvidersPage from "@/routes/providers"
import { PrivacyAccess } from "@/lib/use-privacy-status"
import * as api from "@/lib/api"
import type { Provider, ProviderModel, ProviderTemplate } from "@/lib/api"
import { getChatgptStatus, type ChatgptStatus } from "@/routes/providers/chatgpt-api"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/api")
vi.mock("@/routes/providers/chatgpt-api")

const mocked = vi.mocked(api, true)
const readStatus = vi.mocked(getChatgptStatus)
const connected = { connected: true, provider_id: 11, status: "connected" }
const email = "a***@example.com"

function provider(over: Partial<Provider> = {}): Provider {
  return makeProvider({
    Config: '{"base_url":"https://api.example.com"}',
    Console: "https://console.example.com",
    ...over,
  })
}

function model(id: string): ProviderModel {
  return { id, object: "model", created: 0, owned_by: "demo" }
}

const template: ProviderTemplate = {
  type: "openai",
  template: '{"base_url":"https://default.example.com","api_key":""}',
}

function renderPage() {
  const user = userEvent.setup({ delay: null })
  render(<ProvidersPage />, { wrapper: MemoryRouter })
  return user
}

const table = () => screen.findByRole("table")
const button = (name: string | RegExp, root = document.body) => within(root).getByRole("button", { name })
const change = (input: HTMLElement, value: string) => fireEvent.change(input, { target: { value } })

async function mobileAction(name: string) {
  const list = await table()
  const actions = screen.getAllByRole("button", { name }).filter(node => !list.contains(node))
  expect(actions).toHaveLength(1)
  return actions[0]
}

function filterByName(input: HTMLElement, value: string) {
  return runDebounced(300, () => change(input, value))
}

async function openForm(name = "编辑", user = renderPage()) {
  const list = await table()
  await user.click(button(name, name === "编辑" ? list : document.body))
  const root = await screen.findByRole("dialog")
  const dialog = within(root)
  return {
    root, dialog, user,
    field: (name: string) => dialog.getByRole("textbox", { name }),
    action: (name: string) => button(name, root),
    click: (name: string) => user.click(button(name, root)),
  }
}

beforeEach(async () => {
  vi.resetAllMocks()
  mocked.apiRequest.mockImplementation(async path => path === "/privacy/policies" ? {
    version: 1,
    routes: [],
    history: [],
    destinations: [],
    config: { policies: [], destinations: [], retention_days: 7 },
  } : { items: {}, version: 0 })
  mocked.getProviders.mockResolvedValue([provider()])
  mocked.getProviderTemplates.mockResolvedValue([template])
  readStatus.mockResolvedValue(chatgptStatus({ enabled: false, status: "disabled" }))
  await i18n.changeLanguage("zh-CN")
})

it("未发布时桌面和移动列表都隐藏隐私操作，创建表单无隐私开关", async () => {
  render(<PrivacyAccess value="analysis"><ProvidersPage /></PrivacyAccess>, { wrapper: MemoryRouter })
  const list = await table()
  expect(within(list).queryByRole("columnheader", { name: i18n.t("privacy:title") })).toBeNull()
  expect(document.querySelector('[data-action="privacy"]')).toBeNull()
  expect(screen.queryByText(i18n.t("privacy:batch"))).toBeNull()
  const { dialog } = await openForm("添加提供商", userEvent.setup())
  expect(dialog.queryByRole("switch", { name: "创建后打开隐私设置" })).toBeNull()
  expect(mocked.apiRequest).not.toHaveBeenCalled()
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
    const user = renderPage()
    expect(within(await table()).getByText("prov-a")).toBeVisible()
    expect(screen.queryByRole("alert")).toHaveTextContent(failed)
    const trigger = button(add)
    expect(trigger).toBeDisabled()
    await user.click(button(retry))
    await waitFor(() => expect(trigger).toBeEnabled())
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    expect(mocked.getProviderTemplates).toHaveBeenCalledTimes(2)
    expect(mocked.getProviders).toHaveBeenCalledTimes(1)
  })

  it("在编辑框中重试模板时保留原始配置和重试期间的修改", async () => {
    mocked.getProviderTemplates.mockRejectedValueOnce(new Error("offline"))
    const retry = deferNextInAct(mocked.getProviderTemplates)
    const { dialog, field, click } = await openForm()
    const raw = field("配置")
    expect(raw).toHaveValue(provider().Config)
    change(raw, "{")
    await click("重试加载模板")
    expect(raw).toHaveValue("{")
    change(raw, config)
    await retry.resolve([template])
    expect(field("配置")).toHaveValue(config)
    expect(dialog.queryByRole("alert")).not.toBeInTheDocument()
    mocked.getProviders.mockResolvedValueOnce([])
    await click("更新")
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
    const user = renderPage()
    const list = await table()
    const trigger = button(name, name === "编辑" ? list : document.body)
    trigger.focus()
    await user.keyboard("{Enter}")
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByRole("textbox", { name: "名称" })).toHaveFocus()
    if (close === "Escape") {
      await user.keyboard("{Escape}")
    } else {
      await user.click(button(close, dialog))
    }
    expect(dialog).not.toBeInTheDocument()
    await waitFor(() => expect(trigger).toHaveFocus())
  })

  it("移动卡片关闭后返回卡片按钮，重新编辑时不沿用已取消的草稿", async () => {
    const user = renderPage()
    const trigger = await mobileAction("编辑")
    expect(trigger).toBeEnabled()
    await user.click(trigger)
    const dialog = within(await screen.findByRole("dialog"))
    const apiKey = dialog.getByRole("textbox", { name: "api_key" })
    await user.click(apiKey)
    await user.paste("unsaved")
    expect(apiKey).toHaveValue("unsaved")
    await user.keyboard("{Escape}")
    await waitFor(() => expect(trigger).toHaveFocus())
    const { field } = await openForm("编辑", user)
    expect(field("api_key")).toHaveValue("")
    expect(mocked.updateProvider).not.toHaveBeenCalled()
  })

  it("更新期间不能关闭或重复提交，随后列表刷新不影响新建草稿", async () => {
    const save = deferNextInAct(mocked.updateProvider)
    mocked.getProviderTemplates.mockRejectedValueOnce(new Error("offline"))
    const { user, field, action, click } = await openForm()
    const raw = field("配置")
    change(raw, config)
    await click("重试加载模板")
    await click("更新")
    await waitFor(() => expect(mocked.updateProvider).toHaveBeenCalledTimes(1))
    await user.keyboard("{Escape}")
    expect(raw).toBeInTheDocument()
    expect(raw).toBeDisabled()
    expect(raw).toHaveValue(config)
    for (const name of ["取消", "关闭", "保存中..."]) {
      const button = action(name)
      expect(button).toBeDisabled()
      await user.click(button)
    }
    const overlay = document.querySelector<HTMLElement>('[data-slot="dialog-overlay"]')!
    await user.click(overlay)
    expect(raw).toBeInTheDocument()
    fireEvent.submit(raw.closest("form")!)
    const refresh = deferNextInAct(mocked.getProviders)
    await save.resolve(provider())
    expect(mocked.updateProvider).toHaveBeenCalledExactlyOnceWith(11, expect.objectContaining({ config }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(mocked.getProviders).toHaveBeenCalledTimes(2)

    await user.click(button("添加提供商"))
    const next = await screen.findByRole("dialog", { name: "添加提供商" })
    const name = within(next).getByRole("textbox", { name: "名称" })
    expect(name).toBeEnabled()
    change(name, "prov-b")
    mocked.createProvider.mockRejectedValueOnce(new Error("offline"))
    await user.click(button("创建", next))
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("创建提供商失败：offline"))
    expect(mocked.createProvider).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ name: "prov-b" }))
    await refresh.resolve([provider()])
    expect(next).toBeInTheDocument()
    expect(name).toHaveValue("prov-b")
    expect(button("创建", next)).toBeEnabled()
  })

  it("创建时连续提交只写一次，保存失败后恢复编辑、隐私选项和重试", async () => {
    const save = deferNextInAct(mocked.createProvider)
    const { user, dialog, action, field, click } = await openForm("添加提供商")
    const name = field("名称")
    const apiKey = field("api_key")
    const privacy = dialog.getByRole("switch", { name: "创建后打开隐私设置" })
    change(name, "prov-b")
    change(apiKey, "draft")
    await user.click(privacy)
    const form = name.closest("form")!
    await act(async () => {
      fireEvent.submit(form)
      fireEvent.submit(form)
    })
    expect(mocked.createProvider).toHaveBeenCalledTimes(1)
    await user.keyboard("{Escape}")
    expect(name).toBeInTheDocument()
    expect(action("保存中...")).toBeDisabled()
    expect(name).toBeDisabled()
    expect(apiKey).toBeDisabled()
    expect(privacy).toBeDisabled()
    expect(dialog.getByRole("radio", { name: "ChatGPT" })).toBeDisabled()
    fireEvent.click(dialog.getByText("ChatGPT"))
    expect(dialog.queryByRole("button", { name: "管理账号" })).not.toBeInTheDocument()

    await save.reject(new Error("offline"))
    expect(toast.error).toHaveBeenCalledWith("创建提供商失败：offline")
    expect(name).toBeEnabled()
    expect(name).toHaveValue("prov-b")
    expect(apiKey).toBeEnabled()
    expect(apiKey).toHaveValue("draft")
    expect(privacy).toBeEnabled()
    expect(privacy).toBeChecked()
    expect(action("关闭")).toBeEnabled()
    expect(action("取消")).toBeEnabled()
    await user.type(name, "2")
    mocked.createProvider.mockResolvedValueOnce(provider({ ID: 12, Name: "prov-b2" }))
    await click("创建")
    expect(mocked.createProvider).toHaveBeenCalledTimes(2)
    expect(mocked.createProvider).toHaveBeenLastCalledWith(expect.objectContaining({ name: "prov-b2" }))
    expect(mocked.createProvider.mock.calls[1][0]).not.toHaveProperty("configurePrivacy")
    expect(await screen.findByText("#12 · prov-b2")).toBeInTheDocument()
  })

  it("英文创建校验和操作反馈使用当前语言，失败后保留输入", async () => {
    await i18n.changeLanguage("en-US")
    mocked.createProvider.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(provider())
    const { user, dialog, field, action } = await openForm("Add Provider")
    const create = action("Create")
    await user.click(create)
    expect(await dialog.findByText("Enter a provider name")).toBeVisible()
    expect(mocked.createProvider).not.toHaveBeenCalled()
    const name = field("Name")
    change(name, "prov-a")
    await user.click(create)
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Failed to create provider: offline"))
    expect(name).toHaveValue("prov-a")
    await user.click(create)
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Provider prov-a created successfully"))
  })

  it("未改动时合并模板与原有字段，按名称编辑并在切换类型后恢复各自草稿", async () => {
    const templates = deferNextInAct(mocked.getProviderTemplates)
    mocked.getProviders.mockResolvedValue([provider({ Config: '{"base_url":"original","extra":"keep"}' })])
    const { user, dialog, field, click } = await openForm()
    await templates.resolve([template, { type: "other", template: "nested" }])

    expect(field("base_url")).toHaveValue("original")
    expect(field("extra")).toHaveValue("keep")
    change(field("api_key"), "draft")
    await user.click(dialog.getByText("other"))
    change(field("配置"), "{")
    await user.click(dialog.getByText("openai"))
    expect(field("api_key")).toHaveValue("draft")
    await user.click(dialog.getByText("other"))
    expect(field("配置")).toHaveValue("{")
    await user.click(dialog.getByText("openai"))
    await click("更新")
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
    const { field, click } = await openForm()
    const raw = field("配置")
    expect(raw).toHaveValue(original)
    await click("更新")
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("更新提供商失败：offline"))
    expect(mocked.updateProvider).toHaveBeenCalledWith(11, expect.objectContaining({ config: original }))
    expect(raw).toHaveValue(original)
    expect(raw).toBeEnabled()
  })

  it.each([config, '{"base_url":', ""])("模板迟到不覆盖 JSON 草稿 %s，提交以当前输入为准", async draft => {
    const templates = deferNextInAct(mocked.getProviderTemplates)
    const { dialog, field, click } = await openForm()
    const raw = field("配置")
    expect(raw).toHaveValue(provider().Config)
    change(raw, draft)

    await templates.resolve([template])
    expect(dialog.getByText("openai")).toBeVisible()
    expect(dialog.queryByRole("textbox", { name: "配置" })).toHaveValue(draft)
    if (draft === "") {
      await click("更新")
      expect(dialog.getByText("请输入配置")).toBeVisible()
      expect(mocked.updateProvider).not.toHaveBeenCalled()
    }
    if (draft !== config) {
      change(raw, config)
    }
    await click("更新")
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
    const previous = deferNextInAct(mocked.getProviders)
    renderPage()
    await filterByName(screen.getByRole("textbox", { name: "提供商名称" }), "prov-a")
    expect(within(await table()).getByText("prov-a")).toBeVisible()
    expect(mocked.getProviders).toHaveBeenLastCalledWith({ name: "prov-a", type: undefined })

    if (outcome === "成功") await previous.resolve([provider({ Name: "old" })])
    else await previous.reject(new Error("old error"))
    expect(screen.queryByText("提供商列表加载失败")).not.toBeInTheDocument()
    expect(within(screen.getByRole("table")).getByText("prov-a")).toBeVisible()
  })

  it.each(["成功", "失败"])("已关闭的模型请求迟到（%s）不干扰新弹窗", async outcome => {
    const previous = deferNextInAct(mocked.getProviderModels)
    mocked.getProviderModels.mockResolvedValueOnce([model("current")])
    mocked.getProviders.mockResolvedValue([provider(), provider({ ID: 12, Name: "prov-b" })])
    const user = renderPage()
    const list = await table()
    await user.click(button("prov-a 模型列表", list))
    expect(await screen.findByRole("status")).toHaveTextContent("加载模型列表")
    await user.keyboard("{Escape}")
    await user.click(button("prov-b 模型列表", list))
    const dialog = within(await screen.findByRole("dialog", { name: "prov-b 模型列表" }))
    expect(await dialog.findByText("current")).toBeVisible()
    expect(mocked.getProviderModels.mock.calls).toEqual([[11], [12]])

    if (outcome === "成功") await previous.resolve([model("old")])
    else await previous.reject(new Error("old error"))
    expect(toast.error).not.toHaveBeenCalled()
    expect(dialog.queryByText("old")).not.toBeInTheDocument()
    expect(dialog.getByText("current")).toBeVisible()
  })

  it("移动卡片打开模型列表，读取失败提供原文和就地重试，不显示空态", async () => {
    mocked.getProviderModels.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce([model("retry-ok")])
    const user = renderPage()
    const trigger = await mobileAction("prov-a 模型列表")
    await user.click(trigger)
    const dialog = await screen.findByRole("dialog", { name: "prov-a 模型列表" })
    expect(await within(dialog).findByText(/offline/)).toBeVisible()
    expect(within(dialog).queryByText("暂无模型数据")).not.toBeInTheDocument()
    expect(toast.error).toHaveBeenCalledWith("获取提供商模型失败: offline")
    await user.click(button("重试", dialog))
    expect(await within(dialog).findByText("retry-ok")).toBeVisible()
    expect(mocked.getProviderModels.mock.calls).toEqual([[11], [11]])
    await user.keyboard("{Escape}")
    await waitFor(() => expect(trigger).toHaveFocus())
  })

  it("长模型列表在弹窗内滚动，筛选后仍可定位复制按钮和关闭操作", async () => {
    mocked.getProviderModels.mockResolvedValueOnce(
      Array.from({ length: 20 }, (_, i) => model(`model-${i}`))
    )
    const user = renderPage()
    await user.click(button(/模型列表$/, await table()))
    const dialog = await screen.findByRole("dialog")
    expect(dialog).toHaveClass("max-h-[90dvh]", "overflow-y-auto")
    expect(dialog).not.toHaveClass("max-w-2xl")
    const search = await within(dialog).findByRole("textbox", { name: "搜索模型 ID" })
    change(search, "MODEL-19")
    expect(within(dialog).queryByText("model-0")).not.toBeInTheDocument()
    expect(button("复制 model-19", dialog)).toBeEnabled()
    await user.click(button("关闭", dialog))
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
    expect(button("添加提供商")).toBeInTheDocument()
  })

  it("筛选筛空与本来就没有，说法不同", async () => {
    renderPage()
    await within(await table()).findByText("prov-a")

    mocked.getProviders.mockResolvedValueOnce([])
    await filterByName(screen.getByPlaceholderText("输入名称"), "不存在的名字")

    await waitFor(() => expect(mocked.getProviders).toHaveBeenLastCalledWith({ name: "不存在的名字", type: undefined }))
    expect(await screen.findByText("未找到匹配的提供商")).toBeInTheDocument()
    expect(screen.queryByText("暂无提供商数据")).not.toBeInTheDocument()
  })
})

// 方案 §5.2 的 C 层：原先只弹出短暂提示，加载失败后正文仍显示空态。
describe("供应商页 · 错误", () => {
  it("取数失败保留错误原文而非空态，重试后就地恢复列表", async () => {
    mocked.getProviders.mockRejectedValueOnce(new Error("网关超时"))

    const user = renderPage()
    expect(await screen.findByText("提供商列表加载失败")).toBeInTheDocument()
    expect(screen.getByText("网关超时")).toBeInTheDocument()
    expect(screen.queryByText("暂无提供商数据")).not.toBeInTheDocument()

    await user.click(button("重试"))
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
    const user = renderPage()
    await within(await table()).findByText("prov-a")
    mocked.getProviders.mockClear()

    const search = screen.getByPlaceholderText("输入名称")
    await runDebounced(300, async () => {
      await Promise.all([user.type(search, "abc"), vi.advanceTimersByTimeAsync(0)])
      expect(mocked.getProviders).not.toHaveBeenCalled()
    })

    await waitFor(() => expect(mocked.getProviders).toHaveBeenCalledWith({ name: "abc", type: undefined }))
    expect(mocked.getProviders).toHaveBeenCalledTimes(1)
  })

  it("删除前说明关联影响，删除完成后按当前筛选条件刷新", async () => {
    const deletion = deferNextInAct(mocked.deleteProvider)
    const user = renderPage()
    const list = await table()
    await within(list).findByText("prov-a")

    await user.click(button("删除", list))
    const dialog = await screen.findByRole("alertdialog")

    expect(within(dialog).getByText(/prov-a/)).toBeInTheDocument()
    expect(within(dialog).getByText(/关联/)).toHaveTextContent(/模型路由/)
    await user.click(button("取消", dialog))
    expect(mocked.deleteProvider).not.toHaveBeenCalled()
    await user.click(button("删除", list))
    await user.click(button("确认删除", await screen.findByRole("alertdialog")))
    expect(mocked.deleteProvider).toHaveBeenCalledExactlyOnceWith(11)
    const filter = { name: "prov-b", type: undefined }
    await filterByName(screen.getByPlaceholderText("输入名称"), "prov-b")
    await waitFor(() => expect(mocked.getProviders).toHaveBeenLastCalledWith(filter))
    mocked.getProviders.mockClear()
    await deletion.resolve(undefined)
    expect(mocked.getProviders).toHaveBeenCalledExactlyOnceWith(filter)
    expect(toast.success).toHaveBeenCalledWith("提供商 prov-a 删除成功")
  })
})

describe("供应商页 · ChatGPT OAuth 供应商", () => {
  async function renderChatgptList(status: Partial<ChatgptStatus> = {}) {
    mocked.getProviders.mockResolvedValue([
      provider({ Name: "ChatGPT OAuth", Type: "chatgpt-oauth" }),
    ])
    readStatus.mockResolvedValue(chatgptStatus(status))
    const user = renderPage()
    const list = await table()
    await within(list).findByText("ChatGPT OAuth")
    return { user, row: (name: string) => button(name, list) }
  }

  it("禁用通用编辑和删除，保留模型列表入口与账号管理入口", async () => {
    const { row } = await renderChatgptList(connected)
    expect(row("编辑")).toBeDisabled()
    expect(row("删除")).toBeDisabled()
    expect(row("ChatGPT OAuth 模型列表")).toBeEnabled()
    expect(row("管理账号")).toBeEnabled()
  })

  it("添加提供商类型选择包含 ChatGPT，选中后不开放普通创建、阻止 Enter 提交并可打开账号管理", async () => {
    readStatus.mockResolvedValue(chatgptStatus())

    const { user, dialog, root, click } = await openForm("添加提供商")
    expect(dialog.queryByText("ChatGPT OAuth")).not.toBeInTheDocument()
    await user.click(dialog.getByText("ChatGPT"))

    expect(dialog.queryByLabelText("名称")).not.toBeInTheDocument()
    expect(dialog.queryByLabelText("配置")).not.toBeInTheDocument()
    expect(dialog.queryByRole("button", { name: "创建" })).not.toBeInTheDocument()

    const form = root.querySelector("form")
    expect(form).not.toBeNull()
    fireEvent.submit(form!)
    await waitFor(() => expect(mocked.createProvider).not.toHaveBeenCalled())
    expect(mocked.updateProvider).not.toHaveBeenCalled()

    await click("管理账号")
    const account = await screen.findByRole("dialog")
    expect(await within(account).findByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()
    expect(account).toBeInTheDocument()
  })

  it("普通提供商编辑不出现 ChatGPT 类型选项", async () => {
    const { dialog } = await openForm()
    expect(dialog.queryByText("ChatGPT")).not.toBeInTheDocument()
    expect(dialog.getByText("openai")).toBeInTheDocument()
  })

  it("列表行管理打开账号弹窗，展示主要入口与简洁跳转", async () => {
    const { user, row } = await renderChatgptList({
      ...connected,
      email,
      models: [{ id: "gpt-5", name: "GPT-5" }],
    })
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "连接 ChatGPT" })).not.toBeInTheDocument()

    await user.click(row("管理账号"))
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByText(email)).toBeInTheDocument()
    expect(button("快速创建模型与密钥", dialog)).toBeInTheDocument()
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
    const { user, row } = await renderChatgptList()
    await waitFor(() => expect(readStatus).toHaveBeenCalledTimes(1))
    await user.click(row("管理账号"))
    const account = within(await screen.findByRole("dialog"))
    expect(await account.findByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()
    expect(screen.queryByText(/连接后将使用/)).not.toBeInTheDocument()
    await waitFor(() => expect(readStatus).toHaveBeenCalledTimes(2))

    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())

    readStatus.mockResolvedValue(chatgptStatus({ ...connected, email }))
    await user.click(row("管理账号"))
    expect(await screen.findByText(email)).toBeInTheDocument()
    expect(readStatus).toHaveBeenCalledTimes(3)
  })

  it("解除授权后允许删除该供应商", async () => {
    const { row } = await renderChatgptList()
    await waitFor(() =>
      expect(row("删除")).toBeEnabled()
    )
    expect(row("编辑")).toBeDisabled()
  })

  it("集成禁用时仍锁定删除，并提示恢复加密配置后解除授权与未配置原因", async () => {
    const { user, row } = await renderChatgptList({ enabled: false, status: "disabled" })
    const deleteButton = row("删除")
    expect(deleteButton).toBeDisabled()
    expect(row("编辑")).toBeDisabled()

    await runDebounced(350, () => Promise.all([user.hover(deleteButton), vi.advanceTimersByTimeAsync(0)]))
    expect(
      (await screen.findAllByText(/恢复加密密钥/)).length
    ).toBeGreaterThan(0)
    expect(screen.getAllByText(/\.credential\.key/).length).toBeGreaterThan(0)

    await user.click(deleteButton)
    expect(screen.queryByText("确定要删除这个提供商吗？")).not.toBeInTheDocument()

    await user.click(row("管理账号"))
    expect(await screen.findByText(/ChatGPT OAuth 当前未启用/)).toBeInTheDocument()
  })
})
