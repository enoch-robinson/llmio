import { useCallback, useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import {
  AlertTriangle,
  CircleHelp,
  ChevronDown,
  Database,
  HardDrive,
  Loader2,
  Minimize2,
  MoreHorizontal,
  Pause,
  Play,
  RotateCcw,
  Square,
} from "lucide-react"
import { toast } from "sonner"

import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"
import { ErrorState, ListSkeleton } from "@/components/state-views"
import { HelpPopover } from "@/components/help-popover"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "@/components/ui/card"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Meter } from "@/components/ui/meter"
import { Switch } from "@/components/ui/switch"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import {
  getCompression,
  pauseCompression,
  reclaimStorage,
  rollbackCompression,
  runCompression,
  stopReclaim,
  updateCompressionPolicy,
  updateReclaimPolicy,
  vacuumStorage,
  type CompressionStatus,
} from "@/lib/api"
import {
  estimateReclaim,
  estimateRowsSec,
  estimateVacuumSec,
  hasRoomForVacuum,
  MIGRATE_ROWS_PER_SEC,
  ROLLBACK_ROWS_PER_SEC,
  vacuumNeedBytes,
} from "@/lib/compression"
import { formatBytes, formatDurationMs } from "@/lib/format"
import { cn } from "@/lib/utils"

const RUNNING_POLL_MS = 2000
type Start = "run" | "rollback" | "reclaim" | "vacuum"
type Action = Start | "pause" | "stop"
type EditablePolicy = CompressionStatus["policy" | "reclaim_policy"]

function errorText(err: unknown) {
  return err instanceof Error ? err.message : String(err)
}

function useMaintenance() {
  const { t } = useTranslation("config", { keyPrefix: "compression" })
  const [status, setStatus] = useState<CompressionStatus | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const current = useRef<Promise<CompressionStatus> | null>(null)
  const [starting, setStarting] = useState<Start>()
  const [busy, setBusy] = useState(false)
  const [confirmation, show] = useState<{ action: Start } | null>(null)
  const setConfirmation = (action: Start | null) => show(action && { action })
  const [continuous, setContinuous] = useState(true)

  const load = useCallback(async (poll = false) => {
    if (poll && current.current) return
    const request = getCompression()
    current.current = request
    setLoadError(null)
    try {
      const next = await request
      if (current.current !== request) return
      setStatus(next)
      // 启动回执可能早于后台任务；至少等一次成功的轮询再判定已结束。
      if (poll) setStarting(undefined)
    } catch (err) {
      if (current.current === request) setLoadError(errorText(err))
    } finally {
      if (current.current === request) current.current = null
    }
  }, [])

  useEffect(() => {
    void load()
    return () => { current.current = null }
  }, [load])

  const watching = !!starting || status?.running || status?.reclaiming
  useEffect(() => {
    if (!watching || busy) return
    const id = window.setInterval(() => void load(true), RUNNING_POLL_MS)
    return () => window.clearInterval(id)
  }, [watching, busy, load])

  const noBackup = status !== null && status.backup.source !== "manual"
  async function perform(action: Action) {
    if (busy) return
    const commands = {
      run: {
        request: () => runCompression({ full: false, acknowledge_no_backup: noBackup }),
        success: "started",
        failure: "start_failed",
      },
      rollback: { request: rollbackCompression, success: "rollback_started", failure: "rollback_failed" },
      pause: { request: pauseCompression, success: "paused", failure: "pause_failed" },
      reclaim: { request: () => reclaimStorage(continuous), success: "reclaim_started", failure: "reclaim_failed" },
      vacuum: { request: vacuumStorage, success: "vacuum_started", failure: "vacuum_failed" },
      stop: { request: stopReclaim, success: "reclaim_stopped", failure: "reclaim_stop_failed" },
    } as const
    const { request, success, failure } = commands[action]
    setBusy(true)
    try {
      await request()
      setStarting(action === "pause" || action === "stop" ? undefined : action)
      toast.success(t(`toast.${success}`))
      show(current => current === confirmation ? null : current)
      await load()
    } catch (err) {
      toast.error(t(`toast.${failure}`, { message: errorText(err) }))
    } finally {
      setBusy(false)
    }
  }

  const backupText = status && t(`backup.${status.backup.source}`, { defaultValue: status.backup.source })
  const storageKind = status?.reclaiming_kind === "vacuum" ? "vacuum" : "reclaim"
  const view = status && {
    ...status,
    phase: status.running ? "running" : status.state.status,
    storage: status.reclaiming ? storageKind : starting === "vacuum" || starting === "reclaim" ? starting : null,
    freeBytes: status.db ? status.db.freelist_count * status.db.page_size : null,
    noBackup,
    backupText,
    backupDetail: [backupText, status.backup.path].filter(Boolean).join(" · "),
  } as const
  const actions = { busy, perform, confirmation, setConfirmation, continuous, setContinuous }
  return { view, loading: !status && loadError === null, loadError, load, actions }
}

