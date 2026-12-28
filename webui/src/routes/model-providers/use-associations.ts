import { useEffect, useMemo, useRef, useState } from "react"
import { getModelProviders, getModelProviderStatuses, updateModelProviderStatus, type Model, type ModelWithProvider } from "@/lib/api"
import { useKeyedResource } from "@/lib/use-resource"

type StatusChange = { enabled: boolean; pending: boolean; error?: string }
export type AssociationRow = ModelWithProvider & { statusPending?: boolean; statusError?: string }

const statusKey = (row: ModelWithProvider) => `${row.ModelID}:${row.ID}`

const loadAssociations = ({ modelId }: { modelId: number }) => getModelProviders(modelId)

export function useAssociations(model: Model | undefined, onCount: (id: number, count: number) => void) {
  const modelId = model?.ID
  const [revisions, setRevisions] = useState<Record<number, number>>({})
  const revision = modelId ? revisions[modelId] ?? 0 : 0
  const key = useMemo(() => modelId ? { modelId, revision } : undefined, [modelId, revision])
  const { data, loading, error } = useKeyedResource(loadAssociations, key)
  const status = useKeyedResource(getModelProviderStatuses, data?.length ? modelId : undefined)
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
    setChanges(new Map(pending.current))
  }, [key])

  useEffect(() => {
    if (modelId && data) onCount(modelId, data.length)
  }, [modelId, data, onCount])

  const rows: AssociationRow[] = data?.map(row => {
    const change = changes.get(statusKey(row))
    if (!change) return row
    return { ...row, Status: change.enabled, statusPending: change.pending, statusError: change.error }
  }) ?? []

  return {
    rows,
    toggle,
    loading,
    error: error ?? null,
    status,
    revision,
    reload: (id: number) => setRevisions(prev => ({ ...prev, [id]: (prev[id] ?? 0) + 1 })),

  }
}
