import { apiRequest } from './api'
import { visibleAuditIssues, type PrivacyEvent } from './privacy'
import { copyToClipboard } from './utils'

export type Snippet = { before: string; match: string; after: string; truncated?: boolean }
type Hit = NonNullable<PrivacyEvent['details']>[number]
export type Selection = {
  scope: 'all' | 'category' | 'single'
  counts: Record<string, number>
  entries: { hit: Hit; index: number }[]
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

function unexpired(row: PrivacyEvent) {
  return Date.parse(row.original_until ?? '') > Date.now() &&
    (!row.details_until || Date.parse(row.details_until) > Date.now())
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

function report(row: PrivacyEvent, selection: Selection, marked: number[], samples: Map<number, Snippet>) {
  const { trace, model, provider_id, association_id, version, outcome, partial, enforced } = row
  const { scope, counts, entries } = selection
  const { protocol, attempts, masked, warned, created_at } = row
  const omitted = { ...counts }
  const groups = groupHits(entries).map(({ count, entries: members }) => {
    const { kind, value, rule, policy, action } = members[0].hit
    omitted[kind] -= count
    const seen = new Map<string, number>()
    const locations = members.map(({ hit, index }) => {
      const { role, path, offset, count, preview, context, score, evidence } = hit
      const original = samples.get(index) ?? null
      const key = JSON.stringify(original)
      const ref = seen.get(key)
      if (original && ref === undefined) seen.set(key, index)
      return {
        index, role, path, byte_offset: offset, count, preview, context, score, evidence,
        marked_false_positive: marked.includes(index),
        ...(ref === undefined ? { original } : { original_ref_index: ref }),
      }
    })
    return { kind, value, rule, policy, action, count, locations }
  })
  const incomplete = samples.size < entries.length || [...samples.values()].some(s => s.truncated)
    || Object.values(omitted).some(n => n > 0)
  const status = !entries.length ? 'copySummaryDone' : !samples.size
    ? row.original_count ? 'copyUnavailable' : 'copyMasked'
    : incomplete ? 'copyPartial' : 'copyOriginalDone'
  return {
    status,
    data: {
      trace, model, provider_id, association_id, version, outcome, enforced, partial, scope, counts,
      ...(scope === 'all' && { protocol, attempts, masked, warned, created_at, issues: visibleAuditIssues(row.issues) }),
      omitted_counts: omitted, includes_originals: samples.size > 0, groups,
    },
  } as const
}

export async function copyAudit(row: PrivacyEvent, selection: Selection, marked: number[], prompt: string, signal: AbortSignal) {
  const clipboard = navigator.clipboard
  async function prepare() {
    signal.throwIfAborted()
    const samples = await originals(row, selection, signal)
    signal.throwIfAborted()
    const { status, data } = report(row, selection, marked, samples)
    return { status, text: `${prompt}\n${JSON.stringify(data, null, 2)}` } as const
  }
  if (clipboard?.write && typeof ClipboardItem !== 'undefined') {
    // WebKit requires write() in the click handler, before the first network await.
    const result = Promise.resolve().then(prepare)
    const blob = result.then(({ text }) => new Blob([text], { type: 'text/plain' }))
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
