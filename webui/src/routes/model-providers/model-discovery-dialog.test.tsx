import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { useState } from "react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { apiRequest, createModel, updateModel, type Model, type ModelDiscovery } from "@/lib/api"
import { ModelFormDialog } from "@/routes/model-providers/model-dialogs"
import { createModelEditSchema, emptyModelForm, useModelEditor } from "@/routes/model-providers/use-model-editor"

vi.mock("@/lib/api", () => ({
  apiRequest: vi.fn(),
  createModel: vi.fn(),
  updateModel: vi.fn(),
}))

const request = vi.mocked(apiRequest)
const create = vi.mocked(createModel)
const update = vi.mocked(updateModel)
const model: Model = {
  ID: 1,
  Name: "gpt-test",
  Remark: "内部备注",
  MaxRetry: 10,
  TimeOut: 60,
  Strategy: "lottery",
  Breaker: false,
  PreferDirect: true,
}

function Harness({ initial }: { initial: Model | null }) {
  const [value, setValue] = useState(initial)
  const editor = useModelEditor({ onUpdated: setValue, onCreated: setValue })
  return (
    <>
      <button type="button" onClick={() => (value ? editor.openEdit(value) : editor.openCreate())}>
        {value ? "编辑模型" : "添加模型"}
      </button>
      <ModelFormDialog
        open={editor.open}
        editingModel={editor.editingModel}
        saving={editor.saving}
        onClose={editor.close}
        onSubmit={(values, configure) => editor.submit(values, configure ? vi.fn() : undefined)}
      />
    </>
  )
}

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
}

async function openDialog(initial: Model | null = null) {
  const user = userEvent.setup()
  render(<Harness initial={initial} />)

  async function open(name: string) {
    await user.click(screen.getByRole("button", { name }))
    const dialog = within(await screen.findByRole("dialog"))
    const field = dialog.getByLabelText
    const button = (name: string | RegExp) => dialog.getByRole("button", { name })
    const combo = (name: string) => dialog.getByRole("combobox", { name })
    const click = (name: string) => user.click(button(name))
    const change = (label: string, value: string) => fireEvent.change(field(label), { target: { value } })

    async function expand() {
      const trigger = button(/公开元数据/)
      expect(trigger).toHaveAttribute("aria-expanded", "false")
      await user.click(trigger)
      expect(trigger).toHaveAttribute("aria-expanded", "true")
      return trigger
    }

    async function choose(label: string, option: string) {
      await user.click(combo(label))
      await user.click(await screen.findByRole("option", { name: option }))
    }

    async function preview(name: string) {
      vi.useFakeTimers()
      change("名称", name)
      await advance(400)
    }

    async function submitCreate() {
      await click("创建")
      await waitFor(() => expect(create).toHaveBeenCalledTimes(1))
      return create.mock.calls[0][0]
    }

    async function submitUpdate() {
      await click("更新")
      await waitFor(() => expect(update).toHaveBeenCalledTimes(1))
      return update.mock.calls[0]
    }

    return { user, dialog, field, button, combo, click, change, expand, choose, preview, submitCreate, submitUpdate }
  }
  const form = await open(initial ? "编辑模型" : "添加模型")
  return { ...form, reopen: () => open("编辑模型") }
}

async function editDiscovery(discovery: ModelDiscovery, saved = discovery) {
  update.mockResolvedValue({ ...model, discovery: saved })
  const form = await openDialog({ ...model, discovery })
  await form.expand()
  return form
}

function newModel(Name = "gpt-new") {
  create.mockResolvedValue({ ...model, ID: 2, Name })
  return openDialog()
}

function resolved(model: string, context_limit: number) {
  return { matched: true, source: "models.dev", model, context_limit }
}

const partial = { ...resolved("partial-model", 111), preparing: true }
const unavailable = { matched: false, reason: "catalog_unavailable" }
const notFound = { matched: false, reason: "no_model_match" }
const lookup = (name: string) => expect.objectContaining({ method: "POST", body: JSON.stringify({ name }) })

