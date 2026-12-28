// @vitest-environment node

import { expect, it } from "vitest"
import type { ChatLog } from "@/lib/api"
import { log, logWithoutUsage } from "@/routes/logs-test-fixtures"
import {
  LOG_COLUMNS,
  LOG_DEFAULT_VISIBLE_IDS,
  LOG_TOGGLEABLE_IDS,
  cacheRate,
  computeCost,
  visibleColumns,
} from "./logs-columns"

it.each([
  [1_000_000, 500_000, 0, 10.5],
  [1_000_000, 0, 500_000, 1.65],
  [1_000_000, 0, 1_000_000, 0.3],
  [100_000, 0, 200_000, 0.06],
  [1_000_000, 1_000_000, undefined, 18],
])("输入 %s、输出 %s、缓存 %s 的分项计费", (prompt, completion, cached, cost) => {
  const row = logWithoutUsage({
    input_price: 3, output_price: 15, cache_read_price: 0.3,
    prompt_tokens: prompt, completion_tokens: completion,
    prompt_tokens_details: cached === undefined ? undefined : { cached_tokens: cached },
  })
  expect(computeCost(row)).toBeCloseTo(cost, 8)
})

it("零值、缺字段和微小金额", () => {
  expect(computeCost(logWithoutUsage())).toBe(0)
  expect(computeCost({} as ChatLog)).toBe(0)
  const small = logWithoutUsage({ prompt_tokens: 1500, completion_tokens: 250, input_price: 2, output_price: 8 })
  expect(computeCost(small)).toBeCloseTo(0.005, 8)
})

it.each([
  [1000, 750, 75],
  [1000, 1000, 100],
  [1000, undefined, null],
  [1000, 0, 0],
  [1000, -1, null],
  [1000, 0.5, null],
  [1000, NaN, null],
  [1000, 1001, null],
  [0, 0, null],
  [0, 500, null],
  [-1, 0, null],
  [undefined, 0, null],
] as const)("输入 %s、缓存 %s 的命中率", (prompt, cached, expected) => {
  expect(cacheRate(logWithoutUsage({
    prompt_tokens: prompt,
    prompt_tokens_details: cached === undefined ? undefined : { cached_tokens: cached },
  }))).toBe(expected)
})

it("列顺序固定、标识唯一，始终保留选择、ID 和操作列", () => {
  const ids = LOG_COLUMNS.map((c) => c.id)
  expect(new Set(ids).size).toBe(ids.length)
  const visible = (selected: string[]) => visibleColumns(selected).map((c) => c.id)
  expect(visible([])).toEqual(LOG_DEFAULT_VISIBLE_IDS)
  expect(visible([])).toEqual(ids.filter((id) => ![
    "role", "trace_id", "session_id", "tps", "cost", "retry", "remote_ip", "user_agent", "upstream_style", "bridge_notes",
  ].includes(id)))
  expect(visible([])).toEqual(expect.arrayContaining(["time", "request_name", "status"]))
  expect(visible(["trace_id", "tokens", "time"])).toEqual(["select", "id", "time", "tokens", "actions", "trace_id"])
  expect(LOG_TOGGLEABLE_IDS).toEqual(ids.filter((id) => !["select", "id", "actions"].includes(id)))
  expect(visible([...LOG_TOGGLEABLE_IDS])).toEqual(ids)
})

it("文本列显示实际值，空字段显示短横线", () => {
  const values = (row: ChatLog) => Object.fromEntries(LOG_COLUMNS.map(({ id, value }) => [id, value?.(row)]))
  const empty = values(logWithoutUsage({ TraceID: "", UserAgent: "" }))
  for (const key of ["project", "size", "trace_id", "session_id", "retry", "remote_ip", "user_agent", "upstream_style", "bridge_notes"]) {
    expect(empty[key], key).toBe("-")
  }
  const row = log({
    Retry: 3, SessionID: "sess", RemoteIP: "192.168.1.1", upstream_style: "openai",
    bridge_notes: "dropped_seed", currency: "USD", prompt_tokens: 1_000_000,
    input_price: 3, prompt_tokens_details: { cached_tokens: 0 },
  })
  expect(values(row)).toMatchObject({
    id: "42", request_name: "deepseek-chat", model: "deepseek-chat-v3", provider: "scnet",
    project: "dev-key", size: "2 KB", trace_id: "trace-1", session_id: "sess", retry: "3",
    remote_ip: "192.168.1.1", user_agent: "curl/8.0", upstream_style: "openai",
    bridge_notes: "dropped_seed", cost: "$3.0000", duration: "4.2s", tps: "40.0",
  })
})
