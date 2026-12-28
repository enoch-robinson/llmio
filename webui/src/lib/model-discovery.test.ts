// @vitest-environment node

import { describe, expect, it } from "vitest"

import {
  discoveryRequestPayload,
  discoveryToFormValues,
  emptyDiscoveryFormValues,
  isValidPrice,
  isValidTokenLimit,
  normalizeDiscoveryFormValues,
} from "@/lib/model-discovery"

const empty = emptyDiscoveryFormValues()

function normalize(fields: Partial<typeof empty>) {
  return normalizeDiscoveryFormValues({ ...empty, ...fields })
}

describe("公开元数据表单映射", () => {
  it("回填时保留显式 false 与 0，空白保持未指定", () => {
    const values = discoveryToFormValues({
      display_name: "Public",
      description: "Desc",
      context_limit: 128000,
      output_limit: 8192,
      reasoning: false,
      supports_pdf_input: false,
      input_price: 0,
      output_price: 15.5,
      cache_read_price: 0,
      reasoning_efforts: ["high", "low"],
      default_reasoning_effort: "high",
    })

    expect(values.display_name).toBe("Public")
    expect(values.context_limit).toBe("128000")
    expect(values.reasoning).toBe("false")
    expect(values.supports_pdf_input).toBe("false")
    expect(values.input_price).toBe("0")
    expect(values.output_price).toBe("15.5")
    expect(values.cache_read_price).toBe("0")
    expect(values.reasoning_efforts).toEqual(["low", "high"])
    expect(values.default_reasoning_effort).toBe("high")

    expect(discoveryToFormValues(null)).toEqual(empty)
    expect(discoveryToFormValues({ context_limit: 0, input_price: undefined }).context_limit).toBe("")
    expect(discoveryToFormValues({ input_price: undefined }).input_price).toBe("")
  })

  it("归一化时空白字段省略，显式 false/0 保留，false 不携带等级", () => {
    const result = normalize({
      display_name: "  Public  ",
      context_limit: " 128000 ",
      reasoning: "false",
      supports_pdf_input: "false",
      input_price: "0",
      reasoning_efforts: ["high", "low"],
      default_reasoning_effort: "high",
    })
    expect(result).toEqual({
      display_name: "Public",
      context_limit: 128000,
      reasoning: false,
      supports_pdf_input: false,
      input_price: 0,
    })

    expect(normalize({ display_name: "   " })).toEqual({})
    const levels = normalize({ reasoning: "auto", reasoning_efforts: ["high"], default_reasoning_effort: "high" })
    expect(levels).toEqual({
      reasoning: true,
      reasoning_efforts: ["high"],
      default_reasoning_effort: "high",
    })
    expect(normalize({ default_reasoning_effort: "high" })).toEqual({})
  })

  it("编辑未改动时省略 discovery，清空为 {}，创建完全空白时省略", () => {
    const initial = {
      display_name: "Old",
      input_price: 0,
      reasoning: false,
    }
    const form = discoveryToFormValues(initial)

    const edit = { editing: true, initial }
    const create = { editing: false }
    const explicit = { reasoning: false, input_price: 0 }
    expect(discoveryRequestPayload(form, edit)).toBeUndefined()
    expect(discoveryRequestPayload({ ...form, display_name: "" }, edit)).toEqual(explicit)
    expect(discoveryRequestPayload(empty, edit)).toEqual({})
    expect(discoveryRequestPayload(empty, create)).toBeUndefined()
    expect(discoveryRequestPayload({ ...empty, reasoning: "false", input_price: "0" }, create)).toEqual(explicit)
  })

  it("数值校验允许空白，拒绝假 0 与越界值", () => {
    for (const value of ["", "1", "100000000"]) expect(isValidTokenLimit(value), value).toBe(true)
    for (const value of ["0", "100000001", "1.5"]) expect(isValidTokenLimit(value), value).toBe(false)
    for (const value of ["", "0", "0.75", "1000000"]) expect(isValidPrice(value), value).toBe(true)
    for (const value of ["-0.01", "1000000.01", "abc"]) expect(isValidPrice(value), value).toBe(false)
  })

  it("极小价格回填为完整十进制，并接受科学计数法且拒绝负数/非有限/超价", () => {
    expect(discoveryToFormValues({ input_price: 1e-7 }).input_price).toBe("0.0000001")
    expect(discoveryToFormValues({ output_price: 1.25e-7 }).output_price).toBe("0.000000125")
    for (const value of ["0.0000001", "1e-7", "1.25E-7"]) expect(isValidPrice(value), value).toBe(true)
    for (const value of ["-1e-7", "1e309", "Infinity", "NaN"]) expect(isValidPrice(value), value).toBe(false)
    const { input_price } = discoveryToFormValues({ input_price: 1e-7 })
    expect(normalize({ input_price })).toEqual({ input_price: 1e-7 })
  })
})