type Maintenance = ReturnType<typeof useMaintenance>
type View = NonNullable<Maintenance["view"]>

export function CompressionCard() {
  const { t } = useTranslation(["config", "common"])
  const { view, loading, loadError, load, actions } = useMaintenance()
  const { busy, perform, confirmation, setConfirmation } = actions
  const [editing, setEditing] = useState<EditablePolicy | null>(null)
  const [moreOpen, setMoreOpen] = useState(false)
  const ready = !loadError && view

  return (
    <Card>
      <CardHeader className="gap-0">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <CardTitle className="text-sm font-medium">{t("compression.title")}</CardTitle>
            <HelpPopover label={t("compression.title")}>{t("compression.desc")}</HelpPopover>
            {view && view.phase !== "idle" && <StatusBadge view={view} />}
          </div>
          {ready && (
            <div className="flex flex-wrap items-center gap-1">
              {(["policy", "reclaim_policy"] as const).map(key => (
                <Button
                  key={key}
                  variant="ghost"
                  size="sm"
                  className="h-7 px-2 text-xs"
                  onClick={() => setEditing(ready[key])}
                >
                  {t(key === "policy" ? "compression.edit_policy" : "compression.reclaim.policy_edit")}
                </Button>
              ))}
            </div>
          )}
        </div>
      </CardHeader>
      <CardContent className="space-y-3">
        {loading ? (
          <ListSkeleton label={t("common:loading")} rows={3} />
        ) : loadError ? (
          <ErrorState
            title={t("compression.load_failed")}
            message={loadError}
            retryLabel={t("retry")}
            onRetry={() => void load()}
          />
        ) : view && (
          <div className="space-y-3">
            <Measurements view={view} />
            <StorageActions view={view} confirm={setConfirmation} onStop={() => void perform("stop")} />
            <BackupSummary view={view} />
            <CompressionDiagnostics view={view} />
          </div>
        )}
      </CardContent>
      {ready && (
        <CardFooter className="flex flex-col items-stretch gap-3">
          <div className="flex flex-wrap items-center gap-2 max-sm:[&>button]:grow">
            <Button onClick={() => setConfirmation("run")} disabled={busy || ready.running}>
              {ready.running ? <Loader2 className="size-4 animate-spin" /> : <Play className="size-4" />}
              {t(ready.running ? "compression.running" : "compression.start")}
            </Button>
            {ready.running && (
              <Button variant="outline" onClick={() => void perform("pause")} disabled={busy}>
                <Pause className="size-4" />
                {t("compression.pause")}
              </Button>
            )}
            <Button
              variant="outline"
              size="sm"
              className="sm:ml-auto"
              aria-expanded={moreOpen}
              onClick={() => setMoreOpen(!moreOpen)}
            >
              <MoreHorizontal className="size-4" />
              {t("compression.more_actions")}
            </Button>
          </div>
          {moreOpen && (
            <div className="flex flex-wrap items-center gap-2 border-t border-dashed border-border pt-2">
              <Button
                variant="outline"
                size="sm"
                className="text-status-critical-ink"
                onClick={() => setConfirmation("rollback")}
                disabled={busy || ready.running || ready.db?.framed_rows === 0}
              >
                <RotateCcw className="size-4" />
                {t("compression.rollback")}
              </Button>
            </div>
          )}
        </CardFooter>
      )}
      {editing && (
        <PolicyDialog policy={editing} onClose={() => setEditing(null)} onSaved={load} />
      )}
      {view && confirmation && (
        <Dialog open onOpenChange={() => setConfirmation(null)}>
          <DialogContent className="max-h-[90dvh] overflow-y-auto">
            <ActionDetails action={confirmation.action} view={view} actions={actions} />
          </DialogContent>
        </Dialog>
      )}
    </Card>
  )
}

