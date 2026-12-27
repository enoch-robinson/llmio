import { useState } from "react"
import { useTranslation } from "react-i18next"
import { Link } from "react-router-dom"
import { AlertTriangle, ArrowUpRight, Loader2, RefreshCw, Trash2 } from "lucide-react"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { HelpPopover } from "@/components/help-popover"
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"
import { useEditor } from "@/hooks/use-editor"
import { useResource } from "@/lib/use-resource"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { getPeakCalendar, syncPeakHolidays, updatePeakCalendar } from "@/lib/api"
import {
  WEEKDAY_DISPLAY_ORDER,
  calendarFormToPayload,
  calendarToForm,
  validateCalendarForm,
  weekdayKey,
  type HolidayRow,
  type PeakCalendar,
  type PeakCalendarForm,
} from "@/lib/peak"
import { usePeakAction } from "@/lib/peak-action"
import { AddRow, PeakIssues, RetryError, RowButton, Weekdays } from "./peak-calendar-controls"

function WeekdaySummary({ days }: { days?: number[] }) {
  const { t } = useTranslation("peak")
  const selected = days?.length ? days : [1, 2, 3, 4, 5]
  const ordered = WEEKDAY_DISPLAY_ORDER.filter(day => selected.includes(day))
  const label = (day: number) => String(t(weekdayKey(day) as never))
  const parts: string[] = []
  let start = 0
  for (let end = 0; end < ordered.length; end++) {
    if (ordered[end + 1] === ordered[end] + 1) continue
    if (end - start >= 2) {
      parts.push(t("weekday_range", { from: label(ordered[start]), to: label(ordered[end]) }))
    } else {
      parts.push(...ordered.slice(start, end + 1).map(label))
    }
    start = end + 1
  }
  return parts.join(t("weekday_join"))
}

function SyncSummary({ calendar }: { calendar: Pick<PeakCalendar, "holidaySyncedAt" | "holidaySource"> }) {
  const { t } = useTranslation(["peak", "common"])
  if (!calendar.holidaySyncedAt) return t("holiday_never")
  return t("holiday_synced", {
    time: new Date(calendar.holidaySyncedAt * 1000).toLocaleString(),
    source: calendar.holidaySource || t("common:unknown"),
  })
}

function CalendarSummary({ config }: { config: PeakCalendar }) {
  const { t } = useTranslation("peak")
  const n = Object.keys(config.dateOverrides ?? {}).length
  const items = [
    ["timezone", "break-all", config.timezone || t("timezone_server")],
    ["weekdays", "break-words", <WeekdaySummary days={config.weekdays} />],
    ["holiday", "reading break-words", <SyncSummary calendar={config} />],
    ["overrides", undefined, n ? t("overrides_value", { n }) : t("overrides_none")],
  ] as const
  return (
    <dl className="flex flex-wrap items-baseline gap-x-4 gap-y-1 text-xs">
      {items.map(([key, className, value]) => (
        <div key={key} className="flex min-w-0 items-baseline gap-1">
          <dt className="shrink-0 text-muted-foreground">{t(key)}</dt>
          <dd className={className}>{value}</dd>
        </div>
      ))}
    </dl>
  )
}

