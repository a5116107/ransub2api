import { buildApiUrl } from '@/api/client'
import { ADMIN_UI_REQUEST_HEADER } from '@/api/adminUIRequest'
import { consumeSSE } from '@/api/groupCacheTest'

export interface UpstreamCacheProbeInput {
  version?: 0 | 2 | 3
  capability?: '' | 'client_function'
  model: string
  intervals_ms: number[]
  prefix_blocks: number
  timeout_seconds: number
  reasoning_effort: string
  service_tier: string
  speed?: '' | 'standard' | 'fast'
}
export interface UpstreamCacheProbeValidity {
  readStarted?: number
  version: 1 | 2
  state?: 'current' | 'unknown'
  reason?: string
  valid_until?: string
  evaluated_at: string
  route: { status: 'matching' | 'changed' | 'unavailable' | 'unknown'; reason: string }
}

export function validUpstreamCacheProbeValidity(value: unknown, observedAt?: string): value is UpstreamCacheProbeValidity {
  const v = record(value), route = record(v.route)
  const reasons: Record<string, string[]> = { matching: ['route_matches'], changed: ['route_changed', 'connection_changed'], unavailable: ['account_unavailable', 'connection_unavailable'], unknown: ['route_not_observed', 'invalid_route_evidence'] }
  const common = date(v.evaluated_at) && (v.readStarted === undefined || typeof v.readStarted === 'number' && Number.isFinite(v.readStarted) && v.readStarted >= 0) &&
    (observedAt === undefined || date(observedAt) && Date.parse(String(v.evaluated_at)) <= Date.parse(observedAt)) &&
    keys(route, 'status reason') && typeof route.status === 'string' && !!reasons[route.status]?.includes(String(route.reason))
  if (!common) return false
  if (v.version === 1) return keys(v, 'version evaluated_at route readStarted')
  if (v.version !== 2 || !keys(v, 'version state reason valid_until evaluated_at route readStarted')) return false
  if (v.state === 'current') return v.reason === 'observation_current' && route.status === 'matching' && date(v.valid_until) && Date.parse(String(v.valid_until)) > Date.parse(String(v.evaluated_at))
  if (v.state !== 'unknown') return false
  if (v.reason === 'measurement_expired') return date(v.valid_until) && Date.parse(String(v.valid_until)) <= Date.parse(String(v.evaluated_at))
  return v.valid_until === undefined && ['measurement_unconfirmed', 'historical_only', 'rule_paused', 'rule_changed', 'route_unconfirmed', 'route_changed', 'account_unavailable', 'measurement_superseded', 'measurement_running'].includes(String(v.reason))
}

