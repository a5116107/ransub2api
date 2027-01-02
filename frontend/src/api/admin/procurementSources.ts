import { matchesRatio as ratio, validAttemptCache, validWait, waitSourceMatches } from '@/utils/observationMetrics'
import { apiClient } from '../client'
import { exactAccountIDs } from '@/utils/accountSelection'
import { supplyImpactLimit } from './supplyOverview'
import type { UpstreamBillingApplicabilityEntry } from '@/types'
import type { ProcurementClassification, ProcurementPreviewCommand, ProcurementRequestScope, ProcurementToolCallObservation, ProcurementSourceTrafficObservation, ProcurementPerformanceObservation } from './procurementCatalog'
import { previewProcurementScopes } from './procurementCatalog'
import { validAvailabilityEvidence, validQualityEvidence, validEvaluatedGates, validCandidate, validMessagesEvidenceScope, validGeminiEvidenceScope, validProcurementQualification } from '@/utils/procurementScopeEvidence'
import { TOOL_CALL_VALIDITY_STATES, validToolCallEvidenceLifetime, validToolCallFreshness } from '@/utils/intelligenceTest'
import { readUpstreamCacheProbeRun, validUpstreamCacheProbeValidity } from './upstreamCacheProbe'
import { validModelTraceValidity } from './modelTrace'

export interface ProcurementSourceUnitQuote {
  version: 1
  status: 'estimated' | 'partial' | 'scope_not_covered' | 'evidence_expired' | 'rate_unavailable' | 'catalog_unavailable' | 'model_not_exact' | 'provider_mismatch' | 'unsupported_scope' | 'invalid_catalog'
  currency: 'USD'; unit: 'per_1m_tokens_base_context'; baseline_hash: string; catalog_updated_at: string | null; expires_at: string | null; effective_group_rate: number | null
  components: Array<{ code: 'input' | 'output' | 'cache_read' | 'cache_write'; status: 'estimated' | 'not_declared' | 'billing_policy_differs'; amount: number | null }>
  pending: Array<'supplier_baseline_unverified' | 'supplier_components_unverified' | 'other_components_unreviewed'>
  reference_comparison?: {
    version: 1 | 2; state: 'not_declared' | 'not_compared' | 'invalid' | 'conflict' | 'matched' | 'partial' | 'different' | 'within_ceiling' | 'exceeds_ceiling'
    coverage?: { context: 'all'; cache_retention: 'all'; extra_fees: 'none' }
    components: Array<{ code: 'input' | 'output' | 'cache_read' | 'cache_write'; state: 'matched' | 'different' | 'not_declared' | 'catalog_unavailable' | 'within_ceiling' | 'exceeds_ceiling'; supplier_price: string | null; catalog_price: string | null }>
  }
}

export interface ProcurementSourceEvidence {
  version: 1; assessed_at: string
  selection: {
    status: 'unavailable' | 'not_observed' | 'failed' | 'invalid' | 'expired' | 'unverified' | 'mismatch' | 'supplier_declared' | 'receipt_confirmed'
    source: 'none' | 'new_api.management' | 'sub2api.key_billing'; group_id: string; observed_at: string | null; expires_at: string | null
    effective_group_rate?: number | null
  }
  models: {
    status: 'unavailable' | 'not_declared' | 'invalid' | 'expired' | 'declared'
    source: '' | 'new_api.pricing' | 'sub2api.key_billing'; source_version: string; observed_at: string | null; expires_at: string | null
    entries: Array<UpstreamBillingApplicabilityEntry & { unit_quote?: ProcurementSourceUnitQuote }>
  }
}

export interface ProcurementSourceMapping {
  id: number; site_id: number; site_code: string; site_name: string; site_revision: number
  platform: string; source_group_id: number; external_group_id: string; external_group_name: string
  source_group_enabled: boolean; source_group_revision: number
  local_group_id: number; local_group_name: string; local_group_platform: string; local_group_status: string; local_group_deleted: boolean
  account_id: number; account_name: string; account_platform: string; account_status: string; account_deleted: boolean; in_local_group: boolean
  enabled: boolean; revision: number; updated_at: string
  conclusion: 'pending_verification' | 'paused' | 'blocked' | 'review_required'
  reasons: string[]; route_identity: 'current' | 'changed' | 'unknown'
  source_identity: 'declared'; fixed_group_selection: 'unverified'; dispatchable: false
  evidence?: ProcurementSourceEvidence
}
export interface ProcurementSiteSummary {
  id: number; code: string; name: string; platforms: string[]; groups: number; rows: number
  pending: number; paused: number; problems: number
}
interface ProcurementSiteInventory {
  problems_only: boolean; platform: string; site_id: number; site_page: number
  site_count: number; rows: number; problem_sites: number; problems: number; sites: ProcurementSiteSummary[]
}
interface ProcurementSourceQuery {
  search: string; platform: string; page: number; page_size: number; local_group_id?: number
  view?: 'sites' | 'problems'; site_id?: number; site_page?: number
}
export interface ProcurementSourcePage {
  inventory?: ProcurementSiteInventory
  version: 1; observed_at: string; items: ProcurementSourceMapping[]; total: number; page: number; page_size: number
  local_group_id?: number
}
type RegistrationTarget = { account_id: number; local_group_id: number; platform: string }
export interface ProcurementRegistration extends RegistrationTarget {
  account_name?: string
  local_group_name?: string
  action: 'join' | 'declare' | 'registered' | 'sales' | 'quality' | 'restricted'
  mixed: boolean
  mapping_id?: number
  version_key?: string
}
export interface CreateProcurementSourceMapping extends RegistrationTarget {
  version: 1; site_code: string; site_name: string; confirm: true
  external_group_id: string; external_group_name: string
  expected_registration?: string; join_local_group?: boolean; confirm_mixed_channel_risk?: boolean
}

export interface ProcurementSourceMonitoring { observed_at: string; result: ProcurementClassification }

const sourceReasonStates: Record<string, string> = {
  source_scope_matching: 'matching', registration_changed: 'mapping_changed',
  mapping_unavailable: 'source_unavailable', mapping_paused: 'source_unavailable', source_group_paused: 'source_unavailable',
  account_deleted: 'source_unavailable', local_group_deleted: 'source_unavailable', platform_mismatch: 'source_unavailable',
  source_membership_missing: 'source_unavailable', account_inactive: 'source_unavailable', local_group_inactive: 'source_unavailable',
  route_changed: 'source_unavailable', route_unconfirmed: 'source_unavailable', evidence_unavailable: 'source_unavailable', evidence_invalid: 'source_unavailable',
  quote_not_observed: 'source_unavailable', quote_failed: 'source_unavailable', quote_expired: 'source_unavailable',
  source_group_mismatch: 'source_unavailable', source_group_unconfirmed: 'source_unavailable', models_expired: 'source_unavailable', models_unavailable: 'source_unavailable',
  account_scope_mismatch: 'scope_unconfirmed', request_scope_unconfirmed: 'scope_unconfirmed', model_scope_not_declared: 'scope_unconfirmed'
}

