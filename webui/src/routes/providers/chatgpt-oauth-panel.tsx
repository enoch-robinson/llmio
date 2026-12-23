import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Copy, ExternalLink, RefreshCw, RefreshCcw, Unlink } from "lucide-react";
import { toast } from "sonner";
import { Panel } from "@/components/panel";
import { StatusMark } from "@/components/status-mark";
import { ErrorState } from "@/components/state-views";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Spinner } from "@/components/ui/spinner";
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
import { copyToClipboard } from "@/lib/utils";
import {
  CHATGPT_USAGE_URL,
  cancelChatgptPairing,
  createChatgptPairing,
  disconnectChatgpt,
  getChatgptStatus,
  refreshChatgpt,
  syncChatgpt,
  type ChatgptStatus,
} from "./chatgpt-api";

const PAIR_POLL_MS = 2000;

type BusyAction = "pair" | "cancel" | "refresh" | "sync" | "disconnect" | null;

type PairingState = {
  code: string;
  authorizedAt: string;
  started: boolean;
};

type ChatGptOAuthPanelProps = {
  onStatusChange?: (status: ChatgptStatus | null) => void;
  onProvidersChanged?: () => void | Promise<void>;
};

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

/** Go's zero `time.Time` must never be rendered as year 0001. */
function usableTimestamp(value: string): boolean {
  return Boolean(value) && !value.startsWith("0001-01-01");
}

function formatTimestamp(value: string): string {
  if (!usableTimestamp(value)) return "—";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString();
}

function authorizedAtValue(value: string): string {
  return usableTimestamp(value) ? value : "";
}

