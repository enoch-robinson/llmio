import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { apiRequest } from './api'
import { visibleAuditIssues, type PrivacyEvent } from './privacy'
import { copyToClipboard } from './utils'

export type Snippet = { before: string; match: string; after: string; truncated?: boolean }
type Hit = NonNullable<PrivacyEvent['details']>[number]
export type Selection = {
  scope: 'all' | 'category' | 'single' | 'false_positives'
  counts: Record<string, number>
  entries: { hit: Hit; index: number }[]
}

export function selectHits(scope: 'single' | 'false_positives', entries: Selection['entries']): Selection {
  const counts: Record<string, number> = {}
  for (const { hit } of entries) counts[hit.kind] = (counts[hit.kind] ?? 0) + hit.count
  return { scope, counts, entries }
}

// Pair the nth sample of each category before filtering by feedback. A repeated
// same-kind sample may represent a different occurrence at the same offset.
export function linkedHits(row: PrivacyEvent) {
  const buckets = new Map<string, Selection['entries'][]>()
  const links = new Map<number, Selection['entries']>()
  row.details?.forEach((hit, index) => {
    const { field_index, role, path, offset, value, kind } = hit
    if (field_index == null && (path.length > 200 || /[*…]/.test(path))) return
    const key = JSON.stringify([field_index, role, path, offset, value])
    const bucket = buckets.get(key) ?? []
    let members = bucket.find(group => !group.some(entry => entry.hit.kind === kind))
    if (!members) {
      members = []
      bucket.push(members)
      buckets.set(key, bucket)
    }
    if (members[0]?.hit.kind === 'SECRET' && kind !== 'SECRET') members.unshift({ hit, index })
    else members.push({ hit, index })
    if (members.length > 1) for (const member of members) links.set(member.index, members)
  })
  return links
}

export function groupHits(entries: Selection['entries']) {
  const groups = new Map<string, { count: number; entries: Selection['entries'] }>()
  for (const entry of entries) {
    const { kind, value, rule, policy, action, count } = entry.hit
    const key = JSON.stringify([kind, value, rule, policy, action])
    const group = groups.get(key) ?? { count: 0, entries: [] }
    group.count += count
    group.entries.push(entry)
    groups.set(key, group)
  }
  return [...groups.values()]
}

function detailsAvailable(row: PrivacyEvent, now: number) {
  return !row.details_until || Date.parse(row.details_until) > now
}

function unexpired(row: PrivacyEvent, now = Date.now()) {
  return Date.parse(row.original_until ?? '') > now && detailsAvailable(row, now)
}

async function originals(row: PrivacyEvent, selection: Selection, signal: AbortSignal) {
  const samples = new Map<number, Snippet>()
  const indices = selection.entries.map(entry => entry.index).filter(i => i < (row.original_count ?? 0))
  if (!indices.length || !unexpired(row)) return samples
  try {
    const result = await apiRequest<Snippet[]>(`/privacy/events/${encodeURIComponent(row.trace)}/originals`, {
      method: 'POST', body: JSON.stringify({ indices }), signal, cache: 'no-store',
    })
    // Without one slot per requested index we cannot safely associate any sample.
    if (Array.isArray(result) && result.length === indices.length && unexpired(row)) {
      result.forEach((sample, i) => {
        if (typeof sample?.match === 'string' && sample.match &&
          typeof sample.before === 'string' && typeof sample.after === 'string') {
          samples.set(indices[i], sample)
        }
      })
    }
  } catch {
    signal.throwIfAborted()
    // Fall back to masked entries, reporting the failure both in the UI and export.
  }
  return samples
}

