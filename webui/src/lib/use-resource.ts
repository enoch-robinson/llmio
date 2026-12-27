import { useCallback, useEffect, useMemo, useReducer, useRef, useState } from "react"

type Options = {
  keep?: "loading" | "always"
  report?: (error: unknown) => void
}

type Loader<T> = (() => Promise<T>) | { withSignal: (signal: AbortSignal) => Promise<T> }

export function useResource<T>(load: Loader<T> | undefined, { keep, report }: Options = {}) {
  const source = useMemo(() => ({ load, report, keep }), [load, report, keep])
  type Refresh = { source: typeof source; quiet: boolean }
  const [refresh, requestRefresh] = useReducer<Refresh | null, [boolean]>((_, quiet) => ({ source, quiet }), null)
  const retry = useCallback(() => requestRefresh(false), [])
  const request = refresh?.source === source ? refresh : source
  const quiet = request === refresh && refresh.quiet && keep === "always"
  type Result = {
    request: typeof request
    data?: T
    error?: string
    version?: number
    pending: number
  }
  const [result, setResult] = useState<Result>()
  const writes = useRef(0)

  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    async function read() {
      if (!load || !keep) setResult(undefined)
      if (!load) return
      try {
        const data = await (typeof load === "function" ? load() : load.withSignal(signal))
        if (!signal.aborted) setResult({ request, data, pending: 0 })
      } catch (reason) {
        if (signal.aborted) return
        if (quiet) {
          setResult(previous => ({ ...previous, request, pending: 0 }))
          return
        }
        report?.(reason)
        const error = reason instanceof Error ? reason.message : String(reason)
        setResult(previous => ({
          request,
          pending: 0,
          error,
          data: keep === "always" ? previous?.data : undefined,
        }))
      }
    }
    void read()
    return () => controller.abort()
  }, [request, load, report, keep, quiet])

  function update(change: (current: Result) => Result) {
    setResult(current => current?.request === request ? change(current) : current)
  }

  const loading = result?.request !== request
  return {
    data: loading && (!load || !keep) ? undefined : result?.data,
    error: loading && !quiet ? undefined : result?.error,
    loading: loading && !quiet,
    refreshing: loading && load !== undefined && request === refresh,
    retry,
    // 定时刷新不打断首次加载或手动重试；保留上次结果时也保留它的错误状态。
    poll() {
      if (!loading && !result.pending) requestRefresh(true)
    },
    stale: result?.error !== undefined,
    writing: !loading && result.pending > 0,
    // 关闭编辑器不撤销服务端写入。晚到的回执不能覆盖新的读取或更晚提交的成功结果。
    async commit(write: () => Promise<T>) {
      const version = ++writes.current
      update(prev => ({ ...prev, pending: prev.pending + 1 }))
      let saved: { data: T; version: number } | undefined
      try {
        saved = { data: await write(), version }
      } finally {
        update(prev => {
          const next = saved && version > (prev.version ?? 0) ? { request, ...saved } : prev
          return { ...next, pending: prev.pending - 1 }
        })
      }
    },
  }
}

export function useKeyedResource<K, T>(load: (key: K) => Promise<T>, key: K | undefined, report?: Options["report"]) {
  const read = useMemo(() => key === undefined ? undefined : () => load(key), [key, load])
  return useResource(read, { report })
}