export function upstreamCacheObservationReason(run: UpstreamCacheProbeRun | null | undefined, validity: unknown, observedNow?: number): string {
  if (!run || !validUpstreamCacheProbeValidity(validity) || validity.version !== 2) return 'not_reviewed'
  if (validity.state !== 'current') return validity.reason ?? 'not_reviewed'
  const cold = run.rounds[0]?.physical
  if (run.status !== 'completed' || !run.rule_version || !run.valid_for_seconds || run.valid_for_seconds < 60 || !cold ||
    run.rounds.some(round => !round.physical) || !validity.valid_until || !run.finished_at || Date.parse(run.finished_at) > Date.parse(validity.evaluated_at) ||
    Date.parse(validity.valid_until) !== Date.parse(cold.finished_at) + run.valid_for_seconds * 1000 || observedNow === undefined || observedNow < Date.parse(validity.evaluated_at)) return 'not_reviewed'
  return observedNow >= Date.parse(validity.valid_until) ? 'measurement_expired' : 'observation_current'
}
export interface UpstreamCacheProbeRound {
  physical?: { version: number; started_at: string; finished_at: string; idle_ms: number | null }
  index: number
  interval_ms: number
  started_at: string
  finished_at: string | null
  status: string
  reason: string
  scope: null | { version: number; protocol: string; model: string; stream: boolean; service_tier: string; reasoning_effort: string; capability: string; thinking_mode?: string; thinking_budget?: number; protocol_options?: string; speed?: 'standard' | 'fast' }
  cache: null | { status: string; source: string; scope: string; input_tokens: number | null; read_tokens: number | null; write_tokens: number | null; read_ratio: number | null; hit: boolean | null }
  output_tokens: number | null
  first_text_ms: number | null
  duration_ms: number | null
}
export interface UpstreamCacheProbeRun {
  rule_version?: string
  valid_for_seconds?: number
  reuse?: { version: number; measured_warm_rounds: number; hit_warm_rounds: number; longest_tested_idle_ms: number; longest_hit_idle_ms: number | null }
  version: 1
  account_id: number
  settings: UpstreamCacheProbeInput
  started_at: string
  finished_at: string | null
  status: string
  verdict: string
  reason: string
  source: string
  cold_baseline: string
  route_continuity: string
  upstream_group: string
  model_identity: string
  cache_domain: string
  valid_until: null
  planned_warm_rounds: number
  observed_warm_rounds: number
  request_hit_rate: number | null
  token_hit_rate: number | null
  budget_deferral?: { reason: string; scope: string; retry_at: string }
  rounds: UpstreamCacheProbeRound[]
}
const record = (value: unknown): Record<string, unknown> => value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}
const count = (value: unknown): value is number => typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
const metric = (value: unknown) => value === null || typeof value === 'number' && Number.isFinite(value) && value >= 0
const ratio = (value: unknown) => value === null || typeof value === 'number' && Number.isFinite(value) && value >= 0 && value <= 1
const date = (value: unknown) => typeof value === 'string' && Number.isFinite(Date.parse(value))
const text = (value: unknown) => typeof value === 'string' && value.length <= 240
const keys = (value: Record<string, unknown>, allowed: string) => Object.keys(value).every(key => allowed.split(' ').includes(key))
export function defaultUpstreamCacheProbeInput(model = ''): UpstreamCacheProbeInput {
  return { version: 2, model, prefix_blocks: 48, timeout_seconds: 60, intervals_ms: [1000, 3000], reasoning_effort: '', service_tier: '' }
}
export function validUpstreamCacheProbeInput(value: UpstreamCacheProbeInput): boolean {
  return (value.version === undefined || value.version === 0 || value.version === 2 || value.version === 3) && (value.version === 3) === (value.capability === 'client_function') &&
    (value.capability === undefined || value.capability === '' || value.capability === 'client_function') && !(value.capability && value.speed) && typeof value.model === 'string' && value.model.trim().length > 0 && new TextEncoder().encode(value.model).length <= 200 && !/[\r\n\0]/.test(value.model) &&
    Array.isArray(value.intervals_ms) && value.intervals_ms.length >= 1 && value.intervals_ms.length <= 5 && value.intervals_ms.every(n => count(n) && n <= 10000) &&
    count(value.prefix_blocks) && value.prefix_blocks >= 16 && value.prefix_blocks <= 128 && count(value.timeout_seconds) && value.timeout_seconds >= 10 && value.timeout_seconds <= 120 &&
    ['', 'none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'].includes(value.reasoning_effort) && ['', 'default', 'priority', 'auto', 'standard_only'].includes(value.service_tier) &&
    (value.speed === undefined || ['', 'standard', 'fast'].includes(value.speed))
}

export function validUpstreamCacheScheduleInput(value: UpstreamCacheProbeInput): boolean {
  return validUpstreamCacheProbeInput(value) && new TextEncoder().encode(value.model).length <= 100 &&
    (value.intervals_ms.length + 2) * value.timeout_seconds * 1000 + value.intervals_ms.reduce((sum, ms) => sum + ms, 0) <= 540000
}

