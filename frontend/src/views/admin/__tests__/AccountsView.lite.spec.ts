import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DOMWrapper, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, reactive } from 'vue'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'

import AccountsView from '../AccountsView.vue'
import { smartToolVisibility } from '@/utils/smartOpsSidebar'
import UpstreamBillingRateCell from '@/components/account/UpstreamBillingRateCell.vue'
import AccountActionMenu from '@/components/admin/account/AccountActionMenu.vue'

const {
  listAccounts,
  listWithEtag,
  getById,
  getPerformance,
  getMetricThresholds,
  getBatchTodayStats,
  getManagementCapabilities,
  getBatchUsage,
  getUpstreamBillingProbeSettings,
  getUpstreamBillingRatesWithEtag,
  probeUpstreamBilling,
  getAllProxies,
  getAllGroups,
  refreshCredentials,
  previewUpstreamGroup,
  updateAccount,
  showError,
  showWarning
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  listWithEtag: vi.fn(),
  getById: vi.fn(),
  getPerformance: vi.fn(),
  getMetricThresholds: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getManagementCapabilities: vi.fn(),
  getBatchUsage: vi.fn(),
  getUpstreamBillingProbeSettings: vi.fn(),
  getUpstreamBillingRatesWithEtag: vi.fn(),
  probeUpstreamBilling: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn(),
  refreshCredentials: vi.fn(),
  previewUpstreamGroup: vi.fn(),
  updateAccount: vi.fn(),
  showError: vi.fn(),
  showWarning: vi.fn()
}))

const readImpact = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin/supplyOverview', async original => ({ ...await original<typeof import('@/api/admin/supplyOverview')>(), getSupplyAccountImpact: readImpact }))
const impact = () => ({ account_ids: [42], observed_at: '2026-12-21T08:00:00Z', history_incomplete: false,
  products: [{ id: 7, name: 'Economy', selected: 1, enabled: 1, if_closed: 0, if_opened: 1 }],
  conflicts: [{ account_id: 42, plan_id: 51, group_id: 7, removed_at: null, joined_at: '2026-12-20T08:00:00Z' }], timers: [] })

vi.mock('@/api/admin', () => ({
  adminAPI: {
    ops: { getMetricThresholds },
    accounts: {
      getManagementCapabilities,
      list: listAccounts,
      getById,
      getPerformance,
      listWithEtag,
      getBatchTodayStats,
      getBatchUsage,
      getUpstreamBillingProbeSettings,
      getUpstreamBillingRatesWithEtag,
      probeUpstreamBilling,
      delete: vi.fn(),
      batchClearError: vi.fn(),
      batchRefresh: vi.fn(),
      toggleSchedulable: vi.fn(),
      refreshCredentials,
      previewUpstreamGroup,
      update: updateAccount
    },
    proxies: { getAll: getAllProxies },
    groups: { getAll: getAllGroups }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showWarning, showSuccess: vi.fn(), showInfo: vi.fn() })
}))

const auth = reactive({ token: 'test-token', isSimpleMode: false, isAdmin: false })
const hiddenTools = reactive(new Set<string>())
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const DataTableStub = defineComponent({
  props: { data: { type: Array, default: () => [] }, loading: Boolean, columns: { type: Array, default: () => [] } },
  emits: ['sort'],
  template: `
    <div>
      <template v-if="!loading"><div v-for="row in data" :key="row.id" :data-account-name="row.name">
        <slot name="cell-name" :row="row" :value="row.name" />
        <slot name="cell-groups" :row="row" />
        <slot name="cell-capacity" :row="row" />
        <slot name="cell-performance" :row="row" />
        <slot name="cell-upstream_billing_rate" :row="row" />
        <slot name="cell-usage" :row="row" />
        <slot name="cell-actions" :row="row" />
      </div></template>
    </div>
  `
})

const AccountGroupsCellStub = defineComponent({
  props: { groups: { type: Array, default: () => [] } },
  template: '<span data-test="account-groups">{{ groups.map(group => group.name).join(",") }}</span>'
})

const EditAccountModalStub = defineComponent({
  props: { show: Boolean, account: { type: Object, default: null } },
  template: '<div data-test="edit-account">{{ show ? account?.name : "" }}</div>'
})

const AccountTestModalStub = defineComponent({
  props: { show: Boolean, account: { type: Object, default: null } },
  template: '<div data-test="test-account">{{ show ? account?.name : "" }}</div>'
})

const AccountStatsModalStub = defineComponent({
  props: { show: Boolean, account: { type: Object, default: null } },
  template: '<div data-test="stats-account">{{ show ? account?.name : "" }}</div>'
})

function mountView(stubActionMenu = true, realUsageCell = false, router?: Router) {
  return mount(AccountsView, {
    attachTo: document.body,
    global: {
      plugins: router ? [router] : [],
      provide: { [smartToolVisibility]: (path: string) => !hiddenTools.has(path) },
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
        DataTable: DataTableStub,
        AccountTableActions: { template: `<div><button data-test="manual-refresh" @click="$emit('refresh')">refresh</button><slot name="after" /></div>` },
        AccountTableFilters: true,
        AccountBulkActionsBar: true,
        Pagination: true,
        ConfirmDialog: true,
        AccountActionMenu: stubActionMenu,
        ImportDataModal: true,
        ReAuthAccountModal: true,
        AccountTestModal: AccountTestModalStub,
        AccountStatsModal: AccountStatsModalStub,
        ScheduledTestsPanel: true,
        SyncFromCrsModal: true,
        TempUnschedStatusModal: true,
        ErrorPassthroughRulesModal: true,
        TLSFingerprintProfilesModal: true,
        CreateAccountModal: true,
        EditAccountModal: EditAccountModalStub,
        BulkEditAccountModal: true,
        PlatformTypeBadge: true,
        AccountCapacityCell: false,
        AccountPerformanceCell: true,
        AccountStatusIndicator: true,
        AccountTodayStatsCell: true,
        AccountGroupsCell: AccountGroupsCellStub,
        AccountUsageCell: !realUsageCell,
        UpstreamBillingRateCell: true,
        HelpTooltip: true,
        Icon: true,
        NewFeatureBadge: true,
        Teleport: stubActionMenu
      }
    }
  })
}