export function sourceMonitoringCommand(item: ProcurementSourceMapping, entry: UpstreamBillingApplicabilityEntry, stream: boolean, productID?: number): ProcurementPreviewCommand {
  if (productID !== undefined && !integer(productID)) throw new Error('Invalid source product selection')
  const scope: ProcurementRequestScope['scope'] = { version: entry.speed ? 6 : entry.capability === 'client_function' ? 5 : entry.text_verbosity ? 4 : entry.reasoning_summary || entry.include_encrypted_content ? 3 : 2,
    protocol: entry.protocol, stream, model: entry.model, service_tier: entry.service_tier, reasoning_effort: entry.reasoning_effort, capability: entry.capability ?? 'text',
    ...(entry.reasoning_summary ? { reasoning_summary: entry.reasoning_summary } : {}), ...(entry.include_encrypted_content ? { include_encrypted_content: true } : {}), ...(entry.text_verbosity ? { text_verbosity: entry.text_verbosity } : {}),
    ...(entry.speed ? { speed: entry.speed } : {}), ...(entry.thinking_mode ? { thinking_mode: entry.thinking_mode } : {}), ...(entry.thinking_budget !== undefined ? { thinking_budget: entry.thinking_budget } : {}), ...(entry.protocol_options ? { protocol_options: entry.protocol_options } : {}) }
  return { source_mapping: { id: item.id, revision: item.revision, group_revision: item.source_group_revision, site_revision: item.site_revision }, requests: [{ account_id: item.account_id, public_model: entry.model, scope }], ...(productID === undefined ? {} : { product_group_id: productID, evaluate_candidate: true }) }
}

export async function readProcurementSourceMonitoring(item: ProcurementSourceMapping, entry: UpstreamBillingApplicabilityEntry, stream: boolean, signal?: AbortSignal, productID?: number): Promise<ProcurementSourceMonitoring> {
  const command = sourceMonitoringCommand(item, entry, stream, productID)
  const read = await previewProcurementScopes(command, signal)
  if (!read || !instant(read.observed_at) || !Array.isArray(read.results) || read.results.length !== 1 || read.policy_draft !== undefined) throw new Error('Invalid source monitoring response')
  const result = read.results[0]!, source = result.source_observation, expected = command.requests[0]!
  if (!source || source.version !== 1 || source.id !== item.id || source.dispatchable !== false ||
    Object.keys(source).some(key => !['version', 'id', 'revision', 'group_revision', 'site_revision', 'state', 'reason', 'selection', 'valid_until', 'dispatchable'].includes(key)) ||
    !['matching', 'mapping_changed', 'source_unavailable', 'scope_unconfirmed'].includes(source.state) ||
    ![source.revision, source.group_revision, source.site_revision].every(v => integer(v)) ||
    !['unavailable', 'not_observed', 'failed', 'invalid', 'expired', 'unverified', 'mismatch', 'supplier_declared', 'receipt_confirmed'].includes(source.selection) ||
    source.reason !== undefined && (typeof source.reason !== 'string' || !Object.prototype.hasOwnProperty.call(sourceReasonStates, source.reason) || sourceReasonStates[source.reason] !== source.state) ||
    result.account_id !== item.account_id || result.public_model !== entry.model || !validProcurementQualification(result, read.observed_at, true) ||
    !record(result.scope) || JSON.stringify(Object.entries(result.scope).sort()) !== JSON.stringify(Object.entries(expected.scope).sort())) throw new Error('Mismatched source monitoring identity')
  const same = source.revision === item.revision && source.group_revision === item.source_group_revision && source.site_revision === item.site_revision
  if ((source.state === 'mapping_changed') === same) throw new Error('Mismatched source monitoring revision')
  if (source.state === 'matching') {
    if (!['supplier_declared', 'receipt_confirmed'].includes(source.selection) || !instant(source.valid_until) || Date.parse(source.valid_until) <= Date.parse(read.observed_at) ||
      !result.quality_evidence || !validQualityEvidence(result.quality_evidence, read.observed_at) || !result.availability_evidence || !validAvailabilityEvidence(result.availability_evidence, read.observed_at)) throw new Error('Invalid source monitoring evidence')
    if (result.tool_call_observation !== undefined && !validSourceToolObservation(result.tool_call_observation, read.observed_at, expected.scope)) throw new Error('Invalid source tool observation')
    if (result.traffic_observation !== undefined && !validSourceTraffic(result.traffic_observation, read.observed_at, item, expected.scope)) throw new Error('Invalid source traffic observation')
    if (result.performance_observation !== undefined && !validSourcePerformance(result.performance_observation, read.observed_at, item, expected.scope)) throw new Error('Invalid source model performance observation')
    if (result.cache_probe_observation !== undefined && !validSourceCacheObservation(result.cache_probe_observation, read.observed_at, item.account_id, entry.model, expected.scope)) throw new Error('Invalid source cache observation')
    if (result.modeltrace_observation !== undefined && !validSourceModelTraceObservation(result.modeltrace_observation, read.observed_at, entry.model, expected.scope)) throw new Error('Invalid source fingerprint observation')
  } else if (source.valid_until !== null || result.quality_evidence !== undefined || result.availability_evidence !== undefined || result.tool_call_observation !== undefined || result.traffic_observation !== undefined || result.performance_observation !== undefined || result.cache_probe_observation !== undefined || result.modeltrace_observation !== undefined) throw new Error('Unconfirmed source retained monitoring conclusions')
  const product = result.product_procurement
  if (productID === undefined ? product !== undefined : !product || product.version !== 3 || product.group_id !== productID || product.price_basis !== 'group_default' || product.sale_user_id !== undefined ||
    !integer(product.policy_revision, 0) || !Number.isFinite(product.default_d) || product.default_d < 0 || !Number.isFinite(product.threshold) || product.threshold < 0 ||
    product.catalog_revision !== undefined && (!integer(product.catalog_revision, 0) || product.catalog_revision !== read.catalog?.revision) ||
    !['constraints_passed', 'blocked', 'disabled', 'product_inactive', 'not_evaluated'].includes(product.state) || product.state === 'constraints_passed' && product.price_class !== 'admitted' ||
    !validCandidate(product, true) ||
    product.source_approval?.local_group_id !== item.local_group_id || !validEvaluatedGates(result, read.observed_at)) throw new Error('Invalid source product intersection')
  return { observed_at: read.observed_at, result }
}

