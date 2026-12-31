import { useMemo, useState } from "react"
import { useTranslation } from "react-i18next"
import { ChevronRight, Copy, RefreshCw } from "lucide-react"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/collapsible"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import type { OpenCodeModels } from "@/lib/api"
import {
  buildOpenCodeProviders,
  OpenCodeConfigError,
  suggestProviderID,
  type OpenCodeConfigErrorCode,
  type OpenCodeProtocol,
} from "@/lib/opencode-config"
import { copyToClipboard } from "@/lib/utils"
import { OpenCodeLocalMerge } from "./opencode-local-merge"
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"

type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
  keyName: string
  allowAll: boolean
  keyModels: string[] | null
  availableModels: OpenCodeModels
  modelsLoading?: boolean
  modelsRefreshing?: boolean
  modelsError?: string | null
  onRetryModels?: () => void | Promise<void>
}

type ConfigErrorCode = OpenCodeConfigErrorCode | "unknown"

const protocolOptions = [
  { protocol: "responses", mode: "responses", label: "opencode.protocol_responses" },
  { protocol: "chat-completions", mode: "chat", label: "opencode.protocol_chat_completions" },
  { protocol: "anthropic", mode: "anthropic", label: "opencode.protocol_anthropic" },
] as const

function uniqueModels(models: string[]) {
  return new Set(models.map(model => model.trim()).filter(Boolean))
}

function getModelPreview(catalog: OpenCodeModels | undefined, protocols: OpenCodeProtocol[], keyModels: string[] | null) {
  const permitted = keyModels && Array.from(uniqueModels(keyModels))
  const groups = protocolOptions.map(option => {
    const available = uniqueModels(catalog?.[option.mode] ?? [])
    const models = permitted ? permitted.filter(model => available.has(model)) : Array.from(available)
    return { ...option, models, metadata: catalog?.metadata?.[option.mode] }
  })
  const selected = groups.filter(group => protocols.includes(group.protocol))
  const unique = new Set<string>()
  const shared = new Set<string>()
  for (const { models } of selected) {
    for (const model of models) {
      if (unique.has(model)) shared.add(model)
      unique.add(model)
    }
  }
  return { groups, selected, count: unique.size, shared: shared.size }
}

