import { apiRequest, pageParams, sendJson, withQuery, type PageQuery, type PaginatedResponse } from "./request";

export interface ChatLog {
  ID: number;
  CreatedAt: string;
  Name: string;
  TraceID: string;
  SessionID?: string;
  /** 后端 PascalCase；0 表示管理台 TOKEN，缺省时不得默认成 0 */
  AuthKeyID?: number;
  ProviderModel: string;
  ProviderName: string;
  Status: string;
  Style: string;
  // upstream_style 实际使用的上游协议。与 Style 不同即说明这次请求经过了协议转换
  // （见 service/bridge.go）；同协议直连时后端给空值（omitempty）。
  upstream_style?: string;
  // bridge_notes 转换过程中有损的地方，逗号分隔的短码（如 dropped_seed）。
  // 码表见 bridge/bridge.go 的 Note 常量，界面按 logs:bridge.notes.<码> 查译文。
  bridge_notes?: string;
  UserAgent: string;
  RemoteIP?: string;
  Error: string;
  Retry: number;
  ProxyTime: number;
  FirstChunkTime: number;
  ChunkTime: number;
  Tps: number;
  ChatIO: boolean;
  // 本次响应是否由备用关联提供：主关联在本请求内全部失败出局后降级接管
  // （见 service/chat.go 的分池逻辑）。老行（回填前）后端也给 false。
  Backup?: boolean;
  Size: number;
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
  prompt_tokens_details?: PromptTokensDetails;
  key_name: string;
  input_price: number;
  cache_read_price: number;
  output_price: number;
  currency: string;
}

type OutboundComparison = "same" | "different" | "absent" | "unknown";

export interface PromptTokensDetails {
  cached_tokens?: number;
  cache_write_tokens?: number;
  cache_write_tokens_details?: {
    ttl_30m_tokens?: number;
    ttl_12h_tokens?: number;
  };
  cache_unreported?: boolean;
  cache_invalid?: boolean;
  stream_terminal?: "completed" | "incomplete" | "failed" | "unconfirmed";
  responses_diagnostic?: {
    key_present?: boolean;
    upstream_key_present?: boolean;
    key_changed?: boolean;
    session_header_present?: boolean;
    random_fallback?: boolean;
    session_source?: "body" | "header" | "root" | "random" | "custom" | "none" | "mixed";
    previous_key?: OutboundComparison;
    previous_header?: OutboundComparison;
    tools?: OutboundComparison;
    instructions?: OutboundComparison;
    reasoning?: OutboundComparison;
    history?: "same" | "append" | "different" | "unknown";
  };
  cache_diagnostic?: {
    session_policy: "passthrough" | "affinity";
    key_present: boolean;
    upstream_key_present: boolean;
    key_changed?: boolean;
    session_header_applied: boolean;
    cache_mode: "implicit" | "explicit" | "unknown";
    explicit_breakpoints: number;
    skip_reason?: "protected" | "missing_key" | "invalid_key";
  };
}

export interface ChatIO {
  ID: number;
  CreatedAt: string;
  UpdatedAt: string;
  DeletedAt?: unknown;
  LogId: number;
  Input: string;
  OfString?: string | null;
  OfStringArray?: string[] | null;
  Style?: string;
}

export interface LogsResponse extends PaginatedResponse<ChatLog> {
  /** 无时间范围的第一页会额外前置至多 100 条在途记录，不计入历史分页。 */
  data: ChatLog[];
  /** 符合条件的在途总数（仅在第一页无时间范围时统计）。 */
  inflight_total?: number;
}

export async function getUserAgents(): Promise<string[]> {
  return apiRequest("/user-agents");
}

/**
 * 日志里出现过的上游模型名（`chat_logs.provider_model` 去重值）。
 *
 * 与 `getModelOptions()`（本地配置的别名表）不是一回事：下拉里得是**观测到**
 * 的上游模型 id，否则筛选项和分组名对不上。
 */
export async function getObservedProviderModels(): Promise<string[]> {
  return apiRequest("/provider-models");
}

export async function getLogs(
  page: number = 1,
  pageSize: number = 20,
  filters: {
    name?: string;
    providerModel?: string;
    providerName?: string;
    status?: string;
    style?: string;
    authKeyId?: string;
    traceId?: string;
    sessionId?: string;
    id?: string;
    from?: string;
    to?: string;
    ua?: string;
    ua_exact?: string[];
  } = {},
  signal?: AbortSignal
): Promise<LogsResponse> {
  const params = new URLSearchParams();
  params.append("page", page.toString());
  params.append("page_size", pageSize.toString());

  if (filters.name) params.append("name", filters.name);
  if (filters.providerModel) params.append("provider_model", filters.providerModel);
  if (filters.providerName) params.append("provider_name", filters.providerName);
  if (filters.status) params.append("status", filters.status);
  if (filters.style) params.append("style", filters.style);
  if (filters.authKeyId) params.append("auth_key_id", filters.authKeyId);
  if (filters.traceId) params.append("trace_id", filters.traceId);
  if (filters.sessionId) params.append("session_id", filters.sessionId);
  if (filters.id) params.append("id", filters.id);
  if (filters.from) params.append("from", filters.from);
  if (filters.to) params.append("to", filters.to);
  if (filters.ua_exact?.length) {
    for (const value of filters.ua_exact) params.append("ua_exact", value);
  } else if (filters.ua) {
    params.append("ua", filters.ua);
  }

  return apiRequest(`/logs?${params.toString()}`, { signal });
}

/**
 * 取单条日志。
 *
 * 复用列表端点的 `id` 过滤（后端已支持），而不是新增单条端点——
 * 对比页一次最多取 6 条，代价可接受，换来的是后端接口面不再扩大。
 * 查不到时返回 null，由调用方决定如何呈现（对比页会明确列出"该条已不存在"）。
 */
export async function getLogById(id: number): Promise<ChatLog | null> {
  const res = await getLogs(1, 1, { id: String(id) });
  return res.data[0] ?? null;
}

export async function getChatIO(logId: number): Promise<ChatIO> {
  return apiRequest(`/logs/${logId}/chat-io`);
}

export interface CleanLogsResult {
  deleted_count: number;
}

export async function cleanLogs(params: {
  type: "count" | "days";
  value: number;
}): Promise<CleanLogsResult> {
  return sendJson("/logs/cleanup", "POST", params);
}

export interface LogCleanupRecord {
  ID: number;
  CreatedAt: string;
  RetentionDays: number;
  DeletedCount: number;
  DurationMs: number;
  Source: string;
  Type: string;
}

export async function getCleanupHistory(params: PageQuery = {}): Promise<PaginatedResponse<LogCleanupRecord>> {
  return apiRequest(withQuery("/logs/cleanup/history", pageParams(params)));
}
