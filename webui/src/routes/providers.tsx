import { useCallback, useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { ExternalLink } from "lucide-react"
import { toast } from "sonner"
import { PageContainer, PageHeader } from "@/components/page"
import { Panel } from "@/components/panel"
import { BatchPrivacy } from "@/components/privacy-setup"
import { CreatedPrivacy, PrivacyButton } from "@/components/privacy-button"
import { ActionButton, RowActions } from "@/components/row-actions"
import { ErrorState, ListSkeleton } from "@/components/state-views"
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription,
  AlertDialogFooter, AlertDialogHeader, AlertDialogTitle, AlertDialogTrigger,
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { deleteProvider, getProviders, getProviderTemplates, type Provider } from "@/lib/api"
import type { Scope } from "@/lib/privacy"
import { usePrivacyCoverage } from "@/lib/use-privacy-coverage"
import { usePrivacyManagement } from "@/lib/use-privacy-status"
import { useResource } from "@/lib/use-resource"
import { CHATGPT_OAUTH_PROVIDER_TYPE, type ChatgptStatus } from "./providers/chatgpt-api"
import { ChatGptOAuthPanel } from "./providers/chatgpt-oauth-panel"
import { ProviderFormDialog } from "./providers/provider-form-dialog"
import { getConfigBaseUrl } from "./providers/provider-form-utils"
import { ProviderModelsDialog } from "./providers/provider-models-dialog"

type DialogState =
  | { kind: "form"; trigger: HTMLButtonElement; provider?: Provider }
  | { kind: "models"; id: number; name: string }
  | { kind: "privacy"; scope: Scope }
  | { kind: "chatgpt" }

function accountDeletion(account: ChatgptStatus | null) {
  const status = account && (account.status || (account.connected ? "connected" : "disconnected"))
  const disabled = status !== "disconnected"
  const hint = status === "disabled" || account?.enabled === false
    ? "chatgpt.provider.delete_disabled_restore_key"
    : disabled ? "chatgpt.provider.delete_disabled" : undefined
  return { disabled, hint } as const
}

async function loadTemplates() {
  const templates = await getProviderTemplates()
  return templates.some(item => item.type === CHATGPT_OAUTH_PROVIDER_TYPE)
    ? templates
    : [...templates, { type: CHATGPT_OAUTH_PROVIDER_TYPE, template: "" }]
}

function ConsoleLink({ url, mobile = false }: { url: string; mobile?: boolean }) {
  return (
    <Button
      title={mobile ? undefined : url || undefined}
      variant="ghost"
      size="icon"
      disabled={!url}
      className={mobile ? "h-5 w-5" : undefined}
      onClick={() => window.open(url, "_blank")}
    >
      <ExternalLink className={mobile ? "size-3.5" : "size-4"} opacity={url ? 1 : 0.5} />
    </Button>
  )
}

export default function ProvidersPage() {
  const { t } = useTranslation(["providers", "common", "privacy"])
  const [dialog, setDialog] = useState<DialogState>()
  const [deletion, setDeletion] = useState(() => accountDeletion(null))
  const [name, setName] = useState("")
  const [term, setTerm] = useState("")
  const [type, setType] = useState("all")
  const nameInput = useRef<HTMLInputElement>(null)
  const filtered = name.trim() !== "" || type !== "all"

  useEffect(() => {
    const search = name.trim()
    if (search === term) return
    const timer = setTimeout(() => setTerm(search), 300)
    return () => clearTimeout(timer)
  }, [name, term])

  const load = useCallback(() => getProviders({
    name: term || undefined,
    type: type === "all" ? undefined : type,
  }), [term, type])
  const { data: providers = [], loading, error, retry: refresh } = useResource(load, { keep: "always" })
  const templates = useResource(loadTemplates, { keep: "always" })
  const showPrivacy = usePrivacyManagement()
  const coverage = usePrivacyCoverage("provider_ids", providers)
  const close = () => setDialog(undefined)
  const manage = () => setDialog({ kind: "chatgpt" })

  const templateNotice = templates.error !== undefined ? (
    <div className="flex flex-wrap items-center gap-2 text-sm">
      <span role="alert" className="text-status-critical-ink">{t("templates_failed")}</span>
      <Button type="button" size="sm" variant="outline" onClick={templates.retry}>
        {t("templates_retry")}
      </Button>
    </div>
  ) : templates.loading ? (
    <p aria-live="polite" className="text-sm text-muted-foreground">{t("templates_loading")}</p>
  ) : null

  async function remove(provider: Provider) {
    try {
      await deleteProvider(provider.ID)
      refresh()
      toast.success(t("toast.delete_success", { name: provider.Name }))
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      toast.error(t("toast.delete_failed", { message }))
      console.error(error)
    }
  }

  function renderActions(provider: Provider) {
    const managed = provider.Type === CHATGPT_OAUTH_PROVIDER_TYPE
    return (
      <RowActions>
        {managed && <ActionButton action="detail" label={t("chatgpt.provider.manage")} onClick={manage} />}
        <ActionButton
          action="edit"
          label={t("common:actions.edit")}
          hint={managed ? t("chatgpt.provider.edit_disabled") : undefined}
          disabled={managed}
          onClick={event => setDialog({ kind: "form", trigger: event.currentTarget, provider })}
        />
        <ActionButton
          action="models"
          label={t("models_dialog.title", { name: provider.Name })}
          onClick={() => setDialog({ kind: "models", id: provider.ID, name: provider.Name })}
        />
        <AlertDialog>
          <AlertDialogTrigger asChild>
            <ActionButton
              action="delete"
              label={t("common:actions.delete")}
              hint={managed && deletion.hint ? t(deletion.hint) : undefined}
              disabled={managed && deletion.disabled}
            />
          </AlertDialogTrigger>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>{t("delete_dialog.title")}</AlertDialogTitle>
              <AlertDialogDescription>
                {t("delete_dialog.description", { name: provider.Name })}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>{t("common:actions.cancel")}</AlertDialogCancel>
              <AlertDialogAction onClick={() => remove(provider)}>
                {t("common:actions.confirm_delete")}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </RowActions>
    )
  }

  const rows = loading || error !== undefined ? [] : providers.map(provider => ({
    provider,
    actions: renderActions(provider),
    privacy: showPrivacy && (
      <PrivacyButton
        summary={coverage(provider.ID)}
        target={{ kind: "provider_ids", id: provider.ID, name: provider.Name }}
      />
    ),
  }))

  return (
    <PageContainer>
      <PageHeader title={t("title")}>
        <BatchPrivacy kind="provider_ids" options={() => new Map(providers.map(p => [String(p.ID), p.Name]))} />
      </PageHeader>
      <div className="grid shrink-0 grid-cols-2 gap-2 sm:grid-cols-3 lg:gap-4">
        <div className="flex flex-col gap-1 text-xs">
          <Label htmlFor="provider-name-filter" className="text-xs text-muted-foreground">{t("filters.name")}</Label>
          <Input
            ref={nameInput}
            id="provider-name-filter"
            placeholder={t("filters.name_placeholder")}
            value={name}
            onChange={event => setName(event.target.value)}
            className="w-full"
          />
        </div>
        <div className="flex flex-col gap-1 text-xs">
          <Label htmlFor="provider-type-filter" className="text-xs text-muted-foreground">{t("filters.type")}</Label>
          <Select value={type} onValueChange={setType}>
            <SelectTrigger id="provider-type-filter" className="w-full">
              <SelectValue placeholder={t("filters.type_placeholder")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("common:status.all")}</SelectItem>
              {templates.data?.map(({ type }) => <SelectItem key={type} value={type}>{type}</SelectItem>)}
            </SelectContent>
          </Select>
        </div>
        <Button
          onClick={event => setDialog({ kind: "form", trigger: event.currentTarget })}
          className="col-span-2 w-full self-end sm:col-span-1 sm:w-auto sm:ml-auto"
          disabled={!templates.data?.length}
        >
          {t("actions.add")}
        </Button>
      </div>
      {dialog?.kind !== "form" && templateNotice}
      {error !== undefined ? (
        <ErrorState title={t("load_failed")} message={error} retryLabel={t("retry")} onRetry={refresh} />
      ) : (
        <Panel
          title={t("list_title")}
          note={t(filtered ? "count_filtered" : "count", { total: providers.length })}
          className="flex min-h-0 flex-1 flex-col"
          bodyClassName="flex min-h-0 flex-1 flex-col p-0"
        >
          {loading ? (
            <ListSkeleton label={t("loading")} />
          ) : !providers.length ? (
            <div className="flex h-full items-center justify-center text-muted-foreground text-sm text-center px-6">
              {t(filtered ? "no_match" : "no_data")}
            </div>
          ) : (
            <>
              <div className="hidden sm:block flex-1 overflow-y-auto">
                <Table className="min-w-[1200px] panel-table">
                  <TableHeader className="z-10 sticky top-0 bg-secondary/80 text-secondary-foreground">
                    <TableRow>
                      <TableHead>{t("table.id")}</TableHead>
                      <TableHead>{t("table.name")}</TableHead>
                      <TableHead>{t("table.type")}</TableHead>
                      <TableHead>{t("table.config")}</TableHead>
                      <TableHead>{t("table.console")}</TableHead>
                      {showPrivacy && <TableHead>{t("privacy:title")}</TableHead>}
                      <TableHead>{t("table.actions")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {rows.map(({ provider, privacy, actions }) => (
                      <TableRow key={provider.ID}>
                        <TableCell className="font-mono text-xs text-muted-foreground">{provider.ID}</TableCell>
                        <TableCell className="font-medium">{provider.Name}</TableCell>
                        <TableCell className="text-sm">{provider.Type}</TableCell>
                        <TableCell className="text-xs text-muted-foreground font-mono">
                          {getConfigBaseUrl(provider.Config) ?? t("table.not_set")}
                        </TableCell>
                        <TableCell><ConsoleLink url={provider.Console} /></TableCell>
                        {showPrivacy && <TableCell>{privacy}</TableCell>}
                        <TableCell>{actions}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
              <div className="sm:hidden flex-1 min-h-0 overflow-y-auto panel-rows divide-y divide-border">
                {rows.map(({ provider, privacy, actions }) => (
                  <div key={provider.ID} className="py-3 space-y-3">
                    <div className="flex items-start justify-between gap-1.5">
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-(--space-micro)">
                          <h3 className="font-semibold text-sm truncate">{provider.Name}</h3>
                          <ConsoleLink url={provider.Console} mobile />
                        </div>
                        <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
                          <p>ID: {provider.ID}</p>
                          <p>{t("filters.type")}: {provider.Type || t("common:unknown")}</p>
                        </div>
                      </div>
                      {actions}
                    </div>
                    {privacy}
                  </div>
                ))}
              </div>
            </>
          )}
        </Panel>
      )}
      {dialog?.kind === "form" && (
        <ProviderFormDialog
          provider={dialog.provider}
          templates={templates.data ?? []}
          templateNotice={templateNotice}
          close={close}
          manage={manage}
          restoreFocus={event => {
            event.preventDefault()
            if (document.activeElement !== document.body) return
            if (dialog.trigger.isConnected && !dialog.trigger.disabled) dialog.trigger.focus()
            if (document.activeElement === document.body) nameInput.current?.focus()
          }}
          onSaved={scope => {
            setDialog(scope ? { kind: "privacy", scope } : undefined)
            refresh()
          }}
        />
      )}
      {dialog?.kind === "privacy" && <CreatedPrivacy scope={dialog.scope} close={close} />}
      {dialog?.kind === "models" && (
        <ProviderModelsDialog
          key={dialog.id}
          id={dialog.id}
          name={providers.find(provider => provider.ID === dialog.id)?.Name ?? dialog.name}
          close={close}
        />
      )}
      <ChatGptOAuthPanel
        open={dialog?.kind === "chatgpt"}
        onOpenChange={open => open ? manage() : close()}
        onStatusChange={account => setDeletion(accountDeletion(account))}
        onProvidersChanged={refresh}
      />
    </PageContainer>
  )
}
