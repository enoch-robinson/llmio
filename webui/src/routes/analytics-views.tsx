import { Fragment, type ReactNode } from "react"
import { useTranslation } from "react-i18next"
import { Link } from "react-router-dom"
import { ArrowDown, ArrowUp, ArrowUpRight, ChevronsUpDown } from "lucide-react"

import { ErrorTrendChart, FirstChunkHistogram } from "@/components/charts/trend-charts"
import { Panel } from "@/components/panel"
import { StatusMark } from "@/components/status-mark"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import {
  DIMENSIONS,
  dimensionFilterValues,
  dimensionGroups,
  ERROR_BAR_LIMIT,
  errorBarBase,
  errorBarWidth,
  errorViewMode,
  logDetailPath,
  logPath,
  groupByRequestName,
  groupByProvider,
  DEFAULT_MODEL_SORT,
  MODEL_DIMENSIONS,
  MODEL_SORT_KEYS,
  modelDimensionGroups,
  shortenLabel,
  statsRowNames,
  sortModelGroups,
  type AnalyticsFilter,
  type DimensionKey,
  type ModelDimension,
  type ModelSort,
  type ModelSortKey,
} from "@/lib/analytics"
import {
  formatCost,
  formatDurationMs,
  formatNumber,
  formatPercent,
  formatSeconds,
  formatTps,
} from "@/lib/format"
import type { ErrorGroup, GroupStat, LatencyStat, StatsResult, StatsLogRow } from "@/lib/api"

/** 无分母或无成功样本时的占位，不把"不适用"写成 0。 */
const DASH = "—"

type GroupMetric = ModelSortKey | "cacheHitRate" | "avgProxyMs"

/** 下钻表的字段顺序和对应的翻译键。模型表直接使用 MODEL_SORT_KEYS。 */
const BREAKDOWN_LABELS = {
  total: "total",
  successRate: "success_rate",
  avgTps: "avg_tps",
  maxTps: "max_tps",
  avgFirstChunkMs: "avg_first_chunk",
  p95FirstChunkMs: "p95_first_chunk",
  cacheHitRate: "cache_hit",
  totalTokens: "tokens",
  retries: "retries",
  avgProxyMs: "avg_proxy",
} as const satisfies Record<Exclude<GroupMetric, "cost">, string>

const breakdownKeys = Object.keys(BREAKDOWN_LABELS) as (keyof typeof BREAKDOWN_LABELS)[]

/** 展示按分母判断是否缺样本。排序对 0 的处理独立，见 isMissingModelMetric。 */
function groupReading(g: GroupStat, key: GroupMetric, kpi: StatsResult["kpi"], tps: (value: number) => string) {
  switch (key) {
    case "successRate":
      return g.success + g.error > 0 ? formatPercent(g.successRate) : DASH
    case "cacheHitRate":
      return g.prompt > 0 ? formatPercent(g.cacheHitRate) : DASH
    case "avgTps":
    case "maxTps":
      return g.success > 0 ? tps(g[key]) : DASH
    case "avgFirstChunkMs":
    case "p95FirstChunkMs":
    case "avgProxyMs":
      return g.success > 0 ? formatDurationMs(g[key]) : DASH
    case "cost":
      return kpi.mixedCurrency === true ? DASH : formatCost(g.cost, kpi.currency)
    default:
      return formatNumber(g[key])
  }
}

