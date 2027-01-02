import { CHATGPT_OAUTH_PROVIDER_TYPE } from "../providers/chatgpt-api";
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Input } from "@/components/ui/input";
import { Checkbox } from "@/components/ui/checkbox";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Spinner } from "@/components/ui/spinner";
import { Switch } from "@/components/ui/switch";
import { ChevronDown, RefreshCw } from "lucide-react";
import { toast } from "sonner";
import { getProviderModels, type ProviderModel } from "@/lib/api";
import { useResource } from "@/lib/use-resource";
import type { useModelProviderForm } from "./use-model-provider-form";
import { ModelAutofillPanel } from "./model-autofill-panel";
import { PeakTermsEditor } from "./peak-terms-editor";

function useProviderModels(id: number, name?: string) {
  const { t } = useTranslation("models");
  const cache = useRef(new Map<number, ProviderModel[]>());
  const load = useMemo(() => id > 0 ? {
    async withSignal(signal: AbortSignal) {
      const models = cache.current.get(id) ?? await getProviderModels(id);
      if (!signal.aborted) cache.current.set(id, models);
      return models;
    },
  } : undefined, [id]);
  const report = useCallback((error: unknown) => {
    const message = error instanceof Error ? error.message : String(error);
    toast.warning(t("toast.provider_models_failed", { name: name ?? id, message }));
  }, [id, name, t]);
  const { data = [], loading, retry } = useResource(load, { report });

  function refresh() {
    cache.current.delete(id);
    retry();
  }

  return { data, loading, refresh };
}

