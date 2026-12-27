import { useId, useRef, type FormEvent, type ReactNode } from "react";
import { X } from "lucide-react";
import { withPrivacyChoice } from "@/lib/privacy"
import { PrivacyAfterCreate } from "@/components/privacy-setup"
import { useTranslation } from "react-i18next";
import type { UseFormReturn } from "react-hook-form";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { Checkbox } from "@/components/ui/checkbox";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from "@/components/ui/form";
import { Label } from "@/components/ui/label";
import type { Provider, ProviderTemplate } from "@/lib/api";
import { CHATGPT_OAUTH_PROVIDER_TYPE } from "./chatgpt-api";
import type { ConfigDraft, ConfigFieldMap } from "./provider-form-utils";
import type { ProviderFormValues } from "./use-provider-form";

type ProviderFormDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCloseAutoFocus: (event: Event) => void;
  templateNotice: ReactNode;
  form: UseFormReturn<ProviderFormValues>;
  editingProvider: Provider | null;
  providerTemplates: ProviderTemplate[];
  configFields: ConfigFieldMap | null;
  onConfigChange: (draft: ConfigDraft) => void;
  onSubmit: (values: ProviderFormValues, configure: boolean) => Promise<void>;
  onManageChatgpt?: () => void;
};

export function ProviderFormDialog({
  open,
  onOpenChange,
  onCloseAutoFocus,
  templateNotice,
  form,
  editingProvider,
  providerTemplates,
  configFields,
  onConfigChange,
  onSubmit,
  onManageChatgpt,
}: ProviderFormDialogProps) {
  const { t } = useTranslation(['providers', 'common']);
  const configId = useId();
  const selectedType = form.watch("type");
  const chatgptSelected = selectedType === CHATGPT_OAUTH_PROVIDER_TYPE;
  const templateOptions = providerTemplates
    .map(template => template.type)
    .filter(type => !editingProvider || type !== CHATGPT_OAUTH_PROVIDER_TYPE || type === editingProvider.Type);
  const missingType = selectedType && !templateOptions.includes(selectedType);
  if (missingType) templateOptions.push(selectedType);
  const saving = form.formState.isSubmitting;
  const submitLabel = editingProvider ? t('common:actions.update') : t('common:actions.create');
  const submitLock = useRef(false);
  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!open || chatgptSelected || submitLock.current) return;

    submitLock.current = true;
    try {
      await form.handleSubmit(withPrivacyChoice(onSubmit))(event);
    } finally {
      submitLock.current = false;
    }
  };

  const handleOpenChange = (next: boolean) => {
    if (!submitLock.current) onOpenChange(next);
  };

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent
        onCloseAutoFocus={onCloseAutoFocus}
        showCloseButton={false}
        className="max-h-[90dvh] overflow-y-auto"
      >
        <DialogHeader className="pe-6">
          <DialogTitle>
            {editingProvider ? t('form.edit_title') : t('form.add_title')}
          </DialogTitle>
          <DialogDescription>
            {editingProvider ? t('form.edit_desc') : t('form.add_desc')}
          </DialogDescription>
        </DialogHeader>

        <Form {...form}>
          <form onSubmit={handleSubmit} aria-busy={saving} className="space-y-4 min-w-0">
            <fieldset disabled={saving} className="space-y-4 min-w-0">
              {!chatgptSelected ? (
                <FormField
                  control={form.control}
                  name="name"
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel>{t('form.name_label')}</FormLabel>
                      <FormControl>
                        <Input {...field} />
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />
              ) : null}

              <FormField
                control={form.control}
                name="type"
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('form.type_label')}</FormLabel>
                    <FormControl>
                      <RadioGroup
                        disabled={saving}
                        value={field.value}
                        onValueChange={field.onChange}
                        className="flex flex-wrap gap-2"
                      >
                        {templateOptions.map(type => {
                          const radioId = `provider-type-${type}`;
                          const selected = field.value === type;
                          return (
                            <label
                              key={type}
                              htmlFor={radioId}
                              className={`flex cursor-pointer items-center gap-2 rounded-md border border-border px-3 py-2 text-sm has-[:focus-visible]:ring-[3px] has-[:focus-visible]:ring-ring/50 ${selected ? "bg-primary/10" : ""}`}
                            >
                              <RadioGroupItem
                                id={radioId}
                                value={type}
                                className="sr-only"
                              />
                              <Checkbox
                                checked={selected}
                                aria-hidden="true"
                                tabIndex={-1}
                                className="pointer-events-none"
                              />
                              <span className="select-none">
                                {type === CHATGPT_OAUTH_PROVIDER_TYPE ? t('chatgpt.type_label') : type}
                              </span>
                            </label>
                          );
                        })}
                      </RadioGroup>
                    </FormControl>
                    {templateNotice}
                    {!templateNotice && missingType && (
                      <p className="text-xs text-muted-foreground">
                        {t('form.type_not_in_template', { type: selectedType })}
                      </p>
                    )}
                    <FormMessage />
                  </FormItem>
                )}
              />

              {!chatgptSelected && (
                <>
                  <FormField
                    control={form.control}
                    name="config"
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('form.config_label')}</FormLabel>
                        {configFields ? (
                          Object.keys(configFields).length === 0 ? (
                            <p className="text-sm text-muted-foreground">
                              {t('form.no_config')}
                            </p>
                          ) : (
                            <div className="space-y-3">
                              {Object.entries(configFields).map(([key, value], index) => (
                                <div key={key} className="space-y-1">
                                  <Label
                                    htmlFor={`${configId}-${index}`}
                                    className="text-xs font-medium text-muted-foreground"
                                  >
                                    {key}
                                  </Label>
                                  <Input
                                    id={`${configId}-${index}`}
                                    value={value}
                                    onChange={(event) =>
                                      onConfigChange({ ...configFields, [key]: event.target.value })
                                    }
                                    placeholder={t('form.config_key_placeholder', { key })}
                                  />
                                </div>
                              ))}
                            </div>
                          )
                        ) : (
                          <FormControl>
                            <Textarea
                              {...field}
                              onChange={(event) => onConfigChange(event.target.value)}
                              className="resize-none whitespace-pre overflow-x-auto"
                            />
                          </FormControl>
                        )}
                        <FormMessage />
                      </FormItem>
                    )}
                  />

                  <FormField
                    control={form.control}
                    name="proxy"
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('form.proxy_label')}</FormLabel>
                        <FormControl>
                          <Input {...field} placeholder={t('form.proxy_placeholder')} />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />

                  <FormField
                    control={form.control}
                    name="error_matcher"
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('form.error_matcher_label')}</FormLabel>
                        <FormControl>
                          <Textarea
                            {...field}
                            placeholder={t('form.error_matcher_placeholder')}
                            className="resize-y min-h-[88px]"
                          />
                        </FormControl>
                        <p className="text-xs text-muted-foreground">
                          {t('form.error_matcher_hint')}
                        </p>
                        <FormMessage />
                      </FormItem>
                    )}
                  />

                  <FormField
                    control={form.control}
                    name="console"
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('form.console_label')}</FormLabel>
                        <FormControl>
                          <Input {...field} placeholder={t('form.console_placeholder')} />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />

                  {!editingProvider && <PrivacyAfterCreate />}
                </>
              )}
            </fieldset>
            <DialogFooter>
              <Button type="button" variant="outline" disabled={saving} onClick={() => handleOpenChange(false)}>
                {t('common:actions.cancel')}
              </Button>
              {chatgptSelected ? (
                <Button
                  type="button"
                  disabled={saving}
                  onClick={() => {
                    onOpenChange(false);
                    onManageChatgpt?.();
                  }}
                >
                  {t('chatgpt.provider.manage')}
                </Button>
              ) : (
                <Button type="submit" disabled={saving}>
                  {saving ? t('common:actions.saving') : submitLabel}
                </Button>
              )}
            </DialogFooter>
          </form>
        </Form>
        <DialogClose asChild>
          <Button
            variant="ghost"
            size="icon-sm"
            disabled={saving}
            className="absolute end-3 top-3"
            aria-label={t('common:actions.close')}
          >
            <X aria-hidden="true" />
          </Button>
        </DialogClose>
      </DialogContent>
    </Dialog>
  );
}
