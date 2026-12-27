import { Plus, type LucideIcon } from "lucide-react"
import { useTranslation } from "react-i18next"

import { Button } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { WEEKDAY_DISPLAY_ORDER, weekdayKey, type PeakIssue } from "@/lib/peak"

interface RowAction {
  label: string
  disabled?: boolean
  onClick: () => void
}

export function AddRow({ label, disabled, onClick }: RowAction) {
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      className="self-start gap-1.5"
      disabled={disabled}
      onClick={onClick}
    >
      <Plus className="size-3.5" aria-hidden="true" />
      {label}
    </Button>
  )
}

export function RowButton({ icon: Icon, label, disabled, onClick }: RowAction & { icon: LucideIcon }) {
  return (
    <Button
      type="button"
      variant="ghost"
      size="sm"
      className="h-7 w-7 px-0"
      disabled={disabled}
      aria-label={label}
      onClick={onClick}
    >
      <Icon className="size-3.5" aria-hidden="true" />
    </Button>
  )
}

export function Weekdays({ label, days, onChange }: {
  label: string
  days: number[]
  onChange: (days: number[]) => void
}) {
  const { t } = useTranslation("peak")
  return (
    <ToggleGroup
      type="multiple"
      variant="outline"
      size="sm"
      className="grid w-full max-w-72 grid-cols-7"
      value={days.map(String)}
      onValueChange={values => onChange(values.map(Number).sort((a, b) => a - b))}
      aria-label={label}
    >
      {WEEKDAY_DISPLAY_ORDER.map(day => (
        <ToggleGroupItem key={day} value={String(day)} size="sm" className="px-0">
          {t(weekdayKey(day) as never) as string}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
}

export function PeakIssues({ issues, gap }: { issues: PeakIssue[]; gap: "gap-1" | "gap-1.5" }) {
  const { t } = useTranslation("peak")
  if (!issues.length) return null
  return (
    <div className={`inset-surface flex flex-col ${gap} rounded-md border border-status-critical/40 bg-status-critical/5 p-3`}>
      <p className="text-xs font-medium text-status-critical-ink">
        {t("errors_title", { n: issues.length })}
      </p>
      <ul className="flex flex-col gap-1">
        {issues.map(({ key, index, name, value }, i) => (
          <li key={`${key}-${i}`} className="reading text-xs text-status-critical-ink">
            {String(t(`issue.${key}` as never, {
              index: index ?? 0,
              name: name || t("period_unnamed"),
              value: value ?? "",
            }))}
          </li>
        ))}
      </ul>
    </div>
  )
}

export function RetryError({ title, error, label, onClick }: {
  title: string
  error: string
  label: string
  onClick: () => void
}) {
  return (
    <div className="inset-surface flex flex-wrap items-center gap-1.5 rounded-md border border-status-critical/40 bg-status-critical/5 p-3">
      <span className="text-xs font-medium text-status-critical-ink">{title}</span>
      <span className="reading min-w-0 flex-1 break-all text-xs text-status-critical-ink">
        {error}
      </span>
      <Button type="button" variant="outline" size="sm" onClick={onClick}>
        {label}
      </Button>
    </div>
  )
}
