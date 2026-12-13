import { useId, type ReactNode } from 'react'
import { ChevronDown, CircleHelp, Eye, ShieldCheck, ShieldOff, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import { presetOf, presets, type Policy } from '@/lib/privacy'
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
    ['personal', undefined],
    ['infrastructure', undefined],
    ['no_restore', t('restoreHint')],
    ...(logs ? [['store', t('storeHint')] as const] : []),
  ] as const
  return items.map(([key, help]) => (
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
  ))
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
    </div>
  )
}