function ActionDetails({ action, view, actions }: { action: Start; view: View; actions: Maintenance["actions"] }) {
  const { t } = useTranslation("config", { keyPrefix: "compression" })
  const { t: common } = useTranslation("common")
  const { continuous, setContinuous, perform, busy } = actions
  const { db, freeBytes, noBackup, backupDetail } = view
  const prefix = ({ run: "run_", rollback: "rollback_", reclaim: "reclaim.", vacuum: "vacuum." } as const)[action]
  const unprotected = action === "run" && noBackup
  const duration = (seconds: number) => formatDurationMs(seconds * 1000)
  const flow: string[] = []
  const cost: string[] = []
  let warning

  if (action === "run" || action === "rollback") {
    const run = action === "run"
    const rows = run ? db?.pending_rows : db?.framed_rows
    const rate = run ? MIGRATE_ROWS_PER_SEC : ROLLBACK_ROWS_PER_SEC
    flow.push(t(`${action}_step_1`), t(`${action}_step_2`))
    if (run) {
      flow.push(t("run_step_3"), t("run_step_4"))
      cost.push(t("run_cost_1"), t("run_cost_2"))
      warning = unprotected && (
        <>
          <p className="font-medium">{t("no_backup_title")}</p>
          <p>{t("no_backup_desc")}</p>
          <p className="reading break-all">{backupDetail}</p>
          <p>{t("no_backup_hint")}</p>
        </>
      )
    } else {
      cost.push(t("rollback_reset"))
      warning = <p>{t("rollback_warn")}</p>
    }
    if (rows && rows > 0) {
      flow.push(t(`${action}_eta`, {
        eta: duration(estimateRowsSec(rows, rate)),
        rows: rows.toLocaleString(),
        rate: rate.toLocaleString(),
      }))
    }
  } else if (action === "reclaim") {
    flow.push(t(continuous ? "reclaim.step_continuous" : "reclaim.step_1"))
    if (db && freeBytes !== null && freeBytes > 0) {
      const plan = estimateReclaim(db.freelist_count, continuous)
      flow.push(t(continuous ? "reclaim.eta_continuous" : "reclaim.eta", {
        size: formatBytes(freeBytes),
        rounds: plan.rounds,
        eta: duration(plan.seconds),
      }))
    }
    cost.push(t(continuous ? "reclaim.warn_continuous" : "reclaim.warn"), t("reclaim.why"))
  } else {
    flow.push(t("vacuum.step_1"), t("vacuum.step_2"))
    if (db && db.file_size > 0) {
      flow.push(t("vacuum.eta", {
        size: formatBytes(db.file_size),
        eta: duration(estimateVacuumSec(db.file_size)),
        need: formatBytes(vacuumNeedBytes(db.file_size)),
        free: formatBytes(db.disk_free_bytes),
      }))
    }
    cost.push(t("vacuum.warn"), t("vacuum.why"))
    warning = <p>{t("vacuum.unstoppable")} {t("vacuum.backup_hint")}</p>
  }

  return (
    <>
      <DialogHeader>
        <DialogTitle>{t(`${prefix}title`)}</DialogTitle>
        <DialogDescription>{t(`${prefix}desc`)}</DialogDescription>
      </DialogHeader>
      <div className="space-y-3">
        <div className="space-y-1.5">
          <p className="text-xs font-medium">{t(`${prefix}flow_title`)}</p>
          <ol className="space-y-1.5">
            {flow.filter(Boolean).map((step, i) => (
              <li key={i} className="flex gap-2 text-xs">
                <span className="reading shrink-0 text-muted-foreground/70">{i + 1}.</span>
                <span className="min-w-0 text-muted-foreground">{step}</span>
              </li>
            ))}
          </ol>
        </div>
        <div className="space-y-1.5">
          <p className="text-xs font-medium">{t(`${prefix}cost_title`)}</p>
          <ul className="space-y-1.5">
            {cost.filter(Boolean).map((item, i) => (
              <li key={i} className="min-w-0 text-xs text-muted-foreground">{item}</li>
            ))}
          </ul>
        </div>
        {action === "reclaim" && (
          <div className="inset-surface flex items-start justify-between gap-3 rounded-md border p-3">
            <div className="space-y-1">
              <FieldLabel
                htmlFor="reclaim-continuous"
                label={t("reclaim.continuous")}
                help={t("reclaim.continuous_help")}
              />
              <p className="text-[11px] text-muted-foreground">{t("reclaim.continuous_hint")}</p>
            </div>
            <Switch id="reclaim-continuous" checked={continuous} onCheckedChange={setContinuous} />
          </div>
        )}
        {warning && (
          <div className="inset-surface flex items-start gap-1.5 rounded-md border border-status-critical/40 bg-status-critical/5 px-3 py-1.5">
            <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-critical-ink" aria-hidden="true" />
            <div className="min-w-0 space-y-1 text-xs">{warning}</div>
          </div>
        )}
      </div>
      <DialogFooter>
        <Button variant="outline" onClick={() => actions.setConfirmation(null)}>
          {common("actions.cancel")}
        </Button>
        <Button variant={warning ? "destructive" : "default"} onClick={() => void perform(action)} disabled={busy}>
          {t(unprotected ? "no_backup_confirm" : `${prefix}confirm`)}
        </Button>
      </DialogFooter>
    </>
  )
}

