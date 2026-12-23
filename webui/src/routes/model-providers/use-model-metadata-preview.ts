import { useEffect, useState } from "react"

import { resolveModelMetadata, type ResolvedModelMetadata } from "@/lib/model-meta"

export const MODEL_METADATA_DEBOUNCE_MS = 400
export const MODEL_METADATA_RETRY_MS = 800
export const MODEL_METADATA_MAX_RETRIES = 2

export type ModelMetadataPreviewState = {
  loading: boolean
  result: ResolvedModelMetadata | null
  error: string | null
}

const idleState: ModelMetadataPreviewState = {
  loading: false,
  result: null,
  error: null,
}

function shouldRetry(result: ResolvedModelMetadata): boolean {
  return result.preparing === true || result.reason === "catalog_unavailable"
}

/**
 * 按逻辑模型名防抖预览公开元数据。
 *
 * 响应只用于界面展示与字段提示，绝不写回表单值：自动识别结果不是用户手填
 * 字段，保存后由关联后的实际线路计算。effect 清理时用一个取消标志丢弃旧响应，
 * 名称在防抖/请求期间变化时不会把上一个模型的值显示到新名字上。
 *
 * 目录冷启动（catalog_unavailable）或后端仍有部分结果待补（preparing:true）时
 * 延迟有限次重试；重试期间保留已拿到的部分结果，不退回 loading 清空预览。
 */
export function useModelMetadataPreview(open: boolean, rawName: string): ModelMetadataPreviewState {
  const name = rawName.trim()
  const [state, setState] = useState<ModelMetadataPreviewState>(idleState)

  useEffect(() => {
    if (!open || !name) {
      setState(idleState)
      return
    }
    let cancelled = false
    let timer: number | undefined
    let retries = 0
    let lastMatched: ResolvedModelMetadata | null = null

    const attempt = () => {
      timer = undefined
      resolveModelMetadata(name)
        .then((result) => {
          if (cancelled) return
          if (!result || typeof result !== "object" || typeof result.matched !== "boolean") {
            setState(idleState)
            return
          }
          if (result.reason !== "catalog_unavailable") lastMatched = result.matched ? result : null
          // 仅在目录仍不可用时保留部分结果；冲突、废弃等明确结论立即替换。
          const displayed = result.reason === "catalog_unavailable" && lastMatched ? lastMatched : result
          setState({ loading: false, result: displayed, error: null })
          if (shouldRetry(result) && retries < MODEL_METADATA_MAX_RETRIES) {
            retries += 1
            timer = window.setTimeout(attempt, MODEL_METADATA_RETRY_MS)
          }
        })
        .catch((err) => {
          if (cancelled) return
          if (lastMatched) {
            setState({ loading: false, result: lastMatched, error: null })
            return
          }
          setState({
            loading: false,
            result: null,
            error: err instanceof Error ? err.message : String(err),
          })
        })
    }

    setState({ loading: true, result: null, error: null })
    timer = window.setTimeout(attempt, MODEL_METADATA_DEBOUNCE_MS)
    return () => {
      cancelled = true
      if (timer !== undefined) window.clearTimeout(timer)
    }
  }, [open, name])

  return state
}
