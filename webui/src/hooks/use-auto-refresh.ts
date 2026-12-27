import { useEffect, useRef } from "react"

/** 隐藏时暂停，回前台立即刷新一次。调用方负责跳过仍在进行的异步请求。 */
export function useAutoRefresh(sec: number, tick: () => void): void {
  // 回调可读取最新状态，只有档位变化才重置计时。
  const tickRef = useRef(tick)
  tickRef.current = tick

  useEffect(() => {
    if (!Number.isFinite(sec) || sec <= 0) return

    let timer: number | undefined
    function schedule() {
      timer = window.setTimeout(refresh, sec * 1000)
    }
    function refresh() {
      window.clearTimeout(timer)
      if (document.hidden) return
      tickRef.current()
      schedule()
    }

    document.addEventListener("visibilitychange", refresh)
    if (!document.hidden) schedule()
    return () => {
      document.removeEventListener("visibilitychange", refresh)
      window.clearTimeout(timer)
    }
  }, [sec])
}
