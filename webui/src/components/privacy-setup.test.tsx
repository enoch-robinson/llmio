import { render, screen } from '@testing-library/react'
import { userEvent } from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { deferNextInAct } from '@/test/async'
import { apiRequest } from '@/lib/api'
import { BatchPrivacy } from './privacy-setup'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))

function batch() {
  const user = userEvent.setup()
  const click = (name: string) => user.click(screen.getByRole('button', { name }))
  const close = () => user.keyboard('{Escape}')
  vi.mocked(apiRequest).mockReset()
  render(<BatchPrivacy kind="provider_ids" options={() => new Map([['8', 'QA'], ['9', 'Ops']])} />)
  async function review(name: string) {
    vi.mocked(apiRequest).mockResolvedValueOnce({ config: { policies: [], audit: { level: 'original' } }, version: 3 })
    await click('batch')
    await click('bindProvider')
    await click(name)
    await close()
    await click('reviewBatch')
  }
  return { review, click, close }
}

it('reviews the added protection, IO and independent original audit before any write', async () => {
  await batch().review('QA')
  expect(await screen.findByText('originalAuditActive')).toBeVisible()
  expect(screen.getByText(/batch-provider_ids/).parentElement).toHaveTextContent(/QA.*enforce.*unchecked · rejectAll.*metadataOnly/)
  expect(screen.getByText('batchHint')).toBeVisible()
  expect(apiRequest).toHaveBeenCalledTimes(1)
})

it('shows personal limits and requires another review after switching presets', async () => {
  const { review } = batch()
  await review('QA')
  const user = userEvent.setup()
  const preset = screen.getByRole('combobox', { name: 'preset' })
  expect(preset).toHaveTextContent('recommended')
  await user.click(preset)
  await user.click(screen.getByRole('option', { name: /standard/ }))
  expect(screen.getByText('personalScope')).toBeVisible()
  expect(screen.queryByRole('button', { name: 'publish' })).toBeNull()
  expect(screen.getByRole('button', { name: 'reviewBatch' })).toBeEnabled()
  expect(apiRequest).toHaveBeenCalledTimes(1)
})

it('批量发布迟到仍通知覆盖率刷新，不关闭重开的草稿', async () => {
  const { review, click, close } = batch()
  await review('QA')
  const publish = deferNextInAct<void>(vi.mocked(apiRequest))
  await click('publish')
  await close()
  await review('Ops')
  const published = vi.fn()
  window.addEventListener('privacy-published', published, { once: true })
  await publish.resolve()
  expect(published).toHaveBeenCalledOnce()
  expect(screen.getByText(/batch-provider_ids/).parentElement).toHaveTextContent('Ops')
  expect(screen.getByRole('button', { name: 'publish' })).toBeEnabled()
})
