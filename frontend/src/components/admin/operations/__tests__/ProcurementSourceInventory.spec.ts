import { smartToolVisibility } from '@/utils/smartOpsSidebar'
import { createMemoryHistory, createRouter } from 'vue-router'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, ref } from 'vue'
import Inventory from '../ProcurementSourceInventory.vue'
import { journeyOwner } from '@/router/upstreamWorkbench'
import { listProcurementSources, reviewProcurementRegistration, createProcurementSource, getProcurementSource, setProcurementSourceEnabled, deleteProcurementSource, getUpstreamGroupCatalog, readProcurementSourceMonitoring, sourceMonitoringCommand, validProcurementUnitQuote, type ProcurementSourceMapping, type ProcurementSourcePage, type UpstreamGroupCatalogView } from '@/api/admin/procurementSources'
import { list as listGroups } from '@/api/admin/groups'
import { list as listAccounts, update as updateAccount } from '@/api/admin/accounts'

vi.mock('vue-i18n', async importOriginal => ({ ...(await importOriginal<typeof import('vue-i18n')>()), useI18n: () => ({ t: (key: string) => key, locale: ref('en') }) }))
vi.mock('@/api/admin/procurementSources', async original => ({ ...(await original<typeof import('@/api/admin/procurementSources')>()), listProcurementSources: vi.fn(), reviewProcurementRegistration: vi.fn(), createProcurementSource: vi.fn(), getProcurementSource: vi.fn(), setProcurementSourceEnabled: vi.fn(), deleteProcurementSource: vi.fn(), getUpstreamGroupCatalog: vi.fn(), readProcurementSourceMonitoring: vi.fn() }))
vi.mock('@/api/admin/groups', () => ({ list: vi.fn() }))
vi.mock('@/api/admin/accounts', () => ({ list: vi.fn(), update: vi.fn() }))
const row = (): ProcurementSourceMapping => ({
  id: 1, site_id: 2, site_code: 'supplier-a', site_name: 'Supplier A', site_revision: 2, platform: 'openai',
  source_group_id: 3, source_group_enabled: true, source_group_revision: 2, external_group_id: 'remote-0042', external_group_name: 'Purchase A',
  local_group_id: 7, local_group_name: 'Local source', local_group_platform: 'openai', local_group_status: 'active', local_group_deleted: false,
  account_id: 9, account_name: 'Route A', account_platform: 'openai', account_status: 'active', account_deleted: false, in_local_group: true,
  enabled: true, revision: 1, updated_at: '2026-11-28T00:00:00Z', conclusion: 'pending_verification', reasons: ['fixed_group_selection_unverified'],
  route_identity: 'current', source_identity: 'declared', fixed_group_selection: 'unverified', dispatchable: false
})
const page = (): ProcurementSourcePage => ({ version: 1, observed_at: '2026-11-28T00:00:00Z', page: 1, page_size: 20, total: 1, items: [row()] })
const quotation = (): UpstreamGroupCatalogView => ({ version: 1, account_id: 9, platform: 'openai', user_id: 7, observed_at: '2026-11-28T00:00:00Z', catalog: {
  version: 1, provider: 'new_api', scope: 'management_user', status: 'ok', attempted_at: '2026-11-28T00:00:00Z', received_at: '2026-11-28T00:00:00Z', fresh_until: '2026-11-28T01:00:00Z',
  groups: [{ id: 'vip', name: 'My VIP', personal_rate: 0, public_rate: 1 }], changes: []
}, impact: { sources: [{ id: 1, name: 'Supplier / VIP' }], products: [{ id: 2, name: 'Product A' }], truncated: false } })
function evidencePage(): ProcurementSourcePage {
  const next = page()
  next.items[0]!.external_group_id = 'vip'
  next.items[0]!.evidence = { version: 1, assessed_at: '2026-11-28T00:01:00Z',
    selection: { status: 'supplier_declared', source: 'new_api.management', group_id: 'vip', observed_at: '2026-11-28T00:00:00Z', expires_at: '2026-11-28T01:00:00Z' },
    models: { status: 'declared', source: 'new_api.pricing', source_version: 'fixture-1', observed_at: '2026-11-28T00:00:00Z', expires_at: '2026-11-28T00:10:00Z', entries: [
      { model: 'gpt-fixture', protocol: 'responses_http', service_tier: 'unspecified', reasoning_effort: 'high', context: 'all', group_rate_applies: true, conclusion: 'covered' },
      { model: 'gpt-fixture', protocol: 'responses_http', service_tier: 'priority', reasoning_effort: 'high', context: 'all', group_rate_applies: false, conclusion: 'excluded' }
    ] }
  }
  return next
}
function pricedPage(): ProcurementSourcePage {
  const next = evidencePage(), e = next.items[0]!.evidence!
  next.observed_at = e.assessed_at
  e.selection.effective_group_rate = 0.5
  e.models.entries[0]!.unit_quote = { version: 1, status: 'partial', currency: 'USD', unit: 'per_1m_tokens_base_context', baseline_hash: 'b'.repeat(64), catalog_updated_at: '2026-11-28T00:00:00Z', expires_at: '2026-11-28T00:10:00Z', effective_group_rate: .5,
    components: [{ code: 'input', status: 'estimated', amount: 1 }, { code: 'output', status: 'estimated', amount: 5 }, { code: 'cache_read', status: 'estimated', amount: 0 }, { code: 'cache_write', status: 'not_declared', amount: null }], pending: ['supplier_baseline_unverified', 'supplier_components_unverified', 'other_components_unreviewed'] }
  return next
}
const SelectStub = defineComponent({
  props: ['modelValue', 'options', 'id', 'disabled'], emits: ['update:modelValue', 'open', 'search'],
  template: '<select :id="id" :value="modelValue" :disabled="disabled" @focus="$emit(\'open\')" @change="$emit(\'update:modelValue\', Number($event.target.value))"><option value="0"></option><option v-for="option in options" :key="option.value" :value="option.value">{{ option.label }}</option></select>'
})
const Confirmation = defineComponent({ props: ['show'], emits: ['confirm', 'cancel'], template: '<div v-if="show"><button data-testid="confirm-source" @click="$emit(\'confirm\')">Confirm</button></div>' })
const review = { account_id: 9, local_group_id: 7, platform: 'openai', action: 'declare' as const, mixed: false, version_key: 'a'.repeat(64) }
const wrappers: ReturnType<typeof mount>[] = []
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listProcurementSources).mockResolvedValue(page())
  vi.mocked(createProcurementSource).mockResolvedValue(row())
  vi.mocked(getProcurementSource).mockResolvedValue(row())
  vi.mocked(listGroups).mockResolvedValue({ items: [{ id: 7, name: 'Local source', platform: 'openai' }], total: 1 } as never)
  vi.mocked(listAccounts).mockResolvedValue({ items: [{ id: 9, name: 'Route A', platform: 'openai' }], total: 1 } as never)
  vi.mocked(reviewProcurementRegistration).mockResolvedValue(review)
})
afterEach(() => { wrappers.splice(0).forEach(wrapper => wrapper.unmount()); vi.restoreAllMocks(); vi.useRealTimers() })
async function view(visible: (path: string) => boolean = () => true) {
  const w = mount(Inventory, { attachTo: document.body, global: { provide: { [smartToolVisibility]: visible }, stubs: { Select: SelectStub, ConfirmDialog: Confirmation } } })
  wrappers.push(w)
  ;(w.element as HTMLDetailsElement).open = true
  await w.trigger('toggle'); await flushPromises()
  return w
}
async function draft(w: ReturnType<typeof mount>) {
  await w.findAll('button').find(button => button.text() === 'upstreamOps.sources.register')!.trigger('click'); await flushPromises()
  await w.get('[data-testid="source-site-name"]').setValue('Supplier A')
  await w.get('[data-testid="source-site-code"]').setValue('supplier-a')
  await w.get('#source-account').trigger('focus'); await flushPromises()
  await w.get('#source-account').setValue('9'); await flushPromises()
  await w.get('[data-testid="source-external-id"]').setValue('remote-0042')
  await w.get('[data-testid="source-external-name"]').setValue('Purchase A')
  await w.get('#source-local-group').setValue('7'); await flushPromises()
  await w.get('[data-testid="source-consent"]').setValue(true)
}

