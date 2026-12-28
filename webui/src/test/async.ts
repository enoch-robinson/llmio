import { act } from "@testing-library/react"
import { vi } from "vitest"

export function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: Error) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

type RequestMock<T> = { mockReturnValueOnce(value: Promise<T>): unknown }

export function deferNext<T>(request: RequestMock<T>) {
  const pending = deferred<T>()
  request.mockReturnValueOnce(pending.promise)
  return pending
}

export function deferNextInAct<T>(request: RequestMock<T>) {
  const { resolve, reject } = deferNext(request)
  return {
    resolve: (value: T) => act(async () => resolve(value)),
    reject: (error: Error) => act(async () => reject(error)),
  }
}

export async function advanceTime(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
}

export async function runDebounced<T>(ms: number, action: () => T | Promise<T>) {
  vi.useFakeTimers()
  try {
    const result = await action()
    await advanceTime(ms)
    return result
  } finally {
    vi.useRealTimers()
  }
}
