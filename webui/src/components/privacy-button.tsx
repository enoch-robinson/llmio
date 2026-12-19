import { AuditHits } from './privacy-audit'
import { Tooltip, TooltipContent, TooltipTrigger } from './ui/tooltip'
import type { Coverage } from '@/lib/use-privacy-coverage'
import { ActionButton } from './row-actions'
import { useEffect, useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ArrowUpRight, CircleHelp, Eye, Layers, ShieldAlert, ShieldCheck, ShieldOff } from 'lucide-react'
import { Choice, InspectionIssues, PolicyControls, ModeField, ModeLabel, PrivacyConfirm, PrivacySection } from './privacy-controls'
import { toast } from 'sonner'
import { apiRequest } from '@/lib/api'
import { inspectionTime, invalidDomains, privacyPublishOptions, registeredDomains, removedGapLimits, scopedPolicies, visibleAuditIssues, type Scope, type Snapshot, type Policy, type PrivacyEvent } from '@/lib/privacy'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { Inspector } from './privacy-inspector'

type SummaryProps = {
  coverage?: Coverage | null
  failed: boolean
  version?: number
  refresh: () => void
}

function CoverageDetails({ coverage: c, forKey }: { coverage: Coverage; forKey: boolean }) {
  const { t } = useTranslation('privacy')
  const uncovered = c.total - c.enforce - c.observe
  return (
    <>
      <span>{t('routeCoverage', { ...c })}</span>
      {uncovered > 0 && <span>{t(forKey ? 'noKeyCoverage' : 'noBaselineCoverage', { n: uncovered })}</span>}
      {c.conditional > 0 && <span>{t('keyDependent', { n: c.conditional })}</span>}
      {(c.direct || c.shared) && <span>{[c.direct && t('dedicated'), c.shared && t('relatedTitle')].filter(Boolean).join(' · ')}</span>}
    </>
  )
}

function CoverageTrigger({ summary, label, forKey }: { summary: SummaryProps; label: string; forKey: boolean }) {
  const { t } = useTranslation('privacy')
  const { coverage: c, failed, version } = summary
  const state = failed ? 'unknownCoverage' : c === undefined ? 'loadingPrivacy'
    : !c?.total ? 'noRoutes'
    : c.enforce === c.total ? 'configured'
    : c.enforce ? 'partialCoverage'
    : c.conditional ? 'conditionalCoverage'
    : c.observe && c.observe < c.total ? 'partialObservation'
    : c.observe ? 'observeOnly' : 'unconfigured'
  const Icon = state === 'configured' ? ShieldCheck : state === 'observeOnly' || state === 'partialObservation' ? Eye
    : state === 'partialCoverage' || state === 'conditionalCoverage' ? ShieldAlert
    : state === 'unconfigured' ? ShieldOff : CircleHelp
  const caption = t(state)
  return (
    <Tooltip delayDuration={300}>
      <TooltipTrigger asChild>
        <SheetTrigger asChild>
          <Button type="button" size="sm" variant="ghost" data-action="privacy"
            onClick={event => event.stopPropagation()} aria-label={`${label} · ${caption}`}
            className={Icon === ShieldCheck ? 'text-status-good-ink' :
              Icon === ShieldAlert || Icon === Eye ? 'text-status-warning-ink' : 'text-muted-foreground'}>
            <Icon /><span className="sm:hidden">{t('title')} ·</span><span>{caption}</span>
          </Button>
        </SheetTrigger>
      </TooltipTrigger>
      <TooltipContent className="grid gap-1">
        <strong>{caption}{version !== undefined && ` · v${version}`}</strong>
        {!!c?.total && <>
          <CoverageDetails coverage={c} forKey={forKey} />
          <span>{t('configurationOnly')}</span>
        </>}
      </TooltipContent>
    </Tooltip>
  )
}

type Target = Scope | { kind: 'trace'; name: string }