describe('source registration in the existing operations page', () => {
  it('restores source filters and the precise row, without reading quotes or submitting changes', async () => {
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/admin/upstream-overview', component: Inventory }] })
    await router.push({ path: '/admin/upstream-overview', state: { supplyPosition: { source: 1, account: 9, search: 'Supplier', platform: 'openai', page: 2 } } })
    vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), page: 2, total: 21 })
    const w = mount(Inventory, { attachTo: document.body, global: { plugins: [router], stubs: { Select: SelectStub, ConfirmDialog: Confirmation } } })
    wrappers.push(w); await flushPromises()
    expect(listProcurementSources).toHaveBeenCalledWith({ page: 2, page_size: 20, platform: 'openai', search: 'Supplier' }, expect.any(AbortSignal))
    expect(w.get('#source-account-1-9').attributes('href')).toBe('/admin/accounts?account_id=9&group_id=7')
    expect(document.activeElement?.id).toBe('source-account-1-9')
    expect(getUpstreamGroupCatalog).not.toHaveBeenCalled()
    expect(updateAccount).not.toHaveBeenCalled()
  })
  it.each(['catalog_unavailable', 'model_not_exact', 'provider_mismatch', 'unsupported_scope'] as const)('shows the received fee ceiling when local comparison is %s', async status => {
    const next = pricedPage(), q = next.items[0]!.evidence!.models.entries[0]!.unit_quote!
    Object.assign(q, { status, components: [], baseline_hash: '', catalog_updated_at: null,
      reference_comparison: { version: 2, state: 'not_compared', coverage: { context: 'all', cache_retention: 'all', extra_fees: 'none' },
        components: ['input', 'output', 'cache_read', 'cache_write'].map(code => ({ code, state: 'catalog_unavailable', supplier_price: '0', catalog_price: null })) } })
    expect(validProcurementUnitQuote(q)).toBe(true)
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    const w = await view()
    const declaration = w.get('[data-testid="source-price-reference"]')
    expect(declaration.text()).toContain('reference.states.not_compared')
    expect(declaration.findAll('[data-testid="source-price-reference-component"]')).toHaveLength(4)
    expect(w.findAll('[data-testid="source-unit-amount"]')).toHaveLength(0)
    expect(w.get('[data-testid="source-fee-boundary"]').text()).toContain('reference.feeBoundary')
    expect(w.get('[data-testid="source-conclusion"]').text()).toContain('pending_verification')
    expect(readProcurementSourceMonitoring).not.toHaveBeenCalled()
  })
  it.each(['quote', 'selection', 'models'])('withdraws the unpriced declaration when %s expires and recovers only on reread', async boundary => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const next = pricedPage(), e = next.items[0]!.evidence!, q = e.models.entries[0]!.unit_quote!
    Object.assign(q, { status: 'catalog_unavailable', components: [], baseline_hash: '', catalog_updated_at: null,
      reference_comparison: { version: 2, state: 'not_compared', coverage: { context: 'all', cache_retention: 'all', extra_fees: 'none' },
        components: ['input', 'output', 'cache_read', 'cache_write'].map(code => ({ code, state: 'catalog_unavailable', supplier_price: '0', catalog_price: null })) } })
    const deadline = new Date(Date.parse(next.observed_at) + 1000).toISOString()
    if (boundary === 'quote') q.expires_at = deadline
    if (boundary === 'selection') e.selection.expires_at = deadline
    if (boundary === 'models') e.models.expires_at = deadline
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    const w = await view()
    expect(w.findAll('[data-testid="source-price-reference"]')).toHaveLength(1)
    await vi.advanceTimersByTimeAsync(1000)
    expect(w.findAll('[data-testid="source-price-reference"]')).toHaveLength(0)
    vi.mocked(listProcurementSources).mockRejectedValueOnce({ status: 503 })
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(w.findAll('[data-testid="source-price-reference"]')).toHaveLength(0)
    vi.mocked(listProcurementSources).mockResolvedValueOnce(pricedPage())
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(w.findAll('[data-testid="source-unit-amount"]')).toHaveLength(4)
  })
  it.each(['within_ceiling', 'exceeds_ceiling', 'partial', 'conflict'] as const)('labels supplier ceilings separately and never grants supply: %s', state => {
    const next = pricedPage(), q = next.items[0]!.evidence!.models.entries[0]!.unit_quote!, prices = ['2', '10', '0', '2.5']
    q.status = 'estimated'
    q.components.forEach((component, i) => Object.assign(component, { status: 'estimated', amount: Number(prices[i]) * 0.5 }))
    q.reference_comparison = { version: 2, state, coverage: { context: 'all', cache_retention: 'all', extra_fees: 'none' }, components: state === 'conflict' ? [] : q.components.map((component, i) => ({
      code: component.code, state: state === 'exceeds_ceiling' && i === 0 ? 'exceeds_ceiling' : state === 'partial' && i === 3 ? 'catalog_unavailable' : 'within_ceiling',
      supplier_price: state === 'exceeds_ceiling' && i === 0 ? '1' : prices[i]!, catalog_price: state === 'partial' && i === 3 ? null : prices[i]!
    })) }
    if (state === 'partial') { q.status = 'partial'; q.components[3]!.status = 'not_declared'; q.components[3]!.amount = null }
    expect(validProcurementUnitQuote(q)).toBe(true)
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    return view().then(w => {
      const block = w.get('[data-testid="source-price-reference"]')
      expect(block.text()).toContain('upstreamOps.sources.unitQuote.reference.ceilingTitle')
      expect(block.text()).toContain('upstreamOps.sources.unitQuote.reference.ceilingScope')
      expect(block.text()).toContain('upstreamOps.sources.unitQuote.reference.states.' + state)
      expect(w.get('[data-testid="source-conclusion"]').text()).toContain('pending_verification')
      expect(readProcurementSourceMonitoring).not.toHaveBeenCalled()
    })
  })
  it.each(['matched', 'partial', 'different', 'invalid', 'conflict', 'not_declared'] as const)('shows a clear supplier-reference conclusion without granting supply: %s', state => {
    const next = pricedPage(), q = next.items[0]!.evidence!.models.entries[0]!.unit_quote!
    const prices = ['2', '10', '0', '2.5']
    q.status = 'estimated'
    q.components.forEach((component, i) => Object.assign(component, { status: 'estimated', amount: Number(prices[i]) * 0.5 }))
    q.reference_comparison = { version: 1, state, components: ['invalid', 'conflict', 'not_declared'].includes(state) ? [] : q.components.map((component, i) => ({
      code: component.code,
      state: state === 'different' && i === 0 ? 'different' : state === 'partial' && i === 3 ? 'not_declared' : 'matched',
      supplier_price: state === 'different' && i === 0 ? '3' : state === 'partial' && i === 3 ? null : prices[i]!,
      catalog_price: prices[i]!
    })) }
    expect(validProcurementUnitQuote(q)).toBe(true)
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    return view().then(w => {
      const check = w.get('[data-testid="source-price-reference"]')
      expect(check.text()).toContain('upstreamOps.sources.unitQuote.reference.states.' + state)
      expect(w.get('[data-testid="source-conclusion"]').text()).toContain('pending_verification')
      if (q.reference_comparison!.components.length) expect(check.text()).toContain('0')
      expect(readProcurementSourceMonitoring).not.toHaveBeenCalled()
    })
  })
  it.each(['quote', 'selection', 'models'])('withdraws expired %s without polling or extending history from browser time', async boundary => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const next = pricedPage(), e = next.items[0]!.evidence!, deadline = new Date(Date.parse(next.observed_at) + 2000).toISOString()
    if (boundary === 'quote') e.models.entries[0]!.unit_quote!.expires_at = deadline
    if (boundary === 'selection') e.selection.expires_at = deadline
    if (boundary === 'models') e.models.expires_at = deadline
    vi.setSystemTime(Date.parse(next.observed_at) - 86400000)
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    const w = await view()
    expect(w.findAll('[data-testid="source-unit-amount"]')).toHaveLength(4)
    vi.setSystemTime(Date.parse(next.observed_at) + 86400000)
    await vi.advanceTimersByTimeAsync(1000)
    expect(w.findAll('[data-testid="source-unit-amount"]')).toHaveLength(4)
    vi.setSystemTime(Date.parse(next.observed_at) - 86400000)
    await vi.advanceTimersByTimeAsync(1000)
    expect(w.findAll('[data-testid="source-unit-amount"]')).toHaveLength(0)
    if (boundary === 'models') expect(w.findAll('[data-testid="source-model-scope"]')).toHaveLength(0)
    else expect(w.get('[data-testid="source-unit-quote"]').text()).toContain('evidence_expired')
    if (boundary === 'selection') expect(w.get('[data-testid="source-selection"]').text()).toContain('expired')
    expect(listProcurementSources).toHaveBeenCalledTimes(1)
    vi.mocked(listProcurementSources).mockRejectedValueOnce({ status: 503 })
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(w.findAll('[data-testid="source-unit-amount"]')).toHaveLength(0)
    vi.mocked(listProcurementSources).mockResolvedValueOnce(pricedPage())
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(w.findAll('[data-testid="source-unit-amount"]')).toHaveLength(4)
    w.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })
  it('charges a slow inventory read against unit-price freshness', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const next = pricedPage(), e = next.items[0]!.evidence!
    e.models.entries[0]!.unit_quote!.expires_at = new Date(Date.parse(next.observed_at) + 1000).toISOString()
    let deliver!: (value: ProcurementSourcePage) => void
    vi.mocked(listProcurementSources).mockImplementationOnce(() => new Promise(resolve => { deliver = resolve }))
    const w = await view()
    await vi.advanceTimersByTimeAsync(2000)
    deliver(next); await flushPromises()
    expect(w.get('[data-testid="source-unit-quote"]').text()).toContain('evidence_expired')
    expect(w.findAll('[data-testid="source-unit-amount"]')).toHaveLength(0)
  })
  it('refreshes the current inventory page and removes stale model results through the child action', async () => {
    const oldPage = evidencePage(), next = evidencePage()
    oldPage.page = next.page = 2; oldPage.total = next.total = 21
    next.items[0]!.revision++
    next.items[0]!.evidence!.models.entries = [{ ...next.items[0]!.evidence!.models.entries[0]!, model: 'updated-model' }]
    vi.mocked(listProcurementSources).mockResolvedValueOnce(oldPage).mockResolvedValueOnce(next)
    const item = oldPage.items[0]!, entry = item.evidence!.models.entries[0]!
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue({ observed_at: new Date().toISOString(), result: {
      ...sourceMonitoringCommand(item, entry, true).requests[0]!, state: 'not_configured', applicability: 'unknown', rate_source: 'unavailable', effective_rate: null, bucket: null, qualification: 'not_evaluated',
      source_observation: { version: 1, id: item.id, revision: item.revision, group_revision: item.source_group_revision, site_revision: item.site_revision, state: 'scope_unconfirmed', reason: 'model_scope_not_declared', selection: 'supplier_declared', valid_until: null, dispatchable: false }
    } })
    const w = await view()
    await w.findAll('[data-testid="source-monitoring-read"]')[0]!.trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-monitoring-conclusion"]').text()).toContain('model_scope_not_declared')
    await w.get('[data-testid="source-monitoring-refresh"]').trigger('click'); await flushPromises()
    expect(listProcurementSources).toHaveBeenLastCalledWith(expect.objectContaining({ page: 2 }), expect.any(AbortSignal))
    expect(w.text()).toContain('updated-model')
    expect(w.find('[data-testid="source-monitoring-conclusion"]').exists()).toBe(false)
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(1)
  })
  it('shows server-computed unit estimates with zero versus unknown and no qualified status', async () => {
    const next = pricedPage()
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    const w = await view(), quote = w.get('[data-testid="source-unit-quote"]')
    expect(quote.text()).toContain('upstreamOps.sources.unitQuote.states.partial')
    expect(quote.findAll('[data-testid="source-unit-amount"]').map(row => row.text())).toEqual(['1', '5', '0', '—'])
    expect(quote.text()).toContain('upstreamOps.sources.unitQuote.scope')
    expect(w.get('[data-testid="source-conclusion"]').text()).toContain('pending_verification')
  })
  it('distinguishes matching supplier declarations from business proof and shows per-tier exclusions', async () => {
    vi.mocked(listProcurementSources).mockResolvedValue(evidencePage())
    const w = await view()
    expect(w.get('[data-testid="source-selection"]').text()).toContain('upstreamOps.sources.evidence.selections.supplier_declared')
    expect(w.get('[data-testid="source-conclusion"]').text()).toBe('upstreamOps.sources.states.pending_verification')
    expect(w.findAll('[data-testid="source-model-scope"]')).toHaveLength(2)
    expect(w.findAll('[data-testid="source-model-verdict"]').map(row => row.text())).toEqual(['upstreamOps.sources.evidence.verdicts.covered', 'upstreamOps.sources.evidence.verdicts.excluded'])
    const detail = w.get('[data-testid="source-model-evidence"]')
    await detail.get('input').setValue('priority')
    expect(w.findAll('[data-testid="source-model-scope"]')).toHaveLength(1)
    expect(w.get('[data-testid="source-model-verdict"]').text()).toContain('excluded')
    expect(getUpstreamGroupCatalog).not.toHaveBeenCalled()
  })
  it.each(['mismatch', 'expired', 'failed', 'unavailable'] as const)('does not show previous model conclusions when the source evidence is %s', async status => {
    const next = evidencePage(), e = next.items[0]!.evidence!
    e.selection.status = status
    e.models = { status: 'unavailable', source: '', source_version: '', observed_at: null, expires_at: null, entries: [] }
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    const w = await view()
    expect(w.get('[data-testid="source-selection"]').text()).toContain(status)
    expect(w.findAll('[data-testid="source-model-scope"]')).toHaveLength(0)
    expect(w.text()).toContain('upstreamOps.sources.evidence.noCurrentScopes')
  })
  it('paginates model scopes and resets the filter on a fresh inventory read', async () => {
    const next = evidencePage(), entries = next.items[0]!.evidence!.models.entries
    next.items[0]!.evidence!.models.entries = Array.from({ length: 23 }, (_, i) => ({ ...entries[0]!, model: `model-${i}` }))
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    const w = await view(), detail = w.get('[data-testid="source-model-evidence"]')
    expect(w.findAll('[data-testid="source-model-scope"]')).toHaveLength(10)
    await detail.get('input').setValue('model-22')
    expect(w.findAll('[data-testid="source-model-scope"]')).toHaveLength(1)
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(w.findAll('[data-testid="source-model-scope"]')).toHaveLength(10)
  })
  it('reads the saved quotation only when opened, preserving zero and separate public prices', async () => {
    const w = await view()
    expect(getUpstreamGroupCatalog).not.toHaveBeenCalled()
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValue(quotation())
    const detail = w.get('[data-testid="source-quote-9"]')
    ;(detail.element as HTMLDetailsElement).open = true
    await detail.trigger('toggle'); await flushPromises()
    expect(getUpstreamGroupCatalog).toHaveBeenCalledTimes(1)
    expect(w.get('[data-testid="source-personal-rate"]').text()).toBe('0')
    expect(w.get('[data-testid="source-public-rate"]').text()).toBe('1')
    expect(w.text()).toContain('Product A')
    expect(w.text()).toContain('upstreamOps.sources.catalog.impactScope')
    vi.mocked(getUpstreamGroupCatalog).mockRejectedValueOnce(new Error('private upstream body'))
    await w.get('[data-testid="source-quote-refresh"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="source-personal-rate"]').exists()).toBe(false)
    expect(w.text()).toContain('upstreamOps.sources.catalog.failed')
    expect(w.text()).not.toContain('private upstream body')
  })
  it.each(['failed', 'expired', 'authorization_changed'] as const)('labels previous quotation values as %s instead of qualified', async status => {
    const q = quotation(); q.catalog.status = status
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValue(q)
    const w = await view(), detail = w.get('[data-testid="source-quote-9"]')
    ;(detail.element as HTMLDetailsElement).open = true
    await detail.trigger('toggle'); await flushPromises()
    expect(w.get('[data-testid="source-quote-status"]').text()).toBe('upstreamOps.sources.catalog.states.' + status)
    expect(w.get('[data-testid="source-personal-rate"]').text()).toBe('0')
    expect(w.get('[data-testid="source-conclusion"]').text()).toBe('upstreamOps.sources.states.pending_verification')
  })
  it('discards a late quotation response after refreshing the inventory', async () => {
    let finish!: (value: UpstreamGroupCatalogView) => void
    vi.mocked(getUpstreamGroupCatalog).mockReturnValueOnce(new Promise(resolve => { finish = resolve })).mockReturnValue(new Promise(() => undefined))
    const w = await view(), detail = w.get('[data-testid="source-quote-9"]')
    ;(detail.element as HTMLDetailsElement).open = true
    await detail.trigger('toggle')
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(vi.mocked(getUpstreamGroupCatalog).mock.calls[0]?.[1]?.aborted).toBe(true)
    finish(quotation()); await flushPromises()
    expect(w.find('[data-testid="source-personal-rate"]').exists()).toBe(false)
  })
  it('filters and pages a large directory without losing explicit unknown values', async () => {
    const q = quotation()
    q.catalog.groups = Array.from({ length: 23 }, (_, i) => ({ id: `g-${i}`, name: `Group ${i}`, personal_rate: i === 22 ? null : i, public_rate: null }))
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValue(q)
    const w = await view(), detail = w.get('[data-testid="source-quote-9"]')
    ;(detail.element as HTMLDetailsElement).open = true
    await detail.trigger('toggle'); await flushPromises()
    expect(w.findAll('[data-testid="source-personal-rate"]')).toHaveLength(20)
    await detail.get('input').setValue('g-22')
    expect(w.findAll('[data-testid="source-personal-rate"]')).toHaveLength(1)
    expect(w.get('[data-testid="source-personal-rate"]').text()).toBe('—')
  })
  it('opens problem sites across pages and keeps the applied search when flipping inside a site', async () => {
    const site = { id: 2, code: 'supplier-a', name: 'Supplier A', platforms: ['openai'], groups: 21, rows: 21, pending: 20, paused: 0, problems: 1 }
    const inventory = { problems_only: false, platform: '', site_id: 0, site_page: 0, site_count: 21, rows: 41, problem_sites: 1, problems: 1, sites: [site] }
    const list = vi.mocked(listProcurementSources)
    list.mockImplementation(async q => ({ ...page(), page: q.page, total: q.view === 'problems' ? 1 : 21,
      inventory: { ...inventory, problems_only: q.view === 'problems', site_id: q.site_id ?? 0, site_page: q.site_page ?? 0 },
      items: !q.site_id ? [] : q.view === 'problems' || q.site_page === 2 ? [{ ...row(), account_name: 'Route 21', conclusion: 'blocked' }] : [row()] }))
    const w = await view()
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ view: 'sites' }), expect.any(AbortSignal))
    expect(w.get('[data-testid="source-site"]').text()).toContain('Supplier A')
    expect(w.find('[data-testid="source-row"]').exists()).toBe(false)
    await w.get('[data-testid="source-search"]').setValue('Unsubmitted')
    await w.get('[data-testid="source-next"]').trigger('click'); await flushPromises()
    await w.get('[data-testid="source-site"] summary').trigger('click'); await flushPromises()
    expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ search: '', page: 2, site_id: 2, site_page: 1 }), expect.any(AbortSignal))
    expect(w.text()).toContain('Route A')
    await w.get('[data-testid="site-next"]').trigger('click'); await flushPromises()
    expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ search: '', page: 2, site_id: 2, site_page: 2 }), expect.any(AbortSignal))
    expect(w.text()).toContain('Route 21')
    await w.get('[data-testid="source-filter-problem"]').trigger('click'); await flushPromises()
    expect(list).toHaveBeenLastCalledWith({ search: '', platform: '', page: 1, page_size: 20, view: 'problems' }, expect.any(AbortSignal))
    expect(w.find('[data-testid="source-row"]').exists()).toBe(false)
    await w.get('[data-testid="source-site"] summary').trigger('click'); await flushPromises()
    expect(w.text()).toContain('Route 21')
    expect(w.find('[data-testid="site-next"]').exists()).toBe(false)
    expect(w.find('[data-testid="source-next"]').exists()).toBe(false)
    expect(getUpstreamGroupCatalog).not.toHaveBeenCalled()
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('prefills only the expanded supplier and links to the original account import', async () => {
    const site = { id: 2, code: 'supplier-a', name: 'Supplier A', platforms: ['openai'], groups: 1, rows: 1, pending: 1, paused: 0, problems: 0 }
    const inventory = { problems_only: false, platform: '', site_id: 2, site_page: 1, site_count: 1, rows: 1, problem_sites: 0, problems: 0, sites: [site] }
    vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), inventory })
    const w = await view()
    await w.findAll('button').find(button => button.text() === 'upstreamOps.sources.register')!.trigger('click')
    expect(w.get<HTMLInputElement>('[data-testid="source-site-code"]').element.value).toBe('supplier-a')
    expect(w.get<HTMLInputElement>('[data-testid="source-site-name"]').element.value).toBe('Supplier A')
    expect(w.get('[data-testid="source-form"] a').attributes('href')).toBe('/admin/accounts')
    expect(reviewProcurementRegistration).not.toHaveBeenCalled()
  })
  it('restores the exact site, problem filter, two page numbers and account focus', async () => {
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/admin/upstream-overview', component: Inventory }] })
    const position = { source: 1, account: 9, search: 'Supplier', platform: 'openai', page: 2, site: 2, sitePage: 3, problems: true }
    await router.push({ path: '/admin/upstream-overview', state: { supplyPosition: position } })
    const site = { id: 2, code: 'supplier-a', name: 'Supplier A', platforms: ['openai'], groups: 1, rows: 41, pending: 0, paused: 0, problems: 41 }
    const inventory = { problems_only: true, platform: 'openai', site_id: 2, site_page: 3, site_count: 21, rows: 61, problem_sites: 21, problems: 61, sites: [site] }
    vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), page: 2, total: 21, inventory, items: [{ ...row(), conclusion: 'blocked' }] })
    const w = mount(Inventory, { attachTo: document.body, global: { plugins: [router], stubs: { Select: SelectStub, ConfirmDialog: Confirmation } } })
    wrappers.push(w); await flushPromises()
    expect(listProcurementSources).toHaveBeenCalledWith({ page: 2, page_size: 20, platform: 'openai', search: 'Supplier', view: 'problems', site_id: 2, site_page: 3 }, expect.any(AbortSignal))
    expect(document.activeElement?.id).toBe('source-account-1-9')
    expect(w.get('[data-testid="source-filter-problem"]').attributes('aria-pressed')).toBe('true')
  })
  it('shows three independent rates, the unpriced group and a separate station with the same name', async () => {
    const items = [.2, .1, .05, null].map((rate, i) => {
      const item = pricedPage().items[0]!
      item.id = i + 1; item.source_group_id = i + 1; item.external_group_name = `Offer ${i + 1}`
      item.evidence!.selection.effective_group_rate = rate
      return item
    })
    const site = { id: 2, code: 'supplier-a', name: 'Supplier A', platforms: ['openai'], groups: 4, rows: 4, pending: 4, paused: 0, problems: 0 }
    const inventory = { problems_only: false, platform: '', site_id: 2, site_page: 1, site_count: 2, rows: 8, problem_sites: 0, problems: 0, sites: [site, { ...site, id: 3, code: 'other' }] }
    vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), total: 2, inventory, items })
    const w = await view()
    expect(w.findAll('[data-testid="source-site"]')).toHaveLength(2)
    const cells = w.findAll('[data-testid="source-rate-cell"] h4:first-child').filter(h => h.text().includes('matrix.rate'))
    expect(cells.map(h => h.text().split(' · ')[0])).toEqual(['upstreamOps.sources.matrix.rate 0.05', 'upstreamOps.sources.matrix.rate 0.1', 'upstreamOps.sources.matrix.rate 0.2', 'upstreamOps.sources.matrix.rateUnknown'])
    expect(w.findAll('[data-testid="source-group"]')).toHaveLength(4)
  })
  it.each([409, 422, 503])('withdraws the selected site on %s and retries a fresh page without replaying actions', async status => {
    const site = { id: 2, code: 'supplier-a', name: 'Supplier A', platforms: ['openai'], groups: 1, rows: 1, pending: 1, paused: 0, problems: 0 }
    const inventory = { problems_only: false, platform: '', site_id: 0, site_page: 0, site_count: 1, rows: 1, problem_sites: 0, problems: 0, sites: [site] }
    const list = vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), inventory, items: [] })
    const w = await view()
    list.mockRejectedValueOnce({ status })
    await w.get('[data-testid="source-site"] summary').trigger('click'); await flushPromises()
    expect(w.get('[role="alert"]').text()).toContain(status === 409 ? 'sites.missing' : status === 422 ? 'sites.narrow' : 'sources.failed')
    expect(w.find('[data-testid="source-site"]').exists()).toBe(false)
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="source-site"]').exists()).toBe(true)
    expect(list).toHaveBeenLastCalledWith({ search: '', platform: '', page: 1, page_size: 20, view: 'sites' }, expect.any(AbortSignal))
    expect(updateAccount).not.toHaveBeenCalled()
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('refreshes a model from the current site page without applying drafts or rerunning the check', async () => {
    const site = { id: 2, code: 'supplier-a', name: 'Supplier A', platforms: ['openai'], groups: 1, rows: 21, pending: 21, paused: 0, problems: 0 }
    const inventory = { problems_only: false, platform: '', site_id: 2, site_page: 2, site_count: 21, rows: 41, problem_sites: 0, problems: 0, sites: [site] }
    const list = vi.mocked(listProcurementSources).mockResolvedValue({ ...evidencePage(), total: 21, page: 2, inventory })
    vi.mocked(readProcurementSourceMonitoring).mockRejectedValueOnce({ status: 409 })
    const w = await view()
    await w.get('[data-testid="source-search"]').setValue('Unsubmitted')
    await w.findAll('[data-testid="source-monitoring-read"]')[0]!.trigger('click'); await flushPromises()
    await w.get('[data-testid="source-monitoring-refresh"]').trigger('click'); await flushPromises()
    expect(list).toHaveBeenLastCalledWith({ search: '', platform: '', view: 'sites', page: 2, page_size: 20, site_id: 2, site_page: 2 }, expect.any(AbortSignal))
    expect(readProcurementSourceMonitoring).toHaveBeenCalledTimes(1)
    expect(w.get('#source-account-1-9').text()).toContain('openAccount')
  })
  it('filters the site matrix to problem rows and keeps unsourced views disabled', async () => {
    const blocked = { ...row(), id: 2, site_id: 5, site_code: 'supplier-b', site_name: 'Supplier B', conclusion: 'blocked' as const }
    const review = { ...row(), id: 3, site_id: 6, site_code: 'supplier-c', site_name: 'Supplier C', conclusion: 'review_required' as const }
    vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), total: 3, items: [row(), blocked, review] })
    const w = await view()
    const all = w.get('[data-testid="source-filter-all"]'), problem = w.get('[data-testid="source-filter-problem"]')
    expect(all.attributes('aria-pressed')).toBe('true')
    expect(w.text()).toContain('Supplier A')
    await problem.trigger('click')
    expect(problem.attributes('aria-pressed')).toBe('true')
    expect(all.attributes('aria-pressed')).toBe('false')
    expect(w.text()).not.toContain('Supplier A')
    expect(w.text()).toContain('Supplier B')
    expect(w.text()).toContain('Supplier C')
    for (const kind of ['listable', 'unprofitable']) expect(w.get(`[data-testid="source-filter-${kind}"]`).attributes('disabled')).toBeDefined()
    await all.trigger('click')
    expect(w.text()).toContain('Supplier A')
    expect(vi.mocked(listProcurementSources)).toHaveBeenCalledTimes(1)
  })
  it('collapses sites by default and buckets groups by declared rate, never inferring unknown rates', async () => {
    const priced = pricedPage().items[0]!
    const bare = { ...row(), id: 2, source_group_id: 4, external_group_id: 'remote-0043', external_group_name: 'Purchase B' }
    const mismatch = { ...pricedPage().items[0]!, id: 3, source_group_id: 5, external_group_name: 'Purchase C' }
    mismatch.evidence = { ...mismatch.evidence!, selection: { ...mismatch.evidence!.selection, status: 'mismatch' } }
    vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), total: 3, items: [bare, priced, mismatch] })
    const w = await view()
    const site = w.get('[data-testid="source-site"]')
    expect((site.element as HTMLDetailsElement).open).toBe(false)
    const cells = w.findAll('[data-testid="source-rate-cell"]')
    expect(cells).toHaveLength(2)
    expect(cells[0]!.text()).toContain('upstreamOps.sources.matrix.rate 0.5')
    expect(cells[0]!.text()).toContain('Purchase A')
    expect(cells[1]!.text()).toContain('upstreamOps.sources.matrix.rateUnknown · 2')
    expect(cells[1]!.text()).toContain('Purchase B')
    expect(cells[1]!.text()).toContain('Purchase C')
  })
  it('withdraws the declared rate cell at selection expiry without polling or a wall-clock renewal', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const next = pricedPage()
    next.items[0]!.evidence!.selection.expires_at = new Date(Date.parse(next.observed_at) + 2000).toISOString()
    vi.setSystemTime(Date.parse(next.observed_at))
    vi.mocked(listProcurementSources).mockResolvedValue(next)
    const w = await view()
    expect(w.get('[data-testid="source-rate-cell"] h4').text()).toContain('matrix.rate 0.5')
    vi.setSystemTime(Date.parse(next.observed_at) - 86400000)
    await vi.advanceTimersByTimeAsync(2000)
    expect(w.get('[data-testid="source-rate-cell"] h4').text()).toContain('matrix.rateUnknown')
    expect(listProcurementSources).toHaveBeenCalledTimes(1)
    w.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })
  it('never revives a declared rate whose expiry was spent reading the inventory', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
    const next = pricedPage()
    next.items[0]!.evidence!.selection.expires_at = new Date(Date.parse(next.observed_at) + 1000).toISOString()
    let deliver!: (value: ProcurementSourcePage) => void
    vi.mocked(listProcurementSources).mockImplementationOnce(() => new Promise(resolve => { deliver = resolve }))
    const w = await view()
    await vi.advanceTimersByTimeAsync(2000)
    deliver(next); await flushPromises()
    expect(w.get('[data-testid="source-rate-cell"] h4').text()).toContain('matrix.rateUnknown')
  })
  it('explains an empty problem filter instead of displaying an empty site matrix', async () => {
    const w = await view()
    await w.get('[data-testid="source-filter-problem"]').trigger('click')
    expect(w.findAll('[data-testid="source-site"]')).toHaveLength(0)
    expect(w.get('[data-testid="source-filter-empty"]').text()).toContain('matrix.noProblems')
    await w.get('[data-testid="source-filter-all"]').trigger('click')
    expect(w.find('[data-testid="source-filter-empty"]').exists()).toBe(false)
    expect(w.findAll('[data-testid="source-site"]')).toHaveLength(1)
  })
  it('does not read hidden inventory or issue a probe on mount', () => {
    const w = mount(Inventory); wrappers.push(w)
    expect(listProcurementSources).not.toHaveBeenCalled()
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('shows site → provider → purchase group, with a pending conclusion rather than green eligibility', async () => {
    const w = await view()
    expect(w.text()).toContain('Supplier A')
    expect(w.text()).toContain('Purchase A')
    expect(w.text()).toContain('Local source')
    expect(w.get('[data-testid="source-conclusion"]').text()).toBe('upstreamOps.sources.states.pending_verification')
    expect(w.text()).toContain('upstreamOps.sources.reasons.fixed_group_selection_unverified')
  })
  it('saves an explicit mapping, checks a separate GET, then refreshes the inventory', async () => {
    const w = await view(); await draft(w)
    expect(listAccounts).toHaveBeenCalledWith(1, 100, expect.objectContaining({ platform: 'openai' }), expect.anything())
    expect(vi.mocked(listAccounts).mock.calls[0]![2]).not.toHaveProperty('group')
    expect(updateAccount).not.toHaveBeenCalled()
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(createProcurementSource).toHaveBeenCalledWith(expect.objectContaining({ site_code: 'supplier-a', external_group_id: 'remote-0042', local_group_id: 7, account_id: 9, confirm: true }))
    expect(getProcurementSource).toHaveBeenCalledWith(1)
    expect(w.get('[data-testid="source-saved"]').text()).toContain('upstreamOps.sources.saved')
    expect(listProcurementSources).toHaveBeenCalledTimes(2)
  })
  it.each(['read-failed', 'changed-revision', 'wrong-site', 'route-changed', 'no-membership', 'wrong-account', 'renamed-group'])('does not claim a save when read-back is %s and preserves the draft', async mode => {
    const w = await view(); await draft(w)
    if (mode === 'read-failed') vi.mocked(getProcurementSource).mockRejectedValueOnce(new Error('network'))
    else vi.mocked(getProcurementSource).mockResolvedValueOnce({ ...row(), ...(mode === 'wrong-site' ? { site_code: 'other' } : mode === 'route-changed' ? { route_identity: 'changed' } : mode === 'no-membership' ? { in_local_group: false } : mode === 'wrong-account' ? { account_id: 4 } : mode === 'renamed-group' ? { external_group_name: 'other' } : { revision: 2 }) })
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(w.find('[data-testid="source-saved"]').exists()).toBe(false)
    expect(w.findAll('[role="alert"]').some(element => element.text().includes('saveUnconfirmed'))).toBe(true)
    expect((w.get('[data-testid="source-site-name"]').element as HTMLInputElement).value).toBe('Supplier A')
    expect(w.get('[data-testid="source-save"]').attributes('disabled')).toBeDefined()
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
  })
  it('withdraws the selected catalog group and consent at expiry, without refreshing evidence', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'performance'] })
    const q = quotation()
    q.catalog.fresh_until = '2026-11-28T00:00:02Z'
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValue(q)
    const w = await view(); await draft(w)
    await w.get('[data-testid="source-upstream-group"]').setValue('vip')
    await w.get('[data-testid="source-consent"]').setValue(true)
    expect(w.get('[data-testid="source-save"]').attributes('disabled')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(2000)
    expect(w.find('[data-testid="source-upstream-group"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-catalog-hold"]').text()).toContain('states.expired')
    expect(w.get<HTMLInputElement>('[data-testid="source-external-id"]').element.value).toBe('')
    expect(w.get('[data-testid="source-save"]').attributes('disabled')).toBeDefined()
    expect(getUpstreamGroupCatalog).toHaveBeenCalledTimes(1)
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it.each(['failed', 'expired', 'authorization_changed'] as const)('does not suggest historical groups after %s', async status => {
    const q = quotation(); q.catalog.status = status
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValue(q)
    const w = await view(); await draft(w)
    expect(w.find('[data-testid="source-upstream-group"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-catalog-hold"]').text()).toContain('states.' + status)
  })
  it('wizard fills the external group from the account catalog', async () => {
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValue(quotation())
    const w = await view()
    await w.findAll('button').find(button => button.text() === 'upstreamOps.sources.register')!.trigger('click'); await flushPromises()
    await w.get('#source-account').trigger('focus'); await flushPromises()
    await w.get('#source-account').setValue('9'); await flushPromises()
    expect(getUpstreamGroupCatalog).toHaveBeenCalledWith(9, expect.any(AbortSignal))
    await w.get('[data-testid="source-upstream-group"]').setValue('vip'); await flushPromises()
    expect((w.get('[data-testid="source-external-id"]').element as HTMLInputElement).value).toBe('vip')
    expect(w.find('#source-local-group').exists()).toBe(true)
  })
  it.each(['account_name', 'local_group_name'])('disambiguates names and withholds consent if %s changes while choosing', async field => {
    vi.mocked(reviewProcurementRegistration).mockResolvedValue({ ...review, account_name: 'Route A', local_group_name: 'Local source', [field]: 'Renamed' })
    const w = await view(); await draft(w)
    expect(w.get('#source-account').text()).toContain('Route A · #9')
    expect(w.get('#source-local-group').text()).toContain('Local source · #7')
    expect(w.get('[data-testid="registration-review"]').text()).toContain('claims.changed')
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(createProcurementSource).not.toHaveBeenCalled()
    expect(updateAccount).not.toHaveBeenCalled()
  })
  it('adds the membership and registration in one reviewed request, never a separate account edit', async () => {
    vi.mocked(reviewProcurementRegistration).mockResolvedValue({ ...review, action: 'join' })
    const w = await view(); await draft(w)
    expect(w.get('[data-testid="registration-review"]').text()).toContain('registration.join')
    expect(reviewProcurementRegistration).toHaveBeenCalledWith({ platform: 'openai', account_id: 9, local_group_id: 7 }, expect.any(AbortSignal))
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(updateAccount).not.toHaveBeenCalled()
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
    expect(createProcurementSource).toHaveBeenCalledWith(expect.objectContaining({ join_local_group: true, expected_registration: review.version_key }))
    expect(w.get('[data-testid="source-saved"]').exists()).toBe(true)
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
  })
  it('reuses the same site without carrying over the previous account, groups, or consent', async () => {
    const w = await view(); await draft(w)
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    await w.get('[data-testid="source-next"]').trigger('click'); await flushPromises()
    expect((w.get('[data-testid="source-site-code"]').element as HTMLInputElement).value).toBe('supplier-a')
    expect((w.get('[data-testid="source-site-name"]').element as HTMLInputElement).value).toBe('Supplier A')
    expect(document.activeElement?.id).toBe('source-account')
    expect(w.find('[data-testid="source-step-upstream"]').exists()).toBe(false)
    expect(w.find('[data-testid="registration-review"]').exists()).toBe(false)
    expect((w.get('[data-testid="source-consent"]').element as HTMLInputElement).checked).toBe(false)
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
  })
  it('requires a separate mixed-channel confirmation and checks membership after writing', async () => {
    vi.mocked(reviewProcurementRegistration).mockResolvedValue({ ...review, action: 'join', mixed: true })
    vi.mocked(getProcurementSource).mockResolvedValueOnce({ ...row(), in_local_group: false })
    const w = await view(); await draft(w)
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(createProcurementSource).not.toHaveBeenCalled()
    await w.get('[data-testid="source-mixed-risk"]').setValue(true)
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(updateAccount).not.toHaveBeenCalled()
    expect(createProcurementSource).toHaveBeenCalledWith(expect.objectContaining({ confirm_mixed_channel_risk: true }))
    expect(w.text()).toContain('saveUnconfirmed')
  })
  it.each(['sales', 'quality', 'registered', 'restricted'] as const)('blocks %s without a write', async action => {
    vi.mocked(reviewProcurementRegistration).mockResolvedValue({ ...review, action, version_key: undefined, mapping_id: action === 'registered' ? 1 : undefined })
    const w = await view(); await draft(w)
    expect(w.get('[data-testid="registration-review"]').text()).toContain('registration.' + action)
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(createProcurementSource).not.toHaveBeenCalled()
    expect(updateAccount).not.toHaveBeenCalled()
  })
  it('recovers a lost response by looking up just this account and checking its current registration, without replay', async () => {
    vi.mocked(createProcurementSource).mockRejectedValueOnce(new Error('lost response'))
    const w = await view(); await draft(w)
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    vi.mocked(reviewProcurementRegistration).mockResolvedValue({ ...review, action: 'registered', mapping_id: 1, version_key: undefined })
    await w.get('[data-testid="source-recheck"]').trigger('click'); await flushPromises()
    expect(getProcurementSource).toHaveBeenCalledWith(1)
    expect(w.get('[data-testid="source-saved"]').text()).toContain('registration.found')
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
    expect(updateAccount).not.toHaveBeenCalled()
  })
  it('withdraws late reviews on group change and only rechecks after an unavailable review', async () => {
    let release!: (data: typeof review) => void
    vi.mocked(reviewProcurementRegistration).mockImplementationOnce(() => new Promise(done => { release = done }))
    const w = await view(); await draft(w)
    const signal = vi.mocked(reviewProcurementRegistration).mock.calls[0]![1]!
    await w.get('#source-local-group').setValue('0'); release(review); await flushPromises()
    expect(signal.aborted).toBe(true)
    expect(w.find('[data-testid="registration-review"]').exists()).toBe(false)
    vi.mocked(reviewProcurementRegistration).mockRejectedValueOnce(new Error('unavailable'))
    await w.get('#source-local-group').setValue('7'); await flushPromises()
    await w.get('[data-testid="source-recheck"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="registration-review"]').text()).toContain('registration.declare')
    expect(w.get('[data-testid="source-save"]').attributes('disabled')).toBeDefined()
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('keeps the site and registration review usable without links to a hidden account tool', async () => {
    vi.mocked(reviewProcurementRegistration).mockResolvedValue({ ...review, action: 'registered', mapping_id: 1, version_key: undefined })
    const w = await view(path => path !== '/admin/accounts')
    expect(w.get('[data-testid="source-row"]').text()).toContain('Route A')
    expect(w.find('#source-account-1-9').exists()).toBe(false)
    await draft(w)
    expect(w.get('[data-testid="registration-review"]').text()).toContain('Supplier A / Purchase A')
    expect(w.findAll('a[href^="/admin/accounts"]')).toHaveLength(0)
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('shows the original site, group and account for an existing registration, not a successful new save', async () => {
    vi.mocked(reviewProcurementRegistration).mockResolvedValue({ ...review, action: 'registered', mapping_id: 1, version_key: undefined })
    const w = await view(); await draft(w)
    const detail = w.get('[data-testid="registration-review"]')
    expect(detail.text()).toContain('Supplier A / Purchase A')
    expect(detail.get('a').attributes('href')).toBe('/admin/accounts?account_id=9')
    expect(w.find('[data-testid="source-saved"]').exists()).toBe(false)
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('does not display an unrelated registration or allow a write when the lookup returns a different ID', async () => {
    vi.mocked(reviewProcurementRegistration).mockResolvedValue({ ...review, action: 'registered', mapping_id: 123, version_key: undefined })
    const w = await view(); await draft(w)
    const detail = w.get('[data-testid="registration-review"]')
    expect(detail.text()).toContain('registration.failed')
    expect(detail.text()).not.toContain('Purchase A')
    expect(w.get('[data-testid="source-save"]').attributes('disabled')).toBeDefined()
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('closes the draft and discards late results on administrator change', async () => {
    const owner = ref(11)
    const w = mount(Inventory, { global: { provide: { [journeyOwner]: () => owner.value }, stubs: { Select: SelectStub, ConfirmDialog: Confirmation } } })
    wrappers.push(w); await draft(w)
    let resolve!: (data: ProcurementSourceMapping) => void
    vi.mocked(createProcurementSource).mockImplementationOnce(() => new Promise(done => { resolve = done }))
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    owner.value = 22; await flushPromises(); resolve(row()); await flushPromises()
    expect(w.find('[data-testid="source-form"]').exists()).toBe(false)
    expect(w.find('[data-testid="source-saved"]').exists()).toBe(false)
    expect(getProcurementSource).not.toHaveBeenCalled()
  })
  it('handles 409 without discarding or replaying the draft', async () => {
    const w = await view(); await draft(w)
    vi.mocked(createProcurementSource).mockRejectedValueOnce({ status: 409 })
    await w.get('[data-testid="source-form"]').trigger('submit'); await flushPromises()
    expect(w.text()).toContain('upstreamOps.sources.conflict')
    expect((w.get('[data-testid="source-external-id"]').element as HTMLInputElement).value).toBe('remote-0042')
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
  })
  it('hides old conclusions on read failure and supports explicit recovery', async () => {
    const w = await view()
    vi.mocked(listProcurementSources).mockRejectedValueOnce(new Error('SQL failure'))
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="source-row"]').exists()).toBe(false)
    expect(w.text()).toContain('upstreamOps.sources.failed')
    await w.get('[data-testid="source-refresh"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="source-row"]').exists()).toBe(true)
  })
  it('reads search and pagination from the server without broadening the source scope', async () => {
    const data = page(); data.total = 25
    vi.mocked(listProcurementSources).mockResolvedValue(data)
    const w = await view()
    await w.get('[data-testid="source-search"]').setValue('Supplier B')
    await w.findAll('form')[0]!.trigger('submit')
    await flushPromises()
    expect(listProcurementSources).toHaveBeenLastCalledWith(expect.objectContaining({ search: 'Supplier B', page: 1 }), expect.anything())
    await w.get('[data-testid="source-next"]').trigger('click'); await flushPromises()
    expect(listProcurementSources).toHaveBeenLastCalledWith(expect.objectContaining({ search: 'Supplier B', page: 2, page_size: 20 }), expect.anything())
  })
  it('confirms removal independently and preserves the original account link', async () => {
    const w = await view()
    vi.mocked(deleteProcurementSource).mockResolvedValue()
    vi.mocked(getProcurementSource).mockRejectedValueOnce({ status: 404 })
    vi.mocked(listProcurementSources).mockResolvedValueOnce({ ...page(), total: 0, items: [] })
    await w.findAll('button').find(button => button.text() === 'upstreamOps.sources.remove')!.trigger('click')
    await w.get('[data-testid="confirm-source"]').trigger('click'); await flushPromises()
    expect(deleteProcurementSource).toHaveBeenCalledWith(row())
    expect(getProcurementSource).toHaveBeenCalledWith(1)
    expect(w.text()).toContain('upstreamOps.sources.empty')
  })
  it('resuming a registration still shows changed-route review, never dispatchable', async () => {
    const old = { ...row(), enabled: false, conclusion: 'paused' as const }
    vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), items: [old] })
    const w = await view()
    const changed = { ...row(), revision: 2, route_identity: 'changed' as const, conclusion: 'review_required' as const, reasons: ['source_account_route_changed'] }
    vi.mocked(setProcurementSourceEnabled).mockResolvedValue(changed)
    vi.mocked(getProcurementSource).mockResolvedValue(changed)
    vi.mocked(listProcurementSources).mockResolvedValue({ ...page(), items: [changed] })
    await w.findAll('button').find(button => button.text() === 'upstreamOps.sources.resume')!.trigger('click')
    await w.get('[data-testid="confirm-source"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="source-conclusion"]').text()).toContain('review_required')
    expect(w.text()).toContain('upstreamOps.sources.reasons.source_account_route_changed')
  })
})


it('retains only the selected declaration and drops a late response from a different tier', async () => {
  vi.mocked(listProcurementSources).mockResolvedValueOnce(evidencePage())
  let rejectOld!: (reason: unknown) => void
  const read = vi.mocked(readProcurementSourceMonitoring).mockImplementationOnce(() => new Promise((_, reject) => { rejectOld = reject })).mockRejectedValueOnce({ status: 403 })
  const w = await view(), rows = w.findAll('[data-testid="source-model-scope"]')
  expect(w.find('[data-testid="source-monitoring"]').exists()).toBe(false)
  await rows[0]!.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
  await rows[1]!.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
  expect(read.mock.calls.map(args => args[1].service_tier)).toEqual(['unspecified', 'priority'])
  expect(read.mock.calls[0]![3]!.aborted).toBe(true)
  rejectOld({ status: 409 }); await flushPromises()
  expect(w.findAll('[data-testid="source-monitoring"]')).toHaveLength(1)
  expect(rows[1]!.get('[data-testid="source-monitoring"]').text()).toContain('forbidden')
  await rows[1]!.get('[data-testid="source-monitoring-hide"]').trigger('click')
  expect(w.find('[data-testid="source-monitoring"]').exists()).toBe(false)
})