/** Do not display an unsupported/contradictory result as a green cache grant. */
export function readUpstreamCacheProbeRun(value: unknown): UpstreamCacheProbeRun {
  const run = record(value), input = record(run.settings) as unknown as UpstreamCacheProbeInput
  const reject = () => { throw new Error('INVALID_UPSTREAM_CACHE_PROBE_RESULT') }
  if (!keys(run, 'version account_id settings started_at finished_at status verdict reason source cold_baseline route_continuity upstream_group model_identity cache_domain valid_until planned_warm_rounds observed_warm_rounds request_hit_rate token_hit_rate budget_deferral rounds reuse rule_version valid_for_seconds') ||
    run.version !== 1 || !count(run.account_id) || run.account_id <= 0 || !validUpstreamCacheProbeInput(input) ||
    !keys(record(run.settings), 'version capability model intervals_ms prefix_blocks timeout_seconds reasoning_effort service_tier speed') ||
    !date(run.started_at) || run.finished_at !== null && !date(run.finished_at) ||
    !['running', 'completed', 'unknown', 'failed', 'deferred', 'stopped'].includes(String(run.status)) ||
    !['running', 'insufficient', 'hit_observed', 'no_hit_observed'].includes(String(run.verdict)) || !text(run.reason) ||
    run.source !== 'synthetic_upstream_reported_usage' || run.upstream_group !== 'not_observed' || run.model_identity !== 'not_verified' || run.cache_domain !== 'not_verified' || run.valid_until !== null ||
    !['not_observed', 'zero_read_observed', 'cold_not_confirmed'].includes(String(run.cold_baseline)) || !['not_observed', 'same_configured_route', 'changed', 'unconfirmed'].includes(String(run.route_continuity)) ||
    run.rule_version !== undefined && !date(run.rule_version) || run.valid_for_seconds !== undefined && (!count(run.valid_for_seconds) || run.valid_for_seconds !== 0 && (run.valid_for_seconds < 60 || run.valid_for_seconds > 604800)) ||
    run.planned_warm_rounds !== input.intervals_ms.length || !count(run.observed_warm_rounds) || run.observed_warm_rounds > run.planned_warm_rounds ||
    !ratio(run.request_hit_rate) || !ratio(run.token_hit_rate) || !Array.isArray(run.rounds) || run.rounds.length > input.intervals_ms.length + 1) return reject()
  if ((run.status === 'running') !== (run.finished_at === null) || run.finished_at !== null && Date.parse(String(run.finished_at)) < Date.parse(String(run.started_at))) return reject()
  const withdrawnRoute = run.route_continuity === 'changed' || run.route_continuity === 'unconfirmed'
  if (withdrawnRoute && (run.status !== 'stopped' && !(run.route_continuity === 'unconfirmed' && run.status === 'unknown') || run.finished_at === null || run.verdict !== 'insufficient' ||
    (run.route_continuity === 'changed' ? run.reason !== 'route_changed' : !['account_unavailable', 'scope_or_identity_unconfirmed', 'additional_send_blocked'].includes(String(run.reason))))) return reject()
  let observed = 0, hits = 0, total = 0, read = 0
  for (const [index, value] of run.rounds.entries()) {
    const round = record(value), cache = record(round.cache), scope = record(round.scope)
    if (!keys(round, 'index interval_ms started_at finished_at status reason scope cache output_tokens first_text_ms duration_ms physical') || round.index !== index + 1 || round.interval_ms !== (index ? input.intervals_ms[index - 1] : 0) ||
      !date(round.started_at) || round.finished_at !== null && !date(round.finished_at) ||
      !['running', 'completed', 'unknown', 'failed', 'deferred', 'stopped'].includes(String(round.status)) || !text(round.reason) ||
      round.output_tokens !== null && !count(round.output_tokens) || !metric(round.first_text_ms) || !metric(round.duration_ms) ||
      Date.parse(String(round.started_at)) < Date.parse(String(run.started_at)) ||
      round.finished_at !== null && Date.parse(String(round.finished_at)) < Date.parse(String(round.started_at)) ||
      run.finished_at !== null && Date.parse(String(round.finished_at ?? round.started_at)) > Date.parse(String(run.finished_at))) return reject()
    if (round.physical !== undefined) {
      const physical = record(round.physical), previous = record(record(run.rounds[index - 1]).physical)
      if (!keys(physical, 'version started_at finished_at idle_ms') || physical.version !== 1 || round.status !== 'completed' ||
        !date(physical.started_at) || !date(physical.finished_at) || !metric(physical.idle_ms) ||
        Date.parse(String(physical.started_at)) < Date.parse(String(round.started_at)) ||
        Date.parse(String(physical.finished_at)) < Date.parse(String(physical.started_at)) ||
        Date.parse(String(physical.finished_at)) > Date.parse(String(round.finished_at)) ||
        index === 0 && physical.idle_ms !== null) return reject()
      if (physical.idle_ms !== null) {
        // Serialized nanosecond timestamps lose sub-ms precision in JS Date.
        // Check the supplied measurement; never substitute configured waiting.
        const wallGap = Date.parse(String(physical.started_at)) - Date.parse(String(previous.finished_at))
        if (!index || previous.version !== 1 || !Number.isFinite(wallGap) || wallGap < 0 || Math.abs(wallGap - Number(physical.idle_ms)) > 2) return reject()
      }
    }
    if (round.scope !== null) {
      const messages = scope.protocol === 'messages_http'
      const gemini = scope.protocol === 'gemini_http'
      const functions = input.capability === 'client_function'
      if (!keys(scope, 'version protocol model stream service_tier reasoning_effort capability' + (messages || gemini ? ' thinking_mode protocol_options' : '') + (messages ? ' speed' : '') + (gemini ? ' thinking_budget' : '')) || scope.version !== (functions ? 5 : messages && scope.speed !== undefined ? 6 : 2) || !['responses_http', 'responses_ws_v2', 'chat_http', 'messages_http', 'gemini_http'].includes(String(scope.protocol)) || scope.protocol === 'responses_ws_v2' && (input.version ?? 0) < 2 || !text(scope.model) || !scope.model || scope.stream !== true || scope.capability !== (functions ? 'client_function' : 'text') || !text(scope.service_tier) || !text(scope.reasoning_effort) || functions && !['responses_http', 'responses_ws_v2'].includes(String(scope.protocol))) return reject()
      if (messages ? (scope.speed ?? '') !== (input.speed ?? '') || scope.speed !== undefined && !['standard', 'fast'].includes(String(scope.speed)) : !!input.speed) return reject()
      if (messages && (typeof scope.protocol_options !== 'string' || !/^[a-f0-9]{64}$/.test(scope.protocol_options) ||
        !['unspecified', 'auto', 'standard_only'].includes(String(scope.service_tier)) ||
        !['unspecified', 'low', 'medium', 'high', 'xhigh', 'max'].includes(String(scope.reasoning_effort)) ||
        scope.thinking_mode !== undefined && !['disabled', 'adaptive'].includes(String(scope.thinking_mode)) ||
        scope.reasoning_effort === 'unspecified' && scope.thinking_mode !== 'disabled')) return reject()
      if (gemini) {
        if (typeof scope.protocol_options !== 'string' || !/^[a-f0-9]{64}$/.test(scope.protocol_options) || scope.service_tier !== 'unspecified' ||
          scope.thinking_budget !== undefined && (typeof scope.thinking_budget !== 'number' || !Number.isSafeInteger(scope.thinking_budget) || scope.thinking_budget < -1) ||
          scope.thinking_mode !== undefined && !['budget', 'level'].includes(String(scope.thinking_mode))) return reject()
        if (scope.thinking_mode === 'level'
          ? scope.thinking_budget !== undefined || !['minimal', 'low', 'medium', 'high'].includes(String(scope.reasoning_effort))
          : scope.reasoning_effort !== 'unspecified' || scope.thinking_mode !== 'budget' && scope.thinking_budget !== undefined) return reject()
      }
    }
    if (round.cache !== null && (!keys(cache, 'status source scope input_tokens read_tokens write_tokens read_ratio hit') || !text(cache.status) || !text(cache.source) || !text(cache.scope) ||
      !metric(cache.input_tokens) || !metric(cache.read_tokens) || !metric(cache.write_tokens) || !ratio(cache.read_ratio) || cache.hit !== null && typeof cache.hit !== 'boolean')) return reject()
    if (round.status === 'completed') {
      const protocol = ['responses_http', 'responses_ws_v2'].includes(String(scope.protocol)) ? 'responses_terminal_usage' : scope.protocol === 'messages_http' ? 'messages_cumulative_usage' : scope.protocol === 'gemini_http' ? 'gemini_usage_metadata' : 'chat_completions_usage'
      const observationScope = scope.protocol === 'responses_ws_v2' ? 'physical_websocket_turn_responses_terminal_usage' : `final_physical_http_${protocol}`
      if (!round.finished_at || !scope.model || cache.status !== 'observed' || cache.source !== `canonical_${protocol}` || cache.scope !== observationScope ||
        !count(cache.input_tokens) || cache.input_tokens === 0 || !count(cache.read_tokens) || cache.read_tokens > cache.input_tokens ||
        scope.protocol === 'messages_http' && !count(cache.write_tokens) || cache.write_tokens !== null && (!count(cache.write_tokens) || cache.write_tokens > cache.input_tokens - cache.read_tokens) ||
        scope.protocol === 'gemini_http' && cache.write_tokens !== null ||
        cache.hit !== (cache.read_tokens > 0) || typeof cache.read_ratio !== 'number' || Math.abs(cache.read_ratio - cache.read_tokens / cache.input_tokens) > 1e-12) return reject()
      if (index) { observed++; total += cache.input_tokens; read += cache.read_tokens; if (cache.hit) hits++ }
    }
  }
  if (run.observed_warm_rounds !== observed) return reject()
  const completedScopes = run.rounds.filter(r => record(r).status === 'completed').map(r => record(record(r).scope))
  if (completedScopes.some(scope => Object.keys(completedScopes[0] ?? {}).some(k => scope[k] !== completedScopes[0]?.[k]))) return reject()
  if (run.finished_at !== null) {
    const first = record(run.rounds[0]), cache = record(first.cache)
    const cold = first.status !== 'completed' ? 'not_observed' : cache.read_tokens === 0 ? 'zero_read_observed' : 'cold_not_confirmed'
    if (run.cold_baseline !== cold || !withdrawnRoute && run.route_continuity !== (completedScopes.length ? 'same_configured_route' : 'not_observed')) return reject()
  }
  if (run.budget_deferral !== undefined) {
    const budget = record(run.budget_deferral)
    if (!keys(budget, 'reason scope retry_at') || !text(budget.reason) || !text(budget.scope) || !date(budget.retry_at)) return reject()
  }
  if (run.status === 'completed') {
    if (!run.finished_at || observed !== run.planned_warm_rounds || observed !== run.observed_warm_rounds || run.rounds.length !== observed + 1 || run.rounds.some(r => record(r).status !== 'completed') ||
      run.route_continuity !== 'same_configured_route' || run.request_hit_rate === null || run.token_hit_rate === null ||
      Math.abs(Number(run.request_hit_rate) - hits / observed) > 1e-12 || Math.abs(Number(run.token_hit_rate) - read / total) > 1e-12 ||
      run.verdict !== (hits ? 'hit_observed' : 'no_hit_observed')) return reject()
  } else if (run.request_hit_rate !== null || run.token_hit_rate !== null || !['running', 'insufficient'].includes(String(run.verdict))) return reject()
  if (run.reuse !== undefined) {
    const reuse = record(run.reuse)
    const warm = run.rounds.slice(1).map(value => record(value))
    const measured = warm.map(round => record(round.physical).idle_ms)
    const hitIdle = warm.filter(round => record(round.cache).hit === true).map(round => Number(record(round.physical).idle_ms))
    if (!keys(reuse, 'version measured_warm_rounds hit_warm_rounds longest_tested_idle_ms longest_hit_idle_ms') || reuse.version !== 1 || run.status !== 'completed' ||
      run.route_continuity !== 'same_configured_route' || !record(run.rounds[0]).physical ||
      measured.some(value => value === null || typeof value !== 'number' || !Number.isFinite(value) || value < 0) ||
      !count(reuse.measured_warm_rounds) || reuse.measured_warm_rounds !== observed || reuse.measured_warm_rounds !== warm.length ||
      !count(reuse.hit_warm_rounds) || reuse.hit_warm_rounds !== hitIdle.length ||
      !metric(reuse.longest_tested_idle_ms) || reuse.longest_tested_idle_ms !== Math.max(...measured as number[]) ||
      !metric(reuse.longest_hit_idle_ms) || reuse.longest_hit_idle_ms !== (hitIdle.length ? Math.max(...hitIdle) : null)) return reject()
  }
  return value as UpstreamCacheProbeRun
}

