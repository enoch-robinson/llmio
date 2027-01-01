export type OpenCodeProtocol = "responses" | "chat-completions" | "anthropic"

export const OPENCODE_PACKAGES = {
  responses: "@opencode/ai/providers/openai-compatible/responses",
  "chat-completions": "@opencode/ai/providers/openai-compatible",
  anthropic: "@opencode/ai/providers/anthropic-compatible",
}

const protocolNames = {
  responses: "Responses",
  "chat-completions": "Chat Completions",
  anthropic: "Anthropic",
}

type ProviderInput = {
  id: string
  name: string
  baseURL: string
}

export type OpenCodeProvider = {
  name: string
  package: string
  env: string[]
  settings: { baseURL: string }
  discovery: { format: string; path: string }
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

export function buildOpenCodeProviders(input: ProviderInput & {
  protocols: OpenCodeProtocol[]
  nativeOnly: boolean
}) {
  const { id, nativeOnly } = input
  const name = input.name.trim()
  if (!/^llmio(?:-[a-z0-9]+)*$/.test(id)) throw new OpenCodeConfigError("invalid_id")
  if (!name || name.length > 80 || /[{}\p{Cc}]/u.test(name)) throw new OpenCodeConfigError("invalid_name")
  const protocols = [...new Set(input.protocols)]
  if (!protocols.length || protocols.some(protocol => !Object.hasOwn(OPENCODE_PACKAGES, protocol))) {
    throw new OpenCodeConfigError("unsupported_protocol")
  }

  const baseURL = normalizeOpenCodeBaseURL(input.baseURL)
  const { origin, pathname } = new URL(baseURL)
  const path = pathname.replace(/\/+$/, "")
  const openAIPath = path.replace(/\/anthropic\/v1$/, "/v1")
  const anthropicPath = path.replace(/\/(?:(?:openai|anthropic)\/)?v1$/, "") + "/anthropic/v1"
  const env = `${id.toUpperCase().replaceAll("-", "_")}_API_KEY`
  const multiple = protocols.length > 1
  const providers: Record<string, OpenCodeProvider> = {}
  for (const protocol of protocols) {
    const suffix = protocol === "chat-completions" ? "chat" : protocol
    const providerID = multiple ? `${id}-${suffix}` : id
    const anthropic = protocol === "anthropic"
    const discovery = anthropic ? `${anthropicPath}/discovery` : `${openAIPath}/discovery/${suffix}`
    providers[providerID] = {
      name: multiple ? `${name} (${protocolNames[protocol]})` : name,
      package: OPENCODE_PACKAGES[protocol],
      env: [env],
      settings: { baseURL: origin + (anthropic ? anthropicPath : openAIPath) },
      discovery: { format: "litellm", path: `${discovery}${nativeOnly ? "/native" : ""}/model/info` },
    }
  }
  const text = Object.entries(providers)
    .map(([key, provider]) => `${JSON.stringify(key)}: ${JSON.stringify(provider, null, 2)}`)
    .join(",\n")
  const configText = JSON.stringify({ providers }, null, 2)
  return { providers, text, configText, env }
}

export function buildOpenCodeProvider(input: ProviderInput & { protocol: OpenCodeProtocol }) {
  const { providers, text, env } = buildOpenCodeProviders({ ...input, protocols: [input.protocol], nativeOnly: false })
  return { provider: providers[input.id], env, text }
}
