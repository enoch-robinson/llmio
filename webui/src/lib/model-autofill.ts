import type { ModelAutofillPolicy, ModelMetadataCandidate, ModelMetadataSuggestion } from "./api"

/**
 * 自动填写的取值逻辑。
 *
 * 抽出来做成纯函数，是因为这里的判定全是"什么情况下**不**写"，而那些条件
 * 在界面上看不出来：源没给（null）、用户刚改过、已有值、总开关关着。埋进
 * 组件的 effect 里就只能靠手点验证，而"少了哪一种保护"恰恰是点不出来的
 * ——看起来都是"这次没填上"。
 */

/** 会被自动填写的六个字段，顺序即界面顺序。 */
export const AUTOFILL_FIELDS = [
  "tool_call",
  "structured_output",
  "image",
  "input_price",
  "cache_read_price",
  "output_price",
] as const

export type AutofillField = (typeof AUTOFILL_FIELDS)[number]

/** 三个能力字段：判断"有没有值"看布尔；其余三档价格看是否为 0。 */
const CAPABILITY_FIELDS: readonly AutofillField[] = ["tool_call", "structured_output", "image"]

const PRICE_FIELDS: readonly AutofillField[] = ["input_price", "cache_read_price", "output_price"]

/** 表单里这六个字段当前的样子（外加币种，因为它跟着价格一起改）。 */
export type AutofillSnapshot = Record<AutofillField, boolean | number> & { currency: string }

export type AutofillFill = {
  field: AutofillField
  value: boolean | number
}

/** 没被填的原因。界面上几种说法不同，所以这里不能只记一个"跳过"。 */
export type AutofillSkipReason =
  /** 表单里已经有值了（能力为 true / 价格为非 0），不覆盖 */
  | "existing"
  /** 用户在这次弹窗里手工改过这个字段 */
  | "edited"
  /** 跨币种且已有价格或用户改过价格/币种：先核对并手动清空原价 */
  | "currency_conflict"
  /** 源值不合法、为负，或缺少可用币种，不写入 */
  | "invalid"

export type AutofillResult = {
  /** 要写进表单的字段。只含真正要改的（值没变的不进这里） */
  fill: AutofillFill[]
  /** 源没有提供，因此不动 */
  missing: AutofillField[]
  /** 有值、用户改过、跨币种冲突或源值无效，因此不动；以及原因 */
  skipped: { field: AutofillField; reason: AutofillSkipReason }[]
  /** 源给出的值与当前表单相同，无需改动（与"被跳过"分开提示） */
  consistent: AutofillField[]
  /** 仅供参考、未自动写入的价格字段；只可能出现在自动触发的低可信匹配里 */
  reference: AutofillField[]
  /** 低可信匹配本应只给参考价，但没有任何可用数值（如多推理商报价不一致） */
  priceReferenceUnavailable: boolean
  /** 用户确认采用参考价：能力是刻意留空，不是源缺失 */
  priceOnlyAdoption: boolean
  /** 跨币种冲突：这次没有写任何价格或币种，需要用户先核对并清空原价 */
  currencyConflict: boolean
  /**
   * 要一并写进表单的币种；没写任何价格时为 null。
   *
   * 只有确实写了价格才切币种：源的价格是 USD / 每百万 token，把价格按
   * USD 写进去却留着 CNY，会拿美元数字当人民币计价（§3.6）。
   */
  currency: string | null
}

/**
 * 一个字段当前算不算"已经有值"。
 *
 * 能力的 false 与价格的 0 都当作**没配过**，而不是"用户确认了不支持/免费"：
 * 这两条是同一个判断的两面——
 *
 * - 表单新建时六个字段就是 false / 0，那显然不是"有值"，否则自动填写在
 *   新建时一次都不会生效；
 * - 库里 NULL 的能力在路由上等同 false（见 `service/chat.go` 的过滤），价格
 *   的 NULL 则被启动迁移抹成了 0，所以 0 与 false 都与"没配过"不可区分。
 *
 * 反方向（已有 true / 非 0 价）则一律不动，除非策略里打开 overwrite——把
 * 用户确认过的 true 改写成 false 会让这个上游从工具调用的候选池里直接消失，
 * 那正是 Overwrite 默认 false 的理由（§3.5.2）。
 */
function hasValue(field: AutofillField, current: boolean | number): boolean {
  return CAPABILITY_FIELDS.includes(field) ? current === true : current !== 0
}

function valueOf(suggestion: ModelMetadataSuggestion, field: AutofillField): boolean | number | null {
  const raw: boolean | number | null | undefined = suggestion[field]
  return raw ?? null
}

const REFERENCE_PRICE_MATCH_RULES: ReadonlySet<string> = new Set([
  "suffix_strip",
  "date_strip",
  "dot_dash",
])

