import { act, fireEvent, render, screen } from "@testing-library/react"
import { useController } from "react-hook-form"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import "@/i18n"
import * as api from "@/lib/api"
import type { ModelMetadataCandidate, ModelMetadataSuggestion, ModelWithProvider } from "@/lib/api"
import { missingMetadata } from "@/test/autofill-fixtures"
import { deferred, deferNextInAct } from "@/test/async"
import { association as makeAssociation, model } from "@/test/routing-fixtures"
import { PriceInput } from "./model-provider-form-dialog"
import { useModelProviderForm } from "./use-model-provider-form"

vi.mock("@/lib/api")
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const metadata = vi.mocked(api.getModelMetadata)
const getConfig = vi.mocked(api.configAPI.getConfig)
const create = vi.mocked(api.createModelProvider)
const config = { key: "model_autofill_policy", value: "" }
const onSaved = vi.fn()
const params = {
  selectedModelId: 1,
  models: [model({ Remark: "测试模型", DisplayOrder: 1 })],
  onSaved,
}

function association(over: Partial<ModelWithProvider> = {}): ModelWithProvider {
  return makeAssociation({ ProviderModel: "model-a", ToolCall: false, Weight: 1, ...over })
}

const source = {
  source: "models.dev",
  provider: "opencode",
  provider_name: "OpenCode Zen",
  ...missingMetadata,
  currency: "CNY",
}

function suggestion(over: Partial<ModelMetadataSuggestion>, model = "model-a"): ModelMetadataSuggestion {
  return { ...source, matched: true, model, ...over }
}

const nextRequest = () => deferNextInAct(metadata).resolve

let editor: ReturnType<typeof useModelProviderForm>

function Harness() {
  editor = useModelProviderForm(params)
  const { control } = editor.form
  const price = useController({ control, name: "input_price" }).field
  const currency = useController({ control, name: "currency" }).field
  return (
    <>
      <input
        type="number"
        value={price.value ?? 0}
        onChange={event => price.onChange(Number(event.target.value))}
      />
      <select value={currency.value ?? "CNY"} onChange={event => currency.onChange(event.target.value)}>
        <option>CNY</option>
        <option>USD</option>
      </select>
    </>
  )
}

const values = () => editor.form.getValues()
const expectDraft = (fields: Partial<ReturnType<typeof values>>) => expect(values()).toMatchObject(fields)
const expectPrice = (price: number) => expect(values().input_price).toBe(price)
const expectReport = (name: string) => expect(editor.autofill.report?.suggestion.model).toBe(name)
const refresh = () => act(async () => editor.refreshAutofill())
const advance = (ms = 400) => act(async () => { vi.advanceTimersByTime(ms) })
const change = (input: HTMLElement, value: string) => fireEvent.change(input, { target: { value } })
const changePrice = (value: string) => change(screen.getByRole("spinbutton"), value)

async function open(row?: ModelWithProvider) {
  render(<Harness />)
  await act(async () => {
    if (row) editor.openEditDialog(row)
    else editor.openCreateDialog()
  })
}

async function target(name: string, id?: number) {
  await act(async () => {
    if (id !== undefined) editor.form.setValue("provider_id", id)
    editor.form.setValue("provider_name", name)
  })
}

async function startCreate() {
  await open()
  await target("model-a", 11)
}

async function startQuery() {
  await startCreate()
  await advance()
}

function adopt(fields: Partial<ModelMetadataCandidate>) {
  return act(async () => editor.adoptCandidate({
    ...source,
    same_protocol: true,
    model: "adopted-model",
    ...fields,
  }))
}

beforeEach(() => {
  vi.clearAllMocks()
  metadata.mockReset()
  getConfig.mockResolvedValue(config)
})

it("新建关联时同名请求头不能互相覆盖，删除重复行后保留空值", async () => {
  create.mockResolvedValue(association())
  await startCreate()
  const rows = [{ key: "X-Trace", value: "" }, { key: "X-Trace", value: "second" }]
  act(() => editor.form.setValue("customer_headers", rows))
  await act(async () => editor.submit(values()))
  expect(create).not.toHaveBeenCalled()
  expect(editor.open).toBe(true)
  expectDraft({ customer_headers: rows })
  act(() => editor.removeHeader(1))
  await act(async () => editor.submit(values()))
  expect(create).toHaveBeenCalledWith(expect.objectContaining({ customer_headers: { "X-Trace": "" } }))
})

