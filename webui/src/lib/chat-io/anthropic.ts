import type { ContentPart, Delta, ParsedRequest } from "./types";
import { argsOf, arrayFrom, finishDeltas, flattenSystem, isNum, isObj, messageOf, obj, str } from "./util";
import { paramsOf, parseToolDeclarations, toolUse } from "./tools";

const ANTHROPIC_RESERVED = ["model", "messages", "system", "tools", "tool_choice", "metadata", "stream"];

export function anthropicToDeltas(chunk: Record<string, unknown>): Delta[] {
  const type = str(chunk.type);
  if (!type) return [];
  const index = isNum(chunk.index) ? chunk.index : undefined;
  if (type === "content_block_start") {
    const block = obj(chunk.content_block);
    if (block?.type !== "tool_use") return [];
    return [{ kind: "tool_call", index, id: str(block.id) ?? "", name: str(block.name) ?? "", arguments: undefined }];
  }

  const delta = obj(chunk.delta);
  if (type === "message_delta") return finishDeltas(delta?.stop_reason, chunk.usage);
  if (type === "error") return [{ kind: "unknown", data: chunk.error ?? chunk }];
  if (type !== "content_block_delta") return [{ kind: "unknown", data: chunk }];
  if (!delta) return [];

  switch (delta.type) {
    case "text_delta":
      return [{ kind: "text", text: str(delta.text) ?? "" }];
    case "thinking_delta":
      return [{ kind: "thinking", text: str(delta.thinking) ?? "" }];
    case "input_json_delta":
      return [{ kind: "tool_call", index, id: "", name: "", arguments: str(delta.partial_json) }];
    case "signature_delta":
      return [{ kind: "unknown", data: { signature: delta.signature }, text: str(delta.signature) }];
    default:
      return [{ kind: "unknown", data: delta, text: str(delta.text), index }];
  }
}

export function anthropicNonStreamDeltas(message: Record<string, unknown> | null | undefined): Delta[] {
  if (!isObj(message)) return [];
  const out = arrayFrom(message.content).flatMap(deltasFromBlock);
  return out.concat(finishDeltas(message.stop_reason, message.usage));
}

export function deltasFromBlock(block: Record<string, unknown>): Delta[] {
  const t = str(block.type);
  if (!t) return [];
  if (t === "text") return [{ kind: "text", text: str(block.text) ?? "" }];
  if (t === "thinking" || t === "redacted_thinking") {
    return [{ kind: "thinking", text: str(block.thinking) ?? str(block.data) ?? "" }];
  }
  if (t === "tool_use") {
    return [{ kind: "tool_call", id: str(block.id) ?? "", name: str(block.name) ?? "", arguments: argsOf(block.input) }];
  }
  if (t === "tool_result") {
    return [{ kind: "tool_result", callId: str(block.tool_use_id) ?? "", data: block.content, text: textOf(block.content) }];
  }
  if (t === "image") {
    const source = obj(block.source);
    return [{ kind: "unknown", data: block, name: t, mimeType: str(source?.media_type), text: str(source?.data) }];
  }
  return [{ kind: "unknown", data: block, name: t }];
}

function textOf(content: unknown): string | undefined {
  if (typeof content === "string") return content;
  if (Array.isArray(content)) {
    return content.map((c) => typeof c === "string" ? c : str(c?.text) ?? JSON.stringify(c)).join("\n");
  }
  if (isObj(content)) return str(content.text) ?? JSON.stringify(content);
}

function requestBlock(block: Record<string, unknown>): ContentPart[] {
  if (block.type === "tool_use") return [toolUse(str(block.id), block.name, block.input)];
  if (block.type === "tool_result") {
    return [{ type: "tool_result", callId: str(block.tool_use_id) ?? "", content: block.content, toolCall: undefined }];
  }
  return deltasFromBlock(block).map((d) => {
    if (d.kind === "text" || d.kind === "thinking") return { type: d.kind, text: d.text! };
    if (d.name === "image") return { type: "image", mimeType: d.mimeType, data: d.text };
    return { type: "unknown", data: block, name: d.name };
  });
}

export function anthropicParseRequest(body: Record<string, unknown>): ParsedRequest {
  const messages = arrayFrom(body.messages).map((m) => {
    const text = str(m.content);
    return messageOf(m.role, text ? [{ type: "text", text }] : arrayFrom(m.content).flatMap(requestBlock));
  });
  return {
    protocol: "anthropic",
    model: str(body.model),
    system: flattenSystem(Array.isArray(body.system) ? { parts: body.system } : body.system),
    messages,
    tools: parseToolDeclarations(body.tools, "anthropic"),
    params: paramsOf(body, ANTHROPIC_RESERVED),
    errors: [],
  };
}
