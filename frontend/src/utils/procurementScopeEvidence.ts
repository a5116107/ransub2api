import type { AvailabilityScopeEvidence, QualityScopeEvidence, ProcurementComponentPrice, ProcurementClassification, ProcurementEvaluatedGate } from '@/api/admin/procurementCatalog'
import qualityMessages from '@/i18n/locales/en/upstreamOps'
import { validProcurementCacheRequirement } from '@/utils/procurementPolicy'

export const openAIServiceTiers: readonly string[] = ['unspecified', 'auto', 'default', 'priority', 'flex', 'scale']
export const openAIReasoningEfforts: readonly string[] = ['unspecified', 'none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max']

// Quote strings can differ beyond the precision of a JavaScript number.
function comparePrice(left: string, right: string) {
  const [a, af = ''] = left.split('.'), [b, bf = ''] = right.split('.'), scale = Math.max(af.length, bf.length)
  const av = BigInt(a! + af.padEnd(scale, '0')), bv = BigInt(b! + bf.padEnd(scale, '0'))
  return av < bv ? -1 : av > bv ? 1 : 0
}

// Only for validated rows. An inclusive ceiling check is not a positive spread.
export function procurementComponentPriceState(row: ProcurementComponentPrice['components'][number]) {
  if (row.state !== 'pass' || row.purchase === null || row.sale === null || comparePrice(row.purchase, row.sale) !== 0) return row.state
  return comparePrice(row.sale, '0') === 0 ? 'free' : 'breakEven'
}

export function procurementPreviewReason(reason: string | undefined) {
  if (!reason || ['candidate_sources_unconfirmed', 'candidate_source_not_approved', 'profit_gate_disabled', 'product_inactive', 'account_not_in_product'].includes(reason)) return ''
  if (reason === 'rejected_procurement_bucket') return 'upstreamOps.procurement.bucketRejected'
  if (reason === 'rejected_procurement_catalog_unavailable' || reason === 'catalog_unavailable') return 'upstreamOps.procurement.catalogUnavailable'
  if (typeof reason === 'string') {
    if (reason.startsWith('rejected_') && Object.prototype.hasOwnProperty.call(qualityMessages.productImpact.classes, reason)) return `upstreamOps.productImpact.classes.${reason}`
    if (Object.prototype.hasOwnProperty.call(qualityMessages.procurement.previewReasons, reason)) return `upstreamOps.procurement.previewReasons.${reason}`
  }
  return 'upstreamOps.procurement.previewReasons.unknown'
}

