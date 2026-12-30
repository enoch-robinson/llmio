import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"
import { useState } from "react"
import { Panel } from "@/components/panel"
import { ActionButton, RowActions } from "@/components/row-actions"
import { PrivacyButton } from "@/components/privacy-button"
import { usePrivacyCoverage } from "@/lib/use-privacy-coverage"
import { usePrivacyManagement } from "@/lib/use-privacy-status"
import { RefreshCw } from "lucide-react"
import { useTranslation } from "react-i18next"

import Loading from "@/components/loading"
import { ErrorState } from "@/components/state-views"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Spinner } from "@/components/ui/spinner"
import type { ModelWithProvider, Provider } from "@/lib/api"
import type { AssociationRow, useAssociations } from "./use-associations"
import { MobileInfoItem } from "@/components/mobile-info-item"

/**
 * 能力列的对勾/叉号。
 *
 * 两个符号本身没有可读的名字（读屏会念成"勾""叉"甚至跳过），因此带一个
 * 已翻译的 aria-label；颜色只在语义色里取，不再用 green-600/red-600 这套
 * 固定色——深色模式下那两个色号与背景的对比度不够。
 */
const Mark = ({ ok, label }: { ok: boolean; label: string }) => (
  <span
    role="img"
    aria-label={label}
    className={ok ? "text-status-good-ink" : "text-status-critical-ink"}
  >
    {ok ? "✓" : "✗"}
  </span>
)

type Props = {
  /** 已筛选、已排序的关联；筛选与排序都在页面里做完 */
  associations: AssociationRow[]
  onToggle: (item: ModelWithProvider, next: boolean) => void
  providers: Provider[]
  providerStatus: ReturnType<typeof useAssociations>["status"]
  loading: boolean
  /** 取数失败的原文：有值就先说失败，绝不说"这个模型没有关联" */
  error: string | null
  onRetry: () => void
  emptyText: string

  onEdit: (association: ModelWithProvider) => void
  onTest: (associationId: number) => void
  onDelete: (id: number) => void
}

/**
 * 某个模型下的关联列表（面板整体：加载 / 空 / 有数据）。
 *
 * 与模型列表同样是桌面表格 + 手机卡片两套并行实现，改动要成对改。
 * 改动要成对改。
 */
