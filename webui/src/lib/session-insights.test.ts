// @vitest-environment node

import { beforeAll, describe, expect, it } from "vitest"
import type { ChatLog } from "@/lib/api"
import { english, expectText, privateLog } from "@/lib/log-diagnostic-test-fixtures"
import { buildSessionInsights, renderSessionSummaryMarkdown, type SessionInsightsTranslate } from "@/lib/session-insights"

const time = (minute: number) => `2026-10-02T10:${String(minute).padStart(2, "0")}:00+08:00`
const log = (over: Partial<ChatLog> = {}) => privateLog({
  AuthKeyID: 0, input_price: 1_000_000, output_price: 2_000_000, ...over,
})
function session(...rows: Partial<ChatLog>[]) {
  const { groups } = buildSessionInsights(rows.map((row, i) => log({ ID: i + 1, TraceID: `t${i + 1}`, ...row })))
  expect(groups).toHaveLength(1)
  return groups[0]
}

let t: SessionInsightsTranslate
beforeAll(async () => { t = await english("logs") })

describe("session insights · grouping", () => {
  it("groups only non-empty SessionID with explicit numeric AuthKeyID and keeps keys separate", () => {
    const data = buildSessionInsights([
      log({ ID: 11 }), log({ ID: 12, CreatedAt: time(1) }),
      log({ ID: 13, AuthKeyID: 987654, CreatedAt: time(2) }),
      log({ ID: 14, SessionID: "" }), log({ ID: 15, SessionID: "   " }),
      log({ ID: 16, SessionID: "SECRET_SESSION_B", AuthKeyID: undefined }),
      log({ ID: 17, SessionID: "SECRET_SESSION_C", AuthKeyID: null as unknown as number }),
      log({ ID: 18, SessionID: "SECRET_SESSION_D", AuthKeyID: "0" as unknown as number }),
      log({ ID: 19, SessionID: undefined }),
    ])
    expect(data.ignored).toBe(6)
    expect(data.groups).toMatchObject([
      { alias: "session_1", latestLogId: 13, attempts: 1 },
      { alias: "session_2", latestLogId: 12, attempts: 2 },
    ])
    expectText(JSON.stringify(data), [], ["987654"])
    expect(buildSessionInsights([]).groups).toEqual([])
  })

  it("uses trim only for emptiness and keeps original SessionID/TraceID strings as keys", () => {
    const padded = [" t", "t", "   ", "   "].map((TraceID, i) =>
      log({ ID: i + 1, SessionID: " abc ", TraceID, CreatedAt: time(i) })
    )
    const data = buildSessionInsights([
      ...padded,
      log({ ID: 5, SessionID: "abc", TraceID: "t", CreatedAt: time(4) }),
      log({ ID: 6, SessionID: "   ", TraceID: "t" }),
    ])
    expect(data.groups).toMatchObject([{ latestLogId: 5 }, { latestLogId: 4, attempts: 4, requests: 4 }])
  })

  it("accepts AuthKeyID 0 and non-negative safe integers only", () => {
    const keys = [0, 2, -1, 1.5, Number.MAX_SAFE_INTEGER + 1, NaN, Infinity]
    const data = buildSessionInsights(keys.map((AuthKeyID, i) => log({ ID: i + 1, SessionID: "s", AuthKeyID })))
    expect(data.groups).toHaveLength(2)
    expect(data.ignored).toBe(5)
  })
})

describe("session insights · metrics", () => {
  it("counts attempts, trace-deduped requests, failures, max retry per trace, success tokens and cost", () => {
    const attempt = (minute: number, TraceID: string, Retry: number) => ({
      ID: 424242 + minute, CreatedAt: time(minute), TraceID, Retry,
    })
    const group = session(
      { ...attempt(0, "SECRET_TRACE_1", 3), Status: "error", prompt_tokens: 9999, Error: "SECRET_ERROR https://SECRET_URL" },
      attempt(1, "SECRET_TRACE_1", 2),
      { ...attempt(2, "", 1), prompt_tokens: 1500, completion_tokens: 700, prompt_tokens_details: { cached_tokens: 300 } },
      { ...attempt(3, "   ", 3), prompt_tokens: 2000, completion_tokens: 100, prompt_tokens_details: { cached_tokens: 100 } },
    )
    expect(group).toMatchObject({
      alias: "session_1", latestLogId: 424245, attempts: 4, requests: 3, failedAttempts: 1,
      retries: 7, successCount: 3, costStatus: "available", cost: { currency: "CNY" },
      firstAt: Date.parse(time(0)), lastAt: Date.parse(time(3)),
    })
    expect(group.successTokens).toEqual({ input: 4500, output: 1300, cached: 650 })
    expect(group.cost?.value).toBeCloseTo(6450, 6)
    expect(group.contextGrowth).toEqual({ firstPromptTokens: 1000, lastPromptTokens: 2000, delta: 1000 })
  })

  const unpriced = { input_price: 0, cache_read_price: 0, output_price: 0 }
  it.each([
    ["mixed", [{}, { currency: "USD" }], "Mixed", 2],
    ["unknown", [{}, { currency: "SECRET_CURRENCY" }], "Unknown", 2],
    ["unknown", [unpriced], "Unknown", 1],
    ["unknown", [{}, unpriced], "Unknown", 2],
  ] as const)("omits %s cost but keeps successful tokens (#%#)", (costStatus, rows, label, count) => {
    const group = session(...rows)
    expect(group).toMatchObject({ costStatus, cost: null })
    expect(group.successTokens).toEqual({ input: count * 1000, output: count * 500, cached: count * 250 })
    const message = label === "Mixed" ? "Mixed currencies; no total" : "Unknown currency; no total"
    expectText(renderSessionSummaryMarkdown(group, t), [message], ["¥0.0000"])
  })

  it.each([[1000], [0, 2000], [1000, 0]])("requires two measured endpoints (%i, %i)", (...usage) => {
    const group = session(...usage.map((prompt_tokens, i) => ({ prompt_tokens, CreatedAt: time(i) })))
    expect(group.contextGrowth).toBeNull()
    expect(renderSessionSummaryMarkdown(group, t)).toContain("Insufficient samples")
  })

  it("orders context growth chronologically and ignores failures", () => {
    const group = session(
      { ID: 2, TraceID: "t2", CreatedAt: time(5), prompt_tokens: 3000 },
      { ID: 1, TraceID: "t1", CreatedAt: time(0), prompt_tokens: 1000 },
      { ID: 3, TraceID: "", Status: "error", CreatedAt: time(10), prompt_tokens: 9000 },
    )
    expect(group.contextGrowth).toEqual({ firstPromptTokens: 1000, lastPromptTokens: 3000, delta: 2000 })
  })
})

describe("session insights · redaction", () => {
  it("copied summary uses only anonymous alias, numbers, currency and disclaimer", () => {
    const request = { AuthKeyID: 987654, TraceID: "SECRET_TRACE_1" }
    const group = session(
      { ...request, ID: 424242, Status: "error", Error: "SECRET_ERROR https://SECRET_URL" },
      { ...request, ID: 424243, CreatedAt: time(1) },
    )
    expect(group.alias).toBe("session_1")
    expectText(renderSessionSummaryMarkdown(group, t), [
      "# Session summary · session_1", "Current-page sample, not the complete task",
      "Attempts: 2", "Distinct requests: 1", "Retries: 0",
      "Success tokens (input/output/cached): 1000 / 500 / 250", "Success cost", "CNY", "Insufficient samples",
    ], ["sessionInsights.", "987654", "424242", "424243"])
  })
})
