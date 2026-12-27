import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { useState } from "react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { apiRequest, createModel, updateModel, type Model, type ModelDiscovery } from "@/lib/api"
import { ModelFormDialog } from "@/routes/model-providers/model-dialogs"
import {
  createModelEditSchema,
  emptyModelForm,
  useModelEditor,
} from "@/routes/model-providers/use-model-editor"

vi.mock("@/lib/api", () => ({
  apiRequest: vi.fn(),
  createModel: vi.fn(),
  updateModel: vi.fn(),
}))

const mocked = {
  apiRequest: vi.mocked(apiRequest),
  createModel: vi.mocked(createModel),
  updateModel: vi.mocked(updateModel),
}

function model(overrides: Partial<Model> = {}): Model {
  return {
    ID: 1,
    Name: "gpt-test",
    Remark: "内部备注",
    MaxRetry: 10,
    TimeOut: 60,
    Strategy: "lottery",
    Breaker: false,
    PreferDirect: true,
    ...overrides,
  }
}

function Harness({ initialModel = null }: { initialModel?: Model | null }) {
  const [modelValue, setModelValue] = useState<Model | null>(initialModel)
  const editor = useModelEditor({
    onUpdated: setModelValue,
    onCreated: setModelValue,
  })

  return (
    <>
      <button
        type="button"
        onClick={() => (modelValue ? editor.openEdit(modelValue) : editor.openCreate())}
      >
        {modelValue ? "编辑模型" : "添加模型"}
      </button>
      <ModelFormDialog
        open={editor.open}
        editingModel={editor.editingModel}
        saving={editor.saving}
        onClose={editor.close}
        onSubmit={(values, configure) =>
          editor.submit(values, configure ? vi.fn() : undefined)
        }
      />
    </>
  )
}

async function openDialog(initialModel: Model | null = null) {
  const user = userEvent.setup()
  render(<Harness initialModel={initialModel} />)
  await user.click(
    screen.getByRole("button", { name: initialModel ? "编辑模型" : "添加模型" }),
  )
  const dialog = await screen.findByRole("dialog")
  return { user, dialog }
}

// Validation depends on submitted values, not intermediate keystrokes. Keep
// real clicks for the comboboxes, disclosure, submit and focus assertions.
function setField(dialog: HTMLElement, label: string, value: string) {
  fireEvent.change(within(dialog).getByLabelText(label), { target: { value } })
}

async function advance(ms: number) {
  await act(async () => { await vi.advanceTimersByTimeAsync(ms) })
}

async function preview(dialog: HTMLElement, name: string) {
  vi.useFakeTimers()
  setField(dialog, "名称", name)
  await advance(400)
}

afterEach(() => { vi.useRealTimers() })

async function expandDiscovery(user: ReturnType<typeof userEvent.setup>, dialog: HTMLElement) {
  const trigger = within(dialog).getByRole("button", { name: /公开元数据/ })
  expect(trigger).toHaveAttribute("aria-expanded", "false")
  await user.click(trigger)
  expect(trigger).toHaveAttribute("aria-expanded", "true")
}

async function choose(
  user: ReturnType<typeof userEvent.setup>,
  dialog: HTMLElement,
  label: string,
  option: string,
) {
  await user.click(within(dialog).getByRole("combobox", { name: label }))
  await user.click(await screen.findByRole("option", { name: option }))
}

