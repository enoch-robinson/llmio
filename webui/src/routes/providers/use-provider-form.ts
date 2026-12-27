import type { Scope } from "@/lib/privacy";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { useEffect, useMemo, useRef, useState } from "react";
import { zodResolver } from "@hookform/resolvers/zod";
import { useForm } from "react-hook-form";
import { z } from "zod";
import { createProvider, updateProvider } from "@/lib/api";
import type { Provider, ProviderTemplate } from "@/lib/api";
import { toast } from "sonner";
import {
  initialConfig,
  serializeConfig,
  type ConfigDraft,
  type ConfigFieldMap,
} from "./provider-form-utils";

const providerFormSchema = (t: TFunction<"providers">) => z.object({
  name: z.string().min(1, t("form.name_required")),
  type: z.string().min(1, t("form.type_required")),
  config: z.string().min(1, t("form.config_required")),
  console: z.string(),
  proxy: z.string(),
  error_matcher: z.string(),
});

export type ProviderFormValues = z.infer<ReturnType<typeof providerFormSchema>>;

const defaultFormValues: ProviderFormValues = {
  name: "",
  type: "",
  config: "",
  console: "",
  proxy: "",
  error_matcher: "",
};

type UseProviderFormParams = {
  providerTemplates: ProviderTemplate[];
  refreshProviders: () => Promise<void> | void;
};

export const useProviderForm = ({
  providerTemplates,
  refreshProviders,
}: UseProviderFormParams) => {
  const { t } = useTranslation("providers");
  const [open, setOpen] = useState(false);
  const [editingProvider, setEditingProvider] = useState<Provider | null>(null);
  const [configFields, setConfigFields] = useState<ConfigFieldMap | null>(null);
  const drafts = useRef(new Map<string, ConfigDraft>());

  const resolver = useMemo(() => zodResolver(providerFormSchema(t)), [t]);
  const form = useForm<ProviderFormValues>({
    resolver,
    defaultValues: defaultFormValues,
  });

  const selectedProviderType = form.watch("type");

  useEffect(() => {
    if (!open) {
      drafts.current.clear();
      setConfigFields(null);
      return;
    }

    const template = providerTemplates.find(item => item.type === selectedProviderType);
    const original = editingProvider?.Type === selectedProviderType ? editingProvider.Config : undefined;
    const draft = drafts.current.get(selectedProviderType) ?? initialConfig(template, original);
    setConfigFields(typeof draft === "string" ? null : draft);
    form.setValue("config", serializeConfig(draft));
  }, [open, selectedProviderType, providerTemplates, editingProvider, form]);

  const handleConfigChange = (draft: ConfigDraft) => {
    drafts.current.set(selectedProviderType, draft);
    setConfigFields(typeof draft === "string" ? null : draft);
    form.setValue("config", serializeConfig(draft), {
      shouldDirty: true,
      shouldValidate: true,
    });
  };

  const openEditDialog = (provider: Provider) => {
    setEditingProvider(provider);
    form.reset({
      name: provider.Name,
      type: provider.Type,
      config: provider.Config,
      console: provider.Console || "",
      proxy: provider.Proxy || "",
      error_matcher: provider.ErrorMatcher || "",
    });
    setOpen(true);
  };

  const openCreateDialog = () => {
    if (!providerTemplates.length) return;

    setEditingProvider(null);
    form.reset({ ...defaultFormValues, type: providerTemplates[0].type });
    setOpen(true);
  };

  const submit = async (values: ProviderFormValues, configure?: (scope: Scope) => void) => {
    try {
      if (editingProvider) {
        await updateProvider(editingProvider.ID, values);
        toast.success(t("toast.update_success", { name: values.name }));
        setEditingProvider(null);
      } else {
        const created = await createProvider(values);
        configure?.({ kind: "provider_ids", id: created.ID, name: created.Name });
        toast.success(t("toast.create_success", { name: values.name }));
      }

      form.reset(defaultFormValues);
      setOpen(false);
      void refreshProviders();
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      toast.error(t(editingProvider ? "toast.update_failed" : "toast.create_failed", { message }));
    }
  };

  return {
    form,
    open,
    setOpen,
    editingProvider,
    configFields,
    openEditDialog,
    openCreateDialog,
    handleConfigChange,
    submit,
  };
};
