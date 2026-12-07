import { mount, flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import View from '../ProcurementSupplyIssues.vue'
import { list } from '@/api/admin/groups'
import { readProcurementManagement, previewProcurementManagement, type ProcurementManagementState, type ProcurementManagementPreview } from '@/api/admin/procurementCatalog'
import { validProcurementManagementReconciliation, validProcurementSupplyIssues, procurementSupplyReviewDeadline } from '@/utils/procurementProductImpact'
import type { AdminGroup } from '@/types'

vi.mock('vue-i18n', async original => ({ ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => `${key}${params ? ' ' + JSON.stringify(params) : ''}` }) }))
vi.mock('@/api/admin/groups', () => ({ list: vi.fn() }))
vi.mock('@/api/admin/procurementCatalog', () => ({ readProcurementManagement: vi.fn(), previewProcurementManagement: vi.fn() }))
// Orchestration tests take already verified product snapshots. The original
// product suite and browser/API checks exercise the full gate validators.
vi.mock('@/utils/procurementProductImpact', async original => ({ ...await original<typeof import('@/utils/procurementProductImpact')>(), validProcurementManagementReconciliation: vi.fn(), validProcurementSupplyIssues: vi.fn() }))
const wrappers: ReturnType<typeof mount>[] = []
const product = (id: number, status = 'active') => ({ id, name: `Product ${id}`, platform: 'openai', status }) as AdminGroup
function state(id: number): ProcurementManagementState {
  return { version: 3, mode: 'auto', group_id: id, revision: 1, current_owned: 1, retained_owned: 0, manual_memberships: 0, scope_state: 'saved',
    scopes: [{ source_mapping: { id: 1, revision: 1, group_revision: 1, site_revision: 1 }, request: { account_id: 99, public_model: 'sol', scope: { version: 2, model: 'sol', protocol: 'responses_http', capability: 'text', stream: true, service_tier: 'unspecified', reasoning_effort: 'unspecified' } } }] }
}
function preview(id: number, empty = false): ProcurementManagementPreview {
  const at = new Date().toISOString(), expiry = new Date(Date.now() + 20000).toISOString(), saved = state(id)
  return { version: 3, state: saved, scopes: saved.scopes, observed_at: at, read_completed_at: at, expires_at: expiry,
    current_supply: { version: 1, state: 'observed', observed_at: at, read_completed_at: at, expires_at: expiry, group_id: id, management_revision: 1, policy_revision: 1, source: 'saved_product_scope', selection_policy: 'session_affinity_native_allocation', dispatchable: false,
      scopes: [{ account_id: 99, scope_index: 0, state: 'evidence_pending', reason: 'evidence_unavailable', membership_state: 'current_revision' }],
      issues: empty ? [] : [{ kind: 'cache', state: 'pending', scope_indices: [0] }] } } as ProcurementManagementPreview
}
function page(items = [product(2), product(3)], total = items.length) { vi.mocked(list).mockResolvedValue({ items, total, page: 1, page_size: 20, pages: Math.ceil(total / 20) }) }
async function view() { const w = mount(View); wrappers.push(w); await flushPromises(); return w }
async function check(w: ReturnType<typeof mount>) { await w.get('[data-testid="supply-inbox-check"]').trigger('click'); await flushPromises() }
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date', 'performance', 'setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] }); vi.setSystemTime(new Date('2026-12-07T10:00:00Z')); vi.resetAllMocks()
  page()
  vi.mocked(readProcurementManagement).mockImplementation(async id => state(id))
  vi.mocked(previewProcurementManagement).mockImplementation(async id => preview(id))
  vi.mocked(validProcurementManagementReconciliation).mockReturnValue(true)
  vi.mocked(validProcurementSupplyIssues).mockReturnValue(true)
})
afterEach(() => { wrappers.splice(0).forEach(w => w.unmount()); vi.useRealTimers() })