export function PeakCalendarCard() {
  const { t } = useTranslation(["peak", "common"])
  const { data: config, loading, error, retry, commit, writing } = useResource(getPeakCalendar)

  return (
    <div className="flex flex-col gap-3 p-(--card-inset) sm:flex-row sm:items-center sm:justify-between">
      <div className="min-w-0 flex-1 space-y-1.5">
        <div className="flex flex-wrap items-center gap-1">
          <h3 className="text-sm font-medium">{t("calendar_title")}</h3>
          <HelpPopover label={t("help_label")}>
            <p>{t("help")}</p>
          </HelpPopover>
        </div>
        {loading && (
          <div role="status" aria-busy="true" className="space-y-1.5">
            <span className="sr-only">{t("common:loading")}</span>
            <Skeleton className="h-4 w-48 max-w-full" />
            <Skeleton className="h-3 w-64 max-w-full" />
          </div>
        )}
        {error !== undefined && (
          <div className="inset-surface flex flex-wrap items-start gap-1.5 rounded-md border border-status-warning/40 bg-status-warning/5 px-3 py-1.5">
            <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
            <div className="min-w-0 flex-1 space-y-0.5">
              <p className="text-xs font-medium text-status-warning-ink">{t("load_failed")}</p>
              <p className="reading break-all text-xs text-muted-foreground">{error}</p>
            </div>
            <Button variant="outline" size="sm" onClick={retry}>
              {t("retry")}
            </Button>
          </div>
        )}
        {config && <CalendarSummary config={config} />}
      </div>
      <div className="flex shrink-0 flex-wrap items-center gap-1.5 sm:justify-end">
        <Button asChild variant="outline" size="sm">
          <Link to="/models">
            {t("manage_link")}
            <ArrowUpRight className="size-3.5" aria-hidden="true" />
          </Link>
        </Button>
        <PeakCalendarDialog config={config} commit={commit} writing={writing} />
      </div>
    </div>
  )
}

