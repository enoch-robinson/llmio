import { adminFetch, apiRequest, rateLimitError } from "@/lib/api";
import { redirectToLogin } from "@/lib/login-return";

export const CHATGPT_OAUTH_PROVIDER_TYPE = "chatgpt-oauth";

/** Official ChatGPT usage page (per OpenAI profiles-and-sessions). */
export const CHATGPT_USAGE_URL = "https://chatgpt.com/settings/usage";

export type ChatgptStatusValue =
  | "disabled"
  | "disconnected"
  | "connected"
  | "reauthorize"
  | "limited"
  | "exhausted"
  | "temporary"
  | "restricted"
  | "refresh_failed"
  | "sync_failed";

export type FastStatus = "unknown" | "declared" | "verified" | "unsupported" | "restricted" | "temporary" | "exhausted" | "downgraded";

export interface ChatgptModel {
  id: string;
  name: string;
  fast_status?: FastStatus;
}

export interface ChatgptEvent {
  time: string;
  action: string;
  code?: string;
  param?: string;
  request_id?: string;
}

export type ChatgptKeyMode = "auto" | "custom";

export type ChatgptDisabledReason = "admin_required" | "configuration" | "disabled";

export interface ChatgptConcurrencySettings {
  concurrency: number;
  fast_concurrency: number;
  device_concurrency: number;
  queue_size: number;
  queue_seconds: number;
}

export interface ChatgptStatus {
  enabled: boolean;
  connected: boolean;
  /** True while a pairing/authorization attempt is still in progress. */
  pairing: boolean;
  /** True once the local helper has claimed the one-time pairing code. */
  pairing_started: boolean;
  /** True while a browser-based loopback login is waiting for completion. */
  local_pending?: boolean;
  /** True while the model catalog sync is still running. */
  syncing: boolean;
  /** Last successful model catalog sync, independent of token rotation. */
  synced_at?: string;
  provider_id: number;
  email: string;
  /** Last successful authorization time; Go zero value means "never". */
  authorized_at: string;
  expires_at: string;
  last_refresh: string;
  status: ChatgptStatusValue | string;
  models: ChatgptModel[];
  events: ChatgptEvent[];
  retry_at: string;
  active?: number;
  queued?: number;
  concurrency?: number;
  concurrency_settings?: ChatgptConcurrencySettings;
  fast_active?: number;
  fast_concurrency?: number;
  queue_size?: number;
  /** How credentials are encrypted at rest. */
  key_mode?: ChatgptKeyMode;
  /** Why ChatGPT OAuth is unavailable, when disabled. */
  disabled_reason?: ChatgptDisabledReason;
  /** Whether the browser is on loopback and direct authorization is allowed. */
  local_login?: boolean;
  /** Helper binaries this server can offer for download. */
  helpers?: string[];
}

export interface ChatgptPairResponse {
  code: string;
  /** Pairing deadline from the server; omit to hide the countdown. */
  expires_at?: string;
}

export interface ChatgptLocalLoginResponse {
  url: string;
}

export interface ChatgptSetupPayload {
  fast_model?: string;
  upstream: string;
  model: string;
  device: string;
  authorized_at: string;
  capabilities?: { tool_call: boolean; image: boolean; structured_output: boolean };
}

export interface ChatgptSetupResponse {
  fast_model?: string;
  key_id: number;
  key: string;
  model: string;
  device: string;
}

export interface ChatgptSessionAffinity {
  count: number;
  revision: string;
}

export function getChatgptSessionAffinity(authorizedAt: string) {
  const query = new URLSearchParams({ authorized_at: authorizedAt });
  return apiRequest<ChatgptSessionAffinity>(`/chatgpt/session-affinity?${query}`, {
    signal: AbortSignal.timeout(10000),
  });
}

export function enableChatgptSessionAffinity(authorized_at: string, revision: string) {
  return apiRequest<{ updated: number }>("/chatgpt/session-affinity", {
    method: "POST",
    body: JSON.stringify({ authorized_at, revision, confirm: true }),
  });
}

