import { useState } from "react"
import { useTranslation } from "react-i18next"
import { Loader2 } from "lucide-react"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { updateQuotaConfig } from "@/lib/api"
import type { QuotaConfigResponse } from "@/lib/quota"

export function Field({ label, hint, children }: {
  label: string
  hint?: string
  children: React.ReactNode
}) {
  return (
    <div className="flex flex-col gap-1.5">
      <span className="text-xs font-medium text-muted-foreground">{label}</span>
      {children}
      {hint && <span className="text-[11px] text-muted-foreground">{hint}</span>}
    </div>
  )
}

export function QuotaNumberField({ label, hint, onChange, ...input }: {
  label: string
  hint: string
  value: number
  min: number
  max?: number
  className: string
  onChange: (value: number) => void
}) {
  return (
    <Field label={label} hint={hint}>
      <Input
        {...input}
        aria-label={label}
        type="number"
        onChange={(e) => onChange(Number(e.target.value))}
      />
    </Field>
  )
}

export function QuotaSettingsDialog({ open, onOpenChange, config, onSaved }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  config: QuotaConfigResponse
  onSaved: () => void
}) {
  const { t } = useTranslation(["quota", "common"])
  const [refreshInterval, setRefresh] = useState(config.config.refreshInterval)
  const [warningAt, setWarning] = useState(config.config.warningAt)
  const [saving, setSaving] = useState(false)
  const invalid = refreshInterval < 10 || warningAt <= 0 || warningAt > 100

  const save = async () => {
    setSaving(true)
    try {
      await updateQuotaConfig({ refreshInterval, warningAt })
      toast.success(t("settings.title"))
      onOpenChange(false)
      onSaved()
    } catch (err) {
      toast.error(t("error.save"), {
        description: err instanceof Error ? err.message : String(err),
      })
    } finally {
      setSaving(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90dvh] grid-cols-1 overflow-y-auto sm:max-w-md" aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle>{t("settings.title")}</DialogTitle>
        </DialogHeader>
        <div className="flex flex-col gap-3">
          <QuotaNumberField
            label={t("settings.refresh_interval")}
            hint={t("settings.refresh_interval_hint")}
            min={10}
            className="w-32"
            value={refreshInterval}
            onChange={setRefresh}
          />
          <QuotaNumberField
            label={t("settings.warning_at")}
            hint={t("settings.warning_at_hint")}
            min={1}
            max={100}
            className="w-32"
            value={warningAt}
            onChange={setWarning}
          />
          <Field label={t("settings.config_path")} hint={t("source_file")}>
            <code className="inset-surface reading rounded-sm border border-border bg-muted/40 px-3 py-1.5 text-xs break-all">
              {config.configPath}
            </code>
          </Field>
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange(false)}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={saving || invalid} onClick={save}>
            {saving && <Loader2 className="size-3.5 animate-spin" />}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