function sortProviderModels(choices: ProviderModel[], query: string) {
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

const PRICE_PRECISION = 1_000_000;

function parsePrice(raw: string) {
  const parsed = Number(raw);
  if (!Number.isFinite(parsed)) return null;
  const rounded = Math.round(parsed * PRICE_PRECISION) / PRICE_PRECISION;
  return rounded === 0 ? 0 : rounded;
}

function formatPrice(value: number): string {
  return value === 0 ? "" : String(value);
}

export function PriceInput({ value, onChange, onBlur, name }: {
  value: number;
  onChange: (val: number) => void;
  onBlur?: () => void;
  name?: string;
}) {
  const [display, setDisplay] = useState(() => formatPrice(value));
  const pending = useRef<number | null>(null);


  // 外部值（自动预填 / 重置 / 手动采用）变化时同步显示。自己刚 emit 出去的值
  // 不算外部变化，以免把用户正在输入的 "1." 立刻改写成规范化数字；外部覆盖
  // 则无条件同步（包括聚焦期间），否则界面显示旧值、提交却是新值。
  useEffect(() => {
    if (value === pending.current) return;
    setDisplay(formatPrice(value));
    pending.current = null;
  }, [value]);

  return (
    <Input
      type="number"
      step="any"
      name={name}
      onInvalid={(e) => e.preventDefault()}
      value={display}
      onFocus={() => { pending.current = null; }}
      onChange={(e) => {
        const raw = e.target.value;
        setDisplay(raw);
        const next = parsePrice(raw);
        pending.current = next;
        if (next !== null) onChange(next);
      }}
      onBlur={() => {
        setDisplay(formatPrice(pending.current ?? value));
        pending.current = null;
        onBlur?.();
      }}
    />
  );
}

export function ModelProviderFormDialog({ editor }: { editor: ReturnType<typeof useModelProviderForm> }) {
  const {
    open, saving, close, form, editing, submit,
    headerFields, duplicateHeaders, appendHeader, removeHeader,
    models, providers, selectedProviderId, providerName,
    peakTerms, setPeakTerms, peakSubmitAttempt,
    autofill, refreshAutofill, adoptCandidate,
  } = editor;
  const { t } = useTranslation(['models', 'common']);
  const returnFocus = useDialogReturnFocus();
  const provider = providers.find(p => p.ID === selectedProviderId);
  const choices = useProviderModels(open ? selectedProviderId : 0, provider?.Name);
  const [showProviderModels, setShowProviderModels] = useState(false);
  const [activeModel, setActiveModel] = useState(-1);
  const listId = `provider-models-${useId().replace(/:/g, '')}`;
  const optionId = useCallback((index: number) => `${listId}-option-${index}`, [listId]);
  useEffect(() => setShowProviderModels(false), [open, selectedProviderId, saving]);
  const listOpen = showProviderModels && choices.data.length > 0;
  useEffect(() => {
    if (listOpen && activeModel >= 0) {
      document.getElementById(optionId(activeModel))?.scrollIntoView?.({ block: "nearest" });
    }
  }, [listOpen, activeModel, optionId]);

  function selectEntity(name: "model_id" | "provider_id") {
    const isModel = name === "model_id";
    const options = isModel ? models : providers;
    return (
      <FormField
        control={form.control}
        name={name}
        render={({ field }) => (
          <FormItem className="grid-cols-1 min-w-0">
            <FormLabel>{t(isModel ? "association_form.model_label" : "association_form.provider_label")}</FormLabel>
            <Select
              value={isModel || field.value ? String(field.value) : ""}
              disabled={isModel && !!editing}
              onValueChange={(value) => {
                field.onChange(parseInt(value));
                if (isModel) return;
                form.setValue("provider_name", "");
                form.setValue("tier_policy", "client");
                form.setValue("fast_fallback", false);
              }}
            >
              <FormControl>
                <SelectTrigger className="form-select w-full">
                  <SelectValue placeholder={t(isModel ? "association_form.model_placeholder" : "association_form.provider_placeholder")} />
                </SelectTrigger>
              </FormControl>
              <SelectContent>
                {options.map(({ ID, Name }) => (
                  <SelectItem key={ID} value={String(ID)}>{Name}</SelectItem>
                ))}
              </SelectContent>
            </Select>
            <FormMessage />
          </FormItem>
        )}
      />
    );
  }

  function checkbox(name: "tool_call" | "structured_output" | "image" | "with_header" | "backup") {
    const label = name === "image" ? "vision" : name;
    return (
      <FormField
        control={form.control}
        name={name}
        render={({ field }) => (
          <FormItem className="inset-surface flex items-start gap-3 rounded-md border p-3">
            <FormControl>
              <Checkbox checked={field.value ?? false} onCheckedChange={field.onChange} />
            </FormControl>
            <div className="space-y-1.5 leading-none">
              <FormLabel>{t(`association_form.${label}`)}</FormLabel>
              {name === "backup" && (
                <p className="text-xs text-muted-foreground">{t("association_form.backup_hint")}</p>
              )}
            </div>
          </FormItem>
        )}
      />
    );
  }

  return (
    <Dialog open={open} onOpenChange={next => { if (!next) close(); }}>
      <DialogContent {...returnFocus} onEscapeKeyDown={event => {
        if (listOpen) {
          event.preventDefault();
          setShowProviderModels(false);
          setActiveModel(-1);
        }
      }} className="flex max-h-[90dvh] flex-col overflow-y-auto" aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle>
            {editing ? t('association_form.edit_title') : t('association_form.add_title')}
          </DialogTitle>
        </DialogHeader>

        <Form {...form}>
          <form onSubmit={form.handleSubmit(submit)} className="flex min-h-0 flex-1 flex-col gap-3">
            <fieldset disabled={saving} className="contents">
              <div className="relative -m-(--space-micro) min-h-24 flex-1 space-y-3 overflow-y-auto p-(--space-micro)">
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  {selectEntity("model_id")}
                  {selectEntity("provider_id")}
                </div>

                <FormField
                  control={form.control}
                  name="provider_name"
                  render={({ field }) => {
                    const matches = showProviderModels ? sortProviderModels(choices.data, field.value) : [];
                    const active = activeModel >= 0 && activeModel < matches.length ? activeModel : -1;
                    const activeOption = active >= 0 ? optionId(active) : undefined;
                    const pick = (value: string) => {
                      field.onChange(value);
                      setShowProviderModels(false);
                      setActiveModel(-1);
                    };
                    return (
                      <FormItem className="grid-cols-1 gap-1.5">
                        <FormLabel>{t('association_form.provider_model_label')}</FormLabel>
                        <div className="relative">
                          <FormControl>
                            <Input
                              {...field}
                              role="combobox"
                              aria-expanded={listOpen}
                              aria-controls={listOpen ? listId : undefined}
                              aria-activedescendant={listOpen ? activeOption : undefined}
                              aria-autocomplete="list"
                              placeholder={t('association_form.provider_model_placeholder')}
                              onFocus={() => {
                                setShowProviderModels(true);
                                setActiveModel(-1);
                              }}
                              onBlur={() => {
                                field.onBlur();
                                setShowProviderModels(false);
                                setActiveModel(-1);
                              }}
                              onChange={(e) => {
                                field.onChange(e.target.value);
                                setShowProviderModels(true);
                                setActiveModel(-1);
                              }}
                              onKeyDown={(event) => {
                                if (event.nativeEvent.isComposing) return;
                                if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                                  if (!choices.data.length) return;
                                  event.preventDefault();
                                  setShowProviderModels(true);
                                  const next = event.key === "ArrowDown"
                                    ? (active + 1) % choices.data.length
                                    : (active <= 0 ? choices.data.length - 1 : active - 1);
                                  setActiveModel(next);
                                } else if (event.key === "Enter" && listOpen && active >= 0) {
                                  event.preventDefault();
                                  pick(matches[active].id);
                                }
                              }}
                            />
                          </FormControl>
                          {listOpen && (
                            <div
                              id={listId}
                              role="listbox"
                              aria-label={t('association_form.provider_model_label')}
                              className="inset-menu absolute z-10 mt-1.5 max-h-54 w-full overflow-y-auto rounded-md border bg-popover p-(--frame-pad) text-popover-foreground shadow-sm"
                            >
                              {matches.map((model, index) => (
                                <button
                                  key={model.id}
                                  id={optionId(index)}
                                  type="button"
                                  role="option"
                                  aria-selected={index === active}
                                  tabIndex={-1}
                                  className="inset-option block w-full rounded-(--inner-radius) px-3 py-1.5 text-start text-sm [overflow-wrap:anywhere] aria-selected:bg-accent aria-selected:text-accent-foreground hover:bg-accent hover:text-accent-foreground"
                                  onMouseDown={e => e.preventDefault()}
                                  onClick={() => pick(model.id)}
                                >
                                  {model.id}
                                </button>
                              ))}
                            </div>
                          )}
                        </div>
                        {selectedProviderId ? (
                          <div className="flex items-center justify-between text-xs text-muted-foreground">
                            <p>{t('association_form.provider_model_hint')}</p>
                            <Button
                              type="button"
                              variant="ghost"
                              size="sm"
                              aria-label={t('association_form.provider_model_refresh')}
                              title={t('association_form.provider_model_refresh')}
                              onClick={choices.refresh}
                              disabled={choices.loading}
                            >
                              {choices.loading ? (
                                <Spinner className="size-4" />
                              ) : (
                                <RefreshCw className="size-4" aria-hidden="true" />
                              )}
                            </Button>
                          </div>
                        ) : (
                          <p className="text-xs text-muted-foreground">{t('association_form.select_provider_first')}</p>
                        )}
                        <FormMessage />
                      </FormItem>
                    );
                  }}
                />
                <FormField
                  control={form.control}
                  name="weight"
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel>{t('association_form.weight')}</FormLabel>
                      <FormControl>
                        <Input
                          {...field}
                          type="number"
                          min="1"
                          onChange={(e) => field.onChange(parseInt(e.target.value) || 0)}
                        />
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />
                {provider?.Type === CHATGPT_OAUTH_PROVIDER_TYPE && (
                  <div className="space-y-3">
                    <FormField control={form.control} name="tier_policy" render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t("association_form.tier.label")}</FormLabel>
                        <Select value={field.value} onValueChange={value => {
                          field.onChange(value);
                          if (value === "standard") form.setValue("fast_fallback", false);
                        }}>
                          <FormControl><SelectTrigger className="w-full"><SelectValue /></SelectTrigger></FormControl>
                          <SelectContent>
                            {(["client", "standard", "prefer_fast", "fast"] as const).map(policy => (
                              <SelectItem key={policy} value={policy}>{t(`association_form.tier.${policy}`)}</SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                        <FormDescription>{t(`association_form.tier.${field.value ?? "client"}_hint`)}</FormDescription>
                      </FormItem>
                    )} />
                    {form.watch("tier_policy") !== "standard" && (
                      <FormField control={form.control} name="fast_fallback" render={({ field }) => (
                        <FormItem className="flex items-start gap-2">
                          <FormControl><Checkbox checked={field.value} onCheckedChange={field.onChange} /></FormControl>
                          <FormLabel className="leading-snug">{t("association_form.tier.fallback")}</FormLabel>
                        </FormItem>
                      )} />
                    )}
                    <Collapsible className="rounded-lg border">
                      <CollapsibleTrigger className="group flex w-full items-center gap-2 rounded-lg p-3 text-sm font-medium hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring">
                        <ChevronDown aria-hidden="true" className="size-4 text-muted-foreground group-data-[state=open]:rotate-180" />
                        {t("association_form.advanced")}
                      </CollapsibleTrigger>
                      <CollapsibleContent className="border-t p-3">
                        <FormField control={form.control} name="cache_session_policy" render={({ field }) => (
                          <FormItem>
                            <div className="flex items-center justify-between gap-3">
                              <FormLabel>{t("association_form.cache_session.label")}</FormLabel>
                              <FormControl>
                                <Switch
                                  checked={field.value === "affinity"}
                                  onCheckedChange={checked => field.onChange(checked ? "affinity" : "passthrough")}
                                />
                              </FormControl>
                            </div>
                            <FormDescription className="text-xs">{t("association_form.cache_session.hint")}</FormDescription>
                          </FormItem>
                        )} />
                      </CollapsibleContent>
                    </Collapsible>
                  </div>
                )}
                <FormLabel>{t('association_form.capabilities')}</FormLabel>
                {checkbox("tool_call")}
                {checkbox("structured_output")}
                {checkbox("image")}

                <ModelAutofillPanel
                  state={autofill}
                  canRefresh={!!selectedProviderId && !!providerName?.trim()}
                  onRefresh={refreshAutofill}
                  onAdopt={adoptCandidate}
                />

                <FormLabel>{t('association_form.params')}</FormLabel>
                {checkbox("with_header")}
                {checkbox("backup")}

                <fieldset className="min-w-0 space-y-1.5">
                  <legend className="w-full">
                    <span className="flex items-center justify-between text-sm font-medium">
                      {t('association_form.custom_headers')}
                      <Button type="button" variant="outline" size="sm" onClick={() => appendHeader({ key: "", value: "" })}>
                        {t('association_form.add_header')}
                      </Button>
                    </span>
                  </legend>
                  {headerFields.map((header, index) => {
                    const first = duplicateHeaders.get(index);
                    const errorMsg = first === undefined
                      ? form.formState.errors.customer_headers?.[index]?.key?.message
                      : t('validation.header_duplicate', { row: first });
                    return (
                      <div key={header.id} className="space-y-1.5">
                        <div className="flex gap-1.5 items-center">
                          <Input
                            {...form.register(`customer_headers.${index}.key`)}
                            placeholder={t('association_form.header_key_placeholder')}
                            aria-label={t('association_form.header_key_placeholder')}
                            aria-invalid={!!errorMsg}
                            aria-describedby={errorMsg ? header.id : undefined}
                          />
                          <Input
                            {...form.register(`customer_headers.${index}.value`)}
                            placeholder={t('association_form.header_value_placeholder')}
                            aria-label={t('association_form.header_value_placeholder')}
                          />
                          <Button type="button" size="sm" variant="destructive" onClick={() => removeHeader(index)}>
                            {t('association_form.remove_header')}
                          </Button>
                        </div>
                        {errorMsg && <p id={header.id} className="text-sm text-destructive">{errorMsg}</p>}
                      </div>
                    );
                  })}
                  <p className="text-sm text-muted-foreground">
                    {t('association_form.header_priority')}
                  </p>
              </fieldset>

              <FormField
                control={form.control}
                name="extra_body"
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('association_form.extra_body')}</FormLabel>
                    <FormControl>
                      <textarea
                        {...field}
                        className="inset-surface flex min-h-21 w-full rounded-md border border-input bg-background px-3 py-1.5 text-sm ring-offset-background placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 disabled:cursor-not-allowed disabled:opacity-50"
                        placeholder={t('association_form.extra_body_placeholder')}
                        rows={3}
                      />
                    </FormControl>
                    <FormDescription className="text-xs">
                      {t('association_form.extra_body_hint')}
                    </FormDescription>
                    <FormMessage />
                  </FormItem>
                )}
              />

              <div className="space-y-3">
                <div>
                  <p className="text-sm font-medium">{t('association_form.billing_section')}</p>
                  <p className="text-xs text-muted-foreground">{t('association_form.billing_desc')}</p>
                </div>
                <FormField
                  control={form.control}
                  name="currency"
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel>{t('association_form.currency')}</FormLabel>
                      <Select value={field.value} onValueChange={field.onChange}>
                        <FormControl>
                          <SelectTrigger className="form-select w-full">
                            <SelectValue />
                          </SelectTrigger>
                        </FormControl>
                        <SelectContent>
                          <SelectItem value="CNY">CNY (¥)</SelectItem>
                          <SelectItem value="USD">USD ($)</SelectItem>
                        </SelectContent>
                      </Select>
                      <FormMessage />
                    </FormItem>
                  )}
                />
                {(["input_price", "cache_read_price", "output_price"] as const).map(name => (
                  <FormField
                    key={name}
                    control={form.control}
                    name={name}
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t(`association_form.${name}`)}</FormLabel>
                        <FormControl>
                          <PriceInput
                            name={field.name}
                            value={field.value ?? 0}
                            onChange={field.onChange}
                            onBlur={field.onBlur}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                ))}
              </div>

              <PeakTermsEditor
                value={peakTerms}
                onChange={setPeakTerms}
                submitAttempt={peakSubmitAttempt}
              />
              </div>
            </fieldset>

            <DialogFooter>
              <Button type="button" variant="outline" onClick={close}>
                {t('association_form.cancel')}
              </Button>
              <Button type="submit" disabled={saving}>
                {saving ? t('model_form.saving') : editing ? t('common:actions.update') : t('common:actions.create')}
              </Button>
            </DialogFooter>
          </form>
        </Form>
      </DialogContent>
    </Dialog>
  );
}
