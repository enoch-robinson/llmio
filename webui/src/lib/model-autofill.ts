import type { ModelAutofillPolicy, ModelMetadataCandidate, ModelMetadataSuggestion } from "./api"

const capabilities = ["tool_call", "structured_output", "image"] as const
const prices = ["input_price", "cache_read_price", "output_price"] as const
export const AUTOFILL_FIELDS = [...capabilities, ...prices] as const

export type AutofillField = (typeof AUTOFILL_FIELDS)[number]
export type AutofillSnapshot = Record<AutofillField, boolean | number> & { currency: string }
export type AutofillFill = {
  field: AutofillField
  value: boolean | number
}
export type AutofillSkipReason = "existing" | "edited" | "currency_conflict" | "invalid"

export type AutofillResult = {
  fill: AutofillFill[]
  missing: AutofillField[]
  skipped: { field: AutofillField; reason: AutofillSkipReason }[]
  consistent: AutofillField[]
  reference: AutofillField[]
  priceReferenceUnavailable: boolean
  priceOnlyAdoption: boolean
  currencyConflict: boolean
  currency: string | null
}

export type AutofillReport = {
  suggestion: ModelMetadataSuggestion
  result: AutofillResult
  providerLabel: string
  modelLabel: string
}

const failures = ["no_provider_match", "no_model_match", "catalog_unavailable", "deprecated_model"] as const
export type AutofillFailureReason = (typeof failures)[number] | "unknown"

export function classifyFailure(suggestion: ModelMetadataSuggestion): AutofillFailureReason {
  return failures.find((reason) => reason === suggestion.reason) ?? "unknown"
}

export function isUsable(suggestion: ModelMetadataSuggestion): boolean {
  return suggestion.matched === true
}

export type ReferencePriceReason = "provider_match" | "model_diff" | "provider_quotes" | "variable"

function matchWarning({ provider_match_rule, match_rule }: ModelMetadataSuggestion) {
  if (provider_match_rule === "type_fallback") return "provider_match"
  if (match_rule && ["suffix_strip", "date_strip", "dot_dash"].includes(match_rule)) return "model_diff"
}

export function isPriceReferenceOnly(suggestion: ModelMetadataSuggestion): boolean {
  return suggestion.price_reference_only === true || !!matchWarning(suggestion)
}

export function referencePriceReason(
  suggestion: ModelMetadataSuggestion,
  unavailable = false,
): ReferencePriceReason {
  if (unavailable && suggestion.price_reference_only === true && suggestion.source?.toLowerCase() === "huggingface") {
    return "provider_quotes"
  }
  return matchWarning(suggestion) ?? "variable"
}

export function hasPriceOnlyMarker(value: unknown): boolean {
  return typeof value === "object" && value !== null && "price_only" in value && value.price_only === true
}

function normalizeCurrency(currency?: string) {
  return (currency ?? "").trim().toUpperCase()
}

export function computeAutofill(args: {
  suggestion: ModelMetadataSuggestion
  current: AutofillSnapshot
  edited: ReadonlySet<AutofillField>
  policy: Pick<ModelAutofillPolicy, "overwrite">
  trigger: "auto" | "manual"
  targetChanged?: boolean
  currencyEdited?: boolean
}): AutofillResult {
  const { suggestion, current, edited, trigger } = args
  const auto = trigger === "auto"
  const keepExisting = auto && !args.policy.overwrite && !args.targetChanged
  const priceOnlyAdoption = trigger === "manual" && hasPriceOnlyMarker(suggestion)
  const currency = normalizeCurrency(suggestion.currency)
  const supported = currency === "USD" || currency === "CNY"
  const currencyConflict =
    supported && currency !== normalizeCurrency(current.currency) &&
    prices.some((field) => suggestion[field] != null) &&
    (args.currencyEdited || prices.some((field) => edited.has(field) || current[field] !== 0))
  const referenceOnly = auto && !currencyConflict && isPriceReferenceOnly(suggestion)
  const usablePrice = (value: number | null) =>
    supported && value != null && Number.isFinite(value) && value >= 0
  const priceReferenceUnavailable = referenceOnly && !prices.some((field) => usablePrice(suggestion[field]))
  const result: AutofillResult = {
    fill: [],
    missing: [],
    skipped: [],
    consistent: [],
    reference: [],
    priceReferenceUnavailable,
    priceOnlyAdoption,
    currencyConflict,
    currency: null,
  }

  function apply(field: AutofillField, value: number | boolean, unit?: string) {
    const existing = unit ? current[field] !== 0 : current[field] === true
    if (auto && edited.has(field)) {
      result.skipped.push({ field, reason: "edited" })
    } else if (current[field] === value) {
      result.consistent.push(field)
    } else if (keepExisting && existing) {
      result.skipped.push({ field, reason: "existing" })
    } else {
      result.fill.push({ field, value })
      if (unit) result.currency = unit
    }
  }
  for (const field of capabilities) {
    const value = suggestion[field]
    if (value != null) apply(field, value)
    else if (!priceOnlyAdoption) result.missing.push(field)
  }
  if (priceReferenceUnavailable) return result
  for (const field of prices) {
    const value = suggestion[field]
    if (value == null) result.missing.push(field)
    else if (currencyConflict) result.skipped.push({ field, reason: "currency_conflict" })
    else if (!usablePrice(value)) result.skipped.push({ field, reason: "invalid" })
    else if (referenceOnly) result.reference.push(field)
    else apply(field, value, currency)
  }
  return result
}

export function suggestionFromCandidate(candidate: ModelMetadataCandidate): ModelMetadataSuggestion {
  const { source, provider, provider_name, model, currency, context_limit, output_limit } = candidate
  return {
    matched: true,
    source,
    provider,
    provider_name,
    model,
    tool_call: candidate.tool_call,
    structured_output: candidate.structured_output,
    image: candidate.image,
    input_price: candidate.input_price,
    cache_read_price: candidate.cache_read_price,
    output_price: candidate.output_price,
    currency,
    context_limit,
    output_limit,
    ...(hasPriceOnlyMarker(candidate) && { price_only: true }),
  }
}
