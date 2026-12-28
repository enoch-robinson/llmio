import { useTranslation } from "react-i18next"
import { Brush, Loader2, PencilLine, Power, RefreshCw, Settings2 } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader } from "@/components/ui/card"
import { Meter } from "@/components/ui/meter"
import {
  itemOverrideKey,
  itemStyleOf,
  itemsOf,
  quotaStatusTone,
  round1,
  statusForQuota,
  renderItemText,
  resetHint,
  ringLayout,
  sourceTypeKey,
  styleOf,
  windowLabel,
  type QuotaChartStyle,
  type QuotaItem,
  type QuotaSource,
  type QuotaSourceResult,
  type QuotaViewPrefs,
} from "@/lib/quota"
import { formatClock } from "@/lib/format"
import { STATUS } from "@/lib/palette"
import { cn } from "@/lib/utils"

function CardAction({ label, icon: Icon, busy, disabled, onClick }: {
  label: string
  icon: typeof Brush
  busy?: boolean
  disabled?: boolean
  onClick: () => void
}) {
  return (
    <Button
      variant="ghost"
      size="icon"
      className="size-7"
      aria-label={label}
      title={label}
      disabled={busy || disabled}
      onClick={onClick}
    >
      {busy ? <Loader2 className="size-3.5 animate-spin" /> : <Icon className="size-3.5" />}
    </Button>
  )
}

export function QuotaCard({
  source,
  prefs,
  editable,
  refreshing,
  onRefresh,
  onEdit,
  onView,
  onEditItem,
}: {
  source: QuotaSourceResult
  prefs: QuotaViewPrefs
  editable: boolean
  refreshing: boolean
  onRefresh?: (id: string) => void
  onEdit: (source: QuotaSourceResult) => void
  onView: (source: QuotaSourceResult) => void
  onEditItem: (source: QuotaSourceResult, item: QuotaItem) => void
}) {
  const { t } = useTranslation(["quota", "common"])
  const srcOverride = prefs.overrides[source.id] ?? {}
  const srcName = srcOverride.name || source.name
  const note = srcOverride.note || source.note || ""

  const allItems = itemsOf(source)
  const visibleItems = allItems.filter(
    (it) => !prefs.overrides[itemOverrideKey(source.id, it.id)]?.hidden
  )
  const hiddenCount = allItems.length - visibleItems.length

  return (
    <Card className="flex min-w-0 flex-col [--card-inset:var(--space-related)]">
      <CardHeader className="gap-1.5">
        <div className="flex min-w-0 flex-wrap items-center gap-1.5">
          <span className={cn("size-2 shrink-0 rounded-full", marker(source.status)?.dot)} />
          <span className="min-w-0 truncate text-sm font-semibold" title={srcName}>
            {srcName}
          </span>
          <QuotaStatusBadge status={source.status} />
          <Badge variant="outline" className="font-normal">
            {t(`quota:${sourceTypeKey(source.type)}` as never, { defaultValue: source.type })}
          </Badge>
          {source.cached && (
            <Badge variant="secondary" className="font-normal">
              {t("card.cached")}
            </Badge>
          )}
          {hiddenCount > 0 && (
            <Badge variant="secondary" className="font-normal">
              {t("card.hidden_items", { count: hiddenCount, defaultValue: "{{count}} hidden" })}
            </Badge>
          )}

          <div className="ml-auto flex shrink-0 items-center gap-0.5">
            {source.latencyMs > 0 && (
              <span className="reading mr-1 text-xs text-muted-foreground">
                {t("card.latency", { ms: source.latencyMs })}
              </span>
            )}
            {editable && (
              <>
                <CardAction
                  label={t("card.refresh_one")}
                  icon={RefreshCw}
                  busy={refreshing}
                  disabled={!onRefresh}
                  onClick={() => onRefresh?.(source.id)}
                />
                <CardAction label={t("card.display_settings")} icon={Brush} onClick={() => onView(source)} />
                <CardAction label={t("card.source_settings")} icon={Settings2} onClick={() => onEdit(source)} />
              </>
            )}
          </div>
        </div>
      </CardHeader>

      <CardContent className="flex flex-col gap-3">
        {!source.ok ? (
          <div className="inset-surface rounded-md border border-status-critical/40 bg-status-critical/5 p-3">
            <p className="text-sm text-status-critical-ink">
              {firstLine(source.error) || t("error.load")}
            </p>
            {source.error && (
              <pre className="reading mt-1 max-h-24 overflow-auto text-xs break-all whitespace-pre-wrap text-muted-foreground">
                {source.error}
              </pre>
            )}
            {editable && (
              <Button
                variant="link"
                size="sm"
                className="h-auto px-0 text-xs"
                onClick={() => onEdit(source)}
              >
                {t("card.check_config")}
              </Button>
            )}
          </div>
        ) : (
          <>
            {source.warning && (
              <p className="text-xs text-status-warning-ink">{source.warning}</p>
            )}

            {visibleItems.length === 0 ? (
              <p className="py-3 text-center text-xs text-muted-foreground">
                {t("card.no_items")}
              </p>
            ) : (
              <QuotaChart
                style={styleOf(prefs, source.id)}
                items={visibleItems}
                showMeta={prefs.showMeta}
                prefs={prefs}
                sourceId={source.id}
                editable={editable}
                onEditItem={(it) => onEditItem(source, it)}
              />
            )}
          </>
        )}

        {(note || source.updatedAt > 0) && (
          <div className="mt-0.5 border-t border-dashed border-border pt-1.5 text-xs text-muted-foreground">
            {note || t("last_updated", { time: formatClock(source.updatedAt) })}
          </div>
        )}
      </CardContent>
    </Card>
  )
}

