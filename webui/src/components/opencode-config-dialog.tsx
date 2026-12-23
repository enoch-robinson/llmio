import { useEffect, useMemo, useState } from "react"
import { useTranslation } from "react-i18next"
import { Copy, Download, RefreshCw } from "lucide-react"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import {
  buildOpenCodeConfig,
  OpenCodeConfigError,
  serializeOpenCodeConfig,
  type OpenCodeConfigErrorCode,
  type OpenCodeProtocol,
} from "@/lib/opencode-config"
import { copyToClipboard } from "@/lib/utils"

export type OpenCodeModelCatalog = {
  responses: string[]
  chat: string[]
}

type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
  keyName: string
  allowAll: boolean
  keyModels: string[] | null
  availableModels: OpenCodeModelCatalog
  limits?: ReadonlyMap<string, { context?: number; output?: number }>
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
  limits,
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

  const [baseURL, setBaseURL] = useState(defaultBaseURL)
  const [protocol, setProtocol] = useState<OpenCodeProtocol>("responses")

  const protocolModels = useMemo(
    () => availableModels[protocol === "responses" ? "responses" : "chat"] ?? [],
    [availableModels, protocol]
  )
  const allowedModels = useMemo(
    () => {
      if (allowAll) return uniqueModels(protocolModels)
      const available = new Set(protocolModels)
      return uniqueModels(keyModels ?? []).filter(model => available.has(model))
    },
    [allowAll, keyModels, protocolModels]
  )

  const [selection, setSelection] = useState(() => ({
    models: allowedModels,
    defaultModel: allowedModels[0] ?? "",
  }))

  useEffect(() => {
    setSelection((current) => {
      const kept = current.models.filter((model) => allowedModels.includes(model))
      const models = kept.length > 0 ? kept : allowedModels
      return {
        models,
        defaultModel: models.includes(current.defaultModel) ? current.defaultModel : models[0] ?? "",
      }
    })
  }, [allowedModels])

  const selectedInOrder = useMemo(
    () => allowedModels.filter((model) => selection.models.includes(model)),
    [allowedModels, selection.models]
  )

  const { text, error } = useMemo(() => {
    try {
      const config = buildOpenCodeConfig({
        baseURL,
        models: selectedInOrder,
        limits,
        defaultModel: selection.defaultModel,
        protocol,
      })
      return { text: serializeOpenCodeConfig(config), error: null as ConfigErrorCode | null }
    } catch (err) {
      if (err instanceof OpenCodeConfigError) {
        return { text: "", error: err.code as ConfigErrorCode }
      }
      return { text: "", error: "unknown" as ConfigErrorCode }
    }
  }, [baseURL, selection.defaultModel, protocol, selectedInOrder, limits])

  const errorMessages: Record<ConfigErrorCode, string> = {
    base_url_required: t("opencode.errors.base_url_required"),
    base_url_invalid: t("opencode.errors.base_url_invalid"),
    base_url_protocol: t("opencode.errors.base_url_protocol"),
    base_url_credentials: t("opencode.errors.base_url_credentials"),
    base_url_query: t("opencode.errors.base_url_query"),
    unsupported_protocol: t("opencode.errors.unsupported_protocol"),
    models_required: t("opencode.errors.models_required"),
    default_model_not_selected: t("opencode.errors.default_model_not_selected"),
    unknown: t("opencode.errors.unknown"),
  }
  const errorMessage = error ? errorMessages[error] : null
  const baseURLInvalid = error?.startsWith("base_url") ?? false

  const showModelsLoadError = Boolean(modelsError) && allowedModels.length === 0

  const handleToggleModel = (model: string, checked: boolean) => {
    setSelection((current) => {
      const next = checked
        ? Array.from(new Set([...current.models, model]))
        : current.models.filter((item) => item !== model)
      return {
        models: next,
        defaultModel: current.defaultModel && next.includes(current.defaultModel)
          ? current.defaultModel
          : next[0] ?? "",
      }
    })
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

  const handleDownload = () => {
    if (!text) return
    try {
      const blob = new Blob([text], { type: "application/json" })
      const url = URL.createObjectURL(blob)
      const anchor = document.createElement("a")
      anchor.href = url
      anchor.download = "opencode.json"
      document.body.appendChild(anchor)
      anchor.click()
      anchor.remove()
      URL.revokeObjectURL(url)
    } catch (err) {
      console.error(err)
      toast.error(t("opencode.download_failed"))
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90dvh] grid-cols-1 overflow-y-auto [overflow-wrap:anywhere] sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("opencode.title_with_name", { name: keyName })}</DialogTitle>
          <DialogDescription>{t("opencode.description")}</DialogDescription>
        </DialogHeader>

        <div className="min-w-0 space-y-4">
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
            <Label>{t("opencode.models_label")}</Label>
            <p className="text-xs text-muted-foreground">{t("opencode.models_hint")}</p>
            {showModelsLoadError ? (
              <div className="flex flex-col items-start gap-2 rounded-md border p-3">
                <p className="text-sm text-status-critical-ink">{t("opencode.models_load_failed")}</p>
                {modelsError && (
                  <p className="reading break-all text-xs text-muted-foreground">{modelsError}</p>
                )}
                {onRetryModels && (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="gap-1.5"
                    onClick={() => void onRetryModels()}
                  >
                    <RefreshCw className="size-3.5" aria-hidden="true" />
                    {t("retry")}
                  </Button>
                )}
              </div>
            ) : allowedModels.length === 0 ? (
              <p className="text-sm text-muted-foreground">{t("opencode.no_allowed_models")}</p>
            ) : (
              <div className="max-h-40 space-y-2 overflow-y-auto rounded-md border p-3">
                {allowedModels.map((model) => (
                  <label key={model} className="flex cursor-pointer items-center gap-2 text-sm">
                    <Checkbox
                      checked={selection.models.includes(model)}
                      onCheckedChange={(checked) => handleToggleModel(model, checked === true)}
                    />
                    <span className="break-all">{model}</span>
                  </label>
                ))}
              </div>
            )}
          </div>

          <div className="space-y-1">
            <Label htmlFor="opencode-default-model">{t("opencode.default_model_label")}</Label>
            <Select
              value={selection.defaultModel}
              onValueChange={(value) => setSelection((current) => ({ ...current, defaultModel: value }))}
              disabled={selectedInOrder.length === 0}
            >
              <SelectTrigger id="opencode-default-model" className="w-full">
                <SelectValue placeholder={t("opencode.default_model_placeholder")} />
              </SelectTrigger>
              <SelectContent>
                {selectedInOrder.map((model) => (
                  <SelectItem key={model} value={model}>
                    {model}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          {errorMessage && !baseURLInvalid && (
            <p role="alert" className="text-sm text-destructive">{errorMessage}</p>
          )}

          <p className="rounded-md border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
            {t("opencode.env_hint")}
          </p>

          <div className="space-y-2">
            <Label>{t("opencode.preview_label")}</Label>
            {text ? (
              <pre className="max-h-64 overflow-auto rounded-md border bg-muted/20 p-3 font-mono text-xs whitespace-pre">
                {text}
              </pre>
            ) : (
              <div className="rounded-md border bg-muted/20 p-3 text-sm text-muted-foreground">
                {t("opencode.preview_unavailable")}
              </div>
            )}
          </div>
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {t("opencode.close")}
          </Button>
          <Button
            type="button"
            variant="outline"
            onClick={() => void handleCopy()}
            disabled={!text}
            className="gap-1.5"
          >
            <Copy className="size-4" aria-hidden="true" />
            {t("opencode.copy")}
          </Button>
          <Button type="button" onClick={handleDownload} disabled={!text} className="gap-1.5">
            <Download className="size-4" aria-hidden="true" />
            {t("opencode.download")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
