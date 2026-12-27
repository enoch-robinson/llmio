// @vitest-environment node

import { describe, expect, it } from "vitest"

import type { ModelMetadataCandidate, ModelMetadataSuggestion } from "@/lib/api"
import {
  AUTOFILL_FIELDS,
  classifyFailure,
  computeAutofill,
  hasPriceOnlyMarker,
  isPriceReferenceOnly,
  isUsable,
  referencePriceReason,
  suggestionFromCandidate,
  type AutofillField,
  type AutofillResult,
  type AutofillSnapshot,
} from "@/lib/model-autofill"

type Suggestion = Partial<ModelMetadataSuggestion>
type Options = {
  current?: Partial<AutofillSnapshot>
  edited?: AutofillField[]
  overwrite?: boolean
  trigger?: "auto" | "manual"
  targetChanged?: boolean
  currencyEdited?: boolean
}

function suggestion(fields: Suggestion = {}): ModelMetadataSuggestion {
  return {
    matched: true,
    tool_call: null,
    structured_output: null,
    image: null,
    input_price: null,
    cache_read_price: null,
    output_price: null,
    ...fields,
  }
}

function compute(fields: Suggestion, options: Options = {}) {
  return computeAutofill({
    suggestion: suggestion(fields),
    current: {
      tool_call: false,
      structured_output: false,
      image: false,
      input_price: 0,
      cache_read_price: 0,
      output_price: 0,
      currency: "CNY",
      ...options.current,
    },
    edited: new Set(options.edited),
    policy: { overwrite: options.overwrite ?? false },
    trigger: options.trigger ?? "auto",
    targetChanged: options.targetChanged,
    currencyEdited: options.currencyEdited,
  })
}

const filledFields = (result: AutofillResult) => result.fill.map((item) => item.field)
const usd = { input_price: 3, cache_read_price: 0.3, output_price: 15, currency: "USD" }
const cny = { input_price: 3, output_price: 15, currency: "CNY" }
const prices = ["input_price", "cache_read_price", "output_price"]
const capabilities = { tool_call: true, structured_output: true, image: true }

describe("自动填写 · 源没给就不写", () => {
  it("六个字段全是 null 时一个字都不写，逐项记成「没提供」", () => {
    const result = compute({})
    expect(result.fill).toEqual([])
    expect(result.missing).toEqual([...AUTOFILL_FIELDS])
    expect(result.skipped).toEqual([])
    expect(result.currency).toBeNull()
  })

  it("手动「重新填写」也不替源断言：null 依然不写", () => {
    const result = compute({}, { overwrite: true, trigger: "manual" })
    expect(result.fill).toEqual([])
    expect(result.missing).toEqual([...AUTOFILL_FIELDS])
  })

  it("null 与 false 不是一回事：false 是源说他不行，不是源没说", () => {
    const result = compute({ tool_call: false, structured_output: true })
    expect(result.fill).toEqual([{ field: "structured_output", value: true }])
    expect(result.missing).not.toContain("tool_call")
    expect(result.missing).toContain("image")
    const overwritten = compute({ tool_call: false }, { current: { tool_call: true }, overwrite: true })
    expect(overwritten.fill).toEqual([{ field: "tool_call", value: false }])
  })
})

describe("自动填写 · 不打断输入", () => {
  it.each([false, true])("取消勾选后仍保护刚改过的字段，overwrite=%s", (overwrite) => {
    const result = compute({ tool_call: true }, { edited: ["tool_call"], overwrite })
    expect(result.fill).toEqual([])
    expect(result.skipped).toEqual([{ field: "tool_call", reason: "edited" }])
  })

  it("正在输入中被跳过的是 input_price，不是别的格子", () => {
    const result = compute(cny, { current: { input_price: 1.5 }, edited: ["input_price"] })
    expect(filledFields(result)).toEqual(["output_price"])
    expect(result.skipped).toEqual([{ field: "input_price", reason: "edited" }])
  })

  it("「改过」优先于「已有值」：用户刚碰过的那格不该被说成早就有值", () => {
    const result = compute({ tool_call: true }, { current: { tool_call: true }, edited: ["tool_call"] })
    expect(result.skipped).toEqual([{ field: "tool_call", reason: "edited" }])
  })
})

