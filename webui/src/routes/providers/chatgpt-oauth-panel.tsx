import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Copy, Download, ExternalLink, Info, RefreshCw, RefreshCcw, Unlink, Zap } from "lucide-react";
import { toast } from "sonner";
import { StatusMark } from "@/components/status-mark";
import { ErrorState } from "@/components/state-views";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Label } from "@/components/ui/label";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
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
  cancelChatgptPairing,
  createChatgptLocalLogin,
  createChatgptPairing,
  disconnectChatgpt,
  fetchChatgptHelper,
  getChatgptStatus,
  refreshChatgpt,
  syncChatgpt,
  type ChatgptStatus,
} from "./chatgpt-api";
import { ChatgptQuickSetupDialog } from "./chatgpt-quick-setup";

const PAIR_POLL_MS = 2000;

type BusyAction =
  | "pair"
  | "local"
  | "cancel"
  | "refresh"
  | "sync"
  | "disconnect"
  | "helper"
  | null;

type PairingState = {
  code: string;
  authorizedAt: string;
  started: boolean;
};

type LocalLoginState = {
  url: string;
  authorizedAt: string;
};

type HelperOs = "windows" | "darwin" | "linux";
type HelperArch = "amd64" | "arm64";

const HELPER_OS: HelperOs[] = ["windows", "darwin", "linux"];
const HELPER_ARCH: HelperArch[] = ["amd64", "arm64"];

function detectHelperOs(): HelperOs {
  if (typeof navigator === "undefined") return "linux";
  const probe = `${navigator.platform ?? ""} ${navigator.userAgent ?? ""}`.toLowerCase();
  if (probe.includes("mac") || probe.includes("darwin")) return "darwin";
  if (probe.includes("win")) return "windows";
  return "linux";
}

function detectHelperArch(): HelperArch {
  if (typeof navigator === "undefined") return "amd64";
  const probe = `${navigator.platform ?? ""} ${navigator.userAgent ?? ""}`.toLowerCase();
  return /arm64|aarch64/.test(probe) ? "arm64" : "amd64";
}

function helperFileName(os: HelperOs, arch: HelperArch): string {
  return `llmio-auth-${os}-${arch}${os === "windows" ? ".exe" : ""}`;
}

/** Accept only helper names from the server's fixed naming contract. */
function controlledHelpers(helpers: string[] | undefined): string[] {
  const result: string[] = [];
  for (const name of helpers ?? []) {
    const match = /^llmio-auth-(windows|darwin|linux)-(amd64|arm64)(\.exe)?$/.exec(name);
    if (!match) continue;
    const windows = match[1] === "windows";
    if (windows !== Boolean(match[3])) continue;
    result.push(name);
  }
  return result;
}

/** Only accept an absolute HTTPS URL on OpenAI's official authorization host. */
function officialAuthUrl(raw: string): string | null {
  try {
    const url = new URL(raw);
    if (
      url.protocol !== "https:" ||
      url.hostname !== "auth.openai.com" ||
      url.username !== "" ||
      url.password !== "" ||
      (url.port !== "" && url.port !== "443")
    ) {
      return null;
    }
    return url.toString();
  } catch {
    return null;
  }
}

