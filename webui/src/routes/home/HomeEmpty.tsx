import { ArrowUpRight } from "lucide-react"
import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { Link } from "react-router-dom"

import { EmptyState } from "@/components/state-views"
import { Card, CardContent } from "@/components/ui/card"
import { getAuthKeysList, getLogs, getModelsWithCounts } from "@/lib/api"

const steps = [
  ["providers", "/providers"],
  ["models", "/models"],
  ["auth_keys", "/auth-keys"],
  ["quickstart", "/quickstart"],
  ["logs", "/logs"],
] as const

type Step = (typeof steps)[number][0]

async function confirmNoHistory() {
  const history = await getLogs(1, 1).catch(() => null)
  return history?.total === 0 && !history.inflight_total && history.data?.length === 0
}

export function HomeEmpty({ checkHistory }: { checkHistory: boolean }) {
  const { t } = useTranslation(["home", "layout"])
  const historyCheck = useRef<Promise<boolean> | null>(null)
  const [next, setNext] = useState<Step | "unverified" | null>(null)

  useEffect(() => {
    if (!checkHistory) return
    let active = true
    async function checkSetup() {
      historyCheck.current ??= confirmNoHistory()
      const noHistory = await historyCheck.current
      if (!active || !noHistory) return

      setNext("unverified")
      const models = await getModelsWithCounts().catch(() => null)
      if (!active || !Array.isArray(models)) return
      if (!models.length) return setNext("providers")
      if (!models.some((model) => model.association_count > 0)) {
        if (models.every((model) => model.association_count === 0)) setNext("models")
        return
      }

      const keys = await getAuthKeysList({ usable: true }).catch(() => null)
      if (active && Array.isArray(keys)) {
        setNext(keys.some((key) => key.id > 0) ? "quickstart" : "auth_keys")
      }
    }
    void checkSetup()
    return () => { active = false }
  }, [checkHistory])

  if (!checkHistory || !next) {
    return <EmptyState title={t("home:empty.no_data")} hint={t("home:empty.no_data_hint")} />
  }

  return (
    <Card className="min-w-0">
      <CardContent className="mx-auto w-full min-w-0 max-w-2xl">
        <h2 className="text-base font-semibold">{t("home:guide.title")}</h2>
        <ol className="mt-3 space-y-1">
          {steps.map(([step, to], index) => (
            <li key={step}>
              <Link
                to={to}
                aria-current={next === step ? "step" : undefined}
                className="flex items-center gap-3 rounded-md p-2 text-sm hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring aria-[current=step]:bg-accent"
              >
                <span aria-hidden="true" className="text-xs text-muted-foreground tabular-nums">{index + 1}</span>
                <span className="min-w-0 flex-1 wrap-anywhere">
                  <span className="flex flex-wrap items-baseline gap-x-2 font-medium">
                    {t(`layout:nav.${step}`)}
                    {next === step && <span className="text-xs text-primary">{t("home:guide.next")}</span>}
                  </span>
                  <span className="block text-xs text-muted-foreground">
                    {t(`home:guide.${step === "models" && next === step ? "associate" : step}`)}
                  </span>
                </span>
                <ArrowUpRight className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
              </Link>
            </li>
          ))}
        </ol>
      </CardContent>
    </Card>
  )
}
