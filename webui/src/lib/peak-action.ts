import { useCallback, useState } from "react"

type ActionState<T> =
  | { pending: boolean; data?: T; error?: never }
  | { pending: false; data?: never; error: string }

export function usePeakAction<T = void>() {
  const [state, setState] = useState<ActionState<T>>({ pending: false })

  const clear = useCallback((cancelPending = false) => {
    setState(current => current.pending && !cancelPending ? current : { pending: false })
  }, [])

  async function run(request: () => Promise<T>) {
    const attempt = { pending: true, data: state.data }
    setState(attempt)
    let result: ActionState<T>
    try {
      result = { pending: false, data: await request() }
    } catch (err) {
      result = { pending: false, error: err instanceof Error ? err.message : String(err) }
    }
    setState(current => current === attempt ? result : current)
  }

  return { ...state, clear, run }
}
