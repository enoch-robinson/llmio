import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiRequest } from '@/lib/api'
import type { PrivacyEvent } from '@/lib/privacy'
import { copyMarkedAudits, linkedHits } from '@/lib/privacy-audit-copy'
import { AuditHits } from './privacy-audit'

vi.mock('@/lib/api', () => ({ apiRequest: vi.fn() }))
vi.mock('react-i18next', () => ({ useTranslation: () => ({
  t: (key: string, options?: { defaultValue?: string; kinds?: string }) => {
    if (key === 'category.SECRET') return '凭据'
    if (key === 'category.API_KEY') return '接口密钥'
    return options?.kinds ?? options?.defaultValue ?? key
  },
}) }))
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

function optIn() {
  const calls = request.mock.calls.length
  const choice = screen.getByRole('checkbox', { name: 'copyWithOriginal' })
  expect(choice).not.toBeChecked()
  fireEvent.click(choice)
  expect(choice).toBeChecked()
  expect(screen.getByText('copyOriginalRisk')).toBeVisible()
  expect(request).toHaveBeenCalledTimes(calls)
  return choice
}

it.each(['copyAllAgent', 'copyMarkedAgent', 'copyKindAgent', 'copyOneAgent'])(
  'copies masked data by default without reading originals: %s', async label => {
    render(<AuditHits row={row} />)
    fireEvent.click(screen.getByText('EMAIL × 4'))
    expect(screen.getByRole('checkbox', { name: 'copyWithOriginal' })).not.toBeChecked()
    fireEvent.click(screen.getByText(label))
    await screen.findByText('copyMasked')
    expect(request).not.toHaveBeenCalled()
    expect(copied().includes_originals).toBe(false)
    expect(copied().groups[0].locations[0].original).toBeNull()
  },
)

it('consumes opt-in once, even on failure, and forgets it on feedback and trace changes', async () => {
  const view = render(<AuditHits row={row} />)
  const choice = optIn()
  expect(request).not.toHaveBeenCalled()
  request.mockRejectedValueOnce(new Error('unavailable'))
  fireEvent.click(screen.getByText('copyAllAgent'))
  expect(choice).not.toBeChecked()
  await screen.findByText('copyUnavailable')
  fireEvent.click(screen.getByText('copyAllAgent'))
  await screen.findByText('copyMasked')
  expect(request).toHaveBeenCalledTimes(1)
  optIn()
  request.mockResolvedValueOnce({})
  fireEvent.click(screen.getByText('EMAIL × 4'))
  fireEvent.click(screen.getByText('markFeedback'))
  await screen.findByText('undoFeedback')
  expect(choice).not.toBeChecked()
  optIn()
  view.rerender(<AuditHits row={{ ...row, trace: 'other' }} />)
  expect(screen.getByRole('checkbox', { name: 'copyWithOriginal' })).not.toBeChecked()
})

it('revalidates feedback but never requests originals by default for a batch', async () => {
  request.mockResolvedValueOnce([row])
  expect(await copyMarkedAudits([row.trace], 'agentPrompt', new AbortController().signal)).toBe('copyMasked')
  expect(request.mock.calls.map(([url]) => url)).toEqual(['/privacy/events?trace=t%2F1'])
  expect(copied().reports).toMatchObject([{ trace: row.trace, includes_originals: false,
    groups: [{ locations: [{ index: 2, marked_false_positive: true, original: null }] }] }])
})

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
  optIn()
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
  optIn()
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

it('references identical samples within groups and linked categories, not unrelated rules', async () => {
  render(<AuditHits row={{ ...row, original_count: 4, details: [...row.details!, { ...hit, count: 1, rule: 'custom:1' }] }} />)
  request.mockResolvedValueOnce([sample, sample, sample, sample])
  optIn()
  fireEvent.click(screen.getByText('copyAllAgent'))
  await screen.findByText('copyOriginalDone')
  expect(copied().groups).toMatchObject([
    { locations: [{ original: sample }, { original_ref_index: 0 }] },
    { locations: [{ original_ref_index: 0, related_indices: [0] }] }, { rule: 'custom:1', locations: [{ original: sample }] },
  ])
  expect(copied().groups[0].locations[1]).not.toHaveProperty('original')
})