function validSourceTraffic(v: ProcurementSourceTrafficObservation, at: string, item: ProcurementSourceMapping, scope: ProcurementRequestScope['scope']): boolean {
  if (!record(v) || v.version !== 1 || v.source !== 'retained_physical_transport_attempts' || v.sampling_basis !== 'recorded_model_and_options' ||
    v.traffic_source !== 'gateway_ingress' || v.supplier_group_status !== 'not_observed' || v.model_identity !== 'unknown' ||
    !['observed', 'no_samples', 'scope_not_covered', 'query_failed'].includes(v.status) || !instant(v.window_from) || !instant(v.window_until) ||
    Date.parse(v.window_from) > Date.parse(v.window_until) || Date.parse(v.window_until) > Date.parse(at) || Date.parse(v.window_until) - Date.parse(v.window_from) > 86400000 ||
    Object.keys(v).some(k => !['version', 'status', 'source', 'sampling_basis', 'traffic_source', 'supplier_group_status', 'model_identity', 'window_from', 'window_until', 'model', 'transport', 'stats'].includes(k))) return false
  if (v.status === 'scope_not_covered' || v.status === 'query_failed') return v.stats === undefined
  if (!['text', 'client_function'].includes(scope.capability) || item.platform !== 'openai' || !['responses_http', 'responses_ws_v2', 'chat_http'].includes(scope.protocol) ||
    typeof v.model !== 'string' || !/^[!-~]{1,200}$/.test(v.model) || v.transport !== (scope.protocol === 'responses_ws_v2' ? 'ws_turn' : 'http') ||
    !instant(item.updated_at) || Date.parse(v.window_from) < Date.parse(item.updated_at)) return false
  if (v.status === 'no_samples') return v.stats === undefined
  const s = v.stats, count = (n: unknown): n is number => integer(n, 0)
  const nonnegative = (n: unknown): n is number => typeof n === 'number' && Number.isFinite(n) && n >= 0
  const sampleAt = (date: unknown, samples: number) => samples === 0 ? date === null : instant(date) && Date.parse(date) >= Date.parse(v.window_from) && Date.parse(date) <= Date.parse(v.window_until)
  if (!record(s) || ![s.attempts, s.logical_requests, s.succeeded, s.failed, s.interrupted, s.unknown, s.unattributed_attempts].every(count) ||
    Object.keys(s).some(k => !['attempts', 'logical_requests', 'succeeded', 'failed', 'interrupted', 'unknown', 'unattributed_attempts', 'outcome_coverage', 'confirmed_success_rate', 'attempts_per_request', 'latest_sample_at', 'raw_cache', 'waits', 'output'].includes(k)) ||
    s.attempts < 1 || s.logical_requests < 1 || s.logical_requests > s.attempts || s.unattributed_attempts !== 0 ||
    s.succeeded + s.failed + s.interrupted + s.unknown !== s.attempts || !sampleAt(s.latest_sample_at, s.attempts) ||
    !ratio(s.outcome_coverage, s.succeeded + s.failed, s.attempts) || !ratio(s.confirmed_success_rate, s.succeeded, s.succeeded + s.failed) ||
    !ratio(s.attempts_per_request, s.attempts, s.logical_requests)) return false
  const c = s.raw_cache, w = s.waits, o = s.output
  if (!validAttemptCache(c, s.attempts) || !sampleAt(c.latest_sample_at, c.observed_attempts)) return false
  const sampleCounts = (x: unknown) => record(x) && count(x.samples) && count(x.unknown_samples) && x.samples + x.unknown_samples === s.attempts && ratio(x.coverage, x.samples, s.attempts)
  if (!waitSourceMatches(w, v.transport, 'attempts') ||
    !(['first_byte', 'first_event', 'first_reasoning', 'first_text'] as const).every(key => {
      const m = w[key]
      return validWait(m) && m.samples + m.unknown_samples === s.attempts && sampleAt(m.latest_sample_at, m.samples)
    })) return false
  if (!record(o) || o.version !== 1 || o.source !== 'canonical_physical_attempt_output' || o.attempts !== s.attempts ||
    !(['max_gap', 'tail_wait'] as const).every(key => {
      const d = o[key]
      return record(d) && sampleCounts(d) && count(d.partial_samples) && d.partial_samples <= d.unknown_samples &&
        (d.samples === 0 ? d.mean_ms === null && d.p95_ms === null && d.max_ms === null : nonnegative(d.mean_ms) && nonnegative(d.p95_ms) && nonnegative(d.max_ms) && d.mean_ms <= d.max_ms + 1e-6 && d.p95_ms <= d.max_ms + 1e-6) &&
        (d.partial_samples === 0 ? d.partial_max_ms === null : nonnegative(d.partial_max_ms)) && sampleAt(d.latest_sample_at, d.samples) && sampleAt(d.latest_partial_at, d.partial_samples)
    })) return false
  const r = o.rate
  return record(r) && sampleCounts(r) && sampleAt(r.latest_sample_at, r.samples) && (r.samples === 0 ? r.tokens_per_second === null && r.non_reasoning_tokens === null && r.window_ms === null :
    count(r.non_reasoning_tokens) && r.non_reasoning_tokens > 0 && nonnegative(r.window_ms) && r.window_ms > 0 && ratio(r.tokens_per_second, r.non_reasoning_tokens * 1000, r.window_ms))
}

function validSourceCacheObservation(value: unknown, observedAt: string, accountID: number, model: string, scope: ProcurementRequestScope['scope']): boolean {
  if (!record(value) || value.version !== 1 || !['not_observed', 'historical', 'invalid_record'].includes(String(value.status)) || !['matching', 'different', 'unknown'].includes(String(value.scope_status)) ||
    Object.keys(value).some(key => !['version', 'status', 'scope_status', 'plan_id', 'result_id', 'started_at', 'finished_at', 'run', 'validity'].includes(key))) return false
  if (value.status !== 'historical') return value.scope_status === 'unknown' && ['plan_id', 'result_id', 'started_at', 'finished_at', 'run', 'validity'].every(key => value[key] === undefined)
  if (!integer(value.plan_id) || !integer(value.result_id) || !instant(value.started_at) || !instant(value.finished_at) ||
    Date.parse(value.started_at) > Date.parse(value.finished_at) || Date.parse(value.finished_at) > Date.parse(observedAt) ||
    !validUpstreamCacheProbeValidity(value.validity, observedAt)) return false
  try {
    const run = readUpstreamCacheProbeRun(value.run)
    if (run.account_id !== accountID || run.settings.model !== model || run.finished_at === null ||
      Date.parse(run.started_at) < Date.parse(value.started_at) || Date.parse(run.finished_at) > Date.parse(value.finished_at) ||
      value.validity.route.status === 'matching' && run.status !== 'completed') return false
    if (value.scope_status === 'matching') {
      const observed = run.rounds.filter(round => round.scope !== null).map(round => round.scope!)
      const optionKeys = ['protocol', 'stream', 'service_tier', 'reasoning_effort', 'capability', 'speed', 'thinking_mode', 'thinking_budget', 'protocol_options', 'reasoning_summary', 'include_encrypted_content', 'text_verbosity'] as const
      if (!observed.length || observed.some(actual => optionKeys.some(key => (actual[key as keyof typeof actual] ?? (key === 'include_encrypted_content' ? false : key === 'thinking_budget' ? 0 : '')) !== (scope[key as keyof typeof scope] ?? (key === 'include_encrypted_content' ? false : key === 'thinking_budget' ? 0 : ''))))) return false
    }
    return true
  } catch { return false }
}