function StatusBadge({ view: { phase, running } }: { view: View }) {
  const { t } = useTranslation("config")
  const tone = running || phase === "done"
    ? "border-status-good/40 text-status-good-ink"
    : phase === "failed"
      ? "border-status-critical/40 text-status-critical-ink"
      : phase === "paused" ? "border-status-warning/40 text-status-warning-ink" : "border-border text-muted-foreground"
  return (
    <Badge variant="outline" className={cn("gap-1 font-normal", tone)}>
      {running && <Loader2 className="size-3 animate-spin" />}
      {running && <Database className="size-3" />}
      {t(`compression.status.${phase}`, { defaultValue: phase })}
    </Badge>
  )
}

function CompressionProgress({ view: { phase, state, db } }: { view: View }) {
  const { t } = useTranslation("config", { keyPrefix: "compression" })
  const { total_rows: total, scanned: done, skipped } = state
  const unknown = {
    running: "progress_measuring",
    paused: "progress_unknown_paused",
    failed: "progress_failed_unknown",
    done: "progress_done_empty",
    idle: null,
  } as const
  const fallback = unknown[phase]
  const measured = !!fallback && total > 0
  const percent = measured ? Math.min(Math.round(done / total * 100), 100) : 0

  function progressText() {
    if (measured) return t("progress_value", { done: done.toLocaleString(), total: total.toLocaleString() })
    if (fallback) return t(fallback)
    if (!db) return t("progress_unreadable")
    return db.pending_rows > 0 ? t("progress_pending", { rows: db.pending_rows.toLocaleString() }) : t("progress_none")
  }

  return (
    <div className="space-y-1.5">
      <div className="flex flex-wrap items-baseline gap-x-2 text-xs">
        <span className="text-muted-foreground">{t("progress")}</span>
        <span className={measured ? "reading font-medium" : "text-muted-foreground"}>{progressText()}</span>
        {measured && skipped > 0 && (
          <span className="text-muted-foreground">{t("skipped_value", { n: skipped.toLocaleString() })}</span>
        )}
      </div>
      {measured && <Meter value={percent} trackLabel={t("progress_label", { percent })} />}
      {phase === "failed" && state.last_error && (
        <p className="reading text-xs break-all text-status-critical-ink">
          {t("failed_after", { n: state.attempts })}: {state.last_error}
        </p>
      )}
    </div>
  )
}

