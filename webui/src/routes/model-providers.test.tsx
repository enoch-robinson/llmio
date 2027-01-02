import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter, useNavigate, type NavigateFunction } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import i18n from "@/i18n"
import * as api from "@/lib/api"
import type { Model, ModelWithProvider } from "@/lib/api"
import type { PeakTerms } from "@/lib/peak"
import { suggestion } from "@/test/autofill-fixtures"
import { deferNext, runDebounced } from "@/test/async"
import { association, model as makeModel, provider } from "@/test/routing-fixtures"
import ModelProvidersPage from "@/routes/model-providers"
import { ModelProviderFormDialog } from "@/routes/model-providers/model-provider-form-dialog"
import { useModelProviderForm } from "@/routes/model-providers/use-model-provider-form"

vi.mock("@/lib/api")

const {
  getModelsWithCounts: overview,
  getModelProviders: associations,
  getProviders,
  getModelProviderStatuses: recent,
  updateModelProviderStatus: toggle,
  updateModelProvider: update,
  updateModelOrder: reorder,
  updateModel,
  createModel,
  getModelMetadata: metadata,
  previewPeakTerms: preview,
} = vi.mocked(api)

function model(over: Partial<Model> = {}, association_count = 0) {
  return { ...makeModel({ Remark: "测试模型", ...over }), association_count }
}

const pair = () => [
  association(),
  association({ ID: 102, ProviderModel: "gpt-4o-mini", ProviderID: 12, Weight: 8 }),
]
const noMatch = suggestion({ matched: false, reason: "no_model_match" })

let user: ReturnType<typeof userEvent.setup>
const details = "/model-providers?modelId=1"
const table = async () => within(await screen.findByRole("table"))
const dialog = async () => within(await screen.findByRole("dialog"))
type Queries = ReturnType<typeof within>
type Name = string | RegExp
const button = (name: Name, scope: Queries = screen) => scope.getByRole("button", { name })
const click = (name: Name, scope?: Queries) => user.click(button(name, scope))
const change = (input: HTMLElement, value: string) => fireEvent.change(input, { target: { value } })
const cell = (row: HTMLElement, index: number) => within(row).getAllByRole("cell")[index].textContent
const present = (node: HTMLElement) => expect(node).toBeInTheDocument()
const absent = (node: HTMLElement | null) => expect(node).not.toBeInTheDocument()
const text = async (value: Name, scope: Queries = screen) => present(await scope.findByText(value))
const closed = () => waitFor(() => absent(screen.queryByRole("dialog")))
const upstream = (form: Queries) => form.getByPlaceholderText("输入或选择提供商模型")

function page(path = "/model-providers", content = <ModelProvidersPage />) {
  render(<MemoryRouter initialEntries={[path]}>{content}</MemoryRouter>)
}

function navigablePage(path: string) {
  let navigate!: NavigateFunction
  function Page() {
    navigate = useNavigate()
    return <ModelProvidersPage />
  }
  page(path, <Page />)
  return navigate
}

async function list() {
  page(details)
  const rows = await table()
  await rows.findByText("gpt-4o")
  return rows
}

async function associationRow(name: string) {
  const rows = await table()
  const row = (await rows.findByText(name)).closest("tr")
  if (!row) throw new Error("关联表缺少行：" + name)
  return within(row)
}

async function editFromList() {
  page(details)
  const row = await associationRow("gpt-4o")
  await click("编辑", row)
  return dialog()
}

async function edit(over?: Partial<ModelWithProvider>, providers = [provider()]) {
  const params = {
    selectedModelId: 1,
    models: [model()],
    providers,
    onSaved: vi.fn(),
  }
  function Form() {
    const editor = useModelProviderForm(params)
    return (
      <>
        <button onClick={() => editor.openEditDialog(association(over))}>编辑</button>
        <ModelProviderFormDialog editor={editor} />
      </>
    )
  }
  render(<Form />)
  await act(async () => { fireEvent.click(button("编辑")) })
  return within(screen.getByRole("dialog"))
}

async function save(form: Queries) {
  await click("更新", form)
  await waitFor(() => expect(update).toHaveBeenCalledTimes(1))
  return update.mock.calls[0][1]
}

async function expectUpdate(form: Queries, fields: Partial<Parameters<typeof update>[1]>, id = 101) {
  await click("更新", form)
  await waitFor(() => expect(update).toHaveBeenCalledWith(id, expect.objectContaining(fields)))
}

beforeEach(async () => {
  vi.clearAllMocks()
  user = userEvent.setup({ delay: null })
  overview.mockResolvedValue([model()])
  getProviders.mockResolvedValue([provider()])
  associations.mockImplementation(async id => id === 1 ? pair() : [])
  recent.mockResolvedValue({ 101: [true, false], 102: [true, false], 201: [true, false] })
  vi.mocked(api.getProviderModels).mockResolvedValue([])
  update.mockResolvedValue(association())
  metadata.mockResolvedValue(noMatch)
  vi.mocked(api.configAPI.getConfig).mockResolvedValue({ key: "model_autofill_policy", value: "" })
  await i18n.changeLanguage("zh-CN")
})

function filterModels(value: string, placeholder = "按名称搜索") {
  return runDebounced(300, () => change(screen.getByPlaceholderText(placeholder), value))
}

