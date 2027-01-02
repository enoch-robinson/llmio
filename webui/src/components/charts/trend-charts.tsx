import { useMemo } from "react"
import { useTranslation } from "react-i18next"
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  XAxis,
  YAxis,
} from "recharts"

import {
  ChartContainer,
  ChartLegend,
  ChartLegendContent,
  ChartTooltip,
  ChartTooltipContent,
  type ChartConfig,
} from "@/components/ui/chart"
import { bucketLabelFormatter, compactNumber, currencySymbol, formatCost } from "@/lib/format"
import { seriesVar } from "@/lib/palette"
import type { Histogram, TrendPoint } from "@/lib/api"

type TrendProps = {
  data: TrendPoint[]
  config: ChartConfig
} & (
  | { kind: "requests" | "tokens" | "errors" }
  | { kind: "cost"; currency: string }
)

function TrendChart({ data, config, ...trend }: TrendProps) {
  const label = useMemo(() => bucketLabelFormatter(data), [data])
  const errors = trend.kind === "errors"
  const bars = errors || trend.kind === "requests"
  const Chart = bars ? BarChart : AreaChart
  const series = Object.entries(config)
  const height = errors ? "h-[180px]" : "h-[220px]"
  const prefix = trend.kind === "cost" ? currencySymbol(trend.currency) : ""

  return (
    <ChartContainer config={config} className={`aspect-auto ${height} w-full`}>
      <Chart data={data} margin={{ top: 8, right: 8, bottom: 0, left: 0 }}>
        <CartesianGrid vertical={false} stroke="var(--border)" strokeWidth={1} />
        <XAxis
          dataKey="ts"
          tickLine={false}
          axisLine={false}
          tickMargin={8}
          minTickGap={24}
          tickFormatter={label}
        />
        <YAxis
          tickLine={false}
          axisLine={false}
          width={errors ? 36 : 44}
          allowDecimals={!errors}
          tickFormatter={(value: number) => prefix + compactNumber(value)}
        />
        <ChartTooltip
          content={
            <ChartTooltipContent
              labelFormatter={(value) => label(Number(value))}
              formatter={trend.kind === "cost" ? (value, name, item) => (
                <>
                  <div
                    className="h-2.5 w-2.5 shrink-0 rounded-[2px]"
                    style={{ background: item.color }}
                  />
                  <div className="flex flex-1 items-center justify-between leading-none">
                    <span className="text-muted-foreground">{name}</span>
                    <span className="text-foreground font-mono font-medium tabular-nums">
                      {formatCost(Number(value), trend.currency)}
                    </span>
                  </div>
                </>
              ) : undefined}
            />
          }
        />
        {series.length > 1 && <ChartLegend content={<ChartLegendContent />} />}
        {series.map(([key, { color }], index) => bars ? (
          <Bar
            key={key}
            dataKey={key}
            stackId={errors ? undefined : "req"}
            fill={color}
            maxBarSize={24}
            radius={index === series.length - 1 ? [4, 4, 0, 0] : 0}
          />
        ) : (
          <Area
            key={key}
            type="monotone"
            dataKey={key}
            stackId={trend.kind === "tokens" ? "tok" : undefined}
            stroke={color}
            fill={color}
            fillOpacity={0.1}
            strokeWidth={2}
          />
        ))}
      </Chart>
    </ChartContainer>
  )
}

/** 请求数与 Token 量级不同，分图单轴。成功、失败、在途互斥，堆叠后柱高即总请求数。 */
export function RequestTrendChart({ data }: { data: TrendPoint[] }) {
  const { t } = useTranslation("home")
  const config = {
    success: { label: t("trend.success"), color: seriesVar(5) },
    error: { label: t("trend.error"), color: seriesVar(7) },
    running: { label: t("trend.running"), color: seriesVar(3) },
  }
  return <TrendChart kind="requests" data={data} config={config} />
}

