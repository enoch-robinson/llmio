import { useEffect, useRef, useState } from 'react'
import { apiRequest } from '@/lib/api'
import { Button } from './ui/button'
import { ChevronDown, ClipboardList, Copy, Eye, EyeOff, Flag, ScanSearch } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { AuditSettings, Config, PrivacyEvent } from '@/lib/privacy'
import { copyAudit, groupHits, linkedHits, selectHits, type Selection, type Snippet } from '@/lib/privacy-audit-copy'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from './ui/collapsible'
import { Choice, PrivacySection } from './privacy-controls'
import { Card, CardContent, CardHeader, CardTitle } from './ui/card'
import { Switch } from './ui/switch'
import { Checkbox } from './ui/checkbox'
import { Badge } from './ui/badge'

export function AuditOptions({ config, change }: { config: Config; change: (next: Config) => void }) {
  const { t } = useTranslation('privacy')
  const audit = config.audit ?? {}
  const level = audit.level || 'counts'
  function update(fields: AuditSettings) {
    change({ ...config, audit: { ...audit, ...fields } })
  }
  function numberChoice(key: 'limit' | 'days' | 'context' | 'original_hours', label: string, fallback: number, values: number[]) {
    const value = audit[key] || fallback
    const options = [...new Set([...values, value])].sort((a, b) => a - b)
    return (
      <div className="grid min-w-0 gap-1.5">
        <span>{label}</span>
        <Choice label={label} value={String(value)} options={options.map(n => [String(n), String(n)])}
          onChange={v => update({ [key]: Number(v) })} />
      </div>
    )
  }
  return (
    <Card className="gap-3 py-5">
      <CardHeader className="px-4">
        <CardTitle className="flex items-center gap-2">
          <ClipboardList className="size-4 text-muted-foreground" />{t('auditLevel')}
        </CardTitle>
      </CardHeader>
      <CardContent className="grid min-w-0 gap-3 px-4 text-sm">
        <Choice label={t('auditLevel')} value={level}
          options={[['counts', t('auditCounts')], ['details', t('auditDetails')], ['context', t('auditContext')], ['original', t('auditOriginal')]]}
          onChange={v => update({ level: v as AuditSettings['level'] })} />
        <p className="text-xs leading-relaxed text-muted-foreground">{t(level === 'original' ? 'originalHint' : 'auditHint')}</p>
        {level !== 'counts' && <>
          <div className="grid grid-cols-2 gap-3">
            {numberChoice('days', t('detailDays'), 7, [1, 3, 7, 14, 30, 90])}
            {numberChoice('limit', t('detailLimit'), 32, [8, 16, 32, 64, 100])}
          </div>
          {level === 'original' && numberChoice('original_hours', t('originalHours'), 24, [1, 6, 12, 24, 48, 72, 168])}
          {(level === 'context' || level === 'original') && numberChoice('context', t('contextSize'), 24, [8, 16, 24, 40, 80])}
          <label className="flex items-center justify-between gap-3">
            {t('mergeHits')}
            <Switch checked={!audit.separate} onCheckedChange={v => update({ separate: !v })} />
          </label>
          <p className="text-xs leading-relaxed text-muted-foreground">
            {t('detailRetention', { n: Math.min(config.retention_days, audit.days || 7) })}
          </p>
        </>}
      </CardContent>
    </Card>
  )
}

