import { render, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { apiRequest } from '@/lib/api'
import { RouteCoverage } from './privacy-analysis'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))

const request = vi.mocked(apiRequest)
const routes = [{ id: 7, provider_id: 3, provider: 'edge', model: 'chat', backup: false, enabled: true }]

beforeEach(() => {
  request.mockReset().mockResolvedValue({
    version: 1,
    items: { 7: { total: 1, enforce: 0, observe: 1, conditional: 0, direct: true, shared: false } },
  })
})

it('refreshes route coverage with the explicit refresh key without refetching equivalent routes', async () => {
  const { rerender } = render(<RouteCoverage routes={routes} drill={() => {}} refreshKey={0} />)
  await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
  expect(request.mock.calls[0][0]).toBe('/privacy/coverage?scope=association_ids')

  rerender(<RouteCoverage routes={routes.map(route => ({ ...route }))} drill={() => {}} refreshKey={0} />)
  expect(request).toHaveBeenCalledTimes(1)

  rerender(<RouteCoverage routes={routes} drill={() => {}} refreshKey={1} />)
  await waitFor(() => expect(request).toHaveBeenCalledTimes(2), { timeout: 500 })
})
