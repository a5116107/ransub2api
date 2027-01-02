import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import Monitoring from '../ProcurementSourceModelMonitoring.vue'
import { readProcurementSourceMonitoring, type ProcurementSourceMapping, type ProcurementSourceMonitoring } from '@/api/admin/procurementSources'
import { sourceMonitoringCommand } from '@/api/admin/procurementSources'
import type { UpstreamBillingApplicabilityEntry } from '@/types'
import { sourceTrafficFixture } from '@/api/admin/__tests__/sourceTraffic.fixture'
import Select from '@/components/common/Select.vue'
import { list as listGroups } from '@/api/admin/groups'
import { upstreamCacheResult } from '@/api/__tests__/upstreamCacheProbe.fixture'
import { modelTraceScheduledFixture } from '@/api/__tests__/modelTrace.fixture'
import { readProcurementManagement, previewProcurementManagement, saveProcurementManagement, type ProcurementManagementPreview } from '@/api/admin/procurementCatalog'
import { validProcurementManagementState, validProcurementManagementPreview } from '@/utils/procurementProductImpact'

vi.mock('vue-i18n', async original => ({ ...(await original<typeof import('vue-i18n')>()), useI18n: () => ({ t: (key: string) => key, te: () => true, locale: ref('en') }) }))
vi.mock('@/api/admin/procurementSources', async original => ({ ...(await original<typeof import('@/api/admin/procurementSources')>()), readProcurementSourceMonitoring: vi.fn() }))
vi.mock('@/api/admin/groups', () => ({ list: vi.fn() }))
vi.mock('@/api/admin/procurementCatalog', async original => ({ ...(await original<typeof import('@/api/admin/procurementCatalog')>()), readProcurementManagement: vi.fn(), previewProcurementManagement: vi.fn(), saveProcurementManagement: vi.fn() }))
const item = (): ProcurementSourceMapping => ({ id: 1, account_id: 9, revision: 2, source_group_revision: 3, site_revision: 4, platform: 'openai', local_group_id: 7 } as ProcurementSourceMapping)
const entry = (): UpstreamBillingApplicabilityEntry => ({ model: 'gpt-fixture', protocol: 'responses_http', service_tier: 'priority', reasoning_effort: 'high', context: 'all', group_rate_applies: false, conclusion: 'excluded' })
function result(): ProcurementSourceMonitoring {
  const at = new Date().toISOString(), until = new Date(Date.now() + 60000).toISOString()
  return { observed_at: at, result: {
    ...sourceMonitoringCommand(item(), entry(), true).requests[0]!, state: 'not_configured', applicability: 'excluded', rate_source: 'unavailable', effective_rate: null, bucket: null, qualification: 'not_evaluated',
    source_observation: { version: 1, id: 1, revision: 2, group_revision: 3, site_revision: 4, state: 'matching', selection: 'supplier_declared', valid_until: until, dispatchable: false },
    quality_evidence: { version: 1, status: 'pass', reason: 'all_rules_passed', model_identity: 'unknown', evaluated_at: at, valid_until: until, rule_count: 1, confirmed_rules: 1, other_scope_rules: 0, samples: 1, valid_samples: 1, rules: [{ plan_id: 1, status: 'pass', reason: 'all_samples_passed', samples: 1, valid_samples: 1, valid_until: until }] },
    availability_evidence: { version: 1, status: 'fail', reason: 'availability_not_confirmed', evaluated_at: at, valid_until: until, rule_count: 1, confirmed_rules: 0 }
  } }
}
const wrappers: ReturnType<typeof mount>[] = []
function view() { const w = mount(Monitoring, { props: { item: item(), entry: entry() } }); wrappers.push(w); return w }
beforeEach(() => { vi.resetAllMocks(); vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(result()) })
afterEach(() => { wrappers.splice(0).forEach(w => w.unmount()); vi.useRealTimers(); vi.restoreAllMocks() })

