import { apiRequest } from "@/lib/api";
import { redirectToLogin } from "@/lib/login-return";

export const CHATGPT_OAUTH_PROVIDER_TYPE = "chatgpt-oauth";

/**
 * Official ChatGPT usage page (per OpenAI profiles-and-sessions). Never
 * display an estimated remaining quota in the UI.
 */
export const CHATGPT_USAGE_URL = "https://chatgpt.com/settings/usage";

export type ChatgptStatusValue =
  | "disabled"
  | "disconnected"
  | "connected"
  | "reauthorize"
  | "limited"
  | "restricted"
  | "refresh_failed"
  | "sync_failed";

export interface ChatgptModel {
  id: string;
  name: string;
}

export interface ChatgptEvent {
  time: string;
  action: string;
}

export type ChatgptKeyMode = "auto" | "custom";

export type ChatgptDisabledReason = "admin_required" | "configuration" | "disabled";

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
  upstream: string;
  model: string;
  device: string;
  authorized_at: string;
}

export interface ChatgptSetupResponse {
  key_id: number;
  key: string;
  model: string;
  device: string;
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
  models: ChatgptUsageModel[];
}

export interface ChatgptQuotaWindow {
  minutes: number;
  used_percent: number;
  reset_at?: string;
  observed_at: string;
  source: "header" | "sse";
}

export interface ChatgptUsageDiagnostics {
  expires_at: string;
  responses: number;
  events: number;
  header_hits: number;
  sse_hits: number;
}

export interface ChatgptUsage {
  authorized_at: string;
  as_of: string;
  periods: ChatgptUsagePeriod[];
}

export interface ChatgptQuota {
  authorized_at: string | null;
  quota: {
    windows: ChatgptQuotaWindow[];
    diagnostics?: ChatgptUsageDiagnostics;
  };
}

export function getChatgptQuota(): Promise<ChatgptQuota> {
  return apiRequest<ChatgptQuota>("/chatgpt/quota", {
    signal: AbortSignal.timeout(10000),
  });
}

export interface ChatgptDiagnosticsPayload {
  authorized_at: string;
  enabled: boolean;
}

export function getChatgptStatus(): Promise<ChatgptStatus> {
  // Polling may overlap a slow request. Bound the number of pending fetches
  // even if the gateway goes offline during pairing.
  return apiRequest<ChatgptStatus>("/chatgpt", { signal: AbortSignal.timeout(10000) });
}

export function getChatgptUsage(): Promise<ChatgptUsage> {
  return apiRequest<ChatgptUsage>("/chatgpt/usage", {
    signal: AbortSignal.timeout(10000),
  });
}

export async function setChatgptDiagnostics(
  payload: ChatgptDiagnosticsPayload
): Promise<void> {
  await apiRequest<null>("/chatgpt/diagnostics", {
    method: "POST",
    body: JSON.stringify(payload),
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
  const token = localStorage.getItem("authToken");
  const response = await fetch(`/api/chatgpt/helpers/${encodeURIComponent(name)}`, {
    headers: token ? { Authorization: `Bearer ${token}` } : {},
  });

  if (response.status === 401) {
    redirectToLogin();
    throw new Error("Unauthorized");
  }
  if (!response.ok) {
    throw new Error(`API request failed: ${response.status} ${response.statusText}`);
  }
  return response.blob();
}