export function validProcurementComponentPrice(value: unknown, observedAt: string): value is ProcurementComponentPrice {
  const object = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v)
  const keys = (v: Record<string, unknown>, expected: string) => Object.keys(v).sort().join(',') === expected
  if (!object(value) || ![1, 2].includes(Number(value.version)) || typeof value.version !== 'number' ||
    !keys(value, value.version === 2 && value.coverage !== undefined ? 'basis,billing_model,components,coverage,currency,evaluated_at,reason,state,unit,valid_until,version' : 'basis,billing_model,components,currency,evaluated_at,reason,state,unit,valid_until,version') ||
    value.currency !== 'USD' || value.unit !== 'per_1m_tokens' || !(value.version === 1 ? ['group_default_base_context', 'user_group_base_context'] : ['group_default_text_charge_envelope', 'user_group_text_charge_envelope']).includes(String(value.basis)) ||
    !['pass', 'fail', 'unknown'].includes(String(value.state)) || typeof value.reason !== 'string' ||
    !Object.prototype.hasOwnProperty.call(qualityMessages.procurement.componentPrice.reasons, value.reason) ||
    value.evaluated_at !== observedAt || !Number.isFinite(Date.parse(observedAt)) || typeof value.billing_model !== 'string' || value.billing_model.length > 200 ||
    !Array.isArray(value.components)) return false
  const modes = ['aggregate', '5m', '1h', '30m', '12h']
  if (value.version === 2 && (value.components.length > 0 || value.coverage !== undefined) &&
    (!object(value.coverage) || !keys(value.coverage, 'cache_modes,context_bands') || !Number.isSafeInteger(value.coverage.context_bands) || Number(value.coverage.context_bands) < 1 || Number(value.coverage.context_bands) > 129 ||
      !Array.isArray(value.coverage.cache_modes) || value.coverage.cache_modes.join(',') !== modes.join(','))) return false
  if (value.components.length === 0) return value.state === 'unknown' && value.valid_until === null && !['base_components_covered', 'text_charge_envelope_covered', 'component_exceeds_limit', 'components_unconfirmed'].includes(value.reason)
  if (value.components.length !== 4 || !value.billing_model || typeof value.valid_until !== 'string' ||
    !Number.isFinite(Date.parse(value.valid_until)) || Date.parse(value.valid_until) <= Date.parse(observedAt) || Date.parse(value.valid_until) > Date.parse(observedAt) + 30000) return false
  const decimal = (v: unknown): v is string => typeof v === 'string' && v.length <= 700 && /^(0|[1-9][0-9]*)(\.[0-9]+)?$/.test(v)
  let state = 'pass'
  const codes = ['input', 'output', 'cache_read', 'cache_write']
  for (const [i, row] of value.components.entries()) {
    if (!object(row) || !keys(row, value.version === 2 && row.witness !== undefined ? 'code,limit,purchase,sale,state,witness' : 'code,limit,purchase,sale,state') || row.code !== codes[i] ||
      ![row.purchase, row.sale, row.limit].every(amount => amount === null || decimal(amount)) || (row.sale === null) !== (row.limit === null)) return false
    if (value.version === 2 && (row.sale === null ? row.witness !== undefined : !object(row.witness) || !keys(row.witness, 'cache_mode,context_tokens') ||
      !Number.isSafeInteger(row.witness.context_tokens) || Number(row.witness.context_tokens) < (row.code === 'output' ? 0 : 1) || Number(row.witness.context_tokens) >= 2147483647 ||
      !((row.code === 'cache_write' ? modes : ['none']).includes(String(row.witness.cache_mode))))) return false
    if (row.limit !== null && comparePrice(row.limit as string, row.sale as string) > 0) return false
    const expected = row.purchase === null || row.limit === null ? 'unknown' : comparePrice(row.purchase as string, row.limit as string) > 0 ? 'fail' : 'pass'
    if (row.state !== expected) return false
    if (expected === 'fail') state = 'fail'
    else if (expected === 'unknown' && state === 'pass') state = 'unknown'
  }
  const reason = state === 'pass' ? value.version === 2 ? 'text_charge_envelope_covered' : 'base_components_covered' : state === 'fail' ? 'component_exceeds_limit' : 'components_unconfirmed'
  return value.state === state && value.reason === reason
}