describe("自动填写 · 已有值只补空", () => {
  it("已有的 true 不动：把它改写成 false 会让这个上游退出工具调用候选池", () => {
    const result = compute({ tool_call: false, image: true }, { current: { tool_call: true } })
    expect(filledFields(result)).toEqual(["image"])
    expect(result.skipped).toEqual([{ field: "tool_call", reason: "existing" }])
  })

  it("已有非 0 价格不动", () => {
    const result = compute(cny, { current: { input_price: 2.5 } })
    expect(filledFields(result)).toEqual(["output_price"])
    expect(result.skipped).toEqual([{ field: "input_price", reason: "existing" }])
  })

  it("0 价与 false 都算没配过，所以老关联上照样填得进去", () => {
    const result = compute({ ...capabilities, input_price: 1, cache_read_price: 0.1, output_price: 5, currency: "USD" })
    expect(filledFields(result)).toEqual([...AUTOFILL_FIELDS])
  })

  it("只有打开 Overwrite 才会改已有值", () => {
    const current = { tool_call: true, input_price: 2.5 }
    const result = compute({ tool_call: false, input_price: 3, currency: "CNY" }, { current, overwrite: true })
    expect(result.fill).toEqual([
      { field: "tool_call", value: false },
      { field: "input_price", value: 3 },
    ])
    expect(result.skipped).toEqual([])
    expect(result.currency).toBe("CNY")
  })
})

describe("自动填写 · 换了目标就不是「已有值」", () => {
  const current = {
    ...capabilities,
    input_price: 0.15,
    cache_read_price: 0.003,
    output_price: 0.6,
    currency: "USD",
  }
  const glm5 = {
    tool_call: true,
    image: false,
    input_price: 1,
    cache_read_price: 0.2,
    output_price: 3.2,
    currency: "USD",
  }

  it("没换目标时区分一致与已有值", () => {
    const result = compute(glm5, { current })
    expect(result.fill).toEqual([])
    expect(result.consistent).toEqual(["tool_call"])
    expect(result.skipped.map((item) => item.field)).toEqual(["image", ...prices])
  })

  it("换了目标：源给的值一律写进去，勾该取消就取消、价该覆盖就覆盖", () => {
    const result = compute(glm5, { current, targetChanged: true })
    expect(result.fill).toEqual([
      { field: "image", value: false },
      { field: "input_price", value: 1 },
      { field: "cache_read_price", value: 0.2 },
      { field: "output_price", value: 3.2 },
    ])
    expect(result.skipped).toEqual([])
    expect(result.missing).toEqual(["structured_output"])
    expect(result.currency).toBe("USD")
  })

  it("换目标也免不掉「改过」：用户刚敲的那格仍然不动", () => {
    const result = compute(glm5, {
      current: { ...current, input_price: 9 },
      edited: ["input_price"],
      targetChanged: true,
    })
    expect(filledFields(result)).not.toContain("input_price")
    expect(result.skipped).toEqual([{ field: "input_price", reason: "edited" }])
  })

  it("不改变「源没给就不写」：换来换去也不会替源断言", () => {
    const result = compute(glm5, { current, targetChanged: true })
    expect(result.missing).toEqual(["structured_output"])
    expect(filledFields(result)).not.toContain("structured_output")
  })
})

describe("自动填写 · 手动重新填写", () => {
  const current = { tool_call: true }
  it("不看 Overwrite：策略是「只补空」也照样覆盖", () => {
    const result = compute({ tool_call: false }, { current, trigger: "manual" })
    expect(result.fill).toEqual([{ field: "tool_call", value: false }])
    expect(result.skipped).toEqual([])
  })

  it("不看「改过」：用户点重新填写就是要覆盖他刚改的那格", () => {
    const result = compute({ tool_call: true }, { current, edited: ["tool_call"], trigger: "manual" })
    expect(result.fill).toEqual([])
    expect(result.skipped).toEqual([])
  })
})

