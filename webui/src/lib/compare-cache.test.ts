import { describe, expect, it } from "vitest"
import { compareResponseInputs, terminalCacheCounts } from "@/lib/compare-cache"

const developer = { role: "developer", content: "PRIVATE_RULE" }
const call = { type: "function_call_output", call_id: "PRIVATE_ID", output: "PRIVATE_RESULT" }
const tools = [{ type: "function", name: "PRIVATE_TOOL", description: "PRIVATE_DESC" }, { type: "web_search" }]
const request = {
  prompt_cache_key: "PRIVATE_KEY",
  instructions: "PRIVATE_SYSTEM",
  reasoning: { effort: "high" },
  tools,
  input: [developer, call],
}
const original = JSON.stringify(request)

describe("Responses 入站记录", () => {
  it("只返回比较结论，区分工具重排与历史追加", () => {
    const next = { ...request, tools: [...tools].reverse(), input: [...request.input, { role: "user", content: "PRIVATE_NEXT" }] }
    expect(compareResponseInputs(original, JSON.stringify(next))).toEqual({
      key: "same", definitions: "same", order: "different", instructions: "same",
      developer: "same", reasoning: "same", history: { kind: "append", common: 2 },
    })
  })

  it("同类型匿名工具交换位置也算重排", () => {
    const a = { type: "file_search", vector_store_ids: ["PRIVATE_A"] }
    const b = { type: "file_search", vector_store_ids: ["PRIVATE_B"] }
    expect(compareResponseInputs(JSON.stringify({ tools: [a, b] }), JSON.stringify({ tools: [b, a] })))
      .toMatchObject({ definitions: "same", order: "different" })
  })

  it("工具内容、指令和推理配置分别比较，历史按完整项定位而非只看文本", () => {
    const next = {
      ...request, prompt_cache_key: "OTHER", instructions: "OTHER", reasoning: { effort: "low" },
      tools: [{ ...tools[0], description: "OTHER" }, tools[1]],
      input: [developer, { ...call, output: "OTHER" }],
    }
    expect(compareResponseInputs(original, JSON.stringify(next))).toMatchObject({
      key: "different", definitions: "different", order: "same", instructions: "different",
      developer: "same", reasoning: "different", history: { kind: "different", common: 1 },
    })
    expect(compareResponseInputs(original, JSON.stringify({ input: [{ ...developer, content: "OTHER" }] })))
      .toMatchObject({ developer: "different", history: { kind: "different", common: 0 } })
    expect(compareResponseInputs(original, JSON.stringify({ input: [developer] }))?.history)
      .toEqual({ kind: "different", common: 1 })
  })

  it("识别订阅会转为 developer 的 system 指令及字符串输入项", () => {
    const input = (content: string) => JSON.stringify({ input: [{ role: "system", content }, "question"] })
    expect(compareResponseInputs(input("A"), input("B"))).toMatchObject({
      developer: "different", history: { kind: "different", common: 0 },
    })
  })

  it("字符串按一项比较；缺失、无效和超限的记录不冒充相同", () => {
    const text = JSON.stringify({ input: "PRIVATE" })
    expect(compareResponseInputs(text, text)).toMatchObject({
      key: "absent", developer: "absent", history: { kind: "same", common: 1 },
    })
    expect(compareResponseInputs(text, original)?.key).toBe("oneMissing")
    expect(compareResponseInputs("broken", original)).toBeNull()
    for (const input of [undefined, [null], Array(5001).fill(call)]) {
      const bad = JSON.stringify({ prompt_cache_key: " ", tools: [false], input })
      expect(compareResponseInputs(bad, bad)).toMatchObject({
        key: "unknown", definitions: "unknown", order: "unknown", developer: "unknown", history: null,
      })
    }
  })
})

describe("已保存的 Responses 终态计数", () => {
  const usage = { input_tokens_details: { cached_tokens: 0, cache_write_tokens: 12 } }
  const created = JSON.stringify({ type: "response.created", response: { usage } })

  it.each(["completed", "incomplete", "failed"])("只取最后的 response.%s，不累计或混入中间帧", status => {
    const end = JSON.stringify({ type: `response.${status}`, response: { usage } })
    expect(terminalCacheCounts({ OfStringArray: [created, end, end, "broken", "[DONE]"] }))
      .toEqual({ read: 0, write: 12 })
    const partial = JSON.stringify({ type: `response.${status}`, response: { usage: { input_tokens_details: { cache_write_tokens: 0 } } } })
    expect(terminalCacheCounts({ OfStringArray: [end, partial] })).toEqual({ read: null, write: 0 })
  })

  it.each(["completed", "incomplete", "failed"])("事件名只在 SSE event 行时，按 response.status=%s 识别终态", status => {
    const end = JSON.stringify({ response: { status, usage } })
    const topLevel = JSON.stringify({ response: { status }, usage })
    for (const frame of [end, topLevel]) {
      expect(terminalCacheCounts({ OfStringArray: [created, frame, "[DONE]"] })).toEqual({ read: 0, write: 12 })
    }
    const missing = JSON.stringify({ response: { status } })
    expect(terminalCacheCounts({ OfStringArray: [end, missing] })).toEqual({ read: null, write: null })
  })

  it("不将中间帧、显式非终态事件或缺少终态标识的用量当作终态", () => {
    const frames = [
      { response: { status: "in_progress", usage } },
      { type: "response.created", response: { status: "completed", usage } },
      { response: { usage } },
      { status: "completed", usage },
    ]
    expect(terminalCacheCounts({ OfStringArray: frames.map(frame => JSON.stringify(frame)) }))
      .toEqual({ read: null, write: null })
  })

  it("与网关保持一致：优先读 response.usage，缺失时读取同一终态的顶层 usage", () => {
    const end = { type: "response.completed", response: { status: "completed" }, usage }
    expect(terminalCacheCounts({ OfStringArray: [JSON.stringify(end)] })).toEqual({ read: 0, write: 12 })
    const nested = { ...end, response: { usage: { input_tokens_details: { cached_tokens: 2 } } } }
    expect(terminalCacheCounts({ OfStringArray: [JSON.stringify(nested)] })).toEqual({ read: 2, write: null })
  })

  it("无终态或计数时不从其他帧回填", () => {
    const pending = JSON.stringify({ status: "in_progress", usage })
    expect(terminalCacheCounts({ OfString: pending })).toEqual({ read: null, write: null })
    expect(terminalCacheCounts({ OfStringArray: [created, '{"type":"response.completed","response":{}}'] }))
      .toEqual({ read: null, write: null })
    expect(terminalCacheCounts({ OfStringArray: [created] })).toEqual({ read: null, write: null })
  })

  it("解析非流式整包，区分无效计数与零", () => {
    expect(terminalCacheCounts({ OfString: JSON.stringify({ usage }) })).toEqual({ read: 0, write: 12 })
    const invalid = { status: "completed", usage: { input_tokens_details: { cached_tokens: "0", cache_write_tokens: -1 } } }
    expect(terminalCacheCounts({ OfString: JSON.stringify(invalid) })).toEqual({ read: "invalid", write: "invalid" })
  })
})
