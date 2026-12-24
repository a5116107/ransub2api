import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '../../client'
import { sourceMonitoringCommand, readProcurementSourceMonitoring } from '../procurementSources'
import type { ProcurementPreview } from '../procurementCatalog'
import { previewProcurementManagement, saveProcurementManagement } from '../procurementCatalog'
import { sourceTrafficFixture } from './sourceTraffic.fixture'
import { upstreamCacheResult, upstreamMessagesCacheResult } from '@/api/__tests__/upstreamCacheProbe.fixture'
import { modelTraceScheduledFixture } from '@/api/__tests__/modelTrace.fixture'
import { listProcurementClaims, listProcurementSources, reviewProcurementRegistration, getProcurementSource, createProcurementSource, validProcurementSourceMapping, validProcurementSourcePage, setProcurementSourceEnabled, deleteProcurementSource, getUpstreamGroupCatalog, validUpstreamGroupCatalog, validProcurementSourceEvidence, validProcurementUnitQuote, type ProcurementSourceUnitQuote, type ProcurementSourceEvidence, type UpstreamGroupCatalogView, type ProcurementSourceMapping } from '../procurementSources'

vi.mock('../../client', () => ({ apiClient: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }))
export const sourceFixture = (): ProcurementSourceMapping => ({
  id: 1, site_id: 2, site_code: 'supplier-a', site_name: 'Supplier A', site_revision: 3, platform: 'openai',
  source_group_id: 4, source_group_enabled: true, source_group_revision: 2, external_group_id: '9007199254740993', external_group_name: 'Group A',
  local_group_id: 7, local_group_name: 'Local source', local_group_platform: 'openai', local_group_status: 'active', local_group_deleted: false,
  account_id: 9, account_name: 'Route A', account_platform: 'openai', account_status: 'active', account_deleted: false, in_local_group: true,
  enabled: true, revision: 1, updated_at: '2026-11-28T00:00:00Z', conclusion: 'pending_verification', reasons: ['fixed_group_selection_unverified'],
  route_identity: 'current', source_identity: 'declared', fixed_group_selection: 'unverified', dispatchable: false
})
const page = () => ({ version: 1, observed_at: '2026-11-28T00:00:00Z', items: [sourceFixture()], total: 1, page: 1, page_size: 20 })
const quotation = (): UpstreamGroupCatalogView => ({ version: 1, account_id: 9, platform: 'openai', user_id: 7, observed_at: '2026-11-28T00:00:00Z', catalog: {
  version: 1, provider: 'new_api', scope: 'management_user', status: 'ok', attempted_at: '2026-11-28T00:00:00Z', received_at: '2026-11-28T00:00:00Z', fresh_until: '2026-11-28T01:00:00Z', groups: [{ id: 'vip', name: 'VIP', personal_rate: 0, public_rate: 0.5 }], changes: []
}, impact: { sources: [], products: [], truncated: false } })
beforeEach(() => vi.resetAllMocks())
afterEach(() => vi.restoreAllMocks())

describe('saved-authority manual confirmation transport', () => {
  it('requests expanded sources explicitly, without widening the legacy request shape', async () => {
    vi.mocked(apiClient.post).mockResolvedValue({ data: { version: 7 } })
    const signal = new AbortController().signal
    await previewProcurementManagement(2, 'sources', signal)
    expect(apiClient.post).toHaveBeenCalledWith('/admin/upstream-procurement/products/2/management/preview', { version: 2, prepare_auto: true, discover_sources: true }, { signal })
  })
  it.each(['saved', 'reconcile'] as const)('keeps %s previews distinct on the existing endpoint', async mode => {
    vi.mocked(apiClient.post).mockResolvedValue({ data: { version: mode === 'saved' ? 3 : 4 } })
    const signal = new AbortController().signal
    await previewProcurementManagement(2, mode, signal)
    expect(apiClient.post).toHaveBeenCalledWith('/admin/upstream-procurement/products/2/management/preview', mode === 'saved' ? { review_saved: true } : { reconcile_saved: true }, { signal })
  })
  it('sends the short-lived confirmation without submitting account scopes or computed verdicts', async () => {
    vi.mocked(apiClient.put).mockResolvedValue({ data: { version: 2 } })
    const signal = new AbortController().signal
    const command = { version: 3 as const, mode: 'reconcile' as const, expected_revision: 1, observed_at: '2026-12-05T00:00:00Z', fingerprint: 'a'.repeat(64) }
    await saveProcurementManagement(2, command, signal)
    expect(apiClient.put).toHaveBeenCalledWith('/admin/upstream-procurement/products/2/management', command, { signal })
  })
})

function monitoringFixture(): ProcurementPreview {
  const observed = new Date().toISOString(), until = new Date(Date.now() + 60000).toISOString()
  const command = sourceMonitoringCommand(sourceFixture(), evidenceFixture().models.entries[0]!, true)
  return { catalog: { version: 1, revision: 0, buckets: [] }, gaps: [], observed_at: observed, results: [{ ...command.requests[0]!, state: 'not_configured', applicability: 'excluded', rate_source: 'unavailable', effective_rate: null, bucket: null, qualification: 'not_evaluated',
    source_observation: { version: 1, ...command.source_mapping!, state: 'matching', selection: 'supplier_declared', valid_until: until, dispatchable: false },
    quality_evidence: { version: 1, status: 'not_configured', reason: 'quality_not_configured', model_identity: 'unknown', evaluated_at: observed, valid_until: null, rule_count: 0, confirmed_rules: 0, other_scope_rules: 0, samples: 0, valid_samples: 0, rules: [] },
    availability_evidence: { version: 1, status: 'not_configured', reason: 'availability_not_configured', evaluated_at: observed, valid_until: null, rule_count: 0, confirmed_rules: 0 }
  }] }
}

describe('native Messages source declarations', () => {
  it.each(['', 'level', 'budget'] as const)('carries the exact Gemini %s scope without borrowing other protocols', async mode => {
    const evidence = evidenceFixture(), item = sourceFixture()
    const entry = { ...evidence.models.entries[0]!, protocol: 'gemini_http', capability: 'text' as const, service_tier: 'unspecified', reasoning_effort: mode === 'level' ? 'high' : 'unspecified',
      ...(mode ? { thinking_mode: mode } : {}), ...(mode === 'budget' ? { thinking_budget: -1 } : {}), protocol_options: 'a'.repeat(64) }
    evidence.models.entries = [entry]
    expect(validProcurementSourceEvidence(evidence)).toBe(true)
    const command = sourceMonitoringCommand(item, entry, true)
    expect(command.requests[0]!.scope).toMatchObject({ version: 2, protocol: 'gemini_http', protocol_options: entry.protocol_options })
    const data = monitoringFixture()
    data.results[0]!.scope = command.requests[0]!.scope
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    expect((await readProcurementSourceMonitoring(item, entry, true)).result.scope).toEqual(command.requests[0]!.scope)
    for (const patch of [{ protocol_options: undefined }, { service_tier: 'priority' }, { speed: 'fast' }, { thinking_mode: 'adaptive' }, { thinking_mode: 'level', thinking_budget: 2 }, { thinking_mode: 'budget', thinking_budget: -2 }, { capability: 'client_function' }, { include_encrypted_content: true }, { model: 'other?model' }, { model: '...' }, { model: 'x'.repeat(129) }]) {
      evidence.models.entries = [{ ...entry, ...patch } as typeof entry]
      expect(validProcurementSourceEvidence(evidence), JSON.stringify(patch)).toBe(false)
    }
  })
  it.each(['standard', 'fast'] as const)('preserves explicit %s speed and version in the original monitoring request', async speed => {
    const evidence = evidenceFixture(), item = sourceFixture()
    const entry = { ...evidence.models.entries[0]!, protocol: 'messages_http', capability: 'text' as const, service_tier: 'unspecified', speed, protocol_options: 'a'.repeat(64) }
    evidence.models.entries = [entry]
    expect(validProcurementSourceEvidence(evidence)).toBe(true)
    const command = sourceMonitoringCommand(item, entry, true)
    expect(command.requests[0]!.scope).toMatchObject({ version: 6, speed, service_tier: 'unspecified' })
    const data = monitoringFixture()
    data.results[0]!.scope = command.requests[0]!.scope
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const result = await readProcurementSourceMonitoring(item, entry, true)
    expect(result.result.scope).toEqual(command.requests[0]!.scope)
    for (const bad of [null, '', 'FAST', 'priority', true]) {
      evidence.models.entries = [{ ...entry, speed: bad } as typeof entry]
      expect(validProcurementSourceEvidence(evidence), String(bad)).toBe(false)
    }
    evidence.models.entries = [{ ...entry, protocol: 'responses_http' }]
    expect(validProcurementSourceEvidence(evidence)).toBe(false)
  })
  it.each(['disabled', 'adaptive', 'enabled'] as const)('carries the exact %s thinking and protocol options to the original preview', async mode => {
    const evidence = evidenceFixture(), item = sourceFixture()
    const entry = { ...evidence.models.entries[0]!, protocol: 'messages_http', capability: 'text' as const, reasoning_effort: 'high', service_tier: 'unspecified',
      thinking_mode: mode, ...(mode === 'enabled' ? { thinking_budget: 2048 } : {}), protocol_options: 'a'.repeat(64) }
    evidence.models.entries = [entry]
    expect(validProcurementSourceEvidence(evidence)).toBe(true)
    for (const stream of [false, true]) {
      const command = sourceMonitoringCommand(item, entry, stream)
      expect(command.requests[0]!.scope).toMatchObject({ version: 2, protocol: 'messages_http', stream, thinking_mode: mode, protocol_options: entry.protocol_options })
      if (mode === 'enabled') expect(command.requests[0]!.scope.thinking_budget).toBe(2048)
    }
    const data = monitoringFixture()
    data.results[0]!.scope = sourceMonitoringCommand(item, entry, true).requests[0]!.scope
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const result = await readProcurementSourceMonitoring(item, entry, true)
    expect(result.result.scope).toEqual(data.results[0]!.scope)
    expect(result.result.qualification).toBe('not_evaluated')
  })
  it.each([
    { thinking_mode: null }, { thinking_mode: 'unknown' }, { thinking_budget: 2048 },
    { protocol_options: 'ABCDEF'.repeat(10) }, { protocol_options: undefined },
    { capability: 'client_function' }, { reasoning_summary: 'auto' }, { service_tier: 'priority' }
  ])('rejects an incoherent native declaration: %j', patch => {
    const evidence = evidenceFixture()
    evidence.models.entries = [{ ...evidence.models.entries[0]!, protocol: 'messages_http', capability: 'text', service_tier: 'unspecified', protocol_options: 'a'.repeat(64), ...patch } as typeof evidence.models.entries[number]]
    expect(validProcurementSourceEvidence(evidence)).toBe(false)
  })
  it('keeps legacy native declarations unknown, rather than asserting complete scope', () => {
    const evidence = evidenceFixture()
    evidence.models.entries[0]!.protocol = 'messages_http'
    evidence.models.entries[0]!.conclusion = 'unknown'
    expect(validProcurementSourceEvidence(evidence)).toBe(true)
    evidence.models.entries[0]!.conclusion = 'covered'
    expect(validProcurementSourceEvidence(evidence)).toBe(false)
  })
})

