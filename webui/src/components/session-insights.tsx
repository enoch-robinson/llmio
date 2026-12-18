import { useCallback, useMemo, useState } from "react"
import { useTranslation } from "react-i18next"
import { toast } from "sonner"
import { Copy, Layers } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import type { ChatLog } from "@/lib/api"
import { formatFull } from "@/lib/format"
import {
  buildSessionInsights,
  renderSessionSummaryMarkdown,
  sessionCostText,
  sessionGrowthText,
  type SessionGroupSummary,
  type SessionInsightsTranslate,
} from "@/lib/session-insights"
import { copyToClipboard } from "@/lib/utils"

const EMPTY_GROUPS: SessionGroupSummary[] = []

/**
 * 会话洞察入口：紧凑按钮 + 可滚动 Dialog。
 * 仅消费传入的当前页日志，不读 IO、不发请求；界面用最新日志编号定位分组，
 * 不展示原始 SessionID / AuthKeyID / key 名称。
 */
export function SessionInsights({ logs }: { logs: ChatLog[] }) {
  const { t } = useTranslation("logs")
  const translate = useCallback<SessionInsightsTranslate>(
    (key, options) =>
      options ? String(t(key as never, options as never)) : String(t(key as never)),
    [t]
  )
  const [open, setOpen] = useState(false)
  const groups = useMemo(
    () => (open ? buildSessionInsights(logs).groups : EMPTY_GROUPS),
    [open, logs]
  )

  const copy = async (group: SessionGroupSummary) => {
    try {
      await copyToClipboard(renderSessionSummaryMarkdown(group, translate))
      toast.success(translate("sessionInsights.copied"))
    } catch {
      toast.error(translate("sessionInsights.copyFailed"))
    }
  }

  return (
    <>
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="h-8 gap-1 px-2 text-xs"
        aria-haspopup="dialog"
        onClick={() => setOpen(true)}
      >
        <Layers className="size-3.5" aria-hidden="true" />
        {translate("sessionInsights.open")}
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl" data-session-insights>
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2 text-base">
              <Layers className="size-4 text-muted-foreground" aria-hidden="true" />
              {translate("sessionInsights.title")}
            </DialogTitle>
            <DialogDescription>{translate("sessionInsights.description")}</DialogDescription>
          </DialogHeader>

          {groups.length === 0 ? (
            <p className="py-8 text-center text-sm text-muted-foreground">
              {translate("sessionInsights.empty")}
            </p>
          ) : (
            <div className="grid min-w-0 gap-3">
              <p className="text-xs text-muted-foreground">
                {translate("sessionInsights.sampleNote")}
              </p>
              {groups.map((group) => (
                <section
                  key={group.alias}
                  className="min-w-0 space-y-2 rounded-md border border-border p-3"
                  aria-label={group.alias}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                      <Badge variant="secondary" className="reading text-[10px]">
                        {group.alias}
                      </Badge>
                      <span className="reading text-sm font-medium">
                        {translate("sessionInsights.latestLog", { id: group.latestLogId })}
                      </span>
                    </div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-7 gap-1 px-2 text-xs"
                      onClick={() => void copy(group)}
                    >
                      <Copy className="size-3.5" aria-hidden="true" />
                      {translate("sessionInsights.copy")}
                    </Button>
                  </div>

                  <dl className="grid grid-cols-2 gap-x-3 gap-y-2 text-xs sm:grid-cols-4">
                    <GroupField label={translate("sessionInsights.range")}>
                      {group.firstAt === null || group.lastAt === null
                        ? translate("sessionInsights.unknown")
                        : `${formatFull(group.firstAt)} – ${formatFull(group.lastAt)}`}
                    </GroupField>
                    <GroupField label={translate("sessionInsights.attempts")}>
                      {group.attempts}
                    </GroupField>
                    <GroupField label={translate("sessionInsights.requests")}>
                      {group.requests}
                    </GroupField>
                    <GroupField label={translate("sessionInsights.failedAttempts")}>
                      {group.failedAttempts}
                    </GroupField>
                    <GroupField label={translate("sessionInsights.retries")}>
                      {group.retries}
                    </GroupField>
                    <GroupField label={translate("sessionInsights.successTokens")}>
                      {translate("sessionInsights.tokensValue", {
                        input: group.successTokens.input,
                        output: group.successTokens.output,
                        cached: group.successTokens.cached,
                      })}
                    </GroupField>
                    <GroupField label={translate("sessionInsights.cost")}>
                      {sessionCostText(group, translate)}
                    </GroupField>
                    <GroupField label={translate("sessionInsights.contextGrowth")}>
                      {sessionGrowthText(group, translate)}
                    </GroupField>
                  </dl>
                </section>
              ))}
            </div>
          )}
        </DialogContent>
      </Dialog>
    </>
  )
}

function GroupField({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="min-w-0">
      <dt className="truncate text-[11px] text-muted-foreground">{label}</dt>
      <dd className="reading break-words font-medium">{children}</dd>
    </div>
  )
}
