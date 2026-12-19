import { AuditOptions, OriginalCopyChoice } from '@/components/privacy-audit'
import { PrivacyButton } from '@/components/privacy-button'
import { PageContainer, PageHeader, PageContent } from "@/components/page"
import type { AuditStats } from '@/components/privacy-analysis'
import { Link, useBeforeUnload, useBlocker } from 'react-router-dom'
import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import {
  ArrowUpRight, Braces, ClipboardList, FileCheck, History, ListFilter, LockKeyhole, Plus, Route as RouteIcon,
  ScanSearch, ShieldCheck, SlidersHorizontal, TextSearch, Trash2,
} from 'lucide-react'
import {
  Choice, DomainPicker, PolicyControls, Help, ModeField, PrivacyConfirm, PrivacySection, RefreshButton,
  type RefreshResult,
} from '@/components/privacy-controls'
import { Badge } from '@/components/ui/badge'
import { toast } from 'sonner'
import { apiRequest } from '@/lib/api'
import { copyMarkedAudits } from '@/lib/privacy-audit-copy'
import { PrivacyPicker } from '@/components/privacy-picker'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsList, TabsContent, TabsTrigger } from '@/components/ui/tabs'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import Loading from '@/components/loading'
import { Inspector } from '@/components/privacy-inspector'
import {
  auditRetention, detectsKind, parsedKinds, privacyPublishOptions, removedGapLimits, validDomain,
  actions, inspectionTime, invalidDomains, registeredDomains, isConditional, isGlobal, nextPolicyName, presets, routeLabel, visibleAuditIssues, type Action, type Config, type Endpoint, type FieldException,
  type Health, type Policy, type PrivacyEvent as Event, type Route, type Snapshot, type VersionLimits,
} from '@/lib/privacy'

const RouteCoverage = lazy(() => import('@/components/privacy-analysis').then(m => ({ default: m.RouteCoverage })))
const PrivacyAnalysis = lazy(() => import('@/components/privacy-analysis'))
const list = (v: string) =>
  v
    .split(/[,，]/)
    .map((x) => x.trim())
    .filter(Boolean)
const label = 'grid gap-1.5 text-sm font-medium min-w-0'
const muted = 'text-xs leading-relaxed text-muted-foreground'
const columns = 'grid gap-4 sm:grid-cols-2'

// A link identifies an array position in one version only. Reload by name.
function selectPolicyIndex(policies: Policy[], currentName: string | undefined, search: string, version: number) {
  const params = new URLSearchParams(search)
  const named = currentName === undefined ? -1 : policies.findIndex(policy => policy.name === currentName)
  if (currentName !== undefined) return named
  if (!params.has('index') && !params.has('version')) return 0
  const raw = params.get('index') ?? ''
  if (params.getAll('index').length !== 1 || params.getAll('version').length !== 1 ||
    params.get('version') !== String(version) || !/^(0|[1-9]\d*)$/.test(raw)) return -1
  return policies[Number(raw)] ? Number(raw) : -1
}

function FieldExceptions({
  entries,
  kindLabel,
  update,
}: {
  entries: FieldException[]
  kindLabel: (kind: string) => string
  update: (next: FieldException[]) => void
}) {
  const { t } = useTranslation('privacy')
  const [kind, setKind] = useState('EMAIL')
  const [path, setPath] = useState('')
  const [value, setValue] = useState('')
  return (
    <PrivacySection icon={FileCheck} title={t('exceptions')} count={entries.length}>
      <p className={muted}>{t('exceptionsHint')}</p>
      {entries.map((item) => (
        <div className="flex items-center gap-2 text-sm" key={item.id}>
          <code className="min-w-0 flex-1 break-all">
            {kindLabel(item.kind)} · {item.path}
          </code>
          <Button
            variant="ghost"
            size="sm"
            aria-label={`${t('remove')} ${kindLabel(item.kind)} ${item.path}`}
            onClick={() => update(entries.filter((x) => x.id !== item.id))}
          >
            {t('remove')}
          </Button>
        </div>
      ))}
      <div className={columns}>
        <label className={label}>
          {t('kind')}
          <Input value={kind} onChange={(e) => setKind(e.target.value)} />
        </label>
        <label className={label}>
          {t('path')}
          <Input value={path} placeholder="/messages/0/content" onChange={(e) => setPath(e.target.value)} />
        </label>
        <label className={label}>
          {t('exactValue')}
          <Input
            autoComplete="off"
            spellCheck={false}
            value={value}
            onChange={(e) => setValue(e.target.value)}
          />
        </label>
        <Button
          variant="outline"
          className="self-end"
          disabled={!kind.trim() || !path.startsWith('/') || path.includes('*') || !value || value === '••••'}
          onClick={() => {
            const id = 'field_' + crypto.getRandomValues(new Uint32Array(3)).join('_')
            update([...entries, { id, kind: kind.trim(), path, value }])
            setPath('')
            setValue('')
          }}
        >
          <Plus />
          {t('addException')}
        </Button>
      </div>
    </PrivacySection>
  )
}
function RouteBindings({ policy, routes, destinations, change }: {
  policy: Policy
  routes: Route[]
  destinations: Endpoint[]
  change: (v: Partial<Policy>) => void
}) {
  const { t } = useTranslation('privacy')
  const { bind } = policy
  const providers = new Map(routes.map((r) => [r.provider_id, r.provider]))
  for (const d of destinations) {
    if (d.provider_id && !providers.has(d.provider_id)) providers.set(d.provider_id, d.base_url)
  }
  const links = new Map(routes.map((r) => [r.id, routeLabel(r, t('backup'))]))
  const field = (key: 'provider_ids' | 'association_ids', title: string, options: Map<number, string>) => {
    const ids = bind[key] ?? []
    const choices = new Map(Array.from(options, ([id, name]) => [String(id), '#' + id + ' · ' + name]))
    const missing = ids.filter(id => !options.has(id))
    return (
      <div className="grid min-w-0 content-start gap-1">
        <PrivacyPicker label={title} empty={key === 'provider_ids' ? t('allProviders') : t('allLinks')}
          options={choices} values={ids.map(String)}
          change={values => change({ bind: { ...bind, [key]: values.map(Number) } })} />
        {!!missing.length && <p role="alert" className="text-xs text-destructive">{missing.join(', ')} · {t('missingRoute')}</p>}
      </div>
    )
  }
  const mismatch = bind.provider_ids?.length && routes.some((r) =>
    bind.association_ids?.includes(r.id) && !bind.provider_ids?.includes(r.provider_id))
  return (
    <fieldset className="grid min-w-0 gap-2">
      <legend className="mb-2 text-sm font-medium">{t('routeBinding')}</legend>
      <div className={columns}>
        {field('provider_ids', t('bindProvider'), providers)}
        {field('association_ids', t('bindLink'), links)}
      </div>
      {!!mismatch && <p role="alert" className="text-sm text-destructive">{t('mismatch')}</p>}
      {isConditional(policy) && policy.route_to && (
        <p role="alert" className="text-sm text-destructive">{t('routeConflict')}</p>
      )}
    </fieldset>
  )
}

