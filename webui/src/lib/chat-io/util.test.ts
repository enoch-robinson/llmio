// @vitest-environment node

import { describe, expect, it } from "vitest"

import { arrayFrom, argsOf, isNum, isObj, parseArgs, str, toChunk } from "./util"

it("isObj 只认普通对象", () => {
  expect(isObj({ a: 1 })).toBe(true)
  for (const value of [[1], null, undefined, "s", 3, true]) expect(isObj(value)).toBe(false)
})

it("str 只保留非空字符串", () => {
  expect(str("x")).toBe("x")
  for (const value of ["", null, undefined, 3, [], {}, false]) expect(str(value)).toBeUndefined()
})

it("isNum 只认有限数字", () => {
  expect(isNum(0)).toBe(true)
  expect(isNum(-1.5)).toBe(true)
  for (const value of [NaN, Infinity, -Infinity, "1", null]) expect(isNum(value)).toBe(false)
})

it.each([
  [[{ a: 1 }], [{ a: 1 }]],
  [{ not: "array" }, []],
  [null, []],
])("arrayFrom 非数组归一成空数组：%j", (value, expected) => {
  expect(arrayFrom(value)).toEqual(expected)
})

it.each([
  [{ a: 1 }, { value: { a: 1 } }],
  [null, { value: null }],
  ["", { value: "" }],
  ['{"a":1}', { value: { a: 1 } }],
  ['{"a":', { value: '{"a":', error: true }],
])("parseArgs 解析 %j，坏 JSON 保留原文并标错", (raw, expected) => {
  expect(parseArgs(raw)).toStrictEqual(expected)
})

describe("argsOf", () => {
  it.each([
    ['{"a":1}', '{"a":1}'],
    [undefined, undefined],
    [null, null],
    [{ a: 1 }, '{"a":1}'],
  ])("%j 仅序列化非空、非字符串参数", (raw, expected) => {
    expect(argsOf(raw)).toBe(expected)
  })

  it("循环引用回退成 String()，不让 stringify 抛异常", () => {
    const circular: Record<string, unknown> = {}
    circular.self = circular
    expect(argsOf(circular)).toBe("[object Object]")
  })
})

it.each([
  [{ a: 1 }, { a: 1 }],
  ['{"a":1}', { a: 1 }],
  ['"x"', "x"],
  ['""', ""],
  [[1, 2], null],
  [null, null],
  [3, null],
  ["{坏的", null],
  ["", null],
  ["[]", null],
  ["3", null],
])("toChunk 只接收对象与 JSON 字符串：%j", (raw, expected) => {
  expect(toChunk(raw)).toStrictEqual(expected)
})