it("关联表单新建时额外请求体不是对象则不创建，清空后可提交", async () => {
  create.mockResolvedValue(association())
  await startCreate()
  const submit = (body: string) => act(async () => {
    editor.form.setValue("extra_body", body)
    await editor.submit(values())
  })
  await submit("[]")
  expect(create).not.toHaveBeenCalled()
  expect(editor.open).toBe(true)
  expect(values().extra_body).toBe("[]")
  await submit("")
  expect(create).toHaveBeenCalledWith(expect.objectContaining({ extra_body: {} }))
  expect(editor.open).toBe(false)
  expect(onSaved).toHaveBeenCalledWith(1, 1)
})

describe("关联表单 hook · 自动填写竞态回归", () => {
  beforeEach(() => { vi.useFakeTimers() })
  afterEach(() => { vi.useRealTimers() })

  it("换目标后旧响应先到，不写新目标或结束加载", async () => {
    const finishA = nextRequest()
    const finishB = nextRequest()
    await startQuery()
    expect(metadata).toHaveBeenCalledWith(11, "model-a")
    await target("model-b", 11)
    await advance()
    expect(metadata).toHaveBeenCalledWith(11, "model-b")

    await finishA(suggestion({ tool_call: true, image: true, input_price: 9 }))
    expectDraft({ tool_call: false, image: false, input_price: 0 })
    expect(editor.autofill).toMatchObject({ loading: true, report: null })

    await finishB(suggestion({ tool_call: true, input_price: 1 }, "model-b"))
    expectDraft({ tool_call: true, image: false, input_price: 1 })
    expectReport("model-b")
    expect(editor.autofill.manual).toBe(false)
  })

  it("关闭重开后旧响应晚到，不改新值和报告", async () => {
    const old = nextRequest()
    const current = nextRequest()
    await startQuery()
    await act(async () => editor.close())
    await act(async () => editor.openCreateDialog())
    await target("model-b", 22)
    await advance()
    await current(suggestion({ tool_call: true, image: false, input_price: 2 }, "model-b"))
    await old(suggestion({ tool_call: false, image: true, input_price: 7 }))
    expectDraft({ tool_call: true, image: false, input_price: 2 })
    expectReport("model-b")
  })

  it("同一轮关闭再编辑同一关联，重新查询并丢弃上次结果", async () => {
    const old = nextRequest()
    const current = nextRequest()
    const row = association()
    await open(row)
    await advance()
    await act(async () => {
      editor.close()
      editor.openEditDialog(row)
    })
    await advance()
    expect(metadata.mock.calls).toEqual([[11, "model-a"], [11, "model-a"]])
    await old(suggestion({ input_price: 8 }))
    expectPrice(0)
    expect(editor.autofill.loading).toBe(true)
    await current(suggestion({ input_price: 2 }))
    expectPrice(2)
  })

  it("刷新仍按自动策略保护已有价格", async () => {
    metadata.mockResolvedValue(suggestion({ input_price: 1, tool_call: true }))
    await open(association({ InputPrice: 9 }))
    await refresh()
    expectDraft({ input_price: 9, tool_call: true })
    expect(editor.autofill.manual).toBe(false)
  })

  it("刷新先返回，旧自动响应不能覆盖刷新结果", async () => {
    const auto = nextRequest()
    const latest = nextRequest()
    await startQuery()
    await refresh()
    const result = { input_price: 5, tool_call: true }
    await latest(suggestion(result, "model-refresh"))
    expectDraft(result)
    expectReport("model-refresh")
    await auto(suggestion({ input_price: 9, tool_call: false, image: true }, "model-auto"))
    expectDraft({ ...result, image: false })
    expectReport("model-refresh")
  })

  it("采用后旧响应和后续刷新都不能覆盖已写入和一致的字段", async () => {
    const auto = nextRequest()
    const other = suggestion({
      tool_call: false,
      structured_output: true,
      image: true,
      input_price: 9,
    }, "model-auto")
    metadata.mockResolvedValue(other)
    await startQuery()
    const accepted = { tool_call: true, structured_output: false, image: false, input_price: 5 }
    await adopt(accepted)
    expectDraft(accepted)
    expect(editor.autofill.manual).toBe(true)
    expectReport("adopted-model")
    await auto(other)
    expectDraft(accepted)
    expectReport("adopted-model")
    await refresh()
    expectDraft(accepted)
  })

  it("换目标取消旧目录重试，不多发请求", async () => {
    metadata.mockImplementation(async (_, name) => name === "model-a"
      ? suggestion({ matched: false, reason: "catalog_unavailable" })
      : suggestion({ input_price: 4 }, "model-b"))
    await startQuery()
    expect(editor.autofill.failure).toBe("catalog_unavailable")
    await target("model-b", 11)
    await advance()
    expect(metadata).toHaveBeenCalledTimes(2)
    await advance(5000)
    await advance()
    expect(metadata).toHaveBeenCalledTimes(2)
    expect(metadata.mock.calls.map(([, name]) => name)).toEqual(["model-a", "model-b"])
    expectPrice(4)
  })

  it("防抖开始前撤回旧值并保留人工价格，新响应仍保护它", async () => {
    const original = { tool_call: true, image: true, input_price: 3 }
    metadata.mockResolvedValueOnce(suggestion(original))
    const finishB = nextRequest()
    await startQuery()
    expectDraft(original)
    changePrice("7")
    expectPrice(7)
    await target("model-b")
    expectDraft({ tool_call: false, image: false, input_price: 7 })
    expect(editor.autofill).toMatchObject({ report: null, suggestion: null })
    expect(metadata).toHaveBeenCalledTimes(1)
    await advance()
    expect(metadata).toHaveBeenCalledTimes(2)
    expectPrice(7)
    await finishB(suggestion({ tool_call: true, image: false, input_price: 1 }, "model-b"))
    expectDraft({ tool_call: true, image: false, input_price: 7 })
  })

  it("人工清空价格回到 0 仍受保护", async () => {
    metadata.mockResolvedValueOnce(suggestion({ input_price: 3 }))
      .mockResolvedValueOnce(suggestion({ input_price: 9 }))
    await startQuery()
    expectPrice(3)
    changePrice("")
    expectPrice(0)
    expect(editor.form.formState.dirtyFields.input_price).toBeFalsy()
    await refresh()
    expectPrice(0)
  })

  it("策略未落定和禁用时自动与刷新均不查询", async () => {
    const policy = deferred<typeof config>()
    getConfig.mockReturnValue(policy.promise)
    metadata.mockResolvedValue(suggestion({ input_price: 3 }))
    const untouched = () => {
      expect(metadata).not.toHaveBeenCalled()
      expectPrice(0)
    }
    await startQuery()
    untouched()
    await refresh()
    untouched()
    await act(async () => policy.resolve({ ...config, value: JSON.stringify({ enabled: false }) }))
    await advance()
    expect(editor.autofill.enabled).toBe(false)
    untouched()
    await refresh()
    untouched()
  })

  it("策略读取失败按默认开启", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {})
    try {
      getConfig.mockRejectedValue(new Error("boom"))
      metadata.mockResolvedValue(suggestion({ input_price: 3 }))
      await startQuery()
      expect(metadata).toHaveBeenCalledWith(11, "model-a")
      expectPrice(3)
    } finally {
      warn.mockRestore()
    }
  })

  it.each([
    { field: "input_price", cache: 0.3, price: 4 },
    { field: "cache_read_price", cache: null, price: 0.2 },
  ] as const)("换目标保留手改或补填的 $field 与币种", async ({ field, cache, price }) => {
    metadata.mockResolvedValueOnce(suggestion({
      input_price: 3,
      cache_read_price: cache,
      output_price: 15,
      currency: "USD",
    }))
    nextRequest()
    await startQuery()
    expectDraft({ currency: "USD", input_price: 3, output_price: 15, cache_read_price: cache ?? 0 })
    if (field === "input_price") changePrice(String(price))
    else await act(async () => editor.form.setValue(field, price, { shouldDirty: true }))
    expect(values()[field]).toBe(price)
    await target("model-b")
    expectDraft({
      input_price: 0,
      cache_read_price: 0,
      output_price: 0,
      currency: "USD",
      [field]: price,
    })
  })

  it("币种冲突拒绝的候选价格不记成人工修改", async () => {
    metadata.mockResolvedValue(suggestion({ input_price: 2, tool_call: false }, "model-b"))
    await open(association({ InputPrice: 9 }))
    await adopt({ input_price: 5, tool_call: true, currency: "USD" })
    expectDraft({ input_price: 9, currency: "CNY", tool_call: true })
    await target("model-b")
    await advance()
    expectDraft({ input_price: 2, currency: "CNY", tool_call: false })
  })

  it("采用报价仅保护当前目标，换目标立即撤回再填写", async () => {
    const pending = deferred<ModelMetadataSuggestion>()
    metadata.mockImplementation((_, name) => name === "model-b"
      ? pending.promise
      : Promise.reject(new Error("不应请求旧目标")))
    await startCreate()
    await adopt({ tool_call: true, input_price: 5, output_price: 6, currency: "USD" })
    expectDraft({ tool_call: true, input_price: 5, currency: "USD" })
    await target("model-b")
    expectDraft({ tool_call: false, input_price: 0, output_price: 0, currency: "CNY" })
    await advance()
    expect(metadata).toHaveBeenCalledWith(11, "model-b")
    await act(async () => pending.resolve(suggestion({ tool_call: true, input_price: 2 }, "model-b")))
    expectDraft({ tool_call: true, input_price: 2, currency: "CNY" })
  })

  it("手改币种再改回默认仍拒绝跨币种写价", async () => {
    metadata.mockResolvedValue(suggestion({ input_price: 5, output_price: 6, currency: "USD" }))
    await startCreate()
    const currency = screen.getByRole("combobox")
    await act(async () => {
      change(currency, "USD")
      change(currency, "CNY")
    })
    expect(values().currency).toBe("CNY")
    expect(editor.form.formState.dirtyFields.currency).toBeFalsy()
    await refresh()
    expectDraft({ input_price: 0, output_price: 0, currency: "CNY" })
  })
})

