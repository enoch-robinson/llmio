import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { Label } from "@/components/ui/label";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { getQuickstartModels, type QuickstartFormat as ApiFormat } from "@/lib/quickstart";
import { API_KEY_ENV, buildSnippet, type CodeLanguage } from "@/lib/quickstart-snippet";
import { useKeyedResource } from "@/lib/use-resource";

import { EmptyState, ErrorState } from "@/components/state-views";
import { PrismLight as SyntaxHighlighter } from "react-syntax-highlighter";
import bash from "react-syntax-highlighter/dist/esm/languages/prism/bash";
import python from "react-syntax-highlighter/dist/esm/languages/prism/python";
import typescript from "react-syntax-highlighter/dist/esm/languages/prism/typescript";

import { Switch } from "@/components/ui/switch";
import { CopyButton } from "./CopyButton";

// 全量 Prism 含所有语言（chunk 超 600KB），页面只高亮这三种接入示例，按需注册。
SyntaxHighlighter.registerLanguage("bash", bash);
SyntaxHighlighter.registerLanguage("typescript", typescript);
SyntaxHighlighter.registerLanguage("python", python);

const snippetStyle = {
  keyword: { color: "var(--primary)" },
  function: { color: "var(--primary)" },
  variable: { color: "var(--primary)" },
  comment: { color: "var(--muted-foreground)" },
  punctuation: { color: "var(--muted-foreground)" },
};

