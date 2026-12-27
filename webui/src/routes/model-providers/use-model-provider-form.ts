import type { Scope } from "@/lib/privacy";
import type { Provider } from "@/lib/api";
import { CHATGPT_OAUTH_PROVIDER_TYPE } from "../providers/chatgpt-api";
import { useCallback, useEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { zodResolver } from "@hookform/resolvers/zod";
import { useFieldArray, useForm, type UseFormReturn } from "react-hook-form";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import { z } from "zod";
import { configAPI, createModelProvider, defaultModelAutofillPolicy, getModelMetadata, updateModelProvider } from "@/lib/api";
import type { Model, ModelAutofillPolicy, ModelMetadataCandidate, ModelMetadataSuggestion, ModelWithProvider, ProviderModel } from "@/lib/api";
import {
  AUTOFILL_FIELDS,
  classifyFailure,
  computeAutofill,
  isUsable,
  suggestionFromCandidate,
} from "@/lib/model-autofill";
import type { AutofillFailureReason, AutofillField, AutofillReport } from "@/lib/model-autofill";
import { termsFormToPayload, termsToForm, validateTermsForm } from "@/lib/peak";
import type { PeakTermsForm } from "@/lib/peak";
import { toast } from "sonner";

const AUTOFILL_CONFIG_KEY = "model_autofill_policy";

function parseExtraBody(text?: string): Record<string, unknown> | null {
  if (!text?.trim()) return {};
  try {
    const body = JSON.parse(text);
    return body !== null && typeof body === "object" && !Array.isArray(body) ? body : null;
  } catch {
    return null;
  }
}

function createAssociationSchema(t: TFunction<"models">) {
  const price = z.number().min(0, t("validation.price_nonnegative")).default(0);
  const headerPairSchema = z.object({
    key: z.string().min(1, t("validation.header_required")),
    value: z.string().default(""),
  });

  return z.object({
    model_id: z.number().positive(t("validation.model_required")),
    provider_name: z.string().min(1, t("validation.provider_model_required")),
    provider_id: z.number().positive(t("validation.provider_required")),
    tool_call: z.boolean(),
    tier_policy: z.enum(["client", "standard", "prefer_fast", "fast"]).optional(),
    fast_fallback: z.boolean().optional(),
    structured_output: z.boolean(),
    image: z.boolean(),
    with_header: z.boolean(),
    backup: z.boolean().default(false),
    weight: z.number().positive(t("validation.weight_positive")),
    customer_headers: z.array(headerPairSchema).default([]),
    extra_body: z.string().default(""),
    input_price: price,
    cache_read_price: price,
    output_price: price,
    currency: z.enum(["CNY", "USD"]).default("CNY"),
  });
}

export type ModelProviderFormValues = z.input<ReturnType<typeof createAssociationSchema>>;

type UseModelProviderFormParams = {
  selectedModelId: number | null;
  models: Model[];
  providers?: Provider[];
  providerModelsMap: Record<number, ProviderModel[]>;
  loadProviderModels: (providerId: number, force?: boolean) => Promise<void>;
  onSaved: (modelId: number, delta: 0 | 1) => void;
};

const AUTOFILL_DEBOUNCE_MS = 400;
const AUTOFILL_RETRY_MS = 5000;
const AUTOFILL_MAX_RETRIES = 3;
const priceFields = ["input_price", "cache_read_price", "output_price"] as const;

type Policy = Pick<ModelAutofillPolicy, "enabled" | "overwrite">;
type WritableField = AutofillField | "currency";
type Lookup = { timer?: number; debounce?: () => void };

export type ModelAutofillState = Policy & {
  loading: boolean;
  suggestion: ModelMetadataSuggestion | null;
  failure: AutofillFailureReason | null;
  error: string | null;
  report: AutofillReport | null;
  manual: boolean;
};

function idle({ enabled, overwrite }: Policy): ModelAutofillState {
  return {
    enabled,
    overwrite,
    loading: false,
    suggestion: null,
    failure: null,
    error: null,
    report: null,
    manual: false,
  };
}

async function readPolicy(): Promise<Policy> {
  try {
    const { value } = await configAPI.getConfig(AUTOFILL_CONFIG_KEY);
    if (value) {
      const {
        enabled = defaultModelAutofillPolicy.enabled,
        overwrite = defaultModelAutofillPolicy.overwrite,
      } = JSON.parse(value) as Partial<Policy>;
      return { enabled, overwrite };
    }
  } catch (err) {
    console.warn("读取自动填写策略失败，按默认策略处理：", err);
  }
  return defaultModelAutofillPolicy;
}

function snapshot(values: ModelProviderFormValues) {
  return {
    tool_call: Boolean(values.tool_call),
    structured_output: Boolean(values.structured_output),
    image: Boolean(values.image),
    input_price: Number(values.input_price ?? 0),
    cache_read_price: Number(values.cache_read_price ?? 0),
    output_price: Number(values.output_price ?? 0),
    currency: values.currency ?? "CNY",
  };
}

function createAutofill(
  form: UseFormReturn<ModelProviderFormValues>,
  publish: Dispatch<SetStateAction<ModelAutofillState>>,
  isOpen: () => boolean,
) {
  const edited = new Set<WritableField>();
  const adopted = new Set<WritableField>();
  const baseline = new Map<WritableField, ReturnType<typeof snapshot>[WritableField]>();
  let writing = false;
  let policy: Policy | null | undefined;
  let lastValid = "";
  let target = "";
  let changed = false;
  let lookup: Lookup | undefined;


  function subscribe() {
    const subscription = form.watch((_, { name }) => {
      if (writing) return;
      if (name === "currency" || AUTOFILL_FIELDS.some(field => field === name)) {
        edited.add(name as WritableField);
      }
    });
    return () => subscription.unsubscribe();
  }

  function protectedField(field: WritableField) {
    return edited.has(field) || adopted.has(field) || !!form.formState.dirtyFields[field];
  }

  function write(update: () => void) {
    writing = true;
    try {
      update();
    } finally {
      writing = false;
    }
  }

  function rollback() {
    if (!baseline.size) return;
    const current = snapshot(form.getValues());
    const keepCurrency = priceFields.some(field => protectedField(field) && current[field] !== 0);
    write(() => {
      for (const [field, value] of baseline) {
        if (protectedField(field) || (field === "currency" && keepCurrency)) continue;
        form.setValue(field, value);
      }
      baseline.clear();
    });
  }

  function apply(suggestion: ModelMetadataSuggestion, trigger: "auto" | "manual", targetChanged = false) {
    const current = snapshot(form.getValues());
    const result = computeAutofill({
      suggestion,
      trigger,
      targetChanged,
      current,
      policy: policy ?? defaultModelAutofillPolicy,
      edited: new Set(AUTOFILL_FIELDS.filter(protectedField)),
      currencyEdited: protectedField("currency"),
    });
    const manual = trigger === "manual";
    function fill(field: WritableField, value: typeof current[WritableField]) {
      if (!baseline.has(field)) baseline.set(field, current[field]);
      form.setValue(field, value);
      if (manual) adopted.add(field);
    }
    write(() => {
      for (const { field, value } of result.fill) fill(field, value);
      if (result.currency) fill("currency", result.currency as typeof current.currency);
    });
    if (manual) result.consistent.forEach(field => adopted.add(field));
    changed = false;
    publish({
      ...idle(policy ?? defaultModelAutofillPolicy),
      manual,
      suggestion: manual ? null : suggestion,
      report: {
        suggestion,
        result,
        providerLabel: suggestion.provider_name || suggestion.provider || "",
        modelLabel: suggestion.model || "",
      },
    });
  }

  function readTarget() {
    const id = Number(form.getValues("provider_id"));
    const name = form.getValues("provider_name")?.trim() ?? "";
    return { id, name, key: id > 0 && name ? `${id}\u0000${name}` : "" };
  }

  function cancel() {
    window.clearTimeout(lookup?.timer);
    lookup = undefined;
  }

  function search(refresh = false) {
    const { id, name, key } = readTarget();
    if (!isOpen() || !policy?.enabled || !key) return;
    cancel();
    const request: Lookup = {};
    lookup = request;
    const ready = idle(policy);
    const current = () => lookup === request && readTarget().key === key;
    let retries = 0;

    async function query(targetChanged: boolean) {
      if (!current()) return;
      request.debounce = undefined;
      publish(prev => ({ ...prev, loading: true, error: null }));
      try {
        const suggestion = await getModelMetadata(id, name);
        if (!current()) return;
        if (isUsable(suggestion)) {
          apply(suggestion, "auto", targetChanged);
          return;
        }
        const failure = classifyFailure(suggestion);
        publish({ ...ready, suggestion, failure });
        if (failure === "catalog_unavailable" && retries < AUTOFILL_MAX_RETRIES) {
          retries += 1;
          request.timer = window.setTimeout(debounce, AUTOFILL_RETRY_MS);
        }
      } catch (err) {
        if (!current()) return;
        console.error("自动填写查询失败：", err);
        publish({ ...ready, error: err instanceof Error ? err.message : String(err) });
      }
    }

    function debounce() {
      if (!current()) return;
      window.clearTimeout(request.timer);
      request.debounce = debounce;
      request.timer = window.setTimeout(() => void query(changed), AUTOFILL_DEBOUNCE_MS);
    }
    if (refresh) void query(false);
    else debounce();
  }

  function sync() {
    if (!isOpen() || policy === null) return;
    if (policy === undefined) {
      policy = null;
      void readPolicy().then(next => {
        policy = next;
        publish(prev => ({ ...prev, enabled: next.enabled, overwrite: next.overwrite }));
        sync();
      });
      return;
    }
    const { key } = readTarget();
    if (key !== target) {
      cancel();
      adopted.clear();
      target = key;
      changed = !!lastValid && lastValid !== key;
      if (changed) {
        rollback();
        publish(idle(policy));
      }
      if (key) lastValid = key;
    }
    if (!lookup) search();
    else lookup.debounce?.();
  }

  function adoptCandidate(candidate: ModelMetadataCandidate) {
    cancel();
    adopted.clear();
    const { key } = readTarget();
    if (key) {
      target = key;
      lastValid = key;
      lookup = {};
    }
    apply(suggestionFromCandidate(candidate), "manual");
  }

  function reset() {
    cancel();
    target = "";
    lastValid = "";
    changed = false;
    edited.clear();
    adopted.clear();
    baseline.clear();
    publish(idle(policy ?? defaultModelAutofillPolicy));
  }

  return { subscribe, sync, cancel, reset, adoptCandidate, refreshAutofill: () => search(true) };
}

function initialValues(modelId: number, row?: ModelWithProvider): ModelProviderFormValues {
  const extra = row?.ExtraBody;
  return {
    model_id: row?.ModelID ?? modelId,
    provider_id: row?.ProviderID ?? 0,
    provider_name: row?.ProviderModel ?? "",
    tool_call: row?.ToolCall ?? false,
    tier_policy: row?.TierPolicy || "client",
    fast_fallback: row?.TierPolicy !== "standard" && !!row?.FastFallback,
    structured_output: row?.StructuredOutput ?? false,
    image: row?.Image ?? false,
    with_header: row?.WithHeader ?? false,
    backup: row?.Backup ?? false,
    weight: row?.Weight ?? 1,
    customer_headers: Object.entries(row?.CustomerHeaders ?? {}).map(([key, value]) => ({ key, value })),
    extra_body: extra && Object.keys(extra).length ? JSON.stringify(extra, null, 2) : "",
    input_price: row?.InputPrice ?? 0,
    cache_read_price: row?.CacheReadPrice ?? 0,
    output_price: row?.OutputPrice ?? 0,
    currency: (row?.Currency || "CNY") as ModelProviderFormValues["currency"],
  };
}

export const useModelProviderForm = ({
  selectedModelId,
  models,
  providers = [],
  providerModelsMap,
  loadProviderModels,
  onSaved,
}: UseModelProviderFormParams) => {
  const { t } = useTranslation("models");
  const schema = useMemo(() => createAssociationSchema(t), [t]);
  const defaultModelId = selectedModelId ?? models[0]?.ID ?? 0;
  const form = useForm<ModelProviderFormValues>({
    resolver: zodResolver(schema),
    defaultValues: initialValues(defaultModelId),
  });
  const { fields: headerFields, append: appendHeader, remove: removeHeader } = useFieldArray({
    control: form.control,
    name: "customer_headers",
  });
  const selectedProviderId = form.watch("provider_id");
  const providerName = form.watch("provider_name");
  const [showProviderModels, setShowProviderModels] = useState(false);
  const [peakTerms, setPeakTerms] = useState<PeakTermsForm | null>(null);
  const [peakSubmitAttempt, setPeakSubmitAttempt] = useState(0);
  const [autofill, publish] = useState(() => idle(defaultModelAutofillPolicy));

  const [dialog, renderDialog] = useState<{
    open: boolean;
    saving: boolean;
    editingAssociation: ModelWithProvider | null;
  }>({ open: false, saving: false, editingAssociation: null });
  const session = useRef(dialog);
  const [fill] = useState(() => createAutofill(form, publish, () => session.current.open));
  const { open, editingAssociation } = dialog;

  const transition = useCallback((next: typeof dialog) => {
    session.current = next;
    if (!next.open) fill.cancel();
    renderDialog(next);
  }, [fill]);

  const setOpen = useCallback((next: boolean) => {
    transition({ ...session.current, open: next, saving: false });
  }, [transition]);

  useEffect(() => {
    setOpen(false);
    return () => {
      session.current = { ...session.current, open: false };
      fill.cancel();
    };
  }, [selectedModelId, fill, setOpen]);

  useEffect(() => {
    if (open && selectedProviderId > 0) void loadProviderModels(selectedProviderId);
    setShowProviderModels(false);
  }, [open, selectedProviderId, loadProviderModels]);

  useEffect(() => fill.subscribe(), [fill]);
  useEffect(() => fill.sync(), [fill, open, selectedProviderId, providerName]);

  function openDialog(modelId = defaultModelId, row?: ModelWithProvider) {
    form.reset(initialValues(modelId, row));
    setPeakTerms(row?.Peak ? termsToForm(row.Peak) : null);
    setPeakSubmitAttempt(0);
    fill.reset();
    transition({ open: true, saving: false, editingAssociation: row ?? null });
  }

  async function submit(values: ModelProviderFormValues, configure?: (scope: Scope) => void) {
    if (peakTerms && validateTermsForm(peakTerms).length) {
      setPeakSubmitAttempt(n => n + 1);
      return;
    }
    if (!session.current.open || session.current.saving) return;
    const extraBody = parseExtraBody(values.extra_body);
    if (!extraBody) {
      form.setError("extra_body", {
        type: "validate",
        message: t("association_form.extra_body_invalid"),
      }, { shouldFocus: true });
      return;
    }
    const headers: Record<string, string> = {};
    for (const { key, value } of values.customer_headers ?? []) {
      const name = key.trim();
      if (name) headers[name] = value ?? "";
    }
    const target = providers.find(p => p.ID === values.provider_id);
    const subscription = target?.Type === CHATGPT_OAUTH_PROVIDER_TYPE;
    const leaving = editingAssociation && target && !subscription && providers.some(p =>
      p.ID === editingAssociation.ProviderID && p.Type === CHATGPT_OAUTH_PROVIDER_TYPE
    );
    const payload = {
      model_id: editingAssociation?.ModelID ?? values.model_id,
      provider_name: values.provider_name,
      provider_id: values.provider_id,
      ...(subscription && {
        tier_policy: values.tier_policy ?? "client",
        fast_fallback: values.tier_policy !== "standard" && !!values.fast_fallback,
      }),
      tool_call: values.tool_call,
      structured_output: values.structured_output,
      image: values.image,
      with_header: values.with_header,
      backup: values.backup ?? false,
      customer_headers: headers,
      extra_body: extraBody,
      weight: values.weight,
      input_price: values.input_price ?? 0,
      cache_read_price: values.cache_read_price ?? 0,
      output_price: values.output_price ?? 0,
      currency: values.currency ?? "CNY",
      peak: peakTerms ? termsFormToPayload(peakTerms) : null,
    };
    const submitted = { ...session.current, saving: true };
    transition(submitted);
    try {
      const saved = editingAssociation
        ? await updateModelProvider(editingAssociation.ID, leaving
          ? { ...payload, tier_policy: "", fast_fallback: false }
          : payload)
        : await createModelProvider(payload);
      onSaved(payload.model_id, editingAssociation ? 0 : 1);
      if (session.current !== submitted) return;
      if (!editingAssociation) {
        configure?.({ kind: "association_ids", id: saved.ID, name: saved.ProviderModel });
      }
      toast.success(t(editingAssociation ? "toast.association_updated" : "toast.association_created"));
      setOpen(false);
    } catch (err) {
      if (session.current !== submitted) return;
      const message = err instanceof Error ? err.message : String(err);
      toast.error(t(editingAssociation ? "toast.association_update_failed" : "toast.association_create_failed", { message }));
    } finally {
      if (session.current === submitted) transition({ ...submitted, saving: false });
    }
  }

  function sortProviderModels(providerId: number, query: string): ProviderModel[] {
    const choices = providerModelsMap[providerId] ?? [];
    if (!query) return choices;
    const normalized = query.toLowerCase();
    const score = (id: string) => {
      const value = id.toLowerCase();
      if (value === normalized) return 1000;
      const match = value.startsWith(normalized) ? 700 : value.includes(normalized) ? 200 : 0;
      return match - Math.abs(value.length - normalized.length);
    };
    return [...choices].sort((a, b) => score(b.id) - score(a.id));
  }

  return {
    ...dialog,
    form,
    setOpen,
    showProviderModels,
    setShowProviderModels,
    headerFields,
    appendHeader,
    removeHeader,
    selectedProviderId,
    peakTerms,
    setPeakTerms,
    peakSubmitAttempt,
    autofill,
    refreshAutofill: fill.refreshAutofill,
    adoptCandidate: fill.adoptCandidate,
    openEditDialog: (row: ModelWithProvider) => openDialog(row.ModelID, row),
    openCreateDialog: (modelId?: number) => openDialog(modelId),
    submit,
    sortProviderModels,
  };
};
