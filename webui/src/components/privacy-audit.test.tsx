import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiRequest } from '@/lib/api'
import type { PrivacyEvent } from '@/lib/privacy'
import { AuditHits } from './privacy-audit'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))
const request = vi.mocked(apiRequest)
const writeText = vi.fn<(text: string) => Promise<void>>()
const hit = {
  kind: 'EMAIL', value: 1, rule: 'personal', policy: 'test', action: 'mask' as const, count: 2,
  path: '/input', role: 'user', offset: 5, preview: '•••', context: 'email=[EMAIL]',
}
const row: PrivacyEvent = {
  trace: 't/1', counts: '{"EMAIL":4,"OTHER":1}', model: 'demo', provider_id: 7, association_id: 9,
  version: 5, outcome: 'ok', enforced: true, warned: 0, missing: 0, inspect_us: 0, key_id: 3,
  protocol: '', domain: '', attempts: 1, created_at: '', masked: 5, restored: 0, partial: false,
  details_until: '2099-01-01', original_until: '2099-01-01', original_count: 3, false_positives: [2],
  details: [hit, { ...hit, kind: 'OTHER', count: 1 }, { ...hit, offset: 11, count: 1, score: 3, evidence: ['label'] }],
}
const sample = { before: 'a', match: 'private match', after: 'b' }
const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
const originalExec = document.execCommand
function clipboard(value: unknown) {
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value })
}
beforeEach(() => {
  writeText.mockReset().mockResolvedValue(undefined)
  request.mockReset()
  clipboard({ writeText })
})
afterEach(() => {
  vi.unstubAllGlobals()
  document.execCommand = originalExec
  if (originalClipboard) Object.defineProperty(navigator, 'clipboard', originalClipboard)
  else Reflect.deleteProperty(navigator, 'clipboard')
})
function copied() {
  const text = writeText.mock.calls.at(-1)![0]
  expect(text.startsWith('agentPrompt\n')).toBe(true)
  return JSON.parse(text.slice(text.indexOf('\n')))
}

it('reads only on click, groups repeats and keeps original indices, samples and confirmed feedback', async () => {
  render(<AuditHits row={row} />)
  fireEvent.click(screen.getByText('EMAIL × 4'))
  expect(screen.getByText('groupTotal')).toBeVisible()
  expect(screen.getByText('moreMarked')).toBeVisible()
  expect(screen.queryByText('label')).toBeNull()
  expect(screen.getAllByText('copyOneAgent')).toHaveLength(1)
  expect(request).not.toHaveBeenCalled()
  request.mockResolvedValueOnce({}).mockResolvedValueOnce([sample, { ...sample, match: 'second', truncated: true }])
  fireEvent.click(screen.getByText('markFeedback'))
  await screen.findByText('undoFeedback')
  expect(request).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByText('copyKindAgent'))
  await screen.findByText('copyPartial')
  expect(request.mock.calls[1]).toEqual(['/privacy/events/t%2F1/originals', expect.objectContaining({
    method: 'POST', body: '{"indices":[0,2]}', cache: 'no-store',
  })])
  expect(copied()).toMatchObject({
    trace: 't/1', model: 'demo', provider_id: 7, association_id: 9, version: 5,
    scope: 'category', counts: { EMAIL: 4 }, omitted_counts: { EMAIL: 1 },
    groups: [{ rule: 'personal', count: 3, action: 'mask', locations: [
      { index: 0, path: '/input', role: 'user', byte_offset: 5, marked_false_positive: true, original: sample },
      { index: 2, byte_offset: 11, evidence: ['label'], marked_false_positive: true, original: { match: 'second', truncated: true } },
    ] }],
  })
  expect(document.body.textContent).not.toContain(sample.match)
  fireEvent.click(screen.getByText('moreLocations'))
  expect(screen.getByText('label')).toBeVisible()
  request.mockResolvedValueOnce([sample])
  fireEvent.click(screen.getAllByText('copyOneAgent')[1])
  await screen.findByText('copyOriginalDone')
  expect(request.mock.calls[2][1]?.body).toBe('{"indices":[2]}')
  expect(copied()).toMatchObject({ scope: 'single', counts: { EMAIL: 1 }, groups: [{ locations: [{ index: 2 }] }] })
  request.mockResolvedValueOnce({}).mockResolvedValueOnce(sample)
  fireEvent.click(screen.getAllByText('undoFeedback')[1])
  await screen.findByText('markFeedback')
  expect(request.mock.calls[3][0]).toBe('/privacy/events/t%2F1/feedback/2')
  expect(screen.queryByText('moreMarked')).toBeNull()
  fireEvent.click(screen.getAllByText('showOriginal')[1])
  await screen.findByText(sample.match)
  expect(request.mock.calls[4][0]).toBe('/privacy/events/t%2F1/original/2')
})

it('references identical samples within a group only and separates different rules', async () => {
  render(<AuditHits row={{ ...row, original_count: 4, details: [...row.details!, { ...hit, count: 1, rule: 'custom:1' }] }} />)
  request.mockResolvedValueOnce([sample, sample, sample, sample])
  fireEvent.click(screen.getByText('copyAllAgent'))
  await screen.findByText('copyOriginalDone')
  expect(copied().groups).toMatchObject([
    { locations: [{ original: sample }, { original_ref_index: 0 }] },
    { locations: [{ original: sample }] }, { rule: 'custom:1', locations: [{ original: sample }] },
  ])
  expect(copied().groups[0].locations[1]).not.toHaveProperty('original')
})

