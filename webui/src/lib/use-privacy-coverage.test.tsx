import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { deferNextInAct } from '@/test/async'
import { apiRequest } from './api'
import { usePrivacyCoverage, type Coverage } from './use-privacy-coverage'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))

const request = vi.mocked(apiRequest)
const coverage: Coverage = { total: 1, enforce: 1, observe: 0, conditional: 0, direct: false, shared: true }
const summary = { items: { 1: coverage, 2: coverage }, version: 4 }

beforeEach(() => {
  request.mockReset().mockResolvedValue(summary)
})

it.each(['provider_ids', 'models'] as const)(
  'refetches %s coverage after rows are added or removed',
  async scope => {
    const { rerender } = renderHook(
      ({ rows }) => usePrivacyCoverage(scope, rows),
      { initialProps: { rows: [{ ID: 1 }] } },
    )
    await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
    expect(request.mock.calls[0][0]).toBe('/privacy/coverage?scope=' + scope)

    rerender({ rows: [{ ID: 1 }, { ID: 2 }] })
    await waitFor(() => expect(request).toHaveBeenCalledTimes(2), { timeout: 500 })

    rerender({ rows: [{ ID: 2 }] })
    await waitFor(() => expect(request).toHaveBeenCalledTimes(3), { timeout: 500 })
  },
)

it.each(['provider_ids', 'models', 'auth_key_ids', 'association_ids'] as const)(
  'does not refetch %s coverage when only the rows array identity or order changes',
  async scope => {
    const rows: { ID: number; Status?: boolean; AllowAll?: boolean; Models?: string[]; Name?: string }[] =
      scope === 'association_ids'
        ? [{ ID: 1, Status: true }, { ID: 2, Status: false }]
        : scope === 'auth_key_ids'
          ? [{ ID: 1, AllowAll: true, Models: [] }, { ID: 2, AllowAll: false, Models: ['chat'] }]
          : [{ ID: 1, Name: 'chat' }, { ID: 2, Name: 'code' }]
    const { rerender } = renderHook(
      ({ rows }) => usePrivacyCoverage(scope, rows),
      { initialProps: { rows } },
    )
    await waitFor(() => expect(request).toHaveBeenCalledTimes(1))

    rerender({ rows: rows.map(row => ({ ...row })).reverse() })
    await act(async () => { await Promise.resolve() })
    expect(request).toHaveBeenCalledTimes(1)
  },
)

it('refetches only when the external refresh key changes', async () => {
  const { rerender } = renderHook(
    ({ refreshKey }) => usePrivacyCoverage('association_ids', [{ ID: 1, Status: true }], refreshKey),
    { initialProps: { refreshKey: 0 } },
  )
  await waitFor(() => expect(request).toHaveBeenCalledTimes(1))

  rerender({ refreshKey: 0 })
  await act(async () => { await Promise.resolve() })
  expect(request).toHaveBeenCalledTimes(1)

  rerender({ refreshKey: 1 })
  await waitFor(() => expect(request).toHaveBeenCalledTimes(2), { timeout: 500 })
})

it('clears coverage, version and failures when the list becomes empty', async () => {
  const rows = [{ ID: 1 }]
  const { result, rerender } = renderHook(
    (items: typeof rows) => usePrivacyCoverage('models', items),
    { initialProps: rows },
  )
  await waitFor(() => expect(result.current(1)).toMatchObject({ coverage, version: 4, failed: false }))
  expect(result.current(3).coverage).toBeNull()
  rerender([])
  expect(request.mock.calls[0][1]?.signal?.aborted).toBe(true)
  const empty = { coverage: undefined, version: undefined, failed: false }
  expect(result.current(1)).toMatchObject(empty)
  act(() => {
    window.dispatchEvent(new Event('focus'))
    window.dispatchEvent(new Event('privacy-published'))
  })
  expect(request).toHaveBeenCalledTimes(1)

  request.mockRejectedValueOnce(new Error(''))
  rerender(rows)
  await waitFor(() => expect(result.current(1).failed).toBe(true))
  expect(result.current(1).coverage).toBeUndefined()
  rerender([])
  expect(result.current(1)).toMatchObject(empty)
})

it('replaces the request when the scope changes even with identical row IDs', async () => {
  const stale = deferNextInAct(request)
  const current = deferNextInAct(request)
  const { result, rerender } = renderHook(
    (scope: 'models' | 'provider_ids') => usePrivacyCoverage(scope, [{ ID: 1 }]),
    { initialProps: 'models' as 'models' | 'provider_ids' },
  )
  rerender('provider_ids')
  expect(request.mock.calls[0][1]?.signal?.aborted).toBe(true)
  expect(request.mock.calls[1][0]).toBe('/privacy/coverage?scope=provider_ids')
  await stale.resolve(summary)
  expect(result.current(1).coverage).toBeUndefined()
  await current.resolve({ items: {}, version: 6 })
  expect(result.current(1)).toMatchObject({ coverage: null, version: 6, failed: false })
})

it('aborts superseded requests and ignores late results across event and manual refreshes', async () => {
  const initial = deferNextInAct(request)
  const focused = deferNextInAct(request)
  const published = deferNextInAct(request)
  const manual = deferNextInAct(request)
  const { result, unmount } = renderHook(() => usePrivacyCoverage('provider_ids', [{ ID: 1 }]))
  const signal = (index: number) => request.mock.calls[index][1]?.signal
  expect(signal(0)?.aborted).toBe(false)
  act(() => { window.dispatchEvent(new Event('focus')) })
  expect(signal(0)?.aborted).toBe(true)
  act(() => { window.dispatchEvent(new Event('privacy-published')) })
  expect(signal(1)?.aborted).toBe(true)
  await published.resolve(summary)
  expect(result.current(1).coverage).toEqual(coverage)

  act(result.current(1).refresh)
  expect(result.current(1)).toMatchObject({ coverage: undefined, version: undefined, failed: false })
  await manual.resolve({ items: {}, version: 5 })
  await initial.resolve(summary)
  await focused.reject(new Error('late'))
  expect(result.current(1)).toMatchObject({ coverage: null, version: 5, failed: false })
  expect(signal(3)?.aborted).toBe(false)
  unmount()
  expect(signal(3)?.aborted).toBe(true)
})
