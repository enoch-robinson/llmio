import { useCallback, useEffect, useRef, useState } from "react"
import { getChatgptQuota, type ChatgptQuota, type ChatgptQuotaWindow } from "@/routes/providers/chatgpt-api"

export function expiresAt(w: ChatgptQuotaWindow) {
  return w.reset_at ? Date.parse(w.reset_at) : Date.parse(w.observed_at) + 15 * 60_000
}

function currentQuota(snapshot: ChatgptQuota): ChatgptQuota {
  const { windows, diagnostics } = snapshot.quota
  const now = Date.now()
  return {
    ...snapshot,
    quota: {
      windows: windows.filter(w => expiresAt(w) > now),
      diagnostics: diagnostics && Date.parse(diagnostics.expires_at) > now ? diagnostics : undefined,
    },
  }
}

// OAuth owns this read-only snapshot, not the editable HTTP/script sources.
export function useChatgptQuota() {
  const [snapshot, setSnapshot] = useState<ChatgptQuota | null>(null)
  const [failed, setFailed] = useState(false)
  const seq = useRef(0)
  const reload = useCallback(async () => {
    const request = ++seq.current
    try {
      const result = await getChatgptQuota()
      if (request !== seq.current) return
      setFailed(false)
      setSnapshot(result.authorized_at ? currentQuota(result) : null)
    } catch {
      if (request !== seq.current) return
      setSnapshot(null)
      setFailed(true)
    }
  }, [])
  useEffect(() => () => { seq.current++ }, [])

  // Refresh only the gateway's local counters, never the upstream account.
  // A successful read schedules the next tick; overlapping reads are skipped.
  useEffect(() => {
    const diagnostics = snapshot?.quota.diagnostics
    if (!diagnostics) return
    const deadline = Date.parse(diagnostics.expires_at)
    const request = seq.current
    const timer = window.setTimeout(() => {
      if (request === seq.current && Date.now() < deadline) void reload()
    }, 10_000)
    return () => window.clearTimeout(timer)
  }, [snapshot, reload])

  useEffect(() => {
    if (!snapshot) return
    const { windows, diagnostics } = snapshot.quota
    const until = diagnostics ? Date.parse(diagnostics.expires_at) : Infinity
    const next = Math.min(until, ...windows.map(expiresAt))
    if (!Number.isFinite(next)) return
    const timer = window.setTimeout(() => {
      setSnapshot(current => current === snapshot ? currentQuota(snapshot) : current)
    }, Math.min(2_147_483_647, Math.max(0, next - Date.now())))
    return () => window.clearTimeout(timer)
  }, [snapshot])
  return { snapshot, failed, reload }
}