describe('source model existing-monitoring read', () => {
  it('does not offer a supply write while shared capacity is unavailable', async () => {
    const data = result()
    data.result.product_procurement = { version: 3, group_id: 42, policy_revision: 1, price_basis: 'group_default', default_d: 1, threshold: .9, state: 'constraints_passed', price_class: 'admitted',
      candidate: { in_product: true, source_state: 'pass' }, source_approval: { version: 1, mapping_id: item().id, local_group_id: item().local_group_id, state: 'pass' },
      account_controls: { version: 1, state: 'fail', reason: 'shared_capacity_unavailable', evaluated_at: data.observed_at, valid_until: data.result.source_observation!.valid_until } }
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = mount(Monitoring, { props: { item: item(), entry: entry(), product: { id: 42, name: 'Stable sales', platform: 'openai' }, readOnOpen: true } }); wrappers.push(w)
    await flushPromises()
    expect(w.find('[data-testid="source-product-name"]').exists()).toBe(true)
    expect(w.find('[data-testid="source-scope-authorization"]').exists()).toBe(false)
    expect(readProcurementManagement).not.toHaveBeenCalled()
  })
  it('saves the selected scope with explicit review consent and independently reads it back', async () => {
    const data = result(), at = data.observed_at, until = new Date(Date.parse(at)+30000).toISOString()
    data.result.product_procurement = { version: 3, group_id: 42, policy_revision: 1, price_basis: 'group_default', default_d: 1, threshold: .9, state: 'constraints_passed', price_class: 'admitted',
      candidate: { in_product: true, source_state: 'pass' }, source_approval: { version: 1, mapping_id: item().id, local_group_id: item().local_group_id, state: 'pass' } }
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const original = { version: 1 as const, group_id: 42, revision: 0, mode: 'manual' as const, current_owned: 0, retained_owned: 0, manual_memberships: 1 }
    vi.mocked(readProcurementManagement).mockResolvedValue(original)
    const request = sourceMonitoringCommand(item(),entry(),true,42), selection = { source_mapping: request.source_mapping!, request: request.requests[0]! }
    const product = { ...data.result.product_procurement!, source_observation: data.result.source_observation, source_approval: { version: 1 as const, mapping_id: item().id, local_group_id: item().local_group_id, state: 'pass' as const }, price_valid_until: until,
      account_controls: { version: 1, state: 'pass', reason: 'account_controls_passed', evaluated_at: at, valid_until: until }, answer_quality: { version: 1, required: false, state: 'not_required' }, availability: { version: 1, required: false, state: 'not_required' },
      evaluated_gates: { version: 6, state: 'pass', reason: 'all_evaluated_gates_passed', passed_gates: 4, required_gates: 4, evaluated_at: at, valid_until: until,
        gates: ['price','account_controls','source_registration','source_group'].map(key => ({ key, state: 'pass', reason: key==='price'?'price_constraints_passed':key+'_passed', valid_until: key==='source_registration'?data.result.source_observation!.valid_until:until })) } }
    product.source_observation!.reason = 'source_scope_matching'
    const preview = { version: 2, state: original, observed_at: at, expires_at: until, fingerprint: 'a'.repeat(64), can_confirm: true, memberships: [{ account_id:9, account_name:'Supplier', ownership:null, claimable:true, reasons:[], protections:[] }], scopes:[selection], scope_reviews:[{ ...data.result, product_procurement:product }],
      review: { version:1,mode:'manual',scope:'current_bindings_and_approved_sources_and_saved_rule_targets',inventory_complete:true,rules_examined:0,conflicting_rules:0,protection_rules:0,unknown_rules:0,judge_dependency_rules:0,rules:[],
        source_inventory: { version:1,state:'approved_sources',policy_revision:1,approved_accounts:1,unbound_approved_accounts:0,groups:[{id:7,name:'Sources',state:'active'}],accounts:[{account_id:9,name:'Supplier',platform:'openai',status:'active',schedulable:true,in_product:true,in_approved_sources:true}] },
        writer_review:{version:1,scope:'supply_candidates_and_explicit_writer_targets',inventory_complete:true,accounts_examined:1,membership_conflicts:0,account_protections:0,historical_only:0,unknown:0,writers:[]},budget:{state:'not_enforced',revision:0,minimum_requests_per_day:0,regular_day_capacity:1000,unestimated_sources:0,enforced:false,inventory_complete:true,window_start:'2026-12-06T00:00:00Z',window_end:'2026-12-07T00:00:00Z',reasons:[],warnings:[]} } } as ProcurementManagementPreview
    // The preview uses the same production validator, not a forged can_confirm.
    expect(validProcurementManagementPreview(preview,42,[9])).toBe(true)
    vi.mocked(previewProcurementManagement).mockResolvedValue(preview)
    const w = mount(Monitoring, { props: { item: item(), entry: entry(), product: { id: 42, name: 'Stable sales', platform: 'openai' } } }); wrappers.push(w)
    expect(w.findComponent(Select).exists()).toBe(false)
    expect(readProcurementSourceMonitoring).not.toHaveBeenCalled()
    await w.get('[data-testid="source-monitoring-read"]').trigger('click');await flushPromises()
    expect(readProcurementSourceMonitoring).toHaveBeenCalledWith(item(), entry(), true, expect.any(AbortSignal), 42)
    await w.get('[data-testid="source-scope-preview"]').trigger('click');await flushPromises()
    expect(previewProcurementManagement).toHaveBeenCalledWith(42,[9],expect.any(AbortSignal),[selection])
    expect(w.get('[data-testid="source-scope-confirm"]').attributes('disabled')).toBeDefined()
    const saved = { ...original, version:2 as const,revision:1,mode:'review' as const,current_owned:1,manual_memberships:0,scope_state:'saved' as const,scopes:[selection] }
    expect(validProcurementManagementState(saved,42)).toBe(true)
    let resolveSave: (state: typeof saved) => void = () => {}
    vi.mocked(saveProcurementManagement).mockImplementationOnce(() => new Promise(resolve => { resolveSave = resolve }))
    vi.mocked(readProcurementManagement).mockResolvedValue(saved)
    await w.get('[data-testid="source-scope-consent"]').setValue(true)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
    await w.get('[data-testid="source-scope-confirm"]').trigger('click');await flushPromises()
    expect(w.emitted('scopeChanged')).toEqual([[42, 'saving']])
    expect(w.find('[data-testid="source-scope-saved"]').exists()).toBe(false)
    resolveSave(saved); await flushPromises()
    expect(w.get('[data-testid="source-scope-saved"]').text()).toContain('scopeSaved')
    expect(saveProcurementManagement).toHaveBeenCalledWith(42,expect.objectContaining({version:2,mode:'review',scopes:[selection]}),expect.any(AbortSignal))
    expect(w.emitted('scopeChanged')).toEqual([[42, 'saving'], [42, saved]])
  })
  it('does not turn an unobserved fingerprint into a historical result', async () => {
    const data = result()
    data.result.modeltrace_observation = { version: 1, status: 'not_observed', scope_status: 'unknown' }
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view()
    await w.get('[data-testid="source-monitoring-read"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="source-monitoring-conclusion"]').exists()).toBe(true)
    expect(w.find('[data-testid="source-modeltrace"]').exists()).toBe(false)
  })
  it('shows same-scope v6 separately and withdraws it on refresh failure or selection change', async () => {
    const data = result(), { run, validity, at } = modelTraceScheduledFixture()
    const selected = { ...entry(), service_tier: 'unspecified', reasoning_effort: 'low' }
    data.observed_at = at
    data.result.source_observation!.valid_until = validity.valid_until
    data.result.scope = sourceMonitoringCommand(item(), selected, true).requests[0]!.scope
    run.requested_model = selected.model
    data.result.modeltrace_observation = { version: 1, status: 'historical', scope_status: 'matching', plan_id: 2, result_id: 3, run, validity, started_at: run.observed_at, finished_at: run.finished_at }
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.setProps({ entry: selected })
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-modeltrace"]').get('[data-testid="modeltrace-current-verdict"]').text()).toContain('.states.consistent')
    expect(w.get('[data-testid="modeltrace-non-identity"]').text()).toContain('.nonIdentity')
    vi.mocked(readProcurementSourceMonitoring).mockRejectedValueOnce(new Error('HTTP 503'))
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="source-modeltrace"]').exists()).toBe(false)
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="source-modeltrace"]').exists()).toBe(true)
    const functions = { ...selected, capability: 'client_function' as const }
    await w.setProps({ entry: functions })
    expect(w.find('[data-testid="source-modeltrace"]').exists()).toBe(false)
    data.result.scope = sourceMonitoringCommand(item(), functions, true).requests[0]!.scope
    data.result.modeltrace_observation.scope_status = 'different'
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="modeltrace-current-reason"]').text()).toContain('.scope_different')
    expect(w.find('[data-testid="modeltrace-historical-reason"]').exists()).toBe(false)
    await w.setProps({ entry: { ...selected, reasoning_effort: 'high' } })
    expect(w.find('[data-testid="source-modeltrace"]').exists()).toBe(false)
  })
  it('shows cached synthetic history separately from business hit rate and current source gates', async () => {
    const data = result(), run = upstreamCacheResult(); run.account_id = 9; run.settings.model = entry().model
    Object.assign(data.result, { cache_probe_observation: { version: 1, status: 'historical', scope_status: 'different', plan_id: 2, result_id: 3,
      started_at: run.started_at, finished_at: run.finished_at, run, validity: { version: 1, evaluated_at: data.observed_at, route: { status: 'changed', reason: 'route_changed' } } } })
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValueOnce(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-cache-status"]').text()).toContain('cacheHistorical')
    expect(w.get('[data-testid="source-cache-scope"]').text()).toContain('different')
    expect(w.get('[data-testid="source-cache-details"]').find('[data-testid="upstream-cache-result"]').exists()).toBe(true)
    expect(w.get('[data-testid="upstream-cache-route-validity"]').text()).toContain('route_changed')
    await w.setProps({ entry: { ...entry(), reasoning_effort: 'low' } })
    expect(w.find('[data-testid="source-cache-details"]').exists()).toBe(false)
  })
  it('selects a named product on demand, withdraws stale responses and clears the optional selection', async () => {
    const w = view(), select = w.getComponent(Select)
    expect(listGroups).not.toHaveBeenCalled()
    vi.mocked(listGroups).mockRejectedValueOnce(new Error('list unavailable'))
    select.vm.$emit('open'); await flushPromises()
    expect(w.get('[role="alert"]').text()).toContain('productsFailed')
    vi.mocked(listGroups).mockResolvedValue({ items: [{ id: 42, name: 'OpenAI Stable', platform: 'openai' }, { id: 43, name: 'OpenAI Fast', platform: 'openai' }, { id: 44, name: 'Claude', platform: 'anthropic' }], total: 3 } as Awaited<ReturnType<typeof listGroups>>)
    select.vm.$emit('search', 'Stable'); await flushPromises()
    expect(select.props('options')).toEqual([{ value: null, label: 'upstreamOps.sources.monitoring.noProduct' }, { value: 42, label: 'OpenAI Stable' }, { value: 43, label: 'OpenAI Fast' }])
    expect(listGroups).toHaveBeenLastCalledWith(1, 100, expect.objectContaining({ search: 'Stable' }), expect.objectContaining({ signal: expect.any(AbortSignal) }))
    await select.vm.$emit('update:modelValue', 42); await flushPromises()
    let finish!: (v: ProcurementSourceMonitoring) => void
    vi.mocked(readProcurementSourceMonitoring).mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    await w.get('[data-testid="source-monitoring-read"]').trigger('click')
    const signal = vi.mocked(readProcurementSourceMonitoring).mock.calls[0]![3]!
    expect(readProcurementSourceMonitoring).toHaveBeenLastCalledWith(item(), entry(), true, signal, 42)
    select.vm.$emit('update:modelValue', 43); await flushPromises()
    expect(signal.aborted).toBe(true)
    finish(result()); await flushPromises()
    expect(w.find('[data-testid="source-monitoring-conclusion"]').exists()).toBe(false)
    select.vm.$emit('update:modelValue', null); await flushPromises()
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(readProcurementSourceMonitoring).toHaveBeenLastCalledWith(item(), entry(), true, expect.any(AbortSignal))
    expect(w.find('[data-testid="product-evaluated-gates"]').exists()).toBe(false)
  })

  it('shows the original product gate conclusions and expires them without claiming automatic membership', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    let clock = 0
    vi.spyOn(performance, 'now').mockImplementation(() => clock)
    const data = result(), at = data.observed_at, until = new Date(Date.parse(at) + 30000).toISOString()
    data.result.product_procurement = { version: 3, group_id: 42, policy_revision: 1, price_basis: 'group_default', default_d: 1, threshold: .9, state: 'constraints_passed', price_class: 'admitted',
      candidate: { in_product: false, source_state: 'pass' }, evaluated_gates: { version: 6, state: 'fail', reason: 'source_group_failed', passed_gates: 1, required_gates: 2, evaluated_at: at, valid_until: until,
        gates: [{ key: 'source_registration', state: 'pass', reason: 'source_registration_passed', valid_until: until }, { key: 'source_group', state: 'fail', reason: 'source_group_failed', valid_until: until }] } }
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain('.fail')
    expect(w.get('[data-testid="source-product-name"]').text()).toContain('.notAssociated')
    expect(w.findAll('[data-testid="product-evaluated-gate"]')).toHaveLength(2)
    clock = 31000; await vi.advanceTimersByTimeAsync(1000)
    expect(w.get('[data-testid="product-evaluated-gates-status"]').text()).toContain('.unknown')
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(1)
  })

  it('shows function-scope cache observations without promoting fixed-template tool or text evidence', async () => {
    const functions = { ...entry(), capability: 'client_function' as const }
    const data = result()
    data.result.scope = sourceMonitoringCommand(item(), functions, true).requests[0]!.scope
    data.result.traffic_observation = sourceTrafficFixture(data.observed_at)
    data.result.tool_call_observation = { version: 1, status: 'scope_not_covered' }
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = mount(Monitoring, { props: { item: item(), entry: functions } }); wrappers.push(w)
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(readProcurementSourceMonitoring).toHaveBeenCalledWith(item(), functions, true, expect.any(AbortSignal))
    expect(w.get('[data-testid="source-traffic-cache-rate"]').text()).toBe('50.0%')
    expect(w.get('[data-testid="source-tool-status"]').text()).toContain('toolScopeNotCovered')
    await w.setProps({ entry: entry() })
    expect(w.find('[data-testid="source-traffic-cache-rate"]').exists()).toBe(false)
  })

  it('shows retained gateway cache and zero wait independently from quality and permission', async () => {
    const data = result(); data.result.traffic_observation = sourceTrafficFixture(data.observed_at)
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-traffic-cache-rate"]').text()).toBe('50.0%')
    expect(w.get('[data-testid="source-traffic-first-text"]').text()).toBe('0 ms')
    expect(w.get('[data-testid="source-traffic-success"]').text()).toBe('50.0%')
    expect(w.find('[data-testid="availability-scope-status"]').exists()).toBe(true)
    vi.mocked(readProcurementSourceMonitoring).mockRejectedValueOnce(new Error('read failed'))
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="source-traffic-cache-rate"]').exists()).toBe(false)
  })
  it('expires tool evidence independently and preserves age across details and refresh', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    let clock = 0
    vi.spyOn(performance, 'now').mockImplementation(() => clock)
    const data = result(), at = data.observed_at
    data.result.source_observation!.valid_until = new Date(Date.parse(at) + 600000).toISOString()
    data.result.tool_call_observation = { version: 1, status: 'historical', plan_id: 7, result_id: 8, started_at: at, finished_at: at,
      probe: { version: 1, status: 'pass', reason: 'completed', model: 'gpt-fixture', protocol: 'responses_http', token_budget: 1024, observed_tokens: 24, arguments_verified: true, result_verified: true, valid_for_seconds: 60, rule_version: at,
        scope: { version: 1, template: 'add_numbers_v1', model: 'gpt-fixture', protocol: 'responses_http', reasoning_effort: 'low', stream: true, max_output_tokens: 512 },
        rounds: Array.from({ length: 2 }, () => ({ http_status: 200, latency_ms: 20, input_tokens: 10, output_tokens: 2, cached_tokens: null })) },
      validity: { version: 1, status: 'matching', reason: 'historical_only', evaluated_at: at, freshness: { status: 'within_window', valid_for_seconds: 60, observed_at: at, expires_at: new Date(Date.parse(at) + 60000).toISOString() } } }
    vi.mocked(readProcurementSourceMonitoring).mockImplementation(async () => { clock += 5000; return data })
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-tool-freshness"]').text()).toContain('.within_window')
    expect(w.get('[data-testid="tool-freshness"]').text()).toContain('.within_window')
    clock = 60000; await vi.advanceTimersByTimeAsync(1000)
    expect(w.get('[data-testid="source-tool-freshness"]').text()).toContain('.expired')
    expect(w.get('[data-testid="tool-freshness"]').text()).toContain('.expired')
    await w.get('summary').trigger('click')
    expect(w.get('[data-testid="tool-freshness"]').text()).toContain('.expired')
    expect(w.get('[data-testid="source-tool-verdict"]').text()).toContain('.pass')
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(true)
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(1)
    const refreshed = structuredClone(data)
    refreshed.observed_at = new Date(Date.parse(at) + 65000).toISOString()
    refreshed.result.quality_evidence!.evaluated_at = refreshed.observed_at
    refreshed.result.availability_evidence!.evaluated_at = refreshed.observed_at
    refreshed.result.tool_call_observation!.validity!.evaluated_at = refreshed.observed_at
    refreshed.result.tool_call_observation!.validity!.freshness!.status = 'expired'
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(refreshed)
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-tool-freshness"]').text()).toContain('.expired')
    expect(w.get('[data-testid="tool-freshness"]').text()).toContain('.expired')
  })
  it('links a separate historical tool sample without treating it as current quality or admission', async () => {
    const data = result(), at = new Date(Date.parse(data.observed_at) - 1000).toISOString()
    Object.assign(data.result, { tool_call_observation: { version: 1, status: 'historical', plan_id: 7, result_id: 8, started_at: at, finished_at: at,
      probe: { version: 1, status: 'pass', reason: 'completed', model: 'gpt-fixture', protocol: 'responses_http', token_budget: 1024, observed_tokens: 24, arguments_verified: true, result_verified: true,
        scope: { version: 1, template: 'add_numbers_v1', model: 'gpt-fixture', protocol: 'responses_http', reasoning_effort: 'low', stream: true, max_output_tokens: 512 },
        rounds: Array.from({ length: 2 }, () => ({ http_status: 200, latency_ms: 20, input_tokens: 10, output_tokens: 2, cached_tokens: null })) },
      validity: { version: 1, status: 'matching', reason: 'historical_only', evaluated_at: data.observed_at } } })
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-tool-status"]').text()).toContain('.toolHistorical')
    expect(w.get('[data-testid="source-tool-verdict"]').text()).toContain('.toolStates.pass')
    expect(w.get('[data-testid="source-tool-route"]').text()).toContain('historical_only')
    expect((w.get('[data-testid="source-tool-details"]').element as HTMLDetailsElement).open).toBe(false)
    expect(w.get('[data-testid="tool-verdict"]').text()).toMatch(/\.pass$/)
    expect(w.get('[data-testid="tool-route"]').text()).toContain('historical_only')
    expect(w.get('[data-testid="availability-scope-status"]').text()).toContain('fail')
    await w.get('select').setValue('non_stream')
    expect(w.find('[data-testid="source-tool-status"]').exists()).toBe(false)
  })
  it.each(['not_observed', 'scope_not_covered'])('shows a neutral tool conclusion with no borrowed sample: %s', async status => {
    const data = result(); Object.assign(data.result, { tool_call_observation: { version: 1, status } })
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-tool-status"]').text()).toContain(status === 'not_observed' ? '.toolNotObserved' : '.toolScopeNotCovered')
    expect(w.find('[data-testid="tool-call-result"]').exists()).toBe(false)
  })
  it('retains old-server quality and availability without inventing tool monitoring', async () => {
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="source-tool-status"]').exists()).toBe(false)
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain('pass')
  })
  it('shows the specific failure reason and asks the original inventory to refresh', async () => {
    const data = result()
    Object.assign(data.result.source_observation!, { state: 'scope_unconfirmed', reason: 'model_scope_not_declared', valid_until: null })
    delete data.result.quality_evidence; delete data.result.availability_evidence
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-monitoring-conclusion"]').text()).toContain('.reasons.model_scope_not_declared')
    await w.get('[data-testid="source-monitoring-refresh"]').trigger('click')
    expect(w.emitted('refresh')).toHaveLength(1)
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(1)
  })
  it('offers the same refresh recovery for a removed registration (409)', async () => {
    vi.mocked(readProcurementSourceMonitoring).mockRejectedValue({ response: { status: 409 } })
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[role="alert"]').text()).toContain('.changed')
    await w.get('[data-testid="source-monitoring-refresh"]').trigger('click')
    expect(w.emitted('refresh')).toHaveLength(1)
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
  })
  it.each([409, 403])('uses the actual API client normalized status instead of assuming Axios shape: %s', async status => {
    vi.mocked(readProcurementSourceMonitoring).mockRejectedValue({ status, reason: 'fixture' })
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[role="alert"]').text()).toContain(status === 409 ? '.changed' : '.forbidden')
    expect(w.find('[data-testid="source-monitoring-refresh"]').exists()).toBe(status === 409)
  })
  it('does not start probes or eager reads; scopes the read to explicit stream mode', async () => {
    const w = view()
    expect(readProcurementSourceMonitoring).not.toHaveBeenCalled()
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(readProcurementSourceMonitoring).toHaveBeenCalledWith(item(), entry(), true, expect.any(AbortSignal))
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain('qualityStates.pass')
    expect(w.get('[data-testid="availability-scope-status"]').text()).toContain('availabilityStates.fail')
    expect(w.text()).toContain('modelIdentityUnknown')
    expect((w.get('[data-testid="quality-evidence-details"]').element as HTMLDetailsElement).open).toBe(false)
    expect((w.get('[data-testid="availability-evidence-details"]').element as HTMLDetailsElement).open).toBe(false)
    await w.get('select').setValue('non_stream')
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(readProcurementSourceMonitoring).toHaveBeenLastCalledWith(item(), entry(), false, expect.any(AbortSignal))
  })
  it('aborts and ignores a late response after changing scope or source revision', async () => {
    let resolve!: (v: ProcurementSourceMonitoring) => void
    vi.mocked(readProcurementSourceMonitoring).mockImplementationOnce(() => new Promise(r => { resolve = r }))
    const w = view()
    await w.get('[data-testid="source-monitoring-read"]').trigger('click')
    const signal = vi.mocked(readProcurementSourceMonitoring).mock.calls[0]![3]!
    await w.get('select').setValue('non_stream')
    expect(signal.aborted).toBe(true)
    resolve(result()); await flushPromises()
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    await w.setProps({ item: { ...item(), revision: 3 } })
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
    await w.setProps({ entry: { ...entry(), model: 'other-model' } })
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(2)
  })
  it.each(['mapping_changed', 'source_unavailable', 'scope_unconfirmed'] as const)('shows the source conclusion without borrowing native passes: %s', async state => {
    const data = result(); data.result.source_observation!.state = state
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-monitoring-conclusion"]').text()).toContain(state)
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
  })
  it('withdraws the source result at expiry without starting another read', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-28T01:00:00Z'))
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(result())
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(true)
    await vi.advanceTimersByTimeAsync(61000)
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-monitoring-conclusion"]').text()).toContain('expired')
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(1)
  })
  it('expires monitoring even when the browser wall clock moves backwards', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-28T01:00:00Z'))
    let elapsed = 0
    vi.spyOn(performance, 'now').mockImplementation(() => elapsed)
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(result())
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(true)
    vi.setSystemTime(new Date('2026-11-27T01:00:00Z')); elapsed = 61000
    await vi.advanceTimersByTimeAsync(1000)
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-monitoring-conclusion"]').text()).toContain('expired')
  })
  it('does not expire fresh server evidence just because the browser clock is ahead', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] }); vi.setSystemTime(new Date('2026-11-28T01:00:00Z'))
    const data = result()
    vi.setSystemTime(new Date('2026-11-29T01:00:00Z'))
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain('pass')
    expect(w.get('[data-testid="availability-scope-status"]').text()).toContain('fail')
  })
  it('expires a shorter quality window independently of the source and availability', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-28T01:00:00Z'))
    const data = result(), until = new Date(Date.now() + 30000).toISOString()
    data.result.quality_evidence!.valid_until = until
    data.result.quality_evidence!.rules[0]!.valid_until = until
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    await vi.advanceTimersByTimeAsync(31000)
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain('unknown')
    expect(w.get('[data-testid="quality-scope-rules"]').text()).toContain('expired')
    expect(w.get('[data-testid="availability-scope-status"]').text()).toContain('fail')
    expect(w.get('[data-testid="source-monitoring-conclusion"]').text()).not.toContain('expired')
  })
  it('does not grant fresh lifetime to evidence that expires while its response is in flight', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    vi.setSystemTime(new Date('2026-11-28T01:00:00Z'))
    const data = result()
    let finish!: (data: ProcurementSourceMonitoring) => void
    vi.mocked(readProcurementSourceMonitoring).mockImplementation(() => new Promise(resolve => { finish = resolve }))
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click')
    await vi.advanceTimersByTimeAsync(61000)
    finish(data); await flushPromises()
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-monitoring-conclusion"]').text()).toContain('expired')
  })
  it('keeps unconfigured checks distinct from passed checks', async () => {
    const data = result()
    Object.assign(data.result.quality_evidence!, { status: 'not_configured', reason: 'quality_not_configured', rule_count: 0, confirmed_rules: 0, samples: 0, valid_samples: 0, valid_until: null, rules: [] })
    Object.assign(data.result.availability_evidence!, { status: 'not_configured', reason: 'availability_not_configured', rule_count: 0, confirmed_rules: 0, valid_until: null })
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="quality-scope-status"]').text()).toContain('not_configured')
    expect(w.get('[data-testid="availability-scope-status"]').text()).toContain('not_configured')
  })
  it('clears an old pass during refresh, supports failure/recovery and cancels on unmount', async () => {
    const w = view(); await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    vi.mocked(readProcurementSourceMonitoring).mockRejectedValueOnce(new Error('fixture failed'))
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(false)
    expect(w.get('[role="alert"]').text()).toContain('failed')
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="quality-scope-status"]').exists()).toBe(true)
    vi.mocked(readProcurementSourceMonitoring).mockImplementationOnce(() => new Promise(() => {}))
    await w.get('[data-testid="source-monitoring-read"]').trigger('click')
    const signal = vi.mocked(readProcurementSourceMonitoring).mock.calls.at(-1)![3]!
    w.unmount(); expect(signal.aborted).toBe(true)
  })
})


