export type Endpoint = {
  provider_id: number
  protocol: string
  base_url: string
  domain: string
  proxy_hash?: string
}
export function inspectionTime(us?: number | null) {
  if (us == null) return '—'
  if (us < 1000) return us + ' µs'
  return us < 1_000_000 ? (us / 1000).toFixed(2) + ' ms' : (us / 1_000_000).toFixed(2) + ' s'
}
export type Route = { id: number; provider_id: number; provider: string; model: string; backup: boolean; enabled: boolean }
export const routeLabel = (r: Route, backup: string) => `${r.model} → ${r.provider}${r.backup ? ' · ' + backup : ''}`
export const isConditional = (p: Policy) => !!(p.bind.provider_ids?.length || p.bind.association_ids?.length)
export type Rule = { kind: string; word?: string; pattern?: string }
export const actions = ['mask', 'block', 'warn', 'trusted_only'] as const
export type Action = { action: (typeof actions)[number]; domains?: string[] }
export type FieldException = { id: string; kind: string; path: string; value: string }
export const uncheckedKinds = ['image', 'attachment', 'reference', 'encrypted', 'arguments'] as const
type UncheckedKind = typeof uncheckedKinds[number]
export type InspectionIssue = {
  reason: UncheckedKind | 'unknown_data' | 'image_decode' | 'immutable' | 'table'
  path: string
  decision: 'partial' | 'reject' | 'observe'
  policy?: string
  stage: 'input' | 'recheck'
}
export function visibleAuditIssues(issues?: InspectionIssue[]) {
  return issues?.filter(issue => issue.reason !== 'image' || issue.decision !== 'observe') ?? []
}
export type Policy = {
  allow_unchecked?: UncheckedKind[]
  unchecked_domains?: string[]
  credential_scope?: 'focused' | 'expanded'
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
  omit_names?: boolean
  omit_addresses?: boolean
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
export type AuditSettings = {
  level?: 'counts' | 'details' | 'context' | 'original'
  original_hours?: number
  days?: number
  limit?: number
  context?: number
  separate?: boolean
}
export type Config = { audit?: AuditSettings; policies: Policy[]; destinations: Endpoint[] | null; retention_days: number }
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
type PreviewAction = Action['action'] | 'observe' | 'exempt'
export type Preview = {
  changes?: { path: string; kind: string; origin: 'parsed' | 'copy' | 'image'; count: number }[]
  changes_omitted?: number
  decisions?: { kind: string; action: PreviewAction | 'display_only' | 'mixed'; sources?: { policy: string; action: PreviewAction }[] }[]
  issues?: InspectionIssue[]
  replacements?: number
  error_code?: string
  http_status?: number
  restore_allowed?: boolean
  sanitized_log_allowed?: boolean
  policies?: string[]
  restricted?: boolean
  action: Action['action'] | 'off' | 'enforce' | 'observe' | 'pass' | 'unavailable' | 'select_route'
  masked?: string
  counts?: Record<string, number>
  eligible?: number[]
  partial?: boolean
  route_to?: string
}
export type PrivacyEvent = {
  false_positives?: number[]
  profile?: {
    credentials_ns: number
    personal_ns: number
    other_ns: number
    eligible: number
    reused: number
    reused_bytes: number
    local: number
  }
  issues?: InspectionIssue[]
  original_until?: string
  original_count?: number
  details_until?: string
  details?: {
    kind: string
    role?: string
    score?: number
    evidence?: string[]
    field_index?: number
    detector_version?: string
    match_basis?: string
    context_type?: string
    rule: string
    policy: string
    action: Action['action'] | 'observe'
    path: string
    offset: number
    value: number
    preview: string
    count: number
    context?: string
  }[]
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
  { kind: 'auth_key_ids' | 'provider_ids' | 'association_ids' | 'models'; id: number; name: string }

export function scopedPolicies(snapshot: Snapshot, scope: Scope) {
  const { kind, name, id } = scope
  const value = kind === 'models' ? name : id
  const direct: Policy[] = []
  const related: Policy[] = []
  const routes = snapshot.routes.filter(r =>
    kind === 'models' ? r.model === name : kind === 'provider_ids' ? r.provider_id === id : kind === 'association_ids' ? r.id === id : true)
  for (const p of snapshot.config.policies) {
    const b = p.bind
    const values: (string | number)[] = b[kind] ?? []
    if (values.length && !values.includes(value)) continue
    if (values.length === 1 && Object.values(b).filter(v => v?.length).length === 1) {
      direct.push(p)
      continue
    }
    if (p.mode === 'off') continue
    if (kind !== 'auth_key_ids' && (isConditional(p) || (kind !== 'models' && b.models?.length))) {
      if (!routes.some(r =>
        (!b.models?.length || b.models.includes(r.model)) &&
        (!b.provider_ids?.length || b.provider_ids.includes(r.provider_id)) &&
        (!b.association_ids?.length || b.association_ids.includes(r.id)))) continue
    }
    related.push(p)
  }
  const prefix = `${kind.replace(/s$/, '')}-${id}`
  const next = nextPolicyName(snapshot.config, prefix)
  const draft: Policy = {
    name: next, mode: 'off', bind: { [kind]: [value] }, ...presets.recommended,
  }
  return { direct, related, draft, routes }
}

export const isGlobal = (policy: Policy) => !Object.values(policy.bind).some(values => values?.length)

export const optionalPersonal = {
  names: { field: 'omit_names', kind: 'PERSON' },
  addresses: { field: 'omit_addresses', kind: 'ADDRESS' },
} as const

export function includesPersonal(policy: Policy, key: keyof typeof optionalPersonal) {
  const { field, kind } = optionalPersonal[key]
  return (policy.personal || policy.ner === 'optional' || policy.ner === 'required') &&
    (!policy[field] || !!policy.actions?.[kind]?.action)
}

const basic = {
  secrets: true, credential_scope: 'expanded', personal: false, omit_names: true, omit_addresses: true,
  infrastructure: false, no_restore: false, retention: 'metadata',
} as const
const extended = { ...basic, personal: true, omit_names: false, omit_addresses: false }
export const presets = {
  recommended: { ...basic, credential_scope: 'focused' },
  basic,
  standard: { ...basic, personal: true },
  extended,
  developer: { ...basic, infrastructure: true },
  strict: { ...extended, infrastructure: true, no_restore: true },
} satisfies Record<string, Partial<Policy>>

export function presetOf(policy: Policy) {
  return Object.entries(presets).find(([, preset]) =>
    preset.secrets === policy.secrets && preset.personal === policy.personal &&
    (!preset.personal || (preset.omit_names === !!policy.omit_names && preset.omit_addresses === !!policy.omit_addresses)) &&
    preset.infrastructure === !!policy.infrastructure && preset.no_restore === !!policy.no_restore &&
    preset.credential_scope === (policy.credential_scope || 'expanded') &&
    policy.retention !== 'sanitized')?.[0] ?? 'customPreset'
}

export function registeredDomains(config: Config, endpoints: Endpoint[]) {
  return new Map((config.destinations ?? []).filter(d =>
    /^[A-Za-z][A-Za-z0-9_-]{0,47}$/.test(d.domain) && endpoints.some(e =>
      e.provider_id === d.provider_id && e.protocol === d.protocol &&
      e.proxy_hash === d.proxy_hash && e.base_url === d.base_url))
    .map(d => [d.domain, d.domain]))
}

export function invalidDomains(policy: Policy, domains: Map<string, string>) {
  const missing = (values?: string[]) => values?.some(v => !domains.has(v))
  return missing(policy.domains) || missing(policy.unchecked_domains) ||
    Object.values(policy.actions ?? {}).some(a => a.action === 'trusted_only' && (!a.domains?.length || missing(a.domains)))
}

export function privacyPublishOptions(snapshot: Snapshot, payload: { config: Config } | { rollback: number }) {
  // Older gateways reject unknown fields. Signal support based on the version
  // being replaced, including when the draft removes its last restriction.
  const restricted = snapshot.config.policies.some(p => p.unchecked_domains?.length)
  return {
    method: 'PUT',
    headers: { 'If-Match': `"${snapshot.version}"` },
    body: JSON.stringify(restricted ? { ...payload, supports_unchecked_domains: true } : payload),
  }
}

export function removedGapLimits(before: Config, after: Config) {
  const removed = before.policies.filter(p => p.unchecked_domains?.length &&
    !after.policies.some(next => next.name === p.name && next.unchecked_domains?.length))
  // A JSON edit may rename and reorder rules at once. Include new names when
  // an old restricted policy disappears, rather than relying on array indices.
  const renamed = removed.some(p => !after.policies.some(next => next.name === p.name))
  return after.policies.filter(p => p.allow_unchecked?.length && !p.unchecked_domains?.length &&
    (removed.some(old => old.name === p.name) || (renamed && !before.policies.some(old => old.name === p.name))))
    .map(p => p.name)
}

export function nextPolicyName(config: Config, prefix: string) {
  const names = new Set(config.policies.map(p => p.name))
  let name = prefix
  for (let i = 2; names.has(name); i++) name = `${prefix}-${i}`
  return name
}

// Batch edits always append one shared rule. An empty binding would be global.
export function batchDraft(config: Config, kind: Scope['kind'], values: string[], preset: keyof typeof presets) {
  const unique = [...new Set(values)]
  if (!unique.length || unique.some(v => !v.trim()) || config.policies.length >= 64) return
  if (kind !== 'models' && unique.some(v => !/^[1-9]\d*$/.test(v) || !Number.isSafeInteger(Number(v)))) return
  const policy: Policy = {
    name: nextPolicyName(config, `batch-${kind}`), mode: 'enforce',
    bind: { [kind]: kind === 'models' ? unique : unique.map(Number) },
    ...presets[preset],
  }
  return { ...config, policies: [...config.policies, policy] }
}

/** Read the optional Radix switch from the submitting form, outside the resource payload. */
export function withPrivacyChoice<T>(submit: (values: T, configure: boolean) => void | Promise<void>) {
  return (values: T, event?: { target: unknown }) => {
    const form = event?.target
    const toggle = form instanceof HTMLFormElement ? form.elements.namedItem('configurePrivacy') : null
    return submit(values, toggle instanceof HTMLInputElement && toggle.checked)
  }
}