const secret = { ...hit, kind: 'SECRET', rule: 'secret', action: 'observe' as const, count: 1 }
const key = { ...hit, kind: 'API_KEY', detector_version: 'v3', context_type: 'code', match_basis: 'provider_prefix' }
const linked = {
  ...row, counts: '{"SECRET":1,"API_KEY":2,"EMAIL":2}', false_positives: [],
  details: [secret, { ...hit, path: '/other' }, key],
}

it('translates counts without details and shows the feedback explanation once for multiple flags', () => {
  const { rerender } = render(<AuditHits row={{ ...row, counts: '{"SECRET":1,"OTHER":1}', details: [] }} />)
  expect(screen.getByText('凭据 × 1, OTHER × 1')).toBeVisible()
  rerender(<AuditHits row={{ ...linked, false_positives: [0, 2] }} />)
  fireEvent.click(screen.getByText('接口密钥 × 2'))
  fireEvent.click(screen.getByText('relatedHits'))
  expect(screen.getAllByText('undoFeedback')).toHaveLength(2)
  expect(screen.getByText('feedbackHint')).toBeVisible()
})

it('shows one specific location, copies all its evidence and keeps independent feedback', async () => {
  render(<AuditHits row={linked} />)
  fireEvent.click(screen.getByText('凭据 × 1'))
  expect(screen.getByText('接口密钥')).toBeVisible()
  expect(screen.queryByText('detailOmitted')).toBeNull()
  expect(screen.queryByText('markFeedback')).toBeNull()
  fireEvent.click(screen.getByText('接口密钥 × 2'))
  expect(screen.getByText('凭据')).toBeVisible()
  expect(screen.getByText('copyMarkedAgent')).toBeDisabled()
  request.mockResolvedValueOnce([sample, sample])
  optIn()
  fireEvent.click(screen.getByText('copyOneAgent'))
  await screen.findByText('copyOriginalDone')
  expect(copied()).toMatchObject({
    version: 5, detector_version: 'v3', counts: { API_KEY: 2, SECRET: 1 },
    groups: [
      { kind: 'API_KEY', action: 'mask', locations: [{ index: 2, detector_version: 'v3', context_type: 'code', match_basis: 'provider_prefix', original: sample }] },
      { kind: 'SECRET', action: 'observe', rule: 'secret', locations: [{ index: 0, original_ref_index: 2 }] },
    ],
  })
  fireEvent.click(screen.getByText('relatedHits'))
  expect(screen.getAllByText('/input')).toHaveLength(1)
  request.mockResolvedValueOnce({}).mockResolvedValueOnce({})
  fireEvent.click(screen.getAllByText('markFeedback')[1])
  await screen.findByText('undoFeedback')
  expect(request.mock.calls[1][0]).toContain('/feedback/0')
  expect(screen.getByText('copyMarkedAgent')).toBeEnabled()
  fireEvent.click(screen.getByText('undoFeedback'))
  await screen.findByText('copyMarkedAgent', { selector: ':disabled' })
})

it('keeps ambiguous legacy paths and different fields separate and pairs repeated samples one-to-one', () => {
  for (const path of ['/*', '/…', 'x'.repeat(201)]) {
    const details = [{ ...secret, path }, { ...key, path }]
    expect(linkedHits({ ...row, details }).size).toBe(0)
    expect(linkedHits({ ...row, details: details.map((item, field_index) => ({ ...item, field_index })) }).size).toBe(0)
    expect(linkedHits({ ...row, details: details.map(item => ({ ...item, field_index: 0 })) }).size).toBe(2)
  }
  const links = linkedHits({ ...row, details: [secret, secret, key, key] })
  expect(links.get(0)?.map(entry => entry.index)).toEqual([2, 0])
  expect(links.get(1)?.map(entry => entry.index)).toEqual([3, 1])
})