function Original({ trace, index, until }: { trace: string; index: number; until: string }) {
  const { t } = useTranslation('privacy')
  const [open, setOpen] = useState(false)
  const [value, setValue] = useState<Snippet>()
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    if (!open) return
    const controller = new AbortController()
    const { signal } = controller
    function hide() {
      controller.abort()
      setValue(undefined)
      setOpen(false)
    }
    const timer = window.setTimeout(hide, Math.min(30_000, Date.parse(until) - Date.now()))
    document.addEventListener('visibilitychange', hide)
    apiRequest<Snippet>(`/privacy/events/${encodeURIComponent(trace)}/original/${index}`, { signal, cache: 'no-store' })
      .then(data => { if (!signal.aborted) setValue(data) })
      .catch(() => {
        if (!signal.aborted) {
          setFailed(true)
          hide()
        }
      })
    return () => {
      controller.abort()
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', hide)
    }
  }, [open, trace, index, until])

  return (
    <div className="grid min-w-0 gap-1">
      <Button type="button" variant="outline" size="sm" className="justify-self-start"
        aria-expanded={open} onClick={() => { setValue(undefined); setFailed(false); setOpen(!open) }}>
        {open ? <EyeOff /> : <Eye />}{t(open ? 'hideOriginal' : 'showOriginal')}
      </Button>
      {failed && <p role="alert" className="text-xs text-destructive">{t('originalUnavailable')}</p>}
      {open && (!value ? <span role="status">{t('loadingPrivacy')}</span> : <>
        <pre dir="auto" className="max-h-48 overflow-auto whitespace-pre-wrap rounded bg-muted p-2 text-xs [overflow-wrap:anywhere]">
          {value.before}<mark className="rounded-sm bg-primary text-primary-foreground">{value.match}{value.truncated && '…'}</mark>{value.after}
        </pre>
        <p className="text-xs text-muted-foreground">{t('autoHide')}{value.truncated && t('originalTruncated')}</p>
      </>)}
    </div>
  )
}

