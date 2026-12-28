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

const idle: ModelMetadataPreviewState = { loading: false, result: null, error: null }

export function useModelMetadataPreview(open: boolean, rawName: string): ModelMetadataPreviewState {
  const name = rawName.trim()
  const [state, setState] = useState(idle)

  useEffect(() => {
    if (!open || !name) {
      setState(idle)
      return
    }
    let cancelled = false
    let retries = 0
    let partial: ResolvedModelMetadata | null = null

    async function attempt() {
      try {
        const result = await resolveModelMetadata(name)
        if (cancelled) return
        if (!result || typeof result !== "object" || typeof result.matched !== "boolean") {
          setState(idle)
          return
        }
        const unavailable = result.reason === "catalog_unavailable"
        if (!unavailable) partial = result.matched ? result : null
        setState({ ...idle, result: partial ?? result })
        if ((unavailable || result.preparing === true) && retries < MODEL_METADATA_MAX_RETRIES) {
          retries += 1
          timer = window.setTimeout(attempt, MODEL_METADATA_RETRY_MS)
        }
      } catch (err) {
        if (cancelled) return
        const error = partial ? null : err instanceof Error ? err.message : String(err)
        setState({ loading: false, result: partial, error })
      }
    }

    setState({ ...idle, loading: true })
    let timer = window.setTimeout(attempt, MODEL_METADATA_DEBOUNCE_MS)
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [open, name])

  return state
}
