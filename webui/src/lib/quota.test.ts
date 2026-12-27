// @vitest-environment node

import { describe, expect, it } from "vitest"

import * as quota from "@/lib/quota"
import type {
  QuotaCardEntry,
  QuotaItem,
  QuotaSource,
  QuotaSourceResult,
  QuotaViewPrefs,
} from "@/lib/quota"

function item(over: Partial<QuotaItem> = {}): QuotaItem {
  return {
    id: "i",
    label: "标签",
    used: null,
    total: null,
    remaining: null,
    percent: null,
    unit: "tokens",
    window: "",
    status: "ok",
    text: "",
    ...over,
  }
}

function prefs(overrides: QuotaViewPrefs["overrides"] = {}): QuotaViewPrefs {
  return { ...quota.DEFAULT_QUOTA_VIEW, overrides }
}

it.each([
  ["%", "percent"],
  ["CNY", "money"],
  ["USD", "money"],
  ["tokens", "amount"],
  ["CREDITS", "amount"],
  ["次", "amount"],
  ["", "unknown"],
  ["EUR" as never, "unknown"],
] as const)("单位 %j 归类为 %s", (unit, kind) => {
  expect(quota.unitKindOf(unit)).toBe(kind)
})

it.each([
  ["5h", "5 小时"],
  ["day", "每日"],
  ["week", "每周"],
  ["month", "每月"],
  ["total", "总额"],
  ["", ""],
] as const)("窗口 %j 与服务端中文标签一致", (window, label) => {
  expect(quota.windowLabel(window)).toBe(label)
})

describe("resetHint", () => {
  const now = Date.parse("2026-10-01T00:00:00Z")
  const at = (ms: number) => new Date(now + ms).toISOString()
  const minute = 60_000
  const hour = 60 * minute
  const day = 24 * hour

  it.each([
    [30 * minute, "minute", 30],
    [5 * hour, "hour", 5],
    [27 * day, "day", 27],
    [90 * minute, "hour", 2],
    [hour + 1, "hour", 2],
    [hour - 1000, "hour", 1],
    [day - 1000, "day", 1],
    [1, "minute", 1],
    [59_000, "minute", 1],
  ] as const)("剩余 %i ms 先向上取整再选单位", (ms, unit, value) => {
    expect(quota.resetHint(at(ms), now)).toEqual({ kind: "in", unit, value })
  })

  it.each([0, -1])("剩余 %i ms 已到期", (ms) => {
    expect(quota.resetHint(at(ms), now)).toEqual({ kind: "due" })
  })

  it.each([undefined, "", "下周三"])("无效时间 %j 不猜", (raw) => {
    expect(quota.resetHint(raw, now)).toBeNull()
  })
})

it.each([
  [null, "tokens", -1, ""],
  [NaN, "tokens", -1, ""],
  [Infinity, "tokens", -1, ""],
  [1.23456, "tokens", 2, "1.23"],
  [1.23456, "CNY", 0, "1"],
  [12.5, "CNY", -1, "12.50"],
  [12.5, "USD", -1, "12.50"],
  [83.456, "%", -1, "83.5"],
  [1e8, "tokens", -1, "1亿"],
  [2.5e8, "tokens", -1, "2.5亿"],
  [2e4, "CREDITS", -1, "2万"],
  [1234.5, "tokens", -1, "1234.5"],
  [1234, "tokens", -1, "1234"],
  [9999, "", -1, "9999"],
] as const)("formatNum(%s, %s, %i) → %j", (value, unit, digits, expected) => {
  expect(quota.formatNum(value, unit, digits)).toBe(expected)
})

it.each([
  [{ unit: "%", used: 92, total: 100, remaining: 8 }, "{remaining}%"],
  [{ unit: "CNY", used: 3, total: 10 }, "{remaining} / {total} {unit}"],
  [{ used: 3, total: 10 }, "{remaining} / {total} {unit}"],
  [{ unit: "USD", remaining: 7 }, "{remaining} {unit}"],
  [{ remaining: 7 }, "{remaining}"],
  [{ unit: "CNY", used: 3 }, "{used} {unit}"],
  [{ used: 3 }, "{used}"],
  [{ total: 10 }, "{total} {unit}"],
  [{ unit: "", used: 3, total: 10 }, "{remaining} / {total}"],
  [{ unit: "tokens" }, "{remaining}"],
] as const)("默认模板 %j → %s", (fields, expected) => {
  expect(quota.defaultFormat(item(fields))).toBe(expected)
})

