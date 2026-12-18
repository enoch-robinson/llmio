import { useEffect, useState } from 'react'
import { apiRequest } from './api'
import type { Scope } from './privacy'

export type Coverage = {
  total: number
  enforce: number
  observe: number
  conditional: number
  direct: boolean
  shared: boolean
}
type Summary = { items: Record<number, Coverage>; version: number }
type CoverageRow = {
  ID: number
  Name?: string
  Status?: boolean | null
  AllowAll?: boolean | null
  Models?: string[] | null
  ProviderID?: number
}

// Only fields that can change a summary belong in this stable key. A new rows
// array with the same entries (e.g. routes.map in RouteCoverage) must not loop.
function rowsKey(scope: Scope['kind'], rows: CoverageRow[]) {
  const entries = rows.map(r => {
    if (scope === 'association_ids') {
      return `${r.ID}:${r.Status ?? ''}:${r.ProviderID ?? ''}:${r.Name ?? ''}`
    }
    if (scope === 'auth_key_ids') {
      return `${r.ID}:${r.AllowAll ?? ''}:${(r.Models ?? []).join('\u0000')}`
    }
    if (scope === 'models') return `${r.ID}:${r.Name ?? ''}`
    return String(r.ID)
  })
  return entries.sort().join('\u0001')
}

// One projection per list, shared by mobile cards and desktop rows.
export function usePrivacyCoverage(scope: Scope['kind'], rows: CoverageRow[], refreshKey: string | number = 0) {
  const [revision, setRevision] = useState(0)
  const [result, setResult] = useState<Summary>()
  const [failed, setFailed] = useState(false)
  const enabled = rows.length > 0
  const key = rowsKey(scope, rows)
  useEffect(() => {
    if (!enabled) return
    const controller = new AbortController()
    const refresh = () => setRevision(v => v + 1)
    window.addEventListener('focus', refresh)
    window.addEventListener('privacy-published', refresh)
    setResult(undefined)
    setFailed(false)
    apiRequest<Summary>('/privacy/coverage?scope=' + scope, { signal: controller.signal })
      .then(data => { if (!controller.signal.aborted) setResult(data) })
      .catch(() => { if (!controller.signal.aborted) setFailed(true) })
    return () => {
      controller.abort()
      window.removeEventListener('focus', refresh)
      window.removeEventListener('privacy-published', refresh)
    }
  }, [enabled, scope, revision, refreshKey, key])
  return (id: number) => ({
    coverage: result ? result.items[id] ?? null : undefined,
    failed,
    version: result?.version,
    refresh: () => setRevision(v => v + 1),
  })
}
