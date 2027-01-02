import { ChevronDown } from "lucide-react"
import { useState } from "react"
import { useTranslation } from "react-i18next"

import { CostTrendChart } from "@/components/charts/trend-charts"
import { Panel } from "@/components/panel"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { costTotals } from "@/lib/analytics"
import type { StatsResult } from "@/lib/api"
import { formatCost } from "@/lib/format"

export function CostSummary({ costs, compact = false, selected }: {
  costs: [string, number][]
  compact?: boolean
  selected?: string
}) {
  const { t } = useTranslation("home")
  const amounts = costs.map(([currency, amount]) => (
    <span
      key={currency}
      aria-current={currency === selected ? "true" : undefined}
      className="max-w-full [overflow-wrap:anywhere] aria-current:font-semibold"
    >
      {formatCost(amount, currency)}
    </span>
  ))
  return (
    <div className="reading flex flex-wrap gap-x-3 gap-y-0.5">
      {compact ? amounts.slice(0, 2) : amounts}
      {compact && amounts.length > 2 && (
        <Collapsible className="w-full">
          <CollapsibleTrigger className="flex min-h-(--control-sm) items-center gap-1 text-xs font-normal text-muted-foreground hover:text-foreground data-[state=open]:[&>svg]:rotate-180">
            {t("kpi.cost_more", { count: amounts.length - 2 })}
            <ChevronDown className="size-3" aria-hidden="true" />
          </CollapsibleTrigger>
          <CollapsibleContent className="flex flex-col">{amounts.slice(2)}</CollapsibleContent>
        </Collapsible>
      )}
    </div>
  )
}

function CurrencyPicker({ currencies, value, onChange }: {
  currencies: string[]
  value: string
  onChange: (value: string) => void
}) {
  const { t } = useTranslation("home")
  const label = t("trend.cost_currency")
  if (currencies.length > 3) {
    return (
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger aria-label={label} size="sm"><SelectValue /></SelectTrigger>
        <SelectContent>
          {currencies.map((c) => <SelectItem key={c} value={c}>{c}</SelectItem>)}
        </SelectContent>
      </Select>
    )
  }
  return (
    <ToggleGroup
      type="single"
      role="radiogroup"
      aria-label={label}
      value={value}
      onValueChange={(next) => { if (next) onChange(next) }}
    >
      {currencies.map((c) => <ToggleGroupItem key={c} value={c} size="sm">{c}</ToggleGroupItem>)}
    </ToggleGroup>
  )
}

export function CostTrendPanel({ stats, note, className }: {
  stats: StatsResult
  note?: string
  className?: string
}) {
  const { t } = useTranslation("home")
  const [selected, setSelected] = useState("")
  const { kpi, trend } = stats
  const costs = costTotals(kpi)
  const excluded = kpi.unassignedCostCount ? t("kpi.cost_unassigned", { count: kpi.unassignedCostCount }) : null
  if (!costs.length) {
    return <p className={`text-sm text-muted-foreground ${className ?? ""}`}>{excluded ?? t("kpi.cost_unavailable")}</p>
  }
  const [currency, amount] = costs.find(([c]) => c === selected) ?? costs[0]
  const multiple = costs.length > 1
  const total = formatCost(amount, currency)
  return (
    <Panel
      title={t("trend.cost")}
      className={className}
      note={note && !multiple ? `${note} · ${total}` : note}
      action={multiple && (
        <CurrencyPicker currencies={costs.map(([c]) => c)} value={currency} onChange={setSelected} />
      )}
    >
      {multiple && note && <CostSummary costs={costs} selected={currency} />}
      <CostTrendChart data={trend} currency={currency} byCurrency={!!kpi.costByCurrency} />
      {!note && (
        <p className="mt-1 text-center text-xs text-muted-foreground">
          {t("kpi.cost_hint")}{multiple && ` · ${total}`}
        </p>
      )}
      {excluded && <p className="mt-1 text-xs text-muted-foreground">{excluded}</p>}
    </Panel>
  )
}
