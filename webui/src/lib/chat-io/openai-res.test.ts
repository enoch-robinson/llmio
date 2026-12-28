// @vitest-environment node

import { describe, expect, it } from "vitest"

import { fixtures } from "./fixtures"
import { openaiResNonStreamDeltas, openaiResParseRequest, openaiResToDeltas } from "./openai-res"
import type { Delta } from "./types"

type Item = Record<string, unknown>

describe("openaiResToDeltas", () => {
  it.each([
    {},
    { type: "response.output_text.delta", delta: "" },
    { type: "response.function_call_arguments.delta", delta: "" },
    { type: "response.reasoning_summary_text.delta" },
    { type: "response.completed", response: null },
    { type: "response.content_part.added" },
    { type: "response.content_part.added", part: { type: "text" } },
    { type: "response.content_part.added", part: { type: "refusal" } },
    { type: "response.content_part.added", part: { text: "x" } },
    { type: "response.output_item.added" },
    { type: "response.output_item.added", item: "bad" },
    { type: "response.output_item.added", item: { v: 1 } },
  ])("忽略无有效载荷的事件 %j", (event) => {
    expect(openaiResToDeltas(event)).toEqual([])
  })

  it.each([
    [{ id: "r", usage: { input_tokens: 1 } }, { input_tokens: 1 }],
    [null, undefined],
    ["bad", undefined],
  ])("created 保留事件并提取 %j 的用量", (response, usage) => {
    const event = { type: "response.created", response }
    expect(openaiResToDeltas(structuredClone(event))).toStrictEqual([{ kind: "unknown", data: event, usage }])
  })

  it.each<[Item, Delta]>([
    [{ type: "response.output_text.delta", delta: "正文" }, { kind: "text", text: "正文" }],
    [{ type: "response.refusal.delta", delta: "拒绝" }, { kind: "text", text: "拒绝" }],
    [{ type: "response.reasoning_summary_text.delta", delta: "思考" }, { kind: "thinking", text: "思考" }],
    [
      { type: "response.function_call_arguments.delta", item_id: "f1", delta: '{"c"' },
      { kind: "tool_call", id: "f1", name: "", arguments: '{"c"' },
    ],
    [{ type: "response.function_call_arguments.delta", delta: "x" }, { kind: "tool_call", id: "", name: "", arguments: "x" }],
    [
      { type: "response.completed", response: { status: "completed" } },
      { kind: "unknown", text: "", finish: "completed", usage: undefined },
    ],
    [{ type: "response.incomplete", response: { usage: { t: 1 } } }, { kind: "unknown", text: "", finish: "", usage: { t: 1 } }],
    [{ type: "response.error", error: { code: "x" } }, { kind: "unknown", data: { code: "x" } }],
    [{ type: "response.error", message: "boom" }, { kind: "unknown", data: { type: "response.error", message: "boom" } }],
    [{ type: "response.something_new", foo: 1 }, { kind: "unknown", data: { type: "response.something_new", foo: 1 } }],
  ])("事件 %j", (event, expected) => {
    expect(openaiResToDeltas(event)).toStrictEqual([expected])
  })

  it.each<[Item, Delta]>([
    [{ type: "text", text: "A" }, { kind: "text", text: "A" }],
    [{ type: "output_text", text: "B" }, { kind: "text", text: "B" }],
    [{ type: "input_text", text: "C" }, { kind: "text", text: "C" }],
    [{ type: "refusal", refusal: "D" }, { kind: "text", text: "D" }],
    [{ type: "input_image", image_url: "x" }, { kind: "unknown", data: { type: "input_image", image_url: "x" }, name: "image" }],
    [{ type: "mystery" }, { kind: "unknown", data: { type: "mystery" }, name: "mystery" }],
  ])("content_part.added %j", (part, expected) => {
    expect(openaiResToDeltas({ type: "response.content_part.added", part })).toStrictEqual([expected])
  })

  it.each<[Item, Delta]>([
    [
      { type: "function_call", call_id: "c1", name: "f", arguments: "{}" },
      { kind: "tool_call", id: "c1", name: "f", arguments: "{}", final: true },
    ],
    [
      { type: "custom_tool_call", call_id: "c2", name: "g", input: { a: 1 } },
      { kind: "tool_call", id: "c2", name: "g", arguments: { a: 1 }, final: true },
    ],
    [{ type: "function_call", name: "f", arguments: "{}" }, { kind: "tool_call", id: "", name: "f", arguments: "{}", final: true }],
    [{ type: "function_call", call_id: "c", arguments: "{}" }, { kind: "tool_call", id: "c", name: "", arguments: "{}", final: true }],
    [{ type: "custom_tool_call", input: {} }, { kind: "tool_call", id: "", name: "", arguments: {}, final: true }],
    [{ type: "reasoning", summary: [{ text: "想" }] }, { kind: "thinking", text: "想" }],
    [{ type: "mystery", v: 1 }, { kind: "unknown", data: { type: "mystery", v: 1 }, name: "mystery" }],
    [{ type: "message", content: [{ type: "text" }] }, { kind: "text", text: "" }],
    [{ type: "message", content: [{ type: "refusal" }] }, { kind: "text", text: "" }],
    [{ type: "message", status: "failed", usage: "bad", content: [] }, { kind: "unknown", text: "", finish: "failed", usage: undefined }],
    [{ type: "message", usage: { t: 1 }, content: [] }, { kind: "unknown", text: "", finish: "", usage: { t: 1 } }],
  ])("output_item.added %j", (item, expected) => {
    expect(openaiResToDeltas({ type: "response.output_item.added", item })).toStrictEqual([expected])
  })

  it.each([
    ["function_call_output", { call_id: "c1", output: "result" }, "c1", "result"],
    ["custom_tool_call_output", { call_id: "c2", output: "ok" }, "c2", "ok"],
    ["function_call_output", { call_id: "c", output: null }, "c", undefined],
    ["custom_tool_call_output", { call_id: "c", output: null }, "c", undefined],
    ["function_call_output", { output: "ok" }, "", "ok"],
    ["custom_tool_call_output", { output: "ok" }, "", "ok"],
  ] as const)("output_item.added %s %j", (type, fields, callId, text) => {
    const item = { type, ...fields }
    const out = openaiResToDeltas({ type: "response.output_item.added", item })
    expect(out).toStrictEqual([{ kind: "tool_result", callId, data: fields.output, text }])
  })

  it("整条流式响应按事件顺序拼装", () => {
    const deltas = fixtures.openaiResStream.OfStringArray!.map((c) => JSON.parse(c)).flatMap(openaiResToDeltas)
    expect(deltas.filter((d) => d.kind === "text").map((d) => d.text)).toEqual(["第一段。", "第二段。", "拒绝内容"])
    expect(deltas.filter((d) => d.kind === "thinking").map((d) => d.text)).toEqual(["思考 A", "思考 B"])
    expect(deltas.filter((d) => d.kind === "tool_call").map((d) => [d.id, d.name, d.arguments])).toEqual([
      ["fc_2", "", '{"city"'],
      ["fc_2", "", ':"杭州"}'],
      ["fc_2", "get_weather", '{"city":"杭州"}'],
    ])
    expect(deltas.filter((d) => d.kind === "tool_result")).toHaveLength(1)
    expect(deltas.filter((d) => d.kind === "unknown")).toHaveLength(5)
  })
})