function report(row: PrivacyEvent, selection: Selection, marked: number[], samples: Map<number, Snippet>, includeOriginals: boolean) {
  const { trace, model, provider_id, association_id, version, outcome, partial, enforced } = row
  const { scope, counts, entries } = selection
  const { protocol, attempts, masked, warned, created_at } = row
  const omitted = { ...counts }
  const links = linkedHits(row)
  const selected = new Set(entries.map(entry => entry.index))
  const shared = new Map<number, Map<string, number>>()
  const versions = new Set(entries.map(({ hit }) => hit.detector_version).filter(Boolean))
  const groups = groupHits(entries).map(({ count, entries: members }) => {
    const { kind, value, rule, policy, action } = members[0].hit
    omitted[kind] -= count
    const seen = new Map<string, number>()
    const locations = members.map(({ hit, index }) => {
      const { role, path, offset, count, preview, context, score, evidence,
        field_index, detector_version, match_basis, context_type } = hit
      const peers = links.get(index)?.filter(entry => selected.has(entry.index) && entry.index !== index)
      const original = samples.get(index) ?? null
      let ref: number | undefined
      if (original) {
        const key = JSON.stringify([original.before, original.match, original.after, !!original.truncated])
        const location = links.get(index)?.[0].index
        const refs = location == null ? undefined : shared.get(location) ?? new Map<string, number>()
        ref = seen.get(key) ?? refs?.get(key)
        seen.set(key, ref ?? index)
        if (location != null && refs) {
          refs.set(key, ref ?? index)
          shared.set(location, refs)
        }
      }
      return {
        index, role, path, byte_offset: offset, count, preview, context, score, evidence,
        field_index, detector_version, match_basis, context_type,
        ...(peers?.length && { related_indices: peers.map(entry => entry.index) }),
        marked_false_positive: marked.includes(index),
        ...(ref === undefined ? { original } : { original_ref_index: ref }),
      }
    })
    return { kind, value, rule, policy, action, count, locations }
  })
  const incomplete = samples.size < entries.length || [...samples.values()].some(s => s.truncated)
    || Object.values(omitted).some(n => n > 0)
  const status = !entries.length ? 'copySummaryDone' : !samples.size
    ? includeOriginals && row.original_count ? 'copyUnavailable' : 'copyMasked'
    : incomplete ? 'copyPartial' : 'copyOriginalDone'
  return {
    status,
    data: {
      trace, model, provider_id, association_id, version, outcome, enforced, partial, scope, counts,
      ...(versions.size === 1 && { detector_version: [...versions][0] }),
      ...(scope === 'all' && { protocol, attempts, masked, warned, created_at, issues: visibleAuditIssues(row.issues) }),
      omitted_counts: omitted, includes_originals: samples.size > 0, groups,
    },
  } as const
}

async function writeReport<T extends string>(prepare: () => Promise<{ status: T; text: string }>, signal: AbortSignal) {
  const clipboard = navigator.clipboard
  if (clipboard?.write && typeof ClipboardItem !== 'undefined') {
    // WebKit requires write() in the click handler, before the first network await.
    const result = Promise.resolve().then(prepare)
    const blob = result.then(({ text }) => {
      signal.throwIfAborted()
      return new Blob([text], { type: 'text/plain' })
    })
    // Observe the data promise even when the browser rejects write() without reading it.
    async function write() {
      await clipboard.write([new ClipboardItem({ 'text/plain': blob })])
    }
    const [prepared] = await Promise.all([result, blob, write()])
    return prepared.status
  }
  const { text, status } = await prepare()
  signal.throwIfAborted()
  if (clipboard?.writeText) await clipboard.writeText(text)
  else await copyToClipboard(text)
  return status
}

export function copyAudit(row: PrivacyEvent, selection: Selection, marked: number[], prompt: string, signal: AbortSignal, includeOriginals = false) {
  return writeReport(async () => {
    signal.throwIfAborted()
    const samples = includeOriginals ? await originals(row, selection, signal) : new Map<number, Snippet>()
    signal.throwIfAborted()
    const { status, data } = report(row, selection, marked, samples, includeOriginals)
    return { status, text: `${prompt}\n${JSON.stringify(data, null, 2)}` }
  }, signal)
}

class SelectionChanged extends Error {}