describe("模型路由页", () => {
  it.each([
    { path: "/model-providers", search: "搜索", selects: ["负载策略"] },
    { path: details, search: "搜索提供商", selects: ["快速切换模型", "提供商类型", "权重排序"] },
  ])("按可见标签定位 $search 和筛选框", async ({ path, search, selects }) => {
    page(path)
    await table()
    expect(screen.getByRole("textbox", { name: search })).toBeVisible()
    for (const name of selects) expect(screen.getByRole("combobox", { name })).toBeVisible()
  })

  it("来源未返回时声明加载而非空", () => {
    overview.mockReturnValue(new Promise(() => {}))
    getProviders.mockReturnValue(new Promise(() => {}))
    page()
    expect(screen.getByRole("status")).toHaveTextContent("加载模型和提供商")
    present(screen.getByText(/加载模型和提供商/))
    absent(screen.queryByText("暂无可关联模型"))
  })

  it("无模型给出新建入口", async () => {
    overview.mockResolvedValue([])
    page()
    await text("暂无可关联模型")
    present(button("添加模型"))
  })

  it("模型筛空区别于无模型", async () => {
    page()
    await (await table()).findByText("gpt-test")
    await filterModels("不存在的名字")
    present(screen.getByText("没有符合筛选条件的模型"))
    absent(screen.queryByText("暂无可关联模型"))
  })

  it("总览只读摘要，各行显示自己的数量", async () => {
    overview.mockResolvedValue([model({}, 2), model({ ID: 2, Name: "claude-test" })])
    page()
    const first = await screen.findByRole("row", { name: /gpt-test/ })
    const second = screen.getByRole("row", { name: /claude-test/ })
    expect(associations).not.toHaveBeenCalled()
    expect(overview).toHaveBeenCalledTimes(1)
    expect(cell(first, 3)).toBe("2")
    expect(cell(second, 3)).toBe("0")
  })

  it("点击模型行按 ID 进入关联列表", async () => {
    page()
    await user.click((await table()).getByText("gpt-test"))
    present(await screen.findByRole("button", { name: /返回模型列表/ }))
    await waitFor(() => expect(associations).toHaveBeenCalledWith(1))
  })

  it("复制模型名不进入关联", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(window, "isSecureContext", { value: true, configurable: true })
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true })
    page()
    await click("复制模型名", await table())
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("gpt-test"))
    absent(screen.queryByRole("button", { name: /返回模型列表/ }))
  })

  it("带 modelId 直接打开关联表", async () => {
    page(details)
    await screen.findByRole("button", { name: /返回模型列表/ })
    const rows = await table()
    await text("gpt-4o", rows)
    present(rows.getByText("prov-a"))
  })

  it("返回总览移除关联表", async () => {
    await list()
    await click(/返回模型列表/)
    await text("gpt-test", await table())
    absent(screen.queryByText("gpt-4o"))
  })

  it("无关联给出说明", async () => {
    overview.mockResolvedValue([model({ ID: 2, Name: "claude-test" })])
    page("/model-providers?modelId=2")
    await text("该模型还没有关联的提供商")
    expect(recent).not.toHaveBeenCalled()
  })

  it("关联筛空区别于无关联", async () => {
    await list()
    await screen.findByRole("button", { name: /返回模型列表/ })
    await filterModels("不存在的提供商", "按提供商/模型搜索")
    await text("当前筛选条件暂无关联")
    absent(screen.queryByText("该模型还没有关联的提供商"))
  })
})

describe("加载失败", () => {
  const failed = "模型与提供商加载失败"
  const detailFailed = "关联列表加载失败"

  it.each([
    { request: overview, message: "连接被拒绝" },
    { request: getProviders, message: "网关超时" },
  ])("总览显示原文 $message 而非空", async ({ request, message }) => {
    request.mockRejectedValueOnce(new Error(message))
    page()
    await text(failed)
    present(screen.getByText(message))
    absent(screen.queryByText("暂无可关联模型"))
  })

  it("总览重试保留深链接，空错误也不显示空列表", async () => {
    overview.mockRejectedValueOnce(new Error(""))
    page(details)
    await text(failed)
    await click(/重试/)
    await text("gpt-4o", await table())
  })

  it("读取近期记录失败可单独重试，不影响关联列表", async () => {
    recent.mockRejectedValueOnce(new Error("status unavailable"))
    const rows = await list()
    await text("近期记录加载失败")
    absent(rows.queryByText("无数据"))
    await click(/重试/)
    await waitFor(() => expect(rows.getAllByText("成功 1/2")).toHaveLength(2))
    expect(recent.mock.calls).toEqual([[1], [1]])
    expect(associations).toHaveBeenCalledTimes(1)
  })

  it("关联失败显示原文而非空", async () => {
    associations.mockRejectedValue(new Error("500 internal error"))
    page(details)
    await text(detailFailed)
    present(screen.getByText("500 internal error"))
    absent(screen.queryByText("该模型还没有关联的提供商"))
  })

  it.each([
    { request: overview, path: "/model-providers", error: failed, result: "gpt-test", reason: "连接被拒绝" },
    { request: associations, path: details, error: detailFailed, result: "gpt-4o", reason: "500 internal error" },
  ])("$error 后重试恢复列表", async ({ request, path, error, result, reason }) => {
    request.mockRejectedValueOnce(new Error(reason))
    page(path)
    await screen.findByText(error)
    await click(/重试/)
    await text(result, await table())
    absent(screen.queryByText(error))
  })
})

