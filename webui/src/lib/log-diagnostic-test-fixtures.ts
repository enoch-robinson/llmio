import { expect } from "vitest"
import type { ChatLog } from "@/lib/api"
import { log } from "@/routes/logs-test-fixtures"

export function privateLog(over: Partial<ChatLog> = {}) {
  return log({
    ID: 424242,
    CreatedAt: "2026-10-02T10:00:00+08:00",
    Name: "SECRET_REQUEST_NAME",
    TraceID: "SECRET_TRACE_1",
    SessionID: "SECRET_SESSION_A",
    ProviderModel: "SECRET_PROVIDER_MODEL",
    ProviderName: "SECRET_PROVIDER",
    UserAgent: "SECRET_UA",
    RemoteIP: "SECRET_IP",
    key_name: "SECRET_KEY",
    ChunkTime: 2_000_000_000,
    ...over,
  })
}

export async function english(namespace: "logs" | "compare" | "common") {
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("en-US")
  const fixed = i18n.getFixedT("en-US", namespace)
  return (key: string, options?: Record<string, unknown>) =>
    options ? String(fixed(key as never, options as never)) : String(fixed(key as never))
}

export function expectText(text: string, included: string[], excluded: string[] = []) {
  for (const value of included) expect(text).toContain(value)
  for (const value of ["SECRET_", ...excluded]) expect(text).not.toContain(value)
}
