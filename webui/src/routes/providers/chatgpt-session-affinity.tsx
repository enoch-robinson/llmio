import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import {
  enableChatgptSessionAffinity,
  getChatgptSessionAffinity,
  type ChatgptSessionAffinity,
} from "./chatgpt-api";

function isDismissed(key: string) {
  try {
    return localStorage.getItem(key) === "1";
  } catch {
    return false;
  }
}

export function ChatgptSessionAffinitySuggestion({
  providerId, authorizedAt, disabled, saving, onSavingChange, refreshAccount,
}: {
  providerId: number;
  authorizedAt: string;
  disabled: boolean;
  saving: boolean;
  onSavingChange: (saving: boolean) => void;
  refreshAccount: (silent: boolean) => Promise<unknown>;
}) {
  const { t } = useTranslation(["providers", "common"]);
  const storageKey = `llmio:chatgpt:session-affinity:dismissed:${providerId}`;
  const [preview, setPreview] = useState<ChatgptSessionAffinity | "error" | null>();
  const submitting = useRef(false);
  const mounted = useRef(false);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useEffect(() => {
    if (saving || preview !== undefined || isDismissed(storageKey)) return;
    let current = true;
    async function load() {
      try {
        const data = await getChatgptSessionAffinity(authorizedAt);
        if (current) setPreview(data.count > 0 ? data : null);
      } catch {
        if (!current) return;
        setPreview("error");
        await refreshAccount(true);
      }
    }
    void load();
    return () => { current = false; };
  }, [authorizedAt, storageKey, saving, preview, refreshAccount]);

  function dismiss() {
    try {
      localStorage.setItem(storageKey, "1");
    } catch {
      toast.error(t("chatgpt.session_affinity.dismiss_failed"));
    }
    setPreview(null);
  }

  async function enable(revision: string) {
    if (disabled || submitting.current) return;
    submitting.current = true;
    onSavingChange(true);
    try {
      const { updated } = await enableChatgptSessionAffinity(authorizedAt, revision);
      if (!mounted.current) return;
      setPreview(null);
      toast.success(t("chatgpt.session_affinity.updated", { count: updated }));
    } catch {
      if (!mounted.current) return;
      toast.error(t("chatgpt.session_affinity.update_failed"));
      setPreview(undefined);
      await refreshAccount(true);
    } finally {
      submitting.current = false;
      onSavingChange(false);
    }
  }

  if (!preview) return null;
  if (preview === "error") {
    return (
      <div role="alert" className="flex flex-wrap items-center gap-1.5 text-sm">
        {t("chatgpt.session_affinity.load_failed")}
        <Button type="button" variant="ghost" size="sm" disabled={disabled} onClick={() => setPreview(undefined)}>
          {t("chatgpt.retry")}
        </Button>
      </div>
    );
  }

  const title = t("chatgpt.session_affinity.title");
  const scope = t("chatgpt.session_affinity.scope", { count: preview.count });
  return (
    <section className="space-y-3 border-t pt-3 text-sm">
      <h3 className="font-semibold">{title}</h3>
      <p>{scope}</p>
      <p className="text-xs leading-relaxed text-muted-foreground">{t("chatgpt.session_affinity.dismiss_hint")}</p>
      <div className="flex flex-wrap gap-3">
        <Button type="button" variant="outline" size="sm" disabled={disabled} onClick={dismiss}>
          {t("chatgpt.session_affinity.keep")}
        </Button>
        <AlertDialog>
          <AlertDialogTrigger asChild>
            <Button type="button" size="sm" disabled={disabled} aria-busy={saving}>
              {saving && <Spinner aria-hidden="true" />}{t("chatgpt.session_affinity.enable")}
            </Button>
          </AlertDialogTrigger>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>{title}</AlertDialogTitle>
              <AlertDialogDescription>{scope}</AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>{t("common:actions.cancel")}</AlertDialogCancel>
              <AlertDialogAction disabled={disabled} onClick={() => void enable(preview.revision)}>
                {t("chatgpt.session_affinity.confirm")}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </section>
  );
}
