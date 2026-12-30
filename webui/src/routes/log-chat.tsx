import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { useNavigate, useParams } from "react-router-dom";
import { JsonTree } from "@/components/json-tree";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Badge } from "@/components/ui/badge";
import Loading from "@/components/loading";
import { getChatIO, type ChatIO } from "@/lib/api";
import { parseRequest, parseResponse } from "@/lib/chat-io/parse";
import type { ContentPart, Message, ParsedRequest, ParsedResponse, Protocol, ToolCall, ToolDeclaration } from "@/lib/chat-io/types";
import { KNOWN_PROTOCOLS } from "@/lib/chat-io/types";
import { parseArgs } from "@/lib/chat-io/util";
import { cacheCount, type CacheCount } from "@/lib/log-cache";
import { copyToClipboard, cn } from "@/lib/utils";
import { toast } from "sonner";
import { Copy, Check, ChevronRight, ChevronDown, Code } from "lucide-react";
import { seriesVar } from "@/lib/palette";
import { usePrivacyAnalysis } from "@/lib/use-privacy-status";
import { LogPrivacyAnalysis } from "./LogPrivacyAnalysis";
import { DecisionResults } from "./decision-results";

// ── Style coercion ──

/** 后端 Style 字段是自由字符串；只认真正的四种协议，其余按嗅探处理。 */
function protocolOf(style: unknown): Protocol | undefined {
  return typeof style === "string" && (KNOWN_PROTOCOLS as readonly string[]).includes(style)
    ? (style as Protocol)
    : undefined;
}

function truncate(s: string, max: number): string {
  if (s.length <= max) return s;
  return s.slice(0, max) + "...";
}