function ModelList({ models, metadata, label }: ReturnType<typeof getModelPreview>["groups"][number]) {
  const { t } = useTranslation("auth-keys")
  return (
    <div className="space-y-1.5">
      <h3 className="text-sm font-medium">{t(label)}</h3>
      <ul aria-label={t(label)} className="space-y-1.5 font-mono text-xs">
        {models.map(model => {
          const info = metadata && Object.hasOwn(metadata, model) ? metadata[model] : null
          return (
            <li key={model}>
              <span>{model}</span>
              {info && (
                <p className="font-sans text-muted-foreground">
                  {t("opencode.limits", { context: info.context || "—", output: info.output || "—" })}
                  {info.tools && ` · ${t("opencode.tools")}`}
                  {info.efforts.length > 0 && ` · ${info.efforts.map(level =>
                    level === info.default_effort ? `${level} (${t("opencode.default")})` : level
                  ).join(" / ")}`}
                </p>
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

export function OpenCodeConfigDialog({
  open,
  onOpenChange,
  keyName,
  allowAll,
  keyModels,
  availableModels,
  modelsLoading = false,
  modelsRefreshing = false,
  modelsError,
  onRetryModels,
}: Props) {
  const { t } = useTranslation("auth-keys")
  const defaultBaseURL = useMemo(() => {
    if (typeof window === "undefined" || !window.location?.origin) {
      return "http://localhost:7070/v1"
    }
    return `${window.location.origin.replace(/\/+$/, "")}/v1`
  }, [])

  const [providerName, setProviderName] = useState(keyName)
  const [providerID, setProviderID] = useState(() => suggestProviderID(keyName))
  const [providerIDEdited, setProviderIDEdited] = useState(false)
  const [baseURL, setBaseURL] = useState(defaultBaseURL)
  const [protocols, setProtocols] = useState<OpenCodeProtocol[]>(["responses"])
  const [nativePreference, setNativePreference] = useState<boolean>()
  const [modelsExpanded, setModelsExpanded] = useState(false)
  const nativeOnly = nativePreference ?? (protocols.length > 1)
  const catalog = nativeOnly ? availableModels.native : availableModels
  const missingCatalog = !catalog || (protocols.includes("anthropic") && !catalog.anthropic)
  const { groups, selected, count, shared } = useMemo(
    () => getModelPreview(catalog, protocols, allowAll ? null : keyModels ?? []),
    [catalog, protocols, allowAll, keyModels],
  )
  const alternative = groups.find(group => group.models.length > 0 && !protocols.includes(group.protocol))
  const summary = protocols.length > 1
    ? t("opencode.models_summary", { count, shared })
    : t("opencode.models_count", { count })

  const { text, env, providers, error } = useMemo(() => {
    if (missingCatalog) return { text: "", env: "", providers: undefined, error: null }
    try {
      const result = buildOpenCodeProviders({
        name: providerName,
        id: providerID,
        baseURL,
        protocols,
        nativeOnly,
      })
      return {
        ...result,
        error: null as ConfigErrorCode | null,
      }
    } catch (err) {
      const error: ConfigErrorCode = err instanceof OpenCodeConfigError ? err.code : "unknown"
      return { text: "", env: "", providers: undefined, error }
    }
  }, [providerName, providerID, baseURL, protocols, nativeOnly, missingCatalog])

  const returnFocus = useDialogReturnFocus()
  const errorMessages: Record<ConfigErrorCode, string> = {
    base_url_required: t("opencode.errors.base_url_required"),
    base_url_invalid: t("opencode.errors.base_url_invalid"),
    base_url_protocol: t("opencode.errors.base_url_protocol"),
    base_url_credentials: t("opencode.errors.base_url_credentials"),
    base_url_query: t("opencode.errors.base_url_query"),
    unsupported_protocol: t("opencode.errors.unsupported_protocol"),
    invalid_name: t("opencode.errors.invalid_name"),
    invalid_id: t("opencode.errors.invalid_id"),
    unknown: t("opencode.errors.unknown"),
  }
  const errorMessage = error ? errorMessages[error] : null
  const baseURLInvalid = error?.startsWith("base_url") ?? false
  const nameInvalid = error === "invalid_name"
  const idInvalid = error === "invalid_id"

  const showModelsLoadError = !modelsLoading && modelsError != null

  const handleNameChange = (value: string) => {
    setProviderName(value)
    if (!providerIDEdited) {
      setProviderID(suggestProviderID(value))
    }
  }

  const handleCopy = async () => {
    if (!text) return
    try {
      await copyToClipboard(text)
      toast.success(t("opencode.copy_success"))
    } catch (err) {
      console.error(err)
      toast.error(t("opencode.copy_failed"))
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent {...returnFocus} className="max-h-[90dvh] grid-cols-1 overflow-y-auto [overflow-wrap:anywhere] sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("opencode.title_with_name", { name: keyName })}</DialogTitle>
          <DialogDescription>{t("opencode.description")}</DialogDescription>
        </DialogHeader>

        <div className="min-w-0 space-y-4">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="min-w-0 space-y-1">
              <Label htmlFor="opencode-provider-name">{t("opencode.name_label")}</Label>
              <Input
                id="opencode-provider-name"
                value={providerName}
                onChange={(event) => handleNameChange(event.target.value)}
                aria-invalid={nameInvalid}
                aria-describedby="opencode-provider-name-hint"
              />
              <p id="opencode-provider-name-hint" className="text-xs text-muted-foreground">
                {t("opencode.name_hint")}
              </p>
              {nameInvalid && errorMessage && (
                <p role="alert" className="text-sm text-destructive">{errorMessage}</p>
              )}
            </div>
            <div className="min-w-0 space-y-1">
              <Label htmlFor="opencode-provider-id">{t("opencode.id_label")}</Label>
              <Input
                id="opencode-provider-id"
                value={providerID}
                onChange={(event) => {
                  setProviderIDEdited(true)
                  setProviderID(event.target.value)
                }}
                aria-invalid={idInvalid}
                aria-describedby="opencode-provider-id-hint"
                className="font-mono"
              />
              <p id="opencode-provider-id-hint" className="text-xs text-muted-foreground">
                {t("opencode.id_hint")}
              </p>
              {idInvalid && errorMessage && (
                <p role="alert" className="text-sm text-destructive">{errorMessage}</p>
              )}
            </div>
          </div>

          <div className="space-y-1">
            <Label htmlFor="opencode-base-url">{t("opencode.base_url_label")}</Label>
            <Input
              id="opencode-base-url"
              value={baseURL}
              onChange={(event) => setBaseURL(event.target.value)}
              aria-invalid={baseURLInvalid}
              aria-describedby="opencode-base-url-hint"
              className="font-mono"
            />
            <p id="opencode-base-url-hint" className="text-xs text-muted-foreground">
              {t("opencode.base_url_hint")}
            </p>
            {baseURLInvalid && errorMessage && (
              <p role="alert" className="text-sm text-destructive">{errorMessage}</p>
            )}
          </div>

          <fieldset className="min-w-0 space-y-1.5" aria-describedby="opencode-protocol-hint">
            <legend className="text-sm font-medium">{t("opencode.protocol_label")}</legend>
            <div className="grid gap-1.5 sm:grid-cols-3">
              {groups.map(({ protocol, mode, label, models }) => {
                const checked = protocols.includes(protocol)
                const showCount = !modelsLoading && !showModelsLoadError && catalog?.[mode] != null
                return (
                  <Label
                    key={protocol}
                    className="inset-surface min-h-9 gap-1.5 rounded-md border px-3 py-1.5 leading-snug has-data-[state=checked]:bg-muted"
                  >
                    <Checkbox
                      checked={checked}
                      disabled={checked && protocols.length === 1}
                      aria-label={t(label)}
                      aria-describedby={showCount ? `opencode-count-${protocol}` : undefined}
                      onCheckedChange={next => {
                        setProtocols(next ? [...protocols, protocol] : protocols.filter(item => item !== protocol))
                      }}
                    />
                    {t(label)}
                    {showCount && (
                      <span id={`opencode-count-${protocol}`} className="ms-auto text-xs text-muted-foreground tabular-nums">
                        <span className="sr-only">{t("opencode.models_label")} </span>{models.length}
                      </span>
                    )}
                  </Label>
                )
              })}
            </div>
            <p id="opencode-protocol-hint" className="text-xs text-muted-foreground">{t("opencode.protocol_hint")}</p>
          </fieldset>

          <div>
            <Label className="min-h-9 w-fit gap-1.5">
              <Switch checked={nativeOnly} onCheckedChange={setNativePreference} aria-describedby="opencode-native-hint" />
              {t("opencode.native_only")}
            </Label>
            <p id="opencode-native-hint" className="text-xs text-muted-foreground">{t("opencode.native_hint")}</p>
          </div>

          <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <Label>{t("opencode.models_label")}</Label>
              {onRetryModels && (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={modelsLoading}
                  onClick={() => void onRetryModels()}
                >
                  <RefreshCw className="size-3.5" aria-hidden="true" />
                  {showModelsLoadError ? t("retry") : t("opencode.refresh_models")}
                </Button>
              )}
            </div>
            <p className="text-xs text-muted-foreground">{t("opencode.models_hint")}</p>
            {modelsLoading ? (
              <p role="status" className="text-sm text-muted-foreground">
                {modelsRefreshing ? t("opencode.models_refreshing") : t("opencode.models_loading")}
              </p>
            ) : showModelsLoadError ? (
              <div className="flex flex-col items-start gap-2 rounded-md border p-3">
                <p className="text-sm text-status-critical-ink">{t("opencode.models_load_failed")}</p>
                {modelsError && (
                  <p className="reading break-all text-xs text-muted-foreground">{modelsError}</p>
                )}

              </div>
            ) : missingCatalog ? (
              <p role="status" className="text-sm text-muted-foreground">
                {t(!catalog ? "opencode.native_unavailable" : "opencode.anthropic_unavailable")}
              </p>
            ) : count === 0 ? (
              <div role="status" className="text-sm text-muted-foreground">
                <p>{summary}</p>
                <p>{alternative
                  ? t("opencode.switch_protocol", { protocol: t(alternative.label) })
                  : nativeOnly ? t("opencode.no_native_models") : t("opencode.no_allowed_models")}</p>
              </div>
            ) : (
              <Collapsible open={modelsExpanded} onOpenChange={setModelsExpanded}>
                <CollapsibleTrigger asChild>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-auto min-h-9 w-full justify-start py-1.5 text-start whitespace-normal"
                  >
                    <ChevronRight
                      className={`size-4 transition-transform ${modelsExpanded ? "rotate-90" : ""}`}
                      aria-hidden="true"
                    />
                    <span aria-live="polite">{summary}</span>
                  </Button>
                </CollapsibleTrigger>
                <CollapsibleContent>
                  <div
                    role="region"
                    aria-label={t("opencode.models_label")}
                    tabIndex={0}
                    className="mt-1.5 max-h-60 space-y-3 overflow-y-auto rounded-md border p-3"
                  >
                    {selected.map(group => <ModelList key={group.protocol} {...group} />)}
                  </div>
                </CollapsibleContent>
              </Collapsible>
            )}
          </div>

          {errorMessage && !baseURLInvalid && !nameInvalid && !idInvalid && (
            <p role="alert" className="text-sm text-destructive">{errorMessage}</p>
          )}

          {!missingCatalog && <div className="space-y-2">
            <Label>{t("opencode.preview_label")}</Label>
            {text ? (
              <pre
                tabIndex={0}
                aria-label={t("opencode.preview_label")}
                className="max-h-64 overflow-auto rounded-md border bg-muted/20 p-3 font-mono text-xs whitespace-pre-wrap"
              >
                {text}
              </pre>
            ) : (
              <div className="rounded-md border bg-muted/20 p-3 text-sm text-muted-foreground">
                {t("opencode.preview_unavailable")}
              </div>
            )}
          </div>}

          <div className="space-y-2 rounded-md border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
            <p className="font-medium text-foreground">{t("opencode.guide_title")}</p>
            <p>{t("opencode.guide_providers")}</p>
            {env && <p>{t("opencode.guide_env", { env })}</p>}
            <p>{t("opencode.guide_connect")}</p>
          </div>
          {providers && <OpenCodeLocalMerge key={text} providers={providers} />}
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {t("opencode.close")}
          </Button>
          <Button
            type="button"
            onClick={() => void handleCopy()}
            disabled={!text}
            className="gap-1.5"
          >
            <Copy className="size-4" aria-hidden="true" />
            {t("opencode.copy")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
