import { useMemo, useState } from "react"
import { useTranslation } from "react-i18next"
import { ChevronRight, Copy, RefreshCw } from "lucide-react"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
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
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import type { OpenCodeModels } from "@/lib/api"
import {
  buildOpenCodeProvider,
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

function uniqueModels(models: string[]): string[] {
  const result: string[] = []
  const seen = new Set<string>()
  for (const raw of models) {
    const model = raw.trim()
    if (!model || seen.has(model)) continue
    seen.add(model)
    result.push(model)
  }
  return result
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
  const [protocol, setProtocol] = useState<OpenCodeProtocol>("responses")
  const [modelsExpanded, setModelsExpanded] = useState(false)

  const mode = protocol === "responses" ? "responses" : "chat"
  const metadata = availableModels.metadata?.[mode]
  const models = useMemo(() => {
    const permitted = allowAll ? null : uniqueModels(keyModels ?? [])
    function filterModels(list: string[]) {
      if (!permitted) return uniqueModels(list)
      const available = new Set(list)
      return permitted.filter(model => available.has(model))
    }
    return { responses: filterModels(availableModels.responses), chat: filterModels(availableModels.chat) }
  }, [allowAll, keyModels, availableModels])
  const allowedModels = models[mode]
  const otherMode = mode === "responses" ? "chat" : "responses"

  const { text, env, provider, error } = useMemo(() => {
    try {
      const result = buildOpenCodeProvider({
        name: providerName,
        id: providerID,
        baseURL,
        protocol,
      })
      return {
        ...result,
        error: null as ConfigErrorCode | null,
      }
    } catch (err) {
      const error: ConfigErrorCode = err instanceof OpenCodeConfigError ? err.code : "unknown"
      return { text: "", env: "", provider: undefined, error }
    }
  }, [providerName, providerID, baseURL, protocol])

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

          <div className="space-y-1">
            <Label>{t("opencode.protocol_label")}</Label>
            <ToggleGroup
              type="single"
              variant="outline"
              size="sm"
              value={protocol}
              onValueChange={(value) => {
                if (value) setProtocol(value as OpenCodeProtocol)
              }}
              aria-label={t("opencode.protocol_label")}
            >
              <ToggleGroupItem value="responses">{t("opencode.protocol_responses")}</ToggleGroupItem>
              <ToggleGroupItem value="chat-completions">
                {t("opencode.protocol_chat_completions")}
              </ToggleGroupItem>
            </ToggleGroup>
            <p className="text-xs text-muted-foreground">{t("opencode.protocol_hint")}</p>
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
            ) : allowedModels.length === 0 ? (
              <p className="text-sm text-muted-foreground">
                {models[otherMode].length > 0
                  ? t("opencode.switch_protocol", {
                      protocol: otherMode === "chat" ? t("opencode.protocol_chat_completions") : t("opencode.protocol_responses"),
                    })
                  : t("opencode.no_allowed_models")}
              </p>
            ) : (
              <Collapsible open={modelsExpanded} onOpenChange={setModelsExpanded}>
                <CollapsibleTrigger asChild>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="w-full justify-between gap-2"
                  >
                    <span className="flex items-center gap-2">
                      <ChevronRight
                        className={`size-4 transition-transform ${modelsExpanded ? "rotate-90" : ""}`}
                        aria-hidden="true"
                      />
                      {t("opencode.models_count", { count: allowedModels.length })}
                    </span>
                  </Button>
                </CollapsibleTrigger>
                <CollapsibleContent>
                  <ul className="mt-2 max-h-40 space-y-1 overflow-y-auto rounded-md border p-3 font-mono text-xs">
                    {allowedModels.map(model => {
                      const info = metadata && Object.hasOwn(metadata, model) ? metadata[model] : null
                      return (
                        <li key={model} className="break-all">
                          <span>{model}</span>
                          {info && (
                            <p className="font-sans text-muted-foreground [word-break:normal]">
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
                </CollapsibleContent>
              </Collapsible>
            )}
          </div>

          {errorMessage && !baseURLInvalid && !nameInvalid && !idInvalid && (
            <p role="alert" className="text-sm text-destructive">{errorMessage}</p>
          )}

          <div className="space-y-2">
            <Label>{t("opencode.preview_label")}</Label>
            {text ? (
              <pre className="max-h-64 overflow-auto rounded-md border bg-muted/20 p-3 font-mono text-xs whitespace-pre-wrap">
                {text}
              </pre>
            ) : (
              <div className="rounded-md border bg-muted/20 p-3 text-sm text-muted-foreground">
                {t("opencode.preview_unavailable")}
              </div>
            )}
          </div>

          <div className="space-y-2 rounded-md border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
            <p className="font-medium text-foreground">{t("opencode.guide_title")}</p>
            <p>{t("opencode.guide_providers")}</p>
            {env && <p>{t("opencode.guide_env", { env })}</p>}
            <p>{t("opencode.guide_connect")}</p>
          </div>
          {provider && <OpenCodeLocalMerge key={text} id={providerID} provider={provider} />}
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
