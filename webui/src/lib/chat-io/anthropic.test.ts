// @vitest-environment node

import { describe, expect, it } from "vitest"

import { anthropicNonStreamDeltas, anthropicParseRequest, anthropicToDeltas } from "./anthropic"
import { fixtures } from "./fixtures"
import type { Delta } from "./types"

type Block = Record<string, unknown>

describe("anthropicToDeltas", () => {
  it.each([
    {},
    { type: "content_block_delta" },
    { type: "content_block_start", content_block: "bad" },
    { type: "message_delta" },
  ])("缺失事件数据 %j 给空", (event) => {
    expect(anthropicToDeltas(event)).toEqual([])
  })

  it.each<[Block, Delta, number?]>([
    [{ type: "text_delta", text: "结果" }, { kind: "text", text: "结果" }, 0],
    [{ type: "text_delta" }, { kind: "text", text: "" }],
    [{ type: "thinking_delta", thinking: "想想" }, { kind: "thinking", text: "想想" }, 0],
    [{ type: "thinking_delta", thinking: "" }, { kind: "thinking", text: "" }, 0],
    [{ type: "input_json_delta", partial_json: '{"cit' }, { kind: "tool_call", index: 1, id: "", name: "", arguments: '{"cit' }, 1],
    [{ type: "input_json_delta" }, { kind: "tool_call", index: undefined, id: "", name: "", arguments: undefined }],
    [{ type: "signature_delta", signature: "SIG" }, { kind: "unknown", data: { signature: "SIG" }, text: "SIG" }],
    [{ type: "signature_delta" }, { kind: "unknown", data: { signature: undefined }, text: undefined }],
    [{ type: "other_delta", text: "x" }, { kind: "unknown", data: { type: "other_delta", text: "x" }, text: "x", index: undefined }],
    [{ type: "other_delta" }, { kind: "unknown", data: { type: "other_delta" }, text: undefined, index: undefined }],
  ])("content_block_delta %j", (delta, expected, index) => {
    expect(anthropicToDeltas({ type: "content_block_delta", index, delta })).toStrictEqual([expected])
  })

  it.each([
    { type: "content_block_delta", index: "1", delta: { type: "input_json_delta", partial_json: "x" } },
    { type: "content_block_start", index: "bad", content_block: { type: "tool_use", id: "x", name: "f" } },
  ])("%j 不接受字符串下标", (event) => {
    expect(anthropicToDeltas(event)[0].index).toBeUndefined()
  })

  it("tool_use 没有 id 和 name 时给空值", () => {
    const out = anthropicToDeltas({ type: "content_block_start", index: 0, content_block: { type: "tool_use" } })
    expect(out).toStrictEqual([{ kind: "tool_call", index: 0, id: "", name: "", arguments: undefined }])
  })

  it.each([
    [{ delta: { stop_reason: "tool_use" }, usage: { output_tokens: 7 } }, "tool_use", { output_tokens: 7 }],
    [{ delta: null, usage: { output_tokens: 1 } }, "", { output_tokens: 1 }],
    [{ delta: { stop_reason: "stop" } }, "stop", undefined],
    [{ delta: { stop_reason: "stop" }, usage: "bad" }, "stop", undefined],
  ] as const)("message_delta %j 只接收对象用量", (fields, finish, usage) => {
    const out = anthropicToDeltas({ type: "message_delta", ...fields })
    expect(out).toStrictEqual([{ kind: "unknown", text: "", finish, usage }])
  })

  it.each([
    { type: "message_start", message: { id: "m1" } },
    { type: "ping" },
    { type: "content_block_stop", index: 0 },
    { type: "error", message: "boom" },
  ])("$type 原样保留", (event) => {
    expect(anthropicToDeltas(structuredClone(event))).toEqual([{ kind: "unknown", data: event }])
  })

  it("错误事件只保留 error 子对象", () => {
    const out = anthropicToDeltas({ type: "error", error: { type: "api_error", message: "boom" } })
    expect(out).toEqual([{ kind: "unknown", data: { type: "api_error", message: "boom" } }])
  })

  it("整条流式响应按事件顺序拼装", () => {
    const chunks = fixtures.anthropicStream.OfStringArray!.map((c) => JSON.parse(c))
    const deltas = chunks.flatMap(anthropicToDeltas)
    expect(deltas.filter((d) => d.kind === "text").map((d) => d.text)).toEqual(["结果", " 多云"])
    expect(deltas.filter((d) => d.kind === "thinking").map((d) => d.text)).toEqual(["让我", "想想"])
    expect(deltas.filter((d) => d.kind === "tool_call").map((d) => [d.index, d.id, d.name, d.arguments])).toEqual([
      [1, "tu_9", "get_weather", undefined],
      [1, "", "", '{"cit'],
      [1, "", "", 'y":"上海"}'],
    ])
    expect(deltas.filter((d) => d.kind === "unknown")).toHaveLength(6)
  })
})

