import { useState } from "react"
import { useTranslation } from "react-i18next"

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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import {
  CHART_STYLES,
  type QuotaChartStyle,
  type QuotaItem,
  type QuotaOverride,
  type QuotaOverridePatch,
  type QuotaSourceResult,
} from "@/lib/quota"
import { cn } from "@/lib/utils"

export interface ViewProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  source: QuotaSourceResult
  override: QuotaOverride
  onChange: (patch: QuotaOverridePatch) => void
}

type SourceProps = ViewProps & { onReset: () => void; item?: never }
type ItemProps = ViewProps & {
  item: QuotaItem
  children: (label: string, format: string, setFormat: (value: string) => void) => React.ReactNode
}

export function QuotaSourceViewDialog(props: SourceProps) {
  return <QuotaViewDialog {...props} />
}

export function QuotaViewDialog(props: SourceProps | ItemProps) {
  const { open, onOpenChange, source, item, override, onChange } = props
  const { t } = useTranslation(["quota", "common"])
  const scope = item ? "item" : "source_view"
  const [draft, setDraft] = useState(() => ({
    name: (item ? override.label : override.name) ?? "",
    detail: (item ? override.format : override.note) ?? "",
    chartStyle: override.chartStyle ?? null,
    hidden: !!override.hidden,
  }))
  const { name, detail, chartStyle, hidden } = draft
  const setDetail = (detail: string) => setDraft({ ...draft, detail })
  const close = () => onOpenChange(false)
  const save = () => {
    const fields = item ? { label: name, format: detail } : { name, note: detail }
    onChange({ ...fields, chartStyle, hidden })
    close()
  }
  const reset = () => {
    if (props.item) onChange({ label: "", format: "", chartStyle: null, hidden: false })
    else props.onReset()
    close()
  }

  const hint = (
    <p data-slot="chart-style-hint" className="text-[11px] text-muted-foreground">
      {t(`${scope}.chart_style_hint`)}
    </p>
  )
  const toggle = (
    <Switch
      aria-label={t(`${scope}.hidden`)}
      checked={hidden}
      onCheckedChange={(hidden) => setDraft({ ...draft, hidden })}
    />
  )

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className={cn(
        "max-h-[calc(100dvh-2rem)] grid-cols-1 overflow-y-auto [overflow-wrap:anywhere]",
        item ? "sm:max-w-lg" : "sm:max-w-md"
      )}>
        <DialogHeader>
          <DialogTitle className="px-5 leading-snug sm:ps-0">{t(`${scope}.title`)}</DialogTitle>
          <DialogDescription>
            {item ? `${source.name} · ${item.label}` : t("source_view.hint")}
          </DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-4 py-2">
          {!item && (
            <ViewRow label={t("source_view.source")}>
              <span className="reading text-sm">{source.name}</span>
            </ViewRow>
          )}
          <ViewRow label={t(`${scope}.display_name`)}>
            <Input
              aria-label={t(`${scope}.display_name`)}
              value={name}
              placeholder={item ? item.label : t("source_view.display_name_placeholder")}
              onChange={(e) => setDraft({ ...draft, name: e.target.value })}
            />
          </ViewRow>
          {props.item && props.children(name, detail, setDetail)}
          <ViewRow label={t(`${scope}.chart_style`)}>
            <Select
              value={chartStyle ?? "__inherit"}
              onValueChange={(value) => setDraft({
                ...draft,
                chartStyle: value === "__inherit" ? null : value as QuotaChartStyle,
              })}
            >
              <SelectTrigger aria-label={t(`${scope}.chart_style`)} className="w-full sm:max-w-48">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="__inherit">{t(`${scope}.chart_style_placeholder`)}</SelectItem>
                {CHART_STYLES.map(({ value, labelKey }) => (
                  <SelectItem key={value} value={value}>
                    {t(labelKey as never, { ns: "quota" })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </ViewRow>
          {!item && (
            <>
              {hint}
              <ViewRow label={t("source_view.note")}>
                <Input
                  aria-label={t("source_view.note")}
                  value={detail}
                  placeholder={t("source_view.note_placeholder")}
                  onChange={(e) => setDetail(e.target.value)}
                />
              </ViewRow>
            </>
          )}
          <ViewRow label={t(`${scope}.hidden`)}>
            {item ? (
              <div className="flex items-center gap-2">
                {toggle}
                <span className="text-[11px] text-muted-foreground">{t("item.hidden_hint")}</span>
              </div>
            ) : toggle}
          </ViewRow>
          {item && hint}
        </div>

        <DialogFooter className="sm:justify-between">
          <Button variant="ghost" className="text-status-critical-ink" onClick={reset}>
            {t(`${scope}.reset`)}
          </Button>
          <div className="flex gap-2">
            <Button variant="ghost" onClick={close}>{t("common:actions.cancel")}</Button>
            <Button onClick={save}>{t("common:actions.save")}</Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function ViewRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="grid grid-cols-1 items-center gap-1.5 sm:grid-cols-[7rem_minmax(0,1fr)] sm:gap-3">
      <span className="text-xs font-medium text-muted-foreground">{label}</span>
      <div className="min-w-0">{children}</div>
    </div>
  )
}