export function QuotaDisabledCard({
  source,
  prefs,
  editable,
  busy,
  onEnable,
  onEdit,
}: {
  source: QuotaSource
  prefs: QuotaViewPrefs
  editable: boolean
  busy: boolean
  onEnable: (source: QuotaSource) => void
  onEdit: (source: QuotaSource) => void
}) {
  const { t } = useTranslation(["quota", "common"])
  const srcName = prefs.overrides[source.id]?.name || source.name

  return (
    <Card
      data-slot="quota-disabled-card"
      className="flex min-w-0 flex-col border-dashed [--card-inset:var(--space-related)]"
    >
      <CardHeader className="gap-1.5">
        <div className="flex min-w-0 flex-wrap items-center gap-1.5">
          <span
            className="min-w-0 truncate text-sm font-semibold text-muted-foreground"
            title={srcName}
          >
            {srcName}
          </span>
          <Badge variant="secondary" className="font-normal">
            {t("card.disabled")}
          </Badge>
          <Badge variant="outline" className="font-normal">
            {t(`quota:${sourceTypeKey(source.type)}` as never, { defaultValue: source.type })}
          </Badge>

          {editable && (
            <div className="ml-auto flex shrink-0 items-center gap-0.5">
              <Button
                variant="outline"
                size="sm"
                className="h-7"
                disabled={busy}
                onClick={() => onEnable(source)}
              >
                {busy ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : (
                  <Power className="size-3.5" />
                )}
                {t("card.enable")}
              </Button>
              <CardAction
                label={t("card.source_settings")}
                icon={Settings2}
                disabled={busy}
                onClick={() => onEdit(source)}
              />
            </div>
          )}
        </div>
      </CardHeader>

      <CardContent className="flex flex-col gap-3">
        <p className="text-xs text-muted-foreground">{t("card.disabled_hint")}</p>
        {source.note && (
          <p className="border-t border-dashed border-border pt-1.5 text-xs text-muted-foreground">
            {source.note}
          </p>
        )}
      </CardContent>
    </Card>
  )
}