describe("模型切换隔离", () => {
  const b = association({ ID: 201, ModelID: 2, ProviderModel: "b-upstream" })
  const control = async () => (await table()).getByRole("switch")

  async function disableFirst() {
    const write = deferNext(toggle)
    page(details)
    fireEvent.click(await control())
    return write
  }

  async function switchModel(id: 1 | 2) {
    await user.click(await screen.findByRole("combobox", { name: "快速切换模型" }))
    await user.click(await screen.findByRole("option", { name: id === 1 ? "gpt-test" : "model-b" }))
    await waitFor(() => expect(associations).toHaveBeenLastCalledWith(id))
  }

  beforeEach(() => {
    overview.mockResolvedValue([model(), model({ ID: 2, Name: "model-b" })])
    associations.mockImplementation(async id => id === 1 ? [association()] : [b])
  })

  it("A 晚到，编辑和更新只指向 B", async () => {
    update.mockResolvedValue(b)
    const a = deferNext(associations)
    page(details)
    await switchModel(2)
    await (await table()).findByText("b-upstream")
    await act(async () => a.resolve([association()]))
    absent((await table()).queryByText("gpt-4o"))
    await click("编辑", await table())
    const form = await dialog()
    expect(form.getByDisplayValue("b-upstream")).toBeVisible()
    await expectUpdate(form, { model_id: 2 }, 201)
  })

  it("A 失败不结束 B 的加载或留下报错", async () => {
    const a = deferNext(associations)
    const next = deferNext(associations)
    page(details)
    await switchModel(2)
    await act(async () => a.reject(new Error("A 失败")))
    present(screen.getByText(/加载关联数据/))
    await act(async () => next.resolve([b]))
    absent(screen.queryByText("A 失败"))
    expect((await table()).getByText("b-upstream")).toBeVisible()
  })

  it("重进同一模型不接受上一次的关联", async () => {
    const a = deferNext(associations)
    page(details)
    await user.click(await screen.findByRole("button", { name: "返回模型列表" }))
    await user.click((await table()).getByText("gpt-test"))
    await (await table()).findByText("gpt-4o")
    await act(async () => a.resolve([]))
    expect((await table()).getByText("gpt-4o")).toBeVisible()
  })

  it("历史 A → B → A 保留停用，不沿用测试弹窗和近期记录", async () => {
    const old = deferNext(recent)
    const write = deferNext(toggle)
    const navigate = navigablePage(details)
    const first = await table()
    fireEvent.click(first.getByRole("switch"))
    fireEvent.click(button("测试", first))
    expect(await screen.findByRole("dialog")).toBeVisible()
    await act(async () => { await navigate("/model-providers?modelId=2") })
    absent(screen.queryByRole("dialog"))
    await (await table()).findByText("b-upstream")
    await act(async () => { await navigate(-1) })
    const current = await table()
    await current.findByText("成功 1/2")
    const switches = screen.getAllByRole("switch", { name: "切换启用状态" })
    expect(switches).toHaveLength(2)
    for (const item of switches) {
      expect(item).toBeDisabled()
      expect(item).not.toBeChecked()
    }
    await userEvent.click(current.getByRole("switch"))
    expect(toggle).toHaveBeenCalledTimes(1)
    await act(async () => {
      old.resolve({ 101: [false] })
      write.resolve(association({ Status: false }))
    })
    expect(toggle).toHaveBeenCalledWith(101, false)
    for (const item of switches) {
      expect(item).not.toBeChecked()
      expect(item).toBeEnabled()
    }
    expect(current.getByText("成功 1/2")).toBeVisible()
    expect(associations.mock.calls).toEqual([[1], [2], [1]])
  })

  it("停用回执优先于旧读取，新读取仍以服务端为准", async () => {
    const write = await disableFirst()
    await switchModel(2)
    const read = deferNext(associations)
    await switchModel(1)
    await act(async () => write.resolve(association({ Status: false })))
    await act(async () => read.resolve([association({ Status: true })]))
    expect(await control()).not.toBeChecked()
    await switchModel(2)
    await switchModel(1)
    expect(await control()).toBeChecked()
  })

  it("停用仅锁目标，失败回滚不关闭另一行草稿", async () => {
    const write = await disableFirst()
    await switchModel(2)
    expect(await control()).toBeEnabled()
    associations.mockResolvedValueOnce(pair())
    await switchModel(1)
    const first = await associationRow("gpt-4o")
    const second = await associationRow("gpt-4o-mini")
    expect(first.getByRole("switch")).toBeDisabled()
    expect(second.getByRole("switch")).toBeEnabled()
    await click("编辑", second)
    change(await screen.findByDisplayValue("gpt-4o-mini"), "draft")
    await act(async () => write.reject(new Error("写入失败")))
    expect(screen.getByDisplayValue("draft")).toBeVisible()
    await user.keyboard("{Escape}")
    expect(screen.getByRole("alert")).toHaveTextContent(/#101.*gpt-4o.*写入失败/)
    expect(first.getByRole("switch")).toBeChecked()
    expect(first.getByRole("switch")).toBeEnabled()
    toggle.mockResolvedValueOnce(association({ Status: false }))
    await user.click(first.getByRole("switch"))
    expect(first.getByRole("switch")).not.toBeChecked()
    absent(screen.queryByRole("alert"))
  })

  it("关闭编辑后焦点回到原按钮", async () => {
    page(details)
    const trigger = button("编辑", await table())
    await user.click(trigger)
    await user.keyboard("{Escape}")
    await waitFor(() => expect(trigger).toHaveFocus())
  })

  it("提供商 A → B → A 只展示最新请求的候选模型", async () => {
    getProviders.mockResolvedValue([provider(), provider({ ID: 12, Name: "prov-b" })])
    const read = vi.mocked(api.getProviderModels)
    const old = deferNext(read)
    const choice = { id: "current", object: "model", created: 0, owned_by: "prov-a" }
    read.mockResolvedValueOnce([]).mockResolvedValueOnce([choice])
    const form = await editFromList()
    for (const name of ["prov-b", "prov-a"]) {
      await user.click(form.getByRole("combobox", { name: "提供商" }))
      await user.click(await screen.findByRole("option", { name }))
    }
    expect(read.mock.calls).toEqual([[11], [12], [11]])
    await act(async () => old.resolve([{ ...choice, id: "stale" }]))
    await user.click(upstream(form))
    expect(form.getByRole("option", { name: "current" })).toBeVisible()
    absent(form.queryByText("stale"))
  })

  it("关闭 A 编辑再切到 B，旧保存不关表单或重载 B", async () => {
    const old = deferNext(update)
    await save(await editFromList())
    await user.keyboard("{Escape}")
    await switchModel(2)
    await click("编辑", await table())
    change(await screen.findByDisplayValue("b-upstream"), "b-draft")
    await act(async () => old.resolve(association()))
    expect(screen.getByDisplayValue("b-draft")).toBeVisible()
    expect(associations.mock.calls).toEqual([[1], [2]])
    update.mockResolvedValue(b)
    await click("更新")
    await waitFor(() => expect(update).toHaveBeenLastCalledWith(201,
      expect.objectContaining({ model_id: 2, provider_name: "b-draft" })))
  })

  it("更新防重入，失败保留草稿并允许重试", async () => {
    const first = deferNext(update)
    const form = await editFromList()
    change(form.getByDisplayValue("gpt-4o"), "draft")
    const submit = button("更新", form)
    await user.click(submit)
    expect(submit).toBeDisabled()
    await act(async () => first.reject(new Error("保存被拒绝")))
    expect(form.getByDisplayValue("draft")).toBeVisible()
    expect(submit).toBeEnabled()
    await user.click(submit)
    await closed()
    expect(update).toHaveBeenCalledTimes(2)
    expect(update).toHaveBeenLastCalledWith(101, expect.objectContaining({ provider_name: "draft" }))
  })

  async function addFromOverview() {
    page()
    const row = await screen.findByRole("row", { name: /model-b/ })
    await click("添加关联", within(row))
    const form = await dialog()
    await user.click(form.getByRole("combobox", { name: "提供商" }))
    await user.click(await screen.findByRole("option", { name: "prov-a" }))
    change(upstream(form), "b-upstream")
    await click("创建", form)
    return row
  }

  it("总览添加关联只更新目标摘要", async () => {
    vi.mocked(api.createModelProvider).mockResolvedValue(b)
    const row = await addFromOverview()
    await waitFor(() => expect(cell(row, 3)).toBe("1"))
    expect(cell(screen.getByRole("row", { name: /gpt-test/ }), 3)).toBe("0")
    expect(associations).not.toHaveBeenCalled()
  })

  it("从总览提交后进入目标模型，旧创建回执刷新该模型并保留新草稿", async () => {
    const created = deferNext(vi.mocked(api.createModelProvider))
    const row = await addFromOverview()
    await user.keyboard("{Escape}")
    await user.click(within(row).getByText("model-b"))
    await click("编辑", await associationRow("b-upstream"))
    change(await screen.findByDisplayValue("b-upstream"), "new-draft")
    associations.mockResolvedValueOnce([b, { ...b, ID: 202, ProviderModel: "new-upstream" }])
    await act(async () => created.resolve({ ...b, ID: 202 }))
    expect(screen.getByDisplayValue("new-draft")).toBeVisible()
    expect(associations.mock.calls).toEqual([[2], [2]])
    await user.keyboard("{Escape}")
    await text("new-upstream", await table())
  })

  it("新建模型时进入关联页，回执更新总览", async () => {
    const created = deferNext(createModel)
    const navigate = navigablePage("/model-providers")
    await table()
    await click("添加模型")
    const form = await dialog()
    change(form.getByLabelText("名称"), "new-model")
    await click("创建", form)
    expect(createModel).toHaveBeenCalledTimes(1)
    await act(async () => { await navigate(details) })
    await closed()
    await act(async () => created.resolve(model({ ID: 3, Name: "new-model" })))
    absent(screen.queryByRole("dialog"))
    await text("gpt-4o", await table())
    await click("返回模型列表")
    await text("new-model", await table())
  })

  it("删除后刷新失败仍更新总览数量", async () => {
    overview.mockResolvedValue([model({}, 1)])
    vi.mocked(api.deleteModelProvider).mockResolvedValue(undefined)
    page(details)
    await click("删除", await table())
    associations.mockRejectedValueOnce(new Error("刷新失败"))
    await click("确认删除")
    expect(await screen.findByText("刷新失败")).toBeVisible()
    await click("返回模型列表")
    expect(cell(await screen.findByRole("row", { name: /gpt-test/ }), 3)).toBe("0")
    expect(associations).toHaveBeenCalledTimes(2)
  })

  it("刷新后忽略同一模型的旧状态", async () => {
    const old = deferNext(recent)
    page(details)
    fireEvent.click(button("刷新状态", await table()))
    await (await table()).findByText("成功 1/2")
    await act(async () => old.resolve({ 101: [false] }))
    expect((await table()).getByText("成功 1/2")).toBeVisible()
  })

  it("同关联 ID 也隔离开关、近期记录和错误", async () => {
    const old = deferNext(recent)
    const write = await disableFirst()
    associations.mockResolvedValueOnce([{ ...b, ID: 101 }])
    await switchModel(2)
    const rows = await table()
    await rows.findByText("成功 1/2")
    expect(rows.getByRole("switch")).toBeChecked()
    expect(rows.getByRole("switch")).toBeEnabled()
    await act(async () => {
      old.resolve({ 101: [false] })
      write.reject(new Error("A 失败"))
    })
    expect(rows.getByText("成功 1/2")).toBeVisible()
    expect(rows.getByRole("switch")).toBeChecked()
    absent(screen.queryByText(/更新启用状态失败|A 失败/))
  })
})

it("近期成败在表格和卡片均播报计数，色块对读屏隐藏", async () => {
  const rows = await list()
  expect(recent.mock.calls).toEqual([[1]])
  expect(rows.getAllByText("成功 1/2")).toHaveLength(2)
  expect(screen.getAllByText("成功 1/2")).toHaveLength(4)
  for (const bar of screen.getByRole("table").querySelectorAll(".bg-status-good, .bg-status-critical")) {
    expect(bar.closest('[aria-hidden="true"]')).not.toBeNull()
  }
})

it("能力列的对勾与叉号有可访问名称", async () => {
  const rows = await list()
  const cells = within(rows.getAllByRole("row")[1]).getAllByRole("cell")
  present(within(cells[4]).getByRole("img", { name: "支持" }))
  present(within(cells[6]).getByRole("img", { name: "不支持" }))
})

it("连通性测试弹窗声明正在测试", async () => {
  vi.mocked(api.testModelProvider).mockReturnValue(new Promise(() => {}))
  await user.click((await list()).getAllByRole("button", { name: "测试" })[0])
  const modal = await screen.findByRole("dialog")
  expect(modal).toHaveClass("max-h-[90dvh]", "overflow-y-auto")
  await click("执行测试", within(modal))
  expect(within(modal).getByRole("status")).toHaveTextContent("测试中")
})

describe("键盘排序", () => {
  const down = () => user.keyboard("{Alt>}{ArrowDown}{/Alt}")
  const first = () => screen.findByRole("row", { name: /gpt-test/ })
  const names = async () => (await table()).getAllByRole("row").slice(1).map(row => cell(row, 1))
  const announce = (message: string) => waitFor(() => {
    expect(document.querySelector('[aria-live="polite"]')).toHaveTextContent(message)
  })

  async function sortedPage(count = 2) {
    overview.mockResolvedValue(["gpt", "claude", "gemini"].slice(0, count).map((name, index) =>
      model({ ID: index + 1, Name: `${name}-test`, DisplayOrder: count - index })))
    page()
    return first()
  }

  it.each([true, false])("拖拽悬停不重复换位，只有放下才保存：%s", async drop => {
    const row = await sortedPage()
    const target = screen.getByRole("row", { name: /claude-test/ })
    const dataTransfer = { setData: vi.fn() }
    fireEvent.dragStart(row, { dataTransfer })
    fireEvent.dragOver(target)
    expect(await names()).toEqual(["claude-test", "gpt-test"])
    if (drop) {
      fireEvent.dragOver(target)
      fireEvent.drop(target)
    }
    fireEvent.dragEnd(row)
    expect(reorder.mock.calls).toEqual(drop ? [[[2, 1]]] : [])
    expect(await names()).toEqual(drop ? ["claude-test", "gpt-test"] : ["gpt-test", "claude-test"])
  })

  it("拖回原位不保存，键盘保存失败也回到原顺序", async () => {
    const row = await sortedPage()
    const target = screen.getByRole("row", { name: /claude-test/ })
    fireEvent.dragStart(row, { dataTransfer: { setData: vi.fn() } })
    const hover = (clientY: number) => fireEvent(target, new MouseEvent("dragover", { bubbles: true, clientY }))
    hover(80)
    expect(await names()).toEqual(["claude-test", "gpt-test"])
    hover(20)
    fireEvent.drop(target)
    fireEvent.dragEnd(row)
    expect(reorder).not.toHaveBeenCalled()
    const write = deferNext(reorder)
    row.focus()
    await down()
    expect(await names()).toEqual(["claude-test", "gpt-test"])
    await act(async () => write.reject(new Error("offline")))
    expect(await names()).toEqual(["gpt-test", "claude-test"])
  })

  it("Alt+↓ 下移并保存完整顺序", async () => {
    const row = await sortedPage()
    expect(await names()).toEqual(["gpt-test", "claude-test"])
    row.focus()
    await down()
    await waitFor(() => expect(reorder).toHaveBeenCalledWith([2, 1]))
    expect(await names()).toEqual(["claude-test", "gpt-test"])
    await announce("「gpt-test」已移到第 2 位")
  })

  it("到头只播报不保存", async () => {
    page()
    const row = await first()
    row.focus()
    await user.keyboard("{Alt>}{ArrowUp}{/Alt}")
    await announce("已经在列表的开头或结尾")
    expect(reorder).not.toHaveBeenCalled()
  })

  it("筛选时拒绝排序并说明原因", async () => {
    await sortedPage()
    await filterModels("gpt")
    present(screen.getByText("筛选状态下不能调整顺序，请先清空筛选"))
    const row = await first()
    row.focus()
    await down()
    await announce("筛选状态下不能调整顺序")
    expect(reorder).not.toHaveBeenCalled()
  })

  it("移动后焦点跟随，支持连续下移", async () => {
    const row = await sortedPage(3)
    row.focus()
    await down()
    await waitFor(() => expect(document.activeElement).toHaveAttribute("data-model-id", "1"))
    await down()
    await waitFor(() => expect(reorder).toHaveBeenLastCalledWith([2, 3, 1]))
  })
})

describe("模型表单 · 优先同协议", () => {
  const checkbox = () => screen.findByRole("checkbox", { name: "优先匹配相同协议" })
  const preference = (prefer_direct: boolean) => expect.objectContaining({ prefer_direct })

  async function openModel() {
    const rows = await table()
    await rows.findByText("gpt-test")
    await click("编辑模型", rows)
    return checkbox()
  }

  it("新建默认勾选并提交", async () => {
    createModel.mockResolvedValue(model({ ID: 2, Name: "gpt-new" }))
    page()
    await table()
    await click("添加模型")
    expect(await checkbox()).toBeChecked()
    await user.type(screen.getByLabelText("名称"), "gpt-new")
    await click("创建")
    await waitFor(() => expect(createModel).toHaveBeenCalledWith(preference(true)))
  })

  it.each([undefined, false])("已有模型 PreferDirect=%s 回填并提交", async value => {
    if (value === false) overview.mockResolvedValue([model({ PreferDirect: false })])
    updateModel.mockResolvedValue(model())
    page()
    const box = await openModel()
    if (value === false) expect(box).not.toBeChecked()
    else expect(box).toBeChecked()
    await click("更新")
    await waitFor(() => expect(updateModel).toHaveBeenCalledWith(1, preference(value ?? true)))
  })

  it("关闭后再编辑仍关闭", async () => {
    updateModel.mockResolvedValue(model({ PreferDirect: false }))
    page()
    await user.click(await openModel())
    await click("更新")
    await closed()
    expect(updateModel).toHaveBeenCalledWith(1, preference(false))
    expect(await openModel()).not.toBeChecked()
    await click("更新")
    await waitFor(() => expect(updateModel).toHaveBeenNthCalledWith(2, 1, preference(false)))
  })
})

it.each([
  ["zh-CN", "请输入提供商模型名称"],
  ["zh-TW", "請輸入供應商模型名稱"],
  ["en-US", "Enter a provider model name"],
])("关联校验使用当前语言 %s", async (locale, expected) => {
  const form = await edit()
  await act(async () => { await i18n.changeLanguage(locale) })
  change(form.getByDisplayValue("gpt-4o"), "")
  await click(i18n.t("common:actions.update"), form)
  await text(expected, form)
  expect(update).not.toHaveBeenCalled()
})

describe("关联表单 · ChatGPT OAuth", () => {
  const advanced = "高级设置"
  const cache = "自动关联会话"
  const tier = "ChatGPT 服务档位"
  const subscription = provider({ Type: "chatgpt-oauth" })
  const regular = provider({ ID: 12, Name: "prov-b" })
  const create = vi.mocked(api.createModelProvider)

  async function selectProvider(form: Queries, name: string) {
    await user.click(form.getByRole("combobox", { name: "提供商" }))
    await user.click(await screen.findByRole("option", { name }))
  }

  async function add() {
    getProviders.mockResolvedValue([subscription, regular])
    create.mockResolvedValue(association())
    await list()
    await click("添加关联")
    const form = await dialog()
    await selectProvider(form, subscription.Name)
    return form
  }

  async function submitNew(form: Queries) {
    change(upstream(form), "gpt-new")
    await click("创建", form)
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1))
    return create.mock.calls[0][0]
  }

  it("手动新建订阅关联时默认提交 affinity", async () => {
    const form = await add()
    expect(await submitNew(form)).toMatchObject({ provider_id: 11, cache_session_policy: "affinity" })
  })

  async function openAdvanced(form: Queries) {
    expect(button(advanced, form)).toHaveAttribute("aria-expanded", "false")
    absent(form.queryByRole("switch", { name: cache }))
    await click(advanced, form)
    return form.getByRole("switch", { name: cache })
  }

  it("新建默认开启，手动关闭后切到普通提供商再切回仍关闭", async () => {
    const form = await add()
    const policy = await openAdvanced(form)
    expect(policy).toBeChecked()
    expect(policy).toHaveAccessibleDescription(/关闭不影响缓存参数.*开启不保证缓存命中/)
    await user.click(policy)
    await selectProvider(form, regular.Name)
    absent(form.queryByText(advanced))
    await selectProvider(form, subscription.Name)
    expect(await openAdvanced(form)).not.toBeChecked()
    expect(await submitNew(form)).toMatchObject({ cache_session_policy: "passthrough" })
  })

  it("新建时切到普通提供商不提交订阅选项", async () => {
    const form = await add()
    await selectProvider(form, regular.Name)
    const payload = await submitNew(form)
    expect(payload.provider_id).toBe(regular.ID)
    expect(payload).not.toHaveProperty("tier_policy")
    expect(payload).not.toHaveProperty("fast_fallback")
    expect(payload).not.toHaveProperty("cache_session_policy")
  })

  it("旧关联的空策略默认关闭，可开启后折叠保存", async () => {
    const form = await edit({ CacheSessionPolicy: "" }, [subscription])
    const policy = await openAdvanced(form)
    expect(policy).not.toBeChecked()
    await user.click(policy)
    await click(advanced, form)
    await expectUpdate(form, { cache_session_policy: "affinity" })
  })

  it("编辑已开启的关联，手动关闭后切换提供商再切回仍提交透传", async () => {
    const form = await edit({ CacheSessionPolicy: "affinity" }, [subscription, regular])
    const policy = await openAdvanced(form)
    expect(policy).toBeChecked()
    await user.click(policy)
    await selectProvider(form, regular.Name)
    await selectProvider(form, subscription.Name)
    expect(await openAdvanced(form)).not.toBeChecked()
    change(upstream(form), "gpt-new")
    await expectUpdate(form, { cache_session_policy: "passthrough" })
  })

  it.each([undefined, "", "passthrough", "affinity"] as const)("只改模型名时省略未变的会话策略 %s", async policy => {
    const form = await edit({ CacheSessionPolicy: policy }, [subscription])
    change(upstream(form), "gpt-new")
    const payload = await save(form)
    expect(payload.provider_name).toBe("gpt-new")
    expect(payload).not.toHaveProperty("cache_session_policy")
  })

  it("回填策略与降级，仅标准时清除降级", async () => {
    const form = await edit({ TierPolicy: "prefer_fast", FastFallback: true }, [subscription])
    const policy = form.getByRole("combobox", { name: tier })
    expect(policy).toHaveTextContent("优先 Fast")
    expect(form.getByRole("checkbox", { name: /上游明确拒绝/ })).toBeChecked()
    await user.click(policy)
    await user.click(screen.getByRole("option", { name: "仅标准" }))
    absent(form.queryByText(/上游明确拒绝/))
    const payload = await save(form)
    expect(payload).toMatchObject({ tier_policy: "standard", fast_fallback: false })
    expect(payload).not.toHaveProperty("cache_session_policy")
  })

  it("订阅转普通显式清空策略与降级", async () => {
    update.mockResolvedValue(association({ ProviderID: 12 }))
    const form = await edit({ TierPolicy: "fast", FastFallback: true, CacheSessionPolicy: "affinity" }, [subscription, regular])
    expect(form.getByRole("combobox", { name: tier })).toHaveTextContent("强制 Fast")
    await selectProvider(form, regular.Name)
    absent(form.queryByText(tier))
    absent(form.queryByText(cache))
    change(upstream(form), "regular")
    await expectUpdate(form, { provider_id: 12, tier_policy: "", fast_fallback: false, cache_session_policy: "" })
  })

  it("普通关联不显示或发送订阅策略", async () => {
    const form = await edit({})
    absent(form.queryByText(advanced))
    absent(form.queryByText(cache))
    absent(form.queryByText(tier))
    const payload = await save(form)
    expect(payload).not.toHaveProperty("tier_policy")
    expect(payload).not.toHaveProperty("fast_fallback")
    expect(payload).not.toHaveProperty("cache_session_policy")
  })
})