describe("PriceInput · 聚焦同步与小数精度", () => {
  function price(value: number) {
    const onChange = vi.fn()
    const view = (amount: number) => <PriceInput value={amount} onChange={onChange} />
    const { rerender } = render(view(value))
    const input = screen.getByRole<HTMLInputElement>("spinbutton")
    return { input, onChange, update: (amount: number) => rerender(view(amount)) }
  }

  it.each([
    { draft: null, amount: 5 },
    { draft: "7", amount: 9 },
  ])("聚焦中覆盖草稿 $draft，失焦不回写", ({ draft, amount }) => {
    const { input, onChange, update } = price(3)
    expect(input).toHaveValue(3)
    fireEvent.focus(input)
    if (draft) {
      change(input, draft)
      expect(onChange).toHaveBeenLastCalledWith(7)
    }
    update(amount)
    expect(input).toHaveValue(amount)
    if (draft) onChange.mockClear()
    fireEvent.blur(input)
    expect(onChange).not.toHaveBeenCalled()
    expect(input).toHaveValue(amount)
  })

  it.each([
    { name: "任意步长按 6 位精度提交", samples: [["0.0001234", 0.000123], ["1.23456789", 1.234568]] },
    { name: "负数原样保留", samples: [["-2.5", -2.5]] },
  ] as const)("$name", ({ samples }) => {
    const { input, onChange } = price(0)
    expect(input).toHaveAttribute("step", "any")
    for (const [raw, rounded] of samples) {
      fireEvent.focus(input)
      change(input, raw)
      expect(input).toHaveValue(Number(raw))
      expect(onChange).toHaveBeenLastCalledWith(rounded)
      fireEvent.blur(input)
      expect(onChange).toHaveBeenLastCalledWith(rounded)
      expect(input).toHaveValue(rounded)
    }
  })

  it("清空立即同步为 0", () => {
    const { input, onChange } = price(3)
    fireEvent.focus(input)
    change(input, "")
    expect(onChange).toHaveBeenLastCalledWith(0)
    expect(input.value).toBe("")
  })
})