describe('registered-source behavioral fingerprint history', () => {
  it.each(['matching', 'different', 'not-observed', 'expired', 'unknown'])('reads %s without invoking detection or awarding eligibility', async scenario => {
    const data = monitoringFixture(), entry = { ...evidenceFixture().models.entries[0]!, service_tier: 'unspecified', reasoning_effort: 'low' }
    const { run, validity } = modelTraceScheduledFixture()
    run.requested_model = entry.model
    validity.evaluated_at = data.observed_at
    run.observed_at = run.finished_at = new Date(Date.parse(data.observed_at) - 1000).toISOString()
    validity.valid_until = new Date(Date.parse(run.observed_at) + 3600000).toISOString()
    if (scenario === 'unknown' || scenario === 'expired') { validity.state = 'unknown'; validity.reason = scenario === 'expired' ? 'measurement_expired' : 'measurement_unconfirmed' }
    if (scenario === 'different') entry.reasoning_effort = 'high'
    const row = data.results[0]!
    row.scope = sourceMonitoringCommand(sourceFixture(), entry, true).requests[0]!.scope
    row.modeltrace_observation = scenario === 'not-observed' ? { version: 1, status: 'not_observed', scope_status: 'unknown' } : {
      version: 1, status: 'historical', scope_status: scenario === 'different' ? 'different' : 'matching', plan_id: 2, result_id: 3, started_at: run.observed_at, finished_at: run.finished_at, run, validity }
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const read = await readProcurementSourceMonitoring(sourceFixture(), entry, true)
    expect(read.result.modeltrace_observation?.status).toBe(scenario === 'not-observed' ? 'not_observed' : 'historical')
    expect(read.result.qualification).toBe('not_evaluated')
    expect(apiClient.post).toHaveBeenCalledTimes(1)
  })
  it.each(['scope', 'identity', 'future-version', 'time', 'unconfirmed-source'])('rejects contradictory %s evidence', async scenario => {
    const data = monitoringFixture(), entry = { ...evidenceFixture().models.entries[0]!, service_tier: 'unspecified', reasoning_effort: 'low' }, { run, validity } = modelTraceScheduledFixture()
    validity.evaluated_at = data.observed_at; run.requested_model = entry.model
    run.observed_at = run.finished_at = new Date(Date.parse(data.observed_at) - 1000).toISOString()
    validity.valid_until = new Date(Date.parse(run.observed_at) + 3600000).toISOString()
    const row = data.results[0]!
    row.scope = sourceMonitoringCommand(sourceFixture(), entry, true).requests[0]!.scope
    row.modeltrace_observation = { version: 1, status: 'historical', scope_status: 'matching', plan_id: 2, result_id: 3, started_at: run.observed_at, finished_at: run.finished_at, run, validity }
    if (scenario === 'scope') entry.reasoning_effort = 'high'
    if (scenario === 'identity') Object.assign(validity, { identity: 'verified' })
    if (scenario === 'future-version') validity.version = 2
    if (scenario === 'time') validity.evaluated_at = 'invalid'
    if (scenario === 'unconfirmed-source') Object.assign(row.source_observation!, { state: 'source_unavailable', reason: 'mapping_paused', valid_until: null })
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    await expect(readProcurementSourceMonitoring(sourceFixture(), entry, true)).rejects.toThrow()
  })
})

describe('registered-source cache history', () => {
  it.each(['standard', 'fast'] as const)('reads current %s cache evidence without borrowing a different speed', async speed => {
    const data = monitoringFixture(), item = sourceFixture(), run = upstreamMessagesCacheResult()
    const entry = { ...evidenceFixture().models.entries[0]!, protocol: 'messages_http', capability: 'text' as const,
      service_tier: 'standard_only', reasoning_effort: 'unspecified', thinking_mode: 'disabled', protocol_options: 'a'.repeat(64), speed }
    const at = new Date(Date.parse(data.observed_at) - 1000).toISOString()
    run.account_id = item.account_id; run.settings.model = entry.model; run.settings.speed = speed
    run.started_at = run.finished_at = at
    run.rounds.forEach(round => {
      round.started_at = round.finished_at = at
      Object.assign(round.scope!, { version: 6, speed })
    })
    data.results[0]!.scope = sourceMonitoringCommand(item, entry, true).requests[0]!.scope
    Object.assign(data.results[0]!, { cache_probe_observation: { version: 1, status: 'historical', scope_status: 'matching', plan_id: 2, result_id: 3,
      started_at: at, finished_at: at, run, validity: { version: 1, evaluated_at: data.observed_at, route: { status: 'matching', reason: 'route_matches' } } } })
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const read = await readProcurementSourceMonitoring(item, entry, true)
    expect(read.result.cache_probe_observation?.scope_status).toBe('matching')
    expect(read.result.cache_probe_observation?.run?.token_hit_rate).toBe(.8)
    expect(read.result.qualification).toBe('not_evaluated')
    expect(read.result.source_observation?.dispatchable).toBe(false)
    for (const wrongSpeed of ['', speed === 'standard' ? 'fast' : 'standard']) {
      run.rounds.forEach(round => Object.assign(round.scope!, { version: wrongSpeed ? 6 : 2, speed: wrongSpeed || undefined }))
      run.settings.speed = wrongSpeed || undefined
      await expect(readProcurementSourceMonitoring(item, entry, true)).rejects.toThrow('Invalid source cache observation')
    }
  })
  it.each(['matching', 'different', 'unknown', 'legacy-route', 'measured-miss', 'deferred', 'not-observed', 'invalid-record'])('keeps %s evidence historical and read-only', async scenario => {
    const data = monitoringFixture(), entry = { ...evidenceFixture().models.entries[0]!, service_tier: 'unspecified', reasoning_effort: 'unspecified' }, run = upstreamCacheResult()
    run.account_id = sourceFixture().account_id; run.settings.model = entry.model
    const at = new Date(Date.parse(data.observed_at) - 1000).toISOString()
    run.started_at = run.finished_at = at; run.rounds.forEach(round => { round.started_at = round.finished_at = at })
    data.results[0]!.scope = sourceMonitoringCommand(sourceFixture(), entry, true).requests[0]!.scope
    const cache = { version: 1, status: 'historical', scope_status: 'matching', plan_id: 2, result_id: 3, started_at: at, finished_at: at, run,
      validity: { version: 1, evaluated_at: data.observed_at, route: { status: 'matching', reason: 'route_matches' } } }
    if (scenario === 'different') cache.scope_status = 'different'
    if (scenario === 'unknown') { cache.scope_status = 'unknown'; cache.validity.route = { status: 'unknown', reason: 'route_not_observed' } }
    if (scenario === 'legacy-route') cache.validity.route = { status: 'unknown', reason: 'route_not_observed' }
    if (scenario === 'measured-miss') { run.rounds.forEach(round => Object.assign(round.cache!, { hit: false, read_tokens: 0, read_ratio: 0 })); Object.assign(run, { verdict: 'no_hit_observed', request_hit_rate: 0, token_hit_rate: 0 }) }
    if (scenario === 'deferred') { Object.assign(run, { status: 'deferred', reason: 'budget_deferred', verdict: 'insufficient', rounds: [], observed_warm_rounds: 0, route_continuity: 'not_observed', cold_baseline: 'not_observed', request_hit_rate: null, token_hit_rate: null }); cache.scope_status = 'unknown'; cache.validity.route = { status: 'unknown', reason: 'route_not_observed' } }
    Object.assign(data.results[0]!, { cache_probe_observation: scenario === 'not-observed' || scenario === 'invalid-record' ? { version: 1, status: scenario === 'not-observed' ? 'not_observed' : 'invalid_record', scope_status: 'unknown' } : cache })
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const read = await readProcurementSourceMonitoring(sourceFixture(), entry, true)
    expect(read.result.qualification).toBe('not_evaluated')
    expect(read.result.source_observation?.dispatchable).toBe(false)
    expect(apiClient.post).toHaveBeenCalledTimes(1)
  })
  it.each(['foreign-account', 'foreign-model', 'future-read', 'bad-route', 'inflated-run', 'unconfirmed-source'])('rejects %s without treating retained cache history as current supply', async scenario => {
    const data = monitoringFixture(), entry = evidenceFixture().models.entries[0]!, run = upstreamCacheResult()
    run.account_id = sourceFixture().account_id; run.settings.model = entry.model
    const row = data.results[0]!
    const cache = { version: 1, status: 'historical', scope_status: 'different', plan_id: 2, result_id: 3, started_at: run.started_at, finished_at: run.finished_at, run,
      validity: { version: 1, evaluated_at: data.observed_at, route: { status: 'unknown', reason: 'route_not_observed' } } }
    Object.assign(row, { cache_probe_observation: cache })
    if (scenario === 'foreign-account') run.account_id++
    if (scenario === 'foreign-model') run.settings.model = 'different-model'
    if (scenario === 'future-read') cache.validity.evaluated_at = new Date(Date.parse(data.observed_at) + 10000).toISOString()
    if (scenario === 'bad-route') cache.validity.route = { status: 'matching', reason: 'route_changed' }
    if (scenario === 'inflated-run') run.token_hit_rate = .99
    if (scenario === 'unconfirmed-source') {
      Object.assign(row.source_observation!, { state: 'source_unavailable', reason: 'mapping_paused', valid_until: null })
      delete row.quality_evidence; delete row.availability_evidence
    }
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    await expect(readProcurementSourceMonitoring(sourceFixture(), entry, true)).rejects.toThrow()
  })
})