describe("openaiResNonStreamDeltas", () => {
  it.each([null, "x", { output: [] }])("非对象或空 output %j 给空", (body) => {
    expect(openaiResNonStreamDeltas(body as Item)).toEqual([])
  })

  it("output 条目逐个展开，顶层 status 与 usage 单独收尾", () => {
    const out = openaiResNonStreamDeltas(JSON.parse(fixtures.openaiResNonStream.OfString!))
    expect(out.filter((d) => d.kind === "text").map((d) => d.text)).toEqual(["整包文本。", "不能回答"])
    expect(out.filter((d) => d.kind === "thinking").map((d) => d.text)).toEqual(["非流式的推理摘要"])
    expect(out.filter((d) => d.kind === "tool_call").map((d) => d.name)).toEqual(["get_weather"])
    expect(out.filter((d) => d.kind === "unknown")).toHaveLength(5)
    expect(out.at(-1)).toMatchObject({ kind: "unknown", finish: "completed", usage: { input_tokens: 1, output_tokens: 2 } })
  })

  it.each([
    [{ output: [{ type: "message", status: "failed", content: [] }] }, "failed", undefined],
    [{ output: [], usage: { t: 1 } }, "", { t: 1 }],
  ] as const)("%j 单独收尾", (body, finish, usage) => {
    expect(openaiResNonStreamDeltas(body)).toStrictEqual([{ kind: "unknown", text: "", finish, usage }])
  })
})

