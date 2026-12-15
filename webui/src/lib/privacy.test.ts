import { expect, it } from 'vitest'
import { includesPersonal, batchDraft, isGlobal, presetOf, presets, scopedPolicies, type Config, type Snapshot } from './privacy'

const config: Config = {
  policies: [{ name: 'default', bind: {}, mode: 'enforce', ...presets.strict }],
  destinations: [], retention_days: 7,
}

it('never turns a missing batch selection into a global rule and leaves the baseline intact', () => {
  expect(batchDraft(config, 'models', [], 'standard')).toBeUndefined()
  expect(batchDraft(config, 'provider_ids', ['0'], 'standard')).toBeUndefined()
  expect(batchDraft(config, 'association_ids', [''], 'standard')).toBeUndefined()
  const draft = batchDraft(config, 'models', ['chat', 'chat', 'code'], 'developer')!
  expect(draft.policies).toHaveLength(2)
  expect(draft.policies[0]).toBe(config.policies[0])
  expect(draft.policies[1].bind).toEqual({ models: ['chat', 'code'] })
  expect(isGlobal(draft.policies[1])).toBe(false)
  expect(presetOf({ ...config.policies[0], retention: 'sanitized' })).toBe('customPreset')
})

it('keeps legacy coverage and distinguishes the optional personal categories', () => {
  const policy = { ...config.policies[0], ...presets.standard }
  expect(presetOf(policy)).toBe('standard')
  expect(includesPersonal(policy, 'names')).toBe(false)
  expect(includesPersonal(policy, 'addresses')).toBe(false)
  expect(presetOf({ ...policy, omit_names: undefined, omit_addresses: undefined })).toBe('extended')
  expect(presetOf({ ...policy, omit_addresses: false })).toBe('customPreset')
  expect(includesPersonal({ ...policy, actions: { PERSON: { action: 'block' } } }, 'names')).toBe(true)
})

it('limits a link editor to its own rule and excludes incompatible scopes', () => {
  const rule = config.policies[0]
  const snapshot: Snapshot = {
    version: 1, history: [], destinations: [],
    routes: [{ id: 7, provider_id: 3, provider: 'edge', model: 'chat', enabled: true, backup: true }],
    config: { ...config, policies: [
      rule, { ...rule, name: 'link', bind: { association_ids: [7] } },
      { ...rule, name: 'other', bind: { models: ['code'] } },
      { ...rule, name: 'shared', bind: { association_ids: [7, 8], provider_ids: [3] } },
      { ...rule, name: 'wrong-provider', bind: { provider_ids: [4] } },
    ] },
  }
  const result = scopedPolicies(snapshot, { kind: 'association_ids', id: 7, name: 'edge' })
  expect(result.direct.map(p => p.name)).toEqual(['link'])
  expect(result.related.map(p => p.name)).toEqual(['default', 'shared'])
  expect(result.draft.bind).toEqual({ association_ids: [7] })
})
