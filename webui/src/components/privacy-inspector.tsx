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
import { isConditional, routeLabel, type Config, type Preview, type Route, type Scope } from '@/lib/privacy'
import { Choice, Help, PrivacySection } from './privacy-controls'
import { Badge } from './ui/badge'

const label = 'grid gap-1.5 text-sm font-medium min-w-0'
const muted = 'text-xs leading-relaxed text-muted-foreground'
const columns = 'grid gap-4 sm:grid-cols-2'

export function Inspector({ config, routes, scope }: { config: Config; routes: Route[]; scope?: Scope }) {
  const [selectedLink, setLink] = useState(0)
  const hasBindings = config.policies.some((p) => p.mode !== 'off' && isConditional(p))
  const link = hasBindings && routes.some((r) => r.enabled && r.id === selectedLink) ? selectedLink : 0
  const { t } = useTranslation('privacy')
  const [documentMode, setDocumentMode] = useState(false)
  const [sample, setSample] = useState('')
  const [model, setModel] = useState(scope?.kind === 'models' ? scope.name : '')
  const [key, setKey] = useState(scope?.kind === 'auth_key_ids' ? String(scope.id) : '')
  const [checked, setResult] = useState<
    Preview & { draft: Config; documentMode: boolean; source: string; key: string; model: string; link: number }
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
  async function preview() {
    setBusy(true)
    setResult(undefined)
    try {
      setResult({
        draft: config,
        documentMode,
        source: sample,
        link,
        key,
        model,
        ...(await apiRequest<Preview>('/privacy/preview', {
          method: 'POST',
          body: JSON.stringify({ config, key_id: Number(key), association_id: link, model, sample, document: documentMode }),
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
        <div className={columns}>
          <PrivacyPicker label={t('keyName')} empty={t('unspecified')} source="keys" single custom="id"
            disabled={scope?.kind === 'auth_key_ids'} values={key ? [key] : []}
            options={scope?.kind === 'auth_key_ids' ? new Map([[String(scope.id), scope.name]]) : undefined}
            change={([value]) => { setKey(value ?? ''); setResult(undefined) }} />
          <PrivacyPicker label={t('model')} empty={t('unspecified')} source="models" single custom="name"
            disabled={scope?.kind === 'models'} values={model ? [model] : []}
            change={([value]) => { setModel(value ?? ''); setLink(0); setResult(undefined) }} />
        </div>
        {hasBindings && (
          <label className={label}>
            {t('previewRoute')}
            <Choice label={t('previewRoute')} value={String(link)}
              options={[
                ['0', t('select_route')],
                ...routes.filter(r => r.enabled).map((r): [string, string] =>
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
        <Button variant="outline" disabled={!sample.trim() || busy} onClick={preview}>
          <ScanSearch />{t('try')}
        </Button>
        {result && (
          <div role="status" className="grid min-w-0 grid-cols-1 gap-2 border-t pt-3 text-sm [overflow-wrap:anywhere]">
            <strong>
              {t(result.action)} {result.route_to} {result.partial && t('partial')}
            </strong>
            {result.restricted && <Badge variant="outline">{t('trusted_only')}</Badge>}
            {result.masked && (
              <pre className="whitespace-pre-wrap break-all rounded-md bg-muted p-3">{result.masked}</pre>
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
