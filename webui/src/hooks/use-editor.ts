import { useCallback, useLayoutEffect, useRef, useState } from "react"

type Session<T> = { editing: T | null; saving: boolean }

/** 草稿由表单持有。每次打开都换一个会话，即使再次编辑同一条记录。 */
export function useEditor<T>() {
  const [session, render] = useState<Session<T> | null>(null)
  const current = useRef<Session<T> | null>(null)
  const change = useCallback((next: Session<T> | null) => {
    current.current = next
    render(next)
  }, [])
  const begin = useCallback((editing: T | null = null) => change({ editing, saving: false }), [change])
  const close = useCallback(() => change(null), [change])
  const isOpen = useCallback(() => current.current !== null, [])
  const isCurrent = () => session !== null && current.current === session
  useLayoutEffect(() => () => { current.current = null }, [])

  async function save<R>(write: () => Promise<R>, success: (value: R) => void, failure: (error: unknown) => void) {
    // 校验可能异步完成；同一轮渲染中也可能连续提交两次。
    if (!session || session.saving || current.current !== session) return
    const pending = { ...session, saving: true }
    change(pending)
    try {
      const value = await write()
      if (current.current !== pending) return
      success(value)
      if (current.current === pending) close()
    } catch (error) {
      if (current.current !== pending) return
      change(session)
      failure(error)
    }
  }

  return {
    open: session !== null, editing: session?.editing ?? null, saving: session?.saving ?? false,
    begin, close, isOpen, isCurrent, save,
  }
}
