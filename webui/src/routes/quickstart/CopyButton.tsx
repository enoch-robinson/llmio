import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { Check, Copy } from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { copyToClipboard } from "@/lib/utils"

type CopyButtonProps = {
  text?: string
  label: string
  iconOnly?: boolean
  onResult?: (success: boolean) => void
}

export function CopyButton({ text, label, iconOnly, onResult }: CopyButtonProps) {
  const { t } = useTranslation("quickstart")
  const [copied, setCopied] = useState<{ text: string }>()
  const attempt = useRef(0)
  if (copied && copied.text !== text) setCopied(undefined)

  useEffect(() => () => { attempt.current++ }, [text])
  useEffect(() => {
    if (!copied) return
    const timer = setTimeout(() => setCopied(undefined), 2000)
    return () => clearTimeout(timer)
  }, [copied])

  async function handleCopy() {
    if (!text) return
    const current = ++attempt.current
    let success = true
    try {
      await copyToClipboard(text)
    } catch {
      success = false
    }
    if (current !== attempt.current) return
    setCopied(success ? { text } : undefined)
    if (!success) toast.error(t("toast.copy_failed"))
    onResult?.(success)
  }

  const feedback = copied ? t("toast.copy_success") : label
  return (
    <Button
      type="button"
      variant={iconOnly ? "ghost" : "outline"}
      size={iconOnly ? "icon-sm" : "default"}
      disabled={!text}
      title={iconOnly ? feedback : undefined}
      onClick={handleCopy}
    >
      {copied ? <Check aria-hidden /> : <Copy aria-hidden />}
      <span aria-live="polite" className={iconOnly ? "sr-only" : undefined}>{feedback}</span>
    </Button>
  )
}
