import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Copy, KeyRound } from "lucide-react";
import { toast } from "sonner";

import { OpenCodeConfigDialog } from "@/components/opencode-config-dialog";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { getOpenCodeModels, type OpenCodeModels } from "@/lib/api";
import { copyToClipboard } from "@/lib/utils";

import {
  setupChatgpt,
  type ChatgptSetupResponse,
  type ChatgptStatus,
} from "./chatgpt-api";

type Props = {
  open: boolean;
  status: ChatgptStatus;
  onOpenChange: (open: boolean) => void;
};

type OpenCodeState = {
  keyId: number;
  keyName: string;
  keyModels: string[];
  models: OpenCodeModels;
  error: string | null;
};

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

export function ChatgptQuickSetupDialog({ open, status, onOpenChange }: Props) {
  const { t } = useTranslation("providers");
  const models = useMemo(() => status.models ?? [], [status.models]);

  const [upstream, setUpstream] = useState("");
  const [model, setModel] = useState("personal-code");
  const [device, setDevice] = useState("opencode");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<ChatgptSetupResponse | null>(null);
  const [configBusy, setConfigBusy] = useState(false);
  const [openCode, setOpenCode] = useState<OpenCodeState | null>(null);

  const setupSeqRef = useRef(0);
  const configSeqRef = useRef(0);
  const modelsRef = useRef(models);
  modelsRef.current = models;

  const resetSetupState = useCallback(() => {
    setupSeqRef.current += 1;
    setResult(null);
    setError(null);
    setBusy(false);
    setConfigBusy(false);
  }, []);

  useEffect(() => {
    if (open) {
      setupSeqRef.current += 1;
      configSeqRef.current += 1;
      setModel("personal-code");
      setDevice("opencode");
      setUpstream(modelsRef.current[0]?.id ?? "");
      setResult(null);
      setError(null);
      setBusy(false);
      setConfigBusy(false);
    } else {
      setupSeqRef.current += 1;
      configSeqRef.current += 1;
      setResult(null);
      setError(null);
      setBusy(false);
      setConfigBusy(false);
    }
  }, [open]);

  useEffect(() => {
    if (!open) return;
    if (!models.some((item) => item.id === upstream)) {
      setUpstream(models[0]?.id ?? "");
    }
  }, [open, models, upstream]);

  useEffect(() => () => {
    setupSeqRef.current += 1;
    configSeqRef.current += 1;
  }, []);

  const loadConfigModels = useCallback(async (keyId: number, keyName: string, keyModels: string[]) => {
    const seq = ++configSeqRef.current;
    setConfigBusy(true);
    try {
      const nextModels = await getOpenCodeModels(keyId);
      if (seq !== configSeqRef.current) return;
      setOpenCode({ keyId, keyName, keyModels, models: nextModels, error: null });
      setupSeqRef.current += 1;
      setResult(null);
      onOpenChange(false);
    } catch (err) {
      if (seq !== configSeqRef.current) return;
      const message = errorMessage(err);
      setError(t("chatgpt.quick_setup.load_models_failed", { message }));
      toast.error(t("chatgpt.quick_setup.load_models_failed", { message }));
    } finally {
      if (seq === configSeqRef.current) setConfigBusy(false);
    }
  }, [onOpenChange, t]);

  const handleCreate = async () => {
    if (busy || configBusy || result) return;
    const nextUpstream = upstream.trim();
    const nextModel = model.trim();
    const nextDevice = device.trim();
    if (!nextUpstream || !nextModel || !nextDevice) {
      setError(t("chatgpt.quick_setup.required"));
      return;
    }

    const seq = ++setupSeqRef.current;
    setBusy(true);
    setError(null);
    setResult(null);
    try {
      const created = await setupChatgpt({
        upstream: nextUpstream,
        model: nextModel,
        device: nextDevice,
        authorized_at: status.authorized_at,
      });
      if (seq !== setupSeqRef.current) return;
      setResult(created);
      try {
        await copyToClipboard(created.key);
        if (seq === setupSeqRef.current) {
          toast.success(t("chatgpt.quick_setup.create_success"));
        }
      } catch {
        if (seq === setupSeqRef.current) {
          toast.error(t("chatgpt.toast.copy_failed"));
        }
      }
    } catch (err) {
      if (seq !== setupSeqRef.current) return;
      const message = errorMessage(err);
      setError(t("chatgpt.quick_setup.create_failed", { message }));
      toast.error(t("chatgpt.quick_setup.create_failed", { message }));
    } finally {
      if (seq === setupSeqRef.current) setBusy(false);
    }
  };

  const handleCopyKey = async () => {
    if (!result) return;
    try {
      await copyToClipboard(result.key);
      toast.success(t("chatgpt.toast.copy_success"));
    } catch {
      toast.error(t("chatgpt.toast.copy_failed"));
    }
  };

  const handleGenerateConfig = () => {
    if (!result || configBusy) return;
    void loadConfigModels(
      result.key_id,
      t("chatgpt.quick_setup.key_name", {
        model: result.model,
        device: result.device,
      }),
      [result.model]
    );
  };

  const retryConfigModels = useCallback(() => {
    if (!openCode) return;
    const seq = ++configSeqRef.current;
    setOpenCode((current) => current ? { ...current, error: null } : current);
    void getOpenCodeModels(openCode.keyId).then((nextModels) => {
      if (seq !== configSeqRef.current) return;
      setOpenCode((current) => current && current.keyId === openCode.keyId
        ? { ...current, models: nextModels, error: null }
        : current);
    }).catch((err) => {
      if (seq !== configSeqRef.current) return;
      const message = errorMessage(err);
      setOpenCode((current) => current && current.keyId === openCode.keyId
        ? { ...current, error: message }
        : current);
    });
  }, [openCode]);

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen) {
      resetSetupState();
      configSeqRef.current += 1;
    }
    onOpenChange(nextOpen);
  };

  return (
    <>
      <Dialog open={open} onOpenChange={handleOpenChange}>
        <DialogContent className="grid-cols-1 sm:max-w-lg [overflow-wrap:anywhere]">
          <DialogHeader>
            <DialogTitle>{t("chatgpt.quick_setup.title")}</DialogTitle>
            <DialogDescription>{t("chatgpt.quick_setup.description")}</DialogDescription>
          </DialogHeader>

          <div className="min-w-0 space-y-4">
            <div className="space-y-1">
              <Label htmlFor="chatgpt-setup-upstream">{t("chatgpt.quick_setup.upstream_label")}</Label>
              <Select value={upstream} onValueChange={setUpstream}>
                <SelectTrigger id="chatgpt-setup-upstream" className="w-full">
                  <SelectValue placeholder={t("chatgpt.quick_setup.upstream_placeholder")} />
                </SelectTrigger>
                <SelectContent>
                  {models.map((item) => (
                    <SelectItem key={item.id} value={item.id}>
                      {item.name || item.id}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-xs text-muted-foreground">{t("chatgpt.quick_setup.upstream_hint")}</p>
            </div>

            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1">
                <Label htmlFor="chatgpt-setup-model">{t("chatgpt.quick_setup.model_label")}</Label>
                <Input
                  id="chatgpt-setup-model"
                  value={model}
                  onChange={(event) => setModel(event.target.value)}
                  className="font-mono"
                />
                <p className="text-xs text-muted-foreground">{t("chatgpt.quick_setup.model_hint")}</p>
              </div>
              <div className="space-y-1">
                <Label htmlFor="chatgpt-setup-device">{t("chatgpt.quick_setup.device_label")}</Label>
                <Input
                  id="chatgpt-setup-device"
                  value={device}
                  onChange={(event) => setDevice(event.target.value)}
                  className="font-mono"
                />
                <p className="text-xs text-muted-foreground">{t("chatgpt.quick_setup.device_hint")}</p>
              </div>
            </div>

            {error ? (
              <p role="alert" className="text-sm text-status-critical-ink">{error}</p>
            ) : null}

            {result ? (
              <div className="space-y-2 rounded-md border bg-muted/20 p-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <p className="text-xs font-medium text-muted-foreground">
                    {t("chatgpt.quick_setup.key_label", { model: result.model, device: result.device })}
                  </p>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => void handleCopyKey()}
                  >
                    <Copy className="size-3.5" aria-hidden="true" />
                    {t("chatgpt.quick_setup.copy_key")}
                  </Button>
                </div>
                <code className="block break-all rounded bg-background px-2 py-1 font-mono text-xs">
                  {result.key}
                </code>
                <p className="text-xs text-muted-foreground">{t("chatgpt.quick_setup.key_clear_hint")}</p>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={configBusy || busy}
                  onClick={handleGenerateConfig}
                >
                  {configBusy ? (
                    <Spinner aria-label={t("chatgpt.quick_setup.loading_models")} />
                  ) : (
                    <KeyRound className="size-3.5" aria-hidden="true" />
                  )}
                  {configBusy
                    ? t("chatgpt.quick_setup.loading_models")
                    : t("chatgpt.quick_setup.generate_config")}
                </Button>
              </div>
            ) : null}
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => handleOpenChange(false)}>
              {t("chatgpt.quick_setup.close")}
            </Button>
            <Button
              type="button"
              disabled={
                busy || configBusy || result !== null ||
                !upstream || !model.trim() || !device.trim()
              }
              onClick={() => void handleCreate()}
            >
              {busy ? (
                <Spinner aria-label={t("chatgpt.quick_setup.creating")} />
              ) : (
                <Copy className="size-3.5" aria-hidden="true" />
              )}
              {busy ? t("chatgpt.quick_setup.creating") : t("chatgpt.quick_setup.create_and_copy")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {openCode ? (
        <OpenCodeConfigDialog
          key={openCode.keyId}
          open
          onOpenChange={(nextOpen) => {
            if (!nextOpen) {
              configSeqRef.current += 1;
              setOpenCode(null);
            }
          }}
          keyName={openCode.keyName}
          allowAll={false}
          keyModels={openCode.keyModels}
          availableModels={openCode.models}
          modelsError={openCode.error}
          onRetryModels={retryConfigModels}
        />
      ) : null}
    </>
  );
}