function validSourcePerformance(value: ProcurementPerformanceObservation, at: string, item: ProcurementSourceMapping, scope: ProcurementRequestScope['scope']): boolean {
  if (!record(value) || value.version !== 1 || !['ready', 'scope_not_covered', 'query_failed'].includes(value.status) ||
    Object.keys(value).some(key => !['version', 'status', 'window_from', 'window_until', 'unscoped', 'points'].includes(key)) ||
    !instant(value.window_from) || !instant(value.window_until) || Date.parse(value.window_from) > Date.parse(value.window_until) || Date.parse(value.window_until) > Date.parse(at) ||
    !integer(value.unscoped, 0) || !Array.isArray(value.points) || value.status !== 'ready' && (value.points.length !== 0 || value.unscoped !== 0)) return false
  if (Date.parse(value.window_until) - Date.parse(value.window_from) > 86400000 || value.points.length > 300 ||
    value.status === 'ready' && (scope.capability !== 'text' || !instant(item.updated_at) || Date.parse(value.window_from) < Date.parse(item.updated_at))) return false
  const counts = { candy: 0, pelican: 0, modeltrace: 0 }
  let previous = 0
  return value.points.every(point => {
    if (!record(point) || Object.keys(point).some(key => !['kind', 'started_at', 'state'].includes(key)) ||
      typeof point.kind !== 'string' || !['pelican', 'candy', 'modeltrace'].includes(point.kind) || ++counts[point.kind] > 100 ||
      typeof point.state !== 'string' || !['pass', 'mismatch', 'error', 'unknown'].includes(point.state) ||
      !instant(point.started_at) || Date.parse(point.started_at) < Date.parse(value.window_from) || Date.parse(point.started_at) > Date.parse(value.window_until) || Date.parse(point.started_at) < previous) return false
    previous = Date.parse(point.started_at)
    return true
  })
}

function validSourceModelTraceObservation(value: NonNullable<ProcurementClassification['modeltrace_observation']>, at: string, model: string, scope: ProcurementRequestScope['scope']): boolean {
  if (!record(value) || value.version !== 1 || !['not_observed', 'historical'].includes(value.status) || !['matching', 'different', 'unknown'].includes(value.scope_status) ||
    Object.keys(value).some(key => !['version', 'status', 'scope_status', 'plan_id', 'result_id', 'started_at', 'finished_at', 'run', 'validity'].includes(key))) return false
  if (value.status === 'not_observed') return value.scope_status === 'unknown' && Object.keys(value).every(k => ['version', 'status', 'scope_status'].includes(k))
  if (!integer(value.plan_id) || !integer(value.result_id) || !instant(value.started_at) || !instant(value.finished_at) ||
    Date.parse(value.started_at) > Date.parse(value.finished_at) || Date.parse(value.finished_at) > Date.parse(at) || value.run?.requested_model !== model ||
    !validModelTraceValidity(value.run, value.validity, at)) return false
  if (value.scope_status === 'matching') {
    const actual = value.run.scope
    const keys = ['protocol', 'stream', 'service_tier', 'reasoning_effort', 'capability', 'speed', 'thinking_mode', 'thinking_budget', 'protocol_options', 'reasoning_summary', 'include_encrypted_content', 'text_verbosity'] as const
    if (!actual || keys.some(k => (actual[k] ?? (k === 'include_encrypted_content' ? false : k === 'thinking_budget' ? 0 : '')) !== (scope[k] ?? (k === 'include_encrypted_content' ? false : k === 'thinking_budget' ? 0 : '')))) return false
  }
  return true
}

function validSourceToolObservation(value: ProcurementToolCallObservation, observedAt: string, scope: ProcurementRequestScope['scope']): boolean {
  if (!record(value) || value.version !== 1 || !['historical', 'not_observed', 'scope_not_covered'].includes(value.status)) return false
  const covered = scope.capability === 'text' && scope.protocol === 'responses_http' && scope.stream === true && scope.service_tier === 'unspecified' && scope.reasoning_effort === 'low' && scope.include_encrypted_content === true &&
    !scope.reasoning_summary && !scope.text_verbosity && !scope.thinking_mode && !scope.thinking_budget && !scope.protocol_options && !scope.speed
  if ((value.status === 'scope_not_covered') === covered) return false
  if (value.status !== 'historical') return Object.keys(value).every(key => ['version', 'status'].includes(key))
  const p = value.probe, v = value.validity
  if (!integer(value.plan_id) || !integer(value.result_id) || !instant(value.started_at) || !instant(value.finished_at) ||
    Date.parse(value.started_at) > Date.parse(value.finished_at) || Date.parse(value.finished_at) > Date.parse(observedAt) ||
    !record(p) || p.version !== 1 || p.protocol !== 'responses_http' || !['pass', 'fail', 'inconclusive', 'deferred'].includes(p.status) ||
    !record(v) || v.version !== 1 || !Object.prototype.hasOwnProperty.call(TOOL_CALL_VALIDITY_STATES, v.reason) || v.status !== TOOL_CALL_VALIDITY_STATES[v.reason] || v.evaluated_at !== observedAt) return false
  // A template/model may map on the wire. Only its recorded scope, not the
  // public selector or a matching status string, attests to that wire model.
  const s = p.scope
  if (p.valid_for_seconds !== undefined && p.valid_for_seconds !== 0 && !validToolCallEvidenceLifetime(p.valid_for_seconds) ||
    v.freshness !== undefined && !validToolCallFreshness(p, v, value.finished_at)) return false
  if (s !== undefined && (!record(s) || s.version !== 1 || s.template !== 'add_numbers_v1' || !p.model || s.model !== p.model || s.protocol !== 'responses_http' || s.reasoning_effort !== 'low' || s.stream !== true || s.max_output_tokens !== 512)) return false
  return s !== undefined || (v.status === 'unknown' && v.reason === 'scope_not_observed')
}

