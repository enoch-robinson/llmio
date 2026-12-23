// @vitest-environment node

import { describe, expect, it } from "vitest"

import {
  buildOpenCodeConfig,
  buildOpenCodeConfigText,
  normalizeOpenCodeBaseURL,
  OpenCodeConfigError,
  OPENCODE_API_KEY_ENV,
  OPENCODE_PACKAGES,
  OPENCODE_PROVIDER_ID,
  OPENCODE_SCHEMA,
} from "@/lib/opencode-config"

describe("OpenCode 配置生成", () => {
  it("仅回环地址允许 HTTP，避免通过远程明文连接发送设备 Key", () => {
    for (const host of ["example.com", "localhost.example.com", "127.0.0.1.example.org", "10.0.0.1"]) {
      expect(() => normalizeOpenCodeBaseURL(`http://${host}/v1`)).toThrowError(OpenCodeConfigError)
    }
    for (const host of ["localhost", "127.0.0.1", "[::1]"]) {
      const url = `http://${host}:7070/v1`
      expect(normalizeOpenCodeBaseURL(url)).toBe(url)
    }
  })
  it("只导出已选择模型的已知上下文和输出限制", () => {
    const config = buildOpenCodeConfig({
      baseURL: "https://gateway.example.com/v1",
      models: ["code", "unknown"],
      limits: new Map([
        ["code", { context: 128000, output: 8192 }],
        ["unknown", { context: 0, output: 0 }],
        ["outside", { context: 32000, output: 4096 }],
      ]),
    })
    expect(config.providers.llmio.models).toEqual({
      code: { limit: { context: 128000, output: 8192 } },
      unknown: {},
    })
  })
  it("生成 Responses 配置并写入逻辑模型与默认模型", () => {
    const config = buildOpenCodeConfig({
      baseURL: "https://gateway.example.com/v1/",
      models: ["org/chat", "org/code"],
      defaultModel: "org/code",
      protocol: "responses",
    })

    expect(config.$schema).toBe(OPENCODE_SCHEMA)
    expect(config.model).toBe(`${OPENCODE_PROVIDER_ID}/org/code`)
    expect(config.providers[OPENCODE_PROVIDER_ID]).toEqual({
      name: "LLMIO",
      env: [OPENCODE_API_KEY_ENV],
      package: OPENCODE_PACKAGES.responses,
      settings: { baseURL: "https://gateway.example.com/v1" },
      models: {
        "org/chat": {},
        "org/code": {},
      },
    })
    expect(config.providers[OPENCODE_PROVIDER_ID].package).toBe(
      "@opencode/ai/providers/openai-compatible/responses"
    )
  })

  it("Chat Completions 使用无后缀 package，默认取第一个模型", () => {
    const config = buildOpenCodeConfig({
      baseURL: "http://localhost:7070/v1",
      models: ["org/chat"],
      protocol: "chat-completions",
    })

    expect(config.model).toBe(`${OPENCODE_PROVIDER_ID}/org/chat`)
    expect(config.providers[OPENCODE_PROVIDER_ID].package).toBe(
      "@opencode/ai/providers/openai-compatible"
    )
  })

  it("去重模型，并拒绝空模型列表与不在列表中的默认模型", () => {
    const config = buildOpenCodeConfig({
      baseURL: "https://gateway.example.com/v1",
      models: ["a", "a", " b "],
      defaultModel: "b",
    })
    expect(Object.keys(config.providers[OPENCODE_PROVIDER_ID].models)).toEqual(["a", "b"])

    expect(() =>
      buildOpenCodeConfig({ baseURL: "https://gateway.example.com/v1", models: [] })
    ).toThrowError(OpenCodeConfigError)
    try {
      buildOpenCodeConfig({ baseURL: "https://gateway.example.com/v1", models: ["a"], defaultModel: "b" })
    } catch (error) {
      expect(error).toBeInstanceOf(OpenCodeConfigError)
      expect((error as OpenCodeConfigError).code).toBe("default_model_not_selected")
    }
  })

  it("规范化地址并拒绝无效协议、内嵌凭证和查询片段", () => {
    expect(normalizeOpenCodeBaseURL("  https://gateway.example.com/v1/  ")).toBe(
      "https://gateway.example.com/v1"
    )

    const cases: Array<[string, string]> = [
      ["", "base_url_required"],
      ["not-a-url", "base_url_invalid"],
      ["ftp://gateway.example.com/v1", "base_url_protocol"],
      ["https://user:pass@gateway.example.com/v1", "base_url_credentials"],
      ["https://gateway.example.com/v1?api_key=secret", "base_url_query"],
      ["https://gateway.example.com/v1#secret", "base_url_query"],
    ]
    for (const [value, code] of cases) {
      try {
        normalizeOpenCodeBaseURL(value)
        throw new Error(`expected ${value} to fail`)
      } catch (error) {
        expect(error).toBeInstanceOf(OpenCodeConfigError)
        expect((error as OpenCodeConfigError).code).toBe(code)
      }
    }
  })

  it("配置只引用环境变量，不输出传入的任何真实密钥", () => {
    const secret = "sk-real-secret-123456"
    const config = buildOpenCodeConfig({
      baseURL: "https://gateway.example.com/v1",
      models: ["org/chat"],
      defaultModel: "org/chat",
      // 即使调用方误传，生成器也不接受或输出密钥字段
      key: secret,
    } as Parameters<typeof buildOpenCodeConfig>[0] & { key: string })

    const text = buildOpenCodeConfigText({
      baseURL: "https://gateway.example.com/v1",
      models: ["org/chat"],
      defaultModel: "org/chat",
    })

    expect(JSON.stringify(config)).not.toContain(secret)
    expect(JSON.stringify(config)).not.toContain("apiKey")
    expect(config.providers[OPENCODE_PROVIDER_ID].env).toEqual(["LLMIO_API_KEY"])
    expect(text).not.toContain(secret)
    expect(text.endsWith("\n")).toBe(true)
  })
})
