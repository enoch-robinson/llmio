import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { Check, Copy, ScanSearch } from "lucide-react"
import { toast } from "sonner"
import { z } from "zod"
import { MultiSelectFilter } from "@/components/multi-select-filter"
import { Button } from "@/components/ui/button"
import { apiRequest } from "@/lib/api/request"
import { copyToClipboard } from "@/lib/utils"

const categorySchema = z.enum(["API_KEY", "SECRET", "PRIVATE_KEY", "TOKEN", "PASSWORD", "DB_PASSWORD", "EMAIL"])
const findingSchema = z.object({
  kind: categorySchema, rule: z.string(), path: z.string(),
  field_index: z.int(), offset: z.int(), count: z.int().nonnegative(),
})
const analysisSchema = z.object({
  detector_version: z.string(), partial: z.boolean(), omitted: z.int().nonnegative(),
  findings: z.array(findingSchema),
})
type Category = z.infer<typeof categorySchema>
type Analysis = z.infer<typeof analysisSchema>
type Feedback = "confirmed" | "false_positive"

function findingKey({ kind, rule, path, field_index, offset, count }: Analysis["findings"][number]) {
  return JSON.stringify([kind, rule, path, field_index, offset, count])
}

export function LogPrivacyAnalysis({ logId }: { logId: number }) {
  const { t } = useTranslation("logs", { keyPrefix: "privacyAnalysis" })
  const { t: logs } = useTranslation("logs")
  const [result, setResult] = useState<Analysis>()
  const [marks, setMarks] = useState(new Map<string, Feedback>())
  const [missed, setMissed] = useState<Category[]>([])
  const [status, setStatus] = useState<"idle" | "busy" | "failed">("idle")
  const request = useRef<AbortController | null>(null)
  useEffect(() => () => request.current?.abort(), [])

  async function analyze() {
    if (request.current) return
    const controller = new AbortController()
    request.current = controller
    setStatus("busy")
    try {
      const data = await apiRequest(`/privacy/analyze/${logId}`, { method: "POST", signal: controller.signal })
      if (controller.signal.aborted) return
      const next = analysisSchema.parse(data)
      const keys = new Set(next.findings.map(findingKey))
      setMarks(previous => new Map([...previous].filter(([key]) => keys.has(key))))
      setResult(next)
      setStatus("idle")
    } catch {
      if (!controller.signal.aborted) setStatus("failed")
    } finally {
      request.current = null
    }
  }

  function toggle(key: string, feedback: Feedback) {
    const next = new Map(marks)
    if (next.get(key) === feedback) next.delete(key)
    else next.set(key, feedback)
    setMarks(next)
  }

  async function copy(data: Analysis) {
    const report = {
      schema_version: 1,
      detector_version: data.detector_version,
      partial: data.partial,
      omitted: data.omitted,
      findings: data.findings.map(f => ({ ...findingSchema.parse(f), feedback: marks.get(findingKey(f)) ?? null })),
      missed,
    }
    try {
      await copyToClipboard(JSON.stringify(report, null, 2))
      toast.success(logs("chat_io.copied"))
    } catch {
      toast.error(logs("chat_io.copy_failed"))
    }
  }

  const category = (kind: Category) => t(`category.${kind}` as const)
  const current = status === "idle" ? result : undefined
  return (
    <section className="space-y-3 text-sm" aria-label={t("start")}>
      <div className="flex flex-wrap items-center gap-3">
        <Button size="sm" variant="outline" disabled={status === "busy"} onClick={analyze}>
          <ScanSearch />{status === "busy" ? t("busy") : result ? t("retry") : t("start")}
        </Button>
        {status === "failed" && <span role="alert" className="text-destructive">{t("failed")}</span>}
        {current && <>
          <MultiSelectFilter label={t("missed")} emptyText={t("missed")} selected={missed}
            options={categorySchema.options.map(value => ({ value, label: category(value) }))}
            onToggle={value => {
                          const kind = categorySchema.parse(value)
                          setMissed(old => old.includes(kind) ? old.filter(k => k !== kind) : [...old, kind])
                        }} />
          <Button size="sm" variant="outline" onClick={() => copy(current)}><Copy />{t("copy")}</Button>
        </>}
      </div>
      {current && <>
        <div role="status" className="flex flex-wrap gap-3 [overflow-wrap:anywhere]">
          <code className="text-muted-foreground">{current.detector_version}</code>
          {current.partial && <strong>{t("partial")}</strong>}
          {current.omitted > 0 && <span>{t("omitted", { n: current.omitted })}</span>}
          {!current.partial && !current.omitted && !current.findings.length && <span>{t("empty")}</span>}
          {missed.length > 0 && <span>{t("missed")}: {missed.map(category).join(", ")}</span>}
        </div>
        <ul className="max-h-[45vh] divide-y overflow-y-auto">
          {current.findings.map((finding, index) => {
            const key = findingKey(finding)
            return <li key={index} className="flex flex-wrap items-center justify-between gap-3 py-3">
              <div className="min-w-0 [overflow-wrap:anywhere]">
                <strong>{category(finding.kind)} × {finding.count}</strong> <code>{finding.rule}</code>
                <div className="text-xs text-muted-foreground">
                  <code>{finding.path}</code> {t("position", { index: finding.field_index, offset: finding.offset })}
                </div>
              </div>
              <div className="flex flex-wrap gap-1.5">
                {(["confirmed", "false_positive"] as const).map(value => {
                  const pressed = marks.get(key) === value
                  return <Button key={value} size="sm" variant={pressed ? "secondary" : "outline"}
                    aria-pressed={pressed} onClick={() => toggle(key, value)}>
                    {pressed && <Check />}{value === "confirmed" ? t("confirm") : t("falsePositive")}
                  </Button>
                })}
              </div>
            </li>
          })}
        </ul>
      </>}
    </section>
  )
}
