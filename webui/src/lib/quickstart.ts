import { apiRequest } from "@/lib/api";

export type QuickstartFormat =
  | "openai-completions"
  | "openai-responses"
  | "openai-decisions"
  | "anthropic-messages"
  | "google-generative";

export type QuickstartModelCatalog = Record<QuickstartFormat, string[]>;

export function getQuickstartModels(id: number) {
  return apiRequest<QuickstartModelCatalog>(`/models/quickstart/${id}`);
}
