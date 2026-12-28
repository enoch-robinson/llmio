// @vitest-environment node
import { parse } from "jsonc-parser"
import { describe, expect, it } from "vitest"
import { buildOpenCodeProvider } from "./opencode-config"
import { mergeOpenCodeProvider } from "./opencode-merge"

const id = "llmio-test"
const { provider } = buildOpenCodeProvider({ id, name: "Test", baseURL: "https://example.com/v1", protocol: "responses" })
const merge = (s: string) => mergeOpenCodeProvider(s, id, provider)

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