export function validAvailabilityEvidence(e: AvailabilityScopeEvidence, observedAt: string): boolean {
  if (!e || e.version !== 1 || !['pass', 'fail', 'unknown', 'not_configured'].includes(e.status) ||
    !Object.prototype.hasOwnProperty.call(qualityMessages.procurement.availabilityReasons, e.reason) || e.reason === 'expired' ||
    !Number.isFinite(Date.parse(e.evaluated_at)) || Date.parse(e.evaluated_at) !== Date.parse(observedAt) ||
    !Number.isSafeInteger(e.rule_count) || e.rule_count < 0 || !Number.isSafeInteger(e.confirmed_rules) || e.confirmed_rules < 0 || e.confirmed_rules > e.rule_count ||
    e.valid_until !== null && (typeof e.valid_until !== 'string' || !Number.isFinite(Date.parse(e.valid_until)))) return false
  if (e.status === 'pass') return e.reason === 'all_rules_passed' && e.rule_count > 0 && e.confirmed_rules === e.rule_count && e.valid_until !== null && Date.parse(e.valid_until) > Date.parse(e.evaluated_at)
  if (e.status === 'fail') return e.reason === 'availability_not_confirmed' && e.rule_count > e.confirmed_rules && e.valid_until !== null && Date.parse(e.valid_until) > Date.parse(e.evaluated_at)
  if (e.status === 'not_configured') return e.reason === 'availability_not_configured' && e.rule_count === 0 && e.confirmed_rules === 0 && e.valid_until === null
  return !['all_rules_passed', 'availability_not_configured'].includes(e.reason) && (e.rule_count === 0 || e.confirmed_rules < e.rule_count)
}
export function validQualityEvidence(q: QualityScopeEvidence, observedAt: string): boolean {
  if (q?.model_behavior !== undefined && !validModelBehaviorEvidence(q, observedAt)) return false
  const count = (n: number, max = 4096) => Number.isSafeInteger(n) && n >= 0 && n <= max
  const knownReason = (reason: string) => typeof reason === 'string' && Object.prototype.hasOwnProperty.call(qualityMessages.procurement.qualityReasons, reason)
  const knownStatus = (status: string) => ['pass', 'fail', 'unknown', 'not_configured'].includes(status)
  if (!q || q.version !== 1 || q.model_identity !== 'unknown' || !knownStatus(q.status) || !knownReason(q.reason) ||
    typeof q.evaluated_at !== 'string' || !Number.isFinite(Date.parse(q.evaluated_at)) || Date.parse(q.evaluated_at) !== Date.parse(observedAt) ||
    !count(q.rule_count, 512) || !count(q.confirmed_rules, q.rule_count) || !count(q.other_scope_rules, 512) ||
    q.rule_count + q.other_scope_rules > 512 || !count(q.samples) || !count(q.valid_samples, q.samples) || !Array.isArray(q.rules) || q.rules.length !== q.rule_count) return false
  const window = (valid: number, until: string | null) => valid === 0 ? until === null : typeof until === 'string' && Number.isFinite(Date.parse(until)) && Date.parse(until) > Date.parse(q.evaluated_at)
  const ids = new Set<number>()
  for (const rule of q.rules) {
    if (!rule || !Number.isSafeInteger(rule.plan_id) || rule.plan_id < 1 || ids.has(rule.plan_id) || !['pass', 'fail', 'unknown'].includes(rule.status) || !knownReason(rule.reason) ||
      !count(rule.samples) || !count(rule.valid_samples, rule.samples) || !window(rule.valid_samples, rule.valid_until) ||
      rule.status === 'unknown' && (['all_rules_passed', 'all_samples_passed', 'answer_incorrect', 'quality_not_configured'].includes(rule.reason) || rule.samples > 0 && rule.valid_samples === rule.samples) ||
      rule.status === 'pass' && (rule.samples === 0 || rule.valid_samples !== rule.samples || rule.reason !== 'all_samples_passed') ||
      rule.status === 'fail' && (rule.valid_samples === 0 || rule.reason !== 'answer_incorrect')) return false
    ids.add(rule.plan_id)
  }
  const passes = q.rules.filter(r => r.status === 'pass').length, failed = q.rules.some(r => r.status === 'fail')
  if (q.confirmed_rules !== passes || q.samples !== q.rules.reduce((sum, r) => sum + r.samples, 0) || q.valid_samples !== q.rules.reduce((sum, r) => sum + r.valid_samples, 0) || !window(q.valid_samples, q.valid_until)) return false
  const deadlines = q.rules.flatMap(r => r.valid_until === null ? [] : [Date.parse(r.valid_until)])
  if (deadlines.length && Date.parse(q.valid_until!) !== Math.min(...deadlines)) return false
  if (q.status === 'pass') return q.rule_count > 0 && passes === q.rule_count && !failed && q.reason === 'all_rules_passed'
  if (q.status === 'fail') return failed && q.reason === 'answer_incorrect'
  if (q.status === 'not_configured') return q.rule_count === 0 && q.other_scope_rules === 0 && q.reason === 'quality_not_configured'
  return !failed && (q.rule_count === 0 || passes < q.rule_count) && ['evidence_not_observed', 'account_unavailable', 'coverage_limit', 'scope_unconfirmed', 'scope_unobserved', 'invalid_rule', 'invalid_sample', 'rule_unconfirmed'].includes(q.reason)
}

