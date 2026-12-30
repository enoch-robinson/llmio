import { useEffect, useMemo } from 'react'
import { apiRequest } from './api'
import type { Scope } from './privacy'
import { usePrivacyManagement } from './use-privacy-status'
import { useResource } from './use-resource'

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
  const enabled = usePrivacyManagement() && rows.length > 0
  const key = enabled ? rowsKey(scope, rows) : ''
  const load = useMemo(() => ({
    key,
    refreshKey,
    withSignal: (signal: AbortSignal) => apiRequest<Summary>('/privacy/coverage?scope=' + scope, { signal }),
  }), [scope, key, refreshKey])
  const { data, error, retry: refresh } = useResource(enabled ? load : undefined)

  useEffect(() => {
    if (!enabled) return
    window.addEventListener('focus', refresh)
    window.addEventListener('privacy-published', refresh)
    return () => {
      window.removeEventListener('focus', refresh)
      window.removeEventListener('privacy-published', refresh)
    }
  }, [enabled, refresh])

  return (id: number) => ({
    coverage: data ? data.items[id] ?? null : undefined,
    failed: error !== undefined,
    version: data?.version,
    refresh,
  })
}