export function QuotaChart({
  style,
  items,
  showMeta,
  prefs,
  sourceId,
  editable,
  onEditItem,
}: {
  style: QuotaChartStyle
  items: QuotaItem[]
  showMeta: boolean
  prefs: QuotaViewPrefs
  sourceId: string
  editable: boolean
  onEditItem: (item: QuotaItem) => void
}) {
  const { t } = useTranslation("quota")

  const override = (it: QuotaItem) => prefs.overrides[itemOverrideKey(sourceId, it.id)]
  const labelOf = (it: QuotaItem) => override(it)?.label || it.label
  const textOf = (it: QuotaItem) => renderItemText(it, override(it)?.format)
  const meter = (it: QuotaItem) => it.percent !== null && (
    <Meter
      value={it.percent}
      fill={fillFor(it.percent)}
      trackLabel={`${labelOf(it)} ${percentText(it)}`}
    />
  )

  const resetOf = (it: QuotaItem) => {
    const hint = resetHint(it.resetAt, Date.now())
    if (!hint) return ""
    if (hint.kind === "due") return t("card.reset_due")
    return t(`card.reset_in_${hint.unit}s` as never, { n: hint.value })
  }

  const itemRow = (it: QuotaItem, extra?: React.ReactNode) => (
    <div key={it.id} className="group/item flex min-w-0 flex-col gap-1">
      <div className="flex min-w-0 items-center gap-2">
        <span className="min-w-0 flex-1 truncate text-[13px]" title={labelOf(it)}>
          {labelOf(it)}
        </span>
        <span className="reading shrink-0 text-[13px] font-semibold">{textOf(it)}</span>
        {editable && (
          <Button
            variant="ghost"
            size="icon"
            className="size-6 opacity-0 transition-opacity group-hover/item:opacity-100 focus-visible:opacity-100"
            aria-label={t("card.edit_item")}
            title={t("card.edit_item")}
            onClick={() => onEditItem(it)}
          >
            <PencilLine className="size-3" />
          </Button>
        )}
      </div>
      {extra}
      {showMeta && (
        <div className="flex flex-wrap gap-1 text-[11px] text-muted-foreground">
          {windowLabel(it.window) && <span>{windowLabel(it.window)}</span>}
          {resetOf(it) && <span>· {resetOf(it)}</span>}
          {it.extra?.note != null && <span>· {String(it.extra.note)}</span>}
        </div>
      )}
    </div>
  )

  if (style === "text" || style === "progress") {
    return (
      <div className={cn("flex flex-col", style === "text" ? "gap-1.5" : "gap-2")}>
        {items.map((it) => itemRow(it, style === "progress" ? meter(it) : (
          <div className="flex items-center gap-2">
            <span className="reading text-xs text-muted-foreground">{percentText(it)}</span>
            <QuotaStatusBadge status={it.status} compact />
          </div>
        )))}
      </div>
    )
  }

  if (style === "ring") {
    const { rings, rest } = ringLayout(prefs, sourceId, items)
    if (!rings.length) {
      return (
        <p className="py-3 text-center text-xs text-muted-foreground">
          {t("card.no_percent")}
        </p>
      )
    }
    return (
      <div className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-3">
          {rings.map((it) => {
            const pct = it.percent as number
            return (
              <div key={it.id} className="flex min-w-0 items-center gap-3">
                <UsageRing percent={pct} fill={fillFor(pct)} label={labelOf(it)} />
                <div className="min-w-0 flex-1">
                  <p className="truncate text-[13px] font-medium" title={labelOf(it)}>
                    {labelOf(it)}
                  </p>
                  <p className="reading text-sm font-semibold">{textOf(it)}</p>
                  <div className="mt-1 flex items-center gap-1.5">
                    <QuotaStatusBadge status={it.status} compact />
                    <span className="reading text-xs text-muted-foreground">
                      {t("card.bar_used", { percent: round1(pct) })}
                    </span>
                  </div>
                </div>
              </div>
            )
          })}
        </div>
        {rest.length > 0 && (
          <div className="flex flex-col gap-2 border-t border-dashed border-border pt-2">
            {rest.map((it) =>
              itemRow(it, itemStyleOf(prefs, sourceId, it.id) !== "text" && meter(it))
            )}
          </div>
        )}
      </div>
    )
  }

  const withPercent = items.filter((it) => it.percent !== null)
  const withoutPercent = items.filter((it) => it.percent === null)
  return (
    <div className="flex flex-col gap-2">
      {withPercent.length === 0 ? (
        <p className="py-2 text-center text-xs text-muted-foreground">
          {t("card.no_percent")}
        </p>
      ) : (
        <div className="flex flex-col gap-1.5">
          {withPercent.map((it) => (
            <div key={it.id} className="flex min-w-0 items-center gap-2">
              <span
                className="w-20 shrink-0 truncate text-[11px] text-muted-foreground"
                title={labelOf(it)}
              >
                {labelOf(it)}
              </span>
              <div className="min-w-0 flex-1">{meter(it)}</div>
              <span className="reading w-24 shrink-0 text-right text-xs">
                {textOf(it)}
              </span>
            </div>
          ))}
        </div>
      )}
      {withoutPercent.map((it) => itemRow(it))}
    </div>
  )
}

