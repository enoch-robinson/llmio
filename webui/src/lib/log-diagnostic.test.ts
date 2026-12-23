// @vitest-environment node

import { beforeAll, describe, expect, it } from "vitest"

import type { ChatIO, ChatLog } from "@/lib/api"
import { extractStructure } from "@/lib/compare"
import {
  LOG_DIAGNOSTIC_MAX_CHARS,
  buildCompareDiagnostic,
  buildLogDiagnostic,
  renderCompareDiagnosticMarkdown,
  renderLogDiagnosticMarkdown,
  sanitizeLogMetadata,
  selectSuccessPeer,
  type CompareDiagnosticInput,
  type DiagnosticTranslate,
} from "@/lib/log-diagnostic"

const SECRETS = [
  "SECRET_REQUEST_NAME",
  "SECRET_PROVIDER_MODEL",
  "SECRET_PROVIDER",
  "SECRET_TRACE",
  "SECRET_SESSION",
  "SECRET_UA",
  "SECRET_IP",
  "SECRET_KEY",
  "SECRET_ERROR",
  "SECRET_URL",
  "SECRET_BRIDGE",
  "SECRET_CURRENCY",
  "SECRET_TOOL",
  "SECRET_SYSTEM",
  "SECRET_ROLE",
  "SECRET_TEXT",
  "SECRET_STATUS",
]

function log(over: Partial<ChatLog> = {}): ChatLog {
  return {
    ID: 424242,
    CreatedAt: "2026-10-02T10:00:00+08:00",
    Name: "SECRET_REQUEST_NAME",
    TraceID: "SECRET_TRACE",
    SessionID: "SECRET_SESSION",
    ProviderModel: "SECRET_PROVIDER_MODEL",
    ProviderName: "SECRET_PROVIDER",
    Status: "error",
    Style: "openai",
    upstream_style: "anthropic",
    bridge_notes: "SECRET_BRIDGE",
    UserAgent: "SECRET_UA",
    RemoteIP: "SECRET_IP",
    Error: "SECRET_ERROR https://SECRET_URL",
    Retry: 2,
    ProxyTime: 2_000_000_000,
    FirstChunkTime: 500_000_000,
    ChunkTime: 3_000_000_000,
    Tps: 10,
    ChatIO: false,
    Backup: true,
    Size: 4096,
    prompt_tokens: 0,
    completion_tokens: 0,
    total_tokens: 0,
    prompt_tokens_details: { cached_tokens: 0 },
    key_name: "SECRET_KEY",
    input_price: 0,
    cache_read_price: 0,
    output_price: 0,
    currency: "SECRET_CURRENCY",
    ...over,
  }
}

function io(input: string, over: Partial<ChatIO> = {}): ChatIO {
  return { ID: 1, CreatedAt: "", UpdatedAt: "", LogId: 1, Input: input, Style: "openai", ...over }
}

let t: DiagnosticTranslate

beforeAll(async () => {
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("en-US")
  const fixed = i18n.getFixedT("en-US", "compare")
  t = (key, options) =>
    options
      ? String(fixed(key as never, options as never))
      : String(fixed(key as never))
})