function CopyButton({ text }: { text: string }) {
  const { t } = useTranslation("logs");
  const [copied, setCopied] = useState(false);
  const handleCopy = async () => {
    try {
      await copyToClipboard(text);
      setCopied(true);
      toast.success(t("chat_io.copied"));
      setTimeout(() => setCopied(false), 2000);
    } catch {
      toast.error(t("chat_io.copy_failed"));
    }
  };
  return (
    <Button variant="ghost" size="sm" onClick={handleCopy} className="h-7 w-7 p-0">
      {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
    </Button>
  );
}

// ── Role / kind badge ──

/**
 * 角色 / 块类型徽章。
 *
 * 用分类色板的固定槽位着色，并通过行内 style 取 CSS 变量——深浅两套主题
 * 自动切换，无需为每个角色各写一份 dark: 类。
 *
 * 颜色只是辅助：徽章上始终有文字（角色名 / tool_call / function），
 * 身份不依赖颜色传达，色盲读者同样可读。
 */
function KindBadge({ name, slot, variant = "solid" }: { name: string; slot: number; variant?: "solid" | "muted" }) {
  return (
    <span
      className={cn(
        "shrink-0 rounded-full border px-2 py-0.5 text-xs font-medium",
        variant === "muted" && "bg-transparent"
      )}
      style={{
        color: seriesVar(slot),
        borderColor: `color-mix(in oklch, ${seriesVar(slot)} 40%, transparent)`,
        backgroundColor:
          variant === "solid" ? `color-mix(in oklch, ${seriesVar(slot)} 14%, transparent)` : undefined,
      }}
    >
      {name}
    </span>
  );
}

const ROLE_SLOT: Record<string, number> = {
  system: 6,
  user: 0,
  assistant: 5,
  tool: 1,
  developer: 3,
};

type CollapsibleProps = {
  defaultOpen?: boolean;
  children: React.ReactNode | (() => React.ReactNode);
} & (
  | { title: string; subtitle?: string; badge?: string }
  | { summary: React.ReactNode }
);

function CollapsibleSection(props: CollapsibleProps) {
  const [open, setOpen] = useState(props.defaultOpen ?? false);
  const item = "summary" in props;
  const Chevron = open ? ChevronDown : ChevronRight;
  const { children } = props;
  return (
    <div className="inset-surface border rounded-md overflow-hidden">
      <button
        type="button"
        className="w-full flex items-center gap-2 px-3 py-1.5 text-left hover:bg-muted/50 transition-colors"
        onClick={() => setOpen(!open)}
      >
        <Chevron className={item ? "h-3.5 w-3.5 shrink-0" : "h-4 w-4 shrink-0"} />
        {item ? props.summary : (
          <>
            <span className="font-medium text-sm">{props.title}</span>
            {props.badge && <Badge variant="secondary" className="text-xs">{props.badge}</Badge>}
            {props.subtitle && <span className="text-xs text-muted-foreground truncate ml-auto">{props.subtitle}</span>}
          </>
        )}
      </button>
      {open && (
        <div className={cn("border-t px-3 py-1.5", item && "space-y-1.5")}>
          {typeof children === "function" ? children() : children}
        </div>
      )}
    </div>
  );
}

// ── Raw JSON Toggle ──

function useRawJsonToggle() {
  const [show, setShow] = useState(false);
  const toggle = () => setShow(v => !v);
  return { show, toggle };
}

function RawJsonButton({ show, toggle }: { show: boolean; toggle: () => void }) {
  const { t } = useTranslation("logs");
  return (
    <Button variant="ghost" size="sm" className="gap-1.5 text-xs h-7" onClick={toggle}>
      <Code className="h-3.5 w-3.5" />
      {show ? t("chat_io.hide_raw_json") : t("chat_io.view_raw_json")}
    </Button>
  );
}

function DecisionRawSection({ label, raw }: { label: string; raw?: string | null }) {
  const [open, setOpen] = useState(false);
  const { t } = useTranslation("logs");
  return (
    <details className="inset-surface rounded-lg border bg-card p-3 sm:p-(--space-inset)" onToggle={event => setOpen(event.currentTarget.open)}>
      <summary className="cursor-pointer font-medium">{label} · JSON</summary>
      {open && <div className="mt-3">{raw ? <RawJsonPanel raw={raw} /> : t("chat_io.empty")}</div>}
    </details>
  );
}

function RawJsonPanel({ raw }: { raw: string }) {
  const formatted = useMemo(() => {
    try {
      return JSON.stringify(JSON.parse(raw), null, 2);
    } catch {
      return raw;
    }
  }, [raw]);

  // 原始面板刻意**不折叠**：它的用途就是"整段可框选复制"，
  // 树形视图会让选择跨层级变得困难。格式化失败时原样展示。
  return (
    <div className="inset-surface relative w-full overflow-x-auto rounded-md border border-border bg-muted/30">
      <div className="absolute top-1.5 right-1.5 z-10">
        <CopyButton text={raw} />
      </div>
      <pre className="p-3 font-mono text-xs leading-relaxed whitespace-pre">{formatted}</pre>
    </div>
  );
}

function InfoRow({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="text-sm">
      <span className="text-muted-foreground">{label}</span>
      <span className="ml-1.5 break-all">{value}</span>
    </div>
  );
}

/**
 * 一个工具调用。名字 + id + 美化参数，parseError 时保留原文并显式标记。
 *
 * 老实现把 tool_calls 直接 JSON.stringify 塞进正文字符串，读者看到的是正文
 * 中间夹着一坨 JSON——那种行为在结构化模型里已经没有了。
 */
function ToolCallCard({ call }: { call: ToolCall }) {
  const { t } = useTranslation("logs");
  const parsedArgs = useMemo(() => parseArgs(call.arguments), [call.arguments]);
  const value = parsedArgs.value;
  const parseError = call.parseError || parsedArgs.error;

  return (
    <div className="inset-surface border rounded-md p-1.5 space-y-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <KindBadge name={t("chat_io.function")} slot={7} variant="muted" />
        <span className="text-sm font-mono font-medium">{call.name || t("chat_io.unknown")}</span>
        {call.id && (
          <span className="text-xs text-muted-foreground font-mono" title={t("chat_io.call_id")}>
            {call.id}
          </span>
        )}
      </div>
      {parseError && (
        <p className="text-xs text-amber-600 dark:text-amber-400">{t("chat_io.parse_error")}</p>
      )}
      {value != null && value !== "" ? (
        <JsonTree data={value} />
      ) : null}
    </div>
  );
}

function ToolResultCard({ result }: { result: { callId: string; content: unknown; toolCall?: string } }) {
  const { t } = useTranslation("logs");
  return (
    <div className="inset-surface border rounded-md p-1.5 space-y-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <KindBadge name={t("chat_io.tool_result")} slot={4} variant="muted" />
        {result.toolCall && (
          <span className="text-sm font-mono font-medium">{result.toolCall}</span>
        )}
        {result.callId && (
          <span className="text-xs text-muted-foreground font-mono" title={t("chat_io.call_id")}>
            {result.callId}
          </span>
        )}
        {!result.toolCall && !result.callId && (
          <span className="text-xs text-muted-foreground">{t("chat_io.unknown")}</span>
        )}
      </div>
      {result.content != null && result.content !== "" ? (
        <JsonTree data={result.content} />
      ) : null}
    </div>
  );
}

/**
 * 一段思考。
 *
 * `index` 只在请求侧传入：那里的思考块是消息里的一个内容块，一条消息可能有多
 * 段（Anthropic 的 thinking + redacted_thinking），序号按"第几段思考"数。响应
 * 侧不传——一次响应只有一段思考，分片在装配器里就拼好了（见 chat-io 的
 * ParsedResponse.thinking），给一个恒为 #1 的编号只会让人以为还有别的段。
 */
function ThinkingCard({ text, index }: { text: string; index?: number }) {
  const { t } = useTranslation("logs");
  return (
    <div className="inset-surface border rounded-md">
      <div className="flex items-center gap-1.5 px-1.5 py-1.5 border-b bg-muted/30">
        <KindBadge name={t("chat_io.thinking")} slot={2} variant="muted" />
        {index !== undefined && <span className="text-xs text-muted-foreground">#{index + 1}</span>}
        <span className="text-xs text-muted-foreground ml-auto truncate max-w-[240px]">
          {truncate(text.replace(/\s+/g, " ").trim(), 80)}
        </span>
      </div>
      <pre className="whitespace-pre-wrap text-sm leading-relaxed break-words px-1.5 py-1.5">{text}</pre>
    </div>
  );
}

/**
 * 一条消息里的一个内容块。四种协议被压平成同一个形状，渲染层只用这一份分发。
 *
 * `thinkingNo` 是这块思考在本条消息里是第几段（从 1 数起），只数思考块：
 * 按 parts 的下标算的话，消息里每多一段正文或一张图，思考的编号就跟着跳，
 * 而读者要的是"第几段思考"。
 */
function ContentPartView({ part, thinkingNo }: { part: ContentPart; thinkingNo?: number }) {
  const { t } = useTranslation("logs");

  switch (part.type) {
    case "text":
      return <pre className="whitespace-pre-wrap text-sm leading-relaxed break-words">{part.text}</pre>;
    case "thinking":
      return <ThinkingCard text={part.text} index={thinkingNo === undefined ? undefined : thinkingNo - 1} />;
    case "image":
    case "audio": {
      const url = part.type === "image" ? part.url ?? part.data : undefined;
      return (
        <div className="inset-surface border rounded-md p-1.5 space-y-1">
          <div className="flex items-center gap-2">
            <KindBadge name={part.label ?? t(`chat_io.${part.type}`)} slot={3} variant="muted" />
            {part.mimeType && (
              <span className="text-xs text-muted-foreground font-mono">{part.mimeType}</span>
            )}
          </div>
          {url ? (
            <img src={url} alt="" className="max-h-48 rounded border" />
          ) : (
            <p className="text-xs text-muted-foreground">{t("chat_io.empty")}</p>
          )}
        </div>
      );
    }
    case "tool_use":
      return <ToolCallCard call={part.call} />;
    case "tool_result":
      return <ToolResultCard result={part} />;
    default: {
      return (
        <div className="inset-surface border rounded-md p-1.5 space-y-1">
          <div className="flex items-center gap-2">
            <KindBadge name={part.name ?? t("chat_io.unknown")} slot={8} variant="muted" />
            {part.mimeType && (
              <span className="text-xs text-muted-foreground font-mono">{part.mimeType}</span>
            )}
          </div>
          {part.text ? (
            <pre className="whitespace-pre-wrap text-sm leading-relaxed break-words">{part.text}</pre>
          ) : part.data != null ? (
            <JsonTree data={part.data} />
          ) : null}
        </div>
      );
    }
  }
}

function MessageView({ msg }: { msg: Message }) {
  const role = msg.role;
  const textPreview = msg.parts
    .filter((p): p is Extract<ContentPart, { type: "text" }> => p.type === "text")
    .map((p) => p.text)
    .join(" ")
    .replace(/\s+/g, " ")
    .trim();
  const callNames = msg.toolCalls.map((c) => c.name || "?");
  const preview = textPreview || callNames.join(", ");
  return (
    <CollapsibleSection summary={
      <>
        <KindBadge name={role} slot={ROLE_SLOT[role] ?? 2} />
        {callNames.length > 0 && (
          <KindBadge name="tool_call" slot={7} variant="muted" />
        )}
        {preview && <span className="text-xs text-muted-foreground truncate">{truncate(preview, 100)}</span>}
      </>
    }>
      {() => {
        if (msg.parts.length === 0) {
          return <span className="text-xs text-muted-foreground">(empty)</span>;
        }
        let thinkingSeen = 0;
        return msg.parts.map((part, i) => (
          <ContentPartView
            key={i}
            part={part}
            thinkingNo={part.type === "thinking" ? ++thinkingSeen : undefined}
          />
        ));
      }}
    </CollapsibleSection>
  );
}

function ToolDeclarationItem({ tool }: { tool: ToolDeclaration }) {
  const { t } = useTranslation("logs");

  return (
    <CollapsibleSection summary={
      <>
        <KindBadge name="tool" slot={1} variant="muted" />
        <span className="text-sm font-mono font-medium">{tool.name}</span>
        {tool.description && (
          <span className="text-xs text-muted-foreground truncate ml-auto">{truncate(tool.description, 60)}</span>
        )}
      </>
    }>
      {() => (
        <>
          {tool.description && (
            <p className="text-sm text-muted-foreground">{tool.description}</p>
          )}
          {tool.parameters != null ? (
            <div>
              <p className="text-xs font-medium text-muted-foreground mb-1">{t("chat_io.parameters")}</p>
              <JsonTree data={tool.parameters} />
            </div>
          ) : null}
          {!tool.description && tool.parameters == null ? (
            <p className="text-xs text-muted-foreground">{t("chat_io.no_details")}</p>
          ) : null}
        </>
      )}
    </CollapsibleSection>
  );
}

// ── System / instructions view ──

/** system / instructions / systemInstruction 三种来源统一成字符串或结构化 JSON。 */
function SystemView({ value }: { value: unknown }) {
  if (typeof value === "string") {
    return <pre className="whitespace-pre-wrap text-sm leading-relaxed break-words">{value}</pre>;
  }
  return <JsonTree data={value} />;
}

/**
 * usage 各协议形状不同（OpenAI 的 prompt_tokens、Anthropic 的 input_tokens、
 * Gemini 的 promptTokenCount），这里不做统一——把对象当作有序键值对展示，
 * 原字段名就是最准确的解释。
 */
function usageRows(data: object, prefix = "", depth = 0): [string, CacheCount | boolean][] {
  const rows: [string, CacheCount | boolean][] = [];
  for (const [key, value] of Object.entries(data)) {
    if (key === "cache_diagnostic") continue;
    const path = prefix + key;
    if (key.endsWith("_tokens") || key.endsWith("TokenCount")) {
      rows.push([path, cacheCount(value)]);
    } else if (typeof value === "number" || typeof value === "boolean" || value === null) {
      rows.push([path, value]);
    } else if (typeof value === "object" && depth < 5) {
      for (const row of usageRows(value, path + ".", depth + 1)) rows.push(row);
    }
  }
  return rows;
}

function UsageTable({ usage }: { usage: unknown }) {
  const { t } = useTranslation("logs");
  const entries = usage && typeof usage === "object" ? usageRows(usage) : [];
  if (!entries.length) return <span>{t("table.cache_unreported")}</span>;

  return (
    <div className="inset-surface border rounded-md overflow-hidden">
      <table className="w-full text-sm">
        <tbody>
          {entries.map(([k, v], index) => (
            <tr key={`${index}:${k}`} className="border-b last:border-b-0">
              <td className="px-2 py-1 font-mono text-xs text-muted-foreground [overflow-wrap:anywhere]">{k}</td>
              <td className="px-2 py-1 font-mono text-right">
                {v === "invalid" ? t("cache.invalid") : v === null ? t("table.cache_unreported") : String(v)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// ── Input Section ──

function InputSection({ chatIO, style }: { chatIO: ChatIO; style: Protocol | undefined }) {
  const { t } = useTranslation("logs");
  const raw = chatIO.Input ?? "";
  const rawToggle = useRawJsonToggle();
  const parsed = useMemo<ParsedRequest | null>(() => {
    if (!raw) return null;
    return parseRequest({ Input: raw, Style: style }, style);
  }, [raw, style]);

  if (!parsed) {
    return (
      <Card>
        <CardHeader className="flex flex-row items-center justify-between">
          <CardTitle className="text-base">{t("chat_io.request_input")}</CardTitle>
        </CardHeader>
        <CardContent>
          <p className="text-sm text-muted-foreground">{t("chat_io.empty")}</p>
        </CardContent>
      </Card>
    );
  }

  const { errors, params } = parsed;
  const paramCount = Object.keys(params).length;

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between">
        <div className="flex items-center gap-2">
          <CardTitle className="text-base">{t("chat_io.request_input")}</CardTitle>
          <Badge variant="outline" className="text-xs font-mono">{parsed.protocol}</Badge>
          {parsed.model && (
            <span className="text-xs text-muted-foreground">
              {t("chat_io.model")}: <span className="font-mono">{parsed.model}</span>
            </span>
          )}
          {errors.length > 0 && (
            <Badge variant="destructive" className="text-xs">{errors.length}</Badge>
          )}
        </div>
        <RawJsonButton {...rawToggle} />
      </CardHeader>
      <CardContent className="space-y-3">
        {rawToggle.show ? (
          <RawJsonPanel raw={raw} />
        ) : (
          <>
            {errors.map((err, i) => (
              <p key={i} className="inset-surface text-xs text-destructive bg-destructive/10 border border-destructive/30 rounded-md px-3 py-1.5">
                {err.message}
              </p>
            ))}
            {parsed.system !== undefined && (
              <CollapsibleSection title={t("chat_io.system")} subtitle={typeof parsed.system === "string" ? truncate(parsed.system, 60) : undefined}>
                <SystemView value={parsed.system} />
              </CollapsibleSection>
            )}
            {parsed.messages.length > 0 && (
              <CollapsibleSection title={t("chat_io.messages")} badge={`${parsed.messages.length}`} defaultOpen={true}>
                <div className="space-y-3">
                  {parsed.messages.map((msg, i) => (
                    <MessageView key={i} msg={msg} />
                  ))}
                </div>
              </CollapsibleSection>
            )}
            {parsed.tools.length > 0 && (
              <CollapsibleSection title={t("chat_io.tools")} badge={`${parsed.tools.length}`}>
                <div className="space-y-3">
                  {parsed.tools.map((tool, i) => (
                    <ToolDeclarationItem key={i} tool={tool} />
                  ))}
                </div>
              </CollapsibleSection>
            )}
            {paramCount > 0 && (
              <CollapsibleSection title={t("chat_io.parameters")} badge={`${paramCount}`}>
                <JsonTree data={params} />
              </CollapsibleSection>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}

// ── Output Section ──

function OutputSection({ chatIO, style }: { chatIO: ChatIO; style: Protocol | undefined }) {
  const { t } = useTranslation("logs");
  const parsed = useMemo<ParsedResponse>(() => {
    return parseResponse({ OfString: chatIO.OfString, OfStringArray: chatIO.OfStringArray, Style: style }, style);
  }, [chatIO.OfString, chatIO.OfStringArray, style]);

  const rawOutput = useMemo(() => {
    if (chatIO.OfString) return chatIO.OfString;
    if (chatIO.OfStringArray && chatIO.OfStringArray.length > 0) return JSON.stringify(chatIO.OfStringArray, null, 2);
    return "";
  }, [chatIO.OfString, chatIO.OfStringArray]);

  const rawToggle = useRawJsonToggle();

  const { thinking, toolCalls, toolResults } = parsed;
  const whole = parsed.chunks[0];
  const usage = parsed.usage ?? (!parsed.stream && parsed.protocol === "openai" &&
    whole && typeof whole === "object" && "usage" in whole ? whole.usage : undefined);
  const hasMeta = parsed.model || parsed.finishReason;

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between">
        <div className="flex items-center gap-2">
          <CardTitle className="text-base">{t("chat_io.response_output")}</CardTitle>
          <Badge variant={parsed.stream ? "default" : "secondary"} className="text-xs">
            {parsed.stream ? t("chat_io.streaming") : t("chat_io.complete")}
          </Badge>
          <Badge variant="outline" className="text-xs font-mono">{parsed.protocol}</Badge>
          {parsed.stream && chatIO.OfStringArray && (
            <span className="text-xs text-muted-foreground">
              {t("chat_io.chunks_count", { count: chatIO.OfStringArray.length })}
            </span>
          )}
          {parsed.malformed > 0 && (
            <Badge variant="destructive" className="text-xs">
              {t("chat_io.malformed", { count: parsed.malformed })}
            </Badge>
          )}
          {parsed.unknown > 0 && (
            <Badge variant="outline" className="text-xs">
              {t("chat_io.unknown_blocks", { count: parsed.unknown })}
            </Badge>
          )}
        </div>
        {rawOutput && <RawJsonButton {...rawToggle} />}
      </CardHeader>
      <CardContent className="space-y-3">
        {rawToggle.show ? (
          <RawJsonPanel raw={rawOutput} />
        ) : (
          <>
            {hasMeta && (
              <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
                {parsed.model && <InfoRow label={t("chat_io.model") + ":"} value={<span className="font-mono">{parsed.model}</span>} />}
                {parsed.finishReason && (
                  <InfoRow label={t("chat_io.finish_reason") + ":"} value={<Badge variant="outline" className="text-xs">{parsed.finishReason}</Badge>} />
                )}
              </div>
            )}

            {thinking && (
              <CollapsibleSection title={t("chat_io.thinking")} defaultOpen={true}>
                <ThinkingCard text={thinking} />
              </CollapsibleSection>
            )}

            {toolCalls.length > 0 && (
              <CollapsibleSection title={t("chat_io.tool_call")} badge={`${toolCalls.length}`} defaultOpen={true}>
                <div className="space-y-1.5">
                  {toolCalls.map((call, i) => <ToolCallCard key={i} call={call} />)}
                </div>
              </CollapsibleSection>
            )}

            {toolResults.length > 0 && (
              <CollapsibleSection title={t("chat_io.tool_result")} badge={`${toolResults.length}`}>
                <div className="space-y-1.5">
                  {toolResults.map((r, i) => <ToolResultCard key={i} result={r} />)}
                </div>
              </CollapsibleSection>
            )}

            {parsed.text && (
              <CollapsibleSection title={t("chat_io.content")} defaultOpen={true} subtitle={truncate(parsed.text.replace(/\s+/g, " ").trim(), 80)} badge={String(parsed.text.length)}>
                <pre className="whitespace-pre-wrap text-sm leading-relaxed break-words">{parsed.text}</pre>
              </CollapsibleSection>
            )}

            {!parsed.text && !thinking && toolCalls.length === 0 && toolResults.length === 0 && (
              <p className="text-xs text-muted-foreground">{t("chat_io.empty")}</p>
            )}

            {!!usage && (
              <CollapsibleSection title={t("chat_io.usage")}>
                <UsageTable usage={usage} />
              </CollapsibleSection>
            )}

            {!parsed.stream && parsed.chunks.length > 0 && parsed.chunks.every((c) => typeof c === "object" && c !== null) && (
              <CollapsibleSection title={t("chat_io.full_response")}>
                <JsonTree data={parsed.chunks[0]} />
              </CollapsibleSection>
            )}

            {parsed.stream && parsed.chunks.length > 0 && (
              <CollapsibleSection title={t("chat_io.stream_chunks")} badge={`${parsed.chunks.length}`}>
                <div className="space-y-1.5 max-h-96 overflow-y-auto">
                  {parsed.chunks.map((chunk, i) => (
                    <div key={i} className="inset-surface text-xs font-mono bg-muted/30 rounded px-2 py-1 border break-all">
                      <span className="text-muted-foreground mr-2">#{i + 1}</span>
                      {typeof chunk === "string" ? chunk : JSON.stringify(chunk)}
                    </div>
                  ))}
                </div>
              </CollapsibleSection>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}

// ── Page ──

export default function LogChatPage() {
  const { logId } = useParams<{ logId: string }>();
  return <LogChatDetail key={logId} logId={logId} />;
}

function LogChatDetail({ logId }: { logId?: string }) {
  const canAnalyze = usePrivacyAnalysis();
  const { t } = useTranslation(["logs", "common"]);
  const navigate = useNavigate();
  const [chatIO, setChatIO] = useState<ChatIO | null>(null);
  const [loadErrorMessage, setLoadErrorMessage] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const style = protocolOf(chatIO?.Style);

  useEffect(() => {
    function fail(message: string) {
      toast.error(message);
      setLoadErrorMessage(message);
      setLoading(false);
    }

    if (!logId) return fail(t("chat_io.missing_log_id"));
    const id = Number(logId);
    if (!Number.isSafeInteger(id) || id <= 0 || String(id) !== logId) return fail(t("chat_io.invalid_log_id"));

    let active = true;

    void getChatIO(id).then((data) => {
      if (!active) return;
      if (data?.LogId !== id) return fail(t("chat_io.fetch_failed"));
      setChatIO(data);
      setLoadErrorMessage(null);
      setLoading(false);
    }, (error: unknown) => {
      if (!active) return;
      if (!(error instanceof Error)) return fail(t("chat_io.fetch_failed"));
      fail(error.message.includes("chat io not found") ? t("chat_io.io_not_found") : error.message);
    });
    return () => { active = false; };
  }, [logId, t]);

  if (loading) {
    return <Loading message={t("chat_io.loading")} />;
  }

  return (
    <div className="space-y-6 h-full overflow-y-auto overflow-x-hidden">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-3">
          <h1 className="text-2xl font-bold">{t("detail.title", { id: logId })}</h1>
          {style && <Badge variant="outline" className="text-xs font-mono">{style}</Badge>}
          {chatIO && !style && chatIO.Style && (
            <Badge variant="secondary" className="text-xs font-mono">{chatIO.Style}</Badge>
          )}
        </div>
        <Button variant="outline" onClick={() => navigate(-1)}>
          {t("common:actions.back")}
        </Button>
      </div>

      {loadErrorMessage && (
        <Card>
          <CardHeader>
            <CardTitle>{t("chat_io.load_failed")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <p className="text-sm text-muted-foreground">{loadErrorMessage}</p>
            <Button onClick={() => navigate(-1)}>{t("common:actions.back")}</Button>
          </CardContent>
        </Card>
      )}

      {canAnalyze && !loadErrorMessage && typeof chatIO?.Input === "string" && chatIO.Input.trim() && (
        <LogPrivacyAnalysis logId={chatIO.LogId} />
      )}

      {!loadErrorMessage && chatIO?.Style === "openai-decisions" && (
        <div className="space-y-6">
          <DecisionResults input={chatIO.Input} output={chatIO.OfString} />
          {([["chat_io.request_input", chatIO.Input], ["chat_io.response_output", chatIO.OfString]] as const).map(([label, raw]) => (
            <DecisionRawSection key={label} label={t(label)} raw={raw} />
          ))}
        </div>
      )}
      {!loadErrorMessage && chatIO && chatIO.Style !== "openai-decisions" && (
        <div className="space-y-6">
          <InputSection chatIO={chatIO} style={style} />
          <OutputSection chatIO={chatIO} style={style} />
        </div>
      )}
    </div>
  );
}
