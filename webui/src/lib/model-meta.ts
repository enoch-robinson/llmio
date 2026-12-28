import { apiRequest, type ModelDiscovery } from "./api"

/**
 * 管理端按逻辑模型名预览到的公开元数据。
 *
 * 这里只收公开能力字段：不含显示名、说明、价格、备注或上游私有信息。
 * 未出现的字段表示未知，不能当成明确不支持。
 */
export interface ResolvedModelMetadata extends Pick<ModelDiscovery,
  | "context_limit"
  | "output_limit"
  | "reasoning"
  | "supports_pdf_input"
  | "reasoning_efforts"
  | "default_reasoning_effort"
> {
  matched: boolean
  reason?: string
  source?: string
  model?: string

  /** 后端目录仍在准备：当前可能带部分结果，前端会延迟有限次重试。 */
  preparing?: boolean
}

export type ResolveModelMetadataInput = {
  name: string
}

/**
 * 按名称解析公开元数据（只读管理端接口）。
 *
 * 逻辑模型名只发给本地 llmio 后端，由后端按名称匹配已启用的通用目录；
 * 前端不直接把名称发给任何第三方目录。
 */
export async function resolveModelMetadata(name: string): Promise<ResolvedModelMetadata> {
  const result = await apiRequest<ResolvedModelMetadata>("/model-meta/resolve", {
    method: "POST",
    body: JSON.stringify({ name } satisfies ResolveModelMetadataInput),
  })
  return result ?? { matched: false }
}