describe("renderItemText", () => {
  const plan = { used: 3, total: 10, remaining: 7 }
  const custom = { used: 3, total: 10, format: "{used}/{total}" }

  it("未指定格式使用默认模板", () => {
    expect(quota.renderItemText(item({ remaining: 42 }))).toBe("42")
  })

  it.each([
    [{ remaining: 42 }, undefined, "42"],
    [{ remaining: 42, unit: "CNY" }, undefined, "42.00 CNY"],
    [plan, undefined, "7 / 10 tokens"],
    [custom, undefined, "3/10"],
    [custom, "{remaining}", ""],
    [{ used: 1.005, total: 10 }, "{used:2}", "1.00"],
    [{ used: 1.005, total: 10 }, "{percent:2}", ""],
    [{ percent: 12.345 }, "{percent:2}", "12.35"],
    [{ percent: 12.345 }, "{percent}", "12.3"],
    [{ used: 1.25 }, "{used:-1}", "1.25"],
    [{ used: 1.25 }, "{used:02}", "1.25"],
    [{ used: 1.25 }, "{used:x}", "1.25"],
    [{ used: 1.25 }, "{used:0:2}", "1.25"],
    [{ label: "备用" }, "{label:2}", "备用"],
    [{}, "{nope}", "{nope}"],
    [{ label: "X" }, "前缀{used", "前缀{used"],
    [{}, "{}", "{}"],
    [{ unit: "CNY", label: "主套餐", window: "week" }, "{label}@{window}({unit})", "主套餐@每周(CNY)"],
    [plan, "{used}", "3"],
    [plan, "{total}", "10"],
    [{ total: 10, remaining: 5 }, "{total:2}", "10.00"],
    [{ total: 10, remaining: 5 }, "{remaining:3}", "5.000"],
    [{ remaining: 5 }, "  {remaining}  ", "5"],
  ] as const)("%j 用 %j 渲染为 %j", (fields, format, expected) => {
    expect(quota.renderItemText(item(fields), format)).toBe(expected)
  })

  it.each(["{used}", "{total}", "{percent}", "{remaining}", "{total:2}", "{remaining:2}", "{used:2}"])(
    "缺失分量 %s 不显示为零",
    (token) => {
      expect(quota.renderItemText(item(), token)).toBe("")
    }
  )

  it.each(quota.FORMAT_TOKENS)("芯片 $token 可渲染", ({ token }) => {
    const fields = item({ used: 1, total: 2, remaining: 1, percent: 50, label: "L", window: "day" })
    expect(quota.renderItemText(fields, token)).not.toContain("{")
  })
})

describe("loadQuotaView", () => {
  const version = quota.QUOTA_VIEW_VERSION
  const read = (overrides: unknown, storedVersion?: number) =>
    quota.loadQuotaView(JSON.stringify({ overrides, version: storedVersion }))

  it.each([null, "", "{不是 json"])("未存或损坏的 %j 回落到默认值", (raw) => {
    expect(quota.loadQuotaView(raw)).toEqual({
      chartStyle: "progress",
      showMeta: true,
      overrides: {},
      version,
    })
  })

  it("读回存过的值", () => {
    const saved = quota.saveQuotaView({ ...prefs(), chartStyle: "bar", showMeta: false })
    const got = quota.loadQuotaView(saved)
    expect(got.chartStyle).toBe("bar")
    expect(got.showMeta).toBe(false)
  })

  it.each([{}, { chartStyle: "pie" }])("非法或缺失样式 %j 使用默认值，元信息默认显示", (data) => {
    const got = quota.loadQuotaView(JSON.stringify(data))
    expect(got.chartStyle).toBe("progress")
    expect(got.showMeta).toBe(true)
  })

  it.each([
    [undefined, { chartStyle: "ring" }],
    [undefined, { chartStyle: "ring", label: "自定义" }],
    [version, { chartStyle: "ring" }],
  ] as const)("版本 %s 保留条目 %j，只有旧版提升样式", (stored, entry) => {
    const got = read({ "s1::i1": entry }, stored)
    if (stored === undefined) expect(got.overrides.s1).toEqual({ chartStyle: "ring" })
    else expect(got.overrides.s1).toBeUndefined()
    expect(got.overrides["s1::i1"]).toEqual(entry)
    expect(got.version).toBe(version)
  })

  it("迁移时已有源级样式不变", () => {
    const got = read({ s1: { chartStyle: "bar" }, "s1::i1": { chartStyle: "ring" } })
    expect(got.overrides.s1).toEqual({ chartStyle: "bar" })
  })

  it("非 :: 的键原样保留", () => {
    expect(read({ s2: { name: "改名" } }).overrides.s2).toEqual({ name: "改名" })
  })

  it.each([null, "x", { s: "x", n: 1 }])("过滤无效覆盖 %j", (data) => {
    expect(read(data).overrides).toEqual({})
  })
})

