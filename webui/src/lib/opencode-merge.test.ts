// @vitest-environment node
import { parse } from "jsonc-parser"
import { describe, expect, it } from "vitest"
import { buildOpenCodeProvider, buildOpenCodeProviders } from "./opencode-config"
import { mergeOpenCodeProvider, mergeOpenCodeProviders } from "./opencode-merge"

const id = "llmio-test"
const { provider } = buildOpenCodeProvider({ id, name: "Test", baseURL: "https://example.com/v1", protocol: "responses" })
const merge = (s: string) => mergeOpenCodeProvider(s, id, provider)

describe("批量合并 OpenCode JSONC", () => {
  const { providers } = buildOpenCodeProviders({
    id, name: "Test", baseURL: "https://example.com/v1",
    protocols: ["responses", "chat-completions", "anthropic"], nativeOnly: true,
  })

  it.each(["{}", '{"model":"prior/model"}', '{"providers":{}}', '{"providers":{"prior":{}}}'])("一次插入所有共享 env 的项：%s", source => {
    const original = JSON.parse(source)
    const result = mergeOpenCodeProviders(source, providers)
    expect(JSON.parse(result)).toEqual({ ...original, providers: { ...original.providers, ...providers } })
    expect(() => mergeOpenCodeProviders(result, providers)).toThrow("conflict")
  })

  it("只插入一段，原样保留 BOM、注释、缩进、大整数、凭据和尾逗号", () => {
    const before = '\uFEFF{\r\n\t"providers":{'
    const after = '\r\n\t\t// existing\r\n\t\t"old":{"apiKey":"private","n":9007199254740993},\r\n\t},\r\n}'
    const result = mergeOpenCodeProviders(before + after, providers)
    expect(result.startsWith(before)).toBe(true)
    expect(result.endsWith(after)).toBe(true)
    expect(result).not.toMatch(/(?<!\r)\n/)
    for (const key of Object.keys(providers)) expect(result).toContain(`\r\n\t\t"${key}":`)
    expect(parse(result.slice(1)).providers).toMatchObject(providers)
  })

  it.each(["provider", "providers"])("最后一个 ID 已在 %s 中也拒绝整批", key => {
    const source = `{"${key}":{"llmio-test\\u002danthropic":{}}}`
    expect(() => mergeOpenCodeProviders(source, providers)).toThrow(expect.objectContaining({
      message: "conflict", value: "llmio-test-anthropic",
    }))
  })

  it("检查原文件所有位置和所有待合并变量，不将批内共享当成占用", () => {
    const extra = { ...provider, env: ["OTHER_API_KEY"] }
    const entries = { ...providers, "llmio-other": extra }
    expect(() => mergeOpenCodeProviders('{"other":["llmio_test_api_key"]}', entries)).toThrow("environment")
    const source = '{"mcp":{"header":"Bearer {env:other_api_key}"}}'
    expect(() => mergeOpenCodeProviders(source, entries)).toThrow(expect.objectContaining({
      message: "environment", value: "OTHER_API_KEY",
    }))
  })

  it("拒绝空批次和歧义结构", () => {
    expect(() => mergeOpenCodeProviders("{}", {})).toThrow("invalid")
    expect(() => mergeOpenCodeProviders('{"provider":{},"provider":{}}', providers)).toThrow("invalid")
  })
})

describe("local OpenCode merge", () => {
  it.each(["{}", '{"model":"prior/model"}', '{"providers":{}}', '{"providers":{"prior":{}},"mcp":{},"agents":{},"plugins":[]}'])("adds a single property to %s", source => {
    const original = JSON.parse(source)
    expect(JSON.parse(merge(source))).toEqual({ ...original, providers: { ...original.providers, [id]: provider } })
  })
  it("keeps BOM, CRLF, comments, trailing commas and existing secrets verbatim", () => {
    const tail = '\r\n\t\t// keep me\r\n\t\t"old":{"settings":{"apiKey":"existing"}},\r\n\t},\r\n}'
    const source = '\uFEFF{\r\n\t"providers":{' + tail
    const result = merge(source)
    expect(result.endsWith(tail)).toBe(true)
    expect(result.startsWith('\uFEFF{\r\n\t"providers":{\r\n\t\t"llmio-test"')).toBe(true)
    expect(parse(result.slice(1)).providers[id]).toEqual(provider)
    expect(() => merge(result)).toThrow("conflict")
  })
  it.each(["", "null", "[]", '{"providers":null}', '{"providers":{},"providers":{}}', '{"providers":{', '{"providers":[]}'])("refuses invalid structure %s", source => {
    expect(() => merge(source)).toThrow("invalid")
  })
  it.each(["provider", "providers"])("never overwrites %s entries", key => {
    expect(() => merge(`{"${key}":{"llmio\\u002dtest":{}}}`)).toThrow("conflict")
  })
  it.each(['/* comment */', '// existing\n"prior":{}'])("keeps comments before the first entry", comment => {
    const result = merge(`{"providers":{${comment}}}`)
    expect(result).toContain(comment)
    expect(parse(result).providers[id]).toEqual(provider)
  })
  it("refuses to reuse an existing provider's credential variable", () => {
    expect(() => merge('{"providers":{"prior":{"env":["LLMIO_TEST_API_KEY"]}}}')).toThrow("environment")
    expect(() => merge('{"provider":{"prior":{"options":{"apiKey":"{env:LLMIO_TEST_API_KEY}"}}}}')).toThrow("environment")
  })
})
