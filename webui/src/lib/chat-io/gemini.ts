import type { ContentPart, Delta, ParsedRequest } from "./types";
import { argsOf, arrayFrom, flattenSystem, isObj, itemsOf, messageOf, obj, str } from "./util";
import { paramsOf, parseToolDeclarations } from "./tools";

const GEMINI_RESERVED = ["contents", "systemInstruction", "tools", "toolConfig", "safetySettings", "history", "cachedContent"];

export function geminiCandidateDeltas(data: unknown): Delta[] {
  const body = obj(data);
  const out: Delta[] = [];
  for (const cand of arrayFrom(body ? body.candidates : data)) {
    // 标准形状是 content.parts；有些网关（含 llmio 自家转发）会拍平到 cand.parts。
    const content = obj(cand.content) ?? cand;
    for (const part of arrayFrom(content.parts)) out.push(partToDelta(part));
    const finish = str(cand.finishReason);
    if (finish) out.push({ kind: "unknown", text: "", finish });
  }
  // 流式 usageMetadata 可以单独占一条片段，不依赖 candidates。
  const usage = obj(body?.usageMetadata);
  if (usage) out.push({ kind: "unknown", text: "", usage });
  return out;
}

export function partToDelta(part: Record<string, unknown>): Delta {
  if (typeof part.text === "string") return { kind: part.thought ? "thinking" : "text", text: part.text };
  const inline = obj(part.inlineData) ?? obj(part.inline_data);
  if (inline) {
    const mimeType = str(inline.mimeType ?? inline.mime_type);
    return { kind: "unknown", data: part, name: "inline_data", mimeType, text: str(inline.data) };
  }
  const call = obj(part.functionCall);
  if (call) return { kind: "tool_call", name: str(call.name) ?? "", arguments: argsOf(call.args) };
  const result = obj(part.functionResponse);
  if (result) return { kind: "tool_result", callId: str(result.name) ?? "", data: result.response ?? result.responseData };
  return { kind: "unknown", data: part, name: "part" };
}

export function geminiNonStreamDeltas(data: Record<string, unknown> | null | undefined): Delta[] {
  return isObj(data) ? geminiCandidateDeltas(data) : [];
}

export function geminiParseRequest(body: Record<string, unknown>): ParsedRequest {
  const messages = itemsOf(body.contents).map((c) => messageOf(c.role, arrayFrom(c.parts).map(contentPartOf)));

  // Gemini 的工具结果不带调用 id，只有函数名。先扫全量消息建表，再按名回填。
  const names = new Set(messages.flatMap((m) => m.toolCalls.map((c) => c.name)));
  for (const m of messages) {
    for (const p of m.parts) {
      if (p.type === "tool_result" && p.callId && names.has(p.callId)) p.toolCall = p.callId;
    }
  }

  return {
    protocol: "gemini",
    system: flattenSystem(body.systemInstruction),
    messages,
    tools: parseToolDeclarations(body.tools, "gemini"),
    params: paramsOf(body, GEMINI_RESERVED),
    errors: [],
  };
}

function contentPartOf(part: Record<string, unknown>): ContentPart {
  const d = partToDelta(part);
  switch (d.kind) {
    case "text":
    case "thinking":
      return { type: d.kind, text: d.text! };
    case "tool_call":
      return { type: "tool_use", call: { name: d.name!, arguments: d.arguments } };
    case "tool_result":
      return { type: "tool_result", callId: d.callId!, content: d.data };
    case "unknown":
      if (d.name === "inline_data") return { type: "image", label: d.name, mimeType: d.mimeType, data: d.text };
      return { type: "unknown", data: d.data, name: d.name, text: d.text };
  }
}
