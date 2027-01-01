import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { ChartColumn, Ellipsis, ExternalLink, Info, RefreshCw, RefreshCcw, Unlink, Zap } from "lucide-react";
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus";
import { toast } from "sonner";
import { StatusMark } from "@/components/status-mark";
import { ErrorState } from "@/components/state-views";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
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
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { ChatgptConcurrencyDialog } from "./ChatgptConcurrencyDialog";
import { ChatgptFastStats } from "./chatgpt-fast-stats";
import { ChatgptSessionAffinitySuggestion } from "./chatgpt-session-affinity";
import { copyToClipboard } from "@/lib/utils";
import {
  CHATGPT_USAGE_URL,
  cancelChatgptPairing,
  createChatgptLocalLogin,
  createChatgptPairing,
  disconnectChatgpt,
  fetchChatgptHelper,
  getChatgptStatus,
  refreshChatgpt,
  syncChatgpt,
  testChatgptFast,
  type ChatgptStatus,
  type ChatgptStatusValue,
} from "./chatgpt-api";
import { ChatGptPairingSteps } from "./chatgpt-pairing";
import {
  controlledHelpers,
  detectHelperArch,
  detectHelperOs,
  helperFileName,
  pairingSeconds,
  usePairingCountdown,
} from "./chatgpt-pairing-utils";
import { ChatgptQuickSetupDialog } from "./chatgpt-quick-setup";

const PAIR_POLL_MS = 2000;

const accountActions = {
  refresh: refreshChatgpt,
  sync: syncChatgpt,
  disconnect: disconnectChatgpt,
  cancel: cancelChatgptPairing,
};

const statusMarks = {
  disabled: "unknown",
  disconnected: "unknown",
  connected: "success",
  reauthorize: "running",
  limited: "running",
  temporary: "running",
  exhausted: "error",
  restricted: "error",
  refresh_failed: "error",
  sync_failed: "error",
} as const satisfies Record<ChatgptStatusValue, string>;

type Attempt = { authorizedAt: string } & (
  | { kind: "pair"; code: string; expiresAt?: string }
  | { kind: "claimed" }
  | { kind: "local"; url: string }
);

type Start = "pair" | "local";
type BusyAction = Start | keyof typeof accountActions | "fast" | "helper";

function pending(status: ChatgptStatus) {
  return status.pairing || status.local_pending;
}

function expired(attempt: Attempt | null) {
  return attempt?.kind === "pair" && pairingSeconds(attempt.expiresAt) === 0;
}

