import { useState } from 'react'
import { Layers, ShieldPlus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { apiRequest } from '@/lib/api'
import { batchDraft, presets, type Scope, type Snapshot } from '@/lib/privacy'
import { notifyPrivacyPublished, useDrawerPublish } from '@/lib/privacy-publish'
import { Choice, CredentialHint } from './privacy-controls'
import { PrivacyPicker } from './privacy-picker'
import { Button } from './ui/button'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle, SheetTrigger } from './ui/sheet'
import { Switch } from './ui/switch'

export function PrivacyAfterCreate() {
  const { t } = useTranslation('privacy')
  return (
    <label className="flex items-center justify-between gap-3 text-sm">
      <span className="flex items-center gap-2"><ShieldPlus className="size-4" />{t('afterCreate')}</span>
      <Switch name="configurePrivacy" />
    </label>
  )
}

export function BatchPrivacy({ kind, options }: { kind: Scope['kind']; options: () => Map<string, string> }) {
  const { t } = useTranslation('privacy')
  const [open, setOpen] = useState(false)
  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger asChild>
        <Button variant="outline" size="sm"><Layers />{t('batch')}</Button>
      </SheetTrigger>
      {open && <SheetContent>
        <SheetHeader>
          <SheetTitle>{t('batch')}</SheetTitle>
          <SheetDescription>{t('batchHint')}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <BatchEditor kind={kind} options={options()} close={() => setOpen(false)} />
        </SheetBody>
      </SheetContent>}
    </Sheet>
  )
}

function BatchEditor({ kind, options, close }: {
  kind: Scope['kind']; options: Map<string, string>; close: () => void
}) {
  const { t } = useTranslation('privacy')
  const [values, setValues] = useState<string[]>([])
  const [preset, setPreset] = useState<keyof typeof presets>('recommended')
  const [snapshot, setSnapshot] = useState<Snapshot>()
  const draft = snapshot && batchDraft(snapshot.config, kind, values, preset)
  const { busy, setBusy, conflict, setConflict, publish } = useDrawerPublish(snapshot, draft, close, notifyPrivacyPublished)
  const label = { models: 'model', auth_key_ids: 'keyName', provider_ids: 'bindProvider', association_ids: 'bindLink' } as const
  const source = kind === 'models' ? 'models' : kind === 'auth_key_ids' ? 'keys' : undefined

  async function review() {
    setBusy(true)
    try {
      setSnapshot(await apiRequest<Snapshot>('/privacy/policies'))
      setConflict(false)
    } catch {
      toast.error(t('loadError'))
    } finally {
      setBusy(false)
    }
  }
  function resetReview() {
    setSnapshot(undefined)
    setConflict(false)
  }
  const plan = presets[preset]
  return (
    <fieldset disabled={busy} className="grid min-w-0 grid-cols-1 gap-4 text-sm">
      <PrivacyPicker label={t(label[kind])} empty={t('pickTargets')} values={values} options={options}
        source={source} change={v => { setValues(v); resetReview() }} />
      <span className="-mb-2 font-medium">{t('preset')}</span>
      <Choice label={t('preset')} value={preset} options={(Object.keys(presets) as (keyof typeof presets)[]).map(k => [k, t(k)])}
        onChange={v => { setPreset(v as keyof typeof presets); resetReview() }} />
      <CredentialHint scope={plan.credential_scope} />
      <p className="text-muted-foreground">{t(plan.no_restore ? 'restoreDenied' : 'restoreAllowed')}</p>
      {plan.personal && (!plan.omit_names || !plan.omit_addresses) &&
        <p className="text-xs text-muted-foreground">
          {[!plan.omit_names && t('names'), !plan.omit_addresses && t('addresses')].filter(Boolean).join(' · ')}
        </p>}
      {conflict && <p role="alert">{t('conflict')}</p>}
      {snapshot && !conflict && (draft ? (
        <div className="grid min-w-0 gap-2 rounded-md border p-3 [overflow-wrap:anywhere]">
          <strong>{t('batchSummary', { n: values.length })} · v{snapshot.version}</strong>
          <span className="max-h-40 overflow-y-auto break-all">{t(label[kind])} · {values.map(v => options.get(v) ?? v).join(', ')}</span>
          <span>{draft.policies.at(-1)?.name} · {t('enforce')} · {t(preset)}</span>
          <span>{t('unchecked')} · {t('rejectAll')}</span>
          <span>{t('keep')} · {t('metadataOnly')}</span>
          {snapshot.config.audit?.level === 'original'
            ? <p className="text-xs text-status-warning-ink">{t('originalAuditActive')}</p>
            : <p className="text-xs text-muted-foreground">{t('metadataHint')}</p>}
        </div>
      ) : <p role="alert">{t('policyLimit')}</p>)}
      {snapshot && !conflict
        ? <Button onClick={publish} disabled={!draft || busy}>{t('publish')}</Button>
        : <Button onClick={review} disabled={!values.length || busy}>{t('reviewBatch')}</Button>}
    </fieldset>
  )
}