function Measurements({ view }: { view: View }) {
  const { t } = useTranslation("config", { keyPrefix: "compression" })
  const { db, state, phase, freeBytes, sqlite } = view
  const original = state.bytes_total
  const ratio = original > 0 && db && db.file_size > 0 ? original / db.file_size : null
  const idle = phase === "idle"
  const noPending = idle && db?.pending_rows === 0

  return (
    <>
      {!noPending && <CompressionProgress view={view} />}
      {db?.stale && (
        <p className="text-xs text-status-warning-ink">
          {t("db_stale", { time: new Date(db.stats_at).toLocaleTimeString() })}
        </p>
      )}
      <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
        <Reading
          label={t("stored")}
          value={db ? formatBytes(db.file_size) : "—"}
          help={t(db ? "stored_hint" : "db_unavailable")}
        />
        {db && freeBytes !== null && (
          <>
            <Reading
              label={t("reclaimable")}
              value={formatBytes(freeBytes)}
              help={t(db.auto_vacuum === 0 ? "reclaimable_hint_off" : "reclaimable_hint_on")}
            />
            <Reading
              label={t("rows")}
              value={noPending && !db.framed_rows ? t("progress_none") : t("rows_value", {
                pending: db.pending_rows.toLocaleString(),
                framed: db.framed_rows.toLocaleString(),
              })}
              help={t("rows_hint")}
            />
          </>
        )}
      </div>
      {idle && db && (noPending || original === 0) && (
        <p className="text-xs text-muted-foreground">{t(noPending ? "progress_start_note" : "original_unmeasured")}</p>
      )}
      {original > 0 && (
        <div className={cn("grid grid-cols-1 gap-3", ratio && "md:grid-cols-2")}>
          <Reading label={t("original")} value={formatBytes(original)} help={t("original_hint")} />
          {ratio && (
            <Reading
              label={t("ratio")}
              value={`${ratio.toFixed(1)}×`}
              help={t("ratio_hint")}
              hint={phase === "running" ? t("ratio_running") : undefined}
            />
          )}
        </div>
      )}
      {sqlite && (sqlite.waiting > 0 || sqlite.billing_queue > 0) && (
        <p className="text-[11px] text-status-warning-ink">
          {t("diagnostics.backlog_summary", {
            waiting: sqlite.waiting,
            logs: sqlite.billing_queue,
          })}
        </p>
      )}
      {sqlite && sqlite.billing_failures > 0 && (
        <p className="text-[11px] text-status-critical-ink">
          {t("diagnostics.failure_summary", { logs: sqlite.billing_failures })}
        </p>
      )}
    </>
  )
}

function StorageActions({ view, confirm, onStop }: {
  view: View
  confirm: (action: Start) => void
  onStop: () => void
}) {
  const { t } = useTranslation("config", { keyPrefix: "compression" })
  const { db, running, storage, freeBytes, reclaim, reclaim_policy: policy, reclaim_stopping: stopping } = view
  const size = freeBytes !== null && freeBytes > 0 ? formatBytes(freeBytes) : null
  const actions = [
    {
      kind: "reclaim",
      icon: HardDrive,
      label: size ? t("reclaim.button", { size }) : t("reclaim.button_bare"),
      tone: "text-status-warning-ink",
      blocked: running ? "busy_migration"
        : !db ? "no_stats"
        : db.auto_vacuum !== 2 ? "no_auto_vacuum"
        : db.freelist_count === 0 ? "nothing" : null,
    },
    {
      kind: "vacuum",
      icon: Minimize2,
      label: t("vacuum.button"),
      tone: "text-status-critical-ink",
      blocked: !db ? "no_stats" : hasRoomForVacuum(db.file_size, db.disk_free_bytes) ? null : "no_space",
    },
  ] as const

  return (
    <div className="space-y-2 border-t border-dashed border-border pt-2">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-0.5">
          <div className="flex flex-wrap items-baseline gap-x-2 text-xs">
            {storage && (
              <span className="flex items-center gap-1 text-status-good-ink">
                <Loader2 className="size-3 animate-spin" />
                {t(storage === "reclaim" && stopping ? "reclaim.stopping" : `${storage}.running`)}
              </span>
            )}
            <span className="text-[11px] text-muted-foreground">
              {policy.enabled ? t("reclaim.auto_on", {
                size: formatBytes(policy.min_bytes),
                min: Math.round(policy.check_interval_sec / 60),
              }) : t("reclaim.policy_off")}
            </span>
          </div>
          {reclaim.last_error && (
            <p className="reading text-[11px] break-all text-status-critical-ink">{reclaim.last_error}</p>
          )}
          {actions.map(({ kind, blocked }) => blocked && (
            <p key={kind} className="text-[11px] text-muted-foreground">
              {t(`${kind}.blocked.${blocked}`, { defaultValue: blocked })}
            </p>
          ))}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {storage === "reclaim" && (
            <Button variant="outline" size="sm" onClick={onStop} disabled={stopping}>
              {stopping ? <Loader2 className="size-4 animate-spin" /> : <Square className="size-4" />}
              {t(stopping ? "reclaim.stopping" : "reclaim.stop")}
            </Button>
          )}
          {actions.map(({ kind, blocked, icon: Icon, label }) => (
            <Button
              key={kind}
              variant="outline"
              size="sm"
              onClick={() => confirm(kind)}
              disabled={!!storage || !!blocked}
            >
              {storage === kind ? <Loader2 className="size-4 animate-spin" /> : <Icon className="size-4" />}
              {storage === kind ? t(`${kind}.running`) : label}
            </Button>
          ))}
        </div>
      </div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px]">
        {size && actions.map(({ kind, blocked, tone }) => !blocked && (
          <span key={kind} className={tone}>{t(`${kind}.risk_short`)}</span>
        ))}
      </div>
    </div>
  )
}

