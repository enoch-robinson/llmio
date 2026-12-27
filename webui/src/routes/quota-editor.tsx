import { useState } from "react"
import { useTranslation } from "react-i18next"
import { Loader2 } from "lucide-react"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { JsonTree } from "@/components/json-tree"
import {
  createQuotaSource,
  deleteQuotaSource,
  testQuotaSource,
  updateQuotaSource,
} from "@/lib/api"
import {
  itemsOf,
  jsonToText,
  kvToText,
  queryToText,
  renderItemText,
  round1,
  unitKindOf,
  type QuotaBuiltinInfo,
  type QuotaSource,
  type QuotaSourceType,
  type QuotaTestResult,
} from "@/lib/quota"
import { Field, QuotaNumberField } from "./quota-settings"

const SCRIPT_SAMPLE = `// 取数契约：
//   - 把结果交给 output()，或直接 return 一个值
//   - text 由服务端按 format 渲染，这里不用管
//   - 字段别名很宽松（used/已用、total/总量、remaining/剩余、unit/单位…，任二补一）
//   - console.log 会作为调试日志回传，不影响取数
const res = await fetch("https://example.com/api/usage", {
  headers: { Authorization: "Bearer " + env.API_KEY },
});
const data = await res.json();

output({
  items: [{ label: "套餐余量", used: data.used, total: data.total, unit: "CREDITS" }],
});
`

function parsePairs<T>(text: string, parse: (value: string) => T) {
  const out: Record<string, T> = {}
  for (const raw of text.split("\n")) {
    const line = raw.trim()
    const i = line.indexOf("=")
    if (i >= 0) out[line.slice(0, i).trim()] = parse(line.slice(i + 1))
  }
  return out
}

function parseKV(text: string) {
  return parsePairs(text, (value) => value)
}

function mapValue(raw: string) {
  if (raw.startsWith("=")) return "=" + raw.slice(1).trim()
  const value = raw.trim()
  const number = Number(value)
  return value && !Number.isNaN(number) ? number : value
}

function parseJSON(text: string): unknown {
  try {
    return JSON.parse(text.trim())
  } catch {
    return undefined
  }
}

const newSource: QuotaSource = {
  id: "",
  name: "",
  enabled: true,
  type: "builtin",
  builtin: "deepseek",
}

function textsOf(src: QuotaSource | null) {
  return {
    headers: kvToText(src?.headers),
    map: kvToText(src?.map),
    query: queryToText(src?.query),
    body: jsonToText(src?.body),
    constants: kvToText(src?.constants),
    env: kvToText(src?.env),
  }
}