export function PrivacyButton({ target, summary, text = false }: { target: Target; summary?: SummaryProps; text?: boolean }) {
  const { t } = useTranslation('privacy')
  const [open, setOpen] = useState(false)
  const [dirty, setDirty] = useState(false)
  const [discard, setDiscard] = useState(false)
  const audit = target.kind === 'trace'
  const title = audit ? t('requestAudit') : t('title')
  const label = audit ? target.name : `#${target.id} · ${target.name}`
  // Keep policy snapshots out of list rows. Fetch only for the open sheet.
  return (
    <Sheet open={open} onOpenChange={next => {
      if (!next && dirty) setDiscard(true)
      else setOpen(next)
    }}>
      <PrivacyConfirm open={discard} action={t('leaveDraft')} description={t('discardDraft')}
        cancel={() => setDiscard(false)} confirm={() => { setDirty(false); setDiscard(false); setOpen(false) }} />
      {summary ? <CoverageTrigger summary={summary} forKey={target.kind === 'auth_key_ids'} label={`${title} · ${label}`} /> : (
        <SheetTrigger asChild>
          {text ? (
            <Button type="button" variant="ghost" size="sm" aria-label={`${title} · ${label}`}>
              <ShieldCheck />{title}
            </Button>
          ) : (
            <ActionButton action={audit ? 'audit' : 'privacy'} label={`${title} · ${label}`} hint={title} />
          )}
        </SheetTrigger>
      )}
      {open && (
        <SheetContent onClick={e => e.stopPropagation()} onKeyDown={e => e.stopPropagation()}>
          <SheetHeader>
            <SheetTitle>{title}</SheetTitle>
            <SheetDescription className="break-all pr-6">{label}</SheetDescription>
          </SheetHeader>
          <SheetBody key={label}>
            {target.kind === 'trace' ? <Audit trace={target.name} /> : <Settings scope={target} summary={summary} onDirty={setDirty} close={() => { setDirty(false); summary?.refresh(); setOpen(false) }} />}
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

function Settings({ scope, summary, close, onDirty }: { scope: Scope; summary?: SummaryProps; close: () => void; onDirty: (dirty: boolean) => void }) {
  const { t } = useTranslation('privacy')
  const { data, fallback, retry } = usePrivacy<Snapshot>('policies')
  if (!data) return fallback
  return (
    <>
      {summary?.coverage && summary.version === data.version && (
        <div className="mb-4 grid gap-1 rounded-md bg-muted p-3 text-xs">
          <strong>{t('publishedCoverage')} · v{data.version}</strong>
          {summary.coverage.total
            ? <CoverageDetails coverage={summary.coverage} forKey={scope.kind === 'auth_key_ids'} />
            : <span>{t('noRoutes')}</span>}
          <span className="text-muted-foreground">{t('configurationOnly')}</span>
        </div>
      )}
      <Editor onDirty={onDirty} snapshot={data} scope={scope} close={close} reload={retry} />
    </>
  )
}

function Editor({ snapshot, scope, close, reload, onDirty }: {
  onDirty: (dirty: boolean) => void
  snapshot: Snapshot; scope: Scope; close: () => void; reload: () => void
}) {
  const { t } = useTranslation('privacy')
  const { direct, related, draft, routes } = useMemo(() => scopedPolicies(snapshot, scope), [snapshot, scope])
  const inspector = useId()
  const [pending, setPending] = useState<number>()
  const [index, setIndex] = useState(0)
  const original = direct[index] ?? draft
  const others = [...direct.filter(p => p !== original && p.mode !== 'off'), ...related]
  const [patch, setPatch] = useState<Partial<Policy>>({})
  const [busy, setBusy] = useState(false)
  const [conflict, setConflict] = useState(false)
  const [confirmReload, setConfirmReload] = useState(false)
  const [confirmPublish, setConfirmPublish] = useState(false)
  const policy = useMemo(() => ({ ...original, ...patch }), [original, patch])
  const dirty = JSON.stringify(policy) !== JSON.stringify(original)
  const domains = registeredDomains(snapshot.config, snapshot.destinations)
  const invalid = invalidDomains(policy, domains)
  useEffect(() => {
    onDirty(dirty)
    if (!dirty) return
    const warn = (e: BeforeUnloadEvent) => { e.preventDefault(); e.returnValue = true }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty, onDirty])
  const advanced = invalid || policy.rules?.length || policy.field_allow?.length || policy.tool_fields?.length ||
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
    if (busy || conflict || invalid) return
    setBusy(true)
    try {
      await apiRequest('/privacy/policies/current', privacyPublishOptions(snapshot, { config }))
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
              options={direct.map((p, i) => [String(i), p.name + ' · ' + t(p.mode)])}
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
        {!!advanced && !!direct.length && (
          <a className="inline-flex w-fit items-center gap-1 text-xs text-primary hover:underline"
            href={'/privacy?version=' + snapshot.version + '&index=' + snapshot.config.policies.indexOf(original)}
            target="_blank" rel="noopener noreferrer">
            {t('advancedSettings')}<ArrowUpRight className="size-3.5" />
          </a>
        )}
        <ModeField inherit inspector={inspector} mode={policy.mode} disabled={busy || conflict} change={mode => setPatch({ ...patch, mode })} />
        {policy.mode !== 'enforce' && <p className="text-xs text-muted-foreground">{t(policy.mode === 'off' ? 'inheritHint' : 'scopedObserveHint')}</p>}
        <PolicyControls key={index} policy={policy} domains={domains} audit={snapshot.config.audit}
          change={changes => setPatch({ ...patch, ...changes })} />
        {invalid && <p role="alert" className="text-xs text-destructive">{t('invalidDomains')}</p>}
      </fieldset>
      {others.length > 0 && (
        <PrivacySection icon={Layers} title={t('activeOtherPolicies')} count={others.length}>
          <Badge variant="secondary">{t('readOnly')}</Badge>
          <p className="text-xs text-muted-foreground">{t('sourceHint')}</p>
          {others.map(p => (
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
          <Button variant="outline" onClick={() => setConfirmReload(true)}>{t('reload')}</Button>
          <PrivacyConfirm open={confirmReload} action={t('reload')} description={t('discardDraft')}
            cancel={() => setConfirmReload(false)} confirm={() => { onDirty(false); reload() }} />
        </div>
      ) : (
        <Button disabled={!dirty || invalid || busy || (!direct.length && policy.mode === 'off')}
          onClick={() => removedGapLimits(snapshot.config, config).length ? setConfirmPublish(true) : void publish()}>
          <ShieldCheck />{t('publish')}
        </Button>
      )}
      <PrivacyConfirm open={confirmPublish} action={t('publish')} description={t('uncheckedRisk', { names: policy.name })}
        cancel={() => setConfirmPublish(false)} confirm={() => { setConfirmPublish(false); void publish() }} />
      <section id={inspector} tabIndex={-1} aria-label={t('preview')} className="min-w-0 rounded-lg focus-visible:outline-ring">
        <Inspector scope={scope} config={config} routes={routes} allRoutes={snapshot.routes} />
      </section>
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
  const profile = row.profile
  const issues = visibleAuditIssues(row.issues)
  const onlyObservedImages = !!row.issues?.length && !issues.length
  const ruleTime = (ns: number) => ns < 1000 ? '<1 µs' : inspectionTime(Math.round(ns / 1000))
  const fields = [
    [t('result'), `${t(`outcomes.${row.outcome}`, { defaultValue: row.outcome })} · v${row.version}`],
    [t('mode'), row.enforced ? t('enforce') : t('notEnforced')],
    [t('model'), row.model], [t('finalProvider'), row.provider_id], [t('finalLink'), row.association_id],
    [t('attempts'), row.attempts], [t('hits'), <AuditHits row={row} />], [t('masked'), row.masked],
    [t('restored'), row.restored], [t('missing'), row.missing], [t('elapsed'), inspectionTime(row.inspect_us)],
    ...(profile?.credentials_ns ? [[t('credentialTime'), ruleTime(profile.credentials_ns)]] : []),
    ...(profile?.personal_ns ? [[t('personalTime'), ruleTime(profile.personal_ns)]] : []),
    ...(profile?.other_ns ? [[t('otherTime'), ruleTime(profile.other_ns)]] : []),
    ...(profile?.eligible ? [[t('historyReuse'), `${profile.reused} / ${profile.eligible} · ${(profile.reused_bytes / 1024).toFixed(1)} KiB`]] : []),
    ...(profile?.local ? [[t('localReuse'), profile.local]] : []),
  ] as const
  return (
    <div className="space-y-3 text-sm">
      <InspectionIssues issues={issues} />
      {row.partial && <p role={onlyObservedImages ? undefined : 'alert'}>{t('partial')}</p>}
      <dl className="grid grid-cols-[minmax(0,1fr)] gap-x-3 gap-y-1 sm:grid-cols-[auto_minmax(0,1fr)] sm:gap-y-3">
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

// The resource is created first. Publishing a dedicated rule is a separate,
// version-checked operation; cancelling it leaves existing policies in force.
export function CreatedPrivacy({ scope, close }: { scope: Scope; close: () => void }) {
  const { t } = useTranslation('privacy')
  const [dirty, setDirty] = useState(false)
  const [discard, setDiscard] = useState(false)
  return (
    <Sheet open onOpenChange={open => { if (!open) { if (dirty) setDiscard(true); else close() } }}>
      <PrivacyConfirm open={discard} action={t('leaveDraft')} description={t('discardDraft')}
        cancel={() => setDiscard(false)} confirm={close} />
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t('title')}</SheetTitle>
          <SheetDescription className="break-all">#{scope.id} · {scope.name}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <Settings scope={scope} onDirty={setDirty} close={() => { window.dispatchEvent(new Event('privacy-published')); close() }} />
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