function toolMonitoringFixture() {
  const entry = { ...evidenceFixture().models.entries[0]!, service_tier: 'unspecified', reasoning_effort: 'low', include_encrypted_content: true }
  const data = monitoringFixture(), r = data.results[0]!, at = new Date(Date.parse(data.observed_at) - 1000).toISOString()
  r.scope = sourceMonitoringCommand(sourceFixture(), entry, true).requests[0]!.scope
  r.tool_call_observation = { version: 1, status: 'historical', plan_id: 2, result_id: 3, started_at: at, finished_at: at,
    probe: { version: 1, status: 'pass', reason: 'completed', model: 'mapped-model', protocol: 'responses_http', token_budget: 1024, observed_tokens: 24, arguments_verified: true, result_verified: true,
      rounds: Array.from({ length: 2 }, () => ({ http_status: 200, latency_ms: 20, input_tokens: 10, output_tokens: 2, cached_tokens: null })),
      scope: { version: 1, template: 'add_numbers_v1', model: 'mapped-model', protocol: 'responses_http', reasoning_effort: 'low', stream: true, max_output_tokens: 512 } },
    validity: { version: 1, status: 'matching', reason: 'historical_only', evaluated_at: data.observed_at } }
  return { data, r, entry, tool: r.tool_call_observation }
}

