import { act, fireEvent, render, screen } from "@testing-library/react"
import { Controller } from "react-hook-form"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import "@/i18n"
import {
  configAPI,
  createModelProvider,
  getModelMetadata,
  updateModelProvider,
  type Model,
  type ModelMetadataCandidate,
  type ModelMetadataSuggestion,
  type ModelWithProvider,
} from "@/lib/api"

vi.mock("@/lib/api", () => ({
  apiRequest: vi.fn().mockResolvedValue({ items: {}, version: 0 }),
  defaultModelAutofillPolicy: {
    enabled: true,
    overwrite: false,
    allow_deprecated: false,
    sources: ["models.dev", "litellm"],
  },
  configAPI: {
    getConfig: vi.fn(),
    updateConfig: vi.fn(),
  },
  getModelMetadata: vi.fn(),
  createModelProvider: vi.fn(),
  updateModelProvider: vi.fn(),
  getAuthKeysList: vi.fn(),
  getModelOptions: vi.fn(),
  previewPeakTerms: vi.fn(),
}))

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}))

import { PriceInput } from "@/routes/model-providers/model-provider-form-dialog"
import {
  useModelProviderForm,
  type ModelProviderFormValues,
} from "@/routes/model-providers/use-model-provider-form"

const mocked = {
  getModelMetadata: vi.mocked(getModelMetadata),
  getConfig: vi.mocked(configAPI.getConfig),
  createModelProvider: vi.mocked(createModelProvider),
  updateModelProvider: vi.mocked(updateModelProvider),
}

const MODELS: Model[] = [
  {
    ID: 1,
    Name: "gpt-test",
    Remark: "测试模型",
    MaxRetry: 10,
    TimeOut: 60,
    Strategy: "lottery",
    Breaker: false,
    DisplayOrder: 1,
  },
]

const PROVIDER_MODELS_MAP = {}
const loadProviderModels = vi.fn(async () => {})
const onReload = vi.fn(async () => {})

function association(over: Partial<ModelWithProvider> = {}): ModelWithProvider {
  return {
    ID: 101,
    ModelID: 1,
    ProviderModel: "model-a",
    ProviderID: 11,
    ToolCall: false,
    StructuredOutput: false,
    Image: false,
    WithHeader: false,
    CustomerHeaders: {},
    ExtraBody: null,
    Status: true,
    Weight: 1,
    InputPrice: 0,
    CacheReadPrice: 0,
    OutputPrice: 0,
    Currency: "CNY",
    Peak: null,
    ...over,
  }
}

function suggestion(
  model: string,
  over: Partial<ModelMetadataSuggestion> = {},
): ModelMetadataSuggestion {
  return {
    matched: true,
    source: "models.dev",
    provider: "opencode",
    provider_name: "OpenCode Zen",
    model,
    tool_call: null,
    structured_output: null,
    image: null,
    input_price: null,
    cache_read_price: null,
    output_price: null,
    currency: "CNY",
    ...over,
  }
}

function candidate(
  over: Partial<ModelMetadataCandidate> = {},
): ModelMetadataCandidate {
  return {
    source: "models.dev",
    provider: "opencode",
    provider_name: "OpenCode Zen",
    model: "adopted-model",
    tool_call: null,
    structured_output: null,
    image: null,
    input_price: null,
    cache_read_price: null,
    output_price: null,
    currency: "CNY",
    same_protocol: true,
    ...over,
  }
}

type Deferred<T> = {
  promise: Promise<T>
  resolve: (value: T) => void
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((res) => {
    resolve = res
  })
  return { promise, resolve }
}

let currentHook: ReturnType<typeof useModelProviderForm>