it('cancels marked copy when the last flag is removed during original loading', async () => {
  let resolve!: (value: unknown) => void
  request.mockReturnValueOnce(new Promise(done => { resolve = done })).mockResolvedValueOnce({})
  render(<AuditHits row={{ ...linked, false_positives: [2] }} />)
  fireEvent.click(screen.getByText('接口密钥 × 2'))
  optIn()
  fireEvent.click(screen.getByText('copyMarkedAgent'))
  expect(request.mock.calls[0][1]?.body).toBe('{"indices":[2]}')
  fireEvent.click(screen.getByText('undoFeedback'))
  await screen.findByText('copyCancelled')
  expect(request.mock.calls[0][1]?.signal?.aborted).toBe(true)
  await act(async () => resolve([sample]))
  expect(writeText).not.toHaveBeenCalled()
})

it('revalidates only chosen traces and copies one mixed report with per-trace original indices', async () => {
  const second = { ...linked, trace: 't&2', original_count: 0, false_positives: [0, 2] }
  request.mockResolvedValueOnce([row]).mockResolvedValueOnce([second]).mockResolvedValueOnce([sample])
  const signal = new AbortController().signal
  expect(await copyMarkedAudits([row.trace, second.trace], 'agentPrompt', signal, true)).toBe('copyPartial')
  expect(request.mock.calls.map(call => call[0])).toEqual([
    '/privacy/events?trace=t%2F1', '/privacy/events?trace=t%262', '/privacy/events/t%2F1/originals',
  ])
  expect(request.mock.calls[2][1]?.body).toBe('{"indices":[2]}')
  expect(writeText).toHaveBeenCalledTimes(1)
  expect(copied().reports).toMatchObject([
    { trace: row.trace, counts: { EMAIL: 1 }, groups: [{ locations: [{ index: 2, original: sample }] }] },
    { trace: second.trace, groups: [{ locations: [{ index: 0, original: null }] }, { locations: [{ index: 2, original: null }] }] },
  ])
  expect(copied().reports[0]).not.toHaveProperty('detector_version')
})

it.each(['copyPartial', 'copyUnavailable', 'copyMarkedEmpty'] as const)(
  'rechecks earlier expiry after the last original request: %s', async expected => {
    const deadline = '2030-01-01T00:00:00Z'
    const clock = vi.spyOn(Date, 'now').mockReturnValue(Date.parse(deadline) - 1)
    try {
      const first = { ...row, original_until: deadline,
        details_until: expected === 'copyMarkedEmpty' ? deadline : row.details_until }
      const second = { ...row, trace: 'next', original_until: expected === 'copyUnavailable' ? deadline : row.original_until }
      request.mockResolvedValueOnce([first]).mockResolvedValueOnce([second])
        .mockResolvedValueOnce([sample]).mockImplementationOnce(async () => {
          clock.mockReturnValue(Date.parse(deadline))
          return [{ ...sample, match: 'later sample' }]
        })
      const status = await copyMarkedAudits([first.trace, second.trace], 'agentPrompt', new AbortController().signal, true)
      expect(request).toHaveBeenCalledTimes(4)
      expect(status).toBe(expected)
      if (expected === 'copyMarkedEmpty') {
        expect(writeText).not.toHaveBeenCalled()
      } else {
        expect(writeText.mock.calls[0][0]).not.toContain(sample.match)
        expect(copied().reports).toMatchObject([
          { includes_originals: false, groups: [{ locations: [{ original: null }] }] },
          { includes_originals: expected === 'copyPartial' },
        ])
      }
    } finally {
      clock.mockRestore()
    }
  },
)

it('refuses stale, unmarked, ambiguous and out-of-range batches before requesting originals', async () => {
  const signal = new AbortController().signal
  for (const traces of [[], [''], ['a', 'a'], Array.from({ length: 11 }, (_, i) => String(i))]) {
    expect(await copyMarkedAudits(traces, 'agentPrompt', signal, true)).toBe('copyMarkedEmpty')
  }
  expect(request).not.toHaveBeenCalled()
  const second = { ...row, trace: 'next' }
  for (const result of [[], [row], [second, second], [{ ...second, false_positives: [] }], [{ ...second, false_positives: [99] }]]) {
    request.mockResolvedValueOnce([row]).mockResolvedValueOnce(result)
    expect(await copyMarkedAudits([row.trace, 'next'], 'agentPrompt', signal, true)).toBe('copyMarkedEmpty')
  }
  expect(request.mock.calls.every(([url]) => url.startsWith('/privacy/events?trace='))).toBe(true)
  expect(writeText).not.toHaveBeenCalled()
})