describe("openaiResParseRequest", () => {
  const body = JSON.parse(fixtures.openaiResRequest.Input!)

  it("instructions 落成 system，模型名与参数各自归位", () => {
    const req = openaiResParseRequest(body)
    expect(req.protocol).toBe("openai-res")
    expect(req.model).toBe("gpt-4o-responses")
    expect(req.system).toBe("只回答问题本身")
    expect(req.params).toEqual({ max_output_tokens: 512, truncation: "auto" })
    expect(req.tools.map((t) => t.name)).toEqual(["get_weather"])
  })

  it("input 数组按角色折叠", () => {
    expect(openaiResParseRequest(body).messages.map((m) => m.role)).toEqual(["assistant", "user", "assistant", "tool", "assistant", "tool"])
  })

  it("reasoning 单独成条 assistant，遇到 user 消息就切分", () => {
    const first = openaiResParseRequest(body).messages[0]
    expect(first.role).toBe("assistant")
    expect(first.parts).toEqual([{ type: "thinking", text: "推理摘要第一段。" }])
  })

  it("function_call_output 反查出它回应的函数名", () => {
    const tool = openaiResParseRequest(body).messages.find((m) => m.role === "tool")!
    expect(tool.parts).toEqual([{ type: "tool_result", callId: "fc_1", content: '{"temp":29}', toolCall: "get_weather" }])
  })

  it("普通与自定义调用按顺序回填", () => {
    const tools = openaiResParseRequest(body).messages.filter((m) => m.role === "tool")
    expect(tools.map((m) => m.parts[0])).toMatchObject([{ toolCall: "get_weather" }, { toolCall: "my_tool" }])
  })

  it("input 是单个对象而非数组时也能解析", () => {
    const input = { type: "message", role: "user", content: [{ type: "input_text", text: "你好" }] }
    const req = openaiResParseRequest({ model: "m", input })
    expect(req.messages[0].role).toBe("user")
    expect(req.messages[0].parts).toEqual([{ type: "text", text: "你好" }])
  })

  it.each([{ input: [{ v: 1 }] }, { input: "bad" }])("忽略无类型或非法输入 %j", (body) => {
    expect(openaiResParseRequest(body).messages).toEqual([])
  })

  it.each([
    ["user", { type: "input_image", image_url: "https://x.com/a.png", detail: "high" },
      { type: "image", url: "https://x.com/a.png", label: "image", mimeType: "high" }],
    ["assistant", { type: "refusal", refusal: "不能说" }, { type: "text", text: "不能说" }],
    ["user", { type: "mystery", v: 1 }, { type: "unknown", data: { type: "mystery", v: 1 }, name: "mystery" }],
    ["user", { type: "input_text" }, { type: "text", text: "" }],
    ["user", { type: "refusal" }, { type: "text", text: "" }],
  ])("%s 消息内容 %j", (role, part, expected) => {
    const input = [{ type: "message", role, content: [part] }]
    expect(openaiResParseRequest({ input }).messages[0].parts).toEqual([expected])
  })

  it.each<[Item, string, Item[]]>([
    [{ type: "message", content: [{ text: "x" }] }, "assistant", []],
    [{ type: "message", content: [{ type: "input_text", text: "hi" }] }, "assistant", [{ type: "text", text: "hi" }]],
    [{ type: "mystery", v: 1 }, "unknown", [{ type: "unknown", data: { type: "mystery", v: 1 }, name: "mystery" }]],
    [{ type: "reasoning", summary: [{ text: "想想" }] }, "assistant", [{ type: "thinking", text: "想想" }]],
  ])("单个条目 %j 的角色与内容", (item, role, parts) => {
    expect(openaiResParseRequest({ input: [item] }).messages).toStrictEqual([{ role, parts, toolCalls: [] }])
  })

  it.each([
    [
      { type: "function_call", call_id: "b", name: "f", arguments: '{"a":' },
      { id: "b", name: "f", arguments: '{"a":', parseError: true },
    ],
    [{ type: "function_call", name: "f", arguments: "{}" }, { id: undefined, name: "f", arguments: {} }],
    [{ type: "function_call", call_id: "c", arguments: "{}" }, { id: "c", name: "", arguments: {} }],
    [{ type: "custom_tool_call", call_id: "c1", name: "my_tool", input: { a: 1 } }, { id: "c1", name: "my_tool", arguments: { a: 1 } }],
  ])("调用 %j 的参数、错误和缺省值", (item, call) => {
    const message = openaiResParseRequest({ input: [item] }).messages[0]
    expect(message.role).toBe("assistant")
    expect(message.parts).toStrictEqual([{ type: "tool_use", call }])
  })

  it.each([
    [{ type: "function_call_output", call_id: "missing", output: "r" }, "missing"],
    [{ type: "custom_tool_call_output", call_id: "c1", output: "ok" }, "c1"],
    [{ type: "function_call_output", output: "ok" }, ""],
    [{ type: "function_call_output", call_id: "", output: "ok" }, ""],
  ] as const)("结果 %j 没有对应调用", (item, callId) => {
    const message = openaiResParseRequest({ input: [item] }).messages[0]
    expect(message.role).toBe("tool")
    expect(message.parts).toStrictEqual([{ type: "tool_result", callId, content: item.output, toolCall: undefined }])
  })

  it.each([
    [{ type: "function_call", call_id: "c1", arguments: "{}" }, "c1", undefined],
    [{ type: "function_call", id: "i1", name: "f", arguments: "{}" }, "i1", "f"],
  ])("按 call_id 或 id 回查 %j，无名时为 undefined", (call, call_id, toolCall) => {
    const input = [call, { type: "function_call_output", call_id, output: "ok" }]
    const tool = openaiResParseRequest({ input }).messages.find((m) => m.role === "tool")!
    expect(tool.parts[0]).toMatchObject({ toolCall })
  })

  it("结果可先于调用，重复 id 按首个调用回填；连续调用与推理只收进 assistant.parts", () => {
    const { messages } = openaiResParseRequest({
      input: [
        { type: "function_call_output", call_id: "id", output: "ok" },
        { type: "function_call", call_id: "id", name: "first", arguments: "{}" },
        { type: "reasoning", summary: [{ text: "想" }, {}] },
        { type: "custom_tool_call", call_id: "id", name: "second", input: "1" },
      ],
    })
    expect(messages.map((m) => m.role)).toEqual(["tool", "assistant"])
    expect(messages[0].parts[0]).toMatchObject({ toolCall: "first" })
    expect(messages[1].toolCalls).toEqual([])
    expect(messages[1].parts).toEqual([
      { type: "tool_use", call: { id: "id", name: "first", arguments: {} } },
      { type: "thinking", text: "想" },
      { type: "tool_use", call: { id: "id", name: "second", arguments: 1 } },
    ])
  })
})
