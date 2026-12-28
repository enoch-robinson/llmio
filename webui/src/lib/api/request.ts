// Use the instance configured by the app without bootstrapping React from the API client.
import i18n from "i18next";
import { redirectToLogin } from "../login-return";

const API_BASE = "/api";

export const ADMIN_TOKEN_HEADER = "X-LLMIO-Admin-Token";

/**
 * 管理接口统一使用的鉴权头。
 *
 * 默认读取 localStorage 中的登录令牌；登录页可在写入前传入待校验的令牌。
 * 无令牌时返回空对象。专用头只发送原始令牌，不再发送 Authorization: Bearer。
 */
export function adminAuthHeaders(
  token: string | null = localStorage.getItem("authToken")
): Record<string, string> {
  return token ? { [ADMIN_TOKEN_HEADER]: token } : {};
}

function localOriginBase(): string {
  const origin = typeof window !== "undefined" ? window.location?.origin : "";
  return origin && /^https?:\/\//.test(origin) ? origin : "http://localhost";
}

/**
 * 只允许管理接口使用本地 /api 路径，拒绝外源与解析歧义写法。
 *
 * 专用头不能交给任意地址，否则一旦传入外部 URL、协议相对 URL（//）、
 * 反斜线变体或其他会被浏览器重新解释的形式，令牌就会跟着请求发出去。
 */
function assertLocalAdminPath(input: string): string {
  const hasControlChar =
    typeof input === "string" &&
    Array.from(input).some((ch) => {
      const code = ch.charCodeAt(0);
      return code < 0x20 || code === 0x7f;
    });
  if (
    typeof input !== "string" ||
    !(input === "/api" || input.startsWith("/api/") || input.startsWith("/api?")) ||
    input.includes("\\") ||
    /\s/.test(input) ||
    /%5c/i.test(input) ||
    hasControlChar
  ) {
    throw new Error("adminFetch only supports local /api/ paths");
  }
  const base = localOriginBase();
  let parsed: URL;
  try {
    parsed = new URL(input, base);
  } catch {
    throw new Error("adminFetch only supports local /api/ paths");
  }
  if (
    parsed.origin !== new URL(base).origin ||
    !(parsed.pathname === "/api" || parsed.pathname.startsWith("/api/"))
  ) {
    throw new Error("adminFetch only supports local /api/ paths");
  }
  return input;
}

function setHeader(headers: Record<string, string>, key: string, value: string) {
  const lower = key.toLowerCase();
  for (const existing of Object.keys(headers)) {
    if (existing.toLowerCase() === lower) {
      delete headers[existing];
    }
  }
  headers[key] = value;
}

function mergeAdminHeaders(
  token: string | null,
  extra: HeadersInit | undefined
): Record<string, string> {
  const headers: Record<string, string> = { ...adminAuthHeaders(token) };
  if (!extra) {
    return headers;
  }
  if (typeof Headers !== "undefined" && extra instanceof Headers) {
    extra.forEach((value, key) => setHeader(headers, key, value));
    return headers;
  }
  if (Array.isArray(extra)) {
    for (const [key, value] of extra) {
      setHeader(headers, String(key), String(value));
    }
    return headers;
  }
  for (const [key, value] of Object.entries(extra)) {
    setHeader(headers, key, String(value));
  }
  return headers;
}

/**
 * 管理接口统一请求入口：只允许本地 /api 路径，加专用头并禁止跟随重定向。
 *
 * 专用头不会像 Authorization 那样由浏览器在跨域重定向时自动剥离，
 * 所以必须在 fetch 层禁止跟随，避免被重定向带到非预期目标。
 */
export async function adminFetch(
  input: string,
  init: RequestInit = {},
  token: string | null = localStorage.getItem("authToken")
): Promise<Response> {
  const path = assertLocalAdminPath(input);
  return fetch(path, {
    ...init,
    headers: mergeAdminHeaders(token, init.headers),
    redirect: "error",
  });
}

/** 读取 429 响应里的 Retry-After（秒）。只接受正整数整秒。 */
export function getRetryAfterSeconds(response: Response): number | null {
  const raw = response.headers.get("Retry-After")?.trim();
  if (!raw || !/^\d+$/.test(raw)) {
    return null;
  }
  const seconds = Number(raw);
  return Number.isSafeInteger(seconds) && seconds > 0 ? seconds : null;
}

export function rateLimitError(response: Response): Error {
  const seconds = getRetryAfterSeconds(response);
  if (seconds) {
    return new Error(
      i18n.t("common:rate_limited", { seconds })
    );
  }
  return new Error(i18n.t("common:rate_limited_unknown"));
}

export interface PaginatedResponse<T> {
  data: T[];
  total: number;
  page: number;
  page_size: number;
  pages: number;
}

export type PageQuery = {
  page?: number;
  page_size?: number;
};

export function pageParams(query: PageQuery): URLSearchParams {
  const params = new URLSearchParams();
  if (query.page) params.append("page", query.page.toString());
  if (query.page_size) params.append("page_size", query.page_size.toString());
  return params;
}

export function withQuery(path: string, params: URLSearchParams): string {
  const query = params.toString();
  return query ? path + "?" + query : path;
}

export async function apiResponse(endpoint: string, options: RequestInit = {}): Promise<Response> {
  const url = `${API_BASE}${endpoint}`;

  const headers = mergeAdminHeaders(null, options.headers);
  if (!Object.keys(headers).some((name) => name.toLowerCase() === "content-type")) {
    headers["Content-Type"] = "application/json";
  }
  const response = await adminFetch(url, { ...options, headers });
  if (response.status === 401) {
    redirectToLogin();
    throw new Error("Unauthorized");
  }

  // 429 也可能来自隐私预览等并发限制，不能当作登录失效。
  if (response.status === 429) {
    throw rateLimitError(response);
  }
  return response;
}

export async function apiRequest<T>(endpoint: string, options: RequestInit = {}): Promise<T> {
  const response = await apiResponse(endpoint, options);
  if (!response.ok) {
    const body = response.headers.get("content-type")?.includes("application/json")
      ? await response.json().catch(() => null) : null;
    const reason = body?.error?.message ?? body?.message;
    const detail = typeof reason === "string" ? reason.slice(0, 300) : response.statusText;
    throw new Error(`API request failed: ${response.status} ${detail}`);
  }

  const data = await response.json();
  if (data.code !== 200) {
    throw new Error(`${data.message}`);
  }
  return data.data as T;
}

export function sendJson<T>(endpoint: string, method: "POST" | "PUT" | "PATCH", data: unknown): Promise<T> {
  return apiRequest(endpoint, { method, body: JSON.stringify(data) });
}
