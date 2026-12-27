import type { ProviderTemplate } from "@/lib/api";

export type ConfigFieldMap = Record<string, string>;

export const parseConfigJson = (raw?: string | null): ConfigFieldMap | null => {
  if (!raw) return null;

  try {
    const parsed = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      return null;
    }

    const entries: [string, string][] = [];
    for (const [key, value] of Object.entries(parsed)) {
      if (["string", "number", "boolean"].includes(typeof value)) {
        entries.push([key, String(value)]);
        continue;
      }
      return null;
    }

    return Object.fromEntries(entries);
  } catch {
    return null;
  }
};

export type ConfigDraft = string | ConfigFieldMap;

export function initialConfig(template?: ProviderTemplate, original?: string): ConfigDraft {
  const defaults = parseConfigJson(template?.template);
  if (!defaults) return original ?? template?.template ?? "";
  if (original === undefined) return defaults;

  const fields = parseConfigJson(original);
  return fields ? { ...defaults, ...fields } : original;
}

export function serializeConfig(draft: ConfigDraft) {
  return typeof draft === "string" ? draft : JSON.stringify(draft, null, 2);
}

export const getConfigBaseUrl = (config: string) => parseConfigJson(config)?.base_url;
