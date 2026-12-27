import { render, screen } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"

import type { ModelMetadataCandidate, ModelMetadataSuggestion } from "@/lib/api"
import { computeAutofill, suggestionFromCandidate, type AutofillSnapshot } from "@/lib/model-autofill"
import { ModelAutofillPanel } from "@/routes/model-providers/model-autofill-panel"
import type { ModelAutofillState } from "@/routes/model-providers/use-model-provider-form"

const source = { source: "models.dev", provider: "openai", provider_name: "OpenAI", model: "gpt-4o" }
const quote = { input_price: 3, cache_read_price: 0.3, output_price: 15, currency: "USD" }
const noCapabilities = { tool_call: null, structured_output: null, image: null }
const noPrices = { input_price: null, cache_read_price: null, output_price: null }
const button = (name: string) => screen.getByRole("button", { name })

function candidate(overrides: Partial<ModelMetadataCandidate>): ModelMetadataCandidate {
  return {
    ...source,
    tool_call: true,
    structured_output: true,
    image: true,
    input_price: 2.5,
    cache_read_price: 1.25,
    output_price: 10,
    currency: "USD",
    same_protocol: true,
    ...overrides,
  }
}

function renderPanel(overrides: Partial<ModelAutofillState>) {
  const onRefresh = vi.fn()
  const onAdopt = vi.fn()
  function panel(changes: Partial<ModelAutofillState>) {
    const state = {
      enabled: true,
      overwrite: false,
      loading: false,
      suggestion: null,
      failure: null,
      error: null,
      report: null,
      manual: false,
      ...changes,
    }
    return <ModelAutofillPanel state={state} canRefresh onRefresh={onRefresh} onAdopt={onAdopt} />
  }
  const view = render(panel(overrides))
  return {
    onAdopt,
    onRefresh,
    rerender: (changes: Partial<ModelAutofillState>) => view.rerender(panel(changes)),
  }
}

function renderReport(fields: Partial<ModelMetadataSuggestion>, current: Partial<AutofillSnapshot> = {}, manual = false) {
  const suggestion = { ...source, ...noCapabilities, ...noPrices, matched: true, ...fields }
  const result = computeAutofill({
    suggestion,
    current: {
      tool_call: false,
      structured_output: false,
      image: false,
      input_price: 0,
      cache_read_price: 0,
      output_price: 0,
      currency: "CNY",
      ...current,
    },
    edited: new Set(),
    policy: { overwrite: false },
    trigger: manual ? "manual" : "auto",
  })
  const report = { suggestion, result, providerLabel: suggestion.provider_name, modelLabel: suggestion.model }
  return renderPanel({ suggestion, report, manual })
}

function unmatched(...candidates: ModelMetadataCandidate[]): Partial<ModelAutofillState> {
  const reason = "no_model_match"
  return {
    suggestion: { ...source, ...noCapabilities, ...noPrices, matched: false, candidates, reason },
    failure: reason,
  }
}

