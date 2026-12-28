// @vitest-environment node

import { describe, expect, it } from "vitest"

import { applyChunk, attachToolResultNames, emptyAssembled } from "./assemble"
import type { ContentPart, Delta, ToolCall } from "./types"

function assemble(...deltas: Delta[]) {
  const out = emptyAssembled()
  for (const delta of deltas) expect(applyChunk(out, delta)).toBe(out)
  return out
}

describe("applyChunk", () => {
  it("空装配器的初始形状", () => {
    expect(emptyAssembled()).toEqual({ text: "", thinking: "", toolCalls: [], toolResults: [], unknown: [] })
  })

  it("text 与 thinking 各自累加，互不占桶", () => {
    const out = assemble(
      { kind: "text", text: "你好" },
      { kind: "text", text: "世界" },
      { kind: "thinking", text: "先想想" },
      { kind: "thinking", text: "再想想" },
      { kind: "text" },
    )
    expect(out.text).toBe("你好世界")
    expect(out.thinking).toBe("先想想再想想")
  })

  it("流式思考的分片拼成一段，不是每片一项", () => {
    const deltas = ["让", "我", "想想", "。"].map<Delta>((text) => ({ kind: "thinking", text }))
    expect(assemble(...deltas).thinking).toBe("让我想想。")
  })

  it("空片不计入", () => {
    const out = assemble({ kind: "thinking", text: "" }, { kind: "text", text: "" })
    expect(out.thinking).toBe("")
    expect(out.text).toBe("")
  })

  it.each<[string, Omit<Delta, "kind">[], ToolCall[]]>([
    [
      "按 id 累积 name 与 arguments 分片",
      [
        { id: "c1", name: "get_", arguments: '{"cit' },
        { id: "c1", name: "weather", arguments: 'y":"上海"}' },
      ],
      [{ id: "c1", name: "get_weather", arguments: '{"city":"上海"}' }],
    ],
    [
      "id 优先于冲突的 index，final 只替换传入的字段",
      [
        { id: "a", index: 0, name: "f", arguments: "x" },
        { id: "b", index: 1, name: "g", arguments: "y" },
        { id: "a", index: 1, final: true, arguments: null },
        { id: "b", final: true, name: "final" },
      ],
      [
        { id: "a", index: 0, name: "f", arguments: null },
        { id: "b", index: 1, name: "final", arguments: "y" },
      ],
    ],
    [
      "没有 id 时退回 index 累积",
      [
        { index: 0, name: "a", arguments: "1" },
        { index: 0, name: "b", arguments: "2" },
        { index: 1, name: "c", arguments: "3" },
      ],
      [{ index: 0, name: "ab", arguments: "12" }, { index: 1, name: "c", arguments: "3" }],
    ],
    [
      "id 与 index 都没有时每次新建条目",
      [{ name: "x", arguments: "1" }, { name: "y", arguments: "2" }],
      [{ name: "x", arguments: "1" }, { name: "y", arguments: "2" }],
    ],
    [
      "非字符串参数整体替换，null 不覆盖",
      [
        { id: "c", name: "f", arguments: '{"a":1}' },
        { id: "c", name: "", arguments: { replaced: true } },
        { id: "c", name: "", arguments: null },
      ],
      [{ id: "c", name: "f", arguments: { replaced: true } }],
    ],
    ["缺少 name 时给空名", [{ id: "c", arguments: "{}" }], [{ id: "c", name: "", arguments: "{}" }]],
  ])("tool_call %s", (_, fragments, expected) => {
    const deltas = fragments.map<Delta>((fragment) => ({ kind: "tool_call", ...fragment }))
    expect(assemble(...deltas).toolCalls).toStrictEqual(expected)
  })

  it.each([
    [{ callId: "c1", data: { temp: 31 }, name: "get_weather" }, "c1", { temp: 31 }, "get_weather"],
    [{ id: "id-only", data: "x" }, "id-only", "x", undefined],
    [{ data: "x" }, "", "x", undefined],
  ] as const)("tool_result %j 单独成桶，依次取 callId、id 或空串", (fields, callId, content, toolCall) => {
    const out = assemble({ kind: "tool_result", ...fields })
    expect(out.toolResults).toStrictEqual([{ type: "tool_result", callId, content, toolCall }])
  })

  it("unknown 事件原样保留在 unknown 桶里", () => {
    const out = assemble({ kind: "unknown", data: { type: "ping" }, name: "ping", text: "hello", index: 2, mimeType: "image/png" })
    expect(out.unknown).toEqual([
      { type: "unknown", data: { type: "ping" }, text: "hello", name: "ping", index: 2, mimeType: "image/png" },
    ])
  })

  it("usage 与 finish 后到覆盖，跨多个增量只留最后一个", () => {
    const out = assemble(
      { kind: "unknown", text: "", usage: { total_tokens: 1 } },
      { kind: "text", text: "x", finish: "stop" },
      { kind: "unknown", text: "", usage: { total_tokens: 9 }, finish: "tool_calls" },
    )
    expect(out.usage).toEqual({ total_tokens: 9 })
    expect(out.finishReason).toBe("tool_calls")
  })

  it("finish 为空串不算有效值，保留之前的", () => {
    const out = assemble({ kind: "unknown", text: "", finish: "stop" }, { kind: "unknown", text: "", finish: "" })
    expect(out.finishReason).toBe("stop")
  })
})

describe("attachToolResultNames", () => {
  it.each([
    [[{ id: "t1", name: "get_weather" }], "t1", "31°", "get_weather"],
    [[{ id: "dup", name: "first" }, { id: "dup", name: "second" }], "dup", "z", "first"],
    [[{ name: "no_id" }], "no_id", "n", undefined],
  ] as const)("按首次出现的 id 回填 %j", (calls, callId, content, toolCall) => {
    const messages = calls.map<{ parts: ContentPart[] }>((call) => ({
      parts: [{ type: "tool_use", call: { ...call, arguments: {} } }],
    }))
    messages.push({ parts: [{ type: "tool_result", callId, content }] })
    attachToolResultNames(messages)
    expect(messages[calls.length].parts[0]).toMatchObject({ type: "tool_result", toolCall })
  })

  it("查不到的 id 保留 undefined，协议侧已给出的名字不被覆盖", () => {
    const messages: { parts: ContentPart[] }[] = [
      { parts: [{ type: "tool_result", callId: "missing", content: "x" }] },
      { parts: [{ type: "tool_result", callId: "t2", content: "y", toolCall: "by_name" }] },
    ]
    attachToolResultNames(messages)
    expect(messages[0].parts[0]).toMatchObject({ toolCall: undefined })
    expect(messages[1].parts[0]).toMatchObject({ toolCall: "by_name" })
  })

  it("空消息列表不报错", () => {
    expect(() => attachToolResultNames([])).not.toThrow()
  })
})
