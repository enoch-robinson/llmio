import type { ModelDiscovery } from "@/lib/api";

/** 后端允许的推理等级，顺序与表单里的等级按钮一致。 */
export const REASONING_EFFORTS = [
  "none",
  "minimal",
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
] as const;

export type ReasoningEffort = (typeof REASONING_EFFORTS)[number];

/** 三态开关：auto 表示不传该字段，让自动识别/默认行为生效。 */
export type BooleanOverride = "auto" | "true" | "false";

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

export const MAX_DISCOVERY_DISPLAY_NAME = 100;
export const MAX_DISCOVERY_DESCRIPTION = 2000;
export const MAX_DISCOVERY_TOKENS = 100_000_000;
export const MAX_DISCOVERY_PRICE = 1_000_000;

export function emptyDiscoveryFormValues(): ModelDiscoveryFormValues {
  return {
    display_name: "",
    description: "",
    context_limit: "",
    output_limit: "",
    reasoning: "auto",
    supports_pdf_input: "auto",
    input_price: "",
    output_price: "",
    cache_read_price: "",
    reasoning_efforts: [],
    default_reasoning_effort: "",
  };
}

function stringValue(value: string | undefined): string {
  return value ?? "";
}

/** String(value) 对极小价格会输出 1e-7；表单里展开成完整十进制，避免看起来像非法输入。 */
function numberToPlainString(value: number): string {
  const text = String(value);
  if (!/[eE]/.test(text)) return text;
  const [mantissa, exponentText] = text.toLowerCase().split("e");
  const exponent = Number(exponentText);
  const sign = mantissa.startsWith("-") ? "-" : "";
  const absolute = mantissa.replace(/^[+-]/, "");
  const [intPart, fracPart = ""] = absolute.split(".");
  const digits = intPart + fracPart;
  const pointIndex = intPart.length + exponent;
  if (pointIndex <= 0) {
    return `${sign}0.${"0".repeat(-pointIndex)}${digits}`;
  }
  if (pointIndex >= digits.length) {
    return `${sign}${digits}${"0".repeat(pointIndex - digits.length)}`;
  }
  return `${sign}${digits.slice(0, pointIndex)}.${digits.slice(pointIndex)}`;
}

function optionalNumberString(value: number | undefined, positiveOnly: boolean): string {
  if (typeof value !== "number" || !Number.isFinite(value)) return "";
  if (positiveOnly ? value <= 0 : value < 0) return "";
  return numberToPlainString(value);
}

function booleanOverride(value: boolean | undefined): BooleanOverride {
  if (value === true) return "true";
  if (value === false) return "false";
  return "auto";
}

function canonicalEfforts(efforts: readonly string[] | undefined): ReasoningEffort[] {
  if (!efforts?.length) return [];
  const selected = new Set(efforts);
  return REASONING_EFFORTS.filter((effort) => selected.has(effort));
}

/** 把接口返回的 discovery 摊成表单值；0 与显式 false 必须原样保留。 */
export function discoveryToFormValues(discovery?: ModelDiscovery | null): ModelDiscoveryFormValues {
  const d = discovery ?? {};
  return {
    display_name: stringValue(d.display_name),
    description: stringValue(d.description),
    context_limit: optionalNumberString(d.context_limit, true),
    output_limit: optionalNumberString(d.output_limit, true),
    reasoning: booleanOverride(d.reasoning),
    supports_pdf_input: booleanOverride(d.supports_pdf_input),
    input_price: optionalNumberString(d.input_price, false),
    output_price: optionalNumberString(d.output_price, false),
    cache_read_price: optionalNumberString(d.cache_read_price, false),
    reasoning_efforts: canonicalEfforts(d.reasoning_efforts),
    default_reasoning_effort:
      typeof d.default_reasoning_effort === "string" &&
      (REASONING_EFFORTS as readonly string[]).includes(d.default_reasoning_effort)
        ? (d.default_reasoning_effort as ReasoningEffort)
        : "",
  };
}

function trimmed(value: string): string {
  return value.trim();
}

function parsedNumber(value: string): number | undefined {
  const text = trimmed(value);
  if (!text) return undefined;
  const number = Number(text);
  return Number.isFinite(number) ? number : undefined;
}

function positiveIntegerInRange(value: string): number | undefined {
  const number = parsedNumber(value);
  if (number === undefined || !Number.isInteger(number) || number < 1 || number > MAX_DISCOVERY_TOKENS) {
    return undefined;
  }
  return number;
}

