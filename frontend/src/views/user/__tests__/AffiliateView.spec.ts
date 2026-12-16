import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import AffiliateView from '../AffiliateView.vue'

const { copyToClipboard, getAffiliateDetail, settings, refresh, rates, save, ledger, totals, error, success } = vi.hoisted(() => ({
  settings: { affiliate_enabled: true, agent_reseller_enabled: false },
  refresh: vi.fn(), rates: vi.fn(), save: vi.fn(), ledger: vi.fn(), totals: vi.fn(), error: vi.fn(), success: vi.fn(),
  copyToClipboard: vi.fn(),
  getAffiliateDetail: vi.fn(),
}))

vi.mock('@/api/user', () => ({
  default: {
    getAffiliateDetail,
    transferAffiliateQuota: vi.fn(),
    getMyAgentGroupRates: rates,
    updateMyAgentSellMultiplier: save,
    getMyAgentSettlements: ledger,
    getMyAgentTotals: totals,
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    cachedPublicSettings: settings,
    fetchPublicSettings: refresh,
    showError: error,
    showSuccess: success,
  }),
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    refreshUser: vi.fn(),
  }),
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copyToClipboard }),
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

describe('AffiliateView', () => {
  const affiliateCode = 'affiliate-code-that-is-long-enough-to-overflow-a-mobile-viewport'

  beforeEach(() => {
    vi.clearAllMocks()
    refresh.mockResolvedValue(settings)
    settings.affiliate_enabled = true
    settings.agent_reseller_enabled = false
    copyToClipboard.mockResolvedValue(true)
    getAffiliateDetail.mockResolvedValue({
      user_id: 1,
      aff_code: affiliateCode,
      inviter_id: null,
      aff_count: 0,
      aff_quota: 0,
      aff_frozen_quota: 0,
      aff_history_quota: 0,
      effective_rebate_rate_percent: 10,
      invitees: [],
    })
  })

  async function render() {
    const wrapper = mount(AffiliateView, {
      global: { stubs: { AppLayout: { template: '<main><slot /></main>' }, Icon: true } },
    })
    await flushPromises()
    return wrapper
  }

  const group = { group_id: 7, group_name: 'Standard', purchase_multiplier: 0.7, sell_multiplier: 0.9, enabled: true }
  const entry = { id: 2, group_id: 7, user_id: 5, kind: 'refund', commission_amount: '-0.00000001', settlement_status: 'pending', created_at: '2026-12-01T12:00:00Z' }
  function setupSales(agent = true, enabled = true) {
    settings.affiliate_enabled = false
    settings.agent_reseller_enabled = enabled
    getAffiliateDetail.mockResolvedValue({ is_agent: agent, aff_code: 'AGENTCODE', aff_count: 1, aff_quota: 0, aff_frozen_quota: 0, invitees: [] })
    rates.mockResolvedValue([{ ...group }])
    totals.mockResolvedValue({ commission: '900719925474.10000199', pending: '0.00000001', settled: '0' })
    ledger.mockResolvedValue([entry])
    save.mockImplementation(async (group_id, sell_multiplier) => ({ group_id, sell_multiplier }))
  }

  it('shows an eligible agent their link and sales without promising rebates', async () => {
    setupSales()
    const wrapper = await render()
    expect(wrapper.text()).toContain('AGENTCODE')
    expect(wrapper.text()).not.toContain('affiliate.stats.rebateRate')
    expect(wrapper.text()).not.toContain('affiliate.tips.line2')
    expect(wrapper.text()).toContain('900719925474.10000199')
    expect(wrapper.text()).toContain('-0.00000001')
    const input = wrapper.get('#agent-rate-7')
    for (const value of ['', '0.6', '100.1', '1.0000001']) {
      await input.setValue(value)
      expect(wrapper.get('[data-testid="save-agent-rate"]').attributes('disabled')).toBeDefined()
    }
    await input.setValue('1.000001')
    await wrapper.get('[data-testid="save-agent-rate"]').trigger('click')
    await flushPromises()
    expect(save).toHaveBeenCalledWith(7, 1.000001)
    expect(success).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="save-agent-rate"]').attributes('disabled')).toBeDefined()
  })

  it('does not load agent data for ordinary users or show inactive invitations', async () => {
    setupSales(false)
    const wrapper = await render()
    expect(wrapper.find('code').exists()).toBe(false)
    expect(wrapper.text()).toContain('affiliate.sales.notAgent')
    for (const fn of [rates, ledger, totals]) expect(fn).not.toHaveBeenCalled()
  })

  it.each([true, false])('keeps history read-only when the group or sales flag is off, sales %s', async enabled => {
    setupSales(true, enabled)
    rates.mockResolvedValue([{ ...group, enabled: !enabled }])
    const wrapper = await render()
    expect(wrapper.text()).toContain('-0.00000001')
    expect(wrapper.get('#agent-rate-7').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="save-agent-rate"]').attributes('disabled')).toBeDefined()
  })

  it('rejects an unconfirmed price and retries failed reads without inventing zero totals', async () => {
    setupSales()
    totals.mockRejectedValueOnce(new Error('offline'))
    const wrapper = await render()
    expect(wrapper.text()).not.toContain('affiliate.sales.pending')
    await wrapper.get('[data-testid="reload-agent"]').trigger('click')
    await flushPromises()
    save.mockResolvedValueOnce({ group_id: 8, sell_multiplier: 2 })
    await wrapper.get('#agent-rate-7').setValue('2')
    await wrapper.get('[data-testid="save-agent-rate"]').trigger('click')
    await flushPromises()
    expect(success).not.toHaveBeenCalled()
    expect(error).toHaveBeenCalled()
  })

  it('refreshes eligibility and clears invitations, prices and commissions after revocation', async () => {
    setupSales()
    const wrapper = await render()
    setupSales(false)
    await wrapper.get('[data-testid="reload-agent"]').trigger('click')
    await flushPromises()
    expect(refresh).toHaveBeenCalledWith(true)
    expect(wrapper.text()).not.toContain('AGENTCODE')
    expect(wrapper.text()).not.toContain('-0.00000001')
    expect(wrapper.find('#agent-rate-7').exists()).toBe(false)
    for (const fn of [rates, ledger, totals]) expect(fn).toHaveBeenCalledTimes(1)
  })

  it('discards stale data when settings fail and retries to an empty ledger', async () => {
    setupSales()
    const wrapper = await render()
    refresh.mockResolvedValueOnce(null)
    await wrapper.get('[data-testid="reload-agent"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('AGENTCODE')
    expect(wrapper.get('[role="alert"]').text()).toContain('affiliate.loadFailed')
    rates.mockResolvedValue([])
    ledger.mockResolvedValue([])
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('affiliate.sales.emptyGroups')
    expect(wrapper.text()).toContain('affiliate.sales.empty')
    expect(wrapper.find('[data-testid="more-agent-entries"]').exists()).toBe(false)
  })

  it('pages by the last entry and stops after a short page', async () => {
    setupSales()
    ledger.mockResolvedValueOnce(Array.from({ length: 100 }, (_, i) => ({ ...entry, id: 102 - i })))
    const wrapper = await render()
    await wrapper.get('[data-testid="more-agent-entries"]').trigger('click')
    await flushPromises()
    expect(ledger).toHaveBeenLastCalledWith(100, 3)
    expect(wrapper.find('[data-testid="more-agent-entries"]').exists()).toBe(false)
  })

  it('stacks long values and copy controls on mobile while retaining desktop rows', async () => {
    const wrapper = await render()
    const values = wrapper.findAll('code')
    expect(values).toHaveLength(2)
    for (const value of values) {
      expect(value.classes()).toEqual(expect.arrayContaining([
        'min-w-0',
        'break-all',
        'sm:flex-1',
        'sm:truncate',
      ]))
      expect(Array.from(value.element.parentElement?.classList ?? [])).toEqual(expect.arrayContaining([
        'flex-col',
        'items-stretch',
        'sm:flex-row',
        'sm:items-center',
      ]))
    }

    const copyButtons = wrapper.findAll('button').filter((button) =>
      ['affiliate.copyCode', 'affiliate.copyLink'].includes(button.text()),
    )
    expect(copyButtons).toHaveLength(2)
    for (const button of copyButtons) {
      expect(button.classes()).toEqual(expect.arrayContaining([
        'w-full',
        'sm:w-auto',
        'sm:shrink-0',
      ]))
    }

    await copyButtons[0].trigger('click')
    await copyButtons[1].trigger('click')
    await flushPromises()

    expect(copyToClipboard).toHaveBeenNthCalledWith(1, affiliateCode, 'affiliate.codeCopied')
    expect(copyToClipboard).toHaveBeenNthCalledWith(
      2,
      `${window.location.origin}/register?aff=${encodeURIComponent(affiliateCode)}`,
      'affiliate.linkCopied',
    )
  })
})