function UsageRing({
  percent,
  fill,
  label,
}: {
  percent: number
  fill: string
  label: string
}) {
  const clamped = Math.min(Math.max(percent, 0), 100)
  const r = 34
  const c = 2 * Math.PI * r
  return (
    <div data-slot="usage-ring" className="relative size-20 shrink-0">
      <svg viewBox="0 0 80 80" className="size-20 -rotate-90">
        <circle cx="40" cy="40" r={r} fill="none" stroke="var(--muted)" strokeWidth="8" />
        <circle
          cx="40"
          cy="40"
          r={r}
          fill="none"
          stroke={fill}
          strokeWidth="8"
          strokeLinecap="round"
          strokeDasharray={`${(clamped / 100) * c} ${c}`}
        />
      </svg>
      <span
        className="reading absolute inset-0 flex items-center justify-center text-sm font-semibold"
        aria-hidden="true"
      >
        {round1(clamped)}%
      </span>
      <span className="sr-only">{`${label} ${round1(clamped)}%`}</span>
    </div>
  )
}

export function QuotaStatusBadge({
  status,
  compact,
}: {
  status: QuotaSourceResult["status"]
  compact?: boolean
}) {
  const { t } = useTranslation("quota")
  return (
    <Badge
      variant="outline"
      className={cn(
        "gap-1 border-current/30 bg-transparent font-normal",
        quotaStatusTone(status),
        compact && "px-1.5 py-0 text-[11px]"
      )}
    >
      <svg viewBox="0 0 12 12" className="size-3 shrink-0" aria-hidden="true">
        {marker(status)?.glyph}
      </svg>
      {t(`quota:status.${status}` as never, { defaultValue: status })}
    </Badge>
  )
}

const markers = new Map([
  ["good", {
    dot: "bg-status-good",
    glyph: <circle cx="6" cy="6" r="5" fill="currentColor" />,
  }],
  ["warning", {
    dot: "bg-status-warning",
    glyph: <path d="M6 1 L11.2 10.5 H0.8 Z" fill="currentColor" />,
  }],
  ["critical", {
    dot: "bg-status-critical",
    glyph: <path d="M2 2 L10 10 M10 2 L2 10" stroke="currentColor" strokeWidth="2" />,
  }],
  ["muted", {
    dot: "bg-muted-foreground",
    glyph: <circle cx="6" cy="6" r="4.5" fill="none" stroke="currentColor" strokeWidth="1.5" strokeDasharray="2 1.5" />,
  }],
])

function marker(status: QuotaSourceResult["status"]) {
  return markers.get(statusForQuota(status))
}

function fillFor(percent: number | null): string {
  if (percent === null) return "var(--muted-foreground)"
  if (percent >= 100) return STATUS.critical.fill
  if (percent >= 80) return STATUS.warning.fill
  return STATUS.good.fill
}

function percentText(it: QuotaItem): string {
  if (it.percent === null) return "—"
  return `${round1(it.percent)}%`
}

function firstLine(s?: string): string {
  return String(s ?? "").split("\n")[0]
}