function HookHarness() {
  const value = useModelProviderForm({
    selectedModelId: 1,
    models: MODELS,
    providerModelsMap: PROVIDER_MODELS_MAP,
    loadProviderModels,
    onReload,
  })
  currentHook = value
  return (
    <>
      <Controller
        control={value.form.control}
        name="input_price"
        render={({ field }) => (
          <input
            aria-label="harness-input-price"
            type="number"
            value={field.value ?? 0}
            onChange={(event) => {
              const raw = event.target.value
              field.onChange(raw === "" ? 0 : Number(raw))
            }}
          />
        )}
      />
      <Controller
        control={value.form.control}
        name="currency"
        render={({ field }) => (
          <select
            aria-label="harness-currency"
            value={field.value ?? "CNY"}
            onChange={(event) => field.onChange(event.target.value)}
          >
            <option value="CNY">CNY</option>
            <option value="USD">USD</option>
          </select>
        )}
      />
    </>
  )
}

async function flushMicrotasks() {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
    await Promise.resolve()
  })
}

async function advance(ms: number) {
  await act(async () => {
    vi.advanceTimersByTime(ms)
  })
  await flushMicrotasks()
}

async function resolveDeferred<T>(pending: Deferred<T>, value: T) {
  await act(async () => {
    pending.resolve(value)
    await pending.promise
  })
  await flushMicrotasks()
}

async function openCreate() {
  render(<HookHarness />)
  await act(async () => {
    currentHook.openCreateDialog()
  })
  await flushMicrotasks()
}

async function openEdit(value: ModelWithProvider) {
  render(<HookHarness />)
  await act(async () => {
    currentHook.openEditDialog(value)
  })
  await flushMicrotasks()
}

async function setTarget(providerId: number, providerModel: string) {
  await act(async () => {
    currentHook.form.setValue("provider_id", providerId)
    currentHook.form.setValue("provider_name", providerModel)
  })
  await flushMicrotasks()
}

function values(): ModelProviderFormValues {
  return currentHook.form.getValues()
}

describe("关联表单 hook · 新建关联", () => {
  it("额外请求体不是对象时不创建，清空后可提交", async () => {
    vi.clearAllMocks()
    mocked.getConfig.mockResolvedValue({ key: "model_autofill_policy", value: "" })
    mocked.createModelProvider.mockResolvedValue(association())
    await openCreate()
    await setTarget(11, "model-a")
    await act(async () => {
      currentHook.form.setValue("extra_body", "[]")
      await currentHook.submit(values())
    })
    expect(mocked.createModelProvider).not.toHaveBeenCalled()
    expect(currentHook.open).toBe(true)
    expect(values().extra_body).toBe("[]")
    await act(async () => {
      currentHook.form.setValue("extra_body", "")
      await currentHook.submit(values())
    })
    expect(mocked.createModelProvider).toHaveBeenCalledWith(expect.objectContaining({ extra_body: {} }))
    expect(currentHook.open).toBe(false)
  })
})

