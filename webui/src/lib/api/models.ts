import { apiRequest, pageParams, sendJson, withQuery, type PageQuery, type PaginatedResponse } from "./request";

/** 模型对外公开的可选元数据；未出现的字段表示自动识别或不公开。 */
export interface ModelDiscovery {
  display_name?: string;
  description?: string;
  context_limit?: number;
  output_limit?: number;
  reasoning?: boolean;
  supports_pdf_input?: boolean;
  input_price?: number;
  output_price?: number;
  cache_read_price?: number;
  reasoning_efforts?: string[];
  default_reasoning_effort?: string;
}

export interface Model {
  ID: number;
  Name: string;
  Remark: string;
  MaxRetry: number;
  TimeOut: number;
  Strategy: string;
  Breaker?: boolean | null;
  // 优先匹配相同协议。null/undefined = 没配过（转换功能上线前建的模型），
  // 后端按"开"处理
  PreferDirect?: boolean | null;
  DisplayOrder?: number;
  /** 公开元数据；后端 JSON 键为小写 discovery，null/undefined 表示未配置，{} 表示显式清空。 */
  discovery?: ModelDiscovery | null;
}

export type ModelQuery = PageQuery & {
  search?: string;
  strategy?: string;
};

export async function getModels(params: ModelQuery = {}): Promise<PaginatedResponse<Model>> {
  const searchParams = pageParams(params);
  if (params.search) searchParams.append("search", params.search);
  if (params.strategy) searchParams.append("strategy", params.strategy);
  return apiRequest(withQuery("/models", searchParams));
}

export type ModelSummary = Model & { association_count: number };

export function getModelsWithCounts() {
  return apiRequest<ModelSummary[]>('/models/select?with_counts=1');
}

export async function getModelOptions(...types: string[]): Promise<Model[]> {
  const query = new URLSearchParams();
  for (const type of types) query.append("type", type);
  return apiRequest(withQuery("/models/select", query));
}

type OpenCodeMetadata = Record<string, {
  context: number;
  output: number;
  tools: boolean;
  efforts: string[];
  default_effort: string;
}>;

interface OpenCodeCatalog {
  responses: string[];
  chat: string[];
  anthropic?: string[];
  metadata?: {
    responses: OpenCodeMetadata;
    chat: OpenCodeMetadata;
    anthropic?: OpenCodeMetadata;
  };
}

/** 按指定 Auth Key 的实际模型发现结果分协议列出逻辑模型名。 */
export interface OpenCodeModels extends OpenCodeCatalog {
  native?: OpenCodeCatalog;
}

export async function getOpenCodeModels(id: number): Promise<OpenCodeModels> {
  return apiRequest(`/models/opencode/${id}?details=1`);
}

type ModelPayload = {
  name: string;
  remark: string;
  max_retry: number;
  time_out: number;
  strategy: string;
  breaker: boolean;
  prefer_direct: boolean;
  discovery?: ModelDiscovery;
};

export async function createModel(model: ModelPayload): Promise<Model> {
  return sendJson("/models", "POST", model);
}

export async function updateModel(id: number, model: Partial<ModelPayload>): Promise<Model> {
  return sendJson(`/models/${id}`, "PUT", model);
}

export async function updateModelOrder(modelIds: number[]): Promise<{ updated: number }> {
  return sendJson("/models/order", "PATCH", { model_ids: modelIds });
}

export async function deleteModel(id: number): Promise<void> {
  await apiRequest(`/models/${id}`, { method: "DELETE" });
}