export async function runUpstreamCacheProbe(accountId: number, input: UpstreamCacheProbeInput, signal: AbortSignal, changed: (run: UpstreamCacheProbeRun) => void): Promise<void> {
  if (!Number.isSafeInteger(accountId) || accountId <= 0 || !validUpstreamCacheProbeInput(input)) throw new Error('INVALID_UPSTREAM_CACHE_PROBE_INPUT')
  const token = localStorage.getItem('auth_token')
  if (!token) throw new Error('AUTH_REQUIRED')
  const response = await fetch(buildApiUrl(`/admin/accounts/${accountId}/cache-probe`), {
    method: 'POST', headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream', Authorization: `Bearer ${token}`, [ADMIN_UI_REQUEST_HEADER]: '1' },
    credentials: 'include', redirect: 'error', cache: 'no-store', body: JSON.stringify(input), signal
  })
  if (!response.ok) { await response.body?.cancel(); throw new Error('UPSTREAM_CACHE_PROBE_HTTP') }
  await consumeSSE(response, value => {
    const event = record(value)
    if (event.type === 'error') throw new Error('UPSTREAM_CACHE_PROBE_UNAVAILABLE')
    if (event.type !== 'cache_probe') throw new Error('INVALID_UPSTREAM_CACHE_PROBE_EVENT')
    const run = readUpstreamCacheProbeRun(event.data)
    if (run.account_id !== accountId || Object.keys(input).some(k => JSON.stringify(run.settings[k as keyof UpstreamCacheProbeInput]) !== JSON.stringify(input[k as keyof UpstreamCacheProbeInput]))) throw new Error('UPSTREAM_CACHE_PROBE_TARGET_CHANGED')
    changed(run)
    return run.finished_at !== null && run.status !== 'running'
  }, signal)
}
