import { applyChunk, emptyAssembled } from "./assemble";
import { anthropicNonStreamDeltas, anthropicParseRequest, anthropicToDeltas } from "./anthropic";
import { geminiCandidateDeltas, geminiNonStreamDeltas, geminiParseRequest } from "./gemini";
import { openaiParseRequest, openaiToDeltas } from "./openai";
import { openaiResNonStreamDeltas, openaiResParseRequest, openaiResToDeltas } from "./openai-res";
import { KNOWN_PROTOCOLS, type ChatInput, type ParsedRequest, type ParsedResponse, type Protocol } from "./types";
import { arrayFrom, isObj, obj, parseArgs, str, toChunk } from "./util";

export function detectProtocol(body: Record<string, unknown>): Protocol {
  if (Array.isArray(body.choices)) return "openai";
  if (Array.isArray(body.output)) return "openai-res";
  if (Array.isArray(body.candidates)) return "gemini";
  if (Array.isArray(body.content)) return "anthropic";
  if (Array.isArray(body.messages)) return body.model !== undefined ? "openai" : "anthropic";
  if (body.system !== undefined) return "anthropic";
  if (Array.isArray(body.input) || body.instructions !== undefined) return "openai-res";
  if (Array.isArray(body.contents) || body.systemInstruction !== undefined) return "gemini";
  return "openai";
}

function knownStyle(style: Protocol | null | undefined) {
  return style && KNOWN_PROTOCOLS.includes(style) ? style : undefined;
}

function modelOf(chunk: Record<string, unknown>) {
  return str(chunk.model) ?? str(chunk.modelVersion) ?? str(chunk.model_version)
    ?? str(obj(chunk.response)?.model) ?? str(obj(chunk.message)?.model);
}

function openaiWhole(chunk: Record<string, unknown>) {
  const choices = arrayFrom(chunk.choices).map((c) => ({ index: c.index, finish_reason: c.finish_reason, delta: c.message }));
  return openaiToDeltas({ choices });
}

const parsers = {
  openai: { request: openaiParseRequest, stream: openaiToDeltas, whole: openaiWhole },
  "openai-res": { request: openaiResParseRequest, stream: openaiResToDeltas, whole: openaiResNonStreamDeltas },
  anthropic: { request: anthropicParseRequest, stream: anthropicToDeltas, whole: anthropicNonStreamDeltas },
  gemini: { request: geminiParseRequest, stream: geminiCandidateDeltas, whole: geminiNonStreamDeltas },
};

export function parseRequest(io: ChatInput, style: Protocol | null | undefined): ParsedRequest {
  const known = knownStyle(style);
  const protocol = known ?? "openai";
  const raw = str(io.Input);
  const parsed = toChunk(raw);
  if (isObj(parsed)) return parsers[known ?? detectProtocol(parsed)].request(parsed);

  const empty = { protocol, messages: [], tools: [], params: {}, errors: [] };
  if (!raw) return empty;
  return { ...empty, errors: [{ protocol, message: "请求体不是合法的 JSON 对象" }], raw };
}

export function parseResponse(io: ChatInput, style: Protocol | null | undefined): ParsedResponse {
  const stream = Array.isArray(io.OfStringArray) && io.OfStringArray.length > 0;
  const rawChunks = stream ? io.OfStringArray! : [io.OfString];
  const out = emptyAssembled();
  const chunks: unknown[] = [];
  let protocol = knownStyle(style);
  let model: string | undefined;
  let malformed = 0;
  let unknown = 0;
  let hasInput = false;

  for (const raw of rawChunks) {
    if (typeof raw !== "string" || !raw) continue;
    hasInput = true;
    const { value, error } = parseArgs(raw);
    if (error) {
      if (raw.trim()) {
        malformed++;
        chunks.push(raw);
      }
      continue;
    }
    if (typeof value === "string") chunks.push(value);
    if (!isObj(value)) continue;

    chunks.push(value);
    protocol ??= detectProtocol(value);
    model ??= modelOf(value);
    const decode = parsers[protocol][stream ? "stream" : "whole"];
    for (const d of decode(value)) {
      applyChunk(out, d);
      if (d.kind === "unknown" && !d.text && d.usage === undefined && !d.finish) unknown++;
    }
  }

  return {
    protocol: protocol ?? "openai",
    stream,
    text: out.text,
    thinking: out.thinking,
    toolCalls: out.toolCalls,
    toolResults: out.toolResults as ParsedResponse["toolResults"],
    chunks,
    malformed,
    unknown,
    ...(hasInput && { model, usage: out.usage, finishReason: out.finishReason }),
  };
}
