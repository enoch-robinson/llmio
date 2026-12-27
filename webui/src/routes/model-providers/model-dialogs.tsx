import { withPrivacyChoice } from "@/lib/privacy"
import { PrivacyAfterCreate } from "@/components/privacy-setup"
import { useEffect, useMemo, useState } from "react"
import { zodResolver } from "@hookform/resolvers/zod"
import { useForm, type FieldErrors } from "react-hook-form"
import { useTranslation } from "react-i18next"

import { Button } from "@/components/ui/button"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from "@/components/ui/form"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import type { Model } from "@/lib/api"
import {
  createModelEditSchema,
  emptyModelForm,
  toFormValues,
  type ModelFormValues,
  type useModelEditor,
} from "@/routes/model-providers/use-model-editor"
import { ModelDiscoveryFields } from "@/routes/model-providers/model-discovery-fields"
import { useModelMetadataPreview } from "@/routes/model-providers/use-model-metadata-preview"
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"

export function ModelFormDialog({ editor }: { editor: ReturnType<typeof useModelEditor> }) {
  const { open, editing, saving, close, submit } = editor
  const { t } = useTranslation(["models", "common"])
  const { t: tModels } = useTranslation("models")
  const schema = useMemo(() => createModelEditSchema(tModels), [tModels])
  const returnFocus = useDialogReturnFocus()
  const [discoveryOpen, setDiscoveryOpen] = useState(false)
  const form = useForm<ModelFormValues>({
    resolver: zodResolver(schema),
    defaultValues: emptyModelForm,
  })
  const watchedName = form.watch("name")
  const metadataPreview = useModelMetadataPreview(open, watchedName)

  useEffect(() => {
    if (open) {
      form.reset(editing ? toFormValues(editing) : emptyModelForm)
      setDiscoveryOpen(false)
    }
  }, [open, editing, form])

  const handleInvalid = (errors: FieldErrors<ModelFormValues>) => {
    if (errors.discovery) setDiscoveryOpen(true)
  }

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next && !saving) close() }}>
      <DialogContent {...returnFocus} showCloseButton={!saving} className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{editing ? t("model_form.edit_title") : t("model_form.add_title")}</DialogTitle>
          <DialogDescription>
            {editing ? t("model_form.edit_desc") : t("model_form.add_desc")}
          </DialogDescription>
        </DialogHeader>
        <Form {...form}>
          <form onSubmit={form.handleSubmit(withPrivacyChoice(submit), handleInvalid)} className="space-y-4">
            {(["name", "remark"] as const).map(name => (
              <FormField
                key={name}
                control={form.control}
                name={name}
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t(`model_form.${name}`)}</FormLabel>
                    <FormControl>
                      {name === "remark" ? <Textarea {...field} rows={3} /> : <Input {...field} />}
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />
            ))}

            <div className="grid grid-cols-2 gap-4">
              {(["max_retry", "time_out"] as const).map(name => (
                <FormField
                  key={name}
                  control={form.control}
                  name={name}
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel>{t(name === "max_retry" ? "model_form.max_retry" : "model_form.timeout")}</FormLabel>
                      <FormControl>
                        <Input type="number" {...field} onChange={e => field.onChange(+e.target.value)} />
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />
              ))}
            </div>

            {(["breaker", "prefer_direct"] as const).map(name => (
              <FormField
                key={name}
                control={form.control}
                name={name}
                render={({ field }) => (
                  <FormItem className="flex flex-row items-center justify-between rounded-lg border p-4">
                    <div className="space-y-0.5">
                      <FormLabel className="text-base">{t(`model_form.${name}`)}</FormLabel>
                      {name === "prefer_direct" && (
                        <p className="text-[13px] text-muted-foreground">{t("model_form.prefer_direct_desc")}</p>
                      )}
                    </div>
                    <FormControl>
                      <Checkbox checked={field.value} onCheckedChange={field.onChange} />
                    </FormControl>
                  </FormItem>
                )}
              />
            ))}

            <FormField
              control={form.control}
              name="strategy"
              render={({ field }) => (
                <FormItem className="rounded-lg border p-4 space-y-3">
                  <div className="flex flex-col gap-1">
                    <FormLabel className="text-base">{t("model_form.strategy")}</FormLabel>
                  </div>
                  <div className="grid gap-2 sm:grid-cols-2">
                    {(["lottery", "rotor"] as const).map(strategy => (
                      <label
                        key={strategy}
                        className="flex cursor-pointer items-start gap-3 rounded-md border p-3 hover:bg-accent"
                      >
                        <FormControl>
                          <Checkbox
                            checked={field.value === strategy}
                            onCheckedChange={(checked) => {
                              if (checked) field.onChange(strategy)
                            }}
                          />
                        </FormControl>
                        <div className="space-y-1">
                          <p className="font-medium leading-none">{t(`model_form.strategy_${strategy}_title`)}</p>
                          <p className="text-[13px] text-muted-foreground">{t(`model_form.strategy_${strategy}_desc`)}</p>
                        </div>
                      </label>
                    ))}
                  </div>
                  <FormMessage />
                </FormItem>
              )}
            />

            <ModelDiscoveryFields
              open={discoveryOpen}
              onOpenChange={setDiscoveryOpen}
              metadata={metadataPreview}
            />

            {!editing && <PrivacyAfterCreate />}
            <DialogFooter>
              <Button type="button" variant="outline" onClick={close} disabled={saving}>
                {t("model_form.cancel")}
              </Button>
              <Button type="submit" disabled={saving}>
                {saving ? t("model_form.saving") : editing ? t("common:actions.update") : t("common:actions.create")}
              </Button>
            </DialogFooter>
          </form>
        </Form>
      </DialogContent>
    </Dialog>
  )
}

type ModelDeleteDialogProps = {
  open: boolean
  /** 待删除的模型：名字取自它，页面不必再回查 */
  model: Model | null
  deleting: boolean
  onClose: () => void
  onConfirm: () => void
}

export function ModelDeleteDialog({ open, model, deleting, onClose, onConfirm }: ModelDeleteDialogProps) {
  const { t } = useTranslation(["models", "common"])

  return (
    <AlertDialog open={open} onOpenChange={(next) => { if (!next) onClose() }}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{t("delete_model_dialog.title")}</AlertDialogTitle>
          <AlertDialogDescription>
            {t("delete_model_dialog.description", { name: model ? `「${model.Name}」` : "" })}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel disabled={deleting}>{t("common:actions.cancel")}</AlertDialogCancel>
          <AlertDialogAction onClick={onConfirm} disabled={deleting}>
            {deleting ? t("common:actions.deleting") : t("common:actions.confirm_delete")}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
