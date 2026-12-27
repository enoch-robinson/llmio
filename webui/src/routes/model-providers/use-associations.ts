import { useEffect, useRef, useState } from "react"
import { getModelProviders, getModelProviderStatus, updateModelProviderStatus, type Model, type ModelWithProvider } from "@/lib/api"

type StatusChange = { enabled: boolean; pending: boolean; error?: string }
export type AssociationRow = ModelWithProvider & { statusPending?: boolean; statusError?: string }

const statusKey = (row: ModelWithProvider) => `${row.ModelID}:${row.ID}`

interface Result {
  modelId: number
  revision: number
  rows: ModelWithProvider[]
  error: string | null
}

export function useAssociations(model: Model | undefined, onCount: (id: number, count: number) => void) {
  const modelId = model?.ID
  const modelName = model?.Name
  const [result, setResult] = useState<Result | null>(null)
  const [revisions, setRevisions] = useState<Record<number, number>>({})
  const revision = modelId ? revisions[modelId] ?? 0 : 0
  const [statusRevision, setStatusRevision] = useState(0)
  const [status, setStatus] = useState<Record<number, boolean[]>>({})
  const current = result && result.modelId === modelId && result.revision === revision ? result : null
  const pending = useRef(new Map<string, StatusChange>())
  const [changes, setChanges] = useState(new Map<string, StatusChange>())

  const toggle = async (row: ModelWithProvider, next: boolean) => {
    const key = statusKey(row)
    if (row.ModelID !== modelId || pending.current.has(key)) return
    const previous = row.Status ?? false
    const update = (change: StatusChange) => setChanges(prev => new Map(prev).set(key, change))
    const optimistic = { enabled: next, pending: true }
    pending.current.set(key, optimistic)
    update(optimistic)
    try {
      const updated = await updateModelProviderStatus(row.ID, next)
      update({ enabled: updated.Status ?? next, pending: false })
    } catch (error) {
      update({ enabled: previous, pending: false, error: error instanceof Error ? error.message : String(error) })
    } finally {
      pending.current.delete(key)
    }
  }

  useEffect(() => {
    setResult(null)
    setChanges(new Map(pending.current))
    if (!modelId) return
    let active = true
    void getModelProviders(modelId).then(rows => {
      if (!active) return
      setResult({ modelId, revision, rows, error: null })
      onCount(modelId, rows.length)
    }).catch(error => {
      if (!active) return
      setResult({ modelId, revision, rows: [], error: error instanceof Error ? error.message : String(error) })
    })
    return () => { active = false }
  }, [modelId, revision, onCount])

  useEffect(() => {
    setStatus({})
    if (!current || !modelName) return
    let active = true
    void Promise.all(current.rows.map(async row => {
      try {
        const values = await getModelProviderStatus(row.ProviderID, modelName, row.ProviderModel)
        return [row.ID, values] as const
      } catch {
        return [row.ID, []] as const
      }
    })).then(entries => {
      if (active) setStatus(Object.fromEntries(entries))
    })
    return () => { active = false }
  }, [current, modelName, statusRevision])

  const rows: AssociationRow[] = current?.rows.map(row => {
    const change = changes.get(statusKey(row))
    if (!change) return row
    return { ...row, Status: change.enabled, statusPending: change.pending, statusError: change.error }
  }) ?? []

  return {
    rows,
    toggle,
    loading: !current,
    error: current?.error ?? null,
    status,
    revision,
    reload: (id: number) => setRevisions(prev => ({ ...prev, [id]: (prev[id] ?? 0) + 1 })),
    refreshStatus: () => setStatusRevision(n => n + 1),
  }
}