describe("自动填写 · 币种只在真的写了价格时跟着改", () => {
  it("只写了能力就不动币种", () => {
    const result = compute({ tool_call: true, currency: "USD" })
    expect(filledFields(result)).toEqual(["tool_call"])
    expect(result.currency).toBeNull()
  })

  it("写了价格就带上币种", () => {
    expect(compute({ input_price: 3, currency: "USD" }).currency).toBe("USD")
  })

  it("价格被跳过时也不写币种", () => {
    const result = compute({ input_price: 3, currency: "CNY" }, { current: { input_price: 2.5 } })
    expect(result.fill).toEqual([])
    expect(result.currency).toBeNull()
  })

  it("源没给币种时不写任何价格", () => {
    const result = compute({ input_price: 3 })
    expect(filledFields(result)).toEqual([])
    expect(result.skipped).toEqual([{ field: "input_price", reason: "invalid" }])
    expect(result.currency).toBeNull()
  })
})

describe("自动填写 · fill 只装真正要改的", () => {
  it("值没变的不进 fill，也就不会出现在「已填写 N 项」里", () => {
    const current = { tool_call: true, output_price: 15 }
    const result = compute({ ...current, image: true, currency: "CNY" }, { current, overwrite: true })
    expect(result.fill).toEqual([{ field: "image", value: true }])
    expect(result.consistent).toEqual(["tool_call", "output_price"])
  })

  it("六个字段恰好各出现一次，一个不漏也不重", () => {
    const result = compute(
      { tool_call: true, input_price: 3, currency: "CNY" },
      { current: { image: true }, edited: ["output_price"] },
    )
    const seen = [
      ...filledFields(result),
      ...result.missing,
      ...result.skipped.map((item) => item.field),
      ...result.consistent,
      ...result.reference,
    ]
    expect(seen.sort()).toEqual([...AUTOFILL_FIELDS].sort())
  })
})

describe("自动填写 · 跨币种安全保护", () => {
  const current = { input_price: 9, currency: "CNY" }
  const triggers = ["auto", "manual"] as const

  function expectBlocked(result: AutofillResult) {
    expect(result.fill).toEqual([])
    expect(result.currencyConflict).toBe(true)
    expect(result.currency).toBeNull()
  }

  it("空白初始 CNY 且没有任何已填价格：允许自动整组填 USD 并切换币种", () => {
    const result = compute(usd)
    expect(filledFields(result)).toEqual(prices)
    expect(result.currency).toBe("USD")
    expect(result.currencyConflict).toBe(false)
  })

  it.each(triggers)("跨币种且已有任一非 0 价：%s 不写任何价格/币种，并提示冲突", (trigger) => {
    const result = compute({
      tool_call: true,
      input_price: 1,
      cache_read_price: 0.2,
      output_price: 3.2,
      currency: "USD",
    }, { current, overwrite: true, trigger })
    expect(filledFields(result)).toEqual(["tool_call"])
    expect(result.skipped).toEqual(prices.map((field) => ({ field, reason: "currency_conflict" })))
    expect(result.currencyConflict).toBe(true)
    expect(result.currency).toBeNull()
  })

  it("跨币种即使换目标也不能绕过冲突保护", () => {
    const quote = { input_price: 1, output_price: 3, currency: "USD" }
    expectBlocked(compute(quote, { current, targetChanged: true }))
  })

  it.each(triggers)("跨币种且价格被编辑：即使当前价格全为 0，%s 也不写", (trigger) => {
    expectBlocked(compute({ input_price: 3, currency: "USD" }, { edited: ["input_price"], trigger }))
  })

  it.each(triggers)("跨币种且币种被编辑（currencyEdited）：%s 不写价格/币种", (trigger) => {
    const result = compute({ ...cny, currency: "USD" }, { trigger, overwrite: true, currencyEdited: true })
    expectBlocked(result)
    expect(result.skipped.map((item) => item.reason)).toEqual(["currency_conflict", "currency_conflict"])
  })

  it("同币种时 currencyEdited 不触发跨币种冲突", () => {
    const result = compute({ input_price: 3, currency: "CNY" }, { currencyEdited: true })
    expect(filledFields(result)).toEqual(["input_price"])
    expect(result.currencyConflict).toBe(false)
    expect(result.currency).toBe("CNY")
  })
})

