import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'
import type { ModelTraceResult } from '@/api/admin/modelTrace'
import ModelTracePanel from '../ModelTracePanel.vue'

const { runModelTrace } = vi.hoisted(() => ({ runModelTrace: vi.fn() }))
vi.mock('@/api/admin/modelTrace', () => ({ runModelTrace }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const record: ModelTraceResult = {
  requested_model: 'public-model', reasoning_effort: '', status: 'partial', disagreement: false,
  created_at: '2026-10-18T12:00:00Z',
  bank: { source_commit: 'fixture', sha256: 'fixture', algorithm: 'fixture', built_at: '', models: ['gpt-6-astra'] },
  samples: [{ challenge: { id: 'sample1', expected_count: 300, prompt: 'mock question' }, text: 'mock numbers',
    environment: { protocol: 'responses', system_prompt: 'none', oauth: false }, parsed_numbers: 200, minimum_numbers: 165,
    accepted: true, mapped_model: 'gpt-6-astra', started_at: '2026-10-18T12:00:00Z', latency_ms: 1000 }],
  analysis: { prediction: 'gpt-6-astra', probability: 0.9, used_outputs: 1,
    candidates: [{ model: 'gpt-6-astra', family: 'gpt', probability: 0.9 }], families: [{ model: '', family: 'gpt', probability: 1 }] }
}

function mountPanel(account = {}) {
  return mount(ModelTracePanel, { props: {
    account: { id: 42, platform: 'openai', type: 'apikey', ...account } as Account,
    modelId: 'public-model', modelOptions: [], reasoningLevels: ['low', 'medium', 'high']
  }, global: { stubs: { TestModelSelect: true, Select: true } } })
}

function v6Record(): ModelTraceResult {
  return { ...record, status: 'complete', bank: { ...record.bank, algorithm: 'modeltrace-absolute-dominance-v6', models: ['gpt-6-astra', 'other-model'] },
    analysis: { algorithm: 'modeltrace-absolute-dominance-v6', decision: 'accept', prediction: 'gpt-6-astra', top_candidate: 'gpt-6-astra', probability: 0.8, used_outputs: 3,
      unknown_probability: 0.1, runner_up_candidate: 'other-model', runner_up_probability: 0.1, rival_dominance_ratio: 8, unknown_dominance_ratio: 8,
      thresholds: { tau_abs: 0.46, dom_rival: 1.65, dom_u: 1.4 }, candidates: [{ model: 'gpt-6-astra', family: 'gpt', probability: 0.8 }, { model: 'other-model', family: 'gpt', probability: 0.1 }],
      families: [{ model: '', family: 'gpt', probability: 0.9 }] },
    assessment: { version: 1, state: 'unconfirmed', reason: 'fingerprint_reference_only', library_coverage: 'covered', candidate_alignment: 'matching',
      route_continuity: 'configuration_consistent', identity: 'unknown', dispatchable: false, mapped_model: 'gpt-6-astra' } }
}

beforeEach(() => { localStorage.clear(); runModelTrace.mockReset() })

describe('ModelTrace v6 selective attribution', () => {
  it('shows joint known and unknown evidence without certifying identity, and restores unchanged history', async () => {
    const value = v6Record(); runModelTrace.mockResolvedValue(value)
    const w = mountPanel(); await w.get('[data-testid="modeltrace-start"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="modeltrace-selective-decision"]').text()).toBe('modelTrace.selective.accept')
    expect(w.get('[data-testid="modeltrace-unknown-probability"]').text()).toContain('10.0%')
    expect(w.get('[data-testid="modeltrace-alignment"]').text()).toContain('modelTrace.assessment.alignment.matching')
    expect(w.find('[data-testid="modeltrace-legacy-algorithm"]').exists()).toBe(false)
    w.unmount()
    const restored = mountPanel(); await restored.get('[data-testid="modeltrace-history-record"]').trigger('click')
    expect(restored.get('[data-testid="modeltrace-unknown-probability"]').text()).toContain('10.0%')
    expect(runModelTrace).toHaveBeenCalledTimes(1); restored.unmount()
  })
  it.each(['outside_library_or_incompatible', 'insufficient_margin_over_rival', 'below_absolute_probability_floor'])('shows %s as abstention, not mismatch or success', async reason => {
    const value = v6Record(); Object.assign(value.analysis!, { decision: 'reject', prediction: '', reject_reason: reason })
    Object.assign(value.assessment!, { reason, candidate_alignment: 'not_comparable' })
    runModelTrace.mockResolvedValue(value)
    const w = mountPanel(); await w.get('[data-testid="modeltrace-start"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="modeltrace-selective-decision"]').text()).toBe('modelTrace.selective.reject')
    expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.' + reason)
    expect(w.find('[data-testid="modeltrace-selective-reason"]').exists()).toBe(false)
    expect(w.get('[data-testid="modeltrace-history-record"]').text()).toContain('modelTrace.selective.noAttribution')
    expect(w.get('[data-testid="modeltrace-top-candidate"]').text()).toContain('modelTrace.selective.nearest')
    expect(w.find('[data-testid="modeltrace-alignment"]').exists()).toBe(false)
    expect(w.text()).not.toContain('modelTrace.selective.accept'); w.unmount()
  })
  it.each([
    { unknown_probability: undefined }, { unknown_probability: -1 }, { probability: Number.NaN }, { probability: 0.2 },
    { runner_up_probability: Number.POSITIVE_INFINITY }, { top_candidate: 'unlisted' }, { runner_up_candidate: '' },
    { prediction: '' }, { decision: 'future' }, { thresholds: undefined }, { reject_reason: 'constructor' },
    { candidates: [null, null] }, { candidates: [] }, { families: undefined }, { families: [null] }
  ])('keeps incomplete v6 data neutral without applying old scoring %#', async mutation => {
    const value = v6Record(); Object.assign(value.analysis!, mutation); runModelTrace.mockResolvedValue(value)
    const w = mountPanel(); await w.get('[data-testid="modeltrace-start"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.invalid')
    expect(w.find('[data-testid="modeltrace-selective-decision"]').exists()).toBe(false)
    expect(w.find('[data-testid="modeltrace-alignment"]').exists()).toBe(false)
    expect(w.find('[data-testid="modeltrace-legacy-algorithm"]').exists()).toBe(false); w.unmount()
  })
  it('retains the old algorithm label and original stored score instead of reclassifying history', async () => {
    localStorage.setItem('sub2api-modeltrace-test:42', JSON.stringify([record]))
    const w = mountPanel(); await w.get('[data-testid="modeltrace-history-record"]').trigger('click')
    expect(w.get('[data-testid="modeltrace-legacy-algorithm"]').text()).toBe('modelTrace.selective.legacy')
    expect(w.find('[data-testid="modeltrace-selective-decision"]').exists()).toBe(false)
    expect(w.text()).toContain('90.0%'); expect(runModelTrace).not.toHaveBeenCalled(); w.unmount()
  })
})