/** 这条建议里的价格是否只能作为参考、不能自动写入。 */
export function isPriceReferenceOnly(suggestion: ModelMetadataSuggestion): boolean {
  if (suggestion.price_reference_only === true) return true
  if (suggestion.provider_match_rule === "type_fallback") return true
  return suggestion.match_rule != null && REFERENCE_PRICE_MATCH_RULES.has(suggestion.match_rule)
}

export type ReferencePriceReason =
  | "provider_match"
  | "model_diff"
  | "provider_quotes"
  | "variable"

/** 参考价状态的一句话原因：只挑最关键的那条，避免叠多句解释。 */
export function referencePriceReason(
  suggestion: ModelMetadataSuggestion,
  unavailable = false,
): ReferencePriceReason {
  if (
    unavailable &&
    suggestion.price_reference_only === true &&
    (suggestion.source ?? "").toLowerCase() === "huggingface"
  ) {
    return "provider_quotes"
  }
  if (suggestion.provider_match_rule === "type_fallback") return "provider_match"
  if (suggestion.match_rule != null && REFERENCE_PRICE_MATCH_RULES.has(suggestion.match_rule)) {
    return "model_diff"
  }
  return "variable"
}

/** 采用参考价时挂的显式标记，经候选传到建议上，反馈时据此区分。 */
export function hasPriceOnlyMarker(value: unknown): boolean {
  return typeof value === "object" && value !== null && "price_only" in value && value.price_only === true
}

function normalizeCurrency(currency: string | undefined): string {
  return (currency ?? "").trim().toUpperCase()
}

/** 表单只支持 CNY / USD；其他币种不写，避免把数字套到错误的计价单位上。 */
function supportedCurrency(currency: string | undefined): string {
  const normalized = normalizeCurrency(currency)
  return normalized === "CNY" || normalized === "USD" ? normalized : ""
}

function isUsablePrice(value: boolean | number | null): value is number {
  return typeof value === "number" && Number.isFinite(value) && value >= 0
}

/**
 * 算出这次预填要动哪几格。
 *
 * `trigger` 是唯一区分自动与手动的开关：
 *
 * - `auto` 受三道门控制——策略的 overwrite、字段已有值、用户这次改过；
 * - `manual` 是用户点了「重新填写」（或「采用」某条候选），是他自己的显式
 *   动作，所以不再看 overwrite 与 edited。
 *
 * 两种都**不看**源没给的字段：null 是"不知道"，把它写成 false / 0 等于替
 * 用户断言"这个模型不支持工具调用"。这条没有例外，手动也一样。
 */
export function computeAutofill(args: {
  suggestion: ModelMetadataSuggestion
  current: AutofillSnapshot
  /** 用户在这次弹窗里手工改过的字段 */
  edited: ReadonlySet<AutofillField>
  policy: Pick<ModelAutofillPolicy, "overwrite">
  trigger: "auto" | "manual"
  /**
   * 这次是因为换了目标（上游或上游模型名变了）才重算的。
   *
   * 换目标时"已有值"这道门必须让开：表单里那些值描述的是**上一个**目标
   * ——按 A 填进去的价格与能力，换到 B 之后就是错的，而它们又长得和"用户
   * 确认过的值"一模一样，光看表单分不出来。挡着不放的结果就是用户实测到的
   * 那样：换了模型，勾没取消、价格也没覆盖，还被告知"已有值，未覆盖"。
   *
   * 所以调用方在换目标那一侧负责把预填自己写过的格子撤回原样（见
   * use-model-provider-form 的 rollbackWritten），这里只负责不再拿残留值挡路。
   * 用户手改过的字段（edited）仍然不动——那是他本人刚写下的值，与目标无关。
   */
  targetChanged?: boolean
  /** 用户在这次弹窗里手工改过币种 */
  currencyEdited?: boolean
}): AutofillResult {
  const {
    suggestion,
    current,
    edited,
    policy,
    trigger,
    targetChanged = false,
    currencyEdited = false,
  } = args
  const result: AutofillResult = {
    fill: [],
    missing: [],
    skipped: [],
    consistent: [],
    reference: [],
    priceReferenceUnavailable: false,
    priceOnlyAdoption: false,
    currencyConflict: false,
    currency: null,
  }

  const requestedCurrency = supportedCurrency(suggestion.currency)
  const currentCurrency = normalizeCurrency(current.currency)
  const hasPriceSuggestion = PRICE_FIELDS.some((field) => valueOf(suggestion, field) !== null)
  const priceEdited = currencyEdited || PRICE_FIELDS.some((field) => edited.has(field))
  const hasExistingPrice = PRICE_FIELDS.some((field) => current[field] !== 0)
  const crossCurrency = requestedCurrency !== "" && requestedCurrency !== currentCurrency
  const currencyConflict =
    crossCurrency && hasPriceSuggestion && (hasExistingPrice || priceEdited)
  const referenceOnly = trigger === "auto" && isPriceReferenceOnly(suggestion)
  const priceOnlyAdoption = trigger === "manual" && hasPriceOnlyMarker(suggestion)

  result.currencyConflict = currencyConflict
  result.priceOnlyAdoption = priceOnlyAdoption

  for (const field of AUTOFILL_FIELDS) {
    const value = valueOf(suggestion, field)
    if (value === null) {
      result.missing.push(field)
      continue
    }

    if (PRICE_FIELDS.includes(field)) {
      if (currencyConflict) {
        result.skipped.push({ field, reason: "currency_conflict" })
        continue
      }
      if (referenceOnly) {
        if (requestedCurrency !== "" && isUsablePrice(value)) {
          result.reference.push(field)
        } else {
          result.skipped.push({ field, reason: "invalid" })
        }
        continue
      }
      if (requestedCurrency === "" || !isUsablePrice(value)) {
        result.skipped.push({ field, reason: "invalid" })
        continue
      }
    }

    if (trigger === "auto" && edited.has(field)) {
      result.skipped.push({ field, reason: "edited" })
      continue
    }
    // 源给出的值已经与表单一致：既不该算进 fill，也不该说成"已有值未覆盖"
    if (current[field] === value) {
      result.consistent.push(field)
      continue
    }
    if (
      trigger === "auto" &&
      !policy.overwrite &&
      !targetChanged &&
      hasValue(field, current[field])
    ) {
      result.skipped.push({ field, reason: "existing" })
      continue
    }
    result.fill.push({ field, value })
  }

  if (referenceOnly && !currencyConflict && result.reference.length === 0) {
    // 没有任何可采用的参考价（例如多推理商报价不一致时后端只标了
    // price_reference_only、三档价格全空）：价格不再逐项报"缺失/无效"，
    // 统一给一句说明，界面也不展示无效的「采用参考价」按钮。
    result.priceReferenceUnavailable = true
    result.missing = result.missing.filter((field) => !PRICE_FIELDS.includes(field))
    result.skipped = result.skipped.filter((item) => !PRICE_FIELDS.includes(item.field))
  }
  if (priceOnlyAdoption) {
    // 仅价格候选刻意把能力留空，不能把这三格说成"源未提供"。
    result.missing = result.missing.filter((field) => !CAPABILITY_FIELDS.includes(field))
  }

  if (
    !currencyConflict &&
    requestedCurrency !== "" &&
    result.fill.some((f) => PRICE_FIELDS.includes(f.field))
  ) {
    result.currency = requestedCurrency
  }

  return result
}

