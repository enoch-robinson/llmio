// @vitest-environment node

import { describe, expect, it } from "vitest"

import { paramsOf, parseToolDeclarations } from "./tools"
import type { Protocol, ToolDeclaration } from "./types"

describe("parseToolDeclarations", () => {
  it.each([null, undefined, {}, "x", 3])("非数组 %j 给空列表", (value) => {
    expect(parseToolDeclarations(value, "openai")).toEqual([])
  })

  it.each<[Protocol, unknown[], ToolDeclaration[]]>([
    [
      "openai",
      [{ type: "function", function: { name: "get_weather", description: "查天气", parameters: { type: "object" } } }],
      [{ name: "get_weather", description: "查天气", parameters: { type: "object" } }],
    ],
    ["openai", [{ type: "web_search", search_context_size: "medium" }, { type: "computer_use" }], []],
    [
      "openai-res",
      [
        { type: "function", name: "get_weather", input_schema: { type: "object" } },
        { type: "web_search" },
        { type: "computer_use" },
        { name: "another", description: "d", parameters: { a: 1 } },
      ],
      [
        { name: "get_weather", description: undefined, parameters: { type: "object" } },
        { name: "another", description: "d", parameters: { a: 1 } },
      ],
    ],
    [
      "anthropic",
      [{ name: "get_weather", input_schema: { type: "object" } }],
      [{ name: "get_weather", description: undefined, parameters: { type: "object" } }],
    ],
    [
      "gemini",
      [
        { functionDeclarations: [{ name: "a", parameters: { p: 1 } }, { name: "b", description: "dd" }] },
        { googleSearch: {} },
        { name: "loose", parameters: { q: 1 } },
      ],
      [
        { name: "a", description: undefined, parameters: { p: 1 } },
        { name: "b", description: "dd", parameters: undefined },
        { name: "loose", description: undefined, parameters: { q: 1 } },
      ],
    ],
    ["anthropic", [{ type: "mystery_tool", extra: 1 }], [{ name: "" }]],
    ["anthropic", ["str", null, 3, { name: "ok" }], [{ name: "ok", description: undefined, parameters: undefined }]],
    ["openai", [{ type: "function", function: { description: "d" } }], [{ name: "", description: "d", parameters: undefined }]],
    ["gemini", [{ functionDeclarations: [{ description: "no name" }] }], [{ name: "", description: "no name", parameters: undefined }]],
  ])("%s 展开声明并过滤内置工具：%j", (protocol, tools, expected) => {
    expect(parseToolDeclarations(tools, protocol)).toStrictEqual(expected)
  })
})

it.each([
  [{ model: "m", messages: [], temperature: 0.3, seed: 7 }, ["model", "messages"], { temperature: 0.3, seed: 7 }],
  [{ a: 1 }, [], { a: 1 }],
  [{}, ["model"], {}],
])("paramsOf 从 %j 排除 %j", (body, reserved, expected) => {
  expect(paramsOf(body, reserved)).toEqual(expected)
})