function focusSection(id: 'privacy-trusted' | 'privacy-audit') {
  const trigger = document.getElementById(id)
  if (!trigger) return
  if (trigger.dataset.state === 'closed') trigger.click()
  trigger.focus()
  requestAnimationFrame(() => {
    if (document.activeElement === trigger && trigger.dataset.state === 'open') {
      trigger.scrollIntoView?.({ block: 'center' })
    }
  })
}

const onRegister = () => focusSection('privacy-trusted')
const onAudit = () => focusSection('privacy-audit')

function PolicyEditor({
  audit,
  routes,
  domains,
  destinations,
  policy: p,
  change,
  worker,
}: {
  audit: Config['audit']
  policy: Policy
  change: (v: Partial<Policy>) => void
  worker: boolean
  routes: Route[]
  domains: Map<string, string>
  destinations: Endpoint[]
}) {
  const { t } = useTranslation('privacy')
  const rules = p.rules ?? []
  const [word, setWord] = useState('')
  const [kind, setKind] = useState('TERM')
  const [method, setMethod] = useState<'word' | 'pattern'>('word')
  const setAction = (k: string, a: Action) => change({ actions: { ...p.actions, [k]: a } })
  function kindLabel(code: string) {
    const name = t(`category.${code}`, { defaultValue: code })
    return name === code ? code : `${name} (${code})`
  }
  return (
    <Card className="gap-4 py-5">
      <CardHeader className="px-4">
        <CardTitle className="flex items-center gap-2"><ListFilter className="size-4 text-muted-foreground" />{t('scope')}<Help label={t('scopeHelp')}>{t('bindingHint')}</Help></CardTitle>
      </CardHeader>
      <CardContent className="grid min-w-0 grid-cols-1 gap-4 px-4">
        <div className={columns}>
          <label className={label}>
            {t('name')}
            <Input value={p.name} onChange={(e) => change({ name: e.target.value })} />
          </label>
          <ModeField mode={p.mode} change={mode => change({ mode })} />
        </div>
        {p.mode !== 'enforce' && <p className={muted}>{t(p.mode === 'off' ? 'offHint' : 'observeHint')}</p>}
        <div className={columns}>
          <PrivacyPicker label={t('keyName')} empty={t('allKeys')} source="keys" custom="id"
            values={p.bind.auth_key_ids?.map(String) ?? []}
            change={ids => change({ bind: { ...p.bind, auth_key_ids: ids.map(Number) } })} />
          <PrivacyPicker label={t('model')} empty={t('allModels')} source="models" custom="name"
            values={p.bind.models ?? []} change={models => change({ bind: { ...p.bind, models } })} />
        </div>
        <RouteBindings policy={p} routes={routes} destinations={destinations} change={change} />
        <PrivacySection icon={RouteIcon} title={t('limits')} defaultOpen={!!p.route_to && isConditional(p)}
          count={[p.association_ids?.length, p.route_to].filter(Boolean).length}>
          <div className={columns}>
            <PrivacyPicker label={t('association')} empty={t('unrestricted')}
              options={new Map(routes.map(r => [String(r.id), '#' + r.id + ' · ' + routeLabel(r, t('backup'))]))}
              values={p.association_ids?.map(String) ?? []}
              change={ids => change({ association_ids: ids.map(Number) })} />
            <PrivacyPicker label={t('route')} empty={t('noRedirect')} source="models" custom="name" single
              disabled={isConditional(p) && !p.route_to}
              values={p.route_to ? [p.route_to] : []} change={([route_to]) => change({ route_to })} />
          </div>
        </PrivacySection>
        <PolicyControls expert policy={p} change={change} domains={domains} audit={audit} onRegister={onRegister} onAudit={onAudit}>
            <label className="flex items-center justify-between gap-4 text-sm">
              {t('unlabeled_credentials')}
              <Switch checked={!!p.unlabeled_credentials} onCheckedChange={on => change({ unlabeled_credentials: on })} />
            </label>
            <label className={label}>
              {t('hexFields')}
              <Input
                defaultValue={p.hex_credential_fields?.join(', ')}
                placeholder="handoff, relay_ticket"
                spellCheck={false}
                onChange={(e) => change({ hex_credential_fields: list(e.target.value) })}
              />
              <span className={muted}>{t('hexFieldsHint')}</span>
            </label>
          <PrivacySection icon={TextSearch} title={t('rule')} count={rules.length}>
            {rules.map((r, i) => (
              <div key={i} className="flex items-center gap-2 text-sm">
                <code className="min-w-0 flex-1 break-all">
                  {r.kind} · {r.word ?? r.pattern}
                </code>
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => change({ rules: rules.filter((_, n) => n !== i) })}
                >
                  {t('remove')}
                </Button>
              </div>
            ))}
            <div className={columns}>
              <Input aria-label={t('kind')} value={kind} onChange={(e) => setKind(e.target.value)} />
              <Choice label={t('rule')} value={method} options={[['word', t('word')], ['pattern', t('pattern')]]}
                onChange={v => setMethod(v as 'word' | 'pattern')} />
              <Input
                aria-label={t(method)}
                autoComplete="off"
                value={word}
                onChange={(e) => setWord(e.target.value)}
              />
              <Button
                variant="outline"
                disabled={!word || !kind}
                onClick={() => {
                  change({ rules: [...rules, { kind, [method]: word }] })
                  setWord('')
                }}
              >
                <Plus />
                {t('newRule')}
              </Button>
            </div>
          </PrivacySection>
        </PolicyControls>
        <div className="grid min-w-0 grid-cols-1 gap-2">
          <PrivacySection icon={ScanSearch} title={t('advancedDetection')} count={Number(!!p.ocr)}>
            <label className="flex items-center justify-between gap-4 text-sm">
              {t('ocr')}
              <Switch checked={!!p.ocr} onCheckedChange={on => change({ ocr: on })} />
            </label>
          </PrivacySection>
          {!worker && p.ocr && <p className={muted}>{t('worker')}</p>}
          <FieldExceptions entries={p.field_allow ?? []} kindLabel={kindLabel} update={(next) => change({ field_allow: next })} />
          <PrivacySection icon={SlidersHorizontal} title={t('actions')} count={Object.keys(p.actions ?? {}).length}>
            <div className="grid gap-2">
              <p className={muted}>{t('actionsHint')}</p>
              {[...new Set([...parsedKinds.keys(), ...Object.keys(p.actions ?? {})])].map((k) => {
                const a = p.actions?.[k] ?? { action: 'mask' }
                const title = kindLabel(k)
                return (
                  <div key={k} className="grid grid-cols-2 items-center gap-2">
                    <span className="break-all text-xs"><code>{title}</code>
                      {!detectsKind(p, k) && <span className="ml-2 text-status-warning-ink">{t('inactiveAction')}</span>}
                    </span>
                    <Choice label={title} value={a.action} options={actions.map(action => [action, t(action)])}
                      onChange={action => setAction(k, { action: action as Action['action'] })} />
                    {a.action === 'trusted_only' && (
                      <div className="col-span-2">
                        <DomainPicker mode="trusted_only" domains={domains} onRegister={onRegister}
                          values={a.domains ?? []} change={domains => setAction(k, { ...a, domains })} />
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          </PrivacySection>
        </div>
      </CardContent>
    </Card>
  )
}

type AuditSelection = { days: string; field: string; filter: string; slow: boolean; partial?: boolean; feedback?: boolean; until?: string }
const outcomeCodes = ['ok', 'failed', 'privacy_blocked', 'privacy_invalid', 'privacy_uninspectable',
  'privacy_limit', 'privacy_unavailable', 'privacy_restore_failed', 'stream_failed'] as const
function Activity({ lost, overview, routes, version, selection, select, openAudit, reloading }: {
  reloading?: boolean
  lost: number; overview?: boolean; routes: Route[]; version?: number; selection: AuditSelection; select: (s: AuditSelection) => void; openAudit: (s: AuditSelection) => void
}) {
  const { t } = useTranslation('privacy')
  const [clearing, setClearing] = useState(false)
  const filters: [string, string][] = [
    ['trace', 'Trace ID'], ['key_id', t('key')], ['provider_id', t('providerId')], ['association_id', t('linkId')],
    ['model', t('model')], ['domain', t('domain')], ['protocol', t('protocol')], ['outcome', t('result')],
  ]
  const { days, field, filter, slow, until } = selection
  const [input, setInput] = useState(filter)
  const [cursors, setCursors] = useState<string[]>([])
  const [rows, setRows] = useState<Event[]>()
  const outcomes = new Map<string, string>(outcomeCodes.map(code => [code, t(`outcomes.${code}`)] as const))
  for (const code of [field === 'outcome' ? filter : '', ...(rows ?? []).map(row => row.outcome)]) {
    if (code && !outcomes.has(code)) outcomes.set(code, code)
  }
  const [result, setResult] = useState<{ query: string; data: AuditStats }>()
  const [failed, setFailed] = useState(false)
  const [revision, setRevision] = useState(0)
  const [refreshResult, setRefreshResult] = useState<RefreshResult>('idle')
  const manualRefreshRef = useRef(false)
  const params = new URLSearchParams({ days })
  if (filter) params.set(field, filter)
  if (selection.feedback) params.set('feedback', '1')
  if (selection.partial) params.set('partial', '1')
  if (slow) params.set('slow', '1')
  if (until) params.set('until', until)
  const query = params.toString()
  const stats = result?.query === query ? result.data : undefined
  const refreshing = !stats && !failed
  const lostLogs = (stats?.log_queue_drops ?? 0) + (stats?.log_write_failures ?? 0)
  function refresh() {
    manualRefreshRef.current = true
    setRefreshResult('idle')
    select({ ...selection, until: undefined })
    setRevision(n => n + 1)
  }
  function drill(field: string, filter: string, slow = false) {
    openAudit({ days, field, filter, slow, until: stats?.until })
  }
  useEffect(() => {
    if (field === 'outcome' || input.trim() === filter) return
    const timer = setTimeout(() => select({ ...selection, filter: input.trim() }), 300)
    return () => clearTimeout(timer)
  }, [field, input, filter, select, selection])
  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    setResult(undefined)
    setCursors([])
    setFailed(false)
    apiRequest<AuditStats>('/privacy/stats?' + query + (overview ? '&group=model' : ''), { signal })
      .then(data => {
        if (signal.aborted) return
        setResult({ query, data })
        if (manualRefreshRef.current) {
          manualRefreshRef.current = false
          setRefreshResult('success')
        }
      })
      .catch(() => {
        if (signal.aborted) return
        setFailed(true)
        if (manualRefreshRef.current) {
          manualRefreshRef.current = false
          setRefreshResult('error')
        }
      })
    return () => controller.abort()
  }, [query, overview, revision])
  function auditReason(row: Event) {
    const issues = visibleAuditIssues(row.issues)
    const issue = issues.find(i => i.decision === 'reject') ?? issues[0]
    return issue && t(`reason.${issue.reason}`)
  }
  const cursor = cursors.at(-1)
  const [selected, setSelected] = useState<string[]>([])
  const [includeOriginals, setIncludeOriginals] = useState(false)
  const copying = useRef<AbortController | null>(null)
  const [notice, setNotice] = useState<Awaited<ReturnType<typeof copyMarkedAudits>> | 'copyBusy' | 'copyFailed'>()
  const selectable = selection.feedback && !!rows?.length && input.trim() === filter
  // The list omits original_count and original_until. Only selected, unexpired
  // details could have originals; the copy helper revalidates each trace.
  const possibleUntil = Math.max(0, ...(rows ?? []).filter(r => selected.includes(r.trace) && r.original_count !== 0)
    .map(r => Math.min(Date.parse(r.details_until ?? ''), r.original_until ? Date.parse(r.original_until) : Infinity) || 0))
  useEffect(() => {
    setSelected([])
    setIncludeOriginals(false)
    setNotice(undefined)
    return () => {
      copying.current?.abort()
      copying.current = null
    }
  }, [query, field, input, cursor, revision, reloading])
  async function copySelected() {
    if (!selectable || !selected.length || copying.current) return
    const controller = new AbortController()
    copying.current = controller
    setIncludeOriginals(false)
    setNotice('copyBusy')
    try {
      const result = await copyMarkedAudits(selected, t('agentPrompt'), controller.signal, includeOriginals && possibleUntil > Date.now())
      if (!controller.signal.aborted) setNotice(result)
    } catch {
      if (!controller.signal.aborted) {
        controller.abort()
        setNotice('copyFailed')
      }
    } finally {
      if (copying.current === controller) copying.current = null
    }
  }
  useEffect(() => {
    setRows(undefined)
    if (overview || !stats?.checked) return
    const controller = new AbortController()
    const { signal } = controller
    setFailed(false)
    const page = new URLSearchParams(query)
    page.set('until', stats.until)
    if (cursor) page.set('before', cursor)
    apiRequest<Event[]>('/privacy/events?' + page, { signal })
      .then(data => { if (!signal.aborted) setRows(data) })
      .catch(() => { if (!signal.aborted) setFailed(true) })
    return () => controller.abort()
  }, [cursor, stats, overview, query])
  async function clear() {
    try {
      await apiRequest('/privacy/events', { method: 'DELETE' })
      void refresh()
    } catch {
      toast.error(t('error'))
    }
  }
  return (
    <Card>
      <CardHeader className="flex flex-wrap items-center justify-between gap-3">
        <CardTitle>{t(overview ? 'overview' : 'events')}</CardTitle>
        <div className="flex flex-wrap items-center gap-2">
          <Choice className="max-w-40" label={t('time')} value={days} onChange={days => select({ ...selection, days, until: undefined })}
            options={[7, 30].map(n => [String(n), t('period', { days: n })])} />
          <RefreshButton
            loading={refreshing}
            result={refreshResult}
            label={t('reload')}
            loadingLabel={t('reloading')}
            successLabel={t('reloaded')}
            errorLabel={t('reloadFailed')}
            onClick={refresh}
          />
          {!overview && <><PrivacyConfirm open={clearing} action={t('clear')} description={t('clearConfirm')}
            cancel={() => setClearing(false)} confirm={clear} />
          <Button variant="ghost" onClick={() => setClearing(true)}>
            <Trash2 />
            {t('clear')}
          </Button></>}
        </div>
      </CardHeader>
      <CardContent className="grid min-w-0 grid-cols-1 gap-4 [&>[data-slot=table-container]]:overflow-x-auto">
        {!overview && <>
        <div className={columns}>
          <Choice label={t('filter')} value={field} options={filters}
            onChange={v => { setInput(''); select({ ...selection, field: v, filter: '' }) }} />
          {field === 'outcome' ? <Choice label={t('result')} value={filter ? `code:${filter}` : 'all'}
            options={[['all', t('allOutcomes')], ...Array.from(outcomes, ([code, name]): [string, string] => [`code:${code}`, name])]}
            onChange={value => {
              const code = value === 'all' ? '' : value.slice('code:'.length)
              setInput(code)
              select({ ...selection, filter: code })
            }} /> : <Input
            className="max-w-sm"
            value={input}
            aria-label={t('filter')}
            placeholder={filters.find(([id]) => id === field)?.[1]}
            onChange={(e) => setInput(e.target.value)}
          />}
        </div>

          <Button variant={selection.feedback ? 'secondary' : 'outline'} className="w-fit border dark:border-input"
            aria-pressed={!!selection.feedback} onClick={() => select({ ...selection, feedback: !selection.feedback, until: undefined })}>
            {t('feedbackOnly')}
          </Button>
          {selection.partial && <Button variant="outline" className="w-fit" onClick={() => select({ ...selection, partial: false })}>{t('partial')} ×</Button>}
          {slow && <Button variant="outline" className="w-fit" onClick={() => select({ ...selection, slow: false })}>{t('showSlow')} ×</Button>}
        </>}
        {failed && <p role="alert" className="text-destructive">{t('error')}</p>}
        {!failed && !stats && <Loading />}
        {stats?.checked === 0 && <p className={muted}>{t('empty')}</p>}
        <dl className="flex flex-wrap gap-x-8 gap-y-3 border-y py-4">
          {(['checked', 'sensitive', 'masked', 'blocked', 'uninspectable', 'partial', 'restored', 'lost'] as const).map((k) => (
            <div key={k}>
              <dt className={muted}>{t(k)}</dt>
              <dd className="text-xl tabular-nums">
                {overview && (k === 'blocked' || k === 'uninspectable' || k === 'partial') && stats ? (
                  <button type="button" className="cursor-pointer underline decoration-muted-foreground/50 underline-offset-4 hover:text-primary"
                    aria-label={t('showEvents', { label: t(k) })}
                    onClick={() => k === 'partial'
                      ? openAudit({ days, field: 'trace', filter: '', partial: true, slow: false, until: stats.until })
                      : drill('outcome', 'privacy_' + k)}>
                    {stats[k] ?? '—'}
                  </button>
                ) : k === 'lost' ? (stats?.audit_lost ?? lost) : (stats?.[k] ?? '—')}
                {k === 'sensitive' && !!stats?.checked && <span className={muted}> · {(100 * stats.sensitive / stats.checked).toFixed(1)}%</span>}
              </dd>
            </div>
          ))}
        </dl>
        {stats && stats.inspect_samples > 0 && (
          <div className="flex flex-wrap gap-x-5 gap-y-1 text-sm tabular-nums">
            <span className={muted}>{t('recentLatency', { count: stats.inspect_samples })}</span>
            {([50, 95, 99] as const).map((q) => (
              <span key={q}>
                P{q} · {inspectionTime(stats[`inspect_p${q}_us`])}
              </span>
            ))}
          </div>
        )}
        {lostLogs > 0 && (
          <p role="alert" className="text-sm text-destructive">
            {t('billingLost', { count: lostLogs })}
          </p>
        )}
        {overview ? <Suspense fallback={<Loading />}>
          {stats && stats.checked > 0 && <PrivacyAnalysis stats={stats} days={days} key={stats.until} drill={drill} />}
          <RouteCoverage routes={routes} drill={drill} refreshKey={`${version ?? ''}:${revision}`} />
        </Suspense> : stats && stats.checked > 0 && <>
        {selectable && (
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            {possibleUntil > 0 && <OriginalCopyChoice until={possibleUntil} checked={includeOriginals}
              disabled={notice === 'copyBusy'} change={setIncludeOriginals} />}
            <Button size="sm" variant="outline" className="h-auto min-h-8 max-w-full whitespace-normal py-1"
              disabled={!selected.length || notice === 'copyBusy'} onClick={copySelected}>
              {t('copyMarkedAudits', { n: selected.length })}
            </Button>
            <span className={muted}>{t('copyMarkedLimit')}</span>
            {notice && <span role="status" className={muted}>{t(notice)}</span>}
          </div>
        )}
        <Table>
          <TableHeader>
            <TableRow>
              {(
                [
                  'time',
                  'model',
                  'key',
                  'domain',
                  'kind',
                  'masked',
                  'restored',
                  'attempts',
                  'missing',
                  'elapsed',
                  'result',
                ] as const
              ).map((k) => (
                <TableHead key={k}>{t(k)}</TableHead>
              ))}
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows?.map((r) => (
              <TableRow key={r.trace}>
                <TableCell>
                  {selectable && (
                    <Checkbox aria-label={t('selectMarkedAudit', { trace: r.trace })} className="mr-2 align-middle"
                      checked={selected.includes(r.trace)}
                      disabled={notice === 'copyBusy' || (selected.length >= 10 && !selected.includes(r.trace))}
                      onCheckedChange={checked => {
                        setIncludeOriginals(false)
                        setNotice(undefined)
                        setSelected(current => checked ? [...current, r.trace] : current.filter(trace => trace !== r.trace))
                      }} />
                  )}
                  {new Date(r.created_at).toLocaleString()}
                  <Link className="block font-mono text-xs underline" to={'/logs?traceId=' + encodeURIComponent(r.trace)}>{r.trace}</Link>
                </TableCell>
                <TableCell>
                  {r.model || '—'} · {r.protocol}
                  {r.association_id && (
                    <div className="text-xs text-muted-foreground">
                      {t('providerId')} {r.provider_id} · {t('linkId')} {r.association_id}
                    </div>
                  )}
                </TableCell>
                <TableCell>{r.key_id || '—'}</TableCell>
                <TableCell>{r.domain || '—'}</TableCell>
                <TableCell>
                  <PrivacyButton target={{ kind: 'trace', name: r.trace }} />
                  {Object.entries(JSON.parse(r.counts || '{}') || {})
                    .map(([k, v]) => `${k} × ${v}`)
                    .join(', ') || '—'}
                </TableCell>
                <TableCell>{r.masked}</TableCell>
                <TableCell>{r.restored}</TableCell>
                <TableCell>{r.attempts}</TableCell>
                <TableCell>{r.missing}</TableCell>
                <TableCell>{inspectionTime(r.inspect_us)}</TableCell>
                <TableCell>
                  {outcomes.get(r.outcome) ?? r.outcome} {auditReason(r)} {r.partial && t('partial')} · v{r.version}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
        {!rows && !failed && <Loading />}
        <div className="flex items-center justify-end gap-3">
          <Button variant="outline" size="sm" disabled={!cursors.length} onClick={() => setCursors(c => c.slice(0, -1))}>{t('previous')}</Button>
          <span className={muted}>{cursors.length + 1} / {Math.ceil(stats.checked / 100)}</span>
          <Button variant="outline" size="sm" disabled={!rows?.length || (cursors.length + 1) * 100 >= stats.checked}
            onClick={() => setCursors(c => [...c, rows!.at(-1)!.trace])}>{t('next')}</Button>
        </div>
        </>}
      </CardContent>
    </Card>
  )
}

function Advanced({ config, apply, text, setText }: { config: Config; apply: (c: Config) => void; text?: string; setText: (value?: string) => void }) {
  const { t } = useTranslation('privacy')
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<'invalid' | 'invalidPolicy' | 'validationFailed'>()
  const validation = useRef<AbortController | null>(null)
  useEffect(() => () => validation.current?.abort(), [])
  async function validate() {
    setBusy(true)
    const controller = new AbortController()
    validation.current = controller
    let parsed: unknown
    try {
      parsed = JSON.parse(text!)
    } catch {
      setFailure('invalid')
      setBusy(false)
      return
    }
    try {
      const { config: validated } = await apiRequest<{ config: Config }>('/privacy/validate', {
        signal: controller.signal,
        method: 'POST',
        body: JSON.stringify({ config: parsed }),
      })
      if (controller.signal.aborted) return
      apply(validated)
      setText(undefined)
    } catch (error) {
      if (!controller.signal.aborted) setFailure(error instanceof Error && /\b400\b/.test(error.message) ? 'invalidPolicy' : 'validationFailed')
    } finally {
      setBusy(false)
    }
  }
  return (
    <PrivacySection icon={Braces} title={t('advanced')} defaultOpen={text !== undefined}>
      <p className={muted}>{t('json')}</p>
      <Textarea
        aria-label={t('advanced')}
        spellCheck={false}
        className="mb-3 min-h-72 font-mono text-xs"
        disabled={busy}
        value={text ?? JSON.stringify(config, null, 2)}
        onChange={(e) => { setFailure(undefined); setText(e.target.value) }}
      />
      {failure && <p role="alert" className="text-sm text-destructive">{t(failure)}</p>}
      <Button disabled={!text || busy} variant="secondary" onClick={validate}>
        {t('apply')}
      </Button>
      {text !== undefined && <Button variant="ghost" disabled={busy} onClick={() => { setFailure(undefined); setText() }}>{t('resetJson')}</Button>}
    </PrivacySection>
  )
}

function RollbackImpact({ published, target, pending }: { published: Snapshot; target: VersionLimits; pending: boolean }) {
  const { t } = useTranslation('privacy')
  const before = auditRetention(published.config)
  const after = auditRetention(target)
  const levels = { counts: t('auditCounts'), details: t('auditDetails'), context: t('auditContext'), original: t('auditOriginal') }
  const days = (n: number) => n ? t('durationDays', { n }) : '—'
  const hours = (n: number) => n ? t('durationHours', { n }) : '—'
  const relaxed = removedGapLimits(published.config, target)
  const unrestricted = target.policies.filter(p => p.mode === 'enforce' && p.allow_unchecked?.length &&
    !p.domains?.length && !p.unchecked_domains?.length).map(p => p.name)
  return (
    <span className="grid gap-3 text-start">
      <span>{t('confirm')}</span>
      <span className="grid gap-1 rounded-md bg-muted p-3">
        <strong className="text-foreground">v{published.version} → v{target.version}</strong>
        <span>{t('settings')} · {published.config.policies.length} → {target.policies.length}</span>
        <span>{t('trusted')} · {published.config.destinations?.length ?? 0} → {target.destinations?.length ?? 0}</span>
        <strong className="mt-1 text-foreground">{t('rollbackAudit')}</strong>
        {before && after ? <>
          <span>{t('auditLevel')} · {levels[before.level]} → {levels[after.level]}</span>
          <span>{t('days')} · {days(before.retention)} → {days(after.retention)}</span>
          {!!(before.days || after.days) && <span>{t('detailDays')} · {days(before.days)} → {days(after.days)}</span>}
          {!!(before.hours || after.hours) && <span>{t('originalHoursLabel')} · {hours(before.hours)} → {hours(after.hours)}</span>}
        </> : <span className="text-status-warning-ink">{t('rollbackUnknown')}</span>}
      </span>
      {after?.level === 'original' && <span className="text-status-warning-ink">
        {before?.level !== 'original' && <strong className="block">{t('rollbackOriginal')}</strong>}
        {t('originalHint')}
      </span>}
      {!!relaxed.length && <span className="text-status-warning-ink">{t('uncheckedRisk', { names: relaxed.join(', ') })}</span>}
      {!!unrestricted.length && <span className="text-status-warning-ink">{t('rollbackUnchecked', { names: unrestricted.join(', ') })}</span>}
      {pending && <strong className="text-destructive">{t('discardPending')}</strong>}
    </span>
  )
}

export default function PrivacyPage() {
  const [tab, setTab] = useState('settings')
  const [selection, setSelection] = useState<AuditSelection>({ days: '7', field: 'trace', filter: '', slow: false })
  const openAudit = useCallback((next: AuditSelection) => { setSelection(next); setTab('events') }, [])
  const { t } = useTranslation('privacy')
  const [restore, setRestore] = useState<VersionLimits>()
  const [limitsFailed, setLimitsFailed] = useState(false)
  const [snapshot, setSnapshot] = useState<Snapshot>()
  const [health, setHealth] = useState<Health>()
  const [config, setConfig] = useState<Config>()
  const [index, setIndex] = useState(0)
  // Track the published identity through draft renames and deletions, never in the payload.
  const [originalNames, setOriginalNames] = useState<string[]>([])
  const [globalIndex, setGlobalIndex] = useState(0)
  const [view, setView] = useState<'baseline' | 'objects' | 'expert'>(() => {
    const params = new URLSearchParams(window.location.search)
    return params.has('index') || params.has('version') ? 'expert' : 'baseline'
  })
  const [generation, setGeneration] = useState(0)
  const [failed, setFailed] = useState(false)
  const [busy, setBusy] = useState(false)
  const [reloading, setReloading] = useState(false)
  const [reloadResult, setReloadResult] = useState<RefreshResult>('idle')
  const [jsonDraft, setJsonDraft] = useState<string>()
  const [confirmReload, setConfirmReload] = useState(false)
  const [confirmPublish, setConfirmPublish] = useState(false)
  const [conflict, setConflict] = useState(false)
  const dirty = !!snapshot && !!config && JSON.stringify(snapshot.config) !== JSON.stringify(config)
  const pending = dirty || jsonDraft !== undefined
  const blocker = useBlocker(pending)
  useBeforeUnload(useCallback(event => {
    if (pending) {
      event.preventDefault()
      event.returnValue = true
    }
  }, [pending]))
  const hasSnapshotRef = useRef(false)
  const publishedName = originalNames[index] ?? ''
  const load = useCallback(async (manual = false, preferredName?: string) => {
    if (manual) {
      setReloading(true)
      setReloadResult('idle')
    }
    try {
      const [s, h] = await Promise.all([
        apiRequest<Snapshot>('/privacy/policies'),
        apiRequest<Health>('/privacy/health'),
      ])
      hasSnapshotRef.current = true
      setHealth(h)
      setSnapshot(s)
      setConfig(s.config)
      setOriginalNames(s.config.policies.map(p => p.name))
      setRestore(undefined)
      setLimitsFailed(false)
      setJsonDraft(undefined)
      setConflict(false)
      setIndex(selectPolicyIndex(s.config.policies, preferredName, window.location.search, s.version))
      setGeneration((n) => n + 1)
      setFailed(false)
      if (manual) setReloadResult('success')
    } catch {
      if (manual && hasSnapshotRef.current) {
        setReloadResult('error')
        toast.error(t('error'))
      } else {
        setFailed(true)
      }
    } finally {
      if (manual) setReloading(false)
    }
  }, [t])
  useEffect(() => {
    if (!hasSnapshotRef.current) void load()
  }, [load])
  const loaded = !!snapshot
  useEffect(() => {
    if (!loaded) return
    const section = window.location.hash.slice(1)
    if (section === 'privacy-trusted' || section === 'privacy-audit') focusSection(section)
  }, [loaded])
  async function checkRollback(version: number) {
    if (busy || reloading || conflict || restore) return
    setBusy(true)
    setLimitsFailed(false)
    try {
      const limits = await apiRequest<VersionLimits>(`/privacy/policies/${version}/limits`)
      if (limits.version !== version || !Array.isArray(limits.policies) || !Array.isArray(limits.destinations)) {
        setLimitsFailed(true)
        return
      }
      setRestore(limits)
    } catch {
      setLimitsFailed(true)
    } finally {
      setBusy(false)
    }
  }
  async function publish(rollback?: number) {
    if (!snapshot || !config || busy || conflict || reloading) return
    setBusy(true)
    try {
      await apiRequest('/privacy/policies/current', privacyPublishOptions(snapshot, rollback !== undefined ? { rollback } : { config }))
      toast.success(t('saved'))
      await load(false, rollback ? publishedName : config?.policies[index]?.name)
    } catch (error) {
      if (error instanceof Error && /\b409\b/.test(error.message)) setConflict(true)
      else toast.error(t(error instanceof Error && /\b400\b/.test(error.message) ? 'invalidPolicy' : 'error'))
    } finally {
      setBusy(false)
    }
  }
  if (failed)
    return (
      <div role="alert" className="grid justify-items-start gap-4 p-6">
        {t('loadError')}
        <Button variant="outline" onClick={() => void (snapshot ? load(false, publishedName) : load(false))}>
          {t('reload')}
        </Button>
      </div>
    )
  if (!snapshot || !config || !health) return <Loading />
  const changed = config.policies.filter(policy => !snapshot.config.policies.some(previous =>
    previous.name === policy.name && JSON.stringify(previous) === JSON.stringify(policy)))
    .map(policy => `${policy.name} (${t(policy.mode)})`)
  for (const previous of snapshot.config.policies) {
    if (!config.policies.some(p => p.name === previous.name)) changed.push(`${t('remove')}: ${previous.name}`)
  }
  if (JSON.stringify(config.audit) !== JSON.stringify(snapshot.config.audit) ||
    config.retention_days !== snapshot.config.retention_days) changed.push(t('events'))
  if (JSON.stringify(config.destinations) !== JSON.stringify(snapshot.config.destinations)) changed.push(t('trusted'))
  if (!changed.length) changed.push(t('settings'))
  const p = config.policies[index]
  const domains = registeredDomains(config, snapshot.destinations)
  const badLabel = config.destinations?.find(d => !validDomain(d.domain))
  const enablingOriginal = config.audit?.level === 'original' && snapshot.config.audit?.level !== 'original'
  const retention = enablingOriginal ? auditRetention(config) : undefined
  const invalid = config.policies.filter(policy => invalidDomains(policy, domains))
  const relaxed = removedGapLimits(snapshot.config, config)
  const globals = config.policies.flatMap((policy, i) => isGlobal(policy) ? [i] : [])
  const baseIndex = globals.includes(globalIndex) ? globalIndex : globals.at(0)
  const base: Policy = baseIndex === undefined ? {
    name: nextPolicyName(config, 'default'), mode: 'off', bind: {}, ...presets.recommended,
  } : config.policies[baseIndex]
  const updateBase = (patch: Partial<Policy>) => {
    const policies = config.policies.slice()
    const i = baseIndex ?? policies.length
    policies[i] = { ...base, ...patch }
    setGlobalIndex(i)
    setConfig({ ...config, policies })
  }
  function selectDraft(c: Config, names = c.policies.map(p => p.name)) {
    setConfig(c)
    setOriginalNames(names)
    setIndex(0)
    setGeneration((n) => n + 1)
  }
  function addPolicy() {
    setIndex(config!.policies.length)
    setConfig({
      ...config!,
      policies: [
        ...config!.policies,
        {
          name: nextPolicyName(config!, `policy-${config!.policies.length + 1}`),
          mode: 'off',
          bind: {},
          ...presets.recommended,
        },
      ],
    })
  }
  return (
    <PageContainer>
      <PrivacyConfirm open={blocker.state === 'blocked'} action={t('leaveDraft')} description={t('discardDraft')}
        cancel={() => blocker.reset?.()} confirm={() => blocker.proceed?.()} />
      <PrivacyConfirm open={confirmReload} action={t('reload')} description={t('discardDraft')}
        cancel={() => setConfirmReload(false)} confirm={() => { setConfirmReload(false); void load(true, publishedName) }} />
      <PrivacyConfirm open={confirmPublish} action={t('publish')}
        description={<span className="grid gap-2 text-start">
          <span>{t('publishChanges', { version: snapshot.version, changes: changed.join(' · ') })}</span>
          {!!relaxed.length && <span className="text-status-warning-ink">{t('uncheckedRisk', { names: relaxed.join(', ') })}</span>}
          {enablingOriginal && <span className="text-status-warning-ink">
            {retention && <strong className="block">{t('originalHoursLabel')} · {t('durationHours', { n: retention.hours })}</strong>}
            {t('originalHint')}
          </span>}
        </span>}
        cancel={() => setConfirmPublish(false)} confirm={() => { setConfirmPublish(false); void publish() }} />
      <PageHeader title={<>{t('title')} <Badge variant="secondary">v{snapshot.version}</Badge></>}>
        <div className="flex items-center gap-2">
          <RefreshButton
            loading={reloading}
            result={reloadResult}
            disabled={busy}
            label={t('reload')}
            loadingLabel={t('reloading')}
            successLabel={t('reloaded')}
            errorLabel={t('reloadFailed')}
            onClick={() => pending ? setConfirmReload(true) : void load(true, publishedName)}
          />
          <Button disabled={busy || reloading || conflict || !!badLabel || !!invalid.length || !dirty || jsonDraft !== undefined} onClick={() => setConfirmPublish(true)}>
            <ShieldCheck />
            {t('publish')}
          </Button>
        </div>
      </PageHeader>
      <PageContent>
        {conflict && <div role="alert" className="mb-3 flex flex-wrap items-center gap-2 rounded-md border border-status-warning p-3 text-sm">
          <span>{t('conflict')}</span>
          <Button variant="outline" disabled={busy || reloading} onClick={() => pending ? setConfirmReload(true) : void load(true, publishedName)}>{t('reloadLatest')}</Button>
        </div>}
        {!!invalid.length && <p role="alert" className="mb-3 break-all text-sm text-destructive">{t('invalidDomains')} · {invalid.map(p => p.name).join(', ')}</p>}
        {badLabel && <div role="alert" className="mb-3 flex flex-wrap items-center gap-2 text-sm text-destructive">
          <Button variant="link" className="h-auto p-0" disabled={busy || reloading || jsonDraft !== undefined}
            onClick={() => {
              if (tab === 'settings') onRegister()
              else {
                setTab('settings')
                requestAnimationFrame(onRegister)
              }
            }}>{t('domain')} #{badLabel.provider_id}</Button>
          <span id="privacy-domain-format">{t('domainFormat')}</span>
        </div>}
        {pending && <div role="status" className="mb-3 flex flex-wrap items-center gap-2 rounded-md bg-muted px-3 py-2 text-sm">
          <Badge variant="outline">{t('unsaved')}</Badge>
          {jsonDraft !== undefined ? <Button variant="link" className="h-auto whitespace-normal p-0" onClick={() => { setTab('settings'); setView('expert') }}>{t('applyJsonFirst')}</Button>
            : <span className="min-w-0 break-words">{changed.join(' · ')}</span>}
        </div>}
        <Tabs inert={busy || reloading} value={tab} onValueChange={v => { setTab(v); setSelection(s => ({ ...s, until: undefined, filter: '', slow: false, partial: false, feedback: false })) }} className="min-w-0">
          <TabsList className="h-auto max-w-full flex-wrap [&_svg]:max-sm:hidden">
            {(['settings', 'overview', 'events', 'history'] as const).map((k) => (
              <TabsTrigger key={k} value={k}>
                {k === 'settings' ? <SlidersHorizontal /> : k === 'overview' ? <ScanSearch /> : k === 'events' ? <ClipboardList /> : <History />}
                {t(k)}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent
            value="settings"
            className="grid min-w-0 grid-cols-1 items-start gap-5 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]"
          >
            <section className="grid min-w-0 grid-cols-1 gap-4">
              <Tabs value={view} onValueChange={v => setView(v as typeof view)}>
                <TabsList className="grid h-auto w-full grid-cols-3">
                  {(['baseline', 'objects', 'expert'] as const).map(k => (
                    <TabsTrigger className="min-w-0 whitespace-normal text-xs sm:text-sm" key={k} value={k}>{t(k)}</TabsTrigger>
                  ))}
                </TabsList>
                <TabsContent value="baseline" className="mt-2">
                  <Card inert={jsonDraft !== undefined} className="gap-4 py-5">
                    <CardHeader className="px-4">
                      <p className={muted}>{t('baselineHint')}</p>
                    </CardHeader>
                    <CardContent className="grid min-w-0 grid-cols-1 gap-4 px-4">
                      {globals.length > 1 && (
                        <Choice label={t('settings')} value={String(baseIndex)}
                          options={globals.map(i => [String(i), config.policies[i].name + ' · ' + t(config.policies[i].mode)])}
                          onChange={v => setGlobalIndex(Number(v))} />
                      )}
                      <ModeField inspector="privacy-preview" disabled={busy || (baseIndex === undefined && config.policies.length >= 64)} mode={base.mode} change={mode => updateBase({ mode })} />
                      {baseIndex === undefined && config.policies.length >= 64 && <p role="alert">{t('policyLimit')}</p>}
                      {base.mode === 'observe' && <p className={muted}>{t('scopedObserveHint')}</p>}
                      {base.mode === 'off' && <p className={muted}>{t('offHint')}</p>}
                      <PolicyControls key={`${generation}-${baseIndex}`} policy={base} change={updateBase}
                        domains={domains} audit={config.audit} onRegister={onRegister} onAudit={onAudit} />
                      {baseIndex !== undefined && (
                        <Button variant="outline" onClick={() => { setIndex(baseIndex); setView('expert') }}>
                          <SlidersHorizontal />{t('advancedSettings')} · <span className="truncate">{base.name}</span>
                        </Button>
                      )}
                    </CardContent>
                  </Card>
                </TabsContent>
                <TabsContent value="objects" className="mt-2 grid gap-2">
                  <p className={muted}>{t('objectsHint')}</p>
                  {([['keyName', '/auth-keys'], ['model', '/models'], ['bindProvider', '/providers'], ['bindLink', '/models']] as const).map(([key, url]) => (
                    <Button key={key} asChild variant="outline" className="h-auto justify-between py-3">
                      <Link to={url} target={config === snapshot.config ? undefined : "_blank"} rel="noopener noreferrer">{t(key)}{key === 'bindLink' && <span className={muted}>{t('chooseModel')}</span>}<ArrowUpRight /></Link>
                    </Button>
                  ))}
                </TabsContent>
                <TabsContent value="expert" className="mt-2 grid min-w-0 grid-cols-1 gap-4">
                  <div inert={jsonDraft !== undefined} className="grid min-w-0 grid-cols-1 gap-4">
                  {index < 0 && <p role="alert" className="text-sm text-status-warning-ink">{t('expiredLink')}</p>}
                  <div className="flex flex-wrap gap-2">
                    <Choice className="min-w-32 flex-1" label={t('settings')} value={index < 0 ? '' : String(index)}
                      options={config.policies.map((p, i) => [String(i), p.name + ' · ' + t(p.mode)])}
                      onChange={v => setIndex(Number(v))} />
                    <Button variant="outline" disabled={config.policies.length >= 64} onClick={addPolicy}>
                      <Plus />
                      {t('add')}
                    </Button>
                    <Button
                      variant="ghost"
                      aria-label={t('remove')}
                      disabled={!p || config.policies.length < 2}
                      onClick={() =>
                        selectDraft({ ...config, policies: config.policies.filter((_, i) => i !== index) },
                          originalNames.filter((_, i) => i !== index))
                      }
                    >
                      <Trash2 />
                    </Button>
                  </div>
                  {p && <PolicyEditor
                    key={`${generation}-${index}`}
                    routes={snapshot.routes}
                    destinations={snapshot.destinations}
                    domains={domains}
                    audit={config.audit}
                    policy={p}
                    worker={health.ocr}
                    change={(patch) =>
                      setConfig((c) => ({
                        ...c!,
                        policies: c!.policies.map((v, i) => (i === index ? { ...v, ...patch } : v)),
                      }))
                    }
                  />}
                  </div>
                  <Advanced text={jsonDraft} setText={setJsonDraft} key={generation} config={config} apply={selectDraft} />
                </TabsContent>
              </Tabs>
            </section>
            <aside className="grid min-w-0 grid-cols-1 gap-4">
              <section id="privacy-preview" tabIndex={-1} aria-label={t('preview')} hidden={jsonDraft !== undefined}
                inert={jsonDraft !== undefined} className="min-w-0 rounded-lg focus-visible:outline-ring">
                <Inspector config={config} routes={snapshot.routes} />
              </section>
              <div inert={jsonDraft !== undefined} className="grid min-w-0 grid-cols-1 gap-3">
                <PrivacySection id="privacy-trusted" icon={LockKeyhole} title={t('trusted')} count={domains.size}>
                  <p className={muted}>{t('trustHint')}</p>
                  {!!snapshot.destinations.length && !badLabel && <p id="privacy-domain-format" className={muted}>{t('domainFormat')}</p>}
                  {!snapshot.destinations.length && <p className={muted}>{t('noTargets')}</p>}
                  {config.destinations
                    ?.filter(
                      (d) =>
                        !snapshot.destinations.some(
                          (s) =>
                            s.provider_id === d.provider_id &&
                            s.protocol === d.protocol &&
                            s.proxy_hash === d.proxy_hash &&
                            s.base_url === d.base_url,
                        ),
                    )
                    .map((d) => (
                      <div key={d.provider_id} className="text-sm text-destructive">
                        #{d.provider_id} · {t('stale')}
                        <Button
                          variant="ghost"
                          onClick={() =>
                            setConfig({
                              ...config,
                              destinations: config.destinations!.filter((v) => v.provider_id !== d.provider_id),
                            })
                          }
                        >
                          {t('remove')}
                        </Button>
                      </div>
                    ))}
                  {snapshot.destinations.map((d) => {
                    const saved = config.destinations?.find((v) => v.provider_id === d.provider_id)
                    const current =
                      saved?.base_url === d.base_url &&
                      saved?.protocol === d.protocol &&
                      saved?.proxy_hash === d.proxy_hash
                    return (
                      <label key={d.provider_id} className={label}>
                        <span className="break-all">
                          #{d.provider_id} · {d.protocol} · {d.base_url}
                        </span>
                        <Input
                          aria-label={t('domain') + ' #' + d.provider_id}
                          placeholder={t('domainExample')}
                          aria-describedby="privacy-domain-format"
                          aria-invalid={current && !validDomain(saved?.domain ?? '')}
                          value={current ? (saved?.domain ?? '') : ''}
                          onChange={(e) => {
                            const rest = (config.destinations ?? []).filter(
                              (v) => v.provider_id !== d.provider_id,
                            )
                            if (e.target.value) rest.push({ ...d, domain: e.target.value })
                            setConfig({ ...config, destinations: rest })
                          }}
                        />
                      </label>
                    )
                  })}
                </PrivacySection>
                <PrivacySection id="privacy-audit" icon={ClipboardList} title={t('auditSettings')}>
                  <AuditOptions config={config} change={setConfig} />
                  <label className={label}>
                    {t('days')}
                    <Input
                      type="number"
                      min={1}
                      max={365}
                      value={config.retention_days}
                      onChange={(e) => setConfig({ ...config, retention_days: Number(e.target.value) })}
                    />
                  </label>
                </PrivacySection>
              </div>
            </aside>
          </TabsContent>
          <TabsContent value="overview" className="min-w-0">
            <Activity overview routes={snapshot.routes} version={snapshot.version} selection={selection} select={setSelection} openAudit={openAudit} lost={health.audit_lost} />
          </TabsContent>
          <TabsContent value="events" className="min-w-0">
            <Activity reloading={reloading} routes={snapshot.routes} selection={selection} select={setSelection} openAudit={openAudit} lost={health.audit_lost} />
          </TabsContent>
          <TabsContent value="history">
            <Card>
              <CardContent className="divide-y">
                {limitsFailed && <p role="alert" className="py-3 text-sm text-destructive">{t('limitsFailed')}</p>}
                <PrivacyConfirm open={!!restore} action={t('rollbackPublish', { version: restore?.version })}
                  description={restore && <RollbackImpact published={snapshot} target={restore} pending={pending} />}
                  cancel={() => setRestore(undefined)} confirm={() => { if (restore) void publish(restore.version) }} />
                {snapshot.history.length === 0 && <p className={muted}>{t('empty')}</p>}
                {snapshot.history.map((h) => (
                  <div
                    className="flex flex-wrap items-center justify-between gap-3 py-3 text-sm"
                    key={h.version}
                  >
                    <span>
                      v{h.version} · {new Date(h.created_at).toLocaleString()} · {t('settings')} {h.policies} ·{' '}
                      {t('trusted')} {h.destinations} {h.rollback && `↩ v${h.rollback}`}
                    </span>
                    <Button
                      variant="outline"
                      disabled={busy || reloading || conflict || h.version === snapshot.version}
                      onClick={() => void checkRollback(h.version)}
                    >
                      {t('rollback')}
                    </Button>
                  </div>
                ))}
              </CardContent>
            </Card>
          </TabsContent>
        </Tabs>
      </PageContent>
    </PageContainer>
  )
}
