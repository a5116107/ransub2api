import { beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '../../client'
import { getResult, listPelicanHistory, listResults } from '../scheduledTests'
import { upstreamCacheResult, upstreamCacheReuseResult } from '@/api/__tests__/upstreamCacheProbe.fixture'
import { createQualityPreset, listQualityPresets, updateQualityPreset } from '../accountQuality'
import { configureProcurementSharedMonitoringMaintenance, readProcurementSharedMonitoring, previewProcurementSharedMonitoring, applyProcurementSharedMonitoring } from '../procurementCatalog'
import { modelTraceScheduledFixture } from '@/api/__tests__/modelTrace.fixture'

vi.mock('../../client', () => ({ apiClient: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }))

beforeEach(() => {
  vi.mocked(apiClient.get).mockReset().mockResolvedValue({ data: { items: [], next_cursor: 0 } })
  vi.mocked(apiClient.post).mockReset(); vi.mocked(apiClient.put).mockReset()
})

describe('scheduled fingerprint read projection', () => {
  it.each(['valid', 'forged-version', 'private-route', 'foreign-kind'])('keeps %s current evidence separate from history', async scenario => {
    const { run, validity } = modelTraceScheduledFixture()
    const value = { id: 7, plan_id: 4, status: 'success', pelican_config: { question_kind: scenario === 'foreign-kind' ? 'pelican' : 'modeltrace', model_id: run.requested_model, modeltrace_result: run }, modeltrace_validity: validity }
    if (scenario === 'forged-version') validity.version = 9
    if (scenario === 'private-route') Object.assign(validity.route, { fingerprint: 'private' })
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: value })
    const detail = await getResult(4, 7)
    expect(detail.pelican_config?.modeltrace_result).toEqual(run)
    if (scenario === 'valid') expect(detail.modeltrace_validity?.readStarted).toEqual(expect.any(Number))
    else expect(detail.modeltrace_validity).toBeUndefined()
  })
})

describe('cache history route metadata', () => {
  it('starts the current cache observation clock at the detail request, while keeping list history unreviewed', async () => {
    const run = upstreamCacheReuseResult()
    run.rule_version = '2026-12-03T23:00:00Z'; run.valid_for_seconds = 60
    const value = { id: 8, plan_id: 4, pelican_config: { question_kind: 'upstream_cache', model_id: run.settings.model, cache_probe_result: run },
      cache_probe_validity: { version: 2, state: 'current', reason: 'observation_current', evaluated_at: run.finished_at!, valid_until: new Date(Date.parse(run.rounds[0]!.physical!.finished_at) + 60000).toISOString(), route: { status: 'matching', reason: 'route_matches' } } }
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: structuredClone(value) })
    const loaded = await getResult(4, 8)
    expect(loaded.cache_probe_validity?.readStarted).toEqual(expect.any(Number))
    expect(loaded.cache_probe_validity?.state).toBe('current')
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: [structuredClone(value)] })
    const history = await listResults(4)
    expect(history[0]!.cache_probe_validity?.readStarted).toBeUndefined()
  })
  it.each(['valid', 'wrong-reason', 'foreign-kind', 'incomplete-run', 'private-route'])('preserves historical evidence without trusting %s route metadata', async scenario => {
    const run = upstreamCacheResult()
    const result = { id: 8, plan_id: 4, pelican_config: { question_kind: 'upstream_cache', model_id: run.settings.model, cache_probe_result: run },
      cache_probe_validity: { version: 1, evaluated_at: new Date().toISOString(), route: { status: 'matching', reason: 'route_matches' } } }
    if (scenario === 'wrong-reason') result.cache_probe_validity.route.reason = 'route_changed'
    if (scenario === 'foreign-kind') result.pelican_config.question_kind = 'pelican'
    if (scenario === 'incomplete-run') { Object.assign(run, { status: 'stopped', verdict: 'insufficient', reason: 'canceled', request_hit_rate: null, token_hit_rate: null }) }
    if (scenario === 'private-route') Object.assign(result.cache_probe_validity.route, { fingerprint: 'private' })
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: result })
    const loaded = await getResult(4, 8)
    if (scenario === 'valid') expect(loaded.cache_probe_validity).toEqual(result.cache_probe_validity)
    else expect(loaded.cache_probe_validity).toBeUndefined()
  })
})

describe('reusable quality templates API', () => {
  it('persists and reloads configuration through the pure preset endpoint, never the distributing group-rule endpoint', async () => {
    const body = { name: 'Saved probe', model_id: 'test-model', cron_expression: '*/30 * * * *', enabled: true, max_results: 100,
      pelican_config: { question_kind: 'state_probe' as const, prompt: '', reasoning_effort: 'high', parallel_count: 1,
        quality: { action: 'observe_only' as const, expected_answer: '', remove_group_ids: [], auto_restore: false } } }
    const persisted = { ...body, id: 17, created_at: '', updated_at: '' }
    vi.mocked(apiClient.post).mockResolvedValueOnce({ data: persisted })
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: [persisted] })
    expect(await createQualityPreset(body)).toEqual(persisted)
    expect(await listQualityPresets()).toEqual([persisted])
    expect(apiClient.post).toHaveBeenCalledTimes(1)
    expect(apiClient.post).toHaveBeenCalledWith('/admin/account-quality-presets', body)
    expect(apiClient.get).toHaveBeenCalledTimes(1)
    expect(apiClient.get).toHaveBeenCalledWith('/admin/account-quality-presets', undefined)
    vi.mocked(apiClient.put).mockResolvedValueOnce({ data: persisted })
    expect(await updateQualityPreset(17, body)).toEqual(persisted)
    expect(apiClient.put).toHaveBeenCalledWith('/admin/account-quality-presets/17', body)
  })
})

