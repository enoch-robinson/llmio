import { useEffect, useState } from "react"
import { useFormContext } from "react-hook-form"
import { useTranslation } from "react-i18next"
import { ChevronDown } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { FormControl, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Textarea } from "@/components/ui/textarea"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import {
  discoveryConfiguredCount,
  MAX_DISCOVERY_DESCRIPTION,
  MAX_DISCOVERY_DISPLAY_NAME,
  REASONING_EFFORTS,
} from "@/lib/model-discovery"
import type { ModelFormValues } from "@/routes/model-providers/use-model-editor"
import type { ModelMetadataPreviewState } from "@/routes/model-providers/use-model-metadata-preview"

type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
  metadata?: ModelMetadataPreviewState
}

const AUTO_EFFORT_VALUE = "__auto__"
const limits = ["context_limit", "output_limit"] as const
const prices = ["input_price", "output_price", "cache_read_price"] as const

function AutoMetadataPreview({ loading, result, error }: ModelMetadataPreviewState) {
  const { t } = useTranslation("models", { keyPrefix: "model_form.discovery.auto" })

  function status() {
    if (loading) return t("loading")
    if (error) return t("failed", { message: error })
    if (!result) return t("idle")
    switch (result.reason) {
      case "catalog_unavailable": return t("unavailable")
      case "deprecated_model": return t("deprecated")
      case "conflict": return t("conflict")
      case "disabled": return t("disabled")
      default: return t("not_found")
    }
  }

  function matchedPreview() {
    if (!result) return null
    const { reasoning, supports_pdf_input, reasoning_efforts, default_reasoning_effort } = result
    const details: string[] = []
    for (const key of limits) {
      if (result[key]) details.push(t(key, { value: result[key] }))
    }
    if (typeof reasoning === "boolean") details.push(t(`reasoning_${reasoning}`))
    if (typeof supports_pdf_input === "boolean") details.push(t(`supports_pdf_${supports_pdf_input}`))
    if (reasoning !== false && reasoning_efforts?.length) {
      details.push(t("reasoning_efforts", { levels: reasoning_efforts.join(" / ") }))
    }
    if (reasoning !== false && default_reasoning_effort) {
      details.push(t("default_reasoning_effort", { value: default_reasoning_effort }))
    }
    const unknown = t("unknown")
    return (
      <div className="mt-1 space-y-1">
        <p className="text-muted-foreground">
          {t("source_line", { source: result.source || unknown, model: result.model || unknown })}
        </p>
        {details.length ? (
          <p className="text-foreground">{details.join("；")}</p>
        ) : (
          <p className="text-muted-foreground">{t("matched_no_fields")}</p>
        )}
        <p className="text-[11px] text-muted-foreground">{t("preview_only")}</p>
      </div>
    )
  }

  return (
    <div className="rounded-lg border bg-muted/30 px-3 py-2 text-xs">
      <p className="font-medium">{t("title")}</p>
      {!loading && !error && result?.matched === true ? (
        matchedPreview()
      ) : (
        <p className="mt-1 text-muted-foreground">{status()}</p>
      )}
    </div>
  )
}