describe("applyOverride", () => {
  it("写入字段，不修改传入对象", () => {
    const base = prefs()
    const got = quota.applyOverride(base, "s", { name: "改名", format: "{used}" })
    expect(got.overrides.s).toEqual({ name: "改名", format: "{used}" })
    expect(base.overrides).toEqual({})
  })

  it.each([
    ["name", ""],
    ["name", null],
    ["name", undefined],
    ["hidden", false],
    ["format", ""],
    ["chartStyle", undefined],
  ] as const)("%s = %s 清除该字段", (field, value) => {
    const base = prefs({ s: { name: "A", format: "{used}", chartStyle: "ring", hidden: true } })
    expect(quota.applyOverride(base, "s", { [field]: value }).overrides.s[field]).toBeUndefined()
  })

  it("清空最后一个字段后整条覆盖消失", () => {
    const one = quota.applyOverride(prefs(), "s", { name: "A" })
    expect(quota.applyOverride(one, "s", { name: "" }).overrides.s).toBeUndefined()
  })

  it("改名保留同一键上的其它字段", () => {
    const one = quota.applyOverride(prefs(), "s", { name: "A", format: "{used}" })
    expect(quota.applyOverride(one, "s", { name: "B" }).overrides.s).toEqual({
      name: "B",
      format: "{used}",
    })
  })
})

it("样式取源级覆盖，没有则回落全局", () => {
  const p = prefs({ s: { chartStyle: "bar" } })
  expect(quota.styleOf(p, "s")).toBe("bar")
  expect(quota.styleOf(p, "other")).toBe("progress")
})

it("条目覆盖键用 :: 分隔", () => {
  expect(quota.itemOverrideKey("s1", "i1")).toBe("s1::i1")
})

it("条目样式不继承源级样式", () => {
  const p = prefs({ s: { chartStyle: "ring" }, "s::a": { chartStyle: "text" } })
  expect(quota.itemStyleOf(p, "s", "a")).toBe("text")
  expect(quota.itemStyleOf(p, "s", "b")).toBeUndefined()
})

it("清理已删除数据源的覆盖", () => {
  const before = prefs({ keep: { name: "A" }, "keep::i": { label: "L" }, gone: { name: "B" } })
  expect(quota.pruneOverrides(before, ["keep"]).overrides).toEqual({
    keep: { name: "A" },
    "keep::i": { label: "L" },
  })
})

describe("clearSourceOverrides", () => {
  it("同时清掉源和条目级覆盖", () => {
    const before = prefs({
      s1: { name: "A", chartStyle: "bar" },
      "s1::i1": { label: "L", format: "{used}" },
      "s1::i2": { hidden: true },
      s2: { name: "B" },
      "s2::i1": { label: "keep me" },
    })
    expect(quota.clearSourceOverrides(before, "s1").overrides).toEqual({
      s2: { name: "B" },
      "s2::i1": { label: "keep me" },
    })
  })

  it("前缀相近的源不受牵连", () => {
    const before = prefs({ s1: { name: "A" }, s10: { name: "B" }, "s10::i": { label: "L" } })
    expect(quota.clearSourceOverrides(before, "s1").overrides).toEqual({
      s10: { name: "B" },
      "s10::i": { label: "L" },
    })
  })

  it("没有覆盖时不改动其余偏好", () => {
    const before = { ...prefs(), chartStyle: "ring" as const, showMeta: false }
    expect(quota.clearSourceOverrides(before, "nope")).toEqual(before)
  })
})