export interface UpstreamGroupQuote { id: string; name: string; personal_rate: number | null; public_rate: number | null }
export interface UpstreamGroupChange { kind: 'group_added' | 'group_removed' | 'group_updated'; group_id: string; at: string; before: UpstreamGroupQuote | null; after: UpstreamGroupQuote | null }
export interface UpstreamGroupCatalogView {
  version: 1; account_id: number; platform: string; user_id: number | null; observed_at: string
  catalog: {
    version: 1; provider: 'new_api' | 'sub2api'; scope: 'management_user' | 'call_key'
    status: 'ok' | 'failed' | 'expired' | 'not_observed' | 'authorization_changed'
    attempted_at: string; received_at: string | null; fresh_until: string | null
    groups: UpstreamGroupQuote[]; changes: UpstreamGroupChange[]
  }
  impact: { sources: Array<{ id: number; name: string }>; products: Array<{ id: number; name: string }>; truncated: boolean }
}

const record = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object' && !Array.isArray(value)
const integer = (value: unknown, min = 1): value is number => Number.isSafeInteger(value) && (value as number) >= min
const instant = (value: unknown): value is string => typeof value === 'string' && Number.isFinite(Date.parse(value))

export function validProcurementUnitQuote(value: unknown): value is ProcurementSourceUnitQuote {
  if (!record(value) || value.version !== 1 || value.currency !== 'USD' || value.unit !== 'per_1m_tokens_base_context' ||
    !['estimated', 'partial', 'scope_not_covered', 'evidence_expired', 'rate_unavailable', 'catalog_unavailable', 'model_not_exact', 'provider_mismatch', 'unsupported_scope', 'invalid_catalog'].includes(String(value.status))) return false
  const number = (v: unknown) => typeof v === 'number' && Number.isFinite(v) && v >= 0
  const computed = value.status === 'estimated' || value.status === 'partial'
  if (typeof value.baseline_hash !== 'string' || value.catalog_updated_at !== null && !instant(value.catalog_updated_at) ||
    value.expires_at !== null && !instant(value.expires_at) || value.effective_group_rate !== null && !number(value.effective_group_rate) ||
    !Array.isArray(value.pending) || value.pending.length !== 3 || new Set(value.pending).size !== 3 || !value.pending.every(v => ['supplier_baseline_unverified', 'supplier_components_unverified', 'other_components_unreviewed'].includes(String(v))) ||
    !Array.isArray(value.components) || value.components.length !== (computed ? 4 : 0)) return false
  if (computed && (!/^[a-f0-9]{64}$/.test(value.baseline_hash) || !instant(value.expires_at) || !number(value.effective_group_rate))) return false
  const codes = ['input', 'output', 'cache_read', 'cache_write']
  if (!value.components.every((v, index) => record(v) && v.code === codes[index] &&
    ['estimated', 'not_declared', 'billing_policy_differs'].includes(String(v.status)) && (v.status === 'estimated' ? number(v.amount) : v.amount === null))) return false
  if (value.reference_comparison !== undefined) {
    const comparable = ['catalog_unavailable', 'model_not_exact', 'provider_mismatch', 'unsupported_scope', 'invalid_catalog'].includes(String(value.status))
    if ((!computed && !comparable) || !instant(value.expires_at) || !number(value.effective_group_rate) ||
      !validPriceReferenceComparison(value.reference_comparison, value.components, Number(value.effective_group_rate))) return false
  }
  return !computed || (value.status === 'estimated' ? value.components.every(v => v.status === 'estimated') : value.components.some(v => v.status !== 'estimated'))
}

function validPriceReferenceComparison(value: unknown, components: Array<unknown>, rate: number): boolean {
  if (!record(value) || ![1, 2].includes(Number(value.version)) || typeof value.version !== 'number' ||
    !['not_declared', 'not_compared', 'invalid', 'conflict', 'partial', ...(value.version === 1 ? ['matched', 'different'] : ['within_ceiling', 'exceeds_ceiling'])].includes(String(value.state)) ||
    Object.keys(value).some(key => !['version', 'state', 'components', ...(value.version === 2 ? ['coverage'] : [])].includes(key)) || !Array.isArray(value.components)) return false
  if (value.version === 2 && (!record(value.coverage) || Object.keys(value.coverage).sort().join(',') !== 'cache_retention,context,extra_fees' ||
    value.coverage.context !== 'all' || value.coverage.cache_retention !== 'all' || value.coverage.extra_fees !== 'none')) return false
  if (['not_declared', 'invalid', 'conflict'].includes(String(value.state))) return value.components.length === 0
  if (value.components.length !== 4) return false
  const codes = ['input', 'output', 'cache_read', 'cache_write']
  const unpriced = components.length === 0
  if ((value.state === 'not_compared') !== unpriced) return false
  const decimal = (v: unknown, supplier: boolean): v is string => typeof v === 'string' && (supplier ? /^(0|[1-9][0-9]{0,8})(\.[0-9]{1,12})?$/ : /^(0|[1-9][0-9]*)(\.[0-9]+)?$/).test(v) && v.length <= 350
  const compare = (left: string, right: string) => {
    const [a, af = ''] = left.split('.'), [b, bf = ''] = right.split('.'), scale = Math.max(af.length, bf.length)
    const av = BigInt(a! + af.padEnd(scale, '0')), bv = BigInt(b! + bf.padEnd(scale, '0'))
    return av < bv ? -1 : av > bv ? 1 : 0
  }
  const pass = value.version === 2 ? 'within_ceiling' : 'matched', fail = value.version === 2 ? 'exceeds_ceiling' : 'different'
  let state: string = pass
  for (let i = 0; i < value.components.length; i++) {
    const c = value.components[i], local = components[i]
    if (!record(c) || c.code !== codes[i] || Object.keys(c).sort().join(',') !== 'catalog_price,code,state,supplier_price' ||
      c.supplier_price !== null && !decimal(c.supplier_price, true) || c.catalog_price !== null && !decimal(c.catalog_price, false)) return false
    if (unpriced) {
      if (c.catalog_price !== null || c.state !== (c.supplier_price === null ? 'not_declared' : 'catalog_unavailable') || value.version === 2 && c.supplier_price === null) return false
      continue
    }
    if (!record(local) || c.code !== local.code) return false
    if (value.version === 2 && c.supplier_price === null) return false
    if ((c.catalog_price !== null) !== (local.status === 'estimated')) return false
    if (c.catalog_price !== null) {
      const amount = Number(c.catalog_price) * rate
      if (!Number.isFinite(amount) || typeof local.amount !== 'number' || Math.abs(amount - local.amount) > Math.max(Math.abs(amount), Math.abs(local.amount)) * 1e-9) return false
    }
    const comparison = c.supplier_price === null || c.catalog_price === null ? null : compare(c.catalog_price as string, c.supplier_price as string)
    const expected = c.supplier_price === null ? 'not_declared' : c.catalog_price === null ? 'catalog_unavailable' : (value.version === 2 ? comparison! <= 0 : comparison === 0) ? pass : fail
    if (c.state !== expected) return false
    if (expected === fail) state = fail
    else if (expected !== pass && state === pass) state = 'partial'
  }
  return unpriced ? value.state === 'not_compared' : value.state === state
}

