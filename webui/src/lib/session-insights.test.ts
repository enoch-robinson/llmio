// @vitest-environment node

import { beforeAll, describe, expect, it } from "vitest"

import type { ChatLog } from "@/lib/api"
import {
  buildSessionInsights,
  renderSessionSummaryMarkdown,
  type SessionInsightsTranslate,
} from "@/lib/session-insights"

function log(over: Partial<ChatLog> = {}): ChatLog {
  return {
    ID: 424242,
    CreatedAt: "2026-10-02T10:00:00+08:00",
    Name: "SECRET_NAME",
    TraceID: "SECRET_TRACE_1",
    SessionID: "SECRET_SESSION_A",
    AuthKeyID: 0,
    ProviderModel: "SECRET_MODEL",
    ProviderName: "SECRET_PROVIDER",
    Status: "success",
    Style: "openai",
    UserAgent: "SECRET_UA",
    Error: "",
    Retry: 0,
    ProxyTime: 1_000_000_000,
    FirstChunkTime: 200_000_000,
    ChunkTime: 2_000_000_000,
    Tps: 40,
    ChatIO: true,
    Size: 2048,
    prompt_tokens: 1000,
    completion_tokens: 500,
    total_tokens: 1500,
    prompt_tokens_details: { cached_tokens: 250 },
    key_name: "SECRET_KEY",
    input_price: 1_000_000,
    cache_read_price: 0,
    output_price: 2_000_000,
    currency: "CNY",
    ...over,
  }
}

let t: SessionInsightsTranslate

beforeAll(async () => {
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("en-US")
  const fixed = i18n.getFixedT("en-US", "logs")
  t = (key, options) =>
    options ? String(fixed(key as never, options as never)) : String(fixed(key as never))
})

describe("session insights · grouping", () => {
  it("groups only non-empty SessionID with explicit numeric AuthKeyID and keeps keys separate", () => {
    const logs = [
      log({ ID: 11, SessionID: "SECRET_SESSION_A", AuthKeyID: 0, CreatedAt: "2026-10-02T10:00:00+08:00" }),
      log({ ID: 12, SessionID: "SECRET_SESSION_A", AuthKeyID: 0, CreatedAt: "2026-10-02T10:01:00+08:00" }),
      log({ ID: 13, SessionID: "SECRET_SESSION_A", AuthKeyID: 987654, CreatedAt: "2026-10-02T10:02:00+08:00" }),
      log({ ID: 14, SessionID: "", AuthKeyID: 0 }),
      log({ ID: 15, SessionID: "   ", AuthKeyID: 0 }),
      log({ ID: 16, SessionID: "SECRET_SESSION_B", AuthKeyID: undefined }),
      log({ ID: 17, SessionID: "SECRET_SESSION_C", AuthKeyID: null as unknown as number }),
      log({ ID: 18, SessionID: "SECRET_SESSION_D", AuthKeyID: "0" as unknown as number }),
      log({ ID: 19, SessionID: undefined, AuthKeyID: 0 }),
    ]
    const data = buildSessionInsights(logs)
    expect(data.groups).toHaveLength(2)
    expect(data.ignored).toBe(6)
    // 最新日志时间倒序：key 987654 组更新，排在 session_1
    expect(data.groups[0].alias).toBe("session_1")
    expect(data.groups[0].latestLogId).toBe(13)
    expect(data.groups[0].attempts).toBe(1)
    expect(data.groups[1].alias).toBe("session_2")
    expect(data.groups[1].latestLogId).toBe(12)
    expect(data.groups[1].attempts).toBe(2)
    const serialized = JSON.stringify(data)
    expect(serialized).not.toContain("SECRET_SESSION_A")
    expect(serialized).not.toContain("987654")
  })
})

describe("session insights · key precision", () => {
  it("uses trim only for emptiness and keeps original SessionID/TraceID strings as keys", () => {
    const data = buildSessionInsights([
      log({ ID: 1, SessionID: " abc ", AuthKeyID: 0, TraceID: " t", CreatedAt: "2026-10-02T10:00:00+08:00" }),
      log({ ID: 2, SessionID: " abc ", AuthKeyID: 0, TraceID: "t", CreatedAt: "2026-10-02T10:01:00+08:00" }),
      log({ ID: 3, SessionID: " abc ", AuthKeyID: 0, TraceID: "   ", CreatedAt: "2026-10-02T10:02:00+08:00" }),
      log({ ID: 4, SessionID: " abc ", AuthKeyID: 0, TraceID: "   ", CreatedAt: "2026-10-02T10:03:00+08:00" }),
      log({ ID: 5, SessionID: "abc", AuthKeyID: 0, TraceID: "t", CreatedAt: "2026-10-02T10:04:00+08:00" }),
      log({ ID: 6, SessionID: "   ", AuthKeyID: 0, TraceID: "t" }),
    ])
    expect(data.groups).toHaveLength(2)
    expect(data.groups.map((group) => group.latestLogId)).toEqual([5, 4])
    const padded = data.groups.find((group) => group.latestLogId === 4)!
    expect(padded.attempts).toBe(4)
    // " t" 与 "t" 是两个 TraceID；两条纯空白 TraceID 按行 => 4 条请求
    expect(padded.requests).toBe(4)
  })

  it("accepts AuthKeyID 0 and non-negative safe integers only", () => {
    const data = buildSessionInsights([
      log({ ID: 1, SessionID: "s", AuthKeyID: 0 }),
      log({ ID: 2, SessionID: "s", AuthKeyID: 2 }),
      log({ ID: 3, SessionID: "s", AuthKeyID: -1 }),
      log({ ID: 4, SessionID: "s", AuthKeyID: 1.5 }),
      log({ ID: 5, SessionID: "s", AuthKeyID: Number.MAX_SAFE_INTEGER + 1 }),
      log({ ID: 6, SessionID: "s", AuthKeyID: Number.NaN }),
      log({ ID: 7, SessionID: "s", AuthKeyID: Number.POSITIVE_INFINITY }),
    ])
    expect(data.groups).toHaveLength(2)
    expect(data.ignored).toBe(5)
  })
})