export interface FastStats {
  requests: number;
  fast_requests: number;
  verified: number;
  downgraded: number;
  fast_tokens: number;
  fast_first_ms: number;
  standard_first_ms: number;
  fast_tps: number;
  standard_tps: number;
}

export function getFastStats(authorizedAt: string) {
  const query = new URLSearchParams({ authorized_at: authorizedAt });
  return apiRequest<FastStats>(`/chatgpt/fast/stats?${query}`, { signal: AbortSignal.timeout(10000) });
}

export function testChatgptFast(upstream: string, authorized_at: string) {
  return apiRequest<{ fast_status: FastStatus }>("/chatgpt/fast/test", {
    method: "POST",
    body: JSON.stringify({ upstream, authorized_at, confirm: true }),
  });
}

export interface ChatgptUsageModel {
  name: string;
  requests: number;
  tokens: number;
}

export interface ChatgptUsagePeriod {
  /** 5 or 168 hours. */
  hours: number;
  since: string;
  requests: number;
  /** Number of requests that carried a usage record. */
  reported: number;
  input: number;
  output: number;
  /** Subset of input tokens. */
  cached: number;
  cache_reported_input?: number;
  models: ChatgptUsageModel[];
}

export interface ChatgptUsage {
  authorized_at: string;
  as_of: string;
  periods: ChatgptUsagePeriod[];
}

export function getChatgptStatus(): Promise<ChatgptStatus> {
  // Polling may overlap a slow request. Bound the number of pending fetches
  // even if the gateway goes offline during pairing.
  return apiRequest<ChatgptStatus>("/chatgpt", { signal: AbortSignal.timeout(10000) });
}

export function saveChatgptConcurrency(authorized_at: string, settings: ChatgptConcurrencySettings) {
  return apiRequest<ChatgptConcurrencySettings>("/chatgpt/concurrency", {
    method: "PUT",
    body: JSON.stringify({ ...settings, authorized_at }),
    signal: AbortSignal.timeout(10000),
  });
}

export function getChatgptUsage(): Promise<ChatgptUsage> {
  return apiRequest<ChatgptUsage>("/chatgpt/usage", {
    signal: AbortSignal.timeout(10000),
  });
}

export function createChatgptPairing(): Promise<ChatgptPairResponse> {
  return apiRequest<ChatgptPairResponse>("/chatgpt/pair", {
    method: "POST",
  });
}

export async function cancelChatgptPairing(): Promise<void> {
  await apiRequest<void>("/chatgpt/pair", {
    method: "DELETE",
  });
}

export async function refreshChatgpt(): Promise<void> {
  await apiRequest<void>("/chatgpt/refresh", {
    method: "POST",
  });
}

export async function syncChatgpt(): Promise<void> {
  await apiRequest<void>("/chatgpt/sync", {
    method: "POST",
  });
}

export async function disconnectChatgpt(): Promise<void> {
  await apiRequest<void>("/chatgpt", {
    method: "DELETE",
  });
}

export function createChatgptLocalLogin(): Promise<ChatgptLocalLoginResponse> {
  return apiRequest<ChatgptLocalLoginResponse>("/chatgpt/local", {
    method: "POST",
  });
}

export function setupChatgpt(payload: ChatgptSetupPayload): Promise<ChatgptSetupResponse> {
  return apiRequest<ChatgptSetupResponse>("/chatgpt/setup", {
    method: "POST",
    body: JSON.stringify(payload),
  });
}

/**
 * Download a helper binary. This endpoint returns raw bytes, so it cannot use
 * `apiRequest` (which expects the JSON envelope). No query parameters are sent.
 */
export async function fetchChatgptHelper(name: string): Promise<Blob> {
  const response = await adminFetch(`/api/chatgpt/helpers/${encodeURIComponent(name)}`);

  if (response.status === 401) {
    redirectToLogin();
    throw new Error("Unauthorized");
  }
  if (response.status === 429) {
    throw rateLimitError(response);
  }
  if (!response.ok) {
    throw new Error(`API request failed: ${response.status} ${response.statusText}`);
  }
  return response.blob();
}