describe('exact saved source monitoring identity', () => {
  it.each(['valid', 'cache-valid', 'cache-function-http', 'cache-function-ws', 'cache-unknown', 'cache-false-pass', 'no-product', 'old-product', 'wrong-product', 'wrong-mapping', 'wrong-source-group', 'old-gates', 'missing-gate', 'false-total', 'false-pass', 'extra-gate', 'expired-source', 'private-source', 'inconsistent-evidence', 'user-sale', 'draft', 'false-candidate-fail', 'false-candidate-unknown', 'source-rejected'])('validates the complete registered-source product intersection: %s', async mode => {
    const item = sourceFixture(), entry = evidenceFixture().models.entries[0]!, data = monitoringFixture(), row = data.results[0]!
    if (mode.startsWith('cache-function-')) { entry.capability = 'client_function'; entry.protocol = mode.endsWith('-ws') ? 'responses_ws_v2' : 'responses_http'; row.scope = sourceMonitoringCommand(item, entry, true).requests[0]!.scope }
    row.source_observation!.reason = 'source_scope_matching'
    const until = new Date(Date.parse(data.observed_at) + 30000).toISOString()
    const product: NonNullable<typeof row.product_procurement> = {
      version: 3, group_id: 42, policy_revision: 1, price_basis: 'group_default', default_d: 0, threshold: 0, state: 'constraints_passed', price_class: 'admitted',
      candidate: { in_product: false, source_state: 'pass' }, price_valid_until: until,
      account_controls: { version: 1, state: 'pass', reason: 'account_controls_passed', evaluated_at: data.observed_at, valid_until: until },
      answer_quality: { version: 1, required: false, state: 'not_required' }, availability: { version: 1, required: false, state: 'not_required' },
      source_observation: structuredClone(row.source_observation!), source_approval: { version: 1, mapping_id: item.id, local_group_id: item.local_group_id, state: 'pass' },
      evaluated_gates: { version: 6, state: 'pass', reason: 'all_evaluated_gates_passed', passed_gates: 4, required_gates: 4, evaluated_at: data.observed_at, valid_until: until, gates: [
        { key: 'price', state: 'pass', reason: 'price_constraints_passed', valid_until: until },
        { key: 'account_controls', state: 'pass', reason: 'account_controls_passed', valid_until: until },
        { key: 'source_registration', state: 'pass', reason: 'source_registration_passed', valid_until: row.source_observation!.valid_until },
        { key: 'source_group', state: 'pass', reason: 'source_group_passed', valid_until: until }
      ] }
    }
    row.product_procurement = product
    if (mode.startsWith('cache-')) {
      const state = mode === 'cache-unknown' ? 'unknown' : 'pass'
      product.cache = { version: 1, state, reason: state === 'pass' ? 'cache_passed' : 'cache_unavailable', requirement: { mode: 'current_probe', min_token_hit_rate: 0.8, min_warm_rounds: 2 }, evidence: state === 'unknown' ? null : { version: 1, account_id: row.account_id, scope: { ...row.scope }, state: 'current', reason: 'observation_current', source: 'synthetic_upstream_reported_usage', evaluated_at: data.observed_at, valid_until: until, plan_id: 5, result_id: 51, warm_rounds: 2, token_hit_rate: mode === 'cache-false-pass' ? 0.79 : 0.8, request_hit_rate: 1 } }
      const gates = product.evaluated_gates!
      gates.version = 10; gates.required_gates++; if (state === 'pass') gates.passed_gates++
      gates.gates!.push({ key: 'cache', state, reason: product.cache.reason, valid_until: state === 'unknown' ? null : until })
      if (state === 'unknown') { gates.state = state; gates.reason = product.cache.reason }
    }
    if (mode === 'no-product') delete row.product_procurement
    if (mode === 'old-product') product.version = 2
    if (mode === 'false-candidate-fail') product.candidate!.source_state = 'fail'
    if (mode === 'false-candidate-unknown') product.candidate!.source_state = 'unknown'
    if (mode === 'wrong-product') product.group_id++
    if (mode === 'wrong-mapping') product.source_observation!.id++
    if (mode === 'wrong-source-group') product.source_approval!.local_group_id++
    if (mode === 'old-gates') product.evaluated_gates!.version = 5
    if (mode === 'missing-gate') product.evaluated_gates!.gates!.pop()
    if (mode === 'false-total') product.evaluated_gates!.passed_gates--
    if (mode === 'false-pass') product.source_approval!.state = 'fail'
    if (mode === 'extra-gate') product.evaluated_gates!.gates!.push({ ...product.evaluated_gates!.gates![0]! })
    if (mode === 'expired-source') row.source_observation!.valid_until = data.observed_at
    if (mode === 'private-source') Object.assign(product.source_observation!, { api_key: 'private-fixture' })
    if (mode === 'inconsistent-evidence') product.answer_quality = { version: 1, required: true, state: 'pass' }
    if (mode === 'user-sale') product.sale_user_id = 17
    if (mode === 'draft') Object.assign(data, { policy_draft: {} })
    if (mode === 'source-rejected') {
      product.source_approval!.state = 'fail'
      Object.assign(product.evaluated_gates!, { state: 'fail', reason: 'source_group_failed', passed_gates: 3 })
      Object.assign(product.evaluated_gates!.gates![3]!, { state: 'fail', reason: 'source_group_failed' })
    }
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const read = readProcurementSourceMonitoring(item, entry, true, undefined, 42)
    if (['valid', 'source-rejected', 'cache-valid', 'cache-function-http', 'cache-function-ws', 'cache-unknown'].includes(mode)) await expect(read).resolves.toBeTruthy()
    else await expect(read).rejects.toThrow()
    expect(apiClient.post).toHaveBeenCalledWith('/admin/upstream-procurement/preview', expect.objectContaining({ product_group_id: 42, evaluate_candidate: true, source_mapping: expect.objectContaining({ id: item.id }) }), { signal: undefined })
  })

  it.each(['catalog_unavailable', 'model_not_exact', 'provider_mismatch', 'unsupported_scope', 'invalid_catalog'].flatMap(status =>
    ['ceiling', 'reference', 'partial', 'absent', 'invalid', 'conflict'].map(contract => ({ status, contract }))))('keeps supplier $contract separate from unavailable local prices: $status', ({ status, contract }) => {
    const quote = { version: 1, status, currency: 'USD', unit: 'per_1m_tokens_base_context', baseline_hash: '', catalog_updated_at: null,
      expires_at: '2026-11-28T00:10:00Z', effective_group_rate: .5, components: [], pending: ['supplier_baseline_unverified', 'supplier_components_unverified', 'other_components_unreviewed'],
      reference_comparison: { version: 2, state: 'not_compared', coverage: { context: 'all', cache_retention: 'all', extra_fees: 'none' },
        components: ['input', 'output', 'cache_read', 'cache_write'].map(code => ({ code, state: 'catalog_unavailable', supplier_price: '0', catalog_price: null })) } }
    const comparison = quote.reference_comparison
    if (['reference', 'partial', 'absent', 'invalid'].includes(contract)) {
      comparison.version = 1
      Reflect.deleteProperty(comparison, 'coverage')
    }
    if (contract === 'partial') Object.assign(comparison.components[3]!, { supplier_price: null, state: 'not_declared' })
    if (['absent', 'invalid', 'conflict'].includes(contract)) {
      comparison.state = contract === 'absent' ? 'not_declared' : contract
      comparison.components = []
    }
    expect(validProcurementUnitQuote(quote)).toBe(true)
    const evidence = evidenceFixture()
    evidence.selection.effective_group_rate = .5
    Object.assign(evidence.models.entries[0]!, { conclusion: 'covered', group_rate_applies: true, unit_quote: quote })
    expect(validProcurementSourceEvidence(evidence)).toBe(true)
    const expired = structuredClone(evidence)
    expired.models.entries[0]!.unit_quote!.expires_at = expired.assessed_at
    expect(validProcurementSourceEvidence(expired)).toBe(false)
    const foreignRate = structuredClone(evidence)
    foreignRate.models.entries[0]!.unit_quote!.effective_group_rate = .9
    expect(validProcurementSourceEvidence(foreignRate)).toBe(false)
    for (const state of ['matched', 'within_ceiling', 'partial']) {
      const falsePass = structuredClone(quote)
      falsePass.reference_comparison.state = state
      expect(validProcurementUnitQuote(falsePass)).toBe(false)
    }
    if (comparison.components.length) {
      for (const property of ['code', 'state', 'supplier_price', 'catalog_price']) {
        const missing = structuredClone(quote)
        Reflect.deleteProperty(missing.reference_comparison.components[0]!, property)
        expect(validProcurementUnitQuote(missing)).toBe(false)
      }
      const falsePrice = structuredClone(quote)
      Object.assign(falsePrice.reference_comparison.components[0]!, { catalog_price: '0', state: 'within_ceiling' })
      expect(validProcurementUnitQuote(falsePrice)).toBe(false)
      const repeated = structuredClone(quote)
      repeated.reference_comparison.components[1]!.code = 'input'
      expect(validProcurementUnitQuote(repeated)).toBe(false)
      const privateField = structuredClone(quote)
      Object.assign(privateField.reference_comparison.components[0]!, { api_key: 'private-fixture' })
      expect(validProcurementUnitQuote(privateField)).toBe(false)
    }
  })
  it('keeps declared function traffic scope separate and does not borrow fixed-template tool samples', async () => {
    const entry = { ...evidenceFixture().models.entries[0]!, capability: 'client_function' as const }
    const command = sourceMonitoringCommand(sourceFixture(), entry, true)
    expect(command.requests[0]!.scope).toMatchObject({ version: 5, capability: 'client_function' })
    const data = monitoringFixture(), r = data.results[0]!
    r.scope = command.requests[0]!.scope
    r.traffic_observation = { ...sourceTrafficFixture(data.observed_at), status: 'scope_not_covered' }
    delete r.traffic_observation.stats
    r.tool_call_observation = { version: 1, status: 'scope_not_covered' }
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    await expect(readProcurementSourceMonitoring(sourceFixture(), entry, true)).resolves.toBeTruthy()
    r.traffic_observation = sourceTrafficFixture(data.observed_at)
    await expect(readProcurementSourceMonitoring(sourceFixture(), entry, true)).resolves.toBeTruthy()
    r.traffic_observation = { ...r.traffic_observation, status: 'scope_not_covered' }
    delete r.traffic_observation.stats
    r.tool_call_observation = { version: 1, status: 'not_observed' }
    await expect(readProcurementSourceMonitoring(sourceFixture(), entry, true)).rejects.toThrow()
  })

  it.each(['valid', 'zero-cache', 'unknown-cache', 'interrupted', 'no_samples', 'scope_not_covered', 'query_failed', 'future-version', 'future-time', 'old-mapping', 'wrong-traffic', 'wrong-group', 'fake-identity', 'private', 'counts', 'logical-zero', 'read-exceeds-input', 'ratio', 'wait-zero', 'wait-time', 'output-version', 'transport', 'null'])('checks retained traffic independently without borrowing scope or zero: %s', async mode => {
    const data = monitoringFixture(), row = data.results[0]!, value = sourceTrafficFixture(data.observed_at), s = value.stats!, c = s.raw_cache
    row.traffic_observation = value
    if (mode === 'zero-cache') Object.assign(c, { hit_attempts: 0, read_tokens: 0, token_read_rate: 0, attempt_hit_rate: 0 })
    if (mode === 'unknown-cache') Object.assign(c, { observed_attempts: 0, unknown_attempts: 2, hit_attempts: 0, input_tokens: 0, read_tokens: 0, coverage: 0, token_read_rate: null, attempt_hit_rate: null, latest_sample_at: null })
    if (mode === 'interrupted') Object.assign(s, { succeeded: 0, failed: 0, interrupted: 2, outcome_coverage: 0, confirmed_success_rate: null })
    if (['no_samples', 'scope_not_covered', 'query_failed'].includes(mode)) { value.status = mode as typeof value.status; delete value.stats }
    if (mode === 'future-version') value.version = 2
    if (mode === 'future-time') value.window_until = new Date(Date.parse(data.observed_at) + 1000).toISOString()
    if (mode === 'old-mapping') value.window_from = '2026-11-27T23:59:59Z'
    if (mode === 'wrong-traffic') value.traffic_source = 'account_connection_test'
    if (mode === 'wrong-group') value.supplier_group_status = 'confirmed'
    if (mode === 'fake-identity') value.model_identity = 'verified'
    if (mode === 'private') Object.assign(s, { credential_fingerprint: 'internal-only' })
    if (mode === 'counts') s.failed = 8
    if (mode === 'logical-zero') s.logical_requests = 0
    if (mode === 'read-exceeds-input') c.read_tokens = 1001
    if (mode === 'ratio') c.token_read_rate = 0.9
    if (mode === 'wait-zero') Object.assign(s.waits.first_text, { samples: 0, unknown_samples: 2, coverage: 0 })
    if (mode === 'wait-time') s.waits.first_text.latest_sample_at = new Date(Date.parse(data.observed_at) + 1).toISOString()
    if (mode === 'output-version') s.output.version = 2
    if (mode === 'transport') value.transport = 'ws_turn'
    if (mode === 'null') Object.assign(row, { traffic_observation: null })
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const read = readProcurementSourceMonitoring(sourceFixture(), evidenceFixture().models.entries[0]!, true)
    if (['valid', 'zero-cache', 'unknown-cache', 'interrupted', 'no_samples', 'scope_not_covered', 'query_failed'].includes(mode)) expect((await read).result.qualification).toBe('not_evaluated')
    else await expect(read).rejects.toThrow('Invalid source traffic observation')
  })
  it.each([
    { hit_attempts: 0, attempt_hit_rate: 0 }, { read_tokens: 0, token_read_rate: 0 },
    { hit_attempts: 0, read_tokens: 0, token_read_rate: 1e-12, attempt_hit_rate: 0 },
    { observed_attempts: 2, unknown_attempts: 0, coverage: 1, attempt_hit_rate: .5, read_tokens: 1000, token_read_rate: 1 },
  ])('does not promote contradictory hit counts in source monitoring: %j', async change => {
    const data = monitoringFixture(), traffic = sourceTrafficFixture(data.observed_at)
    Object.assign(traffic.stats!.raw_cache, change)
    data.results[0]!.traffic_observation = traffic
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    await expect(readProcurementSourceMonitoring(sourceFixture(), evidenceFixture().models.entries[0]!, true)).rejects.toThrow('Invalid source traffic observation')
  })
  it('accepts only a historical sample of the fixed tool scope, preserving mapped model and no admission', async () => {
    const { data, r, entry } = toolMonitoringFixture()
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    expect((await readProcurementSourceMonitoring(sourceFixture(), entry, true)).result.tool_call_observation?.status).toBe('historical')
    expect((await readProcurementSourceMonitoring(sourceFixture(), entry, true)).result.qualification).toBe('not_evaluated')
    Object.assign(r, { tool_call_observation: { version: 1, status: 'not_observed' } })
    expect((await readProcurementSourceMonitoring(sourceFixture(), entry, true)).result.tool_call_observation?.status).toBe('not_observed')
  })
  it.each(['valid', 'expired', 'old-server', 'longer', 'mismatch', 'future', 'wrong-finish', 'wrong-status', 'zero', 'negative', 'fractional', 'paused', 'null'])('validates an independent frozen tool lifetime: %s', async mode => {
    const { data, entry, tool } = toolMonitoringFixture(), p = tool.probe!, v = tool.validity!
    Object.assign(p, { valid_for_seconds: 60, rule_version: tool.started_at })
    v.freshness = { status: 'within_window', valid_for_seconds: 60, observed_at: tool.finished_at!, expires_at: new Date(Date.parse(tool.finished_at!) + 60000).toISOString() }
    if (mode === 'expired') {
      const at = new Date(Date.parse(data.observed_at) - 60000).toISOString()
      Object.assign(tool, { started_at: at, finished_at: at }); p.rule_version = at
      Object.assign(v.freshness, { observed_at: at, expires_at: data.observed_at, status: 'expired' })
    }
    if (mode === 'old-server') delete v.freshness
    if (mode === 'longer') v.freshness!.expires_at = new Date(Date.parse(v.freshness!.expires_at) + 1000).toISOString()
    if (mode === 'mismatch') v.freshness!.valid_for_seconds = 120
    if (mode === 'future') v.freshness!.observed_at = new Date(Date.parse(data.observed_at) + 1000).toISOString()
    if (mode === 'wrong-finish') tool.finished_at = data.observed_at
    if (mode === 'wrong-status') v.freshness!.status = 'expired'
    if (mode === 'zero') p.valid_for_seconds = 0
    if (mode === 'negative') p.valid_for_seconds = -1
    if (mode === 'fractional') p.valid_for_seconds = 60.5
    if (mode === 'paused') Object.assign(v, { status: 'unknown', reason: 'rule_paused' })
    if (mode === 'null') Object.assign(v, { freshness: null })
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const read = readProcurementSourceMonitoring(sourceFixture(), entry, true)
    if (['valid', 'expired', 'old-server'].includes(mode)) {
      expect((await read).result.qualification).toBe('not_evaluated')
    } else await expect(read).rejects.toThrow('Invalid source tool observation')
  })
  it.each(['future', 'upgrade', 'retained', 'foreign-model', 'invalid-scope', 'future-sample'])('rejects false or unscoped tool conclusions: %s', async mode => {
    const data = monitoringFixture(), r = data.results[0]!
    const observation = { version: 1, status: 'not_observed', probe: undefined as unknown, finished_at: undefined as unknown }
    if (mode === 'future') observation.version = 2
    if (mode === 'upgrade') observation.status = 'pass'
    if (mode === 'retained') {
      r.source_observation!.state = 'source_unavailable'; r.source_observation!.valid_until = null
      delete r.quality_evidence; delete r.availability_evidence
    }
    if (mode === 'foreign-model') Object.assign(observation, { status: 'historical', probe: { model: 'other-model' } })
    if (mode === 'invalid-scope') Object.assign(observation, { status: 'historical', probe: { model: r.public_model } })
    if (mode === 'future-sample') Object.assign(observation, { status: 'historical', finished_at: '2099-01-01T00:00:00Z' })
    Object.assign(r, { tool_call_observation: observation })
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    await expect(readProcurementSourceMonitoring(sourceFixture(), evidenceFixture().models.entries[0]!, true)).rejects.toThrow()
  })
  it.each([-86400000, 86400000])('validates evidence in the server clock domain, despite client offset %d', async offset => {
    const data = monitoringFixture()
    vi.spyOn(Date, 'now').mockReturnValue(Date.now() + offset)
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const result = await readProcurementSourceMonitoring(sourceFixture(), evidenceFixture().models.entries[0]!, true)
    expect(result.observed_at).toBe(data.observed_at)
    expect(result.result.source_observation?.dispatchable).toBe(false)
  })
  it.each([
    ['source_scope_matching', 'matching'], ['registration_changed', 'mapping_changed'],
    ['mapping_paused', 'source_unavailable'], ['source_group_mismatch', 'source_unavailable'],
    ['quote_expired', 'source_unavailable'], ['models_expired', 'source_unavailable'],
    ['model_scope_not_declared', 'scope_unconfirmed']
  ] as const)('accepts a reason only within its actual state: %s', async (reason, state) => {
    const data = monitoringFixture(), r = data.results[0]!
    Object.assign(r.source_observation!, { reason, state })
    if (state !== 'matching') {
      r.source_observation!.valid_until = null; delete r.quality_evidence; delete r.availability_evidence
    }
    if (state === 'mapping_changed') r.source_observation!.revision++
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    expect((await readProcurementSourceMonitoring(sourceFixture(), evidenceFixture().models.entries[0]!, true)).result.source_observation).toMatchObject({ reason, state })
  })
  it.each(['private-arbitrary-reason', 'source_group_mismatch', null, '', 5])('rejects unknown or contradictory source reasons: %s', async reason => {
    const data = monitoringFixture()
    Object.assign(data.results[0]!.source_observation!, { reason })
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    await expect(readProcurementSourceMonitoring(sourceFixture(), evidenceFixture().models.entries[0]!, true)).rejects.toThrow()
  })
  it('reads existing preview with revisions, exact options, explicit stream and cancellation', async () => {
    const item = sourceFixture(), entry = { ...evidenceFixture().models.entries[0]!, text_verbosity: 'high', reasoning_summary: 'auto', include_encrypted_content: true }
    const command = sourceMonitoringCommand(item, entry, false)
    expect(command.requests[0]!.scope).toMatchObject({ version: 4, stream: false, service_tier: 'priority', reasoning_effort: 'high', text_verbosity: 'high', reasoning_summary: 'auto', include_encrypted_content: true })
    const data = monitoringFixture(); data.results[0]!.scope = command.requests[0]!.scope
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const signal = new AbortController().signal
    expect((await readProcurementSourceMonitoring(item, entry, false, signal)).result.quality_evidence?.status).toBe('not_configured')
    expect(apiClient.post).toHaveBeenCalledWith('/admin/upstream-procurement/preview', command, { signal })
    expect(apiClient.get).not.toHaveBeenCalled()
  })
  it.each(['other-account', 'other-model', 'other-stream', 'other-options', 'other-mapping', 'old-revision', 'old-group', 'old-site', 'wrong-version', 'future-time', 'expired-source', 'dispatch-upgrade', 'qualified', 'product', 'missing-quality', 'missing-availability', 'invalid-quality', 'invalid-availability', 'borrowed-pass', 'null', 'two-results'])('rejects mismatched or malformed monitoring: %s', async mode => {
    const data = monitoringFixture(), r = data.results[0]!, s = r.source_observation!
    if (mode === 'other-account') r.account_id++
    if (mode === 'other-model') r.scope.model = 'other'
    if (mode === 'other-stream') r.scope.stream = false
    if (mode === 'other-options') r.scope.reasoning_summary = 'auto'
    if (mode === 'other-mapping') s.id++
    if (mode === 'old-revision') s.revision++
    if (mode === 'old-group') s.group_revision++
    if (mode === 'old-site') s.site_revision++
    if (mode === 'wrong-version') Object.assign(s, { version: 2 })
    if (mode === 'future-time') { data.observed_at = new Date(Date.now() + 120000).toISOString(); r.quality_evidence!.evaluated_at = data.observed_at; r.availability_evidence!.evaluated_at = data.observed_at }
    if (mode === 'expired-source') s.valid_until = data.observed_at
    if (mode === 'dispatch-upgrade') Object.assign(s, { dispatchable: true })
    if (mode === 'qualified') r.qualification = 'qualified'
    if (mode === 'product') r.product_procurement = {} as never
    if (mode === 'missing-quality') delete r.quality_evidence
    if (mode === 'missing-availability') delete r.availability_evidence
    if (mode === 'invalid-quality') r.quality_evidence!.model_identity = 'verified'
    if (mode === 'invalid-availability') r.availability_evidence!.confirmed_rules = 100
    if (mode === 'borrowed-pass') s.state = 'source_unavailable'
    if (mode === 'two-results') data.results.push(r)
    vi.mocked(apiClient.post).mockResolvedValue({ data: mode === 'null' ? null : data })
    await expect(readProcurementSourceMonitoring(sourceFixture(), evidenceFixture().models.entries[0]!, true)).rejects.toThrow()
  })
  it.each(['mapping_changed', 'source_unavailable', 'scope_unconfirmed'] as const)('accepts a non-matching conclusion only without retained monitoring: %s', async state => {
    const data = monitoringFixture(), r = data.results[0]!
    r.source_observation!.state = state; r.source_observation!.valid_until = null
    if (state === 'mapping_changed') r.source_observation!.revision++
    delete r.quality_evidence; delete r.availability_evidence
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    expect((await readProcurementSourceMonitoring(sourceFixture(), evidenceFixture().models.entries[0]!, true)).result.source_observation!.state).toBe(state)
  })
})

