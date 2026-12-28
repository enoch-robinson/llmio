import { apiRequest } from '@/lib/api'
import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from 'recharts'
import { ChartContainer, ChartLegend, ChartLegendContent, ChartTooltip, ChartTooltipContent } from '@/components/ui/chart'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Button } from '@/components/ui/button'
import { Choice } from '@/components/privacy-controls'
import { seriesVar } from '@/lib/palette'
import { inspectionTime, routeLabel, type Route } from '@/lib/privacy'
import { usePrivacyCoverage } from '@/lib/use-privacy-coverage'

type Bucket = {
  label: string
  checked: number
  sensitive: number
  masked: number
  blocked: number
  uninspectable: number
  restored: number
  partial: number
  inspect_total: number
  peak: number
  fast: number
  medium: number
  slow: number
}
export type AuditStats = Bucket & {
  audit_lost: number
  log_queue_drops: number
  log_write_failures: number
  inspect_samples: number
  inspect_p50_us?: number
  inspect_p95_us?: number
  inspect_p99_us?: number
  daily?: Bucket[]
  ranking?: Bucket[]
  kinds?: { kind: string; hits: number }[]
  until: string
}
const panel = 'grid min-w-0 content-start gap-4 rounded-lg border p-4 text-sm'
const header = 'flex flex-wrap items-center justify-between gap-2 font-medium'
const average = (b: Bucket) => b.checked ? Math.round(b.inspect_total / b.checked) : null

function Distribution({ rows }: { rows: [string, number][] }) {
  const { t } = useTranslation('privacy')
  const total = rows.reduce((n, [, v]) => n + v, 0)
  if (!total) return <p className="text-muted-foreground">{t('empty')}</p>
  return <dl className="grid max-h-60 gap-3 overflow-auto tabular-nums">
    {rows.map(([name, n]) => <div key={name} className="grid grid-cols-[1fr_auto] gap-1">
      <dt className="break-all">{name}</dt>
      <dd>{n.toLocaleString()} · {(n * 100 / total).toFixed(1)}%</dd>
      <div className="col-span-2 h-1.5 overflow-hidden rounded-full bg-muted">
        <div className="h-full bg-primary" style={{ width: `${n * 100 / total}%` }} />
      </div>
    </div>)}
  </dl>
}

type Drill = (field: string, value: string, slow?: boolean) => void

export function RouteCoverage({ routes, drill, refreshKey }: {
  routes: Route[]; drill: Drill; refreshKey?: string | number
}) {
  const { t } = useTranslation('privacy')
  const coverage = usePrivacyCoverage('association_ids',
    routes.map(r => ({ ID: r.id, Name: r.model, Status: r.enabled, ProviderID: r.provider_id })), refreshKey)
  const enabled = routes.filter(r => r.enabled)
  const missing = enabled.filter(r => !coverage(r.id).coverage?.enforce)
  const failed = enabled.some(r => coverage(r.id).failed)
  const pending = enabled.some(r => !coverage(r.id).coverage)
  return <section className={panel}>
    <h3 className={header}>{t('activeRoutes')}</h3>
    {failed ? t('error') : !enabled.length ? t('empty') : pending ? '…' : <>
      <p>{t('routeRatio', { count: enabled.length - missing.length, total: enabled.length })}</p>
      {missing.length > 0 && <div className="grid max-h-52 gap-1 overflow-auto">
        {missing.map(r => {
          const c = coverage(r.id).coverage!
          return <Button key={r.id} variant="ghost" className="h-auto min-w-0 justify-between whitespace-normal text-left"
            onClick={() => drill('association_id', String(r.id))}>
            <span className="min-w-0 break-all">#{r.id} · {routeLabel(r, t('backup'))}</span>
            <span className="text-muted-foreground">{c.conditional ? t('conditionalCoverage') : c.observe ? t('observe') : t('unconfigured')}</span>
          </Button>
        })}
      </div>}
    </>}
  </section>
}