it('exports only visible inspection issues and summary metadata for zero hits', async () => {
  const issue = { reason: 'attachment', path: '/input', stage: 'input', decision: 'partial' } as const
  render(<AuditHits row={{ ...row, counts: '{}', details: [], protocol: 'example', created_at: '2026-01-01',
    issues: [issue, { ...issue, reason: 'image', decision: 'observe' }] }} />)
  expect(screen.queryByText('noDetails')).toBeNull()
  fireEvent.click(screen.getByText('copySummaryAgent'))
  await screen.findByText('copySummaryDone')
  expect(copied()).toMatchObject({
    counts: {}, groups: [], protocol: 'example', created_at: '2026-01-01', attempts: 1, masked: 5, warned: 0, issues: [issue],
  })
  expect(request).not.toHaveBeenCalled()
})

it('limits originals by stored count and preserves all locations even when original slots are missing', async () => {
  render(<AuditHits row={{ ...row, original_count: 2 }} />)
  request.mockResolvedValueOnce([sample, null])
  fireEvent.click(screen.getByText('copyAllAgent'))
  await screen.findByText('copyPartial')
  expect(request.mock.calls[0][1]?.body).toBe('{"indices":[0,1]}')
  expect(copied().groups).toMatchObject([
    { locations: [{ original: sample }, { original: null }] }, { locations: [{ original: null }] },
  ])
})

it('copies counts only without details, and never requests expired originals', async () => {
  const view = render(<AuditHits row={{ ...row, details: [] }} />)
  fireEvent.click(screen.getByText('copySummaryAgent'))
  await screen.findByText('copySummaryDone')
  expect(copied()).toMatchObject({ counts: { EMAIL: 4, OTHER: 1 }, groups: [] })
  view.rerender(<AuditHits row={{ ...row, original_until: '2020-01-01' }} />)
  fireEvent.click(screen.getByText('copyAllAgent'))
  await screen.findByText('copyUnavailable')
  expect(copied().includes_originals).toBe(false)
  expect(request).not.toHaveBeenCalled()
})

it('reports masked fallback on API failure or misaligned results, but does not bypass clipboard denial', async () => {
  render(<AuditHits row={row} />)
  request.mockRejectedValueOnce(new Error('gone')).mockResolvedValueOnce([sample])
  for (let i = 0; i < 2; i++) {
    fireEvent.click(screen.getByText('copyAllAgent'))
    await screen.findByText('copyUnavailable')
    expect(copied().includes_originals).toBe(false)
  }
  document.execCommand = vi.fn()
  writeText.mockRejectedValueOnce(new Error('denied'))
  fireEvent.click(screen.getByText('copyAllAgent'))
  expect(await screen.findByRole('alert')).toHaveTextContent('copyFailed')
  expect(document.execCommand).not.toHaveBeenCalled()
})

it.each(['switch', 'unmount'])('cancels on %s and ignores duplicate clicks', async mode => {
  let resolve!: (value: unknown) => void
  request.mockReturnValueOnce(new Promise(done => { resolve = done }))
  const view = render(<AuditHits row={row} />)
  fireEvent.click(screen.getByText('copyAllAgent'))
  fireEvent.click(screen.getByText('copyAllAgent'))
  expect(request).toHaveBeenCalledTimes(1)
  if (mode === 'switch') view.rerender(<AuditHits row={{ ...row, trace: 'next' }} />)
  else view.unmount()
  expect(request.mock.calls[0][1]?.signal?.aborted).toBe(true)
  await act(async () => resolve([sample, sample, sample]))
  expect(writeText).not.toHaveBeenCalled()
})

it('starts WebKit clipboard write synchronously before loading originals', async () => {
  vi.stubGlobal('ClipboardItem', class {
    data: Record<string, Promise<Blob>>
    constructor(data: Record<string, Promise<Blob>>) { this.data = data }
  })
  const write = vi.fn()
  clipboard({ write })
  request.mockResolvedValueOnce([sample, sample, sample])
  render(<AuditHits row={row} />)
  fireEvent.click(screen.getByText('copyAllAgent'))
  expect(write).toHaveBeenCalledTimes(1)
  expect(request).not.toHaveBeenCalled()
  await screen.findByText('copyPartial')
  expect(await write.mock.calls[0][0][0].data['text/plain']).toBeInstanceOf(Blob)
})

it('uses a temporary selection inside the active dialog on HTTP and restores focus', async () => {
  clipboard(undefined)
  document.execCommand = vi.fn(() => {
    expect(document.activeElement).toBe(screen.getByRole('dialog').querySelector('textarea'))
    return true
  })
  render(<div role="dialog"><AuditHits row={{ ...row, original_count: 0 }} /></div>)
  const button = screen.getByText('copyAllAgent')
  button.focus()
  fireEvent.click(button)
  await screen.findByText('copyMasked')
  expect(document.execCommand).toHaveBeenCalledWith('copy')
  expect(button).toHaveFocus()
  expect(document.querySelector('textarea')).toBeNull()
})
