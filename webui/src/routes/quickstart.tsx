import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { getAuthKeysList, type AuthKeyItem } from "@/lib/api";
import {
  getQuickstartModels,
  type QuickstartFormat,
  type QuickstartModelCatalog,
} from "@/lib/quickstart";
import { copyToClipboard } from "@/lib/utils";
import { toast } from "sonner";
import { Copy, Check } from "lucide-react";
import { useTheme } from "@/components/theme-provider";
import { EmptyState, ErrorState } from "@/components/state-views";
import { PrismLight as SyntaxHighlighter } from "react-syntax-highlighter";
import bash from "react-syntax-highlighter/dist/esm/languages/prism/bash";
import python from "react-syntax-highlighter/dist/esm/languages/prism/python";
import typescript from "react-syntax-highlighter/dist/esm/languages/prism/typescript";
import { duotoneDark } from "react-syntax-highlighter/dist/esm/styles/prism";
import { duotoneLight } from "react-syntax-highlighter/dist/esm/styles/prism";
import { Switch } from "@/components/ui/switch";

// 全量 Prism 含所有语言（chunk 超 600KB），页面只高亮这三种接入示例，按需注册。
SyntaxHighlighter.registerLanguage("bash", bash);
SyntaxHighlighter.registerLanguage("typescript", typescript);
SyntaxHighlighter.registerLanguage("python", python);

type ApiFormat = QuickstartFormat;
type CodeLanguage = "curl" | "typescript" | "python";

type SnippetInput = {
  apiFormat: ApiFormat;
  language: CodeLanguage;
  model: string;
  baseUrl: string;
  stream: boolean;
};

const API_KEY_ENV = "LLMIO_API_KEY";

