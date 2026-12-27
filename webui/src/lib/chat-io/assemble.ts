import type { ContentPart, Delta, ToolCall } from "./types";

export interface AssembledResponse {
  text: string;
  thinking: string;
  toolCalls: ToolCall[];
  toolResults: ContentPart[];
  unknown: ContentPart[];
  usage?: unknown;
  finishReason?: string;
}

export function emptyAssembled(): AssembledResponse {
  return { text: "", thinking: "", toolCalls: [], toolResults: [], unknown: [] };
}

/** 四协议的流式与整包响应共用装配器，正文与思考各自按到达顺序累加。 */
export function applyChunk(out: AssembledResponse, d: Delta): AssembledResponse {
  switch (d.kind) {
    case "text":
    case "thinking":
      if (d.text) out[d.kind] += d.text;
      break;
    case "tool_call": {
      // 按 id 建索引，找不到再退回 index：id 跨分片稳定，index 只在"同一响应
      // 的多个并发调用"里有意义。两者都没有时才新建条目。
      let target = d.id ? out.toolCalls.find((c) => c.id === d.id) : undefined;
      if (!target && d.index !== undefined) target = out.toolCalls.find((c) => c.index === d.index);
      if (!target) {
        const incoming: ToolCall = { name: d.name ?? "", arguments: d.arguments };
        if (d.id) incoming.id = d.id;
        if (d.index !== undefined) incoming.index = d.index;
        out.toolCalls.push(incoming);
      } else if (d.final) {
        if (d.name) target.name = d.name;
        if (d.arguments !== undefined) target.arguments = d.arguments;
      } else {
        if (d.name) target.name += d.name;
        target.arguments = accumulate(target.arguments, d.arguments);
      }
      break;
    }
    case "tool_result":
      out.toolResults.push({ type: "tool_result", callId: d.callId ?? d.id ?? "", content: d.data, toolCall: d.name });
      break;
    case "unknown":
      out.unknown.push({ type: "unknown", data: d.data, text: d.text, name: d.name, index: d.index, mimeType: d.mimeType });
      break;
  }

  if (d.usage !== undefined) out.usage = d.usage;
  if (d.finish) out.finishReason = d.finish;
  return out;
}

/**
 * 分片累积：两个字符串相接（流式 tool call 的参数逐片到达）；一方是非字符串
 * 就整体替换（非流式的完整对象）；空值不覆盖已有内容。
 */
function accumulate(prev: unknown, next: unknown): unknown {
  if (next === undefined || next === null) return prev;

  return typeof prev === "string" && typeof next === "string" ? prev + next : next;
}

/**
 * 把 tool_result 回挂到它回应的调用名上。
 *
 * 参照实现里这一步是每次遍历历史消息做一次 filter，O(n²)；这里先建一次
 * id → 调用名 的表再回填，整条消息序列只走一遍。协议侧已经给出调用名的
 * （Gemini 按名匹配、Responses 按 call_id 反查）保留原值不动。
 */
export function attachToolResultNames(messages: Array<{ parts: ContentPart[] }>): void {
  const byId = new Map<string, string>();
  for (const m of messages) {
    for (const p of m.parts) {
      if (p.type === "tool_use" && p.call.id && !byId.has(p.call.id)) byId.set(p.call.id, p.call.name);
    }
  }

  for (const m of messages) {
    for (const p of m.parts) {
      if (p.type === "tool_result" && !p.toolCall) p.toolCall = byId.get(p.callId);
    }
  }
}
