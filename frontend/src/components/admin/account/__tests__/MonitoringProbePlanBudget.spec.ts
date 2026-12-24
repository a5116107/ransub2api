import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import MonitoringProbePlanBudget from '../MonitoringProbePlanBudget.vue'
import { getMonitoringProbeBudget, previewMonitoringProbeCoverage } from '@/api/admin/accounts'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

vi.mock('@/api/admin/accounts', () => ({ getMonitoringProbeBudget: vi.fn(), previewMonitoringProbeCoverage: vi.fn() }))
const draft = { plan_id: 0, account_id: 42, model_id: 'model-a', cron_expression: '0 * * * *', enabled: true, auto_recover: false, max_results: 50 }
const settings = { revision: 7, enabled: true }
function coverage() {
  return { observed_at: '2026-11-20T12:00:00Z', budget_revision: 7, schedule_window_start: '2026-11-21T00:00:00Z', schedule_window_end: '2026-11-22T00:00:00Z',
    enforced: true, can_save: true, regular_day_capacity: 100, minimum_total_requests_per_day: 72, inventory_complete: true, plan_inventory_complete: true,
    candy_inventory_complete: true, active_inventory_complete: true, warnings: [], blocking_reasons: [], unestimated_demand_sources: [],
    plan_change: { version: 1, plan_id: 0, account_id: 42, enabled: true, current_minimum_requests_per_day: 48, delta_minimum_requests_per_day: 24, proposed_minimum_requests_per_day: 72 } }
}
function panel(locale = 'zh') {
  return mount(MonitoringProbePlanBudget, { props: { draft: { ...draft } }, global: { plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })] } })
}
beforeEach(() => { vi.mocked(getMonitoringProbeBudget).mockResolvedValue({ settings } as any); vi.mocked(previewMonitoringProbeCoverage).mockResolvedValue(coverage() as any) })
afterEach(() => vi.resetAllMocks())
describe('native account plan budget preview', () => {

  it.each(['zh', 'en'])('shows a 25-minute gap in an affordable half-hour cache schedule in %s', async locale => {
    const data = coverage()
    const input = { ...draft, cron_expression: '*/30 * * * *', pelican_config: { question_kind: 'upstream_cache', parallel_count: 1,
      cache_probe_evidence_valid_for_seconds: 300, cache_probe: { model: 'model-a', intervals_ms: [0], prefix_blocks: 16, timeout_seconds: 10 } } }
    Object.assign(data.plan_change, { matching_schedules: 2, evidence_cadence: { version: 1, basis: 'scheduled_starts', cron_expression: input.cron_expression,
      status: 'gap', window_start: data.observed_at, window_end: '2026-11-21T12:00:00Z', valid_for_seconds: 300, max_gap_seconds: 1800, next_run_at: '2026-11-20T12:30:00Z' } })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValue(data as any)
    const w = panel(locale)
    await w.setProps({ draft: input as any }); await w.get('button').trigger('click'); await flushPromises()
    const result = w.get('[data-testid="plan-budget-result"]')
    expect(result.get('[data-testid="plan-budget-gap"]').text()).toMatch(locale === 'zh' ? /25\s*分钟/ : /25\s*min/)
    expect(result.get('[data-testid="plan-budget-similar"]').text()).toContain('2')
    expect(result.get('[data-testid="plan-budget-proposed"]').text()).toBe('72')
    expect(result.get('details').attributes('open')).toBeUndefined()
    expect(previewMonitoringProbeCoverage).toHaveBeenCalledTimes(1)
    await w.setProps({ draft: { ...input, enabled: false } as any })
    expect(w.find('[data-testid="plan-budget-gap"]').exists()).toBe(false)
    expect(w.find('[data-testid="plan-budget-similar"]').exists()).toBe(false)
    w.unmount()
  })
  it.each([
    ['no_other_account', '没有其他账号'], ['judge_group_unavailable', '判题组不存在或已停用'],
    ['judge_model_not_allowed', '不支持所选判题模型'], ['incomplete', '成员未查全'], ['untrusted', '判题条件未核对']
  ])('explains %s without changing the estimated budget or judging the answer', async (warning, expected) => {
    const data = coverage()
    Object.assign(data.plan_change, { judge_warning: warning })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValueOnce(data as any)
    const w = panel()
    const input = { ...draft, pelican_config: { question_kind: 'candy', quality: { judge: { group_id: 3, model_id: 'judge-a' } } } }
    await w.setProps({ draft: input as any }); await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="plan-budget-judge"]').text()).toContain(expected)
    expect(w.text()).not.toContain('untrusted')
    expect(w.get('[data-testid="plan-budget-proposed"]').text()).toBe('72')
    await w.setProps({ draft: { ...draft, model_id: 'model-b' } })
    expect(w.find('[data-testid="plan-budget-judge"]').exists()).toBe(false)
    w.unmount()
  })
  it.each(['old-server', 'jev', 'disabled', 'unrelated'])('does not infer a judge issue or availability for %s', async mode => {
    const data = coverage()
    const enabled = mode !== 'disabled'
    if (mode !== 'old-server') Object.assign(data.plan_change, { judge_warning: 'no_other_account', enabled })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValueOnce(data as any)
    const judge = mode === 'jev' ? { kind: 'jev', group_id: 0 } : { kind: 'llm', group_id: 3, model_id: 'grader' }
    const w = panel('en')
    const input = mode === 'unrelated' ? draft : { ...draft, enabled, pelican_config: { question_kind: 'candy', quality: { judge } } }
    await w.setProps({ draft: input as any }); await w.get('button').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="plan-budget-judge"]').exists()).toBe(false)
    expect(w.get('[data-testid="plan-budget-proposed"]').text()).toBe('72')
    w.unmount()
  })
  it.each([[3541, '59 sec'], [1800, '30 min'], [3600, '1 hr']] as const)('uses the duration of the gap rather than the start interval for lifetime %s', async (lifetime, expected) => {
    const data = coverage(), seconds = lifetime === 3600 ? 7200 : 3600
    const input = { ...draft, cron_expression: seconds === 7200 ? '0 */2 * * *' : draft.cron_expression,
      pelican_config: { question_kind: 'tool_call', parallel_count: 1, tool_call_evidence_valid_for_seconds: lifetime } }
    Object.assign(data.plan_change, { evidence_cadence: { version: 1, basis: 'scheduled_starts', cron_expression: input.cron_expression,
      status: 'gap', window_start: data.observed_at, window_end: '2026-11-21T12:00:00Z', valid_for_seconds: lifetime, max_gap_seconds: seconds,
      next_run_at: seconds === 7200 ? '2026-11-20T14:00:00Z' : '2026-11-20T13:00:00Z' } })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValueOnce(data as any)
    const w = panel('en'); await w.setProps({ draft: input }); await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="plan-budget-gap"]').text()).toContain(expected)
    w.unmount()
  })
  it.each([0, -1, 1.2, '3', null])('hides invalid or absent matching count %s and rejects contradictory cache periods', async matching => {
    const data = coverage()
    Object.assign(data.plan_change, { matching_schedules: matching, evidence_cadence: { version: 1, basis: 'scheduled_starts', cron_expression: draft.cron_expression,
      status: 'gap', window_start: data.observed_at, window_end: '2026-11-21T12:00:00Z', valid_for_seconds: 59, max_gap_seconds: 3600, next_run_at: '2026-11-20T13:00:00Z' } })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValue(data as any)
    const w = panel()
    await w.setProps({ draft: { ...draft, pelican_config: { question_kind: 'upstream_cache', cache_probe_evidence_valid_for_seconds: 59 } } as any })
    await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="plan-budget-cadence"]').text()).toContain('周期与时效未核对')
    expect(w.find('[data-testid="plan-budget-gap"]').exists()).toBe(false)
    expect(w.find('[data-testid="plan-budget-similar"]').exists()).toBe(false)
    w.unmount()
  })
  it('uses the v6 lifetime for cadence without declaring current eligibility', async () => {
    const data = coverage()
    Object.assign(data.plan_change, { evidence_cadence: { version: 1, basis: 'scheduled_starts', cron_expression: draft.cron_expression, status: 'gap', window_start: data.observed_at,
      window_end: '2026-11-21T12:00:00Z', valid_for_seconds: 120, max_gap_seconds: 3600, next_run_at: '2026-11-20T13:00:00Z' } })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValue(data as any)
    const wrapper = panel()
    await wrapper.setProps({ draft: { ...draft, pelican_config: { question_kind: 'modeltrace', parallel_count: 1, reasoning_effort: 'low', prompt: '', modeltrace: { version: 1, evidence_valid_for_seconds: 120 } } } as any })
    await wrapper.get('button').trigger('click'); await flushPromises()
    expect(wrapper.get('[data-testid="plan-budget-cadence"]').text()).toContain('最短证据有效期 120 秒')
    wrapper.unmount()
  })
  it.each(['gap', 'no_headroom', 'within_window', 'old-server', 'bad-version', 'bad-lifetime', 'bad-status', 'bad-window', 'bad-next', 'bad-cron', 'bad-basis', 'zero-gap', 'null'])('separates evidence cadence from affordable calls: %s', async mode => {
    const data = coverage(), start = data.observed_at
    const cadence = { version: 1, basis: 'scheduled_starts', cron_expression: draft.cron_expression, status: 'gap', window_start: start, window_end: '2026-11-21T12:00:00Z', valid_for_seconds: 60, max_gap_seconds: 3600, next_run_at: '2026-11-20T13:00:00Z' }
    if (mode === 'no_headroom') cadence.valid_for_seconds = 3600
    if (mode === 'within_window') cadence.valid_for_seconds = 3601
    if (['no_headroom', 'within_window'].includes(mode)) cadence.status = mode
    const input = { ...draft, pelican_config: { question_kind: 'tool_call', parallel_count: 1, tool_call_evidence_valid_for_seconds: cadence.valid_for_seconds } }
    if (mode === 'bad-version') cadence.version = 2
    if (mode === 'bad-lifetime') cadence.valid_for_seconds = 120
    if (mode === 'bad-status') cadence.status = 'within_window'
    if (mode === 'bad-window') cadence.window_end = start
    if (mode === 'bad-next') cadence.next_run_at = '2026-11-20T11:00:00Z'
    if (mode === 'bad-cron') cadence.cron_expression = '* * * * *'
    if (mode === 'bad-basis') cadence.basis = 'completed_samples'
    if (mode === 'zero-gap') cadence.max_gap_seconds = 0
    if (mode !== 'old-server') Object.assign(data.plan_change, { evidence_cadence: mode === 'null' ? null : cadence })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValueOnce(data as any)
    const w = panel(); await w.setProps({ draft: input }); await w.get('button').trigger('click'); await flushPromises()
    const text = w.get('[data-testid="plan-budget-cadence"]').text()
    const expected = { gap: '检查周期长于有效期', no_headroom: '没有等待余量', within_window: '名义周期在时限内' }
    expect(text).toContain(expected[mode as keyof typeof expected] ?? '周期与时效未核对')
    expect(w.get('[data-testid="plan-budget-capacity"]').text()).toBe('100')
    expect(w.emitted()).not.toHaveProperty('update:draft')
    w.unmount()
  })
  it.each(['not_declared', 'disabled'])('separates %s from a freshness guarantee', async status => {
    const data = coverage(), input = { ...draft, enabled: status !== 'disabled' }
    Object.assign(data.plan_change, { enabled: input.enabled, evidence_cadence: { version: 1, basis: 'scheduled_starts', cron_expression: draft.cron_expression,
      status, window_start: data.observed_at, window_end: '2026-11-21T12:00:00Z', valid_for_seconds: 0, max_gap_seconds: null, next_run_at: null } })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValueOnce(data as any)
    const w = panel('en'); await w.setProps({ draft: input }); await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="plan-budget-cadence"]').text()).toContain(status === 'disabled' ? 'Plan disabled' : 'History only')
    expect(w.get('[data-testid="plan-budget-cadence"]').text()).not.toContain('Next nominal start')
    w.unmount()
  })
  it('checks the shortest quality and availability lifetime, not a longer individual policy', async () => {
    const data = coverage()
    const cadence = { version: 1, basis: 'scheduled_starts', cron_expression: draft.cron_expression, status: 'gap',
      window_start: data.observed_at, window_end: '2026-11-21T12:00:00Z', valid_for_seconds: 30, max_gap_seconds: 3600, next_run_at: '2026-11-20T13:00:00Z' }
    Object.assign(data.plan_change, { evidence_cadence: cadence })
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValue(data as any)
    const w = panel()
    await w.setProps({ draft: { ...draft, pelican_config: { question_kind: 'candy', quality: { evidence_valid_for_seconds: 600 }, availability: { valid_for_seconds: 30 } } } as any })
    await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="plan-budget-cadence"]').text()).toContain('最短证据有效期 30 秒')
    cadence.valid_for_seconds = 600
    await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="plan-budget-cadence"]').text()).toContain('周期与时效未核对')
    w.unmount()
  })
  it.each(['zh', 'en'])('shows independent current/delta/proposed/capacity and a bounded conclusion in %s', async locale => {
    const w = panel(locale)
    expect(getMonitoringProbeBudget).not.toHaveBeenCalled()
    await w.get('[data-testid="plan-budget-preview"]').trigger('click'); await flushPromises()
    expect(previewMonitoringProbeCoverage).toHaveBeenCalledWith({ ...settings, plan_draft: draft }, { signal: expect.any(AbortSignal) })
    for (const [key, value] of Object.entries({ current: '48', delta: '+24', proposed: '72', capacity: '100' })) expect(w.get(`[data-testid="plan-budget-${key}"]`).text()).toBe(value)
    expect(w.get('[data-testid="plan-budget-conclusion"]').text()).toMatch(locale === 'zh' ? /不代表完整/ : /not complete/)
    w.unmount()
  })
  it.each(['partial', 'insufficient', 'notEnforced'])('separates %s from complete feasibility', async kind => {
    const data = coverage()
    if (kind === 'partial') data.unestimated_demand_sources = ['event_diagnostics'] as never[]
    if (kind === 'insufficient') { data.can_save = false; data.blocking_reasons = ['day_capacity'] as never[] }
    if (kind === 'notEnforced') data.enforced = false
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValueOnce(data as any)
    const w = panel(); await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="plan-budget-conclusion"]').text()).toMatch({ partial: /仍有未估算/, insufficient: /超限/, notEnforced: /未启用/ }[kind]!)
    w.unmount()
  })
  it('clears old results on a changed draft but retains them on an equivalent rerender', async () => {
    const w = panel(); await w.get('button').trigger('click'); await flushPromises()
    await w.setProps({ draft: { ...draft } })
    expect(w.find('[data-testid="plan-budget-result"]').exists()).toBe(true)
    await w.setProps({ draft: { ...draft, cron_expression: '* * * * *' } })
    expect(w.find('[data-testid="plan-budget-result"]').exists()).toBe(false)
    w.unmount()
  })
  it.each([403, 409, 503])('keeps the draft and supports recovery after %s', async status => {
    vi.mocked(previewMonitoringProbeCoverage).mockRejectedValueOnce({ response: { status } })
    const w = panel(); await w.get('button').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="plan-budget-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="plan-budget-error"]').text()).toMatch(status === 409 ? /预算已变化/ : status === 403 ? /权限/ : /未完成/)
    await w.get('button').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="plan-budget-error"]').exists()).toBe(false)
    expect(w.get('[data-testid="plan-budget-delta"]').text()).toBe('+24')
    w.unmount()
  })
  it.each(['missing', 'mismatch', 'contradiction', 'bad-window', 'bad-revision', 'null'])('does not bless %s response data', async kind => {
    const data = coverage() as any
    if (kind === 'missing') delete data.plan_change
    if (kind === 'mismatch') data.plan_change.account_id = 99
    if (kind === 'contradiction') data.plan_change.delta_minimum_requests_per_day = 0
    if (kind === 'bad-window') data.schedule_window_end = 'invalid'
    if (kind === 'bad-revision') data.budget_revision = 8
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValueOnce(kind === 'null' ? null as any : data)
    const w = panel(); await w.get('button').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="plan-budget-result"]').exists()).toBe(false)
    expect(w.find('[data-testid="plan-budget-error"]').exists()).toBe(true)
    w.unmount()
  })
  it.each(['resolve', 'reject'])('discards a late %s after input changes', async kind => {
    let resolve!: (v: any) => void, reject!: (e: any) => void
    vi.mocked(previewMonitoringProbeCoverage).mockReturnValueOnce(new Promise((yes, no) => { resolve = yes; reject = no }))
    const w = panel(); await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('button').attributes('disabled')).toBeDefined()
    await w.setProps({ draft: { ...draft, model_id: 'model-b' } })
    if (kind === 'resolve') resolve(coverage()); else reject(new Error('late'))
    await flushPromises()
    expect(w.find('[data-testid="plan-budget-result"]').exists()).toBe(false)
    expect(w.find('[data-testid="plan-budget-error"]').exists()).toBe(false)
    w.unmount()
  })
  it('does not continue a request after unmount or a delayed settings read', async () => {
    let resolve!: (v: any) => void
    vi.mocked(getMonitoringProbeBudget).mockReturnValueOnce(new Promise(yes => { resolve = yes }))
    const w = panel(); await w.get('button').trigger('click'); w.unmount(); resolve({ settings }); await flushPromises()
    expect(previewMonitoringProbeCoverage).not.toHaveBeenCalled()
  })
  it('permits negative deltas for repairs and never describes them as reserved tokens', async () => {
    const data = coverage(); data.minimum_total_requests_per_day = 24; data.plan_change.proposed_minimum_requests_per_day = 24; data.plan_change.delta_minimum_requests_per_day = -24; data.plan_change.enabled = false
    vi.mocked(previewMonitoringProbeCoverage).mockResolvedValueOnce(data as any)
    const w = panel(); await w.setProps({ draft: { ...draft, enabled: false } }); await w.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="plan-budget-delta"]').text()).toBe('-24'); expect(w.text()).toContain('仍可停用原计划')
    w.unmount()
  })
})
