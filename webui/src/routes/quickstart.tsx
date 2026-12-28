import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { useEffect, useState } from "react";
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
import { getAuthKeysList } from "@/lib/api";
import { getQuickstartModels, type QuickstartFormat as ApiFormat } from "@/lib/quickstart";
import { cn, copyToClipboard } from "@/lib/utils";
import { useKeyedResource } from "@/lib/use-resource";
import { toast } from "sonner";
import { Copy, Check } from "lucide-react";
import { useTheme } from "@/components/theme-provider";
import { EmptyState, ErrorState } from "@/components/state-views";
import { PrismLight as SyntaxHighlighter } from "react-syntax-highlighter";
import bash from "react-syntax-highlighter/dist/esm/languages/prism/bash";
import python from "react-syntax-highlighter/dist/esm/languages/prism/python";
import typescript from "react-syntax-highlighter/dist/esm/languages/prism/typescript";
import { duotoneDark, duotoneLight } from "react-syntax-highlighter/dist/esm/styles/prism";
import { Switch } from "@/components/ui/switch";

// 全量 Prism 含所有语言（chunk 超 600KB），页面只高亮这三种接入示例，按需注册。
SyntaxHighlighter.registerLanguage("bash", bash);
SyntaxHighlighter.registerLanguage("typescript", typescript);
SyntaxHighlighter.registerLanguage("python", python);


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

  if (apiFormat !== "google-generative") {
    const anthropic = apiFormat === "anthropic-messages";
    const chat = apiFormat === "openai-completions";
    const system = "You are a helpful assistant.";
    const method = chat ? "chat.completions" : "responses";
    const result = stream ? "stream" : "response";
    const systemMessage = `"role": "system", "content": "${system}"`;
    const userMessage = `"role": "user", "content": "${storyPrompt}"`;

    if (language === "curl") {
      const endpoint = anthropic ? "v1/messages" : method.replace(".", "/");
      const headers = anthropic
        ? [`x-api-key: ${curlKey}`, "anthropic-version: 2023-06-01"]
        : [`Authorization: Bearer ${curlKey}`];
      const input = chat || anthropic ? [
        `  "messages": [`,
        ...(chat ? [`    { ${systemMessage} },`] : []),
        `    { ${userMessage} }`,
        `  ]`,
      ] : [`  "input": "${storyPrompt}"`];
      return [
        `curl ${baseUrl}/${endpoint} \\`,
        `  -H "Content-Type: application/json" \\`,
        ...headers.map(header => `  -H "${header}" \\`),
        `  -d '{`,
        `  "model": "${model}",`,
        ...(anthropic ? [`  "max_tokens": 256,`] : []),
        ...(stream ? [`  "stream": true,`] : []),
        ...input,
        `}'`,
      ].join("\n");
    }

    const streamingMessages = anthropic && stream;
    const call = streamingMessages ? "messages.stream" : anthropic ? "messages.create" : `${method}.create`;
    if (language === "typescript") {
      const client = anthropic ? "Anthropic" : "OpenAI";
      const sdk = anthropic ? "@anthropic-ai/sdk" : "openai";
      const input = anthropic ? [
        `  messages: [{ role: "user", content: "${storyPrompt}" }],`,
      ] : chat ? [
        `  messages: [`,
        `    { role: "system", content: "${system}" },`,
        `    { role: "user", content: "${storyPrompt}" },`,
        `  ],`,
      ] : [`  input: "${storyPrompt}",`];
      const output = !stream ? `console.log(response);` : chat
        ? `for await (const chunk of stream) {
  process.stdout.write(chunk.choices[0]?.delta?.content ?? "");
}`
        : `for await (const event of stream) {
  if (${anthropic ? 'event.type === "content_block_delta" && event.delta.type === "text_delta"' : 'event.type === "response.output_text.delta"'}) {
    process.stdout.write(${anthropic ? "event.delta.text" : "event.delta"});
  }
}`;
      return [
        `import ${client} from "${sdk}";`,
        "",
        `const client = new ${client}({`,
        `  apiKey: ${typescriptKey},`,
        `  baseURL: "${baseUrl}",`,
        `});`,
        "",
        `const ${result} = ${streamingMessages ? "" : "await "}client.${call}({`,
        `  model: "${model}",`,
        ...(anthropic ? [`  max_tokens: 256,`] : stream ? [`  stream: true,`] : []),
        ...input,
        `});`,
        "",
        output,
      ].join("\n");
    }

    const input = anthropic ? [
      `    messages=[{${userMessage}}],`,
    ] : chat ? [
      `    messages=[`,
      `        {${systemMessage}},`,
      `        {${userMessage}},`,
      `    ],`,
    ] : [`    input="${storyPrompt}",`];
    const output = !stream ? "print(response)" : anthropic
      ? `    for text in stream.text_stream:
        print(text, end="", flush=True)`
      : chat ? `for chunk in stream:
    print(chunk.choices[0].delta.content or "", end="", flush=True)`
      : `for event in stream:
    if event.type == "response.output_text.delta":
        print(event.delta, end="", flush=True)`;
    return [
      `import os`,
      anthropic ? "import anthropic" : "from openai import OpenAI",
      "",
      `api_key = ${pythonKey}`,
      `client = ${anthropic ? "anthropic.Anthropic" : "OpenAI"}(api_key=api_key, base_url="${baseUrl}")`,
      "",
      `${streamingMessages ? "with" : `${result} =`} client.${call}(`,
      `    model="${model}",`,
      ...(anthropic ? [`    max_tokens=256,`] : stream ? [`    stream=True,`] : []),
      ...input,
      streamingMessages ? ") as stream:" : ")\n",
      output,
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

const usableKeys = { usable: true };

export default function Quickstart() {
  const { t } = useTranslation(["quickstart", "common"]);
  const { theme } = useTheme();
  const isDark = theme === "dark" || (theme === "system" && window.matchMedia("(prefers-color-scheme: dark)").matches);
  const [apiFormat, setApiFormat] = useState<ApiFormat>("openai-completions");
  const [language, setLanguage] = useState<CodeLanguage>("curl");
  const [stream, setStream] = useState(false);
  const [selectedModel, setSelectedModel] = useState("");
  const [selectedKeyId, setSelectedKeyId] = useState<number>();
  const keyState = useKeyedResource(getAuthKeysList, usableKeys, console.error);
  const keys = keyState.data ?? [];
  const keyId = selectedKeyId ?? keys[0]?.id;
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

  function catalogState(kind: "keys" | "models", state: typeof keyState | typeof models, empty: boolean) {
    const keys = kind === "keys";
    if (state.loading) {
      const style = keys
        ? "rounded-lg bg-card text-sm shadow-sm sm:p-(--space-inset)"
        : "rounded-md bg-muted/30 text-xs";
      return (
        <div role="status" aria-busy="true" className={cn("inset-surface border p-3 text-muted-foreground", style)}>
          {t(keys ? "state.loading_keys" : "state.loading_models")}
        </div>
      );
    }
    if (state.error !== undefined) {
      return (
        <ErrorState
          title={t(keys ? "state.keys_failed" : "state.models_failed")}
          message={state.error}
          retryLabel={t("state.retry")}
          onRetry={state.retry}
        />
      );
    }
    if (!empty) return null;
    return (
      <EmptyState
        title={t(keys ? "state.no_keys_title" : "state.no_models_title")}
        hint={t(keys ? "state.no_keys_hint" : "state.no_models_hint")}
        action={
          <Button variant="outline" size="sm" asChild>
            <a href={keys ? "/auth-keys" : "/models"}>{t(keys ? "state.manage_keys" : "state.manage_models")}</a>
          </Button>
        }
      />
    );
  }

  return (
    <PageContainer>
      <div className="flex shrink-0 flex-col gap-1.5">
        <PageHeader title={t("title")} />
        <p className="text-sm text-muted-foreground">{t("subtitle")}</p>
      </div>

      <PageContent>
        {catalogState("keys", keyState, !keys.length) ?? (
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
                      <Select value={String(keyId)} onValueChange={value => {
                        const next = Number(value);
                        if (next !== keyId) setSelectedModel("");
                        setSelectedKeyId(next);
                      }}>
                        <SelectTrigger
                          aria-label={t("controls.api_key")}
                          size="sm"
                          className="w-42 max-w-full text-xs sm:w-48 [&_[data-slot=select-value]]:truncate"
                        >
                          <SelectValue placeholder={t("controls.api_key_placeholder")} />
                        </SelectTrigger>
                        <SelectContent>
                          {keys.map(({ id, name }) => <SelectItem key={id} value={String(id)}>{name}</SelectItem>)}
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
                    {(["api_format", "model"] as const).map(control => {
                      const format = control === "api_format";
                      const label = t(`controls.${control}`);
                      const options = format ? formatOptions : formatModels.map(value => ({ value, label: value }));
                      return (
                        <div key={control} className={format
                          ? "col-span-full flex min-w-0 flex-col gap-1.5 @md:col-span-1"
                          : "flex flex-col gap-1.5"}>
                          <Label className="text-xs uppercase tracking-[0.2em] text-muted-foreground">{label}</Label>
                          <Select
                            value={format ? apiFormat : currentModel}
                            onValueChange={format ? value => setApiFormat(value as ApiFormat) : setSelectedModel}
                          >
                            <SelectTrigger
                              aria-label={label}
                              disabled={!format && !options.length}
                              className="w-full text-xs [&_[data-slot=select-value]]:truncate"
                            >
                              <SelectValue placeholder={t(`controls.${control}_placeholder`)} />
                            </SelectTrigger>
                            <SelectContent>
                              {options.map(item => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}
                            </SelectContent>
                          </Select>
                        </div>
                      );
                    })}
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

                  {catalogState("models", models, !currentModel) ?? (
                    <div className="inset-surface min-w-0 rounded-md border bg-muted/30 p-3">
                      <div className="mb-3 flex items-center justify-between">
                        <div className="flex flex-wrap gap-1.5">
                          {(["curl", "typescript", "python"] as const).map(option => (
                            <button
                              key={option}
                              type="button"
                              aria-pressed={language === option}
                              onClick={() => setLanguage(option)}
                              className={`rounded-full px-2.5 py-1 text-xs font-semibold transition ${
                                language === option
                                  ? "bg-primary text-primary-foreground"
                                  : "text-muted-foreground hover:bg-accent hover:text-accent-foreground"
                              }`}
                            >
                              {t(`languages.${option}`)}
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