it("旧关联保留冲突请求头，提示重复行并在修正后再更新", async () => {
  const form = await edit({ CustomerHeaders: { "X-Trace": "first", " x-TRACE ": "second" } })
  const [first, duplicate] = form.getAllByPlaceholderText("Header Key")
  expect(first).toHaveValue("X-Trace")
  expect(duplicate).toHaveValue(" x-TRACE ")
  const message = "请求头名称与第 1 行重复，不区分大小写。请修改名称或删除重复行。"
  expect(duplicate).toHaveAccessibleDescription(message)
  await click("更新", form)
  expect(update).not.toHaveBeenCalled()
  expect(duplicate).toHaveFocus()
  change(duplicate, " X-Other ")
  absent(form.queryByText(message))
  await expectUpdate(form, { customer_headers: { "X-Trace": "first", "X-Other": "second" } })
})

describe("额外请求体参数", () => {
  it("无效 JSON 或非对象保留草稿，修正后提交", async () => {
    const form = await edit({})
    const field = form.getByLabelText("额外请求体参数")
    const submit = button("更新", form)
    const error = "请输入有效的 JSON 对象，或留空以清除。"
    for (const draft of ['{"a":', "[]", "null", "false", "1", '"abc"']) {
      change(field, draft)
      await waitFor(() => absent(form.queryByText(error)))
      await user.click(submit)
      expect(await form.findByText(error)).toBeVisible()
      expect(field).toBeInvalid()
      expect(field).toHaveValue(draft)
      expect(update).not.toHaveBeenCalled()
    }
    change(field, '{"a":[false,1]}')
    await expectUpdate(form, { extra_body: { a: [false, 1] } })
  })

  it("留空清除已有参数", async () => {
    const form = await edit({ ExtraBody: { a: true } })
    change(form.getByLabelText("额外请求体参数"), "  ")
    await expectUpdate(form, { extra_body: {} })
  })
})

