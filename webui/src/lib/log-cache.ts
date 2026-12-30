import type { ChatLog } from "@/lib/api"

export type CacheCount = number | null | "invalid"

export function cacheCount(value: unknown): CacheCount {
  if (value == null) return null
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : "invalid"
}

export function cacheCounts(log: ChatLog) {
  const details = log.prompt_tokens_details
  const prompt = cacheCount(log.prompt_tokens)
  let read = details?.cache_unreported ? null : cacheCount(details?.cached_tokens)
  let write = cacheCount(details?.cache_write_tokens)
  const ttl = details?.cache_write_tokens_details
  let ttl30m = cacheCount(ttl?.ttl_30m_tokens)
  let ttl12h = cacheCount(ttl?.ttl_12h_tokens)

  if (typeof prompt === "number") {
    if (typeof read === "number" && read > prompt) read = "invalid"
    if (typeof write === "number" && write > prompt) write = "invalid"
    if (typeof read === "number" && typeof write === "number" && read + write > prompt) {
      read = write = "invalid"
    }
  }

  const reported = [ttl30m, ttl12h].filter(value => typeof value === "number")
  const subtotal = reported.reduce((sum, value) => sum + value, 0)
  const exceedsInput = typeof prompt === "number" && subtotal > prompt
  const exceedsRemaining = typeof prompt === "number" && typeof read === "number" && subtotal > prompt - read
  const conflictsWithWrite = typeof write === "number" &&
    (subtotal > write || (reported.length === 2 && subtotal !== write))
  if (exceedsInput || exceedsRemaining || conflictsWithWrite) {
    if (conflictsWithWrite) write = "invalid"
    if (ttl30m !== null) ttl30m = "invalid"
    if (ttl12h !== null) ttl12h = "invalid"
  }
  return { read, write, ttl30m, ttl12h }
}

function allowed<T extends string>(value: unknown, choices: readonly T[]) {
  return choices.find(choice => choice === value) ?? null
}

const flag = (value: unknown) => typeof value === "boolean" ? value : null

export function cacheMetadata(log: ChatLog) {
  const d = log.prompt_tokens_details?.cache_diagnostic
  return {
    ...cacheCounts(log),
    diagnostic: d && typeof d === "object" && !Array.isArray(d) ? {
      policy: allowed(d.session_policy, ["passthrough", "affinity"]),
      keyPresent: flag(d.key_present),
      upstreamKeyPresent: flag(d.upstream_key_present),
      keyChanged: flag(d.key_changed),
      headerApplied: flag(d.session_header_applied),
      mode: allowed(d.cache_mode, ["implicit", "explicit", "unknown"]),
      breakpoints: cacheCount(d.explicit_breakpoints),
      skipReason: allowed(d.skip_reason, ["protected", "missing_key", "invalid_key"]),
    } : null,
  }
}

export type CacheMetadata = ReturnType<typeof cacheMetadata>

export function cacheFields(cache: CacheMetadata, t: (key: string) => string) {
  const { write, ttl30m, ttl12h, diagnostic: d } = cache
  const fields: [string, string][] = []
  function add(key: string, value: CacheCount | boolean | string) {
    const text = typeof value === "number" ? String(value)
      : typeof value === "boolean" ? t(value ? "diagnostic.values.yes" : "diagnostic.values.no")
      : value === null ? t("diagnostic.values.unknown") : t(`logs:cache.${value}`)
    fields.push([t(`logs:cache.${key}`), text])
  }
  if (write !== null || ttl30m !== null || ttl12h !== null || d) add("write", write)
  if (ttl30m !== null || ttl12h !== null) {
    add("ttl30m", ttl30m)
    add("ttl12h", ttl12h)
  }
  if (d) {
    add("policy", d.policy)
    add("keyPresent", d.keyPresent)
    add("upstreamKeyPresent", d.upstreamKeyPresent)
    if (d.keyChanged !== null) add("keyChanged", d.keyChanged)
    add("headerApplied", d.headerApplied)
    add("mode", d.mode)
    add("breakpoints", d.breakpoints)
    if (d.skipReason) add("skipReason", d.skipReason)
  }
  return fields
}
