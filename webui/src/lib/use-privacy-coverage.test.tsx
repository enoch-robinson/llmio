import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { apiRequest } from './api'
import { usePrivacyCoverage, type Coverage } from './use-privacy-coverage'

vi.mock('./api', () => ({ apiRequest: vi.fn() }))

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
