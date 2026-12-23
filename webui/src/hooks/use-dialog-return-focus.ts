import { useRef } from "react"

// Controlled dialogs opened by external actions have no Radix DialogTrigger.
export function useDialogReturnFocus() {
  const opener = useRef<HTMLElement | null>(null)
  return {
    onOpenAutoFocus() {
      opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
    },
    onCloseAutoFocus(event: Event) {
      if (opener.current?.isConnected && document.activeElement === document.body) {
        event.preventDefault()
        opener.current.focus()
      }
    },
  }
}