function BackupSummary({ view }: { view: View }) {
  const { t } = useTranslation("config", { keyPrefix: "compression" })
  const { noBackup, backupText, backupDetail, policy } = view
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 border-t border-dashed border-border pt-2 text-xs">
      <span className="text-muted-foreground">{t("backup.label")}</span>
      <span className={cn("reading break-all", noBackup ? "text-status-warning-ink" : "text-status-good-ink")}>
        {backupText}
      </span>
      <HelpPopover label={t("backup.help")}>
        <p className="break-words">
          {[backupDetail, noBackup && t("no_backup_hint")].filter(Boolean).join(" · ")}
        </p>
      </HelpPopover>
      <span className="text-muted-foreground sm:ml-auto">{t(policy.enabled ? "policy_enabled" : "policy_disabled")}</span>
    </div>
  )
}

function Reading({ label, value, hint, help }: { label: string; value: string; hint?: string; help?: string }) {
  return (
    <div className="space-y-0.5">
      <div className="flex items-center gap-1.5">
        <span className="text-xs font-medium text-muted-foreground">{label}</span>
        {help && <HelpHint label={label} text={help} />}
      </div>
      <p className="reading text-sm font-semibold">{value}</p>
      {hint && <p className="text-[11px] text-muted-foreground">{hint}</p>}
    </div>
  )
}

function CompressionDiagnostics({ view: { db, sqlite, reclaim } }: { view: View }) {
  const { t } = useTranslation("config", { keyPrefix: "compression" })
  const [open, setOpen] = useState(false)
  const ms = (us: number) => (us / 1000).toFixed(2)

  return (
    <Collapsible
      open={open}
      onOpenChange={setOpen}
      className="inset-surface rounded-md border border-dashed border-border p-3"
    >
      <CollapsibleTrigger asChild>
        <button
          type="button"
          className="flex w-full flex-wrap items-center justify-between gap-2 rounded-sm text-left outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50"
        >
          <span className="flex items-center gap-1.5 text-xs font-medium">
            <ChevronDown className={cn("size-3.5 transition-transform", open && "rotate-180")} aria-hidden="true" />
            {t("diagnostics.title")}
          </span>
          <span className="text-[11px] text-muted-foreground">{t("diagnostics.hint")}</span>
        </button>
      </CollapsibleTrigger>
      <CollapsibleContent className="space-y-3 pt-3">
        {sqlite && (
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
            <Reading
              label="SQLite"
              value={sqlite.journal.toUpperCase() || "—"}
              hint={sqlite.journal === "wal"
                ? t("sqlite_wal", { size: formatBytes(sqlite.wal_bytes), pages: sqlite.auto_checkpoint_pages || "—" })
                : t("sqlite_connections", { n: sqlite.connections })}
            />
            <Reading
              label={t("sqlite_queue")}
              value={t("sqlite_waiting", { n: sqlite.waiting })}
              hint={t("sqlite_backlog", { logs: sqlite.billing_queue })}
            />
            <Reading
              label={t("sqlite_latency")}
              value={sqlite.samples ? `${ms(sqlite.wait_p99_us)} / ${ms(sqlite.hold_p99_us)} ms` : "—"}
              hint={t("sqlite_samples", { n: sqlite.samples })}
            />
            <Reading
              label={t("sqlite_busy")}
              value={t("sqlite_retries", {
                busy: sqlite.busy,
                retries: sqlite.retries + sqlite.billing_retries,
              })}
              hint={t("sqlite_failures", { logs: sqlite.billing_failures })}
            />
          </div>
        )}
        {db && (
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
            <Reading
              label={t("blocks")}
              value={t("blocks_value", {
                blocks: db.block_rows.toLocaleString(),
                groups: db.block_group_rows.toLocaleString(),
              })}
              help={t("blocks_hint", { size: formatBytes(db.block_group_bytes) })}
            />
          </div>
        )}
        <ReclaimRecord reclaim={reclaim} />
      </CollapsibleContent>
    </Collapsible>
  )
}

