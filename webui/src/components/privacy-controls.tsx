import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { AlertCircle, Check, ChevronDown, CircleHelp, Database, Eye, FlaskConical, LockKeyhole, RefreshCw, ScanSearch, ShieldCheck, ShieldOff, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import { auditLevels, detectsKind, parsedKinds, presetOf, presets, uncheckedKinds, type AuditSettings, type InspectionIssue, type Policy } from '@/lib/privacy'
import { Button } from './ui/button'
import { PrivacyPicker } from './privacy-picker'
import { Switch } from './ui/switch'
import { Popover, PopoverContent, PopoverTrigger } from './ui/popover'
import { Badge } from './ui/badge'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from './ui/collapsible'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from './ui/select'
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription,
  AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from './ui/alert-dialog'

export function Choice({ label, value, options, onChange, className, disabled, menuHint }: {
  label: string
  value: string
  options: [string, ReactNode][]
  menuHint?: string
  onChange: (value: string) => void
  className?: string
  disabled?: boolean
}) {
  const selected = options.find(([key]) => key === value)?.[1]
  return (
    <Select value={value} onValueChange={onChange} disabled={disabled}>
      <SelectTrigger aria-label={label} className={cn('w-full min-w-0 [&>[data-slot=select-value]]:min-w-0', className)}>
        <SelectValue>
          {typeof selected === 'string' ? <span className="truncate">{selected}</span> : selected}
        </SelectValue>
      </SelectTrigger>
      <SelectContent className={cn('w-[var(--radix-select-trigger-width)] max-w-[90vw]',
        menuHint && '[&_[data-radix-select-viewport]]:min-w-0')}>
        {menuHint && <p className="px-3 py-2 text-xs leading-relaxed text-muted-foreground">{menuHint}</p>}
        {options.map(([key, text]) => (
          <SelectItem key={key} value={key} className="min-w-0 [&>span:last-child]:min-w-0">
            {typeof text === 'string'
              ? <span className="min-w-0 whitespace-normal break-words [overflow-wrap:anywhere]">{text}</span>
              : text}

          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}

export function ModeLabel({ mode }: { mode: Policy['mode'] }) {
  const { t } = useTranslation('privacy')
  const Icon = { off: ShieldOff, observe: Eye, enforce: ShieldCheck }[mode]
  return (
    <span className={cn('flex items-center gap-2', {
      off: 'text-muted-foreground', observe: 'text-status-warning-ink', enforce: 'text-status-good-ink',
    }[mode])}>
      <Icon aria-hidden="true" className="size-4 text-current!" />{t(mode)}
    </span>
  )
}

export function PrivacySection({ id, icon: Icon, title, count, children, defaultOpen }: {
  id?: string
  icon: LucideIcon; title: string; count?: number; children: ReactNode; defaultOpen?: boolean
}) {
  return (
    <Collapsible defaultOpen={defaultOpen} className="min-w-0 rounded-lg border bg-card text-card-foreground">
      <CollapsibleTrigger id={id} className="group flex w-full items-center gap-2.5 rounded-lg px-3 py-3 text-start text-sm font-medium hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring">
        <Icon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
        <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{title}</span>
        {!!count && <Badge variant="secondary" className="tabular-nums">{count}</Badge>}
        <ChevronDown aria-hidden="true" className="size-4 text-muted-foreground group-data-[state=open]:rotate-180" />
      </CollapsibleTrigger>
      <CollapsibleContent className="grid min-w-0 grid-cols-1 gap-3 border-t p-3">
        {children}
      </CollapsibleContent>
    </Collapsible>
  )
}

export function PrivacyConfirm({ open, action, description, cancel, confirm }: {
  open: boolean; action: string; description: ReactNode; cancel: () => void; confirm: () => void
}) {
  const { t } = useTranslation('common')
  return (
    <AlertDialog open={open} onOpenChange={value => { if (!value) cancel() }}>
      <AlertDialogContent className="max-h-[90dvh] overflow-y-auto [overflow-wrap:anywhere]">
        <AlertDialogHeader>
          <AlertDialogTitle>{action}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{t('actions.cancel')}</AlertDialogCancel>
          <AlertDialogAction onClick={confirm}>{action}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

export function Help({ label, children }: { label: string; children: ReactNode }) {
  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button type="button" size="icon" variant="ghost" className="size-6 shrink-0 text-muted-foreground" aria-label={label}>
          <CircleHelp aria-hidden="true" className="size-3.5" />
        </Button>
      </PopoverTrigger>
      <PopoverContent className="max-w-[85vw] p-3 text-sm leading-relaxed">{children}</PopoverContent>
    </Popover>
  )
}

export function ModeField({ mode, change, disabled, inherit, inspector }: {
  inherit?: boolean
  inspector?: string
  mode: Policy['mode']; change: (mode: Policy['mode']) => void; disabled?: boolean
}) {
  const { t } = useTranslation('privacy')
  return (
    <div className="grid min-w-0 content-start gap-1.5 text-sm font-medium">
      <span className="flex min-h-5 flex-wrap items-center gap-1">
        {t('mode')}
        {mode === 'enforce' && <Help label={t('modeHelp')}>{t('enforceHint')}</Help>}
        {inspector && <Button type="button" variant="link" size="sm" className="ml-auto h-auto px-1 py-0"
          onClick={() => document.getElementById(inspector)?.focus()}>
          <FlaskConical aria-hidden />{t('preview')}
        </Button>}
      </span>
      <Choice label={t('mode')} value={mode} disabled={disabled}
        options={(['off', 'observe', 'enforce'] as const).map(k => [k, inherit && k === 'off' ? t('inherit') : <ModeLabel mode={k} />])}
        onChange={v => change(v as Policy['mode'])} />
    </div>
  )
}

type PolicyFields = { policy: Policy; change: (patch: Partial<Policy>) => void }

export function DetectionSwitches({ policy, change }: PolicyFields) {
  const { t } = useTranslation('privacy')
  const id = useId()
  const items = [
    ['secrets', undefined],
    ['personal', t('personalHint')],
    ['infrastructure', t('infrastructureHint')],
  ] as const
  return items.map(([key, help]) => {
    return (
      <div key={key} className="grid min-w-0 gap-2 text-sm">
        <div className="flex items-center justify-between gap-3">
          <span className="flex items-center gap-1">
            <label htmlFor={id + key} className="cursor-pointer">{t(key)}</label>
            {help && <Help label={t('helpFor', { name: t(key) })}>{help}</Help>}
          </span>
          <Switch id={id + key} checked={!!policy[key]} onCheckedChange={on => change({ [key]: on })} />
        </div>
        {key === 'secrets' && policy.secrets && (
          <div className="grid min-w-0 gap-1.5 border-l pl-3">
            <Choice label={t('credentialScope')} value={policy.credential_scope || 'expanded'}
              options={[['focused', t('focused')], ['expanded', t('expanded')]]}
              onChange={v => change({ credential_scope: v as Policy['credential_scope'] })} />
          </div>
        )}
      </div>
    )
  })
}

const hint = 'text-xs leading-relaxed text-muted-foreground'

function SettingsLink({ label, section, onClick }: { label: string; section: string; onClick?: () => void }) {
  return onClick
    ? <Button type="button" variant="link" size="sm" className="h-auto whitespace-normal p-0 text-xs" onClick={onClick}>{label}</Button>
    : <a href={`/privacy#privacy-${section}`} target="_blank" rel="noopener noreferrer" className="text-xs text-primary underline">{label}</a>
}

export function DomainPicker({ domains, values = [], change, mode, onRegister }: {
  domains: Map<string, string>; values?: string[]; change: (next: string[]) => void
  onRegister?: () => void
  mode: 'domains' | 'uncheckedDomains' | 'trusted_only'
}) {
  const { t } = useTranslation('privacy')
  const [clear, setClear] = useState(false)
  const required = mode === 'trusted_only'
  const missing = values.filter(v => !domains.has(v))
  return (
    <div className="grid min-w-0 gap-1.5">
      <PrivacyPicker label={t(mode)} empty={t(required ? 'chooseDomain' : mode === 'domains' ? 'unrestricted' : 'noExtraLimit')}
        options={domains} values={values} disabled={!domains.size && !values.length}
        change={next => {
          if (next.length) change(next)
          else if (values.length && !required) setClear(true)
        }} />
      <PrivacyConfirm open={clear} action={t('removeLimit')} description={t('removeLimitHint')}
        cancel={() => setClear(false)} confirm={() => { setClear(false); change([]) }} />
      <div className={cn(hint, 'flex flex-wrap items-center gap-x-2')}>
        {!domains.size && <span>{t('registerFirst')}</span>}
        <SettingsLink section="trusted" label={t('registerDomain')} onClick={onRegister} />
      </div>
      {!!missing.length && <p role="alert" className="break-all text-xs text-destructive">{t('missingDomain', { names: missing.join(', ') })}</p>}
      {required && !values.length && <p role="alert" className="text-xs text-destructive">{t('chooseDomain')}</p>}
    </div>
  )
}

function UncheckedContent({ policy, change, domains, onRegister }: PolicyFields & { domains: Map<string, string>; onRegister?: () => void }) {
  const { t } = useTranslation('privacy')
  const allowed = policy.allow_unchecked ?? []
  return (
    <PrivacySection icon={AlertCircle}
      title={[t('unchecked'), allowed.length ? t('uncheckedCount', { count: allowed.length }) : t('rejectAll'),
        allowed.length ? policy.unchecked_domains?.join(', ') || t('noExtraLimit') : null].filter(Boolean).join(' · ')}>
      <p className="text-xs leading-relaxed text-muted-foreground">{t('uncheckedHint')}</p>
      {uncheckedKinds.map(kind => (
        <label key={kind} className="flex cursor-pointer items-center justify-between gap-2 text-sm">
          {t(`reason.${kind}`)}
          <Switch checked={allowed.includes(kind)} onCheckedChange={on =>
            change({ allow_unchecked: on ? [...allowed, kind] : allowed.filter(k => k !== kind) })} />
        </label>
      ))}
      <DomainPicker mode="uncheckedDomains" domains={domains} values={policy.unchecked_domains} onRegister={onRegister}
        change={unchecked_domains => change({ unchecked_domains })} />
      <p className={hint}>{t('uncheckedDomainHint')}</p>
    </PrivacySection>
  )
}

export function InspectionIssues({ issues }: { issues?: InspectionIssue[] }) {
  const { t } = useTranslation('privacy')
  if (!issues?.length) return null
  return (
    <ul className="grid min-w-0 gap-2 rounded-md bg-muted p-3 text-sm">
      {issues.map((issue, i) => (
        <li key={i} className="grid gap-1 [overflow-wrap:anywhere]">
          <span className="font-medium">{t(`decision.${issue.decision}`)} · {t(`reason.${issue.reason}`)}</span>
          <code className="text-xs">{issue.path}</code>
          <span className="text-xs text-muted-foreground">
            {t(`stage.${issue.stage}`)}{issue.policy && ` · ${issue.policy}`}
          </span>
        </li>
      ))}
    </ul>
  )
}

type Preset = keyof typeof presets

export function PresetChoice({ value, onChange }: { value: string; onChange: (preset: Preset) => void }) {
  const { t } = useTranslation('privacy')
  const options: [string, ReactNode][] = (Object.keys(presets) as Preset[]).map(key => [key,
    <span className="min-w-0 whitespace-normal text-start [overflow-wrap:anywhere]">{t(key)}</span>,
  ])
  if (value === 'customPreset') options.push([value, t('customPreset')])
  return <Choice label={t('preset')} value={value} options={options}
    className="min-h-(--control-md) py-1.5 data-[size=default]:h-auto"
    menuHint={t('personalScope')}
    onChange={key => { if (Object.hasOwn(presets, key)) onChange(key as Preset) }} />
}

export function ProtectionPreset({ policy, change }: PolicyFields) {
  const { t } = useTranslation('privacy')
  const selected = presetOf(policy)
  return (
    <div className="grid min-w-0 gap-1.5">
      <span className="flex items-center gap-1 text-sm font-medium">{t('preset')}
        <Help label={t('helpFor', { name: t('preset') })}>{t('presetHint')}</Help>
      </span>
      <PresetChoice value={selected} onChange={key => change(presets[key])} />
      {selected === 'customPreset' && <p className="text-xs text-status-warning-ink">{t('presetReset')}</p>}
    </div>
  )
}

function AuditLevel({ audit, onAudit }: { audit?: AuditSettings; onAudit?: () => void }) {
  const { t } = useTranslation('privacy')
  const level = audit?.level || 'counts'
  return (
    <div className="grid gap-1 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span>{t('auditLevel')} · {t(auditLevels[level])}</span>
        <SettingsLink section="audit" label={t('auditSettings')} onClick={onAudit} />
      </div>
      {level === 'original' && <p className="text-status-warning-ink">{t('originalAuditActive')}</p>}
    </div>
  )
}

function DetectionSummary({ policy }: { policy: Policy }) {
  const { t } = useTranslation('privacy')
  const items = [
    policy.secrets && t(policy.credential_scope === 'focused' ? 'focused' : 'expanded'),
    policy.personal && t('personal'), policy.infrastructure && t('infrastructure'),
    policy.ocr && 'OCR',
  ].filter(Boolean)
  return <p>{t('detectionSummary')} · {items.join(' · ') || t('noDetection')}</p>
}

export function DetectionHints({ policy }: { policy: Pick<Policy, 'secrets' | 'credential_scope' | 'personal'> }) {
  const { t } = useTranslation('privacy')
  const focused = policy.credential_scope === 'focused'
  return <>
    {policy.personal && <p className={hint}>{t('personalScope')}</p>}
    {policy.secrets && <div className={cn(hint, 'flex items-center gap-1')}>
      {t(focused ? 'focusedHint' : 'expandedHint')}
      <Help label={t('helpFor', { name: t('credentialScope') })}>{t(focused ? 'focusedDetail' : 'expandedDetail')}</Help>
    </div>}
  </>
}

export function PolicyControls({ policy, change, domains, expert, audit, onRegister, onAudit }: PolicyFields & {
  domains: Map<string, string>; expert?: boolean
  audit?: AuditSettings; onRegister?: () => void; onAudit?: () => void
}) {
  const { t } = useTranslation('privacy')
  const restore = useId()
  const enforce = policy.mode === 'enforce'
  const compact = enforce && !expert

  const detection = <DetectionSwitches policy={policy} change={change} />
  if (!expert && policy.mode === 'off') return <>
    <PolicyResult policy={policy} />
    <AuditLevel audit={audit} onAudit={onAudit} />
  </>
  const heading = 'flex items-center gap-2 border-t pt-4 text-sm font-semibold [&_svg]:size-4 [&_svg]:text-muted-foreground'
  const destinations = <>
    <h3 className={heading}><LockKeyhole aria-hidden />{t('sendTo')}</h3>
    <DomainPicker mode="domains" domains={domains} values={policy.domains} onRegister={onRegister} change={domains => change({ domains })} />
    {(expert || domains.size > 0 || !!policy.domains?.length) && <p className={hint}>{t('domainHint')}</p>}
    <UncheckedContent policy={policy} domains={domains} change={change} onRegister={onRegister} />
    {!enforce && <p className={hint}>{t('enforceOnly')}</p>}
  </>
  return (
    <>
      {expert && destinations}
      {!compact && <h3 className={heading}><ScanSearch aria-hidden />{t('modify')}</h3>}
      {enforce && <ProtectionPreset policy={policy} change={change} />}
      {compact && (policy.ocr || presetOf(policy) === 'customPreset') &&
        <div className={hint}><DetectionSummary policy={policy} /></div>}
      {!compact && detection}
      <DetectionHints policy={policy} />
      {enforce && <p className={hint}>{t('stackHint')}</p>}
      {compact && <PrivacySection icon={ScanSearch} title={t('adjustDetection')}>{detection}</PrivacySection>}
      <div className="flex items-center justify-between gap-3 text-sm">
        <span className="flex items-center gap-1">
          <label htmlFor={restore}>{t('no_restore')}</label>
          <Help label={t('helpFor', { name: t('no_restore') })}>{t('restoreHint')}</Help>
        </span>
        <Switch id={restore} checked={!policy.no_restore} onCheckedChange={on => change({ no_restore: !on })} />
      </div>
      {enforce && !!policy.tool_fields?.length && <p className="text-xs text-status-warning-ink">{t('retainedTools')}</p>}
      {compact && destinations}
      <h3 className={heading}><Database aria-hidden />{t('keep')}</h3>
      <p className={hint}>{t('metadataHint')}</p>
      <AuditLevel audit={audit} onAudit={onAudit} />
      {policy.mode === 'observe' ? <InactiveSettings policy={policy} /> : <PolicyResult policy={policy} />}
    </>
  )
}

function InactiveSettings({ policy }: { policy: Policy }) {
  const { t } = useTranslation('privacy')
  const items = Object.keys(policy.actions ?? {}).filter(kind => !detectsKind(policy, kind))
    .map(kind => {
      const label = t(`category.${kind}`, { defaultValue: kind })
      return parsedKinds.has(kind) ? label : t('unconfirmedKind', { kind: label })
    })
  return items.length ? <p className="text-xs text-status-warning-ink [overflow-wrap:anywhere]">
    {t('inactiveSettings', { items: items.join(' · ') })}
  </p> : null
}

export function PolicyResult({ policy }: { policy: Policy }) {
  const { t } = useTranslation('privacy')
  const off = policy.mode === 'off'
  const actions = Object.entries(policy.actions ?? {}).filter(([kind]) => detectsKind(policy, kind))
  const exceptions = !!policy.field_allow?.length || Object.values(policy.allow ?? {}).some(values => values?.length)
  const notices = <>
    <InactiveSettings policy={policy} />
    {!!actions.length && <p>{t('actions')} · {actions.map(([k, a]) =>
      `${t(`category.${k}`, { defaultValue: k })}: ${t(a.action)}${a.action === 'trusted_only' ? ` (${a.domains?.join(', ') || t('chooseDomain')})` : ''}`).join(' · ')}</p>}
    {exceptions && <p>{t('fieldExceptionsNotice')}</p>}
    {!!policy.allow_unchecked?.length && <p>{t('uncheckedWarning')}</p>}
    {!!policy.association_ids?.length && <p>{t('association')} · {policy.association_ids.join(', ')}</p>}
    {policy.route_to && <p>{t('route')} · {policy.route_to}</p>}
  </>
  return (
    <div className="grid min-w-0 gap-2 text-sm [overflow-wrap:anywhere]">
      {!off && <div aria-live="polite" className="grid gap-1 text-xs leading-relaxed text-status-warning-ink empty:hidden">{notices}</div>}
      <PrivacySection key={policy.mode} icon={ShieldCheck} title={t(off ? 'ifEnforced' : 'policyResult')}>
        <p>{t('sendTo')} · {t('domains')}: {policy.domains?.join(', ') || t('unrestricted')}</p>
        <p>{t('unchecked')} · {policy.allow_unchecked?.length
          ? `${policy.allow_unchecked.map(k => t(`reason.${k}`)).join(', ')} → ${policy.unchecked_domains?.join(', ') || t('noExtraLimit')}`
          : t('rejectAll')}</p>
        <DetectionSummary policy={policy} />
        {off && notices}
        <p>{t('keep')} · {t('metadataOnly')}</p>
        <p>{t(policy.no_restore ? 'restoreDenied' : 'restoreAllowed')}</p>
        {off && !!policy.tool_fields?.length && <p>{t('retainedTools')}</p>}
        {off && <p className={hint}>{t('stackHint')}</p>}
      </PrivacySection>
    </div>
  )
}

const REFRESH_TURN_MS = 640
const REFRESH_EASE_OUT = 'cubic-bezier(0.22, 1, 0.36, 1)'
const REFRESH_RESULT_HOLD_MS = { success: 1200, error: 1500 } as const

function prefersReducedMotion() {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    && window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

export type RefreshResult = 'idle' | 'success' | 'error'

/**
 * 36×36 图标刷新按钮（与默认 h-9 主按钮等高）。
 * 请求在途时图标匀速旋转；返回后补完当前整圈并指数减速停稳，
 * 随后以图标与状态色短暂提示结果，且不阻塞下一次立即点击。
 */
export function RefreshButton({
  loading,
  result = 'idle',
  disabled = false,
  label,
  loadingLabel,
  successLabel,
  errorLabel,
  onClick,
}: {
  loading: boolean
  result?: RefreshResult
  disabled?: boolean
  label: string
  loadingLabel?: string
  successLabel?: string
  errorLabel?: string
  onClick: () => void
}) {
  const iconRef = useRef<SVGSVGElement>(null)
  const spinRef = useRef<Animation | null>(null)
  const resultRef = useRef(result)
  const wasLoading = useRef(false)
  const [badge, setBadge] = useState<RefreshResult>('idle')

  useEffect(() => {
    resultRef.current = result
  }, [result])

  useEffect(() => {
    const icon = iconRef.current
    const animate = icon && typeof icon.animate === 'function' && !prefersReducedMotion()
    if (loading) {
      wasLoading.current = true
      setBadge('idle')
      if (animate) {
        spinRef.current = icon.animate(
          [{ transform: 'rotate(0deg)' }, { transform: 'rotate(360deg)' }],
          { duration: REFRESH_TURN_MS, iterations: Infinity, easing: 'linear' },
        )
      }
      return
    }
    if (!wasLoading.current) return
    wasLoading.current = false
    let timer: number | undefined
    let settle: Animation | undefined
    function showOutcome() {
      const outcome = resultRef.current
      setBadge(outcome)
      if (outcome !== 'idle') timer = window.setTimeout(() => setBadge('idle'), REFRESH_RESULT_HOLD_MS[outcome])
    }

    const spin = spinRef.current
    const elapsed = typeof spin?.currentTime === 'number' ? spin.currentTime : 0
    spin?.cancel()
    spinRef.current = null
    if (spin && animate) {
      const angle = ((elapsed % REFRESH_TURN_MS) / REFRESH_TURN_MS) * 360
      const remaining = 360 - angle
      const duration = remaining < 24
        ? Math.max(90, (remaining / 360) * REFRESH_TURN_MS * 1.4)
        : Math.min(480, Math.max(200, (remaining / 360) * REFRESH_TURN_MS * 1.2))
      settle = icon.animate(
        [{ transform: 'rotate(' + angle + 'deg)' }, { transform: 'rotate(360deg)' }],
        { duration, easing: REFRESH_EASE_OUT },
      )
      settle.onfinish = () => {
        if (!settle) return
        settle = undefined
        showOutcome()
      }
    } else showOutcome()
    return () => {
      settle?.cancel()
      settle = undefined
      window.clearTimeout(timer)
    }
  }, [loading])
  useEffect(() => () => spinRef.current?.cancel(), [])

  const state = loading ? 'loading' : badge
  const labels = { loading: loadingLabel, success: successLabel, error: errorLabel }
  const statusText = state === 'idle' ? '' : labels[state] ?? label
  const icons = { idle: RefreshCw, success: Check, error: AlertCircle }
  const visible = loading ? 'idle' : badge

  return (
    <Button
      type="button"
      variant="outline"
      size="icon"
      aria-label={label}
      aria-busy={loading || undefined}
      title={statusText || label}
      data-refresh-state={state}
      disabled={disabled || loading}
      onClick={onClick}
      className={cn(
        'transition-[transform,color,background-color,border-color,box-shadow] duration-150 ease-[cubic-bezier(0.22,1,0.36,1)] active:scale-[0.96] motion-reduce:active:scale-100',
        loading && !disabled && 'disabled:opacity-100 border-primary/50 bg-accent/40 text-primary',
        state === 'success' && 'border-status-good/45 text-status-good-ink hover:text-status-good-ink',
        state === 'error' && 'border-status-critical/45 text-status-critical-ink hover:text-status-critical-ink',
      )}
    >
      <span className="relative inline-flex size-4 items-center justify-center">
        {Object.entries(icons).map(([key, Icon]) => (
          <Icon key={key} ref={key === 'idle' ? iconRef : undefined} aria-hidden="true"
            className={cn(
              'size-4 transition-[opacity,transform] duration-[180ms] ease-[cubic-bezier(0.22,1,0.36,1)]',
              key !== 'idle' && 'absolute inset-0',
              key === visible ? 'scale-100 opacity-100' : 'scale-[0.86] opacity-0 motion-reduce:scale-100',
            )}
          />
        ))}
      </span>
      <span className="sr-only" aria-live="polite">{statusText}</span>
    </Button>
  )
}