export function validMessagesEvidenceScope(scope: unknown): boolean {
  if (!scope || typeof scope !== 'object') return false
  const s = scope as Record<string, unknown>
  return (s.speed === undefined ? s.version === 2 : s.version === 6 && ['standard', 'fast'].includes(String(s.speed))) && s.capability === 'text' && typeof s.model === 'string' && /^[!-~]{1,200}$/.test(s.model) &&
    s.protocol === 'messages_http' && typeof s.stream === 'boolean' &&
    Object.keys(s).every(k => ['version', 'protocol', 'stream', 'model', 'service_tier', 'reasoning_effort', 'capability', 'thinking_mode', 'thinking_budget', 'protocol_options', 'speed'].includes(k)) &&
    ['unspecified', 'auto', 'standard_only'].includes(String(s.service_tier)) && ['unspecified', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'].includes(String(s.reasoning_effort)) &&
    typeof s.protocol_options === 'string' && /^[a-f0-9]{64}$/.test(s.protocol_options) && (s.thinking_mode === undefined || typeof s.thinking_mode === 'string' && ['', 'disabled', 'adaptive', 'enabled'].includes(s.thinking_mode)) &&
    (s.thinking_mode === 'enabled' ? Number.isSafeInteger(s.thinking_budget) && Number(s.thinking_budget) > 0 : s.thinking_budget === undefined || s.thinking_budget === 0)
}

export function validGeminiEvidenceScope(scope: unknown): boolean {
  if (!scope || typeof scope !== 'object') return false
  const s = scope as Record<string, unknown>
  if (s.version !== 2 || s.protocol !== 'gemini_http' || s.capability !== 'text' || typeof s.stream !== 'boolean' ||
    typeof s.model !== 'string' || !/^[A-Za-z0-9_.-]{1,128}$/.test(s.model) || /^\.+$/.test(s.model) || s.service_tier !== 'unspecified' ||
    typeof s.protocol_options !== 'string' || !/^[a-f0-9]{64}$/.test(s.protocol_options) ||
    !Object.keys(s).every(k => ['version', 'protocol', 'stream', 'model', 'service_tier', 'reasoning_effort', 'capability', 'thinking_mode', 'thinking_budget', 'protocol_options'].includes(k))) return false
  if (s.thinking_mode === 'level') return ['minimal', 'low', 'medium', 'high'].includes(String(s.reasoning_effort)) && (s.thinking_budget === undefined || s.thinking_budget === 0)
  if (s.reasoning_effort !== 'unspecified') return false
  if (s.thinking_mode === 'budget') return Number.isSafeInteger(s.thinking_budget ?? 0) && Number(s.thinking_budget ?? 0) >= -1
  return (s.thinking_mode === undefined || s.thinking_mode === '') && (s.thinking_budget === undefined || s.thinking_budget === 0)
}

export function validModelBehaviorEvidence(q: QualityScopeEvidence, observedAt: string): boolean {
  const b = q?.model_behavior
  if (!b || Object.keys(b).sort().join(',') !== 'account_id,answer_state,evaluated_at,fingerprint_plan_id,fingerprint_result_id,fingerprint_state,model_identity,reason,scope,status,valid_until,version' ||
    b.version !== 1 || b.model_identity !== 'unknown' || q.model_identity !== 'unknown' || b.evaluated_at !== q.evaluated_at || Date.parse(b.evaluated_at) !== Date.parse(observedAt) ||
    !['pass', 'fail', 'unknown'].includes(b.status) || !['pass', 'fail', 'unknown'].includes(b.answer_state) || !['consistent', 'different', 'unknown'].includes(b.fingerprint_state) ||
    !Number.isSafeInteger(b.account_id) || b.account_id < 0 || !Number.isSafeInteger(b.fingerprint_plan_id) || b.fingerprint_plan_id < 0 || !Number.isSafeInteger(b.fingerprint_result_id) || b.fingerprint_result_id < 0) return false
  if (b.scope === null) return b.account_id === 0 && b.status === 'unknown' && b.reason === 'scope_unconfirmed' && b.answer_state === 'unknown' && b.fingerprint_state === 'unknown' && b.valid_until === null && b.fingerprint_plan_id === 0 && b.fingerprint_result_id === 0
  if (b.account_id < 1 || ![2, 3, 4, 5, 6].includes(b.scope.version) || typeof b.scope.model !== 'string' || !b.scope.model || b.scope.model.length > 200 ||
    typeof b.scope.stream !== 'boolean' || !['responses_http', 'responses_ws_v2', 'chat_http', 'messages_http'].includes(b.scope.protocol) || !b.scope.service_tier || !b.scope.reasoning_effort) return false
  if (b.scope.protocol === 'messages_http' && !validMessagesEvidenceScope(b.scope)) return false
  const knownFingerprint = b.fingerprint_state !== 'unknown'
  if (knownFingerprint ? b.fingerprint_plan_id < 1 || b.fingerprint_result_id < 1 : b.fingerprint_plan_id !== 0 || b.fingerprint_result_id !== 0) return false
  if (b.answer_state !== 'unknown' && b.answer_state !== q.status) return false
  if (b.status === 'unknown') return ['answer_not_confirmed', 'fingerprint_not_confirmed'].includes(b.reason) && b.answer_state !== 'fail' && b.fingerprint_state !== 'different' && b.valid_until === null
  if (typeof b.valid_until !== 'string' || !Number.isFinite(Date.parse(b.valid_until)) || Date.parse(b.valid_until) <= Date.parse(observedAt)) return false
  if (b.status === 'pass') return b.reason === 'answer_fingerprint_passed' && b.answer_state === 'pass' && b.fingerprint_state === 'consistent' &&
    q.status === 'pass' && q.valid_until !== null && Date.parse(b.valid_until) <= Date.parse(q.valid_until)
  return b.reason === 'answer_incorrect' && b.answer_state === 'fail' || b.reason === 'fingerprint_different' && b.fingerprint_state === 'different'
}

type ProductPreview = NonNullable<ProcurementClassification['product_procurement']>
function priceGateState(product: ProductPreview) {
  return product.state === 'constraints_passed' ? 'pass' : ['product_inactive', 'not_associated'].includes(product.state) || product.state === 'blocked' && ['rejected_threshold', 'rejected_procurement_range', 'rejected_procurement_source', 'rejected_procurement_bucket', 'rejected_account_sale_rate_mismatch'].includes(product.price_class) ? 'fail' : 'unknown'
}

function validPriceSnapshot(product: ProductPreview, observedAt: string): boolean {
  const until = product.price_valid_until
  if (priceGateState(product) === 'unknown') return until === null
  return typeof until === 'string' && Number.isFinite(Date.parse(until)) &&
    Date.parse(until) > Date.parse(observedAt) && Date.parse(until) <= Date.parse(observedAt) + 30000
}

function validAccountControls(controls: ProductPreview['account_controls'], observedAt: string): boolean {
  if (!controls || controls.version !== 1 || !['pass', 'fail', 'unknown'].includes(controls.state) ||
    !Object.prototype.hasOwnProperty.call(qualityMessages.procurement.accountControlsReasons, controls.reason) ||
    !Number.isFinite(Date.parse(controls.evaluated_at)) || Date.parse(controls.evaluated_at) !== Date.parse(observedAt)) return false
  if (controls.state === 'unknown') return ['account_unavailable', 'account_state_unconfirmed'].includes(controls.reason) && controls.valid_until === null
  if (typeof controls.valid_until !== 'string' || !Number.isFinite(Date.parse(controls.valid_until)) ||
    Date.parse(controls.valid_until) <= Date.parse(observedAt) || Date.parse(controls.valid_until) > Date.parse(observedAt) + 30000) return false
  return controls.state === 'pass' ? controls.reason === 'account_controls_passed' :
    ['account_inactive', 'scheduling_disabled', 'performance_paused', 'account_expired', 'account_overloaded', 'account_rate_limited', 'account_cooldown', 'account_quota_exceeded', 'shared_capacity_unavailable'].includes(controls.reason)
}

function validProductCache(item: ProcurementClassification, observedAt: string): boolean {
  const cache = item.product_procurement?.cache
  if (!cache || cache.version !== 1 || !['pass', 'fail', 'unknown'].includes(cache.state) ||
    !validProcurementCacheRequirement(cache.requirement) || cache.requirement.mode !== 'current_probe' ||
    cache.reason !== `cache_${cache.state === 'pass' ? 'passed' : cache.state === 'fail' ? 'failed' : 'unavailable'}`) return false
  const e = cache.evidence
  if (e === null) return cache.state === 'unknown'
  if (!e || e.version !== 1 || e.account_id !== item.account_id || e.source !== 'synthetic_upstream_reported_usage' ||
    !e.scope || JSON.stringify(Object.entries({ ...e.scope, model: item.scope.model }).sort()) !== JSON.stringify(Object.entries(item.scope).sort()) ||
    Date.parse(e.evaluated_at) !== Date.parse(observedAt) || !['current', 'unknown'].includes(e.state)) return false
  if (e.state === 'unknown') return cache.state === 'unknown' && e.valid_until === null && e.token_hit_rate === null && e.request_hit_rate === null && e.warm_rounds === 0
  const ratio = (v: number | null) => typeof v === 'number' && Number.isFinite(v) && v >= 0 && v <= 1
  if (e.reason !== 'observation_current' || !Number.isSafeInteger(e.plan_id) || e.plan_id < 1 || !Number.isSafeInteger(e.result_id) || e.result_id < 1 ||
    !['responses_http', 'responses_ws_v2', 'chat_http', 'messages_http', 'gemini_http'].includes(e.scope.protocol) ||
    !(e.scope.capability === 'text' || e.scope.capability === 'client_function' && e.scope.version === 5 && ['responses_http', 'responses_ws_v2'].includes(e.scope.protocol)) || !e.scope.stream ||
    !Number.isInteger(e.warm_rounds) || e.warm_rounds < 1 || e.warm_rounds > 5 || !ratio(e.token_hit_rate) || !ratio(e.request_hit_rate) ||
    typeof e.valid_until !== 'string' || !Number.isFinite(Date.parse(e.valid_until)) || Date.parse(e.valid_until) <= Date.parse(observedAt)) return false
  const expected = e.warm_rounds < cache.requirement.min_warm_rounds! ? 'unknown' : e.token_hit_rate! < cache.requirement.min_token_hit_rate! ? 'fail' : 'pass'
  return cache.state === expected
}

// From v3 the readback includes deadlines for both price and account checks.
export function hasTimedProcurementChecks(version: number | undefined) {
  return version !== undefined && Number.isInteger(version) && version >= 3 && version <= 12
}

export function validEvaluatedGates(item: ProcurementClassification, observedAt: string): boolean {
  const product = item.product_procurement
  if (!product) return true
  const gates = product.evaluated_gates, observations: ProcurementEvaluatedGate[] = []
  for (const [gate, evidence, name] of [
    [product.answer_quality, item.quality_evidence, 'answer_quality'], [product.availability, item.availability_evidence, 'availability']
  ] as const) {
    if (gates === undefined && gate === undefined) continue
    if (!gate || gate.version !== 1 || typeof gate.required !== 'boolean' || !['not_required', 'pass', 'fail', 'unknown'].includes(gate.state) ||
      gate.required === (gate.state === 'not_required') || gate.required && gate.state !== 'unknown' && (!evidence || evidence.status !== gate.state)) return false
    if (gate.required) observations.push({ key: name, state: gate.state, reason: `${name}_${gate.state === 'pass' ? 'passed' : gate.state === 'fail' ? 'failed' : 'unavailable'}`, valid_until: ['pass', 'fail'].includes(gate.state) ? evidence?.valid_until ?? null : null })
  }
  // A legacy receipt can still have individual checks, never a combined pass.
  if (gates === undefined) return product.component_price === undefined &&
    (product.price_valid_until === undefined || validPriceSnapshot(product, observedAt)) &&
    (product.account_controls === undefined || validAccountControls(product.account_controls, observedAt))
  if (!gates || (!hasTimedProcurementChecks(gates.version) && gates.version !== 1 && gates.version !== 2) ||
    !['pass', 'fail', 'unknown'].includes(gates.state) || Date.parse(gates.evaluated_at) !== Date.parse(observedAt)) return false
  const hasSource = [6, 8, 10, 12].includes(gates.version), hasBehavior = [7, 8, 11, 12].includes(gates.version), hasCache = [9, 10, 11, 12].includes(gates.version)
  if (hasCache !== (product.cache !== undefined)) return false
  if (hasSource !== (product.version === 3) || !hasSource && (product.source_observation !== undefined || product.source_approval !== undefined) || hasBehavior !== (product.model_behavior !== undefined)) return false
  const price = priceGateState(product)
  const checks: ProcurementEvaluatedGate[] = [{ key: 'price', state: price, reason: `price_constraints_${price === 'pass' ? 'passed' : price === 'fail' ? 'failed' : 'unavailable'}`, valid_until: gates.version >= 3 ? product.price_valid_until ?? null : null }]
  if (gates.version >= 3 ? !validPriceSnapshot(product, observedAt) : product.price_valid_until !== undefined) return false
  const controls = product.account_controls
  if (gates.version >= 2) {
    if (!validAccountControls(controls, observedAt)) return false
    checks.push({ key: 'account_controls', state: controls!.state, reason: `account_controls_${controls!.state === 'pass' ? 'passed' : controls!.state === 'fail' ? 'failed' : 'unavailable'}`, valid_until: controls!.valid_until })
  } else if (controls !== undefined) return false // Do not mix contracts or infer the missing check.
  checks.push(...observations)
  if (!hasSource && !hasBehavior && !hasCache && (product.component_price !== undefined) !== (gates.version === 5)) return false
  if (product.component_price !== undefined) {
    const cp = product.component_price!
    if (!validProcurementComponentPrice(cp, observedAt)) return false
    checks.push({ key: 'component_price', state: cp.state, reason: `component_price_${cp.state === 'pass' ? 'passed' : cp.state === 'fail' ? 'failed' : 'unavailable'}`, valid_until: cp.state === 'unknown' ? null : cp.valid_until })
  }
  if (hasBehavior) {
    const mode = product.model_behavior!, q = item.quality_evidence, b = q?.model_behavior
    if (mode.version !== 1 || mode.required !== true || !['pass', 'fail', 'unknown'].includes(mode.state)) return false
    if (b && (!q || !validModelBehaviorEvidence(q, observedAt) || b.scope && (b.account_id !== item.account_id ||
      JSON.stringify(Object.entries({ ...b.scope, model: item.scope.model }).sort()) !== JSON.stringify(Object.entries(item.scope).sort())))) return false
    if (mode.state !== 'unknown' && (!b || b.status !== mode.state)) return false
    checks.push({ key: 'model_behavior', state: mode.state, reason: `model_behavior_${mode.state === 'pass' ? 'passed' : mode.state === 'fail' ? 'failed' : 'unavailable'}`, valid_until: mode.state === 'unknown' ? null : b!.valid_until })
  }
  if (hasSource) {
    const source = product.source_observation, approval = product.source_approval
    if (!source || !item.source_observation || JSON.stringify(Object.entries(source).sort()) !== JSON.stringify(Object.entries(item.source_observation).sort()) ||
      !approval || Object.keys(approval).sort().join(',') !== 'local_group_id,mapping_id,state,version' || approval.version !== 1 || approval.mapping_id !== source.id ||
      !Number.isSafeInteger(approval.local_group_id) || approval.local_group_id < 1 || !['pass', 'fail', 'unknown'].includes(approval.state)) return false
    const until = new Date(Date.parse(observedAt) + 30000).toISOString()
    const state = source.state === 'matching' && source.reason === 'source_scope_matching' && source.valid_until && Date.parse(source.valid_until) > Date.parse(observedAt) ? 'pass' :
      source.state === 'source_unavailable' && ['mapping_paused', 'source_group_paused', 'account_deleted', 'local_group_deleted', 'platform_mismatch', 'source_membership_missing', 'account_inactive', 'local_group_inactive', 'route_changed', 'source_group_mismatch'].includes(source.reason ?? '') ? 'fail' : 'unknown'
    checks.push({ key: 'source_registration', state, reason: `source_registration_${state === 'pass' ? 'passed' : state === 'fail' ? 'failed' : 'unavailable'}`, valid_until: state === 'pass' ? source.valid_until : state === 'fail' ? until : null })
    checks.push({ key: 'source_group', state: approval.state, reason: `source_group_${approval.state === 'pass' ? 'passed' : approval.state === 'fail' ? 'failed' : 'unavailable'}`, valid_until: approval.state === 'unknown' ? null : until })
  }
  if (hasCache) {
    if (!validProductCache(item, observedAt)) return false
    const cache = product.cache!
    checks.push({ key: 'cache', state: cache.state, reason: cache.reason, valid_until: cache.state === 'unknown' ? null : cache.evidence!.valid_until })
  }
  if (gates.version >= 4) {
    if (!Array.isArray(gates.gates) || gates.gates.length !== checks.length || gates.gates.some((gate, i) => {
      const expected = checks[i]!
      return !gate || Object.keys(gate).sort().join(',') !== 'key,reason,state,valid_until' || gate.key !== expected.key || gate.state !== expected.state || gate.reason !== expected.reason ||
        (expected.valid_until === null ? gate.valid_until !== null : typeof gate.valid_until !== 'string' || Date.parse(gate.valid_until) !== Date.parse(expected.valid_until))
    })) return false
  } else if (gates.gates !== undefined) return false
  // Validate the server's complete explanation, never construct missing v4
  // gates or replace its expired decision with a partial client-side verdict.
  const assessed = gates.version >= 4 ? gates.gates! : checks
  const veto = assessed.find(gate => gate.state === 'fail') ?? assessed.find(gate => gate.state !== 'pass')
  const deadlines = assessed.flatMap(gate => gate.valid_until === null ? [] : [Date.parse(gate.valid_until)])
  return gates.state === (veto?.state ?? 'pass') && gates.reason === (veto?.reason ?? 'all_evaluated_gates_passed') &&
    gates.required_gates === assessed.length && gates.passed_gates === assessed.filter(gate => gate.state === 'pass').length &&
    (deadlines.length ? typeof gates.valid_until === 'string' && Date.parse(gates.valid_until) === Math.min(...deadlines) : gates.valid_until === null)
}

export function validCandidate(product: ProductPreview, requested: boolean): boolean {
  const candidate = product.candidate
  if (!requested) return candidate === undefined
  if (!candidate || Object.keys(candidate).sort().join(',') !== 'in_product,source_state' || typeof candidate.in_product !== 'boolean' ||
    !['pass', 'fail', 'unknown'].includes(candidate.source_state) || product.state === 'not_associated') return false
  if (candidate.source_state === 'unknown') return ['not_evaluated', 'disabled', 'product_inactive'].includes(product.state)
  return candidate.source_state !== 'fail' || product.state !== 'constraints_passed'
}

// This is evidence eligibility for a saved product, not membership or a send
// lease. Unknown/legacy responses never acquire a client-generated green.
export function validProcurementQualification(item: ProcurementClassification, observedAt: string, sourcePreview = false): boolean {
  const e = item.qualification_evidence, product = item.product_procurement
  if (item.qualification === 'not_evaluated') return e === undefined
  if (!e || !product || e.version !== 1 || e.state !== item.qualification || !['qualified', 'blocked', 'pending'].includes(e.state) ||
    e.account_id !== item.account_id || e.group_id !== product.group_id || e.policy_revision !== product.policy_revision ||
    e.public_model !== item.public_model || e.catalog_revision !== product.catalog_revision || e.model_identity !== 'unknown' || e.dispatchable !== false ||
    e.evaluated_at !== observedAt || !Number.isFinite(Date.parse(observedAt)) || product.price_basis !== 'group_default' || product.sale_user_id !== undefined ||
    !e.scope || JSON.stringify(Object.entries(e.scope).sort()) !== JSON.stringify(Object.entries(item.scope).sort()) ||
    Object.keys(e).some(key => !['version', 'state', 'reason', 'account_id', 'group_id', 'policy_revision', 'catalog_revision', 'public_model', 'source_mapping', 'scope', 'evaluated_at', 'valid_until', 'unmet_gates', 'model_identity', 'dispatchable', 'reviewed_pool_id'].includes(key)) ||
    !Array.isArray(e.unmet_gates) || new Set(e.unmet_gates).size !== e.unmet_gates.length || !validEvaluatedGates(item, observedAt)) return false
  const keys = ['price', 'account_controls', 'answer_quality', 'availability', 'component_price', 'model_behavior', 'source_registration', 'source_group', 'cache']
  if (e.unmet_gates.some(key => ![...keys, 'model_access'].includes(key))) return false
  // A pool read is evidence only for the selected source. Never accept it
  // in product membership reviews, automatic confirmation or supply counts.
  const pool = e.reviewed_pool_id
  if (pool !== undefined && (!sourcePreview || typeof pool !== 'string' || !/^[1-9]\d{0,18}$/.test(pool) ||
    pool.length === 19 && pool > '9223372036854775807' || !e.source_mapping || item.source_observation?.state !== 'matching' ||
    product.evaluated_gates?.version !== 12 || product.account_controls?.reason === 'shared_capacity_unavailable')) return false
  if (e.source_mapping !== undefined) {
    if (!e.source_mapping || !item.source_observation || Object.keys(e.source_mapping).sort().join(',') !== 'group_revision,id,revision,site_revision' ||
      Object.entries(e.source_mapping).some(([key, value]) => !Number.isSafeInteger(value) || value < 1 || value !== item.source_observation![key as keyof typeof e.source_mapping])) return false
  }
  if (e.state !== 'qualified') return e.unmet_gates.length > 0 &&
    (e.state === 'pending' ? e.valid_until === null && ['scope_unconfirmed', 'evidence_unavailable'].includes(e.reason) :
      typeof e.valid_until === 'string' && Date.parse(e.valid_until) > Date.parse(observedAt) && Date.parse(e.valid_until) <= Date.parse(observedAt) + 30000 && (
      e.reason === 'model_not_allowed' && e.unmet_gates.join(',') === 'model_access' || e.reason === 'evidence_failed' &&
      product.evaluated_gates?.gates?.some(gate => e.unmet_gates.includes(gate.key) && gate.state === 'fail' && gate.valid_until !== null && Date.parse(gate.valid_until) >= Date.parse(e.valid_until!)) === true))
  const gates = product.evaluated_gates, cp = product.component_price, b = item.quality_evidence?.model_behavior, cache = product.cache?.evidence
  return e.reason === 'all_supply_evidence_passed' && e.unmet_gates.length === 0 && product.version === 3 && gates?.version === 12 &&
    gates.state === 'pass' && gates.required_gates === keys.length && gates.passed_gates === keys.length && gates.gates?.map(gate => gate.key).join(',') === keys.join(',') &&
    typeof e.valid_until === 'string' && Date.parse(e.valid_until) > Date.parse(observedAt) && Date.parse(e.valid_until) <= Date.parse(observedAt) + 30000 &&
    Date.parse(e.valid_until) === Date.parse(gates.valid_until ?? '') && !!e.source_mapping && item.public_model === item.scope.model &&
    cp?.version === 2 && cp.reason === 'text_charge_envelope_covered' && cp.billing_model === item.scope.model && !!b?.scope && !!cache &&
    JSON.stringify(Object.entries(b.scope).sort()) === JSON.stringify(Object.entries(item.scope).sort()) &&
    JSON.stringify(Object.entries(cache.scope).sort()) === JSON.stringify(Object.entries(item.scope).sort())
}
