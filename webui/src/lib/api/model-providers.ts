import type { PeakTerms } from "../peak";
import { apiRequest, sendJson } from "./request";

export type TierPolicy = "client" | "standard" | "prefer_fast" | "fast";

export interface ModelWithProvider {
  ID: number;
  ModelID: number;
  ProviderModel: string;
  ProviderID: number;
  ToolCall: boolean;
  TierPolicy?: TierPolicy | "";
  FastFallback?: boolean;
  StructuredOutput: boolean;
  Image: boolean;
  WithHeader: boolean;
  /** 是否为备用关联：不参与日常轮询，仅当主关联在本请求内全部不可用后接管。
   *  老接口快照可能没有该键，按 false 处理。 */
  Backup?: boolean | null;
  CustomerHeaders: Record<string, string> | null;
  ExtraBody: Record<string, unknown> | null;
  Status: boolean | null;
  Weight: number;
  InputPrice: number;
  CacheReadPrice: number;
  OutputPrice: number;
  Currency: string;
  /** 这一条关联自己的峰谷条款；null = 没配（按基础价计费）。 */
  Peak: PeakTerms | null;
}

export async function getModelProviders(modelId: number): Promise<ModelWithProvider[]> {
  return apiRequest(`/model-providers?model_id=${modelId}`);
}

export async function getModelProviderStatus(
  providerId: number,
  modelName: string,
  providerModel: string
): Promise<boolean[]> {
  const params = new URLSearchParams({
    provider_id: providerId.toString(),
    model_name: modelName,
    provider_model: providerModel
  });
  return apiRequest(`/model-providers/status?${params.toString()}`);
}

type AssociationPayload<Policy extends TierPolicy | "" = TierPolicy> = {
  model_id: number;
  provider_name: string;
  provider_id: number;
  tool_call: boolean;
  tier_policy?: Policy;
  fast_fallback?: boolean;
  structured_output: boolean;
  image: boolean;
  with_header: boolean;
  customer_headers: Record<string, string>;
  extra_body: Record<string, unknown>;
  weight: number;
  input_price: number;
  cache_read_price: number;
  output_price: number;
  currency: string;
  /** null 落库为 NULL。更新时省略也会显式清空（GORM 结构体更新会跳过 nil），保留条款必须传值。 */
  peak: PeakTerms | null;
};

export async function createModelProvider(association: AssociationPayload): Promise<ModelWithProvider> {
  return sendJson("/model-providers", "POST", association);
}

export async function updateModelProvider(
  id: number,
  association: Partial<AssociationPayload<TierPolicy | "">>
): Promise<ModelWithProvider> {
  return sendJson(`/model-providers/${id}`, "PUT", association);
}

interface ModelMetadataFields {
  tool_call: boolean | null;
  structured_output: boolean | null;
  image: boolean | null;
  input_price: number | null;
  cache_read_price: number | null;
  output_price: number | null;
  context_limit?: number;
  output_limit?: number;
}

/**
 * 一次模型元数据建议查询（GET /api/model-providers/metadata）。
 *
 * 三个能力与三档价格都是 `boolean | null` / `number | null`，**null 是"源未
 * 提供"**，与 false / 0 是两件事：预填遇到 null 不动表单里对应那一格，遇到
 * false 才写"不支持"。把两者合并会在用户没配置过的关联上留下一堆断言。
 *
 * `candidates` 只在 matched=false 时出现，且**不可自动填写**——它说的是
 * "你要的那个上游没有这个模型，但别家有同名的"，用不用由用户点"采用"决定。
 */
export interface ModelMetadataCandidate extends ModelMetadataFields {
  source: string;
  provider: string;
  provider_name: string;
  model: string;
  currency: string;
  /** 这条候选的协议与当前上游一致，列表里排前面 */
  same_protocol: boolean;
}

export interface ModelMetadataSuggestion extends ModelMetadataFields {
  matched: boolean;
  /** 仅作为渠道参考报价，须用户明确采用，不自动写入价格。 */
  price_reference_only?: boolean;
  /** matched=false 时才有：no_provider_match / no_model_match / catalog_unavailable / deprecated_model */
  reason?: string;
  /** 本次是按数据源里的哪个上游查的 */
  source?: string;
  provider?: string;
  provider_name?: string;
  /** 上游对齐命中的步：base_url / host_alias / type_fallback */
  provider_match_rule?: string;
  /** 源里的模型 id（不是用户填的那个），用来核对归一化是否合理 */
  model?: string;
  /** 模型 id 命中的归一化步：exact / case / models_prefix / suffix_strip / date_strip / dot_dash */
  match_rule?: string;
  /** 源标出的生命周期：空 / deprecated / beta */
  status?: string;
  /** 只有确实写了至少一档价格时才连带写币种 */
  currency?: string;
  candidates?: ModelMetadataCandidate[];
}

export async function getModelMetadata(providerId: number, providerModel: string): Promise<ModelMetadataSuggestion> {
  const params = new URLSearchParams({
    provider_id: providerId.toString(),
    provider_model: providerModel,
  });
  return apiRequest(`/model-providers/metadata?${params.toString()}`);
}

export async function updateModelProviderStatus(id: number, status: boolean): Promise<ModelWithProvider> {
  return sendJson(`/model-providers/${id}/status`, "PATCH", { status });
}

export async function deleteModelProvider(id: number): Promise<void> {
  await apiRequest(`/model-providers/${id}`, { method: "DELETE" });
}

/**
 * 连通性测试的返回体。
 *
 * 后端把上游的响应原样透传：`message` 里是上游的原始文本（可能是一句 ok/error，
 * 也可能是一整段 JSON），形状随渠道而变，这里只声明界面真正读到的字段。
 * 它此前是 `any`，于是"读了一个不存在的字段"这件事没人管得住。
 */
export interface ConnectivityTestResult {
  /** 上游原文，后端 `common.Response.Message` 固定是 string */
  message?: string;
  /** 仅测试请求本身失败时由前端填入，可能包着任意异常对象 */
  error?: unknown;
  [key: string]: unknown;
}

export async function testModelProvider(id: number): Promise<ConnectivityTestResult> {
  return apiRequest(`/test/${id}`);
}