function Holidays({ rows, onChange }: {
  rows: HolidayRow[]
  onChange: (rows: HolidayRow[]) => void
}) {
  const { t } = useTranslation("peak")
  function patch(index: number, changes: Partial<HolidayRow>) {
    onChange(rows.map((row, i) => i === index ? { ...row, ...changes } : row))
  }

  return (
    <>
      {rows.length === 0 ? (
        <p className="text-xs text-muted-foreground">{t("holiday_empty")}</p>
      ) : (
        <ul aria-label={t("holiday_rows")} className="flex flex-col gap-1.5">
          {rows.map((row, index) => (
            <li key={index} className="flex flex-wrap items-center gap-1.5">
              <Input
                type="date"
                className="w-40"
                aria-label={t("holiday_date")}
                value={row.date}
                onChange={e => patch(index, { date: e.target.value })}
              />
              <ToggleGroup
                type="single"
                variant="outline"
                size="sm"
                value={row.kind}
                onValueChange={kind => kind && patch(index, { kind })}
                aria-label={t("holiday_kind")}
              >
                {(["rest", "work"] as const).map(kind => (
                  <ToggleGroupItem key={kind} value={kind} size="sm" className="px-2">
                    {t(`holiday_kind_${kind}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              <RowButton
                icon={Trash2}
                label={t("holiday_row_remove")}
                onClick={() => onChange(rows.filter((_, i) => i !== index))}
              />
            </li>
          ))}
        </ul>
      )}
      <AddRow
        label={t("holiday_row_add")}
        onClick={() => onChange([...rows, { date: "", kind: "rest" }])}
      />
      <span className="text-[11px] text-muted-foreground">{t("holiday_hint")}</span>
    </>
  )
}

function PeakCalendarDialog({ config, commit, writing }: {
  config?: PeakCalendar
  writing: boolean
  commit: (write: () => Promise<PeakCalendar>) => Promise<void>
}) {
  const { t } = useTranslation(["peak", "common"])
  const dialogFocus = useDialogReturnFocus()
  const [form, setForm] = useState<PeakCalendarForm>({ timezone: "", weekdays: [], holidays: [] })
  const [attempted, setAttempted] = useState(false)
  const [syncYear, setSyncYear] = useState(() => String(new Date().getFullYear()))
  const editor = useEditor<PeakCalendar>()
  const [saveError, setSaveError] = useState<string>()
  const sync = usePeakAction()
  const issues = validateCalendarForm(form)
  const changed = editor.open && editor.editing !== config
  const busy = writing || sync.pending || editor.saving

  function edit() {
    if (!config) return
    setForm(calendarToForm(config))
    setAttempted(false)
    setSaveError(undefined)
    sync.clear(true)
    editor.begin(config)
  }

  function patch(changes: Partial<PeakCalendarForm>) {
    setForm(current => ({ ...current, ...changes }))
  }

  function doSave() {
    setAttempted(true)
    setSaveError(undefined)
    if (issues.length) return
    return editor.save(
      () => commit(() => updatePeakCalendar(calendarFormToPayload(form))),
      () => toast.success(t("toast_calendar_saved")),
      error => setSaveError(error instanceof Error ? error.message : String(error)),
    )
  }

  function doSync() {
    return sync.run(() => commit(async () => {
      const { calendar, count, source } = await syncPeakHolidays(Number(syncYear))
      if (editor.isCurrent()) {
        editor.begin(calendar)
        const { holidays, holidaySyncedAt, holidaySource } = calendarToForm(calendar)
        patch({ holidays, holidaySyncedAt, holidaySource })
        toast.success(t("toast_synced", { n: count, source }))
      }
      return calendar
    }))
  }

  return (
    <Dialog open={editor.open} onOpenChange={editor.close}>
      <Button size="sm" disabled={!config} onClick={edit}>{t("edit")}</Button>
      <DialogContent {...dialogFocus} className="max-h-[90dvh] grid-cols-1 overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("edit_title")}</DialogTitle>
          <DialogDescription>{t("edit_desc")}</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-3">
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{t("timezone")}</span>
            <Input
              className="max-w-xs"
              value={form.timezone}
              placeholder={t("timezone_placeholder")}
              onChange={e => patch({ timezone: e.target.value })}
            />
            <span className="text-[11px] text-muted-foreground">{t("timezone_hint")}</span>
          </div>
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{t("weekdays")}</span>
            <Weekdays
              label={t("weekdays")}
              days={form.weekdays}
              onChange={weekdays => patch({ weekdays })}
            />
            <span className="text-[11px] text-muted-foreground">{t("weekdays_hint")}</span>
          </div>
          {attempted && <PeakIssues issues={issues} gap="gap-1" />}
          <div className="flex flex-col gap-3">
            <span className="text-xs font-medium text-muted-foreground">{t("holiday_rows")}</span>
            <div className="flex flex-wrap items-end gap-1.5">
              <label className="flex flex-col gap-1">
                <span className="text-[11px] text-muted-foreground">{t("holiday_year")}</span>
                <Input
                  className="w-24"
                  inputMode="numeric"
                  value={syncYear}
                  onChange={e => setSyncYear(e.target.value)}
                />
              </label>
              <Button
                type="button"
                variant="outline"
                className="gap-1.5"
                disabled={busy || changed}
                onClick={doSync}
              >
                {sync.pending ? (
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                ) : (
                  <RefreshCw className="size-3.5" aria-hidden="true" />
                )}
                {sync.pending ? t("holiday_syncing") : t("holiday_sync")}
              </Button>
              {form.holidaySyncedAt ? (
                <span className="text-[11px] text-muted-foreground">
                  <SyncSummary calendar={form} />
                </span>
              ) : null}
            </div>
            {sync.error && !busy && !changed && (
              <RetryError
                title={t("holiday_sync_failed")}
                error={sync.error}
                label={t("holiday_sync_retry")}
                onClick={doSync}
              />
            )}
            <Holidays rows={form.holidays} onChange={holidays => patch({ holidays })} />
          </div>
        </div>
        <DialogFooter>
          {changed && <p role="alert" className="text-xs text-status-warning-ink">{t("common:config_changed")}</p>}
          {saveError && (
            <span className="reading min-w-0 flex-1 break-all text-xs text-status-critical-ink">
              {saveError}
            </span>
          )}
          <Button type="button" variant="ghost" onClick={editor.close}>
            {t("common:actions.cancel")}
          </Button>
          <Button type="button" disabled={busy || changed} onClick={doSave}>
            {editor.saving && <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />}
            {editor.saving ? t("common:actions.saving") : t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
