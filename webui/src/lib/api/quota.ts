import type {
  QuotaConfig,
  QuotaConfigResponse,
  QuotaRunResult,
  QuotaSource,
  QuotaTestResult,
} from "../quota";
import { apiRequest, sendJson, withQuery } from "./request";

/** 读配置（含内置适配器清单、配置文件路径、写权限开关）。 */
export async function getQuotaConfig(): Promise<QuotaConfigResponse> {
  return apiRequest("/quota/config");
}

/** 缓存时长和告警阈值独立于数据源保存，调整阈值不应写入数据源。 */
export async function updateQuotaConfig(
  cfg: Pick<QuotaConfig, "refreshInterval" | "warningAt">
): Promise<QuotaConfig> {
  return sendJson("/quota/config", "PUT", cfg);
}

/** 新增数据源。不带 id 时由服务端生成。 */
export async function createQuotaSource(source: QuotaSource): Promise<QuotaSource> {
  return sendJson("/quota/sources", "POST", source);
}

/** 更新数据源。按 id 命中已有项。 */
export async function updateQuotaSource(source: QuotaSource): Promise<QuotaSource> {
  return sendJson("/quota/sources", "PUT", source);
}

export async function deleteQuotaSource(id: string): Promise<void> {
  return apiRequest(`/quota/sources/${encodeURIComponent(id)}`, { method: "DELETE" });
}

/** force 忽略缓存；ids 为空时省略该参数，运行所有启用源。 */
export async function runQuotaSources(
  opts: { force?: boolean; ids?: string[] } = {}
): Promise<QuotaRunResult> {
  const params = new URLSearchParams();
  if (opts.force) params.append("force", "true");
  if (opts.ids?.length) params.append("ids", opts.ids.join(","));
  return apiRequest(withQuery("/quota/run", params), { method: "POST" });
}

/** 只刷一个数据源，其余走缓存。 */
export async function refreshQuotaSource(id: string): Promise<QuotaRunResult> {
  return apiRequest(`/quota/sources/${encodeURIComponent(id)}/refresh`, { method: "POST" });
}

/**
 * 试跑一个**未保存**的数据源。不落盘、不写缓存，只读模式下也开放。
 */
export async function testQuotaSource(source: QuotaSource): Promise<QuotaTestResult> {
  return sendJson("/quota/test", "POST", source);
}
