// @vitest-environment node

import { describe, expect, it } from "vitest"

import { EMPTY_FILTER, type AnalyticsFilter } from "@/lib/analytics"
import {
  logsFilterForView,
  readAnalysisState,
  toLocalInputSeconds,
} from "@/lib/analysis-navigation"

const RANGE = { from: 1_760_000_000_123, to: 1_760_003_600_456 }
const FILTER: AnalyticsFilter = {
  provider: ["prov-a"],
  model: ["gpt-test"],
  key: ["3"],
  name: ["dev"],
  ua: ["curl/8.0"],
  status: ["error"],
}

function state(over: Partial<Record<string, unknown>> = {}) {
  return {
    analysis: {
      range: RANGE,
      filter: FILTER,
      view: "errors",
      granularity: "1h",
      ...over,
    },
  }
}

describe("readAnalysisState", () => {
  it("returns a cloned inner analysis state for a valid router state", () => {
    const input = state()
    const read = readAnalysisState(input)
    expect(read).toEqual({ range: RANGE, filter: FILTER, view: "errors", granularity: "1h" })
    expect(read?.filter).not.toBe(input.analysis.filter)
    expect(read?.filter.provider).not.toBe(FILTER.provider)
    expect(read?.range).not.toBe(RANGE)
  })

  it("returns null for missing or malformed envelopes and extra fields", () => {
    const inner = state().analysis
    expect(readAnalysisState(null)).toBeNull()
    expect(readAnalysisState(undefined)).toBeNull()
    expect(readAnalysisState({})).toBeNull()
    expect(readAnalysisState({ analysis: inner, stats: { raw: "SECRET" } })).toBeNull()
    expect(readAnalysisState({ analysis: { ...inner, extra: true } })).toBeNull()
    expect(readAnalysisState({ analysis: null })).toBeNull()
    expect(readAnalysisState("SECRET")).toBeNull()
  })

  it("validates ranges, filters, views and granularity", () => {
    expect(readAnalysisState(state({ range: { from: 10, to: 10 } }))).toBeNull()
    expect(readAnalysisState(state({ range: { from: 10, to: 9 } }))).toBeNull()
    expect(readAnalysisState(state({ range: { from: -1, to: 10 } }))).toBeNull()
    expect(readAnalysisState(state({ range: { from: 1.5, to: 10 } }))).toBeNull()
    expect(readAnalysisState(state({ range: { from: 1, to: 10, extra: 1 } }))).toBeNull()
    expect(readAnalysisState(state({ range: { from: "1", to: 10 } }))).toBeNull()
    expect(readAnalysisState(state({ filter: { ...FILTER, extra: [] } }))).toBeNull()
    expect(readAnalysisState(state({ filter: { ...FILTER, provider: "prov-a" } }))).toBeNull()
    expect(readAnalysisState(state({ filter: { ...FILTER, model: [1] } }))).toBeNull()
    expect(readAnalysisState(state({ filter: { ...EMPTY_FILTER, status: null } }))).toBeNull()
    expect(readAnalysisState(state({ view: "SECRET" }))).toBeNull()
    expect(readAnalysisState(state({ view: "trend" }))).not.toBeNull()
    expect(readAnalysisState(state({ granularity: "" }))).toBeNull()
    expect(readAnalysisState(state({ granularity: "a".repeat(33) }))).toBeNull()
    expect(readAnalysisState(state({ granularity: "1h;drop" }))).toBeNull()
    expect(readAnalysisState(state({ granularity: 5 }))).toBeNull()
  })
})

describe("logsFilterForView", () => {
  it("keeps every dimension untouched outside the errors view", () => {
    const out = logsFilterForView(FILTER, "trend")
    expect(out).toEqual(FILTER)
    expect(out).not.toBe(FILTER)
    expect(out?.provider).not.toBe(FILTER.provider)
  })

  it("queries only error status in the errors view while keeping other filters", () => {
    const out = logsFilterForView({ ...FILTER, status: [] }, "errors")
    expect(out).toEqual({ ...FILTER, status: ["error"] })
    expect(logsFilterForView(FILTER, "errors")).toEqual(FILTER)
    const narrowed = logsFilterForView({ ...FILTER, status: ["success", "error"] }, "errors")
    expect(narrowed?.status).toEqual(["error"])
    expect(narrowed?.provider).toEqual(["prov-a"])
  })

  it("refuses to rewrite a status filter that excludes error", () => {
    expect(logsFilterForView({ ...FILTER, status: ["success"] }, "errors")).toBeNull()
    expect(logsFilterForView({ ...FILTER, status: ["success", "running"] }, "errors")).toBeNull()
  })
})

describe("toLocalInputSeconds", () => {
  it("preserves seconds when converting milliseconds to datetime-local input", () => {
    const ms = new Date(2026, 8, 28, 8, 0, 5).getTime()
    expect(toLocalInputSeconds(ms)).toBe("2026-09-28T08:00:05")
    const end = new Date(2026, 8, 28, 9, 7, 59).getTime()
    expect(toLocalInputSeconds(end)).toBe("2026-09-28T09:07:59")
  })

  it("returns an empty string for invalid timestamps", () => {
    expect(toLocalInputSeconds(Number.NaN)).toBe("")
    expect(toLocalInputSeconds(Number.POSITIVE_INFINITY)).toBe("")
    expect(toLocalInputSeconds(8.64e15 + 1)).toBe("")
  })
})