export function QuotaEditorDialog({
  open,
  onOpenChange,
  source,
  builtins,
  onSaved,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  source: QuotaSource | null
  builtins: QuotaBuiltinInfo[]
  defaults: { refresh: number; warning: number }
  onSaved: (saved: QuotaSource, deleted?: boolean) => void
}) {
  const { t } = useTranslation(["quota", "common"])
  const isNew = source === null

  const [form, setForm] = useState(() => ({ ...(source ?? newSource) }))
  const [texts, setTexts] = useState(() => textsOf(source))
  const [advanced, setAdvanced] = useState(false)
  const [testing, setTesting] = useState(false)
  const [test, setTest] = useState<QuotaTestResult | null>(null)
  const [writing, setWriting] = useState<"save" | "delete" | null>(null)
  const saving = writing === "save"
  const removing = writing === "delete"
  const { auth } = form
  const authField = auth?.type === "basic" ? "user" : "header"
  const curBuiltin = builtins.find((b) => b.id === form.builtin)
  const envKeys = curBuiltin?.envKeys ?? []
  const patch = (p: Partial<QuotaSource>) => setForm((f) => ({ ...f, ...p }))

  const input = (
    key: "id" | "baseUrl" | "path" | "apiKey" | "url" | "itemsPath" | "note",
    label: string,
    placeholder?: string,
    hint?: string
  ) => (
    <Field label={label} hint={hint}>
      <Input
        aria-label={label}
        value={form[key] ?? ""}
        placeholder={placeholder}
        disabled={key === "id" && !isNew}
        className={key === "id" ? "max-w-xs" : undefined}
        type={key === "apiKey" ? "password" : undefined}
        onChange={(e) => patch({ [key]: e.target.value })}
      />
    </Field>
  )

  const multiline = (
    key: Exclude<keyof typeof texts, "query">,
    rows: number,
    hint?: string,
    placeholder?: string
  ) => {
    const label = t(`editor.${key}`)
    return (
      <Field label={label} hint={hint}>
        <Textarea
          aria-label={label}
          rows={rows}
          className={key === "body" ? undefined : "reading text-xs"}
          value={texts[key]}
          placeholder={placeholder ?? t(`editor.${key}_placeholder`)}
          onChange={(e) => setTexts({ ...texts, [key]: e.target.value })}
        />
      </Field>
    )
  }

  const build = (): QuotaSource => {
    const out: QuotaSource = { ...form }
    const headers = parseKV(texts.headers)
    if (Object.keys(headers).length) out.headers = headers
    if (texts.query.trim()) out.query = Object.fromEntries(new URLSearchParams(texts.query))
    if (texts.body.trim()) out.body = parseJSON(texts.body)
    if (texts.constants.trim()) out.constants = parseKV(texts.constants)
    if (texts.map.trim()) out.map = parsePairs(texts.map, mapValue)
    if (texts.env.trim()) out.env = parseKV(texts.env)
    if (out.type === "builtin" || out.type === "script") {
      delete out.url
      delete out.auth
      if (out.type === "script") delete out.apiKey
      else {
        delete out.constants
        delete out.body
      }
    }
    return out
  }

  const doTest = async () => {
    setTesting(true)
    setTest(null)
    try {
      const res = await testQuotaSource(build())
      setTest(res)
      if (!res.ok) toast.error(t("test.fail"), { description: res.error })
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err)
      setTest({ ok: false, items: [], status: "unknown", error: msg, durationMs: 0 })
      toast.error(t("error.test"), { description: msg })
    } finally {
      setTesting(false)
    }
  }

  const write = async (action: "save" | "delete") => {
    setWriting(action)
    try {
      if (action === "delete") {
        if (!source) return
        await deleteQuotaSource(source.id)
        onSaved({ ...form, id: source.id }, true)
      } else {
        const save = isNew ? createQuotaSource : updateQuotaSource
        onSaved(await save(build()))
      }
    } catch (err) {
      toast.error(t(action === "save" ? "error.save" : "error.delete"), {
        description: err instanceof Error ? err.message : String(err),
      })
    } finally {
      setWriting(null)
    }
  }

  const type = form.type === "builtin" || form.type === "http" ? form.type : "script"
  const typeHint = t(`editor.type_${type}_hint`, { defaultValue: "" })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[92vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{isNew ? t("editor.new_title") : t("editor.edit_title")}</DialogTitle>
          <DialogDescription>{typeHint}</DialogDescription>
        </DialogHeader>

        <div className="flex min-w-0 flex-col gap-4 py-2">
          <Field label={t("editor.name")}>
            <div className="flex flex-wrap items-center gap-3">
              <Input
                aria-label={t("editor.name")}
                value={form.name}
                placeholder={t("editor.name_placeholder")}
                onChange={(e) => patch({ name: e.target.value })}
                className="max-w-xs"
              />
              <label className="flex items-center gap-2 text-sm">
                <Switch checked={form.enabled} onCheckedChange={(v) => patch({ enabled: v })} />
                {t("editor.enabled")}
              </label>
            </div>
          </Field>

          <Field label={t("editor.type")}>
            <Select value={form.type} onValueChange={(v) => patch({ type: v as QuotaSourceType })}>
              <SelectTrigger aria-label={t("editor.type")} className="w-52 max-w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="builtin">{t("type.builtin")}</SelectItem>
                <SelectItem value="http">{t("type.http")}</SelectItem>
                <SelectItem value="script">{t("type.script")}</SelectItem>
              </SelectContent>
            </Select>
          </Field>

          {input("id", t("editor.id"), t("editor.id_placeholder"), t("editor.id_hint"))}

          {form.type === "builtin" && (
            <>
              <Field label={t("editor.builtin")} hint={curBuiltin?.doc}>
                <Select
                  value={form.builtin ?? ""}
                  onValueChange={(v) => patch({ builtin: v })}
                >
                  <SelectTrigger aria-label={t("editor.builtin")} className="w-72 max-w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {builtins.map((b) => (
                      <SelectItem key={b.id} value={b.id}>
                        {b.label}
                        {!b.verified && ` · ${t("editor.builtin_unverified")}`}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </Field>
              {input("baseUrl", t("editor.base_url"), curBuiltin?.defaultBaseUrl)}
              {input("path", t("editor.path"), curBuiltin?.defaultPath ?? "/v1/usage", t("editor.path_hint"))}
              {input("apiKey", t("editor.api_key"), t("editor.api_key_placeholder"))}
              {envKeys.length > 0 && multiline(
                "env",
                4,
                t("editor.env_hint_builtin"),
                envKeys.map((key) => key + "=").join("\n")
              )}
            </>
          )}

          {form.type === "http" && (
            <>
              {input("url", t("editor.url"), t("editor.url_placeholder"))}
              <Field label={t("editor.auth")}>
                <div className="flex flex-wrap items-center gap-2">
                  <Select
                    value={auth?.type ?? "none"}
                    onValueChange={(v) => patch({ auth: v === "none" ? undefined : { type: v } })}
                  >
                    <SelectTrigger aria-label={t("editor.auth")} className="w-36">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="none">{t("editor.auth_none")}</SelectItem>
                      <SelectItem value="bearer">Bearer</SelectItem>
                      <SelectItem value="header">Header</SelectItem>
                      <SelectItem value="basic">Basic</SelectItem>
                    </SelectContent>
                  </Select>
                  {auth && auth.type !== "none" && (
                    <>
                      <Input
                        key={authField}
                        aria-label={authField === "user"
                          ? t("editor.auth_user_placeholder")
                          : t("editor.auth") + " · " + t("editor.headers")}
                        className="max-w-44"
                        value={auth[authField] ?? ""}
                        placeholder={authField === "user"
                          ? t("editor.auth_user_placeholder")
                          : t("editor.auth_header_placeholder")}
                        onChange={(e) => patch({ auth: { ...auth, [authField]: e.target.value } })}
                      />
                      <Input
                        aria-label={t("editor.auth_secret_placeholder")}
                        type="password"
                        className="max-w-56"
                        value={form.apiKey ?? ""}
                        placeholder={t("editor.auth_secret_placeholder")}
                        onChange={(e) => patch({ apiKey: e.target.value })}
                      />
                    </>
                  )}
                </div>
              </Field>
              {multiline("body", 3)}
            </>
          )}

          {form.type === "script" && (
            <>
              <Field label={t("editor.script_source")} hint={t("editor.script_hint")}>
                <div className="flex flex-col gap-2">
                  <Textarea
                    aria-label={t("editor.script_source")}
                    rows={14}
                    spellCheck={false}
                    className="reading text-xs"
                    value={form.scriptSource ?? ""}
                    onChange={(e) => patch({ scriptSource: e.target.value })}
                  />
                  <Button
                    variant="ghost"
                    size="sm"
                    className="self-start px-0 text-xs"
                    onClick={() => patch({ scriptSource: SCRIPT_SAMPLE })}
                  >
                    {t("editor.script_sample")}
                  </Button>
                </div>
              </Field>
              {multiline("env", 4, t("editor.env_hint"))}
              <label className="flex items-start gap-2 text-sm">
                <Switch
                  aria-label={t("editor.allow_fetch")}
                  checked={!!form.allowFetch}
                  onCheckedChange={(v) => patch({ allowFetch: v })}
                />
                <span>
                  {t("editor.allow_fetch")}
                  <span className="block text-[11px] text-muted-foreground">
                    {t("editor.allow_fetch_hint")}
                  </span>
                </span>
              </label>
            </>
          )}

          {form.type !== "script" && (
            <Collapsible open={advanced} onOpenChange={setAdvanced}>
              <CollapsibleTrigger asChild>
                <Button variant="ghost" size="sm" className="justify-start px-0 text-xs">
                  {advanced ? t("editor.advanced_hide") : t("editor.advanced_show")}
                </Button>
              </CollapsibleTrigger>
              <CollapsibleContent className="flex flex-col gap-4 pt-3">
                <Field label={t("editor.method")}>
                  <Select value={form.method || "GET"} onValueChange={(v) => patch({ method: v })}>
                    <SelectTrigger aria-label={t("editor.method")} className="w-28">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="GET">GET</SelectItem>
                      <SelectItem value="POST">POST</SelectItem>
                    </SelectContent>
                  </Select>
                </Field>
                <Field label={t("editor.query")} hint={t("editor.query_hint")}>
                  <Input
                    aria-label={t("editor.query")}
                    value={texts.query}
                    placeholder={t("editor.query_placeholder")}
                    onChange={(e) => setTexts({ ...texts, query: e.target.value })}
                  />
                </Field>
                {multiline("headers", 3, t("editor.headers_hint"))}
                {input("itemsPath", t("editor.items_path"), t("editor.items_path_placeholder"))}
                {multiline("map", 5, t("editor.map_hint"))}
                {form.type === "http" && multiline("constants", 2)}
              </CollapsibleContent>
            </Collapsible>
          )}

          <div className="flex flex-wrap gap-4">
            <QuotaNumberField
              label={t("editor.timeout")}
              hint={t("editor.timeout_hint")}
              min={0}
              className="w-24"
              value={form.timeout ?? 0}
              onChange={(timeout) => patch({ timeout: timeout || 0 })}
            />
            <QuotaNumberField
              label={t("editor.warning_at")}
              hint={t("editor.warning_at_hint")}
              min={0}
              max={100}
              className="w-24"
              value={form.warningAt ?? 0}
              onChange={(warningAt) => patch({ warningAt: warningAt || 0 })}
            />
          </div>

          {input("note", t("editor.note"), t("editor.note_placeholder"))}

          {test && <TestPanel result={test} />}
        </div>

        <DialogFooter className="gap-2 sm:justify-end">
          {!isNew && (
            <Button
              variant="destructive"
              className="sm:mr-auto"
              disabled={!!writing}
              onClick={() => write("delete")}
            >
              {removing && <Loader2 className="size-3.5 animate-spin" />}
              {t("common:actions.delete")}
            </Button>
          )}
          <Button variant="outline" disabled={testing || saving} onClick={() => void doTest()}>
            {testing && <Loader2 className="size-3.5 animate-spin" />}
            {testing ? t("test.running") : t("test.run")}
          </Button>
          <Button variant="ghost" onClick={() => onOpenChange(false)}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={!!writing} onClick={() => write("save")}>
            {saving && <Loader2 className="size-3.5 animate-spin" />}
            {saving ? t("common:actions.saving") : t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function TestPanel({ result }: { result: QuotaTestResult }) {
  const { t } = useTranslation(["quota", "common"])
  const [rawOpen, setRawOpen] = useState(false)
  const items = itemsOf(result)

  return (
    <div className="flex flex-col gap-2 rounded-md border border-border bg-muted/30 p-3">
      <div className="flex flex-wrap items-center gap-2">
        <span
          className={
            result.ok
              ? "rounded-sm bg-status-good/10 px-1.5 py-0.5 text-xs font-medium text-status-good-ink"
              : "rounded-sm bg-status-critical/10 px-1.5 py-0.5 text-xs font-medium text-status-critical-ink"
          }
        >
          {result.ok ? t("test.ok") : t("test.fail")}
        </span>
        <span className="reading text-xs text-muted-foreground">
          {t("test.meta", {
            ms: result.durationMs,
            count: items.length,
            defaultValue: "{{ms}}ms",
          })}
        </span>
      </div>

      {result.error && (
        <pre className="reading max-h-40 overflow-auto text-xs break-all whitespace-pre-wrap text-status-critical-ink">
          {result.error}
        </pre>
      )}

      {result.warning && (
        <p className="text-xs text-status-warning-ink">{result.warning}</p>
      )}

      {items.length ? (
        <div className="flex flex-col gap-1">
          {items.map((it) => (
            <div key={it.id} className="flex items-center gap-2 text-xs">
              <span className="min-w-0 flex-1 truncate">{it.label}</span>
              <span className="reading shrink-0">
                {it.text || renderItemText(it)}
              </span>
              {it.percent !== null && unitKindOf(it.unit) !== "unknown" && (
                <span className="reading w-14 shrink-0 text-right text-muted-foreground">
                  {round1(it.percent)}%
                </span>
              )}
            </div>
          ))}
        </div>
      ) : (
        result.ok && <p className="text-xs text-muted-foreground">{t("test.no_items")}</p>
      )}

      {(result.rawValue !== undefined || result.error) && (
        <Collapsible open={rawOpen} onOpenChange={setRawOpen}>
          <CollapsibleTrigger asChild>
            <Button variant="ghost" size="sm" className="justify-start px-0 text-xs">
              {t("test.raw")}
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent className="pt-2">
            {result.rawValue !== undefined && (
              <div className="max-h-56 overflow-auto rounded-sm border border-border bg-background p-2">
                <JsonTree data={result.rawValue} />
              </div>
            )}
          </CollapsibleContent>
        </Collapsible>
      )}
    </div>
  )
}
