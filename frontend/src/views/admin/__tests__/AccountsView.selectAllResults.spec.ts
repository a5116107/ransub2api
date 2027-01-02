import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'

import AccountsView from '../AccountsView.vue'

enableAutoUnmount(afterEach)

const {
  listAccounts,
  listWithEtag,
  batchRefresh,
  batchDelete,
  deleteAccount,
  getBatchTodayStats,
  getUpstreamBillingProbeSettings,
  getAllProxies,
  getAllGroups,
  showError
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  listWithEtag: vi.fn(),
  batchRefresh: vi.fn(),
  batchDelete: vi.fn(),
  deleteAccount: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getUpstreamBillingProbeSettings: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getManagementCapabilities: vi.fn().mockResolvedValue({ web_search_enabled: false, account_quota_notify_enabled: false }),
      list: listAccounts,
      listWithEtag,
      getBatchTodayStats,
      getUpstreamBillingProbeSettings,
      batchDelete,
      delete: deleteAccount,
      batchClearError: vi.fn(),
      batchRefresh,
      bulkUpdate: vi.fn()
    },
    proxies: {
      getAll: getAllProxies
    },
    groups: {
      getAll: getAllGroups
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess: vi.fn(),
    showInfo: vi.fn()
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    token: 'test-token', isAdmin: true, user: { id: 1 }
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

const makeAccounts = (count: number) => Array.from({ length: count }, (_, index) => ({
  id: index + 1,
  name: `account-${index + 1}`,
  platform: 'grok',
  type: 'oauth',
  status: 'active',
  schedulable: true,
  created_at: '2026-07-23T00:00:00Z',
  updated_at: '2026-07-23T00:00:00Z'
}))

const AccountBulkActionsBarStub = {
  props: ['selectedIds', 'totalResults', 'selectingAll', 'allResultsSelected'],
  emits: ['select-all-results', 'select-page', 'clear', 'refresh-token', 'register', 'delete'],
  template: `
    <div>
      <span data-test="selected-count">{{ selectedIds.length }}</span>
      <span data-test="total-results">{{ totalResults }}</span>
      <span data-test="all-results-selected">{{ String(allResultsSelected) }}</span>
      <button data-test="select-page" @click="$emit('select-page')">select page</button>
      <button data-test="select-all-results" @click="$emit('select-all-results')">select all</button>
      <button data-test="clear" @click="$emit('clear')">clear</button>
      <button data-test="delete-selected" @click="$emit('delete')">delete selected</button>
      <button data-test="register" @click="$emit('register')">register</button>
      <button data-test="refresh-token" @click="$emit('refresh-token')">refresh token</button>
    </div>
  `
}

const AccountTableFiltersStub = {
  emits: ['change'],
  template: '<button data-test="change-filter" @click="$emit(\'change\')">change filter</button>'
}

const mountView = () => mount(AccountsView, {
  global: {
    stubs: {
      AppLayout: { template: '<div><slot /></div>' },
      TablePageLayout: {
        template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
      },
      DataTable: {
        props: ['data'],
        template: '<div data-test="data-table"><div v-for="row in data" :key="row.id"><slot name="cell-select" :row="row" /><slot name="cell-actions" :row="row" /></div></div>'
      },
      Pagination: true,
      NewFeatureBadge: true,
      ConfirmDialog: {
        props: ['show'],
        template: `<button v-if="show" data-test="confirm-delete" @click="$emit('confirm')" />`
      },
      AccountTableActions: { template: '<div><slot name="beforeCreate" /><slot name="after" /></div>' },
      AccountTableFilters: AccountTableFiltersStub,
      AccountBulkActionsBar: AccountBulkActionsBarStub,
      AccountActionMenu: true,
      ImportDataModal: { template: `<button data-test="imported" @click="$emit('imported', [9, 8])" />` },
      AccountSourceClaims: { props: ['ids', 'origin'], template: `<button data-test="claims" @click="$emit('close', [ids[0]])">{{ origin }}:{{ ids.join(',') }}</button>` },
      ReAuthAccountModal: true,
      AccountTestModal: true,
      AccountStatsModal: true,
      ScheduledTestsPanel: true,
      SyncFromCrsModal: true,
      TempUnschedStatusModal: true,
      ErrorPassthroughRulesModal: true,
      TLSFingerprintProfilesModal: true,
      CreateAccountModal: true,
      EditAccountModal: true,
      BulkEditAccountModal: true,
      PlatformTypeBadge: true,
      AccountCapacityCell: true,
      AccountStatusIndicator: true,
      AccountTodayStatsCell: true,
      AccountGroupsCell: true,
      AccountUsageCell: true,
      Icon: true
    }
  }
})

describe('admin AccountsView select all filtered results', () => {
  beforeEach(() => {
    localStorage.clear()
    listAccounts.mockReset()
    listWithEtag.mockReset()
    batchRefresh.mockReset()
    batchDelete.mockReset()
    deleteAccount.mockReset()
    getBatchTodayStats.mockReset()
    getUpstreamBillingProbeSettings.mockReset()
    getAllProxies.mockReset()
    getAllGroups.mockReset()
    showError.mockReset()

    listWithEtag.mockResolvedValue({
      notModified: true,
      etag: null,
      data: null
    })
    getBatchTodayStats.mockResolvedValue({ stats: {} })
    getUpstreamBillingProbeSettings.mockResolvedValue({ enabled: true, interval_minutes: 30 })
    getAllProxies.mockResolvedValue([])
    getAllGroups.mockResolvedValue([])
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it.each([
    ['UPSTREAM_POOL_ACCOUNT_BOUND', 'admin.accounts.deletePoolBound'],
    ['ACCOUNT_DELETE_BUSY', 'admin.accounts.deleteBusy'],
    ['OBSERVER_SCOPE_FORBIDDEN', 'admin.accounts.deleteOutsideScope'],
    ['UNKNOWN', 'admin.accounts.deleteFailed']
  ])('explains a rejected deletion without exposing internal details: %s', async (reason, key) => {
    listAccounts.mockResolvedValue({ items: makeAccounts(1), total: 1, page: 1, page_size: 20, pages: 1 })
    deleteAccount.mockRejectedValue({ reason, message: 'internal details' })
    const wrapper = mountView()
    await flushPromises()
    const button = wrapper.findAll('[data-test="data-table"] button').find(b => b.text() === 'common.delete')
    expect(button).toBeDefined()
    await button!.trigger('click')
    await wrapper.get('[data-test="confirm-delete"]').trigger('click')
    await flushPromises()
    expect(deleteAccount).toHaveBeenCalledWith(1)
    expect(showError).toHaveBeenCalledWith(key)
    expect(listAccounts).toHaveBeenCalledTimes(1)
  })

  it.each(['single', 'mixed'])('does not report a second delete failure when reloading fails: %s', async (mode) => {
    listAccounts.mockResolvedValueOnce({ items: makeAccounts(2), total: 2, page: 1, page_size: 20, pages: 1 })
      .mockRejectedValueOnce(new Error('list failed'))
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const wrapper = mountView()
    await flushPromises()
    if (mode === 'single') {
      deleteAccount.mockResolvedValue({})
      await wrapper.findAll('[data-test="data-table"] button').find(b => b.text() === 'common.delete')!.trigger('click')
      await wrapper.get('[data-test="confirm-delete"]').trigger('click')
    } else {
      vi.spyOn(window, 'confirm').mockReturnValue(true)
      batchDelete.mockResolvedValue({ success: 1, failed: 1, failed_ids: [2] })
      await wrapper.get('[data-test="select-page"]').trigger('click')
      await wrapper.get('[data-test="delete-selected"]').trigger('click')
    }
    await flushPromises()
    expect(listAccounts).toHaveBeenCalledTimes(2)
    expect(mode === 'single' ? deleteAccount : batchDelete).toHaveBeenCalledTimes(1)
    expect(showError.mock.calls.flat()).toEqual(mode === 'single' ? ['admin.accounts.deleteRefreshFailed']
      : ['admin.accounts.bulkActions.partialSuccess', 'admin.accounts.deleteRefreshFailed'])
    if (mode === 'mixed') expect(wrapper.getComponent(AccountBulkActionsBarStub).props('selectedIds')).toEqual([2])
  })

  it('keeps failed IDs after a mixed delete and explains each known reason once', async () => {
    listAccounts.mockResolvedValue({ items: makeAccounts(4), total: 4, page: 1, page_size: 20, pages: 1 })
    batchDelete.mockResolvedValue({
      total: 4, success: 1, failed: 3, failed_ids: [1, 3, 4],
      errors: [
        { account_id: 1, reason: 'UPSTREAM_POOL_ACCOUNT_BOUND', error: 'private' },
        { account_id: 3, reason: 'UPSTREAM_POOL_ACCOUNT_BOUND', error: 'private' },
        { account_id: 4, reason: 'ACCOUNT_DELETE_BUSY', error: 'private' }
      ]
    })
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="delete-selected"]').trigger('click')
    await flushPromises()
    expect(batchDelete).toHaveBeenCalledWith([1, 2, 3, 4])
    expect(listAccounts).toHaveBeenCalledTimes(2)
    expect(wrapper.getComponent(AccountBulkActionsBarStub).props('selectedIds')).toEqual([1, 3, 4])
    expect(showError).toHaveBeenCalledWith('admin.accounts.bulkActions.partialSuccess admin.accounts.deletePoolBound admin.accounts.deleteBusy')
  })

  it.each([
    { name: 'keeps only failed accounts selected', result: { total: 3, success: 2, failed: 1, errors: [{ account_id: 2, error: 'no refresh token available' }] }, expectedIds: [2] },
    { name: 'clears the selection after every account succeeds', result: { total: 3, success: 3, failed: 0 }, expectedIds: [] },
    { name: 'keeps the original selection when failure details are missing', result: { total: 3, success: 2, failed: 1 }, expectedIds: [1, 2, 3] },
  ])('$name after a batch token refresh and table reload', async ({ result, expectedIds }) => {
    listAccounts.mockResolvedValue({ items: makeAccounts(3), total: 3, page: 1, page_size: 20, pages: 1 })
    batchRefresh.mockResolvedValue(result)
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="refresh-token"]').trigger('click')
    await flushPromises()

    expect(batchRefresh).toHaveBeenCalledWith([1, 2, 3])
    expect(listAccounts).toHaveBeenCalledTimes(2)
    expect(wrapper.getComponent(AccountBulkActionsBarStub).props('selectedIds')).toEqual(expectedIds)
    expect(wrapper.findAll<HTMLInputElement>('[data-test="data-table"] input').map(input => input.element.checked))
      .toEqual([1, 2, 3].map(id => expectedIds.includes(id)))
    if (result.failed > 0) {
      expect(showError).toHaveBeenCalledWith('admin.accounts.bulkActions.partialSuccess')
      await wrapper.get('[data-test="refresh-token"]').trigger('click')
      await flushPromises()
      expect(batchRefresh).toHaveBeenLastCalledWith(expectedIds)
    }
    wrapper.unmount()
  })

  it('selects all matching IDs in one commit and clears the selection when filters change', async () => {
    const allAccounts = makeAccounts(45)
    listAccounts.mockImplementation(async (_page: number, pageSize: number) => {
      if (pageSize === 1000) {
        return {
          items: allAccounts,
          total: 45,
          page: 1,
          page_size: 1000,
          pages: 1
        }
      }
      return {
        items: allAccounts.slice(0, 20),
        total: 45,
        page: 1,
        page_size: 20,
        pages: 3
      }
    })

    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('45')
    expect(wrapper.get('[data-test="total-results"]').text()).toBe('45')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('true')
    expect(listAccounts).toHaveBeenCalledWith(1, 1000, expect.objectContaining({
      lite: '1',
      include_scheduler_score: '0'
    }))

    vi.useFakeTimers()
    await wrapper.get('[data-test="change-filter"]').trigger('click')
    await vi.advanceTimersByTimeAsync(300)
    await flushPromises()

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('0')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('false')
  })

  it('replaces the entire filtered selection with just this page on request', async () => {
    listAccounts.mockResolvedValue({ items: makeAccounts(2), total: 5, page: 1, page_size: 2, pages: 3 })
    const w = mountView(); await flushPromises()
    listAccounts.mockResolvedValueOnce({ items: makeAccounts(5), total: 5, page: 1, page_size: 1000, pages: 1 })
    await w.get('[data-test="select-all-results"]').trigger('click'); await flushPromises()
    expect(w.get('[data-test="selected-count"]').text()).toBe('5')
    await w.get('[data-test="select-page"]').trigger('click')
    await w.get('[data-test="register"]').trigger('click')
    expect(w.get('[data-test="claims"]').text()).toBe('selection:1,2')
  })

  it('keeps the original page selection when loading all results fails', async () => {
    const currentPage = makeAccounts(20)
    listAccounts.mockImplementation(async (_page: number, pageSize: number) => {
      if (pageSize === 1000) {
        throw new Error('load all failed')
      }
      return {
        items: currentPage,
        total: 45,
        page: 1,
        page_size: 20,
        pages: 3
      }
    })

    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="select-page"]').trigger('click')
    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('20')

    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('20')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('false')
    expect(showError).toHaveBeenCalledWith('admin.accounts.bulkActions.selectAllFailed')
  })

  it('keeps the import receipt separate and removes only confirmed IDs from each scope', async () => {
    listAccounts.mockResolvedValue({ items: makeAccounts(3), total: 3, page: 1, page_size: 20, pages: 1 })
    const wrapper = mountView(); await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="imported"]').trigger('click'); await flushPromises()
    await wrapper.get('[data-testid="claim-imported"]').trigger('click')
    expect(wrapper.get('[data-test="claims"]').text()).toBe('import:9,8')
    await wrapper.get('[data-test="claims"]').trigger('click'); await flushPromises()
    await wrapper.get('[data-testid="claim-imported"]').trigger('click')
    expect(wrapper.get('[data-test="claims"]').text()).toBe('import:8')
    await wrapper.get('[data-test="claims"]').trigger('click'); await flushPromises()
    expect(wrapper.find('[data-testid="claim-imported"]').exists()).toBe(false)
    await wrapper.get('[data-test="register"]').trigger('click')
    expect(wrapper.get('[data-test="claims"]').text()).toBe('selection:1,2,3')
    await wrapper.get('[data-test="claims"]').trigger('click'); await flushPromises()
    expect(wrapper.getComponent(AccountBulkActionsBarStub).props('selectedIds')).toEqual([2, 3])
  })
  it('ignores a late selection after manual narrowing and closes the preview when filters change', async () => {
    let resolve!: (value: unknown) => void
    const full = { items: makeAccounts(4), total: 4, page: 1, page_size: 1000, pages: 1 }
    listAccounts.mockResolvedValue({ items: makeAccounts(2), total: 4, page: 1, page_size: 2, pages: 2 })
    const wrapper = mountView(); await flushPromises()
    listAccounts.mockReturnValueOnce(new Promise(done => { resolve = done }))
    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await wrapper.get('[data-test="select-page"]').trigger('click')
    resolve(full); await flushPromises()
    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('2')
    listAccounts.mockResolvedValueOnce(full)
    await wrapper.get('[data-test="select-all-results"]').trigger('click'); await flushPromises()
    await wrapper.get('[data-test="register"]').trigger('click')
    expect(wrapper.get('[data-test="claims"]').text()).toBe('all:1,2,3,4')
    await wrapper.get('[data-test="change-filter"]').trigger('click')
    expect(wrapper.find('[data-test="claims"]').exists()).toBe(false)
  })
})
