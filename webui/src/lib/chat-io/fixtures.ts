import type { ChatInput, Protocol } from "./types"

const request = (Style: Protocol, body: unknown): ChatInput => ({ Style, Input: JSON.stringify(body) })
const whole = (Style: unknown, body: unknown): ChatInput => ({ Style, OfString: JSON.stringify(body) })
const stream = (Style: Protocol, chunks: unknown[]): ChatInput => ({
  Style,
  OfStringArray: chunks.map((chunk) => JSON.stringify(chunk)),
})

const choice = (delta: unknown, finish_reason?: string) => ({ choices: [{ index: 0, delta, finish_reason }] })
const added = (item: unknown) => ({ type: "response.output_item.added", item })
const blockDelta = (index: number, delta: unknown) => ({ type: "content_block_delta", index, delta })
const candidate = (parts: unknown[], role?: string, finishReason?: string, index?: number) => ({
  candidates: [{ content: { role, parts }, finishReason, index }],
})

const citySchema = { type: "object", properties: { city: { type: "string" } } }
const claude = "claude-sonnet-4-20250514"
const modelVersion = "gemini-2.0-flash-001"
const weatherCall = { functionCall: { name: "get_weather", args: { city: "上海" } } }
const weatherResult = { functionResponse: { name: "get_weather", response: { temp: 31 } } }
const customPart = { custom_part: { v: 1 } }
const mixedContent = [
  { type: "text", text: "晴 31°" },
  "裸字符串",
  { type: "image", source: { media_type: "image/png", data: "Z" } },
]