describe("关联表单 · 峰谷条款", () => {
  const terms: PeakTerms = {
    enabled: true,
    periods: [
      { name: "夜间优惠", start: "00:30", end: "08:30", multiplier: 0.25 },
      { name: "周末加价", start: "00:00", end: "24:00", multiplier: 1.5, days: [0, 6] },
    ],
  }
  const setup = "配置峰谷时段"
  const enabled = { name: "启用峰谷计费" }
  const periods = { name: "时段列表" }
  const timeline = "预览时间轴"
  function configured() {
    update.mockResolvedValue(association({ Peak: terms }))
    return edit({ Peak: terms })
  }

  async function openPreview() {
    const form = await configured()
    await click(timeline, form)
    return form
  }

  function rows(form: Queries) {
    const list = within(form.getByRole("list", periods))
    return list.getAllByRole("listitem").map(row => within(row))
  }
  const empty = { timezone: "UTC", points: [] }
  const night = {
    start: Date.UTC(2026, 9, 1, 0, 0),
    end: Date.UTC(2026, 9, 1, 1, 0),
    period: "夜间优惠",
    multiplier: 0.25,
    workday: true,
  }

  it("未配置只显示入口", async () => {
    const form = await edit()
    present(button(setup, form))
    absent(form.queryByRole("switch", enabled))
    absent(form.queryByRole("list", periods))
  })

  it("入口生成停用的三段示例", async () => {
    const form = await edit()
    await click(setup, form)
    expect(form.getByRole("switch", enabled)).not.toBeChecked()
    const items = rows(form)
    expect(items).toHaveLength(3)
    expect(items[0].getByLabelText("名称")).toHaveValue("峰时·上午")
    expect(items[0].getByLabelText("价格系数")).toHaveValue(2)
    expect(items[2].getByLabelText("名称")).toHaveValue("谷时")
    expect(items[2].getByLabelText("价格系数")).toHaveValue(1)
  })

  it("回填开关、时刻、乘数和星期", async () => {
    const form = await configured()
    expect(form.getByRole("switch", enabled)).toBeChecked()
    const [first, second] = rows(form)
    expect(first.getByLabelText("名称")).toHaveValue("夜间优惠")
    expect(first.getByLabelText("开始")).toHaveValue("00:30")
    expect(first.getByLabelText("价格系数")).toHaveValue(0.25)
    for (const day of ["周日", "周六", "周一"]) {
      expect(button(day, second)).toHaveAttribute("aria-pressed", day === "周一" ? "false" : "true")
    }
  })

  it("随关联提交归一后的条款", async () => {
    expect((await save(await configured())).peak).toEqual(terms)
  })

  it("关闭开关只停用，保留时段", async () => {
    const form = await configured()
    await user.click(form.getByRole("switch", enabled))
    const { peak } = await save(form)
    expect(peak?.enabled).toBe(false)
    expect(peak?.periods).toEqual(terms.periods)
  })

  it("移除后回到入口并显式提交 null", async () => {
    const form = await edit({ Peak: terms })
    await click("移除峰谷配置", form)
    present(await form.findByRole("button", { name: setup }))
    absent(form.queryByRole("list", periods))
    expect((await save(form)).peak).toBeNull()
  })

  it("新建默认未配置", async () => {
    await list()
    await click("添加关联")
    const form = await dialog()
    present(button(setup, form))
    absent(form.queryByRole("switch", enabled))
  })

  it("时刻错误指出段、字段和原值，阻止提交并保留弹窗", async () => {
    const form = await configured()
    change(rows(form)[0].getByLabelText("开始"), "25:00")
    await click("更新", form)
    await text("第 1 段「夜间优惠」的开始时间「25:00」不是 HH:MM", form)
    expect(update).not.toHaveBeenCalled()
    present(screen.getByRole("dialog"))
  })

  it("修正相同起止时间后错误消失并可保存", async () => {
    const form = await configured()
    const end = rows(form)[0].getByLabelText("结束")
    change(end, "00:30")
    await click("更新", form)
    await form.findByText(/开始与结束相同/)
    change(end, "09:00")
    absent(form.queryByText(/开始与结束相同/))
    await save(form)
  })

  it("上移同时改变显示和提交顺序", async () => {
    const form = await configured()
    const first = () => rows(form)[0].getByLabelText("名称")
    expect(first()).toHaveValue("夜间优惠")
    await click(/上移/, rows(form)[1])
    expect(first()).toHaveValue("周末加价")
    const { peak } = await save(form)
    expect(peak?.periods.map(p => p.name)).toEqual(["周末加价", "夜间优惠"])
  })

  it("重叠只提示不拦截", async () => {
    const form = await edit({ Peak: {
      enabled: true,
      periods: [
        { name: "标准时段", start: "08:00", end: "20:00", multiplier: 1 },
        { name: "夜间优惠", start: "19:00", end: "08:00", multiplier: 0.25 },
      ],
    } })
    await text("第 1 段与第 2 段在时间上重叠；重叠的时刻由靠前的第 1 段生效。", form)
    await save(form)
  })

  it("按服务端时区预览并说明全局日历", async () => {
    preview.mockResolvedValue({
      timezone: "Asia/Shanghai",
      points: [
        { ...night, start: Date.UTC(2026, 9, 1, 0, 30) },
        {
          start: Date.UTC(2026, 9, 3, 0, 0),
          end: Date.UTC(2026, 9, 3, 1, 0),
          period: "",
          multiplier: 1,
          workday: false,
        },
      ],
    })
    const form = await openPreview()
    await text("10-01 08:30 → 10-01 09:00", form)
    for (const label of ["×0.25", "基础价", "休息日"]) present(form.getByText(label))
    expect(preview).toHaveBeenCalledWith(terms, 7)
    present(form.getByText("预览按已保存的工作日日历判定（时区与节假日来自「配置」页）。"))
  })

  it("修改条款作废旧预览", async () => {
    preview.mockResolvedValue({ timezone: "UTC", points: [night] })
    const form = await openPreview()
    const span = "10-01 00:00 → 10-01 01:00"
    await text(span, form)
    await user.type(rows(form)[0].getByLabelText("名称"), "改")
    absent(form.queryByText(span))
  })

  it.each(["条款", "天数"])("修改%s后旧预览不能覆盖新结果", async field => {
    const old = deferNext(preview)
    preview.mockResolvedValue(empty)
    const form = await openPreview()
    if (field === "条款") change(rows(form)[0].getByLabelText("名称"), "新条款")
    else await user.click(form.getByRole("radio", { name: "3" }))
    await click(timeline, form)
    const result = "这段时间内没有任何时段命中，全部按基础价。"
    await text(result, form)
    await act(async () => field === "条款" ? old.resolve({ ...empty, points: [night] }) : old.reject(new Error("旧预览失败")))
    present(form.getByText(result))
    absent(form.queryByText("旧预览失败"))
  })

  it("预览失败展示原文，重试恢复", async () => {
    const message = "days must be between 1 and 31"
    preview.mockRejectedValueOnce(new Error(message))
    const form = await openPreview()
    await text("预览失败", form)
    present(form.getByText(message))
    preview.mockResolvedValue(empty)
    await click("重试", form)
    await text("这段时间内没有任何时段命中，全部按基础价。", form)
    absent(form.queryByText("预览失败"))
  })

  it("按选择的天数预览", async () => {
    preview.mockResolvedValue(empty)
    const form = await configured()
    await user.click(form.getByRole("radio", { name: "3" }))
    await click(timeline, form)
    await waitFor(() => expect(preview).toHaveBeenCalledWith(terms, 3))
  })
})