beforeEach(async () => {
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("自动填写面板 · 报告", () => {
  it("显示来源、模型、每百万 Token 报价（0 与未知分开）以及各类结果", () => {
    renderReport({ tool_call: true, image: false, input_price: 0, output_price: 15, currency: "USD" })
    expect(screen.getByText(/来源：models\.dev · OpenAI · 模型 gpt-4o/)).toBeInTheDocument()
    expect(screen.getByText("报价（每百万 Token）：输入 0 · 缓存读 未知 · 输出 15 · 币种 USD")).toBeInTheDocument()
    expect(screen.getByText(/自动补入 2 项：工具调用、输出价格/)).toBeInTheDocument()
    expect(screen.getByText(/与当前表单一致 2 项：视觉、输入价格/)).toBeInTheDocument()
    expect(screen.getByText(/数据源未提供 2 项：结构化输出、缓存命中价格/)).toBeInTheDocument()
    expect(screen.queryByText(/已有或人工保留/)).not.toBeInTheDocument()
    expect(screen.getByText("公开报价可能与实际账单不同")).toBeInTheDocument()
  })

  it("跨币种冲突时提示先核对并手动清空原价，而不是说已有值未覆盖", () => {
    renderReport(quote, { input_price: 9 })
    expect(screen.getByText(/价格与币种未写入/)).toBeInTheDocument()
    expect(screen.getByText(/建议币种为 USD/)).toBeInTheDocument()
    expect(screen.getByText(/请先核对并手动清空原价，再选择币种/)).toBeInTheDocument()
    expect(screen.queryByText(/已有值，未覆盖/)).not.toBeInTheDocument()
    expect(screen.queryByText(/自动补入/)).not.toBeInTheDocument()
  })

  it("已有或人工保留与缺失分开显示，不混成一句，也不引导开全局覆盖", () => {
    renderReport({ tool_call: true, input_price: 3, currency: "CNY" }, { tool_call: true, input_price: 2.5 })
    expect(screen.getByText(/与当前表单一致 1 项：工具调用/)).toBeInTheDocument()
    expect(screen.getByText(/已有或人工保留 1 项：输入价格/)).toBeInTheDocument()
    expect(screen.getByText(/数据源未提供 4 项/)).toBeInTheDocument()
    expect(screen.queryByText(/覆盖已有值/)).not.toBeInTheDocument()
  })

  it("Hugging Face 多推理商报价不一致：一行提示、不重复三档未知、不显示采用参考价", () => {
    renderReport({
      source: "huggingface",
      price_reference_only: true,
      tool_call: true,
      structured_output: false,
      image: false,
      currency: "USD",
    })
    expect(
      screen.getByText("不同推理商的报价不一致或不可用，未自动填价。可指定推理商或手动填写。"),
    ).toBeInTheDocument()
    expect(screen.queryByText(/报价（每百万 Token）/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "采用参考价" })).not.toBeInTheDocument()
    expect(screen.queryByText(/数据源未提供/)).not.toBeInTheDocument()
  })

  it("非 Hugging Face 无报价时不会误写推理商价格不一致", () => {
    renderReport({ price_reference_only: true })
    expect(screen.getByText("参考报价，可能随用量或渠道变化。")).toBeInTheDocument()
    expect(screen.queryByText(/不同推理商/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "采用参考价" })).not.toBeInTheDocument()
  })

  it("vercel 复杂报价有可用数值时照旧展示采用参考价", () => {
    renderReport({
      source: "vercel",
      price_reference_only: true,
      input_price: 0.5,
      cache_read_price: 0,
      output_price: 2,
      currency: "USD",
    })
    expect(button("采用参考价")).toBeInTheDocument()
    expect(screen.getByText("参考报价，可能随用量或渠道变化。")).toBeInTheDocument()
    expect(screen.queryByText(/不同推理商/)).not.toBeInTheDocument()
  })

  it("仅参考状态按来源与匹配原因显示一句说明", () => {
    renderReport({ provider_match_rule: "type_fallback", input_price: 3, currency: "USD" })
    expect(screen.getByText("仅协议相同，价格仅供参考。")).toBeInTheDocument()
    expect(button("采用参考价")).toBeInTheDocument()
  })

  it.each(["suffix_strip", "date_strip", "dot_dash"])("型号归一化 %s 时提示型号有差异", (match_rule) => {
    renderReport({ match_rule, input_price: 3, currency: "USD" })
    expect(screen.getByText("型号有差异，价格仅供参考。")).toBeInTheDocument()
  })

  it("参考价格不自动写入，用户点「采用参考价」才通过 onAdopt 传入带标记的能力全 null 候选", async () => {
    const user = userEvent.setup()
    const { onAdopt } = renderReport({ ...quote, price_reference_only: true, tool_call: true, image: false })
    expect(screen.getByText("参考报价，可能随用量或渠道变化。")).toBeInTheDocument()
    expect(screen.getByText(/自动补入 1 项：工具调用/)).toBeInTheDocument()
    expect(screen.getByText(/与当前表单一致 1 项：视觉/)).toBeInTheDocument()
    const adopt = button("采用参考价")
    expect(onAdopt).not.toHaveBeenCalled()
    await user.click(adopt)
    expect(onAdopt).toHaveBeenCalledTimes(1)
    expect(onAdopt).toHaveBeenCalledWith(expect.objectContaining({
      source: "models.dev",
      provider: "openai",
      model: "gpt-4o",
      ...noCapabilities,
      ...quote,
      price_only: true,
    }))
  })

  it("采用参考价后的反馈不把留空能力说成缺失，也不写自动补入", () => {
    const priceOnly = { ...candidate({ ...noCapabilities, ...quote }), price_only: true }
    renderReport(suggestionFromCandidate(priceOnly), {}, true)
    expect(screen.getByText(/已采用参考价 3 项：输入价格、缓存命中价格、输出价格/)).toBeInTheDocument()
    expect(screen.queryByText(/自动补入/)).not.toBeInTheDocument()
    expect(screen.queryByText(/数据源未提供/)).not.toBeInTheDocument()
  })
})