describe('ModelTracePanel', () => {
  it.each([
    ['request_limit', 'global_minute'], ['recovery_reserve', 'global_day'],
    ['token_limit', 'global_minute'], ['token_limit', 'global_day'],
    ['token_limit', 'site_minute'], ['token_limit', 'key_minute'],
    ['request_limit', 'site_minute'], ['request_limit', 'key_minute'],
    ['concurrency_limit', 'global'], ['concurrency_limit', 'site'], ['concurrency_limit', 'key'],
    ['budget_unavailable', 'system']
  ])('labels the backend budget reason %s and scope %s', async (reason, scope) => {
    runModelTrace.mockResolvedValue({ ...record, budget_deferral: { reason, scope, retry_at: '2026-11-18T00:00:00Z' } })
    const wrapper = mountPanel()
    await wrapper.get('[data-testid="modeltrace-start"]').trigger('click')
    await flushPromises()
    const notice = wrapper.get('[data-testid="modeltrace-budget-deferral"]')
    expect(notice.text()).toContain(`admin.settings.upstreamBillingProbe.budget.${reason}`)
    expect(notice.text()).toContain(`modelTrace.budgetScopes.${scope}`)
    expect(notice.text()).not.toContain('modelTrace.budgetReasonUnknown')
    wrapper.unmount()
  })

  it('explains a budget pause independently of preliminary attribution and restores it from history', async () => {
    const deferredRecord = { ...record, budget_deferral: { reason: 'request_limit', scope: 'global_day', retry_at: '2026-11-18T00:00:00Z' } }
    runModelTrace.mockResolvedValue(deferredRecord)
    const wrapper = mountPanel()
    await wrapper.get('[data-testid="modeltrace-start"]').trigger('click')
    await flushPromises()
    const notice = wrapper.get('[data-testid="modeltrace-budget-deferral"]')
    expect(notice.attributes('role')).toBe('status')
    expect(notice.text()).toContain('modelTrace.budgetPaused')
    expect(notice.text()).toContain('admin.settings.upstreamBillingProbe.budget.request_limit')
    expect(notice.text()).toContain('modelTrace.budgetScopes.global_day')
    expect(notice.get('time').attributes('datetime')).toBe(deferredRecord.budget_deferral.retry_at)
    expect(wrapper.get('[data-testid="modeltrace-result"]').text()).toContain('modelTrace.status.partial')
    expect(wrapper.text()).toContain('modelTrace.partialHint')
    expect(wrapper.text()).not.toContain('modelTrace.errors.generation_failed')
    wrapper.unmount()
    const restored = mountPanel()
    await restored.get('[data-testid="modeltrace-history-record"]').trigger('click')
    expect(restored.get('[data-testid="modeltrace-budget-deferral"]').text()).toContain('modelTrace.budgetPaused')
    expect(runModelTrace).toHaveBeenCalledTimes(1)
    restored.unmount()
  })

  it.each(['constructor', '__proto__', 'future_reason'])('uses neutral labels for an unrecognized budget reason or scope: %s', async value => {
    runModelTrace.mockResolvedValue({ ...record, budget_deferral: { reason: value, scope: value, retry_at: 'invalid' } })
    const wrapper = mountPanel()
    await wrapper.get('[data-testid="modeltrace-start"]').trigger('click')
    await flushPromises()
    const notice = wrapper.get('[data-testid="modeltrace-budget-deferral"]')
    expect(notice.text()).toContain('modelTrace.budgetReasonUnknown')
    expect(notice.text()).toContain('modelTrace.budgetScopes.unknown')
    expect(notice.text()).toContain('modelTrace.retryUnknown')
    expect(notice.find('time').exists()).toBe(false)
    expect(notice.text()).not.toContain(value)
    wrapper.unmount()
  })

  it('displays partial attribution and restores browser history without making a model request', async () => {
    runModelTrace.mockResolvedValue(record)
    const wrapper = mountPanel()
    await wrapper.get('[data-testid="modeltrace-start"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="modeltrace-result"]').text()).toContain('modelTrace.status.partial')
    expect(wrapper.text()).toContain('modelTrace.partialHint')
    expect(wrapper.text()).toContain('gpt-6-astra')
    expect(wrapper.find('[data-testid="modeltrace-budget-deferral"]').exists()).toBe(false)
    expect(JSON.parse(localStorage.getItem('sub2api-modeltrace-test:42')!)).toEqual([record])
    wrapper.unmount()
    const restored = mountPanel()
    expect(restored.text()).toContain('modelTrace.history')
    expect(runModelTrace).toHaveBeenCalledTimes(1)
    restored.unmount()
  })

  it('aborts on stop and never saves a late completed result', async () => {
    let finish!: (record: ModelTraceResult) => void
    runModelTrace.mockImplementation(() => new Promise(resolve => { finish = resolve }))
    const wrapper = mountPanel()
    await wrapper.get('[data-testid="modeltrace-start"]').trigger('click')
    const signal = runModelTrace.mock.calls[0]![3] as AbortSignal
    await wrapper.get('[data-testid="modeltrace-cancel"]').trigger('click')
    expect(signal.aborted).toBe(true)
    finish(record)
    await flushPromises()
    expect(localStorage.getItem('sub2api-modeltrace-test:42')).toBeNull()
    expect(wrapper.find('[data-testid="modeltrace-result"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('aborts when the panel closes', async () => {
    runModelTrace.mockImplementation(() => new Promise(() => undefined))
    const wrapper = mountPanel()
    await wrapper.get('[data-testid="modeltrace-start"]').trigger('click')
    const signal = runModelTrace.mock.calls[0]![3] as AbortSignal
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
  })

  it('warns about retained Claude OAuth prompts and disables unsupported platforms', () => {
    const claude = mountPanel({ platform: 'anthropic', type: 'oauth' })
    expect(claude.find('[data-testid="modeltrace-system-warning"]').exists()).toBe(true)
    claude.unmount()
    const unsupported = mountPanel({ platform: 'gemini', type: 'oauth' })
    expect((unsupported.get('[data-testid="modeltrace-start"]').element as HTMLButtonElement).disabled).toBe(true)
    unsupported.unmount()
  })

  it('allows a native Gemini key diagnostic while retaining the non-identity explanation', async () => {
    const wrapper = mountPanel({ platform: 'gemini', type: 'apikey' })
    expect((wrapper.get('[data-testid="modeltrace-start"]').element as HTMLButtonElement).disabled).toBe(false)
    expect(wrapper.text()).toContain('modelTrace.limitation')
    await wrapper.get('[data-testid="modeltrace-start"]').trigger('click')
    expect(runModelTrace).toHaveBeenCalled()
    wrapper.unmount()
  })
})


describe('ModelTrace evidence conclusions', () => {
  const assessment = { version: 1 as const, state: 'unconfirmed' as const, reason: 'closed_set_only', library_coverage: 'covered' as const,
    candidate_alignment: 'matching' as const, route_continuity: 'configuration_consistent' as const, identity: 'unknown' as const,
    dispatchable: false as const, mapped_model: 'gpt-6-astra' }
  function completed(): ModelTraceResult {
    return { ...record, bank: { ...record.bank, models: [...record.bank.models] }, status: 'complete', analysis: { ...record.analysis!, used_outputs: 3 }, assessment: { ...assessment } }
  }
  it('keeps old browser history explicitly unreviewed', async () => {
    localStorage.setItem('sub2api-modeltrace-test:42', JSON.stringify([record]))
    const w = mountPanel(); await w.get('[data-testid="modeltrace-history-record"]').trigger('click')
    expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.historical')
    expect(w.find('[data-testid="modeltrace-evidence-scope"]').exists()).toBe(false)
    w.unmount()
  })
  it.each(['matching', 'different'] as const)('shows the %s diagnostic separately from identity qualification', async alignment => {
    const value = completed(); value.assessment!.candidate_alignment = alignment
    if (alignment === 'different') value.analysis!.prediction = 'other-model'
    runModelTrace.mockResolvedValue(value)
    const w = mountPanel(); await w.get('[data-testid="modeltrace-start"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.closed_set_only')
    expect(w.get('[data-testid="modeltrace-alignment"]').text()).toBe('modelTrace.assessment.alignment.' + alignment)
    expect(w.get('[data-testid="modeltrace-evidence-scope"]').text()).toContain('modelTrace.assessment.routes.configuration_consistent')
    w.unmount()
    const history = mountPanel(); await history.get('[data-testid="modeltrace-history-record"]').trigger('click')
    expect(history.get('[data-testid="modeltrace-alignment"]').text()).toBe('modelTrace.assessment.alignment.' + alignment)
    history.unmount()
  })
  it('shows a changed route without a merged attribution', async () => {
    const value = completed(); value.status = 'insufficient'; delete value.analysis
    Object.assign(value.assessment!, { reason: 'route_changed', route_continuity: 'changed', candidate_alignment: 'not_comparable' })
    runModelTrace.mockResolvedValue(value)
    const w = mountPanel(); await w.get('[data-testid="modeltrace-start"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.route_changed')
    expect(w.find('[data-testid="modeltrace-alignment"]').exists()).toBe(false)
    expect(w.text()).not.toContain('modelTrace.prediction')
    w.unmount()
  })
  it('keeps uncovered mapped models unknown instead of equating nearest candidates to identity', async () => {
    const value = completed(); Object.assign(value.assessment!, { mapped_model: 'new-model', library_coverage: 'not_covered', candidate_alignment: 'not_comparable', reason: 'model_not_in_bank' })
    runModelTrace.mockResolvedValue(value)
    const w = mountPanel(); await w.get('[data-testid="modeltrace-start"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.model_not_in_bank')
    expect(w.find('[data-testid="modeltrace-alignment"]').exists()).toBe(false)
    w.unmount()
  })
  it('does not give a Gemini route the coverage of a reviewed foreign-model label', async () => {
    const value = completed()
    Object.assign(value.assessment!, { library_coverage: 'not_covered', candidate_alignment: 'not_comparable', reason: 'model_not_in_bank' })
    runModelTrace.mockResolvedValue(value)
    const w = mountPanel({ platform: 'gemini', type: 'apikey' })
    await w.get('[data-testid="modeltrace-start"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.model_not_in_bank')
    expect(w.find('[data-testid="modeltrace-alignment"]').exists()).toBe(false)
    w.unmount()
  })
  it.each([
    { state: 'verified' }, { identity: 'verified' }, { dispatchable: true }, { reason: 'constructor' }, { version: 2 },
    { route_continuity: 'changed' }, { library_coverage: 'not_covered' }, { candidate_alignment: 'different' },
    { mapped_model: '' }, { mapped_model: 'not-in-bank' }
  ])('does not promote malformed or permission-looking assessment %#', mutation => {
    const value = completed(); Object.assign(value.assessment!, mutation)
    localStorage.setItem('sub2api-modeltrace-test:42', JSON.stringify([value]))
    const w = mountPanel(); w.get('[data-testid="modeltrace-history-record"]').trigger('click')
    return flushPromises().then(() => {
      expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.invalid')
      expect(w.find('[data-testid="modeltrace-alignment"]').exists()).toBe(false)
      w.unmount()
    })
  })
  it.each([undefined, null, 'gpt-6-astra', {}])('keeps a malformed reference model list neutral without breaking history %#', async models => {
    const value = completed()
    Object.assign(value.bank, { models })
    localStorage.setItem('sub2api-modeltrace-test:42', JSON.stringify([value]))
    const w = mountPanel()
    await w.get('[data-testid="modeltrace-history-record"]').trigger('click')
    expect(w.get('[data-testid="modeltrace-assessment"]').text()).toBe('modelTrace.assessment.reasons.invalid')
    expect(w.find('[data-testid="modeltrace-alignment"]').exists()).toBe(false)
    w.unmount()
  })
})