describe("anthropicNonStreamDeltas", () => {
  it.each([null, "x", { content: [] }])("非对象或空 content %j 给空", (body) => {
    expect(anthropicNonStreamDeltas(body as Block)).toEqual([])
  })

  it("非流式的整包 content 展开成增量，收尾事件最后", () => {
    const out = anthropicNonStreamDeltas(JSON.parse(fixtures.anthropicNonStream.OfString!))
    expect(out.map((d) => d.kind)).toEqual(["thinking", "thinking", "text", "tool_call", "unknown", "unknown"])
    expect(out.map((d) => d.text)).toEqual(["非流式思考", "RED2", "非流式正文", undefined, undefined, ""])
    expect(out[3]).toMatchObject({ id: "tu_2", name: "get_weather", arguments: '{"city":"北京"}' })
    expect(out.at(-1)).toMatchObject({ finish: "tool_use", usage: { input_tokens: 2, output_tokens: 8 } })
  })

  it("只有 usage 没有 stop_reason 时仍发收尾事件", () => {
    const out = anthropicNonStreamDeltas({ content: [], usage: { input_tokens: 1 } })
    expect(out).toEqual([{ kind: "unknown", text: "", finish: "", usage: { input_tokens: 1 } }])
  })

  it.each<[Block, Delta]>([
    [{ type: "image", source: { media_type: "image/png", data: "B64" } }, { kind: "unknown", name: "image", mimeType: "image/png", text: "B64" }],
    [{ type: "image", source: null }, { kind: "unknown", name: "image", mimeType: undefined, text: undefined }],
    [{ type: "tool_use" }, { kind: "tool_call", id: "", name: "", arguments: undefined }],
    [{ type: "tool_result" }, { kind: "tool_result", callId: "", data: undefined, text: undefined }],
  ])("媒体与工具块 %j", (block, expected) => {
    expect(anthropicNonStreamDeltas({ content: [block] })).toMatchObject([expected])
  })
})

function requestParts(role: string, block: Block) {
  return anthropicParseRequest({ messages: [{ role, content: [block] }] }).messages[0].parts
}

describe("请求和整包响应的内容块", () => {
  const textCases = [
    ["user", { type: "text" }, "text", ""],
    ["assistant", { type: "thinking", data: "from data" }, "thinking", "from data"],
    ["assistant", { type: "thinking" }, "thinking", ""],
  ] as const
  it.each(textCases)("%s 请求 %j", (role, block, type, text) => {
    expect(requestParts(role, block)).toEqual([{ type, text }])
  })
  it.each(textCases)("%s 响应 %j", (_, block, kind, text) => {
    expect(anthropicNonStreamDeltas({ content: [block] })).toEqual([{ kind, text }])
  })
  it("请求跳过无类型块", () => {
    expect(requestParts("assistant", { text: "x" })).toEqual([])
  })
  it("响应跳过无类型块", () => {
    expect(anthropicNonStreamDeltas({ content: [{ text: "x" }] })).toEqual([])
  })

  const results: [string, Block, string | undefined][] = [
    ["t1", { content: [{ type: "text", text: "结果" }, "纯文本"] }, "结果\n纯文本"],
    ["t2", { content: { error: "fail" } }, '{"error":"fail"}'],
    ["t3", {}, undefined],
    ["t", { content: [{ v: 1 }] }, '{"v":1}'],
  ]
  it.each(results)("请求保留 %s 原始结果", (callId, fields) => {
    const parts = requestParts("user", { type: "tool_result", tool_use_id: callId, ...structuredClone(fields) })
    expect(parts).toMatchObject([{ type: "tool_result", callId, content: fields.content }])
  })
  it.each(results)("响应将 %s 的结果展开为文本", (callId, fields, text) => {
    const block = { type: "tool_result", tool_use_id: callId, ...structuredClone(fields) }
    const out = anthropicNonStreamDeltas({ content: [block] })
    expect(out).toStrictEqual([{ kind: "tool_result", callId, data: fields.content, text }])
  })
})

