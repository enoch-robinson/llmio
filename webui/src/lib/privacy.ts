export type Endpoint = {
  provider_id: number
  protocol: string
  base_url: string
  domain: string
  proxy_hash?: string
}
export type Route = { id: number; provider_id: number; provider: string; model: string; backup: boolean; enabled: boolean }
export const routeLabel = (r: Route, backup: string) => `${r.model} → ${r.provider}${r.backup ? ' · ' + backup : ''}`
export const isConditional = (p: Policy) => !!(p.bind.provider_ids?.length || p.bind.association_ids?.length)
export type Rule = { kind: string; word?: string; pattern?: string }
export const actions = ['mask', 'block', 'warn', 'trusted_only'] as const
export type Action = { action: (typeof actions)[number]; domains?: string[] }
export type FieldException = { id: string; kind: string; path: string; value: string }
export type Policy = {
  allow?: Record<string, string[]>
  tool_fields?: unknown[]
  field_allow?: FieldException[]
  name: string
  mode: 'off' | 'observe' | 'enforce'
  bind: { auth_key_ids?: number[]; models?: string[]; provider_ids?: number[]; association_ids?: number[] }
  secrets: boolean
  unlabeled_credentials?: boolean
  hex_credential_fields?: string[]
  personal: boolean
  infrastructure?: boolean
  no_restore?: boolean
  ner?: string
  ocr?: boolean
  rules?: Rule[]
  actions?: Record<string, Action>
  association_ids?: number[]
  threshold?: number
  domains?: string[]
  route_to?: string
  retention?: string
}
export type Config = { policies: Policy[]; destinations: Endpoint[] | null; retention_days: number }
export type Snapshot = {
  routes: Route[]
  config: Config
  version: number
  history: {
    policies: number
    destinations: number
    rollback?: number
    version: number
    created_at: string
  }[]
  destinations: Endpoint[]
}
export type Health = { ner: boolean; ocr: boolean; enabled: boolean; detector_socket: boolean; audit_lost: number }
export type Preview = {
  policies?: string[]
  restricted?: boolean
  action: Action['action'] | 'off' | 'observe' | 'pass' | 'unavailable' | 'select_route'
  masked?: string
  counts?: Record<string, number>
  eligible?: number[]
  partial?: boolean
  route_to?: string
}
export type PrivacyEvent = {
  enforced: boolean
  warned: number
  missing: number
  inspect_us: number
  trace: string
  model: string
  outcome: string
  key_id: number
  provider_id?: number
  association_id?: number
  domain: string
  protocol: string
  counts: string
  attempts: number
  created_at: string
  masked: number
  restored: number
  partial: boolean
  version: number
}

export type Scope =
  { kind: 'auth_key_ids' | 'provider_ids' | 'models'; id: number; name: string }

export function scopedPolicies(snapshot: Snapshot, scope: Scope) {
  const { kind, name, id } = scope
  const value = kind === 'models' ? name : id
  const direct: Policy[] = []
  const related: Policy[] = []
  const routes = snapshot.routes.filter(r =>
    kind === 'models' ? r.model === name : kind === 'provider_ids' ? r.provider_id === id : true)
  for (const p of snapshot.config.policies) {
    const b = p.bind
    const values: (string | number)[] = b[kind] ?? []
    if (values.length && !values.includes(value)) continue
    if (values.length === 1 && Object.values(b).filter(v => v?.length).length === 1) {
      direct.push(p)
      continue
    }
    if (p.mode === 'off') continue
    if (kind !== 'auth_key_ids' && (isConditional(p) || (kind === 'provider_ids' && b.models?.length))) {
      if (!routes.some(r =>
        (!b.models?.length || b.models.includes(r.model)) &&
        (!b.provider_ids?.length || b.provider_ids.includes(r.provider_id)) &&
        (!b.association_ids?.length || b.association_ids.includes(r.id)))) continue
    }
    related.push(p)
  }
  const prefix = `${kind.replace(/s$/, '')}-${id}`
  let next = prefix
  for (let i = 2; snapshot.config.policies.some(p => p.name === next); i++) next = `${prefix}-${i}`
  const draft: Policy = {
    name: next, mode: 'off', bind: { [kind]: [value] }, secrets: true, personal: true,
  }
  return { direct, related, draft, routes }
}