export async function copyMarkedAudits(traces: string[], prompt: string, signal: AbortSignal, includeOriginals = false):
  Promise<'copyOriginalDone' | 'copyMasked' | 'copyUnavailable' | 'copyPartial' | 'copyMarkedEmpty'> {
  signal.throwIfAborted()
  if (!traces.length || traces.length > 10 || new Set(traces).size !== traces.length ||
    traces.some(trace => !trace.trim())) return 'copyMarkedEmpty'
  try {
    return await writeReport(async () => {
      const selected = []
      for (const trace of traces) {
        signal.throwIfAborted()
        const rows = await apiRequest<PrivacyEvent[]>(`/privacy/events?trace=${encodeURIComponent(trace)}`, {
          signal, cache: 'no-store',
        })
        signal.throwIfAborted()
        if (!Array.isArray(rows) || rows.length !== 1 || rows[0]?.trace !== trace) throw new SelectionChanged()
        const row = rows[0]
        const marked = row.false_positives
        if (!Array.isArray(marked) || !marked.length || !Array.isArray(row.details) ||
          !detailsAvailable(row, Date.now())) throw new SelectionChanged()
        const entries = row.details.map((hit, index) => ({ hit, index })).filter(entry => marked.includes(entry.index))
        if (entries.length !== marked.length) throw new SelectionChanged()
        selected.push({ row, marked, selection: selectHits('false_positives', entries) })
      }
      const loaded = []
      for (const item of selected) {
        signal.throwIfAborted()
        const samples = includeOriginals ? await originals(item.row, item.selection, signal) : new Map<number, Snippet>()
        signal.throwIfAborted()
        loaded.push({ ...item, samples })
      }
      // Earlier samples can expire while later requests are still pending.
      const now = Date.now()
      const results = loaded.map(({ row, marked, selection, samples }) => {
        if (!detailsAvailable(row, now)) throw new SelectionChanged()
        if (!unexpired(row, now)) samples.clear()
        return report(row, selection, marked, samples, includeOriginals)
      })
      const reports = results.map(result => result.data)
      const status = results.every(result => result.status === 'copyOriginalDone') ? 'copyOriginalDone'
        : reports.some(data => data.includes_originals) ? 'copyPartial'
        : includeOriginals ? 'copyUnavailable' : 'copyMasked'
      return { status, text: `${prompt}\n${JSON.stringify({ reports }, null, 2)}` } as const
    }, signal)
  } catch (error) {
    signal.throwIfAborted()
    if (error instanceof SelectionChanged) return 'copyMarkedEmpty'
    throw error
  }
}

type CopyResult = ReturnType<typeof copyAudit | typeof copyMarkedAudits>
type Message = Awaited<CopyResult> | 'copyBusy' | 'copyFailed' | 'copyCancelled'

export function useAuditCopy() {
  const { t } = useTranslation('privacy')
  const [checked, change] = useState(false)
  const active = useRef<{ controller: AbortController; id: string } | null>(null)
  const [notice, setNotice] = useState<{ id: string; message: Message }>()
  const abort = useCallback(() => {
    active.current?.controller.abort()
    active.current = null
  }, [])
  useEffect(() => abort, [abort])

  const invalidate = useCallback((id?: string) => {
    change(false)
    if (id && active.current?.id === id) {
      abort()
      setNotice({ id, message: 'copyCancelled' })
    } else setNotice(prev => !id || prev?.id === id ? undefined : prev)
  }, [abort])

  async function copy(id: string, write: (prompt: string, signal: AbortSignal, originals: boolean) => CopyResult) {
    if (active.current) return
    const controller = new AbortController()
    active.current = { controller, id }
    change(false)
    setNotice({ id, message: 'copyBusy' })
    try {
      const message = await write(t('agentPrompt'), controller.signal, checked)
      if (!controller.signal.aborted) setNotice({ id, message })
    } catch {
      if (!controller.signal.aborted) {
        controller.abort()
        setNotice({ id, message: 'copyFailed' })
      }
    } finally {
      if (active.current?.controller === controller) active.current = null
    }
  }

  const choice = { checked, change, disabled: notice?.message === 'copyBusy' }
  return { choice, notice, copy, invalidate, abort }
}
