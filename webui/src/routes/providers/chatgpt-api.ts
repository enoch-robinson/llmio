import { apiRequest } from "@/lib/api";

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

export function getChatgptStatus(): Promise<ChatgptStatus> {
  // Polling may overlap a slow request. Bound the number of pending fetches
  // even if the gateway goes offline during pairing.
  return apiRequest<ChatgptStatus>("/chatgpt", { signal: AbortSignal.timeout(10000) });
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
    window.location.href = "/login";
    throw new Error("Unauthorized");
  }
  if (!response.ok) {
    throw new Error(`API request failed: ${response.status} ${response.statusText}`);
  }
  return response.blob();
}