export default function PrivacyAnalysis({ stats, days, drill }: {
  stats: AuditStats; days: string; drill: Drill
}) {
  const { t } = useTranslation('privacy')
  const [group, setGroup] = useState('model')
  const [rankings, setRankings] = useState<Record<string, Bucket[]>>({ model: stats.ranking ?? [] })
  const [failed, setFailed] = useState(false)
  const ranking = rankings[group]
  useEffect(() => {
    if (ranking) return
    const controller = new AbortController()
    const { signal } = controller
    const params = new URLSearchParams({ only: 'ranking', group, days, until: stats.until })
    apiRequest<Bucket[]>('/privacy/stats?' + params, { signal })
      .then(rows => { if (!signal.aborted) setRankings(prev => ({ ...prev, [group]: rows })) })
      .catch(() => { if (!signal.aborted) setFailed(true) })
    return () => controller.abort()
  }, [group, ranking, days, stats.until])
  const [metric, setMetric] = useState('volume')
  const dimensions: [string, string][] = [
    ['model', t('model')], ['provider_id', t('providerId')], ['key_id', t('key')], ['association_id', t('linkId')],
  ]
  const series = metric === 'volume' ? ['checked', 'sensitive', 'blocked', 'uninspectable'] as const : ['mean'] as const
  const config = Object.fromEntries(series.map((k, i) => [k, { label: t(k), color: seriesVar(i) }]))
  return <>
    <div className="grid min-w-0 gap-4 lg:grid-cols-[2fr_1fr]">
      <section className={panel}>
        <div className={header}>
          <h3>{t('daily')}</h3>
          <Choice className="w-44" label={t('daily')} value={metric} onChange={setMetric}
            options={[['volume', t('volume')], ['mean', t('mean')]]} />
        </div>
        <ChartContainer config={config} className="aspect-auto h-56 w-full">
          <BarChart data={stats.daily?.map(d => ({ ...d, mean: average(d) }))}>
            <CartesianGrid vertical={false} />
            <XAxis dataKey="label" tickFormatter={(v: string) => v.slice(5)} tickLine={false} axisLine={false} />
            <YAxis width={48} allowDecimals={false} tickLine={false} axisLine={false} />
            <ChartTooltip content={<ChartTooltipContent />} />
            <ChartLegend content={<ChartLegendContent />} />
            {series.map(k => (
              <Bar key={k} dataKey={k} fill={config[k].color} maxBarSize={22} isAnimationActive={false} />
            ))}
          </BarChart>
        </ChartContainer>
      </section>
      <section className={panel}>
        <h3 className={header}>{t('kindHits')}</h3>
        <Distribution rows={(stats.kinds ?? []).map(({ kind, hits }) => [t(`category.${kind}`, { defaultValue: kind }), hits])} />
      </section>
    </div>
    <section className={panel}>
      <div className={header}>
        <h3>{t('latency')} · {t('meanLabel')} {inspectionTime(average(stats))} · {t('peak')} {inspectionTime(stats.peak)}</h3>
        <Button variant="outline" size="sm" disabled={!stats.slow} onClick={() => drill('trace', '', true)}>{t('showSlow')}</Button>
      </div>
      <Distribution rows={[[ '< 100 µs', stats.fast ], ['100 – < 1,000 µs', stats.medium], ['≥ 1 ms', stats.slow]]} />
    </section>
    <section className={panel}>
      <div className={header}>
        <h3>{t('rank')}</h3>
        <Choice className="w-44" label={t('rank')} value={group} onChange={value => { setFailed(false); setGroup(value) }} options={dimensions} />
      </div>
      {failed && <p role="alert" className="text-destructive">{t('error')}</p>}
      {!ranking && !failed && <p role="status">…</p>}
      <Table className="tabular-nums">
        <TableHeader><TableRow>
          <TableHead>{dimensions.find(([k]) => k === group)?.[1]}</TableHead>
          {(['checked', 'sensitive', 'masked', 'blocked', 'uninspectable', 'meanLabel'] as const).map(k => <TableHead key={k} className="text-right">{t(k)}</TableHead>)}
        </TableRow></TableHeader>
        <TableBody>{ranking?.map(b => <TableRow key={b.label}>
          <TableCell>{b.label ? <Button variant="link" className="h-auto max-w-64 justify-start truncate p-0"
            onClick={() => drill(group, b.label)}>{group === 'model' ? b.label : '#' + b.label}</Button> : '—'}</TableCell>
          {[b.checked, b.sensitive, b.masked, b.blocked, b.uninspectable, inspectionTime(average(b))].map((n, i) =>
            <TableCell key={i} className="text-right">{n?.toLocaleString()}</TableCell>)}
        </TableRow>)}</TableBody>
      </Table>
    </section>
  </>
}
