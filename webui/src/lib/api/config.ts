import { apiRequest, sendJson } from "./request";

export interface SystemConfig {
  enable_smart_routing: boolean;
  success_rate_weight: number;
  response_time_weight: number;
  decay_threshold_hours: number;
  min_weight: number;
}

export interface AnthropicCountTokens {
  base_url: string;
  api_key: string;
  version: string;
}

export interface LogCleanupPolicy {
  enabled: boolean;
  retention_days: number;
}

/**
 * 「模型 × 上游」关联弹窗里自动填写模型能力与价格的策略。
 *
 * 默认值见 `defaultModelAutofillPolicy`：**enabled 为 true**。这与日志清理那类
 * 「默认关闭」不同——自动填写只往用户正看着的表单里预填值，不落库、不改变
 * 运行中的服务，保存前始终有机会逐项复核。
 */
export interface ModelAutofillPolicy {
  /** 总开关：关闭后关联弹窗不再自动预填 */
  enabled: boolean;
  /** 是否改写已有值。默认 false：只补空，不动用户已经确认过的能力与价格 */
  overwrite: boolean;
  /** 是否给已废弃（deprecated）的模型建议。默认 false */
  allow_deprecated: boolean;
  /**
   * 按序尝试的数据源；留空用推荐值
   * ["vercel", "huggingface", "models.dev", "litellm"]。
   * 项目规定不直连 OpenRouter，仍经由现有聚合目录获取；vercel 与 huggingface
   * 仅在各自官方主机按需直查专属公开源，其余渠道不会因此增加请求。
   * 旧库已保存的显式顺序保持原样，不会被重排。
   */
  sources: string[];
}

export const defaultModelAutofillPolicy: ModelAutofillPolicy = {
  enabled: true,
  overwrite: false,
  allow_deprecated: false,
  sources: ["vercel", "huggingface", "models.dev", "litellm"],
};

export interface ConfigResponse {
  key: string;
  value: string;
}

export const configAPI = {
  getConfig: (key: string) =>
    apiRequest<ConfigResponse>(`/config/${key}`),

updateConfig: (key: string, data: unknown) =>
    sendJson<ConfigResponse>(`/config/${key}`, "PUT", { value: JSON.stringify(data) }),
};

export async function testCountTokens(): Promise<void> {
  return apiRequest("/test/count_tokens");
}
