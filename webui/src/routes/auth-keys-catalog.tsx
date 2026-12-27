import { useEffect, useReducer, useState } from "react"

type Result<K, T> = { id: K } & (
  | { data: T; error?: never }
  | { error: string; data?: never }
)

export function useCatalog<K, T>(load: (id: K) => Promise<T>, id: K | undefined, report?: (error: unknown) => void) {
  const [result, setResult] = useState<Result<K, T>>()
  const [revision, retry] = useReducer(n => n + 1, 0)
  useEffect(() => {
    setResult(undefined)
    if (id === undefined) return
    let active = true
    void load(id).then(data => {
      if (active) setResult({ id, data })
    }).catch(error => {
      if (!active) return
      report?.(error)
      setResult({ id, error: error instanceof Error ? error.message : String(error) })
    })
    return () => { active = false }
  }, [id, load, report, revision])
  const current = result?.id === id ? result : undefined
  return { data: current?.data, error: current?.error, loading: !current, retry }
}
