import { useFormContext } from "react-hook-form"
import { useTranslation } from "react-i18next"
import { ChevronDown } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import {
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from "@/components/ui/form"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Textarea } from "@/components/ui/textarea"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import {
  discoveryConfiguredCount,
  REASONING_EFFORTS,
  type ModelDiscoveryFormValues,
} from "@/lib/model-discovery"
import type { ModelFormValues } from "@/routes/model-providers/use-model-editor"

type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
}

const AUTO_EFFORT_VALUE = "__auto__"

export function ModelDiscoveryFields({ open, onOpenChange }: Props) {
  const { t } = useTranslation(["models"])
  const form = useFormContext<ModelFormValues>()
  const discovery = form.watch("discovery") as ModelDiscoveryFormValues
  const reasoning = discovery.reasoning
  const reasoningEfforts = discovery.reasoning_efforts
  const levelsDisabled = reasoning === "false"
  const configuredCount = discoveryConfiguredCount(discovery)

  return (
    <Collapsible open={open} onOpenChange={onOpenChange} className="rounded-lg border">
      <CollapsibleTrigger className="group flex w-full items-start gap-2.5 rounded-lg px-4 py-3 text-start hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring">
        <ChevronDown
          aria-hidden="true"
          className="mt-0.5 size-4 shrink-0 text-muted-foreground group-data-[state=open]:rotate-180"
        />
        <span className="min-w-0 flex-1 space-y-0.5">
          <span className="flex flex-wrap items-center gap-2 text-base font-medium">
            {t("model_form.discovery.title")}
            {configuredCount > 0 ? (
              <Badge variant="secondary" className="tabular-nums">
                {t("model_form.discovery.configured_count", { count: configuredCount })}
              </Badge>
            ) : (
              <span className="text-xs font-normal text-muted-foreground">
                {t("model_form.discovery.optional")}
              </span>
            )}
          </span>
          <span className="block text-[13px] font-normal text-muted-foreground">
            {t("model_form.discovery.description")}
          </span>
        </span>
      </CollapsibleTrigger>

      <CollapsibleContent className="space-y-4 border-t p-4">
        <p className="text-xs leading-relaxed text-muted-foreground">
          {t("model_form.discovery.privacy_note")}
        </p>

        <FormField
          control={form.control}
          name="discovery.display_name"
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t("model_form.discovery.display_name")}</FormLabel>
              <FormControl>
                <Input
                  {...field}
                  maxLength={100}
                  placeholder={t("model_form.discovery.display_name_placeholder")}
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        <FormField
          control={form.control}
          name="discovery.description"
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t("model_form.discovery.public_description")}</FormLabel>
              <FormControl>
                <Textarea
                  {...field}
                  rows={3}
                  maxLength={2000}
                  placeholder={t("model_form.discovery.public_description_placeholder")}
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <FormField
            control={form.control}
            name="discovery.context_limit"
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t("model_form.discovery.context_limit")}</FormLabel>
                <FormControl>
                  <Input
                    {...field}
                    inputMode="numeric"
                    placeholder={t("model_form.discovery.auto_placeholder")}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={form.control}
            name="discovery.output_limit"
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t("model_form.discovery.output_limit")}</FormLabel>
                <FormControl>
                  <Input
                    {...field}
                    inputMode="numeric"
                    placeholder={t("model_form.discovery.auto_placeholder")}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
        </div>
        <p className="text-xs text-muted-foreground">{t("model_form.discovery.token_hint")}</p>

        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <FormField
            control={form.control}
            name="discovery.reasoning"
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t("model_form.discovery.reasoning")}</FormLabel>
                <Select
                  value={field.value}
                  onValueChange={(value) => {
                    field.onChange(value)
                    if (value === "false") {
                      form.setValue("discovery.reasoning_efforts", [])
                      form.setValue("discovery.default_reasoning_effort", "")
                    }
                  }}
                >
                  <FormControl>
                    <SelectTrigger className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                  </FormControl>
                  <SelectContent>
                    <SelectItem value="auto">{t("model_form.discovery.tri_state_auto")}</SelectItem>
                    <SelectItem value="true">{t("model_form.discovery.tri_state_true")}</SelectItem>
                    <SelectItem value="false">{t("model_form.discovery.tri_state_false")}</SelectItem>
                  </SelectContent>
                </Select>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name="discovery.supports_pdf_input"
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t("model_form.discovery.supports_pdf_input")}</FormLabel>
                <Select value={field.value} onValueChange={field.onChange}>
                  <FormControl>
                    <SelectTrigger className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                  </FormControl>
                  <SelectContent>
                    <SelectItem value="auto">{t("model_form.discovery.tri_state_auto")}</SelectItem>
                    <SelectItem value="true">{t("model_form.discovery.tri_state_true")}</SelectItem>
                    <SelectItem value="false">{t("model_form.discovery.tri_state_false")}</SelectItem>
                  </SelectContent>
                </Select>
                <FormMessage />
              </FormItem>
            )}
          />
        </div>

        <FormField
          control={form.control}
          name="discovery.reasoning_efforts"
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t("model_form.discovery.reasoning_efforts")}</FormLabel>
              <FormControl>
                <ToggleGroup
                  type="multiple"
                  variant="outline"
                  size="sm"
                  value={field.value}
                  onValueChange={(next) => {
                    field.onChange(next)
                    if (next.length > 0 && form.getValues("discovery.reasoning") === "auto") {
                      form.setValue("discovery.reasoning", "true")
                    }
                  }}
                  disabled={levelsDisabled}
                  aria-label={t("model_form.discovery.reasoning_efforts")}
                  className="flex flex-wrap justify-start gap-1"
                >
                  {REASONING_EFFORTS.map((effort) => (
                    <ToggleGroupItem key={effort} value={effort} disabled={levelsDisabled}>
                      {effort}
                    </ToggleGroupItem>
                  ))}
                </ToggleGroup>
              </FormControl>
              <p className="text-xs text-muted-foreground">
                {levelsDisabled
                  ? t("model_form.discovery.reasoning_false_levels_hint")
                  : t("model_form.discovery.reasoning_efforts_hint")}
              </p>
              <FormMessage />
            </FormItem>
          )}
        />

        <FormField
          control={form.control}
          name="discovery.default_reasoning_effort"
          render={({ field }) => {
            const availableEfforts: string[] =
              reasoningEfforts.length > 0 ? [...reasoningEfforts] : [...REASONING_EFFORTS]
            if (field.value && !availableEfforts.includes(field.value)) {
              availableEfforts.push(field.value)
            }
            return (
              <FormItem>
                <FormLabel>{t("model_form.discovery.default_reasoning_effort")}</FormLabel>
                <Select
                  value={field.value || AUTO_EFFORT_VALUE}
                  onValueChange={(value) =>
                    field.onChange(value === AUTO_EFFORT_VALUE ? "" : value)
                  }
                  disabled={levelsDisabled}
                >
                  <FormControl>
                    <SelectTrigger className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                  </FormControl>
                  <SelectContent>
                    <SelectItem value={AUTO_EFFORT_VALUE}>
                      {t("model_form.discovery.default_reasoning_auto")}
                    </SelectItem>
                    {availableEfforts.map((effort) => (
                      <SelectItem key={effort} value={effort}>
                        {effort}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <p className="text-xs text-muted-foreground">
                  {t("model_form.discovery.default_reasoning_hint")}
                </p>
                <FormMessage />
              </FormItem>
            )
          }}
        />

        <div className="space-y-2">
          <div className="space-y-0.5">
            <p className="text-sm font-medium">{t("model_form.discovery.pricing")}</p>
            <p className="text-xs text-muted-foreground">
              {t("model_form.discovery.pricing_hint")}
            </p>
          </div>
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
            <FormField
              control={form.control}
              name="discovery.input_price"
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t("model_form.discovery.input_price")}</FormLabel>
                  <FormControl>
                    <Input
                      {...field}
                      inputMode="decimal"
                      placeholder={t("model_form.discovery.price_placeholder")}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
            <FormField
              control={form.control}
              name="discovery.output_price"
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t("model_form.discovery.output_price")}</FormLabel>
                  <FormControl>
                    <Input
                      {...field}
                      inputMode="decimal"
                      placeholder={t("model_form.discovery.price_placeholder")}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
            <FormField
              control={form.control}
              name="discovery.cache_read_price"
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t("model_form.discovery.cache_read_price")}</FormLabel>
                  <FormControl>
                    <Input
                      {...field}
                      inputMode="decimal"
                      placeholder={t("model_form.discovery.price_placeholder")}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          </div>
        </div>
      </CollapsibleContent>
    </Collapsible>
  )
}
