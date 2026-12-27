import * as React from "react"
import { Legend, ResponsiveContainer, Tooltip } from "recharts"

import { cn } from "@/lib/utils"

export type ChartConfig = Record<string, { label: string; color?: string }>

const ChartContext = React.createContext<ChartConfig>({})

type ChartContainerProps = {
  className?: string
  config: ChartConfig
  children: React.ComponentProps<typeof ResponsiveContainer>["children"]
}

export function ChartContainer({ className, config, children }: ChartContainerProps) {
  return (
    <ChartContext.Provider value={config}>
      <div
        data-slot="chart"
        className={cn(
          "[&_.recharts-cartesian-axis-tick_text]:fill-muted-foreground [&_.recharts-cartesian-grid_line[stroke='#ccc']]:stroke-border/50 [&_.recharts-curve.recharts-tooltip-cursor]:stroke-border [&_.recharts-polar-grid_[stroke='#ccc']]:stroke-border [&_.recharts-radial-bar-background-sector]:fill-muted [&_.recharts-rectangle.recharts-tooltip-cursor]:fill-muted [&_.recharts-reference-line_[stroke='#ccc']]:stroke-border flex aspect-video justify-center text-xs [&_.recharts-dot[stroke='#fff']]:stroke-transparent [&_.recharts-layer]:outline-hidden [&_.recharts-sector]:outline-hidden [&_.recharts-sector[stroke='#fff']]:stroke-transparent [&_.recharts-surface]:outline-hidden",
          className
        )}
      >
        <ResponsiveContainer>{children}</ResponsiveContainer>
      </div>
    </ChartContext.Provider>
  )
}

type TooltipContentProps = React.ComponentProps<typeof Tooltip> & { hideLabel?: boolean }

export function ChartTooltipContent({
  active,
  payload,
  label,
  labelFormatter,
  hideLabel,
  formatter,
}: TooltipContentProps) {
  const config = React.useContext(ChartContext)
  if (!active || !payload?.length) return null

  const first = payload[0]
  const title = typeof label === "string"
    ? config[label]?.label || label
    : label ?? config[String(first.dataKey ?? first.name)]?.label

  return (
    <div className="border-border/50 bg-background grid min-w-[8rem] items-start gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs shadow-xl">
      {!hideLabel && (labelFormatter || title) ? (
        <div className="font-medium">{labelFormatter ? labelFormatter(title, payload) : title}</div>
      ) : null}
      <div className="grid gap-1.5">
        {payload.map((item, index) => (
          <div key={item.dataKey} className="flex w-full flex-wrap items-center gap-2">
            {formatter && item.value !== undefined && item.name ? (
              formatter(item.value, item.name, item, index, item.payload)
            ) : (
              <>
                <div
                  className="h-2.5 w-2.5 shrink-0 rounded-[2px]"
                  style={{ backgroundColor: item.payload.fill || item.color }}
                />
                <div className="flex flex-1 items-center justify-between leading-none">
                  <div className="grid gap-1.5">
                    <span className="text-muted-foreground">
                      {config[String(item.dataKey)]?.label || item.name}
                    </span>
                  </div>
                  {item.value && (
                    <span className="text-foreground font-mono font-medium tabular-nums">
                      {item.value.toLocaleString()}
                    </span>
                  )}
                </div>
              </>
            )}
          </div>
        ))}
      </div>
    </div>
  )
}

export function ChartLegendContent({ payload }: Pick<React.ComponentProps<typeof Legend>, "payload">) {
  const config = React.useContext(ChartContext)
  if (!payload?.length) return null

  return (
    <div className="flex items-center justify-center gap-4 pt-3">
      {payload.map((item) => (
        <div key={item.value} className="flex items-center gap-1.5">
          <div
            className="h-2 w-2 shrink-0 rounded-[2px]"
            style={{ backgroundColor: item.color }}
          />
          {config[String(item.dataKey)]?.label}
        </div>
      ))}
    </div>
  )
}

export { Tooltip as ChartTooltip, Legend as ChartLegend }
