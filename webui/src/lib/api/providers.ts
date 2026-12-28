import { apiRequest, sendJson, withQuery } from "./request";

export interface Provider {
  ID: number;
  Name: string;
  Type: string;
  Config: string;
  Console: string;
  Proxy: string;
  ErrorMatcher: string;
}

type ProviderPayload = {
  name: string;
  type: string;
  config: string;
  console: string;
  proxy: string;
  error_matcher: string;
};

export async function getProviders(filters: {
  name?: string;
  type?: string;
} = {}): Promise<Provider[]> {
  const params = new URLSearchParams();

  if (filters.name) params.append("name", filters.name);
  if (filters.type) params.append("type", filters.type);
  return apiRequest(withQuery("/providers", params));
}

export async function createProvider(provider: ProviderPayload): Promise<Provider> {
  return sendJson("/providers", "POST", provider);
}

export async function updateProvider(id: number, provider: Partial<ProviderPayload>): Promise<Provider> {
  return sendJson(`/providers/${id}`, "PUT", provider);
}

export async function deleteProvider(id: number): Promise<void> {
  await apiRequest(`/providers/${id}`, { method: "DELETE" });
}

export interface ProviderTemplate {
  type: string;
  template: string;
}

export async function getProviderTemplates(): Promise<ProviderTemplate[]> {
  return apiRequest("/providers/template");
}

export interface ProviderModel {
  id: string;
  object: string;
  created: number;
  owned_by: string;
}

export async function getProviderModels(providerId: number): Promise<ProviderModel[]> {
  return apiRequest(`/providers/models/${providerId}`);
}
