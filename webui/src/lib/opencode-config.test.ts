// @vitest-environment node
import { describe, expect, it } from "vitest"
import { buildOpenCodeProvider, normalizeOpenCodeBaseURL, suggestProviderID } from "./opencode-config"

const input = {
  name: "LLMIO-HK", id: "llmio-hk", protocol: "responses" as const,
  baseURL: "https://gateway.example.com/proxy/openai/v1/",
}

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