describe("自动填写 · 价格有效性", () => {
  it.each([-1, Number.NaN, Number.POSITIVE_INFINITY])("%s 不写入，也不进 fill 或币种", (bad) => {
    const result = compute({ input_price: bad, output_price: 5, currency: "USD" })
    expect(result.fill).toEqual([{ field: "output_price", value: 5 }])
    expect(result.skipped).toEqual([{ field: "input_price", reason: "invalid" }])
    expect(result.currency).toBe("USD")
  })

  it("币种不受支持（CNY/USD 之外）时所有价格都不写", () => {
    const result = compute({ ...cny, currency: "EUR" })
    expect(result.fill).toEqual([])
    expect(result.skipped.map((item) => item.reason)).toEqual(["invalid", "invalid"])
    expect(result.currency).toBeNull()
  })

  it("0 是合法价格，照常写入并与未知区分", () => {
    const result = compute({ input_price: 0, output_price: 5, currency: "USD" })
    expect(result.fill).toEqual([{ field: "output_price", value: 5 }])
    expect(result.consistent).toEqual(["input_price"])
    expect(result.currency).toBe("USD")
  })
})

describe("自动填写 · 低可信匹配的价格仅供参考", () => {
  const reference = { price_reference_only: true }
  const warnings = [
    { provider_match_rule: "type_fallback" },
    { match_rule: "suffix_strip" },
    { match_rule: "date_strip" },
    { match_rule: "dot_dash" },
  ]

  it.each([reference, ...warnings])("%j：自动保留能力填写，价格仅列为参考不写入", (rule) => {
    const item = suggestion({ ...usd, tool_call: true, ...rule })
    expect(isPriceReferenceOnly(item)).toBe(true)
    const result = compute(item)
    expect(result.fill).toEqual([{ field: "tool_call", value: true }])
    expect(result.reference).toEqual(prices)
    expect(result.currency).toBeNull()
    expect(result.missing).toEqual(["structured_output", "image"])
  })

  it("精确匹配仍自动写入价格", () => {
    const result = compute({ match_rule: "exact", provider_match_rule: "base_url", input_price: 3, currency: "USD" })
    expect(result.fill).toEqual([{ field: "input_price", value: 3 }])
    expect(result.reference).toEqual([])
    expect(result.currency).toBe("USD")
  })

  it("用户确认（手动采用）后才写入参考价格", () => {
    const result = compute({ ...reference, ...cny, currency: "USD", tool_call: true }, { trigger: "manual" })
    expect(filledFields(result)).toEqual(["tool_call", "input_price", "output_price"])
    expect(result.currency).toBe("USD")
    expect(result.reference).toEqual([])
  })

  it("三档价格全空：不列参考价，给统一不可用提示", () => {
    const result = compute({ ...reference, tool_call: true, currency: "USD" })
    expect(filledFields(result)).toEqual(["tool_call"])
    expect(result.reference).toEqual([])
    expect(result.priceReferenceUnavailable).toBe(true)
    expect(result.missing).toEqual(["structured_output", "image"])
    expect(result.skipped).toEqual([])
    expect(result.currency).toBeNull()
  })

  it("参考价有数值但缺少币种：不展示无效的采用操作，统一按不可用处理", () => {
    const result = compute({ ...reference, input_price: 3, output_price: 15 })
    expect(result.reference).toEqual([])
    expect(result.priceReferenceUnavailable).toBe(true)
    expect(result.skipped).toEqual([])
    expect(result.missing).toEqual(["tool_call", "structured_output", "image"])
  })

  it("参考价缺少币种或为负时不列为参考，记为无效", () => {
    const result = compute({ ...reference, input_price: 3, output_price: -5, currency: "USD" })
    expect(result.reference).toEqual(["input_price"])
    expect(result.skipped).toEqual([{ field: "output_price", reason: "invalid" }])
  })

  it.each([
    [{ provider_match_rule: "type_fallback" }, false, "provider_match"],
    [{ match_rule: "suffix_strip" }, false, "model_diff"],
    [{ match_rule: "date_strip" }, false, "model_diff"],
    [{ match_rule: "dot_dash" }, false, "model_diff"],
    [{ ...reference, source: "huggingface" }, true, "provider_quotes"],
    [{ ...reference, source: "models.dev" }, true, "variable"],
    [{ ...reference, source: "vercel" }, false, "variable"],
    [{ ...reference, source: "huggingface", input_price: 3 }, false, "variable"],
    [reference, false, "variable"],
  ] as [Suggestion, boolean, string][])("%j unavailable=%s -> %s", (over, unavailable, expected) => {
    expect(referencePriceReason(suggestion(over), unavailable)).toBe(expected)
  })
})