/** 平铺表只有一个无标题区段。联合维度保持组头顺序，排序只作用于组内。 */
function GroupTable({ kpi, nameColumn, sections, renderName, sorting }: {
  kpi: StatsResult["kpi"]
  nameColumn: string
  sections: { header?: string; rows: GroupStat[] }[]
  renderName: (group: GroupStat) => ReactNode
  sorting?: { sort: ModelSort; onSort: (key: ModelSortKey) => void }
}) {
  const { t } = useTranslation("analytics")
  const mixed = kpi.mixedCurrency === true
  const sort = mixed && sorting?.sort.key === "cost" ? DEFAULT_MODEL_SORT : sorting?.sort
  const keys = sorting ? MODEL_SORT_KEYS : breakdownKeys
  const tps = sorting ? formatTps : (value: number) => value.toFixed(1)
  return (
    <div className="overflow-x-auto">
      <Table className={sorting ? "min-w-[920px]" : "min-w-[960px]"}>
        <TableHeader>
          <TableRow>
            <TableHead>{nameColumn}</TableHead>
            {sorting && sort ? MODEL_SORT_KEYS.map((key) => (
              <SortableHead
                key={key}
                column={key}
                sort={sort}
                onSort={sorting.onSort}
                disabled={mixed && key === "cost"}
              />
            )) : breakdownKeys.map((key) => (
              <TableHead key={key} className="text-right">
                {t(`breakdown.columns.${BREAKDOWN_LABELS[key]}`)}
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {sections.map(({ header, rows }) => (
            <Fragment key={header ?? ""}>
              {header !== undefined && (
                <TableRow className="bg-muted/50 hover:bg-muted/50">
                  <TableHead scope="rowgroup" colSpan={keys.length + 1} className="max-w-[220px] font-medium">
                    <span className="block truncate" title={header}>{header}</span>
                  </TableHead>
                </TableRow>
              )}
              {(sort ? sortModelGroups(rows, sort) : rows).map((g) => (
                <TableRow key={g.name}>
                  <TableCell className="max-w-[220px]">{renderName(g)}</TableCell>
                  {keys.map((key) => (
                    <TableCell
                      key={key}
                      className="reading text-right"
                      title={!sorting && key === "totalTokens" ? t("breakdown.columns.tokens_title", {
                        prompt: formatNumber(g.prompt),
                        completion: formatNumber(g.completion),
                      }) : undefined}
                    >
                      {groupReading(g, key, kpi, tps)}
                    </TableCell>
                  ))}
                </TableRow>
              ))}
            </Fragment>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function DimensionPicker<D extends string>({ section, dimensions, value, onChange }: {
  section: "breakdown" | "models"
  dimensions: readonly D[]
  value: D
  onChange: (dimension: D) => void
}) {
  const { t } = useTranslation("analytics")
  return (
    <ToggleGroup
      type="single"
      variant="outline"
      value={value}
      onValueChange={(next) => {
        if (next) onChange(next as D)
      }}
      aria-label={t(`${section}.dimension_label`)}
      className="flex-wrap"
    >
      {dimensions.map((d) => (
        <ToggleGroupItem key={d} value={d} size="sm" className="px-2">
          {t(`analytics:${section}.dimensions.${d}` as never)}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
}

/** 下钻表保留服务端顺序，点行名切换对应的筛选值。 */
export function BreakdownView({
  stats,
  dimension,
  onDimension,
  filter,
  onToggleValue,
}: {
  stats: StatsResult
  dimension: DimensionKey
  onDimension: (d: DimensionKey) => void
  filter: AnalyticsFilter
  onToggleValue: (dim: DimensionKey, value: string) => void
}) {
  const { t } = useTranslation("analytics")
  const groups = dimensionGroups(stats, dimension)
  const selected = dimensionFilterValues(filter, dimension)

  function renderName({ name }: GroupStat) {
    const active = selected.includes(name)
    return (
      <button
        type="button"
        onClick={() => onToggleValue(dimension, name)}
        aria-pressed={active}
        title={t(active ? "breakdown.filter_off" : "breakdown.filter_on", { value: name })}
        className={
          active
            ? "block w-full truncate rounded-sm bg-primary px-1.5 py-0.5 text-left text-primary-foreground"
            : "block w-full truncate rounded-sm px-1.5 py-0.5 text-left hover:bg-accent"
        }
      >
        {dimension === "ua" ? shortenLabel(name) : name}
      </button>
    )
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <DimensionPicker
          section="breakdown"
          dimensions={DIMENSIONS}
          value={dimension}
          onChange={onDimension}
        />
        <span className="text-[11px] text-muted-foreground">{t("breakdown.row_hint")}</span>
      </div>

      <Panel title={t("breakdown.dimensions." + dimension as never)}>
        {groups.length === 0 ? (
          <p className="py-8 text-center text-sm text-muted-foreground">
            {t("breakdown.empty")}
          </p>
        ) : (
          <GroupTable
            kpi={stats.kpi}
            nameColumn={t("breakdown.columns.name")}
            sections={[{ rows: groups }]}
            renderName={renderName}
          />
        )}
      </Panel>
    </div>
  )
}

// ---------------------------------------------------------------------------
// 延迟
// ---------------------------------------------------------------------------

/**
 * 延迟视图。
 *
 * 分位数用**最近秩**定义（后端 `Percentile`），不是插值——两者在样本少时
 * 可以差出一整个档位。这不是可以省略的细节，因此写在面板说明里而不是注释里。
 *
 * TPS 与代理耗时只给读数不给图：样本量小的时候分布形状本身没有意义，
 * 而这两个量的"典型值 + 尾部"用四个数字就能说清。
 */
export function LatencyView({ stats }: { stats: StatsResult }) {
  const { t } = useTranslation("analytics")
  const fc = stats.latency.firstChunk
  const tpsUnit = t("latency.tps_unit")
  // 延迟与吞吐只在成功请求上统计；无成功样本时不把占位 0 当成读数
  const hasSuccess = stats.kpi.success > 0

  function readings(
    stat: LatencyStat,
    keys: Exclude<keyof LatencyStat, "histogram">[],
    format: (value: number) => string
  ) {
    return keys.map((key) => (
      <div key={key}>
        <div className="text-[11px] text-muted-foreground">{t(`latency.${key}`)}</div>
        <div className="reading text-sm font-medium">{hasSuccess ? format(stat[key]) : DASH}</div>
      </div>
    ))
  }

  return (
    <div className="flex flex-col gap-3">
      <Panel
        title={t("latency.distribution")}
        note={`${t("latency.samples", { count: fc.histogram?.total ?? 0 })} · ${t(
          "latency.histogram_note"
        )} · ${t("latency.percentile_note")}`}
      >
        <FirstChunkHistogram
          histogram={fc.histogram ?? { edges: [], counts: [], total: 0 }}
        />
        <div className="mt-3 grid grid-cols-3 gap-2 border-t border-border pt-3 sm:grid-cols-6">
          {readings(fc, ["p50", "p90", "p95", "p99", "avg", "max"], formatSeconds)}
        </div>
      </Panel>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <Panel title={t("latency.tps_title")}>
          <div>
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
              {readings(stats.latency.tps, ["avg", "p50", "p95", "max"], (v) => v.toFixed(1))}
            </div>
            {tpsUnit && <p className="mt-2 text-[11px] text-muted-foreground">{tpsUnit}</p>}
          </div>
        </Panel>

        <Panel title={t("latency.proxy_title")}>
          <div>
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
              {readings(stats.latency.proxyMs, ["avg", "p95"], formatDurationMs)}
            </div>
          </div>
        </Panel>
      </div>

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
        <Board
          title={t("latency.tps_board")}
          rows={stats.topTps}
          metric={(r) => `${r.tps.toFixed(1)} ${tpsUnit}`}
        />
        <Board
          title={t("latency.slowest_board")}
          rows={stats.slowest}
          metric={(r) => formatSeconds(r.firstChunkMs / 1000)}
        />
      </div>
    </div>
  )
}

/**
 * 单条请求榜。
 *
 * 与总览页的同名榜同形，但数据随筛选走——筛选之后"最慢的请求"是
 * 筛选后切片里的最慢，而不是全局最慢，这正是分析页需要的语义。
 */
export function Board({
  title,
  rows,
  metric,
}: {
  title: string
  rows: StatsLogRow[]
  metric: (row: StatsLogRow) => string
}) {
  const { t } = useTranslation("analytics")
  return (
    <Panel title={title}>
      {rows.length === 0 ? (
        <p className="py-4 text-center text-xs text-muted-foreground">
          {t("latency.board_empty")}
        </p>
      ) : (
        <ul className="space-y-1.5">
          {rows.map((r) => {
            const names = statsRowNames(r)
            const reading = metric(r)
            // 别名与上游模型名不同时补在模型名后面；括号即"同一件事的两个名字"
            const alias = names.requestName ? `（${names.requestName}）` : ""
            return (
              <li key={r.id}>
                <Link
                  to={logDetailPath(r.id)}
                  className="flex items-baseline justify-between gap-2 rounded-sm px-1 py-0.5 text-xs hover:bg-accent"
                >
                  <span className="min-w-0 flex-1 truncate" title={`${names.model}${alias} · ${r.provider}`}>
                    {names.model}
                    {alias ? <span className="text-muted-foreground">{alias}</span> : null}
                    <span className="text-muted-foreground"> · {r.provider}</span>
                  </span>
                  <span className="reading min-w-0 shrink truncate" title={reading}>
                    {reading}
                  </span>
                </Link>
              </li>
            )
          })}
        </ul>
      )}
    </Panel>
  )
}

// ---------------------------------------------------------------------------
// 错误
// ---------------------------------------------------------------------------

/**
 * 错误视图。
 *
 * 呈现方式按类别数切换：≤7 类用条形，>7 类改用表格（`errorViewMode`）。
 * 依据是分类色板只有 8 槽——第 9 个色相在色盲模拟下与已有槽位无法区分，
 * 而"折叠成其他"会把用户最需要看的少数大类淹掉。
 *
 * 条形只承载"比较"，数值、类别名、受影响范围一律用文字直给：
 * 灰色的条形对读屏用户等于不存在。
 */
export function ErrorsView({ stats }: { stats: StatsResult }) {
  const { t } = useTranslation("analytics")
  const groups = stats.errors
  const failedTotal = stats.kpi.failed

  if (groups.length === 0) {
    return (
      <Panel title={t("errors.title")}>
        <p className="py-8 text-center text-sm text-muted-foreground">
          {t("errors.empty")}
        </p>
      </Panel>
    )
  }

  const mode = errorViewMode(groups.length)
  const base = errorBarBase(groups)

  return (
    <div className="flex flex-col gap-3">
      <Panel title={t("errors.trend_title")}>
        <ErrorTrendChart data={stats.errorTrend} />
      </Panel>

      <Panel
        title={t("errors.title")}
        note={mode === "table" ? t("errors.table_note", { limit: ERROR_BAR_LIMIT }) : undefined}
      >
        {mode === "bars" ? (
          <ul className="space-y-3">
            {groups.map((g) => (
              <li key={g.code}>
                <div className="relative h-7 overflow-hidden rounded-sm bg-muted/50">
                  <div
                    className="absolute inset-y-0 left-0 bg-primary/25"
                    style={{ width: `${errorBarWidth(g.count, base)}%` }}
                    aria-hidden="true"
                  />
                  <div className="relative flex h-full items-center gap-2 px-2 text-xs">
                    <StatusMark status="error" label={g.type} />
                    <span className="reading ml-auto shrink-0">
                      {t("errors.count", { count: g.count })}
                    </span>
                  </div>
                </div>
                <ErrorScope group={g} failedTotal={failedTotal} />
              </li>
            ))}
          </ul>
        ) : (
          <div className="overflow-x-auto">
            <Table className="min-w-[720px]">
              <TableHeader>
                <TableRow>
                  <TableHead>{t("errors.columns.type")}</TableHead>
                  <TableHead className="text-right">{t("errors.columns.count")}</TableHead>
                  <TableHead className="text-right">{t("errors.columns.share")}</TableHead>
                  <TableHead>{t("errors.columns.providers")}</TableHead>
                  <TableHead>{t("errors.columns.models")}</TableHead>
                  <TableHead>{t("errors.columns.sample")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {groups.map((g) => (
                  <TableRow key={g.code}>
                    <TableCell>
                      <StatusMark status="error" label={g.type} />
                    </TableCell>
                    <TableCell className="reading text-right">
                      {formatNumber(g.count)}
                    </TableCell>
                    <TableCell className="reading text-right">
                      {sharePercent(g.count, failedTotal)}
                    </TableCell>
                    <TableCell className="max-w-[180px] truncate">
                      {countList(g.providers)}
                    </TableCell>
                    <TableCell className="max-w-[180px] truncate">{countList(g.models)}</TableCell>
                    <TableCell>
                      <SampleLink group={g} />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </Panel>
    </div>
  )
}

/** 类别 → 受影响范围 + 样本入口。条形与表格两种模式共用。 */
function ErrorScope({ group, failedTotal }: { group: ErrorGroup; failedTotal: number }) {
  const { t } = useTranslation("analytics")
  return (
    <div className="mt-1 flex flex-wrap gap-x-4 gap-y-0.5 text-[11px] text-muted-foreground">
      <span className="reading">{t("errors.share_hint", { percent: sharePercent(group.count, failedTotal) })}</span>
      {group.providers.length > 0 && (
        <span>
          {t("errors.affected_providers")}：{countList(group.providers)}
        </span>
      )}
      {group.models.length > 0 && (
        <span>
          {t("errors.affected_models")}：{countList(group.models)}
        </span>
      )}
      <SampleLink group={group} />
    </div>
  )
}

function SampleLink({ group }: { group: ErrorGroup }) {
  const { t } = useTranslation("analytics")
  const sample = group.samples[0]
  if (!sample) return null
  // 失败请求没有 ChatIO 行，所以跳的是日志页（按 id 收窄）而不是请求内容页
  return (
    <Link
      to={logPath(sample.id)}
      className="inline-flex items-center gap-1 text-primary underline-offset-2 hover:underline"
      title={sample.error}
    >
      {t("errors.view_log")}
      <ArrowUpRight className="size-3" aria-hidden="true" />
    </Link>
  )
}

/** "p1(3)、p2(1)"。空列表返回空串而不是"—"：调用方已按长度判断是否渲染。 */
function countList(items: { name: string; count: number }[]): string {
  return items.map((i) => `${i.name}(${i.count})`).join("、")
}

/** 占失败总数的百分比。总数为 0 时给 0 而不是 NaN。 */
function sharePercent(count: number, total: number): string {
  if (total <= 0) return formatPercent(0)
  return formatPercent((count / total) * 100)
}

// ---------------------------------------------------------------------------
// 模型性能
// ---------------------------------------------------------------------------

/** 联合维度的行名取自分量字段，兼容缺少分量的历史结果。 */
const modelLayouts = {
  model: { name: "name", note: "models.note_model", group: null },
  provider: { name: "provider", note: "models.note", group: null },
  modelProvider: { name: "provider", note: "models.note_joint", group: groupByRequestName },
  providerModel: { name: "model", note: "models.note_joint_provider_model", group: groupByProvider },
} as const

export function ModelsView({
  stats,
  sort,
  onSort,
  dimension,
  onDimension,
}: {
  stats: StatsResult
  sort: ModelSort
  onSort: (key: ModelSortKey) => void
  dimension: ModelDimension
  onDimension: (d: ModelDimension) => void
}) {
  const { t } = useTranslation("analytics")
  const groups = modelDimensionGroups(stats, dimension)
  const layout = modelLayouts[dimension]
  const empty = groups.length === 0
  function renderName(g: GroupStat) {
    const label = layout.group ? g[layout.name] ?? g.name : g.name
    return (
      <span className={`block truncate${layout.group ? " pl-8" : ""}`} title={label}>
        {label}
      </span>
    )
  }

  return (
    <Panel title={t("models.title")} note={empty ? undefined : t(layout.note)}>
      <div className="mb-3">
        <DimensionPicker
          section="models"
          dimensions={MODEL_DIMENSIONS}
          value={dimension}
          onChange={onDimension}
        />
      </div>
      {empty ? (
        <p className="py-8 text-center text-sm text-muted-foreground">{t("models.empty")}</p>
      ) : (
        <GroupTable
          kpi={stats.kpi}
          nameColumn={t(layout.name === "provider" ? "models.columns.provider" : "models.columns.name")}
          sections={layout.group?.(groups) ?? [{ rows: groups }]}
          renderName={renderName}
          sorting={{ sort, onSort }}
        />
      )}
    </Panel>
  )
}

/**
 * 可排序的表头单元。
 *
 * 当前排序列用 `aria-sort` 标在 `th` 上，而不是只画一个箭头：箭头对读屏用户
 * 等于不存在，而 `aria-sort` 是辅助技术读表时的标准信号——"正在按这列、这个方向排"。
 * 按钮本身的可读名就是列名，方向由 `aria-sort` 承载，因此箭头可以 `aria-hidden`。
 *
 * 未选中的列也给出 `aria-sort="none"`：省略与显式 none 在读屏器上表现不一致，
 * 显式写出来才能保证每列表头都有明确状态。
 */
function SortableHead({
  column,
  sort,
  onSort,
  disabled = false,
}: {
  column: ModelSortKey
  sort: ModelSort
  onSort: (key: ModelSortKey) => void
  disabled?: boolean
}) {
  const { t } = useTranslation("analytics")
  const active = !disabled && sort.key === column
  const ariaSort = active ? (sort.dir === "asc" ? "ascending" : "descending") : "none"
  const label = t(`models.columns.${column}` as never)
  const hint = disabled
    ? label
    : t(active ? `models.sort.${sort.dir}` : "models.sort.none", { column: label })

  return (
    <TableHead aria-sort={ariaSort} className="text-right">
      <button
        type="button"
        disabled={disabled}
        onClick={() => {
          if (!disabled) onSort(column)
        }}
        title={hint}
        className="ml-auto inline-flex items-center gap-1 rounded-sm px-1 hover:bg-accent disabled:cursor-not-allowed disabled:opacity-40 disabled:hover:bg-transparent"
      >
        {label}
        {active ? (
          sort.dir === "asc" ? (
            <ArrowUp className="size-3" aria-hidden="true" />
          ) : (
            <ArrowDown className="size-3" aria-hidden="true" />
          )
        ) : (
          <ChevronsUpDown className="size-3 opacity-40" aria-hidden="true" />
        )}
      </button>
    </TableHead>
  )
}