export const evidenceFixture = (): ProcurementSourceEvidence => ({ version: 1, assessed_at: '2026-11-28T00:01:00Z',
  selection: { status: 'supplier_declared', source: 'new_api.management', group_id: '9007199254740993', observed_at: '2026-11-28T00:00:00Z', expires_at: '2026-11-28T01:00:00Z' },
  models: { status: 'declared', source: 'new_api.pricing', source_version: 'v1', observed_at: '2026-11-28T00:00:00Z', expires_at: '2026-11-28T00:10:00Z', entries: [
    { model: 'gpt-fixture', protocol: 'responses_http', service_tier: 'priority', reasoning_effort: 'high', context: 'all', group_rate_applies: false, conclusion: 'excluded' }
  ] }
})

describe('administrator-only source declaration contract', () => {
  const unit = (): ProcurementSourceUnitQuote => ({ version: 1, status: 'estimated', currency: 'USD', unit: 'per_1m_tokens_base_context', baseline_hash: 'a'.repeat(64), catalog_updated_at: '2026-11-28T00:00:00Z', expires_at: '2026-11-28T00:10:00Z', effective_group_rate: 0.5,
    components: [{ code: 'input', status: 'estimated', amount: 1 }, { code: 'output', status: 'estimated', amount: 5 }, { code: 'cache_read', status: 'estimated', amount: 0 }, { code: 'cache_write', status: 'estimated', amount: 1.25 }],
    pending: ['supplier_baseline_unverified', 'supplier_components_unverified', 'other_components_unreviewed'] })
  it.each(['within', 'equal', 'exceeds', 'precision', 'zero', 'partial', 'conflict', 'missing-coverage', 'wrong-coverage', 'extra-coverage', 'missing-component', 'legacy-state', 'false-row', 'false-summary', 'version-string'])('checks complete text ceilings without converting them to exact references: %s', mode => {
    const q = unit()
    const comparison: NonNullable<ProcurementSourceUnitQuote['reference_comparison']> = { version: 2, state: 'within_ceiling', coverage: { context: 'all', cache_retention: 'all', extra_fees: 'none' }, components: ['2', '10', '0', '2.5'].map((price, i) => ({ code: q.components[i]!.code, state: 'within_ceiling', supplier_price: price, catalog_price: price })) }
    q.reference_comparison = comparison
    if (mode === 'within') comparison.components[0]!.supplier_price = '3'
    if (mode === 'exceeds' || mode === 'precision') { comparison.components[0]!.supplier_price = mode === 'precision' ? '1.999999999999' : '1'; comparison.components[0]!.state = comparison.state = 'exceeds_ceiling' }
    if (mode === 'zero') { comparison.components[0]!.supplier_price = comparison.components[0]!.catalog_price = '0'; q.components[0]!.amount = 0 }
    if (mode === 'partial') { comparison.components[3]!.state = 'catalog_unavailable'; comparison.components[3]!.catalog_price = null; q.components[3]!.status = 'not_declared'; q.components[3]!.amount = null; q.status = comparison.state = 'partial' }
    if (mode === 'conflict') { comparison.state = 'conflict'; comparison.components = [] }
    if (mode === 'missing-coverage') delete comparison.coverage
    if (mode === 'wrong-coverage') Object.assign(comparison.coverage!, { cache_retention: '5m' })
    if (mode === 'extra-coverage') Object.assign(comparison.coverage!, { api_key: 'not-to-display' })
    if (mode === 'missing-component') comparison.components[0]!.supplier_price = null
    if (mode === 'legacy-state') { comparison.state = 'matched'; comparison.components.forEach(c => { c.state = 'matched' }) }
    if (mode === 'false-row') comparison.components[0]!.state = 'exceeds_ceiling'
    if (mode === 'false-summary') comparison.state = 'exceeds_ceiling'
    if (mode === 'version-string') Object.assign(comparison, { version: '2' })
    expect(validProcurementUnitQuote(q)).toBe(['within', 'equal', 'exceeds', 'precision', 'zero', 'partial', 'conflict'].includes(mode))
  })
  it.each(['matched', 'zero', 'missing', 'catalog', 'different', 'precision', 'invalid', 'not_declared', 'conflict', 'fake-matched', 'fake-aggregate', 'version', 'number', 'negative', 'exponent', 'duplicate', 'private', 'wrong-local', 'unknown-zero', 'expired'])('checks supplier references separately from estimates: %s', mode => {
    const q = unit()
    const comparison: NonNullable<ProcurementSourceUnitQuote['reference_comparison']> = { version: 1, state: 'matched', components: ['2', '10', '0', '2.5'].map((price, i) => ({ code: q.components[i]!.code, state: 'matched', supplier_price: price, catalog_price: price })) }
    q.reference_comparison = comparison
    if (mode === 'zero') { comparison.components[0]!.supplier_price = comparison.components[0]!.catalog_price = '0'; q.components[0]!.amount = 0 }
    if (mode === 'missing') { Object.assign(comparison.components[3]!, { state: 'not_declared', supplier_price: null }); comparison.state = 'partial' }
    if (mode === 'catalog') { Object.assign(comparison.components[3]!, { state: 'catalog_unavailable', catalog_price: null }); Object.assign(q.components[3]!, { status: 'not_declared', amount: null }); comparison.state = q.status = 'partial' }
    if (mode === 'different' || mode === 'precision') { comparison.components[0]!.supplier_price = mode === 'precision' ? '2.000000000001' : '3'; comparison.components[0]!.state = 'different'; comparison.state = 'different' }
    if (['invalid', 'not_declared', 'conflict'].includes(mode)) { comparison.state = mode as typeof comparison.state; comparison.components = [] }
    if (mode === 'fake-matched') comparison.components[0]!.supplier_price = '3'
    if (mode === 'fake-aggregate') comparison.state = 'partial'
    if (mode === 'version') Object.assign(comparison, { version: 2 })
    if (mode === 'number') Object.assign(comparison.components[0]!, { supplier_price: 2 })
    if (mode === 'negative') comparison.components[0]!.supplier_price = '-1'
    if (mode === 'exponent') comparison.components[0]!.supplier_price = '2e0'
    if (mode === 'duplicate') comparison.components[0]!.code = 'output'
    if (mode === 'private') Object.assign(comparison, { api_key: 'do-not-display' })
    if (mode === 'wrong-local') comparison.components[0]!.supplier_price = comparison.components[0]!.catalog_price = '400'
    if (mode === 'unknown-zero') { Object.assign(q.components[0]!, { status: 'not_declared', amount: null }); q.status = 'partial' }
    if (mode === 'expired') { q.status = 'evidence_expired'; q.components = [] }
    expect(validProcurementUnitQuote(q)).toBe(['matched', 'zero', 'missing', 'catalog', 'different', 'precision', 'invalid', 'not_declared', 'conflict'].includes(mode))
  })
  it('accepts bounded component estimates and preserves a stated zero, never qualification', () => {
    const e = evidenceFixture(), q = unit()
    expect(validProcurementUnitQuote(q)).toBe(true)
    e.selection.effective_group_rate = 0.5
    e.models.entries[0]!.conclusion = 'covered'
    e.models.entries[0]!.unit_quote = q
    expect(validProcurementSourceEvidence(e)).toBe(true)
    q.components[2] = { code: 'cache_read', status: 'not_declared', amount: null }; q.status = 'partial'
    expect(validProcurementSourceEvidence(e)).toBe(true)
    expect(q.components[2].amount).toBeNull()
  })
  it.each(['version', 'negative', 'nonfinite', 'currency', 'unit', 'duplicate-component', 'unknown-as-zero', 'missing-pending', 'hash', 'expired', 'wrong-rate', 'excluded-scope', 'selection-expiry'])('rejects malformed or mis-scoped unit prices: %s', mode => {
    const e = evidenceFixture(), q = unit(); e.selection.effective_group_rate = 0.5
    e.models.entries[0]!.conclusion = 'covered'; e.models.entries[0]!.unit_quote = q
    if (mode === 'version') Object.assign(q, { version: 2 })
    if (mode === 'negative') q.components[0]!.amount = -1
    if (mode === 'nonfinite') q.components[0]!.amount = Infinity
    if (mode === 'currency') Object.assign(q, { currency: 'OTHER' })
    if (mode === 'unit') Object.assign(q, { unit: 'per_request' })
    if (mode === 'duplicate-component') q.components[1]!.code = 'input'
    if (mode === 'unknown-as-zero') { q.status = 'partial'; q.components[2]!.status = 'not_declared' }
    if (mode === 'missing-pending') q.pending.pop()
    if (mode === 'hash') q.baseline_hash = ''
    if (mode === 'expired') q.expires_at = '2026-11-27T00:00:00Z'
    if (mode === 'wrong-rate') q.effective_group_rate = .1
    if (mode === 'excluded-scope') e.models.entries[0]!.conclusion = 'excluded'
    if (mode === 'selection-expiry') e.selection.expires_at = '2026-11-28T00:05:00Z'
    expect(validProcurementSourceEvidence(e)).toBe(false)
  })
  it('accepts a declaration-level group/model read model without upgrading dispatch eligibility', () => {
    const evidence = evidenceFixture()
    expect(validProcurementSourceEvidence(evidence)).toBe(true)
    expect(validProcurementSourceMapping({ ...sourceFixture(), evidence })).toBe(true)
    expect(validProcurementSourceMapping({ ...sourceFixture(), evidence, dispatchable: true })).toBe(false)
    expect(validProcurementSourceMapping({ ...sourceFixture(), evidence, fixed_group_selection: 'verified' })).toBe(false)
    expect(validProcurementSourceMapping({ ...sourceFixture(), evidence, external_group_id: 'vip' })).toBe(false)
  })
  it.each(['version', 'proof-upgrade', 'wrong-source', 'wrong-model-source', 'negative-ttl', 'missing-entry', 'invalid-option', 'stale-entries', 'null-evidence'])('rejects malformed source evidence: %s', mode => {
    const e = evidenceFixture()
    if (mode === 'version') Object.assign(e, { version: 2 })
    if (mode === 'proof-upgrade') Object.assign(e.selection, { status: 'business_verified' })
    if (mode === 'wrong-source') e.selection.source = 'sub2api.key_billing'
    if (mode === 'wrong-model-source') e.models.source = 'sub2api.key_billing'
    if (mode === 'negative-ttl') e.selection.expires_at = e.selection.observed_at
    if (mode === 'missing-entry') e.models.entries = []
    if (mode === 'invalid-option') Object.assign(e.models.entries[0]!, { text_verbosity: 'private' })
    if (mode === 'stale-entries') e.models.status = 'expired'
    expect(validProcurementSourceMapping({ ...sourceFixture(), evidence: mode === 'null-evidence' ? null : e })).toBe(false)
  })
  it('reads persisted quotation data with a cancellation signal and keeps explicit zero', async () => {
    const signal = new AbortController().signal
    vi.mocked(apiClient.get).mockResolvedValue({ data: quotation() })
    expect((await getUpstreamGroupCatalog(9, signal)).catalog.groups[0]?.personal_rate).toBe(0)
    expect(apiClient.get).toHaveBeenCalledWith('/admin/accounts/9/upstream-billing-probe/catalog', { signal })
    await expect(getUpstreamGroupCatalog(10)).rejects.toThrow()
  })
  it.each(['negative', 'nonfinite', 'missing-price', 'duplicate-id', 'future-version', 'unknown-state', 'wrong-scope', 'missing-user', 'expired-ttl'])('rejects malformed quotation results: %s', async mode => {
    const q = quotation()
    if (mode === 'negative') q.catalog.groups[0]!.personal_rate = -1
    if (mode === 'nonfinite') q.catalog.groups[0]!.personal_rate = Infinity
    if (mode === 'missing-price') delete (q.catalog.groups[0] as Partial<typeof q.catalog.groups[0]>)!.personal_rate
    if (mode === 'duplicate-id') q.catalog.groups.push({ ...q.catalog.groups[0]! })
    if (mode === 'future-version') Object.assign(q.catalog, { version: 2 })
    if (mode === 'unknown-state') Object.assign(q.catalog, { status: 'qualified' })
    if (mode === 'wrong-scope') q.catalog.scope = 'call_key'
    if (mode === 'missing-user') q.user_id = null
    if (mode === 'expired-ttl') q.catalog.fresh_until = q.catalog.received_at
    expect(validUpstreamGroupCatalog(q)).toBe(false)
    vi.mocked(apiClient.get).mockResolvedValue({ data: q })
    await expect(getUpstreamGroupCatalog(9)).rejects.toThrow()
  })
  it('keeps failed last-observed quotations distinct from a current successful zero', () => {
    const q = quotation()
    q.catalog.status = 'failed'
    expect(validUpstreamGroupCatalog(q)).toBe(true)
    q.catalog.groups[0]!.personal_rate = null
    expect(validUpstreamGroupCatalog(q)).toBe(true)
  })
  it('reads the explicit site/group mapping without coercing external IDs', async () => {
    vi.mocked(apiClient.get).mockResolvedValue({ data: page() })
    const signal = new AbortController().signal
    const params = { search: 'Supplier A', platform: 'openai', page: 1, page_size: 20 }
    expect((await listProcurementSources(params, signal)).items[0]?.external_group_id).toBe('9007199254740993')
    expect(apiClient.get).toHaveBeenCalledWith('/admin/upstream-procurement/source-mappings', { params, signal })
  })
  it('requires a consistent station page, filter, site and detail receipt even for empty problems', async () => {
    const query = { search: 'Supplier', platform: 'openai', page: 1, page_size: 20, view: 'problems' as const, site_id: 2, site_page: 1 }
    const site = { id: 2, code: 'supplier-a', name: 'Supplier A', platforms: ['openai'], groups: 2, rows: 21, pending: 19, paused: 1, problems: 1 }
    const inventory = { problems_only: true, platform: 'openai', site_id: 2, site_page: 1, site_count: 22, rows: 42, problem_sites: 1, problems: 1, sites: [site] }
    const good = { ...page(), inventory, items: [{ ...sourceFixture(), conclusion: 'review_required' }] }
    const get = vi.mocked(apiClient.get)
    get.mockResolvedValueOnce({ data: good })
    expect((await listProcurementSources(query)).inventory?.rows).toBe(42)
    for (const bad of [page(), { ...good, total: 22 }, { ...good, items: [] }, { ...good, items: [sourceFixture()] },
      ...[{ site_id: 3 }, { site_page: 2 }, { platform: 'gemini' }, { problems_only: false }, { site_count: 43 }, { rows: 41 }, { problems: 0 }, { sites: [] },
        { sites: [site, site] }, { sites: [{ ...site, id: 3 }] }, { sites: [{ ...site, platforms: ['gemini'] }] }, { sites: [{ ...site, paused: 0 }] }]
        .map(patch => ({ ...good, inventory: { ...inventory, ...patch } })),
      ...[{ site_id: 3 }, { site_name: 'Other' }, { platform: 'gemini' }].map(patch => ({ ...good, items: [{ ...good.items[0], ...patch }] }))]) {
      get.mockResolvedValueOnce({ data: bad })
      await expect(listProcurementSources(query)).rejects.toThrow()
    }
    const empty = { ...page(), total: 0, items: [] }
    const problems = { ...query, site_id: undefined, site_page: undefined }
    get.mockResolvedValueOnce({ data: empty })
    await expect(listProcurementSources(problems)).rejects.toThrow()
    get.mockResolvedValueOnce({ data: { ...empty, inventory: { ...inventory, site_id: 0, site_page: 0, problems: 0, problem_sites: 0, sites: [] } } })
    expect((await listProcurementSources(problems)).inventory?.site_count).toBe(22)
    get.mockResolvedValueOnce({ data: page() })
    expect((await listProcurementSources({ ...problems, view: 'sites' })).inventory).toBeUndefined()
    get.mockClear()
    for (const patch of [{ site_id: 0 }, { site_page: undefined }, { local_group_id: 4 }, { view: undefined }]) {
      await expect(listProcurementSources({ ...query, ...patch })).rejects.toThrow()
    }
    expect(get).not.toHaveBeenCalled()
  })
  it('requires the requested local group receipt even for an empty source page', async () => {
    const params = { search: '', platform: 'openai', page: 1, page_size: 20, local_group_id: 7 }
    const empty = { ...page(), items: [], total: 0 }
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: empty })
      .mockResolvedValueOnce({ data: { ...empty, local_group_id: 8 } })
      .mockResolvedValueOnce({ data: { ...page(), local_group_id: 7, items: [{ ...sourceFixture(), local_group_id: 8 }] } })
      .mockResolvedValueOnce({ data: { ...page(), local_group_id: 7 } })
      .mockResolvedValueOnce({ data: { ...empty, local_group_id: 7 } })
    for (let i = 0; i < 3; i++) await expect(listProcurementSources(params)).rejects.toThrow()
    expect((await listProcurementSources(params)).items).toHaveLength(1)
    expect((await listProcurementSources(params)).items).toHaveLength(0)
    await expect(listProcurementSources({ ...params, local_group_id: 0 })).rejects.toThrow()
    expect(apiClient.get).toHaveBeenCalledTimes(5)
  })
  it.each(['future', 'missing', 'dispatchable', 'verified', 'unsafe-id', 'numeric-external', 'invalid-date', 'unknown-status', 'missing-reasons'])('rejects incompatible or false green responses: %s', async mode => {
    const next = page()
    if (mode === 'future') next.version = 2
    if (mode === 'missing') delete (next as Partial<typeof next>).observed_at
    if (mode === 'dispatchable') Object.assign(next.items[0]!, { dispatchable: true })
    if (mode === 'verified') Object.assign(next.items[0]!, { fixed_group_selection: 'verified' })
    if (mode === 'unsafe-id') next.items[0]!.id = 9007199254740992
    if (mode === 'numeric-external') Object.assign(next.items[0]!, { external_group_id: 42 })
    if (mode === 'invalid-date') next.items[0]!.updated_at = ''
    if (mode === 'unknown-status') Object.assign(next.items[0]!, { conclusion: 'ready' })
    if (mode === 'missing-reasons') next.items[0]!.reasons = []
    vi.mocked(apiClient.get).mockResolvedValue({ data: next })
    expect(validProcurementSourcePage(next)).toBe(false)
    await expect(listProcurementSources({ search: '', platform: '', page: 1, page_size: 20 })).rejects.toThrow()
  })
  it('requires an exact reviewed scope, version and action before offering to join a local group', async () => {
    const target = { account_id: 1, local_group_id: 9, platform: 'openai' }
    const data = { ...target, action: 'join', mixed: false, version_key: 'a'.repeat(64) }
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data })
    expect(await reviewProcurementRegistration(target)).toEqual(data)
    expect(apiClient.get).toHaveBeenCalledWith('/admin/upstream-procurement/source-mappings', { params: { view: 'registration', ...target }, signal: undefined })
    for (const patch of [{ account_id: 7 }, { local_group_id: 8 }, { platform: 'anthropic' }, { action: 'approve' }, { action: 'registered' }, { mixed: null }, { mixed: true, action: 'declare' }, { mapping_id: 7 }, { version_key: '' }, { action: 'sales' }]) {
      vi.mocked(apiClient.get).mockResolvedValueOnce({ data: { ...data, ...patch } })
      await expect(reviewProcurementRegistration(target)).rejects.toThrow()
    }
  })
  it('checks single-row identity and revision after writes', async () => {
    const item = sourceFixture()
    const command = { version: 1 as const, site_code: item.site_code, site_name: item.site_name, platform: item.platform, external_group_id: item.external_group_id, external_group_name: item.external_group_name, local_group_id: item.local_group_id, account_id: item.account_id, confirm: true as const }
    vi.mocked(apiClient.post).mockResolvedValue({ data: item })
    expect((await createProcurementSource(command)).id).toBe(1)
    vi.mocked(apiClient.get).mockResolvedValue({ data: item })
    expect((await getProcurementSource(1)).id).toBe(1)
    await expect(getProcurementSource(2)).rejects.toThrow()
    vi.mocked(apiClient.put).mockResolvedValue({ data: { ...item, enabled: false, revision: 2 } })
    await setProcurementSourceEnabled(item)
    expect(apiClient.put).toHaveBeenCalledWith('/admin/upstream-procurement/source-mappings/1', { version: 1, expected_revision: 1, enabled: false, confirm: true })
    vi.mocked(apiClient.put).mockResolvedValue({ data: { ...item, enabled: false } })
    await expect(setProcurementSourceEnabled(item)).rejects.toThrow()
    vi.mocked(apiClient.delete).mockResolvedValue({ data: { deleted: 1 } })
    await deleteProcurementSource(item)
    expect(apiClient.delete).toHaveBeenCalledWith('/admin/upstream-procurement/source-mappings/1', { data: { version: 1, expected_revision: 1, confirm: true } })
  })
  it('accepts an explicitly unmapped group only as blocked, not a source account', () => {
    expect(validProcurementSourceMapping({ ...sourceFixture(), id: 0, account_id: 0, revision: 0, conclusion: 'blocked' })).toBe(true)
    expect(validProcurementSourceMapping({ ...sourceFixture(), id: 0, account_id: 9, revision: 0 })).toBe(false)
  })
})

