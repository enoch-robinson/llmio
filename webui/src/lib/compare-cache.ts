import type { ChatIO } from "@/lib/api"
import { isObj, obj, toChunk } from "@/lib/chat-io/util"
import { MAX_MESSAGES, MAX_TOOLS } from "@/lib/compare"
import { cacheCount } from "@/lib/log-cache"

type Comparison = "same" | "different" | "absent" | "oneMissing" | "unknown"

function compare(a: unknown, b: unknown): Comparison {
  if (a == null || b == null) return a == null && b == null ? "absent" : "oneMissing"
  return JSON.stringify(a) === JSON.stringify(b) ? "same" : "different"
}

function compareTools(a: unknown, b: unknown): { definitions: Comparison; order: Comparison } {
  const valid = (tools: unknown): tools is Record<string, unknown>[] =>
    Array.isArray(tools) && tools.length <= MAX_TOOLS && tools.every(isObj)
  if (!valid(a) || !valid(b)) return { definitions: "unknown", order: "unknown" }
  if (!a.length || !b.length) {
    const missing = a.length === b.length ? "absent" : "oneMissing"
    return { definitions: missing, order: missing }
  }
  const left = a.map(tool => JSON.stringify(tool))
  const right = b.map(tool => JSON.stringify(tool))
  const equal = () => left.length === right.length && left.every((value, i) => value === right[i])
  if (equal()) return { definitions: "same", order: "same" }
  left.sort()
  right.sort()
  if (equal()) return { definitions: "same", order: "different" }
  const identity = (tool: Record<string, unknown>) =>
    [tool.type, tool.name ?? obj(tool.function)?.name ?? tool.server_label]
  return { definitions: "different", order: compare(a.map(identity), b.map(identity)) }
}

function inputOf(raw: unknown): unknown[] | null {
  if (typeof raw === "string") return [raw]
  return Array.isArray(raw) && raw.length <= MAX_MESSAGES && raw.every(item => isObj(item) || typeof item === "string")
    ? raw : null
}

function developers(input: unknown[]) {
  const entries = input.filter(item => isObj(item) && (item.role === "developer" || item.role === "system") &&
    (item.type === "message" || !item.type))
  return entries.length ? entries : null
}

function historyOf(a: unknown[], b: unknown[]) {
  let common = 0
  while (common < Math.min(a.length, b.length) && compare(a[common], b[common]) === "same") common++
  const kind = common < a.length ? "different" : common < b.length ? "append" : "same"
  return { kind, common } as const
}

export function compareResponseInputs(left: string, right: string) {
  const a = obj(toChunk(left))
  const b = obj(toChunk(right))
  if (!a || !b) return null
  try {
    const leftInput = inputOf(a.input)
    const rightInput = inputOf(b.input)
    const invalidKey = [a.prompt_cache_key, b.prompt_cache_key].some(
      key => key != null && (typeof key !== "string" || !key.trim())
    )
    return {
      key: invalidKey ? "unknown" : compare(a.prompt_cache_key, b.prompt_cache_key),
      ...compareTools(a.tools ?? [], b.tools ?? []),
      instructions: compare(a.instructions, b.instructions),
      developer: leftInput && rightInput ? compare(developers(leftInput), developers(rightInput)) : "unknown",
      reasoning: compare(a.reasoning, b.reasoning),
      history: leftInput && rightInput ? historyOf(leftInput, rightInput) : null,
    } as const
  } catch {
    return null
  }
}

function isTerminalStatus(status: unknown) {
  return status === "completed" || status === "incomplete" || status === "failed"
}

function terminalUsage(io: Pick<ChatIO, "OfString" | "OfStringArray">) {
  const stream = Array.isArray(io.OfStringArray) && io.OfStringArray.length > 0
  const chunks = stream ? io.OfStringArray! : [io.OfString]
  for (let i = chunks.length - 1; i >= 0; i--) {
    const chunk = obj(toChunk(chunks[i]))
    if (!chunk) continue
    const response = obj(chunk.response)
    const terminalEvent = chunk.type === "response.completed" || chunk.type === "response.incomplete" || chunk.type === "response.failed"
    if (terminalEvent || (stream && chunk.type == null && isTerminalStatus(response?.status))) {
      return obj(response?.usage ?? chunk.usage)
    }
    if (!stream && chunk.type == null && (chunk.status == null || isTerminalStatus(chunk.status))) return obj(chunk.usage)
  }
}

export function terminalCacheCounts(io: Pick<ChatIO, "OfString" | "OfStringArray">) {
  const details = obj(terminalUsage(io)?.input_tokens_details)
  return { read: cacheCount(details?.cached_tokens), write: cacheCount(details?.cache_write_tokens) }
}
