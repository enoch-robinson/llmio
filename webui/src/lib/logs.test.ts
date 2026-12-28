import { expect, it } from "vitest"

import { logWithoutUsage } from "@/routes/logs-test-fixtures"
import { activeMultiCount, applyMultiFilter, canViewChatIO, joinMulti, parseMulti, readMultiFilter, toggleMulti } from "./logs"

it.each([
  [undefined, []],
  [null, []],
  ["", []],
  [" , , ", []],
  ["all", ["all"]],
  [" b, all, , a,b ,", ["b", "all", "a"]],
] as const)("解析多选值 %s 并按序往返", (raw, want) => {
  const values = parseMulti(raw)
  expect(values).toEqual(want)
  expect(parseMulti(joinMulti(values))).toEqual(want)
})

it("筛选按取值计数，勾选或清空都回第一页并保留其他维度", () => {
  const params = new URLSearchParams("page=3&requestName=x&providerName=a,b")
  const read = () => readMultiFilter((key) => params.get(key))
  const filter = read()
  expect(filter).toEqual({
    providerName: ["a", "b"], requestName: ["x"], providerModel: [], status: [], style: [], authKey: [],
  })
  expect(activeMultiCount(filter)).toBe(3)
  const next = toggleMulti(filter.requestName, "y")
  expect(filter.requestName).toEqual(["x"])
  expect(applyMultiFilter(params, "requestName", next)).toBe(params)
  expect(params.get("requestName")).toBe("x,y")
  expect(params.has("page")).toBe(false)
  expect(toggleMulti(read().requestName, "y")).toEqual(["x"])
  params.set("page", "4")
  applyMultiFilter(params, "requestName", [])
  expect([...params]).toEqual([["providerName", "a,b"]])
  applyMultiFilter(params, "providerName", [])
  expect(activeMultiCount(read())).toBe(0)
})

it.each([
  ["success", true, true],
  ["success", false, false],
  ["error", true, true],
  ["error", false, false],
  ["running", true, false],
] as const)("状态 %s，记录 IO=%s，可查看=%s", (Status, ChatIO, visible) => {
  expect(canViewChatIO(logWithoutUsage({ Status, ChatIO }))).toBe(visible)
})
