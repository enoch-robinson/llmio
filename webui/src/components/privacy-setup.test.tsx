import { render, screen } from '@testing-library/react'
import { userEvent } from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { apiRequest } from '@/lib/api'
import { BatchPrivacy } from './privacy-setup'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))

it('reviews the added protection, IO and independent original audit before any write', async () => {
  const user = userEvent.setup()
  vi.mocked(apiRequest).mockResolvedValueOnce({ config: { policies: [], audit: { level: 'original' } }, version: 3 })
  render(<BatchPrivacy kind="provider_ids" options={() => new Map([['8', 'QA']])} />)
  await user.click(screen.getByRole('button', { name: 'batch' }))
  await user.click(screen.getByRole('button', { name: 'bindProvider' }))
  await user.click(screen.getByRole('button', { name: 'QA' }))
  await user.keyboard('{Escape}')
  await user.click(screen.getByRole('button', { name: 'reviewBatch' }))
  expect(await screen.findByText('originalAuditActive')).toBeVisible()
  expect(screen.getByText(/batch-provider_ids/).parentElement).toHaveTextContent(/QA.*enforce.*unchecked · rejectAll.*metadataOnly/)
  expect(screen.getByText('batchHint')).toBeVisible()
  expect(apiRequest).toHaveBeenCalledTimes(1)
})