function Feedback({ trace, index, flag, onChange }: { trace: string; index: number; flag: boolean; onChange: () => void }) {
  const { t } = useTranslation('privacy')
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState(false)
  async function toggle() {
    setBusy(true)
    setFailed(false)
    try {
      await apiRequest(`/privacy/events/${encodeURIComponent(trace)}/feedback/${index}`, {
        method: 'PUT', body: JSON.stringify({ false_positive: !flag }),
      })
      onChange()
    } catch {
      setFailed(true)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="grid min-w-0 gap-1">
      <Button type="button" variant="outline" size="sm" className="justify-self-start"
        disabled={busy} aria-pressed={flag} onClick={toggle}>
        <Flag />{t(flag ? 'undoFeedback' : 'markFeedback')}
      </Button>
      {failed && <p role="alert" className="text-xs text-destructive">{t('feedbackError')}</p>}
    </div>
  )
}

export function OriginalCopyChoice({ until, checked, disabled, change }: {
  until: number; checked: boolean; disabled: boolean; change: (value: boolean) => void
}) {
  const { t } = useTranslation('privacy')
  const [expired, setExpired] = useState(false)
  useEffect(() => {
    let timer: number
    function check() {
      const remaining = until - Date.now()
      setExpired(!(remaining > 0))
      if (remaining > 0) timer = window.setTimeout(check, Math.min(remaining, 2_147_483_647))
      else change(false)
    }
    check()
    return () => window.clearTimeout(timer)
  }, [until, change])
  if (expired || !(until > Date.now())) return null
  return (
    <div className="grid min-w-0 gap-1 text-sm">
      <label className="flex cursor-pointer items-center gap-2">
        <Checkbox checked={checked} disabled={disabled} onCheckedChange={value => change(value === true)} />
        {t('copyWithOriginal')}
      </label>
      {checked && <p role="status" className="text-xs leading-relaxed text-status-warning-ink">{t('copyOriginalRisk')}</p>}
    </div>
  )
}

export function AuditHits({ row }: { row: PrivacyEvent }) {
  return <RecordHits key={JSON.stringify([row.trace, row.false_positives, row.original_until, row.original_count, row.details_until])} row={row} />
}

function RecordHits({ row }: { row: PrivacyEvent }) {
  const { t } = useTranslation('privacy')
  const category = (kind: string) => t(`category.${kind}`, { defaultValue: kind })
  const [marked, setMarked] = useState(row.false_positives ?? [])
  const [includeOriginals, setIncludeOriginals] = useState(false)
  const until = Math.min(Date.parse(row.original_until ?? ''), row.details_until ? Date.parse(row.details_until) : Infinity)
  const active = useRef<{ controller: AbortController; id: string } | null>(null)
  type Message = Awaited<ReturnType<typeof copyAudit>> | 'copyBusy' | 'copyFailed' | 'copyCancelled'
  const [notice, setNotice] = useState<{ id: string; message: Message }>()
  useEffect(() => () => active.current?.controller.abort(), [])

  async function copy(id: string, selection: Selection) {
    if (active.current) return
    const controller = new AbortController()
    active.current = { controller, id }
    setIncludeOriginals(false)
    setNotice({ id, message: 'copyBusy' })
    try {
      const message = await copyAudit(row, selection, marked, t('agentPrompt'), controller.signal, includeOriginals)
      if (!controller.signal.aborted) setNotice({ id, message })
    } catch {
      if (!controller.signal.aborted) {
        controller.abort()
        setNotice({ id, message: 'copyFailed' })
      }
    } finally {
      if (active.current?.controller === controller) active.current = null
    }
  }

  function copyButton(id: string, label: string, selection: Selection) {
    const message = notice?.id === id ? notice.message : undefined
    return (
      <div className="flex min-w-0 flex-wrap items-center gap-1.5">
        <Button type="button" size="sm" variant="outline" aria-disabled={notice?.message === 'copyBusy' || undefined}
          disabled={selection.scope === 'false_positives' && !selection.entries.length}
          className="h-auto min-h-8 max-w-full whitespace-normal break-normal py-1 aria-disabled:opacity-50"
          onClick={() => copy(id, selection)}>
          <Copy />{label}
          {includeOriginals && <span className="text-status-warning-ink">{t('copyOriginalTag')}</span>}
        </Button>
        {message && <span role={message === 'copyFailed' ? 'alert' : 'status'}
          className={`text-xs break-normal ${message === 'copyFailed' ? 'text-destructive' : 'text-muted-foreground'}`}>
          {t(message)}
        </span>}
      </div>
    )
  }

  const links = linkedHits(row)
  function location({ hit, index }: Selection['entries'][number]) {
    const members = links.get(index)
    const secondary = members && members[0].index !== index
    const others = secondary ? [] : members?.slice(1) ?? []
    return (
      <div key={index} className="grid min-w-0 gap-1.5 not-first:border-t not-first:pt-3">
        <div className="flex flex-wrap items-center gap-2">
          {secondary ? <Badge variant="outline">{category(hit.kind)}</Badge> : <code>#{hit.value} {hit.preview}</code>}
          {hit.count > 1 && <span>× {hit.count}</span>}
          <Badge variant="secondary">{t(hit.action)}</Badge>
        </div>
        <div className="text-xs">{hit.policy} · {hit.rule.startsWith('custom:')
          ? t('auditCustom', { n: hit.rule.slice(7) })
          : t(`detector.${hit.rule}`, { defaultValue: hit.rule })}</div>
        {!secondary && <div className="text-xs text-muted-foreground">
          {hit.role && <span>{hit.role} · </span>}
          <code dir="ltr">{hit.path}</code> · {t('byteOffset', { n: hit.offset })}
        </div>}
        {hit.score != null && hit.evidence?.length ? (
          <div className="flex flex-wrap items-center gap-1.5 text-xs">
            <span className="tabular-nums">{t('evidenceScore', { score: hit.score })}</span>
            {hit.evidence.map(reason => (
              <Badge key={reason} variant="outline">{t(`evidence.${reason}`, { defaultValue: reason })}</Badge>
            ))}
          </div>
        ) : null}
        {hit.context && <code className="whitespace-pre-wrap rounded bg-muted p-2 text-xs">{hit.context}</code>}
        <div className="flex flex-wrap items-start gap-2">
          {copyButton(`hit:${index}`, t('copyOneAgent'), selectHits('single', [{ hit, index }, ...others]))}
          {row.details_until && <Feedback trace={row.trace} index={index} flag={marked.includes(index)}
            onChange={() => {
              setIncludeOriginals(false)
              setMarked(prev => prev.includes(index) ? prev.filter(i => i !== index) : [...prev, index])
              if (active.current?.id === 'marked') {
                active.current.controller.abort()
                active.current = null
                setNotice({ id: 'marked', message: 'copyCancelled' })
              } else setNotice(prev => prev?.id === 'marked' ? undefined : prev)
            }} />}
        </div>
        {row.original_until && index < (row.original_count ?? 0) &&
          <Original trace={row.trace} index={index} until={row.original_until} />}
        {!!others.length && <Collapsible>
          <CollapsibleTrigger asChild>
            <Button type="button" size="sm" variant="ghost" className="group h-auto max-w-full flex-wrap whitespace-normal">
              <ChevronDown className="group-data-[state=open]:rotate-180" />
              {t('relatedHits')}
              {others.map(entry => <Badge key={entry.index} variant="outline">
                {marked.includes(entry.index) && <Flag />}{category(entry.hit.kind)}
              </Badge>)}
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent className="grid min-w-0 gap-3 pt-2">{others.map(location)}</CollapsibleContent>
        </Collapsible>}
      </div>
    )
  }

  const counts: Record<string, number> = JSON.parse(row.counts || '{}') ?? {}
  const hasHits = Object.keys(counts).length > 0
  const entries = hasHits ? (row.details ?? []).map((hit, index) => ({ hit, index })) : []
  const selected = entries.filter(entry => marked.includes(entry.index))
  return (
    <div className="grid min-w-0 gap-2">
      <p className="text-xs leading-relaxed break-normal text-muted-foreground">{t('copyAgentHint')}</p>
      {!!entries.length && (row.original_count ?? 0) > 0 && <OriginalCopyChoice until={until}
        checked={includeOriginals} disabled={notice?.message === 'copyBusy'} change={setIncludeOriginals} />}
      {copyButton('all', t(entries.length ? 'copyAllAgent' : 'copySummaryAgent'), { scope: 'all', counts, entries })}
      {!!entries.length && copyButton('marked', t('copyMarkedAgent', { n: selected.length }), selectHits('false_positives', selected))}
      {!!selected.length && <p role="status" className="text-xs text-muted-foreground">{t('feedbackHint')}</p>}
      {!hasHits ? <span>—</span> : !entries.length ? <>
        {Object.entries(counts).map(([kind, n]) => `${category(kind)} × ${n}`).join(', ')}
        <p className="mt-1 text-xs text-muted-foreground">{t('noDetails')}</p>
      </> : Object.entries(counts).map(([kind, n]) => {
        const group = entries.filter(({ hit }) => hit.kind === kind)
        const primary = group.filter(({ index }) => !links.has(index) || links.get(index)?.[0].index === index)
        const elsewhere = new Set(group.flatMap(({ index }) => {
          const first = links.get(index)?.[0]
          return first && first.index !== index ? [first.hit.kind] : []
        }))
        const missing = n - group.reduce((total, { hit }) => total + hit.count, 0)
        return (
          <PrivacySection key={kind} icon={ScanSearch} title={`${category(kind)} × ${n}`}>
            {copyButton(`kind:${kind}`, t('copyKindAgent'), { scope: 'category', counts: { [kind]: n }, entries: group })}
            {!!elsewhere.size && <p className="text-xs text-muted-foreground">
              {t('linkedUnder', { kinds: [...elsewhere].map(category).join(', ') })}
            </p>}
            {groupHits(primary).map(({ entries: members, count }) => {
              const [first, ...rest] = members
              const flags = rest.flatMap(entry => links.get(entry.index) ?? [entry]).filter(({ index }) => marked.includes(index)).length
              return (
                <div key={first.index} className="grid min-w-0 gap-2 border-t pt-3">
                  {rest.length > 0 && <div className="flex flex-wrap items-center gap-2 text-xs">
                    <Badge variant="secondary">{t('groupTotal', { n: count })}</Badge>
                    {flags > 0 && <span>{t('moreMarked', { n: flags })}</span>}
                  </div>}
                  {location(first)}
                  {rest.length > 0 && <Collapsible>
                    <CollapsibleTrigger asChild>
                      <Button type="button" size="sm" variant="ghost" className="group">
                        <ChevronDown className="group-data-[state=open]:rotate-180" />
                        {t('moreLocations', { n: rest.length })}
                      </Button>
                    </CollapsibleTrigger>
                    <CollapsibleContent className="grid min-w-0 gap-3 pt-2">
                      {rest.map(location)}
                    </CollapsibleContent>
                  </Collapsible>}
                </div>
              )
            })}
            {missing > 0 && <p className="border-t p-3 text-xs text-muted-foreground">{t('detailOmitted', { n: missing })}</p>}
          </PrivacySection>
        )
      })}
      {!!entries.length && <p className="text-xs leading-relaxed text-muted-foreground">{t('detailLegend')}</p>}
    </div>
  )
}