describe("关联表单 hook · 自动填写竞态回归", () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.useFakeTimers()
    mocked.getConfig.mockResolvedValue({ key: "model_autofill_policy", value: "" })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it("切换目标后，旧请求在新请求之前落地也不写新目标", async () => {
    const pendingA = deferred<ModelMetadataSuggestion>()
    const pendingB = deferred<ModelMetadataSuggestion>()
    mocked.getModelMetadata.mockImplementation((_providerId, providerModel) =>
      providerModel === "model-a" ? pendingA.promise : pendingB.promise,
    )

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)
    expect(mocked.getModelMetadata).toHaveBeenCalledWith(11, "model-a")

    await setTarget(11, "model-b")
    await advance(400)
    expect(mocked.getModelMetadata).toHaveBeenCalledWith(11, "model-b")

    await resolveDeferred(
      pendingA,
      suggestion("model-a", {
        tool_call: true,
        image: true,
        input_price: 9,
        currency: "CNY",
      }),
    )

    expect(values().tool_call).toBe(false)
    expect(values().image).toBe(false)
    expect(values().input_price).toBe(0)
    expect(currentHook.autofill.loading).toBe(true)
    expect(currentHook.autofill.report).toBeNull()

    await resolveDeferred(
      pendingB,
      suggestion("model-b", {
        tool_call: true,
        input_price: 1,
        currency: "CNY",
      }),
    )

    expect(values().tool_call).toBe(true)
    expect(values().image).toBe(false)
    expect(values().input_price).toBe(1)
    expect(currentHook.autofill.report?.suggestion.model).toBe("model-b")
    expect(currentHook.autofill.manual).toBe(false)
  })

  it("关闭重开之后，上一次打开的旧响应不能写进新目标", async () => {
    const oldRequest = deferred<ModelMetadataSuggestion>()
    const newRequest = deferred<ModelMetadataSuggestion>()
    let call = 0
    mocked.getModelMetadata.mockImplementation(() => {
      call += 1
      return call === 1 ? oldRequest.promise : newRequest.promise
    })

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)

    await act(async () => {
      currentHook.setOpen(false)
    })
    await flushMicrotasks()

    await act(async () => {
      currentHook.openCreateDialog()
    })
    await flushMicrotasks()

    await setTarget(22, "model-b")
    await advance(400)
    await resolveDeferred(
      newRequest,
      suggestion("model-b", {
        tool_call: true,
        image: false,
        input_price: 2,
        currency: "CNY",
      }),
    )

    await resolveDeferred(
      oldRequest,
      suggestion("model-a", {
        tool_call: false,
        image: true,
        input_price: 7,
        currency: "CNY",
      }),
    )

    expect(values().tool_call).toBe(true)
    expect(values().image).toBe(false)
    expect(values().input_price).toBe(2)
    expect(currentHook.autofill.report?.suggestion.model).toBe("model-b")
  })

  it("刷新走受保护的自动查询：不强制覆盖已有价格，也不被更早的响应覆盖", async () => {
    mocked.getModelMetadata.mockResolvedValue(
      suggestion("model-a", {
        input_price: 1,
        tool_call: true,
        currency: "CNY",
      }),
    )

    await openEdit(association({ InputPrice: 9, ProviderModel: "model-a" }))
    await act(async () => {
      currentHook.refreshAutofill()
    })
    await flushMicrotasks()

    expect(values().input_price).toBe(9)
    expect(values().tool_call).toBe(true)
    expect(currentHook.autofill.manual).toBe(false)
  })

  it("刷新期间先落地的响应不会被更早的自动响应覆盖", async () => {
    const autoRequest = deferred<ModelMetadataSuggestion>()
    const refreshRequest = deferred<ModelMetadataSuggestion>()
    let call = 0
    mocked.getModelMetadata.mockImplementation(() => {
      call += 1
      return call === 1 ? autoRequest.promise : refreshRequest.promise
    })

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)

    await act(async () => {
      currentHook.refreshAutofill()
    })
    await flushMicrotasks()

    await resolveDeferred(
      refreshRequest,
      suggestion("model-refresh", {
        input_price: 5,
        tool_call: true,
        currency: "CNY",
      }),
    )
    expect(values().input_price).toBe(5)
    expect(values().tool_call).toBe(true)
    expect(currentHook.autofill.report?.suggestion.model).toBe("model-refresh")

    await resolveDeferred(
      autoRequest,
      suggestion("model-auto", {
        input_price: 9,
        tool_call: false,
        image: true,
        currency: "CNY",
      }),
    )

    expect(values().input_price).toBe(5)
    expect(values().tool_call).toBe(true)
    expect(values().image).toBe(false)
    expect(currentHook.autofill.report?.suggestion.model).toBe("model-refresh")
  })

  it("手动采用候选之后，旧自动响应和后续自动查询都不能覆盖采用的值", async () => {
    const autoRequest = deferred<ModelMetadataSuggestion>()
    let call = 0
    mocked.getModelMetadata.mockImplementation(() => {
      call += 1
      if (call === 1) return autoRequest.promise
      return Promise.resolve(
        suggestion("model-auto", {
          tool_call: false,
          structured_output: true,
          image: true,
          input_price: 9,
          currency: "CNY",
        }),
      )
    })

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)

    await act(async () => {
      currentHook.adoptCandidate(
        candidate({
          tool_call: true,
          structured_output: false,
          image: false,
          input_price: 5,
        }),
      )
    })
    await flushMicrotasks()

    expect(values().tool_call).toBe(true)
    expect(values().structured_output).toBe(false)
    expect(values().image).toBe(false)
    expect(values().input_price).toBe(5)
    expect(currentHook.autofill.manual).toBe(true)
    expect(currentHook.autofill.report?.suggestion.model).toBe("adopted-model")

    await resolveDeferred(
      autoRequest,
      suggestion("model-auto", {
        tool_call: false,
        structured_output: true,
        image: true,
        input_price: 9,
        currency: "CNY",
      }),
    )

    expect(values().tool_call).toBe(true)
    expect(values().structured_output).toBe(false)
    expect(values().image).toBe(false)
    expect(values().input_price).toBe(5)
    expect(currentHook.autofill.report?.suggestion.model).toBe("adopted-model")

    await act(async () => {
      currentHook.refreshAutofill()
    })
    await flushMicrotasks()

    expect(values().tool_call).toBe(true)
    expect(values().structured_output).toBe(false)
    expect(values().image).toBe(false)
    expect(values().input_price).toBe(5)
  })

  it("切换目标后旧目标的定时重试被取消，不会多发请求", async () => {
    mocked.getModelMetadata.mockImplementation(async (_providerId, providerModel) => {
      if (providerModel === "model-a") {
        return {
          ...suggestion("model-a"),
          matched: false,
          reason: "catalog_unavailable",
        }
      }
      return suggestion("model-b", { input_price: 4, currency: "CNY" })
    })

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)
    expect(currentHook.autofill.failure).toBe("catalog_unavailable")

    await setTarget(11, "model-b")
    await advance(400)
    expect(mocked.getModelMetadata).toHaveBeenCalledTimes(2)

    await advance(5000)
    await advance(400)

    expect(mocked.getModelMetadata).toHaveBeenCalledTimes(2)
    expect(mocked.getModelMetadata.mock.calls.map((call) => call[1])).toEqual([
      "model-a",
      "model-b",
    ])
    expect(values().input_price).toBe(4)
  })

  it("防抖期间切换目标就立即撤回不适用的预填，同时保留人工改动", async () => {
    const pendingB = deferred<ModelMetadataSuggestion>()
    mocked.getModelMetadata.mockImplementation((_providerId, providerModel) =>
      providerModel === "model-b"
        ? pendingB.promise
        : Promise.resolve(
            suggestion("model-a", {
              tool_call: true,
              image: true,
              input_price: 3,
              currency: "CNY",
            }),
          ),
    )

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)

    expect(values().tool_call).toBe(true)
    expect(values().image).toBe(true)
    expect(values().input_price).toBe(3)

    await act(async () => {
      fireEvent.change(screen.getByLabelText("harness-input-price"), {
        target: { value: "7" },
      })
    })
    await flushMicrotasks()
    expect(values().input_price).toBe(7)

    await act(async () => {
      currentHook.form.setValue("provider_name", "model-b")
    })

    expect(values().tool_call).toBe(false)
    expect(values().image).toBe(false)
    expect(values().input_price).toBe(7)
    expect(currentHook.autofill.report).toBeNull()
    expect(currentHook.autofill.suggestion).toBeNull()
    expect(mocked.getModelMetadata).toHaveBeenCalledTimes(1)

    await advance(400)
    expect(mocked.getModelMetadata).toHaveBeenCalledTimes(2)
    expect(values().input_price).toBe(7)

    await resolveDeferred(
      pendingB,
      suggestion("model-b", {
        tool_call: true,
        image: false,
        input_price: 1,
        currency: "CNY",
      }),
    )

    expect(values().tool_call).toBe(true)
    expect(values().image).toBe(false)
    expect(values().input_price).toBe(7)
  })

  it("价格框人工清空为 0（dirty 回到 false）仍受保护，不被后续自动预填覆盖", async () => {
    mocked.getModelMetadata
      .mockResolvedValueOnce(
        suggestion("model-a", { input_price: 3, currency: "CNY" }),
      )
      .mockResolvedValueOnce(
        suggestion("model-a", { input_price: 9, currency: "CNY" }),
      )

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)
    expect(values().input_price).toBe(3)

    await act(async () => {
      fireEvent.change(screen.getByLabelText("harness-input-price"), {
        target: { value: "" },
      })
    })
    await flushMicrotasks()

    expect(values().input_price).toBe(0)
    expect(currentHook.form.formState.dirtyFields.input_price).toBeFalsy()

    await act(async () => {
      currentHook.refreshAutofill()
    })
    await flushMicrotasks()

    expect(values().input_price).toBe(0)
  })

  it("策略未落定前不自动预填；策略返回禁用后刷新也不发请求不写表单", async () => {
    const configRequest = deferred<{ key: string; value: string }>()
    mocked.getConfig.mockReturnValue(configRequest.promise)
    mocked.getModelMetadata.mockResolvedValue(
      suggestion("model-a", { input_price: 3, currency: "CNY" }),
    )

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)
    expect(mocked.getModelMetadata).not.toHaveBeenCalled()
    expect(values().input_price).toBe(0)

    await act(async () => {
      currentHook.refreshAutofill()
    })
    await flushMicrotasks()
    expect(mocked.getModelMetadata).not.toHaveBeenCalled()

    await resolveDeferred(configRequest, {
      key: "model_autofill_policy",
      value: JSON.stringify({ enabled: false }),
    })
    await advance(400)
    expect(currentHook.autofill.enabled).toBe(false)
    expect(mocked.getModelMetadata).not.toHaveBeenCalled()
    expect(values().input_price).toBe(0)

    await act(async () => {
      currentHook.refreshAutofill()
    })
    await flushMicrotasks()
    expect(mocked.getModelMetadata).not.toHaveBeenCalled()
    expect(values().input_price).toBe(0)
  })

  it("策略读取失败按现有约定降级为默认开启，仍会自动预填", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {})
    try {
      mocked.getConfig.mockRejectedValue(new Error("boom"))
      mocked.getModelMetadata.mockResolvedValue(
        suggestion("model-a", { input_price: 3, currency: "CNY" }),
      )

      await openCreate()
      await setTarget(11, "model-a")
      await advance(400)

      expect(mocked.getModelMetadata).toHaveBeenCalledWith(11, "model-a")
      expect(values().input_price).toBe(3)
    } finally {
      warn.mockRestore()
    }
  })

  it("换目标时保留人工修改的价格，同时保留该价格对应的币种", async () => {
    const pendingB = deferred<ModelMetadataSuggestion>()
    mocked.getModelMetadata.mockImplementation((_providerId, providerModel) =>
      providerModel === "model-b"
        ? pendingB.promise
        : Promise.resolve(
            suggestion("model-a", {
              input_price: 3,
              cache_read_price: 0.3,
              output_price: 15,
              currency: "USD",
            }),
          ),
    )

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)
    expect(values().currency).toBe("USD")
    expect(values().input_price).toBe(3)

    await act(async () => {
      fireEvent.change(screen.getByLabelText("harness-input-price"), {
        target: { value: "4" },
      })
    })
    await flushMicrotasks()
    expect(values().input_price).toBe(4)

    await act(async () => {
      currentHook.form.setValue("provider_name", "model-b")
    })

    expect(values().input_price).toBe(4)
    expect(values().cache_read_price).toBe(0)
    expect(values().output_price).toBe(0)
    expect(values().currency).toBe("USD")
  })

  it("自动未写缓存档时，用户补填的缓存价也保护其对应币种", async () => {
    const pendingB = deferred<ModelMetadataSuggestion>()
    mocked.getModelMetadata.mockImplementation((_providerId, providerModel) =>
      providerModel === "model-b"
        ? pendingB.promise
        : Promise.resolve(
            suggestion("model-a", {
              input_price: 3,
              cache_read_price: null,
              output_price: 15,
              currency: "USD",
            }),
          ),
    )

    await openCreate()
    await setTarget(11, "model-a")
    await advance(400)
    expect(values().currency).toBe("USD")
    expect(values().input_price).toBe(3)
    expect(values().output_price).toBe(15)
    expect(values().cache_read_price).toBe(0)

    await act(async () => {
      currentHook.form.setValue("cache_read_price", 0.2, { shouldDirty: true })
    })
    await flushMicrotasks()
    expect(values().cache_read_price).toBe(0.2)

    await act(async () => {
      currentHook.form.setValue("provider_name", "model-b")
    })

    expect(values().cache_read_price).toBe(0.2)
    expect(values().input_price).toBe(0)
    expect(values().output_price).toBe(0)
    expect(values().currency).toBe("USD")
  })

  it("被币种冲突拒绝的候选价格与币种不记为人工标记，换目标后可被新目标覆盖", async () => {
    mocked.getModelMetadata.mockResolvedValue(
      suggestion("model-b", {
        input_price: 2,
        tool_call: false,
        currency: "CNY",
      }),
    )

    await openEdit(
      association({ ProviderModel: "model-a", InputPrice: 9, Currency: "CNY" }),
    )
    await act(async () => {
      currentHook.adoptCandidate(
        candidate({
          input_price: 5,
          tool_call: true,
          currency: "USD",
        }),
      )
    })
    await flushMicrotasks()

    expect(values().input_price).toBe(9)
    expect(values().currency).toBe("CNY")
    expect(values().tool_call).toBe(true)

    await act(async () => {
      currentHook.form.setValue("provider_name", "model-b")
    })
    await flushMicrotasks()
    await advance(400)

    expect(values().input_price).toBe(2)
    expect(values().tool_call).toBe(false)
    expect(values().currency).toBe("CNY")
  })

  it("手动采用的报价保护只对当前目标有效，切换目标后新上游可正常预填", async () => {
    const pendingB = deferred<ModelMetadataSuggestion>()
    mocked.getModelMetadata.mockImplementation((_providerId, providerModel) =>
      providerModel === "model-b"
        ? pendingB.promise
        : Promise.reject(new Error("不应请求旧目标")),
    )

    await openCreate()
    await setTarget(11, "model-a")

    await act(async () => {
      currentHook.adoptCandidate(
        candidate({
          tool_call: true,
          input_price: 5,
          output_price: 6,
          currency: "USD",
        }),
      )
    })
    await flushMicrotasks()
    expect(values().tool_call).toBe(true)
    expect(values().input_price).toBe(5)
    expect(values().currency).toBe("USD")

    await act(async () => {
      currentHook.form.setValue("provider_name", "model-b")
    })
    expect(values().tool_call).toBe(false)
    expect(values().input_price).toBe(0)
    expect(values().output_price).toBe(0)
    expect(values().currency).toBe("CNY")

    await advance(400)
    expect(mocked.getModelMetadata).toHaveBeenCalledWith(11, "model-b")
    await resolveDeferred(
      pendingB,
      suggestion("model-b", {
        tool_call: true,
        input_price: 2,
        currency: "CNY",
      }),
    )

    expect(values().tool_call).toBe(true)
    expect(values().input_price).toBe(2)
    expect(values().currency).toBe("CNY")
  })

  it("人工改过币种后（即使改回默认值），自动预填视为跨币种冲突而不写价格", async () => {
    mocked.getModelMetadata.mockResolvedValue(
      suggestion("model-a", {
        input_price: 5,
        output_price: 6,
        currency: "USD",
      }),
    )

    await openCreate()
    await setTarget(11, "model-a")

    const currencySelect = screen.getByLabelText("harness-currency")
    await act(async () => {
      fireEvent.change(currencySelect, { target: { value: "USD" } })
      fireEvent.change(currencySelect, { target: { value: "CNY" } })
    })
    await flushMicrotasks()
    expect(values().currency).toBe("CNY")
    expect(currentHook.form.formState.dirtyFields.currency).toBeFalsy()

    await act(async () => {
      currentHook.refreshAutofill()
    })
    await flushMicrotasks()

    expect(values().input_price).toBe(0)
    expect(values().output_price).toBe(0)
    expect(values().currency).toBe("CNY")
  })
})

