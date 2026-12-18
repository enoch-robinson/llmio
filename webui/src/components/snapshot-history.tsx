import { useRef, useState, type ChangeEvent } from "react"
import { useTranslation } from "react-i18next"
import { Download, FileUp, Trash2 } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { AgentSnapshotData, AgentSnapshotKeyData } from "@/lib/agent-snapshot"
import { formatCost, formatFull } from "@/lib/format"
import {
  SNAPSHOT_HISTORY_MAX_BYTES, SNAPSHOT_HISTORY_VERSION, compareSnapshotHistory,
  parseSnapshotHistory, serializeSnapshotHistory, type SnapshotHistoryError,
  type SnapshotHistorySnapshot,
} from "@/lib/snapshot-history"
const ACTION = "h-6 gap-1 px-1.5 text-[11px]"
type UiError = SnapshotHistoryError | "readFailed"
const ERROR_KEYS: Record<UiError,
  | "snapshotHistory.errors.tooLarge" | "snapshotHistory.errors.invalidJson"
  | "snapshotHistory.errors.unsupportedVersion" | "snapshotHistory.errors.invalidSchema"
  | "snapshotHistory.errors.readFailed"> = {
  tooLarge: "snapshotHistory.errors.tooLarge", invalidJson: "snapshotHistory.errors.invalidJson",
  unsupportedVersion: "snapshotHistory.errors.unsupportedVersion",
  invalidSchema: "snapshotHistory.errors.invalidSchema", readFailed: "snapshotHistory.errors.readFailed",
}
export interface SnapshotHistoryProps { data: AgentSnapshotData }
function readFile(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => typeof reader.result === "string" ? resolve(reader.result) : reject(new Error("read"))
    reader.onerror = () => reject(new Error("read"))
    reader.readAsText(file)
  })
}
export function SnapshotHistory({ data }: SnapshotHistoryProps) {
  const { t } = useTranslation("common")
  const inputRef = useRef<HTMLInputElement>(null), loadRef = useRef(0)
  const [history, setHistory] = useState<SnapshotHistorySnapshot | null>(null)
  const [error, setError] = useState<UiError | null>(null)
  const comparison = history ? compareSnapshotHistory(data, history) : null
  const unknown = t("agentSnapshot.unknown")
  const download = () => {
    const url = URL.createObjectURL(new Blob([serializeSnapshotHistory(data)], { type: "application/json" }))
    const link = document.createElement("a")
    link.href = url; link.download = `llmio-agent-snapshot-v${SNAPSHOT_HISTORY_VERSION}.json`
    document.body.append(link); link.click(); link.remove(); URL.revokeObjectURL(url)
  }
  const clear = () => {
    loadRef.current += 1; setHistory(null); setError(null)
    if (inputRef.current) inputRef.current.value = ""
  }
  const onFile = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0]
    event.target.value = ""
    if (!file) return
    const load = ++loadRef.current
    setHistory(null); setError(null)
    if (file.size > SNAPSHOT_HISTORY_MAX_BYTES) { setError("tooLarge"); return }
    try {
      const result = parseSnapshotHistory(await readFile(file))
      if (loadRef.current !== load) return
      setHistory(result.ok ? result.snapshot : null); setError(result.ok ? null : result.error)
    } catch {
      if (loadRef.current !== load) return
      setHistory(null); setError("readFailed")
    }
  }
  const k = data.keyData, hk = history?.keyData ?? null
  const rate = (v: number | null) => v === null ? unknown : `${v.toFixed(1)}%`
  const num = (v: number | null) => v === null ? unknown : String(v)
  const signed = (v: number | null, d: number) => v === null ? unknown : `${v > 0 ? "+" : ""}${v.toFixed(d)}`
  const cost = (key: AgentSnapshotKeyData) => key.mixedCurrency ? t("agentSnapshot.mixedCurrencyNoCost")
    : key.cost === null || key.currency === null ? unknown : `${formatCost(key.cost, key.currency)} (${key.currency})`
  const delta = (v: number | null, d: number) => !comparison?.totalsComparable ? t("snapshotHistory.notComputed") : signed(v, d)
  const costDelta = () => !comparison?.totalsComparable ? t("snapshotHistory.notComputed")
    : comparison.costStatus === "comparable" ? signed(comparison.deltas.cost, 4)
    : comparison.costStatus === "mixed" ? t("agentSnapshot.mixedCurrencyNoCost")
    : comparison.costStatus === "differentCurrency" ? t("snapshotHistory.currencyDiff") : unknown
  const rows: [string, string, string, string][] = history && hk && comparison ? [
    [t("agentSnapshot.metrics.total"), String(k.total), String(hk.total), delta(comparison.deltas.total, 0)],
    [t("agentSnapshot.metrics.failed"), String(k.failed), String(hk.failed), delta(comparison.deltas.failed, 0)],
    [t("agentSnapshot.metrics.successRate"), rate(k.successRate), rate(hk.successRate), delta(comparison.deltas.successRate, 1)],
    [t("agentSnapshot.metrics.totalTokens"), String(k.totalTokens), String(hk.totalTokens), delta(comparison.deltas.totalTokens, 0)],
    [t("agentSnapshot.metrics.firstChunkP95"), num(k.firstChunkMs.p95), num(hk.firstChunkMs.p95), delta(comparison.deltas.firstChunkP95, 2)],
    [t("agentSnapshot.metrics.cost"), cost(k), cost(hk), costDelta()],
  ] : []
  return (
    <section className="grid min-w-0 gap-1.5" aria-label={t("snapshotHistory.title")}>
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-1.5">
        <h4 className="text-[11px] font-medium text-muted-foreground">{t("snapshotHistory.title")}</h4>
        <div className="flex flex-wrap items-center gap-1">
          <Button type="button" variant="outline" size="sm" className={ACTION} aria-label={t("snapshotHistory.download")} onClick={download}>
            <Download className="size-3.5" aria-hidden="true" /><span>{t("snapshotHistory.download")}</span>
          </Button>
          <input ref={inputRef} type="file" accept="application/json,.json" className="sr-only" aria-label={t("snapshotHistory.fileLabel")} onChange={(event) => void onFile(event)} />
          <Button type="button" variant="outline" size="sm" className={ACTION} aria-label={t("snapshotHistory.load")} onClick={() => inputRef.current?.click()}>
            <FileUp className="size-3.5" aria-hidden="true" /><span>{t("snapshotHistory.load")}</span>
          </Button>
          {(history || error) && (
            <Button type="button" variant="ghost" size="sm" className={ACTION} aria-label={t("snapshotHistory.remove")} onClick={clear}>
              <Trash2 className="size-3.5" aria-hidden="true" /><span>{t("snapshotHistory.remove")}</span>
            </Button>
          )}
        </div>
      </div>
      <p className="text-[11px] text-muted-foreground">{t("snapshotHistory.description")}</p>
      {error && <p role="alert" className="text-[11px] text-destructive">{t(ERROR_KEYS[error])}</p>}
      {history && comparison && hk && (
        <div className="grid min-w-0 gap-1 text-[11px] tabular-nums">
          <div className="flex flex-wrap gap-x-3 gap-y-1 text-muted-foreground">
            <span>{t("agentSnapshot.snapshotTime")}: {history.generatedAt === null ? unknown : formatFull(history.generatedAt)}</span>
            <span>{t("agentSnapshot.range")}: {history.range ? `${formatFull(history.range.from)} – ${formatFull(history.range.to)}` : unknown}</span>
            <span>{t(history.statsTruncated ? "agentSnapshot.truncated" : "agentSnapshot.complete")}</span>
            <span>{t(`agentSnapshot.views.${history.view}` as never)}</span>
            <span>{t("snapshotHistory.filterCounts", { current: data.filter.total, history: history.filter.total })}</span>
          </div>
          <p className="text-muted-foreground">{t("snapshotHistory.notRestored")}</p>
          {!comparison.totalsComparable && (
            <p role="status" className="text-status-warning-ink">
              {t(comparison.truncated ? "snapshotHistory.truncatedBlock" : "snapshotHistory.windowDiff")}
            </p>
          )}
          <div className="grid grid-cols-[minmax(0,1fr)_repeat(3,minmax(0,auto))] gap-x-3 gap-y-0.5">
            <span /><span className="text-right text-muted-foreground">{t("snapshotHistory.current")}</span>
            <span className="text-right text-muted-foreground">{t("snapshotHistory.history")}</span>
            <span className="text-right text-muted-foreground">{t("snapshotHistory.delta")}</span>
            {rows.map(([label, current, historical, change]) => (
              <div key={label} className="contents">
                <span className="truncate text-muted-foreground">{label}</span>
                <span className="text-right">{current}</span>
                <span className="text-right">{historical}</span>
                <span className="text-right">{change}</span>
              </div>
            ))}
          </div>
        </div>
      )}
    </section>
  )
}