describe('bounded cross-product supply review', () => {
  it('loads only product metadata until explicitly reviewed, grouping the same reason without summing shared Key capacity', async () => {
    const w = await view()
    expect(list).toHaveBeenCalledWith(1, 20, { search: '', sort_by: 'name', sort_order: 'asc' }, { signal: expect.any(AbortSignal) })
    expect(readProcurementManagement).not.toHaveBeenCalled()
    expect(previewProcurementManagement).not.toHaveBeenCalled()
    await check(w)
    expect(w.findAll('[data-testid="supply-inbox-issue"]')).toHaveLength(1)
    expect(w.get('[data-testid="supply-inbox-issue"]').text()).toContain('"products":2,"scopes":2,"accounts":1,"models":1')
    expect(previewProcurementManagement).toHaveBeenCalledWith(2, 'saved', expect.any(AbortSignal))
    await w.get('[data-testid="supply-inbox-issue"]').findAll('button')[1]!.trigger('click')
    expect(w.emitted('inspect')).toEqual([[product(3)]])
  })
  it('preserves manual, inactive and invalid saved-scope modes without probing them or inventing a clean result', async () => {
    page([product(2), product(3, 'inactive'), product(4)])
    vi.mocked(readProcurementManagement).mockImplementation(async id => id === 2 ? { version: 1, mode: 'manual', group_id: 2, revision: 0, current_owned: 0, retained_owned: 0, manual_memberships: 1 } : { ...state(id), scope_state: 'invalid', scopes: undefined })
    const w = await view(); await check(w)
    expect(previewProcurementManagement).not.toHaveBeenCalled()
    expect(readProcurementManagement).toHaveBeenCalledTimes(2)
    expect(w.text()).toContain('states.manual'); expect(w.text()).toContain('states.inactive'); expect(w.text()).toContain('states.scope_missing')
    expect(w.get('[data-testid="supply-inbox-no-issues"]').text()).toContain('incomplete')
  })
  it('keeps only two product reads in flight and stops queued work on cancellation', async () => {
    page(Array.from({ length: 20 }, (_, i) => product(i + 1)))
    const finish: Array<() => void> = []
    vi.mocked(readProcurementManagement).mockImplementation(id => new Promise(resolve => finish.push(() => resolve(state(id)))))
    const w = await view(); await check(w)
    expect(readProcurementManagement).toHaveBeenCalledTimes(2)
    await w.get('[data-testid="supply-inbox-cancel"]').trigger('click')
    expect(vi.mocked(readProcurementManagement).mock.calls[0]![1]!.aborted).toBe(true)
    finish.forEach(done => done()); await flushPromises()
    expect(readProcurementManagement).toHaveBeenCalledTimes(2); expect(previewProcurementManagement).not.toHaveBeenCalled()
    expect(w.findAll('[data-testid="supply-inbox-issue"]')).toHaveLength(0)
    expect(w.text()).toContain('states.cancelled')
  })
  it('times out the batch and ignores a late original result without starting more products', async () => {
    let finish!: (value: ProcurementManagementPreview) => void
    vi.mocked(previewProcurementManagement).mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    const w = await view(); await check(w)
    await vi.advanceTimersByTimeAsync(30000); await flushPromises()
    expect(w.find('[data-testid="supply-inbox-cancel"]').exists()).toBe(false)
    expect(w.text()).toContain('states.timeout')
    finish(preview(2)); await flushPromises()
    expect(w.findAll('[data-testid="supply-inbox-issue"]')).toHaveLength(0)
  })
  it('expires each product independently and removes its contribution without extending the other snapshot', async () => {
    vi.mocked(previewProcurementManagement).mockImplementation(async id => {
      const value = preview(id)
      value.expires_at = new Date(Date.now() + (id === 2 ? 1000 : 20000)).toISOString()
      return value
    })
    const w = await view(); await check(w)
    expect(w.get('[data-testid="supply-inbox-issue"]').text()).toContain('"products":2')
    await vi.advanceTimersByTimeAsync(1100); await flushPromises()
    expect(w.get('[data-testid="supply-inbox-issue"]').text()).toContain('"products":1')
    expect(w.text()).toContain('states.expired')
    await vi.advanceTimersByTimeAsync(20000); await flushPromises()
    expect(w.findAll('[data-testid="supply-inbox-issue"]')).toHaveLength(0)
    expect(w.get('[data-testid="supply-inbox-no-issues"]').text()).toContain('incomplete')
  })
  it('does not prolong a review when the client wall clock moves backwards', async () => {
    const w = await view(); await check(w)
    vi.setSystemTime(new Date('2026-12-06T00:00:00Z'))
    await vi.advanceTimersByTimeAsync(21000); await flushPromises()
    expect(w.findAll('[data-testid="supply-inbox-issue"]')).toHaveLength(0)
    expect(w.text()).toContain('states.expired')
  })
  it.each(['bad-state', 'bad-review', 'old-summary', 'read-failure', 'preview-failure'])('marks %s unconfirmed while allowing other products to finish', async kind => {
    if (kind === 'bad-state') vi.mocked(readProcurementManagement).mockResolvedValueOnce({ ...state(2), group_id: 99 })
    if (kind === 'bad-review') vi.mocked(validProcurementManagementReconciliation).mockReturnValueOnce(false)
    if (kind === 'old-summary') vi.mocked(validProcurementSupplyIssues).mockReturnValueOnce(false)
    if (kind === 'read-failure') vi.mocked(readProcurementManagement).mockRejectedValueOnce(Error('read unavailable'))
    if (kind === 'preview-failure') vi.mocked(previewProcurementManagement).mockRejectedValueOnce({ status: 403 })
    const w = await view(); await check(w)
    expect(w.get('[data-testid="supply-inbox-summary"]').text()).toContain('"checked":1')
    expect(w.get('[data-testid="supply-inbox-issue"]').text()).toContain('"products":1')
    expect(w.text()).toMatch(/states\.(failed|unavailable)/)
  })
  it('clears old results on search, paginates the applied search and does not auto-review new pages', async () => {
    page([product(2)], 21)
    const w = await view(); await check(w)
    await w.get('#supply-inbox-search').setValue('find product')
    await w.get('form').trigger('submit'); await flushPromises()
    expect(w.findAll('[data-testid="supply-inbox-issue"]')).toHaveLength(0)
    await w.get('#supply-inbox-search').setValue('unsaved draft')
    await w.get('[data-testid="supply-inbox-next"]').trigger('click'); await flushPromises()
    expect(list).toHaveBeenLastCalledWith(2, 20, expect.objectContaining({ search: 'find product' }), expect.anything())
    expect(previewProcurementManagement).toHaveBeenCalledTimes(1)
  })
  it('withdraws results after a product-list failure and recovers through the same form', async () => {
    const w = await view(); await check(w)
    vi.mocked(list).mockRejectedValueOnce(Error('unavailable'))
    await w.get('form').trigger('submit'); await flushPromises()
    expect(w.findAll('[data-testid="supply-inbox-issue"]')).toHaveLength(0)
    expect(w.get('[data-testid="supply-inbox-list-error"]').exists()).toBe(true)
    await w.get('form').trigger('submit'); await flushPromises(); await check(w)
    expect(w.findAll('[data-testid="supply-inbox-issue"]')).toHaveLength(1)
  })
  it('does not call a page with no saved request scopes fully checked', async () => {
    vi.mocked(previewProcurementManagement).mockImplementation(async id => { const value = preview(id, true); value.current_supply!.scopes = []; return value })
    const w = await view(); await check(w)
    expect(w.get('[data-testid="supply-inbox-no-issues"]').text()).toContain('incomplete')
    expect(w.text()).toContain('states.no_scopes')
  })
  it('only calls a page free of listed issues when every product has a complete unexpired result', async () => {
    vi.mocked(previewProcurementManagement).mockImplementation(async id => preview(id, true))
    const w = await view(); await check(w)
    expect(w.get('[data-testid="supply-inbox-no-issues"]').text()).toContain('noIssues')
    await vi.advanceTimersByTimeAsync(21000)
    expect(w.get('[data-testid="supply-inbox-no-issues"]').text()).toContain('incomplete')
  })
  it('aborts its own reads and removes timers on unmount', async () => {
    vi.mocked(readProcurementManagement).mockImplementation(() => new Promise(() => {}))
    const w = await view(); await check(w)
    w.unmount()
    expect(vi.mocked(readProcurementManagement).mock.calls[0]![1]!.aborted).toBe(true)
    expect(vi.getTimerCount()).toBe(0)
  })
  it('deducts delivery waiting time from the original server deadline and does not renew expired evidence', () => {
    const value = preview(2), received = Date.now()
    expect(procurementSupplyReviewDeadline(value, 1000, received)).toBe(received + 19000)
    expect(procurementSupplyReviewDeadline(value, 30000, received)).toBe(received)
    value.read_completed_at = 'invalid'
    expect(procurementSupplyReviewDeadline(value, 10, received)).toBe(received)
  })
})
