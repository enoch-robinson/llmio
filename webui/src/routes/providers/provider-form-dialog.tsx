import { useId, type ReactNode } from "react"
import type { ControllerRenderProps } from "react-hook-form"
import { useTranslation } from "react-i18next"
import { Check, X } from "lucide-react"
import { PrivacyAfterCreate } from "@/components/privacy-setup"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Form, FormControl, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group"
import { Textarea } from "@/components/ui/textarea"
import { cn } from "@/lib/utils"
import { CHATGPT_OAUTH_PROVIDER_TYPE } from "./chatgpt-api"
import { useProviderForm, type ProviderEditor, type ProviderFormValues as Values } from "./use-provider-form"

type DialogProps = ProviderEditor & {
  templateNotice: ReactNode
  restoreFocus: (event: Event) => void
  manage: () => void
}

export function ProviderFormDialog(props: DialogProps) {
  const { provider, templates, templateNotice, restoreFocus, manage } = props
  const { t } = useTranslation(["providers", "common"])
  const { form, type, managed, draft, changeConfig, submit, requestClose } = useProviderForm(props)
  const saving = form.formState.isSubmitting
  const submitLabel = provider ? t("common:actions.update") : t("common:actions.create")
  const configId = useId()
  const options = templates.map(item => item.type).filter(value => !provider || value !== CHATGPT_OAUTH_PROVIDER_TYPE)
  const missingType = type && !options.includes(type)
  if (missingType) options.push(type)

  function field(
    name: keyof Values,
    render: (field: ControllerRenderProps<Values>) => ReactNode,
    hint?: ReactNode,
  ) {
    return (
      <FormField
        control={form.control}
        name={name}
        rules={{
          required: name === "name" || name === "type" ? t(`form.${name}_required`) : false,
          validate: () => name !== "config" || draft !== "" || t("form.config_required"),
        }}
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t(`form.${name}_label`)}</FormLabel>
            {render(field)}
            {hint}
            <FormMessage />
          </FormItem>
        )}
      />
    )
  }

  function textInput(input: ControllerRenderProps<Values>) {
    const placeholder = input.name === "proxy" || input.name === "console"
      ? t(`form.${input.name}_placeholder`)
      : undefined
    return (
      <FormControl>
        <Input {...input} placeholder={placeholder} />
      </FormControl>
    )
  }

  function configInput(input: ControllerRenderProps<Values>) {
    if (typeof draft === "string") {
      return (
        <FormControl>
          <Textarea
            {...input}
            value={draft}
            onChange={event => changeConfig(event.target.value)}
            className="resize-none whitespace-pre overflow-x-auto"
          />
        </FormControl>
      )
    }
    const entries = Object.entries(draft)
    if (!entries.length) return <p className="text-sm text-muted-foreground">{t("form.no_config")}</p>
    return (
      <div className="space-y-3">
        {entries.map(([key, value], index) => (
          <div key={key} className="space-y-1">
            <Label htmlFor={`${configId}-${index}`} className="text-xs font-medium text-muted-foreground">
              {key}
            </Label>
            <Input
              id={`${configId}-${index}`}
              value={value}
              onChange={event => changeConfig({ ...draft, [key]: event.target.value })}
              placeholder={t("form.config_key_placeholder", { key })}
            />
          </div>
        ))}
      </div>
    )
  }

  const types = ({ onChange }: ControllerRenderProps<Values>) => (
    <FormControl>
      <RadioGroup disabled={saving} value={type} onValueChange={onChange} className="flex flex-wrap gap-2">
        {options.map(value => (
          <label
            key={value}
            htmlFor={`provider-type-${value}`}
            className={cn(
              "flex cursor-pointer items-center gap-2 rounded-md border border-border px-3 py-2 text-sm has-[:focus-visible]:ring-[3px] has-[:focus-visible]:ring-ring/50",
              type === value && "bg-primary/10",
            )}
          >
            <RadioGroupItem id={`provider-type-${value}`} value={value} className="sr-only" />
            <span aria-hidden="true" className={cn(
              "size-(--space-inset) shrink-0 rounded-sm border border-input shadow-xs dark:bg-input/30",
              type === value && "bg-primary text-primary-foreground dark:bg-primary",
            )}>
              {type === value && <Check className="size-3.5" />}
            </span>
            <span className="select-none">
              {value === CHATGPT_OAUTH_PROVIDER_TYPE ? t("chatgpt.type_label") : value}
            </span>
          </label>
        ))}
      </RadioGroup>
    </FormControl>
  )

  return (
    <Dialog open onOpenChange={requestClose}>
      <DialogContent onCloseAutoFocus={restoreFocus} showCloseButton={false} className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader className="pe-6">
          <DialogTitle>{t(provider ? "form.edit_title" : "form.add_title")}</DialogTitle>
          <DialogDescription>{t(provider ? "form.edit_desc" : "form.add_desc")}</DialogDescription>
        </DialogHeader>
        <Form {...form}>
          <form onSubmit={submit} aria-busy={saving} className="space-y-4 min-w-0">
            <fieldset disabled={saving} className="space-y-4 min-w-0">
              {!managed && field("name", textInput)}
              {field("type", types, templateNotice || (missingType && (
                <p className="text-xs text-muted-foreground">{t("form.type_not_in_template", { type })}</p>
              )))}
              {!managed && (
                <>
                  {field("config", configInput)}
                  {field("proxy", textInput)}
                  {field("error_matcher", input => (
                    <FormControl>
                      <Textarea
                        {...input}
                        placeholder={t("form.error_matcher_placeholder")}
                        className="resize-y min-h-[88px]"
                      />
                    </FormControl>
                  ), <p className="text-xs text-muted-foreground">{t("form.error_matcher_hint")}</p>)}
                  {field("console", textInput)}
                  {!provider && <PrivacyAfterCreate />}
                </>
              )}
            </fieldset>
            <DialogFooter>
              <DialogClose asChild>
                <Button type="button" variant="outline" disabled={saving}>{t("common:actions.cancel")}</Button>
              </DialogClose>
              {managed ? (
                <Button type="button" disabled={saving} onClick={manage}>{t("chatgpt.provider.manage")}</Button>
              ) : (
                <Button type="submit" disabled={saving}>
                  {saving ? t("common:actions.saving") : submitLabel}
                </Button>
              )}
            </DialogFooter>
          </form>
        </Form>
        <DialogClose asChild>
          <Button
            variant="ghost"
            size="icon-sm"
            disabled={saving}
            className="absolute end-3 top-3"
            aria-label={t("common:actions.close")}
          >
            <X aria-hidden="true" />
          </Button>
        </DialogClose>
      </DialogContent>
    </Dialog>
  )
}
