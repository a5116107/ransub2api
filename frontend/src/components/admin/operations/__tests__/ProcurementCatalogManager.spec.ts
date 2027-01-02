import { mount, flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { smartToolVisibility } from '@/utils/smartOpsSidebar'
import ProcurementCatalogManager from '../ProcurementCatalogManager.vue'
import ProcurementEvaluatedGates from '../ProcurementEvaluatedGates.vue'
import catalogSource from '../ProcurementCatalogManager.vue?raw'
import zhOperations from '@/i18n/locales/zh/upstreamOps'
import enOperations from '@/i18n/locales/en/upstreamOps'
import { readProcurementCatalog, saveProcurementCatalog, previewProcurementScopes, type ProcurementCatalogSnapshot, type ProcurementPreview, type ProcurementRequestScope, type ProcurementComponentPrice } from '@/api/admin/procurementCatalog'
import { validProcurementComponentPrice, validModelBehaviorEvidence, validEvaluatedGates, validMessagesEvidenceScope, validProcurementQualification } from '@/utils/procurementScopeEvidence'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/api/admin/procurementCatalog', () => ({ readProcurementCatalog: vi.fn(), saveProcurementCatalog: vi.fn(), previewProcurementScopes: vi.fn() }))
const fixture = (): ProcurementCatalogSnapshot => ({ catalog: { version: 1, revision: 1, buckets: [{ code: 'low', name: 'Low', min_rate: '0.02', max_rate: '0.03' }] }, gaps: [{ min_rate: '0', max_rate: '0.02' }, { min_rate: '0.03', max_rate: null }] })
const wrappers: ReturnType<typeof mount>[] = []
type View = ReturnType<typeof mount>
const prefix = 'upstreamOps.procurement.'

describe('complete supply evidence qualification', () => {
  function completePreview() {
    const out = behaviorPreview([{ account_id: 7, public_model: 'wire-model', scope: { version: 2, model: 'wire-model', protocol: 'responses_http', capability: 'text', stream: true, service_tier: 'unspecified', reasoning_effort: 'low' } }])
    const row = out.results[0]!, p = row.product_procurement!, until = '2026-11-19T00:00:30Z'
    row.source_observation = { version: 1, id: 2, revision: 3, group_revision: 4, site_revision: 5, state: 'matching', reason: 'source_scope_matching', selection: 'receipt_confirmed', valid_until: until, dispatchable: false }
    row.availability_evidence = availabilityFixture('pass')
    p.version = 3; p.source_observation = row.source_observation
    p.source_approval = { version: 1, mapping_id: 2, local_group_id: 11, state: 'pass' }
    p.availability = { version: 1, required: true, state: 'pass' }
    const cp = componentPriceFixture('pass')
    cp.version = 2; cp.reason = 'text_charge_envelope_covered'; cp.basis = 'group_default_text_charge_envelope'
    cp.coverage = { context_bands: 1, cache_modes: ['aggregate', '5m', '1h', '30m', '12h'] }
    cp.components.forEach(c => { c.witness = { context_tokens: c.code === 'output' ? 0 : 1, cache_mode: c.code === 'cache_write' ? 'aggregate' : 'none' } })
    p.component_price = cp
    p.cache = { version: 1, state: 'pass', reason: 'cache_passed', requirement: { mode: 'current_probe', min_token_hit_rate: .8, min_warm_rounds: 2 }, evidence: { version: 1, account_id: row.account_id, scope: { ...row.scope }, state: 'current', reason: 'observation_current', source: 'synthetic_upstream_reported_usage', evaluated_at: out.observed_at, valid_until: until, plan_id: 5, result_id: 51, warm_rounds: 2, token_hit_rate: .8, request_hit_rate: 1 } }
    withGateDetails(out)
    const gates = p.evaluated_gates!
    gates.version = 12
    gates.gates!.push(
      { key: 'component_price', state: 'pass', reason: 'component_price_passed', valid_until: cp.valid_until },
      { key: 'model_behavior', state: 'pass', reason: 'model_behavior_passed', valid_until: row.quality_evidence!.model_behavior!.valid_until },
      { key: 'source_registration', state: 'pass', reason: 'source_registration_passed', valid_until: until },
      { key: 'source_group', state: 'pass', reason: 'source_group_passed', valid_until: until },
      { key: 'cache', state: 'pass', reason: 'cache_passed', valid_until: until }
    )
    gates.required_gates = gates.passed_gates = 9
    row.qualification = 'qualified'
    row.qualification_evidence = { version: 1, state: 'qualified', reason: 'all_supply_evidence_passed', account_id: row.account_id, group_id: p.group_id, policy_revision: p.policy_revision, public_model: row.public_model, source_mapping: { id: 2, revision: 3, group_revision: 4, site_revision: 5 }, scope: { ...row.scope }, evaluated_at: out.observed_at, valid_until: gates.valid_until, unmet_gates: [], model_identity: 'unknown', dispatchable: false }
    return out
  }
  it('limits pool results to a single-source read and withdraws the verdict on expiry', async () => {
    const out = completePreview(), row = out.results[0]!, evidence = row.qualification_evidence!
    evidence.reviewed_pool_id = '9007199254740993'
    expect(validProcurementQualification(row, out.observed_at)).toBe(false)
    expect(validProcurementQualification(row, out.observed_at, true)).toBe(true)
    const w = mount(ProcurementEvaluatedGates, { props: { item: row, observedNow: Date.parse(out.observed_at), sourcePreview: true } }); wrappers.push(w)
    expect(w.get('h4').text()).toBe(prefix + 'poolReview')
    expect(w.get('[data-testid="product-qualification-status"]').text()).toBe(prefix + 'qualificationStates.qualified')
    await w.setProps({ observedNow: Date.parse(evidence.valid_until!) })
    expect(w.get('[data-testid="product-qualification-status"]').text()).toBe(prefix + 'qualificationStates.pending')
    expect(w.get('[data-testid="product-qualification-reason"]').text()).toBe(prefix + 'qualificationReasons.expired')
    for (const bad of [0, 1, null, '', '0', '01', '1.0', '9223372036854775808']) {
      Object.assign(evidence, { reviewed_pool_id: bad })
      expect(validProcurementQualification(row, out.observed_at, true)).toBe(false)
    }
  })
  it('shows complete evidence separately and withdraws the conclusion at the earliest expiry', async () => {
    const out = completePreview(), row = out.results[0]!
    expect(validEvaluatedGates(row, out.observed_at)).toBe(true)
    expect(validProcurementQualification(row, out.observed_at)).toBe(true)
    const w = mount(ProcurementEvaluatedGates, { props: { item: row, observedNow: Date.parse(out.observed_at) } }); wrappers.push(w)
    expect(w.get('[data-testid="product-qualification-status"]').text()).toBe(prefix + 'qualificationStates.qualified')
    await w.setProps({ observedNow: Date.parse(row.qualification_evidence!.valid_until!) })
    expect(w.get('[data-testid="product-qualification-status"]').text()).toBe(prefix + 'qualificationStates.pending')
    expect(w.get('[data-testid="product-qualification-reason"]').text()).toBe(prefix + 'qualificationReasons.expired')
  })
  it.each(['missing', 'version', 'account', 'product', 'policy', 'model', 'scope', 'source', 'null-source', 'catalog', 'dispatch', 'identity', 'deadline', 'gate', 'partial-cost', 'missing-cache', 'unmet', 'unknown-reason'])('rejects inconsistent qualification: %s', scenario => {
    const out = completePreview(), row = out.results[0]!, e = row.qualification_evidence!
    if (scenario === 'missing') delete row.qualification_evidence
    if (scenario === 'version') Object.assign(e, { version: 2 })
    if (scenario === 'account') e.account_id++
    if (scenario === 'product') e.group_id++
    if (scenario === 'policy') e.policy_revision++
    if (scenario === 'model') e.public_model = 'alias'
    if (scenario === 'scope') e.scope.stream = false
    if (scenario === 'source') e.source_mapping!.revision++
    if (scenario === 'null-source') Object.assign(e, { source_mapping: null })
    if (scenario === 'catalog') e.catalog_revision = 9
    if (scenario === 'dispatch') Object.assign(e, { dispatchable: true })
    if (scenario === 'identity') Object.assign(e, { model_identity: 'certified' })
    if (scenario === 'deadline') e.valid_until = '2026-11-19T00:01:00Z'
    if (scenario === 'gate') row.product_procurement!.evaluated_gates!.gates!.pop()
    if (scenario === 'partial-cost') row.product_procurement!.component_price = componentPriceFixture('pass')
    if (scenario === 'missing-cache') delete row.product_procurement!.cache
    if (scenario === 'unmet') e.unmet_gates = ['cache']
    if (scenario === 'unknown-reason') e.reason = 'new_unreviewed_reason'
    expect(validProcurementQualification(row, out.observed_at)).toBe(false)
  })
  it.each(['pending', 'blocked', 'not_evaluated'] as const)('keeps %s non-green and never grants sending', async state => {
    const out = completePreview(), row = out.results[0]!, e = row.qualification_evidence!
    row.qualification = state
    if (state === 'not_evaluated') delete row.qualification_evidence
    else Object.assign(e, { state, reason: state === 'blocked' ? 'model_not_allowed' : 'evidence_unavailable', unmet_gates: [state === 'blocked' ? 'model_access' : 'cache'], valid_until: state === 'blocked' ? e.valid_until : null })
    expect(validProcurementQualification(row, out.observed_at)).toBe(true)
    const w = mount(ProcurementEvaluatedGates, { props: { item: row, observedNow: Date.parse(out.observed_at) } }); wrappers.push(w)
    expect(w.get('[data-testid="product-qualification-status"]').text()).toBe(prefix + 'qualificationStates.' + state)
    if (state === 'blocked') {
      await w.setProps({ observedNow: Date.parse(e.valid_until!) })
      expect(w.get('[data-testid="product-qualification-status"]').text()).toBe(prefix + 'qualificationStates.pending')
    }
  })
})

describe('same-snapshot cache measurement gate', () => {
  function cachePreview(state: 'pass' | 'fail' | 'unknown' = 'pass'): ProcurementPreview {
    const out = behaviorPreview([{ account_id: 7, public_model: 'alias', scope: { version: 2, model: 'alias', protocol: 'responses_http', capability: 'text', stream: true, service_tier: 'unspecified', reasoning_effort: 'low' } }])
    const row = out.results[0]!, product = row.product_procurement!, gates = product.evaluated_gates!
    const valid_until = state === 'unknown' ? null : '2026-11-19T00:01:00Z'
    product.cache = { version: 1, state, reason: `cache_${state === 'pass' ? 'passed' : state === 'fail' ? 'failed' : 'unavailable'}`, requirement: { mode: 'current_probe', min_token_hit_rate: 0.8, min_warm_rounds: 2 }, evidence: state === 'unknown' ? null : { version: 1, account_id: row.account_id, scope: { ...row.scope, model: 'wire-model' }, state: 'current', reason: 'observation_current', source: 'synthetic_upstream_reported_usage', evaluated_at: out.observed_at, valid_until, plan_id: 5, result_id: 51, warm_rounds: 2, token_hit_rate: state === 'pass' ? 0.8 : 0.79, request_hit_rate: 1 } }
    gates.version = 11; gates.required_gates++; if (state === 'pass') gates.passed_gates++
    gates.gates!.push({ key: 'cache', state, reason: product.cache.reason, valid_until })
    if (state !== 'pass') { gates.state = state; gates.reason = product.cache.reason }
    return out
  }
  it.each(['pass', 'fail', 'unknown'] as const)('validates and displays %s without claiming downstream cache quality', async state => {
    const out = cachePreview(state), row = out.results[0]!
    expect(validEvaluatedGates(row, out.observed_at)).toBe(true)
    const w = mount(ProcurementEvaluatedGates, { props: { item: row, observedNow: Date.parse(out.observed_at) } }); wrappers.push(w)
    expect(w.get('[data-testid="product-cache-threshold"]').exists()).toBe(true)
    expect(w.find('[data-testid="product-cache-measured"]').exists()).toBe(state !== 'unknown')
    expect(w.text()).toContain('upstreamOps.procurement.cacheBoundary')
    await w.setProps({ observedNow: Date.parse(out.observed_at) + 120000 })
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toBe('upstreamOps.procurement.evaluatedGatesStates.unknown')
  })
  it.each(['wrong-account', 'wrong-scope', 'wrong-source', 'below-requirement', 'too-few-rounds', 'expired', 'nan', 'missing-gate', 'legacy-version'])('rejects a contradictory cache decision: %s', scenario => {
    const out = cachePreview(), row = out.results[0]!, p = row.product_procurement!, e = p.cache!.evidence!
    if (scenario === 'wrong-account') e.account_id++
    if (scenario === 'wrong-scope') e.scope.service_tier = 'priority'
    if (scenario === 'wrong-source') e.source = 'downstream_key_traffic'
    if (scenario === 'below-requirement') e.token_hit_rate = 0.79
    if (scenario === 'too-few-rounds') e.warm_rounds = 1
    if (scenario === 'expired') e.valid_until = out.observed_at
    if (scenario === 'nan') e.token_hit_rate = NaN
    if (scenario === 'missing-gate') p.evaluated_gates!.gates!.pop()
    if (scenario === 'legacy-version') p.evaluated_gates!.version = 7
    expect(validEvaluatedGates(row, out.observed_at)).toBe(false)
  })
})

describe('same-snapshot answer and v6 behavior gate', () => {
  it.each(['standard', 'fast'])('keeps explicit %s speed separate from plain Messages evidence', speed => {
    const scope = { version: 6, model: 'claude-opus-5', protocol: 'messages_http', capability: 'text', stream: true, service_tier: 'standard_only', reasoning_effort: 'high', speed, protocol_options: 'a'.repeat(64) }
    expect(validMessagesEvidenceScope(scope)).toBe(true)
    for (const patch of [{ version: 2 }, { speed: undefined }, { speed: '' }, { speed: 'FAST' }, { speed: null }, { protocol: 'responses_http' }]) {
      expect(validMessagesEvidenceScope({ ...scope, ...patch }), JSON.stringify(patch)).toBe(false)
    }
    const plain = { ...scope, version: 2 }
    delete (plain as Partial<typeof plain>).speed
    expect(validMessagesEvidenceScope(plain)).toBe(true)
  })
  it.each(['adaptive', 'enabled'])('reads native Messages behavior without treating it as a price or identity approval (%s)', thinking => {
    const requests: ProcurementRequestScope[] = [{ account_id: 7, public_model: 'public-model', scope: { version: 2, model: 'public-model', protocol: 'messages_http', capability: 'text', stream: true, service_tier: 'standard_only', reasoning_effort: 'high', thinking_mode: thinking, ...(thinking === 'enabled' ? { thinking_budget: 2048 } : {}), protocol_options: 'a'.repeat(64) } }]
    const out = behaviorPreview(requests), row = out.results[0]!, q = row.quality_evidence!, b = q.model_behavior!
    b.scope!.model = 'claude-sonnet-4-6'
    expect(validModelBehaviorEvidence(q, out.observed_at)).toBe(true)
    expect(validEvaluatedGates(row, out.observed_at)).toBe(true)
    expect(row.qualification).toBe('not_evaluated')
    for (const patch of [{ version: 3 }, { protocol_options: undefined }, { protocol_options: 'ABCDEF'.repeat(10) }, { service_tier: 'priority' }, { capability: 'client_function' }, { text_verbosity: 'low' }, { reasoning_summary: 'auto' }, { thinking_mode: 'disabled', thinking_budget: 2048 }, { thinking_mode: 'enabled', thinking_budget: 0 }, { thinking_mode: 'enabled', thinking_budget: Number.MAX_SAFE_INTEGER + 1 }]) {
      const bad = structuredClone(q)
      Object.assign(bad.model_behavior!.scope!, patch)
      expect(validModelBehaviorEvidence(bad, out.observed_at), JSON.stringify(patch)).toBe(false)
    }
  })
  it('accepts the source-bound v8 intersection and retains the registered-source and approval gates', () => {
    const requests: ProcurementRequestScope[] = [{ account_id: 7, public_model: 'alias', scope: { version: 2, model: 'alias', protocol: 'responses_http', capability: 'text', stream: true, service_tier: 'unspecified', reasoning_effort: 'low' } }]
    const out = behaviorPreview(requests), row = out.results[0]!, product = row.product_procurement!, summary = product.evaluated_gates!
    row.source_observation = { version: 1, id: 2, revision: 1, group_revision: 1, site_revision: 1, state: 'matching', reason: 'source_scope_matching', selection: 'supplier_declared', valid_until: '2026-11-19T00:00:30Z', dispatchable: false }
    Object.assign(product, { version: 3, source_observation: { ...row.source_observation }, source_approval: { version: 1, mapping_id: 2, local_group_id: 11, state: 'pass' } })
    summary.version = 8; summary.required_gates += 2; summary.passed_gates += 2
    summary.gates!.push({ key: 'source_registration', state: 'pass', reason: 'source_registration_passed', valid_until: '2026-11-19T00:00:30Z' }, { key: 'source_group', state: 'pass', reason: 'source_group_passed', valid_until: '2026-11-19T00:00:30Z' })
    expect(validEvaluatedGates(row, out.observed_at)).toBe(true)
    product.source_approval!.state = 'fail'
    expect(validEvaluatedGates(row, out.observed_at)).toBe(false)
  })
  it.each(['different', 'missing', 'scope_unconfirmed'])('retains explicit failure or pending conclusions instead of fabricating a pass (%s)', state => {
    const requests: ProcurementRequestScope[] = [{ account_id: 7, public_model: 'alias', scope: { version: 2, model: 'alias', protocol: 'responses_http', capability: 'text', stream: true, service_tier: 'unspecified', reasoning_effort: 'low' } }]
    const out = behaviorPreview(requests), row = out.results[0]!, product = row.product_procurement!, summary = product.evaluated_gates!, q = row.quality_evidence!, b = q.model_behavior!
    const known = state === 'different'
    Object.assign(b, { status: known ? 'fail' : 'unknown', reason: known ? 'fingerprint_different' : state === 'missing' ? 'fingerprint_not_confirmed' : 'scope_unconfirmed', fingerprint_state: known ? 'different' : 'unknown', fingerprint_plan_id: known ? 3 : 0, fingerprint_result_id: known ? 31 : 0, valid_until: known ? b.valid_until : null })
    if (state === 'scope_unconfirmed') Object.assign(b, { scope: null, account_id: 0, answer_state: 'unknown' })
    product.model_behavior!.state = b.status
    Object.assign(summary.gates!.at(-1)!, { state: b.status, reason: known ? 'model_behavior_failed' : 'model_behavior_unavailable', valid_until: b.valid_until })
    Object.assign(summary, { state: b.status, reason: known ? 'model_behavior_failed' : 'model_behavior_unavailable', passed_gates: summary.passed_gates - 1, valid_until: known ? b.valid_until : product.price_valid_until })
    expect(validModelBehaviorEvidence(q, out.observed_at)).toBe(true)
    expect(validEvaluatedGates(row, out.observed_at)).toBe(true)
  })
  it('shows the joint verdict without relabeling the independent answer or certifying identity, then expires and clears it on error', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => behaviorPreview(requests))
    await submitPreview(w); await flushPromises()
    expect(w.findAll('[data-testid="product-evaluated-gate"]')).toHaveLength(4)
    expect(w.get('[data-testid="model-behavior-status"]').text()).toContain('.pass')
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain('.pass')
    expect(w.get('[data-testid="model-behavior-evidence"]').text()).toContain('modelBehaviorTitle')
    await vi.advanceTimersByTimeAsync(2000)
    expect(w.get('[data-testid="model-behavior-status"]').text()).toContain('.unknown')
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain('.pass')
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain('.unknown')
    vi.mocked(previewProcurementScopes).mockRejectedValueOnce(new Error('fixture 503'))
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="model-behavior-evidence"]').exists()).toBe(false)
  })
  it.each(['version', 'identity', 'read', 'deadline', 'scope', 'account', 'missing', 'contradiction', 'unknown-mode', 'old-contract'])('rejects incoherent behavior evidence rather than showing a green result (%s)', async kind => {
    const requests: ProcurementRequestScope[] = [{ account_id: 7, public_model: 'alias', scope: { version: 2, model: 'alias', protocol: 'responses_http', capability: 'text', stream: true, service_tier: 'unspecified', reasoning_effort: 'low' } }]
    const preview = behaviorPreview(requests), row = preview.results[0]!, q = row.quality_evidence!, b = q.model_behavior!
    expect(validModelBehaviorEvidence(q, preview.observed_at)).toBe(true)
    expect(validEvaluatedGates(row, preview.observed_at)).toBe(true)
    if (kind === 'version') b.version++
    if (kind === 'identity') b.model_identity = 'verified'
    if (kind === 'read') b.evaluated_at = '2026-11-19T00:00:01Z'
    if (kind === 'deadline') b.valid_until = '2026-11-19T01:00:00Z'
    if (kind === 'scope') b.scope!.service_tier = 'priority'
    if (kind === 'account') b.account_id++
    if (kind === 'missing') delete q.model_behavior
    if (kind === 'contradiction') b.fingerprint_state = 'different'
    if (kind === 'unknown-mode') row.product_procurement!.model_behavior!.required = false
    if (kind === 'old-contract') row.product_procurement!.evaluated_gates!.version = 4
    expect(validEvaluatedGates(row, preview.observed_at)).toBe(false)
  })
})

