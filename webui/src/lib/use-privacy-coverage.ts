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

// One projection per list, shared by mobile cards and desktop rows.
export function usePrivacyCoverage(scope: Scope['kind'], rows: { ID: number }[]) {
  const [revision, setRevision] = useState(0)
  const [result, setResult] = useState<Summary>()
  const [failed, setFailed] = useState(false)
  const enabled = rows.length > 0
  const routeState = scope === 'association_ids' ? rows.map(r => r.ID + ':' + ('Status' in r && r.Status)).join() : ''
  const keyRows = scope === 'auth_key_ids' ? rows : undefined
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
  }, [enabled, scope, revision, keyRows, routeState])
  return (id: number) => ({
    coverage: result ? result.items[id] ?? null : undefined,
    failed,
    version: result?.version,
    refresh: () => setRevision(v => v + 1),
  })
}
