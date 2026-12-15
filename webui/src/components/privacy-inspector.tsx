import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { FlaskConical, Layers, Route as RouteIcon, ScanSearch } from 'lucide-react'
import { toast } from 'sonner'
import { apiRequest } from '@/lib/api'
import { Button } from '@/components/ui/button'
import { PrivacyPicker } from './privacy-picker'
import { Textarea } from '@/components/ui/textarea'
import { ToggleGroup, ToggleGroupItem } from './ui/toggle-group'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { includesPersonal, isConditional, routeLabel, type Config, type Preview, type Route, type Scope } from '@/lib/privacy'
import { Choice, Help, InspectionIssues, PrivacySection } from './privacy-controls'
import { Badge } from './ui/badge'

const label = 'grid gap-1.5 text-sm font-medium min-w-0'
const muted = 'text-xs leading-relaxed text-muted-foreground'
const examples = {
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

function DecisionSummary({ rows }: { rows: NonNullable<Preview['decisions']> }) {
  const { t } = useTranslation('privacy')
  const exposed = rows.filter(row => row.action !== 'mask' && row.action !== 'block')
  const combined = exposed.some(row => ['PERSON', 'ADDRESS'].includes(row.kind)) &&
    exposed.filter(row => ['PERSON', 'ADDRESS', 'PHONE', 'EMAIL', 'ID', 'CARD', 'PASSPORT'].includes(row.kind)).length >= 2
  return (
    <div className="grid min-w-0 gap-2">
      <h4 className="font-medium">{t('sendingDecision')}</h4>
      <p className={muted}>{t('sendingHint')}</p>
      {combined && <p className="rounded-md bg-muted px-3 py-2 text-sm">{t('combinedHint')}</p>}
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

export function Inspector({ config, routes, scope }: { config: Config; routes: Route[]; scope?: Scope }) {
  const pinned = scope?.kind === 'association_ids' ? routes.find(r => r.id === scope.id) : undefined
  const [selectedLink, setLink] = useState(pinned?.id ?? 0)
  const hasBindings = !!pinned || config.policies.some((p) => p.mode !== 'off' && isConditional(p))
  const link = hasBindings && routes.some((r) => r.enabled && r.id === selectedLink) ? selectedLink : 0
  const { t } = useTranslation('privacy')
  const [documentMode, setDocumentMode] = useState(false)
  const [sample, setSample] = useState('')
  const [model, setModel] = useState(scope?.kind === 'models' ? scope.name : pinned?.model ?? '')
  const [key, setKey] = useState(scope?.kind === 'auth_key_ids' ? String(scope.id) : '')
  const [checked, setResult] = useState<
    Preview & { settingsOnly: boolean; draft: Config; documentMode: boolean; source: string; key: string; model: string; link: number }
  >()
  const result =
    checked?.draft === config &&
    checked.documentMode === documentMode &&
    checked.source === sample &&
    checked.model === model &&
    checked.link === link &&
    checked.key === key
      ? checked
      : undefined
  const [busy, setBusy] = useState(false)
  async function preview(settingsOnly = false, source = sample, json = documentMode) {
    if (!settingsOnly && json) {
      try { JSON.parse(source) } catch { toast.error(t('invalidSample')); return }
    }
    setBusy(true)
    setResult(undefined)
    try {
      setResult({
        draft: config,
        settingsOnly,
        documentMode: json,
        source,
        link,
        key,
        model,
        ...(await apiRequest<Preview>('/privacy/preview', {
          method: 'POST',
          body: JSON.stringify({ config, key_id: Number(key), association_id: link, model, settings_only: settingsOnly, sample: settingsOnly ? undefined : source, document: !settingsOnly && json }),
        })),
      })
    } catch {
      toast.error(t('error'))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Card className="min-w-0 gap-4 py-5">
      <CardHeader className="flex items-center justify-between px-4">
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
            change={([value]) => { setKey(value ?? ''); setResult(undefined) }} />
          <PrivacyPicker label={t('model')} empty={t('unspecified')} source="models" single custom="name"
            disabled={!!pinned || scope?.kind === 'models'} values={model ? [model] : []}
            change={([value]) => { setModel(value ?? ''); setLink(0); setResult(undefined) }} />
        </div>
        {hasBindings && (
          <label className={label}>
            {t('previewRoute')}
            <Choice disabled={!!pinned} label={t('previewRoute')} value={String(link)}
              options={[
                ['0', t('select_route')],
                ...routes.filter(r => r.enabled && (!model || r.model === model || scope?.kind === 'provider_ids')).map((r): [string, string] =>
                  [String(r.id), '#' + r.id + ' · ' + routeLabel(r, t('backup'))]),
              ]}
              onChange={value => {
                const id = Number(value)
                setLink(id)
                if (!model || scope?.kind === 'provider_ids') setModel(routes.find((r) => r.id === id)?.model ?? '')
                setResult(undefined)
              }}
            />
          </label>
        )}
        <Button variant="outline" disabled={!model || busy || (scope?.kind === 'association_ids' && !link)}
          onClick={() => preview(true)}>
          <Layers />{t('viewSettings')}
        </Button>
        <div className="flex flex-wrap items-center gap-2 border-t pt-3">
          <span className={muted}>{t('runExample')}</span>
          {(['contact', 'email', 'picture', 'tool'] as const).map(kind => (
            <Button key={kind} variant="secondary" size="sm" disabled={busy || (scope?.kind === 'association_ids' && !link)}
              onClick={() => {
                const source = examples[kind]
                setSample(source)
                const json = kind === 'picture' || kind === 'tool'
                setDocumentMode(json)
                void preview(false, source, json)
              }}>{t(`example.${kind}`)}</Button>
          ))}
        </div>
        <ToggleGroup type="single" variant="outline" size="sm" aria-label={t('documentMode')}
          value={documentMode ? 'json' : 'text'} onValueChange={value => {
            if (value) { setDocumentMode(value === 'json'); setResult(undefined) }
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
            setResult(undefined)
          }}
        />
        {scope?.kind === 'association_ids' && !link && <p className={muted}>{t('noRoutes')}</p>}
        <Button disabled={!sample.trim() || busy || (scope?.kind === 'association_ids' && !link)} onClick={() => preview()}>
          <ScanSearch />{t('try')}
        </Button>
        {result && (
          <div role="status" className="grid min-w-0 grid-cols-1 gap-2 border-t pt-3 text-sm [overflow-wrap:anywhere]">
            <strong className={result.error_code ? 'text-destructive' : undefined}>
              {result.settingsOnly || result.action === 'enforce' || result.action === 'select_route' ? t(result.action) :
                result.error_code ? t('wouldReject') : t(`verdict.${result.action}`)} {result.route_to}
            </strong>
            {result.error_code && <code>{result.http_status} · {result.error_code}</code>}
            {result.partial && <p className={muted}>{result.issues?.length ? t('uncheckedWarning') : t('partial')}</p>}
            <InspectionIssues issues={result.issues} />
            {result.replacements !== undefined && !result.error_code && <span>{t('masked')} · {result.replacements}</span>}
            {!!result.decisions?.length && <DecisionSummary rows={result.decisions} />}
            {result.settingsOnly && <p className={muted}>{t("staticHint")}</p>}
            {result.restricted && <Badge variant="outline">{t('trusted_only')}</Badge>}
            {result.restore_allowed !== undefined && (
              <div className="flex flex-wrap gap-2">
                <Badge variant="outline">{t(result.restore_allowed ? 'restoreAllowed' : 'restoreDenied')}</Badge>
                <Badge variant="outline">{t(result.sanitized_log_allowed ? 'logAllowed' : 'metadataOnly')}</Badge>
              </div>
            )}
            {result.masked && (
              <div className="grid gap-1.5">
                <p className={muted}>{t('local')}</p>
                <pre className="whitespace-pre-wrap break-all rounded-md bg-muted p-3">{result.masked}</pre>
              </div>
            )}
            {!!Object.keys(result.counts ?? {}).length && (
              <div className="flex flex-wrap items-center gap-2">
                <span className={muted}>{t('hits')}</span>
                {Object.entries(result.counts ?? {}).map(([k, v]) => (
                  <Badge variant="secondary" key={k}>{k} × {v}</Badge>
                ))}
              </div>
            )}
            {!!result.policies?.length && (
              <PrivacySection icon={ScanSearch} title={t('effective')} defaultOpen>
                {(['secrets', 'personal', 'names', 'addresses', 'infrastructure', 'no_restore', 'store'] as const).map(field => {
                  const sources = config.policies.filter(p => result.policies?.includes(p.name) &&
                    (field === 'names' || field === 'addresses' ? includesPersonal(p, field) : field === 'store' ? p.retention !== 'sanitized' : p[field]))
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
            )}
            {!!result.policies?.length && (
              <PrivacySection icon={Layers} title={t('subject')} count={result.policies.length}>
                {result.policies.map(name => <span key={name}>{name}</span>)}
              </PrivacySection>
            )}
            {model && result.eligible && (
              <PrivacySection icon={RouteIcon} title={t('eligible')} count={result.eligible.length}>
                {!result.eligible.length && <span>{t('noLinks')}</span>}
                {result.eligible.map(id => {
                  const route = routes.find(r => r.id === id)
                  return <span key={id}>{route ? routeLabel(route, t('backup')) : '#' + id}</span>
                })}
                <p className={muted}>{t('eligibleHint')}</p>
              </PrivacySection>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  )
}