function behaviorPreview(requests: ProcurementRequestScope[]): ProcurementPreview {
  const out = withGateDetails(productPreview(requests, 'pass')), row = out.results[0]!, product = row.product_procurement!, summary = product.evaluated_gates!
  const until = '2026-11-19T00:00:02Z'
  row.quality_evidence!.model_behavior = { version: 1, account_id: row.account_id, scope: { ...row.scope, model: 'wire-model' }, status: 'pass', reason: 'answer_fingerprint_passed', answer_state: 'pass', fingerprint_state: 'consistent', fingerprint_plan_id: 3, fingerprint_result_id: 31, model_identity: 'unknown', evaluated_at: out.observed_at, valid_until: until }
  product.model_behavior = { version: 1, required: true, state: 'pass' }
  summary.version = 7
  summary.gates!.push({ key: 'model_behavior', state: 'pass', reason: 'model_behavior_passed', valid_until: until })
  summary.passed_gates++; summary.required_gates++; summary.valid_until = until
  return out
}

describe('policy draft preview inside the existing Group form', () => {
  const policy = () => ({ version: 7, revision: 3, min_rate: null, max_rate: null, sources: { account_ids: null }, buckets: { codes: null }, quality: 'current_answer', availability: 'current_state', source_group_ids: [11], evidence_template: { version: 1, code: 'answer_availability' } })
  async function draftView() {
    const w = mount(ProcurementCatalogManager, { props: { previewOnly: true, productGroupId: 42, policyDraft: policy() } })
    wrappers.push(w)
    ;(w.element as HTMLDetailsElement).open = true
    await w.trigger('toggle'); await flushPromises(); await setupProbe(w)
    return w
  }
  function response(requests: ProcurementRequestScope[], draft = policy()): ProcurementPreview {
    const out = productPreview(requests, 'unknown'), product = out.results[0]!.product_procurement!
    product.version = 2; product.policy_revision = draft.revision + 1
    product.candidate = { in_product: false, source_state: 'pass' }
    out.results[0]!.availability_evidence = availabilityFixture('unknown')
    product.availability = { version: 1, required: true, state: 'unknown' }
    product.evaluated_gates!.required_gates = 4
    out.policy_draft = { version: 1, based_on_revision: draft.revision, other_settings: 'saved_product', profit_control_enabled: true, policy: { ...draft, revision: draft.revision + 1 } }
    return withGateDetails(out)
  }
  it('uses a read-only preview context without nesting forms or exposing catalog writes', async () => {
    const w = mount(ProcurementCatalogManager, { props: {
      previewOnly: true, productGroupId: 42,
      policyDraft: { version: 7, revision: 3, min_rate: null, max_rate: null, sources: { account_ids: null }, buckets: { codes: null }, quality: 'current_answer', availability: 'current_state', source_group_ids: [11], evidence_template: { version: 1, code: 'answer_availability' } }
    } })
    wrappers.push(w)
    ;(w.element as HTMLDetailsElement).open = true
    await w.trigger('toggle'); await flushPromises()
    expect(w.get('[data-testid="policy-draft-boundary"]').text()).toContain(prefix + 'draftBoundary')
    expect(w.findAll('form')).toHaveLength(0)
    expect(w.get('[data-testid="catalog-preview"]').attributes('type')).toBe('button')
    expect(w.find('[data-testid="catalog-save"]').exists()).toBe(false)
    expect((w.get('[data-testid="procurement-product"]').element as HTMLInputElement).value).toBe('42')
    expect(w.get('[data-testid="procurement-product"]').attributes('disabled')).toBeDefined()
  })
  it('sends the exact draft and clearly labels the hypothetical revision without saving', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    vi.mocked(previewProcurementScopes).mockImplementation(async ({ requests }) => response(requests))
    const w = await draftView()
    await w.get('[data-testid="catalog-preview"]').trigger('click'); await flushPromises()
    expect(previewProcurementScopes).toHaveBeenCalledWith(expect.objectContaining({ product_group_id: 42, evaluate_candidate: true, policy_draft: policy() }), expect.any(AbortSignal))
    expect(w.get('[data-testid="policy-draft-result"]').text()).toContain(prefix + 'draftResult')
    expect(w.findAll('[data-testid="product-evaluated-gate"]')).toHaveLength(4)
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
    await w.setProps({ policyDraft: { ...policy(), max_rate: '0.04' } })
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
  })
  it.each(['missing', 'version', 'base', 'revision', 'settings', 'enabled', 'policy', 'extra', 'missing-required-gate'])('rejects incompatible draft receipts and permits an explicit retry (%s)', async kind => {
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = response(requests), draft = out.policy_draft!
      if (kind === 'missing') delete out.policy_draft
      if (kind === 'version') draft.version = 2
      if (kind === 'base') draft.based_on_revision++
      if (kind === 'revision') draft.policy.revision++
      if (kind === 'settings') draft.other_settings = 'unsaved_product'
      if (kind === 'enabled') Object.assign(draft, { profit_control_enabled: 'true' })
      if (kind === 'policy') draft.policy.quality = 'not_required'
      if (kind === 'extra') Object.assign(draft, { authorized: true })
      if (kind === 'missing-required-gate') {
        const product = out.results[0]!.product_procurement!
        product.answer_quality = { version: 1, required: false, state: 'not_required' }
      }
      return out
    })
    const w = await draftView(); await w.get('[data-testid="catalog-preview"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => response(requests))
    await w.get('[data-testid="catalog-preview"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="policy-draft-result"]').exists()).toBe(true)
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
  it('previews the unsaved profit configuration and invalidates the old result on price edits', async () => {
    const profit = { version: 1, platform: 'openai', rate_multiplier: 0.2, profit_control_enabled: true, profit_min_margin: 0.1, profit_safety_buffer: 0.05 }
    vi.mocked(previewProcurementScopes).mockImplementation(async ({ requests }) => {
      const out = response(requests)
      Object.assign(out.policy_draft!, { version: 2, other_settings: 'saved_except_profit', profit_draft: profit })
      return out
    })
    const w = await draftView(); await w.setProps({ profitDraft: profit })
    await w.get('[data-testid="catalog-preview"]').trigger('click'); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[0]![0]).toMatchObject({ profit_draft: profit })
    expect(w.find('[data-testid="policy-draft-result"]').exists()).toBe(true)
    expect(w.get('[data-testid="policy-draft-boundary"]').text()).toContain(prefix + 'draftProfitBoundary')
    await w.setProps({ profitDraft: { ...profit, rate_multiplier: 0.25 } })
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
  it.each(['missing', 'version', 'parameters', 'switch', 'extra'])('rejects a mismatched combined profit receipt: %s', async kind => {
    const profit = { version: 1, platform: 'openai', rate_multiplier: 0.2, profit_control_enabled: true, profit_min_margin: 0.1, profit_safety_buffer: 0.05 }
    vi.mocked(previewProcurementScopes).mockImplementation(async ({ requests }) => {
      const out = response(requests)
      Object.assign(out.policy_draft!, { version: 2, other_settings: 'saved_except_profit', profit_draft: { ...profit } })
      if (kind === 'missing') delete out.policy_draft!.profit_draft
      if (kind === 'version') out.policy_draft!.version = 1
      if (kind === 'parameters') out.policy_draft!.profit_draft!.rate_multiplier = 0.3
      if (kind === 'switch') out.policy_draft!.profit_control_enabled = false
      if (kind === 'extra') Object.assign(out.policy_draft!.profit_draft!, { authorized: true })
      return out
    })
    const w = await draftView(); await w.setProps({ profitDraft: profit })
    await w.get('[data-testid="catalog-preview"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
  })
  it('discards a combined receipt arriving after the profit switch changes', async () => {
    const profit = { version: 1, platform: 'openai', rate_multiplier: 0.2, profit_control_enabled: true, profit_min_margin: 0.1, profit_safety_buffer: 0.05 }
    let resolve!: (out: ProcurementPreview) => void
    vi.mocked(previewProcurementScopes).mockImplementationOnce(() => new Promise(r => { resolve = r }))
    const w = await draftView(); await w.setProps({ profitDraft: profit })
    await w.get('[data-testid="catalog-preview"]').trigger('click')
    const out = response(vi.mocked(previewProcurementScopes).mock.calls[0]![0].requests)
    Object.assign(out.policy_draft!, { version: 2, other_settings: 'saved_except_profit', profit_draft: profit })
    await w.setProps({ profitDraft: { ...profit, profit_control_enabled: false } }); resolve(out); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
  })
  it('retains the exact scope and asks the original Group flow to resolve a revision conflict', async () => {
    vi.mocked(previewProcurementScopes).mockRejectedValueOnce({ status: 409, reason: 'GROUP_PROCUREMENT_POLICY_CONFLICT' })
    const w = await draftView(); await w.get('[data-testid="catalog-preview"]').trigger('click'); await flushPromises()
    expect(w.emitted('policyConflict')).toHaveLength(1)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'draftConflict')
    expect((w.get('[data-testid="procurement-wire-model"]').element as HTMLInputElement).value).toBe('wire-model')
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
  })
  it('discards a late response after the policy changes and blocks an incomplete draft', async () => {
    let resolve!: (value: ProcurementPreview) => void
    vi.mocked(previewProcurementScopes).mockImplementationOnce(() => new Promise(r => { resolve = r }))
    const w = await draftView(); await w.get('[data-testid="catalog-preview"]').trigger('click')
    const sent = vi.mocked(previewProcurementScopes).mock.calls[0]![0]
    await w.setProps({ policyDraft: { ...policy(), source_group_ids: [] } })
    resolve(response(sent.requests)); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('fieldset').attributes('disabled')).toBeDefined()
    expect(previewProcurementScopes).toHaveBeenCalledTimes(1)
  })
  it('captures Enter in the embedded scope instead of submitting the enclosing Group form', async () => {
    vi.mocked(previewProcurementScopes).mockImplementation(async ({ requests }) => response(requests))
    const w = await draftView(), parent = document.createElement('form'), onKey = vi.fn()
    parent.addEventListener('keydown', onKey); parent.append(w.element)
    const event = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
    w.get('[data-testid="procurement-wire-model"]').element.dispatchEvent(event); await flushPromises()
    expect(event.defaultPrevented).toBe(true); expect(onKey).not.toHaveBeenCalled()
    expect(previewProcurementScopes).toHaveBeenCalledTimes(1); expect(saveProcurementCatalog).not.toHaveBeenCalled()
    parent.remove()
  })
})
async function open() {
  const w = mount(ProcurementCatalogManager); wrappers.push(w)
  expect(readProcurementCatalog).not.toHaveBeenCalled()
  ;(w.element as HTMLDetailsElement).open = true
  await w.trigger('toggle'); await flushPromises()
  return w
}
async function setupProbe(w: View) {
  await w.get('[data-testid="procurement-account"]').setValue(7)
  await w.get('[data-testid="procurement-public-model"]').setValue('public-model')
  await w.get('[data-testid="procurement-wire-model"]').setValue('wire-model')
}
const submitSave = (w: View) => w.findAll('form')[0]!.trigger('submit')
const submitPreview = (w: View) => w.findAll('form')[1]!.trigger('submit')
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(readProcurementCatalog).mockResolvedValue(fixture())
  vi.mocked(saveProcurementCatalog).mockImplementation(async value => ({ catalog: { ...structuredClone(value), revision: value.revision + 1 }, gaps: [] }))
  vi.mocked(previewProcurementScopes).mockImplementation(async ({ requests }) => ({ ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(r => ({ ...r, state: 'classified', applicability: 'covered', rate_source: 'upstream_probe_sync', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated' })) }))
})
afterEach(() => { for (const w of wrappers.splice(0)) w.unmount(); vi.useRealTimers() })

describe('catalog editing and scope classification in the original operations page', () => {
  it('opens only the selected product’s account, preserves comparisons and separates the next product', async () => {
    const w = mount(ProcurementCatalogManager, { props: { productGroupId: 42, productName: 'Sales' } })
    wrappers.push(w)
    w.vm.openForAccount(41, 7, 'Other')
    expect((w.element as HTMLDetailsElement).open).toBe(false)
    w.vm.openForAccount(42, 7, 'North')
    expect((w.element as HTMLDetailsElement).open).toBe(true)
    await w.trigger('toggle'); await flushPromises()
    const account = w.get<HTMLInputElement>('[data-testid="procurement-account"]')
    expect(account.element.value).toBe('7')
    expect(account.element.labels?.[0]?.textContent).toContain('North')
    await w.get('[data-testid="procurement-public-model"]').setValue('public-model')
    await w.get('[data-testid="procurement-wire-model"]').setValue('wire-model')
    await w.get('[data-testid="procurement-sale-user"]').setValue('12')
    await w.get('[data-testid="procurement-candidate"]').setValue(true)
    await w.get('[data-testid="bucket-name"]').setValue('Keep my draft')
    vi.mocked(saveProcurementCatalog).mockRejectedValueOnce({ status: 409, reason: 'PROCUREMENT_CATALOG_CONFLICT' })
    await submitSave(w); await flushPromises()
    w.vm.openForAccount(42, 8, 'South'); await flushPromises()
    expect(account.element.value).toBe('8')
    expect(w.get<HTMLInputElement>('[data-testid="procurement-sale-user"]').element.value).toBe('')
    expect(w.get<HTMLInputElement>('[data-testid="procurement-candidate"]').element.checked).toBe(false)
    expect(w.get<HTMLInputElement>('[data-testid="procurement-wire-model"]').element.value).toBe('wire-model')
    await w.setProps({ productGroupId: 43 })
    expect(account.element.value).toBe('')
    expect(w.text()).not.toContain('South')
    expect(w.get<HTMLInputElement>('[data-testid="bucket-name"]').element.value).toBe('Keep my draft')
    expect(w.find('[data-testid="catalog-conflict"]').exists()).toBe(true)
    expect(readProcurementCatalog).toHaveBeenCalledTimes(1)
    expect(saveProcurementCatalog).toHaveBeenCalledTimes(1)
    expect(previewProcurementScopes).not.toHaveBeenCalled()
  })

  it.each(['menu', 'account', 'controls'])('omits the account shortcut for a missing account or hidden tool (%s)', async mode => {
    const w = mount(ProcurementCatalogManager, { global: { provide: { [smartToolVisibility]: (path: string) => mode !== 'menu' || path !== '/admin/accounts' } } })
    wrappers.push(w); (w.element as HTMLDetailsElement).open = true
    await w.trigger('toggle'); await flushPromises(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = productPreview(requests, 'not_required'), row = out.results[0]!, p = row.product_procurement!
      if (mode === 'account') row.state = 'account_unavailable'
      if (mode === 'controls') {
        Object.assign(p.account_controls!, { state: 'unknown', reason: 'account_unavailable', valid_until: null })
        Object.assign(p.evaluated_gates!, { state: 'unknown', reason: 'account_controls_unavailable', passed_gates: 1 })
      }
      return out
    })
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="catalog-preview-result"]').text()).toContain('#7')
    expect(w.find('[data-testid="check-account"]').exists()).toBe(false)
  })

  it('shows the failed check alongside the supply conclusion before opening the full list', async () => {
    const w = await open(); await setupProbe(w); await w.setProps({ productGroupId: 42 })
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => withGateDetails(productPreview(requests, 'fail')))
    await submitPreview(w); await flushPromises()
    const section = w.get('[data-testid="product-evaluated-gates"]')
    const details = section.get<HTMLDetailsElement>('details')
    expect(details.element.open).toBe(false)
    expect(details.get('summary').text()).toContain(prefix + 'gateDetailsTitle')
    expect(details.findAll('[data-testid="product-evaluated-gate"]')).toHaveLength(3)
    expect(details.text()).not.toContain(prefix + 'qualificationTitle')
    expect(section.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.fail')
    expect(section.text()).toContain(prefix + 'evaluatedGatesReasons.answer_quality_failed')
    expect(details.text()).not.toContain(prefix + 'evaluatedGatesCoverage')
  })

  it('shows the customer price first without suggesting the default rate was used, retains exact limits only in details', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const w = await open(); await setupProbe(w); await w.setProps({ productGroupId: 42 })
    await w.get('[data-testid="procurement-sale-user"]').setValue('55')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = withGateDetails(productPreview(requests, 'not_required')), product = out.results[0]!.product_procurement!
      Object.assign(product, { price_basis: 'user_group', sale_user_id: 55, threshold: 0.11999999999999998 })
      product.component_price = { ...componentPriceFixture('pass'), basis: 'user_group_base_context' }
      return withComponentGate(out)
    })
    await submitPreview(w); await flushPromises()
    const panel = w.get('[data-testid="catalog-preview-result"]')
    expect(panel.text()).toContain(prefix + 'productUserBasis')
    expect(panel.text()).not.toContain(prefix + 'qualificationBoundary')
    expect(panel.text()).not.toContain(prefix + 'productDefaultBasis')
    const basis = panel.get<HTMLDetailsElement>('[data-testid="price-basis"]')
    expect(basis.element.open).toBe(false)
    expect(basis.text()).toContain('0.11999999999999998')
    expect(panel.text().indexOf(prefix + 'componentPrice.states.pass')).toBeLessThan(panel.text().indexOf('0.11999999999999998'))
    await vi.advanceTimersByTimeAsync(31000)
    expect(panel.text()).not.toContain('0.11999999999999998')
    expect(panel.text()).not.toContain('0.025')
    expect(panel.text()).toContain(prefix + 'productStates.expired')
  })

  it('a cancelled result cannot unlock the current price check while it is still in flight', async () => {
    const w = await open(); await setupProbe(w); await w.setProps({ productGroupId: 41 })
    const finish: Array<() => void> = []
    vi.mocked(previewProcurementScopes).mockImplementation(({ requests }) => new Promise(resolve => {
      finish.push(() => resolve(productPreview(requests, 'not_required')))
    }))
    await submitPreview(w); await w.setProps({ productGroupId: 42 }); await submitPreview(w)
    finish[0]!(); await flushPromises(); await submitPreview(w)
    expect(previewProcurementScopes).toHaveBeenCalledTimes(2)
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    finish[1]!(); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(true)
  })

  it('follows the selected product, supports bands only and never carries over a customer or an edit', async () => {
    const w = await open(); await setupProbe(w)
    await w.setProps({ productGroupId: 42, productName: 'Product A' })
    const product = () => w.get<HTMLSelectElement>('[data-testid="procurement-product"]')
    expect(product().element.value).toBe('42')
    expect(product().text()).toContain('Product A')
    expect(w.get<HTMLDetailsElement>('[data-testid="catalog-editor"]').element.open).toBe(false)
    await w.get('[data-testid="procurement-sale-user"]').setValue('55')
    await w.get('[data-testid="procurement-candidate"]').setValue(true)
    await product().setValue('')
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[0]![0]).toEqual({ requests: [expect.anything()] })
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(true)
    await product().setValue('42')
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    let finish!: () => void
    vi.mocked(previewProcurementScopes).mockImplementationOnce(({ requests }) => new Promise(resolve => {
      finish = () => resolve(productPreview(requests, 'not_required'))
    }))
    await submitPreview(w)
    expect(vi.mocked(previewProcurementScopes).mock.calls[1]![0].product_group_id).toBe(42)
    await w.setProps({ productGroupId: 43, productName: 'Product B' })
    finish(); await flushPromises()
    expect(product().element.value).toBe('43')
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    await w.get('[data-testid="bucket-name"]').setValue('Unpublished band')
    await w.setProps({ productGroupId: undefined, productName: undefined })
    expect(product().element.value).toBe('')
    expect(w.get<HTMLInputElement>('[data-testid="bucket-name"]').element.value).toBe('Unpublished band')
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
    expect(readProcurementCatalog).toHaveBeenCalledTimes(1)
  })

  it('cancels a superseded check, accepts the new one immediately and keeps the account link scoped', async () => {
    const w = await open(); await setupProbe(w)
    await w.setProps({ productGroupId: 41, productName: 'A' })
    await w.get('[data-testid="procurement-sale-user"]').setValue('55')
    await w.get('[data-testid="procurement-candidate"]').setValue(true)
    let finish!: () => void
    vi.mocked(previewProcurementScopes).mockImplementationOnce(() => new Promise((_, reject) => {
      finish = () => reject(new Error('Late failure'))
    })).mockImplementationOnce(async ({ requests }) => productPreview(requests, 'not_required'))
    await submitPreview(w)
    await w.setProps({ productGroupId: 42, productName: 'B' })
    const calls = vi.mocked(previewProcurementScopes).mock.calls
    expect(calls[0]![1]?.aborted).toBe(true)
    expect(w.get<HTMLInputElement>('[data-testid="procurement-sale-user"]').element.value).toBe('')
    expect(w.get<HTMLInputElement>('[data-testid="procurement-candidate"]').element.checked).toBe(false)
    await submitPreview(w); await flushPromises()
    expect(calls[1]![0]).toEqual({ requests: [expect.anything()], product_group_id: 42 })
    finish(); await flushPromises()
    expect(w.find('[data-testid="procurement-error"]').exists()).toBe(false)
    const link = w.get('[data-testid="check-account"]')
    expect(link.attributes('href')).toBe('/admin/accounts?account_id=7')
    expect(link.attributes('target')).toBe('_blank')
    expect(link.attributes('rel')).toContain('noreferrer')
    await w.setProps({ productGroupId: 43 })
    expect(w.find('[data-testid="check-account"]').exists()).toBe(false)
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })

  it('keeps the selected wire settings visible and distinguishes WS streaming from the HTTP choice', async () => {
    const w = await open(); await setupProbe(w)
    const options = w.get<HTMLDetailsElement>('[data-testid="request-options"]')
    expect(options.element.open).toBe(false)
    await w.get('[data-testid="procurement-verbosity"]').setValue('medium')
    expect(options.get('summary').text()).toContain('responsesVerbosityOptions.medium')
    await w.get('[data-testid="procurement-protocol"]').setValue('responses_ws_v2')
    const stream = w.get<HTMLInputElement>('[data-testid="procurement-stream"]')
    expect(stream.element.checked).toBe(true)
    expect(stream.element.disabled).toBe(true)
    await w.get('[data-testid="procurement-protocol"]').setValue('chat_http')
    expect(w.find('[data-testid="request-options"]').exists()).toBe(false)
    expect(stream.element.checked).toBe(false)
    await submitPreview(w); await flushPromises()
    const request = vi.mocked(previewProcurementScopes).mock.calls[0]![0].requests[0]!
    expect(request.scope.stream).toBe(false)
    expect(request.scope).not.toHaveProperty('text_verbosity')
  })

  it('does not round an account number to a different account before checking', async () => {
    const w = await open(); await setupProbe(w)
    for (const value of ['1.00000000000000001', '7e2', '9007199254740992']) {
      await w.get('[data-testid="procurement-account"]').setValue(value)
      await submitPreview(w)
    }
    expect(previewProcurementScopes).not.toHaveBeenCalled()
  })

  it('distinguishes an entirely zero quote from an item at the product limit', async () => {
    const w = await open(); await setupProbe(w)
    await w.setProps({ productGroupId: 42 })
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = withGateDetails(productPreview(requests, 'not_required')), cp = componentPriceFixture('pass')
      for (const row of cp.components) Object.assign(row, { sale: '0.00', purchase: '0', limit: '0' })
      out.results[0]!.product_procurement!.component_price = cp
      return withComponentGate(out)
    })
    await submitPreview(w); await flushPromises()
    const block = w.get('[data-testid="product-component-price"]')
    expect(block.get('summary').text()).toContain(prefix + 'componentPrice.states.free')
    expect(block.text()).not.toContain('base_components_covered')
  })

  it('offers actual wire options and rejects a reply carrying an extra capability', async () => {
    const w = await open(); await setupProbe(w)
    const tier = w.get<HTMLSelectElement>('select[data-testid="procurement-tier"]')
    const effort = w.get<HTMLSelectElement>('select[data-testid="procurement-effort"]')
    expect(Array.from(tier.element.options, o => o.value)).toEqual(['unspecified','auto','default','priority','flex','scale'])
    expect(Array.from(effort.element.options, o => o.value)).toEqual(['unspecified','none','minimal','low','medium','high','xhigh','max'])
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[0]![0].requests[0]!.scope).toMatchObject({ service_tier: 'unspecified', reasoning_effort: 'unspecified' })
    expect(w.get('[data-testid="catalog-preview-result"]').text()).not.toContain(' · unspecified')
    await tier.setValue('priority'); await effort.setValue('xhigh')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const req = requests[0]!
      return { ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: [{ ...req, scope: { ...req.scope, speed: 'fast' }, state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated' }] }
    })
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[1]![0].requests[0]!.scope).toMatchObject({ service_tier: 'priority', reasoning_effort: 'xhigh' })
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
  })

  it.each(['profit_upstream_scope_not_declared', 'profit_upstream_scope_conflict', 'model_mapping_unconfirmed', 'unknown.future', 'constructor', 'admitted'])('explains %s once without echoing an untrusted reason', async reason => {
    const w = await open(); await setupProbe(w); await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = productPreview(requests, 'not_required'), row = out.results[0]!
      Object.assign(row, { state: 'scope_unconfirmed', applicability: 'unknown', bucket: null, reason })
      const product = row.product_procurement!
      Object.assign(product, { state: 'not_evaluated', reason })
      delete product.evaluated_gates; delete product.price_valid_until
      return out
    })
    await submitPreview(w); await flushPromises()
    const key = ['unknown.future', 'constructor', 'admitted'].includes(reason) ? 'unknown' : reason
    const text = w.get('[data-testid="catalog-preview-result"]').text()
    expect(text.split(prefix + 'previewReasons.' + key)).toHaveLength(2)
    expect(text).not.toContain(key === 'unknown' ? reason : ' ' + reason)
  })

  it.each([['1.000', 'breakEven'], ['0.99999999999999999999', 'pass']])('separates zero priced cache and %s procurement from a positive spread', async (purchase, expected) => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const w = await open(); await setupProbe(w); await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = withGateDetails(productPreview(requests, 'not_required')), cp = componentPriceFixture('pass')
      Object.assign(cp.components[0]!, { purchase, limit: '1' })
      out.results[0]!.product_procurement!.component_price = cp
      return withComponentGate(out)
    })
    await submitPreview(w); await flushPromises()
    const block = w.get('[data-testid="product-component-price"]')
    expect(block.get('summary').text()).toContain(prefix + 'componentPrice.states.' + expected)
    expect(block.findAll('dt')[0]!.text()).toContain(prefix + 'componentPrice.rowStates.' + expected)
    expect(block.findAll('dt')[2]!.text()).toContain(prefix + 'componentPrice.rowStates.free')
    await vi.advanceTimersByTimeAsync(21000)
    expect(block.get('summary').text()).toContain(prefix + 'componentPrice.states.unknown')
    expect(block.text()).not.toContain('breakEven')
  })

  it('previews client functions independently and drops that capability for Chat', async () => {
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-capability"]').setValue('client_function')
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls.at(-1)?.[0].requests[0]?.scope).toMatchObject({ version: 5, capability: 'client_function' })
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(true)
    await w.get('[data-testid="procurement-protocol"]').setValue('chat_http')
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.find('[data-testid="procurement-capability"]').exists()).toBe(false)
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls.at(-1)?.[0].requests[0]?.scope).toMatchObject({ version: 2, protocol: 'chat_http', capability: 'text' })
  })

  it.each(['pass', 'fail', 'unknown', 'sale-unknown', 'sale-coverage', 'bad', 'expired', 'legacy', 'summary-missing', 'summary-state', 'summary-version'])('shows bounded component prices and clears incompatible or expired amounts (%s)', async mode => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w); await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = withGateDetails(productPreview(requests, 'not_required'))
      if (mode !== 'legacy') out.results[0]!.product_procurement!.component_price = componentPriceFixture(mode)
      if (mode !== 'legacy') withComponentGate(out)
      if (mode === 'summary-missing') delete out.results[0]!.product_procurement!.evaluated_gates
      if (mode === 'summary-state') out.results[0]!.product_procurement!.evaluated_gates!.state = 'fail'
      if (mode === 'summary-version') out.results[0]!.product_procurement!.evaluated_gates!.version = 4
      return out
    })
    await submitPreview(w); await flushPromises()
    if (mode === 'bad' || mode.startsWith('summary-')) {
      expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
      expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
    } else {
      const block = w.get('[data-testid="product-component-price"]')
      expect(block.text()).toContain(prefix + 'componentPrice.states.' + (mode === 'expired' || mode === 'legacy' || mode === 'sale-unknown' || mode === 'sale-coverage' ? 'unknown' : mode))
      expect(w.findAll('[data-testid="product-component-row"]').length).toBe(mode === 'expired' || mode === 'legacy' || mode === 'sale-coverage' ? 0 : 4)
      expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.' + (mode === 'expired' || mode === 'sale-unknown' || mode === 'sale-coverage' ? 'unknown' : mode === 'legacy' ? 'pass' : mode))
      if (mode === 'sale-unknown') {
        const row = w.findAll('[data-testid="product-component-row"]')[0]!
        expect(row.text()).toContain('0.5')
        expect(row.text()).toContain(prefix + 'componentPrice.rowStates.unknown')
      }
      if (mode === 'pass') {
        expect(block.text()).toContain('0')
        await vi.advanceTimersByTimeAsync(31000)
        expect(w.findAll('[data-testid="product-component-row"]')).toHaveLength(0)
        expect(block.text()).toContain(prefix + 'componentPrice.reasons.price_expired')
      }
    }
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
  it.each(['pass', 'fail', 'unknown', 'coverage', 'basis', 'witness', 'mode', 'unknown-witness', 'reason', 'version'])('validates full-text coverage and minimum-price evidence (%s)', mode => {
    const result = componentPriceFixture('pass')
    result.version = 2; result.basis = 'group_default_text_charge_envelope'; result.reason = 'text_charge_envelope_covered'
    result.coverage = { context_bands: 3, cache_modes: ['aggregate', '5m', '1h', '30m', '12h'] }
    for (const row of result.components) row.witness = { context_tokens: row.code === 'output' ? 0 : 11, cache_mode: row.code === 'cache_write' ? '12h' : 'none' }
    if (mode === 'fail') { result.components[0]!.purchase = '0.800000000000000000001'; result.components[0]!.state = result.state = 'fail'; result.reason = 'component_exceeds_limit' }
    if (mode === 'unknown' || mode === 'unknown-witness') { const row = result.components[0]!; row.sale = row.limit = null; row.state = result.state = 'unknown'; result.reason = 'components_unconfirmed'; if (mode === 'unknown') delete row.witness }
    if (mode === 'coverage') delete result.coverage
    if (mode === 'basis') result.basis = 'group_default_base_context'
    if (mode === 'witness') delete result.components[0]!.witness
    if (mode === 'mode') result.components[0]!.witness!.cache_mode = '1h'
    if (mode === 'reason') result.reason = 'base_components_covered'
    if (mode === 'version') result.version = 1
    expect(validProcurementComponentPrice(result, '2026-11-19T00:00:00Z')).toBe(['pass', 'fail', 'unknown'].includes(mode))
  })
  it('shows full-text minimum sale scope and its context/retention witness in the original product details', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w); await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = withGateDetails(productPreview(requests, 'not_required')), cp = componentPriceFixture('pass')
      cp.version = 2; cp.basis = 'group_default_text_charge_envelope'; cp.reason = 'text_charge_envelope_covered'
      cp.coverage = { context_bands: 3, cache_modes: ['aggregate', '5m', '1h', '30m', '12h'] }
      for (const row of cp.components) row.witness = { context_tokens: row.code === 'output' ? 0 : 11, cache_mode: row.code === 'cache_write' ? '12h' : 'none' }
      out.results[0]!.product_procurement!.component_price = cp
      return withComponentGate(out)
    })
    await submitPreview(w); await flushPromises()
    const block = w.get('[data-testid="product-component-price"]')
    expect(block.text()).toContain(prefix + 'componentPrice.envelopeScope')
    expect(block.text()).toContain(prefix + 'componentPrice.coverage')
    expect(block.text()).toContain(prefix + 'componentPrice.minimumSale')
    expect(block.text()).toContain(prefix + 'componentPrice.witness')
    expect(block.text()).toContain(prefix + 'componentPrice.cacheModes.12h')
    await vi.advanceTimersByTimeAsync(31000)
    expect(w.findAll('[data-testid="product-component-row"]')).toHaveLength(0)
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
  it.each(['matching', 'ignored', 'wrong-user', 'wrong-basis', 'component-basis'])('binds customer pricing to the requested customer (%s)', async mode => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w); await w.get('[data-testid="procurement-product"]').setValue('42'); await w.get('[data-testid="procurement-sale-user"]').setValue('55')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = withGateDetails(productPreview(requests, 'not_required')), product = out.results[0]!.product_procurement!
      product.component_price = componentPriceFixture('pass')
      if (mode !== 'ignored') { product.price_basis = 'user_group'; product.sale_user_id = mode === 'wrong-user' ? 56 : 55; product.component_price.basis = 'user_group_base_context' }
      if (mode === 'wrong-basis') product.price_basis = 'group_default'
      if (mode === 'component-basis') product.component_price.basis = 'group_default_base_context'
      return withComponentGate(out)
    })
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[0]![0]).toMatchObject({ product_group_id: 42, sale_user_id: 55 })
    if (mode === 'matching') {
      expect(w.get('[data-testid="catalog-preview-result"]').text()).toContain(prefix + 'productUserBasis')
      expect(w.text()).toContain(prefix + 'productUserSale')
      expect(w.text()).toContain(prefix + 'componentPrice.userScope')
      await w.get('[data-testid="procurement-sale-user"]').setValue('56')
      expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    } else { expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false); expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed') }
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
  it.each(['0', '-1', '1.2', '9007199254740992', 'not-id'])('rejects malformed customer IDs before querying (%s)', async id => {
    const w = await open(); await setupProbe(w); await w.get('[data-testid="procurement-product"]').setValue('42'); await w.get('[data-testid="procurement-sale-user"]').setValue(id)
    expect(w.get('[data-testid="catalog-preview"]').attributes('disabled')).toBeDefined()
    expect(previewProcurementScopes).not.toHaveBeenCalled()
  })
  it.each(['matched', 'precise', 'missing', 'sale-missing', 'orphan-limit', 'zero', 'state', 'limit', 'decimal', 'private', 'order', 'deadline', 'scope', 'reason'])('validates exact component amounts and their derived conclusion (%s)', mode => {
    const result = componentPriceFixture('pass')
    if (mode === 'precise') { result.components[0]!.purchase = '0.8000000000000000000001'; result.components[0]!.state = 'fail'; result.state = 'fail'; result.reason = 'component_exceeds_limit' }
    if (mode === 'missing') { result.components[0]!.purchase = null; result.components[0]!.state = result.state = 'unknown'; result.reason = 'components_unconfirmed' }
    if (mode === 'sale-missing' || mode === 'orphan-limit') { result.components[0]!.sale = null; if (mode === 'sale-missing') result.components[0]!.limit = null; result.components[0]!.state = result.state = 'unknown'; result.reason = 'components_unconfirmed' }
    if (mode === 'zero') { result.components[0]!.purchase = result.components[0]!.sale = result.components[0]!.limit = '0' }
    if (mode === 'state') result.state = 'fail'
    if (mode === 'limit') result.components[0]!.limit = '2'
    if (mode === 'decimal') result.components[0]!.purchase = '1e0'
    if (mode === 'private') Object.assign(result, { api_key: 'not-to-display' })
    if (mode === 'order') result.components[0]!.code = 'output'
    if (mode === 'deadline') result.valid_until = '2026-11-19T00:01:00Z'
    if (mode === 'scope') result.basis = 'other' as never
    if (mode === 'reason') result.reason = 'other'
    expect(validProcurementComponentPrice(result, '2026-11-19T00:00:00Z')).toBe(['matched', 'precise', 'missing', 'sale-missing', 'zero'].includes(mode))
  })
  it('preserves native submit semantics for keyboard preview on the original page', async () => {
    const w = await open(); await setupProbe(w)
    expect(w.get('[data-testid="catalog-preview"]').attributes('type')).toBe('submit')
    const event = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
    w.get('[data-testid="procurement-wire-model"]').element.dispatchEvent(event)
    expect(event.defaultPrevented).toBe(false)
    await submitPreview(w); await flushPromises()
    expect(previewProcurementScopes).toHaveBeenCalledTimes(1)
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
  it('shows every configured blocker from one v4 assessment, not just the first rejection', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'unknown'), product = preview.results[0]!.product_procurement!
      Object.assign(product, { state: 'blocked', price_class: 'rejected_threshold' })
      Object.assign(product.account_controls!, { state: 'fail', reason: 'scheduling_disabled' })
      preview.results[0]!.availability_evidence = availabilityFixture('fail')
      product.availability = { version: 1, required: true, state: 'fail' }
      Object.assign(product.evaluated_gates!, { state: 'fail', reason: 'price_constraints_failed', passed_gates: 0, required_gates: 4 })
      return withGateDetails(preview)
    })
    await submitPreview(w); await flushPromises()
    const rows = w.findAll('[data-testid="product-evaluated-gate"]')
    expect(rows).toHaveLength(4)
    for (const [index, key, state, reason] of [
      [0, 'price', 'fail', 'price_constraints_failed'], [1, 'account_controls', 'fail', 'account_controls_failed'],
      [2, 'answer_quality', 'unknown', 'answer_quality_unavailable'], [3, 'availability', 'fail', 'availability_failed']
    ] as const) {
      expect(rows[index]!.text()).toContain(prefix + 'gateNames.' + key)
      expect(rows[index]!.text()).toContain(prefix + 'gateStates.' + state)
      expect(rows[index]!.text()).toContain(prefix + 'evaluatedGatesReasons.' + reason)
    }
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.fail')
    expect(w.text()).toContain(prefix + 'modelIdentityUnknown')
  })
  it('expires each v4 row independently without rebuilding an overall decision from a partial snapshot', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'not_required'), product = preview.results[0]!.product_procurement!
      product.price_valid_until = '2026-11-19T00:00:02Z'
      Object.assign(product.account_controls!, { state: 'fail', reason: 'scheduling_disabled' })
      Object.assign(product.evaluated_gates!, { state: 'fail', reason: 'account_controls_failed', passed_gates: 1, valid_until: product.price_valid_until })
      return withGateDetails(preview)
    })
    await submitPreview(w); await flushPromises()
    expect(w.findAll('[data-testid="product-evaluated-gate"]')).toHaveLength(2)
    await vi.advanceTimersByTimeAsync(2000)
    const rows = w.findAll('[data-testid="product-evaluated-gate"]')
    expect(rows[0]!.text()).toContain(prefix + 'gateStates.unknown')
    expect(rows[0]!.text()).toContain(prefix + 'evaluatedGatesReasons.expired')
    expect(rows[1]!.text()).toContain(prefix + 'gateStates.fail')
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
    expect(previewProcurementScopes).toHaveBeenCalledTimes(1)
  })
  it.each(['missing', 'null', 'empty', 'extra', 'duplicate', 'order', 'key', 'state', 'reason', 'deadline', 'unknown-deadline', 'extra-field', 'legacy-mixed'])('rejects incoherent or unknown v4 gate details and recovers (%s)', async kind => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = withGateDetails(productPreview(requests, kind === 'unknown-deadline' ? 'unknown' : 'pass'))
      const summary = preview.results[0]!.product_procurement!.evaluated_gates!, gates = summary.gates!
      if (kind === 'missing') delete summary.gates
      if (kind === 'null') Object.assign(summary, { gates: null })
      if (kind === 'empty') summary.gates = []
      if (kind === 'extra') gates.push({ ...gates[0]! })
      if (kind === 'duplicate') gates[1] = { ...gates[0]! }
      if (kind === 'order') gates.reverse()
      if (kind === 'key') Object.assign(gates[0]!, { key: 'model_identity' })
      if (kind === 'state') gates[0]!.state = 'fail'
      if (kind === 'reason') gates[0]!.reason = 'availability_failed'
      if (kind === 'deadline') gates[0]!.valid_until = '2026-11-19T00:00:31Z'
      if (kind === 'unknown-deadline') gates[2]!.valid_until = '2026-11-19T00:00:30Z'
      if (kind === 'extra-field') Object.assign(gates[0]!, { qualification: 'pass' })
      if (kind === 'legacy-mixed') summary.version = 3
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
    expect(w.get('[data-testid="procurement-product"]').element).toHaveProperty('value', '42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => withGateDetails(productPreview(requests, 'pass')))
    await submitPreview(w); await flushPromises()
    expect(w.findAll('[data-testid="product-evaluated-gate"]')).toHaveLength(3)
  })
  it('retains the valid v3 summary while explaining that per-gate detail is missing', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => productPreview(requests, 'pass'))
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.pass')
    expect(w.findAll('[data-testid="product-evaluated-gate"]')).toHaveLength(0)
    expect(w.text()).toContain(prefix + 'gateDetailsLegacy')
  })
  it.each(['disabled', 'not_evaluated'])('preserves the explicit unevaluated price reason without claiming validity (%s)', async state => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'not_required'), p = preview.results[0]!.product_procurement!
      Object.assign(p, { state, price_valid_until: null })
      Object.assign(p.evaluated_gates!, { state: 'unknown', reason: 'price_constraints_unavailable', passed_gates: 1 })
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.' + state)
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
  })
  it.each(['pass', 'fail'])('expires price independently of the longer account snapshot (%s)', async state => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'not_required'), p = preview.results[0]!.product_procurement!
      p.price_valid_until = '2026-11-19T00:00:02Z'
      if (state === 'fail') Object.assign(p, { state: 'blocked', price_class: 'rejected_threshold' })
      Object.assign(p.evaluated_gates!, { state, reason: state === 'fail' ? 'price_constraints_failed' : 'all_evaluated_gates_passed', passed_gates: state === 'fail' ? 1 : 2, valid_until: p.price_valid_until })
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.' + state)
    expect(w.get('[data-testid="product-price-validity"]').text()).toContain('2026-11-19T00:00:02Z')
    await vi.advanceTimersByTimeAsync(2000)
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.expired')
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
    expect(w.get('[data-testid="product-account-controls"]').text()).toContain(prefix + 'accountControlsStates.pass')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => productPreview(requests, 'not_required'))
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.constraints_passed')
  })
  it.each(['missing', 'null', 'invalid', 'past', 'too-long', 'mixed'])('rejects an untrusted price deadline and recovers on retry (%s)', async kind => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'not_required'), p = preview.results[0]!.product_procurement!
      if (kind === 'missing') delete p.price_valid_until
      if (kind === 'null') p.price_valid_until = null
      if (kind === 'invalid') p.price_valid_until = 'unconfirmed'
      if (kind === 'past') p.price_valid_until = preview.observed_at
      if (kind === 'too-long') p.price_valid_until = '2026-11-19T00:00:31Z'
      if (kind === 'mixed') p.evaluated_gates!.version = 2
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => productPreview(requests, 'not_required'))
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.pass')
  })
  it('withdraws legacy prices at the reported deadline even without a check summary', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'performance'] })
    const w = await open(); await setupProbe(w); await w.setProps({ productGroupId: 42 })
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const response = productPreview(requests, 'not_required'), product = response.results[0]!.product_procurement!
      delete product.evaluated_gates
      product.price_valid_until = '2026-11-19T00:00:02Z'
      return response
    })
    await submitPreview(w); await flushPromises()
    const basis = w.get('[data-testid="price-basis"]')
    expect(basis.text()).toContain('0.025')
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.unknown')
    await vi.advanceTimersByTimeAsync(2000)
    expect(basis.text()).not.toContain('0.025')
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.expired')
    expect(w.get('[data-testid="product-account-controls"]').text()).toContain(prefix + 'accountControlsStates.pass')
  })

  it('keeps legacy v2 price unknown while retaining its checked account result', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'not_required'), p = preview.results[0]!.product_procurement!
      delete p.price_valid_until
      p.evaluated_gates!.version = 2
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.unknown')
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
    expect(w.get('[data-testid="product-account-controls"]').text()).toContain(prefix + 'accountControlsStates.pass')
  })
  it.each(['pass', 'fail', 'unknown', 'not_required'])('intersects explicitly evaluated product gates (%s)', async state => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => productPreview(requests, state))
    await submitPreview(w); await flushPromises()
    const want = state === 'not_required' ? 'pass' : state
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.' + want)
    expect(w.get('[data-testid="product-evaluated-gates"]').text()).toContain(prefix + 'evaluatedGatesBoundary')
    expect(w.text()).toContain(prefix + 'notQualified')
    await vi.advanceTimersByTimeAsync(300000)
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
  })
  it.each([-86400000, 86400000])('keeps product preview deadlines independent of client clock offset %d', async offset => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const serverTime = Date.parse('2026-11-19T00:00:00Z')
    vi.setSystemTime(serverTime + offset)
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => productPreview(requests, 'pass'))
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.pass')
    await vi.advanceTimersByTimeAsync(300000)
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
  })
  it.each(['scheduling_disabled', 'performance_paused', 'account_inactive', 'account_expired', 'account_overloaded', 'account_rate_limited', 'account_cooldown', 'account_quota_exceeded', 'shared_capacity_unavailable'])('keeps price and protection independent, then expires the protection snapshot (%s)', async reason => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'unknown'), product = preview.results[0]!.product_procurement!
      Object.assign(product.account_controls!, { state: 'fail', reason })
      Object.assign(product.evaluated_gates!, { state: 'fail', reason: 'account_controls_failed', passed_gates: 1 })
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.constraints_passed')
    expect(w.get('[data-testid="product-account-controls"]').text()).toContain(prefix + 'accountControlsStates.fail')
    expect(w.get('[data-testid="product-account-controls-reason"]').text()).toContain(prefix + 'accountControlsReasons.' + reason)
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.fail')
    await vi.advanceTimersByTimeAsync(30000)
    expect(w.get('[data-testid="product-account-controls"]').text()).toContain(prefix + 'accountControlsStates.unknown')
    expect(w.get('[data-testid="product-account-controls-reason"]').text()).toContain(prefix + 'accountControlsReasons.expired')
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
  })
  it.each(['account_unavailable', 'account_state_unconfirmed'])('keeps missing or future account state unknown (%s)', async reason => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'not_required'), p = preview.results[0]!.product_procurement!
      Object.assign(p.account_controls!, { state: 'unknown', reason, valid_until: null })
      Object.assign(p.evaluated_gates!, { state: 'unknown', reason: 'account_controls_unavailable', passed_gates: 1, valid_until: '2026-11-19T00:00:30Z' })
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-account-controls"]').text()).toContain(prefix + 'accountControlsStates.unknown')
    expect(w.get('[data-testid="product-account-controls-reason"]').text()).toContain(prefix + 'accountControlsReasons.' + reason)
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
  })
  it('does not upgrade a legacy price/evidence intersection into checked account controls', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'not_required'), p = preview.results[0]!.product_procurement!
      delete p.account_controls
      delete p.price_valid_until
      Object.assign(p.evaluated_gates!, { version: 1, passed_gates: 1, required_gates: 1, valid_until: null })
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(true)
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
    expect(w.get('[data-testid="product-evaluated-gates"]').text()).toContain(prefix + 'evaluatedGatesLegacy')
    expect(w.get('[data-testid="product-account-controls-reason"]').text()).toContain(prefix + 'accountControlsReasons.not_checked')
  })
  it.each(['missing', 'version', 'time', 'deadline', 'too-long', 'reason', 'contradiction', 'missing-expiry', 'mixed-versions'])('rejects malformed account controls and recovers on retry (%s)', async kind => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'pass'), p = preview.results[0]!.product_procurement!, c = p.account_controls!
      if (kind === 'missing') delete p.account_controls
      if (kind === 'version') c.version++
      if (kind === 'time') c.evaluated_at = '2999-01-01T00:00:00Z'
      if (kind === 'deadline') c.valid_until = c.evaluated_at
      if (kind === 'too-long') c.valid_until = '2026-11-19T00:00:31Z'
      if (kind === 'reason') c.reason = 'toString'
      if (kind === 'contradiction') c.state = 'fail'
      if (kind === 'missing-expiry') c.valid_until = null
      if (kind === 'mixed-versions') p.evaluated_gates!.version = 1
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => productPreview(requests, 'pass'))
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-account-controls"]').text()).toContain(prefix + 'accountControlsStates.pass')
  })
  it.each(['version', 'state', 'reason', 'count', 'required', 'time', 'deadline', 'missing-gate'])('rejects inconsistent product gate intersections (%s)', async kind => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'pass'), product = preview.results[0]!.product_procurement!, gate = product.evaluated_gates!
      if (kind === 'version') gate.version++
      if (kind === 'state') gate.state = 'fail'
      if (kind === 'reason') gate.reason = 'availability_failed'
      if (kind === 'count') gate.passed_gates++
      if (kind === 'required') gate.required_gates++
      if (kind === 'time') gate.evaluated_at = '2999-01-01T00:00:00Z'
      if (kind === 'deadline') gate.valid_until = '2026-11-19T00:06:00Z'
      if (kind === 'missing-gate') delete product.availability
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => productPreview(requests, 'pass'))
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.pass')
  })
  it('expires answer evidence, rules and the required product gate at the deadline', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    const quality = qualityFixture('pass')
    quality.valid_until = quality.rules[0]!.valid_until = '2026-11-19T00:00:01Z'
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({
      ...fixture(), observed_at: quality.evaluated_at, results: requests.map(request => ({ ...request,
        state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated', quality_evidence: quality,
        product_procurement: { version: 1, group_id: 42, policy_revision: 3, price_basis: 'group_default', default_d: .15, threshold: .12, state: 'constraints_passed', price_class: 'admitted', answer_quality: { version: 1, required: true, state: 'pass' } }
      }))
    }))
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain(prefix + 'qualityStates.pass')
    await vi.advanceTimersByTimeAsync(1000)
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain(prefix + 'qualityStates.unknown')
    expect(w.get('[data-testid="product-answer-quality"]').text()).toContain(prefix + 'answerQualityStates.unknown')
    expect(w.get('[data-testid="quality-scope-rules"]').text()).not.toContain(prefix + 'qualityStates.pass')
    expect(w.get('[data-testid="quality-scope-rules"]').text()).toContain(prefix + 'qualityReasons.expired')
  })

  it('expires a displayed pass and the required product gate without reloading', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    const evidence = { ...availabilityFixture('pass'), valid_until: '2026-11-19T00:00:01Z' }
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({
      ...fixture(), observed_at: evidence.evaluated_at, results: requests.map(request => ({ ...request,
        state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated', availability_evidence: evidence,
        product_procurement: { version: 1, group_id: 42, policy_revision: 3, price_basis: 'group_default', default_d: .15, threshold: .12, state: 'constraints_passed', price_class: 'admitted', availability: { version: 1, required: true, state: 'pass' } }
      }))
    }))
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="availability-scope-status"]').text()).toContain(prefix + 'availabilityStates.pass')
    expect(w.get('[data-testid="product-availability"]').text()).toContain(prefix + 'availabilityGateStates.pass')
    await vi.advanceTimersByTimeAsync(1000)
    expect(w.get('[data-testid="availability-scope-status"]').text()).toContain(prefix + 'availabilityStates.unknown')
    expect(w.get('[data-testid="product-availability"]').text()).toContain(prefix + 'availabilityGateStates.unknown')
  })

  it.each(['pass', 'fail', 'unknown', 'not_configured', 'legacy'])('shows independent latest availability conclusions (%s)', async status => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({
      ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request,
        state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated',
        ...(status === 'legacy' ? {} : { availability_evidence: availabilityFixture(status) })
      }))
    }))
    await submitPreview(w); await flushPromises()
    await vi.advanceTimersByTimeAsync(300000)
    const expected = status === 'legacy' || status === 'pass' || status === 'fail' ? 'unknown' : status
    expect(w.get('[data-testid="availability-scope-status"]').text()).toContain(prefix + 'availabilityStates.' + expected)
    expect(w.get('[data-testid="availability-scope-evidence"]').text()).toContain(prefix + 'availabilityBoundary')
    if (status !== 'legacy') expect(w.get('[data-testid="availability-scope-evidence"]').text()).toContain('2026-11-19T00:00:00Z')
    expect(w.text()).toContain(prefix + 'notQualified')
  })
  it.each(['version', 'future', 'count', 'empty-pass', 'missing-deadline', 'expired', 'reason', 'contradictory-fail', 'malformed'])('rejects inconsistent availability evidence (%s)', async kind => {
    const w = await open(); await setupProbe(w)
    const evidence = availabilityFixture('pass')
    if (kind === 'version') evidence.version++
    if (kind === 'future') evidence.evaluated_at = '2999-01-01T00:00:00Z'
    if (kind === 'count') evidence.confirmed_rules++
    if (kind === 'empty-pass') evidence.rule_count = evidence.confirmed_rules = 0
    if (kind === 'missing-deadline') evidence.valid_until = null
    if (kind === 'expired') evidence.valid_until = evidence.evaluated_at
    if (kind === 'reason') evidence.reason = 'toString'
    if (kind === 'contradictory-fail') evidence.status = 'fail'
    if (kind === 'malformed') evidence.valid_until = 'not-a-date'
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({
      ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request,
        state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated', availability_evidence: evidence
      }))
    }))
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
  })
  it('rejects a product availability pass contradicted by scope failure', async () => {
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({
      ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request,
        state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated', availability_evidence: availabilityFixture('fail'),
        product_procurement: { version: 1, group_id: 42, policy_revision: 3, price_basis: 'group_default', default_d: .15, threshold: .12, state: 'constraints_passed', price_class: 'admitted', availability: { version: 1, required: true, state: 'pass' } }
      }))
    }))
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
  })

  it.each(['pass', 'fail', 'unknown', 'not_required'])('shows the product answer gate independently of price and full qualification (%s)', async state => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({
      ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request,
        state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated',
        quality_evidence: qualityFixture(state === 'not_required' ? 'unknown' : state),
        product_procurement: { version: 1, group_id: 42, policy_revision: 3, price_basis: 'group_default', default_d: .15, threshold: .12, state: 'constraints_passed', price_class: 'admitted',
          answer_quality: { version: 1, required: state !== 'not_required', state } }
      }))
    }))
    await submitPreview(w); await flushPromises()
    await vi.advanceTimersByTimeAsync(300000)
    expect(w.get('[data-testid="product-answer-quality"]').text()).toContain(prefix + 'answerQualityStates.' + (state === 'pass' || state === 'fail' ? 'unknown' : state))
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix + 'evaluatedGatesStates.unknown')
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.unknown')
    expect(w.text()).toContain(prefix + 'notQualified')
  })

  it('rejects a product answer gate that contradicts the same scope evidence', async () => {
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({
      ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request,
        state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated', quality_evidence: qualityFixture('fail'),
        product_procurement: { version: 1, group_id: 42, policy_revision: 3, price_basis: 'group_default', default_d: .15, threshold: .12, state: 'constraints_passed', price_class: 'admitted', answer_quality: { version: 1, required: true, state: 'pass' } }
      }))
    }))
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
  })
  it.each(['pass', 'fail', 'unknown', 'not_configured', 'legacy'])('shows scope answer evidence separately from model identity (%s)', async status => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({
      ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request,
        state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated',
        ...(status === 'legacy' ? {} : { quality_evidence: qualityFixture(status) })
      }))
    }))
    await submitPreview(w); await flushPromises()
    await vi.advanceTimersByTimeAsync(300000)
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain(prefix + 'qualityStates.' + (['legacy', 'pass', 'fail'].includes(status) ? 'unknown' : status))
    expect(w.get('[data-testid="quality-scope-evidence"]').text()).toContain(prefix + 'modelIdentityUnknown')
    if (['pass', 'fail', 'unknown'].includes(status)) {
      expect(w.get('[data-testid="quality-scope-rules"]').text()).toContain('#12')
      expect(w.get('[data-testid="quality-scope-evidence"]').text()).toContain('2026-11-19T00:00:00Z')
    }
    expect(w.text()).toContain(prefix + 'notQualified')
  })
  it.each(['future-version', 'identity-pass', 'future-read', 'stale-read', 'unknown-status', 'unknown-reason', 'counts', 'zero-rules-pass', 'rule-count', 'duplicate-rule', 'unknown-rule', 'invalid-date', 'expired-pass', 'missing-window', 'failed-rule-pass', 'partial-pass', 'unknown-top-pass-reason', 'unknown-rule-pass-reason'])('hides contradictory quality evidence rather than showing green (%s)', async kind => {
    const w = await open(); await setupProbe(w)
    const q = qualityFixture('pass')
    if (kind === 'future-version') q.version++
    if (kind === 'identity-pass') q.model_identity = 'pass'
    if (kind === 'future-read') q.evaluated_at = '2999-01-01T00:00:00Z'
    if (kind === 'stale-read') q.evaluated_at = '2026-11-18T00:00:00Z'
    if (kind === 'unknown-status') q.status = 'toString'
    if (kind === 'unknown-reason') q.reason = 'future_passing_reason'
    if (kind === 'counts') q.valid_samples++
    if (kind === 'zero-rules-pass') { q.rules = []; q.rule_count = 0; q.confirmed_rules = 0; q.samples = 0; q.valid_samples = 0 }
    if (kind === 'rule-count') q.rule_count++
    if (kind === 'duplicate-rule') q.rules.push(q.rules[0]!)
    if (kind === 'unknown-rule') q.rules[0]!.status = 'constructor'
    if (kind === 'invalid-date') q.valid_until = 'invalid'
    if (kind === 'expired-pass') q.valid_until = q.evaluated_at
    if (kind === 'missing-window') q.rules[0]!.valid_until = null
    if (kind === 'failed-rule-pass') q.rules[0]!.status = 'fail'
    if (kind === 'partial-pass') q.rules[0]!.valid_samples = 0
    if (kind === 'unknown-top-pass-reason' || kind === 'unknown-rule-pass-reason') {
      Object.assign(q, qualityFixture('unknown'))
      if (kind === 'unknown-top-pass-reason') q.reason = 'all_rules_passed'
      else q.rules[0]!.reason = 'all_samples_passed'
    }
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => ({ ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request, state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated', quality_evidence: q })) }))
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
  })
  it('previews product constraints separately and clears them when the selected product changes', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const preview = productPreview(requests, 'not_required'), p = preview.results[0]!.product_procurement!
      Object.assign(p, { state: 'blocked', reason: 'rejected_procurement_source', price_class: 'rejected_procurement_source' })
      Object.assign(p.evaluated_gates!, { state: 'fail', reason: 'price_constraints_failed', passed_gates: 1 })
      return preview
    })
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-procurement-state"]').text()).toContain(prefix + 'productStates.blocked')
    expect(w.text()).toContain('rejected_procurement_source')
    expect(w.text()).toContain(prefix + 'productDefaultBasis')
    await w.get('[data-testid="procurement-product"]').setValue('43')
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
  })
  it.each(['rejected_procurement_bucket', 'rejected_procurement_catalog_unavailable'])('shows a readable conclusion and matching catalog revision for %s', async reason => {
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    const request = { account_id: 7, public_model: 'public-model', scope: { version: 2, model: 'wire-model', protocol: 'responses_http', stream: false, service_tier: 'unspecified', reasoning_effort: 'unspecified', capability: 'text' } }
    const response = { ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: [{ ...request, state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated', product_procurement: { version: 1, group_id: 42, policy_revision: 3, catalog_revision: 1, price_basis: 'group_default', default_d: .15, threshold: .12, state: 'blocked', reason, price_class: reason } }] }
    vi.mocked(previewProcurementScopes).mockResolvedValueOnce(response)
    await submitPreview(w); await flushPromises()
    expect(w.get('[data-testid="product-procurement"]').text()).toContain(prefix + (reason === 'rejected_procurement_bucket' ? 'bucketRejected' : 'catalogUnavailable'))
    response.results[0]!.product_procurement.catalog_revision = 2
    vi.mocked(previewProcurementScopes).mockResolvedValueOnce(response)
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="product-procurement"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
  })
  it('resolves every static catalog label in both languages instead of displaying raw translation keys', () => {
    const labels = [...catalogSource.matchAll(/\$\{p\}\.([a-zA-Z]+)`/g)].map(match => match[1]!)
    expect(labels.length).toBeGreaterThan(30)
    for (const messages of [zhOperations.procurement, enOperations.procurement]) {
      for (const label of labels) expect(typeof (messages as Record<string, unknown>)[label], label).toBe('string')
      for (const state of ['constraints_passed', 'blocked', 'disabled', 'product_inactive', 'not_associated', 'not_evaluated']) {
        expect(typeof (messages.productStates as Record<string, unknown>)[state], state).toBe('string')
      }
    }
  })
  it('omits an unselected product and rejects invalid product IDs without sending a preview', async () => {
    const w = await open(); await setupProbe(w)
    for (const value of ['0', '-1', '1e2', '1.5', '9007199254740992']) {
      await w.get('[data-testid="procurement-product"]').setValue(value)
      await submitPreview(w)
      expect(previewProcurementScopes).not.toHaveBeenCalled()
      expect(w.get('[data-testid="catalog-preview"]').attributes('disabled')).toBeDefined()
    }
    await w.get('[data-testid="procurement-product"]').setValue('')
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[0]![0]).not.toHaveProperty('product_group_id')
  })
  it.each(['missing', 'future', 'wrong_product', 'unknown_state', 'wrong_basis', 'invalid_revision', 'invalid_rate', 'contradictory_pass'])('does not accept unknown product contracts (%s)', async kind => {
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const projection = { version: 1, group_id: 42, policy_revision: 3, price_basis: 'group_default', default_d: .15, threshold: .12, state: 'constraints_passed', price_class: 'admitted' }
      if (kind === 'future') projection.version = 99
      if (kind === 'wrong_product') projection.group_id = 43
      if (kind === 'unknown_state') projection.state = 'unknown_future_pass'
      if (kind === 'wrong_basis') projection.price_basis = 'user_price'
      if (kind === 'invalid_revision') projection.policy_revision = -1
      if (kind === 'invalid_rate') projection.default_d = NaN
      if (kind === 'contradictory_pass') projection.price_class = 'rejected_procurement_source'
      return { ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request, state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated', ...(kind === 'missing' ? {} : { product_procurement: projection }) })) }
    })
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
  })
  it('loads on expansion, displays structured gaps, preserves decimal strings and disables previews for unsaved drafts', async () => {
    const w = await open()
    expect(w.get('[data-testid="procurement-gaps"]').text()).toContain('[0.03, ∞)')
    await w.get('[data-testid="bucket-max"]').setValue('0.05000000')
    expect(w.findAll('fieldset')[1]!.attributes('disabled')).toBeDefined()
    await submitPreview(w); expect(previewProcurementScopes).not.toHaveBeenCalled()
    await submitSave(w); await flushPromises()
    expect(saveProcurementCatalog).toHaveBeenCalledWith({ version: 1, revision: 1, buckets: [{ code: 'low', name: 'Low', min_rate: '0.02', max_rate: '0.05000000' }] }, expect.any(AbortSignal))
    expect(w.text()).toContain(prefix + 'saved')
    expect(w.get('[data-testid="catalog-save"]').attributes('disabled')).toBeDefined()
    await w.get('[data-testid="catalog-reload"]').trigger('click'); await flushPromises()
    expect((w.get('[data-testid="bucket-max"]').element as HTMLInputElement).value).toBe('0.03')
  })
  it('requires an explicit open upper bound; empty upper inputs never silently allow every rate', async () => {
    const w = await open()
    await w.get('[data-testid="bucket-max"]').setValue('')
    expect(w.get('[data-testid="procurement-validation"]').text()).toContain(prefix + 'invalid')
    await submitSave(w); expect(saveProcurementCatalog).not.toHaveBeenCalled()
    await w.get('[data-testid="bucket-unbounded"]').setValue(true)
    await submitSave(w); await flushPromises()
    expect(vi.mocked(saveProcurementCatalog).mock.calls[0]![0].buckets[0]!.max_rate).toBeNull()
  })
  it('retains a conflicting draft, survives latest-read failure and requires explicit review before rebasing', async () => {
    const w = await open()
    await w.get('[data-testid="bucket-name"]').setValue('My draft')
    vi.mocked(saveProcurementCatalog).mockRejectedValueOnce({ status: 409, reason: 'PROCUREMENT_CATALOG_CONFLICT' })
    await submitSave(w); await flushPromises()
    expect(w.find('[data-testid="catalog-conflict"]').exists()).toBe(true)
    await submitSave(w); expect(saveProcurementCatalog).toHaveBeenCalledTimes(1)
    vi.mocked(readProcurementCatalog).mockRejectedValueOnce(new Error('offline'))
    await w.get('[data-testid="catalog-read-latest"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="catalog-review"]').exists()).toBe(false)
    expect((w.get('[data-testid="bucket-name"]').element as HTMLInputElement).value).toBe('My draft')
    const next = fixture(); next.catalog.revision = 8; next.catalog.buckets[0]!.name = 'Other administrator'
    vi.mocked(readProcurementCatalog).mockResolvedValue(next)
    await w.get('[data-testid="catalog-read-latest"]').trigger('click'); await flushPromises()
    expect(w.text()).toContain('Other administrator')
    expect((w.get('[data-testid="bucket-name"]').element as HTMLInputElement).value).toBe('My draft')
    await w.get('[data-testid="catalog-review"]').trigger('click')
    await submitSave(w); await flushPromises()
    expect(vi.mocked(saveProcurementCatalog).mock.calls[1]![0]).toMatchObject({ revision: 8, buckets: [{ name: 'My draft' }] })
  })
  it.each([{ status: 409, reason: 'OTHER_CONFLICT' }, { status: 503 }, { response: { status: 409 }, reason: 'PROCUREMENT_CATALOG_CONFLICT' }])('preserves draft without misclassifying other failures (%o)', async failure => {
    const w = await open(); await w.get('[data-testid="bucket-name"]').setValue('Preserve')
    vi.mocked(saveProcurementCatalog).mockRejectedValueOnce(failure)
    await submitSave(w); await flushPromises()
    expect(w.find('[data-testid="catalog-conflict"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'saveFailed')
    expect((w.get('[data-testid="bucket-name"]').element as HTMLInputElement).value).toBe('Preserve')
  })
  it('uses explicit wire scope, displays conclusions without awarding quality, and clears stale results on input changes', async () => {
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-verbosity"]').setValue('medium')
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[0]![0].requests[0]).toMatchObject({ account_id: 7, public_model: 'public-model', scope: { version: 4, model: 'wire-model', protocol: 'responses_http', stream: false, text_verbosity: 'medium' } })
    expect(w.get('[data-testid="catalog-preview-state"]').text()).toBe(prefix + 'states.classified')
    expect(w.get('[data-testid="catalog-preview-result"]').text()).toContain(prefix + 'notQualified')
    await w.get('[data-testid="procurement-tier"]').setValue('priority')
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    await w.get('[data-testid="procurement-protocol"]').setValue('responses_ws_v2')
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[1]![0].requests[0]!.scope.stream).toBe(true)
    await w.get('[data-testid="procurement-protocol"]').setValue('chat_http')
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[2]![0].requests[0]!.scope).not.toHaveProperty('text_verbosity')
  })
  it('hides late previews and unknown catalog responses instead of treating them as current', async () => {
    const w = await open(); await setupProbe(w)
    let resolve!: (value: ProcurementPreview) => void
    let input!: ProcurementRequestScope[]
    vi.mocked(previewProcurementScopes).mockImplementationOnce(({ requests }) => { input = requests; return new Promise<ProcurementPreview>(done => { resolve = done }) })
    await submitPreview(w)
    await w.get('[data-testid="procurement-tier"]').setValue('priority')
    resolve({ ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: [{ ...input[0]!, state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated' }] })
    await flushPromises(); expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    const future = fixture(); future.catalog.version = 99
    vi.mocked(readProcurementCatalog).mockResolvedValueOnce(future)
    await w.get('[data-testid="catalog-reload"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'readFailed')
    expect(w.findAll('[data-testid="procurement-bucket"]')).toHaveLength(1)
  })
  it('explicitly clears all buckets without editing any account or sale-group fields', async () => {
    const w = await open()
    await w.findAll('button').find(b => b.text() === prefix + 'remove')!.trigger('click')
    await submitSave(w); await flushPromises()
    expect(vi.mocked(saveProcurementCatalog).mock.calls[0]![0]).toEqual({ version: 1, revision: 1, buckets: [] })
  })
})

function componentPriceFixture(mode: string): ProcurementComponentPrice {
  const result: ProcurementComponentPrice = { version: 1, state: 'pass', reason: 'base_components_covered', currency: 'USD', unit: 'per_1m_tokens', basis: 'group_default_base_context', billing_model: 'wire-model', evaluated_at: '2026-11-19T00:00:00Z', valid_until: '2026-11-19T00:00:20Z', components: [
    { code: 'input', state: 'pass', purchase: '0.5', sale: '1', limit: '0.8' }, { code: 'output', state: 'pass', purchase: '2.5', sale: '5', limit: '4' }, { code: 'cache_read', state: 'pass', purchase: '0', sale: '0', limit: '0' }, { code: 'cache_write', state: 'pass', purchase: '0.625', sale: '1.25', limit: '1' }
  ] }
  if (mode === 'fail') { result.components[0]!.purchase = '1'; result.components[0]!.state = result.state = 'fail'; result.reason = 'component_exceeds_limit' }
  if (mode === 'unknown') { result.components[3]!.purchase = null; result.components[3]!.state = result.state = 'unknown'; result.reason = 'components_unconfirmed' }
  if (mode === 'sale-unknown') { result.components[0]!.sale = result.components[0]!.limit = null; result.components[0]!.state = result.state = 'unknown'; result.reason = 'components_unconfirmed' }
  if (mode === 'sale-coverage') { result.state = 'unknown'; result.reason = 'sale_coverage_unconfirmed'; result.valid_until = null; result.components = [] }
  if (mode === 'bad') result.components[0]!.purchase = '99'
  if (mode === 'expired') { result.state = 'unknown'; result.reason = 'price_expired'; result.valid_until = null; result.components = [] }
  return result
}

function withComponentGate(preview: ProcurementPreview): ProcurementPreview {
  const p = preview.results[0]!.product_procurement!, summary = p.evaluated_gates!, cp = p.component_price!
  summary.version = 5
  summary.gates!.push({ key: 'component_price', state: cp.state, reason: `component_price_${cp.state === 'pass' ? 'passed' : cp.state === 'fail' ? 'failed' : 'unavailable'}`, valid_until: cp.state === 'unknown' ? null : cp.valid_until })
  const veto = summary.gates!.find(g => g.state === 'fail') ?? summary.gates!.find(g => g.state !== 'pass')
  summary.state = veto?.state ?? 'pass'; summary.reason = veto?.reason ?? 'all_evaluated_gates_passed'
  summary.required_gates = summary.gates!.length; summary.passed_gates = summary.gates!.filter(g => g.state === 'pass').length
  const deadlines = summary.gates!.flatMap(g => g.valid_until === null ? [] : [Date.parse(g.valid_until)])
  summary.valid_until = deadlines.length ? new Date(Math.min(...deadlines)).toISOString() : null
  return preview
}

function productPreview(requests: ProcurementRequestScope[], state: string): ProcurementPreview {
  const required = state !== 'not_required', resultState = required ? state : 'pass'
  const until = '2026-11-19T00:00:30Z'
  return { ...fixture(), observed_at: '2026-11-19T00:00:00Z', results: requests.map(request => ({ ...request,
    state: 'classified', applicability: 'covered', rate_source: 'manual', effective_rate: '0.025', bucket: fixture().catalog.buckets[0]!, qualification: 'not_evaluated',
    quality_evidence: qualityFixture(required ? state : 'unknown'),
    product_procurement: { version: 1, group_id: 42, policy_revision: 3, price_basis: 'group_default', default_d: .15, threshold: .12, state: 'constraints_passed', price_class: 'admitted',
      price_valid_until: until, answer_quality: { version: 1, required, state }, availability: { version: 1, required: false, state: 'not_required' },
      account_controls: { version: 1, state: 'pass', reason: 'account_controls_passed', evaluated_at: '2026-11-19T00:00:00Z', valid_until: until },
      evaluated_gates: { version: 3, state: resultState, reason: resultState === 'pass' ? 'all_evaluated_gates_passed' : state === 'fail' ? 'answer_quality_failed' : 'answer_quality_unavailable', passed_gates: 2 + Number(state === 'pass'), required_gates: 2 + Number(required), evaluated_at: '2026-11-19T00:00:00Z', valid_until: until }
    }
  })) }
}
function withGateDetails(preview: ProcurementPreview): ProcurementPreview {
  const item = preview.results[0]!, product = item.product_procurement!, summary = product.evaluated_gates!
  summary.version = 4
  summary.gates = [
    { key: 'price', state: product.state === 'constraints_passed' ? 'pass' : 'fail', reason: product.state === 'constraints_passed' ? 'price_constraints_passed' : 'price_constraints_failed', valid_until: product.price_valid_until ?? null },
    { key: 'account_controls', state: product.account_controls!.state, reason: product.account_controls!.state === 'pass' ? 'account_controls_passed' : 'account_controls_failed', valid_until: product.account_controls!.valid_until }
  ]
  for (const [key, gate, evidence] of [
    ['answer_quality', product.answer_quality, item.quality_evidence], ['availability', product.availability, item.availability_evidence]
  ] as const) {
    if (gate?.required) summary.gates.push({ key, state: gate.state, reason: `${key}_${gate.state === 'pass' ? 'passed' : gate.state === 'fail' ? 'failed' : 'unavailable'}`, valid_until: gate.state === 'unknown' ? null : evidence!.valid_until })
  }
  return preview
}
function availabilityFixture(status: string) {
  return { version: 1, status, reason: ({ pass: 'all_rules_passed', fail: 'availability_not_confirmed', unknown: 'availability_scope_unconfirmed', not_configured: 'availability_not_configured' } as Record<string, string>)[status]!,
    evaluated_at: '2026-11-19T00:00:00Z', valid_until: ['pass', 'fail'].includes(status) ? '2026-11-19T00:05:00Z' : null, rule_count: status === 'not_configured' ? 0 : 1, confirmed_rules: status === 'pass' ? 1 : 0 }
}
function qualityFixture(status: string) {
  const valid = status === 'pass' || status === 'fail'
  return { version: 1, status, reason: ({ pass: 'all_rules_passed', fail: 'answer_incorrect', unknown: 'rule_unconfirmed', not_configured: 'quality_not_configured' } as Record<string, string>)[status]!,
    model_identity: 'unknown', evaluated_at: '2026-11-19T00:00:00Z', valid_until: valid ? '2026-11-19T00:05:00Z' : null,
    rule_count: status === 'not_configured' ? 0 : 1, confirmed_rules: status === 'pass' ? 1 : 0, samples: status === 'not_configured' ? 0 : 1, valid_samples: valid ? 1 : 0, other_scope_rules: 0,
    rules: status === 'not_configured' ? [] : [{ plan_id: 12, status, reason: status === 'pass' ? 'all_samples_passed' : status === 'fail' ? 'answer_incorrect' : 'expired', samples: 1, valid_samples: valid ? 1 : 0, valid_until: valid ? '2026-11-19T00:05:00Z' : null }]
  }
}


describe('approved-source candidate evaluation', () => {
  it('requires a selected product and explicitly requests candidate mode without saving anything', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w)
    expect(w.get('[data-testid="procurement-candidate"]').attributes('disabled')).toBeDefined()
    await w.get('[data-testid="procurement-product"]').setValue('42')
    await w.get('[data-testid="procurement-candidate"]').setValue(true)
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = withGateDetails(productPreview(requests, 'not_required'))
      Object.assign(out.results[0]!.product_procurement!, { version: 2, candidate: { in_product: false, source_state: 'pass' } })
      return out
    })
    await submitPreview(w); await flushPromises()
    expect(vi.mocked(previewProcurementScopes).mock.calls[0]![0]).toMatchObject({ product_group_id: 42, evaluate_candidate: true })
    expect(w.get('[data-testid="product-candidate"]').text()).toContain(prefix + 'candidateNotAssociated')
    expect(w.get('[data-testid="product-candidate"]').text()).toContain(prefix + 'candidateSourceStates.pass')
    expect(w.text()).toContain(prefix + 'candidateBoundary')
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(31000)
    expect(w.get('[data-testid="product-candidate"]').text()).toContain(prefix + 'candidateSourceStates.unknown')
    await w.get('[data-testid="procurement-product"]').setValue('')
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect((w.get('[data-testid="procurement-candidate"]').element as HTMLInputElement).checked).toBe(false)
  })
  it.each(['legacy', 'missing', 'bad source', 'bad association', 'mixed current', 'extra metadata'])('rejects %s candidate contracts without retaining a pass', async kind => {
    const w = await open(); await setupProbe(w)
    await w.get('[data-testid="procurement-product"]').setValue('42')
    await w.get('[data-testid="procurement-candidate"]').setValue(true)
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out = withGateDetails(productPreview(requests, 'not_required')), p = out.results[0]!.product_procurement! as unknown as Record<string, unknown>
      p.version = 2; p.candidate = { in_product: false, source_state: 'pass' }
      if (kind === 'legacy') { p.version = 1; delete p.candidate }
      if (kind === 'missing') delete p.candidate
      if (kind === 'bad source') p.candidate = { in_product: false, source_state: 'future' }
      if (kind === 'bad association') p.candidate = { in_product: 'false', source_state: 'pass' }
      if (kind === 'mixed current') p.version = 1
      if (kind === 'extra metadata') p.candidate = { in_product: false, source_state: 'pass', hidden: 'unknown' }
      return out
    })
    await submitPreview(w); await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="procurement-error"]').text()).toContain(prefix + 'previewFailed')
    expect((w.get('[data-testid="procurement-candidate"]').element as HTMLInputElement).checked).toBe(true)
    expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
})


describe('candidate conclusions and recovery', () => {
  it.each(['unknown', 'fail', 'protected', 'bound'])('keeps %s separate from association and complete qualification', async state => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w = await open(); await setupProbe(w); await w.get('[data-testid="procurement-product"]').setValue('42'); await w.get('[data-testid="procurement-candidate"]').setValue(true)
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({ requests }) => {
      const out=withGateDetails(productPreview(requests,'not_required')), p=out.results[0]!.product_procurement!, gates=p.evaluated_gates!
      p.version=2; p.candidate={in_product:state==='bound',source_state:['bound','protected'].includes(state)?'pass':state}
      if(state==='unknown') { p.state='not_evaluated';p.price_valid_until=null;Object.assign(gates.gates![0]!,{state:'unknown',reason:'price_constraints_unavailable',valid_until:null});Object.assign(gates,{state:'unknown',reason:'price_constraints_unavailable',passed_gates:1}) }
      if(state==='fail') { p.state='blocked';p.price_class='rejected_procurement_source';Object.assign(gates.gates![0]!,{state:'fail',reason:'price_constraints_failed'});Object.assign(gates,{state:'fail',reason:'price_constraints_failed',passed_gates:1}) }
      if(state==='protected') { Object.assign(p.account_controls!,{state:'fail',reason:'scheduling_disabled'});Object.assign(gates.gates![1]!,{state:'fail',reason:'account_controls_failed'});Object.assign(gates,{state:'fail',reason:'account_controls_failed',passed_gates:1}) }
      return out
    })
    await submitPreview(w);await flushPromises()
    expect(w.get('[data-testid="product-candidate"]').text()).toContain(prefix+(state==='bound'?'candidateAssociated':'candidateNotAssociated'))
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain(prefix+'evaluatedGatesStates.'+(state==='bound'?'pass':state==='unknown'?'unknown':'fail'))
    expect(w.text()).toContain(prefix+'notQualified');expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
  it('preserves the reviewed candidate on 403 and accepts only a new explicit preview', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w=await open();await setupProbe(w);await w.get('[data-testid="procurement-product"]').setValue('42');await w.get('[data-testid="procurement-candidate"]').setValue(true)
    vi.mocked(previewProcurementScopes).mockRejectedValueOnce({status:403})
    await submitPreview(w);await flushPromises();expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
    expect((w.get('[data-testid="procurement-candidate"]').element as HTMLInputElement).checked).toBe(true)
    vi.mocked(previewProcurementScopes).mockImplementationOnce(async ({requests})=>{const out=withGateDetails(productPreview(requests,'not_required'));Object.assign(out.results[0]!.product_procurement!,{version:2,candidate:{in_product:false,source_state:'pass'}});return out})
    await submitPreview(w);await flushPromises();expect(w.get('[data-testid="product-candidate"]').exists()).toBe(true)
    expect(previewProcurementScopes).toHaveBeenCalledTimes(2);expect(saveProcurementCatalog).not.toHaveBeenCalled()
  })
  it('does not render a candidate reply after returning to current-membership mode', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] });vi.setSystemTime(new Date('2026-11-19T00:00:00Z'))
    const w=await open();await setupProbe(w);await w.get('[data-testid="procurement-product"]').setValue('42');await w.get('[data-testid="procurement-candidate"]').setValue(true)
    let resolve!:(value:ProcurementPreview)=>void
    vi.mocked(previewProcurementScopes).mockImplementationOnce(()=>new Promise(done=>{resolve=done}))
    await submitPreview(w)
    await w.get('[data-testid="procurement-candidate"]').setValue(false)
    const requests=vi.mocked(previewProcurementScopes).mock.calls[0]![0].requests,out=withGateDetails(productPreview(requests,'not_required'))
    Object.assign(out.results[0]!.product_procurement!,{version:2,candidate:{in_product:false,source_state:'pass'}});resolve(out);await flushPromises()
    expect(w.find('[data-testid="catalog-preview-result"]').exists()).toBe(false)
  })
})
