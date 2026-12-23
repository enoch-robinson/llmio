import { useState } from "react"
import { useTranslation } from "react-i18next"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { ChevronRight } from "lucide-react"
import { Input } from "@/components/ui/input"
import type { buildOpenCodeProvider } from "@/lib/opencode-config"
import { maxConfigBytes, mergeOpenCodeProvider } from "@/lib/opencode-merge"

type Props = {
  id: string
  provider: ReturnType<typeof buildOpenCodeProvider>["provider"]
}

export function OpenCodeLocalMerge({ id, provider }: Props) {
  const { t } = useTranslation("auth-keys")
  return (
    <Collapsible>
      <CollapsibleTrigger className="group flex items-center gap-1 text-sm font-medium">
        <ChevronRight aria-hidden className="size-4 group-data-[state=open]:rotate-90" />
        {t("opencode.merge_label")}
      </CollapsibleTrigger>
      <CollapsibleContent>
        <MergeFile id={id} provider={provider} />
      </CollapsibleContent>
    </Collapsible>
  )
}

function MergeFile({ id, provider }: Props) {
  const { t } = useTranslation("auth-keys")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const [merged, setMerged] = useState<Blob>()

  async function prepare(file: File) {
    setMerged(undefined)
    setError("")
    if (file.size > maxConfigBytes) {
      setError(t("opencode.merge_size"))
      return
    }
    setBusy(true)
    try {
      const source = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(await file.arrayBuffer())
      const result = mergeOpenCodeProvider(source, id, provider)
      setMerged(new Blob([result], { type: "application/json" }))
    } catch (err) {
      const code = err instanceof Error ? err.message : ""
      if (code === "conflict") setError(t("opencode.merge_conflict", { id }))
      else if (code === "environment") setError(t("opencode.merge_environment", { env: provider.env[0] }))
      else setError(t("opencode.merge_invalid"))
    } finally {
      setBusy(false)
    }
  }

  function download(file: Blob) {
    const link = document.createElement("a")
    link.download = "opencode.merged.jsonc"
    link.href = URL.createObjectURL(file)
    link.click()
    setTimeout(URL.revokeObjectURL, 1000, link.href)
    setMerged(undefined)
  }

  return (
    <div className="mt-2 space-y-2 text-sm">
      <p className="text-xs text-muted-foreground">{t("opencode.merge_hint")}</p>
      <Input
        type="file" accept=".json,.jsonc" aria-label={t("opencode.merge_label")} disabled={busy}
        onChange={e => {
          const file = e.target.files?.[0]
          e.target.value = ""
          if (file) void prepare(file)
        }}
      />
      {error && <p role="alert" className="text-destructive">{error}</p>}
      {merged && (
        <div className="space-y-2">
          <p role="status">{t("opencode.merge_diff", { id })}</p>
          <Button type="button" variant="outline" onClick={() => download(merged)}>
            {t("opencode.merge_download")}
          </Button>
        </div>
      )}
    </div>
  )
}
