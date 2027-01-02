import { apiRequest, withQuery } from "./request";

// 单端点返回一个时间切片的全部视图：趋势、五维下钻、延迟分布、错误分析、
// 排行榜。之所以不按维度拆成多个端点，是为了让一次请求对应一个切片——
// 前端「筛选行作用于其下所有图表」的约定因此天然成立，不会出现各图之间
// 因分别请求而产生的时间窗漂移。
//
// 字段名与后端 service/stats.go 的 json tag 一一对应，改后端务必同步这里。

export interface StatsKPI {
  total: number;
  success: number;
  failed: number;
  running: number;
  /** success + failed，**不含 running**（在途请求不该拉低成功率） */
  finished: number;
  successRate: number;
  promptTokens: number;
  completionTokens: number;
  totalTokens: number;
  cachedTokens: number;
  cacheHitRate: number;
  cost: number;
  currency: string;
  /**
   * 当前切片包含多个币种时为 true：cost 等仍保留 API 兼容的原始数值，
   * 但不是可用金额，也不是被置 0；不能跨币种合计、展示或排序。
   */
  mixedCurrency?: boolean;
  costByCurrency?: Record<string, number>;
  unassignedCostCount?: number;
  totalRetries: number;
  /** 平均每请求重试次数。不是比率——该值可以大于 1 */
  avgRetries: number;
}

interface UsageMetrics {
  total: number;
  success: number;
  error: number;
  running: number;
  prompt: number;
  completion: number;
  /** prompt 中命中缓存的部分，供 Token 构成图拆出"非缓存输入" */
  cached: number;
  /** 兼容旧接口的成本；混币时不可用。 */
  cost: number;
  avgTps: number;
  avgFirstChunkMs: number;
}

export interface TrendPoint extends UsageMetrics {
  costByCurrency?: Record<string, number>;
  /** 桶起点，Unix 毫秒 */
  ts: number;
  tokens: number;
}

export interface GroupStat extends UsageMetrics {
  name: string;
  /**
   * 联合维度（`byModelProvider` / `byProviderModel`）的分量字段，**按内容命名**：
   * `provider` 一律装提供商名；`model` 装模型一侧——`byModelProvider` 里是
   * 请求名（历史契约），`byProviderModel` 里是上游模型名。其余维度留空。
   * 行名（`name`）是两个分量的拼接，但表格归组不能拿拼好的字符串去拆：
   * 分量名里本身就可能带分隔符。
   */
  model?: string;
  provider?: string;
  successRate: number;
  totalTokens: number;
  cacheHitRate: number;
  maxTps: number;
  /** 最近秩分位，非插值 */
  p95FirstChunkMs: number;
  avgProxyMs: number;
  retries: number;
}

export interface ErrorSample {
  id: number;
  createdAt: number;
  error: string;
}

export interface ErrorGroup {
  type: string;
  code: string;
  count: number;
  providers: { name: string; count: number }[];
  models: { name: string; count: number }[];
  samples: ErrorSample[];
}

export interface Histogram {
  edges: number[];
  counts: number[];
  total: number;
}

export interface LatencyStat {
  p50: number;
  p90: number;
  p95: number;
  p99: number;
  avg: number;
  max: number;
  histogram?: Histogram;
}

export interface StatsLogRow {
  id: number;
  createdAt: number;
  /** 上游模型名（后端 provider_model）；与请求名不同时并列显示 */
  model: string;
  /** 请求名（后端 chat_logs.name），与 model 相同时后端不返回 */
  requestName?: string;
  provider: string;
  keyName: string;
  tps: number;
  firstChunkMs: number;
  completionTokens: number;
  promptTokens: number;
  error?: string;
  retry: number;
}

export interface StatsResult {
  /** 网关当前的在途数量，独立于历史窗口与筛选。 */
  liveInFlight: number;
  generatedAt: number;
  bucketMs: number;
  /** 命中单次扫描上限时为 true，说明时间窗太宽，数字可能不完整 */
  truncated: boolean;
  range: { from: number; to: number };
  kpi: StatsKPI;
  trend: TrendPoint[];
  byModel: GroupStat[];
  byProvider: GroupStat[];
  /** 模型×上游的联合分布。两个边际分布推不出它来，见 service/stats.go。 */
  byModelProvider: GroupStat[];
  /** 提供商 × 上游模型的联合分布："哪家提供商的哪个模型在吃 token"。
   *  JSON 字段名沿用后端契约（byProviderModel），不随展示叫法变。 */
  byProviderModel: GroupStat[];
  byKey: GroupStat[];
  byName: GroupStat[];
  byUa: GroupStat[];
  errors: ErrorGroup[];
  errorTrend: TrendPoint[];
  latency: { firstChunk: LatencyStat; tps: LatencyStat; proxyMs: LatencyStat };
  topTps: StatsLogRow[];
  slowest: StatsLogRow[];
  recentErrors: StatsLogRow[];
}

export interface StatsQuery {
  /** Unix 秒/毫秒、RFC3339 或 YYYY-MM-DD，后端都接受 */
  from?: string;
  to?: string;
  /** 分桶档位，缺省 auto */
  granularity?: string;
  provider?: string;
  model?: string;
  name?: string;
  status?: string;
  ua?: string;
  ua_exact?: string[];
  key_id?: string;
}

/**
 * 分析聚合。
 *
 * `signal` 用来取消在途请求：分析页在慢库上一次要几十秒，用户改完筛选后，
 * 上一笔的结果晚到会把新结果盖掉（数字看起来"闪一下又变回去"）。
 * 取消是正常流程，调用方不要把 AbortError 当失败展示。
 */
export async function getStats(query: StatsQuery = {}, signal?: AbortSignal): Promise<StatsResult> {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) {
    if (Array.isArray(value)) {
      for (const item of value) params.append(key, item);
    } else if (value !== undefined && value !== null && value !== "") {
      params.append(key, value);
    }
  }
  return apiRequest(withQuery("/metrics/stats", params), { signal });
}

export async function getStatsGranularities(): Promise<string[]> {
  return apiRequest("/metrics/granularities");
}
