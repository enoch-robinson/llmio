import { useTranslation } from "react-i18next"

import { Input } from "@/components/ui/input"
import { defaultFormat, FORMAT_TOKENS, renderItemText, type QuotaItem } from "@/lib/quota"
import { cn } from "@/lib/utils"
import { QuotaViewDialog, ViewRow, type ViewProps } from "./quota-source-view"

export function QuotaItemDialog(props: ViewProps & { item: QuotaItem }) {
  const { t } = useTranslation(["quota", "common"])
  const { item } = props
  return (
    <QuotaViewDialog {...props}>
      {(label: string, format: string, setFormat: (value: string) => void) => (
        <>
          <div className="flex flex-col gap-2">
            <span className="text-xs font-medium text-muted-foreground">{t("item.format")}</span>
            <Input
              aria-label={t("item.format")}
              className="reading"
              value={format}
              placeholder={item.format || defaultFormat(item)}
              onChange={(e) => setFormat(e.target.value)}
            />
            <div className="flex flex-wrap gap-1.5">
              {[...FORMAT_TOKENS, { token: "{used:2}", key: "" }].map(({ token, key }) => (
                <button
                  key={token}
                  type="button"
                  className={cn(
                    "reading rounded-sm border border-border px-1.5 py-0.5 text-[11px] hover:bg-accent",
                    key && "focus-visible:ring-ring/50 focus-visible:ring-[3px] focus-visible:outline-none"
                  )}
                  title={key ? t(`item.token_${key}` as never, { defaultValue: token }) : undefined}
                  onClick={() => setFormat(format + token)}
                >
                  {token}
                </button>
              ))}
            </div>
            <span className="text-[11px] text-muted-foreground">{t("item.format_hint")}</span>
          </div>
          <ViewRow label={t("item.preview")}>
            <span className="reading text-sm font-semibold">
              {renderItemText({ ...item, label: label || item.label }, format) || "—"}
            </span>
          </ViewRow>
        </>
      )}
    </QuotaViewDialog>
  )
}