beforeEach(async () => {
  vi.clearAllMocks()
  request.mockReset()
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

afterEach(() => {
  vi.useRealTimers()
})

describe("模型表单 · 公开元数据", () => {
  it("默认折叠；展开后说明只公开元数据，不公开备注与采购价", async () => {
    const { dialog, button, field, expand } = await openDialog()
    expect(button(/公开元数据/)).toHaveAttribute("aria-expanded", "false")
    expect(dialog.queryByLabelText("显示名称")).not.toBeInTheDocument()
    await expand()
    expect(dialog.getByText(/内部备注和采购成本不会公开/)).toBeVisible()
    expect(dialog.getByText(/留空表示不公开报价；填写 0 表示明确免费/)).toBeVisible()
    expect(field("显示名称")).toBeVisible()
    expect(field("输入价格")).toBeVisible()
  })

  it("编辑未修改时回填原值，提交省略 discovery 以保留旧值", async () => {
    const { field, combo, button, submitUpdate } = await editDiscovery({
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
    })
    expect(field("显示名称")).toHaveValue("Public")
    expect(field("公开说明")).toHaveValue("Public description")
    expect(field("上下文上限")).toHaveValue("64000")
    expect(field("输出上限")).toHaveValue("8192")
    expect(field("输入价格")).toHaveValue("0")
    expect(field("输出价格")).toHaveValue("15.5")
    expect(field("缓存读取价格")).toHaveValue("0")
    expect(combo("推理能力")).toHaveTextContent("明确支持")
    expect(combo("PDF 输入")).toHaveTextContent("明确支持")
    expect(combo("默认推理等级")).toHaveTextContent("high")
    expect(button("low")).toHaveAttribute("aria-pressed", "true")
    expect(button("high")).toHaveAttribute("aria-pressed", "true")
    const [id, payload] = await submitUpdate()
    expect(id).toBe(1)
    expect(payload).not.toHaveProperty("discovery")
  })

  it("清空全部公开元数据提交 {}，重新编辑时正确回填为空", async () => {
    const form = await editDiscovery({ display_name: "Old", input_price: 0, reasoning: false }, {})
    await form.user.clear(form.field("显示名称"))
    await form.user.clear(form.field("输入价格"))
    await form.choose("推理能力", "自动识别")
    const [, payload] = await form.submitUpdate()
    expect(payload).toHaveProperty("discovery")
    expect(payload.discovery).toEqual({})
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
    const reopened = await form.reopen()
    await reopened.expand()
    expect(reopened.field("显示名称")).toHaveValue("")
    expect(reopened.field("输入价格")).toHaveValue("")
    expect(reopened.combo("推理能力")).toHaveTextContent("自动识别")
  })

  it("创建时保留显式 false 与 0，reasoning=false 不发送推理等级", async () => {
    const { change, expand, click, choose, button, combo, submitCreate } = await newModel()
    change("名称", "gpt-new")
    await expand()
    await click("high")
    expect(combo("推理能力")).toHaveTextContent("明确支持")
    await choose("默认推理等级", "high")
    await choose("推理能力", "明确不支持")
    expect(button("high")).toBeDisabled()
    expect(button("high")).toHaveAttribute("aria-pressed", "false")
    await choose("PDF 输入", "明确不支持")
    for (const label of ["输入价格", "输出价格", "缓存读取价格"]) change(label, "0")
    const { discovery } = await submitCreate()
    expect(discovery).toEqual({
      reasoning: false,
      supports_pdf_input: false,
      input_price: 0,
      output_price: 0,
      cache_read_price: 0,
    })
    expect(discovery).not.toHaveProperty("reasoning_efforts")
    expect(discovery).not.toHaveProperty("default_reasoning_effort")
  })

  it("非法数值与默认等级不在已选等级内时本地拦截，修正后才提交", async () => {
    const { dialog, change, expand, click, choose, submitCreate } = await newModel()
    change("名称", "gpt-new")
    await expand()
    change("上下文上限", "0")
    change("输入价格", "1000000.01")
    await choose("默认推理等级", "high")
    await click("low")
    await click("创建")
    expect(create).not.toHaveBeenCalled()
    expect(await dialog.findByText(/上下文上限应为 1 到 100000000 之间的整数/)).toBeVisible()
    expect(dialog.getByText(/对外报价应在 0 到 1000000 之间/)).toBeVisible()
    expect(dialog.getByText("默认推理等级必须包含在已选推理等级中")).toBeVisible()
    change("上下文上限", "100000000")
    change("输入价格", "0")
    await choose("默认推理等级", "low")
    expect((await submitCreate()).discovery).toEqual({
      context_limit: 100000000,
      input_price: 0,
      reasoning: true,
      reasoning_efforts: ["low"],
      default_reasoning_effort: "low",
    })
  })

  it("公开元数据已折叠时校验失败会自动展开并显示错误", async () => {
    const { user, dialog, field, expand, click } = await openDialog()
    await user.type(field("名称"), "gpt-new")
    const trigger = await expand()
    await user.type(field("上下文上限"), "0")
    await user.click(trigger)
    expect(trigger).toHaveAttribute("aria-expanded", "false")
    expect(dialog.queryByText(/上下文上限应为 1 到 100000000/)).not.toBeInTheDocument()
    await click("创建")
    expect(create).not.toHaveBeenCalled()
    await waitFor(() => expect(trigger).toHaveAttribute("aria-expanded", "true"))
    expect(await dialog.findByText(/上下文上限应为 1 到 100000000/)).toBeVisible()
  })

  it("编辑极小价格按完整十进制回填并原值保存", async () => {
    const { field, user, submitUpdate } = await editDiscovery({ input_price: 0.0000001 })
    expect(field("输入价格")).toHaveValue("0.0000001")
    await user.type(field("显示名称"), "Tiny")
    const [, payload] = await submitUpdate()
    expect(payload.discovery).toEqual({ display_name: "Tiny", input_price: 0.0000001 })
  })

  it("创建时接受科学计数法输入的合法极小价格", async () => {
    const { user, field, expand, submitCreate } = await newModel()
    await user.type(field("名称"), "gpt-new")
    await expand()
    await user.type(field("输入价格"), "1e-7")
    expect((await submitCreate()).discovery).toEqual({ input_price: 1e-7 })
  })

  it("只填默认推理等级而不选等级时本地拦截", async () => {
    const { user, field, dialog, expand, choose, click } = await openDialog()
    await user.type(field("名称"), "gpt-new")
    await expand()
    await choose("默认推理等级", "high")
    await click("创建")
    expect(create).not.toHaveBeenCalled()
    expect(await dialog.findByText("请先选择可选推理等级，再设置默认推理等级")).toBeVisible()
  })

  it("按名称防抖预览公开元数据与来源，不写入手填字段也不保存", async () => {
    const name = "claude-opus-4-6"
    request.mockResolvedValue({
      matched: true,
      source: "official",
      model: name,
      context_limit: 200000,
      output_limit: 32000,
      reasoning: true,
      supports_pdf_input: true,
      reasoning_efforts: ["low", "medium", "high", "max"],
      default_reasoning_effort: "high",
    })
    const { user, dialog, change, expand, field, combo, click, submitCreate } = await newModel(name)
    vi.useFakeTimers()
    change("名称", "claude-opus")
    await advance(399)
    change("名称", name)
    await advance(399)
    expect(request).not.toHaveBeenCalled()
    await advance(1)
    vi.useRealTimers()
    expect(request).toHaveBeenCalledTimes(1)
    expect(dialog.getByText(/来源：official · 模型 claude-opus-4-6/)).toBeVisible()
    expect(dialog.getByText(/上下文上限：200000/)).toBeVisible()
    expect(dialog.queryByText(/PDF 输入：不支持/)).not.toBeInTheDocument()
    expect(dialog.getByText(/可选推理等级：low \/ medium \/ high \/ max/)).toBeVisible()
    expect(request).toHaveBeenCalledWith("/model-meta/resolve", lookup(name))

    await expand()
    expect(field("上下文上限")).toHaveValue("")
    expect(field("上下文上限")).toHaveAttribute("placeholder", "自动识别：200000")
    const levels = within(dialog.getByRole("toolbar", { name: "可选推理等级" }))
    expect(levels.getAllByRole("button")).toHaveLength(4)
    for (const name of ["low", "medium", "high", "max"]) {
      expect(levels.getByRole("button", { name, pressed: false })).toBeVisible()
    }
    const defaultLevel = combo("默认推理等级")
    expect(defaultLevel).toHaveTextContent("自动")
    await user.click(defaultLevel)
    expect(await screen.findByRole("option", { name: "high" })).toBeVisible()
    expect(screen.queryByRole("option", { name: "none" })).not.toBeInTheDocument()
    expect(screen.queryByRole("option", { name: "xhigh" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("option", { name: "自动" }))
    await click("显示全部等级")
    expect(levels.getByRole("button", { name: "none" })).toBeVisible()
    expect(levels.getByRole("button", { name: "xhigh" })).toBeVisible()
    await click("仅显示推荐等级")
    expect(levels.queryByRole("button", { name: "none" })).not.toBeInTheDocument()
    expect((await submitCreate()).discovery).toBeUndefined()
  })

  it("自定义显示全部等级后，已手动选择但非推荐等级的项保持可见并可提交", async () => {
    const name = "gpt-6.3-astra"
    request.mockResolvedValue({
      matched: true,
      source: "official",
      model: name,
      reasoning: true,
      reasoning_efforts: ["low", "medium", "high", "xhigh"],
      default_reasoning_effort: "medium",
    })
    const { user, dialog, preview, expand, button, click, combo, submitCreate } = await newModel(name)
    await preview(name)
    vi.useRealTimers()
    expect(dialog.getByText(/可选推理等级：low \/ medium \/ high \/ xhigh/)).toBeVisible()
    await expand()
    expect(dialog.queryByRole("button", { name: "max" })).not.toBeInTheDocument()
    await click("显示全部等级")
    await click("max")
    expect(button("max")).toHaveAttribute("aria-pressed", "true")
    await click("仅显示推荐等级")
    expect(button("max")).toBeVisible()
    expect(button("max")).toHaveAttribute("aria-pressed", "true")
    expect(button("low")).toBeVisible()
    await user.click(combo("默认推理等级"))
    expect(await screen.findByRole("option", { name: "max" })).toBeVisible()
    expect(screen.queryByRole("option", { name: "minimal" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("option", { name: "自动" }))
    expect((await submitCreate()).discovery).toEqual({ reasoning: true, reasoning_efforts: ["max"] })
  })

  it("换名称时旧响应不串值，手工填写保持并可提交覆盖值", async () => {
    const resolvers: Array<(value: unknown) => void> = []
    request.mockImplementation(() => new Promise((resolve) => {
      resolvers.push(resolve)
    }))
    const { dialog, field, expand, preview, change, submitCreate } = await newModel("second-model")
    await expand()
    await preview("first-model")
    await act(async () => resolvers[0](resolved("first-model", 111111)))
    expect(dialog.getByText(/上下文上限：111111/)).toBeVisible()
    change("上下文上限", "64000")
    change("名称", "stale-model")
    expect(dialog.queryByText(/上下文上限：111111/)).not.toBeInTheDocument()
    await advance(400)
    change("名称", "second-model")
    await advance(400)
    expect(resolvers).toHaveLength(3)
    vi.useRealTimers()
    resolvers[2](resolved("second-model", 222222))
    expect(await dialog.findByText(/上下文上限：222222/)).toBeVisible()
    expect(field("上下文上限")).toHaveValue("64000")
    await act(async () => resolvers[1](resolved("stale-model", 999999)))
    expect(dialog.queryByText(/上下文上限：999999/)).not.toBeInTheDocument()
    expect(dialog.getByText(/上下文上限：222222/)).toBeVisible()
    expect((await submitCreate()).discovery).toEqual({ context_limit: 64000 })
  })

  it("未识别模型仍可直接创建，目录明确 false 时保留限制提示", async () => {
    request.mockResolvedValueOnce(notFound).mockResolvedValueOnce({
      matched: true,
      source: "models.dev",
      model: "restricted-model",
      reasoning: false,
      reasoning_efforts: ["low"],
    })
    const { user, dialog, field, submitCreate, reopen } = await newModel("unknown-model")
    await user.type(field("名称"), "unknown-model")
    expect(await dialog.findByText(/未找到该模型的公开目录参考/, {}, { timeout: 1500 })).toBeVisible()
    expect((await submitCreate()).name).toBe("unknown-model")
    const reopened = await reopen()
    const name = reopened.field("名称")
    await user.clear(name)
    await user.type(name, "restricted-model")
    expect(await reopened.dialog.findByText(/推理能力：不支持/, {}, { timeout: 1500 })).toBeVisible()
    expect(reopened.dialog.queryByText(/可选推理等级：/)).not.toBeInTheDocument()
  })

  it("未命中可靠等级时保留全部手填等级且不显示自定义切换", async () => {
    request.mockResolvedValue(notFound)
    const { user, dialog, field, expand, button } = await openDialog()
    await user.type(field("名称"), "custom-model")
    expect(await dialog.findByText(/未找到该模型的公开目录参考/, {}, { timeout: 1500 })).toBeVisible()
    await expand()
    for (const level of ["none", "minimal", "low", "medium", "high", "xhigh", "max"]) {
      expect(button(level)).toBeVisible()
    }
    expect(dialog.queryByRole("button", { name: "显示全部等级" })).not.toBeInTheDocument()
  })

  it("catalog_unavailable 自动有限重试，目录就绪后展示结果", async () => {
    request.mockResolvedValueOnce(unavailable).mockResolvedValueOnce(resolved("retry-model", 12345))
    const { dialog, preview } = await openDialog()
    await preview("retry-model")
    await advance(799)
    expect(request).toHaveBeenCalledTimes(1)
    await advance(1)
    expect(dialog.getByText(/上下文上限：12345/)).toBeVisible()
    expect(request).toHaveBeenCalledTimes(2)
    expect(request).toHaveBeenNthCalledWith(2, "/model-meta/resolve", lookup("retry-model"))
  })

  it("preparing:true 保留部分结果并在延迟后重试补全", async () => {
    let resolveRetry!: (value: unknown) => void
    const retry = new Promise((resolve) => {
      resolveRetry = resolve
    })
    request.mockResolvedValueOnce(partial).mockReturnValueOnce(retry)
    const { dialog, preview } = await openDialog()
    await preview("partial-model")
    expect(dialog.getByText(/上下文上限：111/)).toBeVisible()
    await advance(800)
    expect(request).toHaveBeenCalledTimes(2)
    vi.useRealTimers()
    expect(dialog.getByText(/上下文上限：111/)).toBeVisible()
    expect(dialog.queryByText(/正在识别公开元数据/)).not.toBeInTheDocument()
    resolveRetry({ ...resolved("partial-model", 111), output_limit: 222 })
    expect(await dialog.findByText(/输出上限：222/)).toBeVisible()
    expect(dialog.getByText(/上下文上限：111/)).toBeVisible()
    expect(request).toHaveBeenCalledTimes(2)
  })

  it("目录就绪后发现冲突，撤下先前的部分结果", async () => {
    request.mockResolvedValueOnce(partial).mockResolvedValueOnce({ matched: false, reason: "conflict" })
    const { dialog, preview } = await openDialog()
    await preview("partial-model")
    expect(dialog.getByText(/上下文上限：111/)).toBeVisible()
    await advance(800)
    expect(dialog.getByText(/公开目录存在冲突/)).toBeVisible()
    expect(dialog.queryByText(/上下文上限：111/)).not.toBeInTheDocument()
  })

  it("catalog_unavailable 有限次重试后停止", async () => {
    request.mockResolvedValue(unavailable)
    const { dialog, preview } = await openDialog()
    await preview("never-ready")
    expect(dialog.getByText(/公开目录尚未就绪/)).toBeVisible()
    await advance(1600)
    expect(request).toHaveBeenCalledTimes(3)
    await advance(800)
    expect(request).toHaveBeenCalledTimes(3)
  })

  it("切换模型名称时取消旧的重试定时器", async () => {
    request.mockResolvedValueOnce(unavailable).mockResolvedValue(resolved("second-model", 222))
    const { dialog, preview, change } = await openDialog()
    await preview("first-retry")
    expect(request).toHaveBeenCalledTimes(1)
    change("名称", "second-model")
    await advance(400)
    expect(dialog.getByText(/上下文上限：222/)).toBeVisible()
    await advance(800)
    expect(request.mock.calls.map(([, init]) => init?.body)).toEqual([
      JSON.stringify({ name: "first-retry" }),
      JSON.stringify({ name: "second-model" }),
    ])
  })

  it.each([
    { name: "deprecated-model", result: { matched: false, reason: "deprecated_model" }, text: /已标记为废弃/ },
    { name: "empty-model", result: { matched: true, source: "models.dev", model: "empty-model" }, text: /没有可展示的公开字段/ },
  ])("$name 显示独立提示，不混同为未找到", async ({ name, result, text }) => {
    request.mockResolvedValue(result)
    const { user, field, dialog } = await openDialog()
    await user.type(field("名称"), name)
    expect(await dialog.findByText(text, {}, { timeout: 1500 })).toBeVisible()
    expect(dialog.queryByText(/未找到该模型的公开目录参考/)).not.toBeInTheDocument()
  })

  it.each([
    ["zh-CN", "已标记为废弃", "没有可展示的公开字段", "未找到该模型的公开目录参考"],
    ["zh-TW", "已標記為廢棄", "沒有可展示的公開欄位", "未找到該模型的公開目錄參考"],
    ["en-US", "deprecated", "no public fields", "No public catalog reference"],
  ])("%s 废弃、匹配无字段与未命中三类文案", async (language, deprecated, noFields, missing) => {
    const i18n = (await import("@/i18n")).default
    await i18n.changeLanguage(language)
    const t = i18n.getFixedT(language, "models")
    expect(t("model_form.discovery.auto.deprecated")).toContain(deprecated)
    expect(t("model_form.discovery.auto.matched_no_fields")).toContain(noFields)
    expect(t("model_form.discovery.auto.not_found")).toContain(missing)
  })

  it.each([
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
      price: "Public quotes must be between 0 and 1000000 (USD / million tokens); leave blank to publish no quote",
      defaultEffort: "Select available reasoning efforts before setting a default reasoning effort",
    },
  ])("校验错误消息按 $language 生成", async ({ language, context, price, defaultEffort }) => {
    const i18n = (await import("@/i18n")).default
    await i18n.changeLanguage(language)
    const schema = createModelEditSchema(i18n.getFixedT(language, "models"))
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
    expect(messages).toContain(context)
    expect(messages).toContain(price)
    expect(messages).toContain(defaultEffort)
  })
})