describe("PriceInput · 聚焦同步与小数精度", () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it("聚焦但未输入时外部值更新直接同步，失焦不回写旧值", () => {
    const onChange = vi.fn()
    const { rerender } = render(<PriceInput value={3} onChange={onChange} />)
    const input = screen.getByRole("spinbutton")
    expect(input).toHaveValue(3)

    fireEvent.focus(input)
    rerender(<PriceInput value={5} onChange={onChange} />)
    expect(input).toHaveValue(5)

    fireEvent.blur(input)
    expect(onChange).not.toHaveBeenCalled()
    expect(input).toHaveValue(5)
  })

  it("聚焦输入后收到外部覆盖值时同步新值，不把未提交的旧输入写回", () => {
    const onChange = vi.fn()
    const { rerender } = render(<PriceInput value={3} onChange={onChange} />)
    const input = screen.getByRole("spinbutton")
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: "7" } })
    expect(onChange).toHaveBeenLastCalledWith(7)

    rerender(<PriceInput value={9} onChange={onChange} />)
    expect(input).toHaveValue(9)

    onChange.mockClear()
    fireEvent.blur(input)
    expect(onChange).not.toHaveBeenCalled()
    expect(input).toHaveValue(9)
  })

  it("支持小数单价，step 不限制为 0.25，并按 6 位精度提交", () => {
    const onChange = vi.fn()
    render(<PriceInput value={0} onChange={onChange} />)
    const input = screen.getByRole("spinbutton")
    expect(input).toHaveAttribute("step", "any")

    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: "0.0001234" } })
    expect(onChange).toHaveBeenLastCalledWith(0.000123)

    fireEvent.blur(input)
    expect(onChange).toHaveBeenLastCalledWith(0.000123)
    expect(input).toHaveValue(0.000123)

    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: "1.23456789" } })
    expect(onChange).toHaveBeenLastCalledWith(1.234568)
    fireEvent.blur(input)
    expect(input).toHaveValue(1.234568)
  })

  it("清空价格立即把表单值同步为 0，不保留旧值等待失焦", () => {
    const onChange = vi.fn()
    render(<PriceInput value={3} onChange={onChange} />)
    const input = screen.getByRole("spinbutton")
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: "" } })

    expect(onChange).toHaveBeenLastCalledWith(0)
    expect((input as HTMLInputElement).value).toBe("")
  })

  it("负数原样保留，不静默改成 0 或正数", () => {
    const onChange = vi.fn()
    render(<PriceInput value={0} onChange={onChange} />)
    const input = screen.getByRole("spinbutton")
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: "-2.5" } })

    expect(onChange).toHaveBeenLastCalledWith(-2.5)
    expect(input).toHaveValue(-2.5)

    fireEvent.blur(input)
    expect(onChange).toHaveBeenLastCalledWith(-2.5)
    expect(input).toHaveValue(-2.5)
  })
})