describe("session insights · metrics", () => {
  it("counts attempts, trace-deduped requests, failures, max retry per trace, success tokens and cost", () => {
    const logs = [
      log({
        ID: 424242,
        CreatedAt: "2026-10-02T10:00:00+08:00",
        TraceID: "SECRET_TRACE_1",
        Status: "error",
        Retry: 3,
        prompt_tokens: 9999,
        Error: "SECRET_ERROR https://SECRET_URL",
      }),
      log({
        ID: 424243,
        CreatedAt: "2026-10-02T10:01:00+08:00",
        TraceID: "SECRET_TRACE_1",
        Status: "success",
        Retry: 2,
        prompt_tokens: 1000,
        completion_tokens: 500,
        prompt_tokens_details: { cached_tokens: 250 },
      }),
      log({
        ID: 424244,
        CreatedAt: "2026-10-02T10:02:00+08:00",
        TraceID: "",
        Status: "success",
        Retry: 1,
        prompt_tokens: 1500,
        completion_tokens: 700,
        prompt_tokens_details: { cached_tokens: 300 },
      }),
      log({
        ID: 424245,
        CreatedAt: "2026-10-02T10:03:00+08:00",
        TraceID: "   ",
        Status: "success",
        Retry: 3,
        prompt_tokens: 2000,
        completion_tokens: 100,
        prompt_tokens_details: { cached_tokens: 100 },
      }),
    ]
    const data = buildSessionInsights(logs)
    expect(data.groups).toHaveLength(1)
    const group = data.groups[0]
    expect(group.alias).toBe("session_1")
    expect(group.latestLogId).toBe(424245)
    expect(group.attempts).toBe(4)
    // trace 1 去重为一条请求；空 TraceID 按行 => 共 3 条
    expect(group.requests).toBe(3)
    expect(group.failedAttempts).toBe(1)
    // trace 1 取 max(3, 2)=3，加上空 trace 行 1 与 3
    expect(group.retries).toBe(7)
    expect(group.successCount).toBe(3)
    expect(group.successTokens).toEqual({ input: 4500, output: 1300, cached: 650 })
    expect(group.costStatus).toBe("available")
    expect(group.cost?.currency).toBe("CNY")
    expect(group.cost?.value).toBeCloseTo(6450, 6)
    // 成功项按 CreatedAt 升序：1000 -> 2000
    expect(group.contextGrowth).toEqual({
      firstPromptTokens: 1000,
      lastPromptTokens: 2000,
      delta: 1000,
    })
    expect(Date.parse("2026-10-02T10:00:00+08:00")).toBe(group.firstAt)
    expect(Date.parse("2026-10-02T10:03:00+08:00")).toBe(group.lastAt)
  })

  it("omits total cost for mixed or unknown currencies but keeps successful tokens", () => {
    const mixed = buildSessionInsights([
      log({ ID: 1, TraceID: "t1", currency: "CNY" }),
      log({ ID: 2, TraceID: "t2", currency: "USD" }),
    ]).groups[0]
    expect(mixed.costStatus).toBe("mixed")
    expect(mixed.cost).toBeNull()
    expect(mixed.successTokens).toEqual({ input: 2000, output: 1000, cached: 500 })
    expect(renderSessionSummaryMarkdown(mixed, t)).toContain("Mixed currencies; no total")

    const unknown = buildSessionInsights([
      log({ ID: 1, TraceID: "t1", currency: "CNY" }),
      log({ ID: 2, TraceID: "t2", currency: "SECRET_CURRENCY" }),
    ]).groups[0]
    expect(unknown.costStatus).toBe("unknown")
    expect(unknown.cost).toBeNull()
    expect(renderSessionSummaryMarkdown(unknown, t)).toContain("Unknown currency; no total")

    const empty = buildSessionInsights([]).groups
    expect(empty).toEqual([])
  })

  it("marks cost unknown when successful rows have usage but all unit prices are zero", () => {
    const unpriced = buildSessionInsights([
      log({
        ID: 1,
        TraceID: "t1",
        input_price: 0,
        cache_read_price: 0,
        output_price: 0,
        currency: "CNY",
      }),
    ]).groups[0]
    expect(unpriced.successTokens).toEqual({ input: 1000, output: 500, cached: 250 })
    expect(unpriced.costStatus).toBe("unknown")
    expect(unpriced.cost).toBeNull()
    const markdown = renderSessionSummaryMarkdown(unpriced, t)
    expect(markdown).toContain("Unknown currency; no total")
    expect(markdown).not.toContain("¥0.0000")

    const partial = buildSessionInsights([
      log({ ID: 1, TraceID: "t1", currency: "CNY" }),
      log({
        ID: 2,
        TraceID: "t2",
        input_price: 0,
        cache_read_price: 0,
        output_price: 0,
        currency: "CNY",
      }),
    ]).groups[0]
    expect(partial.costStatus).toBe("unknown")
    expect(partial.cost).toBeNull()
  })

  it("leaves context growth empty with fewer than two success rows and ignores failures", () => {
    const one = buildSessionInsights([log({ ID: 1, TraceID: "t1" })]).groups[0]
    expect(one.contextGrowth).toBeNull()
    expect(renderSessionSummaryMarkdown(one, t)).toContain("Insufficient samples")

    const two = buildSessionInsights([
      log({
        ID: 2,
        TraceID: "t2",
        CreatedAt: "2026-10-02T10:05:00+08:00",
        prompt_tokens: 3000,
      }),
      log({
        ID: 1,
        TraceID: "t1",
        CreatedAt: "2026-10-02T10:00:00+08:00",
        prompt_tokens: 1000,
      }),
      log({
        ID: 3,
        TraceID: "",
        Status: "error",
        CreatedAt: "2026-10-02T10:10:00+08:00",
        prompt_tokens: 9000,
      }),
    ]).groups[0]
    expect(two.contextGrowth).toEqual({
      firstPromptTokens: 1000,
      lastPromptTokens: 3000,
      delta: 2000,
    })

    const missingFirstUsage = buildSessionInsights([
      log({ ID: 1, TraceID: "t1", CreatedAt: "2026-10-02T10:00:00+08:00", prompt_tokens: 0 }),
      log({ ID: 2, TraceID: "t2", CreatedAt: "2026-10-02T10:01:00+08:00", prompt_tokens: 2000 }),
    ]).groups[0]
    expect(missingFirstUsage.contextGrowth).toBeNull()
    expect(renderSessionSummaryMarkdown(missingFirstUsage, t)).toContain("Insufficient samples")

    const missingLastUsage = buildSessionInsights([
      log({ ID: 1, TraceID: "t1", CreatedAt: "2026-10-02T10:00:00+08:00", prompt_tokens: 1000 }),
      log({ ID: 2, TraceID: "t2", CreatedAt: "2026-10-02T10:01:00+08:00", prompt_tokens: 0 }),
    ]).groups[0]
    expect(missingLastUsage.contextGrowth).toBeNull()
  })
})