function priceInRange(value: string): number | undefined {
  const number = parsedNumber(value);
  if (number === undefined || number < 0 || number > MAX_DISCOVERY_PRICE) return undefined;
  return number;
}

/**
 * 表单值 → discovery 请求对象。
 *
 * 空白字符串不写入（自动识别/不公开），显式的 0 与 false 原样写入。
 * reasoning=false 时不再携带等级字段，避免向后端发送矛盾组合。
 */
export function normalizeDiscoveryFormValues(values: ModelDiscoveryFormValues): ModelDiscovery {
  const result: ModelDiscovery = {};
  const displayName = trimmed(values.display_name);
  if (displayName) result.display_name = displayName;
  const description = trimmed(values.description);
  if (description) result.description = description;

  const contextLimit = positiveIntegerInRange(values.context_limit);
  if (contextLimit !== undefined) result.context_limit = contextLimit;
  const outputLimit = positiveIntegerInRange(values.output_limit);
  if (outputLimit !== undefined) result.output_limit = outputLimit;

  const efforts = values.reasoning === "false" ? [] : canonicalEfforts(values.reasoning_efforts);
  if (values.reasoning === "true" || (values.reasoning === "auto" && efforts.length > 0)) {
    result.reasoning = true;
  } else if (values.reasoning === "false") {
    result.reasoning = false;
  }
  if (values.supports_pdf_input !== "auto") {
    result.supports_pdf_input = values.supports_pdf_input === "true";
  }

  const inputPrice = priceInRange(values.input_price);
  if (inputPrice !== undefined) result.input_price = inputPrice;
  const outputPrice = priceInRange(values.output_price);
  if (outputPrice !== undefined) result.output_price = outputPrice;
  const cacheReadPrice = priceInRange(values.cache_read_price);
  if (cacheReadPrice !== undefined) result.cache_read_price = cacheReadPrice;

  if (values.reasoning !== "false" && efforts.length > 0) {
    result.reasoning_efforts = efforts;
    if (values.default_reasoning_effort && efforts.includes(values.default_reasoning_effort)) {
      result.default_reasoning_effort = values.default_reasoning_effort;
    }
  }

  return result;
}

/** 已保存的 discovery 也按表单同一口径归一化，用于判断用户是否改动过。 */
export function normalizeModelDiscovery(discovery?: ModelDiscovery | null): ModelDiscovery {
  return normalizeDiscoveryFormValues(discoveryToFormValues(discovery));
}

function discoveryKey(discovery: ModelDiscovery): string {
  return JSON.stringify(discovery);
}

/**
 * 生成更新/创建请求里的 discovery 字段。
 *
 * - 创建：完全空白时省略该字段（避免把未指定变成显式覆盖）。
 * - 编辑：只有内容相对原值发生变化才返回对象；内容清空后返回 `{}`，
 *   让后端显式清空；未改动返回 undefined，调用方应省略该字段以保留旧值。
 */
export function discoveryRequestPayload(
  values: ModelDiscoveryFormValues,
  options: { editing: boolean; initial?: ModelDiscovery | null },
): ModelDiscovery | undefined {
  const next = normalizeDiscoveryFormValues(values);
  if (options.editing) {
    const initial = normalizeModelDiscovery(options.initial);
    return discoveryKey(next) === discoveryKey(initial) ? undefined : next;
  }
  return Object.keys(next).length === 0 ? undefined : next;
}

/** 已显式填写的公开元数据字段数（用于折叠区标题的摘要）。 */
export function discoveryConfiguredCount(values: ModelDiscoveryFormValues): number {
  return Object.keys(normalizeDiscoveryFormValues(values)).length;
}

export function isValidTokenLimit(value: string): boolean {
  const text = trimmed(value);
  if (!text) return true;
  if (!/^\d+$/.test(text)) return false;
  const number = Number(text);
  return Number.isInteger(number) && number >= 1 && number <= MAX_DISCOVERY_TOKENS;
}

export function isValidPrice(value: string): boolean {
  const text = trimmed(value);
  if (!text) return true;
  // 允许 API 返回并回填的科学计数法（如 1e-7），但仍只接受有限非负数且不超过上限。
  if (!/^(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/.test(text)) return false;
  const number = Number(text);
  return Number.isFinite(number) && number >= 0 && number <= MAX_DISCOVERY_PRICE;
}
