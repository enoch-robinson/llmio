import { useState } from "react"
import { useController, useForm, useFormContext } from "react-hook-form"
import { useTranslation } from "react-i18next"
import { zodResolver } from "@hookform/resolvers/zod"
import { ChevronDownIcon, RefreshCw } from "lucide-react"
import { z } from "zod"
import { HelpPopover } from "@/components/help-popover"
import { Button } from "@/components/ui/button"
import { Calendar } from "@/components/ui/calendar"
import { Checkbox } from "@/components/ui/checkbox"
import { DialogClose, DialogFooter } from "@/components/ui/dialog"
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form"
import { Input } from "@/components/ui/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Switch } from "@/components/ui/switch"
import type { AuthKey, AuthKeyPayload, Model } from "@/lib/api"
import type { useResource } from "@/lib/use-resource"
import { cn } from "@/lib/utils"
import { localEndOfDayIso } from "@/routes/auth-key-expiry"

const formSchema = z.object({
  name: z.string().min(1),
  key: z.string().optional(),
  status: z.boolean(),
  io_log: z.boolean(),
  allow_all: z.boolean(),
  models: z.array(z.string()),
  expires_at: z.string().nullable().optional(),
}).refine(value => value.allow_all || value.models.length > 0, { path: ["models"] })

type ModelOptions = ReturnType<typeof useResource<Model[]>>

export function IoLogHelp() {
  const { t } = useTranslation("auth-keys")
  return <HelpPopover label={t("table.io_log_help_label")}>{t("table.io_log_help")}</HelpPopover>
}

function ModelAccess({ options, locked }: { options: ModelOptions; locked: boolean }) {
  const { t } = useTranslation("auth-keys")
  const { control } = useFormContext<AuthKeyPayload>()
  const { field: allowAll } = useController({ control, name: "allow_all" })
  const [search, setSearch] = useState("")
  const models = options.data ?? []
  const term = search.toLowerCase()
  const matches = term ? models.filter(model => model.Name.toLowerCase().includes(term)) : models

  return (
    <FormField
      control={control}
      name="models"
      render={({ field }) => (
        <FormItem className="rounded-lg space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <FormLabel>{t("form.models_label")}</FormLabel>
            <div className="flex items-center gap-1.5 text-sm">
              <span className="text-muted-foreground">{t("form.allow_all_label")}</span>
              <Checkbox
                aria-label={t("form.allow_all_label")}
                aria-describedby={allowAll.value ? "all-models-hint" : undefined}
                checked={allowAll.value}
                disabled={locked}
                onCheckedChange={checked => allowAll.onChange(checked === true)}
              />
            </div>
          </div>
          {allowAll.value && (
            <p id="all-models-hint" className="text-xs text-muted-foreground">
              {t("form.allow_all_hint")}
            </p>
          )}
          <FormControl>
            <Input
              placeholder={t("form.search_model_placeholder")}
              value={search}
              onChange={event => setSearch(event.target.value)}
              disabled={allowAll.value || locked}
            />
          </FormControl>
          <div className={cn(
            "inset-surface border rounded-md p-3 h-48 overflow-y-auto space-y-1.5",
            allowAll.value && "opacity-50 pointer-events-none",
          )}>
            {options.loading ? (
              <p role="status" aria-busy="true" className="text-sm text-muted-foreground">
                {t("models_loading")}
              </p>
            ) : options.error !== undefined ? (
              <div className="flex flex-col items-start gap-1.5">
                <p className="text-sm text-status-critical-ink">{t("form.models_load_failed")}</p>
                <p className="reading break-all text-xs text-muted-foreground">{options.error}</p>
                <Button type="button" variant="outline" size="sm" className="gap-1.5" onClick={options.retry} disabled={locked}>
                  <RefreshCw className="size-3.5" aria-hidden="true" />
                  {t("retry")}
                </Button>
              </div>
            ) : matches.length === 0 ? (
              <p className="text-sm text-muted-foreground">{t("form.no_model_match")}</p>
            ) : matches.map(({ ID, Name }) => (
              <label key={ID} className="flex items-center gap-1.5 text-sm cursor-pointer">
                <Checkbox
                  checked={field.value.includes(Name)}
                  disabled={locked}
                  onCheckedChange={checked => {
                    const next = new Set(field.value)
                    if (checked === true) next.add(Name)
                    else next.delete(Name)
                    field.onChange([...next])
                  }}
                  className="border-muted-foreground/50"
                />
                <span className="text-foreground">{Name}</span>
              </label>
            ))}
          </div>
          <FormMessage />
        </FormItem>
      )}
    />
  )
}

