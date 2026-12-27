import { useCallback, useEffect, useRef, useState, type ReactNode } from "react"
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
import {
  Card,
  CardContent,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/collapsible"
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
  type ReclaimKind,
  type ReclaimPolicy,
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

// `/logs/compression` 独立取数，不能让状态读取失败影响其他配置。
// 迁移没有推送事件，pending_rows 需要全表扫描，只在任务进行中轮询。
const RUNNING_POLL_MS = 2000

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/**
 * 维护动作共用的确认窗：「会发生什么」+「代价与退路」+ 可选的警告块。
 *
 * 这三段不是装饰。点这一下要付的代价——多久、期间服务什么样、事后能不能退、
 * 数据显示成什么形态——**只有这张卡说得出来**：服务端只回一个 200 和一行日志，
 * 事后想弄明白就得去读源码。所以维护操作**都**过这个窗；有备份也不跳过。
 * 备份挡的是数据丢失，挡不住"点下去要跑半小时、期间写请求会排队"这类预期落差。
 *
 * 真机那次「回滚之后再迁移什么都没做」也说明同一件事：根因是水位没退，但
 * **"回滚会把迁移进度重置"这句话本来就在这个窗里**——说在前面，能省掉一次排查。
 */
function ActionDialog({
  open,
  onOpenChange,
  title,
  desc,
  flowTitle,
  flow,
  costTitle,
  cost,
  choice,
  warning,
  warningTone = "warning",
  confirmLabel,
  confirmVariant = "default",
  busy,
  onConfirm,
}: {
  open: boolean
  onOpenChange: (v: boolean) => void
  title: string
  desc: string
  flowTitle: string
  /** 点下去之后按顺序发生的事。空串会被丢掉，方便调用方按条件拼。 */
  flow: string[]
  costTitle?: string
  cost?: string[]
  /**
   * 动作有档位可选时放这里（目前只有回收的"持续到放完"）。
   * 它排在两个列表**下面**、确认按钮**上面**：先看完"会发生什么"，再决定怎么跑。
   */
  choice?: ReactNode
  warning?: ReactNode
  warningTone?: "warning" | "critical"
  confirmLabel: string
  confirmVariant?: "default" | "destructive"
  busy: boolean
  onConfirm: () => void
}) {
  const { t } = useTranslation("common")
  const tone =
    warningTone === "critical"
      ? { box: "border-status-critical/40 bg-status-critical/5", ink: "text-status-critical-ink" }
      : { box: "border-status-warning/40 bg-status-warning/5", ink: "text-status-warning-ink" }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{desc}</DialogDescription>
        </DialogHeader>

        <div className="space-y-3">
          <ActionSection title={flowTitle}>
            <ol className="space-y-1.5">
              {flow.filter(Boolean).map((step, i) => (
                <li key={i} className="flex gap-2 text-xs">
                  <span className="reading shrink-0 text-muted-foreground/70">{i + 1}.</span>
                  <span className="min-w-0 text-muted-foreground">{step}</span>
                </li>
              ))}
            </ol>
          </ActionSection>

          {costTitle && cost && cost.length > 0 && (
            <ActionSection title={costTitle}>
              <ul className="space-y-1.5">
                {cost.filter(Boolean).map((item, i) => (
                  <li key={i} className="min-w-0 text-xs text-muted-foreground">
                    {item}
                  </li>
                ))}
              </ul>
            </ActionSection>
          )}

          {choice}

          {warning && (
            <div className={cn("inset-surface flex items-start gap-1.5 rounded-md border px-3 py-1.5", tone.box)}>
              <AlertTriangle className={cn("mt-0.5 size-4 shrink-0", tone.ink)} aria-hidden="true" />
              <div className="min-w-0 space-y-1 text-xs">{warning}</div>
            </div>
          )}
        </div>

        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            {t("actions.cancel")}
          </Button>
          <Button variant={confirmVariant} onClick={onConfirm} disabled={busy}>
            {confirmLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function ActionSection({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="space-y-1.5">
      <p className="text-xs font-medium">{title}</p>
      {children}
    </div>
  )
}

/**
 * 输入项标题旁的「？」：悬停或键盘聚焦时展开一段说明。
 *
 * 表单里每个数字都有两类读者。一类只想确认「这个框填什么」——那一行常显的
 * hint 就够。另一类要知道「允许填多少、填超了会怎样、改了它影响的是什么」——
 * 把这些也塞进 hint，那行常显的小字就变成一段说明书，而常显的字一长就没人读。
 * 所以拆开：常显的说「这是什么」，悬停的说「边界与副作用」。
 *
 * 用 `button` 而不是图标本身：它能被 Tab 聚焦，Radix 的 Tooltip 在聚焦时同样
 * 展开，所以键盘用户不必碰鼠标也看得到；`aria-label` 同时给读屏一个名字。
 */
function HelpHint({ label, text }: { label: string; text: string }) {
  const [open, setOpen] = useState(false)

  const vetoFocusOpen = useRef(false)

  return (
    <Tooltip
      open={open}
      onOpenChange={(next) => {
        // 兜底：万一没拦住（例如 Radix 换了处理函数的合并顺序），展开也要在这里被否掉。
        if (next && vetoFocusOpen.current) {
          vetoFocusOpen.current = false
          return
        }
        setOpen(next)
      }}
    >
      <TooltipTrigger asChild>
        <button
          type="button"
          aria-label={label}
          // Radix 的 Tooltip 在悬停**和聚焦**时都展开。悬停是我们要的；聚焦要分两种：
          // Tab 走过来该展开（否则键盘用户永远看不到这段话），而弹窗打开时浏览器会把
          // 焦点自动放到第一个可聚焦元素上——那个位置正好可能是这个「？」——就不该展开。
          // 不收的话，点开弹窗帮助文案自己就冒出来了（真机复现过，在「数据库压缩策略」
          // 窗里，焦点落在「后台自动推进」旁边的「？」上）。
          //
          // 判据用 `:focus-visible`：它回答的正是「这次聚焦是不是键盘来的」——鼠标点开
          // 弹窗时程序聚焦不带它，Tab 走过来时带（两个方向都在真机上量过）。
          //
          // `preventDefault()` 是拦截的**主要**手段：Radix 的聚焦处理函数是
          // `composeEventHandlers(props.onFocus, 展开)` 包出来的，它看到
          // `defaultPrevented` 就不再往下走（`react-tooltip` 里那行
          // `if (!isPointerDownRef.current) context.onOpen()`）。
          // 而我们的处理函数一定排在它前面——`react-slot` 合并同名的 `on*` 时
          // 子元素的先跑（`childPropValue(...args)` 在 `slotPropValue(...args)` 之前）。
          onFocus={(event) => {
            const byKeyboard = event.currentTarget.matches(":focus-visible")
            vetoFocusOpen.current = !byKeyboard
            if (!byKeyboard) event.preventDefault()
          }}
          // 标记不能留到下一次交互：悬停是明确的展开意图，一进指针就作废标记。
          // （不这么做的话，被否掉的那次聚焦会把标记留下，用户随后把鼠标移上来
          // 反而展不开。）
          onPointerMove={() => {
            vetoFocusOpen.current = false
          }}
          onBlur={() => {
            vetoFocusOpen.current = false
          }}
          onClick={(event) => {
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

function FieldLabel({
  htmlFor,
  label,
  help,
}: {
  htmlFor?: string
  label: string
  help: string
}) {
  return (
    <div className="flex items-center gap-1.5">
      <Label htmlFor={htmlFor}>{label}</Label>
      <HelpHint label={label} text={help} />
    </div>
  )
}

export function CompressionCard() {
  const { t } = useTranslation(["config", "common"])
  const [status, setStatus] = useState<CompressionStatus | null>(null)
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [editing, setEditing] = useState<EditablePolicy | null>(null)
  const [runOpen, setRunOpen] = useState(false)
  const [rollbackOpen, setRollbackOpen] = useState(false)
  const [reclaimOpen, setReclaimOpen] = useState(false)
  const [vacuumOpen, setVacuumOpen] = useState(false)
  const [moreOpen, setMoreOpen] = useState(false)
  /**
   * 回收弹窗里那个「持续到放完」开关。默认**打开**：
   *
   *   - 它点一次就把活干完（否则一个 5 GiB 的洞要点十次），
   *   - 而且它**对写请求更好**——持续模式一批一轮、批间松手，写锁最多被握一批
   *     的时间，写请求是排队而不是失败。那个"一批的时间"由后端按实测耗时自己
   *     收着（原先写死 512 条，在另一份库上要 8.9 秒，越过了 5 秒的耐心）。
   *
   * 所以这不是"更凶"的那一档，是更温和的那一档，只是总耗时更长。
   */
  const [reclaimContinuous, setReclaimContinuous] = useState(true)

  /**
   * `watching` 是"有一轮任务在飞、界面得盯着它"。
   *
   * 它不能直接等于 `status.running`：点完「开始」到后端那个 goroutine 真正
   * 起来之间有一个空档（HTTP 已经返回、CAS 还没置上），只看 running 的话
   * 轮询根本挂不上，进度条会一直停在原地。所以由动作自己把它置起来，
   * 再由"看到它不再是 running"这个条件把它放下去。
   */
  const [watching, setWatching] = useState(false)

  /**
   * `watchingReclaim` 是同一件事，但盯的是**空间回收**。
   *
   * 两个标志分开而不是合成一个：迁移与回收是两个任务，可以一个在跑另一个
   * 不在。合成一个的话，迁移跑完的那一次刷新会把"回收还在跑"也一起放掉，
   * 界面就停在"回收中"再也不动了。
   */
  const [watchingReclaim, setWatchingReclaim] = useState(false)

  const load = useCallback(async (): Promise<CompressionStatus | null> => {
    setLoadError(null)
    try {
      const next = await getCompression()
      setStatus(next)
      return next
    } catch (err) {
      setLoadError(errorText(err))
      return null
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load().then((next) => {
      // 上一次进程被 kill 时库里可能还留着 running：那种情况不该让界面
      // 一直转圈，但也不该装作没事——状态徽标照实显示 running，
      // 只是不轮询（后端 in-flight 为 false 就说明没人在跑）。
      if (next?.running) setWatching(true)
      // 回收这条同理：in_flight 是个内存里的值，跟随进程，进程重启后它必然是
      // false，而盘上那份 running 记录会一直留着——所以判据用 reclaiming。
      if (next?.reclaiming) setWatchingReclaim(true)
    })
  }, [load])

  // 轮询只在确实有任务在飞时挂着。常驻的话配置页会永远每 2 秒打一次
  // 全表 count（状态接口的 pending_rows 是整表扫 typeof）。
  useEffect(() => {
    if (!watching && !watchingReclaim) return
    const id = window.setInterval(() => {
      void load().then((next) => {
        if (!next) return
        if (!next.running) setWatching(false)
        if (!next.reclaiming) setWatchingReclaim(false)
      })
    }, RUNNING_POLL_MS)
    return () => window.clearInterval(id)
  }, [watching, watchingReclaim, load])

  async function perform(
    request: () => Promise<unknown>,
    onSuccess: () => void,
    failure:
      | "start_failed"
      | "pause_failed"
      | "rollback_failed"
      | "reclaim_failed"
      | "vacuum_failed"
      | "reclaim_stop_failed",
  ) {
    if (busy) return
    setBusy(true)
    try {
      await request()
      onSuccess()
      await load()
    } catch (err) {
      toast.error(t(`compression.toast.${failure}`, { message: errorText(err) }))
    } finally {
      setBusy(false)
    }
  }

  const startRun = () => perform(
    () => runCompression({ full: false, acknowledge_no_backup: noBackup }),
    () => {
      setWatching(true)
      toast.success(t("compression.toast.started"))
      setRunOpen(false)
    },
    "start_failed",
  )

  const onPause = () => perform(pauseCompression, () => {
    setWatching(false)
    toast.success(t("compression.toast.paused"))
  }, "pause_failed")

  const onRollback = () => perform(rollbackCompression, () => {
    setWatching(true)
    toast.success(t("compression.toast.rollback_started"))
    setRollbackOpen(false)
  }, "rollback_failed")

  const onReclaim = () => perform(
    () => reclaimStorage(reclaimContinuous),
    () => {
      setWatchingReclaim(true)
      toast.success(t("compression.toast.reclaim_started"))
      setReclaimOpen(false)
    },
    "reclaim_failed",
  )

  // VACUUM 是单条语句，和回收共用轮询，但没有批间停止点（service.StopReclaim）。
  const onVacuum = () => perform(vacuumStorage, () => {
    setWatchingReclaim(true)
    toast.success(t("compression.toast.vacuum_started"))
    setVacuumOpen(false)
  }, "vacuum_failed")

  // 停止在批间生效，仍需轮询到 reclaiming 变假。
  const onStopReclaim = () => perform(stopReclaim, () => {
    toast.success(t("compression.toast.reclaim_stopped"))
  }, "reclaim_stop_failed")

  // 全部以 `status.db` 为输入，而它**可能是 null**（迁移正在写库时量不到）。
  // 那种时候估算一律留空：连"还剩多少行"都不知道，编一个数出来比不说更糟。
  const db = status?.db ?? null

  const noBackup = status !== null && status.backup.source !== "manual"

  const pendingRows = db?.pending_rows ?? null
  const runEta =
    pendingRows !== null && pendingRows > 0
      ? t("compression.run_eta", {
          eta: formatDurationMs(estimateRowsSec(pendingRows, MIGRATE_ROWS_PER_SEC) * 1000),
          rows: pendingRows.toLocaleString(),
          rate: MIGRATE_ROWS_PER_SEC.toLocaleString(),
        })
      : ""

  // 回滚要还原的是**已经压过的**行，不是待迁移的行——分母反了会给出一个
  // 与真机差一个数量级的数（真机待迁移 12,483、已迁移 12,469，正好接近，
  // 所以这个错不会自己暴露出来）。
  const framedRows = db?.framed_rows ?? null
  const rollbackEta =
    framedRows !== null && framedRows > 0
      ? t("compression.rollback_eta", {
          eta: formatDurationMs(estimateRowsSec(framedRows, ROLLBACK_ROWS_PER_SEC) * 1000),
          rows: framedRows.toLocaleString(),
          rate: ROLLBACK_ROWS_PER_SEC.toLocaleString(),
        })
      : ""

  const reclaimBytes = db !== null ? db.freelist_count * db.page_size : 0
  const reclaimPlan = estimateReclaim(db?.freelist_count ?? 0, reclaimContinuous)
  const reclaimEta =
    db !== null && reclaimBytes > 0
      ? t(reclaimContinuous ? "compression.reclaim.eta_continuous" : "compression.reclaim.eta", {
          size: formatBytes(reclaimBytes),
          rounds: reclaimPlan.rounds,
          eta: formatDurationMs(reclaimPlan.seconds * 1000),
        })
      : ""

  // 与回收不同，它的耗时基准挂在**文件大小**上（顺序重写整库），不是 freelist：
  // 空洞是散是密不影响它，那正是它比回收稳的原因。
  const vacuumEta =
    db !== null && db.file_size > 0
      ? t("compression.vacuum.eta", {
          size: formatBytes(db.file_size),
          eta: formatDurationMs(estimateVacuumSec(db.file_size) * 1000),
          need: formatBytes(vacuumNeedBytes(db.file_size)),
          free: formatBytes(db.disk_free_bytes),
        })
      : ""

  // 空间够不够。**预判在界面这一侧**是为了"别让用户白点"：后端也会拒（那是
  // 权威），但那时他已经点进弹窗、读完代价、按了确认。判据与后端同一套
  // （见 lib/compression.ts），量不到空闲磁盘时算不够。
  const vacuumBlocked: string | null =
    db === null
      ? "no_stats"
      : hasRoomForVacuum(db.file_size, db.disk_free_bytes)
        ? null
        : "no_space"

  return (
    <Card>
      <CardHeader className="gap-0">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <CardTitle className="text-sm font-medium">{t("compression.title")}</CardTitle>
            <HelpPopover label={t("compression.title")}>{t("compression.desc")}</HelpPopover>
            {status && (status.running || status.state.status !== "idle") && <StatusBadge status={status} />}
          </div>
          {status && !loadError && (
            <div className="flex flex-wrap items-center gap-1">
              <Button
                variant="ghost"
                size="sm"
                className="h-7 px-2 text-xs"
                onClick={() => setEditing(status.policy)}
              >
                {t("compression.edit_policy")}
              </Button>
              <Button
                variant="ghost"
                size="sm"
                className="h-7 px-2 text-xs"
                onClick={() => setEditing(status.reclaim_policy)}
              >
                {t("compression.reclaim.policy_edit")}
              </Button>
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
        ) : status ? (
          <CompressionBody
            status={status}
            reclaiming={watchingReclaim || status.reclaiming}
            onReclaim={() => setReclaimOpen(true)}
            onVacuum={() => setVacuumOpen(true)}
            vacuumBlocked={vacuumBlocked}
            onStop={() => void onStopReclaim()}
          />
        ) : null}
      </CardContent>

      {status && !loadError && (
        <CardFooter className="flex flex-col items-stretch gap-3">
          <div className="flex flex-wrap items-center gap-2 max-sm:[&>button]:grow">
            <Button
              // **总是**先弹确认，有备份也不例外。原先有备份就直接跑——那是拿
              // "备份存在"当成了"用户知道会发生什么"，而这两件事没有关系。
              // 没有备份时这个窗会多出一段警告、确认按钮变红，并把本次执行以
              // "无备份"记入存证（后端也有一份同样的门，没确认就是 400）。
              onClick={() => setRunOpen(true)}
              disabled={busy || status.running}
            >
              {status.running ? (
                <>
                  <Loader2 className="size-4 animate-spin" />
                  {t("compression.running")}
                </>
              ) : (
                <>
                  <Play className="size-4" />
                  {t("compression.start")}
                </>
              )}
            </Button>

            {status.running && (
              <Button
                variant="outline"
                onClick={onPause}
                disabled={busy}
              >
                <Pause className="size-4" />
                {t("compression.pause")}
              </Button>
            )}

            <Button
              variant="outline"
              size="sm"
              className="sm:ml-auto"
              aria-expanded={moreOpen}
              onClick={() => setMoreOpen((v) => !v)}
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
                onClick={() => setRollbackOpen(true)}
                disabled={
                  busy || status.running || (status.db !== null && status.db.framed_rows === 0)
                }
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

      {status && (
        <ActionDialog
          open={runOpen}
          onOpenChange={setRunOpen}
          title={t("compression.run_title")}
          desc={t("compression.run_desc")}
          flowTitle={t("compression.run_flow_title")}
          flow={[
            t("compression.run_step_1"),
            t("compression.run_step_2"),
            t("compression.run_step_3"),
            t("compression.run_step_4"),
            runEta,
          ]}
          costTitle={t("compression.run_cost_title")}
          cost={[t("compression.run_cost_1"), t("compression.run_cost_2")]}
          warningTone="critical"
          warning={
            noBackup ? (
              <>
                <p className="font-medium">{t("compression.no_backup_title")}</p>
                <p>{t("compression.no_backup_desc")}</p>
                {/* 探测结论与路径照实带出来：用户要据此判断"我到底把备份
                    放对地方了没有"，只写"未找到备份"他会不知道该看哪儿。 */}
                <p className="reading break-all">
                  {t(`compression.backup.${status.backup.source}` as never, {
                    defaultValue: status.backup.source,
                  })}
                  {status.backup.path ? ` · ${status.backup.path}` : ""}
                </p>
                <p>{t("compression.no_backup_hint")}</p>
              </>
            ) : undefined
          }
          confirmLabel={
            noBackup ? t("compression.no_backup_confirm") : t("compression.run_confirm")
          }
          confirmVariant={noBackup ? "destructive" : "default"}
          busy={busy}
          onConfirm={() => void startRun()}
        />
      )}

      <ActionDialog
        open={rollbackOpen}
        onOpenChange={setRollbackOpen}
        title={t("compression.rollback_title")}
        desc={t("compression.rollback_desc")}
        flowTitle={t("compression.rollback_flow_title")}
        flow={[
          t("compression.rollback_step_1"),
          t("compression.rollback_step_2"),
          rollbackEta,
        ]}
        costTitle={t("compression.rollback_cost_title")}
        // `rollback_reset` 那一句是**必须说的**：回滚跑完会把迁移进度重置成
        // "从未运行"，想回到压缩形态得从头再做一遍。不说的话，用户回滚完看到
        // 界面一片"从未运行"，会以为这一趟白跑了或者功能坏了。
        cost={[t("compression.rollback_reset")]}
        warningTone="critical"
        warning={<p>{t("compression.rollback_warn")}</p>}
        confirmLabel={t("compression.rollback_confirm")}
        confirmVariant="destructive"
        busy={busy}
        onConfirm={() => void onRollback()}
      />

      {/* 回收也要过一次确认。它不是"随手点一下"：动作本身不动数据（可重复、
          可中断、不丢东西），但它**全程持写锁**——其间所有写请求排队，
          超过 busy_timeout（5 秒）的直接失败。也就是说，点这一下的代价是
          "这段时间里的请求可能失败"，这句话必须点之前说，不是点之后从日志里看。
          `why` 那一段回答的是另一半疑问："既然 VACUUM 快得多，为什么这里慢"——
          不回答它，"慢"就会被当成"坏"。 */}
      <ActionDialog
        open={reclaimOpen}
        onOpenChange={setReclaimOpen}
        title={t("compression.reclaim.title")}
        desc={t("compression.reclaim.desc")}
        flowTitle={t("compression.reclaim.flow_title")}
        flow={[
          reclaimContinuous
            ? t("compression.reclaim.step_continuous")
            : t("compression.reclaim.step_1"),
          reclaimEta,
        ]}
        costTitle={t("compression.reclaim.cost_title")}
        cost={[
          reclaimContinuous ? t("compression.reclaim.warn_continuous") : t("compression.reclaim.warn"),
          t("compression.reclaim.why"),
        ]}
        choice={
          // 两档的区别**不是凶不凶，而是写请求会不会失败**，所以这个开关必须
          // 把两边的代价都写在旁边——只写"持续到放完"会让人以为它更激进。
          <div className="inset-surface flex items-start justify-between gap-3 rounded-md border p-3">
            <div className="space-y-1">
              <div className="flex items-center gap-1.5">
                <Label htmlFor="reclaim-continuous">{t("compression.reclaim.continuous")}</Label>
                <HelpHint
                  label={t("compression.reclaim.continuous")}
                  text={t("compression.reclaim.continuous_help")}
                />
              </div>
              <p className="text-[11px] text-muted-foreground">
                {t("compression.reclaim.continuous_hint")}
              </p>
            </div>
            <Switch
              id="reclaim-continuous"
              checked={reclaimContinuous}
              onCheckedChange={setReclaimContinuous}
            />
          </div>
        }
        confirmLabel={t("compression.reclaim.confirm")}
        busy={busy}
        onConfirm={() => void onReclaim()}
      />

      {/* 重整也要过一次确认，而且**更该过**：它的代价与回收不是一回事。
          回收是"写请求排队、多半能成功"，重整是"这几十秒里连读都进不来、
          写请求直接失败"——一句话概括就是"服务会短暂不可用"。
          换来的是一次到位（同一份库 57 秒 vs 881 秒），所以它是大空洞的正解；
          但也正因为它快而霸道，说清"什么时候用、多久、期间什么样"比什么都重要。 */}
      <ActionDialog
        open={vacuumOpen}
        onOpenChange={setVacuumOpen}
        title={t("compression.vacuum.title")}
        desc={t("compression.vacuum.desc")}
        flowTitle={t("compression.vacuum.flow_title")}
        flow={[t("compression.vacuum.step_1"), t("compression.vacuum.step_2"), vacuumEta]}
        costTitle={t("compression.vacuum.cost_title")}
        cost={[t("compression.vacuum.warn"), t("compression.vacuum.why")]}
        warningTone="critical"
        warning={
          <p>
            {t("compression.vacuum.unstoppable")}
            {/* 快照备份是重整唯一的退路：它原地重写整库，磁盘不够时中途失败会留下
                一个说不清的状态。而这句话与迁移那条备份门槛是同一个道理，所以
                说在同一个位置——确认按钮之上。 */}
            {" "}
            {t("compression.vacuum.backup_hint")}
          </p>
        }
        confirmLabel={t("compression.vacuum.confirm")}
        confirmVariant="destructive"
        busy={busy}
        onConfirm={() => void onVacuum()}
      />
    </Card>
  )
}

function CompressionBody({
  status,
  onReclaim,
  onVacuum,
  vacuumBlocked,
  onStop,
  reclaiming,
}: {
  status: CompressionStatus
  onReclaim: () => void
  onVacuum: () => void
  /** 重整点不动的原因（null = 可以点）。理由由调用方算，见那边。 */
  vacuumBlocked: string | null
  onStop: () => void
  reclaiming: boolean
}) {
  const { t } = useTranslation(["config", "common"])
  const { state, db, policy, backup, reclaim, sqlite } = status

  // db 可能是 null：**量不到库的现状不是错误**（迁移正在写库时这一读会撞锁，
  // 后端重试后仍失败就把它标成 null）。那时不画 0——`auto_vacuum=0` 与
  // `freelist_count=0` 都是有确切含义的值，拿 0 顶替"不知道"会把结论画反。
  // 整块如实说"没量到"，详细原因收在「实际占用」的帮助里。
  const storedBytes = db ? db.file_size : null

  // 压缩比的分子是 **state.bytes_total**（全表原文合计，起跑时量一次）。
  // 分母是库文件本身（file_size），一次 stat 就拿到。
  const ratio =
    state.bytes_total > 0 && storedBytes !== null && storedBytes > 0
      ? state.bytes_total / storedBytes
      : null
  // 还在推进时这个数只会涨，得说出来，否则那个初始的 1.0× 会被当成"压了没用"。
  const climbing = status.running || state.status === "running"

  // freelist 里那些页是"删了/改了但还没还给文件系统"的量。它就是
  // "省了这么多但文件没缩"的那段距离，所以拿它和文件大小并排说。
  const freelistBytes = db ? db.freelist_count * db.page_size : null

  // 回收按钮为什么点不动。**每一条都要说得出理由**：一个灰着的按钮不写原因，
  // 用户只会以为这功能是坏的。
  const reclaimBlocked: string | null = status.running
    ? "busy_migration"
    : db === null
      ? "no_stats"
      : // auto_vacuum=0 时 `PRAGMA incremental_vacuum` 是个 0.000 秒的空操作
        // （实测），文件一字节不缩。让人点一个注定什么都没发生的按钮，
        // 比直接告诉他"这个库得先转一次"要糟得多。
        db.auto_vacuum !== 2
        ? "no_auto_vacuum"
        : db.freelist_count === 0
          ? "nothing"
          : null

  const backlogVisible =
    !!sqlite &&
    (sqlite.waiting > 0 || sqlite.billing_queue > 0 || sqlite.audit_queue > 0)
  const failureVisible =
    !!sqlite && (sqlite.billing_failures > 0 || sqlite.audit_lost > 0)

  const idle = !climbing && state.status === "idle"
  const noPending = idle && db?.pending_rows === 0

  const noBackup = backup.source !== "manual"
  const backupText = t(`compression.backup.${backup.source}` as never, {
    defaultValue: backup.source,
  })
  const backupHelp = [
    backupText,
    backup.path,
    noBackup ? t("compression.no_backup_hint") : "",
  ]
    .filter(Boolean)
    .join(" · ")

  return (
    <div className="space-y-3">
      {!noPending && <CompressionProgress state={state} db={db} running={climbing} />}

      {/* 这一组数带 5 秒冷却（见 service/db_stats.go）：迁移期间每 2 秒轮询
          一次全表聚合，等于自己给自己造锁竞争。所以它**可能是上一次的**，
          说清楚是几点量到的，而不是让人以为这是此刻的。 */}
      {db?.stale && (
        <p className="text-xs text-status-warning-ink">
          {t("compression.db_stale", { time: new Date(db.stats_at).toLocaleTimeString() })}
        </p>
      )}

      <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
        <Reading
          label={t("compression.stored")}
          value={storedBytes !== null ? formatBytes(storedBytes) : "—"}
          help={db ? t("compression.stored_hint") : t("compression.db_unavailable")}
        />
        {db && (
          <>
            <Reading
              label={t("compression.reclaimable")}
              value={formatBytes(freelistBytes ?? 0)}
              help={
                db.auto_vacuum === 0
                  ? t("compression.reclaimable_hint_off")
                  : t("compression.reclaimable_hint_on")
              }
            />
            <Reading
              label={t("compression.rows")}
              value={noPending && !db.framed_rows ? t("compression.progress_none") : t("compression.rows_value", {
                pending: db.pending_rows.toLocaleString(),
                framed: db.framed_rows.toLocaleString(),
              })}
              help={t("compression.rows_hint")}
            />
          </>
        )}
      </div>

      {idle && db && (noPending || state.bytes_total === 0) && (
        <p className="text-xs text-muted-foreground">
          {noPending ? t("compression.progress_start_note") : t("compression.original_unmeasured")}
        </p>
      )}

      {state.bytes_total > 0 && (
        <div className={cn("grid grid-cols-1 gap-3", ratio && "md:grid-cols-2")}>
          <Reading
            label={t("compression.original")}
            value={formatBytes(state.bytes_total)}
            help={t("compression.original_hint")}
          />
          {ratio && (
            <Reading
              label={t("compression.ratio")}
              value={`${ratio.toFixed(1)}×`}
              help={t("compression.ratio_hint")}
              hint={climbing ? t("compression.ratio_running") : undefined}
            />
          )}
        </div>
      )}

      {backlogVisible && sqlite && (
        <p className="text-[11px] text-status-warning-ink">
          {t("compression.diagnostics.backlog_summary", {
            waiting: sqlite.waiting,
            logs: sqlite.billing_queue,
            audits: sqlite.audit_queue,
          })}
        </p>
      )}
      {failureVisible && sqlite && (
        <p className="text-[11px] text-status-critical-ink">
          {t("compression.diagnostics.failure_summary", {
            logs: sqlite.billing_failures,
            audits: sqlite.audit_lost,
          })}
        </p>
      )}

      {/* 空间回收：把 freelist 里的页还给文件系统。
          它与上面那个「可回收」读数是同一件事的两半，所以挨着放——
          隔着半屏的话，用户看到"可回收 5 GiB"会不知道下一步该干什么。
          上次回收的回执属于诊断信息，收在下方折叠里。 */}
      <ReclaimBlock
        reclaim={reclaim}
        policy={status.reclaim_policy}
        reclaiming={reclaiming}
        reclaimKind={status.reclaiming_kind}
        stopping={status.reclaim_stopping}
        blocked={reclaimBlocked}
        freelistBytes={freelistBytes}
        vacuumBlocked={vacuumBlocked}
        onReclaim={onReclaim}
        onVacuum={onVacuum}
        onStop={onStop}
      />

      {/* 备份探测结论：常显的是风险一句话，路径与做法收在帮助里。 */}
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 border-t border-dashed border-border pt-2 text-xs">
        <span className="text-muted-foreground">{t("compression.backup.label")}</span>
        <span
          className={cn(
            "reading break-all",
            noBackup ? "text-status-warning-ink" : "text-status-good-ink"
          )}
        >
          {backupText}
        </span>
        <HelpPopover label={t("compression.backup.help")}>
          <p className="break-words">{backupHelp}</p>
        </HelpPopover>
        <span className="text-muted-foreground sm:ml-auto">
          {policy.enabled ? t("compression.policy_enabled") : t("compression.policy_disabled")}
        </span>
      </div>

      <CompressionDiagnostics db={db} sqlite={sqlite} reclaim={reclaim} />
    </div>
  )
}

function CompressionProgress({
  state,
  db,
  running,
}: {
  state: CompressionStatus["state"]
  db: CompressionStatus["db"]
  running: boolean
}) {
  const { t } = useTranslation("config")
  const effectiveStatus = running ? "running" : state.status
  const total = state.total_rows
  const done = state.scanned
  const hasProgress =
    total > 0 &&
    (effectiveStatus === "running" ||
      effectiveStatus === "paused" ||
      effectiveStatus === "failed" ||
      effectiveStatus === "done")
  const percent = hasProgress ? Math.min(Math.round((done / total) * 100), 100) : 0

  let text = ""
  if (!hasProgress) {
    if (effectiveStatus === "running") {
      text = t("compression.progress_measuring")
    } else if (effectiveStatus === "paused") {
      text = t("compression.progress_unknown_paused")
    } else if (effectiveStatus === "failed") {
      text = t("compression.progress_failed_unknown")
    } else if (effectiveStatus === "done") {
      text = t("compression.progress_done_empty")
    } else if (db === null) {
      text = t("compression.progress_unreadable")
    } else if (db.pending_rows > 0) {
      text = t("compression.progress_pending", { rows: db.pending_rows.toLocaleString() })
    } else {
      text = t("compression.progress_none")
    }
  }

  return (
    <div className="space-y-1.5">
      <div className="flex flex-wrap items-baseline gap-x-2 text-xs">
        <span className="text-muted-foreground">{t("compression.progress")}</span>
        {hasProgress ? (
          <span className="reading font-medium">
            {t("compression.progress_value", {
              done: done.toLocaleString(),
              total: total.toLocaleString(),
            })}
          </span>
        ) : (
          <span className="text-muted-foreground">{text}</span>
        )}
        {hasProgress && state.skipped > 0 && (
          <span className="text-muted-foreground">
            {t("compression.skipped_value", { n: state.skipped.toLocaleString() })}
          </span>
        )}
      </div>
      {hasProgress && (
        <Meter
          value={percent}
          trackLabel={t("compression.progress_label", { percent })}
        />
      )}
      {effectiveStatus === "failed" && state.last_error && (
        <p className="reading text-xs break-all text-status-critical-ink">
          {t("compression.failed_after", { n: state.attempts })}: {state.last_error}
        </p>
      )}
    </div>
  )
}

function Reading({
  label,
  value,
  hint,
  help,
}: {
  label: string
  value: string
  hint?: string
  help?: string
}) {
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

/**
 * 空间回收那一块：触发按钮、不能点的原因、以及按钮旁的短风险提示。
 *
 * 上次回收的回执（放了多少、为什么停的、跑了几批）收在「运行诊断」折叠里；
 * 运行中、报错与禁用原因仍留在外面，不能让一个灰按钮没有解释。
 */
function ReclaimBlock({
  reclaim,
  policy,
  reclaiming,
  reclaimKind,
  stopping,
  blocked,
  freelistBytes,
  vacuumBlocked,
  onReclaim,
  onVacuum,
  onStop,
}: {
  reclaim: CompressionStatus["reclaim"]
  policy: ReclaimPolicy
  reclaiming: boolean
  /** 此刻在跑的是回收还是重整。见 CompressionStatus.reclaiming_kind。 */
  reclaimKind: ReclaimKind
  stopping: boolean
  blocked: string | null
  freelistBytes: number | null
  vacuumBlocked: string | null
  onReclaim: () => void
  onVacuum: () => void
  onStop: () => void
}) {
  const { t } = useTranslation("config")

  /**
   * 正在跑的是哪一趟。**必须分开说**，因为两条路的界面行为不一样：
   *
   *   - 重整停不了（一条语句，没有批间这个时机），所以那一趟**不画「停止」**；
   *   - 文案也不一样（"回收中"与"重整中"），否则用户点完重整会以为点错了。
   *
   * 判据用 `reclaiming_kind` 而不是 `reclaim.kind`：后者是**回执**，写的是上一次
   * 跑完的那趟（running 记录要等收工才落库），正在跑的时候是张冠李戴的旧值。
   */
  const vacuuming = reclaiming && reclaimKind === "vacuum"
  const reclaimingNow = reclaiming && !vacuuming

  return (
    <div className="space-y-2 border-t border-dashed border-border pt-2">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-0.5">
          <div className="flex flex-wrap items-baseline gap-x-2 text-xs">
            {reclaiming && (
              <span className="flex items-center gap-1 text-status-good-ink">
                <Loader2 className="size-3 animate-spin" />
                {vacuuming
                  ? t("compression.vacuum.running")
                  : stopping
                    ? t("compression.reclaim.stopping")
                    : t("compression.reclaim.running")}
              </span>
            )}
            {/* 定时回收开着就挂个小标：它是**后台自己会动**的状态，不显示的话
                用户只能从"我没点过，它怎么跑过了"里反推出来。 */}
            <span className="text-[11px] text-muted-foreground">
              {policy.enabled
                ? t("compression.reclaim.auto_on", {
                    size: formatBytes(policy.min_bytes),
                    min: Math.round(policy.check_interval_sec / 60),
                  })
                : t("compression.reclaim.policy_off")}
            </span>
          </div>
          {/* 有 last_error 就显示，不只在 failed 时：`stalled` 是 done 但要带话说清
              为什么提前收工——那一句在收工理由里指了过来说"细节见下方报错"。 */}
          {reclaim.last_error && (
            <p className="reading text-[11px] break-all text-status-critical-ink">
              {reclaim.last_error}
            </p>
          )}
          {blocked && (
            <p className="text-[11px] text-muted-foreground">
              {t(`compression.reclaim.blocked.${blocked}` as never, { defaultValue: blocked })}
            </p>
          )}
          {/* 重整点不动的原因**单独一行**：它与上面那条说的往往不是同一条路
              （最常见的情形正是"回收点不动（没开 auto_vacuum）但重整可以"，
              反过来也有）。合成一条会让用户以为两条路一起坏了。 */}
          {vacuumBlocked && (
            <p className="text-[11px] text-muted-foreground">
              {t(`compression.vacuum.blocked.${vacuumBlocked}` as never, {
                defaultValue: vacuumBlocked,
              })}
            </p>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {/* 「停止」只在真有一趟**能停的**在跑时出现。重整那一趟**不画它**：
              VACUUM 是一条语句，没有批间这个时机，后端也会明确拒绝。 */}
          {reclaimingNow && (
            <Button variant="outline" size="sm" onClick={onStop} disabled={stopping}>
              {stopping ? <Loader2 className="size-4 animate-spin" /> : <Square className="size-4" />}
              {stopping ? t("compression.reclaim.stopping") : t("compression.reclaim.stop")}
            </Button>
          )}
          <Button
            variant="outline"
            size="sm"
            onClick={onReclaim}
            disabled={reclaiming || blocked !== null}
          >
            {reclaimingNow ? (
              <>
                <Loader2 className="size-4 animate-spin" />
                {t("compression.reclaim.running")}
              </>
            ) : (
              <>
                <HardDrive className="size-4" />
                {freelistBytes !== null && freelistBytes > 0
                  ? t("compression.reclaim.button", { size: formatBytes(freelistBytes) })
                  : t("compression.reclaim.button_bare")}
              </>
            )}
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={onVacuum}
            disabled={reclaiming || vacuumBlocked !== null}
          >
            {vacuuming ? (
              <>
                <Loader2 className="size-4 animate-spin" />
                {t("compression.vacuum.running")}
              </>
            ) : (
              <>
                <Minimize2 className="size-4" />
                {t("compression.vacuum.button")}
              </>
            )}
          </Button>
        </div>
      </div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px]">
        {/* 只在这一轮确实有东西可放时说代价。没东西可放时的警告是噪音，
            而噪音会让真正的警告失效。 */}
        {blocked === null && freelistBytes !== null && freelistBytes > 0 && (
          <span className="text-status-warning-ink">{t("compression.reclaim.risk_short")}</span>
        )}
        {/* 重整那一条是**更重的一档**（连读都进不来），所以用更重的颜色。
            两条并排不是重复：它们说的是一件事的两种代价，用户要据此选一条。 */}
        {vacuumBlocked === null && freelistBytes !== null && freelistBytes > 0 && (
          <span className="text-status-critical-ink">{t("compression.vacuum.risk_short")}</span>
        )}
      </div>
    </div>
  )
}

function CompressionDiagnostics({
  db,
  sqlite,
  reclaim,
}: {
  db: CompressionStatus["db"]
  sqlite: CompressionStatus["sqlite"]
  reclaim: CompressionStatus["reclaim"]
}) {
  const { t } = useTranslation("config")
  const [open, setOpen] = useState(false)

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
            <ChevronDown
              className={cn("size-3.5 transition-transform", open && "rotate-180")}
              aria-hidden="true"
            />
            {t("compression.diagnostics.title")}
          </span>
          <span className="text-[11px] text-muted-foreground">
            {t("compression.diagnostics.hint")}
          </span>
        </button>
      </CollapsibleTrigger>
      <CollapsibleContent className="space-y-3 pt-3">
        {sqlite && (
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
            <Reading
              label="SQLite"
              value={sqlite.journal.toUpperCase() || "—"}
              hint={
                sqlite.journal === "wal"
                  ? t("compression.sqlite_wal", {
                      size: formatBytes(sqlite.wal_bytes),
                      pages: sqlite.auto_checkpoint_pages || "—",
                    })
                  : t("compression.sqlite_connections", { n: sqlite.connections })
              }
            />
            <Reading
              label={t("compression.sqlite_queue")}
              value={t("compression.sqlite_waiting", { n: sqlite.waiting })}
              hint={t("compression.sqlite_backlog", {
                logs: sqlite.billing_queue,
                audits: sqlite.audit_queue,
              })}
            />
            <Reading
              label={t("compression.sqlite_latency")}
              value={
                sqlite.samples
                  ? `${(sqlite.wait_p99_us / 1000).toFixed(2)} / ${(sqlite.hold_p99_us / 1000).toFixed(2)} ms`
                  : "—"
              }
              hint={t("compression.sqlite_samples", { n: sqlite.samples })}
            />
            <Reading
              label={t("compression.sqlite_busy")}
              value={t("compression.sqlite_retries", {
                busy: sqlite.busy,
                retries: sqlite.retries + sqlite.billing_retries + sqlite.audit_retries,
              })}
              hint={t("compression.sqlite_failures", {
                logs: sqlite.billing_failures,
                audits: sqlite.audit_lost,
              })}
            />
          </div>
        )}

        {db && (
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
            <Reading
              label={t("compression.blocks")}
              value={t("compression.blocks_value", {
                blocks: db.block_rows.toLocaleString(),
                groups: db.block_group_rows.toLocaleString(),
              })}
              help={t("compression.blocks_hint", { size: formatBytes(db.block_group_bytes) })}
            />
          </div>
        )}

        <ReclaimRecord reclaim={reclaim} />
      </CollapsibleContent>
    </Collapsible>
  )
}

function ReclaimRecord({ reclaim }: { reclaim: CompressionStatus["reclaim"] }) {
  const { t } = useTranslation("config")
  const ran = reclaim.status === "done" || reclaim.status === "failed"
  // 换过多少：只有真放过页才说得出这个数。启动期的转换/VACUUM 也记了，
  // 所以它同时是"上次启动时做过什么"的回执。
  const shrank =
    ran && reclaim.file_size_before > 0 && reclaim.file_size_after > 0
      ? reclaim.file_size_after < reclaim.file_size_before
      : false
  // 回执那一行按 kind 分两套说法：重整没有"执行了几条语句"这回事（它是整库重写），
  // 而回收那套里的批量读数正是它的诊断价值所在。老记录没有 kind，按回收看待。
  const lastWasVacuum = reclaim.kind === "vacuum"

  return (
    <div className="space-y-1 border-t border-dashed border-border pt-2">
      <div className="flex flex-wrap items-baseline gap-x-2 text-xs">
        <span className="font-medium text-muted-foreground">
          {t("compression.diagnostics.reclaim_history")}
        </span>
        {ran ? (
          <span className="reading">
            {t("compression.reclaim.freed", {
              size: formatBytes(reclaim.freed_bytes),
            })}
          </span>
        ) : (
          <span className="text-muted-foreground">{t("compression.reclaim.never")}</span>
        )}
      </div>
      {ran && (
        <p className="reading text-[11px] break-all text-muted-foreground">
          {t(lastWasVacuum ? "compression.vacuum.how" : "compression.reclaim.how", {
            reason: t(`compression.reclaim.reason.${reclaim.stop_reason}` as never, {
              defaultValue: reclaim.stop_reason,
            }),
            source: t(`compression.reclaim.source.${reclaim.source}` as never, {
              defaultValue: reclaim.source,
            }),
            duration: formatDurationMs(reclaim.duration_ms),
            calls: reclaim.calls,
          })}
          {/* 持续那一趟要额外说"几轮"：同一个库，`1 轮` 和 `37 轮` 是两次
              完全不同的运维动作，光看耗时看不出来（一次是到点收工，
              一次是一路放到底）。 */}
          {!lastWasVacuum &&
            reclaim.continuous &&
            " · " +
              t("compression.reclaim.rounds", { rounds: reclaim.rounds.toLocaleString() })}
          {/* 批量是**诊断读数**：它由后端按每批实测耗时自己收敛（16–512），
              而这个数直接决定"这个洞要收几轮"。 */}
          {!lastWasVacuum && reclaim.batch_size > 0 &&
            " · " + t("compression.reclaim.batch", { size: reclaim.batch_size })}
          {shrank &&
            " · " +
              t("compression.reclaim.file_change", {
                before: formatBytes(reclaim.file_size_before),
                after: formatBytes(reclaim.file_size_after),
              })}
        </p>
      )}
    </div>
  )
}

function StatusBadge({ status }: { status: CompressionStatus }) {
  const { t } = useTranslation("config")
  // 后端说在跑，就按在跑显示——库里的状态可能是上一次被 kill 剩下的。
  const key = status.running ? "running" : status.state.status
  const tone = status.running
    ? "border-status-good/40 text-status-good-ink"
    : {
        done: "border-status-good/40 text-status-good-ink",
        failed: "border-status-critical/40 text-status-critical-ink",
        paused: "border-status-warning/40 text-status-warning-ink",
      }[key as string] ?? "border-border text-muted-foreground"

  return (
    <Badge variant="outline" className={cn("gap-1 font-normal", tone)}>
      {status.running && <Loader2 className="size-3 animate-spin" />}
      {status.running && <Database className="size-3" />}
      {t(`compression.status.${key}` as never, { defaultValue: key })}
    </Badge>
  )
}

// 迁移只改一次数据形态，定时回收会反复占写锁。两种策略必须分开编辑、提交。
type EditablePolicy = CompressionStatus["policy"] | ReclaimPolicy

const policyFields = {
  batch_rows: { id: "comp-batch-rows", text: "batch_rows", min: 1, max: 4096 },
  batch_bytes: { id: "comp-batch-bytes", text: "batch_bytes", min: 1 },
  quiesce_sec: { id: "comp-quiesce", text: "quiesce", min: 0 },
  batch_interval_ms: { id: "comp-interval", text: "batch_interval", min: 0, max: 5000, step: 50 },
  min_bytes: { id: "reclaim-min-bytes", text: "reclaim.min_bytes", min: 0 },
  check_interval_sec: { id: "reclaim-check-sec", text: "reclaim.check_interval", min: 60, max: 86400, step: 60 },
} as const

type PolicyField = keyof typeof policyFields

function PolicyNumber({ name, value }: { name: PolicyField; value: number }) {
  const { t } = useTranslation("config")
  const { text, ...input } = policyFields[name]
  const label = text === "quiesce" ? "quiesce_sec" : text
  return (
    <div className="space-y-2">
      <FieldLabel
        htmlFor={input.id}
        label={t(`compression.${label}`)}
        help={t(`compression.${text}_help`)}
      />
      <Input {...input} type="number" name={name} defaultValue={value} />
      <p className="text-[11px] text-muted-foreground">{t(`compression.${text}_hint`)}</p>
    </div>
  )
}

function PolicyDialog({ policy, onClose, onSaved }: {
  policy: EditablePolicy
  onClose: () => void
  // load 的返回值还供轮询使用。
  onSaved: () => Promise<unknown>
}) {
  const { t } = useTranslation(["config", "common"])
  const dialogFocus = useDialogReturnFocus()
  const [enabled, setEnabled] = useState(policy.enabled)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const reclaim = "min_bytes" in policy
  const prefix = reclaim ? "compression.reclaim" : "compression"
  const title = t(reclaim ? "compression.reclaim.policy_title" : "compression.edit_title")

  async function save(form: HTMLFormElement) {
    if (saving) return
    const data = new FormData(form)
    // 后端负责把越界值夹回合法区间，不能让浏览器按 min/max/step 拦截提交。
    const number = (name: PolicyField) => Number(data.get(name)) || 0
    setSaving(true)
    setError(null)
    try {
      if (reclaim) {
        await updateReclaimPolicy({
          enabled,
          min_bytes: number("min_bytes"),
          check_interval_sec: number("check_interval_sec"),
        })
      } else {
        await updateCompressionPolicy({
          enabled,
          batch_rows: number("batch_rows"),
          batch_bytes: number("batch_bytes"),
          quiesce_sec: number("quiesce_sec"),
          batch_interval_ms: number("batch_interval_ms"),
        })
      }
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
          <DialogTitle>{title}</DialogTitle>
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
              {reclaim ? (
                <>
                  <PolicyNumber name="min_bytes" value={policy.min_bytes} />
                  <PolicyNumber name="check_interval_sec" value={policy.check_interval_sec} />
                </>
              ) : (
                <>
                  <PolicyNumber name="batch_rows" value={policy.batch_rows} />
                  <PolicyNumber name="batch_bytes" value={policy.batch_bytes} />
                  <PolicyNumber name="quiesce_sec" value={policy.quiesce_sec} />
                  <PolicyNumber name="batch_interval_ms" value={policy.batch_interval_ms} />
                </>
              )}
            </div>
            {reclaim && (
              <p className="text-[11px] text-muted-foreground">
                {t("compression.reclaim.policy_continuous_note")}
              </p>
            )}
          </fieldset>
          {error && (
            <p role="alert" className="break-all text-sm text-status-critical-ink">{error}</p>
          )}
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