function buildSnippet({ apiFormat, language, model: name, baseUrl, stream }: SnippetInput): string {
  // Quoted string contents for JSON, Python and JS. Escape apostrophes too:
  // cURL wraps the entire payload in a single-quoted shell argument.
  const model = JSON.stringify(name).slice(1, -1).replaceAll("'", "\\u0027");
  const storyPrompt = "Write a short bedtime story about a unicorn.";
  const curlKey = `$${API_KEY_ENV}`;
  const typescriptKey = `process.env.${API_KEY_ENV} ?? ""`;
  const pythonKey = `os.environ["${API_KEY_ENV}"]`;

  if (apiFormat === "openai-decisions") {
    const input = "I was charged twice for one order.";
    const questions = [{ type: "predicate", name: "duplicate_charge", instructions: "Does this ticket report a duplicate charge?" }];
    const payload = JSON.stringify({ model: name, input, questions }, null, 2);
    if (language === "curl") {
      return `curl ${baseUrl}/decisions \\\n  -H "Authorization: Bearer ${curlKey}" \\\n  -H "Content-Type: application/json" \\\n  --data-binary @- <<'JSON'\n${payload}\nJSON`;
    }
    if (language === "python") {
      return `import os\nfrom openai import OpenAI\n\nclient = OpenAI(base_url=${JSON.stringify(baseUrl)}, api_key=${pythonKey})\nresult = client.decisions.create(**${payload})\nprint(result.answers)`;
    }
    return `import OpenAI from "openai";\n\nconst client = new OpenAI({ baseURL: ${JSON.stringify(baseUrl)}, apiKey: ${typescriptKey} });\nconst result = await client.decisions.create(${payload});\nconsole.log(result.answers);`;
  }

  if (apiFormat === "openai-completions") {
    if (language === "curl") {
      return [
        `curl ${baseUrl}/chat/completions \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${curlKey}" \\\n  -d '{`,
        `  "model": "${model}",`,
        ...(stream ? [`  "stream": true,`] : []),
        `  "messages": [`,
        `    { "role": "system", "content": "You are a helpful assistant." },`,
        `    { "role": "user", "content": "${storyPrompt}" }`,
        `  ]`,
        `}'`,
      ].join("\n");
    }

    if (language === "typescript") {
      if (stream) {
        return [
          `import OpenAI from "openai";`,
          ``,
          `const client = new OpenAI({`,
          `  apiKey: ${typescriptKey},`,
          `  baseURL: "${baseUrl}",`,
          `});`,
          ``,
          `const stream = await client.chat.completions.create({`,
          `  model: "${model}",`,
          `  stream: true,`,
          `  messages: [`,
          `    { role: "system", content: "You are a helpful assistant." },`,
          `    { role: "user", content: "${storyPrompt}" },`,
          `  ],`,
          `});`,
          ``,
          `for await (const chunk of stream) {`,
          `  process.stdout.write(chunk.choices[0]?.delta?.content ?? "");`,
          `}`,
        ].join("\n");
      }
      return [
        `import OpenAI from "openai";`,
        ``,
        `const client = new OpenAI({`,
        `  apiKey: ${typescriptKey},`,
        `  baseURL: "${baseUrl}",`,
        `});`,
        ``,
        `const response = await client.chat.completions.create({`,
        `  model: "${model}",`,
        `  messages: [`,
        `    { role: "system", content: "You are a helpful assistant." },`,
        `    { role: "user", content: "${storyPrompt}" },`,
        `  ],`,
        `});`,
        ``,
        `console.log(response);`,
      ].join("\n");
    }

    if (stream) {
      return [
        `import os`,
        `from openai import OpenAI`,
        ``,
        `api_key = ${pythonKey}`,
        `client = OpenAI(api_key=api_key, base_url="${baseUrl}")`,
        ``,
        `stream = client.chat.completions.create(`,
        `    model="${model}",`,
        `    stream=True,`,
        `    messages=[`,
        `        {"role": "system", "content": "You are a helpful assistant."},`,
        `        {"role": "user", "content": "${storyPrompt}"},`,
        `    ],`,
        `)`,
        ``,
        `for chunk in stream:`,
        `    print(chunk.choices[0].delta.content or "", end="", flush=True)`,
      ].join("\n");
    }
    return [
      `import os`,
      `from openai import OpenAI`,
      ``,
      `api_key = ${pythonKey}`,
      `client = OpenAI(api_key=api_key, base_url="${baseUrl}")`,
      ``,
      `response = client.chat.completions.create(`,
      `    model="${model}",`,
      `    messages=[`,
      `        {"role": "system", "content": "You are a helpful assistant."},`,
      `        {"role": "user", "content": "${storyPrompt}"},`,
      `    ],`,
      `)`,
      ``,
      `print(response)`,
    ].join("\n");
  }

  if (apiFormat === "openai-responses") {
    if (language === "curl") {
      return [
        `curl ${baseUrl}/responses \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${curlKey}" \\\n  -d '{`,
        `  "model": "${model}",`,
        ...(stream ? [`  "stream": true,`] : []),
        `  "input": "${storyPrompt}"`,
        `}'`,
      ].join("\n");
    }

    if (language === "typescript") {
      if (stream) {
        return [
          `import OpenAI from "openai";`,
          ``,
          `const client = new OpenAI({`,
          `  apiKey: ${typescriptKey},`,
          `  baseURL: "${baseUrl}",`,
          `});`,
          ``,
          `const stream = await client.responses.create({`,
          `  model: "${model}",`,
          `  stream: true,`,
          `  input: "${storyPrompt}",`,
          `});`,
          ``,
          `for await (const event of stream) {`,
          `  if (event.type === "response.output_text.delta") {`,
          `    process.stdout.write(event.delta);`,
          `  }`,
          `}`,
        ].join("\n");
      }
      return [
        `import OpenAI from "openai";`,
        ``,
        `const client = new OpenAI({`,
        `  apiKey: ${typescriptKey},`,
        `  baseURL: "${baseUrl}",`,
        `});`,
        ``,
        `const response = await client.responses.create({`,
        `  model: "${model}",`,
        `  input: "${storyPrompt}",`,
        `});`,
        ``,
        `console.log(response);`,
      ].join("\n");
    }

    if (stream) {
      return [
        `import os`,
        `from openai import OpenAI`,
        ``,
        `api_key = ${pythonKey}`,
        `client = OpenAI(api_key=api_key, base_url="${baseUrl}")`,
        ``,
        `stream = client.responses.create(`,
        `    model="${model}",`,
        `    stream=True,`,
        `    input="${storyPrompt}",`,
        `)`,
        ``,
        `for event in stream:`,
        `    if event.type == "response.output_text.delta":`,
        `        print(event.delta, end="", flush=True)`,
      ].join("\n");
    }
    return [
      `import os`,
      `from openai import OpenAI`,
      ``,
      `api_key = ${pythonKey}`,
      `client = OpenAI(api_key=api_key, base_url="${baseUrl}")`,
      ``,
      `response = client.responses.create(`,
      `    model="${model}",`,
      `    input="${storyPrompt}",`,
      `)`,
      ``,
      `print(response)`,
    ].join("\n");
  }

  if (apiFormat === "anthropic-messages") {
    if (language === "curl") {
      return [
        `curl ${baseUrl}/v1/messages \\\n  -H "Content-Type: application/json" \\\n  -H "x-api-key: ${curlKey}" \\\n  -H "anthropic-version: 2023-06-01" \\\n  -d '{`,
        `  "model": "${model}",`,
        `  "max_tokens": 256,`,
        ...(stream ? [`  "stream": true,`] : []),
        `  "messages": [`,
        `    { "role": "user", "content": "${storyPrompt}" }`,
        `  ]`,
        `}'`,
      ].join("\n");
    }

    if (language === "typescript") {
      if (stream) {
        return [
          `import Anthropic from "@anthropic-ai/sdk";`,
          ``,
          `const client = new Anthropic({`,
          `  apiKey: ${typescriptKey},`,
          `  baseURL: "${baseUrl}",`,
          `});`,
          ``,
          `const stream = client.messages.stream({`,
          `  model: "${model}",`,
          `  max_tokens: 256,`,
          `  messages: [{ role: "user", content: "${storyPrompt}" }],`,
          `});`,
          ``,
          `for await (const event of stream) {`,
          `  if (event.type === "content_block_delta" && event.delta.type === "text_delta") {`,
          `    process.stdout.write(event.delta.text);`,
          `  }`,
          `}`,
        ].join("\n");
      }
      return [
        `import Anthropic from "@anthropic-ai/sdk";`,
        ``,
        `const client = new Anthropic({`,
        `  apiKey: ${typescriptKey},`,
        `  baseURL: "${baseUrl}",`,
        `});`,
        ``,
        `const response = await client.messages.create({`,
        `  model: "${model}",`,
        `  max_tokens: 256,`,
        `  messages: [{ role: "user", content: "${storyPrompt}" }],`,
        `});`,
        ``,
        `console.log(response);`,
      ].join("\n");
    }

    if (stream) {
      return [
        `import os`,
        `import anthropic`,
        ``,
        `api_key = ${pythonKey}`,
        `client = anthropic.Anthropic(api_key=api_key, base_url="${baseUrl}")`,
        ``,
        `with client.messages.stream(`,
        `    model="${model}",`,
        `    max_tokens=256,`,
        `    messages=[{"role": "user", "content": "${storyPrompt}"}],`,
        `) as stream:`,
        `    for text in stream.text_stream:`,
        `        print(text, end="", flush=True)`,
      ].join("\n");
    }
    return [
      `import os`,
      `import anthropic`,
      ``,
      `api_key = ${pythonKey}`,
      `client = anthropic.Anthropic(api_key=api_key, base_url="${baseUrl}")`,
      ``,
      `response = client.messages.create(`,
      `    model="${model}",`,
      `    max_tokens=256,`,
      `    messages=[{"role": "user", "content": "${storyPrompt}"}],`,
      `)`,
      ``,
      `print(response)`,
    ].join("\n");
  }

  // Gemini is routed by URL, not the body. Use the same explicit endpoint
  // in every language, without relying on an SDK's default Google host.
  const action = stream ? "streamGenerateContent?alt=sse" : "generateContent";
  const url = `${baseUrl}/models/${encodeURIComponent(name).replaceAll("'", "%27")}:${action}`;
  const body = JSON.stringify({ contents: [{ role: "user", parts: [{ text: storyPrompt }] }] }, null, 2);
  if (language === "curl") {
    return `curl '${url}' \\\n  -H "Content-Type: application/json" \\\n  -H "x-goog-api-key: ${curlKey}" \\\n  -d '${body}'`;
  }

  if (language === "typescript") {
    return [
      `const body = ${body};`,
      `const response = await fetch("${url}", {`,
      `  method: "POST",`,
      `  headers: { "Content-Type": "application/json", "x-goog-api-key": ${typescriptKey} },`,
      `  body: JSON.stringify(body),`,
      `});`,
      `if (!response.ok) throw new Error(await response.text());`,
      stream ? `if (response.body) {\n  for await (const chunk of response.body) process.stdout.write(chunk);\n}` : `console.log(await response.json());`,
    ].join("\n");
  }
  return [
    `import json, os`,
    `from urllib.request import Request, urlopen`,
    ``,
    `body = ${body}`,
    `request = Request("${url}", data=json.dumps(body).encode(),`,
    `                  headers={"Content-Type": "application/json", "x-goog-api-key": ${pythonKey}})`,
    `with urlopen(request) as response:`,
    stream ? `    for line in response:\n        print(line.decode(), end="", flush=True)` : `    print(json.load(response))`,
  ].join("\n");
}

