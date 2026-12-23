import { PageContainer, PageHeader } from "@/components/page"
import { BatchPrivacy } from "@/components/privacy-setup"
import { CreatedPrivacy } from "@/components/privacy-button"
import type { Scope } from "@/lib/privacy"
import { usePrivacyCoverage } from "@/lib/use-privacy-coverage"
import { ActionButton, RowActions } from "@/components/row-actions"
import { PrivacyButton } from "@/components/privacy-button"
import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow
} from "@/components/ui/table";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Panel } from "@/components/panel";
import { ErrorState, ListSkeleton } from "@/components/state-views";
import { Label } from "@/components/ui/label";
import {
  getProviders,
  deleteProvider,
  getProviderTemplates,
  getProviderModels
} from "@/lib/api";
import type { Provider, ProviderTemplate, ProviderModel } from "@/lib/api";
import { copyToClipboard } from "@/lib/utils";
import { toast } from "sonner";
import { ExternalLink } from "lucide-react";
import { ProviderFormDialog } from "@/routes/providers/provider-form-dialog";
import { ProviderModelsDialog } from "@/routes/providers/provider-models-dialog";
import { useProviderForm } from "@/routes/providers/use-provider-form";
import { getConfigBaseUrl } from "@/routes/providers/provider-form-utils";
import { ChatGptOAuthPanel } from "@/routes/providers/chatgpt-oauth-panel";
import {
  CHATGPT_OAUTH_PROVIDER_TYPE,
  type ChatgptStatus,
} from "@/routes/providers/chatgpt-api";