describe("关联表单 · 自动填写换目标", () => {
  const claude = "claude-sonnet-4-5"
  const source = { source: "models.dev", provider: "opencode", provider_name: "OpenCode Zen" }
  const quote = suggestion({
    ...source,
    model: "glm-5",
    image: false,
    input_price: 1,
    cache_read_price: 0.2,
    output_price: 3.2,
    currency: "USD",
  })

  async function pricing(row: Partial<ModelWithProvider>) {
    const form = await runDebounced(400, () => edit(row))
    const price = (name: "input_price" | "cache_read_price" | "output_price") => {
      const field = document.querySelector<HTMLInputElement>(`[role="dialog"] input[name="${name}"]`)
      if (!field) throw new Error(`表单没有 ${name}`)
      return field.value
    }
    const vision = () => form.getByRole("checkbox", { name: "视觉" })
    const switchToGlm = () => runDebounced(400, () => change(upstream(form), "glm-5"))
    return { form, price, vision, switchToGlm }
  }

  it("新目标覆盖旧价并撤回未提供的能力", async () => {
    metadata.mockImplementation(async (_, model) => model === claude ? {
      ...quote,
      model,
      tool_call: true,
      structured_output: true,
      image: true,
      input_price: 3,
      cache_read_price: 0.3,
      output_price: 15,
    } : { ...quote, tool_call: true })
    const { form, price, vision, switchToGlm } = await pricing({ ProviderModel: claude })
    const structured = () => form.getByRole("checkbox", { name: "结构化输出" })
    await waitFor(() => expect(price("output_price")).toBe("15"))
    expect(vision()).toBeChecked()
    expect(structured()).toBeChecked()
    await switchToGlm()
    await waitFor(() => expect(price("output_price")).toBe("3.2"))
    expect(price("input_price")).toBe("1")
    expect(price("cache_read_price")).toBe("0.2")
    expect(vision()).not.toBeChecked()
    expect(structured()).not.toBeChecked()
    absent(form.queryByText(/已有值，未覆盖/))
  }, 15000)

  it("跨币种保留库中原价并提示核对", async () => {
    metadata.mockImplementation(async (_, model) => model === "glm-5" ? quote : {
      ...noMatch,
      model,
      ...source,
    })
    const { form, price, vision, switchToGlm } = await pricing({ Image: true, InputPrice: 9, OutputPrice: 99 })
    expect(price("input_price")).toBe("9")
    expect(vision()).toBeChecked()
    await switchToGlm()
    await waitFor(() => expect(vision()).not.toBeChecked())
    expect(price("input_price")).toBe("9")
    expect(price("output_price")).toBe("99")
    expect(price("cache_read_price")).toBe("")
    present(form.getByText(/请先核对并手动清空原价，再选择币种/))
    absent(form.queryByText(/已有值，未覆盖/))
  }, 15000)
})

