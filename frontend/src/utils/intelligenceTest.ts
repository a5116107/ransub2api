import type { PelicanTestConfig, ScheduledTestResult, ToolCallProbeResult } from '@/types'

export const PELICAN_SCHEDULES = [
  { key: 'every15m', cron: '*/15 * * * *' },
  { key: 'every30m', cron: '*/30 * * * *' },
  { key: 'hourly', cron: '0 * * * *' },
  { key: 'every2h', cron: '0 */2 * * *' },
  { key: 'every6h', cron: '0 */6 * * *' },
  { key: 'daily', cron: '0 9 * * *' },
] as const

export type IntelligenceQuestion = 'candy' | 'pelican'
export const CANDY_PROMPT = `在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）
苹果味 桃子味 西瓜味
圆形 7 9 8
五角星形 7 6 4`
export const PELICAN_PROMPT = '创建一个 HTML，内容是 SVG 绘制一个鹈鹕骑自行车的 2D 动画，你不需要任何测试'
export function questionPrompt(kind: IntelligenceQuestion): string { return kind === 'candy' ? CANDY_PROMPT : PELICAN_PROMPT }
export function questionContract(kind: IntelligenceQuestion): string {
  return kind === 'candy' ? '只输出最终整数，不要解释。' : '所有账号使用相同交付约定：直接返回独立 HTML，不使用 Markdown 代码块或外部依赖。只输出 HTML，不要解释。'
}

// 定时测试 / 质量规则里的探针题型：不下发题目，后端跑一次门票探针判满血/降智。
export const STATE_PROBE_QUESTION = 'state_probe'
export const TOOL_CALL_QUESTION = 'tool_call'
export const UPSTREAM_CACHE_QUESTION = 'upstream_cache'
export const MODELTRACE_QUESTION = 'modeltrace'
export function modelTracePlanDefaults(): PelicanTestConfig {
  return { question_kind: MODELTRACE_QUESTION, prompt: '', reasoning_effort: 'low', parallel_count: 1, test_channel: 'account', modeltrace: { version: 2, evidence_valid_for_seconds: 3600 } }
}
export const DEFAULT_STATE_PROBE_CRON = '*/2 * * * *'
export type StateProbeVerdict = 'healthy' | 'degraded' | 'inconclusive'

// 结果是纯文本（不是 HTML 动画）的题型。
export function isTextAnswerKind(kind?: string): boolean {
  return kind === 'candy' || kind === 'ciallo' || kind === 'random_reasoning' || kind === STATE_PROBE_QUESTION || kind === TOOL_CALL_QUESTION || kind === UPSTREAM_CACHE_QUESTION || kind === MODELTRACE_QUESTION
}

// History may outlive the result schema. A status string alone is not evidence
// of two completed, metered tool turns. All result surfaces use this verdict.
export function toolCallVerdict(result?: ToolCallProbeResult): ToolCallProbeResult['status'] {
  if (result?.version !== 1 || result.protocol !== 'responses_http') return 'inconclusive'
  if (result.status !== 'pass') return ['fail', 'deferred', 'inconclusive'].includes(result.status) ? result.status : 'inconclusive'
  const count = (value: unknown): value is number => Number.isSafeInteger(value) && Number(value) >= 0
  if (result.reason !== 'completed' || result.arguments_verified !== true || result.result_verified !== true || !Array.isArray(result.rounds) || result.rounds.length !== 2 ||
    !count(result.token_budget) || result.token_budget < 1 || result.token_budget > 1000000 || !count(result.observed_tokens) ||
    result.rounds.some(r => !r || r.http_status !== 200 || !count(r.input_tokens) || !count(r.output_tokens))) return 'inconclusive'
  const tokens = result.rounds.map(r => r.input_tokens! + r.output_tokens!)
  return tokens[0]! < result.token_budget && tokens[0]! + tokens[1]! === result.observed_tokens ? 'pass' : 'inconclusive'
}

