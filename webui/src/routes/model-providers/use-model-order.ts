import { useMemo, useState, type DragEvent, type KeyboardEvent } from "react"
import { useTranslation } from "react-i18next"
import { toast } from "sonner"

import { updateModelOrder, type ModelSummary } from "@/lib/api"

type Move = { id: number; index: number }
type OrderState =
  | ({ phase: "dragging"; over?: number; pointerY?: number } & Move)
  | ({ phase: "saving" } & Move)

export type ModelOrder = ReturnType<typeof useModelOrder>

export function sortModelsByOrder(models: ModelSummary[]) {
  return [...models].sort((a, b) => (b.DisplayOrder ?? 0) - (a.DisplayOrder ?? 0) || b.ID - a.ID)
}

function preview(models: ModelSummary[], move?: Move) {
  if (!move) return models
  const from = models.findIndex(model => model.ID === move.id)
  if (from < 0 || from === move.index) return models
  const next = [...models]
  const [item] = next.splice(from, 1)
  next.splice(move.index, 0, item)
  return next
}

export function useModelOrder(
  models: ModelSummary[],
  { filtering, onOrderSaved }: { filtering: boolean; onOrderSaved: (ids: number[]) => void }
) {
  const { t } = useTranslation(["models", "common"])
  const [move, setMove] = useState<OrderState>()
  const [suppressClick, setSuppressClick] = useState(false)
  const [announcement, setAnnouncement] = useState("")
  const saved = useMemo(() => sortModelsByOrder(models), [models])
  const orderedModels = preview(saved, move)
  const drag = move?.phase === "dragging" ? move : undefined

  async function persist(next: Move) {
    const ordered = preview(saved, next)
    if (filtering || ordered === saved) {
      setMove(undefined)
      return
    }
    setMove({ ...next, phase: "saving" })
    const ids = ordered.map(model => model.ID)
    try {
      await updateModelOrder(ids)
      onOrderSaved(ids)
      toast.success(t("toast.order_saved"))
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      toast.error(t("toast.order_save_failed", { message }))
    } finally {
      setMove(undefined)
    }
  }

  function onDragStart(event: DragEvent<HTMLElement>, id: number) {
    if (move || filtering) return event.preventDefault()
    setMove({ phase: "dragging", id, index: saved.findIndex(model => model.ID === id) })
    setSuppressClick(true)
    event.dataTransfer.effectAllowed = "move"
    event.dataTransfer.setData("text/plain", String(id))
  }

  function onDragOver(event: DragEvent<HTMLElement>, id: number) {
    if (!drag || filtering) return
    event.preventDefault()
    if (drag.id === id || (drag.over === id && drag.pointerY === event.clientY)) return
    const index = orderedModels.findIndex(model => model.ID === id)
    if (index !== -1) setMove({ ...drag, index, over: id, pointerY: event.clientY })
  }

  function onDrop(event: DragEvent<HTMLElement>) {
    event.preventDefault()
    if (drag) void persist(drag)
  }

  function onDragEnd() {
    setMove(current => current?.phase === "dragging" ? undefined : current)
    setTimeout(() => setSuppressClick(false), 0)
  }

  function onKeyDown(event: KeyboardEvent<HTMLElement>, id: number) {
    if (!event.altKey || (event.key !== "ArrowUp" && event.key !== "ArrowDown")) return false
    event.preventDefault()
    if (filtering) {
      setAnnouncement(t("order.blocked_by_filter"))
    } else if (!move) {
      const from = saved.findIndex(model => model.ID === id)
      const index = from + (event.key === "ArrowUp" ? -1 : 1)
      if (from < 0 || index < 0 || index >= saved.length) {
        setAnnouncement(t("order.at_edge"))
      } else {
        setAnnouncement(t("order.moved", { name: saved[from].Name, position: index + 1 }))
        void persist({ id, index })
      }
    }
    return true
  }

  return {
    orderedModels,
    dragEnabled: move?.phase !== "saving" && !filtering,
    draggingModelId: drag?.id,
    dragOverModelId: drag?.over,
    suppressClick: suppressClick || move?.phase === "saving",
    onDragStart,
    onDragOver,
    onDrop,
    onDragEnd,
    onKeyDown,
    announcement,
  }
}
