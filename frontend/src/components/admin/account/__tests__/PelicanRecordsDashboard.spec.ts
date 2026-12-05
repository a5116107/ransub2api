import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import Dashboard from '../PelicanRecordsDashboard.vue'
import { scheduledTestsAPI as api } from '@/api/admin/scheduledTests'
import { upstreamCacheResult } from '@/api/__tests__/upstreamCacheProbe.fixture'
import { modelTraceScheduledFixture } from '@/api/__tests__/modelTrace.fixture'
vi.mock('vue-i18n', async original => ({ ...(await original<typeof import('vue-i18n')>()), useI18n: () => ({ t: (key: string) => key, te: () => true }) }))
vi.mock('@/api/admin/scheduledTests', () => ({ scheduledTestsAPI: { listPelicanHistory: vi.fn(), getResult: vi.fn() } }))
const account = { id: 42, name: 'Manual account' } as any
const manual = { createdAt: '2026-09-23T12:00:00Z', modelId: 'saved-model', reasoningEffort: 'medium', runs: [{ html: '<html><body>MANUAL-ANIMATION</body></html>', output: '', durationMs: 34000, status: 'success' }] }
function render(extra = {}) { return mount(Dashboard, { props: { accounts: [], account, manualRecord: manual, ...extra } }) }
beforeEach(() => { vi.useFakeTimers(); vi.resetAllMocks(); localStorage.clear(); vi.mocked(api.listPelicanHistory).mockResolvedValue({ items: [], next_cursor: 0 }) })
afterEach(() => { vi.useRealTimers() })
describe('Pelican record dashboard', () => {
  it('withdraws cached v6 validity on a failed history refresh and reloads on recovery', async () => {
    const { run, validity } = modelTraceScheduledFixture()
    const record = { id: 18, plan_id: 4, account_id: 42, account_name: 'Fingerprint account', status: 'success', modeltrace_validity: { ...validity, readStarted: performance.now() },
      started_at: run.observed_at, pelican_config: { question_kind: 'modeltrace', model_id: run.requested_model, modeltrace_result: run } }
    vi.mocked(api.listPelicanHistory).mockResolvedValue({ items: [record] as any, next_cursor: 0 })
    vi.mocked(api.getResult).mockResolvedValue(record as any)
    const wrapper = render({ manualRecord: null }); await flushPromises()
    expect(wrapper.get('[data-testid="modeltrace-current-verdict"]').text()).toContain('.states.consistent')
    vi.mocked(api.listPelicanHistory).mockRejectedValueOnce(new Error('HTTP 503'))
    vi.mocked(api.getResult).mockRejectedValueOnce(new Error('HTTP 503'))
    await vi.advanceTimersByTimeAsync(15001); await flushPromises()
    expect(wrapper.get('[data-testid="modeltrace-current-verdict"]').text()).toContain('.states.unknown')
    await vi.advanceTimersByTimeAsync(15001); await flushPromises()
    expect(wrapper.get('[data-testid="modeltrace-current-verdict"]').text()).toContain('.states.consistent')
    wrapper.unmount()
  })
  it.each(['valid', 'wrong-account', 'missing'])('keeps cache cards and their details structural and neutral: %s', async kind => {
    const run = upstreamCacheResult(); run.account_id = kind === 'wrong-account' ? 99 : 42
    const record = { id: 18, plan_id: 4, account_id: 42, account_name: 'Cache account', status: 'success', started_at: run.started_at, response_text: '<html>not evidence</html>',
      pelican_config: { question_kind: 'upstream_cache', model_id: run.settings.model, cache_probe_result: kind === 'missing' ? undefined : run } }
    vi.mocked(api.listPelicanHistory).mockResolvedValue({ items: [record] as any, next_cursor: 0 })
    vi.mocked(api.getResult).mockResolvedValue(record as any)
    const wrapper = render({ manualRecord: null }); await flushPromises()
    expect(wrapper.get('[data-testid="record-status"]').text()).toContain('schedule.observation')
    expect(wrapper.get('[data-testid="record-status"]').classes()).toContain('text-gray-500')
    await wrapper.get('article button').trigger('click'); await flushPromises()
    const detail = wrapper.get('[data-testid="record-detail"]')
    expect(detail.find('iframe').exists()).toBe(false)
    expect(detail.find('pre').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('not evidence')
    expect(detail.find(`[data-testid="upstream-cache-${kind === 'valid' ? 'verdict' : kind === 'missing' ? 'missing' : 'invalid'}"]`).exists()).toBe(true)
    wrapper.unmount()
  })
  it.each([1, 2])('uses the same tool verdict in history and details for schema %s', async version => {
    const record = { id: 9, plan_id: 4, account_id: 42, account_name: 'Manual account', status: 'success', started_at: '2026-11-29T01:00:00Z', response_text: '<html>untrusted</html>', tool_call_validity: { version: 1, status: 'changed', reason: 'route_changed', evaluated_at: '2026-11-29T01:00:00Z' },
      pelican_config: { question_kind: 'tool_call', model_id: 'fixture-model', tool_call_result: {
        model: 'fixture-model', scope: { version: 1, template: 'add_numbers_v1', model: 'fixture-model', protocol: 'responses_http', reasoning_effort: 'low', stream: true, max_output_tokens: 512 },
        version, protocol: 'responses_http', status: 'pass', reason: 'completed', token_budget: 1024, observed_tokens: 24,
        arguments_verified: true, result_verified: true, rounds: Array.from({ length: 2 }, () => ({ http_status: 200, input_tokens: 10, output_tokens: 2, cached_tokens: null, latency_ms: 5 }))
      } } }
    vi.mocked(api.listPelicanHistory).mockResolvedValue({ items: [record] as any, next_cursor: 0 })
    vi.mocked(api.getResult).mockResolvedValue(record as any)
    const wrapper = render({ manualRecord: null }); await flushPromises()
    const verdict = `admin.accounts.pelicanTest.tool.${version === 1 ? 'pass' : 'inconclusive'}`
    expect(wrapper.get('article').text()).toContain(verdict)
    await wrapper.get('article button').trigger('click'); await flushPromises()
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe(verdict)
    expect(wrapper.get('[data-testid="tool-route"]').text()).toBe(`admin.accounts.pelicanTest.tool.route.${version === 1 ? 'route_changed' : 'scope_not_observed'}`)
    expect(wrapper.find('iframe').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('untrusted')
    wrapper.unmount()
  })
  it('shows and opens a manual result when the current account is outside the list', async () => {
    const wrapper = render(); await flushPromises()
    expect(wrapper.findAll('[data-testid="pelican-record-card"]')).toHaveLength(1)
    expect(wrapper.text()).toContain('saved-model / medium')
    expect(wrapper.text()).toContain('34.0 s')
    expect(wrapper.text()).toContain('sourceManual')
    await wrapper.get('article button').trigger('click')
    expect(wrapper.get('[data-testid="record-detail"] iframe').attributes('srcdoc')).toContain('MANUAL-ANIMATION')
    expect(wrapper.get('[data-testid="record-detail"] iframe').attributes('srcdoc')).toContain('Content-Security-Policy')
    expect(wrapper.get('article iframe').classes()).toContain('pointer-events-none')
    wrapper.unmount()
  })
  it('keeps local records if the server API fails and omits empty accounts', async () => {
    vi.mocked(api.listPelicanHistory).mockRejectedValue(new Error('offline'))
    const wrapper = render({ accounts: [{ id: 99, name: 'Empty account' }] }); await flushPromises()
    expect(wrapper.findAll('article')).toHaveLength(1)
    expect(wrapper.text()).not.toContain('Empty account')
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    wrapper.unmount()
  })
  it('loads other accounts manual history and never fabricates duration or time', async () => {
    localStorage.setItem('sub2api-pelican-test:99', JSON.stringify([{ ...manual, createdAt: '', runs: [{ html: '<svg></svg>' }] }]))
    const wrapper = render({ account: null, manualRecord: null, accounts: [{ id: 99, name: 'Other manual account' }] }); await flushPromises()
    expect(wrapper.text()).toContain('Other manual account')
    expect(wrapper.text()).not.toContain('0.0 s')
    expect(wrapper.text()).toContain('—')
    wrapper.unmount()
  })

  it('shows all six outputs from one account including failures, plus another account and manual runs', async () => {
    const results = Array.from({ length: 7 }, (_, i) => ({ id: i + 1, plan_id: i < 6 ? 2 : 5, account_id: i < 6 ? 324 : 339, account_name: i < 6 ? 'Account 324' : 'Account 339', status: i === 5 ? 'failed' : 'success', error_message: i === 5 ? 'stream interrupted' : '', response_text: '', started_at: `2026-09-23T13:00:0${i}Z`, latency_ms: 1000, pelican_config: { model_id: 'gpt-6-astra', reasoning_effort: 'medium' } }))
    vi.mocked(api.listPelicanHistory).mockImplementation(async cursor => cursor === 2 ? { items: results.slice(2) as any, next_cursor: 0 } : { items: results.slice(0, 2) as any, next_cursor: 2 })
    vi.mocked(api.getResult).mockImplementation(async (_, id) => ({ ...results.find(r => r.id === id), response_text: `<svg>RECORD-${id}</svg>` }) as any)
    const wrapper = render(); await flushPromises()
    expect(wrapper.findAll('article')).toHaveLength(8)
    expect(wrapper.findAll('article').filter(c => c.text().includes('Account 324'))).toHaveLength(6)
    expect(wrapper.text()).toContain('Account 339')
    expect(wrapper.text()).toContain('stream interrupted')
    expect(api.listPelicanHistory).toHaveBeenCalledWith(2)
    const failed = wrapper.findAll('article').find(c => c.text().includes('stream interrupted'))!
    await failed.get('button').trigger('click'); await flushPromises()
    expect(wrapper.get('[data-testid="record-detail"] iframe').attributes('srcdoc')).toContain('RECORD-6')
    expect(wrapper.get('[data-testid="record-detail"]').text()).toContain('sourceScheduled')
    wrapper.unmount()
  })

  it('keeps every parallel manual output, deduplicates saved/current history, and reads other pages', async () => {
    const batch = { ...manual, id: 'batch', runs: [manual.runs[0], { ...manual.runs[0], html: '<svg>SECOND</svg>' }] }
    localStorage.setItem('sub2api-pelican-test:42', JSON.stringify([batch]))
    localStorage.setItem('sub2api-pelican-test:999', JSON.stringify([manual]))
    const wrapper = render({ manualRecord: batch }); await flushPromises()
    expect(wrapper.findAll('article')).toHaveLength(3)
    expect(wrapper.text()).toContain('#999')
    wrapper.unmount()
  })

  it('refreshes completed results and stops polling when closed', async () => {
    const wrapper = render({ manualRecord: null }); await flushPromises()
    expect(wrapper.findAll('article')).toHaveLength(0)
    const row = { id: 8, plan_id: 3, account_id: 400, account_name: 'New account', started_at: '2026-09-23T14:00:00Z', latency_ms: 2000, status: 'success', response_text: '' }
    vi.mocked(api.listPelicanHistory).mockResolvedValue({ items: [row] as any, next_cursor: 0 })
    vi.mocked(api.getResult).mockResolvedValue({ ...row, response_text: '<svg>new result</svg>' } as any)
    await vi.advanceTimersByTimeAsync(15000); await flushPromises()
    expect(wrapper.findAll('article')).toHaveLength(1)
    expect(wrapper.text()).toContain('New account')
    wrapper.unmount()
    const calls = vi.mocked(api.listPelicanHistory).mock.calls.length
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.listPelicanHistory).toHaveBeenCalledTimes(calls)
  })
})

describe('Pelican records window for one account', () => {
  const scheduled = { id: 8, plan_id: 3, account_id: 42, account_name: 'Manual account', status: 'success', error_message: '', response_text: '', started_at: '2026-09-23T14:00:00Z', latency_ms: 2000, pelican_config: { model_id: 'scheduled-model', reasoning_effort: 'high' } }

  it('lists only the tested account from the server and this browser', async () => {
    localStorage.setItem('sub2api-pelican-test:42', JSON.stringify([{ ...manual, id: 'saved', runs: [{ ...manual.runs[0], html: '<svg>SAVED-42</svg>' }] }]))
    localStorage.setItem('sub2api-pelican-test:99', JSON.stringify([{ ...manual, id: 'other' }]))
    vi.mocked(api.listPelicanHistory).mockResolvedValue({ items: [scheduled] as any, next_cursor: 0 })
    vi.mocked(api.getResult).mockResolvedValue({ ...scheduled, response_text: '<svg>SCHEDULED-42</svg>' } as any)
    const wrapper = render({ accounts: [{ id: 99, name: 'Other account' }], accountOnly: true }); await flushPromises()
    expect(api.listPelicanHistory).toHaveBeenCalledWith(0, 42)
    // The current run, the saved run and the scheduled output; account 99's saved run stays out.
    expect(wrapper.findAll('article')).toHaveLength(3)
    expect(wrapper.text()).not.toContain('Other account')
    expect(wrapper.get('[data-testid="records-account"]').text()).toBe('Manual account')
    expect(wrapper.findAll('article h3')).toHaveLength(0)
    expect(wrapper.text()).toContain('scheduled-model / high')
    await wrapper.get('[data-testid="show-all-records"]').trigger('click')
    expect(wrapper.emitted('showAll')).toHaveLength(1)
    wrapper.unmount()
  })

  it('closes the preview, then the window on Escape without reaching the dialog below', async () => {
    const opener = document.createElement('button')
    document.body.appendChild(opener)
    opener.focus()
    const dialogBelow = vi.fn()
    document.addEventListener('keydown', dialogBelow)
    const wrapper = mount(Dashboard, { props: { accounts: [], account, manualRecord: manual, accountOnly: true }, attachTo: document.body })
    await flushPromises()
    expect(document.activeElement).toBe(wrapper.element)
    await wrapper.get('article button').trigger('click')
    expect(wrapper.find('[data-testid="record-detail"]').exists()).toBe(true)
    await wrapper.trigger('keydown', { key: 'Escape' })
    expect(wrapper.find('[data-testid="record-detail"]').exists()).toBe(false)
    expect(wrapper.emitted('close')).toBeUndefined()
    await wrapper.trigger('keydown', { key: 'Escape' })
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(dialogBelow).not.toHaveBeenCalled()
    wrapper.unmount()
    expect(document.activeElement).toBe(opener)
    document.removeEventListener('keydown', dialogBelow)
    opener.remove()
  })

  it('leaves the all-accounts page unfiltered and open on Escape', async () => {
    const wrapper = render(); await flushPromises()
    expect(api.listPelicanHistory).toHaveBeenCalledWith(0)
    expect(wrapper.find('[data-testid="show-all-records"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="records-account"]').exists()).toBe(false)
    expect(wrapper.findAll('article h3')).toHaveLength(1)
    await wrapper.trigger('keydown', { key: 'Escape' })
    expect(wrapper.emitted('close')).toBeUndefined()
    wrapper.unmount()
  })
})
