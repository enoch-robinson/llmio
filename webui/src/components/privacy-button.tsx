import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ArrowUpRight, Layers, ShieldCheck } from 'lucide-react'
import { Choice, DetectionSwitches, ModeField, ModeLabel, PrivacyConfirm, PrivacySection } from './privacy-controls'
import { toast } from 'sonner'
import { apiRequest } from '@/lib/api'
import { scopedPolicies, type Scope, type Snapshot, type Policy, type PrivacyEvent } from '@/lib/privacy'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { Inspector } from './privacy-inspector'

type Target = Scope | { kind: 'trace'; name: string }

export function PrivacyButton({ target, text = false }: { target: Target; text?: boolean }) {
  const { t } = useTranslation('privacy')
  const [open, setOpen] = useState(false)
  const audit = target.kind === 'trace'
  const title = audit ? t('requestAudit') : t('title')
  const label = audit ? target.name : `#${target.id} · ${target.name}`
  // Keep policy snapshots out of list rows. Fetch only for the open sheet.
  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger asChild>
        <Button type="button" variant={audit ? 'ghost' : 'outline'} size={text ? 'sm' : 'icon'}
          className={text ? 'h-7 text-xs' : 'size-8'} title={title} aria-label={`${title} · ${label}`}
          onClick={e => e.stopPropagation()}>
          <ShieldCheck className="size-4" />
          {text && title}
        </Button>
      </SheetTrigger>
      {open && (
        <SheetContent onClick={e => e.stopPropagation()} onKeyDown={e => e.stopPropagation()}>
          <SheetHeader>
            <SheetTitle>{title}</SheetTitle>
            <SheetDescription className="break-all pr-6">{label}</SheetDescription>
          </SheetHeader>
          <SheetBody key={label}>
            {target.kind === 'trace' ? <Audit trace={target.name} /> : <Settings scope={target} close={() => setOpen(false)} />}
          </SheetBody>
        </SheetContent>
      )}
    </Sheet>
  )
}

function usePrivacy<T>(endpoint: string) {
  const [data, setData] = useState<T>()
  const [failed, setFailed] = useState(false)
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    apiRequest<T>('/privacy/' + endpoint, { signal: controller.signal })
      .then(value => { if (!controller.signal.aborted) setData(value) })
      .catch(() => { if (!controller.signal.aborted) setFailed(true) })
    return () => controller.abort()
  }, [endpoint, revision])
  const { t } = useTranslation('privacy')
  function retry() {
    setData(undefined)
    setFailed(false)
    setRevision(r => r + 1)
  }
  const fallback = failed ? (
    <div role="alert" className="space-y-3 text-sm">
      <p>{t('loadError')}</p>
      <Button variant="outline" onClick={retry}>{t('reload')}</Button>
    </div>
  ) : <p role="status" className="text-sm">{t('loadingPrivacy')}</p>
  return { data, fallback, retry }
}

function Settings({ scope, close }: { scope: Scope; close: () => void }) {
  const { data, fallback, retry } = usePrivacy<Snapshot>('policies')
  if (!data) return fallback
  return <Editor snapshot={data} scope={scope} close={close} reload={retry} />
}

