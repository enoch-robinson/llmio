import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { FlaskConical, Layers, Route as RouteIcon, ScanSearch } from 'lucide-react'
import { toast } from 'sonner'
import { apiRequest } from '@/lib/api'
import { Button } from '@/components/ui/button'
import { PrivacyPicker } from './privacy-picker'
import { Textarea } from '@/components/ui/textarea'
import { ToggleGroup, ToggleGroupItem } from './ui/toggle-group'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import type { Config, Preview, Route, Scope } from '@/lib/privacy'
import { Choice, Help, InspectionIssues, PrivacySection } from './privacy-controls'
import { Badge } from './ui/badge'

const label = 'grid gap-1.5 text-sm font-medium min-w-0'
const muted = 'text-xs leading-relaxed text-muted-foreground'
const examples = {
  development: JSON.stringify({
    token: 'if',
    seed: 'test',
    password: 'DemoOnly-7qR9',
    note: 'diff gift latest test',
    copy: 'DemoOnly-7qR9',
  }, null, 2),
  contact: '姓名：张三。地址：示例路12号。邮箱：alice@example.org',
  email: 'Contact alice@example.org',
  picture: JSON.stringify({ messages: [{ role: 'user', content: [
    { type: 'text', text: 'Contact alice@example.org' },
    { type: 'image_url', image_url: { url: 'https://example.org/sample.png' } },
  ] }] }, null, 2),
  tool: JSON.stringify({ messages: [{ role: 'assistant', tool_calls: [
    { type: 'function', function: { name: 'fetch_page', arguments: JSON.stringify({ url: 'https://example.org/?email=alice@example.org' }) } },
  ] }] }, null, 2),
}
const columns = 'grid gap-4 sm:grid-cols-2'

function combinedExposure(rows: NonNullable<Preview['decisions']>) {
  const exposed = rows.filter(row => row.action !== 'mask' && row.action !== 'block')
  return exposed.some(row => ['PERSON', 'ADDRESS'].includes(row.kind)) &&
    exposed.filter(row => ['PERSON', 'ADDRESS', 'PHONE', 'EMAIL', 'ID', 'CARD', 'PASSPORT'].includes(row.kind)).length >= 2
}

function DecisionSummary({ rows }: { rows: NonNullable<Preview['decisions']> }) {
  const { t } = useTranslation('privacy')
  return (
    <div className="grid min-w-0 gap-2">
      <p className={muted}>{t('sendingHint')}</p>
      <ul className="divide-y rounded-md border px-3">
        {rows.map(({ kind, action, sources }) => (
          <li key={kind} className="grid min-w-0 gap-1 py-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="font-medium">{t(`category.${kind}`, { defaultValue: kind })}</span>
              <Badge variant={action === 'mask' ? 'secondary' : 'outline'} className="whitespace-normal">
                {t(`sending.${action}`)}
              </Badge>
            </div>
            <div className={muted}>
              {sources?.map(s => `${s.policy} · ${t(s.action)}`).join(' / ') || t('displayOnlyHint')}
            </div>
          </li>
        ))}
      </ul>
    </div>
  )
}

type Check = { result: Preview; link: number; settingsOnly: boolean }

function RewriteLocations({ result }: { result: Preview }) {
  const { t } = useTranslation('privacy')
  if (!result.changes?.length && !result.changes_omitted) return null
  return (
    <div className="grid min-w-0 gap-1">
      <h4 className="font-medium">{t('outbound.locations')}</h4>
      <ul className="max-h-64 divide-y overflow-y-auto rounded-md border px-3">
        {result.changes?.map(({ path, kind, origin, count }, i) => (
          <li key={i} className="grid min-w-0 gap-1 py-2">
            <code dir="ltr" className="text-xs font-medium">{path || '/'}</code>
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant={origin === 'copy' ? 'secondary' : 'outline'}>{t(`outbound.origin.${origin}`)}</Badge>
              <span className={muted}>{t(`category.${kind}`, { defaultValue: kind })} × {count}</span>
            </div>
          </li>
        ))}
      </ul>
      {!!result.changes_omitted && <p className={muted}>{t('outbound.omitted')} {result.changes_omitted}</p>}
    </div>
  )
}

