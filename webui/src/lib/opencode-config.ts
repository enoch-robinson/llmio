export type OpenCodeProtocol = "responses" | "chat-completions";

export const OPENCODE_SCHEMA = "https://opencode.ai/config.json";
export const OPENCODE_PROVIDER_ID = "llmio";
export const OPENCODE_PROVIDER_NAME = "LLMIO";
export const OPENCODE_API_KEY_ENV = "LLMIO_API_KEY";

export const OPENCODE_PACKAGES: Record<OpenCodeProtocol, string> = {
  responses: "@opencode/ai/providers/openai-compatible/responses",
  "chat-completions": "@opencode/ai/providers/openai-compatible",
};

export type OpenCodeConfigInput = {
  baseURL: string;
  models: string[];
  limits?: ReadonlyMap<string, { context?: number; output?: number }>;
  defaultModel?: string;
  protocol?: OpenCodeProtocol;
};

export type OpenCodeConfig = {
  $schema: string;
  model: string;
  providers: Record<
    string,
    {
      name: string;
      env: string[];
      package: string;
      settings: { baseURL: string };
      models: Record<string, { limit?: { context?: number; output?: number } }>;
    }
  >;
};

export type OpenCodeConfigErrorCode =
  | "base_url_required"
  | "base_url_invalid"
  | "base_url_protocol"
  | "base_url_credentials"
  | "base_url_query"
  | "unsupported_protocol"
  | "models_required"
  | "default_model_not_selected";

export class OpenCodeConfigError extends Error {
  readonly code: OpenCodeConfigErrorCode;

  constructor(code: OpenCodeConfigErrorCode, message: string) {
    super(message);
    this.name = "OpenCodeConfigError";
    this.code = code;
  }
}

function fail(code: OpenCodeConfigErrorCode, message: string): never {
  throw new OpenCodeConfigError(code, message);
}

/**
 * 规范化 OpenCode 的 baseURL，并拒绝把凭据写进地址。
 *
 * 用户可能从浏览器地址栏或反向代理配置里直接复制地址，因此这里只接受
 * 干净的 http(s) 地址：用户名/密码、查询参数和片段都会进入配置文件或日志，
 * 不能当作访问地址的一部分。
 */
export function normalizeOpenCodeBaseURL(value: string): string {
  const trimmed = value.trim();
  if (!trimmed) fail("base_url_required", "baseURL is required");

  let url: URL;
  try {
    url = new URL(trimmed);
  } catch {
    fail("base_url_invalid", "baseURL must be a valid absolute URL");
  }

  const loopback = ["localhost", "[::1]"].includes(url.hostname)
    || /^127(?:\.\d{1,3}){3}$/.test(url.hostname);
  if (url.protocol !== "https:" && !(url.protocol === "http:" && loopback)) {
    fail("base_url_protocol", "Remote gateways require HTTPS");
  }
  if (!url.hostname) {
    fail("base_url_invalid", "baseURL must include a hostname");
  }
  if (url.username || url.password) {
    fail("base_url_credentials", "baseURL must not contain credentials");
  }
  if (url.search || url.hash) {
    fail("base_url_query", "baseURL must not contain query or fragment");
  }

  return url.toString().replace(/\/+$/, "");
}

function normalizeModels(models: string[]): string[] {
  const result: string[] = [];
  const seen = new Set<string>();
  for (const raw of models) {
    const model = raw.trim();
    if (!model || seen.has(model)) continue;
    seen.add(model);
    result.push(model);
  }
  if (result.length === 0) {
    fail("models_required", "At least one model is required");
  }
  return result;
}

/**
 * 按网关 Key 的模型权限生成 OpenCode V2 自定义提供商配置。
 *
 * 输入刻意不包含真实密钥：凭据只通过 env 里的环境变量名引用，生成结果
 * 永远不会携带 Key 本身。
 */
export function buildOpenCodeConfig(input: OpenCodeConfigInput): OpenCodeConfig {
  const baseURL = normalizeOpenCodeBaseURL(input.baseURL);
  const models = normalizeModels(input.models);
  const protocol = input.protocol ?? "responses";
  if (!Object.hasOwn(OPENCODE_PACKAGES, protocol)) {
    fail("unsupported_protocol", "Unsupported OpenCode protocol");
  }

  const requestedDefault = input.defaultModel?.trim();
  const defaultModel = requestedDefault || models[0];
  if (!models.includes(defaultModel)) {
    fail("default_model_not_selected", "Default model must be one of the selected models");
  }

  const modelMap = Object.fromEntries(models.map((model) => {
    const known = input.limits?.get(model);
    const limit: { context?: number; output?: number } = {};
    if (known?.context && known.context > 0) limit.context = known.context;
    if (known?.output && known.output > 0) limit.output = known.output;
    return [model, Object.keys(limit).length ? { limit } : {}];
  }));

  return {
    $schema: OPENCODE_SCHEMA,
    model: `${OPENCODE_PROVIDER_ID}/${defaultModel}`,
    providers: {
      [OPENCODE_PROVIDER_ID]: {
        name: OPENCODE_PROVIDER_NAME,
        env: [OPENCODE_API_KEY_ENV],
        package: OPENCODE_PACKAGES[protocol],
        settings: { baseURL },
        models: modelMap,
      },
    },
  };
}

export function serializeOpenCodeConfig(config: OpenCodeConfig): string {
  return `${JSON.stringify(config, null, 2)}\n`;
}

export function buildOpenCodeConfigText(input: OpenCodeConfigInput): string {
  return serializeOpenCodeConfig(buildOpenCodeConfig(input));
}