export function AssociationList({
  associations,
  onToggle,
  providers,
  providerStatus,
  loading,
  error,
  onRetry,
  emptyText,

  onEdit,
  onTest,
  onDelete,
}: Props) {
  const { t } = useTranslation(["models", "common", "privacy"])

  const returnFocus = useDialogReturnFocus()
  const [deleteId, setDeleteId] = useState<number | null>(null)

  const renderSwitch = (item: AssociationRow) => (
    <Switch
      checked={item.Status ?? false}
      disabled={item.statusPending}
      onCheckedChange={value => onToggle(item, value)}
      aria-label={t("association_table.toggle_status")}
    />
  )

  const capability = (ok: boolean) => (
    <Mark ok={ok} label={t(ok ? "association_table.supported" : "association_table.unsupported")} />
  )

  /**
   * 近期成败条的读数。
   *
   * 一排绿/红小格是纯颜色信息：色盲用户读不出，读屏用户更是什么都读不到
   * （条本身只挂了 hover 才出现的 title）。因此小格只作装饰，含义由旁边这行
   * 计数文字承担。
   */
  const renderRecent = (id: number) => {
    if (providerStatus.loading) return <Spinner />
    if (providerStatus.error !== undefined) return "—"
    const values = providerStatus.data?.[id]
    if (!values?.length) return <span className="text-xs text-muted-foreground">{t("association_table.no_data")}</span>
    return (
      <div className="flex w-max items-center gap-1.5 sm:flex-col sm:items-start sm:gap-1">
        <div className="flex h-4 items-end gap-0.5 sm:gap-1" aria-hidden="true">
          {values.map((ok, index) => (
            <div
              key={index}
              className={ok ? "h-4 w-1 rounded-sm bg-status-good" : "h-4 w-1 rounded-sm bg-status-critical"}
              title={t(ok ? "association_table.success" : "association_table.failed")}
            />
          ))}
        </div>
        <span className="text-[11px] text-muted-foreground tabular-nums sm:text-[10px]">
          {t("association_table.recent_summary", { success: values.filter(Boolean).length, total: values.length })}
        </span>
      </div>
    )
  }

  const deleteConfirm = (
    <AlertDialogContent {...returnFocus}>
      <AlertDialogHeader>
        <AlertDialogTitle>{t("association_table.delete_title")}</AlertDialogTitle>
        <AlertDialogDescription>{t("association_table.delete_desc")}</AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>{t("common:actions.cancel")}</AlertDialogCancel>
        <AlertDialogAction onClick={() => deleteId !== null && onDelete(deleteId)}>{t("common:actions.confirm_delete")}</AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )

  const showPrivacy = usePrivacyManagement()
  const coverage = usePrivacyCoverage('association_ids', associations)
  const renderPrivacy = (item: ModelWithProvider, provider?: Provider) => (
    <PrivacyButton summary={coverage(item.ID)}
      target={{ kind: 'association_ids', id: item.ID, name: [provider?.Name, item.ProviderModel].filter(Boolean).join(' · ') }} />
  )
  const renderActions = (item: ModelWithProvider) => (
    <RowActions>
      <ActionButton action="edit" label={t("common:actions.edit")} onClick={() => onEdit(item)} />
      <ActionButton action="test" label={t("common:actions.test")} onClick={() => onTest(item.ID)} />
      <ActionButton action="delete" label={t("common:actions.delete")} onClick={() => setDeleteId(item.ID)} />
    </RowActions>
  )

  return (
    <Panel
      title={t("association_title")}
      note={loading || error !== null ? undefined : t("visible_count", { total: associations.length })}
      className="min-h-0 flex-1"
      bodyClassName="min-h-0 flex-1 p-0"
    >
      <AlertDialog open={deleteId !== null} onOpenChange={open => !open && setDeleteId(null)}>
        {deleteConfirm}
      </AlertDialog>
      {associations.map(item => item.statusError !== undefined && (
        <p key={item.ID} role="alert" className="break-words p-3 text-sm text-destructive">
          #{item.ID} · {item.ProviderModel} · {t("toast.status_failed", { message: item.statusError })}
        </p>
      ))}
      {providerStatus.error !== undefined && (
        <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
          <span className="text-destructive">{t("load_failed_status")}</span>
          <span className="break-words">{providerStatus.error}</span>
          <Button variant="outline" size="sm" onClick={providerStatus.retry}>{t("retry")}</Button>
        </div>
      )}
      {error !== null ? (
        <div className="p-3">
          <ErrorState
            title={t("load_failed_associations")}
            message={error}
            retryLabel={t("retry")}
            onRetry={onRetry}
          />
        </div>
      ) : loading ? (
        <div className="flex h-full items-center justify-center">
          <Loading message={t("loading_associations")} />
        </div>
      ) : associations.length === 0 ? (
        <div className="flex h-full items-center justify-center text-muted-foreground text-sm text-center px-6">
          {emptyText}
        </div>
      ) : (
        <div className="h-full flex flex-col">
          <div className="hidden sm:block flex-1 overflow-y-auto">
            <div className="w-full">
              <Table className="min-w-[1100px] panel-table">
                <TableHeader className="z-10 sticky top-0 bg-secondary/80 text-secondary-foreground">
                  <TableRow>
                    <TableHead>{t("association_table.id")}</TableHead>
                    <TableHead>{t("association_table.provider_model")}</TableHead>
                    <TableHead>{t("association_table.type")}</TableHead>
                    <TableHead>{t("association_table.provider")}</TableHead>
                    <TableHead>{t("association_table.tool_call")}</TableHead>
                    <TableHead>{t("association_table.structured_output")}</TableHead>
                    <TableHead>{t("association_table.vision")}</TableHead>
                    <TableHead>{t("association_table.with_header")}</TableHead>
                    <TableHead>{t("association_table.weight")}</TableHead>
                    <TableHead>{t("association_table.enabled")}</TableHead>
                    <TableHead>
                      <div className="flex items-center gap-1">{t("association_table.status")}
                        <Button
                          onClick={providerStatus.retry}
                          variant="ghost"
                          size="icon"
                          aria-label={t("actions.refresh_status")}
                          title={t("actions.refresh_status")}
                          className="rounded-full"
                        >
                          <RefreshCw className="size-4" />
                        </Button>
                      </div>
                    </TableHead>
                    {showPrivacy && <TableHead>{t("privacy:title")}</TableHead>}
                    <TableHead>{t("association_table.actions")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {associations.map((association) => {
                    const provider = providers.find(p => p.ID === association.ProviderID);
                    const isAssociationEnabled = association.Status ?? false;
                    return (
                      <TableRow key={association.ID}>
                        <TableCell className="font-mono text-xs text-muted-foreground">{association.ID}</TableCell>
                        <TableCell className="max-w-[200px] truncate" title={association.ProviderModel}>
                          {association.ProviderModel}
                        </TableCell>
                        <TableCell>{provider?.Type ?? t("common:unknown")}</TableCell>
                        <TableCell>{provider?.Name ?? t("common:unknown")}</TableCell>
                        <TableCell>{capability(association.ToolCall)}</TableCell>
                        <TableCell>{capability(association.StructuredOutput)}</TableCell>
                        <TableCell>{capability(association.Image)}</TableCell>
                        <TableCell>{capability(association.WithHeader)}</TableCell>
                        <TableCell>{association.Weight}</TableCell>
                        <TableCell>
                          <div className="flex items-center gap-2">
                            {renderSwitch(association)}
                            <span className="text-xs text-muted-foreground">
                              {isAssociationEnabled ? t("association_table.active") : t("association_table.inactive")}
                            </span>
                          </div>
                        </TableCell>
                        <TableCell>{renderRecent(association.ID)}</TableCell>
                        {showPrivacy && <TableCell>{renderPrivacy(association, provider)}</TableCell>}
                        <TableCell>{renderActions(association)}</TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            </div>
          </div>
          <div className="sm:hidden flex-1 min-h-0 overflow-y-auto panel-rows divide-y divide-border">
            {associations.map((association) => {
              const provider = providers.find(p => p.ID === association.ProviderID);
              const isAssociationEnabled = association.Status ?? false;
              return (
                <div key={association.ID} className="py-3 space-y-3">
                  <div className="flex items-start justify-between gap-1.5">
                    <div className="min-w-0 flex-1">
                      <h3 className="font-semibold text-sm truncate">{provider?.Name ?? t("association_table.unknown_provider")}</h3>
                      <p className="text-[11px] text-muted-foreground">{t("association_table.mobile.provider_type")}: {association.ProviderModel}</p>
                    </div>
                    <span
                      className={`text-[11px] font-medium px-2 py-0.5 rounded-full ${isAssociationEnabled ? "bg-status-good/10 text-status-good-ink" : "bg-status-critical/10 text-status-critical-ink"}`}
                    >
                      {isAssociationEnabled ? t("association_table.active") : t("association_table.inactive")}
                    </span>
                  </div>
                  <div className="grid grid-cols-2 gap-3 text-xs">
                    <MobileInfoItem label={t("association_table.mobile.provider_type")} value={provider?.Type ?? t("common:unknown")} />
                    <MobileInfoItem label={t("association_table.mobile.provider_id")} value={<span className="font-mono text-xs">{provider?.ID ?? "-"}</span>} />
                    <MobileInfoItem label={t("association_table.mobile.weight")} value={association.Weight} />
                    <MobileInfoItem
                      label={t("association_table.mobile.with_header")}
                      value={capability(association.WithHeader)}
                    />
                  </div>
                  <div className="grid grid-cols-2 gap-3 text-xs">
                    <MobileInfoItem
                      label={t("association_table.mobile.tool_call")}
                      value={capability(association.ToolCall)}
                    />
                    <MobileInfoItem
                      label={t("association_table.mobile.structured_output")}
                      value={capability(association.StructuredOutput)}
                    />
                    <MobileInfoItem
                      label={t("association_table.mobile.vision")}
                      value={capability(association.Image)}
                    />
                    <MobileInfoItem
                      label={t("association_table.mobile.recent_status")}
                      value={renderRecent(association.ID)}
                    />
                  </div>
                  <div className="flex items-center justify-between rounded-md border bg-muted/30 px-3 py-2">
                    <p className="text-xs text-muted-foreground">{t("association_table.mobile.enable_status")}</p>
                    <div className="flex items-center gap-2">
                      <span className="text-sm font-medium">{isAssociationEnabled ? t("association_table.active") : t("association_table.inactive")}</span>
                      {renderSwitch(association)}
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    {showPrivacy && renderPrivacy(association, provider)}
                    {renderActions(association)}
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      )}
    </Panel>
  )
}
