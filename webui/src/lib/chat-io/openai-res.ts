import { attachToolResultNames } from "./assemble";
import type { ContentPart, Delta, Message, ParsedRequest } from "./types";
import { argsOf, arrayFrom, finishDeltas, isObj, itemsOf, obj, str } from "./util";
import { paramsOf, parseToolDeclarations, toolUse } from "./tools";

const OPENAI_RES_RESERVED = [
  "model", "input", "instructions", "tools", "tool_choice", "stream", "previous_response_id", "user", "metadata",
];

type Item = Record<string, unknown>;

function partText(part: Item) {
  if (part.type === "refusal") return str(part.refusal) ?? "";
  if (part.type === "text" || part.type === "output_text" || part.type === "input_text") return str(part.text) ?? "";
}

function partDeltas(part: Item): Delta[] {
  const text = partText(part);
  if (text !== undefined) return [{ kind: "text", text }];
  const type = str(part.type);
  return type ? [{ kind: "unknown", data: part, name: type === "input_image" ? "image" : type }] : [];
}

function summaries(item: Item) {
  return arrayFrom(item.summary).map((p) => str(p.text)).filter((text) => text !== undefined);
}

function isCall(type: string) {
  return type === "function_call" || type === "custom_tool_call";
}

function isResult(type: string) {
  return type === "function_call_output" || type === "custom_tool_call_output";
}

function callId(item: Item) {
  return str(item.call_id) ?? str(item.id);
}

export function openaiResToDeltas(chunk: Item): Delta[] {
  const type = str(chunk.type);
  if (!type) return [];
  const response = obj(chunk.response);
  if (type === "response.created" || type === "response.in_progress") {
    return [{ kind: "unknown", data: chunk, usage: obj(response?.usage) }];
  }
  if (type === "response.output_item.added") return outputDeltas(chunk.item);
  if (type === "response.content_part.added") {
    if (!isObj(chunk.part)) return [];
    return partDeltas(chunk.part).filter((d) => d.text !== "");
  }
  const text = str(chunk.delta);
  if (type === "response.output_text.delta" || type === "response.refusal.delta") {
    return text ? [{ kind: "text", text }] : [];
  }
  if (type === "response.reasoning_summary_text.delta") {
    return text ? [{ kind: "thinking", text }] : [];
  }
  if (type === "response.function_call_arguments.delta") {
    return text ? [{ kind: "tool_call", id: str(chunk.item_id) ?? "", name: "", arguments: text }] : [];
  }
  if (type === "response.completed" || type === "response.incomplete" || type === "response.failed") {
    return finishDeltas(response?.status, response?.usage);
  }
  if (type === "response.error") return [{ kind: "unknown", data: chunk.error ?? chunk }];
  return [{ kind: "unknown", data: chunk }];
}

function outputDeltas(item: unknown): Delta[] {
  if (!isObj(item)) return [];
  const t = str(item.type);
  if (!t) return [];
  if (t === "message") {
    return arrayFrom(item.content).flatMap(partDeltas).concat(finishDeltas(item.status, item.usage));
  }
  if (isCall(t)) {
    const args = t === "function_call" ? argsOf(item.arguments) : item.input;
    return [{ kind: "tool_call", id: callId(item) ?? "", name: str(item.name) ?? "", arguments: args, final: true }];
  }
  if (isResult(t)) {
    return [{ kind: "tool_result", callId: str(item.call_id) ?? "", data: item.output, text: str(item.output) }];
  }
  if (t === "reasoning") return summaries(item).map((text) => ({ kind: "thinking", text }));
  return [{ kind: "unknown", data: item, name: t }];
}

export function openaiResNonStreamDeltas(data: Item | null | undefined): Delta[] {
  if (!isObj(data)) return [];
  return arrayFrom(data.output).flatMap(outputDeltas).concat(finishDeltas(data.status, data.usage));
}

function requestParts(part: Item): ContentPart[] {
  const text = partText(part);
  if (text !== undefined) return [{ type: "text", text }];
  const name = str(part.type);
  if (name === "input_image") return [{ type: "image", url: str(part.image_url), label: "image", mimeType: str(part.detail) }];
  return name ? [{ type: "unknown", data: part, name }] : [];
}

export function openaiResParseRequest(body: Item): ParsedRequest {
  const messages: Message[] = [];
  let role = "system";
  let parts: ContentPart[] = [];
  function flush() {
    if (parts.length || role !== "system") messages.push({ role, parts, toolCalls: [] });
    parts = [];
  }

  for (const item of itemsOf(body.input)) {
    const t = str(item.type);
    if (!t) continue;
    if (isCall(t) || t === "reasoning") {
      if (role !== "assistant") flush();
      role = "assistant";
      if (t === "reasoning") {
        for (const text of summaries(item)) parts.push({ type: "thinking", text });
      } else {
        parts.push(toolUse(callId(item), item.name, item.arguments ?? item.input));
      }
      continue;
    }

    flush();
    if (t === "message") {
      role = str(item.role) ?? "assistant";
      parts = arrayFrom(item.content).flatMap(requestParts);
    } else if (isResult(t)) {
      role = "tool";
      parts.push({ type: "tool_result", callId: str(item.call_id) ?? "", content: item.output });
    } else {
      role = "unknown";
      parts.push({ type: "unknown", data: item, name: t });
    }
  }
  flush();
  attachToolResultNames(messages);
  for (const { parts } of messages) {
    for (const p of parts) {
      if (p.type === "tool_result") p.toolCall = str(p.toolCall);
    }
  }
  return {
    protocol: "openai-res",
    model: str(body.model),
    system: str(body.instructions),
    messages,
    tools: parseToolDeclarations(body.tools, "openai-res"),
    params: paramsOf(body, OPENAI_RES_RESERVED),
    errors: [],
  };
}