describe('exact claim roster', () => {
  const waiting = { account_id: 2, name: 'A', platform: 'openai', catalog_supported: true }
  const claimed = { ...waiting, account_id: 1, mapping_id: 3, site_code: 'a', site_name: 'Supplier', external_group_id: '00042' }
  const missing = { account_id: 99 }
  it('preserves order, missing accounts and original fixed group IDs', async () => {
    const items = [waiting, claimed, missing]
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: { version: 1, items } })
    expect(await listProcurementClaims([2, 1, 99])).toEqual(items)
    expect(apiClient.get).toHaveBeenCalledWith('/admin/upstream-procurement/source-mappings', { params: { view: 'claims', ids: '2,1,99' }, signal: undefined })
  })
  it('rejects old, reordered, extra or partial rows', async () => {
    for (const items of [[claimed, waiting], [waiting], [waiting, missing], [waiting, claimed, missing], [waiting, { ...claimed, site_code: '' }], [waiting, { ...claimed, mapping_id: undefined }], [waiting, { ...claimed, external_group_id: 42 }]]) {
      vi.mocked(apiClient.get).mockResolvedValueOnce({ data: { version: 1, items } })
      await expect(listProcurementClaims([2, 1])).rejects.toThrow()
    }
    for (const ids of [[], [1,1], [0], [Number.MAX_SAFE_INTEGER + 1], Array.from({ length: 101 }, (_, i) => i + 1)]) {
      await expect(listProcurementClaims(ids)).rejects.toThrow()
    }
  })
})