function ReclaimRecord({ reclaim }: Pick<CompressionStatus, "reclaim">) {
  const { t } = useTranslation("config", { keyPrefix: "compression" })
  const { status, kind, source, stop_reason: reason, file_size_before: before, file_size_after: after } = reclaim
  const ran = status === "done" || status === "failed"
  const vacuum = kind === "vacuum"

  return (
    <div className="space-y-1 border-t border-dashed border-border pt-2">
      <div className="flex flex-wrap items-baseline gap-x-2 text-xs">
        <span className="font-medium text-muted-foreground">{t("diagnostics.reclaim_history")}</span>
        <span className={ran ? "reading" : "text-muted-foreground"}>
          {ran ? t("reclaim.freed", { size: formatBytes(reclaim.freed_bytes) }) : t("reclaim.never")}
        </span>
      </div>
      {ran && (
        <p className="reading text-[11px] break-all text-muted-foreground">
          {[
            t(vacuum ? "vacuum.how" : "reclaim.how", {
              reason: t(`reclaim.reason.${reason}`, { defaultValue: reason }),
              source: t(`reclaim.source.${source}`, { defaultValue: source }),
              duration: formatDurationMs(reclaim.duration_ms),
              calls: reclaim.calls,
            }),
            !vacuum && reclaim.continuous && t("reclaim.rounds", { rounds: reclaim.rounds.toLocaleString() }),
            !vacuum && reclaim.batch_size > 0 && t("reclaim.batch", { size: reclaim.batch_size }),
            after > 0 && after < before && t("reclaim.file_change", {
              before: formatBytes(before),
              after: formatBytes(after),
            }),
          ].filter(Boolean).join(" · ")}
        </p>
      )}
    </div>
  )
}

function HelpHint({ label, text }: { label: string; text: string }) {
  const [open, setOpen] = useState(false)
  const vetoFocusOpen = useRef(false)
  function allowOpen() {
    vetoFocusOpen.current = false
  }

  return (
    <Tooltip
      open={open}
      onOpenChange={next => {
        if (next && vetoFocusOpen.current) return allowOpen()
        setOpen(next)
      }}
    >
      <TooltipTrigger asChild>
        <button
          type="button"
          aria-label={label}
          onFocus={event => {
            vetoFocusOpen.current = !event.currentTarget.matches(":focus-visible")
            if (vetoFocusOpen.current) event.preventDefault()
          }}
          onPointerMove={allowOpen}
          onBlur={allowOpen}
          onClick={event => {
            event.preventDefault()
            setOpen(!open)
          }}
          className="inline-flex size-6 shrink-0 items-center justify-center rounded-full text-muted-foreground transition-colors hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none"
        >
          <CircleHelp className="size-3.5" aria-hidden="true" />
        </button>
      </TooltipTrigger>
      <TooltipContent side="top" className="max-w-[min(20rem,85vw)] leading-relaxed">
        {text}
      </TooltipContent>
    </Tooltip>
  )
}

function FieldLabel({ htmlFor, label, help }: { htmlFor: string; label: string; help: string }) {
  return (
    <div className="flex items-center gap-1.5">
      <Label htmlFor={htmlFor}>{label}</Label>
      <HelpHint label={label} text={help} />
    </div>
  )
}

const policyFields = {
  batch_rows: { id: "comp-batch-rows", text: "batch_rows", min: 1, max: 4096 },
  batch_bytes: { id: "comp-batch-bytes", text: "batch_bytes", min: 1, max: 1073741824 },
  quiesce_sec: { id: "comp-quiesce", text: "quiesce", min: 0, max: 86400 },
  batch_interval_ms: { id: "comp-interval", text: "batch_interval", min: 0, max: 5000, step: 50 },
  min_bytes: { id: "reclaim-min-bytes", text: "reclaim.min_bytes", min: 0, max: 1099511627776 },
  check_interval_sec: { id: "reclaim-check-sec", text: "reclaim.check_interval", min: 60, max: 86400, step: 60 },
} as const

type PolicyField = keyof typeof policyFields

function policyForm<K extends PolicyField>(
  policy: Record<K, number>,
  names: K[],
  update: (values: Record<K, number> & { enabled: boolean }) => Promise<unknown>,
) {
  return {
    fields: names.map(name => ({ name, value: policy[name] })),
    read(data: FormData) {
      const values = { ...policy }
      for (const name of names) {
        const raw = String(data.get(name) ?? "").trim()
        const value = Number(raw)
        const { min, max } = policyFields[name]
        if (!raw || !Number.isSafeInteger(value) || value < min || value > max) {
          return { invalid: name } as const
        }
        values[name] = value
      }
      return { submit: (enabled: boolean) => update({ ...values, enabled }) } as const
    },
  }
}

