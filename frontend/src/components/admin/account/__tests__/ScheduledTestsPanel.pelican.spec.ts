import { createPinia, setActivePinia } from 'pinia'
import { beforeEach as setupPiniaBeforeEach } from 'vitest'
setupPiniaBeforeEach(() => setActivePinia(createPinia()))
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ScheduledTestsPanel from '../ScheduledTestsPanel.vue'
import MonitoringProbePlanBudget from '../MonitoringProbePlanBudget.vue'
import { scheduledTestsAPI } from '@/api/admin/scheduledTests'
import { upstreamCacheResult } from '@/api/__tests__/upstreamCacheProbe.fixture'
import { modelTraceScheduledFixture } from '@/api/__tests__/modelTrace.fixture'
vi.mock('vue-i18n', async () => ({ ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'), useI18n: () => ({ t: (key: string) => key, te: () => true }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/api/admin/scheduledTests', () => {
  const api = { listByAccount: vi.fn(), listResults: vi.fn(), getResult: vi.fn(), create: vi.fn(), update: vi.fn(), delete: vi.fn() }
  return { default: api, scheduledTestsAPI: api }
})
const config = { prompt: 'draw a pelican', reasoning_effort: 'medium', parallel_count: 2 }
const plan = { id: 4, account_id: 42, model_id: 'gpt-6-astra', cron_expression: '*/30 * * * *', enabled: true, max_results: 100, auto_recover: true, pelican_config: config }
function mountPanel(pelican = true) {
  return mount(ScheduledTestsPanel, { props: { show: true, embedded: pelican, accountId: 42, accountType: 'apikey', accountPlatform: 'openai', modelOptions: [], defaultModel: 'gpt-6-astra', ...(pelican ? { pelicanConfig: config } : {}) }, global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, ConfirmDialog: true, Select: true, Input: true, Toggle: true, Icon: true, HelpTooltip: true, PelicanTestFields: true } } })
}
describe('shared scheduled test plans for Pelican', () => {
  it.each(['candy', 'modeltrace'].flatMap(kind => ['route_deferred', 'configuration_invalid'].map(reason => [kind, reason])))('explains a %s speed %s without marking the upstream as failed', async (kind, reason) => {
    const settings = { ...config, question_kind: kind, messages_speed: 'fast', model_id: 'claude-sonnet-4-6' }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, pelican_config: settings }] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([{ id: 19, plan_id: 4, status: 'skipped', error_message: 'messages_speed_' + reason, pelican_config: settings }] as any)
    const wrapper = mountPanel(); await flushPromises()
    const badge = wrapper.get('[data-testid="result-status"]')
    expect(badge.text()).toBe('admin.scheduledTests.deferred')
    expect(badge.classes()).not.toContain('text-red-700')
    expect(wrapper.get('[data-testid="scheduled-speed-deferral"]').text()).toBe('modelTrace.schedule.' + (reason === 'route_deferred' ? 'speedRouteDeferred' : 'speedConfigInvalid'))
    expect(wrapper.text()).not.toContain('messages_speed_' + reason)
    expect(wrapper.text()).not.toContain('admin.scheduledTests.errorMessage')
    wrapper.unmount()
  })
  it('does not hide a real upstream failure that resembles a local speed deferral', async () => {
    const settings = { ...config, question_kind: 'candy', messages_speed: 'fast' }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, pelican_config: settings }] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([{ id: 19, plan_id: 4, status: 'failed', error_message: 'messages_speed_route_deferred', pelican_config: settings }] as any)
    const wrapper = mountPanel(); await flushPromises()
    expect(wrapper.find('[data-testid="scheduled-speed-deferral"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="result-status"]').text()).toBe('admin.scheduledTests.failed')
    expect(wrapper.text()).toContain('admin.scheduledTests.errorMessage')
    wrapper.unmount()
  })
  it('saves and preserves explicit Messages speed without mixing it with a cache option or another provider', async () => {
    const wrapper = mountPanel(); await flushPromises()
    await wrapper.setProps({ accountPlatform: 'anthropic' })
    const vm = wrapper.vm as any
    vm.newPlan.model_id = 'claude-sonnet-4-6'
    vm.newPelican = { question_kind: 'modeltrace', prompt: '', parallel_count: 1, reasoning_effort: 'low', messages_speed: 'fast', modeltrace: { version: 1, evidence_valid_for_seconds: 3600 } }
    vi.mocked(scheduledTestsAPI.create).mockResolvedValue(plan as any)
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenCalledWith(expect.objectContaining({ pelican_config: expect.objectContaining({ messages_speed: 'fast' }) }))
    vi.mocked(scheduledTestsAPI.create).mockClear()
    await wrapper.setProps({ accountPlatform: 'openai' })
    vm.newPelican = { question_kind: 'modeltrace', prompt: '', parallel_count: 1, reasoning_effort: 'low', messages_speed: 'fast', modeltrace: { version: 1, evidence_valid_for_seconds: 3600 } }
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it('keeps the existing v6 plan editor available for a fixed native Gemini key', async () => {
    const wrapper = mountPanel(); await flushPromises()
    await wrapper.setProps({ accountPlatform: 'gemini', defaultModel: 'gemini-3-pro-preview' })
    const vm = wrapper.vm as any
    vm.newPlan.model_id = 'gemini-3-pro-preview'
    vm.newPelican = { question_kind: 'modeltrace', prompt: '', parallel_count: 1, reasoning_effort: 'low', modeltrace: { version: 1, evidence_valid_for_seconds: 3600 } }
    vi.mocked(scheduledTestsAPI.create).mockResolvedValue(plan as any)
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenCalledWith(expect.objectContaining({ model_id: 'gemini-3-pro-preview', auto_recover: false, pelican_config: expect.objectContaining({ question_kind: 'modeltrace' }) }))
    wrapper.unmount()
  })
  it.each([1, 2])('saves a v%s fingerprint account plan without recovery or quality actions', async version => {
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPelican = { question_kind: 'modeltrace', prompt: '', parallel_count: 1, reasoning_effort: 'low', modeltrace: { version, evidence_valid_for_seconds: 3600 } }
    vm.newPlan.auto_recover = true
    vi.mocked(scheduledTestsAPI.create).mockResolvedValue(plan as any)
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenCalledWith(expect.objectContaining({ auto_recover: false, pelican_config: expect.objectContaining({ question_kind: 'modeltrace', modeltrace: { version, evidence_valid_for_seconds: 3600 } }) }))
    wrapper.unmount()
  })
  it('withdraws a current fingerprint before a failed detail refresh and recovers on retry', async () => {
    const { run, validity } = modelTraceScheduledFixture()
    const result = { id: 17, plan_id: 4, status: 'success', modeltrace_validity: validity, pelican_config: { question_kind: 'modeltrace', model_id: 'public-model', modeltrace_result: run } }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([plan] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([result] as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vi.mocked(scheduledTestsAPI.getResult).mockRejectedValueOnce(new Error('HTTP 503'))
    await vm.reviewModelTrace(result)
    expect(vm.results[0].modeltrace_validity).toBeUndefined()
    expect((wrapper.emitted('history')!.at(-1)![0] as any[])[0].modeltrace_validity).toBeUndefined()
    vi.mocked(scheduledTestsAPI.getResult).mockResolvedValueOnce(result as any)
    await vm.reviewModelTrace(result)
    expect(vm.results[0].modeltrace_validity).toEqual(validity)
    wrapper.unmount()
  })
  it('does not restore an in-flight old conclusion after changing the rule', async () => {
    const { run, validity } = modelTraceScheduledFixture()
    const result = { id: 17, plan_id: 4, status: 'success', modeltrace_validity: validity, pelican_config: { question_kind: 'modeltrace', modeltrace_result: run } }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([plan] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([result] as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    let resolve!: (value: unknown) => void
    vi.mocked(scheduledTestsAPI.getResult).mockImplementationOnce(() => new Promise(r => { resolve = r }) as any)
    const pending = vm.reviewModelTrace(result)
    vi.mocked(scheduledTestsAPI.update).mockResolvedValueOnce({ ...plan, enabled: false } as any)
    await vm.handleToggleEnabled(plan, false)
    resolve(result); await pending
    expect(vm.results[0].modeltrace_validity).toBeUndefined()
    wrapper.unmount()
  })
  it('creates and edits a fixed-account cache plan with the same model in the budget draft and saved settings', async () => {
    const run = upstreamCacheResult()
    const cache = { prompt: '', reasoning_effort: '', parallel_count: 1, question_kind: 'upstream_cache', cache_probe_evidence_valid_for_seconds: 7200, cache_probe: { ...run.settings, model: plan.model_id }, cache_probe_result: run }
    vi.mocked(scheduledTestsAPI.create).mockResolvedValue(plan as any)
    vi.mocked(scheduledTestsAPI.update).mockResolvedValue(plan as any)
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: cache }] as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.auto_recover = true
    vm.newPelican = cache
    expect(vm.newPlan.auto_recover).toBe(false)
    vm.newPlan.model_id = 'new-public-model'
    vm.showAddForm = true
    await flushPromises()
    const draft = wrapper.findComponent(MonitoringProbePlanBudget).props('draft')
    expect(draft.model_id).toBe('new-public-model')
    expect(draft.pelican_config?.cache_probe?.model).toBe('new-public-model')
    expect(draft.pelican_config?.cache_probe_evidence_valid_for_seconds).toBe(7200)
    await vm.handleCreate()
    const created = vi.mocked(scheduledTestsAPI.create).mock.calls.at(-1)?.[0]
    expect(created).toMatchObject({ account_id: 42, model_id: 'new-public-model', auto_recover: false, pelican_config: { question_kind: 'upstream_cache', cache_probe: { model: 'new-public-model' } } })
    expect(created?.pelican_config).not.toHaveProperty('cache_probe_result')
    expect(created?.pelican_config).toEqual(draft.pelican_config)
    vm.startEdit({ ...plan, auto_recover: false, pelican_config: cache })
    vm.editForm.model_id = 'edited-public-model'
    await flushPromises()
    expect(wrapper.findComponent(MonitoringProbePlanBudget).props('draft').pelican_config?.cache_probe?.model).toBe('edited-public-model')
    await vm.handleEdit()
    expect(scheduledTestsAPI.update).toHaveBeenLastCalledWith(4, expect.objectContaining({ model_id: 'edited-public-model', auto_recover: false, pelican_config: expect.objectContaining({ cache_probe_evidence_valid_for_seconds: 7200, cache_probe: expect.objectContaining({ model: 'edited-public-model' }) }) }))
    wrapper.unmount()
  })
  it.each(['oauth', 'bedrock'])('does not offer or save a native cache plan for unsupported %s accounts', async kind => {
    const wrapper = mountPanel(); await flushPromises()
    await wrapper.setProps(kind === 'oauth' ? { accountType: 'oauth' } : { accountPlatform: 'bedrock' })
    const vm = wrapper.vm as any
    vm.newPelican = { prompt: '', reasoning_effort: '', parallel_count: 1, question_kind: 'upstream_cache', cache_probe: upstreamCacheResult().settings }
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it.each(['duration', 'model', 'parallel', 'quality', 'availability', 'bps', 'tool-budget', 'lifetime'])('blocks an invalid cache plan before saving: %s', async scenario => {
    const cache: any = { prompt: '', reasoning_effort: '', parallel_count: 1, question_kind: 'upstream_cache', cache_probe: { ...upstreamCacheResult().settings, model: plan.model_id } }
    if (scenario === 'duration') { cache.cache_probe.timeout_seconds = 120; cache.cache_probe.intervals_ms = [10000, 10000, 10000, 10000, 10000] }
    if (scenario === 'lifetime') cache.cache_probe_evidence_valid_for_seconds = 59
    if (scenario === 'parallel') cache.parallel_count = 2
    if (scenario === 'quality') cache.quality = { action: 'observe_only' }
    if (scenario === 'availability') cache.availability = { valid_for_seconds: 120 }
    if (scenario === 'bps') cache.test_channel = 'bps'
    if (scenario === 'tool-budget') cache.tool_call_token_budget = 1024
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPelican = cache
    if (scenario === 'model') vm.newPlan.model_id = 'm'.repeat(101)
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it.each(['hit', 'deferred', 'wrong-account', 'corrupt'])('shows a structured cache record without a quality or HTML success: %s', async scenario => {
    const run = upstreamCacheResult(); run.account_id = 42
    if (scenario === 'wrong-account') run.account_id = 99
    if (scenario === 'corrupt') run.token_hit_rate = 1
    if (scenario === 'deferred') Object.assign(run, { status: 'deferred', verdict: 'insufficient', reason: 'budget_deferred', rounds: [], observed_warm_rounds: 0, request_hit_rate: null, token_hit_rate: null, cold_baseline: 'not_observed', route_continuity: 'not_observed', budget_deferral: { reason: 'token_limit', scope: 'global_day', retry_at: run.finished_at } })
    const cache = { prompt: '', reasoning_effort: '', parallel_count: 1, question_kind: 'upstream_cache', model_id: run.settings.model, cache_probe: run.settings, cache_probe_result: run }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: cache }] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([{ id: 17, plan_id: 4, status: scenario === 'deferred' ? 'skipped' : 'success', pelican_config: cache }] as any)
    const wrapper = mountPanel(); await flushPromises()
    expect(wrapper.get('[data-testid="result-status"]').classes()).toContain('text-gray-600')
    expect(wrapper.find('iframe').exists()).toBe(false)
    expect(wrapper.findAll('button').some(b => b.text() === 'admin.accounts.pelicanTest.preview')).toBe(false)
    if (scenario === 'wrong-account' || scenario === 'corrupt') {
      expect(wrapper.get('[data-testid="upstream-cache-invalid"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="upstream-cache-verdict"]').exists()).toBe(false)
    } else expect(wrapper.get('[data-testid="upstream-cache-verdict"]').text()).toContain(scenario === 'hit' ? 'hit_observed' : 'insufficient')
    wrapper.unmount()
  })
  it('persists opt-in tool tests without recovery and keeps deferred results neutral', async () => {
    const tool = { prompt: '', question_kind: 'tool_call', reasoning_effort: 'low', parallel_count: 1, tool_call_token_budget: 1024 }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: tool }] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([{ id: 11, plan_id: 4, status: 'failed', error_message: 'token_budget_reached', pelican_config: { ...tool, model_id: 'gpt-fixture', tool_call_result: { version: 1, protocol: 'responses_http', status: 'deferred', reason: 'token_budget_reached', rounds: [], token_budget: 1024, observed_tokens: 12 } } }] as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.auto_recover = true
    vm.newPelican = tool
    expect(vm.newPlan.auto_recover).toBe(false)
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenLastCalledWith(expect.objectContaining({ auto_recover: false, pelican_config: tool }))
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe('admin.accounts.pelicanTest.tool.deferred')
    expect(wrapper.get('[data-testid="result-status"]').classes()).toContain('text-gray-600')
    vi.mocked(scheduledTestsAPI.create).mockClear()
    vm.newPelican = { ...tool, tool_call_token_budget: 0 }
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it.each([0, 60, 604800, -1, 59, 60.5, 604801, NaN])('validates optional tool lifetime before create and edit: %s', async lifetime => {
    const tool = { prompt: '', question_kind: 'tool_call', reasoning_effort: 'low', parallel_count: 1, tool_call_token_budget: 1024, tool_call_evidence_valid_for_seconds: lifetime }
    const saved = { ...plan, auto_recover: false, pelican_config: tool }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([saved] as any)
    vi.mocked(scheduledTestsAPI.create).mockResolvedValue(saved as any)
    vi.mocked(scheduledTestsAPI.update).mockResolvedValue(saved as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPelican = tool
    await vm.handleCreate()
    const valid = [0, 60, 604800].includes(lifetime)
    expect(scheduledTestsAPI.create).toHaveBeenCalledTimes(valid ? 1 : 0)
    vm.startEdit(saved); vm.editPelican = tool
    await vm.handleEdit()
    expect(scheduledTestsAPI.update).toHaveBeenCalledTimes(valid ? 1 : 0)
    wrapper.unmount()
  })
  beforeEach(() => { vi.useFakeTimers(); vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([]); vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([]) })
  afterEach(() => { vi.clearAllMocks(); vi.useRealTimers() })
  it('uses existing cron, retention, enabled and auto-recovery controls', async () => {
    vi.mocked(scheduledTestsAPI.create).mockResolvedValue(plan as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.cron_expression = '0 */2 * * *'
    vm.newPlan.auto_recover = true
    vm.newPlan.max_results = '100'
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenCalledWith({ account_id: 42, model_id: 'gpt-6-astra', cron_expression: '0 */2 * * *', enabled: true, auto_recover: true, max_results: 100, pelican_config: config })
    wrapper.unmount()
  })
  it('edits saved Pelican settings, pauses, previews and deletes using the existing plan APIs', async () => {
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([plan, { id: 1 }] as any)
    vi.mocked(scheduledTestsAPI.update).mockResolvedValue({ ...plan, enabled: false } as any)
    const result = { id: 9, plan_id: 4, response_text: '<html></html>' }
    vi.mocked(scheduledTestsAPI.getResult).mockResolvedValue(result as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    expect(vm.plans).toHaveLength(1)
    vm.startEdit(plan); vm.editPelican.prompt = 'updated question'
    await vm.handleEdit()
    expect(scheduledTestsAPI.update).toHaveBeenCalledWith(4, expect.objectContaining({ cron_expression: '*/30 * * * *', max_results: 100, auto_recover: true, pelican_config: { ...config, prompt: 'updated question' } }))
    await vm.handleToggleEnabled(plan, false)
    expect(scheduledTestsAPI.update).toHaveBeenLastCalledWith(4, { enabled: false })
    await vm.toggleExpand(4)
    expect(scheduledTestsAPI.listResults).toHaveBeenCalledWith(4, 20, false)
    await vm.previewResult(result)
    expect(wrapper.emitted('preview')?.[0]).toEqual([result])
    vm.confirmDeletePlan(plan); await vm.handleDelete()
    expect(scheduledTestsAPI.delete).toHaveBeenCalledWith(4)
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(30000)
    expect(scheduledTestsAPI.listByAccount).toHaveBeenCalledTimes(1)
  })
  it('persists candy question kind in new and edited plans', async () => {
    vi.mocked(scheduledTestsAPI.create).mockResolvedValue(plan as any)
    vi.mocked(scheduledTestsAPI.update).mockResolvedValue(plan as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPelican = { ...config, question_kind: 'candy', prompt: 'candy question' }
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenLastCalledWith(expect.objectContaining({ pelican_config: { ...config, question_kind: 'candy', prompt: 'candy question' } }))
    vm.startEdit({ ...plan, pelican_config: { ...config, question_kind: 'candy' } })
    await vm.handleEdit()
    expect(scheduledTestsAPI.update).toHaveBeenLastCalledWith(4, expect.objectContaining({ pelican_config: { ...config, question_kind: 'candy' } }))
    wrapper.unmount()
  })
  it('disables connectivity auto-recovery and rejects invalid availability settings', async () => {
    vi.mocked(scheduledTestsAPI.create).mockResolvedValue(plan as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.auto_recover = true
    vm.newPelican = { ...config, availability: { valid_for_seconds: 120, max_extra_samples: 2 } }
    expect(vm.newPlan.auto_recover).toBe(false)
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenLastCalledWith(expect.objectContaining({ auto_recover: false, pelican_config: expect.objectContaining({ availability: { valid_for_seconds: 120, max_extra_samples: 2 } }) }))
    vi.mocked(scheduledTestsAPI.create).mockClear()
    vm.newPelican = { ...config, availability: { valid_for_seconds: 29, max_extra_samples: 2 } }
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it('labels state probe plans and their results by verdict', async () => {
    const probe = { prompt: '', reasoning_effort: 'medium', parallel_count: 1, question_kind: 'state_probe' }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: probe }] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([
      { id: 3, plan_id: 4, status: 'failed', error_message: 'state_degraded', response_text: '', pelican_config: probe },
      { id: 2, plan_id: 4, status: 'failed', error_message: 'state_probe_inconclusive: network', response_text: '', pelican_config: probe },
      { id: 1, plan_id: 4, status: 'success', error_message: '', response_text: '', pelican_config: probe }
    ] as any)
    const wrapper = mountPanel(); await flushPromises()
    expect(wrapper.find('[data-testid="state-probe-plan-badge"]').exists()).toBe(true)
    expect(wrapper.findAll('[data-testid="result-status"]').map(badge => badge.text())).toEqual([
      'admin.accounts.pelicanTest.probe.verdictDegraded',
      'admin.accounts.pelicanTest.probe.verdictInconclusive',
      'admin.accounts.pelicanTest.probe.verdictHealthy'
    ])
    // 只有「无法判断」保留错误详情（失败分类）；降智不再把内部标记当错误展示。
    expect(wrapper.text().split('admin.scheduledTests.errorMessage')).toHaveLength(2)
    wrapper.unmount()
  })
  it('shows the stored local budget conclusion instead of an upstream error for deferred state probes', async () => {
    const probe = { prompt: '', reasoning_effort: 'medium', parallel_count: 1, question_kind: 'state_probe' }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: probe }] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([{
      id: 9, plan_id: 4, status: 'failed', error_message: 'answer_budget_deferred', pelican_config: probe,
      quality_judgment: { verdict: 'unknown', reason: 'answer_budget_deferred', budget_deferral: {
        reason: 'request_limit', scope: 'global_day', retry_at: '2026-11-18T00:00:00Z'
      } }
    }] as any)
    const wrapper = mountPanel(); await flushPromises()
    expect(wrapper.get('[data-testid="result-status"]').text()).toBe('admin.accounts.pelicanTest.probe.verdictInconclusive')
    const notice = wrapper.get('[data-testid="scheduled-budget-deferral"]')
    expect(notice.text()).toContain('modelTrace.budgetPaused')
    expect(notice.text()).toContain('modelTrace.budgetScopes.global_day')
    expect(notice.get('time').attributes('datetime')).toBe('2026-11-18T00:00:00Z')
    expect(wrapper.text()).not.toContain('admin.scheduledTests.errorMessage')
    expect(wrapper.text()).not.toContain('answer_budget_deferred')
    wrapper.unmount()
  })
  it('keeps ordinary connection tests free of Pelican options', async () => {
    const wrapper = mountPanel(false); await flushPromises()
    const vm = wrapper.vm as any
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenCalledWith(expect.not.objectContaining({ pelican_config: expect.anything() }))
    expect(vm.newPlan.max_results).toBe('100')
    wrapper.unmount()
  })
  it('shows deferred connectivity history without a failure badge or quality conclusion', async () => {
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, pelican_config: undefined }] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([{
      id: 17, plan_id: 4, status: 'deferred', error_message: 'monitoring_budget_deferred',
      budget_deferral: { reason: 'token_limit', scope: 'global_day', retry_at: '2026-11-19T00:00:00Z' }
    }] as any)
    const wrapper = mountPanel(false); await flushPromises()
    await (wrapper.vm as any).toggleExpand(4); await flushPromises()
    const badge = wrapper.get('[data-testid="result-status"]')
    expect(badge.text()).toBe('admin.scheduledTests.deferred')
    expect(badge.classes()).not.toContain('text-red-700')
    const notice = wrapper.get('[data-testid="scheduled-budget-deferral"]')
    expect(notice.text()).toContain('admin.settings.upstreamBillingProbe.budget.token_limit')
    expect(notice.get('time').attributes('datetime')).toBe('2026-11-19T00:00:00Z')
    expect(wrapper.text()).not.toContain('admin.scheduledTests.errorMessage')
    expect(wrapper.text()).not.toContain('monitoring_budget_deferred')
    wrapper.unmount()
  })
  it('persists opt-in tool tests with no recovery, and keeps incomplete results neutral', async () => {
    const tool = { prompt: '', question_kind: 'tool_call', reasoning_effort: 'low', parallel_count: 1, tool_call_token_budget: 1024 }
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: tool }] as any)
    vi.mocked(scheduledTestsAPI.listResults).mockResolvedValue([{ id: 11, plan_id: 4, status: 'failed', error_message: 'token_budget_reached', pelican_config: { ...tool, model_id: 'gpt-6-astra', tool_call_result: { version: 1, protocol: 'responses_http', status: 'deferred', reason: 'token_budget_reached', rounds: [], token_budget: 1024, observed_tokens: 12 } } }] as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.auto_recover = true
    vm.newPelican = tool
    expect(vm.newPlan.auto_recover).toBe(false)
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).toHaveBeenLastCalledWith(expect.objectContaining({ auto_recover: false, pelican_config: tool }))
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe('admin.accounts.pelicanTest.tool.deferred')
    expect(wrapper.get('[data-testid="result-status"]').classes()).toContain('text-gray-600')
    vi.mocked(scheduledTestsAPI.create).mockClear()
    vm.newPelican = { ...tool, tool_call_token_budget: 0 }
    await vm.handleCreate()
    expect(scheduledTestsAPI.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})


describe('source targeted test plan', () => {
  beforeEach(() => vi.resetAllMocks())
  it.each(['paused', 'enabled', 'changed', 'denied', 'unknown', 'other-question'])('saves only the pinned model and checks read-back: %s', async mode => {
    const preset = { question_kind: 'candy', test_channel: 'account', prompt: 'fixed', parallel_count: 1, reasoning_effort: 'high' } as const
    const saved = { ...plan, cron_expression: '0 * * * *', auto_recover: false, enabled: mode === 'enabled', pelican_config: preset }
    const w = mount(ScheduledTestsPanel, { props: { show: true, embedded: true, targeted: true, accountId: 42, accountType: 'apikey', accountPlatform: 'openai', modelOptions: [], defaultModel: plan.model_id, pelicanConfig: preset }, global: { stubs: { ConfirmDialog: true, MonitoringProbePlanBudget: true, Icon: true } } })
    await flushPromises()
    expect(w.find('textarea').exists()).toBe(false)
    expect(scheduledTestsAPI.listByAccount).not.toHaveBeenCalled()
    expect(scheduledTestsAPI.create).not.toHaveBeenCalled()
    await w.get('[data-testid="target-plan-frequency"]').setValue('0 * * * *')
    if (mode === 'enabled') await w.getComponent({ name: 'Toggle' }).vm.$emit('update:modelValue', true)
    if (mode === 'denied') vi.mocked(scheduledTestsAPI.create).mockRejectedValueOnce({ status: 403 })
    else vi.mocked(scheduledTestsAPI.create).mockResolvedValueOnce(saved as any)
    vi.mocked(scheduledTestsAPI.listByAccount).mockResolvedValueOnce(mode === 'unknown' ? [] : [{ ...saved, model_id: mode === 'changed' ? 'other' : saved.model_id, pelican_config: mode === 'other-question' ? { ...preset, prompt: 'different' } : preset } as any])
    await w.get('[data-testid="scheduled-plan-save"]').trigger('click'); await flushPromises()
    expect(scheduledTestsAPI.create).toHaveBeenCalledWith({ account_id: 42, model_id: plan.model_id, cron_expression: '0 * * * *', enabled: saved.enabled, max_results: 100, auto_recover: false, pelican_config: preset })
    expect(scheduledTestsAPI.create).toHaveBeenCalledTimes(1)
    expect(scheduledTestsAPI.update).not.toHaveBeenCalled()
    expect(scheduledTestsAPI.listResults).not.toHaveBeenCalled()
    if (mode === 'enabled' || mode === 'paused') expect(w.emitted('created')?.[0]?.[0]).toEqual(saved)
    else {
      expect(w.emitted('created')).toBeUndefined()
      expect(w.get('[role="alert"]').text()).toContain(mode === 'denied' ? 'forbidden' : 'planUnverified')
      expect(w.get('[data-testid="scheduled-plan-save"]').attributes('disabled')).toBeDefined()
    }
    w.unmount()
  })
})
