import { useCallback, useState, type ReactNode } from "react"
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
import { useEditor } from "@/hooks/use-editor"
import { configAPI } from "@/lib/api"
import { useResource } from "@/lib/use-resource"

const configKeys = {
  anthropic: "anthropic_count_tokens",
  log_cleanup: "log_cleanup_policy",
} as const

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
  const editor = useEditor<T>()
  const [saveFailed, setSaveFailed] = useState(false)
  const dialogFocus = useDialogReturnFocus()
  const saving = form.formState.isSubmitting || editor.saving
  const read = useCallback(async () => {
    const { value } = await configAPI.getConfig(configKey)
    // 缺失返回空字符串；解析错误不能显示原文，也不能回退到默认配置。
    if (value === "") return null
    try {
      return parse(JSON.parse(value))
    } catch {
      return undefined
    }
  }, [configKey, parse])
  const { data, loading, error, retry, commit } = useResource(read)
  const failed = !loading && data === undefined

  function edit() {
    if (data === undefined) return
    form.reset(data ?? empty)
    setSaveFailed(false)
    editor.begin(data)
  }

  async function save(value: T) {
    setSaveFailed(false)
    await editor.save(
      () => commit(async () => {
        await configAPI.updateConfig(configKey, value)
        return value
      }),
      () => toast.success(t("saved", { title })),
      () => {
        setSaveFailed(true)
        toast.error(t("save_failed", { title }))
      },
    )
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
        {failed ? (
          <div role="alert" className="space-y-1 text-xs text-status-warning-ink">
            <p>{t("load_unknown")}</p>
            <p className="reading break-all">{error ?? t("invalid_value")}</p>
            <p>{t("load_failed_hint")}</p>
          </div>
        ) : (
          <p role="status" className="break-words text-xs text-muted-foreground">
            {data === undefined ? t("common:loading") : summary(data)}
          </p>
        )}
      </div>
      <div className="flex flex-wrap items-center gap-1.5 sm:max-w-3/5 sm:justify-end">
        {actions(data ?? undefined)}
        {failed && (
          <Button
            variant="outline"
            size="sm"
            aria-label={t("retry_config", { title })}
            onClick={retry}
          >
            {t("retry")}
          </Button>
        )}
        <Button size="sm" disabled={data === undefined} onClick={edit}>
          {t(`${name}.edit`)}
        </Button>
      </div>
      <Dialog open={editor.open} onOpenChange={saving ? undefined : editor.close}>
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
                <Button type="button" variant="outline" disabled={saving} onClick={editor.close}>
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