describe('model performance history contract', () => {
  it.each(['valid', 'old-server', 'query_failed', 'scope_not_covered', 'out-of-order', 'extra', 'future', 'more-than-100', 'bad-state', 'bad-kind', 'failed-with-sample', 'long-window', 'registration'])('validates %s', async mode => {
    const data = monitoringFixture(), row = data.results[0]!, item = sourceFixture(), end = data.observed_at
    const start = new Date(Date.parse(end) - 3600000).toISOString()
    const point = { kind: 'candy', state: 'pass', started_at: end } as const
    row.performance_observation = { version: 1, status: 'ready', window_from: start, window_until: end, unscoped: 0, points: [point] }
    const value = row.performance_observation
    if (mode === 'old-server') delete row.performance_observation
    if (mode === 'scope_not_covered' || mode === 'query_failed') { value.status = mode; value.points = [] }
    if (mode === 'out-of-order') value.points.push({ ...point, started_at: start })
    if (mode === 'extra') Object.assign(point, { prompt: 'private' })
    if (mode === 'future') Object.assign(point, { started_at: new Date(Date.parse(end) + 5000).toISOString() })
    if (mode === 'more-than-100') value.points = Array(101).fill(point)
    if (mode === 'bad-state') Object.assign(point, { state: ['pass'] })
    if (mode === 'bad-kind') Object.assign(point, { kind: 'tool_call' })
    if (mode === 'failed-with-sample') value.status = 'query_failed'
    if (mode === 'long-window') value.window_from = new Date(Date.parse(end) - 86401000).toISOString()
    if (mode === 'registration') item.updated_at = end
    vi.mocked(apiClient.post).mockResolvedValue({ data })
    const read = readProcurementSourceMonitoring(item, evidenceFixture().models.entries[0]!, true)
    if (['valid', 'old-server', 'query_failed', 'scope_not_covered'].includes(mode)) await expect(read).resolves.toBeTruthy()
    else await expect(read).rejects.toThrow('Invalid source model performance observation')
  })
})
