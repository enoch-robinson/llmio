import type { ContentPart, Delta, ParsedRequest, ToolCall } from "./types";
import { arrayFrom, argsOf, isNum, obj, parseArgs, str } from "./util";
import { paramsOf, parseToolDeclarations } from "./tools";

const OPENAI_RESERVED = ["model", "messages", "tools", "stream", "stream_options", "tool_choice", "response_format"];

function thinkingOf(message: Record<string, unknown>) {
  return [message.reasoning_content, message.reasoning, message.reasoning_details].filter((v) => typeof v === "string");
}

function toolCallFrom(tc: Record<string, unknown>): ToolCall {
  const fn = obj(tc.function);
  return {
    id: str(tc.id),
    index: isNum(tc.index) ? tc.index : undefined,
    name: str(fn?.name) ?? "",
    arguments: fn?.arguments,
  };
}

export function openaiToDeltas(chunk: Record<string, unknown>): Delta[] {
  const usage = obj(chunk.usage);
  const out: Delta[] = [];
  if (usage) out.push({ kind: "unknown", text: "", usage });
  for (const choice of arrayFrom(chunk.choices)) {
    const delta = obj(choice.delta);
    if (delta) {
      if (typeof delta.content === "string") out.push({ kind: "text", text: delta.content });
      for (const text of thinkingOf(delta)) out.push({ kind: "thinking", text });
      for (const tc of arrayFrom(delta.tool_calls)) {
        const { index, id, name, arguments: args } = toolCallFrom(tc);
        out.push({ kind: "tool_call", index, id, name, arguments: argsOf(args) });
      }
    }
    const finish = str(choice.finish_reason);
    if (finish) out.push({ kind: "unknown", text: "", finish });
  }
  return out;
}

export function openaiParseRequest(body: Record<string, unknown>): ParsedRequest {
  const messages = arrayFrom(body.messages).map((m) => {
    const parts = contentToParts(m.content, str(m.tool_call_id) ?? str(m.toolCallId));
    for (const text of thinkingOf(m)) parts.push({ type: "thinking", text });
    const toolCalls = arrayFrom(m.tool_calls).map(toolCallFrom);
    for (const call of toolCalls) {
      if (parseArgs(call.arguments).error) call.parseError = true;
    }
    return { role: str(m.role) ?? "unknown", parts, toolCalls };
  });

  return {
    protocol: "openai",
    model: str(body.model),
    messages,
    tools: parseToolDeclarations(body.tools, "openai"),
    params: paramsOf(body, OPENAI_RESERVED),
    errors: [],
  };
}

function contentToParts(content: unknown, callId?: string): ContentPart[] {
  if (content === "" || content === undefined || content === null) return [];
  if (Array.isArray(content)) return content.map(contentPart);
  if (callId) return [{ type: "tool_result", callId, content }];
  if (typeof content === "string") return [{ type: "text", text: content }];
  return [{ type: "unknown", data: content, name: "content" }];
}

function contentPart(part: Record<string, unknown>): ContentPart {
  const type = str(part.type);
  if (type === "text") return { type, text: str(part.text) ?? "" };
  if (type === "image_url") return { type: "image", url: str(obj(part.image_url)?.url), label: "image" };
  if (type === "input_audio") {
    const audio = obj(part.input_audio);
    return { type: "audio", label: "audio", data: str(audio?.data), mimeType: str(audio?.format) };
  }
  return { type: "unknown", data: part, name: type };
}
