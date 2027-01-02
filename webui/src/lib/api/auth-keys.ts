import { apiRequest, pageParams, sendJson, withQuery, type PageQuery, type PaginatedResponse } from "./request";

export interface AuthKey {
  ID: number;
  CreatedAt: string;
  UpdatedAt: string;
  DeletedAt?: string | null;
  Name: string;
  Key: string;
  Status: boolean | null;
  IOLog: boolean;
  AllowAll: boolean;
  Models: string[] | null;
  ExpiresAt: string | null;
  UsageCount: number;
  LastUsedAt: string | null;
}

export type AuthKeyPayload = {
  name: string;
  key?: string;
  status: boolean;
  io_log: boolean;
  allow_all: boolean;
  models: string[];
  expires_at?: string | null;
};

type AuthKeyQuery = PageQuery & {
  status?: "active" | "inactive";
  allow_all?: "true" | "false";
  search?: string;
};

export async function getAuthKeys(params: AuthKeyQuery = {}): Promise<PaginatedResponse<AuthKey>> {
  const searchParams = pageParams(params);
  if (params.status) searchParams.append("status", params.status);
  if (params.allow_all) searchParams.append("allow_all", params.allow_all);
  if (params.search) searchParams.append("search", params.search);
  return apiRequest(withQuery("/auth-keys", searchParams));
}

export interface AuthKeyItem {
  id: number;
  name: string;
}

export async function getAuthKeysList(params: { usable?: boolean } = {}): Promise<AuthKeyItem[]> {
  return apiRequest(
    params.usable ? "/auth-keys/list?usable=true" : "/auth-keys/list"
  );
}

export async function createAuthKey(payload: AuthKeyPayload): Promise<AuthKey> {
  return sendJson("/auth-keys", "POST", payload);
}

export async function updateAuthKey(id: number, payload: AuthKeyPayload): Promise<AuthKey> {
  return sendJson(`/auth-keys/${id}`, "PUT", payload);
}

export async function deleteAuthKey(id: number): Promise<void> {
  await apiRequest(`/auth-keys/${id}`, { method: "DELETE" });
}

export async function toggleAuthKeyStatus(id: number): Promise<AuthKey> {
  return apiRequest(`/auth-keys/${id}/status`, {
    method: "PATCH",
  });
}
