import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { SlidersHorizontal } from "lucide-react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import {
  Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Spinner } from "@/components/ui/spinner";
import { saveChatgptConcurrency, type ChatgptConcurrencySettings, type ChatgptStatus } from "./chatgpt-api";

const defaults: ChatgptConcurrencySettings = {
  concurrency: 0, fast_concurrency: 0, device_concurrency: 0, queue_size: 20, queue_seconds: 60,
};
const limits = ["concurrency", "fast_concurrency", "device_concurrency"] as const;
const queue = ["queue_size", "queue_seconds"] as const;
type Field = keyof ChatgptConcurrencySettings;

export function ChatgptConcurrencyDialog({ authorizedAt, settings, disabled, refreshAccount }: {
  authorizedAt: string;
  settings: ChatgptConcurrencySettings;
  disabled: boolean;
  refreshAccount: (silent?: boolean) => Promise<ChatgptStatus | null>;
}) {
  const { t } = useTranslation(["providers", "common"]);
  const id = useId();
  const [open, setOpen] = useState(false);
  const [base, setBase] = useState(settings);
  const [edits, setEdits] = useState<Partial<Record<Field, string>>>({});
  const [submitted, setSubmitted] = useState(false);
  const [failed, setFailed] = useState(false);
  const [saving, setSaving] = useState(false);
  const pending = useRef(false);
  const mounted = useRef(false);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  function reset(values: ChatgptConcurrencySettings) {
    setBase(values);
    setEdits({});
    setSubmitted(false);
    setFailed(false);
  }

  const queueEnabled = Number(edits.concurrency ?? base.concurrency) !== 0;
  function value(name: Field) {
    if (!queueEnabled && name.startsWith("queue_")) return String(base[name]);
    return edits[name] ?? (base[name] === 0 ? "" : String(base[name]));
  }

  const invalid = [...limits, ...queue].filter(name => {
    const raw = value(name);
    const minimum = name.startsWith("queue_") ? 1 : 0;
    if (raw === "") return minimum > 0;
    return !/^\d+$/.test(raw) || Number(raw) < minimum || Number(raw) > 1024;
  });

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (disabled || pending.current) return;
    setSubmitted(true);
    if (invalid.length) {
      event.currentTarget.querySelector<HTMLInputElement>(`[name="${invalid[0]}"]`)?.focus();
      return;
    }
    pending.current = true;
    setSaving(true);
    setFailed(false);
    try {
      await saveChatgptConcurrency(authorizedAt, {
        concurrency: Number(value("concurrency")),
        fast_concurrency: Number(value("fast_concurrency")),
        device_concurrency: Number(value("device_concurrency")),
        queue_size: Number(value("queue_size")),
        queue_seconds: Number(value("queue_seconds")),
      });
      if (!mounted.current) return;
      const current = await refreshAccount();
      if (!mounted.current) return;
      setOpen(false);
      if (current?.authorized_at === authorizedAt && current.connected) {
        toast.success(t("chatgpt.concurrency.saved"));
      }
    } catch {
      if (!mounted.current) return;
      setFailed(true);
      await refreshAccount(true);
    } finally {
      pending.current = false;
      setSaving(false);
    }
  }

  function field(name: Field) {
    const isQueue = name.startsWith("queue_");
    const inputId = `${id}-${name}`;
    const error = submitted && invalid.includes(name);
    return (
      <div key={name} className="min-w-0 space-y-1.5">
        <Label htmlFor={inputId} className="leading-snug">{t(`chatgpt.concurrency.${name}`)}</Label>
        <Input
          id={inputId} name={name} inputMode="numeric" autoComplete="off"
          value={value(name)} placeholder={isQueue ? undefined : t("chatgpt.concurrency.unlimited")}
          disabled={saving || (isQueue && !queueEnabled)} required={isQueue && queueEnabled}
          aria-invalid={error}
          aria-describedby={error ? `${inputId}-error` : `${id}-${isQueue ? "queue" : "limits"}`}
          onChange={event => {
            setEdits({ ...edits, [name]: event.target.value });
            setFailed(false);
          }}
        />
        {error && <p id={`${inputId}-error`} className="text-sm text-status-critical-ink">
          {t(isQueue ? "chatgpt.concurrency.invalid_queue" : "chatgpt.concurrency.invalid_limit")}
        </p>}
      </div>
    );
  }

  const title = t("chatgpt.concurrency.title");
  return (
    <Dialog open={open} onOpenChange={next => {
      if (pending.current) return;
      if (next) reset(settings);
      setOpen(next);
    }}>
      <DialogTrigger asChild>
        <Button type="button" size="sm" variant="outline" disabled={disabled} className="text-foreground">
          <SlidersHorizontal aria-hidden="true" />{title}
        </Button>
      </DialogTrigger>
      <DialogContent showCloseButton={false} className="max-h-[90dvh] grid-cols-1 overflow-y-auto">
        <DialogHeader className="text-left">
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{t("chatgpt.concurrency.description")}</DialogDescription>
        </DialogHeader>
        <form noValidate onSubmit={submit} className="space-y-(--space-inset)">
          <div className="space-y-3">
            <p id={`${id}-limits`} className="text-sm text-muted-foreground">{t("chatgpt.concurrency.limits")}</p>
            <div className="grid gap-3 sm:grid-cols-3">{limits.map(field)}</div>
          </div>
          <div className="space-y-3 border-t pt-3">
            <p id={`${id}-queue`} className="text-sm text-muted-foreground">{t("chatgpt.concurrency.queue")}</p>
            <div className="grid grid-cols-2 gap-3">{queue.map(field)}</div>
          </div>
          {failed && <p role="alert" className="text-sm text-status-critical-ink">{t("chatgpt.concurrency.failed")}</p>}
          <DialogFooter className="flex-row flex-wrap items-center">
            <Button type="button" variant="ghost" className="mr-auto" disabled={saving} onClick={() => reset(defaults)}>
              {t("chatgpt.concurrency.reset")}
            </Button>
            <DialogClose asChild>
              <Button type="button" variant="outline" disabled={saving}>{t("common:actions.cancel")}</Button>
            </DialogClose>
            <Button type="submit" disabled={saving || disabled} aria-busy={saving}>
              {saving && <Spinner aria-hidden="true" />}{t(saving ? "common:actions.saving" : "common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