it('aborts a batch without copying and reports fully masked and fully original batches', async () => {
  const controller = new AbortController()
  request.mockResolvedValueOnce([row])
  const result = copyMarkedAudits([row.trace], 'agentPrompt', controller.signal, true)
  controller.abort()
  await expect(result).rejects.toMatchObject({ name: 'AbortError' })
  expect(writeText).not.toHaveBeenCalled()
  const signal = new AbortController().signal
  request.mockResolvedValueOnce([row]).mockRejectedValueOnce(new Error('expired'))
  expect(await copyMarkedAudits([row.trace], 'agentPrompt', signal, true)).toBe('copyUnavailable')
  expect(copied().reports).toMatchObject([{ includes_originals: false }])
  request.mockResolvedValueOnce([row]).mockResolvedValueOnce([sample])
  expect(await copyMarkedAudits([row.trace], 'agentPrompt', signal, true)).toBe('copyOriginalDone')
})

it('exports only selected indices, counts and links, even with repeated same-kind locations', async () => {
  render(<AuditHits row={{ ...linked, details: [secret, secret, key], false_positives: [0, 2] }} />)
  request.mockResolvedValueOnce([sample, sample])
  optIn()
  fireEvent.click(screen.getByText('copyMarkedAgent'))
  await screen.findByText('copyOriginalDone')
  expect(request.mock.calls[0][1]?.body).toBe('{"indices":[0,2]}')
  expect(copied()).toMatchObject({
    scope: 'false_positives', counts: { SECRET: 1, API_KEY: 2 }, omitted_counts: { SECRET: 0, API_KEY: 0 },
    groups: [
      { locations: [{ index: 0, related_indices: [2], original: sample }] },
      { locations: [{ index: 2, related_indices: [0], original_ref_index: 0 }] },
    ],
  })
  expect(writeText.mock.calls[0][0].split(sample.match)).toHaveLength(2)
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
  optIn()
  fireEvent.click(screen.getByText('copyAllAgent'))
  await screen.findByText('copyPartial')
  expect(request.mock.calls[0][1]?.body).toBe('{"indices":[0,1]}')
  expect(copied().groups).toMatchObject([
    { locations: [{ original: sample }, { original: null }] }, { locations: [{ original: null }] },
  ])
})

it('copies counts only without details, and never requests expired originals', async () => {
  const view = render(<AuditHits row={{ ...row, details: [] }} />)
  expect(screen.queryByRole('checkbox')).toBeNull()
  fireEvent.click(screen.getByText('copySummaryAgent'))
  await screen.findByText('copySummaryDone')
  expect(copied()).toMatchObject({ counts: { EMAIL: 4, OTHER: 1 }, groups: [] })
  view.rerender(<AuditHits row={{ ...row, original_until: '2020-01-01' }} />)
  expect(screen.queryByRole('checkbox')).toBeNull()
  fireEvent.click(screen.getByText('copyAllAgent'))
  await screen.findByText('copyMasked')
  expect(copied().includes_originals).toBe(false)
  expect(request).not.toHaveBeenCalled()
})

it('reports masked fallback on API failure or misaligned results, but does not bypass clipboard denial', async () => {
  render(<AuditHits row={row} />)
  request.mockRejectedValueOnce(new Error('gone')).mockResolvedValueOnce([sample])
  for (let i = 0; i < 2; i++) {
    optIn()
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
  optIn()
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
  optIn()
  fireEvent.click(screen.getByText('copyAllAgent'))
  expect(write).toHaveBeenCalledTimes(1)
  expect(request).not.toHaveBeenCalled()
  await screen.findByText('copyPartial')
  expect(await write.mock.calls[0][0][0].data['text/plain']).toBeInstanceOf(Blob)
  request.mockResolvedValueOnce([row]).mockResolvedValueOnce([sample])
  const batch = copyMarkedAudits([row.trace], 'agentPrompt', new AbortController().signal, true)
  expect(write).toHaveBeenCalledTimes(2)
  expect(request).toHaveBeenCalledTimes(1)
  expect(await batch).toBe('copyOriginalDone')
  expect(await write.mock.calls[1][0][0].data['text/plain']).toBeInstanceOf(Blob)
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