function Editor({ snapshot, scope, close, reload }: {
  snapshot: Snapshot; scope: Scope; close: () => void; reload: () => void
}) {
  const { t } = useTranslation('privacy')
  const { direct, related, draft, routes } = useMemo(() => scopedPolicies(snapshot, scope), [snapshot, scope])
  const [pending, setPending] = useState<number>()
  const [index, setIndex] = useState(0)
  const original = direct[index] ?? draft
  const [patch, setPatch] = useState<Partial<Policy>>({})
  const [busy, setBusy] = useState(false)
  const [conflict, setConflict] = useState(false)
  const policy = useMemo(() => ({ ...original, ...patch }), [original, patch])
  const toggles = ['secrets', 'personal', 'infrastructure', 'no_restore'] as const
  const dirty = policy.mode !== original.mode || toggles.some(k => !!policy[k] !== !!original[k])
  const advanced = policy.rules?.length || policy.field_allow?.length || policy.tool_fields?.length ||
    Object.keys(policy.actions ?? {}).length || Object.keys(policy.allow ?? {}).length || policy.domains?.length ||
    policy.association_ids?.length || policy.route_to || policy.ocr || (policy.ner && policy.ner !== 'off') ||
    policy.unlabeled_credentials || policy.hex_credential_fields?.length || policy.retention === 'sanitized'
  const config = useMemo(() => {
    const { config } = snapshot
    const policies = direct.length
      ? config.policies.map(p => p === original ? policy : p)
      : [...config.policies, policy]
    return { ...config, policies }
  }, [snapshot, direct, policy, original])

  async function publish() {
    setBusy(true)
    try {
      await apiRequest('/privacy/policies/current', {
        method: 'PUT',
        headers: { 'If-Match': `"${snapshot.version}"` },
        body: JSON.stringify({ config }),
      })
      toast.success(t('saved'))
      close()
    } catch (error) {
      if (error instanceof Error && error.message.includes('409')) setConflict(true)
      else toast.error(t('error'))
    } finally {
      setBusy(false)
    }
  }

  function switchPolicy(next: number) {
    setIndex(next)
    setPatch({})
  }
  return (
    <div className="grid min-w-0 grid-cols-1 gap-4 text-sm">
      <fieldset disabled={busy || conflict} className="grid min-w-0 gap-3">
        <legend className="mb-2 font-medium">{t('dedicated')} · v{snapshot.version}</legend>
        {direct.length > 1 ? (
          <>
            <Choice label={t('settings')} value={String(index)} disabled={busy || conflict}
              options={direct.map((p, i) => [String(i), p.name])}
              onChange={v => dirty ? setPending(Number(v)) : switchPolicy(Number(v))} />
            <PrivacyConfirm open={pending !== undefined} action={t('switchPolicy')} description={t('discard')}
              cancel={() => setPending(undefined)} confirm={() => { if (pending !== undefined) switchPolicy(pending) }} />
          </>
        ) : (
          <div className="flex items-center gap-2">
            <span className="min-w-0 break-all text-muted-foreground">{policy.name}</span>
            {!direct.length && <Badge variant="secondary">{t('newPolicy')}</Badge>}
          </div>
        )}
        {!!advanced && (
          <a className="inline-flex w-fit items-center gap-1 text-xs text-primary hover:underline"
            href={'/privacy?version=' + snapshot.version + '&index=' + snapshot.config.policies.indexOf(original)}
            target="_blank" rel="noopener noreferrer">
            {t('advancedSettings')}<ArrowUpRight className="size-3.5" />
          </a>
        )}
        <ModeField mode={policy.mode} disabled={busy || conflict} change={mode => setPatch({ ...patch, mode })} />
        {policy.mode !== 'enforce' && <p className="text-xs text-muted-foreground">{t(policy.mode === 'off' ? 'offHint' : 'observeHint')}</p>}
        <DetectionSwitches policy={policy} change={changes => setPatch({ ...patch, ...changes })} />
      </fieldset>
      {related.length > 0 && (
        <PrivacySection icon={Layers} title={t('relatedTitle')} count={related.length}>
          <Badge variant="secondary">{t('readOnly')}</Badge>
          {related.map(p => (
            <div key={p.name} className="flex items-center justify-between gap-3 text-sm">
              <span className="min-w-0 break-all">{p.name}</span>
              <span className="shrink-0 text-xs"><ModeLabel mode={p.mode} /></span>
            </div>
          ))}
        </PrivacySection>
      )}
      {conflict ? (
        <div role="alert">
          <p>{t('conflict')}</p>
          <Button variant="outline" onClick={reload}>{t('reload')}</Button>
        </div>
      ) : (
        <Button disabled={!dirty || busy || (!direct.length && policy.mode === 'off')} onClick={publish}>
          <ShieldCheck />{t('publish')}
        </Button>
      )}
      <Inspector scope={scope} config={config} routes={routes} />
    </div>
  )
}

function Audit({ trace }: { trace: string }) {
  const { t } = useTranslation('privacy')
  const { data, fallback, retry } = usePrivacy<PrivacyEvent[]>('events?trace=' + encodeURIComponent(trace))
  if (!data) return fallback
  const row = data.find(r => r.trace === trace)
  if (!row) return (
    <div className="space-y-3 text-sm">
      <p>{t('noAudit')}</p>
      <Button variant="outline" onClick={retry}>{t('reload')}</Button>
    </div>
  )
  const counts = Object.entries(JSON.parse(row.counts || '{}') ?? {}).map(([k, v]) => `${k} × ${v}`).join(', ')
  const fields = [
    [t('result'), `${row.outcome} · v${row.version}`],
    [t('mode'), row.enforced ? t('enforce') : t('notEnforced')],
    [t('model'), row.model], [t('finalProvider'), row.provider_id], [t('finalLink'), row.association_id],
    [t('attempts'), row.attempts], [t('hits'), counts || '—'], [t('masked'), row.masked],
    [t('restored'), row.restored], [t('missing'), row.missing], [t('elapsed'), `${row.inspect_us} µs`],
  ]
  return (
    <div className="space-y-3 text-sm">
      {row.partial && <p role="alert">{t('partial')}</p>}
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-3">
        {fields.map(([key, value]) => (
          <div key={key} className="contents">
            <dt className="text-muted-foreground">{key}</dt>
            <dd className="break-all tabular-nums">{value ?? '—'}</dd>
          </div>
        ))}
      </dl>
    </div>
  )
}
