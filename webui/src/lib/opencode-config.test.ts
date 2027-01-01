// @vitest-environment node
import { describe, expect, it } from "vitest"
import {
  buildOpenCodeProvider,
  buildOpenCodeProviders,
  normalizeOpenCodeBaseURL,
  suggestProviderID,
  type OpenCodeProtocol,
} from "./opencode-config"

const input = {
  name: "LLMIO-HK", id: "llmio-hk", protocol: "responses" as const,
  baseURL: "https://gateway.example.com/proxy/openai/v1/",
}

describe("OpenCode 批量生成", () => {
  const protocols: OpenCodeProtocol[] = ["responses", "chat-completions", "anthropic"]
  const batch = { ...input, protocols, nativeOnly: false }

  it("完整文件与可插入片段共用有序的 providers，不导出密钥和静态模型", () => {
    const source = { ...batch, key: "private", models: ["legacy"] }
    const { providers, text, configText, env } = buildOpenCodeProviders(source)
    expect(JSON.parse(configText)).toEqual({ providers })
    expect(configText).toBe(JSON.stringify({ providers }, null, 2))
    expect(JSON.parse(`{${text}}`)).toEqual(providers)
    expect(Object.keys(providers)).toEqual(["llmio-hk-responses", "llmio-hk-chat", "llmio-hk-anthropic"])
    expect(env).toBe("LLMIO_HK_API_KEY")
    const openAI = { baseURL: "https://gateway.example.com/proxy/openai/v1" }
    expect(providers).toEqual({
      "llmio-hk-responses": {
        name: "LLMIO-HK (Responses)", package: "@opencode/ai/providers/openai-compatible/responses",
        env: [env], settings: openAI,
        discovery: { format: "litellm", path: "/proxy/openai/v1/discovery/responses/model/info" },
      },
      "llmio-hk-chat": {
        name: "LLMIO-HK (Chat Completions)", package: "@opencode/ai/providers/openai-compatible",
        env: [env], settings: openAI,
        discovery: { format: "litellm", path: "/proxy/openai/v1/discovery/chat/model/info" },
      },
      "llmio-hk-anthropic": {
        name: "LLMIO-HK (Anthropic)", package: "@opencode/ai/providers/anthropic-compatible",
        env: [env], settings: { baseURL: "https://gateway.example.com/proxy/anthropic/v1" },
        discovery: { format: "litellm", path: "/proxy/anthropic/v1/discovery/model/info" },
      },
    })
  })

  it("从 Anthropic 地址生成多协议配置时保留代理前缀并分别选择协议入口", () => {
    const { providers } = buildOpenCodeProviders({ ...batch, baseURL: "https://gateway.example.com/proxy/anthropic/v1/" })
    expect(providers["llmio-hk-responses"].settings.baseURL).toBe("https://gateway.example.com/proxy/v1")
    expect(providers["llmio-hk-chat"].discovery.path).toBe("/proxy/v1/discovery/chat/model/info")
    expect(providers["llmio-hk-anthropic"].settings.baseURL).toBe("https://gateway.example.com/proxy/anthropic/v1")
  })

  it("nativeOnly 只改变三种协议的发现路径末尾", () => {
    const { providers, configText } = buildOpenCodeProviders({ ...batch, nativeOnly: true })
    expect(JSON.parse(configText)).toEqual({ providers })
    for (const [id, provider] of Object.entries(buildOpenCodeProviders(batch).providers)) {
      expect(providers[id]).toEqual({
        ...provider,
        discovery: { format: "litellm", path: provider.discovery.path.replace(/\/model\/info$/, "/native/model/info") },
      })
    }
  })

  it.each(["/v1", "/openai/v1/", "/anthropic/v1//"])("Anthropic 只映射末尾 %s，单选保留 ID 和名称", suffix => {
    const baseURL = `http://localhost:7070/team/openai/proxy${suffix}`
    const { providers } = buildOpenCodeProviders({ ...batch, baseURL, protocols: ["anthropic"] })
    expect(Object.keys(providers)).toEqual([input.id])
    expect(providers[input.id]).toMatchObject({
      name: input.name,
      settings: { baseURL: "http://localhost:7070/team/openai/proxy/anthropic/v1" },
      discovery: { path: "/team/openai/proxy/anthropic/v1/discovery/model/info" },
    })
  })

  it.each(["responses", "chat-completions"] as const)("%s 单选与原接口一致，保留自定义路径", protocol => {
    const baseURL = "https://gateway.example.com/custom/api"
    const single = buildOpenCodeProvider({ ...input, baseURL, protocol })
    expect(single.provider.settings.baseURL).toBe(baseURL)
    expect(single.provider.discovery.path).toMatch(/^\/custom\/api\/discovery\//)
    const providers = { [input.id]: single.provider }
    expect(buildOpenCodeProviders({ ...batch, baseURL, protocols: [protocol] })).toEqual({
      providers, text: single.text, env: single.env, configText: JSON.stringify({ providers }, null, 2),
    })
  })

  it("拒绝空选择、未知协议和不安全输入", () => {
    expect(() => buildOpenCodeProviders({ ...batch, protocols: [] })).toThrow("unsupported_protocol")
    expect(() => buildOpenCodeProviders({ ...batch, protocols: ["responses", "constructor" as OpenCodeProtocol] }))
      .toThrow("unsupported_protocol")
    expect(() => buildOpenCodeProviders({ ...batch, id: "openai" })).toThrow("invalid_id")
    expect(() => buildOpenCodeProviders({ ...batch, name: "{file:path}" })).toThrow("invalid_name")
    expect(() => buildOpenCodeProviders({ ...batch, baseURL: "https://user@example.org/v1" })).toThrow("base_url_credentials")
  })
})

describe("OpenCode provider discovery", () => {
  it("仅添加一个提供商，保留反代路径，不导出密钥和静态模型", () => {
    const source = { ...input, key: "private", models: ["legacy"] }
    const { text, provider, env } = buildOpenCodeProvider(source)
    expect(JSON.parse(`{${text}}`)).toEqual({ "llmio-hk": {
      name: input.name, package: "@opencode/ai/providers/openai-compatible/responses",
      settings: { baseURL: "https://gateway.example.com/proxy/openai/v1" },
      env: ["LLMIO_HK_API_KEY"],
      discovery: { format: "litellm", path: "/proxy/openai/v1/discovery/responses/model/info" },
    } })
    expect(provider.env).toEqual([env])
  })
  it("切换 Chat 时同时切换适配器和发现路径", () => {
    const { provider } = buildOpenCodeProvider({ ...input, protocol: "chat-completions" })
    expect(provider.package).toBe("@opencode/ai/providers/openai-compatible")
    expect(provider.discovery.path).toBe("/proxy/openai/v1/discovery/chat/model/info")
  })
  it("不同网关独立命名，不使用内置服务商 ID", () => {
    expect(suggestProviderID("LLMIO-HK")).toBe("llmio-hk")
    expect(suggestProviderID("US / Lab")).toBe("llmio-us-lab")
    expect(suggestProviderID("网关")).toBe("llmio")
    for (const id of ["openai", "litellm", "__proto__", "llmio-", "llmio-a/b"]) {
      expect(() => buildOpenCodeProvider({ ...input, id })).toThrow("invalid_id")
    }
    for (const name of [" ", "{env:KEY}", "{file:path}", "a\nb", "x".repeat(81)]) {
      expect(() => buildOpenCodeProvider({ ...input, name })).toThrow("invalid_name")
    }
  })
  it("拒绝远程 HTTP、内嵌凭据、查询、模板插值和片段", () => {
    for (const host of ["localhost", "127.0.0.1", "[::1]"]) {
      const url = `http://${host}:7070/v1`
      expect(normalizeOpenCodeBaseURL(url)).toBe(url)
    }
    for (const url of ["", "not-a-url", "ftp://example.org", "http://localhost.example.org",
      "http://127.0.0.1.example.org", "http://10.0.0.1", "https://user:pass@example.org",
      "https://example.org?secret", "https://example.org#secret", "https://example.org/{file:path}"]) {
      expect(() => normalizeOpenCodeBaseURL(url)).toThrow()
    }
  })
})