function ExpiryField({ locked }: { locked: boolean }) {
  const { t } = useTranslation(["auth-keys", "common"])
  const { control } = useFormContext<AuthKeyPayload>()
  const [open, setOpen] = useState(false)
  const today = new Date()
  const tomorrow = new Date(today.getFullYear(), today.getMonth(), today.getDate() + 1)

  return (
    <FormField
      control={control}
      name="expires_at"
      render={({ field }) => {
        const date = field.value ? new Date(field.value) : undefined
        const selected = date && !Number.isNaN(date.getTime()) ? date : undefined
        const label = selected ? selected.toLocaleDateString() : t("form.select_date")
        function selectDate(next?: Date) {
          if (locked) return
          field.onChange(next ? localEndOfDayIso(next) : null)
          setOpen(false)
        }
        return (
          <FormItem className="grid gap-1.5">
            <FormLabel>{t("form.expires_label")}</FormLabel>
            <div className="flex items-center gap-1.5">
              <Popover open={open} onOpenChange={next => setOpen(locked ? false : next)} modal>
                <PopoverTrigger asChild>
                  <FormControl>
                    <Button
                      type="button"
                      variant="outline"
                      aria-label={label}
                      className="min-w-0 max-w-48 flex-1 justify-between font-normal"
                      disabled={locked}
                    >
                      {label}
                      <ChevronDownIcon />
                    </Button>
                  </FormControl>
                </PopoverTrigger>
                <PopoverContent className="w-auto overflow-hidden p-0" align="start">
                  <Calendar
                    mode="single"
                    selected={selected}
                    captionLayout="dropdown"
                    startMonth={today}
                    disabled={{ before: tomorrow }}
                    endMonth={new Date(today.getFullYear() + 10, 11, 31)}
                    onSelect={selectDate}
                  />
                </PopoverContent>
              </Popover>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="ml-auto text-muted-foreground"
                onClick={() => selectDate()}
                disabled={!field.value || locked}
              >
                {t("common:actions.reset")}
              </Button>
            </div>
            <FormDescription className="text-xs">{t("form.expires_hint")}</FormDescription>
            <FormMessage />
          </FormItem>
        )
      }}
    />
  )
}

type AuthKeyFormProps = {
  editing: AuthKey | null
  saving: boolean
  options: ModelOptions
  onSubmit: (payload: AuthKeyPayload) => Promise<void>
}

export function AuthKeyForm({ editing, saving, options, onSubmit }: AuthKeyFormProps) {
  const { t } = useTranslation("auth-keys")
  const form = useForm<AuthKeyPayload>({
    resolver: zodResolver(formSchema),
    defaultValues: {
      name: editing?.Name ?? "",
      key: editing?.Key,
      status: editing ? editing.Status ?? false : true,
      io_log: editing?.IOLog ?? false,
      allow_all: editing?.AllowAll ?? true,
      models: editing?.Models ?? [],
      expires_at: editing?.ExpiresAt ?? null,
    },
  })
  const submit = (values: AuthKeyPayload) => onSubmit({
    ...values,
    key: values.key?.trim() || undefined,
    models: values.allow_all ? [] : values.models,
    expires_at: values.expires_at ?? undefined,
  })

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit(submit)} className="min-w-0 space-y-3">
        <FormField
          control={form.control}
          name="name"
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t("form.name_label")}</FormLabel>
              <FormControl>
                <Input {...field} disabled={saving} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name="io_log"
          render={({ field }) => (
            <FormItem className="inset-surface flex flex-row items-center justify-between rounded-md border p-3">
              <div className="flex items-center gap-1.5">
                <FormLabel>{t("form.io_log_label")}</FormLabel>
                <IoLogHelp />
              </div>
              <FormControl>
                <Switch checked={field.value} onCheckedChange={field.onChange} disabled={saving} />
              </FormControl>
            </FormItem>
          )}
        />
        <ModelAccess options={options} locked={saving} />
        <ExpiryField locked={saving} />
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline">{t("form.cancel")}</Button>
          </DialogClose>
          <Button type="submit" disabled={saving}>
            {saving ? t("form.saving") : t("form.save")}
          </Button>
        </DialogFooter>
      </form>
    </Form>
  )
}
