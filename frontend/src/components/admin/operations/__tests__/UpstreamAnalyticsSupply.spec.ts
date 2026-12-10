import { mount, flushPromises } from '@vue/test-utils'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { readOperations, type OperationsSnapshot } from '@/api/admin/upstreamOperations'
import { getSupplyOverview, type SupplyOverview } from '@/api/admin/supplyOverview'
import UpstreamAnalytics from '../UpstreamAnalytics.vue'

vi.mock('@/api/admin/supplyOverview', async importOriginal => ({ ...(await importOriginal<typeof import('@/api/admin/supplyOverview')>()), getSupplyOverview: vi.fn() }))
vi.mock('@/api/admin/upstreamOperations', () => ({ readOperations: vi.fn() }))
vi.mock('@/api/admin/accounts', () => ({ getById: vi.fn() }))
vi.mock('@/api/admin/groups', () => ({ getAllIncludingInactive: vi.fn(), list: vi.fn() }))
vi.mock('@/api/admin/proxies', () => ({ getAll: vi.fn() }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('../SmartOpsNav.vue', () => ({ default: { template: '<nav />' } }))
vi.mock('../UpstreamLineCards.vue', () => ({ default: { template: '<section />' } }))
vi.mock('../ProcurementCatalogManager.vue', () => ({ default: { template: '<section />' } }))
vi.mock('../ProcurementSourceInventory.vue', () => ({ default: { template: '<section />' } }))
vi.mock('../ProcurementProductImpact.vue', () => ({ default: { template: '<section />' } }))
vi.mock('../ProcurementSupplyIssues.vue', () => ({ default: { template: '<section />' } }))
vi.mock('vue-i18n', async importOriginal => ({ ...(await importOriginal<typeof import('vue-i18n')>()), useI18n: () => ({ t: (key: string, values?: Record<string, unknown>) => values ? `${key} ${JSON.stringify(values)}` : key }) }))

const snapshot = { scope: {}, usage: { summary: {}, rows: [], accounts: [], members: [], total: 0, catalog: [] }, quality: { status: 'unsupported_scope' }, errors: { status: 'query_failed' } } as unknown as OperationsSnapshot
const overview: SupplyOverview = {
  dispatchable: false,
  observed_at: '2026-12-09T10:00:00Z',
  counts: { pending: 1, verifying: 2, sellable: 3, observing: 4, disabled: 5 },
  failed_product_ids: [7],
  lines: [{ platform: 'openai', min_rate: '0.05', max_rate: '0.1', unbounded: false, invalid: false, product_ids: [1], no_sources: true, rows: [
    { product_id: 1, account_id: 103, public_model: 'gpt-x', state: 'sellable', effective_rate: '0.07', valid_until: '2026-12-09T11:00:00Z' },
    { product_id: 1, account_id: 104, public_model: 'gpt-x', state: 'verifying', effective_rate: null, reason: 'qualified_membership_unconfirmed', valid_until: null }
  ] }]
}
const mountView = () => mount(UpstreamAnalytics, { props: { embedded: true }, global: { stubs: { teleport: true } } })

describe('supply overview section', () => {
  beforeEach(() => { vi.mocked(readOperations).mockResolvedValue(snapshot); vi.mocked(getSupplyOverview).mockReset() })

  it('renders five-state counts, lines and failed products', async () => {
    vi.mocked(getSupplyOverview).mockResolvedValue(overview)
    const w = mountView(); await flushPromises()
    for (const [state, n] of Object.entries(overview.counts)) expect(w.get(`[data-testid="supply-count-${state}"]`).text()).toBe(String(n))
    const line = w.get('[data-testid="supply-line"]')
    expect(line.text()).toContain('0.05–0.1')
    expect(line.text()).toContain('upstreamOps.supply.noSources')
    expect(w.findAll('[data-testid="supply-row"]')).toHaveLength(2)
    expect(w.get('[data-testid="supply-failed"]').text()).toContain('7')
    w.unmount()
  })

  it('opens the drawer with the row reason and closes it', async () => {
    vi.mocked(getSupplyOverview).mockResolvedValue(overview)
    const w = mountView(); await flushPromises()
    expect(w.find('[data-testid="supply-drawer"]').exists()).toBe(false)
    await w.findAll('[data-testid="supply-row"]')[1].trigger('click')
    const drawer = w.get('[data-testid="supply-drawer"]')
    expect(drawer.text()).toContain('qualified_membership_unconfirmed')
    expect(drawer.text()).toContain('upstreamOps.supply.states.verifying')
    await w.findAll('[data-testid="supply-row"]')[0].trigger('click')
    expect(w.get('[data-testid="supply-drawer"]').text()).toContain('upstreamOps.supply.noReason')
    w.unmount()
  })

  it('shows a load error without hiding the rest of the page', async () => {
    vi.mocked(getSupplyOverview).mockRejectedValue(new Error('private'))
    const w = mountView(); await flushPromises()
    const section = w.get('[data-testid="supply-overview"]')
    expect(section.text()).toContain('upstreamOps.supply.loadFailed')
    expect(section.text()).not.toContain('private')
    expect(w.find('[data-testid="workbench-overview"]').exists()).toBe(true)
    w.unmount()
  })
})

describe('diagnostic disclosure', () => {
  beforeEach(() => { vi.mocked(readOperations).mockResolvedValue(snapshot); vi.mocked(getSupplyOverview).mockResolvedValue(overview) })

  it('keeps detailed diagnostics collapsed until requested', async () => {
    const w = mountView(); await flushPromises()
    const diagnostics = w.get('[data-testid="operations-diagnostics"]')
    expect(diagnostics.element.tagName).toBe('DETAILS')
    expect((diagnostics.element as HTMLDetailsElement).open).toBe(false)
    await diagnostics.get('summary').trigger('click')
    expect((diagnostics.element as HTMLDetailsElement).open).toBe(true)
    w.unmount()
  })
})
