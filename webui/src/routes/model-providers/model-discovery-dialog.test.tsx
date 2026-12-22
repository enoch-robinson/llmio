import { render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { useState } from "react"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { createModel, updateModel, type Model, type ModelDiscovery } from "@/lib/api"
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

    await user.type(within(dialog).getByLabelText("名称"), "gpt-new")
    await expandDiscovery(user, dialog)
    await user.click(within(dialog).getByRole("button", { name: "high" }))
    expect(within(dialog).getByRole("combobox", { name: "推理能力" })).toHaveTextContent("明确支持")
    await choose(user, dialog, "默认推理等级", "high")
    await choose(user, dialog, "推理能力", "明确不支持")
    expect(within(dialog).getByRole("button", { name: "high" })).toBeDisabled()
    expect(within(dialog).getByRole("button", { name: "high" })).toHaveAttribute("aria-pressed", "false")
    await choose(user, dialog, "PDF 输入", "明确不支持")
    await user.type(within(dialog).getByLabelText("输入价格"), "0")
    await user.type(within(dialog).getByLabelText("输出价格"), "0")
    await user.type(within(dialog).getByLabelText("缓存读取价格"), "0")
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

    await user.type(within(dialog).getByLabelText("名称"), "gpt-new")
    await expandDiscovery(user, dialog)
    await user.type(within(dialog).getByLabelText("上下文上限"), "0")
    await user.type(within(dialog).getByLabelText("输入价格"), "1000000.01")
    await choose(user, dialog, "默认推理等级", "high")
    await user.click(within(dialog).getByRole("button", { name: "low" }))
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    expect(mocked.createModel).not.toHaveBeenCalled()
    expect(
      await within(dialog).findByText(/上下文上限应为 1 到 100000000 之间的整数/),
    ).toBeVisible()
    expect(within(dialog).getByText(/对外报价应在 0 到 1000000 之间/)).toBeVisible()
    expect(within(dialog).getByText("默认推理等级必须包含在已选推理等级中")).toBeVisible()

    await user.clear(within(dialog).getByLabelText("上下文上限"))
    await user.type(within(dialog).getByLabelText("上下文上限"), "100000000")
    await user.clear(within(dialog).getByLabelText("输入价格"))
    await user.type(within(dialog).getByLabelText("输入价格"), "0")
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
