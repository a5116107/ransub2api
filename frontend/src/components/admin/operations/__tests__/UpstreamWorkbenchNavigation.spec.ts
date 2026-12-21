import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'
import Workbench from '../UpstreamAnalytics.vue'
import { readOperations } from '@/api/admin/upstreamOperations'
import { getSupplyOverview, type SupplyOverview } from '@/api/admin/supplyOverview'
import { getById } from '@/api/admin/groups'

vi.mock('vue-i18n', async original => ({ ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string, values?: Record<string, number>) => key === 'upstreamOps.supply.sourceVerified' ? `${values?.site}/${values?.group}` : key === 'upstreamOps.supply.total' ? `${values?.count}/${values?.total}` : key }) }))
vi.mock('@/api/admin/upstreamOperations', () => ({ readOperations: vi.fn() }))
vi.mock('@/api/admin/supplyOverview', async original => ({ ...await original<typeof import('@/api/admin/supplyOverview')>(), getSupplyOverview: vi.fn() }))
vi.mock('@/api/admin/groups', () => ({ getById: vi.fn() }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: defineComponent({ template: '<main><slot /></main>' }) }))
vi.mock('../SmartOpsNav.vue', () => ({ default: defineComponent({ template: '<nav />' }) }))
vi.mock('../ChannelConfiguration.vue', () => ({ default: defineComponent({ template: '<section data-testid="configuration"><input data-testid="config-draft" /></section>' }) }))
vi.mock('../ProcurementSourceInventory.vue', () => ({ default: defineComponent({ template: '<section data-testid="inventory" />' }) }))
vi.mock('../ProcurementProductImpact.vue', () => ({ default: defineComponent({ props: ['initialProduct'], template: '<section id="product-impact-title">{{ initialProduct?.name }}</section>' }) }))
vi.mock('../ProcurementCatalogManager.vue', () => ({ default: defineComponent({ template: '<section />' }) }))
vi.mock('../ProcurementSupplyIssues.vue', () => ({ default: defineComponent({ template: '<section />' }) }))
const wrappers: ReturnType<typeof mount>[] = []
beforeEach(() => { vi.resetAllMocks(); vi.mocked(readOperations).mockResolvedValue({ scope: {}, usage: { summary: {}, members: [], rows: [], accounts: [], catalog: [] }, quality: { status: 'unsupported_scope' }, errors: { status: 'unsupported_scope' } } as never) })
afterEach(() => wrappers.splice(0).forEach(w => w.unmount()))
async function open(url: string) {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/admin/upstream-overview', component: Workbench }, { path: '/admin/accounts', component: { template: '<div />' } }] })
  await router.push(url)
  const w = mount(RouterView, { attachTo: document.body, global: { plugins: [router] } }); wrappers.push(w)
  await vi.waitFor(() => expect(w.find('[data-testid="workbench-nav"]').exists()).toBe(true)); await flushPromises()
  return { router, w }
}
describe('single workbench view navigation', () => {
  const product = { id: 2, name: 'OpenAI', platform: 'openai', rate_multiplier: 0.2, downstream: 'key', management: 'manual', has_saved_scopes: false, profit_control_enabled: false, bound_accounts: 3, enabled_accounts: 3 } as const
  const roster: SupplyOverview = { dispatchable: false, observed_at: '2026-12-21T10:00:00Z', counts: { pending: 0, verifying: 0, sellable: 0, observing: 0, disabled: 0 }, lines: [], products: [
    product, { ...product, id: 1, name: 'Claude', platform: 'anthropic', enabled_accounts: 1, bound_accounts: 1 },
    { ...product, id: 3, name: 'Gemini', platform: 'gemini', enabled_accounts: 0, bound_accounts: 0 }
  ] }
  it('opens sales first without reports, prioritizes missing supply and inspects the exact product', async () => {
    vi.mocked(getSupplyOverview).mockResolvedValue(structuredClone(roster))
    vi.mocked(getById).mockResolvedValue({ ...product, status: 'active' } as never)
    const { w, router } = await open('/admin/upstream-overview')
    expect(readOperations).not.toHaveBeenCalled()
    expect(w.find('[data-testid="inventory"]').exists()).toBe(false)
    expect(w.get('[data-testid="workbench-accounts"]').attributes('href')).toBe('/admin/accounts')
    expect(w.findAll('[data-testid="supply-product"]').map(row => row.get('strong').text())).toEqual(['Gemini', 'Claude', 'OpenAI'])
    expect(w.text()).toContain('upstreamOps.supply.noAccounts')
    expect(w.text()).toContain('upstreamOps.supply.single')
    expect(w.text()).toContain('upstreamOps.supply.modes.manual')
    expect(w.find('[data-testid="supply-counts"]').exists()).toBe(false)
    expect(getById).not.toHaveBeenCalled()
    await w.get('[data-testid="inspect-product-2"]').trigger('click'); await flushPromises()
    expect(getById).toHaveBeenCalledWith(2, expect.any(AbortSignal))
    expect(w.get('#product-impact-title').text()).toBe('OpenAI')
    expect(router.currentRoute.value.query.view).toBe('products')
    expect(readOperations).not.toHaveBeenCalled()
    router.back(); await vi.waitFor(() => expect(w.findAll('[data-testid="supply-product"]')).toHaveLength(3))
    expect(getSupplyOverview).toHaveBeenCalledTimes(2)
  })
  it('does not substitute a different product or navigate on a late detail response', async () => {
    vi.mocked(getSupplyOverview).mockResolvedValue(structuredClone(roster))
    vi.mocked(getById).mockResolvedValueOnce({ ...product, id: 5, status: 'active' } as never)
    const { w } = await open('/admin/upstream-overview?view=overview')
    await w.get('[data-testid="inspect-product-2"]').trigger('click'); await flushPromises()
    expect(w.text()).toContain('upstreamOps.supply.lookupFailed')
    let finish!: () => void
    vi.mocked(getById).mockReturnValueOnce(new Promise(resolve => { finish = () => resolve({ ...product, status: 'active' } as never) }))
    await w.get('[data-testid="inspect-product-2"]').trigger('click')
    await w.get('[data-testid="workbench-tab-inventory"]').trigger('click'); await flushPromises()
    finish(); await flushPromises()
    expect(w.find('[data-testid="inventory"]').exists()).toBe(true)
    expect(readOperations).not.toHaveBeenCalled()
  })
  it('cold-opens configuration without overview calls, restores filters, and survives back/forward', async () => {
    const { router, w } = await open('/admin/upstream-overview?view=configuration&channel_id=7&panel=profit#profit-heading')
    await vi.waitFor(() => expect(w.find('[data-testid="configuration"]').exists()).toBe(true))
    expect(readOperations).not.toHaveBeenCalled()
    expect(w.find('[data-testid="refresh-operations"]').exists()).toBe(false)
    await w.get('[data-testid="workbench-tab-inventory"]').trigger('click'); await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ view: 'inventory', channel_id: '7', panel: 'profit' })
    expect(router.currentRoute.value.hash).toBe('#profit-heading')
    expect(w.find('[data-testid="configuration"]').exists()).toBe(false)
    router.back(); await vi.waitFor(() => expect(w.find('[data-testid="configuration"]').exists()).toBe(true))
    expect(router.currentRoute.value.query.view).toBe('configuration')
    router.forward(); await vi.waitFor(() => expect(w.find('[data-testid="inventory"]').exists()).toBe(true))
  })
  it('keeps explicit all free of configuration and cancels a pending report when settings opens', async () => {
    let deliver!: (value: unknown) => void
    vi.mocked(readOperations).mockImplementationOnce(() => new Promise(resolve => { deliver = resolve as typeof deliver }))
    const { w } = await open('/admin/upstream-overview?view=all')
    const signal = vi.mocked(readOperations).mock.calls[0]![1]!
    expect(w.find('[data-testid="configuration"]').exists()).toBe(false)
    await w.get('[data-testid="workbench-tab-configuration"]').trigger('click'); await flushPromises()
    expect(signal.aborted).toBe(true)
    deliver({ usage: { summary: { requests: 999 } } }); await flushPromises()
    expect(w.find('[data-testid="workbench-overview"]').exists()).toBe(false)
    expect(w.text()).not.toContain('999')
  })

  const many = (): SupplyOverview => ({ ...roster, failed_product_ids: [21], products: Array.from({ length: 45 }, (_, i) => ({
    ...product, id: i + 1, name: `Sale ${i + 1}`, has_saved_scopes: true, management: 'review',
    review: { scopes: 1, qualified: 0, expires_at: '2026-12-21T10:02:00Z', issues: [{ state: 'failed', kind: 'price', scope_indices: [0] }] },
    risks: { partial: false, observed_at: roster.observed_at, usage_since: '2026-12-14T10:00:00Z', judge_rules: 0, conflict_rules: 0, rebound_rules: 0,
      models: [{ model: 'alpha', requests: 1, promised: true, supported: 3, planned: 3 }],
      rates: [1,2,3].map(k => ({ account_id: 1000 + 3*i + k, name: `Source ${k}`, saved: .1, effective: .1, quote: .1 })),
      price: { ceiling: .17, lowest_ceiling: .17, excluded: 0, excluded_at_lowest: 0 } }
  })) })
  it('rejects duplicate, inconsistent and uncovered reviews without losing the sales roster', async () => {
    const data = many(), rows = data.products!.slice(0, 6)
    data.products = rows
    rows[0]!.review!.issues[0]!.scope_indices = [0, 0]
    rows[1]!.review!.issues.push({ state: 'failed', kind: 'price', scope_indices: [0] })
    rows[2]!.review!.qualified = 1
    rows[3]!.review!.scopes = 2
    rows[4]!.review!.issues.push({ state: 'pending', kind: 'key_capacity_unknown', scope_indices: [0] })
    rows[5]!.review!.issues.push({ state: 'pending', kind: 'availability', scope_indices: [0] })
    vi.mocked(getSupplyOverview).mockResolvedValue(data)
    const { w } = await open('/admin/upstream-overview?view=issues')
    expect(w.findAll('[data-testid="supply-product"]')).toHaveLength(6)
    const filter = w.get('[data-testid="issue-filter"]').text()
    expect(filter).toContain('reviewUnknown (5)')
    expect(filter).toContain('price (1)')
    expect(filter).toContain('availability (1)')
  })
  it('leads with the selected problem, not an unrelated warning, and keeps other causes in the details', async () => {
    const data = many(); data.products = data.products!.slice(0, 1)
    data.products[0]!.risks!.judge_rules = 17
    vi.mocked(getSupplyOverview).mockResolvedValue(data)
    const { w } = await open('/admin/upstream-overview?view=issues')
    const filter = w.get('[data-testid="issue-filter"]')
    await filter.setValue('judges')
    expect(w.get('[data-testid="main-concern"]').text()).toContain('supply.judges')
    expect(w.get('[data-testid="supply-facts-1"]').text()).toContain('kinds.price')
    await filter.setValue('')
    expect(w.get('[data-testid="main-concern"]').text()).toContain('kinds.price')
  })
  it('counts all 45 products, isolates a middle timeout, filters before paging and retains totals', async () => {
    vi.mocked(getSupplyOverview).mockResolvedValue(many())
    const { w } = await open('/admin/upstream-overview?view=issues')
    expect(w.get('[data-testid="global-count"]').text()).toBe('45/45')
    expect(w.get('[data-testid="global-partial"]').exists()).toBe(true)
    expect(w.findAll('[data-testid="supply-product"]')).toHaveLength(20)
    const filter = w.get('[data-testid="issue-filter"]')
    expect(filter.text()).toContain('price (44)')
    expect(filter.text()).toContain('reviewFailed (1)')
    await w.get('[data-testid="next-products"]').trigger('click')
    expect(w.findAll('[data-testid="supply-product"]')[0]!.text()).toContain('reviewFailed')
    await filter.setValue('reviewFailed')
    expect(w.findAll('[data-testid="supply-product"]')).toHaveLength(1)
    expect(w.get('strong').text()).toBe('Sale 21')
    await filter.setValue('failed:price')
    for (let i = 0; i < 2; i++) await w.get('[data-testid="next-products"]').trigger('click')
    expect(w.findAll('[data-testid="supply-product"]')).toHaveLength(4)
    await w.get('input[type="search"]').setValue('Sale 45')
    expect(w.get('strong').text()).toBe('Sale 45')
    expect(w.get('[data-testid="global-count"]').text()).toBe('45/45')
    expect(readOperations).not.toHaveBeenCalled()
    expect(getSupplyOverview).toHaveBeenCalledTimes(1)
  })
  it('returns to the same account in the second page with search, cause and keyboard focus', async () => {
    vi.mocked(getSupplyOverview).mockResolvedValue(many())
    const { w, router } = await open('/admin/upstream-overview?view=issues')
    await w.get('input[type="search"]').setValue('Sale')
    await w.get('[data-testid="issue-filter"]').setValue('failed:price')
    await w.get('[data-testid="next-products"]').trigger('click')
    const link = w.get('#account-22-1064')
    expect(link.attributes('href')).toBe('/admin/accounts?account_id=1064&group_id=22')
    await link.trigger('click'); await flushPromises()
    expect(router.currentRoute.value.fullPath).toBe('/admin/accounts?account_id=1064&group_id=22')
    expect(router.options.history.state.fromOperations).toBe(true)
    router.back(); await vi.waitFor(() => expect(w.find('#account-22-1064').exists()).toBe(true))
    expect((w.get('input[type="search"]').element as HTMLInputElement).value).toBe('Sale')
    expect((w.get('[data-testid="issue-filter"]').element as HTMLSelectElement).value).toBe('failed:price')
    expect(w.get('[data-testid="supply-facts-22"]').attributes('open')).toBeDefined()
    expect(document.activeElement?.id).toBe('account-22-1064')
    expect(getSupplyOverview).toHaveBeenCalledTimes(2)
  })
  it('does not publish clean coverage for a missing, duplicate, invalid or expired result; retry replaces it', async () => {
    const invalid = many()
    invalid.products![0]!.risks!.rates.length = 0
    invalid.products![1]!.review!.expires_at = roster.observed_at
    vi.mocked(getSupplyOverview).mockResolvedValueOnce({ ...roster, products: undefined })
      .mockResolvedValueOnce({ ...roster, products: [product, product] }).mockResolvedValueOnce(invalid)
      .mockRejectedValueOnce(new Error('sensitive-error')).mockResolvedValueOnce({ ...roster, products: [] })
    const { w } = await open('/admin/upstream-overview?view=issues')
    const refresh = async () => { await w.get('[data-testid="refresh-operations"]').trigger('click'); await flushPromises() }
    expect(w.text()).toContain('upstreamOps.supply.partial')
    await refresh(); expect(w.text()).toContain('upstreamOps.supply.partial')
    await refresh(); expect(w.text()).toContain('upstreamOps.supply.riskUnknown'); expect(w.text()).toContain('upstreamOps.supply.reviewUnknown')
    await refresh(); expect(w.text()).toContain('upstreamOps.supply.loadFailed'); expect(w.text()).not.toContain('sensitive-error')
    expect(w.find('[data-testid="global-count"]').exists()).toBe(false)
    await refresh(); expect(w.text()).toContain('upstreamOps.supply.empty')
  })
  it('only shows the supplier of the latest usage with a verified, exact group reference', async () => {
    const data = many()
    const rows = data.products!
    const source = { status: 'verified', provider_id: '7', provider_name: 'Verified site', supplier_group_id: '9007199254740993',
      account_id: 1001, model: 'alpha', observed_at: '2026-12-21T09:59:00Z' } as const
    const risk = (index: number) => rows[index]!.risks!
    risk(0).last_source = source
    risk(1).last_source = { ...source, status: 'conflict' }
    risk(2).last_source = { ...source, status: 'pending' }
    risk(3).last_source = { ...source, supplier_group_id: 42 as never }
    risk(4).last_source = { ...source, observed_at: '2026-12-21T10:01:00Z' }
    risk(5).last_source = null
    risk(5).models[0]!.requests = 0
    risk(6).last_source = null
    rows[7]!.profit_control_enabled = true
    for (const n of [7, 8]) Object.assign(risk(n).price!, { excluded: 3, excluded_at_lowest: 3 })
    vi.mocked(getSupplyOverview).mockResolvedValue(data)
    const { w } = await open('/admin/upstream-overview')
    const sources = w.findAll('[data-testid="last-source"]').map(row => row.text())
    expect(sources[0]).toContain('Verified site/9007199254740993')
    expect(sources[1]).toContain('sourceConflict')
    for (const n of [2, 3, 4, 6, 7]) expect(sources[n]).toContain('sourcePending')
    expect(sources[5]).toContain('noUsage')
    expect(sources.slice(1).join('')).not.toContain('Verified site')
    expect(w.text()).toContain('protectedNone')
    expect(w.text()).toContain('allExcluded')
  })
  it('revokes stale and malformed targets when the product changes without changing the tab', async () => {
    let finish!: () => void
    vi.mocked(getById).mockReturnValueOnce(new Promise(resolve => { finish = () => resolve({ ...product, status: 'active' } as never) }))
      .mockResolvedValueOnce({ ...product, id: 3, status: 'active', name: 'Exact three' } as never)
    const { w, router } = await open('/admin/upstream-overview?view=products&product_id=2')
    await router.push('/admin/upstream-overview?view=products&product_id=3'); await flushPromises()
    expect(vi.mocked(getById).mock.calls[0]![1]?.aborted).toBe(true)
    finish(); await flushPromises()
    expect(w.get('#product-impact-title').text()).toBe('Exact three')
    await router.push('/admin/upstream-overview?view=products&product_id=3&product_id=2'); await flushPromises()
    expect(w.get('#product-impact-title').text()).toBe('')
    expect(w.get('[role="alert"]').text()).toContain('lookupFailed')
    expect(getById).toHaveBeenCalledTimes(2)
  })
  it('reopens exactly the product requested by a saved link', async () => {
    vi.mocked(getById).mockResolvedValue({ ...product, status: 'active' } as never)
    const { w } = await open('/admin/upstream-overview?view=products&product_id=2')
    expect(getById).toHaveBeenCalledWith(2, expect.any(AbortSignal))
    expect(w.get('#product-impact-title').text()).toBe('OpenAI')
    expect(getSupplyOverview).not.toHaveBeenCalled()
    expect(readOperations).not.toHaveBeenCalled()
  })
})
