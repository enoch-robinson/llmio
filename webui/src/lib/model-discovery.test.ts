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

    expect(discoveryToFormValues(null)).toEqual(emptyDiscoveryFormValues())
    expect(discoveryToFormValues({ context_limit: 0, input_price: undefined }).context_limit).toBe("")
    expect(discoveryToFormValues({ input_price: undefined }).input_price).toBe("")
  })

  it("归一化时空白字段省略，显式 false/0 保留，false 不携带等级", () => {
    expect(
      normalizeDiscoveryFormValues({
        ...emptyDiscoveryFormValues(),
        display_name: "  Public  ",
        context_limit: " 128000 ",
        reasoning: "false",
        supports_pdf_input: "false",
        input_price: "0",
        reasoning_efforts: ["high", "low"],
        default_reasoning_effort: "high",
      }),
    ).toEqual({
      display_name: "Public",
      context_limit: 128000,
      reasoning: false,
      supports_pdf_input: false,
      input_price: 0,
    })

    expect(normalizeDiscoveryFormValues({ ...emptyDiscoveryFormValues(), display_name: "   " })).toEqual({})

    // 开启推理等级自动意味着支持推理；默认等级必须落在已选等级内才随载荷发送。
    expect(
      normalizeDiscoveryFormValues({
        ...emptyDiscoveryFormValues(),
        reasoning: "auto",
        reasoning_efforts: ["high"],
        default_reasoning_effort: "high",
      }),
    ).toEqual({
      reasoning: true,
      reasoning_efforts: ["high"],
      default_reasoning_effort: "high",
    })
    expect(
      normalizeDiscoveryFormValues({
        ...emptyDiscoveryFormValues(),
        default_reasoning_effort: "high",
      }),
    ).toEqual({})
  })

  it("编辑未改动时省略 discovery，清空为 {}，创建完全空白时省略", () => {
    const initial = {
      display_name: "Old",
      input_price: 0,
      reasoning: false,
    }
    const form = discoveryToFormValues(initial)

    expect(discoveryRequestPayload(form, { editing: true, initial })).toBeUndefined()
    expect(
      discoveryRequestPayload({ ...form, display_name: "" }, { editing: true, initial }),
    ).toEqual({ reasoning: false, input_price: 0 })
    expect(
      discoveryRequestPayload(emptyDiscoveryFormValues(), { editing: true, initial }),
    ).toEqual({})
    expect(
      discoveryRequestPayload(emptyDiscoveryFormValues(), { editing: false }),
    ).toBeUndefined()
    expect(
      discoveryRequestPayload(
        { ...emptyDiscoveryFormValues(), reasoning: "false", input_price: "0" },
        { editing: false },
      ),
    ).toEqual({ reasoning: false, input_price: 0 })
  })

  it("数值校验允许空白，拒绝假 0 与越界值", () => {
    expect(isValidTokenLimit("")).toBe(true)
    expect(isValidTokenLimit("1")).toBe(true)
    expect(isValidTokenLimit("100000000")).toBe(true)
    expect(isValidTokenLimit("0")).toBe(false)
    expect(isValidTokenLimit("100000001")).toBe(false)
    expect(isValidTokenLimit("1.5")).toBe(false)

    expect(isValidPrice("")).toBe(true)
    expect(isValidPrice("0")).toBe(true)
    expect(isValidPrice("0.75")).toBe(true)
    expect(isValidPrice("1000000")).toBe(true)
    expect(isValidPrice("-0.01")).toBe(false)
    expect(isValidPrice("1000000.01")).toBe(false)
    expect(isValidPrice("abc")).toBe(false)
  })

  it("极小价格回填为完整十进制，并接受科学计数法且拒绝负数/非有限/超价", () => {
    expect(discoveryToFormValues({ input_price: 1e-7 }).input_price).toBe("0.0000001")
    expect(discoveryToFormValues({ output_price: 1.25e-7 }).output_price).toBe("0.000000125")
    expect(isValidPrice("0.0000001")).toBe(true)
    expect(isValidPrice("1e-7")).toBe(true)
    expect(isValidPrice("1.25E-7")).toBe(true)
    expect(isValidPrice("-1e-7")).toBe(false)
    expect(isValidPrice("1e309")).toBe(false)
    expect(isValidPrice("Infinity")).toBe(false)
    expect(isValidPrice("NaN")).toBe(false)
    expect(
      normalizeDiscoveryFormValues({
        ...emptyDiscoveryFormValues(),
        input_price: discoveryToFormValues({ input_price: 1e-7 }).input_price,
      }),
    ).toEqual({ input_price: 1e-7 })
  })
})
