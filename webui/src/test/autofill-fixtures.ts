import type { ModelMetadataSuggestion } from "@/lib/api"
import type { AutofillSnapshot } from "@/lib/model-autofill"

export const missingMetadata = {
  tool_call: null,
  structured_output: null,
  image: null,
  input_price: null,
  cache_read_price: null,
  output_price: null,
} as const

export function suggestion(over: Partial<ModelMetadataSuggestion> = {}): ModelMetadataSuggestion {
  return { matched: true, ...missingMetadata, ...over }
}

export function draft(over: Partial<AutofillSnapshot> = {}): AutofillSnapshot {
  return {
    tool_call: false,
    structured_output: false,
    image: false,
    input_price: 0,
    cache_read_price: 0,
    output_price: 0,
    currency: "CNY",
    ...over,
  }
}
