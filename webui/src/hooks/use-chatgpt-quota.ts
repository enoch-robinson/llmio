import { useCallback, useEffect, useRef, useState } from "react"
import { getChatgptQuota, type ChatgptQuota, type ChatgptQuotaWindow } from "@/routes/providers/chatgpt-api"

export function expiresAt(w: ChatgptQuotaWindow) {
  return w.reset_at ? Date.parse(w.reset_at) : Date.parse(w.observed_at) + 15 * 60_000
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
      setSnapshot(result.authorized_at ? result : null)
    } catch {
      if (request !== seq.current) return
      setSnapshot(null)
      setFailed(true)
    }
  }, [])
  useEffect(() => () => { seq.current++ }, [])

  useEffect(() => {
    if (!snapshot) return
    const { windows, diagnostics } = snapshot.quota
    const until = diagnostics ? Date.parse(diagnostics.expires_at) : Infinity
    const next = Math.min(until, ...windows.map(expiresAt))
    if (!Number.isFinite(next)) return
    const timer = window.setTimeout(() => {
      const now = Date.now()
      setSnapshot(current => current === snapshot ? {
        ...snapshot,
        quota: {
          windows: windows.filter(w => expiresAt(w) > now),
          diagnostics: until > now ? diagnostics : undefined,
        },
      } : current)
    }, Math.min(2_147_483_647, Math.max(0, next - Date.now())))
    return () => window.clearTimeout(timer)
  }, [snapshot])
  return { snapshot, failed, reload }
}
