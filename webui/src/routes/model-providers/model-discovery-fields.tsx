import { useEffect, useState } from "react"
import { useFormContext } from "react-hook-form"
import { useTranslation } from "react-i18next"
import { ChevronDown } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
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
import type { ModelMetadataPreviewState } from "@/routes/model-providers/use-model-metadata-preview"

type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
  metadata?: ModelMetadataPreviewState
}

const AUTO_EFFORT_VALUE = "__auto__"

function AutoMetadataPreview({ metadata }: { metadata: ModelMetadataPreviewState }) {
  const { t } = useTranslation(["models"])
  const { loading, result, error } = metadata
  const matched = result?.matched === true
  const details: string[] = []

  if (matched && result) {
    if (result.context_limit) {
      details.push(t("model_form.discovery.auto.context_limit", { value: result.context_limit }))
    }
    if (result.output_limit) {
      details.push(t("model_form.discovery.auto.output_limit", { value: result.output_limit }))
    }
    if (result.reasoning === true) {
      details.push(t("model_form.discovery.auto.reasoning_true"))
    } else if (result.reasoning === false) {
      details.push(t("model_form.discovery.auto.reasoning_false"))
    }
    if (result.supports_pdf_input === true) {
      details.push(t("model_form.discovery.auto.supports_pdf_true"))
    } else if (result.supports_pdf_input === false) {
      details.push(t("model_form.discovery.auto.supports_pdf_false"))
    }
    if (result.reasoning !== false) {
      if (result.reasoning_efforts?.length) {
        details.push(
          t("model_form.discovery.auto.reasoning_efforts", {
            levels: result.reasoning_efforts.join(" / "),
          }),
        )
      }
      if (result.default_reasoning_effort) {
        details.push(
          t("model_form.discovery.auto.default_reasoning_effort", {
            value: result.default_reasoning_effort,
          }),
        )
      }
    }
  }

  const reason = result?.reason
  const failureText =
    reason === "catalog_unavailable"
      ? t("model_form.discovery.auto.unavailable")
      : reason === "deprecated_model"
        ? t("model_form.discovery.auto.deprecated")
        : reason === "conflict"
          ? t("model_form.discovery.auto.conflict")
          : reason === "disabled"
            ? t("model_form.discovery.auto.disabled")
            : t("model_form.discovery.auto.not_found")

  return (
    <div className="rounded-lg border bg-muted/30 px-3 py-2 text-xs">
      <p className="font-medium">{t("model_form.discovery.auto.title")}</p>
      {loading ? (
        <p className="mt-1 text-muted-foreground">{t("model_form.discovery.auto.loading")}</p>
      ) : error ? (
        <p className="mt-1 text-muted-foreground">
          {t("model_form.discovery.auto.failed", { message: error })}
        </p>
      ) : matched && result ? (
        <div className="mt-1 space-y-1">
          <p className="text-muted-foreground">
            {t("model_form.discovery.auto.source_line", {
              source: result.source || t("model_form.discovery.auto.unknown"),
              model: result.model || t("model_form.discovery.auto.unknown"),
            })}
          </p>
          {details.length > 0 ? (
            <p className="text-foreground">{details.join("；")}</p>
          ) : (
            <p className="text-muted-foreground">
              {t("model_form.discovery.auto.matched_no_fields")}
            </p>
          )}
          <p className="text-[11px] text-muted-foreground">
            {t("model_form.discovery.auto.preview_only")}
          </p>
        </div>
      ) : result ? (
        <p className="mt-1 text-muted-foreground">{failureText}</p>
      ) : (
        <p className="mt-1 text-muted-foreground">{t("model_form.discovery.auto.idle")}</p>
      )}
    </div>
  )
}

export function ModelDiscoveryFields({ open, onOpenChange, metadata }: Props) {
  const { t } = useTranslation(["models"])
  const form = useFormContext<ModelFormValues>()
  const discovery = form.watch("discovery") as ModelDiscoveryFormValues
  const reasoning = discovery.reasoning
  const reasoningEfforts = discovery.reasoning_efforts
  const defaultEffort = discovery.default_reasoning_effort
  const levelsDisabled = reasoning === "false"
  const configuredCount = discoveryConfiguredCount(discovery)
  const matchedResult = metadata?.result?.matched === true ? metadata.result : null
  const reportedEfforts =
    matchedResult && matchedResult.reasoning !== false ? matchedResult.reasoning_efforts : undefined
  const matchedEfforts =
    reportedEfforts && reportedEfforts.length > 0
      ? REASONING_EFFORTS.filter((effort) => reportedEfforts.includes(effort))
      : []
  const matchedEffortsKey = matchedEfforts.join("|")
  const [showAllEfforts, setShowAllEfforts] = useState(false)

  useEffect(() => {
    setShowAllEfforts(false)
  }, [matchedEffortsKey])

  const manuallyChosen = new Set<string>([
    ...reasoningEfforts,
    ...(defaultEffort ? [defaultEffort] : []),
  ])
  const useMatchedEfforts = matchedEfforts.length > 0 && !showAllEfforts
  const visibleEfforts = useMatchedEfforts
    ? REASONING_EFFORTS.filter(
        (effort) => matchedEfforts.includes(effort) || manuallyChosen.has(effort),
      )
    : [...REASONING_EFFORTS]
  const canToggleEfforts =
    matchedEfforts.length > 0 &&
    matchedEfforts.length < REASONING_EFFORTS.length &&
    !levelsDisabled

  const autoContextPlaceholder =
    matchedResult?.context_limit
      ? t("model_form.discovery.auto.placeholder", { value: matchedResult.context_limit })
      : t("model_form.discovery.auto_placeholder")
  const autoOutputPlaceholder =
    matchedResult?.output_limit
      ? t("model_form.discovery.auto.placeholder", { value: matchedResult.output_limit })
      : t("model_form.discovery.auto_placeholder")

  return (
    <>
      {metadata ? <AutoMetadataPreview metadata={metadata} /> : null}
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
                    placeholder={autoContextPlaceholder}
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
                    placeholder={autoOutputPlaceholder}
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
                  {visibleEfforts.map((effort) => (
                    <ToggleGroupItem key={effort} value={effort} disabled={levelsDisabled}>
                      {effort}
                    </ToggleGroupItem>
                  ))}
                </ToggleGroup>
              </FormControl>
              {canToggleEfforts ? (
                <Button
                  type="button"
                  variant="link"
                  size="sm"
                  className="h-auto self-start px-0 text-xs"
                  onClick={() => setShowAllEfforts((value) => !value)}
                >
                  {showAllEfforts
                    ? t("model_form.discovery.reasoning_efforts_show_recommended")
                    : t("model_form.discovery.reasoning_efforts_show_all")}
                </Button>
              ) : null}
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
            let availableEfforts: string[]
            if (matchedEfforts.length > 0) {
              availableEfforts = showAllEfforts
                ? [...REASONING_EFFORTS]
                : [...visibleEfforts]
            } else {
              availableEfforts =
                reasoningEfforts.length > 0 ? [...reasoningEfforts] : [...REASONING_EFFORTS]
            }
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
    </>
  )
}