describe("session insights · redaction", () => {
  it("copied summary uses only anonymous alias, numbers, currency and disclaimer", () => {
    const group = buildSessionInsights([
      log({
        ID: 424242,
        AuthKeyID: 987654,
        TraceID: "SECRET_TRACE_1",
        Status: "error",
        Error: "SECRET_ERROR https://SECRET_URL",
        CreatedAt: "2026-10-02T10:00:00+08:00",
      }),
      log({
        ID: 424243,
        AuthKeyID: 987654,
        TraceID: "SECRET_TRACE_1",
        CreatedAt: "2026-10-02T10:01:00+08:00",
      }),
    ]).groups[0]
    expect(group.alias).toBe("session_1")
    const markdown = renderSessionSummaryMarkdown(group, t)

    expect(markdown).toContain("# Session summary · session_1")
    expect(markdown).toContain("Current-page sample, not the complete task")
    expect(markdown).toContain("Attempts: 2")
    expect(markdown).toContain("Distinct requests: 1")
    expect(markdown).toContain("Retries: 0")
    expect(markdown).toContain("Success tokens (input/output/cached): 1000 / 500 / 250")
    expect(markdown).toContain("Success cost")
    expect(markdown).toContain("CNY")
    expect(markdown).toContain("Insufficient samples")
    expect(markdown).not.toContain("sessionInsights.")
    for (const secret of [
      "SECRET_SESSION_A",
      "SECRET_TRACE_1",
      "SECRET_NAME",
      "SECRET_MODEL",
      "SECRET_PROVIDER",
      "SECRET_KEY",
      "SECRET_ERROR",
      "SECRET_URL",
      "SECRET_UA",
    ]) {
      expect(markdown).not.toContain(secret)
    }
    expect(markdown).not.toContain("987654")
    expect(markdown).not.toContain("424242")
    expect(markdown).not.toContain("424243")
  })
})
