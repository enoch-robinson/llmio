import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { zodResolver } from "@hookform/resolvers/zod";
import { useForm } from "react-hook-form";
import { z } from "zod";
import { toast } from "sonner";
import { AlertTriangle } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Form, FormControl, FormField, FormItem, FormLabel } from "@/components/ui/form";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { HelpPopover } from "@/components/help-popover";
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { configAPI, defaultModelAutofillPolicy } from "@/lib/api";
import type { ModelAutofillPolicy } from "@/lib/api";

/**
 * 「模型能力与价格自动填写」设置行。
 *
 * 自带取数，与峰谷日历、数据库压缩一样：并进配置页那次 Promise.all 的话，
 * 它读失败会把整页说成"读取现有配置失败"，而另外几项其实好着。
 *
 * 读失败时不摆默认策略（默认是"已启用"），也不允许编辑——否则保存会把
 * 未知的已存配置整份覆盖成默认值。
 */

const CONFIG_KEY = "model_autofill_policy";

const schema = z.object({
  enabled: z.boolean(),
  overwrite: z.boolean(),
  allow_deprecated: z.boolean(),
  /** 逗号分隔；留空即用默认。做成文本而不是列表，是因为这里几乎不用改 */
  sources: z.string(),
});

type FormValues = z.infer<typeof schema>;

const toForm = (policy: ModelAutofillPolicy): FormValues => ({
  enabled: policy.enabled,
  overwrite: policy.overwrite,
  allow_deprecated: policy.allow_deprecated,
  sources: (policy.sources ?? []).join(", "),
});

const parseSources = (value: string): string[] => {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const name of value.split(/[,，]/)) {
    const trimmed = name.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    result.push(trimmed);
  }
  return result;
};

const unsupportedSources = (sources: string[]): string[] =>
  sources.filter((name) => !defaultModelAutofillPolicy.sources.includes(name));

const sameSources = (left: string[], right: string[]): boolean =>
  left.length === right.length && left.every((name, index) => name === right[index]);

const toPolicy = (values: FormValues): ModelAutofillPolicy => ({
  enabled: values.enabled,
  overwrite: values.overwrite,
  allow_deprecated: values.allow_deprecated,
  sources: parseSources(values.sources),
});

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

