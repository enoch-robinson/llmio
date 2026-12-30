import { Panel } from "@/components/panel"
import { usePrivacyCoverage } from "@/lib/use-privacy-coverage"
import { usePrivacyManagement } from "@/lib/use-privacy-status"
import { ActionButton, RowActions } from "@/components/row-actions"
import { PrivacyButton } from "@/components/privacy-button"
import { Copy } from "lucide-react"
import { useTranslation } from "react-i18next"

import { Button } from "@/components/ui/button"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import type { DragEvent, KeyboardEvent } from "react"
import type { Model, ModelSummary } from "@/lib/api"
import { MobileInfoItem } from "@/components/mobile-info-item"
import type { ModelOrder } from "@/routes/model-providers/use-model-order"

const renderStrategy = (strategy?: string) => (strategy === "rotor" ? "Rotor" : "Lottery")

/**
 * 顺序一变，React 就按 key 把这些行在 DOM 里挪位置，而挪动节点在部分浏览器里
 * 会把焦点丢掉。按模型 ID 把焦点找回来——键盘操作得能连着按，
 * 不能每移一位就要重新 Tab 进来一次。
 */
function restoreFocus(row: HTMLElement, modelId: number) {
  requestAnimationFrame(() => {
    row
      .closest("[data-model-rows]")
      ?.querySelector<HTMLElement>(`[data-model-id="${modelId}"]`)
      ?.focus()
  })
}

type Props = {
  /** 已筛选、已排序的模型；筛选在页面里做完，这里只管画 */
  models: ModelSummary[]
  /** 空态文案由页面给：筛空与本来就没有是两种说法 */
  emptyText: string
  order: ModelOrder
  onSelect: (modelId: number) => void
  /** 快速复制模型名；复制反馈（toast）由页面统一处理，组件只管触发 */
  onCopyModelName: (name: string) => void
  onEdit: (model: Model) => void
  onAddAssociation: (modelId: number) => void
  onDelete: (modelId: number) => void
}