describe("log diagnostic · single log", () => {
  it("keeps only whitelisted numbers/status and picks the most recent matching success peer", () => {
    const failed = log()
    const recentPeer = log({
      ID: 555555,
      CreatedAt: "2026-10-01T12:00:00+08:00",
      Status: "success",
      Error: "",
      Retry: 1,
      ChatIO: true,
      upstream_style: "openai",
      ProxyTime: 1_000_000_000,
      FirstChunkTime: 200_000_000,
      ChunkTime: 2_000_000_000,
      Tps: 40,
      Size: 2048,
      prompt_tokens: 1000,
      completion_tokens: 500,
      total_tokens: 1500,
      prompt_tokens_details: { cached_tokens: 250 },
    })
    const olderPeer = log({ ...recentPeer, ID: 666666, CreatedAt: "2026-09-01T12:00:00+08:00" })
    const wrongModel = log({
      ...recentPeer,
      ID: 777777,
      CreatedAt: "2026-10-02T11:00:00+08:00",
      ProviderModel: "OTHER_MODEL",
    })
    const wrongName = log({
      ...recentPeer,
      ID: 888888,
      CreatedAt: "2026-10-02T11:00:00+08:00",
      Name: "OTHER_NAME",
    })
    const failedPeer = log({ ...recentPeer, ID: 999999, Status: "error" })

    const data = buildLogDiagnostic(failed, [olderPeer, wrongModel, wrongName, failedPeer, recentPeer])
    const markdown = renderLogDiagnosticMarkdown(data, t)
    const serialized = `${JSON.stringify(data)}\n${markdown}`

    for (const secret of SECRETS) expect(serialized).not.toContain(secret)
    for (const id of ["424242", "555555", "666666", "777777", "888888", "999999"]) {
      expect(serialized).not.toContain(id)
    }
    expect(serialized).not.toContain("2026-10-02")
    expect(serialized).not.toContain("https://")

    expect(data.sample.status).toBe("error")
    expect(data.sample.hasIO).toBe(false)
    expect(data.sample.backup).toBe(true)
    expect(data.sample.bridged).toBe(true)
    expect(data.sample.proxyMs).toBe(2000)
    expect(data.sample.cacheHitRate).toBeNull()
    expect(data.peerStatus).toBe("available")
    expect(data.peer?.retry).toBe(1)
    expect(data.peer?.totalTokens).toBe(1500)
    expect(data.comparison).toMatchObject({ retry: 1, totalTokens: -1500 })
    expect(data.issues.map((issue) => issue.code)).toEqual(
      expect.arrayContaining(["statusError", "missingIO", "retries", "backupUsed", "bridged"])
    )

    expect(markdown).toContain("# Request diagnosis")
    expect(markdown).toContain("Successful sample reference")
    expect(markdown).toContain("Proxy time")
    expect(markdown).toContain("2000 ms")
    expect(markdown).toContain("1500")
    expect(markdown).not.toContain("diagnostic.")
    expect(markdown.length).toBeLessThanOrEqual(LOG_DIAGNOSTIC_MAX_CHARS)
  })

  it("states the peer limitation without making any request when no matching success exists", () => {
    const failed = log()
    const other = log({ ID: 555555, Status: "success", Name: "OTHER_NAME", ProviderModel: "OTHER_MODEL" })
    const selection = selectSuccessPeer(failed, [other, failed])
    expect(selection).toBeNull()

    const data = buildLogDiagnostic(failed, [other, failed])
    const markdown = renderLogDiagnosticMarkdown(data, t)
    expect(data.peerStatus).toBe("unavailable")
    expect(data.peer).toBeNull()
    expect(data.issues).toContainEqual({ code: "peerUnavailable" })
    expect(markdown).toContain("No comparable successful sample")
    expect(markdown).toContain("No new network request was made.")
    expect(markdown).not.toContain("Delta (sample - successful sample)")
  })

  it("marks unobserved zero timings/TPS on failed or running logs as unknown without fake deltas", () => {
    const failedZero = log({
      FirstChunkTime: 0,
      ChunkTime: 0,
      Tps: 0,
      ProxyTime: 0,
    })
    const peerSuccess = log({
      ID: 555555,
      Status: "success",
      Error: "",
      ChatIO: true,
      FirstChunkTime: 200_000_000,
      ChunkTime: 2_000_000_000,
      Tps: 30,
    })
    const failedData = buildLogDiagnostic(failedZero, [peerSuccess])
    expect(failedData.sample.firstChunkMs).toBeNull()
    expect(failedData.sample.completionMs).toBeNull()
    expect(failedData.sample.tps).toBeNull()
    expect(failedData.comparison?.firstChunkMs).toBeNull()
    expect(failedData.comparison?.completionMs).toBeNull()
    expect(failedData.comparison?.tps).toBeNull()
    const failedMarkdown = renderLogDiagnosticMarkdown(failedData, t)
    expect(failedMarkdown).toContain("first chunk Unknown")
    expect(failedMarkdown).toContain("completion Unknown")
    expect(failedMarkdown).toContain("TPS Unknown")
    expect(failedMarkdown).not.toContain("first chunk -")

    const running = sanitizeLogMetadata(log({ Status: "running", FirstChunkTime: 0, ChunkTime: 0, Tps: 0 }))
    expect(running.firstChunkMs).toBeNull()
    expect(running.completionMs).toBeNull()
    expect(running.tps).toBeNull()

    const failedWithValue = sanitizeLogMetadata(
      log({ Status: "error", FirstChunkTime: 500_000_000, ChunkTime: 3_000_000_000, Tps: 10 })
    )
    expect(failedWithValue.firstChunkMs).toBe(500)
    expect(failedWithValue.completionMs).toBe(3000)
    expect(failedWithValue.tps).toBe(10)

    const successZero = sanitizeLogMetadata(
      log({ Status: "success", FirstChunkTime: 0, ChunkTime: 0, Tps: 0 })
    )
    expect(successZero.firstChunkMs).toBe(0)
    expect(successZero.completionMs).toBe(0)
    expect(successZero.tps).toBe(0)
  })

  it("does not select a peer for non-failed logs and sanitizes unknown status/protocol values", () => {
    const success = log({
      ID: 111111,
      Status: "success",
      Error: "",
      ChatIO: true,
      prompt_tokens: 1000,
      prompt_tokens_details: { cached_tokens: 0 },
      upstream_style: "SECRET_STATUS",
      Style: "SECRET_STATUS",
    })
    const peer = log({ ...success, ID: 222222, ChatIO: true })
    const data = buildLogDiagnostic(success, [peer])
    expect(data.peerStatus).toBe("not_applicable")
    expect(data.peer).toBeNull()
    expect(data.sample.bridged).toBe(false)
    expect(data.issues).toContainEqual({ code: "cacheMiss" })
    const markdown = renderLogDiagnosticMarkdown(data, t)
    expect(markdown).not.toContain("Successful sample reference")
    expect(markdown).not.toContain("SECRET_STATUS")
    expect(markdown).toContain("Request diagnosis")

    const unknown = sanitizeLogMetadata(log({ Status: "SECRET_STATUS" }))
    expect(unknown.status).toBe("unknown")
    expect(JSON.stringify(unknown)).not.toContain("SECRET_STATUS")
  })
})