// All historical result surfaces explain the same read-time route conclusion.
// Unknown versions, scope or contradictory statuses never imply a matching route.
export const TOOL_CALL_VALIDITY_STATES: Readonly<Record<string, string>> = Object.freeze({ historical_only: 'matching', rule_paused: 'unknown', rule_changed: 'changed', route_changed: 'changed', account_unavailable: 'unavailable', connection_changed: 'changed', connection_unavailable: 'unavailable', route_not_observed: 'unknown', invalid_route_evidence: 'unknown', scope_not_observed: 'unknown' })

export function toolCallRouteReason(result?: ToolCallProbeResult, validity?: ScheduledTestResult['tool_call_validity']): string {
  const v = validity, s = result?.scope
  const validScope = result?.version === 1 && result.protocol === 'responses_http' && typeof result.model === 'string' && result.model.length > 0 && s?.version === 1 && s.template === 'add_numbers_v1' && s.model === result.model && s.protocol === 'responses_http' && s.reasoning_effort === 'low' && s.stream === true && s.max_output_tokens === 512
  return v?.version === 1 && validScope && Number.isFinite(Date.parse(v.evaluated_at)) && Object.prototype.hasOwnProperty.call(TOOL_CALL_VALIDITY_STATES, v.reason) && v.status === TOOL_CALL_VALIDITY_STATES[v.reason] ? v.reason : 'scope_not_observed'
}

export function validToolCallEvidenceLifetime(seconds: unknown): seconds is number {
  return Number.isSafeInteger(seconds) && Number(seconds) >= 60 && Number(seconds) <= 604800
}

// Validate the optional read-time projection independently of the historical
// verdict. Failed attempts can be recent; a recent attempt is not a pass.
export function validToolCallFreshness(result?: ToolCallProbeResult, validity?: ScheduledTestResult['tool_call_validity'], finishedAt?: string): boolean {
  const f = validity?.freshness, ttl = result?.valid_for_seconds
  if (!f || !validToolCallEvidenceLifetime(ttl) || f.valid_for_seconds !== ttl || toolCallRouteReason(result, validity) !== 'historical_only' ||
    typeof result?.rule_version !== 'string' || !Number.isFinite(Date.parse(result.rule_version)) ||
    typeof f.observed_at !== 'string' || typeof f.expires_at !== 'string') return false
  const observed = Date.parse(f.observed_at), expires = Date.parse(f.expires_at), at = Date.parse(validity!.evaluated_at)
  return Number.isFinite(observed) && Number.isFinite(expires) && observed <= at && expires === observed + ttl * 1000 &&
    (!finishedAt || observed === Date.parse(finishedAt)) && f.status === (expires <= at ? 'expired' : 'within_window')
}

export function toolCallFreshnessState(result?: ToolCallProbeResult, validity?: ScheduledTestResult['tool_call_validity'], observedNow?: number): 'historical' | 'within_window' | 'expired' | 'unknown' {
  if ((result?.valid_for_seconds === undefined || result.valid_for_seconds === 0) && validity?.freshness === undefined) return 'historical'
  if (!validToolCallFreshness(result, validity) || typeof observedNow !== 'number' || Number.isNaN(observedNow) || observedNow < Date.parse(validity!.evaluated_at)) return 'unknown'
  return observedNow >= Date.parse(validity!.freshness!.expires_at) ? 'expired' : 'within_window'
}

// 与后端约定：满血 = success；降智 = failed + state_degraded；其余失败都是无法判断。
export function stateProbeVerdict(result: Pick<ScheduledTestResult, 'status' | 'error_message' | 'pelican_config'>): StateProbeVerdict | null {
  if (result.pelican_config?.question_kind !== STATE_PROBE_QUESTION || result.status === 'running') return null
  if (result.status === 'success') return 'healthy'
  if (result.error_message === 'state_degraded') return 'degraded'
  return 'inconclusive'
}
