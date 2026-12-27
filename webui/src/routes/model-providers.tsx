import { PageContainer, PageHeader } from "@/components/page"
import { BatchPrivacy } from "@/components/privacy-setup"
import { CreatedPrivacy } from "@/components/privacy-button"
import type { Scope } from "@/lib/privacy"
import { useState, useEffect, useCallback } from "react";
import { useTranslation } from "react-i18next";
import { useSearchParams } from "react-router-dom";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Label } from "@/components/ui/label";
import Loading from "@/components/loading";
import {
  deleteModelProvider,
  deleteModel,
  getModelsWithCounts,
  getProviders,
  getProviderModels
} from "@/lib/api";
import type { Model, Provider, ProviderModel } from "@/lib/api";
import { toast } from "sonner";
import { ArrowLeft, Search } from "lucide-react";
import { useAssociations } from "@/routes/model-providers/use-associations";
import { useModelProviderForm } from "@/routes/model-providers/use-model-provider-form";
import { useModelProviderTesting } from "@/routes/model-providers/use-model-provider-testing";
import { sortModelsByOrder, useModelOrder, type ModelSummary } from "@/routes/model-providers/use-model-order";
import { useModelEditor } from "@/routes/model-providers/use-model-editor";
import { ModelProviderFormDialog } from "@/routes/model-providers/model-provider-form-dialog";
import { ModelProviderTestDialog } from "@/routes/model-providers/model-provider-test-dialog";
import { ModelList } from "@/routes/model-providers/model-list";
import { copyToClipboard } from "@/lib/utils";
import { AssociationList } from "@/routes/model-providers/association-list";
import { ModelDeleteDialog, ModelFormDialog } from "@/routes/model-providers/model-dialogs";

type StrategyFilter = "all" | "lottery" | "rotor";

/** 失败信息一律取原文：只有原文可能指向原因 */
const messageOf = (err: unknown) => (err instanceof Error ? err.message : String(err));

function useSearchTerm(input: string) {
  const [term, setTerm] = useState("");
  useEffect(() => {
    const timer = setTimeout(() => setTerm(input.trim().toLowerCase()), 300);
    return () => clearTimeout(timer);
  }, [input]);
  return term;
}

