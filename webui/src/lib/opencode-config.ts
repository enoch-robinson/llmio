export type OpenCodeProtocol = "responses" | "chat-completions"

export const OPENCODE_PACKAGES = {
  responses: "@opencode/ai/providers/openai-compatible/responses",
  "chat-completions": "@opencode/ai/providers/openai-compatible",
}

export type OpenCodeConfigErrorCode =
  | "base_url_required"
  | "base_url_invalid"
  | "base_url_protocol"
  | "base_url_credentials"
  | "base_url_query"
  | "unsupported_protocol"
  | "invalid_id"
  | "invalid_name"

export class OpenCodeConfigError extends Error {
  readonly code: OpenCodeConfigErrorCode
  constructor(code: OpenCodeConfigErrorCode) {
    super(code)
    this.code = code
  }
}

export function normalizeOpenCodeBaseURL(value: string): string {
  const trimmed = value.trim()
  if (!trimmed) throw new OpenCodeConfigError("base_url_required")
  let url: URL
  try {
    url = new URL(trimmed)
  } catch {
    throw new OpenCodeConfigError("base_url_invalid")
  }
  if (!url.hostname || /[{}\\]/.test(trimmed)) throw new OpenCodeConfigError("base_url_invalid")
  const loopback = ["localhost", "[::1]"].includes(url.hostname) || /^127(?:\.\d{1,3}){3}$/.test(url.hostname)
  if (url.protocol !== "https:" && !(url.protocol === "http:" && loopback)) {
    throw new OpenCodeConfigError("base_url_protocol")
  }
  if (url.username || url.password) throw new OpenCodeConfigError("base_url_credentials")
  if (/[?#]/.test(trimmed)) throw new OpenCodeConfigError("base_url_query")
  return url.toString().replace(/\/+$/, "")
}

export function suggestProviderID(name: string): string {
  const slug = name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "")
  return !slug || slug === "llmio" ? "llmio" : `llmio-${slug.replace(/^llmio-/, "")}`
}

// 只生成一个 providers 属性，不接受密钥、模型清单或顶层配置。
export function buildOpenCodeProvider(input: {
  id: string
  name: string
  baseURL: string
  protocol: OpenCodeProtocol
}) {
  const { id, protocol } = input
  const name = input.name.trim()
  if (!/^llmio(?:-[a-z0-9]+)*$/.test(id)) throw new OpenCodeConfigError("invalid_id")
  if (!name || name.length > 80 || /[{}\p{Cc}]/u.test(name)) throw new OpenCodeConfigError("invalid_name")
  if (!Object.hasOwn(OPENCODE_PACKAGES, protocol)) throw new OpenCodeConfigError("unsupported_protocol")
  const baseURL = normalizeOpenCodeBaseURL(input.baseURL)
  const prefix = new URL(baseURL).pathname.replace(/\/+$/, "")
  const mode = protocol === "responses" ? "responses" : "chat"
  const env = `${id.toUpperCase().replaceAll("-", "_")}_API_KEY`
  const provider = {
    name,
    package: OPENCODE_PACKAGES[protocol],
    env: [env],
    settings: { baseURL },
    discovery: { format: "litellm", path: `${prefix}/discovery/${mode}/model/info` },
  }
  return { provider, env, text: `${JSON.stringify(id)}: ${JSON.stringify(provider, null, 2)}` }
}
