import { useMemo, type ReactNode } from "react"
import { useTranslation } from "react-i18next"

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import type { ChatIO, ChatLog } from "@/lib/api"

import { compareResponseInputs, terminalCacheCounts } from "@/lib/compare-cache"
import { formatNumber } from "@/lib/format"
import { cacheFields, cacheMetadata, type CacheCount } from "@/lib/log-cache"

type Sample = { id: number; log: ChatLog | null; io: ChatIO | null; error: string | null }
const fields = ["key", "definitions", "order", "instructions", "developer", "reasoning"] as const

export function LogCacheComparison({ items, children }: { items: Sample[]; children: ReactNode }) {
  const { t } = useTranslation(["compare", "logs"])
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-sm font-medium">{t("logs:cache.title")}</CardTitle>
        <CardDescription>{t("continuity.outboundScope")}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-3">
        <div className="grid gap-4 md:grid-cols-2">
          {items.map(({ id, log, error }) => {
            const cache = log && cacheMetadata(log)
            return (
              <div key={id} className="min-w-0 space-y-1.5 text-xs">
                <p className="font-medium">#{id}</p>
                {cache ? (
                  <dl className="space-y-1.5">
                    <div className="flex justify-between gap-3">
                      <dt className="text-muted-foreground">{t("logs:cache.read")}</dt>
                      <dd>{typeof cache.read === "number" ? formatNumber(cache.read)
                        : cache.read === "invalid" ? t("logs:cache.invalid") : t("logs:table.cache_unreported")}</dd>
                    </div>
                    {cacheFields(cache, key => t(key as never)).map(([label, value]) => (
                      <div key={label} className="flex justify-between gap-3">
                        <dt className="text-muted-foreground">{label}</dt>
                        <dd className="max-w-[60%] text-right">{value}</dd>
                      </div>
                    ))}
                  </dl>
                ) : <p>{t(error ? "table.load_failed" : "table.missing")}</p>}
              </div>
            )
          })}
        </div>
        {children}
      </CardContent>
    </Card>
  )
}

export function ResponseCacheComparison({ first, second }: { first: Sample; second: Sample }) {
  const { t } = useTranslation("compare")
  const result = useMemo(() => first.io && second.io && compareResponseInputs(first.io.Input, second.io.Input),
    [first.io, second.io])
  const history = result?.history

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm font-medium">
          <span>{t("continuity.title")}</span>
          <span className="text-xs font-normal text-muted-foreground">
            {t("continuity.direction", { from: first.id, to: second.id })}
          </span>
        </CardTitle>
        <CardDescription>{t("continuity.scope")}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-3 text-sm">
        {result ? (
          <>
            <p className="font-medium">
              {history ? t(`continuity.history.${history.kind}`, { common: history.common, n: history.common + 1 })
                : t("continuity.history.unknown")}
            </p>
            <dl className="grid gap-x-6 gap-y-1.5 md:grid-cols-2 xl:grid-cols-3">
              {fields.map(field => (
                <div key={field} className="flex flex-wrap justify-between gap-x-3">
                  <dt className="text-muted-foreground">{t(`continuity.${field}`)}</dt>
                  <dd>{t(`continuity.${result[field]}`)}</dd>
                </div>
              ))}
            </dl>
          </>
        ) : (
          <p className="text-muted-foreground">{t("continuity.unavailable")}</p>
        )}
        <div className="grid gap-3 border-t border-border pt-3 md:grid-cols-2">
          <SampleCounts {...first} />
          <SampleCounts {...second} />
        </div>
      </CardContent>
    </Card>
  )
}

function SampleCounts({ id, log, io, error }: Sample) {
  const { t } = useTranslation(["compare", "logs"])
  const response = useMemo(() => terminalCacheCounts(io ?? {}), [io])
  const counts = log && cacheMetadata(log)
  const changed = counts?.diagnostic?.keyChanged
  const display = (count: CacheCount) => typeof count === "number" ? formatNumber(count)
    : count === "invalid" ? t("logs:cache.invalid") : t("continuity.unknown")

  return (
    <div className="space-y-1 text-xs tabular-nums">
      <p className="font-medium">#{id} · {t("continuity.tokens")}</p>
      {error && <p className="text-status-critical-ink">{t("table.load_failed")}</p>}
      {(["read", "write"] as const).map(field => {
        const saved = response[field]
        const logged = counts?.[field] ?? null
        return (
          <p key={field} className="flex flex-wrap gap-x-2">
            <span>{t(`continuity.${field}`, {
              response: display(saved),
              log: logged === null && log && log.prompt_tokens > 0 ? t("logs:table.cache_unreported") : display(logged),
            })}</span>
            {typeof saved === "number" && typeof logged === "number" && saved !== logged && (
              <span className="text-status-warning-ink">{t("continuity.mismatch")}</span>
            )}
          </p>
        )
      })}
      {typeof changed === "boolean" && (
        <p>{t("continuity.keyChanged", { value: t(changed ? "diagnostic.values.yes" : "diagnostic.values.no") })}</p>
      )}
    </div>
  )
}