describe("anthropicParseRequest", () => {
  const body = JSON.parse(fixtures.anthropicRequest.Input!)

  it("system 数组拍平成字符串，模型名与参数各自归位", () => {
    const req = anthropicParseRequest(body)
    expect(req.protocol).toBe("anthropic")
    expect(req.model).toBe("claude-sonnet-4-20250514")
    expect(req.system).toBe("系统第一段\n\n系统第二段")
    expect(req.params).toEqual({ thinking: { type: "enabled", budget_tokens: 1024 }, max_tokens: 1000 })
    expect(req.tools).toEqual([{ name: "get_weather", description: "查天气", parameters: { type: "object", properties: { city: { type: "string" } } } }])
  })

  it.each([
    [{ parts: [{ text: "A" }, { v: 1 }] }, 'A\n\n{"v":1}'],
    [{ text: "只有文本" }, "只有文本"],
    [{ odd: true }, { odd: true }],
  ])("system %j 依次取 parts、text 或原对象", (system, expected) => {
    expect(anthropicParseRequest({ system }).system).toEqual(expected)
  })

  it("字符串 content 与块 content 都能解析", () => {
    expect(anthropicParseRequest(body).messages[0]).toEqual({ role: "user", parts: [{ type: "text", text: "你好" }], toolCalls: [] })
  })

  it("thinking / redacted_thinking / text / tool_use / image 各自成 part", () => {
    const assistant = anthropicParseRequest(body).messages.find((m) => m.role === "assistant")!
    expect(assistant.parts).toMatchObject([
      { type: "thinking", text: "先想一下" },
      { type: "thinking", text: "REDACTED" },
      { type: "text", text: "让我查一下" },
      { type: "tool_use", call: { id: "tu_1", name: "get_weather", arguments: { city: "上海" } } },
      { type: "image", mimeType: "image/png", data: "BASE64" },
      { type: "unknown", name: "server_tool_use" },
    ])
    expect(assistant.toolCalls).toHaveLength(1)
  })

  it("tool_result 的混合格式 content 原样保留，回挂名留空", () => {
    const result = anthropicParseRequest(body).messages[2].parts[0]
    expect(result).toMatchObject({ type: "tool_result", callId: "tu_1", toolCall: undefined })
  })

  it("缺 role 归为 unknown，content 为空给空 part 列表", () => {
    const req = anthropicParseRequest({ messages: [{ content: "" }] })
    expect(req.messages).toEqual([{ role: "unknown", parts: [], toolCalls: [] }])
  })

  it.each([
    [{ id: "t", name: "f", input: "{坏" }, { id: "t", name: "f", arguments: "{坏", parseError: true }],
    [{ name: "f", input: {} }, { id: undefined, name: "f", arguments: {} }],
    [{ id: "t", input: {} }, { id: "t", name: "", arguments: {} }],
  ])("tool_use %j 的参数与缺省值", (fields, call) => {
    expect(requestParts("assistant", { type: "tool_use", ...fields })).toStrictEqual([{ type: "tool_use", call }])
  })

  it("不认识的块类型落 unknown", () => {
    const parts = requestParts("assistant", { type: "mystery_block" })
    expect(parts).toEqual([{ type: "unknown", data: { type: "mystery_block" }, name: "mystery_block" }])
  })

  it.each([
    [{ type: "tool_result" }, { type: "tool_result", callId: "" }],
    [{ type: "image", source: null }, { type: "image", mimeType: undefined, data: undefined }],
  ])("用户块 %j 的缺省值", (block, expected) => {
    expect(requestParts("user", block)).toMatchObject([expected])
  })
})
