import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Tooltip,
  TooltipProvider,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import Loading from "@/components/loading";
import type { ProviderModel } from "@/lib/api";

type ProviderModelsDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  providerId?: number;
  providerName?: string;
  modelsLoading: boolean;
  providerModels: ProviderModel[];
  onCopyModelName: (name: string) => Promise<void>;
};

export function ProviderModelsDialog({
  open,
  onOpenChange,
  providerId,
  providerName,
  modelsLoading,
  providerModels,
  onCopyModelName,
}: ProviderModelsDialogProps) {
  const { t } = useTranslation(['providers', 'common']);
  const [searchTerm, setSearchTerm] = useState("");

  useEffect(() => {
    if (open) {
      setSearchTerm("");
    }
  }, [open, providerId]);

  const filteredProviderModels = useMemo(() => {
    const normalized = searchTerm.trim().toLowerCase();
    if (!normalized) {
      return providerModels;
    }

    return providerModels.filter((model) =>
      model.id.toLowerCase().includes(normalized)
    );
  }, [providerModels, searchTerm]);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[90dvh] flex-col gap-3 overflow-y-auto sm:max-w-2xl">
        <DialogHeader className="shrink-0 pe-6">
          <DialogTitle className="[overflow-wrap:anywhere]">{t('models_dialog.title', { name: providerName })}</DialogTitle>
          <DialogDescription>
            {t('models_dialog.desc')}
          </DialogDescription>
        </DialogHeader>

        {!modelsLoading && providerModels.length > 0 && (
          <Input
            aria-label={t('models_dialog.search_placeholder')}
            placeholder={t('models_dialog.search_placeholder')}
            value={searchTerm}
            onChange={(e) => setSearchTerm(e.target.value)}
            className="shrink-0"
          />
        )}

        {modelsLoading ? (
          <Loading message={t('models_dialog.loading')} />
        ) : (
          <div className="min-h-18 max-h-96 overflow-y-auto">
            {filteredProviderModels.length === 0 ? (
              <div className="text-center text-muted-foreground py-6">
                {providerModels.length === 0 ? t('models_dialog.no_data') : t('models_dialog.no_match')}
              </div>
            ) : (
              <div className="space-y-1.5">
                {filteredProviderModels.map((model, index) => (
                  <div
                    key={index}
                    className="inset-surface flex items-center gap-3 rounded-md border p-1.5 ps-3"
                  >
                    <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                      <div className="font-medium">{model.id}</div>
                    </div>
                    <TooltipProvider>
                      <Tooltip>
                        <TooltipTrigger asChild>
                          <Button
                            variant="outline"
                            size="sm"
                            onClick={() => onCopyModelName(model.id)}
                            aria-label={`${t('common:actions.copy')} ${model.id}`}
                            className="size-(--control-sm) rounded-sm p-0"
                          >
                            <svg xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" strokeWidth="2" stroke="currentColor" aria-hidden="true" className="h-4 w-4"><path strokeLinecap="round" strokeLinejoin="round" d="M8 5H6a2 2 0 00-2 2v12a2 2 0 002 2h10a2 2 0 002-2v-1M8 5a2 2 0 002 2h2a2 2 0 002-2M8 5a2 2 0 012-2h2a2 2 0 012 2m0 0h2a2 2 0 012 2v3m2 4H10m0 0l3-3m-3 3l3 3"></path></svg>
                          </Button>
                        </TooltipTrigger>
                      </Tooltip>
                    </TooltipProvider>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}

        <DialogFooter className="shrink-0">
          <Button onClick={() => onOpenChange(false)}>{t('common:actions.close')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
