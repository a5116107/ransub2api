import { afterEach, describe, expect, it, vi } from 'vitest'
import { defaultUpstreamCacheProbeInput, readUpstreamCacheProbeRun, runUpstreamCacheProbe, validUpstreamCacheProbeInput, validUpstreamCacheScheduleInput, validUpstreamCacheProbeValidity, upstreamCacheObservationReason, type UpstreamCacheProbeRun, type UpstreamCacheProbeValidity } from '@/api/admin/upstreamCacheProbe'

import { upstreamCacheResult, upstreamCacheReuseResult, upstreamGeminiCacheResult, upstreamMessagesCacheResult } from './upstreamCacheProbe.fixture'

afterEach(() => { vi.unstubAllGlobals(); localStorage.clear() })
describe('upstream cache probe contract', () => {
  it.each(['responses_http', 'responses_ws_v2'])('keeps %s function-definition cache evidence separate from text', protocol => {
    const run = upstreamCacheReuseResult()
    run.settings.version = 3; run.settings.capability = 'client_function'
    for (const round of run.rounds) {
      Object.assign(round.scope!, { version: 5, capability: 'client_function', protocol })
      if (protocol === 'responses_ws_v2') round.cache!.scope = 'physical_websocket_turn_responses_terminal_usage'
    }
    expect(readUpstreamCacheProbeRun(run)).toEqual(run)
    run.settings.version = 2
    expect(() => readUpstreamCacheProbeRun(run)).toThrow()
    run.settings.version = 3
    run.rounds[1]!.scope!.capability = 'text'
    expect(() => readUpstreamCacheProbeRun(run)).toThrow()
    run.rounds[1]!.scope!.capability = 'client_function'
    run.rounds[1]!.scope!.protocol = 'chat_http'
    expect(() => readUpstreamCacheProbeRun(run)).toThrow()
  })
  it.each(['valid', 'legacy', 'http-usage', 'unknown-version'])('requires independent WS usage and an explicit new plan: %s', scenario => {
    const run = upstreamCacheReuseResult()
    run.settings.version = 2
    for (const round of run.rounds) {
      round.scope!.protocol = 'responses_ws_v2'
      round.cache!.scope = 'physical_websocket_turn_responses_terminal_usage'
    }
    if (scenario === 'legacy') delete run.settings.version
    if (scenario === 'http-usage') run.rounds[1]!.cache!.scope = 'final_physical_http_responses_terminal_usage'
    if (scenario === 'unknown-version') (run.settings as any).version = 3
    if (scenario === 'valid') expect(readUpstreamCacheProbeRun(run)).toEqual(run)
    else expect(() => readUpstreamCacheProbeRun(run)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
  })
  it('validates v2 observation lifetime without inferring a provider TTL and expires from the cold physical end', () => {
    const run = upstreamCacheReuseResult()
    run.rule_version = '2026-12-03T23:00:00Z'; run.valid_for_seconds = 60
    const validity: UpstreamCacheProbeValidity = { version: 2, state: 'current', reason: 'observation_current', evaluated_at: run.finished_at!, valid_until: new Date(Date.parse(run.rounds[0]!.physical!.finished_at) + 60000).toISOString(), route: { status: 'matching', reason: 'route_matches' } }
    expect(readUpstreamCacheProbeRun(run)).toEqual(run)
    expect(validUpstreamCacheProbeValidity(validity)).toBe(true)
    expect(upstreamCacheObservationReason(run, validity)).toBe('not_reviewed')
    expect(upstreamCacheObservationReason(run, validity, Date.parse(validity.evaluated_at))).toBe('observation_current')
    expect(upstreamCacheObservationReason(run, validity, Date.parse(validity.valid_until!))).toBe('measurement_expired')
    expect(run.valid_until).toBeNull()
    const later = { ...validity, valid_until: new Date(Date.parse(validity.valid_until!) + 1000).toISOString() }
    expect(upstreamCacheObservationReason(run, later, Date.parse(validity.evaluated_at))).toBe('not_reviewed')
    for (const patch of [{ state: 'current', reason: 'measurement_running' }, { valid_until: undefined }, { route: { status: 'changed', reason: 'route_changed' } }, { state: 'unknown', reason: 'rule_changed' }]) {
      expect(validUpstreamCacheProbeValidity({ ...validity, ...patch })).toBe(false)
    }
    expect(validUpstreamCacheProbeValidity({ ...validity, state: 'unknown', reason: 'measurement_expired', evaluated_at: validity.valid_until })).toBe(true)
    for (const reason of ['historical_only', 'rule_paused', 'rule_changed', 'route_unconfirmed', 'route_changed', 'account_unavailable', 'measurement_unconfirmed', 'measurement_running', 'measurement_superseded']) {
      const neutral = { ...validity, state: 'unknown', reason, valid_until: undefined }
      expect(validUpstreamCacheProbeValidity(neutral)).toBe(true)
      expect(upstreamCacheObservationReason(run, neutral, Date.parse(validity.evaluated_at))).toBe(reason)
    }
  })
  it.each([
    ['matching', 'route_matches'], ['changed', 'route_changed'], ['changed', 'connection_changed'],
    ['unavailable', 'account_unavailable'], ['unavailable', 'connection_unavailable'],
    ['unknown', 'route_not_observed'], ['unknown', 'invalid_route_evidence'],
  ])('keeps the read-time route %s/%s independent of cache TTL', (status, reason) => {
    expect(validUpstreamCacheProbeValidity({ version: 1, evaluated_at: '2026-12-04T00:00:00Z', route: { status, reason } }, '2026-12-04T00:00:00Z')).toBe(true)
  })
  it.each([null, {}, { version: 2 },
    { version: 1, evaluated_at: '2026-12-05T00:00:00Z', route: { status: 'matching', reason: 'route_matches' } },
    { version: 1, evaluated_at: '2026-12-04T00:00:00Z', route: { status: 'matching', reason: 'route_changed' } },
    { version: 1, evaluated_at: '2026-12-04T00:00:00Z', route: { status: 'matching', reason: 'route_matches', fingerprint: 'private' } },
    { version: 1, evaluated_at: '2026-12-04T00:00:00Z', route: { status: 'matching', reason: 'route_matches' }, eligible: true },
  ])('rejects invalid/private or unsupported read-time route metadata %#', value => {
    expect(validUpstreamCacheProbeValidity(value, '2026-12-04T00:00:00Z')).toBe(false)
  })
  it('accepts measured adjacent idle evidence without deriving a provider TTL', () => {
    const run = upstreamCacheReuseResult()
    expect(readUpstreamCacheProbeRun(run)).toEqual(run)
    expect(readUpstreamCacheProbeRun(upstreamCacheResult()).reuse).toBeUndefined()
  })
  it('keeps measured misses and partial timing separate from a provider expiry claim', () => {
    const run: UpstreamCacheProbeRun = upstreamCacheReuseResult()
    for (const round of run.rounds) Object.assign(round.cache!, { hit: false, read_tokens: 0, read_ratio: 0 })
    Object.assign(run, { verdict: 'no_hit_observed', request_hit_rate: 0, token_hit_rate: 0 })
    Object.assign(run.reuse!, { hit_warm_rounds: 0, longest_hit_idle_ms: null })
    expect(readUpstreamCacheProbeRun(run).reuse?.longest_hit_idle_ms).toBeNull()
    delete run.reuse
    delete run.rounds[0]!.physical
    run.rounds[1]!.physical!.idle_ms = null
    expect(readUpstreamCacheProbeRun(run).reuse).toBeUndefined()
  })
  it('retains a measured zero idle instead of treating it as missing', () => {
    const run: UpstreamCacheProbeRun = upstreamCacheReuseResult()
    run.settings.intervals_ms = [0, 0]
    for (let index = 1; index < run.rounds.length; index++) {
      const round = run.rounds[index]!, previous = run.rounds[index - 1]!.physical!
      round.interval_ms = 0
      round.started_at = round.physical!.started_at = previous.finished_at
      round.finished_at = round.physical!.finished_at = new Date(Date.parse(previous.finished_at) + 140).toISOString()
      round.physical!.idle_ms = 0
    }
    Object.assign(run.reuse!, { longest_tested_idle_ms: 0, longest_hit_idle_ms: 0 })
    expect(readUpstreamCacheProbeRun(run).reuse?.longest_hit_idle_ms).toBe(0)
  })
  it.each([
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.reuse.version = 2 },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.reuse.measured_warm_rounds = 1 },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.reuse.hit_warm_rounds = 1 },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.reuse.longest_tested_idle_ms = 4000 },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.reuse.longest_hit_idle_ms = NaN },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { Object.assign(r.reuse, { ttl_seconds: 300 }) },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.rounds[1]!.physical!.idle_ms = -1 },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.rounds[1]!.physical!.idle_ms = 3000 },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.rounds[0]!.physical!.idle_ms = 0 },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.rounds[1]!.physical!.started_at = r.started_at },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.rounds[1]!.physical!.finished_at = r.started_at },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.rounds[1]!.physical!.version = 2 },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { r.rounds[1]!.physical!.idle_ms = null },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { delete r.rounds[0]!.physical },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { delete r.rounds[2]!.physical },
    (r: ReturnType<typeof upstreamCacheReuseResult>) => { Object.assign(r, { status: 'stopped', verdict: 'insufficient', reason: 'route_changed', route_continuity: 'changed', request_hit_rate: null, token_hit_rate: null }) },
  ])('rejects inconsistent or inflated physical reuse evidence %#', mutate => {
    const run = upstreamCacheReuseResult(); mutate(run)
    expect(() => readUpstreamCacheProbeRun(run)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
  })
  it('keeps manual and schedule default arrays independent', () => {
    const manual = defaultUpstreamCacheProbeInput('manual'), scheduled = defaultUpstreamCacheProbeInput('scheduled')
    manual.intervals_ms[0] = 9999
    expect(scheduled.intervals_ms).toEqual([1000, 3000])
  })
  it.each([[33, true], [34, false]])('checks scheduled model bytes, not characters: %s', (length, valid) => {
    const input = defaultUpstreamCacheProbeInput('模'.repeat(length))
    expect(validUpstreamCacheScheduleInput(input)).toBe(valid)
    expect(validUpstreamCacheProbeInput(input)).toBe(true)
  })
  it.each([[108, true], [109, false]])('checks all scheduled calls and the final read at nine minutes: %s', (seconds, valid) => {
    const input = { ...defaultUpstreamCacheProbeInput('model'), intervals_ms: [0, 0, 0], timeout_seconds: seconds }
    expect(validUpstreamCacheScheduleInput(input)).toBe(valid)
  })
  it.each(['budget', 'level', 'unspecified'])('accepts native Gemini %s without inventing write counts or model identity', mode => {
    const run = upstreamGeminiCacheResult()
    for (const round of run.rounds) {
      if (mode !== 'budget') delete round.scope!.thinking_budget
      if (mode === 'level') { round.scope!.thinking_mode = 'level'; round.scope!.reasoning_effort = 'low' }
      if (mode === 'unspecified') delete round.scope!.thinking_mode
    }
    expect(readUpstreamCacheProbeRun(run)).toEqual(run)
    expect(run.rounds[0]!.cache!.write_tokens).toBeNull()
    expect(run.model_identity).toBe('not_verified')
  })
  it.each([
    (r: UpstreamCacheProbeRun) => { r.rounds[0]!.scope!.protocol_options = '' },
    (r: UpstreamCacheProbeRun) => { r.rounds[0]!.scope!.service_tier = 'priority' },
    (r: UpstreamCacheProbeRun) => { r.rounds[0]!.scope!.thinking_budget = -2 },
    (r: UpstreamCacheProbeRun) => { r.rounds[0]!.scope!.thinking_budget = 1.5 },
    (r: UpstreamCacheProbeRun) => { r.rounds[0]!.scope!.thinking_mode = 'adaptive' },
    (r: UpstreamCacheProbeRun) => { r.rounds[0]!.scope!.reasoning_effort = 'low' },
    (r: UpstreamCacheProbeRun) => { r.rounds[0]!.cache!.write_tokens = 0 },
    (r: UpstreamCacheProbeRun) => { r.rounds[0]!.cache!.source = 'canonical_responses_terminal_usage' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope!.thinking_budget = 0 },
  ])('rejects incompatible native Gemini evidence %#', mutate => {
    const run = upstreamGeminiCacheResult(); mutate(run)
    expect(() => readUpstreamCacheProbeRun(run)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
  })
  it('accepts native Messages raw counters and protocol scope without treating input_tokens as the total', () => {
    const run = upstreamMessagesCacheResult()
    expect(readUpstreamCacheProbeRun(run)).toEqual(run)
    expect(validUpstreamCacheProbeInput(run.settings)).toBe(true)
    expect(run.rounds[0]!.cache!.write_tokens).toBe(2000)
  })
  it.each(['standard', 'fast'] as const)('keeps %s cache evidence separate from unspecified and other speeds', speed => {
    const run = upstreamMessagesCacheResult()
    run.settings.speed = speed
    run.rounds.forEach(round => { Object.assign(round.scope!, { version: 6, speed }) })
    expect(readUpstreamCacheProbeRun(run)).toEqual(run)
    const mismatch = structuredClone(run)
    mismatch.settings.speed = speed === 'fast' ? 'standard' : 'fast'
    expect(() => readUpstreamCacheProbeRun(mismatch)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
    const oldVersion = structuredClone(run)
    oldVersion.rounds.forEach(round => { round.scope!.version = 2 })
    expect(() => readUpstreamCacheProbeRun(oldVersion)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
    delete run.settings.speed
    expect(() => readUpstreamCacheProbeRun(run)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
  })
  it.each([
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope!.protocol_options = '' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope!.thinking_mode = 'enabled' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.cache!.write_tokens = null },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.cache!.source = 'canonical_responses_terminal_usage' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope!.service_tier = 'priority' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope!.protocol_options = 'b'.repeat(64) },
  ])('rejects malformed or incompatible native Messages evidence %#', mutate => {
    const run = upstreamMessagesCacheResult(); mutate(run)
    expect(() => readUpstreamCacheProbeRun(run)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
  })
  it('accepts canonical observations without inventing eligibility or retention', () => {
    const run = upstreamCacheResult()
    expect(readUpstreamCacheProbeRun(run)).toEqual(run)
    expect(validUpstreamCacheProbeInput(run.settings)).toBe(true)
  })
  it.each([
    (r: UpstreamCacheProbeRun) => { r.version = 99 as 1 },
    (r: UpstreamCacheProbeRun) => { r.model_identity = 'verified' },
    (r: UpstreamCacheProbeRun) => { r.cache_domain = 'shared' },
    (r: UpstreamCacheProbeRun) => { r.upstream_group = 'claimed' },
    (r: UpstreamCacheProbeRun) => { r.token_hit_rate = 1 },
    (r: UpstreamCacheProbeRun) => { r.request_hit_rate = 0 },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.cache!.read_tokens = 2001 },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.cache!.read_tokens = -1 },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.cache!.hit = false },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.cache!.status = 'not_reported' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope = null },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope!.stream = false },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope!.model = 'other-model' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.scope!.reasoning_effort = 'high' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.status = 'failed' },
    (r: UpstreamCacheProbeRun) => { r.observed_warm_rounds = 1 },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.interval_ms = 0 },
    (r: UpstreamCacheProbeRun) => { r.finished_at = null },
    (r: UpstreamCacheProbeRun) => { r.cold_baseline = 'cold_not_confirmed' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.cache!.source = 'estimated_billing' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.cache!.scope = 'downstream_key' },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.output_tokens = 1.5 },
    (r: UpstreamCacheProbeRun) => { r.rounds[1]!.finished_at = null },
    (r: UpstreamCacheProbeRun) => { r.finished_at = '2000-01-01T00:00:00Z' },
    (r: UpstreamCacheProbeRun) => { (r as unknown as Record<string, unknown>).api_key = 'redacted-fixture' },
  ])('rejects contradictory or untrusted green results', mutate => {
    const result = upstreamCacheResult(); mutate(result)
    expect(() => readUpstreamCacheProbeRun(result)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
  })
  it('keeps absent usage unknown and preserves expected warm coverage', () => {
    const result = upstreamCacheResult()
    Object.assign(result, { status: 'unknown', verdict: 'insufficient', reason: 'usage_not_observed', observed_warm_rounds: 0, request_hit_rate: null, token_hit_rate: null, cold_baseline: 'not_observed', route_continuity: 'not_observed' })
    result.rounds = [{ ...result.rounds[0]!, status: 'unknown', cache: null }]
    expect(readUpstreamCacheProbeRun(result).planned_warm_rounds).toBe(2)
  })
  it.each(['changed', 'unconfirmed'])('preserves raw observations but accepts a withdrawn %s route comparison', continuity => {
    const run = upstreamCacheResult()
    Object.assign(run, { status: 'stopped', verdict: 'insufficient', reason: continuity === 'changed' ? 'route_changed' : 'account_unavailable', route_continuity: continuity, request_hit_rate: null, token_hit_rate: null })
    expect(readUpstreamCacheProbeRun(run).observed_warm_rounds).toBe(2)
    run.status = 'completed'; run.verdict = 'hit_observed'; run.request_hit_rate = 1; run.token_hit_rate = .8
    expect(() => readUpstreamCacheProbeRun(run)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
  })
  it.each([
    ['changed', 'account_unavailable'], ['unconfirmed', 'route_changed'], ['unconfirmed', 'completed_observations']
  ])('rejects contradictory route withdrawal %s / %s', (continuity, reason) => {
    const run = upstreamCacheResult()
    Object.assign(run, { status: 'stopped', verdict: 'insufficient', reason, route_continuity: continuity, request_hit_rate: null, token_hit_rate: null })
    expect(() => readUpstreamCacheProbeRun(run)).toThrow('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
  })
  it('accepts an incomplete physical route observation without inventing a confirmed route', () => {
    const run = upstreamCacheResult()
    Object.assign(run, { status: 'unknown', verdict: 'insufficient', reason: 'scope_or_identity_unconfirmed', route_continuity: 'unconfirmed', request_hit_rate: null, token_hit_rate: null, observed_warm_rounds: 0 })
    run.rounds = run.rounds.slice(0, 2)
    Object.assign(run.rounds[1]!, { status: 'unknown', reason: 'scope_or_identity_unconfirmed' })
    expect(readUpstreamCacheProbeRun(run).route_continuity).toBe('unconfirmed')
  })
  it('stops SSE at a withdrawn terminal result instead of accepting a later success', async () => {
    localStorage.setItem('auth_token', 'admin-fixture')
    const run = upstreamCacheResult(), progress = vi.fn()
    Object.assign(run, { status: 'stopped', verdict: 'insufficient', reason: 'route_changed', route_continuity: 'changed', request_hit_rate: null, token_hit_rate: null })
    const body = [run, upstreamCacheResult()].map(data => 'data: ' + JSON.stringify({ type: 'cache_probe', data }) + '\n\n').join('')
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(body, { headers: { 'Content-Type': 'text/event-stream' } })))
    await runUpstreamCacheProbe(7, run.settings, new AbortController().signal, progress)
    expect(progress).toHaveBeenCalledTimes(1)
    expect(progress).toHaveBeenCalledWith(run)
  })
  it('accepts running and budget-deferred snapshots without inventing aggregate hit rates', () => {
    const result = upstreamCacheResult()
    Object.assign(result, { status: 'running', verdict: 'running', reason: 'collecting', finished_at: null, observed_warm_rounds: 0, request_hit_rate: null, token_hit_rate: null, cold_baseline: 'not_observed' })
    result.rounds = result.rounds.slice(0, 1)
    expect(readUpstreamCacheProbeRun(result).status).toBe('running')
    Object.assign(result, { status: 'deferred', verdict: 'insufficient', reason: 'budget_deferred', finished_at: result.started_at, cold_baseline: 'zero_read_observed', budget_deferral: { reason: 'token_limit', scope: 'key_minute', retry_at: result.started_at } })
    result.rounds.push({ ...result.rounds[0]!, index: 2, interval_ms: 1000, status: 'deferred', reason: 'budget_deferred', scope: null, cache: null })
    expect(readUpstreamCacheProbeRun(result).verdict).toBe('insufficient')
  })
  it('binds SSE progress to the administrator, selected account and settings', async () => {
    localStorage.setItem('auth_token', 'admin-fixture')
    const result = upstreamCacheResult(), progress = vi.fn()
    const body = ': heartbeat\r\n\r\ndata: ' + JSON.stringify({ type: 'cache_probe', data: result }) + '\r\n\r\n'
    const mock = vi.fn().mockResolvedValue(new Response(body, { headers: { 'Content-Type': 'text/event-stream' } }))
    vi.stubGlobal('fetch', mock)
    await runUpstreamCacheProbe(7, result.settings, new AbortController().signal, progress)
    expect(progress).toHaveBeenCalledWith(result)
    expect(mock).toHaveBeenCalledWith(expect.stringContaining('/admin/accounts/7/cache-probe'), expect.objectContaining({ credentials: 'include', cache: 'no-store', redirect: 'error', headers: expect.objectContaining({ Authorization: 'Bearer admin-fixture' }), body: JSON.stringify(result.settings) }))
    expect(JSON.stringify(result)).not.toContain('admin-fixture')
  })
  it.each(['missing-token', 'wrong-account', 'unknown-version', 'truncated', 'http'])('rejects %s streams', async scenario => {
    const result = upstreamCacheResult()
    if (scenario !== 'missing-token') localStorage.setItem('auth_token', 'admin-fixture')
    if (scenario === 'wrong-account') result.account_id = 8
    if (scenario === 'unknown-version') result.version = 2 as 1
    const body = scenario === 'truncated' ? ': heartbeat\n\n' : 'data: ' + JSON.stringify({ type: 'cache_probe', data: result }) + '\n\n'
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(body, { status: scenario === 'http' ? 503 : 200, headers: { 'Content-Type': 'text/event-stream' } })))
    await expect(runUpstreamCacheProbe(7, result.settings, new AbortController().signal, vi.fn())).rejects.toThrow()
  })
})
