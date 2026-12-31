// @vitest-environment node

import { beforeAll, describe, expect, it } from "vitest"

import type { ChatLog } from "@/lib/api"
import { io } from "@/routes/logs-test-fixtures"
import { english, expectText, privateLog } from "@/lib/log-diagnostic-test-fixtures"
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

function log(over: Partial<ChatLog> = {}) {
  return privateLog({
    Status: "error", upstream_style: "anthropic", bridge_notes: "SECRET_BRIDGE",
    Error: "SECRET_ERROR https://SECRET_URL", Retry: 2, Backup: true, ChatIO: false,
    ProxyTime: 2_000_000_000, FirstChunkTime: 500_000_000, ChunkTime: 3_000_000_000,
    Tps: 10, Size: 4096, currency: "SECRET_CURRENCY",
    prompt_tokens: 0, completion_tokens: 0, total_tokens: 0,
    prompt_tokens_details: { cached_tokens: 0 },
    ...over,
  })
}

let t: DiagnosticTranslate
beforeAll(async () => { t = await english("compare") })

function expectPrivate(data: unknown, markdown: string, ids: string[]) {
  expectText(JSON.stringify(data) + "\n" + markdown, [], [...ids, "2026-10-02", "https://"])
  expect(markdown).not.toContain("diagnostic.")
  expect(markdown.length).toBeLessThanOrEqual(LOG_DIAGNOSTIC_MAX_CHARS)
}