function CopyButton({ text, label }: { text: string; label: string }) {
  const { t } = useTranslation("quickstart");
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), 2000);
    return () => clearTimeout(timer);
  }, [copied]);

  const handleCopy = async () => {
    try {
      await copyToClipboard(text);
      setCopied(true);
      toast.success(t("toast.copy_success"));
    } catch {
      toast.error(t("toast.copy_failed"));
    }
  };

  return (
    <Button
      variant="ghost"
      size="icon"
      onClick={handleCopy}
      className="size-(--control-sm) text-muted-foreground hover:text-foreground hover:bg-accent"
      aria-label={label}
      title={label}
    >
      {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
    </Button>
  );
}

export default function Quickstart() {
  const { t } = useTranslation(["quickstart", "common"]);
  const { theme } = useTheme();
  const isDark = theme === "dark" || (theme === "system" && window.matchMedia("(prefers-color-scheme: dark)").matches);
  const [apiFormat, setApiFormat] = useState<ApiFormat>("openai-completions");
  const [language, setLanguage] = useState<CodeLanguage>("curl");
  const [stream, setStream] = useState(false);
  const [selectedModel, setSelectedModel] = useState("");
  const [selectedKeyId, setSelectedKeyId] = useState<number | null>(null);
  const [keysReload, setKeysReload] = useState(0);
  const [modelsReload, setModelsReload] = useState(0);
  const [keyState, setKeyState] = useState<{
    status: "loading" | "ready" | "error";
    keys: AuthKeyItem[];
    error: string;
  }>({ status: "loading", keys: [], error: "" });
  const [modelsState, setModelsState] = useState<{
    keyId: number | null;
    status: "idle" | "loading" | "ready" | "error";
    catalog: QuickstartModelCatalog | null;
    error: string;
  }>({ keyId: null, status: "idle", catalog: null, error: "" });
  const defaultOrigin = useMemo(() => {
    return typeof window === "undefined" ? "http://localhost:7070" : window.location.origin;
  }, []);

  const decisions = apiFormat === "openai-decisions";

  useEffect(() => {
    let active = true;
    setKeyState({ status: "loading", keys: [], error: "" });
    void getAuthKeysList({ usable: true })
      .then((keys) => {
        if (!active) return;
        setKeyState({ status: "ready", keys, error: "" });
        setSelectedKeyId((current) => {
          if (current !== null && keys.some((key) => key.id === current)) return current;
          return keys.length > 0 ? keys[0].id : null;
        });
      })
      .catch((error) => {
        if (!active) return;
        console.error(error);
        setSelectedKeyId(null);
        setKeyState({
          status: "error",
          keys: [],
          error: error instanceof Error ? error.message : String(error),
        });
      });
    return () => {
      active = false;
    };
  }, [keysReload]);

  useEffect(() => {
    if (selectedKeyId === null) {
      setModelsState({ keyId: null, status: "idle", catalog: null, error: "" });
      setSelectedModel("");
      return;
    }
    let active = true;
    setModelsState({ keyId: selectedKeyId, status: "loading", catalog: null, error: "" });
    setSelectedModel("");
    void getQuickstartModels(selectedKeyId)
      .then((catalog) => {
        if (!active) return;
        setModelsState({ keyId: selectedKeyId, status: "ready", catalog, error: "" });
      })
      .catch((error) => {
        if (!active) return;
        console.error(error);
        setModelsState({
          keyId: selectedKeyId,
          status: "error",
          catalog: null,
          error: error instanceof Error ? error.message : String(error),
        });
      });
    return () => {
      active = false;
    };
  }, [selectedKeyId, modelsReload]);

  const currentKeyState = modelsState.keyId === selectedKeyId ? modelsState : null;
  const modelsStatus = selectedKeyId === null ? "idle" : currentKeyState?.status ?? "loading";
  const catalog = currentKeyState?.catalog ?? null;
  const modelsError = currentKeyState?.error ?? "";
  const formatModels = catalog?.[apiFormat] ?? [];
  const currentModel = formatModels.includes(selectedModel) ? selectedModel : formatModels[0] ?? "";

  const baseUrl = useMemo(() => {
    if (apiFormat.startsWith("openai")) {
      return `${defaultOrigin}/openai/v1`;
    }
    if (apiFormat === "anthropic-messages") {
      return `${defaultOrigin}/anthropic`;
    }
    return `${defaultOrigin}/gemini/v1beta`;
  }, [apiFormat, defaultOrigin]);

  const snippet = useMemo(() => {
    if (!currentModel) return "";
    return buildSnippet({
      apiFormat,
      language,
      model: currentModel,
      baseUrl,
      stream,
    });
  }, [apiFormat, language, currentModel, baseUrl, stream]);

  const formatOptions: Array<{ value: ApiFormat; label: string }> = [
    { value: "openai-completions", label: t("formats.openai_completions") },
    { value: "openai-responses", label: t("formats.openai_responses") },
    { value: "openai-decisions", label: "OpenAI Decisions" },
    { value: "anthropic-messages", label: t("formats.anthropic_messages") },
    { value: "google-generative", label: t("formats.google_generative") },
  ];

  const languageOptions: Array<{ value: CodeLanguage; label: string }> = [
    { value: "curl", label: t("languages.curl") },
    { value: "typescript", label: t("languages.typescript") },
    { value: "python", label: t("languages.python") },
  ];

  return (
    <PageContainer>
      <div className="flex shrink-0 flex-col gap-1.5">
        <PageHeader title={t("title")} />
        <p className="text-sm text-muted-foreground">{t("subtitle")}</p>
      </div>

      <PageContent>
        {keyState.status === "loading" ? (
          <div
            role="status"
            aria-busy="true"
            className="inset-surface rounded-lg border bg-card p-3 text-sm text-muted-foreground shadow-sm sm:p-(--space-inset)"
          >
            {t("state.loading_keys")}
          </div>
        ) : keyState.status === "error" ? (
          <ErrorState
            title={t("state.keys_failed")}
            message={keyState.error}
            retryLabel={t("state.retry")}
            onRetry={() => setKeysReload((value) => value + 1)}
          />
        ) : keyState.keys.length === 0 ? (
          <EmptyState
            title={t("state.no_keys_title")}
            hint={t("state.no_keys_hint")}
            action={
              <Button variant="outline" size="sm" asChild>
                <a href="/auth-keys">{t("state.manage_keys")}</a>
              </Button>
            }
          />
        ) : (
          <div className="inset-surface relative overflow-hidden rounded-lg border bg-card p-(--space-related) shadow-sm sm:p-(--space-inset) md:p-(--space-block)">
            <div className="relative grid min-w-0 gap-3 sm:gap-(--space-inset) lg:grid-cols-[minmax(260px,1fr)_minmax(360px,1.6fr)] lg:gap-(--space-block)">
              <div className="order-2 lg:order-1 flex min-w-0 flex-col gap-3 sm:gap-(--space-inset) text-card-foreground">
                <h3 className="hidden text-base font-semibold lg:block">{t("left.title")}</h3>

                <div className="space-y-3">
                  <div className="flex flex-col gap-1.5">
                    <Label className="text-[10px] sm:text-xs uppercase tracking-wide text-muted-foreground">
                      {t("controls.base_url")}
                    </Label>
                    <div className="inset-surface flex items-center justify-between rounded-md border bg-muted/30 px-3 py-1.5 text-[11px] sm:text-xs text-foreground/80">
                      <span className="truncate">{baseUrl}</span>
                      <CopyButton text={baseUrl} label={`${t("common:actions.copy")} Base URL`} />
                    </div>
                  </div>

                  <div className="flex flex-col gap-1.5">
                    <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
                      <Label className="text-[10px] sm:text-xs uppercase tracking-wide text-muted-foreground">
                        {t("controls.api_key")}
                      </Label>
                      <Select
                        value={selectedKeyId === null ? "" : String(selectedKeyId)}
                        onValueChange={(value) => setSelectedKeyId(Number(value))}
                      >
                        <SelectTrigger
                          aria-label={t("controls.api_key")}
                          size="sm"
                          className="w-42 max-w-full text-xs sm:w-48 [&_[data-slot=select-value]]:truncate"
                        >
                          <SelectValue placeholder={t("controls.api_key_placeholder")} />
                        </SelectTrigger>
                        <SelectContent>
                          {keyState.keys.map((item) => (
                            <SelectItem key={item.id} value={String(item.id)}>
                              {item.name}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                    <div className="inset-surface rounded-md border bg-muted/30 px-3 py-1.5 text-[11px] sm:text-xs text-muted-foreground">
                      {t("controls.api_key_env_hint", { env: API_KEY_ENV })}
                    </div>
                  </div>
                </div>

              </div>

              <div className="inset-surface order-1 lg:order-2 min-w-0 rounded-md border bg-muted/20 p-3 backdrop-blur sm:p-(--space-inset)">
                <div className="@container flex flex-col gap-3">
                  <div className="grid grid-cols-[minmax(0,1fr)_auto] gap-3 @md:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]">
                    <div className="col-span-full flex min-w-0 flex-col gap-1.5 @md:col-span-1">
                      <Label className="text-xs uppercase tracking-[0.2em] text-muted-foreground">
                        {t("controls.api_format")}
                      </Label>
                      <Select value={apiFormat} onValueChange={(value) => setApiFormat(value as ApiFormat)}>
                        <SelectTrigger aria-label={t("controls.api_format")} className="w-full text-xs [&_[data-slot=select-value]]:truncate">
                          <SelectValue placeholder={t("controls.api_format_placeholder")} />
                        </SelectTrigger>
                        <SelectContent>
                          {formatOptions.map((option) => (
                            <SelectItem key={option.value} value={option.value}>
                              {option.label}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>

                    <div className="flex flex-col gap-1.5">
                      <Label className="text-xs uppercase tracking-[0.2em] text-muted-foreground">
                        {t("controls.model")}
                      </Label>
                      <Select value={currentModel} onValueChange={setSelectedModel}>
                        <SelectTrigger
                          aria-label={t("controls.model")}
                          disabled={modelsStatus !== "ready" || formatModels.length === 0}
                          className="w-full text-xs [&_[data-slot=select-value]]:truncate"
                        >
                          <SelectValue placeholder={t("controls.model_placeholder")} />
                        </SelectTrigger>
                        <SelectContent>
                          {formatModels.map((model) => (
                            <SelectItem key={model} value={model}>
                              {model}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>

                    <div className="flex flex-col gap-1.5">
                      <Label className="text-xs uppercase tracking-[0.2em] text-muted-foreground">
                        {t("controls.stream")}
                      </Label>
                      <div className="flex h-(--control-md) items-center">
                        <Switch
                          disabled={decisions}
                          checked={!decisions && stream}
                          onCheckedChange={setStream}
                        />
                      </div>
                    </div>
                  </div>

                  {modelsStatus === "loading" ? (
                    <div
                      role="status"
                      aria-busy="true"
                      className="inset-surface rounded-md border bg-muted/30 p-3 text-xs text-muted-foreground"
                    >
                      {t("state.loading_models")}
                    </div>
                  ) : modelsStatus === "error" ? (
                    <ErrorState
                      title={t("state.models_failed")}
                      message={modelsError}
                      retryLabel={t("state.retry")}
                      onRetry={() => setModelsReload((value) => value + 1)}
                    />
                  ) : formatModels.length === 0 || !currentModel ? (
                    <EmptyState
                      title={t("state.no_models_title")}
                      hint={t("state.no_models_hint")}
                      action={
                        <Button variant="outline" size="sm" asChild>
                          <a href="/models">{t("state.manage_models")}</a>
                        </Button>
                      }
                    />
                  ) : (
                    <div className="inset-surface min-w-0 rounded-md border bg-muted/30 p-3">
                      <div className="mb-3 flex items-center justify-between">
                        <div className="flex flex-wrap gap-1.5">
                          {languageOptions.map((option) => (
                            <button
                              key={option.value}
                              type="button"
                              aria-pressed={language === option.value}
                              onClick={() => setLanguage(option.value)}
                              className={`rounded-full px-2.5 py-1 text-xs font-semibold transition ${
                                language === option.value
                                  ? "bg-primary text-primary-foreground"
                                  : "text-muted-foreground hover:bg-accent hover:text-accent-foreground"
                              }`}
                            >
                              {option.label}
                            </button>
                          ))}
                        </div>
                        <CopyButton text={snippet} label={`${t("common:actions.copy")} ${t(`languages.${language}`)}`} />
                      </div>

                      <div className="max-h-64 min-w-0 overflow-auto pr-1 sm:max-h-[360px]">
                        <SyntaxHighlighter
                          language={language === "curl" ? "bash" : language}
                          style={isDark ? duotoneDark : duotoneLight}
                          customStyle={{
                            background: "transparent",
                            margin: 0,
                            padding: 0,
                            fontSize: "clamp(0.68rem, 1.8vw, 0.78rem)",
                            lineHeight: "1.5",
                          }}
                          wrapLongLines
                        >
                          {snippet}
                        </SyntaxHighlighter>
                      </div>
                    </div>
                  )}
                </div>
              </div>
            </div>
          </div>
        )}
      </PageContent>
    </PageContainer>
  );
}