export function ModelAutofillCard() {
  const { t } = useTranslation(["config", "common"]);
  const [policy, setPolicy] = useState<ModelAutofillPolicy>(defaultModelAutofillPolicy);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [open, setOpen] = useState(false);
  const dialogFocus = useDialogReturnFocus();
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [baselineSources, setBaselineSources] = useState(
    () => toForm(defaultModelAutofillPolicy).sources
  );

  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: toForm(defaultModelAutofillPolicy),
  });
  const enabled = form.watch("enabled");

  const load = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const response = await configAPI.getConfig(CONFIG_KEY);
      if (!response.value) {
        // 这一行是新装时还没有：默认策略就是"开"，不是"没配过"。
        setPolicy(defaultModelAutofillPolicy);
        return;
      }
      const parsed = JSON.parse(response.value) as Partial<ModelAutofillPolicy>;
      setPolicy({
        ...defaultModelAutofillPolicy,
        ...parsed,
        sources: parsed.sources?.length ? parsed.sources : defaultModelAutofillPolicy.sources,
      });
    } catch (error) {
      // 失败不能静默，更不能把默认值当成已保存的状态
      console.error("读取自动填写策略失败：", error);
      setLoadError(errorText(error));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const openDialog = () => {
    const nextForm = toForm(policy);
    setBaselineSources(nextForm.sources);
    form.reset(nextForm);
    setAdvancedOpen(false);
    setOpen(true);
  };

  const onSubmit = async (values: FormValues) => {
    // Disabling hides advanced fields. Do not submit or validate hidden drafts.
    const next = values.enabled ? toPolicy(values) : { ...policy, enabled: false };
    // 已有旧配置里的未知值若不改 sources 就不强迫迁移；用户实际改过才拦住。
    if (values.enabled && values.sources !== baselineSources && unsupportedSources(next.sources).length > 0) {
      setAdvancedOpen(true);
      return;
    }
    try {
      await configAPI.updateConfig(CONFIG_KEY, next);
      setPolicy(next);
      toast.success(t("toast.save_success"));
      setOpen(false);
    } catch (error) {
      console.error("保存自动填写策略失败：", error);
      toast.error(t("toast.save_failed"));
    }
  };

  const isRecommendedSources =
    policy.sources.length === 0 || sameSources(policy.sources, defaultModelAutofillPolicy.sources);
  const sourcesSummary = isRecommendedSources
    ? t("model_autofill.sources_recommended_short")
    : t("model_autofill.sources_short", { sources: policy.sources.join(" → ") });
  const summary = policy.enabled
    ? [
        t("model_autofill.enabled_on"),
        policy.overwrite ? t("model_autofill.overwrite_on") : t("model_autofill.overwrite_off"),
        sourcesSummary,
      ].join(" · ")
    : t("model_autofill.enabled_off");

  return (
    <div className="flex flex-col gap-3 p-(--card-inset) sm:flex-row sm:items-center sm:justify-between">
      <div className="min-w-0 flex-1 space-y-1.5">
        <div className="flex flex-wrap items-center gap-1">
          <h3 className="text-sm font-medium">{t("model_autofill.title")}</h3>
          <HelpPopover label={t("model_autofill.help_label")}>
            <p>{t("model_autofill.help")}</p>
          </HelpPopover>
        </div>

        {loading ? (
          <div role="status" aria-busy="true" className="space-y-1.5">
            <span className="sr-only">{t("common:loading")}</span>
            <Skeleton className="h-4 w-56 max-w-full" />
          </div>
        ) : loadError ? (
          <div className="inset-surface flex flex-wrap items-start gap-1.5 rounded-md border border-status-warning/40 bg-status-warning/5 px-3 py-1.5">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-status-warning-ink"
              aria-hidden="true"
            />
            <p role="alert" className="reading min-w-0 flex-1 break-all text-xs text-status-warning-ink">
              {t("model_autofill.load_failed", { message: loadError })}
            </p>
            <Button variant="outline" size="sm" onClick={() => void load()}>
              {t("retry")}
            </Button>
          </div>
        ) : (
          <p className="break-words text-xs text-muted-foreground">{summary}</p>
        )}
      </div>

      <div className="flex shrink-0 flex-wrap items-center gap-1.5 sm:justify-end">
        <Button size="sm" disabled={loading || !!loadError} onClick={openDialog}>
          {t("model_autofill.edit")}
        </Button>
      </div>

      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent {...dialogFocus} className="max-h-[90dvh] overflow-y-auto sm:max-w-xl">
          <DialogHeader>
            <DialogTitle>{t("model_autofill.edit_title")}</DialogTitle>
            <DialogDescription>{t("model_autofill.edit_desc")}</DialogDescription>
          </DialogHeader>

          <Form {...form}>
            <form onSubmit={form.handleSubmit(onSubmit)} className="space-y-3">
              <FormField
                control={form.control}
                name="enabled"
                render={({ field }) => (
                  <FormItem className="inset-surface flex flex-row items-center justify-between gap-3 rounded-md border p-3">
                    <div className="flex min-w-0 items-center gap-1">
                      <FormLabel>{t("model_autofill.enabled")}</FormLabel>
                      <HelpPopover
                        label={t("model_autofill.field_help_label", {
                          field: t("model_autofill.enabled"),
                        })}
                      >
                        <p>{t("model_autofill.enabled_help")}</p>
                      </HelpPopover>
                    </div>
                    <FormControl>
                      <Switch checked={field.value} onCheckedChange={field.onChange} />
                    </FormControl>
                  </FormItem>
                )}
              />

              {enabled ? (
                <>
                  <FormField
                    control={form.control}
                    name="overwrite"
                    render={({ field }) => (
                      <FormItem className="inset-surface flex flex-row items-center justify-between gap-3 rounded-md border p-3">
                        <div className="flex min-w-0 items-center gap-1">
                          <FormLabel>{t("model_autofill.overwrite")}</FormLabel>
                          <HelpPopover
                            label={t("model_autofill.field_help_label", {
                              field: t("model_autofill.overwrite"),
                            })}
                          >
                            <p>{t("model_autofill.overwrite_help")}</p>
                          </HelpPopover>
                        </div>
                        <FormControl>
                          <Switch checked={field.value} onCheckedChange={field.onChange} />
                        </FormControl>
                      </FormItem>
                    )}
                  />

                  <FormField
                    control={form.control}
                    name="allow_deprecated"
                    render={({ field }) => (
                      <FormItem className="inset-surface flex flex-row items-center justify-between gap-3 rounded-md border p-3">
                        <div className="flex min-w-0 items-center gap-1">
                          <FormLabel>{t("model_autofill.allow_deprecated")}</FormLabel>
                          <HelpPopover
                            label={t("model_autofill.field_help_label", {
                              field: t("model_autofill.allow_deprecated"),
                            })}
                          >
                            <p>{t("model_autofill.allow_deprecated_help")}</p>
                          </HelpPopover>
                        </div>
                        <FormControl>
                          <Switch checked={field.value} onCheckedChange={field.onChange} />
                        </FormControl>
                      </FormItem>
                    )}
                  />

                  <FormField
                    control={form.control}
                    name="sources"
                    render={({ field }) => {
                      const sources = parseSources(field.value);
                      const isRecommended =
                        sources.length === 0 ||
                        sameSources(sources, defaultModelAutofillPolicy.sources);
                      const unsupported = unsupportedSources(sources);
                      const showUnsupported =
                        field.value !== baselineSources && unsupported.length > 0;
                      return (
                        <div className="space-y-2">
                          <div className="flex items-center gap-1">
                            <Label>{t("model_autofill.sources")}</Label>
                            <HelpPopover
                              label={t("model_autofill.field_help_label", {
                                field: t("model_autofill.sources"),
                              })}
                            >
                              <p>{t("model_autofill.sources_recommended_help")}</p>
                              <p className="mt-2">{t("model_autofill.sources_help")}</p>
                            </HelpPopover>
                          </div>
                          <div className="inset-surface rounded-md border p-3">
                            <div className="flex flex-wrap items-start justify-between gap-3">
                              <div className="min-w-0 flex-1 space-y-1">
                                <p className="break-words text-sm font-medium">
                                  {isRecommended
                                    ? t("model_autofill.sources_recommended")
                                    : t("model_autofill.sources_custom")}
                                </p>
                                {!isRecommended ? (
                                  <p className="break-words text-xs text-muted-foreground">
                                    {t("model_autofill.sources_custom_summary", {
                                      sources: sources.join(" → "),
                                    })}
                                  </p>
                                ) : null}
                              </div>
                              {!isRecommended ? (
                                <Button
                                  type="button"
                                  variant="outline"
                                  size="sm"
                                  className="shrink-0"
                                  onClick={() =>
                                    field.onChange(defaultModelAutofillPolicy.sources.join(", "))
                                  }
                                >
                                  {t("model_autofill.sources_use_recommended")}
                                </Button>
                              ) : null}
                            </div>
                          </div>
                          {showUnsupported ? (
                            <p role="alert" className="break-words text-xs text-status-warning-ink">
                              {t("model_autofill.sources_unsupported", {
                                names: unsupported.join(", "),
                              })}
                            </p>
                          ) : null}
                          <Collapsible open={advancedOpen} onOpenChange={setAdvancedOpen}>
                            <CollapsibleTrigger asChild>
                              <Button
                                type="button"
                                variant="ghost"
                                size="sm"
                                className="justify-start px-0 text-xs"
                              >
                                {advancedOpen
                                  ? t("model_autofill.sources_advanced_hide")
                                  : t("model_autofill.sources_advanced_show")}
                              </Button>
                            </CollapsibleTrigger>
                            <CollapsibleContent className="space-y-3 pt-3">
                              <Label htmlFor="model-autofill-sources">
                                {t("model_autofill.sources_advanced_label")}
                              </Label>
                              <Input
                                id="model-autofill-sources"
                                aria-invalid={showUnsupported}
                                placeholder={defaultModelAutofillPolicy.sources.join(", ")}
                                {...field}
                              />
                            </CollapsibleContent>
                          </Collapsible>
                        </div>
                      );
                    }}
                  />
                </>
              ) : null}

              <DialogFooter>
                <Button type="button" variant="outline" onClick={() => setOpen(false)}>
                  {t("common:actions.cancel")}
                </Button>
                <Button type="submit">{t("common:actions.save")}</Button>
              </DialogFooter>
            </form>
          </Form>
        </DialogContent>
      </Dialog>
    </div>
  );
}