export function TokenTrendChart({ data }: { data: TrendPoint[] }) {
  const { t } = useTranslation("home")
  // prompt 含缓存读，因此画"非缓存输入 + 缓存读 + 输出"三者，避免重复计入缓存。
  const series = useMemo(
    () => data.map((p) => ({ ...p, freshPrompt: Math.max(0, p.prompt - p.cached) })),
    [data]
  )
  const config = {
    freshPrompt: { label: t("trend.input"), color: seriesVar(0) },
    cached: { label: t("trend.cached"), color: seriesVar(2) },
    completion: { label: t("trend.output"), color: seriesVar(1) },
  }
  return <TrendChart kind="tokens" data={series} config={config} />
}

/** 单桶成本常在 0.01 量级，轴用币种符号和紧凑数，提示框保留四位小数。 */
export function CostTrendChart({ data, currency, byCurrency = false }: {
  data: TrendPoint[]
  currency: string
  byCurrency?: boolean
}) {
  const { t } = useTranslation("home")
  const series = useMemo(() => byCurrency ? data.map((point) => {
    const costs = point.costByCurrency
    return { ...point, cost: costs && Object.hasOwn(costs, currency) ? costs[currency] : 0 }
  }) : data, [data, currency, byCurrency])
  const config = { cost: { label: t("trend.cost"), color: seriesVar(4) } }
  return <TrendChart key={currency} kind="cost" data={series} currency={currency} config={config} />
}

export function ErrorTrendChart({ data }: { data: TrendPoint[] }) {
  const { t } = useTranslation("analytics")
  const config = { error: { label: t("errors.columns.count"), color: seriesVar(7) } }
  return <TrendChart kind="errors" data={data} config={config} />
}

/**
 * 首包耗时分布直方图。
 *
 * 桶是**固定的**（而不是按分位数动态分箱）：固定的桶让相邻两天的图可直接比较，
 * 动态分箱会让同一个桶在不同时间代表不同区间，读者无法建立稳定认知。
 *
 * 着色用**单一顺序色阶**而非红/绿阈值：把连续量按阈值染成对立色，等于把
 * "多少"伪装成"好坏"，且红绿对立对色盲用户失效。真正的阈值告警应另外呈现。
 */
export function FirstChunkHistogram({ histogram }: { histogram: Histogram }) {
  const { t } = useTranslation("home")

  const bins = useMemo(() => {
    const { edges, counts } = histogram
    const labels = edges.map((e, i) =>
      i === edges.length - 1 ? `≥${e}s` : `${e}–${edges[i + 1]}s`
    )
    // 丢弃尾部连续为空的高耗时桶，避免空桶把横轴拉长
    let last = counts.length - 1
    while (last > 0 && counts[last] === 0) last--
    return labels.slice(0, last + 1).map((label, i) => ({ label, count: counts[i], i }))
  }, [histogram])

  const config = { count: { label: t("latency.count") } } satisfies ChartConfig

  return (
    <ChartContainer config={config} className="aspect-auto h-[200px] w-full">
      <BarChart data={bins} margin={{ top: 8, right: 8, bottom: 0, left: 0 }}>
        <CartesianGrid vertical={false} stroke="var(--border)" strokeWidth={1} />
        <XAxis dataKey="label" tickLine={false} axisLine={false} tickMargin={8} />
        <YAxis
          tickLine={false}
          axisLine={false}
          width={36}
          allowDecimals={false}
          tickFormatter={(v: number) => compactNumber(v)}
        />
        <ChartTooltip content={<ChartTooltipContent hideLabel />} />
        {/* 顺序色阶：桶越靠后（越慢）颜色越深，用单一色相表达量级 */}
        <Bar dataKey="count" maxBarSize={24} radius={[4, 4, 0, 0]}>
          {bins.map((b) => (
            <Cell key={b.label} fill={seqFor(b.i, bins.length)} />
          ))}
        </Bar>
      </BarChart>
    </ChartContainer>
  )
}

/** 桶索引 → 顺序色阶的一级（1-5）。 */
function seqFor(index: number, total: number): string {
  if (total <= 1) return "var(--seq-3)"
  const step = 1 + Math.round((index / (total - 1)) * 4)
  return `var(--seq-${Math.min(5, Math.max(1, step))})`
}