it("四种样式齐备，且 key 落在 quota 命名空间", () => {
  expect(quota.CHART_STYLES.map((s) => s.value)).toEqual(["progress", "ring", "bar", "text"])
  expect(quota.CHART_STYLES.every((s) => s.labelKey.startsWith("chartStyle."))).toBe(true)
  expect(quota.QUOTA_VIEW_STORAGE_KEY).toBe("llmio-quota-view-v1")
})

const pct = (id: string, percent: number | null, status: QuotaItem["status"] = "ok") =>
  item({ id, percent, status })

describe("ringLayout", () => {
  const lo = pct("lo", 10)
  const hi = pct("hi", 90)

  it.each([
    ["指定多条环", { "s::a": { chartStyle: "ring" }, "s::b": { chartStyle: "ring" } },
      [pct("a", 10), pct("b", 90), pct("c", 50)], ["a", "b"], ["c"]],
    ["默认选最紧张的条目", {}, [lo, hi], ["hi"], ["lo"]],
    ["忽略指定为进度条的条目", { "s::hi": { chartStyle: "progress" } }, [hi, lo], ["lo"], ["hi"]],
    ["没有可回落的条目", { "s::a": { chartStyle: "text" } }, [pct("a", 90)], [], ["a"]],
  ] as const)("%s", (_, overrides, items, rings, rest) => {
    const got = quota.ringLayout(prefs(overrides), "s", [...items])
    expect(got.rings.map((i) => i.id)).toEqual(rings)
    expect(got.rest.map((i) => i.id)).toEqual(rest)
  })

  it("没有百分比时全部放入 rest", () => {
    const items = [item({ id: "a" }), item({ id: "b" })]
    expect(quota.ringLayout(prefs(), "s", items)).toEqual({
      rings: [],
      rest: [item({ id: "a" }), item({ id: "b" })],
    })
  })
})

it.each([
  ["ok", "good", "text-status-good-ink"],
  ["warning", "warning", "text-status-warning-ink"],
  ["exhausted", "critical", "text-status-critical-ink"],
  ["unknown", "muted", "text-muted-foreground"],
  ["weird" as never, "muted", "text-muted-foreground"],
] as const)("状态 %s 对应语义色和文字色", (status, tone, ink) => {
  expect(quota.statusForQuota(status)).toBe(tone)
  expect(quota.quotaStatusTone(status)).toBe(ink)
})

it("ok < unknown < warning < exhausted，无法识别时按 unknown 计", () => {
  expect(quota.statusRank("ok")).toBeLessThan(quota.statusRank("unknown"))
  expect(quota.statusRank("unknown")).toBeLessThan(quota.statusRank("warning"))
  expect(quota.statusRank("warning")).toBeLessThan(quota.statusRank("exhausted"))
  expect(quota.statusRank("???" as never)).toBe(quota.statusRank("unknown"))
})

it.each([{ items: null }, null, undefined, { items: [] }])("itemsOf(%j) 返回空数组", (source) => {
  expect(quota.itemsOf(source)).toEqual([])
})

it("itemsOf 有值原样返回", () => {
  const one = item({ id: "x" })
  expect(quota.itemsOf({ items: [one] })).toEqual([one])
})

describe("tightestItem", () => {
  it("没有条目时给 null", () => {
    expect(quota.tightestItem([])).toBeNull()
  })

  it("没有百分比时不可比", () => {
    expect(quota.tightestItem([item({ status: "exhausted" }), item({ status: "warning" })])).toBeNull()
  })

  const worse = pct("w", 10, "exhausted")
  const better = pct("b", 99)
  const hi = pct("hi", 90, "warning")
  const lo = pct("lo", 50, "warning")
  it.each([
    [better, worse, "w"],
    [worse, better, "w"],
    [lo, hi, "hi"],
    [hi, lo, "hi"],
    [pct("n", null, "exhausted"), pct("p", 3), "p"],
    [hi, pct("tie", 90, "warning"), "hi"],
  ] as const)("先比状态再比百分比，保留首个最差项 #%#", (a, b, id) => {
    expect(quota.tightestItem([a, b])?.id).toBe(id)
  })
})

it("没有最紧张条目时标签为 null", () => {
  expect(quota.worstLabel(null)).toBeNull()
})