export function ChatGptOAuthPanel({
  onStatusChange,
  onProvidersChanged,
}: ChatGptOAuthPanelProps) {
  const { t } = useTranslation(["providers", "common"]);
  const [status, setStatus] = useState<ChatgptStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [pairing, setPairing] = useState<PairingState | null>(null);
  const [busyAction, setBusyAction] = useState<BusyAction>(null);
  const [disconnectOpen, setDisconnectOpen] = useState(false);

  const onStatusChangeRef = useRef(onStatusChange);
  const onProvidersChangedRef = useRef(onProvidersChanged);
  const requestSeqRef = useRef(0);
  const appliedSeqRef = useRef(0);
  const pairingRef = useRef<PairingState | null>(null);

  const setPairingState = useCallback((next: PairingState | null) => {
    pairingRef.current = next;
    setPairing(next);
  }, []);

  useEffect(() => {
    onStatusChangeRef.current = onStatusChange;
    onProvidersChangedRef.current = onProvidersChanged;
  }, [onStatusChange, onProvidersChanged]);

  // Every status request gets a sequence number so an older in-flight reply
  // can never overwrite a newer state (manual actions and polling can overlap).
  const applyStatus = useCallback((next: ChatgptStatus, seq: number) => {
    if (seq <= appliedSeqRef.current) return false;
    appliedSeqRef.current = seq;
    setStatus(next);
    setLoadError(null);
    onStatusChangeRef.current?.(next);
    return true;
  }, []);

  const loadStatus = useCallback(async (silent = false) => {
    const seq = ++requestSeqRef.current;
    if (!silent) setLoading(true);
    try {
      const next = await getChatgptStatus();
      if (!applyStatus(next, seq)) return null;
      return next;
    } catch (err) {
      if (!silent && seq === requestSeqRef.current) {
        setLoadError(errorMessage(err));
      }
      return null;
    } finally {
      if (!silent && seq === requestSeqRef.current) setLoading(false);
    }
  }, [applyStatus]);

  useEffect(() => {
    void loadStatus();
  }, [loadStatus]);

  const pollStatus = useCallback(async () => {
    const seq = ++requestSeqRef.current;
    try {
      const next = await getChatgptStatus();
      if (!applyStatus(next, seq)) return;

      const current = pairingRef.current;
      if (!current) return;
      if (next.pairing_started && !current.started) {
        setPairingState({ ...current, started: true });
      }
      if (!next.pairing) {
        const baselineAuthorizedAt = authorizedAtValue(current.authorizedAt);
        const nextAuthorizedAt = authorizedAtValue(next.authorized_at ?? "");
        const authorizedChanged =
          nextAuthorizedAt !== "" && nextAuthorizedAt !== baselineAuthorizedAt;
        setPairingState(null);
        if (authorizedChanged) {
          toast.success(t("chatgpt.toast.connected"));
          await onProvidersChangedRef.current?.();
        } else {
          toast.error(t("chatgpt.pairing.not_completed"));
        }
      }
    } catch {
      // A transient poll failure should not drop the pairing prompt.
    }
  }, [applyStatus, setPairingState, t]);

  // Poll while pairing, and keep polling until an in-progress model sync
  // finishes (including the first sync after authorization) so status does
  // not stay stale. Reauthorizing an existing connection keeps
  // `connected: true`, so success requires `pairing` to end AND a new
  // non-zero `authorized_at`; a cancel or expiry ends pairing without that
  // timestamp change and must not be reported as success.
  const shouldPoll = Boolean(pairing || status?.pairing || status?.syncing);
  useEffect(() => {
    if (!shouldPoll) return;
    let cancelled = false;
    const timer = window.setInterval(() => {
      if (cancelled) return;
      void pollStatus();
    }, PAIR_POLL_MS);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [shouldPoll, pollStatus]);

  const startPairing = async () => {
    setBusyAction("pair");
    try {
      const result = await createChatgptPairing();
      setPairingState({
        code: result.code,
        authorizedAt: status?.authorized_at ?? "",
        started: false,
      });
    } catch (err) {
      toast.error(t("chatgpt.toast.pair_failed", { message: errorMessage(err) }));
    } finally {
      setBusyAction(null);
    }
  };

  const cancelPairing = async () => {
    setBusyAction("cancel");
    try {
      await cancelChatgptPairing();
      setPairingState(null);
    } catch (err) {
      toast.error(t("chatgpt.toast.cancel_failed", { message: errorMessage(err) }));
    } finally {
      const next = await loadStatus(true);
      if (next && !next.pairing) setPairingState(null);
      setBusyAction(null);
    }
  };

  const handleRefresh = async () => {
    setBusyAction("refresh");
    let failed: unknown = null;
    try {
      await refreshChatgpt();
    } catch (err) {
      failed = err;
    }
    try {
      await loadStatus(true);
      if (failed) {
        toast.error(t("chatgpt.toast.refresh_failed", { message: errorMessage(failed) }));
      } else {
        toast.success(t("chatgpt.toast.refresh_success"));
      }
    } finally {
      setBusyAction(null);
    }
  };

  const handleSync = async () => {
    setBusyAction("sync");
    let failed: unknown = null;
    try {
      await syncChatgpt();
    } catch (err) {
      failed = err;
    }
    try {
      await loadStatus(true);
      if (failed) {
        toast.error(t("chatgpt.toast.sync_failed", { message: errorMessage(failed) }));
      } else {
        toast.success(t("chatgpt.toast.sync_success"));
      }
    } finally {
      setBusyAction(null);
    }
  };

  const handleDisconnect = async () => {
    setBusyAction("disconnect");
    let failed: unknown = null;
    try {
      await disconnectChatgpt();
    } catch (err) {
      failed = err;
    }
    try {
      const next = await loadStatus(true);
      if (next && !next.pairing) setPairingState(null);
      await onProvidersChangedRef.current?.();
      if (failed) {
        toast.error(t("chatgpt.toast.disconnect_failed", { message: errorMessage(failed) }));
      } else {
        toast.success(t("chatgpt.toast.disconnect_success"));
      }
    } finally {
      setBusyAction(null);
    }
  };

  const copyText = async (text: string) => {
    try {
      await copyToClipboard(text);
      toast.success(t("chatgpt.toast.copy_success"));
    } catch {
      toast.error(t("chatgpt.toast.copy_failed"));
    }
  };

  if (loading && !status) {
    return (
      <Panel title={t("chatgpt.title")}>
        <div role="status" aria-busy="true" className="flex items-center gap-2 py-2 text-sm text-muted-foreground">
          <Spinner aria-label={t("chatgpt.loading")} />
          <span>{t("chatgpt.loading")}</span>
        </div>
      </Panel>
    );
  }

  if (loadError && !status) {
    return (
      <ErrorState
        title={t("chatgpt.load_failed")}
        message={loadError}
        retryLabel={t("chatgpt.retry")}
        onRetry={() => void loadStatus()}
      />
    );
  }

  if (!status) return null;

  const statusValue = status.status || (status.connected ? "connected" : "disconnected");
  const disabled = !status.enabled || statusValue === "disabled";
  const hasAccount = !disabled && statusValue !== "disconnected";
  const canRefresh = ["connected", "limited", "refresh_failed", "sync_failed"].includes(statusValue);
  const canSync = canRefresh || statusValue === "restricted";
  const canConnect = statusValue === "disconnected" || statusValue === "reauthorize";

  let statusLabel = statusValue;
  let markStatus: "success" | "running" | "error" | "unknown" = "unknown";
  switch (statusValue) {
    case "disabled":
      statusLabel = t("chatgpt.status.disabled");
      break;
    case "disconnected":
      statusLabel = t("chatgpt.status.disconnected");
      break;
    case "connected":
      statusLabel = t("chatgpt.status.connected");
      markStatus = "success";
      break;
    case "reauthorize":
      statusLabel = t("chatgpt.status.reauthorize");
      markStatus = "running";
      break;
    case "limited":
      statusLabel = t("chatgpt.status.limited");
      markStatus = "running";
      break;
    case "restricted":
      statusLabel = t("chatgpt.status.restricted");
      markStatus = "error";
      break;
    case "refresh_failed":
      statusLabel = t("chatgpt.status.refresh_failed");
      markStatus = "error";
      break;
    case "sync_failed":
      statusLabel = t("chatgpt.status.sync_failed");
      markStatus = "error";
      break;
    default:
      statusLabel = statusValue || t("chatgpt.status.disconnected");
  }

  let stateHint: string | null = null;
  if (!disabled) {
    switch (statusValue) {
      case "disconnected":
        stateHint = t("chatgpt.disconnected_hint");
        break;
      case "reauthorize":
        stateHint = t("chatgpt.reauthorize_hint");
        break;
      case "limited":
        stateHint = t("chatgpt.limited_hint");
        break;
      case "restricted":
        stateHint = t("chatgpt.restricted_hint");
        break;
      case "refresh_failed":
        stateHint = t("chatgpt.refresh_failed_hint");
        break;
      case "sync_failed":
        stateHint = t("chatgpt.sync_failed_hint");
        break;
    }
  }

  const origin = typeof window !== "undefined" ? window.location.origin : "";
  const command = `llmio-auth -server ${origin}`;
  const models = status.models ?? [];
  const events = status.events ?? [];
  const actionDisabled = busyAction !== null;

  return (
    <Panel title={t("chatgpt.title")} note={t("chatgpt.disclaimer")}>
      <div className="space-y-3">
        <div className="flex flex-wrap items-center gap-2">
          <StatusMark status={markStatus} label={statusLabel} />
          {stateHint ? (
            <p className="text-xs text-muted-foreground">{stateHint}</p>
          ) : null}
        </div>

        {!disabled && status.syncing ? (
          <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
            <Spinner aria-label={t("chatgpt.syncing_hint")} />
            <span>{t("chatgpt.syncing_hint")}</span>
          </p>
        ) : null}

        {disabled ? (
          <p className="text-sm text-muted-foreground">{t("chatgpt.disabled_hint")}</p>
        ) : (
          <p className="text-xs text-muted-foreground">{t("chatgpt.auth_key_hint")}</p>
        )}

        {pairing ? (
          <div className="space-y-3 rounded-md border bg-muted/40 p-3">
            <div className="flex items-start gap-2">
              <Spinner aria-label={t("chatgpt.pairing.waiting")} className="mt-0.5" />
              <div className="min-w-0">
                <p className="text-sm font-medium">{t("chatgpt.pairing.title")}</p>
                <p className="text-xs text-muted-foreground">{t("chatgpt.pairing.desc")}</p>
              </div>
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              {!pairing.started ? (
                <div className="min-w-0 space-y-1">
                  <p className="text-xs text-muted-foreground">{t("chatgpt.pairing.code_label")}</p>
                  <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <code className="max-w-full break-all rounded bg-background px-2 py-1 font-mono text-sm">
                      {pairing.code}
                    </code>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => void copyText(pairing.code)}
                    >
                      <Copy className="size-3.5" aria-hidden="true" />
                      {t("chatgpt.pairing.copy_code")}
                    </Button>
                  </div>
                </div>
              ) : null}
              <div className="min-w-0 space-y-1">
                <p className="text-xs text-muted-foreground">{t("chatgpt.pairing.command_label")}</p>
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                  <code className="min-w-0 max-w-full break-all rounded bg-background px-2 py-1 font-mono text-xs">
                    {command}
                  </code>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => void copyText(command)}
                  >
                    <Copy className="size-3.5" aria-hidden="true" />
                    {t("chatgpt.pairing.copy_command")}
                  </Button>
                </div>
              </div>
            </div>
            {pairing.started ? (
              <p className="text-xs text-muted-foreground">{t("chatgpt.pairing.restart_hint")}</p>
            ) : null}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p role="status" className="text-xs text-muted-foreground">
                {t("chatgpt.pairing.waiting")}
              </p>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={busyAction === "cancel"}
                onClick={() => void cancelPairing()}
              >
                {t("chatgpt.pairing.cancel")}
              </Button>
            </div>
          </div>
        ) : null}

        {!disabled && canConnect && !pairing ? (
          <div>
            <Button
              type="button"
              size="sm"
              disabled={actionDisabled}
              onClick={() => void startPairing()}
            >
              {busyAction === "pair" ? (
                <>
                  <Spinner aria-label={t("chatgpt.connecting")} />
                  {t("chatgpt.connecting")}
                </>
              ) : statusValue === "reauthorize" ? (
                t("chatgpt.reauthorize")
              ) : (
                t("chatgpt.connect")
              )}
            </Button>
          </div>
        ) : null}

        {hasAccount ? (
          <>
            <dl className="grid gap-x-4 gap-y-2 text-sm sm:grid-cols-2 lg:grid-cols-3">
              <div className="min-w-0">
                <dt className="text-xs text-muted-foreground">{t("chatgpt.fields.email")}</dt>
                <dd className="break-all">{status.email || "—"}</dd>
              </div>
              <div className="min-w-0">
                <dt className="text-xs text-muted-foreground">{t("chatgpt.fields.provider")}</dt>
                <dd>
                  {status.provider_id
                    ? t("chatgpt.fields.provider_id", { id: status.provider_id })
                    : "—"}
                </dd>
              </div>
              <div className="min-w-0">
                <dt className="text-xs text-muted-foreground">{t("chatgpt.fields.authorized_at")}</dt>
                <dd>{formatTimestamp(status.authorized_at)}</dd>
              </div>
              <div className="min-w-0">
                <dt className="text-xs text-muted-foreground">{t("chatgpt.fields.expires_at")}</dt>
                <dd>{formatTimestamp(status.expires_at)}</dd>
              </div>
              <div className="min-w-0">
                <dt className="text-xs text-muted-foreground">{t("chatgpt.fields.last_refresh")}</dt>
                <dd>{formatTimestamp(status.last_refresh)}</dd>
              </div>
              {status.retry_at ? (
                <div className="min-w-0">
                  <dt className="text-xs text-muted-foreground">{t("chatgpt.fields.retry_at")}</dt>
                  <dd>{formatTimestamp(status.retry_at)}</dd>
                </div>
              ) : null}
            </dl>

            <div className="flex flex-wrap items-center gap-2">
              {canRefresh ? (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={actionDisabled}
                  onClick={() => void handleRefresh()}
                >
                  {busyAction === "refresh" ? (
                    <Spinner aria-label={t("chatgpt.actions.refreshing")} />
                  ) : (
                    <RefreshCw className="size-3.5" aria-hidden="true" />
                  )}
                  {busyAction === "refresh"
                    ? t("chatgpt.actions.refreshing")
                    : t("chatgpt.actions.refresh")}
                </Button>
              ) : null}
              {canSync ? (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={actionDisabled}
                  onClick={() => void handleSync()}
                >
                  {busyAction === "sync" ? (
                    <Spinner aria-label={t("chatgpt.actions.syncing")} />
                  ) : (
                    <RefreshCcw className="size-3.5" aria-hidden="true" />
                  )}
                  {busyAction === "sync"
                    ? t("chatgpt.actions.syncing")
                    : t("chatgpt.actions.sync")}
                </Button>
              ) : null}
              <Button type="button" variant="outline" size="sm" asChild>
                <a href={CHATGPT_USAGE_URL} target="_blank" rel="noopener noreferrer">
                  <ExternalLink className="size-3.5" aria-hidden="true" />
                  {t("chatgpt.actions.open_usage")}
                </a>
              </Button>
              {hasAccount ? (
                <AlertDialog open={disconnectOpen} onOpenChange={setDisconnectOpen}>
                  <AlertDialogTrigger asChild>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={actionDisabled}
                      className="text-destructive hover:bg-destructive/10 hover:text-destructive dark:hover:bg-destructive/15"
                    >
                      <Unlink className="size-3.5" aria-hidden="true" />
                      {t("chatgpt.actions.disconnect")}
                    </Button>
                  </AlertDialogTrigger>
                  <AlertDialogContent>
                    <AlertDialogHeader>
                      <AlertDialogTitle>{t("chatgpt.disconnect_dialog.title")}</AlertDialogTitle>
                      <AlertDialogDescription>
                        {t("chatgpt.disconnect_dialog.description")}
                      </AlertDialogDescription>
                    </AlertDialogHeader>
                    <AlertDialogFooter>
                      <AlertDialogCancel disabled={busyAction === "disconnect"}>
                        {t("common:actions.cancel")}
                      </AlertDialogCancel>
                      <AlertDialogAction
                        disabled={busyAction === "disconnect"}
                        className="bg-destructive hover:bg-destructive/90"
                        onClick={() => void handleDisconnect()}
                      >
                        {busyAction === "disconnect"
                          ? t("chatgpt.disconnect_dialog.confirming")
                          : t("chatgpt.disconnect_dialog.confirm")}
                      </AlertDialogAction>
                    </AlertDialogFooter>
                  </AlertDialogContent>
                </AlertDialog>
              ) : null}
            </div>

            <div className="grid gap-4 border-t pt-3 md:grid-cols-2">
              <section className="min-w-0 space-y-1.5">
                <h3 className="text-xs font-medium text-muted-foreground">{t("chatgpt.models.title")}</h3>
                {models.length > 0 ? (
                  <ul className="flex flex-wrap gap-1.5">
                    {models.map((model) => (
                      <li key={model.id}>
                        <Badge variant="secondary" title={model.id} className="max-w-full">
                          <span className="truncate">{model.name || model.id}</span>
                        </Badge>
                      </li>
                    ))}
                  </ul>
                ) : (
                  <p className="text-xs text-muted-foreground">{t("chatgpt.models.empty")}</p>
                )}
                <p className="text-[11px] text-muted-foreground">{t("chatgpt.models.hint")}</p>
              </section>
              <section className="min-w-0 space-y-1.5">
                <h3 className="text-xs font-medium text-muted-foreground">{t("chatgpt.events.title")}</h3>
                {events.length > 0 ? (
                  <ul className="max-h-32 space-y-1 overflow-y-auto text-xs">
                    {events.map((event, index) => (
                      <li key={`${event.time}-${event.action}-${index}`} className="flex flex-wrap gap-x-2">
                        <span className="text-muted-foreground">{formatTimestamp(event.time)}</span>
                        <span className="break-words">{event.action}</span>
                      </li>
                    ))}
                  </ul>
                ) : (
                  <p className="text-xs text-muted-foreground">{t("chatgpt.events.empty")}</p>
                )}
              </section>
            </div>
          </>
        ) : null}
      </div>
    </Panel>
  );
}