describe("自动填写面板 · 控件状态", () => {
  it("刷新按钮叫「重新识别」；自动填写关闭时禁用且不会触发写入", async () => {
    const user = userEvent.setup()
    const { onRefresh } = renderPanel({ enabled: false })
    const refresh = button("重新识别")
    expect(refresh).toBeDisabled()
    await user.click(refresh)
    expect(onRefresh).not.toHaveBeenCalled()
    expect(screen.getByText("自动填写已在系统配置中关闭。")).toBeInTheDocument()
  })
})

describe("自动填写面板 · 跨上游候选", () => {
  it("先展示排名第一的报价与采用，其余候选可渐进展开，并说明不会切换路由", async () => {
    const user = userEvent.setup()
    const first = candidate({ model: "gpt-4o-primary", input_price: 0, cache_read_price: null, output_price: 10 })
    const second = candidate({ provider: "anthropic", provider_name: "Anthropic", model: "claude-secondary" })
    const { onAdopt } = renderPanel(unmatched(first, second))
    expect(screen.getByText("gpt-4o-primary")).toBeInTheDocument()
    expect(screen.getByText("报价（每百万 Token）：输入 0 · 缓存读 未知 · 输出 10 · 币种 USD")).toBeInTheDocument()
    expect(screen.queryByText("claude-secondary")).not.toBeInTheDocument()
    expect(screen.getByText(/不会切换路由的上游/)).toBeInTheDocument()
    const adoptButtons = screen.getAllByRole("button", { name: "采用" })
    expect(adoptButtons).toHaveLength(1)
    await user.click(adoptButtons[0])
    expect(onAdopt).toHaveBeenCalledWith(first)
    await user.click(button("展开其余 1 个候选"))
    expect(screen.getByText("claude-secondary")).toBeInTheDocument()
    expect(button("收起其余候选")).toBeInTheDocument()
    await user.click(button("收起其余候选"))
    expect(screen.queryByText("claude-secondary")).not.toBeInTheDocument()
  })

  it("候选集合变化时折叠状态重置", async () => {
    const user = userEvent.setup()
    const pair = (prefix: string) => unmatched(candidate({ model: `${prefix}1` }), candidate({ model: `${prefix}2` }))
    const view = renderPanel(pair("a"))
    await user.click(button("展开其余 1 个候选"))
    expect(screen.getByText("a2")).toBeInTheDocument()
    view.rerender(pair("b"))
    expect(screen.queryByText("a2")).not.toBeInTheDocument()
    expect(screen.getByText("b1")).toBeInTheDocument()
    expect(screen.queryByText("b2")).not.toBeInTheDocument()
    expect(button("展开其余 1 个候选")).toBeInTheDocument()
  })

  it("长模型名可换行显示，不被截断", () => {
    const longModel = "provider/organization-very-long-model-name-that-must-wrap-at-375px"
    renderPanel(unmatched(candidate({ model: longModel })))
    const modelCode = screen.getByText(longModel)
    expect(modelCode.className).toContain("break-all")
    expect(modelCode.closest("p")?.className).not.toContain("truncate")
  })
})
