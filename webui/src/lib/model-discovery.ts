import type { ModelDiscovery } from "@/lib/api";

export const REASONING_EFFORTS = ["none", "minimal", "low", "medium", "high", "xhigh", "max"] as const;
export type ReasoningEffort = (typeof REASONING_EFFORTS)[number];
export type BooleanOverride = "auto" | "true" | "false";

export const MAX_DISCOVERY_DISPLAY_NAME = 100;
export const MAX_DISCOVERY_DESCRIPTION = 2000;
export const MAX_DISCOVERY_TOKENS = 100_000_000;
export const MAX_DISCOVERY_PRICE = 1_000_000;

export type ModelDiscoveryFormValues = {
  display_name: string;
  description: string;
  context_limit: string;
  output_limit: string;
  reasoning: BooleanOverride;
  supports_pdf_input: BooleanOverride;
  input_price: string;
  output_price: string;
  cache_read_price: string;
  reasoning_efforts: ReasoningEffort[];
  default_reasoning_effort: "" | ReasoningEffort;
};

export function emptyDiscoveryFormValues(): ModelDiscoveryFormValues {
  return discoveryToFormValues();
}

/** String(value) 对极小价格会输出 1e-7；表单里展开成完整十进制，避免看起来像非法输入。 */
function numberText(value?: number, positiveOnly = false): string {
  if (value == null || !Number.isFinite(value) || value < 0 || (positiveOnly && value === 0)) return "";
  const [mantissa, exponent] = String(value).split("e");
  if (!exponent) return mantissa;
  const digits = mantissa.replace(".", "");
  const point = 1 + Number(exponent);
  return point <= 0 ? `0.${"0".repeat(-point)}${digits}` : digits.padEnd(point, "0");
}

function booleanOverride(value?: boolean): BooleanOverride {
  return typeof value === "boolean" ? `${value}` : "auto";
}

function canonicalEfforts(efforts?: readonly string[]) {
  const selected = new Set(efforts);
  return REASONING_EFFORTS.filter((effort) => selected.has(effort));
}

export function discoveryToFormValues(discovery?: ModelDiscovery | null): ModelDiscoveryFormValues {
  const d = discovery ?? {};
  return {
    display_name: d.display_name ?? "",
    description: d.description ?? "",
    context_limit: numberText(d.context_limit, true),
    output_limit: numberText(d.output_limit, true),
    reasoning: booleanOverride(d.reasoning),
    supports_pdf_input: booleanOverride(d.supports_pdf_input),
    input_price: numberText(d.input_price),
    output_price: numberText(d.output_price),
    cache_read_price: numberText(d.cache_read_price),
    reasoning_efforts: canonicalEfforts(d.reasoning_efforts),
    default_reasoning_effort: REASONING_EFFORTS.find((level) => level === d.default_reasoning_effort) ?? "",
  };
}

function validLimit(n: number) {
  return Number.isInteger(n) && n >= 1 && n <= MAX_DISCOVERY_TOKENS;
}

function validPrice(n: number) {
  return n >= 0 && n <= MAX_DISCOVERY_PRICE;
}

export function isValidTokenLimit(value: string): boolean {
  const text = value.trim();
  return !text || (/^\d+$/.test(text) && validLimit(Number(text)));
}

export function isValidPrice(value: string): boolean {
  const text = value.trim();
  const decimal = /^(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/;
  return !text || (decimal.test(text) && validPrice(Number(text)));
}

export function normalizeDiscoveryFormValues(values: ModelDiscoveryFormValues): ModelDiscovery {
  const result: ModelDiscovery = {};
  for (const key of ["display_name", "description"] as const) {
    const text = values[key].trim();
    if (text) result[key] = text;
  }
  for (const key of ["context_limit", "output_limit"] as const) {
    const limit = Number(values[key]);
    if (validLimit(limit)) result[key] = limit;
  }
  const efforts = values.reasoning === "false" ? [] : canonicalEfforts(values.reasoning_efforts);
  if (values.reasoning === "false") result.reasoning = false;
  if (values.reasoning === "true" || (values.reasoning === "auto" && efforts.length)) result.reasoning = true;
  if (values.supports_pdf_input !== "auto") result.supports_pdf_input = values.supports_pdf_input === "true";
  for (const key of ["input_price", "output_price", "cache_read_price"] as const) {
    const text = values[key].trim();
    const price = Number(text);
    if (text && validPrice(price)) result[key] = price;
  }
  if (efforts.length) {
    result.reasoning_efforts = efforts;
    const preferred = values.default_reasoning_effort;
    if (preferred && efforts.includes(preferred)) result.default_reasoning_effort = preferred;
  }
  return result;
}

export function normalizeModelDiscovery(discovery?: ModelDiscovery | null): ModelDiscovery {
  return normalizeDiscoveryFormValues(discoveryToFormValues(discovery));
}

export function discoveryRequestPayload(
  values: ModelDiscoveryFormValues,
  options: { editing: boolean; initial?: ModelDiscovery | null },
): ModelDiscovery | undefined {
  const next = normalizeDiscoveryFormValues(values);
  const initial = options.editing ? normalizeModelDiscovery(options.initial) : {};
  return JSON.stringify(next) === JSON.stringify(initial) ? undefined : next;
}

export function discoveryConfiguredCount(values: ModelDiscoveryFormValues): number {
  return Object.keys(normalizeDiscoveryFormValues(values)).length;
}
