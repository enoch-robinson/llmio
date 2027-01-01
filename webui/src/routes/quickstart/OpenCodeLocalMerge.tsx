import { useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { Button } from "@/components/ui/button"
import { Download } from "lucide-react"
import { toast } from "sonner"
import { Input } from "@/components/ui/input"
import type { OpenCodeProvider } from "@/lib/opencode-config"
import { maxConfigBytes, mergeOpenCodeProviders, OpenCodeMergeConflict } from "@/lib/opencode-merge"

type Props = {
  providers: Record<string, OpenCodeProvider>
  onEditID: () => void
}

export function DownloadConfig({ text, template, onMerge }: { text?: string; template?: boolean; onMerge?: () => void }) {
  const { t } = useTranslation("quickstart")
  function download() {
    if (!text) return
    try {
      const link = document.createElement("a")
      link.download = onMerge ? "opencode.merged.jsonc" : "opencode.json"
      link.href = URL.createObjectURL(new Blob([text], { type: "application/json" }))
      setTimeout(URL.revokeObjectURL, 1000, link.href)
      link.click()
      onMerge?.()
    } catch {
      toast.error(t("opencode.download_failed"))
    }
  }
  return (
    <Button type="button" disabled={!text} onClick={download} className="h-auto min-h-9 w-full whitespace-normal sm:w-auto">
      <Download aria-hidden />
      {onMerge ? t("opencode.merge_download") : template ? t("opencode.download_template") : t("opencode.download")}
    </Button>
  )
}

export function OpenCodeLocalMerge({ providers, onEditID }: Props) {
  const { t } = useTranslation("quickstart")
  const input = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<OpenCodeMergeConflict | "size" | "invalid">()
  const [merged, setMerged] = useState<string>()

  async function prepare(file: File) {
    setMerged(undefined)
    setError(undefined)
    if (file.size > maxConfigBytes) {
      setError("size")
      return
    }
    setBusy(true)
    try {
      const source = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(await file.arrayBuffer())
      const result = mergeOpenCodeProviders(source, providers)
      setMerged(result)
    } catch (err) {
      setError(err instanceof OpenCodeMergeConflict ? err : "invalid")
      if (input.current) input.current.value = ""
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="space-y-2 text-sm" aria-busy={busy}>
      <p id="merge-hint" className="text-xs text-muted-foreground">{t("opencode.merge_hint")}</p>
      <Input
        ref={input} type="file" accept=".json,.jsonc" aria-label={t("opencode.merge_label")} disabled={busy}
        aria-invalid={!!error} aria-describedby={error ? "merge-error" : "merge-hint"}
        onChange={e => {
          const file = e.target.files?.[0]
          if (file) void prepare(file)
          else {
            setMerged(undefined)
            setError(undefined)
          }
        }}
      />
      {error && (
        <p id="merge-error" role="alert" className="text-destructive">
          {error instanceof OpenCodeMergeConflict
            ? error.message === "conflict"
              ? t("opencode.merge_conflict", { id: error.value })
              : t("opencode.merge_environment", { env: error.value })
            : t(`opencode.merge_${error}`)}
        </p>
      )}
      {error instanceof OpenCodeMergeConflict && (
        <Button type="button" variant="outline" size="sm" onClick={onEditID}>{t("opencode.edit_id")}</Button>
      )}
      {merged && (
        <div className="space-y-2">
          <p role="status">{t("opencode.merge_diff", { id: Object.keys(providers).join(", providers.") })}</p>
          <DownloadConfig text={merged} onMerge={() => {
            setMerged(undefined)
            if (input.current) input.current.value = ""
          }} />
        </div>
      )}
    </div>
  )
}
