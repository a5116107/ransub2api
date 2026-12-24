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

const snapshot = { scope: {}, usage: { summary: {}, rows: [], accounts: [], members: [], total: 0, catalog: [] }, source_usage: { status: 'ready', data: { version: 1, source: 'usage_logs', total: 0, rows: [] }, queried_at: '2026-12-11T00:00:00Z' }, quality: { status: 'unsupported_scope' }, errors: { status: 'query_failed' } } as unknown as OperationsSnapshot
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

  it('withdraws expired lines and an open drawer, then reloads fresh evidence', async () => {
    vi.useFakeTimers()
    let clock = 100
    const now = vi.spyOn(performance, 'now').mockImplementation(() => clock)
    const next = structuredClone(overview)
    next.lines[0]!.rows[0]!.valid_until = '2026-12-09T10:00:01Z'
    vi.mocked(getSupplyOverview).mockResolvedValueOnce(next).mockResolvedValueOnce(overview).mockRejectedValueOnce(new Error('failed'))
    const w = mountView()
    try {
      await flushPromises(); await w.get('[data-testid="supply-row"]').trigger('click')
      expect(w.find('[data-testid="supply-drawer"]').exists()).toBe(true)
      clock += 1500
      await vi.advanceTimersByTimeAsync(1500)
      expect(w.find('[data-testid="supply-counts"]').exists()).toBe(false)
      expect(w.find('[data-testid="supply-drawer"]').exists()).toBe(false)
      await w.get('[data-testid="refresh-operations"]').trigger('click'); await flushPromises()
      await w.get('[data-testid="supply-row"]').trigger('click')
      await w.get('[data-testid="refresh-operations"]').trigger('click'); await flushPromises()
      expect(w.find('[data-testid="supply-drawer"]').exists()).toBe(false)
      expect(w.text()).toContain('upstreamOps.supply.loadFailed')
    } finally { w.unmount(); now.mockRestore(); vi.useRealTimers() }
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

describe('admin source usage section', () => {
  beforeEach(() => { vi.mocked(getSupplyOverview).mockResolvedValue(overview) })

  it('shows request-time source/model/tier records and shares snapshot pagination', async () => {
    vi.mocked(readOperations).mockResolvedValue({ ...snapshot, source_usage: {
      status: 'ready', queried_at: '2026-12-11T00:00:00Z', data: {
        version: 1, source: 'usage_logs', account_name_scope: 'current_account_metadata_not_request_time_snapshot',
        supplier_mapping_scope: 'not_recorded_in_usage_logs; no_historical_inference',
        request_scope: 'usage_log_records_not_successful_delivery_count', total: 25,
        rows: [{ account_id: 103, account_current_name: 'Current source', requested_model: null, upstream_model: null, service_tier: null,
          requests: 2, input_tokens: 200, output_tokens: 80, cache_creation_tokens: 5, cache_read_tokens: 30,
          unknown_requested_model_requests: 2, unknown_upstream_model_requests: 2, unknown_service_tier_requests: 2,
          latest_sample_at: '2026-12-10T23:00:00Z' }]
      }
    } } as unknown as OperationsSnapshot)
    const w = mountView(); await flushPromises()
    const section = w.get('[data-testid="upstream-source-usage"]')
    expect(section.text()).toContain('upstreamOps.sourceUsage.title')
    expect(section.text()).toContain('Current source #103')
    expect(section.text()).toContain('upstreamOps.unknown')
    expect(section.text()).toContain('upstreamOps.sourceUsage.unknownRows')
    expect(w.get('[data-testid="source-usage-supplier-group"]').text()).toBe('upstreamOps.sourceUsage.groupPending')
    expect(section.text()).toContain('200')
    expect(section.text()).toContain('30')
    expect(section.text()).toContain('upstreamOps.sourceUsage.scope')
    expect(w.get('[data-testid="source-usage-pagination"]').text()).toContain('upstreamOps.sourceUsage.page')
    expect(w.get('[data-testid="source-usage-table"]').element.parentElement?.getAttribute('tabindex')).toBe('0')
    expect(w.get('[data-testid="source-usage-table"]').element.parentElement?.getAttribute('aria-label')).toBe('upstreamOps.sourceUsage.table')
    expect(w.get('[data-testid="operations-next"]').attributes('disabled')).toBeUndefined()
    await w.get('[data-testid="operations-next"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(readOperations)).toHaveBeenLastCalledWith(expect.objectContaining({ page: 2 }), expect.anything())
    w.unmount()
  })

  it('qualifies group numbers by site, and never renders stale conflicting group IDs', async () => {
    const row = { account_id: 103, account_current_name: null, requested_model: 'public-model', upstream_model: 'wire-model', service_tier: null,
      requests: 1, input_tokens: 20, output_tokens: 8, cache_creation_tokens: 0, cache_read_tokens: 0,
      unknown_requested_model_requests: 0, unknown_upstream_model_requests: 0, unknown_service_tier_requests: 1,
      latest_sample_at: null, supplier_group_id: '9007199254740993' }
    const data = { version: 2, source: 'usage_logs', account_name_scope: 'current_account_metadata_not_request_time_snapshot',
      supplier_mapping_scope: 'reconciled_sub2api_usage_receipts_only', request_scope: 'usage_log_records_not_successful_delivery_count',
      total: 4, rows: [
        { ...row, supplier_group_status: 'verified' as const, supplier_provider_id: '3', supplier_site_ref: 'a'.repeat(64), supplier_current_name: 'Current supplier' },
        { ...row, supplier_group_status: 'verified' as const, supplier_provider_id: '3', supplier_site_ref: 'b'.repeat(64), supplier_current_name: null },
        { ...row, supplier_group_status: 'conflict' as const, supplier_provider_id: '3', supplier_site_ref: 'c'.repeat(64), supplier_current_name: 'Do not show' },
        { ...row, supplier_group_status: 'verified' as const, supplier_site_ref: null }
      ] }
    vi.mocked(readOperations).mockResolvedValue({ ...snapshot, source_usage: { status: 'ready', queried_at: '2026-12-11T00:00:00Z', data } })
    const w = mountView(); await flushPromises()
    const groups = w.findAll('[data-testid="source-usage-supplier-group"]')
    expect(groups.map(el => el.text())).toEqual([
      expect.stringMatching(/groupNumber .*9007199254740993.*siteName .*Current supplier/),
      expect.stringMatching(/groupNumber .*9007199254740993.*historicalSite .*bbbbbbbbbbbb/),
      'upstreamOps.sourceUsage.groupConflict',
      'upstreamOps.sourceUsage.groupPending'
    ])
    w.unmount()
  })

  it('keeps a source-usage query failure separate from other overview data', async () => {
    vi.mocked(readOperations).mockResolvedValue({ ...snapshot, source_usage: {
      status: 'query_failed', error: 'private database detail', data: null, queried_at: '2026-12-11T00:00:00Z'
    } } as unknown as OperationsSnapshot)
    const w = mountView(); await flushPromises()
    const section = w.get('[data-testid="upstream-source-usage"]')
    expect(section.text()).toContain('upstreamOps.queryFailed')
    expect(section.text()).not.toContain('private database detail')
    expect(w.find('[data-testid="workbench-overview"]').exists()).toBe(true)
    w.unmount()
  })

  it('treats a missing source-usage section as unavailable on older services', async () => {
    vi.mocked(readOperations).mockResolvedValue({ ...snapshot, source_usage: undefined } as unknown as OperationsSnapshot)
    const w = mountView(); await flushPromises()
    const section = w.get('[data-testid="upstream-source-usage"]')
    expect(section.text()).toContain('upstreamOps.sourceUsage.unavailable')
    expect(section.find('[data-testid="source-usage-pagination"]').exists()).toBe(false)
    expect(section.find('[data-testid="source-usage-table"]').exists()).toBe(false)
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