export function ModelDiscoveryFields({ open, onOpenChange, metadata }: Props) {
  const { t } = useTranslation("models", { keyPrefix: "model_form.discovery" })
  const form = useFormContext<ModelFormValues>()
  const discovery = form.watch("discovery")
  const count = discoveryConfiguredCount(discovery)
  const { reasoning_efforts: selected, default_reasoning_effort: preferred } = discovery
  const disabled = discovery.reasoning === "false"
  const match = metadata?.result?.matched === true ? metadata.result : null
  const recommended = REASONING_EFFORTS.filter(
    (level) => match?.reasoning !== false && match?.reasoning_efforts?.includes(level),
  )
  const recommendationKey = recommended.join("|")
  const [showAll, setShowAll] = useState(false)
  useEffect(() => {
    setShowAll(false)
  }, [recommendationKey])

  const canToggle = !disabled && recommended.length > 0 && recommended.length < REASONING_EFFORTS.length
  const visible = REASONING_EFFORTS.filter((level) =>
    showAll || !recommended.length || recommended.includes(level) || selected.includes(level) || level === preferred,
  )
  const defaults = !recommended.length && selected.length ? selected : visible

  function textField(
    name: "display_name" | "description" | (typeof limits)[number] | (typeof prices)[number],
    props: { placeholder: string; maxLength?: number; inputMode?: "numeric" | "decimal" },
  ) {
    const label = name === "description" ? "public_description" : name
    return (
      <FormField
        key={name}
        control={form.control}
        name={`discovery.${name}`}
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t(label)}</FormLabel>
            <FormControl>
              {name === "description" ? <Textarea {...field} {...props} rows={3} /> : <Input {...field} {...props} />}
            </FormControl>
            <FormMessage />
          </FormItem>
        )}
      />
    )
  }

  function capability(name: "reasoning" | "supports_pdf_input") {
    return (
      <FormField
        control={form.control}
        name={`discovery.${name}`}
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t(name)}</FormLabel>
            <Select
              value={field.value}
              onValueChange={(value) => {
                field.onChange(value)
                if (name === "reasoning" && value === "false") {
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
                {(["auto", "true", "false"] as const).map((value) => (
                  <SelectItem key={value} value={value}>{t(`tri_state_${value}`)}</SelectItem>
                ))}
              </SelectContent>
            </Select>
            <FormMessage />
          </FormItem>
        )}
      />
    )
  }

  return (
    <>
      {metadata && <AutoMetadataPreview {...metadata} />}
      <Collapsible open={open} onOpenChange={onOpenChange} className="rounded-lg border">
        <CollapsibleTrigger className="group flex w-full items-start gap-2.5 rounded-lg px-4 py-3 text-start hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring">
          <ChevronDown
            aria-hidden="true"
            className="mt-0.5 size-4 shrink-0 text-muted-foreground group-data-[state=open]:rotate-180"
          />
          <span className="min-w-0 flex-1 space-y-0.5">
            <span className="flex flex-wrap items-center gap-2 text-base font-medium">
              {t("title")}
              {count > 0 ? (
                <Badge variant="secondary" className="tabular-nums">{t("configured_count", { count })}</Badge>
              ) : (
                <span className="text-xs font-normal text-muted-foreground">{t("optional")}</span>
              )}
            </span>
            <span className="block text-[13px] font-normal text-muted-foreground">{t("description")}</span>
          </span>
        </CollapsibleTrigger>
        <CollapsibleContent className="space-y-4 border-t p-4">
          <p className="text-xs leading-relaxed text-muted-foreground">{t("privacy_note")}</p>
          {textField("display_name", {
            maxLength: MAX_DISCOVERY_DISPLAY_NAME,
            placeholder: t("display_name_placeholder"),
          })}
          {textField("description", {
            maxLength: MAX_DISCOVERY_DESCRIPTION,
            placeholder: t("public_description_placeholder"),
          })}
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            {limits.map((name) => {
              const value = match?.[name]
              const placeholder = value ? t("auto.placeholder", { value }) : t("auto_placeholder")
              return textField(name, { inputMode: "numeric", placeholder })
            })}
          </div>
          <p className="text-xs text-muted-foreground">{t("token_hint")}</p>
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            {capability("reasoning")}
            {capability("supports_pdf_input")}
          </div>
          <FormField
            control={form.control}
            name="discovery.reasoning_efforts"
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t("reasoning_efforts")}</FormLabel>
                <FormControl>
                  <ToggleGroup
                    type="multiple"
                    variant="outline"
                    size="sm"
                    value={field.value}
                    onValueChange={(next) => {
                      field.onChange(next)
                      if (next.length && form.getValues("discovery.reasoning") === "auto") {
                        form.setValue("discovery.reasoning", "true")
                      }
                    }}
                    disabled={disabled}
                    aria-label={t("reasoning_efforts")}
                    className="flex flex-wrap justify-start gap-1"
                  >
                    {visible.map((level) => (
                      <ToggleGroupItem key={level} value={level} disabled={disabled}>
                        {level}
                      </ToggleGroupItem>
                    ))}
                  </ToggleGroup>
                </FormControl>
                {canToggle && (
                  <Button
                    type="button"
                    variant="link"
                    size="sm"
                    className="h-auto self-start px-0 text-xs"
                    onClick={() => setShowAll((value) => !value)}
                  >
                    {showAll ? t("reasoning_efforts_show_recommended") : t("reasoning_efforts_show_all")}
                  </Button>
                )}
                <p className="text-xs text-muted-foreground">
                  {disabled ? t("reasoning_false_levels_hint") : t("reasoning_efforts_hint")}
                </p>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={form.control}
            name="discovery.default_reasoning_effort"
            render={({ field }) => {
              const available: string[] = [...defaults]
              if (field.value && !available.includes(field.value)) available.push(field.value)
              return (
                <FormItem>
                  <FormLabel>{t("default_reasoning_effort")}</FormLabel>
                  <Select
                    value={field.value || AUTO_EFFORT_VALUE}
                    onValueChange={(value) => field.onChange(value === AUTO_EFFORT_VALUE ? "" : value)}
                    disabled={disabled}
                  >
                    <FormControl>
                      <SelectTrigger className="w-full">
                        <SelectValue />
                      </SelectTrigger>
                    </FormControl>
                    <SelectContent>
                      <SelectItem value={AUTO_EFFORT_VALUE}>{t("default_reasoning_auto")}</SelectItem>
                      {available.map((level) => (
                        <SelectItem key={level} value={level}>{level}</SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <p className="text-xs text-muted-foreground">{t("default_reasoning_hint")}</p>
                  <FormMessage />
                </FormItem>
              )
            }}
          />
          <div className="space-y-2">
            <div className="space-y-0.5">
              <p className="text-sm font-medium">{t("pricing")}</p>
              <p className="text-xs text-muted-foreground">{t("pricing_hint")}</p>
            </div>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
              {prices.map((name) => textField(name, { inputMode: "decimal", placeholder: t("price_placeholder") }))}
            </div>
          </div>
        </CollapsibleContent>
      </Collapsible>
    </>
  )
}
