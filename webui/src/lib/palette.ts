// 分类色板由 index.css 定义。越界时固定在最后一槽，避免与首个系列同色。
export const SERIES_COUNT = 8

export function seriesVar(index: number): string {
  if (!Number.isFinite(index) || index < 0) return "var(--series-1)"
  const clamped = Math.min(Math.floor(index), SERIES_COUNT - 1)
  return `var(--series-${clamped + 1})`
}

// 状态颜色与图标和文字配合使用。
export const STATUS = {
  good: { fill: "var(--status-good)", ink: "var(--status-good-ink)" },
  warning: { fill: "var(--status-warning)", ink: "var(--status-warning-ink)" },
  serious: { fill: "var(--status-serious)", ink: "var(--status-serious-ink)" },
  critical: { fill: "var(--status-critical)", ink: "var(--status-critical-ink)" },
} as const

export type StatusKey = keyof typeof STATUS
