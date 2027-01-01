import { useMemo, useRef, useState } from "react"
import { flushSync } from "react-dom"
import { Trans, useTranslation } from "react-i18next"
import { ChevronRight, RefreshCw } from "lucide-react"

import { HelpPopover } from "@/components/help-popover"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { getOpenCodeModels, type AuthKeyItem, type OpenCodeModels } from "@/lib/api"
import { buildOpenCodeProviders, OpenCodeConfigError, suggestProviderID, type OpenCodeProtocol } from "@/lib/opencode-config"
import { useResource } from "@/lib/use-resource"
import { Textarea } from "@/components/ui/textarea"
import { CopyButton } from "./CopyButton"
import { DownloadConfig, OpenCodeLocalMerge } from "./OpenCodeLocalMerge"

const protocolOptions = [
  { protocol: "responses", mode: "responses", label: "opencode.protocol_responses" },
  { protocol: "chat-completions", mode: "chat", label: "opencode.protocol_chat_completions" },
  { protocol: "anthropic", mode: "anthropic", label: "opencode.protocol_anthropic" },
] as const

function getModelPreview(catalog: OpenCodeModels | undefined, protocols: OpenCodeProtocol[]) {
  const groups = protocolOptions.map(option => {
    const names = catalog?.[option.mode] ?? []
    const models = Array.from(new Set(names.map(model => model.trim()).filter(Boolean)))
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
  const { t } = useTranslation("quickstart")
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

function NewConfigActions({ config, template }: { config?: ReturnType<typeof buildOpenCodeProviders>; template: boolean }) {
  const { t } = useTranslation("quickstart")
  const [copied, setCopied] = useState<boolean>()
  return (
    <>
      <p className="text-xs text-muted-foreground">{t("opencode.overwrite_hint")}</p>
      <div className="flex flex-col flex-wrap justify-end gap-1.5 sm:flex-row">
        <DownloadConfig text={config?.configText} template={template} />
        <CopyButton text={config?.text} label={t("opencode.copy")} onResult={setCopied} />
      </div>
      {copied !== undefined && <p role="status" className="text-sm">{t("opencode.snippet_hint")}</p>}
      {copied === false && (
        <Textarea aria-label={t("opencode.snippet")} readOnly value={config?.text} onFocus={event => event.target.select()}
          className="max-h-48 font-mono text-xs" />
      )}
    </>
  )
}

export function OpenCodeSetup({ apiKey }: { apiKey: AuthKeyItem }) {
  const { t } = useTranslation("quickstart")
  const load = useMemo(() => () => getOpenCodeModels(apiKey.id), [apiKey.id])
  const models = useResource(load, { keep: "always" })
  const [name, setName] = useState(apiKey.name)
  const [customID, setCustomID] = useState<string>()
  const id = customID ?? suggestProviderID(name)
  const idInput = useRef<HTMLInputElement>(null)
  const defaultURL = `${window.location.origin}/v1`
  const [baseURL, setBaseURL] = useState(defaultURL)
  const customURL = baseURL.trim().replace(/\/+$/, "") !== defaultURL
  const [protocols, setProtocols] = useState<OpenCodeProtocol[]>(["responses"])
  const [multiple, setMultiple] = useState(false)
  const [nativePreference, setNativePreference] = useState<boolean>()
  const [modelsExpanded, setModelsExpanded] = useState(false)
  const [advanced, setAdvanced] = useState(false)
  const [merge, setMerge] = useState(false)

  const nativeOnly = nativePreference ?? (protocols.length > 1)
  const catalog = nativeOnly ? models.data?.native : models.data
  const missingCatalog = !catalog || (protocols.includes("anthropic") && !catalog.anthropic)
  const { groups, selected, count, shared } = useMemo(() => getModelPreview(catalog, protocols), [catalog, protocols])
  const alternative = groups.find(group => group.models.length > 0 && !protocols.includes(group.protocol))
  const summary = protocols.length > 1
    ? t("opencode.models_summary", { count, shared })
    : t("opencode.models_count", { count })

  const { config, error } = useMemo(() => {
    try {
      const result = buildOpenCodeProviders({ name, id, baseURL, protocols, nativeOnly })
      return { config: missingCatalog ? undefined : result }
    } catch (err) {
      return { error: err instanceof OpenCodeConfigError ? err.code : "unknown" as const }
    }
  }, [name, id, baseURL, protocols, nativeOnly, missingCatalog])
  const invalidName = error === "invalid_name"
  const invalidID = error === "invalid_id"
  const invalidURL = error?.startsWith("base_url") ?? false
  const showAdvanced = advanced || invalidName || invalidID

  const template = !!catalog && !missingCatalog && count === 0
  const errorMessage = error && <p id="opencode-error" role="alert" className="text-sm text-destructive">{t(`opencode.errors.${error}`)}</p>

  function editProviderID() {
    flushSync(() => setAdvanced(true))
    idInput.current?.focus()
    idInput.current?.select()
  }

  function modelStatus() {
    if (models.loading) return <p role="status">{models.refreshing ? t("opencode.models_refreshing") : t("opencode.models_loading")}</p>
    if (models.error !== undefined) return (
      <div role="alert" className="space-y-1">
        <p className="text-status-critical-ink">{models.data ? t("opencode.models_refresh_failed") : t("opencode.models_load_failed")}</p>
        <p className="text-xs text-muted-foreground">{models.error}</p>
      </div>
    )
    if (missingCatalog || !count) {
      const message = missingCatalog
        ? !catalog ? t("opencode.native_unavailable") : t("opencode.anthropic_unavailable")
        : alternative ? t("opencode.no_protocol") : nativeOnly ? t("opencode.no_native_models") : t("opencode.no_allowed_models")
      return (
        <div className="space-y-1.5">
          <p role="status">{message}</p>
          {alternative ? (
            <Button type="button" variant="outline" size="sm" className="h-auto min-h-9 whitespace-normal" onClick={() => setProtocols([alternative.protocol])}>
              {t("opencode.switch_protocol", { protocol: t(alternative.label), count: alternative.models.length })}
            </Button>
          ) : nativeOnly ? (
            <Button type="button" variant="outline" size="sm" onClick={() => setNativePreference(false)}>{t("opencode.include_converted")}</Button>
          ) : (
            <Button asChild variant="outline" size="sm"><a href="/models">{t("state.manage_models")}</a></Button>
          )}
        </div>
      )
    }
    return (
      <Collapsible open={modelsExpanded} onOpenChange={setModelsExpanded}>
        <CollapsibleTrigger asChild>
          <Button type="button" variant="outline" size="sm" className="h-auto min-h-9 w-full justify-start py-1.5 text-start whitespace-normal">
            <ChevronRight className={modelsExpanded ? "rotate-90" : ""} aria-hidden />
            <span aria-live="polite">{summary}</span>
          </Button>
        </CollapsibleTrigger>
        <CollapsibleContent>
          <div role="region" aria-label={t("opencode.models_label")} tabIndex={0} className="mt-1.5 max-h-60 space-y-3 overflow-y-auto rounded-md border p-3">
            {selected.map(group => <ModelList key={group.protocol} {...group} />)}
          </div>
        </CollapsibleContent>
      </Collapsible>
    )
  }

  return (
    <div className="inset-surface min-w-0 space-y-(--space-inset) rounded-lg border bg-card p-(--space-related) text-sm shadow-sm [overflow-wrap:anywhere] sm:p-(--space-inset) md:p-(--space-block)">
      <div className="grid min-w-0 gap-(--space-inset) lg:grid-cols-[minmax(260px,1fr)_minmax(360px,1.6fr)] lg:gap-(--space-block)">
        <div className="min-w-0 space-y-3">
          <h2 className="hidden text-base font-semibold lg:block">{t("left.title")}</h2>
          <fieldset className="min-w-0 space-y-1.5">
            <legend className="text-sm font-medium">{t("opencode.protocol_label")}</legend>
            {multiple ? (
              <>
                {groups.map(({ protocol, label, mode, models: names }) => {
                  const checked = protocols.includes(protocol)
                  const showCount = !models.loading && catalog?.[mode] != null
                  return (
                    <Label key={protocol} className="inset-surface min-h-9 rounded-md border px-3 py-1.5 has-data-[state=checked]:bg-muted">
                      <Checkbox checked={checked} disabled={checked && protocols.length === 1} aria-label={t(label)}
                        aria-describedby={showCount ? `opencode-count-${protocol}` : undefined}
                        onCheckedChange={next => setProtocols(next ? [...protocols, protocol] : protocols.filter(item => item !== protocol))} />
                      {t(label)}
                      {showCount && <span id={`opencode-count-${protocol}`} className="ms-auto text-xs text-muted-foreground tabular-nums">
                        <span className="sr-only">{t("opencode.models_label")} </span>{names.length}
                      </span>}
                    </Label>
                  )
                })}
                <p className="text-xs text-muted-foreground">{t("opencode.protocol_hint")}</p>
              </>
            ) : (
              <Select value={protocols[0]} onValueChange={(value: OpenCodeProtocol) => setProtocols([value])}>
                <SelectTrigger aria-label={t("opencode.protocol_label")} className="w-full">
                  <SelectValue>{t(selected[0].label)}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {groups.map(({ protocol, label, mode, models: names }) => (
                    <SelectItem key={protocol} value={protocol}>
                      {t(label)}{!models.loading && catalog?.[mode] != null && <span aria-hidden className="text-muted-foreground tabular-nums">{names.length}</span>}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </fieldset>
          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-1.5">
              <span className="font-medium">{t("opencode.models_label")}</span>
              <Button type="button" variant="ghost" size="sm" disabled={models.loading} onClick={models.retry}>
                <RefreshCw aria-hidden />{models.error !== undefined ? t("state.retry") : t("opencode.refresh_models")}
              </Button>
            </div>
            {modelStatus()}
          </div>
          <div className="space-y-1.5">
            <div className="flex items-center gap-1.5">
              <Label htmlFor="opencode-base-url">{t("controls.base_url")}</Label>
              <HelpPopover label={t("opencode.base_url_help")}>{t("opencode.base_url_hint")}</HelpPopover>
            </div>
            <Input id="opencode-base-url" value={baseURL} onChange={event => setBaseURL(event.target.value)} className="font-mono"
              aria-invalid={invalidURL} aria-describedby={invalidURL ? "opencode-error" : customURL ? "opencode-url-hint" : undefined} />
            {invalidURL ? errorMessage : customURL && (
              <p id="opencode-url-hint" className="text-xs text-muted-foreground">{t("opencode.custom_url")}</p>
            )}
          </div>
          <Collapsible open={showAdvanced} onOpenChange={setAdvanced}>
            <CollapsibleTrigger className="group flex min-h-9 items-center gap-1.5 font-medium" disabled={invalidName || invalidID}>
              <ChevronRight aria-hidden className="size-4 group-data-[state=open]:rotate-90" />{t("opencode.advanced")}
              {!showAdvanced && nativeOnly && <span className="text-xs text-muted-foreground">· {t("opencode.native_only")}</span>}
            </CollapsibleTrigger>
            <CollapsibleContent className="space-y-3 pt-1.5">
              <Label><Switch checked={multiple} onCheckedChange={next => {
                setMultiple(next)
                if (!next) setProtocols([protocols[0]])
              }} />{t("opencode.multiple")}</Label>
              <div className="flex items-center gap-1.5">
                <Label><Switch checked={nativeOnly} onCheckedChange={setNativePreference} />{t("opencode.native_only")}</Label>
                <HelpPopover label={t("opencode.native_help")}>{t("opencode.native_hint")}</HelpPopover>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="opencode-name">{t("opencode.name_label")}</Label>
                <Input id="opencode-name" value={name} aria-invalid={invalidName}
                  aria-describedby={invalidName ? "opencode-error" : undefined}
                  onChange={event => {
                    setAdvanced(true)
                    setName(event.target.value)
                  }} />
                {invalidName && errorMessage}
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="opencode-id">{t("opencode.id_label")}</Label>
                <Input ref={idInput} id="opencode-id" value={id} onChange={event => setCustomID(event.target.value)} aria-invalid={invalidID}
                  aria-describedby={invalidID ? "opencode-error" : "opencode-id-hint"} className="font-mono" />
                {invalidID ? errorMessage : <p id="opencode-id-hint" className="text-xs text-muted-foreground">{t("opencode.id_hint")}</p>}
              </div>
            </CollapsibleContent>
          </Collapsible>
          {!invalidURL && !invalidID && !invalidName && errorMessage}
        </div>
        <div className="inset-surface min-w-0 space-y-3 rounded-md border bg-muted/20 p-3 sm:p-(--space-inset)">
          <div className="flex flex-wrap items-center justify-between gap-1.5">
            <h2 className="hidden text-base font-semibold lg:block">{merge ? t("opencode.preview_changes") : t("opencode.title")}</h2>
            <ToggleGroup type="single" size="sm" value={merge ? "merge" : "new"} aria-label={t("opencode.mode")}
              onValueChange={value => { if (value) setMerge(value === "merge") }}>
              <ToggleGroupItem size="sm" value="new">{t("opencode.new")}</ToggleGroupItem>
              <ToggleGroupItem size="sm" value="merge">{t("opencode.merge")}</ToggleGroupItem>
            </ToggleGroup>
          </div>
          {config && (
            <Collapsible>
              <CollapsibleTrigger className="group flex min-h-9 items-center gap-1.5 font-medium lg:hidden">
                <ChevronRight aria-hidden className="size-4 group-data-[state=open]:rotate-90" />
                {merge ? t("opencode.preview_changes") : t("opencode.preview_label")}
              </CollapsibleTrigger>
              <CollapsibleContent forceMount className="max-lg:data-[state=closed]:hidden">
                <pre tabIndex={0} aria-label={merge ? t("opencode.preview_changes") : t("opencode.preview_label")}
                  className="max-h-64 overflow-auto rounded-md border bg-card p-3 font-mono text-xs whitespace-pre-wrap sm:max-h-[360px]">
                  {merge ? config.text : config.configText}
                </pre>
              </CollapsibleContent>
            </Collapsible>
          )}
          {template && <p className="text-sm">{t("opencode.template_hint")}</p>}
          {merge ? config && <OpenCodeLocalMerge key={config.text} providers={config.providers} onEditID={editProviderID} /> : (
            <NewConfigActions key={config?.text} config={config} template={template} />
          )}
        </div>
      </div>
      {config && (
        <section className="space-y-1.5 border-t pt-3">
          <h2 className="text-base font-semibold">{t("opencode.guide_title")}</h2>
          <ol className="list-decimal space-y-1.5 ps-5 text-muted-foreground [&_code]:font-mono [&_code]:text-foreground">
            <li><Trans ns="quickstart" i18nKey={merge ? "opencode.guide_merge" : "opencode.guide_new"} components={{ code: <code /> }} /></li>
            <li>
              {t("opencode.guide_env")}
              <div className="flex items-center gap-1.5">
                <code className="min-w-0 select-all">{config.env}</code>
                <CopyButton text={config.env} label={t("controls.copy_env")} iconOnly />
              </div>
            </li>
            {!template && <li><Trans ns="quickstart" i18nKey="opencode.guide_connect" components={{ code: <code /> }} /></li>}
          </ol>
        </section>
      )}
    </div>
  )
}
