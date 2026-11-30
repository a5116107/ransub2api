import type { AvailabilityScopeEvidence, QualityScopeEvidence, ProcurementComponentPrice } from '@/api/admin/procurementCatalog'
import qualityMessages from '@/i18n/locales/en/upstreamOps'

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
  const compare = (left: string, right: string) => {
    const [a, af = ''] = left.split('.'), [b, bf = ''] = right.split('.'), scale = Math.max(af.length, bf.length)
    const av = BigInt(a! + af.padEnd(scale, '0')), bv = BigInt(b! + bf.padEnd(scale, '0'))
    return av < bv ? -1 : av > bv ? 1 : 0
  }
  let state = 'pass'
  const codes = ['input', 'output', 'cache_read', 'cache_write']
  for (const [i, row] of value.components.entries()) {
    if (!object(row) || !keys(row, value.version === 2 && row.witness !== undefined ? 'code,limit,purchase,sale,state,witness' : 'code,limit,purchase,sale,state') || row.code !== codes[i] ||
      ![row.purchase, row.sale, row.limit].every(amount => amount === null || decimal(amount)) || (row.sale === null) !== (row.limit === null)) return false
    if (value.version === 2 && (row.sale === null ? row.witness !== undefined : !object(row.witness) || !keys(row.witness, 'cache_mode,context_tokens') ||
      !Number.isSafeInteger(row.witness.context_tokens) || Number(row.witness.context_tokens) < (row.code === 'output' ? 0 : 1) || Number(row.witness.context_tokens) >= 2147483647 ||
      !((row.code === 'cache_write' ? modes : ['none']).includes(String(row.witness.cache_mode))))) return false
    if (row.limit !== null && compare(row.limit as string, row.sale as string) > 0) return false
    const expected = row.purchase === null || row.limit === null ? 'unknown' : compare(row.purchase as string, row.limit as string) > 0 ? 'fail' : 'pass'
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