export function validProcurementSourceEvidence(value: unknown): value is ProcurementSourceEvidence {
  if (!record(value) || value.version !== 1 || !instant(value.assessed_at) || !record(value.selection) || !record(value.models)) return false
  const s = value.selection, m = value.models
  const dates = (v: Record<string, unknown>) => (v.observed_at === null || instant(v.observed_at)) && (v.expires_at === null || instant(v.expires_at))
  const live = (v: Record<string, unknown>) => instant(v.observed_at) && instant(v.expires_at) && Date.parse(v.observed_at) <= Date.parse(value.assessed_at as string) && Date.parse(v.expires_at) > Date.parse(value.assessed_at as string)
  const token = (v: unknown, max: number) => typeof v === 'string' && v.length > 0 && v.length <= max && /^[\x21-\x7e]+$/.test(v) && !v.includes('*')
  const selection = ['supplier_declared', 'receipt_confirmed'].includes(String(s.status))
  return ['unavailable', 'not_observed', 'failed', 'invalid', 'expired', 'unverified', 'mismatch', 'supplier_declared', 'receipt_confirmed'].includes(String(s.status)) &&
    ['none', 'new_api.management', 'sub2api.key_billing'].includes(String(s.source)) && typeof s.group_id === 'string' && s.group_id.length <= 256 && dates(s) &&
    (!selection || s.group_id !== '' && live(s) && (s.status === 'supplier_declared' ? s.source === 'new_api.management' : s.source === 'sub2api.key_billing')) &&
    (s.effective_group_rate === undefined || s.effective_group_rate === null || typeof s.effective_group_rate === 'number' && Number.isFinite(s.effective_group_rate) && s.effective_group_rate >= 0) &&
    ['unavailable', 'not_declared', 'invalid', 'expired', 'declared'].includes(String(m.status)) && ['', 'new_api.pricing', 'sub2api.key_billing'].includes(String(m.source)) && typeof m.source_version === 'string' && dates(m) &&
    (m.status !== 'declared' || selection && live(m) && token(m.source_version, 128) && (s.source === 'new_api.management' ? m.source === 'new_api.pricing' : m.source === 'sub2api.key_billing')) &&
    Array.isArray(m.entries) && m.entries.length <= 128 && (m.status === 'declared' ? m.entries.length > 0 : m.entries.length === 0) && m.entries.every(e => record(e) &&
      token(e.model, 200) && token(e.protocol, 64) && token(e.service_tier, 64) && token(e.reasoning_effort, 64) && token(e.context, 64) &&
      (e.capability === undefined || e.capability === 'text' || e.capability === 'client_function' && ['responses_http', 'responses_ws_v2'].includes(String(e.protocol))) &&
      (e.protocol === 'gemini_http' ?
        validGeminiEvidenceScope({ version: 2, protocol: e.protocol, stream: false, model: e.model, capability: e.capability ?? 'text', service_tier: e.service_tier, reasoning_effort: e.reasoning_effort, ...(e.thinking_mode !== undefined ? { thinking_mode: e.thinking_mode } : {}), ...(e.thinking_budget !== undefined ? { thinking_budget: e.thinking_budget } : {}), protocol_options: e.protocol_options }) &&
          e.speed === undefined && e.reasoning_summary === undefined && e.include_encrypted_content === undefined && e.text_verbosity === undefined :
        e.protocol === 'messages_http' ?
        (!['covered', 'excluded'].includes(String(e.conclusion)) && e.speed === undefined && e.protocol_options === undefined && e.thinking_mode === undefined && e.thinking_budget === undefined || validMessagesEvidenceScope({ version: e.speed === undefined ? 2 : 6, ...(e.speed !== undefined ? { speed: e.speed } : {}), protocol: e.protocol, stream: false, model: e.model, capability: e.capability ?? 'text', service_tier: e.service_tier, reasoning_effort: e.reasoning_effort,
          ...(e.thinking_mode !== undefined ? { thinking_mode: e.thinking_mode } : {}), ...(e.thinking_budget !== undefined ? { thinking_budget: e.thinking_budget } : {}), ...(e.protocol_options !== undefined ? { protocol_options: e.protocol_options } : {}) })) &&
          e.reasoning_summary === undefined && e.include_encrypted_content === undefined && e.text_verbosity === undefined :
        e.speed === undefined && e.thinking_mode === undefined && e.thinking_budget === undefined && e.protocol_options === undefined) &&
      (e.group_rate_applies === null || typeof e.group_rate_applies === 'boolean') && ['covered', 'excluded', 'unknown', 'conflict', 'expired'].includes(String(e.conclusion)) &&
      (e.reasoning_summary === undefined || ['none', 'auto', 'concise', 'detailed'].includes(String(e.reasoning_summary))) &&
      (e.include_encrypted_content === undefined || typeof e.include_encrypted_content === 'boolean') && (e.text_verbosity === undefined || ['low', 'medium', 'high'].includes(String(e.text_verbosity))) &&
      (e.unit_quote === undefined || validProcurementUnitQuote(e.unit_quote) && (!['estimated', 'partial'].includes(e.unit_quote.status) && e.unit_quote.reference_comparison === undefined || e.conclusion === 'covered' &&
        e.unit_quote.effective_group_rate === s.effective_group_rate && Date.parse(e.unit_quote.expires_at!) <= Date.parse(m.expires_at as string) &&
        Date.parse(e.unit_quote.expires_at!) <= Date.parse(s.expires_at as string) && Date.parse(e.unit_quote.expires_at!) > Date.parse(value.assessed_at as string))))
}