describe("log diagnostic · compare", () => {
  const richInput = (content: string) =>
    JSON.stringify({
      model: "SECRET_PROVIDER_MODEL",
      tools: [{ name: "SECRET_TOOL_A" }, { name: "SECRET_TOOL_B" }],
      system: "SECRET_SYSTEM",
      messages: [{ role: "SECRET_ROLE", content }],
    })

  function compareInput(over: Partial<CompareDiagnosticInput> = {}): CompareDiagnosticInput {
    const input = richInput("SECRET_TEXT_A")
    return {
      log: log({ ID: 424242, Status: "success", Error: "", ChatIO: true }),
      io: io(input),
      structure: extractStructure(input),
      failed: false,
      ...over,
    }
  }

  it("never emits raw ids, names, tool names, roles, URLs or error text", () => {
    const second = compareInput({
      log: log({ ID: 555555, Status: "success", Error: "", ChatIO: true }),
      structure: extractStructure(richInput("SECRET_TEXT_B")),
    })
    const secondIo = io(richInput("SECRET_TEXT_B"))
    second.io = secondIo

    const data = buildCompareDiagnostic([compareInput(), second])
    const markdown = renderCompareDiagnosticMarkdown(data, t)
    const serialized = `${JSON.stringify(data)}\n${markdown}`
    for (const secret of SECRETS) expect(serialized).not.toContain(secret)
    for (const id of ["424242", "555555"]) expect(serialized).not.toContain(id)
    expect(serialized).not.toContain("2026-10-02")
    expect(serialized).not.toContain("https://")

    expect(data.prefix.validIO).toBe(2)
    expect(data.prefix.entryCount).toBe(3)
    expect(data.prefix).toMatchObject({ tools: 2, system: 1, messages: 0 })
    expect(data.requests[0].alias).toBe("request_1")
    expect(data.requests[1].alias).toBe("request_2")
    expect(data.requests[0].divergence).toEqual({ state: "diverges", at: 4, kind: "message" })
    expect(data.requests[0].structure).toEqual({ tools: 2, system: 1, messages: 1, total: 4 })
    expect(markdown).toContain("# Request comparison diagnosis")
    expect(markdown).toContain("Shared prefix entries: 3")
    expect(markdown).toContain("tools 2 · system 1 · messages 0")
    expect(markdown).toContain("from entry 4 (message)")
    expect(markdown).toContain("request_1")
    expect(markdown).not.toContain("#424242")
    expect(markdown).not.toContain("diagnostic.")
    expect(markdown.length).toBeLessThanOrEqual(LOG_DIAGNOSTIC_MAX_CHARS)
  })

  it("does not infer a shared prefix or divergence with fewer than two valid IO", () => {
    const missingStructure = { tools: [], system: null, messages: [] }
    const items: CompareDiagnosticInput[] = [
      compareInput({
        log: log({ ID: 424242, Status: "error", Error: "SECRET_ERROR", Retry: 2 }),
        failed: false,
      }),
      {
        log: log({
          ID: 555555,
          Status: "SECRET_STATUS",
          Error: "SECRET_ERROR",
          ChatIO: false,
          Retry: 0,
          prompt_tokens: 1000,
          prompt_tokens_details: { cached_tokens: 0 },
        }),
        io: null,
        structure: missingStructure,
        failed: true,
      },
    ]
    const data = buildCompareDiagnostic(items)
    const markdown = renderCompareDiagnosticMarkdown(data, t)

    expect(data.prefix.validIO).toBe(1)
    expect(data.prefix.missingIO).toBe(1)
    expect(data.prefix.loadFailed).toBe(1)
    expect(data.prefix.entryCount).toBeNull()
    expect(data.prefix.tools).toBeNull()
    expect(data.prefix.system).toBeNull()
    expect(data.prefix.messages).toBeNull()
    expect(data.requests[0].divergence).toEqual({ state: "insufficient" })
    expect(data.requests[1].divergence).toEqual({ state: "unavailable" })
    expect(data.requests[1].structure).toBeNull()
    expect(data.issues).toEqual(
      expect.arrayContaining([
        { code: "insufficientIO", valid: 1, total: 2 },
        { code: "missingIOCount", value: 1 },
        { code: "loadFailedCount", value: 1 },
        { code: "failedRequests", value: 1 },
        { code: "totalRetries", value: 2 },
        { code: "cacheMissCount", value: 1 },
        { code: "cacheUnknownCount", value: 1 },
      ])
    )
    expect(markdown).toContain("Fewer than 2 requests have valid IO")
    expect(markdown).toContain("Valid IO: 1")
    expect(markdown).not.toContain("Shared prefix entries")
    expect(markdown).not.toContain("Fully contains the shared prefix")
    expect(markdown).not.toContain("from entry")
    expect(markdown).not.toContain("SECRET")
    expect(markdown).not.toContain("424242")
    expect(markdown).not.toContain("555555")
  })

  it("aggregates retries by max per explicit AuthKeyID+TraceID and per row when identifiers are missing", () => {
    const items = [
      compareInput({ log: log({ ID: 1, AuthKeyID: 34567, TraceID: "SECRET_TRACE_A", Retry: 1 }) }),
      compareInput({ log: log({ ID: 2, AuthKeyID: 34567, TraceID: "SECRET_TRACE_A", Retry: 2 }) }),
      compareInput({ log: log({ ID: 3, AuthKeyID: 34568, TraceID: "SECRET_TRACE_A", Retry: 1 }) }),
      compareInput({ log: log({ ID: 4, AuthKeyID: 34567, TraceID: "   ", Retry: 4 }) }),
      compareInput({ log: log({ ID: 5, AuthKeyID: undefined, TraceID: "SECRET_TRACE_A", Retry: 5 }) }),
      compareInput({ log: log({ ID: 6, AuthKeyID: -1, TraceID: "SECRET_TRACE_A", Retry: 6 }) }),
    ]
    const data = buildCompareDiagnostic(items)
    // 同一 AuthKeyID+TraceID 取 max(1,2)=2；不同 key 1；空 trace 4；缺 key 5；非法 key 6
    expect(data.issues).toContainEqual({ code: "totalRetries", value: 18 })
    const serialized = `${JSON.stringify(data)}\n${renderCompareDiagnosticMarkdown(data, t)}`
    expect(serialized).not.toContain("34567")
    expect(serialized).not.toContain("34568")
    expect(serialized).not.toContain("SECRET_TRACE_A")
  })

  it("reports zero shared prefix only when at least two valid IO exist", () => {
    const a = JSON.stringify({ tools: [{ name: "SECRET_TOOL_A" }], messages: [{ role: "user", content: "a" }] })
    const b = JSON.stringify({ tools: [{ name: "SECRET_TOOL_B" }], messages: [{ role: "user", content: "b" }] })
    const data = buildCompareDiagnostic([
      { log: log({ ID: 1, Status: "success" }), io: io(a), structure: extractStructure(a) },
      { log: log({ ID: 2, Status: "success" }), io: io(b), structure: extractStructure(b) },
    ])
    expect(data.prefix.entryCount).toBe(0)
    expect(data.requests[0].divergence).toEqual({ state: "diverges", at: 1, kind: "tool" })
    expect(data.issues).toContainEqual({ code: "noSharedPrefix" })
    const markdown = renderCompareDiagnosticMarkdown(data, t)
    expect(markdown).toContain("Shared prefix entries: 0")
    expect(markdown).toContain("there is no shared prefix")
    expect(markdown).not.toContain("SECRET")
  })
})
