import { useEffect, useMemo, useReducer, useState } from "react"

type Options = {
  keep?: "loading" | "always"
  report?: (error: unknown) => void
}

type Loader<T> = (() => Promise<T>) | { withSignal: (signal: AbortSignal) => Promise<T> }

export function useResource<T>(load: Loader<T> | undefined, { keep, report }: Options = {}) {
  const source = useMemo(() => ({ load, report, keep }), [load, report, keep])
  const [refresh, retry] = useReducer<{ source: typeof source } | null, []>(() => ({ source }), null)
  const request = refresh?.source === source ? refresh : source
  const [result, setResult] = useState<{ request: typeof request; data?: T; error?: string }>()

  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    async function read() {
      if (!load || !keep) setResult(undefined)
      if (!load) return
      try {
        const data = await (typeof load === "function" ? load() : load.withSignal(signal))
        if (!signal.aborted) setResult({ request, data })
      } catch (reason) {
        if (signal.aborted) return
        report?.(reason)
        const error = reason instanceof Error ? reason.message : String(reason)
        setResult(previous => ({
          request,
          error,
          data: keep === "always" ? previous?.data : undefined,
        }))
      }
    }
    void read()
    return () => controller.abort()
  }, [request, load, report, keep])

  const loading = result?.request !== request
  return {
    data: loading && (!load || !keep) ? undefined : result?.data,
    error: loading ? undefined : result?.error,
    loading,
    refreshing: loading && load !== undefined && request === refresh,
    retry,
  }
}

export function useKeyedResource<K, T>(load: (key: K) => Promise<T>, key: K | undefined, report?: Options["report"]) {
  const read = useMemo(() => key === undefined ? undefined : () => load(key), [key, load])
  return useResource(read, { report })
}