/** Only accept an absolute HTTPS URL on OpenAI's official authorization host. */
function officialAuthUrl(raw: string): string | null {
  try {
    const url = new URL(raw);
    if (url.protocol !== "https:" || url.hostname !== "auth.openai.com") return null;
    return url.username || url.password || url.port ? null : url.toString();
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

function formatTimestamp(value: string | undefined, locale: string) {
  if (!value || !usableTimestamp(value) || !Number.isFinite(Date.parse(value))) return null;
  return new Date(value).toLocaleString(locale, { dateStyle: "short", timeStyle: "short" });
}


export function ChatGptOAuthPanel({
  open,
  onOpenChange,
  onStatusChange,
  onProvidersChanged,
}: ChatGptOAuthPanelProps) {
  const { t, i18n } = useTranslation(["providers", "common"]);
  const returnFocus = useDialogReturnFocus();
  const [status, setStatus] = useState<ChatgptStatus | null>(null);

  const [loadError, setLoadError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState<Attempt | null>(null);
  const [busyAction, setBusyAction] = useState<BusyAction | null>(null);
  const [fastTarget, setFastTarget] = useState("");
  const [accountReady, setAccountReady] = useState(false);
  const [savingAffinity, setSavingAffinity] = useState(false);
  const mounted = useRef(false);
  const acting = useRef(false);
  const [overlay, setOverlay] = useState<"more" | "disconnect" | "setup">();
  const moreButton = useRef<HTMLButtonElement>(null);
  const [helperOs, setHelperOs] = useState(detectHelperOs);
  const [helperArch, setHelperArch] = useState(detectHelperArch);
  const callbacks = useRef({ onStatusChange, onProvidersChanged });
  const requests = useRef({ issued: 0, applied: 0, key: "", openFrom: Infinity });
  const active = useRef<Attempt | null>(null);

  const invalidateReads = useCallback(() => {
    requests.current.applied = requests.current.issued;
  }, []);

  const updateAttempt = useCallback((next: Attempt | null) => {
    active.current = next;
    setAttempt(next);
  }, []);

  useEffect(() => {
    callbacks.current = { onStatusChange, onProvidersChanged };
  }, [onStatusChange, onProvidersChanged]);

  // 允许慢轮询与后续读取重叠；静默读取失败时仍可接收较早的有效结果。
  const loadStatus = useCallback(async (
    silent = false,
    settle?: (next: ChatgptStatus) => Promise<void>
  ) => {
    if (!mounted.current) return null;
    const reads = requests.current;
    const seq = ++reads.issued;
    if (!silent && !reads.key) setLoadError(null);
    try {
      const next = await getChatgptStatus();
      if (seq <= reads.applied) return null;
      reads.applied = seq;
      if (seq >= reads.openFrom) setAccountReady(true);
      setLoadError(null);
      const key = JSON.stringify(next);
      if (key !== reads.key) {
        reads.key = key;
        setStatus(next);
        callbacks.current.onStatusChange?.(next);
      }
      if (settle) await settle(next);
      return next;
    } catch (err) {
      if (!silent && seq > reads.applied) {
        // A pre-probe read that arrives late cannot prove the account is
        // still connected after the authoritative refresh failed.
        reads.applied = seq;
        setLoadError(errorMessage(err));
      }
      return null;
    }
  }, []);

  useEffect(() => () => {
    mounted.current = false;
    invalidateReads();
  }, [invalidateReads]);

  useEffect(() => {
    const reopen = mounted.current;
    mounted.current = true;
    requests.current.openFrom = open === false ? Infinity : requests.current.issued + 1;
    if (!reopen || open) void loadStatus(reopen);
    return () => setAccountReady(false);
  }, [open, loadStatus]);

  // Server-confirmed authorization always wins, even at the countdown boundary.
  // Without a new authorized_at, a locally expired pairing keeps its retry card
  // instead of being cleared as a generic failure.
  const pollStatus = useCallback((final: boolean) => {
    if (final !== expired(active.current)) return;
    void loadStatus(true, async next => {
      let current = active.current;
      if (!current || (final && !expired(current))) return;
      const claimed = next.pairing_started && (!final || next.pairing);
      if (current.kind === "pair" && claimed) {
        current = { kind: "claimed", authorizedAt: current.authorizedAt };
        updateAttempt(current);
      }
      if (pending(next)) return;
      const authorized = usableTimestamp(next.authorized_at) && next.authorized_at !== current.authorizedAt;
      if (!authorized && expired(current)) return;
      updateAttempt(null);
      if (authorized) {
        toast.success(t("chatgpt.toast.connected"));
        await callbacks.current.onProvidersChanged?.();
      } else {
        toast.error(t(current.kind === "claimed"
          ? "chatgpt.pairing.not_completed_claimed"
          : "chatgpt.pairing.not_completed"));
      }
    });
  }, [loadStatus, updateAttempt, t]);

  const pairing = attempt?.kind === "local" ? null : attempt;
  const localLogin = attempt?.kind === "local" ? attempt : null;
  const remaining = usePairingCountdown(pairing?.kind === "pair" ? pairing.expiresAt : undefined);
  const pairingExpiredNow = remaining === 0;
  const shouldPoll = Boolean(attempt || (status && pending(status)) || status?.syncing);
  const suspended = busyAction !== null && busyAction !== "helper";
  useEffect(() => {
    if (suspended) return;
    if (pairingExpiredNow) {
      pollStatus(true);
      return;
    }
    if (!shouldPoll) return;
    const timer = window.setInterval(() => pollStatus(false), PAIR_POLL_MS);
    return () => window.clearInterval(timer);
  }, [suspended, pairingExpiredNow, shouldPoll, pollStatus]);

  // 同一事件循环内也只能提交一次。授权变更前的轮询不能再更新账号或结束新配对。
  const run = async (action: BusyAction, work: () => Promise<void>) => {
    if (acting.current) return;
    acting.current = true;
    setBusyAction(action);
    if (action !== "helper") invalidateReads();
    try {
      await work();
    } catch (err) {
      if (!mounted.current) return;
      const message = errorMessage(err);
      if (action === "fast") {
        toast.error(t("chatgpt.fast.failed"));
        await loadStatus();
      } else {
        const key = action === "helper" ? "chatgpt.helper.download_failed" : `chatgpt.toast.${action}_failed` as const;
        toast.error(t(key, { message }));
      }
    } finally {
      acting.current = false;
      if (mounted.current) setBusyAction(null);
    }
  };

  const start = (kind: Start) => run(kind, async () => {
    const authorizedAt = status?.authorized_at ?? "";
    if (kind === "pair") {
      const { code, expires_at } = await createChatgptPairing();
      if (!mounted.current) return;
      updateAttempt({ kind, authorizedAt, code, expiresAt: expires_at });
    } else {
      const url = officialAuthUrl((await createChatgptLocalLogin()).url);
      if (!mounted.current) return;
      if (!url) return void toast.error(t("chatgpt.toast.local_invalid_url"));
      updateAttempt({ kind, authorizedAt, url });
    }
    invalidateReads();
  });

  const downloadHelper = (name: string) => run("helper", async () => {
    const blob = await fetchChatgptHelper(name);
    if (!mounted.current) return;
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = name;
    try {
      document.body.appendChild(anchor);
      anchor.click();
    } finally {
      anchor.remove();
      URL.revokeObjectURL(url);
    }
  });

  const runAccountAction = (action: keyof typeof accountActions) => run(action, async () => {
    if (action === "refresh") setOverlay(undefined);
    try {
      await accountActions[action]();
      if (mounted.current && action === "cancel") updateAttempt(null);
    } finally {
      const next = await loadStatus(true);
      if ((action === "cancel" || action === "disconnect") && next && !pending(next)) updateAttempt(null);
      if (mounted.current && action === "disconnect") await callbacks.current.onProvidersChanged?.();
    }
    if (mounted.current && action !== "cancel") toast.success(t(`chatgpt.toast.${action}_success`));
  });

  const copyText = async (text: string) => {
    try {
      await copyToClipboard(text);
      toast.success(t("chatgpt.toast.copy_success"));
      return true;
    } catch {
      toast.error(t("chatgpt.toast.copy_failed"));
      return false;
    }
  };

  const wrapContent = (content: ReactNode) => {
    if (typeof open !== "boolean") return content;
    return (
      <Dialog open={open} onOpenChange={(next) => onOpenChange?.(next)}>
        <DialogContent {...returnFocus} className="max-h-[90dvh] grid-cols-1 overflow-y-auto sm:max-w-xl">
          <DialogHeader className="pr-8 text-left">
            <DialogTitle>{t("chatgpt.title")}</DialogTitle>
            <DialogDescription className="sr-only">{t("chatgpt.description")}</DialogDescription>
          </DialogHeader>
          {content}
        </DialogContent>
      </Dialog>
    );
  };

  if (loadError !== null) {
    return wrapContent(
      <ErrorState
        title={t("chatgpt.load_failed")}
        message={loadError}
        retryLabel={t("chatgpt.retry")}
        onRetry={() => void loadStatus()}
      />
    );
  }

  if (!status) {
    return wrapContent(
      <div role="status" aria-busy="true" className="flex items-center gap-1.5 py-1.5 text-sm text-muted-foreground">
        <Spinner aria-label={t("chatgpt.loading")} />
        <span>{t("chatgpt.loading")}</span>
      </div>
    );
  }

  const statusValue = status.status || (status.connected ? "connected" : "disconnected");
  const disabled = !status.enabled || statusValue === "disabled";
  const hasAccount = !disabled && statusValue !== "disconnected";
  const reauthorize = statusValue === "reauthorize";
  const syncOnly = statusValue === "restricted" || statusValue === "exhausted";
  const canRefresh = ["connected", "limited", "refresh_failed", "sync_failed"].includes(statusValue);
  const canSync = canRefresh || syncOnly;
  const canConnect = !disabled && !attempt && (statusValue === "disconnected" || reauthorize);
  const hideDisconnectedMark = statusValue === "disconnected" && Boolean(attempt);
  const known = Object.hasOwn(statusMarks, statusValue) ? statusValue as ChatgptStatusValue : null;
  const markStatus = known ? statusMarks[known] : "unknown";
  const statusLabel = known ? t(`chatgpt.status.${known}`) : statusValue;
  const stateHint = !disabled && known && known !== "connected" && known !== "disconnected"
    ? t(`chatgpt.${known}_hint`)
    : null;

  const origin = typeof window !== "undefined" ? window.location.origin : "";
  const models = status.models ?? [];
  const syncedAt = formatTimestamp(status.synced_at, i18n.language);
  const lastError = status.events?.find(event => event.code && event.action.startsWith("upstream_"));
  const retryAt = (statusValue === "limited" || statusValue === "temporary") && Date.parse(status.retry_at) > Date.now()
    ? formatTimestamp(status.retry_at, i18n.language)
    : null;
  const actionDisabled = busyAction !== null || savingAffinity;
  const hasValidCatalog = hasAccount && status.connected && !syncOnly && !reauthorize && models.length > 0;
  const currentAccount = open !== false && accountReady && hasAccount && status.connected &&
    !reauthorize && usableTimestamp(status.authorized_at);
  const concurrencySettings = currentAccount ? status.concurrency_settings : undefined;
  const showFast = hasAccount && status.connected && status.authorized_at;
  const canTestFast = showFast && statusValue === "connected" &&
    !status.syncing && !pending(status) && models.length > 0;
  const upstream = models.find(model => model.id === fastTarget)?.id ?? models[0]?.id;
  const testFast = () => run("fast", async () => {
    if (!canTestFast || !upstream) return;
    const { fast_status } = await testChatgptFast(upstream, status.authorized_at);
    const next = await loadStatus();
    if (next?.authorized_at !== status.authorized_at) return;
    const message = `${upstream} · Fast: ${t(`chatgpt.fast.status.${fast_status}`)}`;
    if (fast_status === "verified") toast.success(message);
    else toast.info(message);
  });

  const localLabel = reauthorize ? "chatgpt.local.reauthorize_local" : "chatgpt.local.connect";
  const pairLabel = reauthorize ? "chatgpt.reauthorize" : "chatgpt.connect";
  const connectButton = (kind: Start, label: string) => {
    const connecting = busyAction === kind;
    const progress = t(kind === "local" ? "chatgpt.local.connecting" : "chatgpt.connecting");
    return (
      <Button
        type="button"
        size="sm"
        variant={kind === "pair" && status.local_login ? "outline" : "default"}
        disabled={actionDisabled}
        onClick={() => void start(kind)}
      >
        {connecting && <Spinner aria-label={progress} />}
        {connecting ? progress : label}
      </Button>
    );
  };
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

  const backup = encryptionMode && (
    <Collapsible>
      <CollapsibleTrigger asChild>
        <Button type="button" variant="ghost" size="sm" className="w-full justify-start">
          <Info aria-hidden="true" />
          {t("chatgpt.encryption.backup_help")}
        </Button>
      </CollapsibleTrigger>
      <CollapsibleContent className="space-y-1.5 px-3 py-1.5 text-xs leading-relaxed [overflow-wrap:anywhere]">
        <p className="font-medium">{t("chatgpt.encryption.label")} · {t(`chatgpt.encryption.${encryptionMode}`)}</p>
        <p className="text-muted-foreground">{t(`chatgpt.encryption.${encryptionMode}_hint`)}</p>
      </CollapsibleContent>
    </Collapsible>
  );
  const refreshFailed = statusValue === "refresh_failed";
  const refresh = canRefresh && (
    <Button
      type="button"
      size="sm"
      variant={refreshFailed ? "outline" : "ghost"}
      className={refreshFailed ? undefined : "w-full justify-start"}
      disabled={actionDisabled}
      onClick={() => void runAccountAction("refresh")}
    >
      {busyAction === "refresh" ? <Spinner /> : <RefreshCw aria-hidden="true" />}
      {t(busyAction === "refresh" ? "chatgpt.actions.refreshing" : "chatgpt.actions.refresh")}
    </Button>
  );
  const body = (
    <div className="min-w-0 space-y-(--space-inset)">
      {!hideDisconnectedMark || (hasAccount && status.email) ? (
        <div className="flex items-center justify-between gap-3">
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5">
            {!hideDisconnectedMark ? <StatusMark status={markStatus} label={statusLabel} /> : null}
            {hasAccount && status.email ? (
              <span className="break-all text-sm font-medium">{status.email}</span>
            ) : null}
          </div>
          {hasAccount && (
            <Popover open={overlay === "more"} onOpenChange={next => setOverlay(next ? "more" : undefined)}>
              <PopoverTrigger asChild>
                <Button ref={moreButton} type="button" variant="ghost" size="icon" className="shrink-0" aria-label={t("chatgpt.actions.more")}>
                  <Ellipsis aria-hidden="true" />
                </Button>
              </PopoverTrigger>
              <PopoverContent
                align="end"
                onCloseAutoFocus={event => { if (overlay === "disconnect") event.preventDefault(); }}
                className="inset-menu max-h-[var(--radix-popover-content-available-height)] w-60 max-w-[calc(100vw-var(--space-block))] overflow-auto p-(--frame-pad) [&_button]:rounded-(--inner-radius)"
              >
                {!refreshFailed && refresh}
                {backup}
                {((canRefresh && !refreshFailed) || encryptionMode) && <div className="-mx-(--frame-pad) my-(--space-micro) border-t" />}
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={actionDisabled}
                  className="w-full justify-start text-destructive hover:bg-destructive/10 hover:text-destructive"
                  onClick={() => setOverlay("disconnect")}
                >
                  <Unlink aria-hidden="true" />
                  {t("chatgpt.actions.disconnect")}
                </Button>
              </PopoverContent>
            </Popover>
          )}
        </div>
      ) : null}
      {stateHint ? (
        <div role="status" className="inset-surface space-y-3 rounded-md bg-muted/60 p-3 text-sm leading-relaxed">
          <p>{stateHint}</p>
          {retryAt && <p>{t("chatgpt.fields.retry_at", { time: retryAt })}</p>}
          {refreshFailed && refresh}
        </div>
      ) : null}

      {hasAccount && (status.concurrency != null || concurrencySettings) && (
        <div className="flex flex-wrap items-center justify-between gap-1.5 text-xs text-muted-foreground">
          {status.concurrency != null && (
            <p>{status.concurrency === 0
              ? t("chatgpt.local_load_unlimited", { active: status.active ?? 0 })
              : t("chatgpt.local_load", {
                  active: status.active ?? 0, capacity: status.concurrency,
                  queued: status.queued ?? 0, queueSize: status.queue_size ?? 0,
                })}</p>
          )}
          {concurrencySettings && (
            <ChatgptConcurrencyDialog
              key={`${status.provider_id}:${status.authorized_at}`}
              authorizedAt={status.authorized_at}
              settings={concurrencySettings}
              disabled={actionDisabled}
              refreshAccount={loadStatus}
            />
          )}
        </div>
      )}
      {hasAccount && lastError && (
        <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">
          {t("chatgpt.last_error", { time: formatTimestamp(lastError.time, i18n.language) })}{" "}
          <code>{[lastError.code, lastError.param, lastError.request_id].filter(Boolean).join(" · ")}</code>
        </p>
      )}

      {!disabled && status.syncing ? (
        <p role="status" className="flex items-center gap-1.5 text-xs text-muted-foreground">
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
          <div className="inset-surface space-y-3 rounded-md border bg-muted/40 p-3">
            <div className="flex items-start gap-1.5">
              <Spinner aria-label={t("chatgpt.local.waiting")} className="mt-0.5" />
              <div className="min-w-0">
                <p className="text-sm font-medium">{t("chatgpt.local.title")}</p>
                <p className="text-xs text-muted-foreground">{t("chatgpt.local.desc")}</p>
              </div>
            </div>
            <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5">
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
            <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
              <p role="status" className="text-xs text-muted-foreground">
                {t("chatgpt.local.waiting")}
              </p>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={actionDisabled}
                onClick={() => void runAccountAction("cancel")}
              >
                {t("chatgpt.pairing.cancel")}
              </Button>
            </div>
          </div>
        ) : null}

        {pairing ? (
          <ChatGptPairingSteps
            command={command}
            code={pairing.kind === "pair" ? pairing.code : undefined}
            started={pairing.kind === "claimed"}
            remaining={remaining}
            helperOs={helperOs}
            helperArch={helperArch}
            helperName={helperName}
            helperAvailable={helperAvailable}
            helperBusy={busyAction === "helper"}
            disabled={actionDisabled}
            cancelling={busyAction === "cancel"}
            retrying={busyAction === "pair"}
            onHelperOsChange={setHelperOs}
            onHelperArchChange={setHelperArch}
            onDownload={() => void downloadHelper(helperName)}
            onCopy={copyText}
            onRetry={() => void start("pair")}
            onCancel={() => void runAccountAction("cancel")}
          />
        ) : null}

      {canConnect && (
        <div className={status.local_login ? "flex flex-wrap items-center gap-x-3 gap-y-1.5" : undefined}>
          {status.local_login && connectButton("local", t(localLabel))}
          {connectButton("pair", t(status.local_login ? "chatgpt.use_helper" : pairLabel))}
        </div>
      )}

      {hasAccount && (hasValidCatalog || canSync) ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          {hasValidCatalog ? (
            <Button
              type="button"
              size="sm"
              disabled={actionDisabled}
              onClick={() => setOverlay("setup")}
            >
              <Zap className="size-3.5" aria-hidden="true" />
              {t("chatgpt.quick_setup.open")}
            </Button>
          ) : null}
          {canSync ? (
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={actionDisabled || status.syncing}
              onClick={() => void runAccountAction("sync")}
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
        </div>
      ) : null}

      {hasAccount ? (
        <AlertDialog open={overlay === "disconnect"} onOpenChange={next => setOverlay(next ? "disconnect" : undefined)}>
          <AlertDialogContent onCloseAutoFocus={() => moreButton.current?.focus()}>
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
                onClick={() => void runAccountAction("disconnect")}
              >
                {busyAction === "disconnect"
                  ? t("chatgpt.disconnect_dialog.confirming")
                  : t("chatgpt.disconnect_dialog.confirm")}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      ) : null}

      {currentAccount && status.provider_id > 0 && (
          <ChatgptSessionAffinitySuggestion
            key={`${status.provider_id}:${status.authorized_at}`}
            providerId={status.provider_id}
            authorizedAt={status.authorized_at}
            disabled={actionDisabled}
            saving={savingAffinity}
            onSavingChange={setSavingAffinity}
            refreshAccount={loadStatus}
          />
        )}

      {!hasAccount && backup}
      {hasAccount && (models.length > 0 || (!status.syncing && statusValue === "connected")) && (
        <section className="space-y-3 border-t pt-(--space-inset)">
          <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
            <h3 className="flex items-center gap-1.5 text-sm font-semibold">
              {t("chatgpt.models.title")}
              <Badge variant="secondary" className="tabular-nums">{models.length}</Badge>
            </h3>
            {syncedAt && (
              <time dateTime={status.synced_at} className="text-xs text-muted-foreground">
                {t("chatgpt.models.synced", { time: syncedAt })}
              </time>
            )}
          </div>
          {models.length ? (
            <>
              <ul className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,8.75rem),1fr))] gap-x-3 gap-y-1.5 text-sm">
                {models.map(model => (
                  <li key={model.id} title={model.id} className="flex items-baseline gap-1.5 [overflow-wrap:anywhere]">
                    <span aria-hidden="true" className="mt-[0.5em] size-1.5 shrink-0 self-start rounded-full bg-muted-foreground/50" />
                    <div>
                      <span>{model.name || model.id}</span>
                      <p className="text-xs text-muted-foreground">Fast: {t(`chatgpt.fast.status.${model.fast_status ?? "unknown"}`)}</p>
                    </div>
                  </li>
                ))}
              </ul>
              {hasValidCatalog && (
                <p className="text-xs leading-relaxed text-muted-foreground">{t("chatgpt.models.hint")}</p>
              )}
            </>
          ) : (
            <p className="text-sm text-muted-foreground">{t("chatgpt.models.empty")}</p>
          )}
        </section>
      )}

      {showFast && (
        <section className="space-y-2 border-t pt-3 text-sm">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="font-semibold">Fast</h3>
            {status.fast_concurrency != null && <span className="text-xs text-muted-foreground">
              {status.fast_concurrency === 0
                ? t("chatgpt.fast.load_unlimited", { active: status.fast_active ?? 0 })
                : t("chatgpt.fast.load", { active: status.fast_active ?? 0, capacity: status.fast_concurrency })}
            </span>}
            {canTestFast && (
              <AlertDialog key={status.authorized_at}>
                <AlertDialogTrigger asChild>
                  <Button variant="outline" size="sm" disabled={actionDisabled}>
                    {busyAction === "fast" && <Spinner />}{t("chatgpt.fast.test")}
                  </Button>
                </AlertDialogTrigger>
                <AlertDialogContent className="grid-cols-1">
                  <AlertDialogHeader>
                    <AlertDialogTitle>{t("chatgpt.fast.test")}</AlertDialogTitle>
                    <AlertDialogDescription>{t("chatgpt.fast.cost")}</AlertDialogDescription>
                  </AlertDialogHeader>
                  <Select value={upstream} onValueChange={setFastTarget}>
                    <SelectTrigger className="w-full min-w-0" aria-label={t("chatgpt.models.title")}><SelectValue /></SelectTrigger>
                    <SelectContent>
                      {models.map(model => <SelectItem key={model.id} value={model.id}>{model.id}</SelectItem>)}
                    </SelectContent>
                  </Select>
                  <AlertDialogFooter>
                    <AlertDialogCancel>{t("common:actions.cancel")}</AlertDialogCancel>
                    <AlertDialogAction disabled={actionDisabled || !upstream} onClick={testFast}>
                      {t("chatgpt.fast.confirm")}
                    </AlertDialogAction>
                  </AlertDialogFooter>
                </AlertDialogContent>
              </AlertDialog>
            )}
          </div>
          <ChatgptFastStats key={status.authorized_at} authorizedAt={status.authorized_at}
            refreshAccount={() => loadStatus(true)} />
        </section>
      )}
      {hasAccount ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 border-t pt-3 text-sm">
          <a
            href={CHATGPT_USAGE_URL}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex min-h-8 items-center gap-1.5 text-primary underline-offset-4 hover:underline"
          >
            {t("chatgpt.links.usage")}
            <ExternalLink aria-hidden="true" className="size-3.5" />
          </a>
          <a href="/analytics/chatgpt" className="inline-flex min-h-8 items-center gap-1.5 text-primary underline-offset-4 hover:underline">
            <ChartColumn aria-hidden="true" className="size-3.5" />
            {t("chatgpt.links.analytics")}
          </a>
        </div>
      ) : null}
    </div>
  );

  return (
    <>
      {wrapContent(body)}
      {hasValidCatalog ? (
        <ChatgptQuickSetupDialog
          open={overlay === "setup"}
          status={status}
          onOpenChange={next => setOverlay(next ? "setup" : undefined)}
        />
      ) : null}
    </>
  );
}
