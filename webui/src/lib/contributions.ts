import type {
  AgentSnapshotKeyData,
  AgentSnapshotPrevious,
  AgentSnapshotProviderGroup,
} from "@/lib/agent-snapshot"

export type ContributionReason =
  | "not_ready" | "truncated" | "mixed_currency" | "currency_mismatch" | "cost_unavailable"
export type FailureSplitReason = "status_filter"

export interface ContributionDelta {
  aliasIndex: number
  delta: number
}
export interface FailedContributionDelta extends ContributionDelta {
  /** Failure count change attributable to finished-request volume change. */
  traffic: number | null
  /** Failure count change attributable to the provider's own failure-rate change. */
  rate: number | null
  /** Failure-rate change in percentage points. */
  rateDelta: number | null
}
export interface ContributionMetric<T extends ContributionDelta = ContributionDelta> {
  reason: ContributionReason | null
  totalDelta: number | null
  increases: T[]
  decreases: T[]
  /** Total delta minus matched provider deltas: unmatched or omitted groups stay here. */
  otherDelta: number | null
}
export interface AgentSnapshotContributions {
  currency: string | null
  omittedProviders: number
  unmatchedProviders: number
  failedSplitReason: FailureSplitReason | null
  failed: ContributionMetric<FailedContributionDelta>
  tokens: ContributionMetric
  cost: ContributionMetric
}
export interface ContributionInput {
  statsTruncated: boolean
  keyData: AgentSnapshotKeyData
  providerGroups: AgentSnapshotProviderGroup[]
  providerGroupsOmitted: number
  previous: Pick<AgentSnapshotPrevious, "status" | "truncated" | "keyData" | "providerGroups" | "providerGroupsOmitted">
  /** 状态筛选只保留 success 或 error 一侧时分母不完整，不能拆分失败次数。 */
  canSplitFailures?: boolean
}

const round = (value: number, digits: number): number => {
  const factor = 10 ** digits
  const result = Math.round(value * factor) / factor
  return Number.isFinite(result) ? result : 0
}

function emptyMetric<T extends ContributionDelta>(reason: ContributionReason | null): ContributionMetric<T> {
  return { reason, totalDelta: null, increases: [], decreases: [], otherDelta: null }
}

function buildMetric<T extends ContributionDelta>(
  totalDelta: number,
  items: T[],
  digits: number
): ContributionMetric<T> {
  const rounded = items
    .map((item) => ({ ...item, delta: round(item.delta, digits) }))
    .filter((item) => item.delta !== 0)
  const matched = rounded.reduce((sum, item) => sum + item.delta, 0)
  return {
    reason: null,
    totalDelta: round(totalDelta, digits),
    increases: rounded.filter((item) => item.delta > 0).sort((a, b) => b.delta - a.delta),
    decreases: rounded.filter((item) => item.delta < 0).sort((a, b) => a.delta - b.delta),
    otherDelta: round(totalDelta - matched, digits),
  }
}

function failureSplit(
  current: AgentSnapshotProviderGroup,
  previous: AgentSnapshotProviderGroup
): Pick<FailedContributionDelta, "traffic" | "rate" | "rateDelta"> {
  const currentFinished = current.success + current.failed
  const previousFinished = previous.success + previous.failed
  if (currentFinished === 0 || previousFinished === 0) {
    return { traffic: null, rate: null, rateDelta: null }
  }
  const currentRate = current.failed / currentFinished
  const previousRate = previous.failed / previousFinished
  return {
    traffic: round((currentFinished - previousFinished) * previousRate, 2),
    rate: round((currentRate - previousRate) * currentFinished, 2),
    rateDelta: round((currentRate - previousRate) * 100, 1),
  }
}

export function buildContributions(input: ContributionInput): AgentSnapshotContributions {
  const {
    statsTruncated, keyData, providerGroups, providerGroupsOmitted, previous,
    canSplitFailures = true,
  } = input
  const currentById = new Map(providerGroups.map((group) => [group.id, group]))
  const previousById = new Map(previous.providerGroups.map((group) => [group.id, group]))
  const matched = providerGroups
    .filter((group) => previousById.has(group.id))
    .map((group) => ({ current: group, previous: previousById.get(group.id)! }))
  const omittedProviders = providerGroupsOmitted + previous.providerGroupsOmitted
  const unmatchedProviders =
    providerGroups.filter((group) => !previousById.has(group.id)).length +
    previous.providerGroups.filter((group) => !currentById.has(group.id)).length

  const blocked: ContributionReason | null =
    previous.status !== "ready" || previous.keyData === null
      ? "not_ready"
      : statsTruncated || previous.truncated
        ? "truncated"
        : null
  if (blocked !== null) {
    return {
      currency: null, omittedProviders, unmatchedProviders, failedSplitReason: null,
      failed: emptyMetric<FailedContributionDelta>(blocked),
      tokens: emptyMetric(blocked),
      cost: emptyMetric(blocked),
    }
  }

  const prevKey = previous.keyData as AgentSnapshotKeyData
  const failedItems = matched.map(({ current, previous: prior }): FailedContributionDelta => ({
    aliasIndex: current.aliasIndex,
    delta: current.failed - prior.failed,
    ...(canSplitFailures
      ? failureSplit(current, prior)
      : { traffic: null, rate: null, rateDelta: null }),
  }))
  const tokenItems = matched.map(({ current, previous: prior }) => ({
    aliasIndex: current.aliasIndex,
    delta: current.totalTokens - prior.totalTokens,
  }))

  const mixed = keyData.mixedCurrency || prevKey.mixedCurrency
  const currency = keyData.currency
  const costReason: ContributionReason | null =
    mixed ? "mixed_currency"
      : currency === null || prevKey.currency === null ? "cost_unavailable"
      : currency !== prevKey.currency ? "currency_mismatch"
      : keyData.cost === null || prevKey.cost === null ? "cost_unavailable"
      : null

  let cost = emptyMetric<ContributionDelta>(costReason)
  if (costReason === null) {
    const costItems = matched.flatMap(({ current, previous: prior }) =>
      current.cost !== null && prior.cost !== null
        ? [{ aliasIndex: current.aliasIndex, delta: current.cost - prior.cost }]
        : []
    )
    cost = buildMetric((keyData.cost as number) - (prevKey.cost as number), costItems, 6)
  }

  return {
    currency: costReason === null ? currency : null,
    omittedProviders,
    unmatchedProviders,
    failedSplitReason: canSplitFailures ? null : "status_filter",
    failed: buildMetric(keyData.failed - prevKey.failed, failedItems, 2),
    tokens: buildMetric(keyData.totalTokens - prevKey.totalTokens, tokenItems, 0),
    cost,
  }
}
