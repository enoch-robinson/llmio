import { useEffect, useState } from 'react'
import { apiRequest } from '@/lib/api'
import { Button } from './ui/button'
import { ClipboardList, Eye, EyeOff, Flag, ScanSearch } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { AuditSettings, Config, PrivacyEvent } from '@/lib/privacy'
import { Choice, PrivacySection } from './privacy-controls'
import { Card, CardContent, CardHeader, CardTitle } from './ui/card'
import { Switch } from './ui/switch'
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

type Snippet = { before: string; match: string; after: string; truncated?: boolean }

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

function Feedback({ trace, index, marked }: { trace: string; index: number; marked: boolean }) {
  const { t } = useTranslation('privacy')
  const [flag, setFlag] = useState(marked)
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState(false)
  async function toggle() {
    setBusy(true)
    setFailed(false)
    try {
      await apiRequest(`/privacy/events/${encodeURIComponent(trace)}/feedback/${index}`, {
        method: 'PUT', body: JSON.stringify({ false_positive: !flag }),
      })
      setFlag(!flag)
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
      {flag && <p role="status" className="text-xs text-muted-foreground">{t('feedbackHint')}</p>}
    </div>
  )
}

export function AuditHits({ row }: { row: PrivacyEvent }) {
  const { t } = useTranslation('privacy')
  const counts: Record<string, number> = JSON.parse(row.counts || '{}') ?? {}
  const hits = row.details ?? []
  if (!Object.keys(counts).length) return <>—</>
  if (!hits.length) return (
    <>
      {Object.entries(counts).map(([kind, n]) => `${kind} × ${n}`).join(', ')}
      <p className="mt-1 text-xs text-muted-foreground">{t('noDetails')}</p>
    </>
  )
  return (
    <div className="grid min-w-0 gap-2">
      {Object.entries(counts).map(([kind, n]) => {
        const group = hits.flatMap((hit, index) => hit.kind === kind ? [{ hit, index }] : [])
        const missing = n - group.reduce((total, { hit }) => total + hit.count, 0)
        return (
          <PrivacySection key={kind} icon={ScanSearch} title={`${kind} × ${n}`}>
            {group.map(({ hit, index }) => (
              <div key={index} className="grid min-w-0 gap-1.5 not-first:border-t not-first:pt-3">
                <div className="flex flex-wrap items-center gap-2">
                  <code>#{hit.value} {hit.preview}</code>
                  {hit.count > 1 && <span>× {hit.count}</span>}
                  <Badge variant="secondary">{t(hit.action)}</Badge>
                </div>
                <div className="text-xs">{hit.policy} · {hit.rule.startsWith('custom:')
                  ? t('auditCustom', { n: hit.rule.slice(7) })
                  : t(`detector.${hit.rule}`, { defaultValue: hit.rule })}</div>
                <div className="text-xs text-muted-foreground">
                  {hit.role && <span>{hit.role} · </span>}
                  <code dir="ltr">{hit.path}</code> · {t('byteOffset', { n: hit.offset })}
                </div>
                {hit.score != null && hit.evidence?.length ? (
                  <div className="flex flex-wrap items-center gap-1.5 text-xs">
                    <span className="tabular-nums">{t('evidenceScore', { score: hit.score })}</span>
                    {hit.evidence.map(reason => (
                      <Badge key={reason} variant="outline">{t(`evidence.${reason}`, { defaultValue: reason })}</Badge>
                    ))}
                  </div>
                ) : null}
                {hit.context && <code className="whitespace-pre-wrap rounded bg-muted p-2 text-xs">{hit.context}</code>}
                {row.details_until && <Feedback trace={row.trace} index={index} marked={row.false_positives?.includes(index) ?? false} />}
                {row.original_until && index < (row.original_count ?? 0) &&
                  <Original trace={row.trace} index={index} until={row.original_until} />}
              </div>
            ))}
            {missing > 0 && <p className="border-t p-3 text-xs text-muted-foreground">{t('detailOmitted', { n: missing })}</p>}
          </PrivacySection>
        )
      })}
      <p className="text-xs leading-relaxed text-muted-foreground">{t('detailLegend')}</p>
    </div>
  )
}
