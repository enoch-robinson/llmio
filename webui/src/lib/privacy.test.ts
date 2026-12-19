import { expect, it } from 'vitest'
import { includesPersonal, batchDraft, invalidDomains, isGlobal, presetOf, presets, privacyPublishOptions, registeredDomains, removedGapLimits, scopedPolicies, type Config, type Snapshot } from './privacy'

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

it('defaults missing scope to expanded and resets all preset-owned flags in either direction', () => {
  const legacy = { ...config.policies[0], ...presets.basic, credential_scope: undefined }
  expect(presetOf(legacy)).toBe('basic')
  const strict = { ...legacy, ...presets.strict, retention: 'sanitized' }
  const focused = { ...strict, ...presets.recommended }
  expect(presetOf(focused)).toBe('recommended')
  expect(focused).toMatchObject({ credential_scope: 'focused', personal: false, infrastructure: false,
    secrets: true, retention: 'metadata', no_restore: false, omit_names: true, omit_addresses: true })
  expect(presetOf({ ...focused, ...presets.developer })).toBe('developer')
  expect(batchDraft(config, 'models', ['chat'], 'recommended')?.policies.at(-1)).toMatchObject(presets.recommended)
})

it('negotiates support against the published snapshot for replacements, batch appends and rollbacks', () => {
  const restricted: Config = { ...config, policies: [...config.policies, {
    ...config.policies[0], name: 'pictures', unchecked_domains: ['office'], allow_unchecked: ['image'],
  }] }
  const snapshot: Snapshot = { config, destinations: [], history: [], routes: [], version: 7 }
  const current = { ...snapshot, config: restricted }
  const batch = batchDraft(restricted, 'models', ['chat'], 'recommended')!
  for (const payload of [{ config: restricted }, { config: batch }, { config }, { rollback: 4 }]) {
    expect(JSON.parse(privacyPublishOptions(snapshot, payload).body)).toEqual(payload)
    const options = privacyPublishOptions(current, payload)
    expect(options.headers).toEqual({ 'If-Match': '"7"' })
    expect(JSON.parse(options.body)).toEqual({ ...payload, supports_unchecked_domains: true })
  }
  expect(removedGapLimits(restricted, batch)).toEqual([])
  expect(removedGapLimits(restricted, config)).toEqual([])
  expect(removedGapLimits(restricted, { ...config, policies: [
    { ...restricted.policies[1], name: 'renamed', unchecked_domains: [] }, config.policies[0],
  ] })).toEqual(['renamed'])
})

it('does not authorize stale, missing or empty trusted destinations', () => {
  const endpoint = { provider_id: 3, base_url: 'https://example.org', protocol: 'chat', domain: 'office' }
  const trusted = { ...config, destinations: [endpoint] }
  const domains = registeredDomains(trusted, [endpoint])
  const stale = registeredDomains(trusted, [{ ...endpoint, proxy_hash: 'changed' }])
  const policy = { ...config.policies[0], domains: ['office'] }
  expect(invalidDomains(policy, domains)).toBe(false)
  expect(invalidDomains(policy, stale)).toBe(true)
  expect(invalidDomains({ ...policy, unchecked_domains: ['missing'] }, domains)).toBe(true)
  expect(invalidDomains({ ...policy, actions: { TOKEN: { action: 'trusted_only', domains: [] } } }, domains)).toBe(true)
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