const listRow = {
  id: 42,
  name: 'compact row',
  platform: 'openai',
  type: 'oauth',
  status: 'active',
  schedulable: true,
  concurrency: 2,
  priority: 1,
  group_ids: [7],
  extra: { auto_config_concurrency: { concurrency: 2, successes: 1, required: 20, maximum: 100, step: 1 } },
  credentials: {}
}

const fullAccount = {
  ...listRow,
  groups: [{ id: 7, name: 'codex', platform: 'openai' }],
  account_groups: [{ account_id: 42, group_id: 7 }],
  credentials: { api_key: 'redacted' },
  extra: { detail_only: true }
}

describe('admin AccountsView lite account list', () => {
  beforeEach(() => {
    localStorage.clear()
    hiddenTools.clear()
    auth.isAdmin = false
    listAccounts.mockReset().mockResolvedValue({ items: [listRow], total: 1, page: 1, page_size: 20, pages: 1 })
    listWithEtag.mockReset().mockResolvedValue({ notModified: true, etag: 'compact-etag', data: null })
    getById.mockReset().mockResolvedValue(fullAccount)
    readImpact.mockReset().mockResolvedValue(impact())
    getMetricThresholds.mockReset().mockResolvedValue({})
    getPerformance.mockReset().mockResolvedValue({})
    getBatchTodayStats.mockReset().mockResolvedValue({ stats: {} })
    getManagementCapabilities.mockReset().mockResolvedValue({ concurrency_upgrade_enabled: false })
    getBatchUsage.mockReset().mockResolvedValue({ usage: { '42': { five_hour: { utilization: 21 }, seven_day: { utilization: 31 } } }, errors: {} })
    getUpstreamBillingProbeSettings.mockReset().mockResolvedValue({ enabled: true })
    getAllProxies.mockReset().mockResolvedValue([])
    getAllGroups.mockReset().mockResolvedValue([{ id: 7, name: 'codex', platform: 'openai' }])
    getUpstreamBillingRatesWithEtag.mockReset().mockResolvedValue({ notModified: true, data: null })
    probeUpstreamBilling.mockReset()
    previewUpstreamGroup.mockReset()
    updateAccount.mockReset()
    refreshCredentials.mockReset()
    showError.mockReset()
    showWarning.mockReset()
  })

  it.each([true, false])('reads global error thresholds only for administrators: %s', async isAdmin => {
    auth.isAdmin = isAdmin
    const w = mountView()
    await flushPromises()
    expect(getMetricThresholds).toHaveBeenCalledTimes(isAdmin ? 1 : 0)
    w.unmount()
  })

  async function locate(query = '?account_id=42&group_id=7') {
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/admin/accounts', component: AccountsView }] })
    await router.push('/admin/accounts' + query)
    auth.isAdmin = true
    const w = mountView(true, false, router)
    await flushPromises()
    return { w, router }
  }

  it('opens an off-page account without loading, probing or editing the list and revalidates before editing', async () => {
    getById.mockResolvedValue({ ...fullAccount, id: 305, name: 'Exact', upstream_channel_binding: { channel_id: 17 } })
    const { w, router } = await locate('?account_id=305&group_id=7')
    expect(w.get('[data-testid="located-account"]').text()).toContain('Exact')
    expect(w.find('[data-testid="account-back"]').exists()).toBe(false)
    expect(w.find('a[href="/admin/upstream-channels?account_id=305&channel_id=17"]').exists()).toBe(true)
    expect(w.find('a[href="/admin/account-quality?account_id=305"]').exists()).toBe(true)
    expect(w.text()).not.toContain('redacted')
    expect(getById).toHaveBeenCalledWith(305, expect.any(AbortSignal))
    for (const fn of [listAccounts, getAllGroups, getAllProxies, probeUpstreamBilling, updateAccount, getManagementCapabilities, previewUpstreamGroup]) expect(fn).not.toHaveBeenCalled()
    expect(w.findComponent(EditAccountModalStub).exists()).toBe(false)
    await w.get('[data-testid="edit-located"]').trigger('click'); await flushPromises()
    expect(getById).toHaveBeenCalledTimes(2)
    expect(w.getComponent(EditAccountModalStub).props('account').id).toBe(305)
    expect(w.getComponent(EditAccountModalStub).props('show')).toBe(true)
    await router.push('/admin/accounts'); await flushPromises()
    expect(w.getComponent(EditAccountModalStub).props('show')).toBe(false)
    expect(listAccounts).toHaveBeenCalledTimes(1)
    expect(updateAccount).not.toHaveBeenCalled()
    w.unmount()
  })
  it('shows one reason per model, puts shared dependencies first and withdraws them on expiry', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'performance'] })
    try {
      const base = impact()
      const models = { last: [], reduced: ['one-site', 'one-key', 'fewer'], single_site: ['one-site'], shared_key: ['one-key'], partial: false, expires_at: '2026-12-21T08:00:05Z' }
      const product = { ...base.products[0]!, enabled: 3, if_closed: 2, if_opened: 3 }
      readImpact.mockResolvedValueOnce({ ...base, products: [
        { ...product, models: { last: [], reduced: ['legacy'], partial: false, expires_at: models.expires_at } },
        { ...product, id: 8, name: 'Shared', models }
      ] })
      const { w } = await locate()
      const panel = w.get('[data-testid="supply-impact"]')
      expect(panel.get('li').text()).toContain('Shared')
      expect(panel.text()).toMatch(/modelSharedKey.*one-key.*modelSingleSite.*one-site.*modelReduced.*fewer/)
      expect(panel.text().match(/one-site|one-key/g)).toHaveLength(2)
      expect(panel.text()).toContain('legacy')
      await vi.advanceTimersByTimeAsync(5001)
      expect(panel.text()).not.toMatch(/one-site|one-key|fewer|legacy|modelSharedKey|modelSingleSite/)
      expect(readImpact).toHaveBeenCalledOnce()
      expect(updateAccount).not.toHaveBeenCalled()
      w.unmount()
    } finally { vi.useRealTimers() }
  })
  it.each([
    { single_site: ['unrelated'] }, { shared_key: 'alpha' }, { single_site: null },
    { shared_key: ['alpha', 'alpha'] }, { shared_key: ['alpha'], single_site: ['alpha'] }, { single_site: ['lost'] }
  ])('drops contradictory source labels without losing verified model warnings %#', async patch => {
    const base = impact()
    const models = { last: ['lost'], reduced: ['alpha'], partial: false, expires_at: '2026-12-21T08:00:12Z', ...patch }
    readImpact.mockResolvedValueOnce({ ...base, products: [{ ...base.products[0], enabled: 3, if_closed: 2, if_opened: 3, models }] })
    const { w } = await locate()
    const panel = w.get('[data-testid="supply-impact"]')
    expect(panel.text()).toMatch(/modelLast.*lost.*modelReduced.*alpha.*modelPending/)
    expect(panel.text()).not.toMatch(/unrelated|modelSingleSite|modelSharedKey/)
    w.unmount()
  })
  it('surfaces lost model coverage ahead of account counts, then withdraws it without polling', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'performance'] })
    try {
      const base = impact()
      const models = { last: ['lost-model'], reduced: ['reduced-model'], partial: true, expires_at: '2026-12-21T08:00:05Z' }
      const product = { ...base.products[0]!, enabled: 3, if_closed: 2, if_opened: 3 }
      readImpact.mockResolvedValueOnce({ ...base, products: [product, { ...product, id: 8, name: 'At risk', models }] })
      const { w } = await locate()
      const panel = w.get('[data-testid="supply-impact"]')
      expect(panel.get('li').text()).toContain('At risk')
      expect(panel.text()).toContain('accountLink.modelLast')
      expect(panel.text()).toContain('lost-model')
      expect(panel.text()).toContain('reduced-model')
      expect(panel.text()).toContain('accountLink.modelPending')
      expect(panel.text()).not.toContain('accountLink.lastEnabled')
      await vi.advanceTimersByTimeAsync(5001)
      expect(panel.text()).not.toMatch(/lost-model|reduced-model|modelLast/)
      expect(panel.text()).toContain('Economy')
      expect(readImpact).toHaveBeenCalledTimes(1)
      w.unmount()
    } finally { vi.useRealTimers() }
  })
  it.each([
    undefined, null, { last: ['alpha'], reduced: ['alpha'] }, { last: ['alpha', 'alpha'] },
    { last: ['alpha'], expires_at: '2026-12-21T08:00:00Z' }, { last: ['alpha'], partial: 'false' },
    { last: [], reduced: ['alpha'] }, { last: [42] }
  ])('keeps counts and withholds old or contradictory model evidence %#', async patch => {
    const base = impact()
    const models = patch && { reduced: [], partial: false, expires_at: '2026-12-21T08:00:12Z', ...patch }
    readImpact.mockResolvedValueOnce({ ...base, products: [{ ...base.products[0], models }] })
    const { w } = await locate()
    const panel = w.get('[data-testid="supply-impact"]')
    expect(panel.text()).toContain('accountLink.lastEnabled')
    expect(panel.text()).toContain('accountLink.modelPending')
    expect(panel.text()).not.toMatch(/alpha|modelLast|modelReduced/)
    w.unmount()
  })
  it('separates directly linked products from raw groups, links to the exact plan and never restores on read', async () => {
    const { w } = await locate()
    expect(readImpact).toHaveBeenCalledWith([42], expect.any(AbortSignal))
    const panel = w.get('[data-testid="supply-impact"]')
    expect(panel.text()).toContain('accountLink.lastEnabled')
    expect(panel.get('a[href="/admin/upstream-overview?view=products&product_id=7"]').text()).toBe('Economy')
    expect(panel.get('a[href="/admin/account-quality?account_id=42&plan_id=51"]').exists()).toBe(true)
    expect(panel.text()).toContain('accountLink.conflict')
    expect(panel.text()).not.toContain('codex')
    expect(updateAccount).not.toHaveBeenCalled(); expect(probeUpstreamBilling).not.toHaveBeenCalled()
    w.unmount()
  })
  it('keeps the risk visible when the guard link is hidden and withdraws an old warning on refresh', async () => {
    const row = { account_id: 42, active: true, schedulable: false }
    const snapshot = (guard_restore?: string) => ({ ...impact(), products: [], switches: [{ ...row, guard_restore }] })
    readImpact.mockResolvedValueOnce(snapshot('possible')).mockResolvedValueOnce(snapshot('private-unrecognized')).mockResolvedValueOnce(snapshot())
    const { w } = await locate()
    const panel = w.get('[data-testid="supply-impact"]')
    const link = 'a[href="/admin/token-guard#restore-scheduling"]'
    expect(panel.text()).toContain('accountLink.guardRestore')
    expect(panel.get(link).attributes('rel')).toContain('noopener')
    hiddenTools.add('/admin/token-guard'); await flushPromises()
    expect(panel.find(link).exists()).toBe(false)
    expect(panel.text()).toContain('accountLink.guardRestore')
    await panel.get('button').trigger('click'); await flushPromises()
    expect(panel.text()).toContain('accountLink.guardUnknown')
    expect(panel.text()).not.toContain('private-unrecognized')
    expect(panel.text()).not.toContain('accountLink.guardRestore')
    hiddenTools.clear()
    await panel.get('button').trigger('click'); await flushPromises()
    expect(panel.text()).not.toContain('accountLink.guardUnknown')
    expect(panel.find(link).exists()).toBe(false)
    expect(updateAccount).not.toHaveBeenCalled(); expect(probeUpstreamBilling).not.toHaveBeenCalled()
    w.unmount()
  })
  it('clears incomplete or inconsistent reads, supports retry and ignores a late response after switching accounts', async () => {
    let resolve!: (data: unknown) => void
    readImpact.mockResolvedValueOnce({ ...impact(), account_ids: [5] })
      .mockResolvedValueOnce({ ...impact(), products: [{ ...impact().products[0], enabled: 0, if_opened: 2 }] })
      .mockRejectedValueOnce({ status: 503, message: 'private' })
      .mockReturnValueOnce(new Promise(done => { resolve = done }))
    const { w, router } = await locate()
    for (let i = 0; i < 3; i++) {
      const panel = w.get('[data-testid="supply-impact"]')
      expect(panel.get('[role="alert"]').text()).toContain('accountLink.impactFailed')
      expect(panel.text()).not.toContain('private'); expect(panel.text()).not.toContain('Economy')
      await panel.get('button').trigger('click'); await flushPromises()
    }
    getById.mockResolvedValueOnce({ ...fullAccount, id: 43 })
    readImpact.mockResolvedValueOnce({ ...impact(), account_ids: [43], conflicts: [], history_incomplete: true, products: [] })
    await router.push('/admin/accounts?account_id=43'); await flushPromises()
    expect(readImpact.mock.calls[3]![1].aborted).toBe(true)
    resolve(impact()); await flushPromises()
    expect(w.text()).not.toContain('Economy'); expect(w.text()).toContain('accountLink.historyUnknown')
    expect(w.text()).toContain('accountLink.noProducts'); expect(updateAccount).not.toHaveBeenCalled()
    w.unmount()
  })
  it.each(['?account_id=0','?account_id=7&account_id=42','?account_id=42&group_id=0','?account_id=1e2','?account_id=9007199254740992'])('does not fall back to a row on %s', async query => {
    const { w } = await locate(query)
    expect(w.get('[role="alert"]').text()).toContain('accountLink.invalid')
    expect(getById).not.toHaveBeenCalled(); expect(listAccounts).not.toHaveBeenCalled()
    w.unmount()
  })
  it.each([[403, 'forbidden'], [404, 'missing'], [503, 'failed']] as const)('withdraws the target after HTTP %i', async (status, key) => {
    getById.mockRejectedValueOnce({ status, message: 'private-data' })
    const { w } = await locate()
    expect(w.get('[role="alert"]').text()).toContain(`accountLink.${key}`)
    expect(w.text()).not.toContain('private-data'); expect(w.find('[data-testid="edit-located"]').exists()).toBe(false)
    expect(listAccounts).not.toHaveBeenCalled()
    w.unmount()
  })
  it('ignores a late previous account and clears after a changed binding, wrong ID or identity switch', async () => {
    let finish!: (value: unknown) => void
    getById.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const { w, router } = await locate('?account_id=999')
    await router.push('/admin/accounts?account_id=42'); await flushPromises()
    expect(getById.mock.calls[0]![1].aborted).toBe(true)
    finish({ ...fullAccount, id: 999, name: 'Previous' }); await flushPromises()
    expect(w.text()).not.toContain('Previous'); expect(w.text()).toContain('compact row')
    await router.push('/admin/accounts?account_id=42&group_id=77'); await flushPromises()
    expect(w.text()).toContain('accountLink.changed'); expect(w.text()).not.toContain('compact row')
    await router.push('/admin/accounts?account_id=123'); await flushPromises()
    expect(w.text()).toContain('accountLink.failed'); expect(w.text()).not.toContain('compact row')
    await router.push('/admin/accounts?account_id=42'); await flushPromises()
    expect(w.text()).toContain('compact row')
    auth.isAdmin = false; await flushPromises()
    expect(w.text()).toContain('accountLink.forbidden'); expect(w.text()).not.toContain('compact row')
    expect(listAccounts).not.toHaveBeenCalled(); expect(updateAccount).not.toHaveBeenCalled()
    w.unmount()
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('refreshes the saved cost after probing even with unchanged snapshot and default sorting', async () => {
    const snapshot = { status: 'ok', data: { effective_rate_multiplier: 0.14 } }
    const row = { ...listRow, type: 'apikey', extra: { cost_multiplier: 0.1, upstream_billing_probe: snapshot } }
    listAccounts.mockResolvedValue({ items: [row], total: 1, page: 1, page_size: 20, pages: 1 })
    probeUpstreamBilling.mockResolvedValue({ account_id: row.id, snapshot })
    getUpstreamBillingRatesWithEtag.mockResolvedValue({ notModified: false, data: {
      items: [{ account_id: row.id, snapshot, cost_multiplier: 0.14 }], total: 1, page: 1, page_size: 20
    } })
    const wrapper = mountView()
    await flushPromises()
    wrapper.findComponent(UpstreamBillingRateCell).vm.$emit('probe')
    await flushPromises()
    expect(probeUpstreamBilling).toHaveBeenCalledWith(row.id)
    expect(getUpstreamBillingRatesWithEtag).toHaveBeenCalled()
    expect(wrapper.findComponent(UpstreamBillingRateCell).props('account').extra?.cost_multiplier).toBe(0.14)
    wrapper.unmount()
  })

  it('preserves an account edited while a deferred probe is pending', async () => {
    const snapshot = { status: 'ok', data: { effective_rate_multiplier: 0.14 } }
    const row = { ...listRow, type: 'apikey', extra: { upstream_billing_probe: snapshot } }
    listAccounts.mockResolvedValue({ items: [row], total: 1, page: 1, page_size: 20, pages: 1 })
    let finishProbe: (value: unknown) => void = () => {}
    probeUpstreamBilling.mockReturnValue(new Promise(resolve => { finishProbe = resolve }))
    const wrapper = mountView()
    await flushPromises()
    wrapper.findComponent(UpstreamBillingRateCell).vm.$emit('probe')
    await flushPromises()
    wrapper.getComponent(EditAccountModalStub).vm.$emit('updated', { ...row, name: 'edited during probe', extra: { ...row.extra, detail_only: true } })
    const deferred = { reason: 'request_limit', scope: 'global_minute', retry_at: '2026-11-17T12:01:00Z' }
    finishProbe({ account_id: row.id, deferred })
    await flushPromises()
    const account = wrapper.findComponent(UpstreamBillingRateCell).props('account')
    expect(account.name).toBe('edited during probe')
    expect(account.extra).toMatchObject({ detail_only: true, upstream_billing_probe: snapshot, upstream_billing_probe_deferral: deferred })
    expect(showError).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('refreshes performance evidence every 30 seconds independently of unchanged list ETags', async () => {
    vi.useFakeTimers()
    const wrapper = mountView()
    await flushPromises()
    expect(getPerformance).toHaveBeenCalledWith([42], expect.any(AbortSignal))
    getPerformance.mockClear()
    await vi.advanceTimersByTimeAsync(30_000)
    await flushPromises()
    expect(getPerformance).toHaveBeenCalledTimes(1)
    expect(getPerformance).toHaveBeenCalledWith([42], expect.any(AbortSignal))
    wrapper.unmount()
  })

  it('syncs the selected row without clearing notes missing from the upstream', async () => {
    const account = { ...listRow, type: 'apikey', notes: 'local notes' }
    listAccounts.mockResolvedValue({ items: [account], total: 1, page: 1, page_size: 20, pages: 1 })
    const guard = { source: 'synthetic-source', name: account.name, notes: account.notes }
    previewUpstreamGroup.mockResolvedValueOnce({}).mockResolvedValueOnce({ name: 'New group', upstream_group_guard: guard })
    updateAccount.mockReset().mockResolvedValue({ ...account, name: 'New group' })
    const wrapper = mountView()
    await flushPromises()
    const sync = wrapper.get('button[aria-label="admin.accounts.upstreamBilling.saveGroup"]')
    await sync.trigger('click')
    await flushPromises()
    expect(updateAccount).not.toHaveBeenCalled()
    await sync.trigger('click')
    await flushPromises()
    expect(previewUpstreamGroup).toHaveBeenLastCalledWith({ account_id: account.id })
    expect(updateAccount).toHaveBeenCalledWith(account.id, { name: 'New group', upstream_group_guard: guard })
    expect(wrapper.find('[data-account-name="New group"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('clears a cached concurrency count on explicit null and retains it only for omitted edit fields', async () => {
    const account = { ...listRow, current_concurrency: 2 }
    listAccounts.mockResolvedValue({ items: [account], total: 1, page: 1, page_size: 20, pages: 1 })
    const wrapper = mountView()
    await flushPromises()
    const displayed = () => wrapper.findComponent(UpstreamBillingRateCell).props('account').current_concurrency
    wrapper.findComponent(EditAccountModalStub).vm.$emit('updated', { ...account, current_concurrency: undefined })
    await flushPromises()
    expect(displayed()).toBe(2)
    wrapper.findComponent(EditAccountModalStub).vm.$emit('updated', { ...account, current_concurrency: null })
    await flushPromises()
    expect(displayed()).toBeNull()
    wrapper.findComponent(EditAccountModalStub).vm.$emit('updated', { ...account, current_concurrency: 0 })
    await flushPromises()
    expect(displayed()).toBe(0)
    wrapper.unmount()
  })

  it.each([
    { label: 'name', edit: { name: 'Manual name' }, expected: { notes: 'Remote notes' } },
    { label: 'notes', edit: { notes: 'Manual notes' }, expected: { name: 'Remote name' } },
    { label: 'both text fields', edit: { name: 'Manual name', notes: 'Manual notes' }, expected: null },
    { label: 'credentials', edit: { credentials: { api_key: 'synthetic-replacement' } }, expected: null },
    { label: 'URL', edit: { credentials: { base_url: 'https://different.example/v1' } }, expected: null },
    { label: 'protocol URL', edit: { credentials: { api_base_urls: { chat_completions: 'https://different.example/v1' } } }, expected: null },
    { label: 'proxy', edit: { proxy_id: 9 }, expected: null },
    { label: 'platform', edit: { platform: 'gemini' }, expected: null },
    { label: 'unrelated priority', edit: { priority: 8 }, expected: { name: 'Remote name', notes: 'Remote notes' } },
    { label: 'unchanged', edit: {}, expected: { name: 'Remote name', notes: 'Remote notes' } }
  ])('protects a completed $label edit from a delayed group preview', async ({ edit, expected }) => {
    const account = { ...listRow, type: 'apikey', notes: 'Local notes' }
    const guard = { source: 'synthetic-source', name: account.name, notes: account.notes }
    listAccounts.mockResolvedValue({ items: [account], total: 1, page: 1, page_size: 20, pages: 1 })
    let resolvePreview!: (fields: Record<string, unknown>) => void
    previewUpstreamGroup.mockReturnValue(new Promise(resolve => { resolvePreview = resolve }))
    const current = { ...account, ...edit }
    updateAccount.mockImplementation(async (_id, fields) => ({ ...current, ...fields }))
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('button[aria-label="admin.accounts.upstreamBilling.saveGroup"]').trigger('click')
    // The real view's editor event replaces the list row, reproducing the stale reference.
    wrapper.findComponent(EditAccountModalStub).vm.$emit('updated', current)
    await flushPromises()
    resolvePreview({ name: 'Remote name', notes: 'Remote notes', upstream_group_guard: guard })
    await flushPromises()
    if (expected) {
      expect(updateAccount).toHaveBeenCalledTimes(1)
      expect(updateAccount).toHaveBeenCalledWith(account.id, { ...expected, upstream_group_guard: guard })
    } else {
      expect(updateAccount).not.toHaveBeenCalled()
    }
    const displayed = wrapper.findComponent(UpstreamBillingRateCell).props('account')
    expect(displayed.name).toBe(expected?.name ?? current.name)
    expect(displayed.notes).toBe(expected?.notes ?? current.notes)
    expect(displayed.priority).toBe(current.priority)
    wrapper.unmount()
  })

  it.each(['preview failure', 'patch conflict', 'missing guard', 'unmounted'])('keeps local text on %s', async (scenario) => {
    const account = { ...listRow, type: 'apikey', notes: 'Local notes' }
    listAccounts.mockResolvedValue({ items: [account], total: 1, page: 1, page_size: 20, pages: 1 })
    let resolvePreview!: (fields: Record<string, unknown>) => void
    let rejectPreview!: (error: Error) => void
    previewUpstreamGroup.mockReturnValue(new Promise((resolve, reject) => { resolvePreview = resolve; rejectPreview = reject }))
    updateAccount.mockRejectedValue({ response: { status: 409, data: { message: 'Account changed' } } })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('button[aria-label="admin.accounts.upstreamBilling.saveGroup"]').trigger('click')
    if (scenario === 'unmounted') wrapper.unmount()
    if (scenario === 'preview failure') rejectPreview(new Error('Preview failed'))
    else resolvePreview({ name: 'Remote name', ...(scenario === 'missing guard' ? {} : {
      upstream_group_guard: { source: 'synthetic-source', name: account.name, notes: account.notes }
    }) })
    await flushPromises()
    if (scenario === 'patch conflict') expect(updateAccount).toHaveBeenCalledTimes(1)
    else expect(updateAccount).not.toHaveBeenCalled()
    if (scenario !== 'unmounted') {
      expect(wrapper.findComponent(UpstreamBillingRateCell).props('account').name).toBe(account.name)
      expect(showError).toHaveBeenCalled()
      expect(wrapper.get('button[aria-label="admin.accounts.upstreamBilling.saveGroup"]').attributes('disabled')).toBeUndefined()
      wrapper.unmount()
    }
  })

  it.each([
    ['anthropic', 'oauth'], ['anthropic', 'setup-token'], ['gemini', 'oauth']
  ])('updates %s %s usage on auto-refresh without force or unrelated probes', async (platform, type) => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    vi.spyOn(window, 'matchMedia').mockImplementation(() => ({
      matches: true, addEventListener: vi.fn(), removeEventListener: vi.fn()
    }) as unknown as MediaQueryList)
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    const account = { ...listRow, platform, type }
    listAccounts.mockResolvedValue({ items: [account], total: 1, page: 1, page_size: 20, pages: 1 })
    const wrapper = mountView(true, true)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(1)
    await flushPromises()
    expect(getBatchUsage).toHaveBeenCalledTimes(1)
    expect(getBatchUsage).toHaveBeenCalledWith([42], false)

    const next = { ...account, extra: { session_window_utilization: 0.44, passive_usage_7d_utilization: 0.54 }, last_used_at: platform === 'gemini' ? '2026-11-16T10:00:00Z' : null }
    getBatchUsage.mockResolvedValue({ usage: { '42': { five_hour: { utilization: 44 }, seven_day: { utilization: 54 } } }, errors: {} })
    listWithEtag.mockResolvedValue({ notModified: false, etag: 'new', data: { items: [next], total: 1, pages: 1 } })
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(getBatchUsage).toHaveBeenCalledTimes(2)
    expect(getBatchUsage).toHaveBeenLastCalledWith([42], false)
    const cell = wrapper.findComponent({ name: 'AccountUsageCell' })
    expect(cell.props('account').last_used_at).toBe(next.last_used_at)
    expect(cell.props('batchedUsage').seven_day.utilization).toBe(54)
    cell.props('requestBatchedUsage')(cell.props('account'))
    await vi.advanceTimersByTimeAsync(1)
    expect(getBatchUsage).toHaveBeenCalledTimes(2)

    listWithEtag.mockResolvedValue({ notModified: false, etag: 'unrelated', data: { items: [{ ...next, updated_at: 'new', current_concurrency: 2, extra: { ...next.extra, unrelated: true } }], total: 1, pages: 1 } })
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(getBatchUsage).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('keeps lite=1 on the initial list request', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(listAccounts).toHaveBeenCalledWith(
      1,
      20,
      expect.objectContaining({ lite: '1' }),
      expect.objectContaining({ signal: expect.any(AbortSignal) })
    )
    wrapper.unmount()
  })

  it('sorts capacity by current concurrency and resets the page while retaining filters', async () => {
    localStorage.setItem('account-filter-values', JSON.stringify({ platform: 'openai', status: 'active' }))
    listAccounts.mockResolvedValue({ items: [listRow], total: 60, page: 1, page_size: 20, pages: 3 })
    const wrapper = mountView()
    await flushPromises()
    const table = wrapper.getComponent(DataTableStub)
    expect(table.props('columns')).toContainEqual(expect.objectContaining({ key: 'capacity', sortable: true }))

    wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    await flushPromises()
    expect(listAccounts.mock.lastCall?.[0]).toBe(2)
    table.vm.$emit('sort', 'capacity', 'desc')
    await flushPromises()
    expect(listAccounts).toHaveBeenLastCalledWith(1, 20, expect.objectContaining({
      sort_by: 'current_concurrency', sort_order: 'desc', platform: 'openai', status: 'active', lite: '1'
    }), expect.objectContaining({ signal: expect.any(AbortSignal) }))
    table.vm.$emit('sort', 'capacity', 'asc')
    await flushPromises()
    expect(listAccounts.mock.lastCall?.[2]).toMatchObject({ sort_by: 'current_concurrency', sort_order: 'asc' })
    wrapper.unmount()
  })

  it('refreshes concurrency counts together with order after a billing probe', async () => {
    localStorage.setItem('account-table-sort', JSON.stringify({ key: 'capacity', order: 'desc' }))
    const leader = { ...listRow, id: 99, current_concurrency: 9, concurrency: 100 }
    const follower = { ...listRow, current_concurrency: 2 }
    listAccounts.mockResolvedValue({ items: [leader, follower], total: 2, page: 1, page_size: 20, pages: 1 })
    const wrapper = mountView()
    await flushPromises()
    const refreshed = [{ ...follower, current_concurrency: 10 }, { ...leader, current_concurrency: 1 }]
    listAccounts.mockResolvedValue({ items: refreshed, total: 2, page: 1, page_size: 20, pages: 1 })
    getUpstreamBillingRatesWithEtag.mockResolvedValue({ notModified: false, data: {
      items: [{ account_id: 42, snapshot: null }, { account_id: 99, snapshot: null }],
      total: 2, page: 1, page_size: 20
    } })
    probeUpstreamBilling.mockResolvedValue({ account_id: 42, snapshot: { status: 'ok', data: { effective_rate_multiplier: 0.14 } } })
    wrapper.findAllComponents(UpstreamBillingRateCell)[1].vm.$emit('probe')
    await flushPromises()
    expect(listAccounts).toHaveBeenCalledTimes(2)
    expect(wrapper.getComponent(DataTableStub).props('data')).toEqual(refreshed)
    wrapper.unmount()
  })

  it('restores capacity sorting and uses server order on automatic refresh across page boundaries', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    localStorage.setItem('account-table-sort', JSON.stringify({ key: 'capacity', order: 'desc' }))
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    const refreshed = { ...listRow, id: 99, name: 'refreshed leader', current_concurrency: 9, concurrency: 100 }
    listWithEtag.mockResolvedValue({ notModified: false, etag: 'fresh-concurrency', data: {
      items: [refreshed], total: 1, page: 1, page_size: 20, pages: 1
    } })
    const wrapper = mountView()
    await flushPromises()
    expect(listAccounts.mock.lastCall?.[2]).toMatchObject({ sort_by: 'current_concurrency', sort_order: 'desc' })
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledWith(1, 20, expect.objectContaining({
      sort_by: 'current_concurrency', sort_order: 'desc', lite: '1'
    }), expect.objectContaining({ etag: null }))
    expect(wrapper.getComponent(DataTableStub).props('data')).toEqual([refreshed])
    wrapper.unmount()
  })

  it('ignores an older automatic refresh after capacity sort changes', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    let completeRefresh!: (value: unknown) => void
    listWithEtag.mockImplementation(() => new Promise(resolve => { completeRefresh = resolve }))
    const wrapper = mountView()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(6000)
    const sortedRow = { ...listRow, id: 99, name: 'new sort leader' }
    listAccounts.mockResolvedValue({ items: [sortedRow], total: 1, page: 1, page_size: 20, pages: 1 })
    wrapper.getComponent(DataTableStub).vm.$emit('sort', 'capacity', 'desc')
    await flushPromises()
    completeRefresh({ notModified: false, etag: 'old-sort', data: {
      items: [listRow], total: 1, page: 1, page_size: 20, pages: 1
    } })
    await flushPromises()
    expect(wrapper.getComponent(DataTableStub).props('data')).toEqual([sortedRow])
    wrapper.unmount()
  })

  it('hides stored upgrade progress until the global switch is enabled', async () => {
    let resolveCapabilities!: (value: { concurrency_upgrade_enabled: boolean }) => void
    getManagementCapabilities.mockReturnValueOnce(new Promise(resolve => { resolveCapabilities = resolve }))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('progress').exists()).toBe(false)

    resolveCapabilities({ concurrency_upgrade_enabled: true })
    await flushPromises()
    expect(wrapper.get('progress').attributes()).toMatchObject({ value: '1', max: '20' })
    wrapper.unmount()
  })

  it.each([false, undefined])('hides historical progress when the upgrade flag is %s', async enabled => {
    getManagementCapabilities.mockResolvedValue({ concurrency_upgrade_enabled: enabled })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('progress').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('autoConfig.tier')
    expect(wrapper.text()).not.toContain('autoConfig.progress')
    wrapper.unmount()
  })

  it('hides upgrade progress after disabling even when the account ETag is unchanged', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    getManagementCapabilities.mockResolvedValue({ concurrency_upgrade_enabled: true })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('progress').exists()).toBe(true)

    getManagementCapabilities.mockResolvedValue({ concurrency_upgrade_enabled: false })
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalled()
    expect(wrapper.find('progress').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('autoConfig.tier')
    wrapper.unmount()
  })

  it('hides upgrade progress if the switch cannot be read', async () => {
    getManagementCapabilities.mockRejectedValue(new Error('settings unavailable'))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-account-name]').exists()).toBe(true)
    expect(wrapper.find('progress').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps existing rows mounted and busy while a manual list refresh is pending', async () => {
    const wrapper = mountView()
    await flushPromises()
    const row = wrapper.get('[data-account-name="compact row"]').element
    let finish: (value: unknown) => void = () => {}
    listAccounts.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    await wrapper.get('[data-test="manual-refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.getComponent(DataTableStub).props('loading')).toBe(false)
    expect(wrapper.get('[data-account-name="compact row"]').element).toBe(row)
    expect(wrapper.find('[aria-busy="true"]').attributes()).toHaveProperty('inert')
    finish({ items: [{ ...listRow, name: 'updated row' }], total: 1, page: 1, page_size: 20, pages: 1 })
    await flushPromises()
    expect(wrapper.get('[data-account-name="updated row"]').element).toBe(row)
    expect(wrapper.find('[aria-busy="true"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('still shows initial loading when no rows are available', async () => {
    let finish: (value: unknown) => void = () => {}
    listAccounts.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.getComponent(DataTableStub).props('loading')).toBe(true)
    finish({ items: [listRow], total: 1, page: 1, page_size: 20, pages: 1 })
    await flushPromises()
    wrapper.unmount()
  })

  it('maps group_ids through the group catalog for the table cell', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.get('[data-test="account-groups"]').text()).toBe('codex')
    wrapper.unmount()
  })

  it('keeps the action menu open during internal scrolling but closes it on table scrolling', async () => {
    const wrapper = mountView(false)
    await flushPromises()

    const trigger = wrapper.findAll('button').find(button => button.text() === 'common.more')!
    await trigger.trigger('click')
    const menu = new DOMWrapper(document.body.querySelector('.action-menu-content')!)
    menu.element.dispatchEvent(new Event('scroll'))
    await flushPromises()
    expect(wrapper.findComponent(AccountActionMenu).props('show')).toBe(true)

    menu.get('button').element.dispatchEvent(new Event('scroll'))
    await flushPromises()
    expect(wrapper.findComponent(AccountActionMenu).props('show')).toBe(true)

    wrapper.getComponent(DataTableStub).element.dispatchEvent(new Event('scroll'))
    await flushPromises()
    expect(wrapper.findComponent(AccountActionMenu).props('show')).toBe(false)
    wrapper.unmount()
  })

  it('keeps lite=1 on automatic ETag refreshes', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    const wrapper = mountView()
    await flushPromises()

    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()

    expect(listWithEtag).toHaveBeenCalledWith(
      1,
      20,
      expect.objectContaining({ lite: '1' }),
      expect.objectContaining({ etag: null })
    )
    wrapper.unmount()
  })

  it('loads the full account by id before opening edit, test, and stats actions', async () => {
    const wrapper = mountView()
    await flushPromises()

    const editButton = wrapper.findAll('button').find(button => button.text().includes('common.edit'))
    expect(editButton).toBeTruthy()
    await editButton!.trigger('click')
    await flushPromises()
    expect(getById).toHaveBeenCalledWith(42)
    expect(wrapper.get('[data-test="edit-account"]').text()).toBe('compact row')

    const menu = wrapper.findComponent(AccountActionMenu)
    menu.vm.$emit('test', listRow)
    await flushPromises()
    expect(getById).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-test="test-account"]').text()).toBe('compact row')

    menu.vm.$emit('stats', listRow)
    await flushPromises()
    expect(getById).toHaveBeenCalledTimes(3)
    expect(wrapper.get('[data-test="stats-account"]').text()).toBe('compact row')
    wrapper.unmount()
  })

  it('shows the warning and patches the account after a partial Antigravity refresh', async () => {
    refreshCredentials.mockResolvedValue({
      account: { ...fullAccount, name: 'refreshed account' },
      message: 'Token refreshed, but project_id is temporarily unavailable',
      warning: 'missing_project_id_temporary'
    })
    const wrapper = mountView(false)
    await flushPromises()

    wrapper.findComponent(AccountActionMenu).vm.$emit('refresh-token', listRow)
    await flushPromises()

    expect(refreshCredentials).toHaveBeenCalledWith(42)
    expect(wrapper.get('[data-account-name]').attributes('data-account-name')).toBe('refreshed account')
    expect(showWarning).toHaveBeenCalledWith('Token refreshed, but project_id is temporarily unavailable')
    wrapper.unmount()
  })

  it('shows an error and keeps the modal closed when detail loading fails', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    getById.mockRejectedValueOnce(new Error('detail failed'))
    const wrapper = mountView()
    await flushPromises()

    const editButton = wrapper.findAll('button').find(button => button.text().includes('common.edit'))
    await editButton!.trigger('click')
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('detail failed')
    expect(wrapper.get('[data-test="edit-account"]').text()).toBe('')
    consoleError.mockRestore()
    wrapper.unmount()
  })
})
