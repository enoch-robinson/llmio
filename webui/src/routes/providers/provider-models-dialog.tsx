import { useCallback, useState } from "react"
import { useTranslation } from "react-i18next"
import { ClipboardCopy } from "lucide-react"
import { toast } from "sonner"
import Loading from "@/components/loading"
import { ErrorState } from "@/components/state-views"
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { getProviderModels } from "@/lib/api"
import { useResource } from "@/lib/use-resource"
import { copyToClipboard } from "@/lib/utils"

type ModelsProps = {
  id: number
  name: string
  close: () => void
}

export function ProviderModelsDialog({ id, name, close }: ModelsProps) {
  const { t } = useTranslation(["providers", "common"])
  const focus = useDialogReturnFocus()
  const load = useCallback(() => getProviderModels(id), [id])
  const report = useCallback((error: unknown) => {
    const message = error instanceof Error ? error.message : String(error)
    toast.error(t("toast.fetch_model_failed", { message }))
  }, [t])
  const { data: models, error, retry } = useResource(load, { keep: "loading", report })
  const [search, setSearch] = useState("")
  const term = search.trim().toLowerCase()
  const matches = term ? models?.filter(model => model.id.toLowerCase().includes(term)) : models
  const placeholder = t("models_dialog.search_placeholder")

  async function copy(name: string) {
    try {
      await copyToClipboard(name)
      toast.success(t("toast.copy_model", { name }))
    } catch {
      toast.error(t("toast.copy_failed"))
    }
  }

  return (
    <Dialog open onOpenChange={close}>
      <DialogContent {...focus} className="flex max-h-[90dvh] flex-col gap-3 overflow-y-auto sm:max-w-2xl">
        <DialogHeader className="shrink-0 pe-6">
          <DialogTitle className="[overflow-wrap:anywhere]">{t("models_dialog.title", { name })}</DialogTitle>
          <DialogDescription>{t("models_dialog.desc")}</DialogDescription>
        </DialogHeader>
        {models && models.length > 0 && (
          <Input
            aria-label={placeholder}
            placeholder={placeholder}
            value={search}
            onChange={event => setSearch(event.target.value)}
            className="shrink-0"
          />
        )}
        {error !== undefined ? (
          <ErrorState
            title={t("common:status.error")}
            message={t("toast.fetch_model_failed", { message: error || t("common:unknown") })}
            retryLabel={t("retry")}
            onRetry={retry}
          />
        ) : !matches ? <Loading message={t("models_dialog.loading")} /> : (
          <div className="min-h-18 max-h-96 space-y-1.5 overflow-y-auto">
            {!matches.length && (
              <div className="text-center text-muted-foreground py-6">
                {t(models?.length ? "models_dialog.no_match" : "models_dialog.no_data")}
              </div>
            )}
            {matches.map((model, index) => (
              <div key={index} className="inset-surface flex items-center gap-3 rounded-md border p-1.5 ps-3">
                <div className="min-w-0 flex-1 font-medium [overflow-wrap:anywhere]">{model.id}</div>
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => copy(model.id)}
                  aria-label={`${t("common:actions.copy")} ${model.id}`}
                  className="size-(--control-sm) rounded-sm p-0"
                >
                  <ClipboardCopy aria-hidden="true" className="size-4" />
                </Button>
              </div>
            ))}
          </div>
        )}
        <DialogFooter className="shrink-0">
          <Button onClick={close}>{t("common:actions.close")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
