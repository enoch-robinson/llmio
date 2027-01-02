import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Copy, Eye, EyeOff } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { getAuthKeysList } from "@/lib/api";
import { copyToClipboard } from "@/lib/utils";
import { setupChatgpt, type ChatgptSetupResponse, type ChatgptStatus } from "./chatgpt-api";

const defaults = { tool_call: true, image: false, structured_output: false };

const setupErrors = [
  ["Model conflicts with existing configuration", "setup.conflict"],
  ["Model route is not usable", "setup.route_unusable"],
  ["Model route is disabled", "setup.route_disabled"],
] as const;

type Props = {
  open: boolean;
  status: ChatgptStatus;
  onOpenChange: (open: boolean) => void;
};

export function ChatgptQuickSetupDialog({ open, status, onOpenChange }: Props) {
  // Unmount on close or account change so a late response cannot reveal an old key.
  return open ? <SetupContent key={status.authorized_at} status={status} onClose={() => onOpenChange(false)} /> : null;
}

function SetupContent({ status, onClose }: { status: ChatgptStatus; onClose: () => void }) {
  const { t } = useTranslation(["quickstart", "common"]);
  const models = status.models ?? [];
  const [selected, setSelected] = useState("");
  const upstream = models.find((item) => item.id === selected)?.id ?? models[0]?.id ?? "";
  const [confirmed, setConfirmed] = useState({ upstream, capabilities: defaults });
  const capabilities = confirmed.upstream === upstream ? confirmed.capabilities : defaults;
  const [alias, setAlias] = useState<string>();
  const model = (alias ?? upstream).trim();
  const [withFast, setWithFast] = useState(false);
  const [fastAlias, setFastAlias] = useState<string>();
  const fastName = fastAlias ?? `${model}-fast`;
  const fastModel = fastName.trim();
  const invalidFast = withFast && (!fastModel || fastModel === model);
  const [names, setNames] = useState<Set<string>>();
  const [device, setDevice] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<ChatgptSetupResponse>();

  useEffect(() => {
    let active = true;
    void getAuthKeysList().then((keys) => {
      if (!active) return;
      const existing = new Set(keys.map((key) => key.name));
      setNames(existing);
      let index = 1;
      const candidate = () => `ChatGPT-${String(index).padStart(2, "0")}`;
      while (existing.has(candidate())) index++;
      setDevice(candidate());
    }).catch(() => {
      // Names are labels, not credentials. Allow manual entry if suggestions fail.
      if (active) setNames(new Set());
    });
    return () => { active = false; };
  }, []);

  const duplicate = names?.has(device.trim());
  const canCreate = upstream && model && device.trim() && !invalidFast && !duplicate && !busy;
  async function create() {
    if (!canCreate) return;
    setBusy(true);
    setError("");
    try {
      setResult(await setupChatgpt({
        upstream, model, device: device.trim(), authorized_at: status.authorized_at,
        ...(capabilities !== defaults && { capabilities }),
        ...(withFast && { fast_model: fastModel }),
      }));
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      const feedback = setupErrors.find(([text]) => message.includes(text));
      setError(feedback ? t(feedback[1]) : t("setup.failed", { message }));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog open onOpenChange={next => { if (!next && !busy) onClose(); }}>
      <DialogContent showCloseButton={!busy} className="max-h-[90dvh] grid-cols-1 overflow-y-auto [overflow-wrap:anywhere]">
        <DialogHeader>
          <DialogTitle>{t(result ? "setup.success" : "setup.title")}</DialogTitle>
          <DialogDescription>{t(result ? "setup.protocols" : "setup.description")}</DialogDescription>
        </DialogHeader>
        {result ? (
          <>
            <ConnectionField label="Base URL" value={`${window.location.origin}/v1`} />
            <ConnectionField label="API Key" value={result.key} secret />
            <ConnectionField label={t("controls.model")} value={result.model} />
            {result.fast_model && <ConnectionField label={t("setup.fast_alias")} value={result.fast_model} />}
            <p className="text-sm text-muted-foreground">{t("setup.save")}</p>
            <DialogFooter>
              <Button asChild variant="outline"><a href="/models">{t("state.manage_models")}</a></Button>
              <Button asChild variant="outline"><a href="/auth-keys">{t("state.manage_keys")}</a></Button>
              <Button onClick={onClose}>{t("setup.done")}</Button>
            </DialogFooter>
          </>
        ) : (
          <>
            <div className="space-y-2">
              <Label htmlFor="setup-upstream">{t("setup.upstream")}</Label>
              <Select value={upstream} disabled={busy} onValueChange={(id) => {
                setSelected(id);
                setConfirmed({ upstream: id, capabilities: defaults });
                setError("");
              }}>
                <SelectTrigger id="setup-upstream" className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>
                  {models.map(({ id, name }) => <SelectItem key={id} value={id}>{name || id}</SelectItem>)}
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-2">
              <Label htmlFor="setup-model">{t("setup.alias")}</Label>
              <Input id="setup-model" value={alias ?? upstream} disabled={busy}
                onChange={(event) => { setAlias(event.target.value); setError(""); }} />
              <p className="text-xs text-muted-foreground">{t("setup.alias_hint")}</p>
            </div>
            <div className="space-y-2">
              <Label htmlFor="setup-fast">
                <Checkbox id="setup-fast" checked={withFast} disabled={busy}
                  onCheckedChange={checked => { setWithFast(checked === true); setError(""); }} />
                {t("setup.fast")}
              </Label>
              <p className="text-xs text-muted-foreground">{t("setup.fast_hint")}</p>
              {withFast && (
                <>
                  <Label htmlFor="setup-fast-name">{t("setup.fast_alias")}</Label>
                  <Input id="setup-fast-name" value={fastName} disabled={busy} aria-invalid={invalidFast}
                    onChange={event => { setFastAlias(event.target.value); setError(""); }} />
                  {invalidFast && <p role="alert" className="text-sm text-status-critical-ink">{t("setup.fast_invalid")}</p>}
                </>
              )}
            </div>
            <div className="space-y-2">
              <Label htmlFor="setup-key">{t("setup.name")}</Label>
              <Input id="setup-key" value={device} disabled={!names || busy}
                placeholder={!names ? t("state.loading_keys") : "ChatGPT-01"}
                onChange={(event) => { setDevice(event.target.value); setError(""); }} />
              {duplicate && <p role="alert" className="text-sm text-status-critical-ink">{t("setup.duplicate")}</p>}
            </div>
            <fieldset className="min-w-0 space-y-2" disabled={busy}>
              <legend className="text-sm font-medium">{t("setup.capabilities")}</legend>
              <div className="flex flex-wrap gap-3">
                {(["tool_call", "image", "structured_output"] as const).map((field) => (
                  <Label key={field} htmlFor={`setup-${field}`}>
                    <Checkbox id={`setup-${field}`} checked={capabilities[field]}
                      onCheckedChange={(checked) => setConfirmed({
                        upstream, capabilities: { ...capabilities, [field]: checked === true },
                      })} />
                    {t(`setup.${field}`)}
                  </Label>
                ))}
              </div>
              <p className="text-xs text-muted-foreground">{t("setup.capabilities_hint")}</p>
            </fieldset>
            <div className="space-y-1 rounded-md border bg-muted/20 p-3 text-sm">
              <p className="font-mono">{model || "—"} → {upstream}</p>
              {withFast && <p className="font-mono">{fastModel || "—"} → {upstream} (Fast)</p>}
              <p className="text-muted-foreground">{t(withFast ? "setup.fast_permission" : "setup.permission")}</p>
            </div>
            {error && <p role="alert" className="text-sm text-status-critical-ink">{error}</p>}
            <DialogFooter>
              <Button variant="outline" disabled={busy} onClick={onClose}>{t("common:actions.cancel")}</Button>
              <Button disabled={!canCreate} onClick={create}>{busy && <Spinner />}{t("setup.create")}</Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  );
}

function ConnectionField({ label, value, secret }: { label: string; value: string; secret?: boolean }) {
  const { t } = useTranslation(["quickstart", "common"]);
  const [visible, setVisible] = useState(false);
  async function copy() {
    try {
      await copyToClipboard(value);
      toast.success(t("toast.copy_success"));
    } catch {
      toast.error(t("toast.copy_failed"));
    }
  }
  return (
    <div className="space-y-1.5">
      <p className="text-sm font-medium">{label}</p>
      <div className="flex items-center rounded-md border bg-muted/20 px-2 py-1">
        <code className="min-w-0 flex-1 overflow-x-auto whitespace-nowrap text-sm">
          {secret && !visible ? "••••••••••••" : value}
        </code>
        {secret && (
          <Button variant="ghost" size="icon" aria-label={t(visible ? "setup.hide" : "setup.show")}
            onClick={() => setVisible(!visible)}>
            {visible ? <EyeOff /> : <Eye />}
          </Button>
        )}
        <Button variant="ghost" size="icon" aria-label={`${t("common:actions.copy")} ${label}`} onClick={copy}>
          <Copy />
        </Button>
      </div>
    </div>
  );
}
