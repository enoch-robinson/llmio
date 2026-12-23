import { useState } from "react"
import { useTranslation } from "react-i18next"
import { ChevronRight, ExternalLink, RefreshCw } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader } from "@/components/ui/card"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { expiresAt } from "@/hooks/use-chatgpt-quota"
import type { QuotaItem, QuotaViewPrefs } from "@/lib/quota"
import { QuotaChart } from "./quota-card"
import {
  CHATGPT_USAGE_URL, setChatgptDiagnostics, type ChatgptQuota,
} from "./providers/chatgpt-api"

export function ChatgptQuotaCard({ snapshot, reload, prefs }: {
  snapshot: ChatgptQuota
  reload: () => Promise<void>
  prefs: QuotaViewPrefs
}) {
  const { t } = useTranslation("quota")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(false)
  const { windows, diagnostics } = snapshot.quota
  const update = async (toggle: boolean) => {
    if (!snapshot.authorized_at) return
    setError(false)
    setBusy(true)
    try {
      if (toggle) await setChatgptDiagnostics({
        authorized_at: snapshot.authorized_at, enabled: !diagnostics,
      })
    } catch {
      setError(true)
    } finally {
      await reload()
      setBusy(false)
    }
  }
  const items = windows.filter(w => expiresAt(w) > Date.now()).map((w): QuotaItem & { observed: string; period: string } => {
    const { minutes, used_percent: used } = w
    const label = minutes % 1440 === 0 ? t("chatgpt.days", { n: minutes / 1440 })
      : minutes % 60 === 0 ? t("chatgpt.hours", { n: minutes / 60 }) : t("chatgpt.minutes", { n: minutes })
    const remaining = Math.round((100 - used) * 10) / 10
    const text = t("chatgpt.remaining", { n: remaining })
    const caption = prefs.chartStyle === "progress"
      ? `${label} · ${t("card.bar_used", { percent: Math.round(used * 10) / 10 })}` : label
    return {
      id: String(minutes), period: label, label: caption, used, total: 100, percent: used, remaining,
      unit: "%", window: "", resetAt: w.reset_at, observed: w.observed_at,
      status: used >= 100 ? "exhausted" : used >= 80 ? "warning" : "ok",
      text, format: text,
    }
  })
  return (
    <Card className="flex min-w-0 flex-col gap-2 py-3">
      <CardHeader className="flex flex-wrap items-center gap-2 px-3">
        <span className="mr-auto text-sm font-semibold">ChatGPT</span>
        <Button size="sm" variant="link" className="h-7 px-0" asChild>
          <a href={CHATGPT_USAGE_URL} target="_blank" rel="noopener noreferrer">
            {t("chatgpt.official")} <ExternalLink aria-hidden="true" />
          </a>
        </Button>
        <Button size="icon" variant="ghost" className="size-7" disabled={busy}
          aria-label={t("chatgpt.refresh")} title={t("chatgpt.refresh")} onClick={() => void update(false)}>
          <RefreshCw className={busy ? "animate-spin" : ""} />
        </Button>
      </CardHeader>
      <CardContent className="space-y-2 px-3">
        {!items.length && <p className="text-xs text-muted-foreground">{t("chatgpt.pending")}</p>}
        {items.length > 0 && (
          <QuotaChart items={items} style={prefs.chartStyle} prefs={prefs} sourceId=":siwc"
            editable={false} showMeta={false} onEditItem={() => {}} />
        )}
        {prefs.showMeta && items.map(it => (
          <p key={it.id} className="text-xs text-muted-foreground">
            {items.length > 1 && `${it.period} · `}
            {t("last_updated", { time: new Date(it.observed).toLocaleString() })}
            {it.resetAt && ` · ${t("chatgpt.reset", { time: new Date(it.resetAt).toLocaleString() })}`}
          </p>
        ))}
        <Collapsible className="text-xs text-muted-foreground">
          <CollapsibleTrigger className="group flex items-center gap-1 py-1 hover:text-foreground">
            <ChevronRight className="size-3 group-data-[state=open]:rotate-90" aria-hidden="true" />
            {t("chatgpt.diagnostics")}
            {diagnostics && ` · ${t("chatgpt.until", { time: new Date(diagnostics.expires_at).toLocaleTimeString() })}`}
          </CollapsibleTrigger>
          <CollapsibleContent>
            {diagnostics && <dl className="grid grid-cols-2 gap-2 py-2">
              <div><dt>{t("chatgpt.headers")}</dt><dd>{diagnostics.header_hits} / {diagnostics.responses}</dd></div>
              <div><dt>{t("chatgpt.events")}</dt><dd>{diagnostics.sse_hits} / {diagnostics.events}</dd></div>
            </dl>}
            <Button variant="outline" size="sm" disabled={busy} onClick={() => void update(true)}>
              {diagnostics ? t("chatgpt.stop") : t("chatgpt.start")}
            </Button>
            {error && <p role="alert">{t("chatgpt.failed")}</p>}
          </CollapsibleContent>
        </Collapsible>
      </CardContent>
    </Card>
  )
}