function PolicyDialog({ policy, onClose, onSaved }: {
  policy: EditablePolicy
  onClose: () => void
  onSaved: () => Promise<void>
}) {
  const { t } = useTranslation(["config", "common"])
  const dialogFocus = useDialogReturnFocus()
  const [enabled, setEnabled] = useState(policy.enabled)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const reclaim = "min_bytes" in policy
  const prefix = reclaim ? "compression.reclaim" : "compression"
  const { fields, read } = reclaim
    ? policyForm(policy, ["min_bytes", "check_interval_sec"], updateReclaimPolicy)
    : policyForm(policy, ["batch_rows", "batch_bytes", "quiesce_sec", "batch_interval_ms"], updateCompressionPolicy)

  const [invalid, setInvalid] = useState<PolicyField>()

  async function save(form: HTMLFormElement) {
    if (saving) return
    const result = read(new FormData(form))
    if (result.invalid) {
      setError(null)
      setInvalid(result.invalid)
      form.querySelector<HTMLInputElement>("#" + policyFields[result.invalid].id)?.focus()
      return
    }
    setInvalid(undefined)
    setSaving(true)
    setError(null)
    try {
      await result.submit(enabled)
      toast.success(t("toast.save_success"))
      onClose()
      await onSaved()
    } catch (err) {
      const message = t("compression.toast.save_failed", { message: errorText(err) })
      setError(message)
      toast.error(message)
    } finally {
      setSaving(false)
    }
  }

  return (
    <Dialog open onOpenChange={saving ? undefined : onClose}>
      <DialogContent {...dialogFocus} showCloseButton={!saving} className="max-h-[90dvh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t(reclaim ? "compression.reclaim.policy_title" : "compression.edit_title")}</DialogTitle>
          <DialogDescription>
            {t(reclaim ? "compression.reclaim.policy_desc" : "compression.edit_desc")}
          </DialogDescription>
        </DialogHeader>
        <form
          noValidate
          className="space-y-3"
          onSubmit={event => {
            event.preventDefault()
            void save(event.currentTarget)
          }}
        >
          <fieldset disabled={saving} className="min-w-0 space-y-3">
            <div className="inset-surface flex items-center justify-between rounded-md border p-3">
              <div className="space-y-0.5 pr-3">
                <FieldLabel
                  htmlFor="policy-enabled"
                  label={t(`${prefix}.policy_switch`)}
                  help={t(`${prefix}.policy_switch_help`)}
                />
                <p className="text-xs text-muted-foreground">{t(`${prefix}.policy_switch_hint`)}</p>
              </div>
              <Switch id="policy-enabled" checked={enabled} onCheckedChange={setEnabled} />
            </div>
            <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
              {fields.map(({ name, value }) => {
                const { text, ...input } = policyFields[name]
                const label = text === "quiesce" ? "quiesce_sec" : text
                return (
                  <div key={name} className="space-y-2">
                    <FieldLabel
                      htmlFor={input.id}
                      label={t(`compression.${label}`)}
                      help={t(`compression.${text}_help`)}
                    />
                    <Input {...input} type="number" name={name} defaultValue={value}
                      aria-invalid={invalid === name || undefined}
                      aria-describedby={invalid === name ? input.id + "-error" : undefined}
                      onChange={() => { if (invalid === name) setInvalid(undefined) }}
                    />
                    {invalid === name && (
                      <p id={input.id + "-error"} className="text-xs text-status-critical-ink">
                        {t("compression.field_validation", { range: String(input.min) + "–" + input.max })}
                      </p>
                    )}
                    <p className="text-[11px] text-muted-foreground">{t(`compression.${text}_hint`)}</p>
                  </div>
                )
              })}
            </div>
            {reclaim && (
              <p className="text-[11px] text-muted-foreground">{t("compression.reclaim.policy_continuous_note")}</p>
            )}
          </fieldset>
          {error && <p role="alert" className="break-all text-sm text-status-critical-ink">{error}</p>}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={saving}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={saving}>
              {saving ? t("common:actions.saving") : t("common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
