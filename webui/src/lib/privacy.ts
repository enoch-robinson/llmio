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
export const auditLevels = { counts: 'auditCounts', details: 'auditDetails', context: 'auditContext', original: 'auditOriginal' } as const
export type AuditSettings = {
  level?: keyof typeof auditLevels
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
  const draft = newPolicy(snapshot.config, prefix, { [kind]: [value] })
  return { direct, related, draft, routes }
}

export const isGlobal = (policy: Policy) => !Object.values(policy.bind).some(values => values?.length)

// Request parsers in privacy/parsed.go dispatch each kind to one detector.
export const parsedKinds = new Map<string, 'secrets' | 'personal' | 'infrastructure'>([
  ['API_KEY', 'secrets'], ['SECRET', 'secrets'], ['PRIVATE_KEY', 'secrets'], ['TOKEN', 'secrets'],
  ['PASSWORD', 'secrets'], ['DB_PASSWORD', 'secrets'], ['EMAIL', 'personal'], ['PHONE', 'personal'],
  ['CARD', 'personal'], ['ID', 'personal'], ['INFRA', 'infrastructure'],
])

export function detectsKind(policy: Partial<Policy>, kind: string) {
  const detector = parsedKinds.get(kind)
  return !!detector && !!policy[detector]
}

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

export const validDomain = (domain: string) => /^[A-Za-z][A-Za-z0-9_-]{0,47}$/.test(domain)

export function sameEndpoint(a: Endpoint, b: Endpoint) {
  return a.provider_id === b.provider_id && a.protocol === b.protocol &&
    a.proxy_hash === b.proxy_hash && a.base_url === b.base_url
}

export function registeredDomains(config: Config, endpoints: Endpoint[]) {
  return new Map((config.destinations ?? []).filter(d => validDomain(d.domain) && endpoints.some(e => sameEndpoint(e, d)))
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

type LimitPolicy = Pick<Policy, 'name' | 'mode' | 'bind' | 'domains' | 'unchecked_domains' |
  'allow_unchecked' | 'association_ids' | 'actions'> & Partial<Pick<Policy, 'secrets' | 'personal' | 'infrastructure'>>
type Limits = { policies: LimitPolicy[]; destinations: Pick<Endpoint, 'provider_id' | 'domain'>[] | null }
export type VersionLimits = Limits & {
  version: number
  retention_days?: number
  audit?: { level?: AuditSettings['level'] | ''; days?: number; original_hours?: number }
}

// The current config omits zero values. New revision summaries include them
// explicitly so an incomplete response cannot be mistaken for counts-only.
export function auditRetention(config: Config | VersionLimits) {
  const { audit, retention_days: retention } = config
  if (!retention || !Number.isInteger(retention) || retention < 1 || retention > 365) return
  if ('version' in config && (typeof audit?.level !== 'string' ||
    !Number.isInteger(audit.days) || !Number.isInteger(audit.original_hours))) return
  const level = audit?.level || 'counts'
  const detailDays = audit?.days ?? 0
  const originalHours = audit?.original_hours ?? 0
  if (!Object.keys(auditLevels).includes(level) ||
    detailDays < 0 || detailDays > 365 || originalHours < 0 || originalHours > 168) return
  const days = level === 'counts' ? 0 : Math.min(retention, detailDays || 7)
  const hours = level === 'original' ? Math.min(days * 24, originalHours || 24) : 0
  return { level, retention, days, hours }
}

const bindingKeys = ['models', 'auth_key_ids', 'provider_ids', 'association_ids'] as const

function covers(policy: LimitPolicy, old: LimitPolicy) {
  return bindingKeys.every(k => {
    const bound: (number | string)[] = policy.bind?.[k] ?? []
    const previous = old.bind?.[k]
    return !bound.length || (previous?.length && previous.every(value => bound.includes(value)))
  })
}

export function removedGapLimits(before: Config, after: Config | VersionLimits) {
  const added = after.policies.filter(p => !before.policies.some(old => old.name === p.name))
  const missing = before.policies.filter(p => !after.policies.some(next => next.name === p.name))
  const newDomains = new Set(after.destinations?.filter(d => !before.destinations?.some(old =>
    old.provider_id === d.provider_id && old.domain === d.domain)).map(d => d.domain))
  return before.policies.flatMap(old => {
    if (old.mode !== 'enforce') return []
    const next = after.policies.find(p => p.name === old.name) ??
      (missing.length === 1 && added.length === 1 && covers(added[0], old) && covers(old, added[0]) ? added[0] : undefined)
    const changedScope = !next || next.mode !== 'enforce' ||
      !covers(next, old) || !covers(old, next) ||
      (old.association_ids?.length ?? 0) !== (next.association_ids?.length ?? 0) ||
      old.association_ids?.some(id => !next.association_ids?.includes(id))
    const relaxed = (domains?: string[], replacement?: string[]) => !!domains?.length &&
      (changedScope || !replacement?.length || replacement.some(d => !domains.includes(d) || newDomains.has(d)))
    const risk = relaxed(old.domains, next?.domains) ||
      // Warn on an explicit relaxation. If the policy disappears, gaps
      // can still pass unless a covering enforcement rejects them.
      (relaxed(old.unchecked_domains, next?.unchecked_domains) &&
        old.allow_unchecked?.some(k => (next?.mode === 'enforce' && next.allow_unchecked?.includes(k)) ||
          !after.policies.some(p => p.mode === 'enforce' && !p.allow_unchecked?.includes(k) && covers(p, old)))) ||
      Object.entries(old.actions ?? {}).some(([kind, action]) => {
        const replacement = next?.actions?.[kind]
        const enabled = next && detectsKind(next, kind)
        return action.action === 'trusted_only' && detectsKind(old, kind) && relaxed(action.domains,
          enabled && replacement?.action === 'trusted_only' ? replacement.domains : undefined)
      })
    return risk ? [next?.name ?? old.name] : []
  })
}

export function nextPolicyName(config: Config, prefix: string) {
  const names = new Set(config.policies.map(p => p.name))
  let name = prefix
  for (let i = 2; names.has(name); i++) name = `${prefix}-${i}`
  return name
}

export function newPolicy(config: Config, prefix: string, bind: Policy['bind'] = {}): Policy {
  return { name: nextPolicyName(config, prefix), mode: 'off', bind, ...presets.recommended }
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
