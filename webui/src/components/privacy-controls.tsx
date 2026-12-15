import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { AlertCircle, Check, ChevronDown, CircleHelp, Eye, RefreshCw, ShieldCheck, ShieldOff, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import { includesPersonal, optionalPersonal, presetOf, presets, uncheckedKinds, type InspectionIssue, type Policy } from '@/lib/privacy'
import { Button } from './ui/button'
import { Switch } from './ui/switch'
import { Popover, PopoverContent, PopoverTrigger } from './ui/popover'
import { Badge } from './ui/badge'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from './ui/collapsible'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from './ui/select'
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription,
  AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from './ui/alert-dialog'

export function Choice({ label, value, options, onChange, className, disabled }: {
  label: string
  value: string
  options: [string, ReactNode][]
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
      <SelectContent className="w-[var(--radix-select-trigger-width)] max-w-[90vw]">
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

function ModeChoice({ mode, change, disabled, inherit }: {
  inherit?: boolean
  mode: Policy['mode']; change: (mode: Policy['mode']) => void; disabled?: boolean
}) {
  const { t } = useTranslation('privacy')
  return (
    <Choice label={t('mode')} value={mode} disabled={disabled}
      options={(['off', 'observe', 'enforce'] as const).map(k => [k, inherit && k === 'off' ? t('inherit') : <ModeLabel mode={k} />])}
      onChange={v => change(v as Policy['mode'])} />
  )
}

export function PrivacySection({ icon: Icon, title, count, children, defaultOpen }: {
  icon: LucideIcon; title: string; count?: number; children: ReactNode; defaultOpen?: boolean
}) {
  return (
    <Collapsible defaultOpen={defaultOpen} className="min-w-0 rounded-lg border bg-card text-card-foreground">
      <CollapsibleTrigger className="group flex w-full items-center gap-2.5 rounded-lg px-3 py-3 text-start text-sm font-medium hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring">
        <Icon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
        <span className="flex-1">{title}</span>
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
  open: boolean; action: string; description: string; cancel: () => void; confirm: () => void
}) {
  const { t } = useTranslation('common')
  return (
    <AlertDialog open={open} onOpenChange={value => { if (!value) cancel() }}>
      <AlertDialogContent>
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

export function ModeField({ mode, change, disabled, inherit }: {
  inherit?: boolean
  mode: Policy['mode']; change: (mode: Policy['mode']) => void; disabled?: boolean
}) {
  const { t } = useTranslation('privacy')
  return (
    <div className="grid min-w-0 content-start gap-1.5 text-sm font-medium">
      <span className="flex h-5 items-center gap-1">
        {t('mode')}
        {mode === 'enforce' && <Help label={t('modeHelp')}>{t('enforceHint')}</Help>}
      </span>
      <ModeChoice inherit={inherit} mode={mode} change={change} disabled={disabled} />
    </div>
  )
}

export function DetectionSwitches({ policy, change, logs = false }: {
  policy: Policy; change: (patch: Partial<Policy>) => void; logs?: boolean
}) {
  const { t } = useTranslation('privacy')
  const id = useId()
  const items = [
    ['secrets', undefined],
    ['personal', t('personalHint')],
    ...(policy.personal || policy.ner === 'optional' || policy.ner === 'required'
      ? [['names', t('optionalHint')], ['addresses', t('optionalHint')]] as const : []),
    ['infrastructure', undefined],
    ['no_restore', t('restoreHint')],
    ...(logs ? [['store', t('storeHint')] as const] : []),
  ] as const
  return items.map(([key, help]) => {
    if (key === 'names' || key === 'addresses') {
      const { kind, field } = optionalPersonal[key]
      const fixed = !!policy.actions?.[kind]?.action
      return (
        <div key={key} className="flex items-center justify-between gap-3 border-l pl-4 text-sm">
          <span className="flex items-center gap-1">
            <label htmlFor={id + key}>{t(key)}</label>
            <Help label={t('helpFor', { name: t(key) })}>{fixed ? t('actionOverride', { kind }) : help}</Help>
          </span>
          <Switch id={id + key} disabled={fixed} checked={includesPersonal(policy, key)}
            onCheckedChange={on => change({ [field]: !on })} />
        </div>
      )
    }
    return (
      <div key={key} className="flex items-center justify-between gap-3 text-sm">
        <span className="flex items-center gap-1">
          <label htmlFor={id + key} className="cursor-pointer">{t(key)}</label>
          {help && <Help label={t('helpFor', { name: t(key) })}>{help}</Help>}
        </span>
        <Switch id={id + key}
          checked={key === 'store' ? policy.retention === 'sanitized' : key === 'no_restore' ? !policy.no_restore : !!policy[key]}
          onCheckedChange={on => change(key === 'store' ? { retention: on ? 'sanitized' : 'metadata' }
            : { [key]: key === 'no_restore' ? !on : on })} />
      </div>
    )
  })
}

function UncheckedContent({ policy, change }: {
  policy: Policy
  change: (patch: Partial<Policy>) => void
}) {
  const { t } = useTranslation('privacy')
  const allowed = policy.allow_unchecked ?? []
  return (
    <PrivacySection icon={AlertCircle}
      title={t('unchecked') + ' · ' + (allowed.length ? t('uncheckedCount', { count: allowed.length }) : t('rejectAll'))}>
      <p className="text-xs leading-relaxed text-muted-foreground">{t('uncheckedHint')}</p>
      {uncheckedKinds.map(kind => (
        <label key={kind} className="flex cursor-pointer items-center justify-between gap-2 text-sm">
          {t(`reason.${kind}`)}
          <Switch checked={allowed.includes(kind)} onCheckedChange={on =>
            change({ allow_unchecked: on ? [...allowed, kind] : allowed.filter(k => k !== kind) })} />
        </label>
      ))}
      {!!allowed.length && <p className="mt-2 text-xs leading-relaxed text-amber-800 dark:text-amber-300">{t('uncheckedWarning')}</p>}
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
export function ProtectionPreset({ policy, change }: {
  policy: Policy
  change: (patch: Partial<Policy>) => void
}) {
  const { t } = useTranslation('privacy')
  const selected = presetOf(policy)
  return (
    <div className="grid min-w-0 gap-1.5">
      <span className="text-sm font-medium">{t('preset')}</span>
      <Choice label={t('preset')} value={selected}
        options={[...Object.keys(presets) as (keyof typeof presets)[], ...(selected === 'customPreset' ? [selected] as const : [])].map(k => [k, t(k)])}
        onChange={v => { if (v in presets) change(presets[v as keyof typeof presets]) }} />
      {selected === 'strict' && <span className="text-xs text-muted-foreground">{t('strictHint')}</span>}
      <UncheckedContent policy={policy} change={change} />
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
  const settleRef = useRef<Animation | null>(null)
  const timerRef = useRef<number | null>(null)
  const resultRef = useRef<RefreshResult>(result)
  const wasLoadingRef = useRef(false)
  const [badge, setBadge] = useState<RefreshResult>('idle')

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current)
      timerRef.current = null
    }
  }, [])

  const showOutcome = useCallback((outcome: RefreshResult) => {
    clearTimer()
    if (outcome === 'idle') {
      setBadge('idle')
      return
    }
    setBadge(outcome)
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null
      setBadge('idle')
    }, REFRESH_RESULT_HOLD_MS[outcome])
  }, [clearTimer])

  useEffect(() => {
    resultRef.current = result
  }, [result])

  useEffect(() => {
    const icon = iconRef.current
    const wasLoading = wasLoadingRef.current
    wasLoadingRef.current = loading

    if (loading) {
      clearTimer()
      setBadge('idle')
      settleRef.current?.cancel()
      settleRef.current = null
      if (!icon || typeof icon.animate !== 'function' || prefersReducedMotion()) return
      spinRef.current?.cancel()
      spinRef.current = icon.animate(
        [{ transform: 'rotate(0deg)' }, { transform: 'rotate(360deg)' }],
        { duration: REFRESH_TURN_MS, iterations: Infinity, easing: 'linear' },
      )
      return
    }

    if (!wasLoading) return

    const outcome = resultRef.current
    const spin = spinRef.current
    spinRef.current = null

    if (spin && icon && typeof icon.animate === 'function' && !prefersReducedMotion()) {
      const elapsed = typeof spin.currentTime === 'number' ? spin.currentTime : 0
      const angle = ((elapsed % REFRESH_TURN_MS) / REFRESH_TURN_MS) * 360
      spin.cancel()
      const remaining = 360 - angle
      const settleMs = remaining < 24
        ? Math.max(90, (remaining / 360) * REFRESH_TURN_MS * 1.4)
        : Math.min(480, Math.max(200, (remaining / 360) * REFRESH_TURN_MS * 1.2))
      const settle = icon.animate(
        [{ transform: `rotate(${angle}deg)` }, { transform: 'rotate(360deg)' }],
        { duration: settleMs, easing: REFRESH_EASE_OUT },
      )
      settleRef.current = settle
      settle.onfinish = () => {
        if (settleRef.current !== settle) return
        settleRef.current = null
        showOutcome(resultRef.current)
      }
      return
    }

    spin?.cancel()
    showOutcome(outcome)
  }, [loading, clearTimer, showOutcome])

  useEffect(() => () => {
    spinRef.current?.cancel()
    settleRef.current?.cancel()
    clearTimer()
  }, [clearTimer])

  const state = loading ? 'loading' : badge
  const statusText = state === 'loading'
    ? (loadingLabel ?? label)
    : state === 'success'
      ? (successLabel ?? label)
      : state === 'error'
        ? (errorLabel ?? label)
        : ''
  const showResultIcon = state === 'success' || state === 'error'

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
        <RefreshCw
          ref={iconRef}
          aria-hidden="true"
          className={cn(
            'size-4 transition-[opacity,transform] duration-[180ms] ease-[cubic-bezier(0.22,1,0.36,1)]',
            showResultIcon ? 'scale-[0.86] opacity-0 motion-reduce:scale-100' : 'scale-100 opacity-100',
          )}
        />
        <Check
          aria-hidden="true"
          className={cn(
            'absolute inset-0 size-4 transition-[opacity,transform] duration-[180ms] ease-[cubic-bezier(0.22,1,0.36,1)]',
            state === 'success' ? 'scale-100 opacity-100' : 'scale-[0.86] opacity-0 motion-reduce:scale-100',
          )}
        />
        <AlertCircle
          aria-hidden="true"
          className={cn(
            'absolute inset-0 size-4 transition-[opacity,transform] duration-[180ms] ease-[cubic-bezier(0.22,1,0.36,1)]',
            state === 'error' ? 'scale-100 opacity-100' : 'scale-[0.86] opacity-0 motion-reduce:scale-100',
          )}
        />
      </span>
      <span className="sr-only" aria-live="polite">{statusText}</span>
    </Button>
  )
}
