import type { AvailabilityScopeEvidence, QualityScopeEvidence } from '@/api/admin/procurementCatalog'
import qualityMessages from '@/i18n/locales/en/upstreamOps'

export function validAvailabilityEvidence(e: AvailabilityScopeEvidence, observedAt: string): boolean {
  if (!e || e.version !== 1 || !['pass', 'fail', 'unknown', 'not_configured'].includes(e.status) ||
    !Object.prototype.hasOwnProperty.call(qualityMessages.procurement.availabilityReasons, e.reason) || e.reason === 'expired' ||
    !Number.isFinite(Date.parse(e.evaluated_at)) || Date.parse(e.evaluated_at) !== Date.parse(observedAt) || Date.parse(e.evaluated_at) > Date.now() + 60000 ||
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
    typeof q.evaluated_at !== 'string' || !Number.isFinite(Date.parse(q.evaluated_at)) || Date.parse(q.evaluated_at) !== Date.parse(observedAt) || Date.parse(q.evaluated_at) > Date.now() + 60000 ||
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