export const fixtures = {
  openaiRequest: request("openai", {
    model: "gpt-4o",
    messages: [
      { role: "system", content: "你是一个天气助手" },
      {
        role: "user",
        content: [
          { type: "text", text: "上海现在怎么样？" },
          { type: "image_url", image_url: { url: "https://example.com/a.png" } },
          { type: "input_audio", input_audio: { data: "AAAA", format: "wav" } },
          { type: "video_url", video_url: { url: "https://example.com/a.mp4" } },
        ],
      },
      {
        role: "assistant",
        content: "我先查一下天气",
        tool_calls: [
          { id: "call_1", index: 0, type: "function", function: { name: "get_weather", arguments: '{"city":"上海"}' } },
          { id: "call_2", index: 1, type: "function", function: { name: "broken", arguments: '{"city":' } },
        ],
      },
      { role: "tool", tool_call_id: "call_1", content: '{"temp":31,"cond":"晴"}' },
    ],
    tools: [
      { type: "function", function: { name: "get_weather", description: "查询天气", parameters: citySchema } },
      { type: "web_search", search_context_size: "medium" },
    ],
    temperature: 0.7,
  }),

  openaiStream: stream("openai", [
    { id: "1", model: "gpt-4o-2024", ...choice({ role: "assistant" }) },
    choice({ content: "上海" }),
    choice({ content: "今天" }),
    choice({ reasoning_content: "先查一下实时天气。" }),
    choice({
      tool_calls: [
        { index: 0, id: "call_a", function: { name: "get_", arguments: '{"cit' } },
        { index: 1, id: "call_b", function: { name: "search", arguments: '{"q":"天气"}' } },
      ],
    }),
    choice({ tool_calls: [{ index: 0, function: { name: "weather", arguments: 'y":"上海"}' } }] }),
    {
      ...choice({ content: "多云 31°" }, "stop"),
      usage: { prompt_tokens: 10, completion_tokens: 20, total_tokens: 30 },
    },
  ]),

  openaiNonStream: whole("openai", {
    id: "3",
    model: "gpt-4o",
    choices: [
      {
        index: 0,
        finish_reason: "tool_calls",
        message: {
          role: "assistant",
          content: null,
          reasoning: "思考过程",
          tool_calls: [
            { id: "call_n", index: 0, type: "function", function: { name: "get_weather", arguments: '{"city":"北京"}' } },
          ],
        },
      },
    ],
    usage: { prompt_tokens: 5, completion_tokens: 6, total_tokens: 11 },
  }),

  openaiResRequest: request("openai-res", {
    model: "gpt-4o-responses",
    instructions: "只回答问题本身",
    input: [
      { type: "reasoning", summary: [{ type: "summary_text", text: "推理摘要第一段。" }] },
      {
        type: "message",
        role: "user",
        content: [
          { type: "input_text", text: "帮我查一下" },
          { type: "input_image", image_url: "https://example.com/b.png", detail: "low" },
        ],
      },
      { type: "function_call", call_id: "fc_1", name: "get_weather", arguments: '{"city":"深圳"}' },
      { type: "function_call_output", call_id: "fc_1", output: '{"temp":29}' },
      { type: "custom_tool_call", call_id: "cc_1", name: "my_tool", input: '{"x":1}' },
      { type: "custom_tool_call_output", call_id: "cc_1", output: "ok" },
    ],
    tools: [
      { type: "function", name: "get_weather", parameters: { type: "object" } },
      { type: "web_search", search_context_size: "high" },
    ],
    max_output_tokens: 512,
    truncation: "auto",
  }),

  openaiResStream: stream("openai-res", [
    { type: "response.created", response: { id: "r1", model: "gpt-4o-responses", usage: { input_tokens: 3 } } },
    added({ type: "message", status: "completed", content: [{ type: "output_text", text: "第一段。" }] }),
    { type: "response.reasoning_summary_text.delta", delta: "思考 A" },
    { type: "response.reasoning_summary_text.delta", delta: "思考 B" },
    { type: "response.function_call_arguments.delta", item_id: "fc_2", delta: '{"city"' },
    { type: "response.function_call_arguments.delta", item_id: "fc_2", delta: ':"杭州"}' },
    added({ type: "function_call", call_id: "fc_2", name: "get_weather", arguments: '{"city":"杭州"}' }),
    added({ type: "function_call_output", call_id: "fc_2", output: '{"temp":27}' }),
    { type: "response.content_part.added", part: { type: "output_text", text: "第二段。" } },
    { type: "response.refusal.delta", delta: "拒绝内容" },
    { type: "response.completed", response: { id: "r1", status: "completed", usage: { input_tokens: 3, output_tokens: 9 } } },
    { type: "response.error", error: { code: "x", message: "boom" } },
    { type: "response.other.event", foo: 1 },
  ]),

  openaiResNonStream: whole("openai-res", {
    id: "r2",
    model: "gpt-4o-responses",
    status: "completed",
    output: [
      {
        type: "message",
        status: "completed",
        content: [
          { type: "output_text", text: "整包文本。" },
          { type: "refusal", refusal: "不能回答" },
          { type: "input_image", image_url: "https://example.com/c.png" },
          { type: "custom_part", value: 1 },
        ],
      },
      { type: "function_call", call_id: "fc_3", name: "get_weather", arguments: '{"city":"成都"}' },
      { type: "reasoning", summary: [{ type: "summary_text", text: "非流式的推理摘要" }] },
      { type: "custom_item", value: 2 },
    ],
    usage: { input_tokens: 1, output_tokens: 2 },
  }),

  anthropicRequest: request("anthropic", {
    model: claude,
    system: [
      { type: "text", text: "系统第一段" },
      { type: "text", text: "系统第二段" },
    ],
    messages: [
      { role: "user", content: "你好" },
      {
        role: "assistant",
        content: [
          { type: "thinking", thinking: "先想一下" },
          { type: "redacted_thinking", data: "REDACTED" },
          { type: "text", text: "让我查一下" },
          { type: "tool_use", id: "tu_1", name: "get_weather", input: { city: "上海" } },
          { type: "image", source: { type: "base64", media_type: "image/png", data: "BASE64" } },
          { type: "server_tool_use", id: "st_1", name: "web_search", input: { query: "x" } },
        ],
      },
      { role: "user", content: [{ type: "tool_result", tool_use_id: "tu_1", content: mixedContent }] },
    ],
    tools: [{ name: "get_weather", description: "查天气", input_schema: citySchema }],
    thinking: { type: "enabled", budget_tokens: 1024 },
    max_tokens: 1000,
  }),

  anthropicStream: stream("anthropic", [
    { type: "message_start", message: { id: "m1", model: claude, usage: { input_tokens: 4 } } },
    { type: "content_block_start", index: 0, content_block: { type: "thinking", thinking: "" } },
    blockDelta(0, { type: "thinking_delta", thinking: "让我" }),
    blockDelta(0, { type: "thinking_delta", thinking: "想想" }),
    blockDelta(0, { type: "signature_delta", signature: "SIG" }),
    { type: "content_block_start", index: 1, content_block: { type: "tool_use", id: "tu_9", name: "get_weather" } },
    blockDelta(1, { type: "input_json_delta", partial_json: '{"cit' }),
    blockDelta(1, { type: "input_json_delta", partial_json: 'y":"上海"}' }),
    blockDelta(2, { type: "text_delta", text: "结果" }),
    blockDelta(3, { type: "text_delta", text: " 多云" }),
    blockDelta(4, { type: "other_delta", text: "x" }),
    { type: "content_block_stop", index: 0 },
    { type: "message_delta", delta: { stop_reason: "tool_use" }, usage: { output_tokens: 7 } },
    { type: "error", error: { type: "api_error", message: "boom" } },
  ]),

  anthropicNonStream: whole("anthropic", {
    id: "m2",
    model: claude,
    content: [
      { type: "thinking", thinking: "非流式思考" },
      { type: "redacted_thinking", data: "RED2" },
      { type: "text", text: "非流式正文" },
      { type: "tool_use", id: "tu_2", name: "get_weather", input: { city: "北京" } },
      { type: "server_tool_use", id: "st_2", name: "web_search", input: { query: "b" } },
    ],
    stop_reason: "tool_use",
    usage: { input_tokens: 2, output_tokens: 8 },
  }),

  geminiRequest: request("gemini", {
    systemInstruction: { parts: [{ text: "你是助手" }, { text: "第二段" }] },
    contents: [
      {
        role: "user",
        parts: [
          { text: "帮我查天气" },
          { inlineData: { mimeType: "image/png", data: "PNGDATA" } },
          { inline_data: { mime_type: "image/jpeg", data: "JPGDATA" } },
        ],
      },
      { role: "model", parts: [{ text: "思考中", thought: true }, weatherCall, customPart] },
      { role: "user", parts: [weatherResult, { functionResponse: { name: "unknown_tool", response: { ok: 1 } } }] },
    ],
    tools: [
      {
        functionDeclarations: [
          { name: "get_weather", description: "查天气", parameters: { type: "object" } },
          { name: "get_time", parameters: { type: "object" } },
        ],
      },
      { google_search: {} },
    ],
    generationConfig: { temperature: 0.4, maxOutputTokens: 512 },
    safetySettings: [{ category: "HARM_CATEGORY_DEFAULT", threshold: "BLOCK_NONE" }],
  }),

  geminiStream: stream("gemini", [
    { modelVersion, ...candidate([{ text: "好的", thought: true }, { text: "我来查" }], "model") },
    candidate([
      weatherCall,
      weatherResult,
      { inlineData: { mimeType: "image/png", data: "D" } },
      { text: "多云" },
      customPart,
    ], undefined, "STOP"),
    { usageMetadata: { promptTokenCount: 5, candidatesTokenCount: 3 } },
  ]),

  geminiNonStream: whole("gemini", {
    modelVersion,
    ...candidate([
      { text: "整包正文" },
      { text: "整包思考", thought: true },
      { functionCall: { name: "get_weather", args: { city: "广州" } } },
      { functionResponse: { name: "get_weather", response: { temp: 28 } } },
    ], "model", "STOP", 0),
    usageMetadata: { promptTokenCount: 1, candidatesTokenCount: 2 },
  }),

  sniffed: {
    openai: whole(null, { choices: [{ message: { content: "嗅探到 openai" } }] }),
    openaiRes: whole("weird-value", {
      output: [{ type: "message", content: [{ type: "output_text", text: "嗅探到 responses" }] }],
      status: "completed",
    }),
    anthropic: whole("??? ", { content: [{ type: "text", text: "嗅探到 anthropic" }] }),
    gemini: whole(0, candidate([{ text: "嗅探到 gemini" }])),
  },
  nonJsonResponse: { Style: "openai", OfString: "这不是 JSON" },
  mixedMalformed: {
    Style: "openai",
    OfStringArray: ["{坏掉的片段", JSON.stringify(choice({ content: "好的" })), "   ", "123"],
  },
  badRequest: { Style: "openai", Input: "完全不是 json" },
  requestArray: { Style: "openai", Input: "[1,2,3]" },
  empty: { Style: "openai" },
} satisfies Record<string, ChatInput | Record<string, ChatInput>>
