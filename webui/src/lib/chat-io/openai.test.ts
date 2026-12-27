// @vitest-environment node

import { describe, expect, it } from "vitest"

import { openaiParseRequest, openaiToDeltas } from "./openai"
import { fixtures } from "./fixtures"

function fromDelta(delta: unknown) {
  return openaiToDeltas({ choices: [{ index: 0, delta }] })
}

describe("openaiToDeltas", () => {
  it.each([
    {},
    { choices: null },
    { choices: { a: 1 } },
    { choices: [] },
    { choices: [{ index: 0 }, { delta: null, finish_reason: "" }] },
  ])("没有有效 choice、delta 或 finish_reason：%j", (chunk) => {
    expect(openaiToDeltas(chunk)).toEqual([])
  })

  it("正文与思考分片各自成桶，三家推理字段名都认", () => {
    const deltas = fromDelta({ content: "正文", reasoning_content: "思考A", reasoning: "思考B", reasoning_details: "思考C" })
    expect(deltas.map((d) => [d.kind, d.text])).toEqual([
      ["text", "正文"],
      ["thinking", "思考A"],
      ["thinking", "思考B"],
      ["thinking", "思考C"],
    ])
  })

  it("finish_reason 单独发一个 unknown 事件，不带文本", () => {
    const deltas = openaiToDeltas({ choices: [{ index: 0, finish_reason: "stop" }] })
    expect(deltas).toEqual([{ kind: "unknown", text: "", finish: "stop" }])
  })

  it("tool_calls 分片带 index / id / name / arguments", () => {
    const tool_calls = [
      { index: 0, id: "c1", function: { name: "get_weather", arguments: '{"city"}' } },
      { function: { arguments: "x" } },
    ]
    expect(fromDelta({ tool_calls })).toStrictEqual([
      { kind: "tool_call", index: 0, id: "c1", name: "get_weather", arguments: '{"city"}' },
      { kind: "tool_call", index: undefined, id: undefined, name: "", arguments: "x" },
    ])
  })

  it.each([
    [{ index: 1, function: null }, 1, undefined],
    [{ index: 2, id: "c2" }, 2, "c2"],
  ])("没有有效 function 的调用 %j", (call, index, id) => {
    expect(fromDelta({ tool_calls: [call] })).toStrictEqual([{ kind: "tool_call", index, id, name: "", arguments: undefined }])
  })
})

describe("openaiParseRequest", () => {
  const body = JSON.parse(fixtures.openaiRequest.Input!)
  const message = (role: string) => openaiParseRequest(body).messages.find((m) => m.role === role)!

  it("请求名照原样取出，参数收在 params 里", () => {
    const req = openaiParseRequest(body)
    expect(req.protocol).toBe("openai")
    expect(req.model).toBe("gpt-4o")
    expect(req.params).toEqual({ temperature: 0.7 })
    expect(req.errors).toEqual([])
  })

  it("多模态 content 数组：text / image_url / input_audio 各自成 part，未识别的落 unknown", () => {
    expect(message("user").parts).toEqual([
      { type: "text", text: "上海现在怎么样？" },
      { type: "image", url: "https://example.com/a.png", label: "image" },
      { type: "audio", label: "audio", data: "AAAA", mimeType: "wav" },
      { type: "unknown", data: { type: "video_url", video_url: { url: "https://example.com/a.mp4" } }, name: "video_url" },
    ])
  })

  it("工具参数保留原文，坏 JSON 打 parseError", () => {
    expect(message("assistant").toolCalls).toStrictEqual([
      { id: "call_1", index: 0, name: "get_weather", arguments: '{"city":"上海"}' },
      { id: "call_2", index: 1, name: "broken", arguments: '{"city":', parseError: true },
    ])
  })

  it("tool 消息落成 tool_result，tool_call_id 是回挂依据", () => {
    expect(message("tool").parts).toEqual([{ type: "tool_result", callId: "call_1", content: '{"temp":31,"cond":"晴"}' }])
  })

  it.each([
    [{ role: "tool", toolCallId: "camel", content: "ok" }, [{ type: "tool_result", callId: "camel", content: "ok" }]],
    [{ role: "user", content: "" }, []],
    [{ role: "user", content: { weird: true } }, [{ type: "unknown", data: { weird: true }, name: "content" }]],
    [
      { role: "tool", tool_call_id: "c9", content: { refusal: "no" } },
      [{ type: "tool_result", callId: "c9", content: { refusal: "no" } }],
    ],
    [{ role: "user", content: [{ type: "image_url" }] }, [{ type: "image", url: undefined, label: "image" }]],
    [{ role: "user", content: [{ type: "text" }] }, [{ type: "text", text: "" }]],
    [
      { role: "user", content: [{ type: "input_audio", input_audio: null }] },
      [{ type: "audio", label: "audio", data: undefined, mimeType: undefined }],
    ],
  ])("消息 %j 的内容与缺省值", (input, expected) => {
    expect(openaiParseRequest({ messages: [input] }).messages[0].parts).toStrictEqual(expected)
  })

  it("assistant 消息上的三种推理字段名都落成 thinking part", () => {
    const messages = [{ role: "assistant", reasoning: "R1", reasoning_content: "R2", reasoning_details: "R3" }]
    expect(openaiParseRequest({ messages }).messages[0].parts).toEqual([
      { type: "thinking", text: "R2" },
      { type: "thinking", text: "R1" },
      { type: "thinking", text: "R3" },
    ])
  })

  it("缺失 role 归为 unknown，tools 过滤内置工具", () => {
    const req = openaiParseRequest({ messages: [{ content: "x" }], tools: [{ type: "web_search" }] })
    expect(req.messages[0].role).toBe("unknown")
    expect(req.tools).toEqual([])
  })

  it("tool_calls 没有 function / id / index / name 时各自给默认值", () => {
    const req = openaiParseRequest({ messages: [{ role: "assistant", tool_calls: [{ arguments: "{}" }] }] })
    expect(req.messages[0].toolCalls).toStrictEqual([{ id: undefined, index: undefined, name: "", arguments: undefined }])
  })
})