/**
 * 一次预填在界面上的结论：填了什么、为什么没填。
 *
 * 与 `computeAutofill` 分开，是因为候选「采用」与自动预填共用同一份算出来的
 * 结果，但提示语不同——"已跳过 N 项（已有值）"在用户主动点「采用」之后再说
 * 就成了推诿：那时他明确要求覆盖。
 */
export type AutofillReport = {
  /** 命中的源里那条记录 */
  suggestion: ModelMetadataSuggestion
  result: AutofillResult
  /** 本次是按数据源里的哪个上游查的（对齐可能靠协议兜底，所以要让用户看见） */
  providerLabel: string
  /** 源里那个模型 id，与用户填的可能不同（归一化过的） */
  modelLabel: string
}

/** 未命中时给前端的三种原因，界面上是三句不同的话（§5.2「原因要分开」）。 */
export type AutofillFailureReason =
  | "no_provider_match"
  | "no_model_match"
  | "catalog_unavailable"
  | "deprecated_model"
  | "unknown"

export function classifyFailure(suggestion: ModelMetadataSuggestion): AutofillFailureReason {
  switch (suggestion.reason) {
    case "no_provider_match":
    case "no_model_match":
    case "catalog_unavailable":
    case "deprecated_model":
      return suggestion.reason
    default:
      return "unknown"
  }
}

/** 源里有没有这个模型这件事，只有 matched 才算数。 */
export function isUsable(suggestion: ModelMetadataSuggestion): boolean {
  return suggestion.matched === true
}

/**
 * 把一条跨上游候选当成建议来用。
 *
 * 候选与建议的取值字段是同构的，但**语义不同**：候选是"别家有这个同名模型"，
 * 在用户点「采用」之前不许写入。所以这条换算只该在「采用」那一个地方调用——
 * 让候选有机会走上自动预填那条路，正是 §4.1.1 要防的事。
 */
export function suggestionFromCandidate(candidate: ModelMetadataCandidate): ModelMetadataSuggestion {
  const suggestion: ModelMetadataSuggestion = {
    matched: true,
    source: candidate.source,
    provider: candidate.provider,
    provider_name: candidate.provider_name,
    model: candidate.model,
    tool_call: candidate.tool_call,
    structured_output: candidate.structured_output,
    image: candidate.image,
    input_price: candidate.input_price,
    cache_read_price: candidate.cache_read_price,
    output_price: candidate.output_price,
    currency: candidate.currency,
    context_limit: candidate.context_limit,
    output_limit: candidate.output_limit,
  }
  if (!hasPriceOnlyMarker(candidate)) return suggestion
  const marked = { ...suggestion, price_only: true }
  return marked
}