describe('Pelican history API', () => {
  it.each(['result', 'list', 'history'])('rejects contradictory cache evidence from the original %s read', async surface => {
    const run = upstreamCacheResult()
    run.token_hit_rate = 1
    const result = { id: 8, plan_id: 4, pelican_config: { question_kind: 'upstream_cache', model_id: run.settings.model, cache_probe: run.settings, cache_probe_result: run } }
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: surface === 'result' ? result : surface === 'list' ? [result] : { items: [result], next_cursor: 0 } })
    const loaded = await (surface === 'result' ? getResult(4, 8) : surface === 'list' ? listResults(4) : listPelicanHistory())
    const record = surface === 'result' ? loaded : surface === 'list' ? (loaded as any)[0] : (loaded as any).items[0]
    expect((record as any).pelican_config.cache_probe_result).toBeNull()
  })
  it('keeps cache history bound to its recorded model rather than relabeling it after an edit', async () => {
    const run = upstreamCacheResult()
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: { id: 8, pelican_config: { question_kind: 'upstream_cache', model_id: 'other-model', cache_probe_result: run } } })
    expect((await getResult(4, 8)).pelican_config?.cache_probe_result).toBeNull()
  })
  it('accepts valid cache results and preserves missing historical measurements as missing', async () => {
    const run = upstreamCacheResult()
    const result = { id: 8, pelican_config: { question_kind: 'upstream_cache', model_id: run.settings.model, cache_probe: run.settings, cache_probe_result: run } }
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: [result, { id: 7, pelican_config: { question_kind: 'upstream_cache' } }] })
    expect(await listResults(4)).toEqual([result, { id: 7, pelican_config: { question_kind: 'upstream_cache' } }])
  })
  it('withdraws only malformed rows and preserves other accounts in the same history page', async () => {
    const run = upstreamCacheResult(), valid = { id: 1, account_id: run.account_id, pelican_config: { question_kind: 'upstream_cache', model_id: run.settings.model, cache_probe_result: run } }
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: { items: [valid, { ...valid, id: 2, account_id: 99 }], next_cursor: 0 } })
    const page = await listPelicanHistory()
    expect(page.items[0]?.pelican_config?.cache_probe_result).toEqual(run)
    expect(page.items[1]?.pelican_config?.cache_probe_result).toBeNull()
  })
  it('anchors tool evidence to the start of the actual read, not render or response time', async () => {
    let clock = 100
    const spy = vi.spyOn(performance, 'now').mockImplementation(() => clock)
    try {
      vi.mocked(apiClient.get).mockImplementationOnce(async () => {
        clock = 5100
        return { data: { id: 8, tool_call_validity: { evaluated_at: '2026-11-29T01:00:00Z', readStarted: 99999 } } }
      })
      expect((await getResult(4, 8)).tool_call_validity).toMatchObject({ readStarted: 100 })
      expect(apiClient.get).toHaveBeenCalledWith('/admin/scheduled-test-plans/4/results/8')
    } finally { spy.mockRestore() }
  })
  it('asks for one account only when the records window names it', async () => {
    await listPelicanHistory(0, 42)
    expect(apiClient.get).toHaveBeenLastCalledWith('/admin/pelican-test-results', { params: { before_id: 0, account_id: 42 } })
    await listPelicanHistory(9)
    expect(apiClient.get).toHaveBeenLastCalledWith('/admin/pelican-test-results', { params: { before_id: 9 } })
  })
})

describe('shared observation API', () => {
  it('reads saved participation and posts explicit false release consent through the original admin endpoints', async () => {
    const signal = new AbortController().signal, products = [{ product_id: 2, preset_id: 3 }]
    vi.mocked(apiClient.post).mockResolvedValue({ data: {} })
    await readProcurementSharedMonitoring(signal)
    expect(apiClient.get).toHaveBeenCalledWith('/admin/upstream-procurement/monitoring', { signal })
    await previewProcurementSharedMonitoring(products, signal)
    expect(apiClient.post).toHaveBeenLastCalledWith('/admin/upstream-procurement/monitoring-preview', { version: 2, products, release_ownership: false }, { signal })
    const command = { version: 2 as const, products, release_ownership: false, revision: 0, observed_at: '2026-11-21T08:00:00Z', fingerprint: 'a'.repeat(64), confirm: true as const }
    await applyProcurementSharedMonitoring(command)
    expect(apiClient.post).toHaveBeenLastCalledWith('/admin/upstream-procurement/monitoring', command)
    await previewProcurementSharedMonitoring([], signal, true)
    expect(apiClient.post).toHaveBeenLastCalledWith('/admin/upstream-procurement/monitoring-preview', { version: 2, products: [], release_ownership: true }, { signal })
  })
})

describe('shared observation maintenance API', () => {
  it.each([true, false])('persists explicit %s mode and the saved revision', async enabled => {
    vi.mocked(apiClient.put).mockResolvedValue({ data: { revision: 8 } })
    expect(await configureProcurementSharedMonitoringMaintenance(enabled, 7)).toEqual({ revision: 8 })
    expect(apiClient.put).toHaveBeenCalledWith('/admin/upstream-procurement/monitoring', { version: 1, enabled, expected_revision: 7, confirm: true })
    expect(apiClient.post).not.toHaveBeenCalled()
  })
})