export function validUpstreamGroupCatalog(value: unknown): value is UpstreamGroupCatalogView {
  const rate = (v: unknown) => v === null || typeof v === 'number' && Number.isFinite(v) && v >= 0 && v <= 1e6
  const quote = (v: unknown) => record(v) && typeof v.id === 'string' && v.id.length > 0 && v.id.length <= 256 && typeof v.name === 'string' && rate(v.personal_rate) && rate(v.public_rate)
  if (!record(value) || value.version !== 1 || !integer(value.account_id) || typeof value.platform !== 'string' || !instant(value.observed_at) || !record(value.catalog) || !record(value.impact)) return false
  const c = value.catalog, impact = value.impact
  return c.version === 1 && ['ok', 'failed', 'expired', 'not_observed', 'authorization_changed'].includes(String(c.status)) &&
    (c.provider === 'new_api' && c.scope === 'management_user' && integer(value.user_id) || c.provider === 'sub2api' && c.scope === 'call_key' && value.user_id === null) &&
    instant(c.attempted_at) && (c.received_at === null || instant(c.received_at)) && (c.fresh_until === null || instant(c.fresh_until)) &&
    (c.status !== 'ok' || instant(c.received_at) && instant(c.fresh_until) && Date.parse(c.fresh_until) > Date.parse(c.received_at) && Date.parse(c.fresh_until) > Date.parse(value.observed_at)) &&
    Array.isArray(c.groups) && c.groups.length <= 1024 && c.groups.every(quote) && new Set(c.groups.map(g => g.id)).size === c.groups.length &&
    Array.isArray(c.changes) && c.changes.length <= 100 && c.changes.every(v => record(v) && ['group_added', 'group_removed', 'group_updated'].includes(String(v.kind)) && typeof v.group_id === 'string' && instant(v.at) &&
      (v.before === null || quote(v.before) && record(v.before) && v.before.id === v.group_id) && (v.after === null || quote(v.after) && record(v.after) && v.after.id === v.group_id) &&
      (v.kind === 'group_added' ? v.before === null && v.after !== null : v.kind === 'group_removed' ? v.before !== null && v.after === null : v.before !== null && v.after !== null)) &&
    ['sources', 'products'].every(key => Array.isArray(impact[key]) && impact[key].length <= 100 && impact[key].every(v => record(v) && integer(v.id) && typeof v.name === 'string')) && typeof impact.truncated === 'boolean'
}

export async function getUpstreamGroupCatalog(accountID: number, signal?: AbortSignal): Promise<UpstreamGroupCatalogView> {
  const { data } = await apiClient.get<unknown>(`/admin/accounts/${accountID}/upstream-billing-probe/catalog`, { signal })
  if (!validUpstreamGroupCatalog(data) || data.account_id !== accountID) throw new Error('Invalid upstream group quotation response')
  return data
}

export function validProcurementSourceMapping(value: unknown): value is ProcurementSourceMapping {
  if (!record(value)) return false
  return ['site_id', 'source_group_id', 'site_revision', 'source_group_revision', 'local_group_id'].every(key => integer(value[key])) &&
    ['id', 'account_id', 'revision'].every(key => integer(value[key], 0)) &&
    ['site_code', 'site_name', 'platform', 'external_group_id', 'external_group_name', 'local_group_name', 'local_group_platform', 'local_group_status', 'account_name', 'account_platform', 'account_status'].every(key => typeof value[key] === 'string') &&
    value.site_code !== '' && value.external_group_id !== '' &&
    ['source_group_enabled', 'local_group_deleted', 'account_deleted', 'in_local_group', 'enabled'].every(key => typeof value[key] === 'boolean') &&
    ['pending_verification', 'paused', 'blocked', 'review_required'].includes(String(value.conclusion)) &&
    ['current', 'changed', 'unknown'].includes(String(value.route_identity)) &&
    value.source_identity === 'declared' && value.fixed_group_selection === 'unverified' && value.dispatchable === false &&
    (value.evidence === undefined || validProcurementSourceEvidence(value.evidence)) &&
    (value.evidence === undefined || !['supplier_declared', 'receipt_confirmed'].includes(String((value.evidence as ProcurementSourceEvidence).selection.status)) || (value.evidence as ProcurementSourceEvidence).selection.group_id === value.external_group_id) &&
    Array.isArray(value.reasons) && value.reasons.length > 0 && value.reasons.every(reason => typeof reason === 'string') &&
    instant(value.updated_at) && (value.account_id === 0 ? value.id === 0 && value.revision === 0 : integer(value.id) && integer(value.revision))
}
function validSiteSummary(site: unknown, platform: string): site is ProcurementSiteSummary {
  return record(site) && integer(site.id) && typeof site.name === 'string' && !!site.name && typeof site.code === 'string' && !!site.code &&
    integer(site.rows) && integer(site.groups) && site.groups <= site.rows &&
    integer(site.pending, 0) && integer(site.paused, 0) && integer(site.problems, 0) && site.pending + site.paused + site.problems === site.rows &&
    Array.isArray(site.platforms) && site.platforms.length > 0 && site.platforms.length <= site.groups && new Set(site.platforms).size === site.platforms.length &&
    site.platforms.every(v => typeof v === 'string' && v && (!platform || v === platform))
}

function validSiteInventory(value: unknown, total: number, page: number, size: number, items: ProcurementSourceMapping[]) {
  if (!record(value) || typeof value.problems_only !== 'boolean' || typeof value.platform !== 'string' ||
    !integer(value.site_id, 0) || !integer(value.site_page, 0) || !integer(value.site_count, 0) || !integer(value.rows, 0) || value.rows > 10000 ||
    !integer(value.problem_sites, 0) || !integer(value.problems, 0) || value.site_count > value.rows || value.problem_sites > value.site_count ||
    value.problem_sites > value.problems || value.site_count - value.problem_sites > value.rows - value.problems ||
    (!value.problem_sites && value.problems) || (!value.site_count && value.rows) || total !== (value.problems_only ? value.problem_sites : value.site_count) ||
    !Array.isArray(value.sites) || value.sites.length !== Math.min(size, Math.max(0, total - (page - 1) * size))) return false
  const ids = new Set<number>(), codes = new Set<string>()
  let rows = 0, problems = 0, affected = 0, selected: ProcurementSiteSummary | undefined
  for (const site of value.sites) {
    if (!validSiteSummary(site, value.platform) || ids.has(site.id) || codes.has(site.code) || value.problems_only && !site.problems) return false
    ids.add(site.id); codes.add(site.code)
    rows += site.rows; problems += site.problems
    if (site.problems) affected++
    if (site.id === value.site_id) selected = site
  }
  const otherSites = value.site_count - ids.size, otherAffected = value.problem_sites - affected
  const otherRows = value.rows - rows, otherProblems = value.problems - problems
  if (otherAffected < 0 || otherAffected > otherSites || otherProblems < otherAffected || otherRows - otherProblems < otherSites - otherAffected ||
    !otherAffected && otherProblems || !otherSites && otherRows) return false
  if (!value.site_id) return value.site_page === 0 && !items.length
  if (!selected || !value.site_page || !items.length) return false
  const count = value.problems_only ? selected.problems : selected.rows
  if (items.length !== Math.min(size, count - (value.site_page - 1) * size)) return false
  const seen = new Set<number>(), groups = new Set<number>()
  let issues = 0, paused = 0
  for (const item of items) {
    const key = item.id || -item.source_group_id
    if (seen.has(key) || item.site_id !== selected.id || item.site_code !== selected.code || item.site_name !== selected.name || !selected.platforms.includes(item.platform)) return false
    seen.add(key); groups.add(item.source_group_id)
    if (item.conclusion === 'blocked' || item.conclusion === 'review_required') issues++
    if (item.conclusion === 'paused') paused++
  }
  return groups.size <= selected.groups && (!value.problems_only || issues === items.length) && issues <= selected.problems &&
    paused <= selected.paused && items.length - issues - paused <= selected.pending
}

