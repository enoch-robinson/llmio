import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { ArrowDown, ArrowUp, Loader2, Plus, Trash2 } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { previewPeakTerms } from "@/lib/api"
import {
  PREVIEW_DAY_OPTIONS,
  defaultTermsForm,
  findPeriodConflicts,
  formatMultiplier,
  formatSchedulePoint,
  termsFormToPayload,
  validateTermsForm,
  type PeakPeriodForm,
  type PeakTermsForm,
  type PreviewResult,
  type WorkdayFilter,
} from "@/lib/peak"
import { usePeakAction } from "@/lib/peak-action"
import { AddRow, PeakIssues, RetryError, RowButton, Weekdays } from "@/routes/peak-calendar-controls"

function PeriodFields({ period, label, disabled, patch }: {
  period: PeakPeriodForm
  label: string
  disabled?: boolean
  patch: (changes: Partial<PeakPeriodForm>) => void
}) {
  const { t } = useTranslation("peak")
  const time = { inputMode: "numeric", maxLength: 5, placeholder: t("period_time_placeholder") } as const
  const fields = [
    ["name", t("period_name"), { placeholder: t("period_name_placeholder") }],
    ["start", t("period_start"), time],
    ["end", t("period_end"), time],
    ["multiplier", t("multiplier"), { type: "number", min: 0, step: 0.05 }],
  ] as const

  return (
    <>
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        {fields.map(([field, title, props]) => (
          <label key={field} className="flex flex-col gap-1.5">
            <span className="text-[11px] text-muted-foreground">{title}</span>
            <Input
              {...props}
              disabled={disabled}
              value={period[field]}
              onChange={e => patch({ [field]: e.target.value })}
            />
          </label>
        ))}
      </div>
      <p className="text-[11px] text-muted-foreground">
        {t("period_time_hint")} {t("multiplier_hint")}
      </p>
      <div className="flex flex-wrap items-end gap-3">
        <div className="flex w-full max-w-72 flex-col gap-1.5">
          <span className="text-[11px] text-muted-foreground">{t("days")}</span>
          <Weekdays label={`${label} ${t("days")}`} days={period.days} onChange={days => patch({ days })} />
        </div>
        <div className="flex max-w-full flex-col gap-1.5">
          <span className="text-[11px] text-muted-foreground">{t("workday")}</span>
          <ToggleGroup
            type="single"
            variant="outline"
            size="sm"
            className="max-w-full flex-wrap"
            value={period.workday}
            onValueChange={v => patch({ workday: (v || "any") as WorkdayFilter })}
            aria-label={`${label} ${t("workday")}`}
          >
            {(["any", "work", "rest"] as const).map(kind => (
              <ToggleGroupItem key={kind} value={kind} size="sm" className="px-1.5">
                {t(`workday_${kind}`)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </div>
      </div>
    </>
  )
}

function PeriodList({ periods, disabled, onChange }: {
  periods: PeakPeriodForm[]
  disabled?: boolean
  onChange: (next: PeakPeriodForm[]) => void
}) {
  const { t } = useTranslation("peak")

  function move(index: number, target: number) {
    const next = [...periods]
    next[index] = periods[target]
    next[target] = periods[index]
    onChange(next)
  }

  function add() {
    onChange([
      ...periods,
      { name: "", start: "00:00", end: "00:30", multiplier: "1", days: [], workday: "any" },
    ])
  }

  return (
    <div className="flex flex-col gap-1.5">
      <span className="text-xs font-medium text-muted-foreground">{t("period_list")}</span>
      <ul aria-label={t("period_list")} className="flex flex-col gap-3">
        {periods.map((period, index) => {
          const label = t("period_index", { index: index + 1 })
          return (
            <li key={index} className="inset-surface flex flex-col gap-3 rounded-md border p-3">
              <div className="flex items-center gap-1.5">
                <span className="text-xs font-medium text-muted-foreground">{label}</span>
                <div className="ms-auto flex items-center gap-(--space-micro)">
                  <RowButton
                    icon={ArrowUp}
                    label={`${label} ${t("period_up")}`}
                    disabled={disabled || index === 0}
                    onClick={() => move(index, index - 1)}
                  />
                  <RowButton
                    icon={ArrowDown}
                    label={`${label} ${t("period_down")}`}
                    disabled={disabled || index === periods.length - 1}
                    onClick={() => move(index, index + 1)}
                  />
                  <RowButton
                    icon={Trash2}
                    label={`${label} ${t("period_remove")}`}
                    disabled={disabled}
                    onClick={() => onChange(periods.filter((_, i) => i !== index))}
                  />
                </div>
              </div>
              <PeriodFields
                period={period}
                label={label}
                disabled={disabled}
                patch={changes => onChange(periods.map((p, i) => i === index ? { ...p, ...changes } : p))}
              />
            </li>
          )
        })}
      </ul>
      <span className="text-[11px] text-muted-foreground">{t("days_hint")}</span>
      <AddRow label={t("period_add")} disabled={disabled} onClick={add} />
    </div>
  )
}

function Timeline({ points, timezone }: PreviewResult) {
  const { t } = useTranslation("peak")
  if (!points.length) return <p className="text-xs text-muted-foreground">{t("preview_empty")}</p>
  return (
    <ul className="flex flex-col gap-1">
      {points.map(point => (
        <li key={point.start} className="flex flex-wrap items-center gap-2 text-xs">
          <span className="reading">{formatSchedulePoint(point, timezone)}</span>
          <span>{point.period || t("preview_base")}</span>
          <span className="reading text-muted-foreground">{formatMultiplier(point.multiplier)}</span>
          <span className="text-muted-foreground">
            {point.workday ? t("preview_workday") : t("preview_restday")}
          </span>
        </li>
      ))}
    </ul>
  )
}

export function PeakTermsEditor({ value, onChange, submitAttempt, disabled }: {
  value: PeakTermsForm | null
  onChange: (next: PeakTermsForm | null) => void
  submitAttempt: number
  disabled?: boolean
}) {
  const { t } = useTranslation("peak")
  const rootRef = useRef<HTMLDivElement>(null)
  const [days, setDays] = useState(7)
  const preview = usePeakAction<PreviewResult>()

  useEffect(() => {
    if (submitAttempt > 0) rootRef.current?.scrollIntoView?.({ block: "nearest" })
  }, [submitAttempt])

  function change(next: PeakTermsForm | null) {
    preview.clear(true)
    onChange(next)
  }

  const heading = (
    <div>
      <p className="text-sm font-medium">{t("terms_section")}</p>
      <p className="text-xs text-muted-foreground">{t("terms_section_desc")}</p>
    </div>
  )
  if (!value) {
    return (
      <div ref={rootRef} className="space-y-3">
        {heading}
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="gap-1.5"
          disabled={disabled}
          onClick={() => change(defaultTermsForm())}
        >
          <Plus className="size-3.5" aria-hidden="true" />
          {t("terms_add")}
        </Button>
      </div>
    )
  }

  const payload = termsFormToPayload(value)
  const conflicts = findPeriodConflicts(payload.periods)
  const runPreview = () => preview.run(() => previewPeakTerms(payload, days))

  return (
    <div ref={rootRef} className="space-y-3">
      {heading}
      <label className="inset-surface flex items-start justify-between gap-3 rounded-md border p-3">
        <span className="space-y-(--space-micro)">
          <span className="block text-sm font-medium">{t("enabled")}</span>
          <span className="block text-[11px] text-muted-foreground">{t("enabled_hint")}</span>
        </span>
        <Switch
          checked={value.enabled}
          disabled={disabled}
          onCheckedChange={enabled => change({ ...value, enabled })}
          aria-label={t("enabled")}
        />
      </label>
      <PeriodList
        periods={value.periods}
        disabled={disabled}
        onChange={periods => change({ ...value, periods })}
      />
      {conflicts.length > 0 && (
        <ul className="inset-surface flex flex-col gap-1.5 rounded-md border border-status-warning/40 bg-status-warning/5 p-3">
          {conflicts.map(([a, b]) => (
            <li key={`${a}-${b}`} className="text-xs text-status-warning-ink">
              {t("warn_conflict", { a: a + 1, b: b + 1 })}
            </li>
          ))}
        </ul>
      )}
      {value.enabled && value.periods.length === 0 && (
        <p className="inset-surface rounded-md border border-status-warning/40 bg-status-warning/5 p-3 text-xs text-status-warning-ink">
          {t("warn_no_periods")}
        </p>
      )}
      {submitAttempt > 0 && <PeakIssues issues={validateTermsForm(value)} gap="gap-1.5" />}

      <div className="inset-surface flex flex-col gap-1.5 rounded-md border p-3">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-xs font-medium text-muted-foreground">{t("preview")}</span>
          <ToggleGroup
            type="single"
            variant="outline"
            size="sm"
            value={String(days)}
            onValueChange={v => {
              if (!v) return
              preview.clear(true)
              setDays(Number(v))
            }}
            aria-label={t("preview_days")}
          >
            {PREVIEW_DAY_OPTIONS.map(d => (
              <ToggleGroupItem key={d} value={String(d)} size="sm" className="px-2">
                {d}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="gap-1.5"
            disabled={disabled || preview.pending}
            onClick={runPreview}
          >
            {preview.pending && <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />}
            {preview.pending ? t("preview_running") : t("preview_run")}
          </Button>
        </div>
        <span className="text-[11px] text-muted-foreground">{t("preview_hint")}</span>
        <span className="text-[11px] text-muted-foreground">{t("calendar_note")}</span>
        {preview.error && (
          <RetryError
            title={t("preview_failed")}
            error={preview.error}
            label={t("retry")}
            onClick={runPreview}
          />
        )}
        {preview.data && <Timeline {...preview.data} />}
      </div>

      <Button
        type="button"
        variant="ghost"
        size="sm"
        className="gap-1.5 text-status-critical-ink"
        disabled={disabled}
        onClick={() => change(null)}
      >
        <Trash2 className="size-3.5" aria-hidden="true" />
        {t("terms_remove")}
      </Button>
    </div>
  )
}