it.each([
  ["DeepSeek", "主套餐", "warning", 82.55, "DeepSeek · 主套餐 82.6%"],
  ["中转站", "余额", "unknown", null, "中转站 · 余额"],
] as const)("%s 最紧张条目只显示已知百分比", (sourceName, label, status, percent, expected) => {
  const worst = { id: "i", sourceId: "s", sourceName, label, status, percent }
  expect(quota.worstLabel(worst)).toBe(expected)
})

it.each([
  ["builtin", "type.builtin"],
  ["http", "type.http"],
  ["script", "type.script"],
] as const)("数据源 %s 的翻译键", (type, key) => {
  expect(quota.sourceTypeKey(type)).toBe(key)
})

const source: QuotaSource = { id: "s1", name: "超算", enabled: true, type: "builtin" }
const result: QuotaSourceResult = {
  ...source,
  ok: true,
  items: null,
  status: "ok",
  latencyMs: 1,
  updatedAt: 0,
  cached: false,
}
const config = (...sources: QuotaSource[]) => ({ refreshInterval: 60, warningAt: 80, sources })

it("editableSource 使用完整配置，不使用卡片展示形状", () => {
  const cfg = {
    ...source,
    builtin: "scnet",
    baseUrl: "https://www.scnet.cn",
    path: "",
    env: { SCNET_USER: "alice", SCNET_PASS: "****4321" },
  }
  expect(quota.editableSource(result, cfg)).toEqual(cfg)
})

it("缺配置时只取展示字段，不猜内置适配器", () => {
  const got = quota.editableSource({ ...result, note: "国家超算" }, undefined)
  expect(got).toEqual({ ...source, note: "国家超算" })
  expect(got.builtin).toBeUndefined()
})

describe("quotaCardEntries", () => {
  it("配置里停用的源排在运行结果之后", () => {
    const disabled = { ...source, id: "s2", name: "opencode", enabled: false }
    expect(quota.quotaCardEntries([result], config(source, disabled))).toEqual([
      { kind: "result", result },
      { kind: "disabled", source: disabled },
    ])
  })

  it("配置与结果冲突时以结果为准，不重复渲染", () => {
    const entries = quota.quotaCardEntries([result], config({ ...source, enabled: false }))
    expect(entries).toHaveLength(1)
    expect(entries[0].kind).toBe("result")
  })

  it("配置没读到时只有取数结果", () => {
    expect(quota.quotaCardEntries([result], undefined)).toHaveLength(1)
    expect(quota.quotaCardEntries([], config())).toEqual([])
  })

  it("启用但没有结果的源不补卡片", () => {
    expect(quota.quotaCardEntries([], config({ ...source, id: "s9" }))).toEqual([])
  })

  it("两种卡都能取到 id 与名称", () => {
    const ran: QuotaCardEntry = { kind: "result", result: { ...result, id: "r1", name: "结果源" } }
    const off: QuotaCardEntry = { kind: "disabled", source: { ...source, id: "d1", name: "停用源" } }
    expect(quota.cardEntryId(ran)).toBe("r1")
    expect(quota.cardEntryName(ran)).toBe("结果源")
    expect(quota.cardEntryId(off)).toBe("d1")
    expect(quota.cardEntryName(off)).toBe("停用源")
  })
})

it.each([
  [{ SCNET_USER: "alice", SCNET_PASS: "pw" }, "SCNET_USER=alice\nSCNET_PASS=pw"],
  [undefined, ""],
  [{}, ""],
  [{ A: undefined, B: null, C: 0 }, "A=\nB=\nC=0"],
  [{ unit: "=CREDITS", used: "usage.used" }, "unit==CREDITS\nused=usage.used"],
] as const)("kvToText(%j) 保留字面量标记和空值", (value, expected) => {
  expect(quota.kvToText(value)).toBe(expected)
})

it.each([
  [{ "x-foo": "bar" }, '{"x-foo":"bar"}'],
  [null, ""],
  [undefined, ""],
  [0, "0"],
  [[1, 2], "[1,2]"],
] as const)("jsonToText(%j) → %j", (value, expected) => {
  expect(quota.jsonToText(value)).toBe(expected)
})

it.each([
  [{ page: "1", size: "20" }, "page=1&size=20"],
  [undefined, ""],
  [null, ""],
  ["page=1", ""],
  [3, ""],
  [{ a: null, b: undefined, c: 1 }, "c=1"],
] as const)("queryToText(%j) → %j", (value, expected) => {
  expect(quota.queryToText(value)).toBe(expected)
})