export default function ModelProvidersPage() {
  const [createdPrivacy, setCreatedPrivacy] = useState<Scope>()
  const { t } = useTranslation(['models', 'common']);
  const [models, setModels] = useState<ModelSummary[]>([]);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [providerModelsMap, setProviderModelsMap] = useState<Record<number, ProviderModel[]>>({});
  const [providerModelsLoading, setProviderModelsLoading] = useState<Record<number, boolean>>({});
  const [searchParams, setSearchParams] = useSearchParams();
  const [loading, setLoading] = useState(true);
  const [overviewRevision, setOverviewRevision] = useState(0);
  const [selectedProviderType, setSelectedProviderType] = useState<string>("all");
  const [providerSearchInput, setProviderSearchInput] = useState("");
  const providerSearchTerm = useSearchTerm(providerSearchInput);
  const [weightSortOrder, setWeightSortOrder] = useState<"asc" | "desc" | "none">("desc");
  const [modelDeleteId, setModelDeleteId] = useState<number | null>(null);
  const [modelDeleteLoading, setModelDeleteLoading] = useState(false);
  const [modelSearchInput, setModelSearchInput] = useState("");
  const modelSearchTerm = useSearchTerm(modelSearchInput);
  const [modelStrategyFilter, setModelStrategyFilter] = useState<StrategyFilter>("all");
  /** 取模型/提供商失败的原文；有值即整页显示失败态而不是空态 */
  const [overviewError, setOverviewError] = useState<string | null>(null);
  const modelParam = searchParams.get("modelId");
  const selectedModel = !loading && !overviewError && modelParam ? models.find(m => m.ID === Number(modelParam)) : undefined;
  const selectedModelId = selectedModel?.ID ?? null;
  const setCount = useCallback((id: number, count: number) => {
    setModels(prev => {
      const model = prev.find(m => m.ID === id);
      if (!model || model.association_count === count) return prev;
      return prev.map(m => m.ID === id ? { ...m, association_count: count } : m);
    });
  }, []);
  const associations = useAssociations(selectedModel, setCount);
  const modelProviders = associations.rows;

  const hasModelOverviewFilter =
    modelSearchTerm.length > 0 || modelStrategyFilter !== "all";

  const loadProviderModels = useCallback(async (providerId: number, force = false) => {
    if (!providerId) return;
    if (!force && providerModelsMap[providerId]) return;

    setProviderModelsLoading((prev) => ({ ...prev, [providerId]: true }));
    try {
      const data = await getProviderModels(providerId);
      setProviderModelsMap((prev) => ({ ...prev, [providerId]: data }));
    } catch (err) {
      const name = providers.find(p => p.ID === providerId)?.Name ?? providerId;
      toast.warning(t("toast.provider_models_failed", { name, message: messageOf(err) }));
      setProviderModelsMap((prev) => ({ ...prev, [providerId]: [] }));
    } finally {
      setProviderModelsLoading((prev) => {
        const next = { ...prev };
        delete next[providerId];
        return next;
      });
    }
  }, [providerModelsMap, providers, t]);

  /** 拖拽排序保存成功后，把新顺序折算成 DisplayOrder 回写——顺序的真相只在 models 上 */
  const applyOrder = useCallback((nextOrderedModels: Model[]) => {
    const total = nextOrderedModels.length;
    const nextOrderMap = new Map<number, number>();
    nextOrderedModels.forEach((model, index) => {
      nextOrderMap.set(model.ID, total - index);
    });

    setModels((prev) =>
      prev.map((model) => ({
        ...model,
        DisplayOrder: nextOrderMap.get(model.ID) ?? model.DisplayOrder ?? 0,
      }))
    );
  }, []);

  const order = useModelOrder(models, { filtering: hasModelOverviewFilter, onOrderSaved: applyOrder });

  const modelEditor = useModelEditor({
    onUpdated: (updated) => {
      setModels((prev) =>
        prev.map((model) =>
          model.ID === updated.ID
            ? {
              ...model,
              Name: updated.Name,
              Remark: updated.Remark,
              MaxRetry: updated.MaxRetry,
              TimeOut: updated.TimeOut,
              Strategy: updated.Strategy,
              Breaker: updated.Breaker,
              PreferDirect: updated.PreferDirect,
              discovery: updated.discovery,
            }
            : model
        )
      );
    },
    onCreated: (created) => {
      // 新建的模型也要按展示顺序落进 models：列表画的是排序后的那份，
      // 但"关联"对话框的模型下拉直接读 models，不排序它就会掉在末尾
      setModels(prev => sortModelsByOrder([...prev, { ...created, association_count: 0 }]));
    },
  });

  const testing = useModelProviderTesting(selectedModelId);

  /**
   * 模型与提供商一起取：这一页没有它们就没有内容可看，因此失败也只有一个出口——
   * 面板上的失败态（给原文 + 重试），而不是一条会自己消失的提示加上一页
   * 假装"暂无可关联模型"的空态。
   */
  useEffect(() => {
    let active = true;
    setLoading(true);
    setOverviewError(null);
    void Promise.all([getModelsWithCounts(), getProviders()]).then(([summaries, providers]) => {
      if (!active) return;
      setModels(summaries);
      setProviders(providers);
      setLoading(false);
    }).catch(error => {
      if (!active) return;
      setOverviewError(messageOf(error));
      setLoading(false);
    });
    return () => { active = false; };
  }, [overviewRevision]);

  const associationChanged = (id: number, delta: -1 | 0 | 1) => {
    if (delta) {
      setModels(prev => prev.map(m => m.ID === id
        ? { ...m, association_count: Math.max(0, m.association_count + delta) }
        : m));
    }
    if (id === selectedModelId) associations.reload(id);
  };

  const associationForm = useModelProviderForm({
    selectedModelId,
    models,
    providers,
    providerModelsMap,
    loadProviderModels,
    onSaved: associationChanged,
  });

  useEffect(() => {
    if (loading || overviewError || !modelParam || selectedModelId) return;
    const next = new URLSearchParams(searchParams);
    next.delete("modelId");
    setSearchParams(next, { replace: true });
  }, [loading, overviewError, modelParam, selectedModelId, searchParams, setSearchParams]);

  const handleDelete = async (id: number) => {
    if (!selectedModelId) return;
    try {
      await deleteModelProvider(id);
      associationChanged(selectedModelId, -1);
      toast.success(t("toast.association_deleted"));
    } catch (err) {
      toast.error(t("toast.association_delete_failed", { message: messageOf(err) }));
    }
  };

  const copyModelName = async (modelName: string) => {
    try {
      await copyToClipboard(modelName);
      toast.success(t("toast.copy_model", { name: modelName }));
    } catch {
      toast.error(t("toast.copy_failed"));
    }
  };

  const handleModelSelect = (modelId: number) => {
    if (modelId === selectedModelId) return;
    const nextParams = new URLSearchParams(searchParams);
    nextParams.set("modelId", modelId.toString());
    setSearchParams(nextParams);
  };

  const handleBackToModelCards = () => {
    const nextParams = new URLSearchParams(searchParams);
    nextParams.delete("modelId");
    setSearchParams(nextParams);
  };

  const handleDeleteModel = async () => {
    if (!modelDeleteId) return;
    setModelDeleteLoading(true);
    try {
      const targetModel = models.find((model) => model.ID === modelDeleteId);
      await deleteModel(modelDeleteId);
      setModels((prev) => prev.filter((model) => model.ID !== modelDeleteId));
      toast.success(t('toast.model_deleted', { name: targetModel?.Name ?? modelDeleteId }));
      setModelDeleteId(null);
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      toast.error(t('toast.model_delete_failed', { message }));
      console.error(err);
    } finally {
      setModelDeleteLoading(false);
    }
  };

  const providerTypes = Array.from(new Set(providers.map(p => p.Type).filter(Boolean)));

  const filteredModelProviders = modelProviders.filter((association) => {
    const provider = providers.find((p) => p.ID === association.ProviderID);
    const matchesType = selectedProviderType === "all" || provider?.Type === selectedProviderType;
    if (!matchesType) return false;
    if (!providerSearchTerm) return true;

    const providerName = (provider?.Name ?? "").toLowerCase();
    const providerModel = (association.ProviderModel ?? "").toLowerCase();
    const providerType = (provider?.Type ?? "").toLowerCase();
    const providerId = association.ProviderID.toString();
    return (
      providerName.includes(providerSearchTerm) ||
      providerModel.includes(providerSearchTerm) ||
      providerType.includes(providerSearchTerm) ||
      providerId.includes(providerSearchTerm)
    );
  });

  const sortedModelProviders = filteredModelProviders.sort((a, b) => {
    if (weightSortOrder === "none") return 0;
    return weightSortOrder === "asc" ? a.Weight - b.Weight : b.Weight - a.Weight;
  });

  const hasAssociationFilter = selectedProviderType !== "all" || providerSearchTerm.length > 0;
  const filteredOverviewModels = order.orderedModels.filter((model) => {
    const matchesSearch = modelSearchTerm.length === 0 || model.Name.toLowerCase().includes(modelSearchTerm);
    const matchesStrategy = modelStrategyFilter === "all" || model.Strategy === modelStrategyFilter;
    return matchesSearch && matchesStrategy;
  });

  const modelPendingDelete = modelDeleteId ? models.find((model) => model.ID === modelDeleteId) ?? null : null;
  const testProviderId = modelProviders.find(item => item.ID === testing.selectedTestId)?.ProviderID;

  if (loading && models.length === 0 && providers.length === 0) return <Loading message={t('loading_overview')} />;

  return (
    <PageContainer>
      {createdPrivacy && <CreatedPrivacy scope={createdPrivacy} close={() => setCreatedPrivacy(undefined)} />}
      <div className="flex flex-col gap-3 flex-shrink-0">
        <PageHeader title={t('title')}>
          {selectedModelId ? (
            <BatchPrivacy key={selectedModelId} kind="association_ids" options={() => new Map(modelProviders.map(r => [String(r.ID), '#' + r.ID + ' · ' + (providers.find(p => p.ID === r.ProviderID)?.Name ?? r.ProviderID) + ' · ' + r.ProviderModel]))} />
          ) : (
            <BatchPrivacy key="models" kind="models" options={() => new Map(models.map(m => [m.Name, m.Name]))} />
          )}
          {selectedModelId && (
            <div className="flex flex-wrap items-center gap-1.5">
              <Button variant="outline" size="sm" className="text-xs" onClick={handleBackToModelCards}>
                <ArrowLeft className="size-3.5" />
                {t('actions.back_to_list')}
              </Button>
              <Button onClick={() => associationForm.openCreateDialog()} size="sm" className="text-xs">
                {t('actions.add_association')}
              </Button>
            </div>
          )}
        </PageHeader>

        {!selectedModelId && (
          <div className="flex flex-col gap-2">
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-4 lg:gap-4">
              <div className="flex flex-col gap-1 text-xs lg:min-w-0 lg:col-span-2">
                <Label htmlFor="model-search" className="text-xs text-muted-foreground">{t('filters.search')}</Label>
                <div className="relative">
                  <Search className="size-4 absolute left-2 top-1/2 -translate-y-1/2 text-muted-foreground" />
                  <Input
                    id="model-search"
                    placeholder={t('filters.search_placeholder')}
                    value={modelSearchInput}
                    onChange={(event) => setModelSearchInput(event.target.value)}
                    className="pl-8"
                  />
                </div>
              </div>
              <div className="flex flex-col gap-1 text-xs">
                <Label htmlFor="model-strategy" className="text-xs text-muted-foreground">{t('filters.strategy')}</Label>
                <Select
                  value={modelStrategyFilter}
                  onValueChange={(value) => setModelStrategyFilter(value as StrategyFilter)}
                >
                  <SelectTrigger id="model-strategy" className="w-full">
                    <SelectValue placeholder={t('filters.strategy')} />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{t('common:status.all')}</SelectItem>
                    <SelectItem value="lottery">Lottery</SelectItem>
                    <SelectItem value="rotor">Rotor</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="flex items-end">
                <Button onClick={modelEditor.openCreate} className="shrink-0">
                  {t('actions.add_model')}
                </Button>
              </div>
            </div>
            {/* 排序怎么操作；筛着的时候同一行位置改说为什么不能排序 */}
            <p className="text-xs text-muted-foreground">
              {hasModelOverviewFilter ? t('order.blocked_by_filter') : t('order.hint')}
            </p>
          </div>
        )}

        {selectedModelId && (
          <div className="flex shrink-0 flex-col gap-1.5">
            <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
              <div className="flex min-w-0 flex-col gap-1.5 text-xs">
                <Label htmlFor="association-search" className="text-xs text-muted-foreground">{t('filters.provider_search')}</Label>
                <div className="relative">
                  <Search className="size-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-muted-foreground" />
                  <Input
                    id="association-search"
                    placeholder={t('filters.provider_search_placeholder')}
                    value={providerSearchInput}
                    onChange={(event) => setProviderSearchInput(event.target.value)}
                    className="pl-7.5"
                  />
                </div>
              </div>
              <div className="flex min-w-0 flex-col gap-1.5 text-xs">
                <Label htmlFor="association-model" className="text-xs text-muted-foreground">{t('filters.quick_switch')}</Label>
                <Select value={selectedModelId?.toString() || ""} onValueChange={(value) => handleModelSelect(Number(value))}>
                  <SelectTrigger id="association-model" className="w-full [&_[data-slot=select-value]]:truncate">
                    <SelectValue placeholder={t('filters.model_placeholder')} />
                  </SelectTrigger>
                  <SelectContent>
                    {order.orderedModels.map((model) => (
                      <SelectItem key={model.ID} value={model.ID.toString()}>
                        {model.Name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="flex min-w-0 flex-col gap-1.5 text-xs">
                <Label htmlFor="association-provider-type" className="text-xs text-muted-foreground">{t('filters.provider_type')}</Label>
                <Select value={selectedProviderType} onValueChange={setSelectedProviderType}>
                  <SelectTrigger id="association-provider-type" className="w-full [&_[data-slot=select-value]]:truncate">
                    <SelectValue placeholder={t('filters.provider_type_placeholder')} />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{t('common:status.all')}</SelectItem>
                    {providerTypes.map((type) => (
                      <SelectItem key={type} value={type}>
                        {type}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="flex min-w-0 flex-col gap-1.5 text-xs">
                <Label htmlFor="association-weight-sort" className="text-xs text-muted-foreground">{t('filters.weight_sort')}</Label>
                <Select value={weightSortOrder} onValueChange={(value) => setWeightSortOrder(value as "asc" | "desc" | "none")}>
                  <SelectTrigger id="association-weight-sort" className="w-full [&_[data-slot=select-value]]:truncate">
                    <SelectValue placeholder={t('filters.weight_sort')} />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="none">{t('filters.weight_sort_none')}</SelectItem>
                    <SelectItem value="asc">{t('filters.weight_sort_asc')}</SelectItem>
                    <SelectItem value="desc">{t('filters.weight_sort_desc')}</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
          </div>
        )}
      </div>

      {!selectedModelId && (
        <ModelList
          models={filteredOverviewModels}
          loading={loading}
          error={overviewError}
          onRetry={() => setOverviewRevision(n => n + 1)}
          emptyText={hasModelOverviewFilter ? t('no_models_filtered') : t('no_models')}
          order={order}
          onSelect={handleModelSelect}
          onCopyModelName={copyModelName}
          onEdit={modelEditor.openEdit}
          onAddAssociation={associationForm.openCreateDialog}
          onDelete={setModelDeleteId}
        />
      )}

      {selectedModelId && (
        <AssociationList
          key={`${selectedModelId}:${associations.revision}`}
          associations={sortedModelProviders}
          onToggle={associations.toggle}
          providers={providers}
          providerStatus={associations.status}
          loading={associations.loading}
          error={associations.error}
          onRetry={() => associations.reload(selectedModelId)}
          emptyText={hasAssociationFilter ? t('no_associations_filtered') : t('no_associations')}
          onRefreshStatus={associations.refreshStatus}
          onEdit={associationForm.openEditDialog}
          onTest={testing.openTestDialog}
          onDelete={handleDelete}
        />
      )}

      <ModelDeleteDialog
        open={modelDeleteId !== null}
        model={modelPendingDelete}
        deleting={modelDeleteLoading}
        onClose={() => setModelDeleteId(null)}
        onConfirm={handleDeleteModel}
      />

      <ModelFormDialog
        open={modelEditor.open}
        editingModel={modelEditor.editingModel}
        saving={modelEditor.saving}
        onClose={modelEditor.close}
        onSubmit={(values, configure) => modelEditor.submit(values, configure ? setCreatedPrivacy : undefined)}
      />

      <ModelProviderFormDialog
        editor={associationForm}
        onSubmit={(values, configure) => associationForm.submit(values, configure ? setCreatedPrivacy : undefined)}
        models={models}
        providers={providers}
        providerModelsMap={providerModelsMap}
        providerModelsLoading={providerModelsLoading}
        loadProviderModels={loadProviderModels}
      />

      <ModelProviderTestDialog
        testing={testing}
        supportsReactTest={providers.some(p => p.ID === testProviderId && p.Type === "openai")}
      />
    </PageContainer>
  );
}