describe("log diagnostic · single log", () => {
  it.each([undefined, {}, { cached_tokens: -1 }, { cached_tokens: 101 }, { cached_tokens: "SECRET_COUNT" }])(
    "never reports missing or invalid reads as misses: %j", (details) => {
      const row = log({ prompt_tokens: 100, prompt_tokens_details: details as ChatLog["prompt_tokens_details"] })
      const data = buildLogDiagnostic(row)
      expect(data.sample.cachedTokens).toBeNull()
      expect(data.sample.cacheHitRate).toBeNull()
      expect(data.issues).not.toContainEqual({ code: "cacheMiss" })
    }
  )

  it.each([0, 42, undefined])("invalid reads override both counts and missing flags: %s", cached_tokens => {
    const row = log({ prompt_tokens: 100, prompt_tokens_details: {
      cached_tokens, cache_invalid: true, cache_unreported: true, cache_write_tokens: 20,
    } })
    const single = buildLogDiagnostic(row)
    const comparison = buildCompareDiagnostic([{ log: row, io: null, structure: extractStructure("") }])
    expect(single.sample).toMatchObject({ cache: { read: "invalid", write: 20 }, cachedTokens: null, cacheHitRate: null })
    expect(single.issues).not.toContainEqual({ code: "cacheMiss" })
    expect(comparison.issues.map(issue => issue.code)).not.toContain("cacheMissCount")
    for (const text of [renderLogDiagnosticMarkdown(single, t), renderCompareDiagnosticMarkdown(comparison, t)]) {
      expectText(text, ["Cached tokens: Invalid", "Cache write: 20"])
    }
  })

  it.each(["zh-CN", "zh-TW", "en-US"])("translates all stream outcomes and outbound header sources in %s", async language => {
    const i18n = (await import("@/i18n")).default
    await i18n.changeLanguage(language)
    const translate = i18n.getFixedT(language, "compare")
    const labels = i18n.getFixedT(language, "logs")
    const sources = ["body", "header", "root", "random", "custom", "none", "mixed"] as const
    const terminals = ["completed", "incomplete", "failed", "unconfirmed"] as const
    for (const [index, source] of sources.entries()) {
      const terminal = terminals[index % terminals.length]
      const data = buildLogDiagnostic(log({ Style: "openai-res", upstream_style: "openai-res", prompt_tokens_details: {
        stream_terminal: terminal, responses_diagnostic: { session_source: source },
      } }))
      const markdown = renderLogDiagnosticMarkdown(data, key => String(translate(key as never)))
      expectText(markdown, [labels(`cache.terminal.${terminal}`), labels(`cache.responses.sources.${source}`)],
        ["cache.", "diagnostic.", "上次", "vs. previous"])
    }
  })

  it("rejects malformed flags, extra fields and enums from other diagnostic fields", () => {
    const details = {
      cached_tokens: 12, cache_invalid: "true", cache_unreported: 1, stream_terminal: "constructor",
      responses_diagnostic: {
        key_present: "false", upstream_key_present: 1, key_changed: [], session_header_present: {},
        session_source: "SECRET_HEADER", random_fallback: 0, previous_key: "append", previous_header: "__proto__",
        tools: "SECRET_TOOLS", instructions: ["same"], reasoning: "random", history: "absent", key: "SECRET_KEY",
      },
    }
    const row = log({ Style: "openai-res", upstream_style: "", prompt_tokens: 100,
      prompt_tokens_details: details as unknown as ChatLog["prompt_tokens_details"] })
    const data = buildLogDiagnostic(row)
    expect(data.sample.cachedTokens).toBe(12)
    expectPrivate(data, renderLogDiagnosticMarkdown(data, t), ["constructor", "__proto__", "append", "absent"])
    expect(data.sample.cache).toEqual(sanitizeLogMetadata({ ...row, prompt_tokens_details: { cached_tokens: 12 } }).cache)
  })

  it.each([["openai", "openai-res"], ["openai-res", "chatgpt-oauth"], ["openai-res", "anthropic"]])(
    "ignores Responses-only metadata on %s → %s", (Style, upstream_style) => {
      const row = log({ Style, upstream_style, prompt_tokens_details: { stream_terminal: "failed" } })
      const sample = sanitizeLogMetadata({ ...row, prompt_tokens_details: {
        ...row.prompt_tokens_details, responses_diagnostic: { history: "append", random_fallback: true },
      } })
      expect(sample).toEqual(sanitizeLogMetadata(row))
    }
  )

  it("does not derive a hit rate from conflicting read and write counts", () => {
    const data = buildLogDiagnostic(log({ prompt_tokens: 100, prompt_tokens_details: {
      cached_tokens: 65, cache_write_tokens: 36,
    } }))
    expect(data.sample.cacheHitRate).toBeNull()
    expectText(renderLogDiagnosticMarkdown(data, t), ["Cached tokens: Invalid", "Cache write: Invalid"])
  })

  it.each([
    [101, undefined, undefined, "invalid", null, null],
    [40, 20, 19, "invalid", "invalid", "invalid"],
    [40, 20, 21, "invalid", "invalid", "invalid"],
    [40, 41, undefined, "invalid", "invalid", null],
    [40, undefined, 0, 40, null, 0],
    [40, 20, 20, 40, 20, 20],
    [undefined, 20, 20, null, 20, 20],
    [undefined, 60, 41, null, "invalid", "invalid"],
  ] as const)("checks reported write %s against TTLs %s and %s without filling gaps", (write, short, long, expectedWrite, ttl30m, ttl12h) => {
    const sample = sanitizeLogMetadata(log({ prompt_tokens: 100, prompt_tokens_details: {
      cache_write_tokens: write, cache_write_tokens_details: { ttl_30m_tokens: short, ttl_12h_tokens: long },
    } }))
    expect(sample.cache).toMatchObject({ read: null, write: expectedWrite, ttl30m, ttl12h })
  })

  it("rejects extra fields, invalid enums and coerced cache counts before rendering", () => {
    const details = {
      cached_tokens: 4, cache_write_tokens: "SECRET_COUNT",
      cache_write_tokens_details: { ttl_30m_tokens: -1, ttl_12h_tokens: 9, extra: "SECRET_TTL" },
      cache_diagnostic: {
        session_policy: "SECRET_POLICY", key_present: "SECRET_BOOL", upstream_key_present: false,
        session_header_applied: 1, cache_mode: "constructor", explicit_breakpoints: 1.5,
        skip_reason: "SECRET_REASON", key: "SECRET_KEY",
      },
    }
    const data = buildLogDiagnostic(log({ prompt_tokens: 100, prompt_tokens_details: details as unknown as ChatLog["prompt_tokens_details"] }))
    const markdown = renderLogDiagnosticMarkdown(data, t)
    expectPrivate(data, markdown, ["constructor"])
    expectText(markdown, ["Cache write: Invalid", "30 min write: Invalid", "12 h write: 9", "Explicit breakpoints: Invalid"])
  })

  it("keeps only whitelisted numbers/status and picks the most recent matching success peer", () => {
    const failed = log()
    const recentPeer = privateLog({
      ID: 555555, CreatedAt: "2026-10-01T12:00:00+08:00", Retry: 1,
      upstream_style: "openai", bridge_notes: "SECRET_BRIDGE", Backup: true, currency: "SECRET_CURRENCY",
    })
    const later = { ...recentPeer, CreatedAt: "2026-10-02T11:00:00+08:00" }
    const peers = [
      { ...recentPeer, ID: 666666, CreatedAt: "2026-09-01T12:00:00+08:00" },
      { ...later, ID: 777777, ProviderModel: "OTHER_MODEL" },
      { ...later, ID: 888888, Name: "OTHER_NAME" },
      { ...recentPeer, ID: 999999, Status: "error" },
      recentPeer,
    ]
    const data = buildLogDiagnostic(failed, peers)
    const markdown = renderLogDiagnosticMarkdown(data, t)
    expectPrivate(data, markdown, [failed, ...peers].map((row) => String(row.ID)))
    expect(data.sample).toMatchObject({
      status: "error", hasIO: false, backup: true, bridged: true, proxyMs: 2000, cacheHitRate: null,
    })
    expect(data.peerStatus).toBe("available")
    expect(data.peer).toMatchObject({ retry: 1, totalTokens: 1500 })
    expect(data.comparison).toMatchObject({ retry: 1, totalTokens: -1500 })
    expect(data.issues.map((issue) => issue.code)).toEqual(
      expect.arrayContaining(["statusError", "missingIO", "retries", "backupUsed", "bridged"])
    )

    expectText(markdown, ["# Request diagnosis", "Successful sample reference", "Proxy time", "2000 ms", "1500"])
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
    const zero = { FirstChunkTime: 0, ChunkTime: 0, Tps: 0 }
    const unknown = { firstChunkMs: null, completionMs: null, tps: null }
    const failedData = buildLogDiagnostic(log({ ...zero, ProxyTime: 0 }), [privateLog({ ID: 555555, Tps: 30 })])
    expect(failedData.sample).toMatchObject(unknown)
    expect(failedData.comparison).toMatchObject(unknown)
    expectText(renderLogDiagnosticMarkdown(failedData, t), [
      "first chunk Unknown", "completion Unknown", "TPS Unknown",
    ], ["first chunk -"])
    expect(sanitizeLogMetadata(log({ Status: "running", ...zero }))).toMatchObject(unknown)
    expect(sanitizeLogMetadata(log())).toMatchObject({ firstChunkMs: 500, completionMs: 3000, tps: 10 })
    expect(sanitizeLogMetadata(log({ Status: "success", ...zero }))).toMatchObject({
      firstChunkMs: 0, completionMs: 0, tps: 0,
    })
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

  function compareInput(over: Partial<CompareDiagnosticInput> = {}, Input = richInput("SECRET_TEXT_A")) {
    return {
      log: log({ Status: "success", Error: "", ChatIO: true }),
      io: io({ Input }),
      structure: extractStructure(Input),
      failed: false,
      ...over,
    }
  }

  it("never emits raw ids, names, tool names, roles, URLs or error text", () => {
    const second = compareInput({
      log: log({ ID: 555555, Status: "success", Error: "", ChatIO: true }),
    }, richInput("SECRET_TEXT_B"))
    const data = buildCompareDiagnostic([compareInput(), second])
    const markdown = renderCompareDiagnosticMarkdown(data, t)
    expectPrivate(data, markdown, ["424242", "555555"])
    expect(data.prefix).toMatchObject({ validIO: 2, entryCount: 3, tools: 2, system: 1, messages: 0 })
    expect(data.requests[0].alias).toBe("request_1")
    expect(data.requests[1].alias).toBe("request_2")
    expect(data.requests[0].divergence).toEqual({ state: "diverges", at: 4, kind: "message" })
    expect(data.requests[0].structure).toEqual({ tools: 2, system: 1, messages: 1, total: 4 })
    expectText(markdown, [
      "# Request comparison diagnosis", "Shared prefix entries: 3", "tools 2 · system 1 · messages 0",
      "from entry 4 (message)", "request_1",
    ], ["#424242"])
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

    expect(data.prefix).toMatchObject({
      validIO: 1, missingIO: 1, loadFailed: 1, entryCount: null, tools: null, system: null, messages: null,
    })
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
    expectText(markdown, ["Fewer than 2 requests have valid IO", "Valid IO: 1"], [
      "Shared prefix entries", "Fully contains the shared prefix", "from entry", "SECRET", "424242", "555555",
    ])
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
    const data = buildCompareDiagnostic([a, b].map((input, index) =>
      compareInput({ log: log({ ID: index + 1, Status: "success" }) }, input)
    ))
    expect(data.prefix.entryCount).toBe(0)
    expect(data.requests[0].divergence).toEqual({ state: "diverges", at: 1, kind: "tool" })
    expect(data.issues).toContainEqual({ code: "noSharedPrefix" })
    const markdown = renderCompareDiagnosticMarkdown(data, t)
    expect(markdown).toContain("Shared prefix entries: 0")
    expect(markdown).toContain("there is no shared prefix")
    expect(markdown).not.toContain("SECRET")
  })
})