function useRouteName() {
  const { t } = useTranslation('privacy')
  return (route: Route) =>
    `#${route.id} · ${route.backup ? t('backup') : t('outbound.primary')} · ${route.model} → ${route.provider}`
}

function MissingConditions({ keyId, model }: { keyId: string; model: string }) {
  const { t } = useTranslation('privacy')
  const missing = [!keyId && t('outbound.missingKey'), !model && t('outbound.missingModel')].filter(Boolean)
  return missing.length ? <p className={muted}>{t('outbound.missing', { fields: missing.join(' / ') })}</p> : null
}

type Draft = { config: Config; routes: Route[]; allRoutes: Route[] }

export function Inspector({ config, routes, allRoutes = routes, scope }: Omit<Draft, 'allRoutes'> & { allRoutes?: Route[]; scope?: Scope }) {
  const pinned = scope?.kind === 'association_ids' ? routes.find(r => r.id === scope.id) : undefined
  const [selectedLink, setLink] = useState(pinned?.id ?? 0)
  const link = routes.some((r) => r.enabled && r.id === selectedLink) ? selectedLink : 0
  const routeName = useRouteName()
  const { t } = useTranslation('privacy')
  const [documentMode, setDocumentMode] = useState(false)
  const [sample, setSample] = useState('')
  const [model, setModel] = useState(scope?.kind === 'models' ? scope.name : pinned?.model ?? '')
  const [key, setKey] = useState(scope?.kind === 'auth_key_ids' ? String(scope.id) : '')
  const [checks, setChecks] = useState<Draft & { request: Check; resolved?: Check; comparison?: Check }>()
  const matches = (draft?: Draft) => draft?.config === config && draft.routes === routes && draft.allRoutes === allRoutes
  const current = matches(checks) ? checks : undefined
  const base = current?.resolved ?? current?.request
  const discovery = current?.request.result
  const redirect = discovery?.route_to && discovery.route_to !== model ? discovery.route_to : undefined
  const needsRoute = !current?.resolved && (!!redirect || discovery?.action === 'select_route')
  const [pending, setPending] = useState<Draft>()
  const active = useRef<AbortController | undefined>(undefined)
  const busy = matches(pending)
  if (checks && !current) setChecks(undefined)
  if (pending && !busy) setPending(undefined)
  useEffect(() => () => { active.current?.abort() }, [config, routes, allRoutes])

  function invalidate() {
    active.current?.abort()
    setChecks(undefined)
    setPending(undefined)
  }

  async function preview(settingsOnly = false, source = sample, json = documentMode, compare?: number) {
    if (active.current && !active.current.signal.aborted) return
    if (!settingsOnly && json) {
      try { JSON.parse(source) } catch { toast.error(t('invalidSample')); return }
    }
    const controller = new AbortController()
    active.current = controller
    setPending({ config, routes, allRoutes })
    const target = compare ?? link
    setChecks(compare && current ? { ...current, comparison: undefined } : undefined)
    try {
      const result = await apiRequest<Preview>('/privacy/preview', {
        method: 'POST',
        signal: controller.signal,
        body: JSON.stringify({ config, key_id: Number(key), association_id: target, model, settings_only: settingsOnly, sample: settingsOnly ? undefined : source, document: !settingsOnly && json }),
      })
      if (controller.signal.aborted) return
      // The gateway's display projection may retain arbitrary unrecognized input.
      const masked = Object.values(examples).includes(source) ? result.masked : undefined
      const check = { result: { ...result, masked }, link: target, settingsOnly }
      // A requested or redirected route resolves the original request.
      // Keep the initial candidate list: subsequent responses only describe one route.
      if (!compare || !current) setChecks({ config, routes, allRoutes, request: check })
      else if (needsRoute) setChecks({ ...current, resolved: check })
      else setChecks({ ...current, comparison: check })
    } catch {
      if (!controller.signal.aborted) toast.error(t('error'))
    } finally {
      if (active.current === controller) {
        active.current = undefined
        if (!controller.signal.aborted) setPending(undefined)
      }
    }
  }
  const targetModel = redirect || model
  const retryRedirect = link && discovery?.action === 'unavailable' && !discovery.eligible?.length
  const candidates = discovery?.action === 'select_route' || (redirect && !retryRedirect) ? discovery?.eligible : undefined
  const alternatives = base && !base.settingsOnly && targetModel
    ? (redirect ? allRoutes : routes).filter(r => r.enabled && r.model === targetModel && r.id !== base.link &&
      (!candidates || candidates.includes(r.id))) : []
  return (
    <Card className="@container min-w-0 gap-4 py-5">
      <CardHeader className="flex flex-wrap items-center justify-between px-4">
        <CardTitle className="flex items-center gap-2">
          <FlaskConical className="size-4 text-muted-foreground" />{t('preview')}
        </CardTitle>
        <span className="flex items-center text-xs text-muted-foreground">
          {t('localOnly')}<Help label={t('localOnly')}>{t('local')}</Help>
        </span>
      </CardHeader>
      <CardContent className="grid min-w-0 grid-cols-1 gap-3 px-4">
        <p className={muted}>{t('previewHint')}</p>
        <div className={columns}>
          <PrivacyPicker label={t('keyName')} empty={t('unspecified')} source="keys" single custom="id"
            disabled={scope?.kind === 'auth_key_ids'} values={key ? [key] : []}
            options={scope?.kind === 'auth_key_ids' ? new Map([[String(scope.id), scope.name]]) : undefined}
            change={([value]) => { setKey(value ?? ''); invalidate() }} />
          <PrivacyPicker label={t('model')} empty={t('unspecified')} source="models" single custom="name"
            disabled={!!pinned || scope?.kind === 'models'} values={model ? [model] : []}
            change={([value]) => { setModel(value ?? ''); setLink(0); invalidate() }} />
        </div>
        {routes.length > 0 && (
          <label className={label}>
            {t('previewRoute')}
            <Choice disabled={!!pinned} label={t('previewRoute')} value={String(link)}
              options={[
                ['0', t('outbound.unselectedRoute')],
                ...routes.filter(r => r.enabled && (!model || r.model === model || scope?.kind === 'provider_ids')).map((r): [string, string] =>
                  [String(r.id), routeName(r)]),
              ]}
              onChange={value => {
                const id = Number(value)
                setLink(id)
                if (!model || scope?.kind === 'provider_ids') setModel(routes.find((r) => r.id === id)?.model ?? '')
                invalidate()
              }}
            />
          </label>
        )}
        <MissingConditions keyId={key} model={model} />
        <Button variant="outline" disabled={!model || busy || (scope?.kind === 'association_ids' && !link)}
          onClick={() => preview(true)}>
          <Layers />{t('viewSettings')}
        </Button>
        {base?.settingsOnly && (
          <div role="status" className="min-w-0 text-sm [overflow-wrap:anywhere]">
            <Outcome check={base} routes={allRoutes} config={config} model={model} heading={t('subject')} />
          </div>
        )}
        <div className="flex flex-wrap items-center gap-2 border-t pt-3">
          <span className={muted}>{t('runExample')}</span>
          {(['development', 'contact', 'email', 'picture', 'tool'] as const).map(kind => (
            <Button key={kind} variant="secondary" size="sm" className="h-auto max-w-full whitespace-normal py-2"
              disabled={busy || (scope?.kind === 'association_ids' && !link)}
              onClick={() => {
                const source = examples[kind]
                setSample(source)
                const json = kind === 'picture' || kind === 'tool' || kind === 'development'
                setDocumentMode(json)
                void preview(false, source, json)
              }}>{t(kind === 'development' ? 'outbound.development' : `example.${kind}`)}</Button>
          ))}
        </div>
        <ToggleGroup type="single" variant="outline" size="sm" aria-label={t('documentMode')}
          value={documentMode ? 'json' : 'text'} onValueChange={value => {
            if (value) { setDocumentMode(value === 'json'); invalidate() }
          }}>
          <ToggleGroupItem size="sm" value="text">{t('textMode')}</ToggleGroupItem>
          <ToggleGroupItem size="sm" value="json">JSON</ToggleGroupItem>
        </ToggleGroup>
        {documentMode && <p className={muted}>{t('documentHint')}</p>}
        <Textarea
          autoComplete="off"
          spellCheck={false}
          className="min-h-24 resize-y"
          aria-label={t('sample')}
          placeholder={t('sample')}
          value={sample}
          onChange={(e) => {
            setSample(e.target.value)
            invalidate()
          }}
        />
        {scope?.kind === 'association_ids' && !link && <p className={muted}>{t('noRoutes')}</p>}
        <Button disabled={!sample.trim() || busy || (scope?.kind === 'association_ids' && !link)} onClick={() => preview()}>
          <ScanSearch />{t('try')}
        </Button>
        {busy && <p role="status" className={muted}>{t('outbound.checking')}</p>}
        {current && base && !base.settingsOnly && (
          <div role="status" className="grid min-w-0 grid-cols-1 gap-3 border-t pt-3 text-sm [overflow-wrap:anywhere]">
            <div className={`grid min-w-0 grid-cols-1 items-start gap-3 ${current.comparison ? '@2xl:grid-cols-2' : ''}`}>
              {[base, current.comparison].map((check, index) => check && (
                <Outcome key={check.link} check={check} routes={allRoutes} config={config} model={model}
                  heading={t(index ? 'outbound.comparison' : check.link ? 'outbound.baseline' : 'outbound.scopeResult')} />
              ))}
            </div>
            <p className={muted}><span>{t('outbound.unsent')}</span> · {t('eligibleHint')}</p>
            <p className={muted}>{t('outbound.logHint')}</p>
          </div>
        )}
        {!!alternatives.length && (
          <div className="grid min-w-0 grid-cols-1 gap-2">
            {!needsRoute && <span className={muted}>{t('outbound.compareHint')}</span>}
            <div className="flex max-h-40 flex-wrap gap-2 overflow-y-auto">
              {alternatives.map(route => (
                <Button key={route.id} variant="outline" size="sm" disabled={busy}
                  className="h-auto max-w-full justify-start whitespace-normal py-2 text-start [overflow-wrap:anywhere]"
                  onClick={() => preview(false, sample, documentMode, route.id)}>
                  <RouteIcon />{t(needsRoute ? 'select_route' : 'outbound.compare')} · {routeName(route)}
                </Button>
              ))}
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

function Outcome({ check, routes, config, model, heading }: {
  check: Check; routes: Route[]; config: Config; model: string; heading: string
}) {
  const { t } = useTranslation('privacy')
  const routeName = useRouteName()
  const { result, link, settingsOnly } = check
  const selected = routes.find(r => r.id === link)
  const { action, eligible } = result
  const rejected = action === 'block' || action === 'unavailable' || !!result.error_code
  const rewrites = !rejected && action === 'mask' && (result.replacements ?? 0) > 0
  const noCandidate = !settingsOnly && !rejected && !!(result.route_to || model) && eligible?.length === 0
  const counts = Object.entries(result.counts ?? {})
  const decisions = result.decisions ?? []
  function decision() {
    if (settingsOnly) return t(action === 'off' ? 'verdict.off' : action)
    if (action === 'block') return t('verdict.block')
    if (result.error_code) return t('outbound.rejected')
    if (action === 'unavailable') return t('verdict.unavailable')
    if (action === 'select_route') return t(result.route_to || model ? 'outbound.chooseRoute' : 'outbound.chooseModel')
    if (action === 'off') return t('outbound.noMatch')
    if (rewrites) return t('outbound.expectedReplacements', { count: result.replacements })
    if (action === 'pass') return t('outbound.noRewrite')
    return t(`outbound.action.${action}`)
  }
  const summary = decision()
  const level = config.audit?.level || 'counts'
  const audit = { counts: 'auditCounts', details: 'auditDetails', context: 'auditContext', original: 'auditOriginal' } as const
  return (
    <section className="grid min-w-0 grid-cols-1 gap-2 rounded-md border p-3">
      <h3 className={`text-base font-semibold ${rejected || noCandidate ? 'text-destructive' : ''}`}>
        {noCandidate ? t('outbound.noCandidate') : summary}
      </h3>
      <p className={muted}>{heading} · {selected ? routeName(selected) : model || t('unspecified')}</p>
      {settingsOnly ? (
        <>
          {!!result.policies?.length && <span>{result.policies.join(' / ')}</span>}
          <p className={muted}>{t('staticHint')}</p>
        </>
      ) : (
        <>
          {result.error_code && <code>{result.http_status} · {result.error_code}</code>}
          {noCandidate && action !== 'select_route' && <span>{summary}</span>}
          {result.route_to && result.route_to !== model && <span>{t('outbound.redirect')} → {result.route_to}</span>}
          {result.restricted && action !== 'trusted_only' && <Badge variant="outline">{t('trusted_only')}</Badge>}
          {result.partial && <p>{!rejected && result.issues?.length ? t('uncheckedWarning') : t('partial')}</p>}
          <InspectionIssues issues={result.issues} />
          {combinedExposure(decisions) && <p className="rounded-md bg-muted px-3 py-2">{t('combinedHint')}</p>}
          {rewrites && <RewriteLocations result={result} />}
          {!rejected && !noCandidate && action !== 'select_route' && !eligible?.length && <span>{t('outbound.unknown')}</span>}
          {!!eligible?.length && (
            <div className="grid gap-1">
              <h4 className="font-medium">{t('outbound.destination')}</h4>
              <ul className="grid max-h-32 gap-1 overflow-y-auto">
                {eligible.map(id => {
                  const route = routes.find(r => r.id === id)
                  return <li key={id}>{route ? routeName(route) : '#' + id}</li>
                })}
              </ul>
            </div>
          )}
        </>
      )}
      <h4 className="border-t pt-2 font-medium">{t('outbound.logs')}</h4>
      <span>IO · {t(result.sanitized_log_allowed === undefined ? 'outbound.unknownLog' : result.sanitized_log_allowed ? 'logAllowed' : 'metadataOnly')}</span>
      <span>{t('auditLevel')} · {t(audit[level])}</span>
      {result.restore_allowed !== undefined && <span>{t(result.restore_allowed ? 'restoreAllowed' : 'restoreDenied')}</span>}
      {settingsOnly && <p className={muted}>{t('outbound.logHint')}</p>}
      {!settingsOnly && (!!counts.length || !!decisions.length) && (
        <PrivacySection icon={ScanSearch} title={t('outbound.details')}>
          {!!counts.length && <div className="flex flex-wrap items-center gap-2">
            <span className={muted}>{t('hits')}</span>
            {counts.map(([kind, count]) => (
              <Badge variant="secondary" key={kind}>{t(`category.${kind}`, { defaultValue: kind })} × {count}</Badge>
            ))}
          </div>}
          {!!decisions.length && <DecisionSummary rows={decisions} />}
        </PrivacySection>
      )}
      {!!result.policies?.length && <Sources config={config} policies={result.policies} showNames={!settingsOnly} />}
      {!settingsOnly && !rejected && result.masked && (
        <PrivacySection icon={ScanSearch} title={t('outbound.maskedExample')}>
          <p className={muted}>{t('outbound.safe')}</p>
          <pre className="max-h-56 overflow-auto whitespace-pre-wrap break-all rounded-md bg-muted p-3 text-xs">{result.masked}</pre>
        </PrivacySection>
      )}
    </section>
  )
}

function Sources({ config, policies, showNames }: { config: Config; policies: string[]; showNames: boolean }) {
  const { t } = useTranslation('privacy')
  return (
    <PrivacySection icon={Layers} title={t('effective')} count={policies.length}>
      {showNames && <span>{policies.join(' / ')}</span>}
      {(['secrets', 'personal', 'infrastructure', 'no_restore', 'store'] as const).map(field => {
        const sources = config.policies.filter(p => policies.includes(p.name) &&
          (field === 'store' ? p.retention !== 'sanitized' : p[field]))
        if (!sources.length) return null
        return (
          <div key={field} className="grid gap-1">
            <span className="font-medium">{t(field === 'store' ? 'metadataOnly' : field === 'no_restore' ? 'restoreDenied' : field)}</span>
            {sources.map(p => <span key={p.name} className={muted}>{p.name} · {t(p.mode)}</span>)}
          </div>
        )
      })}
      <span className={muted}>{t('sourceHint')}</span>
    </PrivacySection>
  )
}
