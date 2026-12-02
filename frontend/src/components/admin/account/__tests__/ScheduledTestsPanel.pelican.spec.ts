import { createPinia, setActivePinia } from 'pinia'
import { beforeEach as setupPiniaBeforeEach } from 'vitest'
setupPiniaBeforeEach(() => setActivePinia(createPinia()))
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ScheduledTestsPanel from '../ScheduledTestsPanel.vue'
import { adminAPI } from '@/api/admin'
vi.mock('vue-i18n', async () => ({ ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'), useI18n: () => ({ t: (key: string) => key, te: () => true }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/api/admin', () => ({ adminAPI: { scheduledTests: { listByAccount: vi.fn(), listResults: vi.fn(), getResult: vi.fn(), create: vi.fn(), update: vi.fn(), delete: vi.fn() } } }))
const config = { prompt: 'draw a pelican', reasoning_effort: 'medium', parallel_count: 2 }
const plan = { id: 4, account_id: 42, model_id: 'gpt-6-astra', cron_expression: '*/30 * * * *', enabled: true, max_results: 100, auto_recover: true, pelican_config: config }
function mountPanel(pelican = true) {
  return mount(ScheduledTestsPanel, { props: { show: true, embedded: pelican, accountId: 42, modelOptions: [], defaultModel: 'gpt-6-astra', ...(pelican ? { pelicanConfig: config } : {}) }, global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, ConfirmDialog: true, Select: true, Input: true, Toggle: true, Icon: true, HelpTooltip: true, PelicanTestFields: true } } })
}
describe('shared scheduled test plans for Pelican', () => {
  it('persists opt-in tool tests without recovery and keeps deferred results neutral', async () => {
    const tool = { prompt: '', question_kind: 'tool_call', reasoning_effort: 'low', parallel_count: 1, tool_call_token_budget: 1024 }
    vi.mocked(adminAPI.scheduledTests.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: tool }] as any)
    vi.mocked(adminAPI.scheduledTests.listResults).mockResolvedValue([{ id: 11, plan_id: 4, status: 'failed', error_message: 'token_budget_reached', pelican_config: { ...tool, model_id: 'gpt-fixture', tool_call_result: { version: 1, protocol: 'responses_http', status: 'deferred', reason: 'token_budget_reached', rounds: [], token_budget: 1024, observed_tokens: 12 } } }] as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.auto_recover = true
    vm.newPelican = tool
    expect(vm.newPlan.auto_recover).toBe(false)
    await vm.handleCreate()
    expect(adminAPI.scheduledTests.create).toHaveBeenLastCalledWith(expect.objectContaining({ auto_recover: false, pelican_config: tool }))
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe('admin.accounts.pelicanTest.tool.deferred')
    expect(wrapper.get('[data-testid="result-status"]').classes()).toContain('text-gray-600')
    vi.mocked(adminAPI.scheduledTests.create).mockClear()
    vm.newPelican = { ...tool, tool_call_token_budget: 0 }
    await vm.handleCreate()
    expect(adminAPI.scheduledTests.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it.each([0, 60, 604800, -1, 59, 60.5, 604801, NaN])('validates optional tool lifetime before create and edit: %s', async lifetime => {
    const tool = { prompt: '', question_kind: 'tool_call', reasoning_effort: 'low', parallel_count: 1, tool_call_token_budget: 1024, tool_call_evidence_valid_for_seconds: lifetime }
    const saved = { ...plan, auto_recover: false, pelican_config: tool }
    vi.mocked(adminAPI.scheduledTests.listByAccount).mockResolvedValue([saved] as any)
    vi.mocked(adminAPI.scheduledTests.create).mockResolvedValue(saved as any)
    vi.mocked(adminAPI.scheduledTests.update).mockResolvedValue(saved as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPelican = tool
    await vm.handleCreate()
    const valid = [0, 60, 604800].includes(lifetime)
    expect(adminAPI.scheduledTests.create).toHaveBeenCalledTimes(valid ? 1 : 0)
    vm.startEdit(saved); vm.editPelican = tool
    await vm.handleEdit()
    expect(adminAPI.scheduledTests.update).toHaveBeenCalledTimes(valid ? 1 : 0)
    wrapper.unmount()
  })
  beforeEach(() => { vi.useFakeTimers(); vi.mocked(adminAPI.scheduledTests.listByAccount).mockResolvedValue([]); vi.mocked(adminAPI.scheduledTests.listResults).mockResolvedValue([]) })
  afterEach(() => { vi.clearAllMocks(); vi.useRealTimers() })
  it('uses existing cron, retention, enabled and auto-recovery controls', async () => {
    vi.mocked(adminAPI.scheduledTests.create).mockResolvedValue(plan as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.cron_expression = '0 */2 * * *'
    vm.newPlan.auto_recover = true
    vm.newPlan.max_results = '100'
    await vm.handleCreate()
    expect(adminAPI.scheduledTests.create).toHaveBeenCalledWith({ account_id: 42, model_id: 'gpt-6-astra', cron_expression: '0 */2 * * *', enabled: true, auto_recover: true, max_results: 100, pelican_config: config })
    wrapper.unmount()
  })
  it('edits saved Pelican settings, pauses, previews and deletes using the existing plan APIs', async () => {
    vi.mocked(adminAPI.scheduledTests.listByAccount).mockResolvedValue([plan, { id: 1 }] as any)
    vi.mocked(adminAPI.scheduledTests.update).mockResolvedValue({ ...plan, enabled: false } as any)
    const result = { id: 9, plan_id: 4, response_text: '<html></html>' }
    vi.mocked(adminAPI.scheduledTests.getResult).mockResolvedValue(result as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    expect(vm.plans).toHaveLength(1)
    vm.startEdit(plan); vm.editPelican.prompt = 'updated question'
    await vm.handleEdit()
    expect(adminAPI.scheduledTests.update).toHaveBeenCalledWith(4, expect.objectContaining({ cron_expression: '*/30 * * * *', max_results: 100, auto_recover: true, pelican_config: { ...config, prompt: 'updated question' } }))
    await vm.handleToggleEnabled(plan, false)
    expect(adminAPI.scheduledTests.update).toHaveBeenLastCalledWith(4, { enabled: false })
    await vm.toggleExpand(4)
    expect(adminAPI.scheduledTests.listResults).toHaveBeenCalledWith(4, 20, false)
    await vm.previewResult(result)
    expect(wrapper.emitted('preview')?.[0]).toEqual([result])
    vm.confirmDeletePlan(plan); await vm.handleDelete()
    expect(adminAPI.scheduledTests.delete).toHaveBeenCalledWith(4)
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(30000)
    expect(adminAPI.scheduledTests.listByAccount).toHaveBeenCalledTimes(1)
  })
  it('persists candy question kind in new and edited plans', async () => {
    vi.mocked(adminAPI.scheduledTests.create).mockResolvedValue(plan as any)
    vi.mocked(adminAPI.scheduledTests.update).mockResolvedValue(plan as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPelican = { ...config, question_kind: 'candy', prompt: 'candy question' }
    await vm.handleCreate()
    expect(adminAPI.scheduledTests.create).toHaveBeenLastCalledWith(expect.objectContaining({ pelican_config: { ...config, question_kind: 'candy', prompt: 'candy question' } }))
    vm.startEdit({ ...plan, pelican_config: { ...config, question_kind: 'candy' } })
    await vm.handleEdit()
    expect(adminAPI.scheduledTests.update).toHaveBeenLastCalledWith(4, expect.objectContaining({ pelican_config: { ...config, question_kind: 'candy' } }))
    wrapper.unmount()
  })
  it('disables connectivity auto-recovery and rejects invalid availability settings', async () => {
    vi.mocked(adminAPI.scheduledTests.create).mockResolvedValue(plan as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.auto_recover = true
    vm.newPelican = { ...config, availability: { valid_for_seconds: 120, max_extra_samples: 2 } }
    expect(vm.newPlan.auto_recover).toBe(false)
    await vm.handleCreate()
    expect(adminAPI.scheduledTests.create).toHaveBeenLastCalledWith(expect.objectContaining({ auto_recover: false, pelican_config: expect.objectContaining({ availability: { valid_for_seconds: 120, max_extra_samples: 2 } }) }))
    vi.mocked(adminAPI.scheduledTests.create).mockClear()
    vm.newPelican = { ...config, availability: { valid_for_seconds: 29, max_extra_samples: 2 } }
    await vm.handleCreate()
    expect(adminAPI.scheduledTests.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it('labels state probe plans and their results by verdict', async () => {
    const probe = { prompt: '', reasoning_effort: 'medium', parallel_count: 1, question_kind: 'state_probe' }
    vi.mocked(adminAPI.scheduledTests.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: probe }] as any)
    vi.mocked(adminAPI.scheduledTests.listResults).mockResolvedValue([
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
    vi.mocked(adminAPI.scheduledTests.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: probe }] as any)
    vi.mocked(adminAPI.scheduledTests.listResults).mockResolvedValue([{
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
    expect(adminAPI.scheduledTests.create).toHaveBeenCalledWith(expect.not.objectContaining({ pelican_config: expect.anything() }))
    expect(vm.newPlan.max_results).toBe('100')
    wrapper.unmount()
  })
  it('shows deferred connectivity history without a failure badge or quality conclusion', async () => {
    vi.mocked(adminAPI.scheduledTests.listByAccount).mockResolvedValue([{ ...plan, pelican_config: undefined }] as any)
    vi.mocked(adminAPI.scheduledTests.listResults).mockResolvedValue([{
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
    vi.mocked(adminAPI.scheduledTests.listByAccount).mockResolvedValue([{ ...plan, auto_recover: false, pelican_config: tool }] as any)
    vi.mocked(adminAPI.scheduledTests.listResults).mockResolvedValue([{ id: 11, plan_id: 4, status: 'failed', error_message: 'token_budget_reached', pelican_config: { ...tool, model_id: 'gpt-6-astra', tool_call_result: { version: 1, protocol: 'responses_http', status: 'deferred', reason: 'token_budget_reached', rounds: [], token_budget: 1024, observed_tokens: 12 } } }] as any)
    const wrapper = mountPanel(); await flushPromises()
    const vm = wrapper.vm as any
    vm.newPlan.auto_recover = true
    vm.newPelican = tool
    expect(vm.newPlan.auto_recover).toBe(false)
    await vm.handleCreate()
    expect(adminAPI.scheduledTests.create).toHaveBeenLastCalledWith(expect.objectContaining({ auto_recover: false, pelican_config: tool }))
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe('admin.accounts.pelicanTest.tool.deferred')
    expect(wrapper.get('[data-testid="result-status"]').classes()).toContain('text-gray-600')
    vi.mocked(adminAPI.scheduledTests.create).mockClear()
    vm.newPelican = { ...tool, tool_call_token_budget: 0 }
    await vm.handleCreate()
    expect(adminAPI.scheduledTests.create).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