describe("关联表单 · 提供商模型候选", () => {
  const modelId = "gpt-4o-mini"
  const otherId = "claude-3"
  const options = () => screen.queryAllByRole("option").map(option => option.textContent)
  const option = (name: string) => screen.getByRole("option", { name })

  async function openCandidates() {
    vi.mocked(api.getProviderModels).mockResolvedValue([
      { id: modelId, object: "model", created: 0, owned_by: "prov-a" },
      { id: otherId, object: "model", created: 0, owned_by: "prov-a" },
    ])
    const form = await edit()
    const field = upstream(form)
    await user.click(field)
    await user.clear(field)
    change(field, "gpt")
    await waitFor(() => expect(options()).toEqual([modelId, otherId]))
    return { form, field }
  }

  it("鼠标选择候选后收起列表并写入字段", async () => {
    const { field } = await openCandidates()
    await user.click(option(modelId))
    expect(field).toHaveValue(modelId)
    expect(options()).toEqual([])
  })

  it("上下箭头移动高亮，Enter 选用当前候选并收起列表", async () => {
    const { field } = await openCandidates()
    expect(field).toHaveFocus()
    expect(field).not.toHaveAttribute("aria-activedescendant")
    await user.keyboard("{ArrowDown}")
    expect(field).toHaveAttribute("aria-activedescendant", option(modelId).id)
    await user.keyboard("{ArrowUp}")
    expect(field).toHaveAttribute("aria-activedescendant", option(otherId).id)
    await user.keyboard("{Enter}")
    expect(field).toHaveValue(otherId)
    expect(options()).toEqual([])
    expect(field).not.toHaveAttribute("aria-expanded", "true")
    expect(field).toHaveFocus()
  })

  it("高亮跟随排序：输入变化后列表重排，高亮落在排名靠前的候选中", async () => {
    const { field } = await openCandidates()
    expect(options()).toEqual([modelId, otherId])
    await user.keyboard("{ArrowUp}")
    expect(field).toHaveAttribute("aria-activedescendant", option(otherId).id)
    change(field, "claude")
    expect(options()).toEqual([otherId, modelId])
    expect(field).not.toHaveAttribute("aria-activedescendant")
    await user.keyboard("{ArrowDown}{Enter}")
    expect(field).toHaveValue(otherId)
  })

  it("Esc 先收起候选列表并保留输入，焦点不离开输入框", async () => {
    const { field } = await openCandidates()
    await user.keyboard("{Escape}")
    expect(options()).toEqual([])
    expect(field).toHaveValue("gpt")
    expect(field).toHaveFocus()
    expect(screen.getByRole("dialog")).toBeInTheDocument()
  })

  it("焦点离开输入框时收起候选列表", async () => {
    const { form, field } = await openCandidates()
    const weight = form.getByRole("spinbutton", { name: "权重 (必须大于0)" })
    await user.click(weight)
    expect(options()).toEqual([])
    expect(field).toHaveAttribute("aria-expanded", "false")
    await waitFor(() => expect(weight).toHaveFocus())
  })

  it("失焦收起列表且不清空已输入的模型名", async () => {
    vi.mocked(api.getProviderModels).mockResolvedValue([])
    const form = await edit()
    const field = upstream(form)
    const weight = form.getByRole("spinbutton", { name: "权重 (必须大于0)" })
    await user.clear(field)
    change(field, "gpt-4o")
    await user.click(weight)
    expect(field).toHaveValue("gpt-4o")
    expect(options()).toEqual([])
    await click("更新", form)
    await waitFor(() => expect(update).toHaveBeenCalledWith(101, expect.objectContaining({ provider_name: "gpt-4o" })))
  })

  it("失焦收起由 blur 立即触发，不依赖定时器", async () => {
    const { field } = await openCandidates()
    vi.useFakeTimers()
    try {
      fireEvent.blur(field)
      expect(options()).toEqual([])
    } finally {
      vi.useRealTimers()
    }
  })

  it("重新聚焦输入框时恢复候选列表并按当前输入排序", async () => {
    const { form, field } = await openCandidates()
    await user.keyboard("{Escape}")
    expect(options()).toEqual([])
    await user.click(form.getByRole("spinbutton", { name: "权重 (必须大于0)" }))
    await user.click(field)
    expect(options()).toEqual([modelId, otherId])
  })

  it("刷新按钮有可访问名称，点击后重新读取模型列表", async () => {
    vi.mocked(api.getProviderModels).mockResolvedValue([])
    const form = await edit()
    const refresh = form.getByRole("button", { name: "刷新模型列表" })
    await user.click(refresh)
    await waitFor(() => expect(api.getProviderModels).toHaveBeenCalledTimes(2))
    expect(refresh).toHaveAccessibleName("刷新模型列表")
  })

  it.each([
    ["en-US", "Refresh model list"],
    ["zh-TW", "重新整理模型列表"],
  ] as const)("刷新按钮按当前语言命名（%s）", async (locale, name) => {
    vi.mocked(api.getProviderModels).mockResolvedValue([])
    const form = await edit()
    await act(async () => { await i18n.changeLanguage(locale) })
    expect(form.getByRole("button", { name })).toBeVisible()
  })

  it("保存期间锁定表单编辑，失败后恢复且草稿仍可修改", async () => {
    const pending = deferNext(update)
    const form = await edit()
    const field = upstream(form)
    const weight = form.getByRole("spinbutton", { name: "权重 (必须大于0)" })
    await user.click(button("更新", form))
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1))
    expect(field).toBeDisabled()
    expect(weight).toBeDisabled()
    await act(async () => pending.reject(new Error("保存被拒绝")))
    expect(field).toBeEnabled()
    expect(weight).toBeEnabled()
    change(field, "retry-model")
    expect(field).toHaveValue("retry-model")
  })

  it("保存期间仍可关闭，保存回执不关闭新会话", async () => {
    const pending = deferNext(update)
    const form = await edit()
    await user.click(button("更新", form))
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1))
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "编辑" })) })
    const next = await dialog()
    expect(upstream(next)).toBeEnabled()
    await act(async () => pending.resolve(association()))
    expect(upstream(next)).toBeEnabled()
    expect(screen.getByRole("dialog")).toBeInTheDocument()
  })
})

it.each([undefined, true])("备用关联 Backup=%s 回填", async backup => {
  const form = await edit(backup ? { Backup: true } : undefined)
  const box = form.getByRole("checkbox", { name: "备用关联" })
  if (backup) expect(box).toBeChecked()
  else expect(box).not.toBeChecked()
})