export function ModelList({
  models,
  emptyText,
  order,
  onSelect,
  onCopyModelName,
  onEdit,
  onAddAssociation,
  onDelete,
}: Props) {
  const { t } = useTranslation(["models", "common", "privacy"])

  const ordering = (id: number) => ({
    "data-model-id": id,
    tabIndex: 0,
    "aria-keyshortcuts": "Alt+ArrowUp Alt+ArrowDown",
    draggable: order.dragEnabled,
    onDragStart: (event: DragEvent<HTMLElement>) => order.onDragStart(event, id),
    onDragOver: (event: DragEvent<HTMLElement>) => order.onDragOver(event, id),
    onDrop: order.onDrop,
    onDragEnd: order.onDragEnd,
    onKeyDown: (event: KeyboardEvent<HTMLElement>) => {
      if (order.onKeyDown(event, id)) restoreFocus(event.currentTarget, id)
    },
  })

  const showPrivacy = usePrivacyManagement()
  const coverage = usePrivacyCoverage('models', models)
  const renderPrivacy = (model: Model) => (
    <PrivacyButton summary={coverage(model.ID)} target={{ kind: 'models', id: model.ID, name: model.Name }} />
  )

  const renderActions = (model: Model) => (
    <RowActions align="center">
      <ActionButton action="edit" label={t("model_form.edit_title")} onClick={() => onEdit(model)} />
      <ActionButton action="associate" label={t("actions.add_association")} onClick={() => onAddAssociation(model.ID)} />
      <ActionButton action="list" label={t("model_table.associations")} onClick={() => onSelect(model.ID)} />
      <ActionButton action="delete" label={t("actions.delete_model")} onClick={() => onDelete(model.ID)} />
    </RowActions>
  )

  return (
    <Panel
      title={t("list_title")}
      note={t("visible_count", { total: models.length })}
      className="min-h-0 flex-1"
      bodyClassName="min-h-0 flex-1 p-0"
    >
      {/* 排序结果的播报：读屏软件念这一句，视觉上不占位置 */}
      <div aria-live="polite" aria-atomic="true" className="sr-only">{order.announcement}</div>
      {models.length === 0 ? (
        <div className="flex h-full items-center justify-center text-muted-foreground">
          {emptyText}
        </div>
      ) : (
        <div className="h-full flex flex-col">
          <div className="hidden sm:block flex-1 overflow-y-auto" data-model-rows>
            <div className="w-full">
              <Table className="min-w-[1100px] panel-table">
                <TableHeader className="z-10 sticky top-0 bg-secondary/80 text-secondary-foreground">
                  <TableRow>
                    <TableHead>{t("model_table.id")}</TableHead>
                    <TableHead>{t("model_table.name")}</TableHead>
                    <TableHead>{t("model_table.remark")}</TableHead>
                    <TableHead className="text-center">{t("model_table.associations")}</TableHead>
                    <TableHead className="text-center">{t("model_table.max_retry")}</TableHead>
                    <TableHead className="text-center">{t("model_table.timeout")}</TableHead>
                    <TableHead className="text-center">{t("model_table.strategy")}</TableHead>
                    {showPrivacy && <TableHead>{t('privacy:title')}</TableHead>}
                    <TableHead className="text-center">{t("model_table.actions")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {models.map((model) => (
                    <TableRow
                      key={model.ID}
                      {...ordering(model.ID)}
                      className={`group cursor-pointer transition-colors ${
                        order.draggingModelId === model.ID ? "opacity-60 ring-1 ring-primary/60" : ""
                      } ${
                        order.dragOverModelId === model.ID && order.draggingModelId !== model.ID ? "bg-accent/40" : ""
                      }`}
                      onClick={() => {
                        if (order.suppressClick) return;
                        onSelect(model.ID);
                      }}
                    >
                      <TableCell className="font-mono text-xs text-muted-foreground">{model.ID}</TableCell>
                      <TableCell className="font-medium max-w-[320px]">
                        <div className="flex items-center gap-1">
                          <span className="truncate min-w-0" title={model.Name}>{model.Name}</span>
                          <Button
                            variant="ghost"
                            size="icon"
                            className="h-6 w-6 shrink-0 opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100"
                            onClick={(event) => {
                              event.stopPropagation();
                              onCopyModelName(model.Name);
                            }}
                            title={t("actions.copy_model_name")}
                            aria-label={t("actions.copy_model_name")}
                          >
                            <Copy className="h-3.5 w-3.5" />
                          </Button>
                        </div>
                      </TableCell>
                      <TableCell className="max-w-[240px] truncate text-sm" title={model.Remark || "-"}>
                        {model.Remark || "-"}
                      </TableCell>
                      <TableCell className="text-sm text-center">{String(model.association_count)}</TableCell>
                      <TableCell className="text-center">{model.MaxRetry}</TableCell>
                      <TableCell className="text-center">{model.TimeOut}</TableCell>
                      <TableCell className="text-sm text-muted-foreground text-center">{renderStrategy(model.Strategy)}</TableCell>
                      {showPrivacy && <TableCell>{renderPrivacy(model)}</TableCell>}
                      <TableCell>
                        {renderActions(model)}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          </div>
          <div className="sm:hidden flex-1 min-h-0 overflow-y-auto panel-rows divide-y divide-border" data-model-rows>
            {models.map((model) => (
              <div
                key={model.ID}
                {...ordering(model.ID)}
                className={`py-3 space-y-3 transition-colors ${
                  order.draggingModelId === model.ID ? "opacity-60" : ""
                } ${
                  order.dragOverModelId === model.ID && order.draggingModelId !== model.ID ? "bg-accent/20 rounded-md" : ""
                }`}
              >
                <div className="flex items-start justify-between gap-1.5">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-(--space-micro)">
                      <h3 className="font-semibold text-sm truncate min-w-0">{model.Name}</h3>
                      <Button
                        variant="ghost"
                        size="icon"
                        className="h-6 w-6 shrink-0"
                        onClick={() => onCopyModelName(model.Name)}
                        title={t("actions.copy_model_name")}
                        aria-label={t("actions.copy_model_name")}
                      >
                        <Copy className="h-3.5 w-3.5" />
                      </Button>
                    </div>
                    <p className="text-[11px] text-muted-foreground">{t("model_table.model_id", { id: model.ID })}</p>
                  </div>
                  {renderActions(model)}
                </div>
                {showPrivacy && renderPrivacy(model)}
                <div className="text-xs space-y-1">
                  <p className="text-[11px] text-muted-foreground uppercase tracking-wide">{t("mobile.remark")}</p>
                  <p className="break-words">{model.Remark || "-"}</p>
                </div>
                <div className="grid grid-cols-2 gap-3 text-xs">
                  <MobileInfoItem label={t("mobile.max_retry")} value={model.MaxRetry} />
                  <MobileInfoItem label={t("mobile.timeout")} value={t("mobile.timeout_unit", { value: model.TimeOut })} />
                  <MobileInfoItem label={t("mobile.strategy")} value={renderStrategy(model.Strategy)} />
                  <MobileInfoItem label={t("mobile.associations")} value={String(model.association_count)} />
                </div>
              </div>
            ))}
          </div>
        </div>
      )}
    </Panel>
  )
}