type ChatGptOAuthPanelProps = {
  /** When provided, the panel renders inside a controlled dialog. */
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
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
  open,
  onOpenChange,
  onStatusChange,
  onProvidersChanged,
}: ChatGptOAuthPanelProps) {
  const { t } = useTranslation(["providers", "common"]);
  const [status, setStatus] = useState<ChatgptStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [pairing, setPairing] = useState<PairingState | null>(null);
  const [localLogin, setLocalLogin] = useState<LocalLoginState | null>(null);
  const [busyAction, setBusyAction] = useState<BusyAction>(null);
  const [disconnectOpen, setDisconnectOpen] = useState(false);
  const [setupOpen, setSetupOpen] = useState(false);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const [helperOs, setHelperOs] = useState<HelperOs>(detectHelperOs);
  const [helperArch, setHelperArch] = useState<HelperArch>(detectHelperArch);

  const onStatusChangeRef = useRef(onStatusChange);
  const onProvidersChangedRef = useRef(onProvidersChanged);
  const requestSeqRef = useRef(0);
  const appliedSeqRef = useRef(0);
  const pairingRef = useRef<PairingState | null>(null);
  const localLoginRef = useRef<LocalLoginState | null>(null);
  const previousOpenRef = useRef(open);

  const setPairingState = useCallback((next: PairingState | null) => {
    pairingRef.current = next;
    setPairing(next);
  }, []);

  const setLocalLoginState = useCallback((next: LocalLoginState | null) => {
    localLoginRef.current = next;
    setLocalLogin(next);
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

  useEffect(() => {
    const previous = previousOpenRef.current;
    previousOpenRef.current = open;
    if (open === true && previous === false) {
      void loadStatus(true);
    }
  }, [open, loadStatus]);

  const pollStatus = useCallback(async () => {
    const seq = ++requestSeqRef.current;
    try {
      const next = await getChatgptStatus();
      if (!applyStatus(next, seq)) return;

      const current = pairingRef.current;
      const currentLocal = localLoginRef.current;
      if (current && next.pairing_started && !current.started) {
        setPairingState({ ...current, started: true });
      }
      if (current && !next.pairing && !next.local_pending) {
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
      if (currentLocal && !next.pairing && !next.local_pending) {
        const baselineAuthorizedAt = authorizedAtValue(currentLocal.authorizedAt);
        const nextAuthorizedAt = authorizedAtValue(next.authorized_at ?? "");
        const authorizedChanged =
          nextAuthorizedAt !== "" && nextAuthorizedAt !== baselineAuthorizedAt;
        setLocalLoginState(null);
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
  }, [applyStatus, setLocalLoginState, setPairingState, t]);

  // Poll while pairing, and keep polling until an in-progress model sync
  // finishes (including the first sync after authorization) so status does
  // not stay stale. Reauthorizing an existing connection keeps
  // `connected: true`, so success requires `pairing` to end AND a new
  // non-zero `authorized_at`; a cancel or expiry ends pairing without that
  // timestamp change and must not be reported as success.
  const shouldPoll = Boolean(
    pairing || localLogin || status?.pairing || status?.local_pending || status?.syncing
  );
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

  const startLocalLogin = async () => {
    setBusyAction("local");
    try {
      const result = await createChatgptLocalLogin();
      const url = officialAuthUrl(result.url);
      if (!url) {
        toast.error(t("chatgpt.toast.local_invalid_url"));
        return;
      }
      setLocalLoginState({
        url,
        authorizedAt: status?.authorized_at ?? "",
      });
    } catch (err) {
      toast.error(t("chatgpt.toast.local_failed", { message: errorMessage(err) }));
    } finally {
      setBusyAction(null);
    }
  };

  const cancelPairing = async () => {
    setBusyAction("cancel");
    try {
      await cancelChatgptPairing();
      setPairingState(null);
      setLocalLoginState(null);
    } catch (err) {
      toast.error(t("chatgpt.toast.cancel_failed", { message: errorMessage(err) }));
    } finally {
      const next = await loadStatus(true);
      if (next && !next.pairing && !next.local_pending) {
        setPairingState(null);
        setLocalLoginState(null);
      }
      setBusyAction(null);
    }
  };

  const downloadHelper = async (name: string) => {
    setBusyAction("helper");
    try {
      const blob = await fetchChatgptHelper(name);
      const url = URL.createObjectURL(blob);
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = name;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
    } catch (err) {
      toast.error(t("chatgpt.helper.download_failed", { message: errorMessage(err) }));
    } finally {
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
      if (next && !next.pairing && !next.local_pending) {
        setPairingState(null);
        setLocalLoginState(null);
      }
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

  const wrapContent = (content: ReactNode) => {
    if (typeof open !== "boolean") return content;
    return (
      <Dialog open={open} onOpenChange={(next) => onOpenChange?.(next)}>
        <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{t("chatgpt.title")}</DialogTitle>
          </DialogHeader>
          {content}
        </DialogContent>
      </Dialog>
    );
  };

  if (loading && !status) {
    return wrapContent(
      <div role="status" aria-busy="true" className="flex items-center gap-2 py-2 text-sm text-muted-foreground">
        <Spinner aria-label={t("chatgpt.loading")} />
        <span>{t("chatgpt.loading")}</span>
      </div>
    );
  }

  if (loadError && !status) {
    return wrapContent(
      <ErrorState
        title={t("chatgpt.load_failed")}
        message={loadError}
        retryLabel={t("chatgpt.retry")}
        onRetry={() => void loadStatus()}
      />
    );
  }

  if (!status) return wrapContent(null);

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
  const models = status.models ?? [];
  const events = status.events ?? [];
  const actionDisabled = busyAction !== null;
  const localLoginEnabled = Boolean(status.local_login);
  const hasValidCatalog =
    hasAccount &&
    status.connected &&
    statusValue !== "restricted" &&
    statusValue !== "reauthorize" &&
    statusValue !== "disconnected" &&
    models.length > 0;
  const encryptionMode = status.key_mode === "auto" || status.key_mode === "custom"
    ? status.key_mode
    : null;
  const disabledReason = status.disabled_reason === "admin_required" ||
    status.disabled_reason === "configuration" ||
    status.disabled_reason === "disabled"
    ? status.disabled_reason
    : "disabled";

  const helperList = controlledHelpers(status.helpers);
  const helperName = helperFileName(helperOs, helperArch);
  const helperAvailable = helperList.includes(helperName);
  const helperPath = `${helperOs === "windows" ? ".\\" : "./"}${helperName}`;
  const command = helperAvailable
    ? helperOs === "windows"
      ? `${helperPath} -server ${origin}`
      : `chmod +x ${helperPath} && ${helperPath} -server ${origin}`
    : `llmio-auth -server ${origin}`;

  const helperTools = (
    <div className="space-y-2 rounded-md border bg-background/60 p-2.5">
      <p className="text-xs font-medium">{t("chatgpt.helper.title")}</p>
      <div className="flex flex-wrap items-end gap-2">
        <div className="space-y-1">
          <Label htmlFor="chatgpt-helper-os" className="text-xs text-muted-foreground">
            {t("chatgpt.helper.os_label")}
          </Label>
          <Select value={helperOs} onValueChange={(value) => setHelperOs(value as HelperOs)}>
            <SelectTrigger id="chatgpt-helper-os" size="sm" className="w-28">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {HELPER_OS.map((value) => (
                <SelectItem key={value} value={value}>
                  {t(`chatgpt.helper.os_${value}`)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div className="space-y-1">
          <Label htmlFor="chatgpt-helper-arch" className="text-xs text-muted-foreground">
            {t("chatgpt.helper.arch_label")}
          </Label>
          <Select value={helperArch} onValueChange={(value) => setHelperArch(value as HelperArch)}>
            <SelectTrigger id="chatgpt-helper-arch" size="sm" className="w-28">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {HELPER_ARCH.map((value) => (
                <SelectItem key={value} value={value}>
                  {t(`chatgpt.helper.arch_${value}`)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        {helperAvailable ? (
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={actionDisabled}
            onClick={() => void downloadHelper(helperName)}
          >
            {busyAction === "helper" ? (
              <Spinner aria-label={t("chatgpt.helper.downloading")} />
            ) : (
              <Download className="size-3.5" aria-hidden="true" />
            )}
            {busyAction === "helper"
              ? t("chatgpt.helper.downloading")
              : t("chatgpt.helper.download")}
          </Button>
        ) : null}
      </div>
      {!helperAvailable ? (
        <p className="text-xs text-muted-foreground">
          {t("chatgpt.helper.missing", { name: helperName })}
        </p>
      ) : null}
    </div>
  );

  const body = (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        <StatusMark status={markStatus} label={statusLabel} />
        {hasAccount && status.email ? (
          <span className="break-all text-sm font-medium">{status.email}</span>
        ) : null}
      </div>
      {stateHint ? (
        <p className="text-xs text-muted-foreground">{stateHint}</p>
      ) : null}

      {!disabled && status.syncing ? (
        <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
          <Spinner aria-label={t("chatgpt.syncing_hint")} />
          <span>{t("chatgpt.syncing_hint")}</span>
        </p>
      ) : null}

      {disabled ? (
        <p className="text-sm text-muted-foreground">
          {t(`chatgpt.disabled_reasons.${disabledReason}`)}
        </p>
      ) : null}

        {localLogin ? (
          <div className="space-y-3 rounded-md border bg-muted/40 p-3">
            <div className="flex items-start gap-2">
              <Spinner aria-label={t("chatgpt.local.waiting")} className="mt-0.5" />
              <div className="min-w-0">
                <p className="text-sm font-medium">{t("chatgpt.local.title")}</p>
                <p className="text-xs text-muted-foreground">{t("chatgpt.local.desc")}</p>
              </div>
            </div>
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <p className="text-xs text-muted-foreground">
                {t("chatgpt.local.domain", { domain: "auth.openai.com" })}
              </p>
              <Button type="button" variant="outline" size="sm" asChild>
                <a href={localLogin.url} target="_blank" rel="noopener noreferrer">
                  <ExternalLink className="size-3.5" aria-hidden="true" />
                  {t("chatgpt.local.open_link")}
                </a>
              </Button>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p role="status" className="text-xs text-muted-foreground">
                {t("chatgpt.local.waiting")}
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
            {helperTools}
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

        {!disabled && canConnect && !pairing && !localLogin ? (
          localLoginEnabled ? (
            <div className="space-y-2">
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  size="sm"
                  disabled={actionDisabled}
                  onClick={() => void startLocalLogin()}
                >
                  {busyAction === "local" ? (
                    <>
                      <Spinner aria-label={t("chatgpt.local.connecting")} />
                      {t("chatgpt.local.connecting")}
                    </>
                  ) : statusValue === "reauthorize" ? (
                    t("chatgpt.local.reauthorize_local")
                  ) : (
                    t("chatgpt.local.connect")
                  )}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={actionDisabled}
                  onClick={() => void startPairing()}
                >
                  {busyAction === "pair" ? (
                    <>
                      <Spinner aria-label={t("chatgpt.connecting")} />
                      {t("chatgpt.connecting")}
                    </>
                  ) : (
                    t("chatgpt.use_helper")
                  )}
                </Button>
              </div>
              {helperTools}
            </div>
          ) : (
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
          )
        ) : null}

      {hasAccount ? (
        <div className="flex flex-wrap items-center gap-2">
          {hasValidCatalog ? (
            <Button
              type="button"
              size="sm"
              disabled={actionDisabled}
              onClick={() => setSetupOpen(true)}
            >
              <Zap className="size-3.5" aria-hidden="true" />
              {t("chatgpt.quick_setup.open")}
            </Button>
          ) : null}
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
        </div>
      ) : null}

      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
        <a href="/quota" className="text-primary underline-offset-4 hover:underline">
          {t("chatgpt.links.quota")}
        </a>
        <a href="/analytics/chatgpt" className="text-primary underline-offset-4 hover:underline">
          {t("chatgpt.links.analytics")}
        </a>
      </div>

      {hasAccount || encryptionMode ? (
        <Collapsible
          open={detailsOpen}
          onOpenChange={setDetailsOpen}
          className="rounded-md border bg-muted/20 px-3 py-2"
        >
          <CollapsibleTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-6 px-1.5 text-xs font-medium text-muted-foreground"
            >
              {t("chatgpt.details.title")}
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent className="mt-2 space-y-3">
            {encryptionMode ? (
              <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                <Badge variant="outline">
                  {t("chatgpt.encryption.label")}: {t(`chatgpt.encryption.${encryptionMode}`)}
                </Badge>
                <Popover>
                  <PopoverTrigger asChild>
                    <Button type="button" variant="ghost" size="sm" className="h-6 gap-1 px-1.5 text-xs">
                      <Info className="size-3.5" aria-hidden="true" />
                      {t("chatgpt.encryption.backup_help")}
                    </Button>
                  </PopoverTrigger>
                  <PopoverContent
                    align="start"
                    className="w-80 max-w-[calc(100vw-2rem)] text-xs text-muted-foreground"
                  >
                    {t(`chatgpt.encryption.${encryptionMode}_hint`)}
                  </PopoverContent>
                </Popover>
              </div>
            ) : null}

            {hasAccount ? (
              <>
                <dl className="grid gap-x-4 gap-y-2 text-sm sm:grid-cols-2 lg:grid-cols-3">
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

                <div className="grid gap-4 md:grid-cols-2">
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
          </CollapsibleContent>
        </Collapsible>
      ) : null}
    </div>
  );

  return (
    <>
      {wrapContent(body)}
      {hasValidCatalog ? (
        <ChatgptQuickSetupDialog
          open={setupOpen}
          status={status}
          onOpenChange={setSetupOpen}
        />
      ) : null}
    </>
  );
}