export function validProcurementSourcePage(value: unknown): value is ProcurementSourcePage {
  if (!record(value) || value.version !== 1 || !instant(value.observed_at) || !integer(value.page) ||
    (value.local_group_id !== undefined && !integer(value.local_group_id)) || !integer(value.page_size) || value.page_size > 100 ||
    !integer(value.total, 0) || !Array.isArray(value.items) || value.items.length > value.page_size || !value.items.every(validProcurementSourceMapping)) return false
  return value.inventory === undefined ? value.total >= value.items.length : value.local_group_id === undefined &&
    validSiteInventory(value.inventory, value.total, value.page, value.page_size, value.items)
}

const base = '/admin/upstream-procurement/source-mappings'
export interface ProcurementClaimAccount {
  account_id: number; name?: string; platform?: string; catalog_supported?: boolean
  mapping_id?: number; site_code?: string; site_name?: string; external_group_id?: string
}

export async function listProcurementClaims(ids: number[], signal?: AbortSignal): Promise<ProcurementClaimAccount[]> {
  if (!ids.length || ids.length > supplyImpactLimit || !exactAccountIDs(ids, ids.length)) throw new Error('Invalid account selection')
  const { data } = await apiClient.get<unknown>(base, { params: { view: 'claims', ids: ids.join(',') }, signal })
  const text = (v: unknown) => typeof v === 'string' && v.trim().length > 0
  if (!record(data) || data.version !== 1 || !Array.isArray(data.items) || data.items.length !== ids.length ||
    !data.items.every((row, i) => {
      if (!record(row) || row.account_id !== ids[i]) return false
      if (row.platform === undefined) return Object.keys(row).length === 1
      if (!text(row.platform) || !text(row.name) || typeof row.catalog_supported !== 'boolean') return false
      return row.mapping_id === undefined
        ? row.site_code === undefined && row.site_name === undefined && row.external_group_id === undefined
        : integer(row.mapping_id) && text(row.site_code) && text(row.site_name) && text(row.external_group_id)
    })) throw new Error('Unverified supplier account selection')
  return data.items
}

export async function reviewProcurementRegistration(target: RegistrationTarget, signal?: AbortSignal): Promise<ProcurementRegistration> {
  const { account_id, local_group_id, platform } = target
  if (!integer(account_id) || !integer(local_group_id) || !platform) throw new Error('Invalid registration selection')
  const { data } = await apiClient.get<ProcurementRegistration>(base, { params: { view: 'registration', account_id, local_group_id, platform }, signal })
  if (!data || data.account_id !== account_id || data.local_group_id !== local_group_id || data.platform !== platform ||
    !['join', 'declare', 'registered', 'sales', 'quality', 'restricted'].includes(data.action) ||
    typeof data.mixed !== 'boolean' || data.mixed && data.action !== 'join' ||
    (data.action === 'registered' ? !integer(data.mapping_id) : data.mapping_id !== undefined) ||
    (data.action === 'join' || data.action === 'declare' ? typeof data.version_key !== 'string' || !/^[a-f0-9]{64}$/.test(data.version_key) : data.version_key !== undefined)) {
    throw new Error('Registration review not verified')
  }
  return data
}

export function matchesRegistration(data: ProcurementSourceMapping, command: CreateProcurementSourceMapping) {
  return data.id > 0 && data.site_code === command.site_code && data.site_name === command.site_name &&
    data.external_group_id === command.external_group_id && data.external_group_name === command.external_group_name &&
    data.local_group_id === command.local_group_id && data.account_id === command.account_id && data.platform === command.platform &&
    data.account_platform === command.platform && data.local_group_platform === command.platform && data.in_local_group &&
    !data.account_deleted && !data.local_group_deleted && data.route_identity === 'current' && data.enabled
}

export async function listProcurementSources(params: ProcurementSourceQuery, signal?: AbortSignal): Promise<ProcurementSourcePage> {
  if (params.local_group_id !== undefined && (!integer(params.local_group_id) || params.view) ||
    (params.site_id !== undefined || params.site_page !== undefined) && (!params.view || !integer(params.site_id) || !integer(params.site_page))) throw new Error('Invalid source group filter')
  const { data } = await apiClient.get<unknown>(base, { params, signal })
  if (!validProcurementSourcePage(data) || data.page !== params.page || data.page_size !== params.page_size || data.local_group_id !== params.local_group_id ||
    data.items.some(item => params.local_group_id !== undefined && item.local_group_id !== params.local_group_id || !!params.platform && item.platform !== params.platform)) throw new Error('Invalid source inventory response')
  const inventory = data.inventory
  // Old servers can answer an unfiltered first-level request with row pages.
  // Their response never proves an exact site or a cross-page problem filter.
  if (inventory ? !params.view || inventory.platform !== params.platform || inventory.problems_only !== (params.view === 'problems') ||
    inventory.site_id !== (params.site_id ?? 0) || inventory.site_page !== (params.site_page ?? 0) : params.view === 'problems' || params.site_id !== undefined) throw new Error('Invalid source site response')
  return data
}
export async function getProcurementSource(id: number): Promise<ProcurementSourceMapping> {
  const { data } = await apiClient.get<unknown>(`${base}/${id}`)
  if (!validProcurementSourceMapping(data) || data.id !== id) throw new Error('Invalid source mapping response')
  return data
}
export async function createProcurementSource(command: CreateProcurementSourceMapping): Promise<ProcurementSourceMapping> {
  const { data } = await apiClient.post<unknown>(base, command)
  if (!validProcurementSourceMapping(data) || !matchesRegistration(data, command)) throw new Error('Invalid source mapping receipt')
  return data
}
export async function setProcurementSourceEnabled(item: ProcurementSourceMapping): Promise<ProcurementSourceMapping> {
  const { data } = await apiClient.put<unknown>(`${base}/${item.id}`, { version: 1, expected_revision: item.revision, enabled: !item.enabled, confirm: true })
  if (!validProcurementSourceMapping(data) || data.id !== item.id || data.revision !== item.revision + 1 || data.enabled !== !item.enabled) throw new Error('Invalid source mapping receipt')
  return data
}
export async function deleteProcurementSource(item: ProcurementSourceMapping): Promise<void> {
  const { data } = await apiClient.delete<{ deleted: number }>(`${base}/${item.id}`, { data: { version: 1, expected_revision: item.revision, confirm: true } })
  if (data?.deleted !== item.id) throw new Error('Invalid deletion receipt')
}