describe('model performance', () => {
  it('uses separate series, reads only on demand and withdraws a previous trend after failure or expiry', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const data = result(), at = data.observed_at
    data.result.traffic_observation = sourceTrafficFixture(at)
    data.result.performance_observation = { version: 1, status: 'ready', window_from: at, window_until: at, unscoped: 2, points: [
      { kind: 'candy', state: 'pass', started_at: at }, { kind: 'candy', state: 'mismatch', started_at: at },
      { kind: 'pelican', state: 'error', started_at: at }, { kind: 'modeltrace', state: 'unknown', started_at: at }
    ] }
    const partial = structuredClone(data)
    Object.assign(partial.result.performance_observation!, { status: 'query_failed', points: [], unscoped: 0 })
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValueOnce(data).mockResolvedValueOnce(partial).mockResolvedValueOnce(data)
    const w = view()
    expect(readProcurementSourceMonitoring).not.toHaveBeenCalled()
    const readButton = w.get('[data-testid="source-monitoring-read"]')
    await readButton.trigger('click'); await flushPromises()
    expect(w.get('[data-testid="performance-candy"] summary').text()).toContain('performanceResults.candy.mismatch')
    expect(w.findAll('[data-testid="performance-candy"] li')).toHaveLength(2)
    expect(w.get('[data-testid="performance-pelican"] summary').text()).toContain('performanceStates.error')
    expect(w.get('[data-testid="performance-modeltrace"] summary').text()).toContain('performanceStates.unknown')
    expect(w.get('[data-testid="source-traffic-cache-hit"]').text()).toBe('100.0%')
    expect(w.get('[data-testid="source-traffic-speed"]').text()).toBe('—')
    await readButton.trigger('click'); await flushPromises()
    expect(w.find('[data-testid="performance-candy"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-model-performance"]').text()).toContain('query_failed')
    expect(w.get('[data-testid="source-traffic-cache-rate"]').text()).toBe('50.0%')
    await readButton.trigger('click'); await flushPromises()
    expect(w.find('[data-testid="performance-candy"]').exists()).toBe(true)
    await vi.advanceTimersByTimeAsync(61000)
    expect(w.find('[data-testid="source-model-performance"]').exists()).toBe(false)
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(3)
  })
  it('opens only the chosen schedule with the exact account/model and drops its draft on switching', async () => {
    const data = result()
    data.result.performance_observation = { version: 1, status: 'ready', window_from: data.observed_at, window_until: data.observed_at, unscoped: 0, points: [] }
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue(data)
    const w = mount(Monitoring, { props: { item: item(), entry: entry() }, global: { stubs: { ScheduledTestsPanel: { name: 'ScheduledTestsPanel', props: ['accountId', 'defaultModel', 'targeted', 'pelicanConfig'], template: '<div />' } } } })
    wrappers.push(w)
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    for (const kind of ['candy', 'pelican', 'modeltrace']) {
      await w.get(`[data-testid="plan-${kind}"]`).trigger('click'); await flushPromises()
      expect(w.findAllComponents({ name: 'ScheduledTestsPanel' })).toHaveLength(1)
      expect(w.getComponent({ name: 'ScheduledTestsPanel' }).props()).toMatchObject({ accountId: 9, defaultModel: 'gpt-fixture', targeted: '', pelicanConfig: { question_kind: kind, parallel_count: 1, reasoning_effort: 'high', test_channel: 'account' } })
    }
    await w.setProps({ entry: { ...entry(), model: 'sibling' } })
    expect(w.findComponent({ name: 'ScheduledTestsPanel' }).exists()).toBe(false)
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(1)
  })
})
