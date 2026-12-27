import type { Scope } from "@/lib/privacy"
import { toast } from "sonner"
import type { TFunction } from "i18next"
import { useTranslation } from "react-i18next"
import { z } from "zod"

import { useEditor } from "@/hooks/use-editor"
import { createModel, updateModel, type Model } from "@/lib/api"
import {
  discoveryRequestPayload,
  discoveryToFormValues,
  emptyDiscoveryFormValues,
  isValidPrice,
  isValidTokenLimit,
  MAX_DISCOVERY_DESCRIPTION,
  MAX_DISCOVERY_DISPLAY_NAME,
  REASONING_EFFORTS,
} from "@/lib/model-discovery"

const booleanOverrideSchema = z.enum(["auto", "true", "false"])

/**
 * 校验规则依赖当前语言，因此按 t 生成；所有错误消息均取自 models 命名空间，
 * 切换语言后由对话框重新生成 schema。
 */
export function createModelEditSchema(t: TFunction<"models">) {
  const price = z.string().refine(isValidPrice, { message: t("model_form.discovery.errors.price_invalid") })
  const discoveryFormSchema = z
    .object({
      display_name: z.string().refine(
        (value) => [...value].length <= MAX_DISCOVERY_DISPLAY_NAME,
        { message: t("model_form.discovery.errors.display_name_max") },
      ),
      description: z.string().refine(
        (value) => [...value].length <= MAX_DISCOVERY_DESCRIPTION,
        { message: t("model_form.discovery.errors.description_max") },
      ),
      context_limit: z
        .string()
        .refine(isValidTokenLimit, { message: t("model_form.discovery.errors.context_limit_invalid") }),
      output_limit: z
        .string()
        .refine(isValidTokenLimit, { message: t("model_form.discovery.errors.output_limit_invalid") }),
      reasoning: booleanOverrideSchema,
      supports_pdf_input: booleanOverrideSchema,
      input_price: price,
      output_price: price,
      cache_read_price: price,
      reasoning_efforts: z.array(z.enum(REASONING_EFFORTS)),
      default_reasoning_effort: z.enum(["", ...REASONING_EFFORTS]),
    })
    .superRefine((value, ctx) => {
      if (value.reasoning === "false") {
        if (value.reasoning_efforts.length > 0 || value.default_reasoning_effort !== "") {
          ctx.addIssue({
            code: "custom",
            path: ["reasoning_efforts"],
            message: t("model_form.discovery.errors.reasoning_false_no_levels"),
          })
        }
        return
      }
      if (value.default_reasoning_effort !== "") {
        if (value.reasoning_efforts.length === 0) {
          ctx.addIssue({
            code: "custom",
            path: ["default_reasoning_effort"],
            message: t("model_form.discovery.errors.default_effort_without_efforts"),
          })
        } else if (!value.reasoning_efforts.includes(value.default_reasoning_effort)) {
          ctx.addIssue({
            code: "custom",
            path: ["default_reasoning_effort"],
            message: t("model_form.discovery.errors.default_effort_not_included"),
          })
        }
      }
    })

  return z.object({
    name: z.string().min(1, { message: t("validation.name_required") }),
    remark: z.string(),
    // 下限是 1 而不是 0：max_retry=0 一次都不试、time_out=0 的计时器立即到点，
    // 两者都会让这个模型的每个请求秒挂（后端同样拒收，见 handler.validateModelLimits）
    max_retry: z.number().min(1, { message: t("validation.max_retry_required") }),
    time_out: z.number().min(1, { message: t("validation.time_out_required") }),
    strategy: z.enum(["lottery", "rotor"]),
    breaker: z.boolean(),
    prefer_direct: z.boolean(),
    discovery: discoveryFormSchema,
  })
}

export type ModelFormValues = z.infer<ReturnType<typeof createModelEditSchema>>

/** 新建时的初值，也是关闭对话框后的复位值 */
export const emptyModelForm: ModelFormValues = {
  name: "",
  remark: "",
  max_retry: 10,
  time_out: 60,
  strategy: "lottery",
  breaker: false,
  prefer_direct: true,
  discovery: emptyDiscoveryFormValues(),
}

/** 编辑时把模型摊成表单值：strategy 只认这两个，其余一律回落到 lottery */
export function toFormValues(model: Model): ModelFormValues {
  return {
    name: model.Name,
    remark: model.Remark ?? "",
    max_retry: model.MaxRetry,
    time_out: model.TimeOut,
    strategy: model.Strategy === "rotor" ? "rotor" : "lottery",
    breaker: model.Breaker ?? false,
    // 没配过（老模型）按"开"显示：勾子若默认关，用户只是改个备注再保存，
    // 就会把候选池从"只挑本协议"悄悄换成"整池按权重摇"
    prefer_direct: model.PreferDirect ?? true,
    discovery: discoveryToFormValues(model.discovery),
  }
}

type Options = {
  onUpdated: (model: Model) => void
  onCreated: (model: Model) => void
  onConfigure?: (scope: Scope) => void
}

export function useModelEditor({ onUpdated, onCreated, onConfigure }: Options) {
  const { t } = useTranslation("models")
  const { open, editing, saving, begin, close, save } = useEditor<Model>()

  function submit({ discovery: fields, ...base }: ModelFormValues, configure = false) {
    return save(
      async () => {
        const discovery = discoveryRequestPayload(fields, {
          editing: editing !== null,
          initial: editing?.discovery,
        })
        const payload = discovery === undefined ? base : { ...base, discovery }
        const saved = editing ? await updateModel(editing.ID, payload) : await createModel(payload)
        if (editing) onUpdated(saved)
        else onCreated(saved)
        return saved
      },
      saved => {
        if (!editing && configure) onConfigure?.({ kind: "models", id: saved.ID, name: saved.Name })
        toast.success(t(editing ? "toast.model_updated" : "toast.model_created", { name: saved.Name }))
      },
      error => {
        const message = error instanceof Error ? error.message : String(error)
        toast.error(t("toast.model_save_failed", { message }))
      },
    )
  }

  return { open, editing, saving, begin, close, submit }
}