export default function ProvidersPage() {
  const [createdPrivacy, setCreatedPrivacy] = useState<Scope>()
  const { t } = useTranslation(['providers', 'common', 'privacy']);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [providerTemplates, setProviderTemplates] = useState<ProviderTemplate[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [deleteId, setDeleteId] = useState<number | null>(null);
  const [modelsOpen, setModelsOpen] = useState(false);
  const [modelsOpenId, setModelsOpenId] = useState<number | null>(null);
  const [providerModels, setProviderModels] = useState<ProviderModel[]>([]);
  const [modelsLoading, setModelsLoading] = useState(false);
  const [chatgptStatus, setChatgptStatus] = useState<ChatgptStatus | null>(null);
  const [chatgptOpen, setChatgptOpen] = useState(false);

  // 筛选条件。名称有 300ms 防抖：不防抖就是每敲一个字符发一次请求
  const [nameFilter, setNameFilter] = useState<string>("");
  const [nameTerm, setNameTerm] = useState<string>("");
  const [typeFilter, setTypeFilter] = useState<string>("all");
  const [availableTypes, setAvailableTypes] = useState<string[]>([]);

  const {
    form,
    open,
    setOpen,
    editingProvider,
    structuredConfigEnabled,
    configFields,
    openEditDialog,
    openCreateDialog,
    handleConfigFieldChange,
    submit,
  } = useProviderForm({
    providerTemplates,
    refreshProviders: () => fetchProviders(),
  });

  useEffect(() => {
    fetchProviderTemplates();
  }, []);

  useEffect(() => {
    const timer = setTimeout(() => {
      setNameTerm(nameFilter.trim());
    }, 300);
    return () => clearTimeout(timer);
  }, [nameFilter]);

  // 取数只挂在筛选条件上：初次挂载也走这里，不再另有一条会重复请求的初始化 effect
  useEffect(() => {
    fetchProviders();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [nameTerm, typeFilter]);

  const fetchProviders = async () => {
    try {
      setLoading(true);
      setLoadError(null);
      // 处理筛选条件，"all"表示不过滤，空字符串表示不过滤
      const name = nameTerm || undefined;
      const type = typeFilter === "all" ? undefined : typeFilter;

      const data = await getProviders({ name, type });
      setProviders(data);
    } catch (err) {
      // 失败留在面板上：只弹一条会自己消失的提示，正文照旧显示"暂无提供商数据"，
      // 等于把取数失败说成了确实没有
      console.error(err);
      setLoadError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  };

  const fetchProviderTemplates = async () => {
    try {
      const data = await getProviderTemplates();
      const templates = data.some((template) => template.type === CHATGPT_OAUTH_PROVIDER_TYPE)
        ? data
        : [...data, { type: CHATGPT_OAUTH_PROVIDER_TYPE, template: "" }];
      setProviderTemplates(templates);
      const types = templates.map((template) => template.type);
      setAvailableTypes(types);
    } catch (err) {
      console.error("fetch provider templates failed", err);
    }
  };

  const fetchProviderModels = async (providerId: number) => {
    try {
      setModelsLoading(true);
      const data = await getProviderModels(providerId);
      setProviderModels(data);
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      toast.error(t('toast.fetch_model_failed', { message }));
      setProviderModels([]);
    } finally {
      setModelsLoading(false);
    }
  };

  const openModelsDialog = async (providerId: number) => {
    setModelsOpen(true);
    setModelsOpenId(providerId);
    await fetchProviderModels(providerId);
  };

  const copyModelName = async (modelName: string) => {
    try {
      await copyToClipboard(modelName);
      toast.success(t('toast.copy_model', { name: modelName }));
    } catch {
      toast.error(t('toast.copy_failed'));
    }
  };

  const handleDelete = async () => {
    if (!deleteId) return;
    try {
      const targetProvider = providers.find((provider) => provider.ID === deleteId);
      await deleteProvider(deleteId);
      setDeleteId(null);
      fetchProviders();
      toast.success(t('toast.delete_success', { name: targetProvider?.Name ?? deleteId }));
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      toast.error(t('toast.delete_failed', { message }));
      console.error(err);
    }
  };

  const openDeleteDialog = (id: number) => {
    setDeleteId(id);
  };

  const hasFilter = nameFilter.trim() !== "" || typeFilter !== "all";

  const coverage = usePrivacyCoverage('provider_ids', providers)
  const renderPrivacy = (provider: Provider) => (
    <PrivacyButton summary={coverage(provider.ID)} target={{ kind: 'provider_ids', id: provider.ID, name: provider.Name }} />
  )

  const chatgptStatusValue = (status: ChatgptStatus | null) =>
    status ? status.status || (status.connected ? "connected" : "disconnected") : null;

  const isChatgptDeleteLocked = (provider: Provider) => {
    if (provider.Type !== CHATGPT_OAUTH_PROVIDER_TYPE) return false;
    const statusValue = chatgptStatusValue(chatgptStatus);
    if (statusValue === null) return true;
    return statusValue !== "disconnected";
  };

  const chatgptDeleteHint = (provider: Provider) => {
    if (provider.Type !== CHATGPT_OAUTH_PROVIDER_TYPE) return t('common:actions.delete');
    if (!chatgptStatus) return t('chatgpt.provider.delete_disabled');
    const statusValue = chatgptStatusValue(chatgptStatus);
    if (statusValue === "disabled" || !chatgptStatus.enabled) {
      return t('chatgpt.provider.delete_disabled_restore_key');
    }
    if (statusValue !== "disconnected") {
      return t('chatgpt.provider.delete_disabled');
    }
    return t('common:actions.delete');
  };

  const renderActions = (provider: Provider) => {
    const managed = provider.Type === CHATGPT_OAUTH_PROVIDER_TYPE;
    const deleteLocked = isChatgptDeleteLocked(provider);
    return (
      <RowActions>
        {managed ? (
          <ActionButton
            action="detail"
            label={t('chatgpt.provider.manage')}
            hint={t('chatgpt.provider.manage')}
            onClick={() => setChatgptOpen(true)}
          />
        ) : null}
        <ActionButton
          action="edit"
          label={t('common:actions.edit')}
          hint={managed ? t('chatgpt.provider.edit_disabled') : t('common:actions.edit')}
          disabled={managed}
          onClick={() => openEditDialog(provider)}
        />
        <ActionButton action="models" label={t('models_dialog.title', { name: provider.Name })}
          onClick={() => openModelsDialog(provider.ID)} />
        <AlertDialog>
          <AlertDialogTrigger asChild>
            <ActionButton
              action="delete"
              label={t('common:actions.delete')}
              hint={chatgptDeleteHint(provider)}
              disabled={deleteLocked}
              onClick={() => openDeleteDialog(provider.ID)}
            />
          </AlertDialogTrigger>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>{t('delete_dialog.title')}</AlertDialogTitle>
              <AlertDialogDescription>
                {t('delete_dialog.description', { name: provider.Name })}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel onClick={() => setDeleteId(null)}>{t('common:actions.cancel')}</AlertDialogCancel>
              <AlertDialogAction onClick={handleDelete}>{t('common:actions.confirm_delete')}</AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </RowActions>
    );
  };

  return (
    <PageContainer>
      {createdPrivacy && <CreatedPrivacy scope={createdPrivacy} close={() => setCreatedPrivacy(undefined)} />}
      <PageHeader title={t('title')}>
        <BatchPrivacy kind="provider_ids" options={() => new Map(providers.map(p => [String(p.ID), p.Name]))} />
      </PageHeader>
      <div className="flex flex-col gap-2 flex-shrink-0">
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-3 lg:gap-4">
          <div className="flex flex-col gap-1 text-xs">
            <Label htmlFor="provider-name-filter" className="text-xs text-muted-foreground">{t('filters.name')}</Label>
            <Input
              id="provider-name-filter"
              placeholder={t('filters.name_placeholder')}
              value={nameFilter}
              onChange={(e) => setNameFilter(e.target.value)}
              className="w-full"
            />
          </div>
          <div className="flex flex-col gap-1 text-xs">
            <Label htmlFor="provider-type-filter" className="text-xs text-muted-foreground">{t('filters.type')}</Label>
            <Select value={typeFilter} onValueChange={setTypeFilter}>
              <SelectTrigger id="provider-type-filter" className="w-full">
                <SelectValue placeholder={t('filters.type_placeholder')} />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{t('common:status.all')}</SelectItem>
                {availableTypes.map((type) => (
                  <SelectItem key={type} value={type}>
                    {type}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="flex items-end col-span-2 sm:col-span-1 sm:justify-end">
            <Button
              onClick={openCreateDialog}
              className="w-full sm:w-auto sm:ml-auto"
              disabled={providerTemplates.length === 0}
            >
              {t('actions.add')}
            </Button>
          </div>
        </div>
      </div>
      {loadError ? (
        <ErrorState
          title={t('load_failed')}
          message={loadError}
          retryLabel={t('retry')}
          onRetry={() => void fetchProviders()}
        />
      ) : (
        <Panel
          title={t('list_title')}
          note={hasFilter ? t("count_filtered", { total: providers.length }) : t("count", { total: providers.length })}
          className="flex min-h-0 flex-1 flex-col"
          bodyClassName="flex min-h-0 flex-1 flex-col p-0"
        >
          {loading ? (
            <ListSkeleton label={t('loading')} />
          ) : providers.length === 0 ? (
            <div className="flex h-full items-center justify-center text-muted-foreground text-sm text-center px-6">
              {hasFilter ? t('no_match') : t('no_data')}
            </div>
          ) : (
            <div className="h-full flex flex-col">
            <div className="hidden sm:block flex-1 overflow-y-auto">
              <div className="w-full">
                <Table className="min-w-[1200px] panel-table">
                  <TableHeader className="z-10 sticky top-0 bg-secondary/80 text-secondary-foreground">
                    <TableRow>
                      <TableHead>{t('table.id')}</TableHead>
                      <TableHead>{t('table.name')}</TableHead>
                      <TableHead>{t('table.type')}</TableHead>
                      <TableHead>{t('table.config')}</TableHead>
                      <TableHead>{t('table.console')}</TableHead>
                      <TableHead>{t('privacy:title')}</TableHead>
                      <TableHead>{t('table.actions')}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {providers.map((provider) => (
                      <TableRow key={provider.ID}>
                        <TableCell className="font-mono text-xs text-muted-foreground">{provider.ID}</TableCell>
                        <TableCell className="font-medium">{provider.Name}</TableCell>
                        <TableCell className="text-sm">{provider.Type}</TableCell>
                        <TableCell className="text-xs text-muted-foreground font-mono">
                          {getConfigBaseUrl(provider.Config)}
                        </TableCell>
                        <TableCell>
                          {provider.Console ? (
                            <Button
                              title={provider.Console}
                              variant="ghost"
                              size="icon"
                              onClick={() => window.open(provider.Console, '_blank')}
                            >
                              <ExternalLink className="size-4" />
                            </Button>
                          ) : (
                            <Button variant="ghost" size="icon" disabled>
                              <ExternalLink className="size-4 opacity-50" />
                            </Button>
                          )}
                        </TableCell>
                        <TableCell>{renderPrivacy(provider)}</TableCell>
                        <TableCell>
                          {renderActions(provider)}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            </div>
            <div className="sm:hidden flex-1 min-h-0 overflow-y-auto panel-rows divide-y divide-border">
              {providers.map((provider) => (
                <div key={provider.ID} className="py-3 space-y-3">
                  <div className="flex items-start justify-between gap-1.5">
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-(--space-micro)">
                        <h3 className="font-semibold text-sm truncate">{provider.Name}</h3>
                        {provider.Console ? (
                          <Button
                            variant="ghost"
                            size="icon"
                            className="h-5 w-5"
                            onClick={() => window.open(provider.Console, '_blank')}
                          >
                            <ExternalLink className="size-3.5" />
                          </Button>
                        ) : (
                          <Button variant="ghost" size="icon" disabled className="h-5 w-5">
                            <ExternalLink className="size-3.5 opacity-50" />
                          </Button>
                        )}
                      </div>
                      <div className="flex items-center gap-1.5">
                        <p className="text-[11px] text-muted-foreground">ID: {provider.ID}</p>
                        <p className="text-[11px] text-muted-foreground">{t('filters.type')}: {provider.Type || t('common:unknown')}</p>
                      </div>
                    </div>
                    {renderActions(provider)}
                  </div>
                  {renderPrivacy(provider)}
                </div>
              ))}
            </div>
          </div>
        )}
        </Panel>
      )}

      <ProviderFormDialog
        open={open}
        onOpenChange={setOpen}
        form={form}
        editingProvider={editingProvider}
        providerTemplates={providerTemplates}
        structuredConfigEnabled={structuredConfigEnabled}
        configFields={configFields}
        onConfigFieldChange={handleConfigFieldChange}
        onSubmit={(values, configure) => submit(values, configure ? setCreatedPrivacy : undefined)}
        onManageChatgpt={() => setChatgptOpen(true)}
      />

      <ChatGptOAuthPanel
        open={chatgptOpen}
        onOpenChange={setChatgptOpen}
        onStatusChange={setChatgptStatus}
        onProvidersChanged={() => fetchProviders()}
      />

      <ProviderModelsDialog
        open={modelsOpen}
        onOpenChange={setModelsOpen}
        providerId={modelsOpenId ?? undefined}
        providerName={providers.find((v) => v.ID === modelsOpenId)?.Name}
        modelsLoading={modelsLoading}
        providerModels={providerModels}
        onCopyModelName={copyModelName}
      />
    </PageContainer>
  );
}