describe("自动填写 · 未命中原因", () => {
  it("源自己报的原因原样透传，别的一律落到 unknown", () => {
    for (const reason of ["no_provider_match", "no_model_match", "catalog_unavailable", "deprecated_model"]) {
      expect(classifyFailure(suggestion({ matched: false, reason }))).toBe(reason)
    }
    expect(classifyFailure(suggestion({ matched: false, reason: "something_new" }))).toBe("unknown")
    expect(classifyFailure(suggestion({ matched: false }))).toBe("unknown")
  })

  it("只有 matched 才算命中：字段填得再满也不算", () => {
    expect(isUsable(suggestion({ matched: true }))).toBe(true)
    expect(isUsable(suggestion({ matched: false, tool_call: true }))).toBe(false)
  })
})

describe("自动填写 · 采用候选", () => {
  const candidate: ModelMetadataCandidate = {
    ...capabilities,
    source: "models.dev",
    provider: "openai",
    provider_name: "OpenAI",
    model: "gpt-4o",
    input_price: 2.5,
    cache_read_price: 1.25,
    output_price: 10,
    currency: "USD",
    context_limit: 128000,
    output_limit: 16384,
    same_protocol: true,
  }

  it("候选换算成建议后照样只是建议：matched 为真，字段照搬", () => {
    const adopted = suggestionFromCandidate(candidate)
    expect(isUsable(adopted)).toBe(true)
    expect(adopted.source).toBe("models.dev")
    expect(adopted.model).toBe("gpt-4o")
    expect(adopted.currency).toBe("USD")
    expect(filledFields(compute(adopted, { trigger: "manual" }))).toEqual([...AUTOFILL_FIELDS])
  })

  it("候选没给的字段保持 null，不因为「采用了」就凭空补上", () => {
    const adopted = suggestionFromCandidate({ ...candidate, tool_call: null, cache_read_price: null, output_price: null })
    const result = compute(adopted, { trigger: "manual" })
    expect(result.missing).toEqual(["tool_call", "cache_read_price", "output_price"])
  })

  it("仅价格候选带显式标记：手动采用后不把刻意留空的能力报成缺失", () => {
    const priceOnly = { ...candidate, tool_call: null, structured_output: null, image: null, price_only: true }
    expect(hasPriceOnlyMarker(priceOnly)).toBe(true)
    const adopted = suggestionFromCandidate(priceOnly)
    expect(hasPriceOnlyMarker(adopted)).toBe(true)
    const result = compute(adopted, { trigger: "manual" })
    expect(result.priceOnlyAdoption).toBe(true)
    expect(result.missing).toEqual([])
    expect(filledFields(result)).toEqual(prices)
    expect(result.currency).toBe("USD")
  })
})