beforeEach(async () => {
  vi.clearAllMocks()
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("模型表单 · 公开元数据", () => {
  it("默认折叠；展开后说明只公开元数据，不公开备注与采购价", async () => {
    const { user, dialog } = await openDialog()

    expect(within(dialog).getByRole("button", { name: /公开元数据/ })).toHaveAttribute(
      "aria-expanded",
      "false",
    )
    expect(within(dialog).queryByLabelText("显示名称")).not.toBeInTheDocument()

    await expandDiscovery(user, dialog)

    expect(within(dialog).getByText(/内部备注和采购成本不会公开/)).toBeVisible()
    expect(within(dialog).getByText(/留空表示不公开报价；填写 0 表示明确免费/)).toBeVisible()
    expect(within(dialog).getByLabelText("显示名称")).toBeVisible()
    expect(within(dialog).getByLabelText("输入价格")).toBeVisible()
  })

  it("编辑未修改时回填原值，提交省略 discovery 以保留旧值", async () => {
    const discovery: ModelDiscovery = {
      display_name: "Public",
      description: "Public description",
      context_limit: 64000,
      output_limit: 8192,
      reasoning: true,
      supports_pdf_input: true,
      input_price: 0,
      output_price: 15.5,
      cache_read_price: 0,
      reasoning_efforts: ["low", "high"],
      default_reasoning_effort: "high",
    }
    mocked.updateModel.mockResolvedValue(model({ discovery }))
    const { user, dialog } = await openDialog(model({ discovery }))

    await expandDiscovery(user, dialog)

    expect(within(dialog).getByLabelText("显示名称")).toHaveValue("Public")
    expect(within(dialog).getByLabelText("公开说明")).toHaveValue("Public description")
    expect(within(dialog).getByLabelText("上下文上限")).toHaveValue("64000")
    expect(within(dialog).getByLabelText("输出上限")).toHaveValue("8192")
    expect(within(dialog).getByLabelText("输入价格")).toHaveValue("0")
    expect(within(dialog).getByLabelText("输出价格")).toHaveValue("15.5")
    expect(within(dialog).getByLabelText("缓存读取价格")).toHaveValue("0")
    expect(within(dialog).getByRole("combobox", { name: "推理能力" })).toHaveTextContent("明确支持")
    expect(within(dialog).getByRole("combobox", { name: "PDF 输入" })).toHaveTextContent("明确支持")
    expect(within(dialog).getByRole("combobox", { name: "默认推理等级" })).toHaveTextContent("high")
    expect(within(dialog).getByRole("button", { name: "low" })).toHaveAttribute("aria-pressed", "true")
    expect(within(dialog).getByRole("button", { name: "high" })).toHaveAttribute("aria-pressed", "true")

    await user.click(within(dialog).getByRole("button", { name: "更新" }))

    await waitFor(() => expect(mocked.updateModel).toHaveBeenCalledTimes(1))
    const [id, payload] = mocked.updateModel.mock.calls[0]
    expect(id).toBe(1)
    expect(payload).not.toHaveProperty("discovery")
  })

  it("清空全部公开元数据提交 {}，重新编辑时正确回填为空", async () => {
    const discovery: ModelDiscovery = {
      display_name: "Old",
      input_price: 0,
      reasoning: false,
    }
    mocked.updateModel.mockResolvedValue(model({ discovery: {} }))
    const { user, dialog } = await openDialog(model({ discovery }))

    await expandDiscovery(user, dialog)
    await user.clear(within(dialog).getByLabelText("显示名称"))
    await user.clear(within(dialog).getByLabelText("输入价格"))
    await choose(user, dialog, "推理能力", "自动识别")
    await user.click(within(dialog).getByRole("button", { name: "更新" }))

    await waitFor(() => expect(mocked.updateModel).toHaveBeenCalledTimes(1))
    const [, payload] = mocked.updateModel.mock.calls[0]
    expect(payload).toHaveProperty("discovery")
    expect(payload.discovery).toEqual({})

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
    await user.click(screen.getByRole("button", { name: "编辑模型" }))
    const reopened = await screen.findByRole("dialog")
    await expandDiscovery(user, reopened)

    expect(within(reopened).getByLabelText("显示名称")).toHaveValue("")
    expect(within(reopened).getByLabelText("输入价格")).toHaveValue("")
    expect(within(reopened).getByRole("combobox", { name: "推理能力" })).toHaveTextContent("自动识别")
  })

  it("创建时保留显式 false 与 0，reasoning=false 不发送推理等级", async () => {
    mocked.createModel.mockResolvedValue(model({ ID: 2, Name: "gpt-new" }))
    const { user, dialog } = await openDialog()

    setField(dialog, "名称", "gpt-new")
    await expandDiscovery(user, dialog)
    await user.click(within(dialog).getByRole("button", { name: "high" }))
    expect(within(dialog).getByRole("combobox", { name: "推理能力" })).toHaveTextContent("明确支持")
    await choose(user, dialog, "默认推理等级", "high")
    await choose(user, dialog, "推理能力", "明确不支持")
    expect(within(dialog).getByRole("button", { name: "high" })).toBeDisabled()
    expect(within(dialog).getByRole("button", { name: "high" })).toHaveAttribute("aria-pressed", "false")
    await choose(user, dialog, "PDF 输入", "明确不支持")
    setField(dialog, "输入价格", "0")
    setField(dialog, "输出价格", "0")
    setField(dialog, "缓存读取价格", "0")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    await waitFor(() => expect(mocked.createModel).toHaveBeenCalledTimes(1))
    const [payload] = mocked.createModel.mock.calls[0]
    expect(payload.discovery).toEqual({
      reasoning: false,
      supports_pdf_input: false,
      input_price: 0,
      output_price: 0,
      cache_read_price: 0,
    })
    expect(payload.discovery).not.toHaveProperty("reasoning_efforts")
    expect(payload.discovery).not.toHaveProperty("default_reasoning_effort")
  })

  it("非法数值与默认等级不在已选等级内时本地拦截，修正后才提交", async () => {
    mocked.createModel.mockResolvedValue(model({ ID: 2, Name: "gpt-new" }))
    const { user, dialog } = await openDialog()

    setField(dialog, "名称", "gpt-new")
    await expandDiscovery(user, dialog)
    setField(dialog, "上下文上限", "0")
    setField(dialog, "输入价格", "1000000.01")
    await choose(user, dialog, "默认推理等级", "high")
    await user.click(within(dialog).getByRole("button", { name: "low" }))
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    expect(mocked.createModel).not.toHaveBeenCalled()
    expect(
      await within(dialog).findByText(/上下文上限应为 1 到 100000000 之间的整数/),
    ).toBeVisible()
    expect(within(dialog).getByText(/对外报价应在 0 到 1000000 之间/)).toBeVisible()
    expect(within(dialog).getByText("默认推理等级必须包含在已选推理等级中")).toBeVisible()

    setField(dialog, "上下文上限", "100000000")
    setField(dialog, "输入价格", "0")
    await choose(user, dialog, "默认推理等级", "low")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    await waitFor(() => expect(mocked.createModel).toHaveBeenCalledTimes(1))
    expect(mocked.createModel.mock.calls[0][0].discovery).toEqual({
      context_limit: 100000000,
      input_price: 0,
      reasoning: true,
      reasoning_efforts: ["low"],
      default_reasoning_effort: "low",
    })
  })

  it("公开元数据已折叠时校验失败会自动展开并显示错误", async () => {
    const { user, dialog } = await openDialog()

    await user.type(within(dialog).getByLabelText("名称"), "gpt-new")
    await expandDiscovery(user, dialog)
    await user.type(within(dialog).getByLabelText("上下文上限"), "0")
    const trigger = within(dialog).getByRole("button", { name: /公开元数据/ })
    await user.click(trigger)
    expect(trigger).toHaveAttribute("aria-expanded", "false")
    expect(within(dialog).queryByText(/上下文上限应为 1 到 100000000/)).not.toBeInTheDocument()

    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    expect(mocked.createModel).not.toHaveBeenCalled()
    await waitFor(() => expect(trigger).toHaveAttribute("aria-expanded", "true"))
    expect(await within(dialog).findByText(/上下文上限应为 1 到 100000000/)).toBeVisible()
  })

  it("编辑极小价格按完整十进制回填并原值保存", async () => {
    const discovery: ModelDiscovery = { input_price: 0.0000001 }
    mocked.updateModel.mockResolvedValue(model({ discovery }))
    const { user, dialog } = await openDialog(model({ discovery }))

    await expandDiscovery(user, dialog)
    expect(within(dialog).getByLabelText("输入价格")).toHaveValue("0.0000001")
    await user.type(within(dialog).getByLabelText("显示名称"), "Tiny")
    await user.click(within(dialog).getByRole("button", { name: "更新" }))

    await waitFor(() => expect(mocked.updateModel).toHaveBeenCalledTimes(1))
    expect(mocked.updateModel.mock.calls[0][1].discovery).toEqual({
      display_name: "Tiny",
      input_price: 0.0000001,
    })
  })

  it("创建时接受科学计数法输入的合法极小价格", async () => {
    mocked.createModel.mockResolvedValue(model({ ID: 2, Name: "gpt-new" }))
    const { user, dialog } = await openDialog()

    await user.type(within(dialog).getByLabelText("名称"), "gpt-new")
    await expandDiscovery(user, dialog)
    await user.type(within(dialog).getByLabelText("输入价格"), "1e-7")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    await waitFor(() => expect(mocked.createModel).toHaveBeenCalledTimes(1))
    expect(mocked.createModel.mock.calls[0][0].discovery).toEqual({ input_price: 1e-7 })
  })

  it("只填默认推理等级而不选等级时本地拦截", async () => {
    const { user, dialog } = await openDialog()

    await user.type(within(dialog).getByLabelText("名称"), "gpt-new")
    await expandDiscovery(user, dialog)
    await choose(user, dialog, "默认推理等级", "high")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    expect(mocked.createModel).not.toHaveBeenCalled()
    expect(
      await within(dialog).findByText("请先选择可选推理等级，再设置默认推理等级"),
    ).toBeVisible()
  })

  it("按名称防抖预览公开元数据与来源，不写入手填字段也不保存", async () => {
    mocked.apiRequest.mockResolvedValue({
      matched: true,
      source: "official",
      model: "claude-opus-4-6",
      context_limit: 200000,
      output_limit: 32000,
      reasoning: true,
      supports_pdf_input: true,
      reasoning_efforts: ["low", "medium", "high", "max"],
      default_reasoning_effort: "high",
    })
    mocked.createModel.mockResolvedValue(model({ ID: 2, Name: "claude-opus-4-6" }))
    const { user, dialog } = await openDialog()

    vi.useFakeTimers()
    setField(dialog, "名称", "claude-opus")
    await advance(399)
    setField(dialog, "名称", "claude-opus-4-6")
    await advance(399)
    expect(mocked.apiRequest).not.toHaveBeenCalled()
    await advance(1)
    vi.useRealTimers()
    expect(mocked.apiRequest).toHaveBeenCalledTimes(1)
    expect(within(dialog).getByText(/来源：official · 模型 claude-opus-4-6/)).toBeVisible()
    expect(within(dialog).getByText(/上下文上限：200000/)).toBeVisible()
    expect(within(dialog).queryByText(/PDF 输入：不支持/)).not.toBeInTheDocument()
    expect(within(dialog).getByText(/可选推理等级：low \/ medium \/ high \/ max/)).toBeVisible()
    expect(mocked.apiRequest).toHaveBeenCalledWith(
      "/model-meta/resolve",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ name: "claude-opus-4-6" }),
      }),
    )

    await expandDiscovery(user, dialog)
    expect(within(dialog).getByLabelText("上下文上限")).toHaveValue("")
    expect(within(dialog).getByLabelText("上下文上限")).toHaveAttribute(
      "placeholder",
      "自动识别：200000",
    )
    const levels = within(within(dialog).getByRole("toolbar", { name: "可选推理等级" }))
    expect(levels.getAllByRole("button")).toHaveLength(4)
    for (const name of ["low", "medium", "high", "max"]) {
      expect(levels.getByRole("button", { name, pressed: false })).toBeVisible()
    }
    const defaultLevel = within(dialog).getByRole("combobox", { name: "默认推理等级" })
    expect(defaultLevel).toHaveTextContent("自动")
    await user.click(defaultLevel)
    expect(await screen.findByRole("option", { name: "high" })).toBeVisible()
    expect(screen.queryByRole("option", { name: "none" })).not.toBeInTheDocument()
    expect(screen.queryByRole("option", { name: "xhigh" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("option", { name: "自动" }))

    await user.click(within(dialog).getByRole("button", { name: "显示全部等级" }))
    expect(levels.getByRole("button", { name: "none" })).toBeVisible()
    expect(levels.getByRole("button", { name: "xhigh" })).toBeVisible()
    await user.click(within(dialog).getByRole("button", { name: "仅显示推荐等级" }))
    expect(levels.queryByRole("button", { name: "none" })).not.toBeInTheDocument()

    await user.click(within(dialog).getByRole("button", { name: "创建" }))
    await waitFor(() => expect(mocked.createModel).toHaveBeenCalledTimes(1))
    expect(mocked.createModel.mock.calls[0][0].discovery).toBeUndefined()
  })

  it("自定义显示全部等级后，已手动选择但非推荐等级的项保持可见并可提交", async () => {
    mocked.apiRequest.mockResolvedValue({
      matched: true,
      source: "official",
      model: "gpt-6.3-astra",
      reasoning: true,
      reasoning_efforts: ["low", "medium", "high", "xhigh"],
      default_reasoning_effort: "medium",
    })
    mocked.createModel.mockResolvedValue(model({ ID: 2, Name: "gpt-6.3-astra" }))
    const { user, dialog } = await openDialog()

    await preview(dialog, "gpt-6.3-astra")
    vi.useRealTimers()
    expect(within(dialog).getByText(/可选推理等级：low \/ medium \/ high \/ xhigh/)).toBeVisible()
    await expandDiscovery(user, dialog)
    expect(within(dialog).queryByRole("button", { name: "max" })).not.toBeInTheDocument()

    await user.click(within(dialog).getByRole("button", { name: "显示全部等级" }))
    await user.click(within(dialog).getByRole("button", { name: "max" }))
    expect(within(dialog).getByRole("button", { name: "max" })).toHaveAttribute(
      "aria-pressed",
      "true",
    )

    await user.click(within(dialog).getByRole("button", { name: "仅显示推荐等级" }))
    expect(within(dialog).getByRole("button", { name: "max" })).toBeVisible()
    expect(within(dialog).getByRole("button", { name: "max" })).toHaveAttribute(
      "aria-pressed",
      "true",
    )
    expect(within(dialog).getByRole("button", { name: "low" })).toBeVisible()

    await user.click(within(dialog).getByRole("combobox", { name: "默认推理等级" }))
    expect(await screen.findByRole("option", { name: "max" })).toBeVisible()
    expect(screen.queryByRole("option", { name: "minimal" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("option", { name: "自动" }))

    await user.click(within(dialog).getByRole("button", { name: "创建" }))
    await waitFor(() => expect(mocked.createModel).toHaveBeenCalledTimes(1))
    expect(mocked.createModel.mock.calls[0][0].discovery).toEqual({
      reasoning: true,
      reasoning_efforts: ["max"],
    })
  })

  it("换名称时旧响应不串值，手工填写保持并可提交覆盖值", async () => {
    const resolvers: Array<(value: unknown) => void> = []
    mocked.apiRequest.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvers.push(resolve)
        }),
    )
    mocked.createModel.mockResolvedValue(model({ ID: 2, Name: "second-model" }))
    const { user, dialog } = await openDialog()

    await expandDiscovery(user, dialog)
    await preview(dialog, "first-model")
    await act(async () => resolvers[0]({ matched: true, model: "first-model", source: "models.dev", context_limit: 111111 }))
    expect(within(dialog).getByText(/上下文上限：111111/)).toBeVisible()
    setField(dialog, "上下文上限", "64000")
    setField(dialog, "名称", "stale-model")
    expect(within(dialog).queryByText(/上下文上限：111111/)).not.toBeInTheDocument()
    await advance(400)
    setField(dialog, "名称", "second-model")
    await advance(400)
    expect(resolvers).toHaveLength(3)
    vi.useRealTimers()
    resolvers[2]({
      matched: true,
      source: "models.dev",
      model: "second-model",
      context_limit: 222222,
    })
    expect(await within(dialog).findByText(/上下文上限：222222/)).toBeVisible()
    expect(within(dialog).getByLabelText("上下文上限")).toHaveValue("64000")

    await act(async () => resolvers[1]({ matched: true, model: "stale-model", source: "models.dev", context_limit: 999999 }))
    expect(within(dialog).queryByText(/上下文上限：999999/)).not.toBeInTheDocument()
    expect(within(dialog).getByText(/上下文上限：222222/)).toBeVisible()

    await user.click(within(dialog).getByRole("button", { name: "创建" }))
    await waitFor(() => expect(mocked.createModel).toHaveBeenCalledTimes(1))
    expect(mocked.createModel.mock.calls[0][0].discovery).toEqual({ context_limit: 64000 })
  })

  it("未识别模型仍可直接创建，目录明确 false 时保留限制提示", async () => {
    mocked.apiRequest
      .mockResolvedValueOnce({ matched: false, reason: "no_model_match" })
      .mockResolvedValueOnce({
        matched: true,
        source: "models.dev",
        model: "restricted-model",
        reasoning: false,
        reasoning_efforts: ["low"],
      })
    mocked.createModel.mockResolvedValue(model({ ID: 2, Name: "unknown-model" }))
    const { user, dialog } = await openDialog()

    const nameInput = within(dialog).getByLabelText("名称")
    await user.type(nameInput, "unknown-model")
    expect(
      await within(dialog).findByText(/未找到该模型的公开目录参考/, {}, { timeout: 1500 }),
    ).toBeVisible()
    await user.click(within(dialog).getByRole("button", { name: "创建" }))
    await waitFor(() => expect(mocked.createModel).toHaveBeenCalledTimes(1))
    expect(mocked.createModel.mock.calls[0][0].name).toBe("unknown-model")

    await user.click(screen.getByRole("button", { name: "编辑模型" }))
    const reopened = await screen.findByRole("dialog")
    const reopenedName = within(reopened).getByLabelText("名称")
    await user.clear(reopenedName)
    await user.type(reopenedName, "restricted-model")
    expect(
      await within(reopened).findByText(/推理能力：不支持/, {}, { timeout: 1500 }),
    ).toBeVisible()
    expect(within(reopened).queryByText(/可选推理等级：/)).not.toBeInTheDocument()
  })

  it("未命中可靠等级时保留全部手填等级且不显示自定义切换", async () => {
    mocked.apiRequest.mockResolvedValue({ matched: false, reason: "no_model_match" })
    const { user, dialog } = await openDialog()

    await user.type(within(dialog).getByLabelText("名称"), "custom-model")
    expect(
      await within(dialog).findByText(/未找到该模型的公开目录参考/, {}, { timeout: 1500 }),
    ).toBeVisible()
    await expandDiscovery(user, dialog)

    for (const level of ["none", "minimal", "low", "medium", "high", "xhigh", "max"]) {
      expect(within(dialog).getByRole("button", { name: level })).toBeVisible()
    }
    expect(
      within(dialog).queryByRole("button", { name: "显示全部等级" }),
    ).not.toBeInTheDocument()
  })

  it("catalog_unavailable 自动有限重试，目录就绪后展示结果", async () => {
    mocked.apiRequest
      .mockResolvedValueOnce({ matched: false, reason: "catalog_unavailable" })
      .mockResolvedValueOnce({
        matched: true,
        source: "models.dev",
        model: "retry-model",
        context_limit: 12345,
      })
    const { dialog } = await openDialog()
    await preview(dialog, "retry-model")
    await advance(799)
    expect(mocked.apiRequest).toHaveBeenCalledTimes(1)
    await advance(1)
    expect(within(dialog).getByText(/上下文上限：12345/)).toBeVisible()
    expect(mocked.apiRequest).toHaveBeenCalledTimes(2)
    expect(mocked.apiRequest).toHaveBeenNthCalledWith(
      2,
      "/model-meta/resolve",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ name: "retry-model" }),
      }),
    )
  })

  it("preparing:true 保留部分结果并在延迟后重试补全", async () => {
    let resolveRetry: (value: unknown) => void = () => {}
    mocked.apiRequest
      .mockResolvedValueOnce({
        matched: true,
        source: "models.dev",
        model: "partial-model",
        context_limit: 111,
        preparing: true,
      })
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveRetry = resolve
          }),
      )
    const { dialog } = await openDialog()
    await preview(dialog, "partial-model")
    expect(within(dialog).getByText(/上下文上限：111/)).toBeVisible()
    await advance(800)
    expect(mocked.apiRequest).toHaveBeenCalledTimes(2)
    vi.useRealTimers()
    // 第二次请求尚未返回时，部分结果继续显示且不退回 loading。
    expect(within(dialog).getByText(/上下文上限：111/)).toBeVisible()
    expect(within(dialog).queryByText(/正在识别公开元数据/)).not.toBeInTheDocument()

    resolveRetry({
      matched: true,
      source: "models.dev",
      model: "partial-model",
      context_limit: 111,
      output_limit: 222,
    })
    expect(await within(dialog).findByText(/输出上限：222/)).toBeVisible()
    expect(within(dialog).getByText(/上下文上限：111/)).toBeVisible()
    expect(mocked.apiRequest).toHaveBeenCalledTimes(2)
  })

  it("目录就绪后发现冲突，撤下先前的部分结果", async () => {
    mocked.apiRequest
      .mockResolvedValueOnce({ matched: true, preparing: true, context_limit: 111, model: "partial-model", source: "models.dev" })
      .mockResolvedValueOnce({ matched: false, reason: "conflict" })
    const { dialog } = await openDialog()
    await preview(dialog, "partial-model")
    expect(within(dialog).getByText(/上下文上限：111/)).toBeVisible()
    await advance(800)
    expect(within(dialog).getByText(/公开目录存在冲突/)).toBeVisible()
    expect(within(dialog).queryByText(/上下文上限：111/)).not.toBeInTheDocument()
  })

  it("catalog_unavailable 有限次重试后停止", async () => {
    mocked.apiRequest.mockResolvedValue({ matched: false, reason: "catalog_unavailable" })
    const { dialog } = await openDialog()
    await preview(dialog, "never-ready")
    expect(within(dialog).getByText(/公开目录尚未就绪/)).toBeVisible()
    await advance(1600)
    expect(mocked.apiRequest).toHaveBeenCalledTimes(3)
    await advance(800)
    expect(mocked.apiRequest).toHaveBeenCalledTimes(3)
  })

  it("切换模型名称时取消旧的重试定时器", async () => {
    mocked.apiRequest.mockImplementation((_url, init) => {
      const body = (init as { body?: string } | undefined)?.body
      const name = body ? (JSON.parse(body) as { name: string }).name : ""
      if (name === "first-retry") {
        return Promise.resolve({ matched: false, reason: "catalog_unavailable" })
      }
      return Promise.resolve({
        matched: true,
        source: "models.dev",
        model: "second-model",
        context_limit: 222,
      })
    })
    const { dialog } = await openDialog()
    await preview(dialog, "first-retry")
    expect(mocked.apiRequest).toHaveBeenCalledTimes(1)
    setField(dialog, "名称", "second-model")
    await advance(400)
    expect(within(dialog).getByText(/上下文上限：222/)).toBeVisible()
    await advance(800)
    expect(mocked.apiRequest.mock.calls.map(([, init]) => init?.body)).toEqual([
      JSON.stringify({ name: "first-retry" }), JSON.stringify({ name: "second-model" }),
    ])
  })

  it("已废弃模型显示废弃状态，不混同为未找到", async () => {
    mocked.apiRequest.mockResolvedValue({ matched: false, reason: "deprecated_model" })
    const { user, dialog } = await openDialog()

    await user.type(within(dialog).getByLabelText("名称"), "deprecated-model")
    expect(
      await within(dialog).findByText(/已标记为废弃/, {}, { timeout: 1500 }),
    ).toBeVisible()
    expect(
      within(dialog).queryByText(/未找到该模型的公开目录参考/),
    ).not.toBeInTheDocument()
  })

  it("匹配成功但无公开字段时显示独立提示", async () => {
    mocked.apiRequest.mockResolvedValue({
      matched: true,
      source: "models.dev",
      model: "empty-model",
    })
    const { user, dialog } = await openDialog()

    await user.type(within(dialog).getByLabelText("名称"), "empty-model")
    expect(
      await within(dialog).findByText(/没有可展示的公开字段/, {}, { timeout: 1500 }),
    ).toBeVisible()
    expect(
      within(dialog).queryByText(/未找到该模型的公开目录参考/),
    ).not.toBeInTheDocument()
  })

  it("废弃、匹配无字段与未命中三类文案已同步三语", async () => {
    const i18n = (await import("@/i18n")).default
    const cases = [
      {
        language: "zh-CN",
        deprecated: "已标记为废弃",
        noFields: "没有可展示的公开字段",
        notFound: "未找到该模型的公开目录参考",
      },
      {
        language: "zh-TW",
        deprecated: "已標記為廢棄",
        noFields: "沒有可展示的公開欄位",
        notFound: "未找到該模型的公開目錄參考",
      },
      {
        language: "en-US",
        deprecated: "deprecated",
        noFields: "no public fields",
        notFound: "No public catalog reference",
      },
    ]

    for (const item of cases) {
      await i18n.changeLanguage(item.language)
      const t = i18n.getFixedT(item.language, "models")
      expect(t("model_form.discovery.auto.deprecated")).toContain(item.deprecated)
      expect(t("model_form.discovery.auto.matched_no_fields")).toContain(item.noFields)
      expect(t("model_form.discovery.auto.not_found")).toContain(item.notFound)
    }
  })

  it("校验错误消息按当前语言生成三语版本", async () => {
    const i18n = (await import("@/i18n")).default
    const cases = [
      {
        language: "zh-CN",
        context: "上下文上限应为 1 到 100000000 之间的整数，留空表示自动识别",
        price: "对外报价应在 0 到 1000000 之间（USD / 百万 token），留空表示不公开",
        defaultEffort: "请先选择可选推理等级，再设置默认推理等级",
      },
      {
        language: "zh-TW",
        context: "上下文上限應為 1 到 100000000 之間的整數，留空表示自動辨識",
        price: "對外報價應在 0 到 1000000 之間（USD / 百萬 token），留空表示不公開",
        defaultEffort: "請先選擇可選推理等級，再設定預設推理等級",
      },
      {
        language: "en-US",
        context: "Context limit must be an integer from 1 to 100000000; leave blank for auto-detection",
        price:
          "Public quotes must be between 0 and 1000000 (USD / million tokens); leave blank to publish no quote",
        defaultEffort: "Select available reasoning efforts before setting a default reasoning effort",
      },
    ]

    for (const item of cases) {
      await i18n.changeLanguage(item.language)
      const schema = createModelEditSchema(i18n.getFixedT(item.language, "models"))
      const result = schema.safeParse({
        ...emptyModelForm,
        name: "gpt-new",
        discovery: {
          ...emptyModelForm.discovery,
          context_limit: "0",
          input_price: "-1",
          default_reasoning_effort: "high",
        },
      })

      expect(result.success).toBe(false)
      const messages = result.error?.issues.map((issue) => issue.message) ?? []
      expect(messages).toContain(item.context)
      expect(messages).toContain(item.price)
      expect(messages).toContain(item.defaultEffort)
    }
  })
})