export function ApiExamples({ keyId }: { keyId: number }) {
  const { t } = useTranslation("quickstart");
  const [apiFormat, setApiFormat] = useState<ApiFormat>("openai-completions");
  const [language, setLanguage] = useState<CodeLanguage>("curl");
  const [stream, setStream] = useState(false);
  const [selection, setSelection] = useState<{ keyId: number; model: string }>();
  if (selection && selection.keyId !== keyId) setSelection(undefined);
  const selectedModel = selection?.model ?? "";
  const models = useKeyedResource(getQuickstartModels, keyId, console.error);
  const formatModels = models.data?.[apiFormat] ?? [];
  const currentModel = formatModels.includes(selectedModel) ? selectedModel : formatModels[0] ?? "";

  const decisions = apiFormat === "openai-decisions";
  const origin = typeof window === "undefined" ? "http://localhost:7070" : window.location.origin;
  const path = apiFormat.startsWith("openai") ? "openai/v1" : apiFormat === "anthropic-messages" ? "anthropic" : "gemini/v1beta";
  const baseUrl = `${origin}/${path}`;
  const snippet = currentModel ? buildSnippet({ apiFormat, language, model: currentModel, baseUrl, stream }) : "";

  const formatOptions: Array<{ value: ApiFormat; label: string }> = [
    { value: "openai-completions", label: t("formats.openai_completions") },
    { value: "openai-responses", label: t("formats.openai_responses") },
    { value: "openai-decisions", label: "OpenAI Decisions" },
    { value: "anthropic-messages", label: t("formats.anthropic_messages") },
    { value: "google-generative", label: t("formats.google_generative") },
  ];

  function modelState() {
    if (models.loading) {
      return (
        <div role="status" aria-busy="true" className="inset-surface rounded-md border bg-muted/30 p-3 text-xs text-muted-foreground">
          {t("state.loading_models")}
        </div>
      );
    }
    if (models.error !== undefined) {
      return (
        <ErrorState
          title={t("state.models_failed")}
          message={models.error}
          retryLabel={t("state.retry")}
          onRetry={models.retry}
        />
      );
    }
    if (currentModel) return null;
    return (
      <EmptyState
        title={t("state.no_models_title")}
        hint={t("state.no_models_hint")}
        action={
          <Button variant="outline" size="sm" asChild>
            <a href="/models">{t("state.manage_models")}</a>
          </Button>
        }
      />
    );
  }

  return (
    <div className="inset-surface min-w-0 rounded-lg border bg-card p-(--space-related) text-sm shadow-sm [overflow-wrap:anywhere] sm:p-(--space-inset) md:p-(--space-block)">
      <div className="grid min-w-0 gap-(--space-inset) lg:grid-cols-[minmax(260px,1fr)_minmax(360px,1.6fr)] lg:gap-(--space-block)">
        <div className="min-w-0 space-y-3">
          <h2 className="hidden text-base font-semibold lg:block">{t("left.title")}</h2>
          <div className="space-y-1.5">
            <Label htmlFor="quickstart-format">{t("controls.api_format")}</Label>
            <Select value={apiFormat} onValueChange={(value: ApiFormat) => setApiFormat(value)}>
              <SelectTrigger id="quickstart-format" className="w-full [&_[data-slot=select-value]]:truncate">
                <SelectValue placeholder={t("controls.api_format_placeholder")} />
              </SelectTrigger>
              <SelectContent>
                {formatOptions.map(({ value, label }) => <SelectItem key={value} value={value}>{label}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>
          <div className="grid grid-cols-[minmax(0,1fr)_auto] gap-3">
            <div className="space-y-1.5">
              <Label htmlFor="quickstart-model">{t("controls.model")}</Label>
              <Select value={currentModel} onValueChange={model => setSelection({ keyId, model })} disabled={!formatModels.length}>
                <SelectTrigger id="quickstart-model" className="w-full [&_[data-slot=select-value]]:truncate">
                  <SelectValue placeholder={t("controls.model_placeholder")} />
                </SelectTrigger>
                <SelectContent>
                  {formatModels.map(model => <SelectItem key={model} value={model}>{model}</SelectItem>)}
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="quickstart-stream">{t("controls.stream")}</Label>
              <div className="flex h-(--control-md) items-center justify-center">
                <Switch id="quickstart-stream" disabled={decisions} checked={!decisions && stream} onCheckedChange={setStream} />
              </div>
            </div>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="quickstart-base-url">{t("controls.base_url")}</Label>
            <div className="flex items-center gap-1.5">
              <Textarea id="quickstart-base-url" readOnly value={baseUrl} rows={2}
                className="min-h-(--control-md) min-w-0 resize-none font-mono text-sm" />
              <CopyButton text={baseUrl} label={t("controls.copy_url")} iconOnly />
            </div>
          </div>
          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
              <span className="font-medium">{t("controls.env")}</span>
              <div className="flex min-w-0 items-center gap-1.5">
                <code className="font-mono select-all">{API_KEY_ENV}</code>
                <CopyButton text={API_KEY_ENV} label={t("controls.copy_env")} iconOnly />
              </div>
            </div>
            <p className="text-xs text-muted-foreground">{t("controls.api_key_env_hint")}</p>
          </div>
        </div>
        <div className="inset-surface min-w-0 space-y-3 rounded-md border bg-muted/20 p-3 sm:p-(--space-inset)">
          <div className="flex flex-wrap items-center justify-between gap-1.5">
            <h2 className="text-base font-semibold">{t("controls.example")}</h2>
            <div className="flex min-w-0 flex-wrap items-center gap-1.5">
              <ToggleGroup
                type="single"
                size="sm"
                className="flex-wrap"
                aria-label={t("controls.language")}
                value={language}
                onValueChange={value => { if (value) setLanguage(value as CodeLanguage); }}
              >
                {(["curl", "typescript", "python"] as const).map(option => (
                  <ToggleGroupItem key={option} size="sm" value={option}>{t(`languages.${option}`)}</ToggleGroupItem>
                ))}
              </ToggleGroup>
              <CopyButton text={snippet} label={t("controls.copy_code")} />
            </div>
          </div>
          {modelState() ?? (
            <div tabIndex={0} role="region" aria-label={t("controls.example")} className="max-h-64 overflow-auto rounded-md border bg-card p-3 sm:max-h-[360px]">
              <SyntaxHighlighter
                language={language === "curl" ? "bash" : language}
                style={snippetStyle}
                className="font-mono text-xs text-card-foreground"
                customStyle={{ backgroundColor: "transparent" }}
                wrapLongLines
              >
                {snippet}
              </SyntaxHighlighter>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
