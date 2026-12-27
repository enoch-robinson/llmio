import { useEffect, useState, type ReactNode } from "react"
import { useTranslation } from "react-i18next"
import type { FieldValues, UseFormReturn } from "react-hook-form"
import { toast } from "sonner"

import { HelpPopover } from "@/components/help-popover"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Form } from "@/components/ui/form"
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"
import { configAPI } from "@/lib/api"

const configKeys = {
  anthropic: "anthropic_count_tokens",
  log_cleanup: "log_cleanup_policy",
} as const

type ReadState<T> =
  | { kind: "loading" }
  | { kind: "failed"; message?: string }
  | { kind: "ready"; value: T | null }

interface ConfigRowProps<T extends FieldValues> {
  name: keyof typeof configKeys
  empty: T
  parse: (value: unknown) => T
  form: UseFormReturn<T>
  summary: (value: T | null) => string
  actions: (value?: T) => ReactNode
  children: ReactNode
}

export function ConfigRow<T extends FieldValues>({
  name,
  empty,
  parse,
  form,
  summary,
  actions,
  children,
}: ConfigRowProps<T>) {
  const { t } = useTranslation(["config", "common"])
  const configKey = configKeys[name]
  const title = t(`${name}.title`)
  const [state, setState] = useState<ReadState<T>>({ kind: "loading" })
  const [open, setOpen] = useState(false)
  const [saveFailed, setSaveFailed] = useState(false)
  const dialogFocus = useDialogReturnFocus()
  const saving = form.formState.isSubmitting

  useEffect(() => {
    if (state.kind !== "loading") return
    let active = true
    async function read() {
      let response
      try {
        response = await configAPI.getConfig(configKey)
      } catch (error) {
        const message = error instanceof Error ? error.message : String(error)
        if (active) setState({ kind: "failed", message })
        return
      }
      if (!active) return
      try {
        // 后端在 key 不存在时返回 200 + 空 value；解析失败不能回退到默认值。
        const value = response.value === "" ? null : parse(JSON.parse(response.value))
        setState({ kind: "ready", value })
      } catch {
        setState({ kind: "failed" })
      }
    }
    void read()
    return () => {
      active = false
    }
  }, [configKey, parse, state.kind])

  function edit() {
    if (state.kind !== "ready") return
    form.reset(state.value ?? empty)
    setSaveFailed(false)
    setOpen(true)
  }

  async function save(value: T) {
    if (!open || saving || state.kind !== "ready") return
    setSaveFailed(false)
    try {
      await configAPI.updateConfig(configKey, value)
      setState({ kind: "ready", value })
      toast.success(t("saved", { title }))
      setOpen(false)
    } catch {
      setSaveFailed(true)
      toast.error(t("save_failed", { title }))
    }
  }

  return (
    <div
      role="group"
      aria-label={title}
      className="flex flex-col gap-3 p-(--card-inset) sm:flex-row sm:items-center sm:justify-between"
    >
      <div className="min-w-0 flex-1 space-y-1.5">
        <div className="flex flex-wrap items-center gap-1">
          <h3 className="text-sm font-medium">{title}</h3>
          <HelpPopover label={t(`${name}.help_label`)}>
            <p>{t(`${name}.help`)}</p>
          </HelpPopover>
        </div>
        {state.kind === "failed" ? (
          <div role="alert" className="space-y-1 text-xs text-status-warning-ink">
            <p>{t("load_unknown")}</p>
            <p className="reading break-all">{state.message ?? t("invalid_value")}</p>
            <p>{t("load_failed_hint")}</p>
          </div>
        ) : (
          <p role="status" className="break-words text-xs text-muted-foreground">
            {state.kind === "loading" ? t("common:loading") : summary(state.value)}
          </p>
        )}
      </div>
      <div className="flex flex-wrap items-center gap-1.5 sm:max-w-3/5 sm:justify-end">
        {actions(state.kind === "ready" ? state.value ?? undefined : undefined)}
        {state.kind === "failed" && (
          <Button
            variant="outline"
            size="sm"
            aria-label={t("retry_config", { title })}
            onClick={() => setState({ kind: "loading" })}
          >
            {t("retry")}
          </Button>
        )}
        <Button size="sm" disabled={state.kind !== "ready"} onClick={edit}>
          {t(`${name}.edit`)}
        </Button>
      </div>
      <Dialog open={open} onOpenChange={saving ? undefined : setOpen}>
        <DialogContent
          {...dialogFocus}
          showCloseButton={!saving}
          className={name === "anthropic"
            ? "max-h-[90dvh] overflow-y-auto sm:max-w-2xl"
            : "max-h-[90dvh] overflow-y-auto sm:max-w-xl"}
        >
          <DialogHeader>
            <DialogTitle>{t(`${name}.edit_title`)}</DialogTitle>
            <DialogDescription>{t(`${name}.edit_desc`)}</DialogDescription>
          </DialogHeader>
          <Form {...form}>
            <form noValidate onSubmit={form.handleSubmit(save)} className="space-y-3">
              <fieldset disabled={saving} className="min-w-0 space-y-3">
                {children}
              </fieldset>
              {saveFailed && (
                <p role="alert" className="text-sm text-status-critical-ink">
                  {t("save_failed", { title })}
                </p>
              )}
              <DialogFooter>
                <Button type="button" variant="outline" disabled={saving} onClick={() => setOpen(false)}>
                  {t("common:actions.cancel")}
                </Button>
                <Button type="submit" disabled={saving}>
                  {saving ? t("common:actions.saving") : t("common:actions.save")}
                </Button>
              </DialogFooter>
            </form>
          </Form>
        </DialogContent>
      </Dialog>
    </div>
  )
}
