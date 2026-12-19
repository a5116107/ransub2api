import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AdminAgentResellerView from '../AdminAgentResellerView.vue'

const { api, showError, showSuccess } = vi.hoisted(() => ({
  api: {
    listAgents: vi.fn(), setAgentEnabled: vi.fn(), listAgentRates: vi.fn(), listAgentLedger: vi.fn(),
    getAgentTotals: vi.fn(), setAgentPurchaseRate: vi.fn(), setAgentGroupEnabled: vi.fn(),
    settleAgent: vi.fn(), reverseAgentUsage: vi.fn(),
  },
  showError: vi.fn(), showSuccess: vi.fn(),
}))
vi.mock('@/api/admin/affiliates', () => ({ default: api, affiliatesAPI: api }))
vi.mock('@/api/admin/groups', () => ({ default: { getAll: async () => [
  { id: 7, name: 'Assigned', subscription_type: 'standard' },
  { id: 8, name: 'Standard', subscription_type: 'standard' },
  { id: 9, name: 'Excluded', subscription_type: 'subscription' },
] } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess }) }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string, args: unknown) => key + (args ? JSON.stringify(args) : '') }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))

const row = { id: 41, group_id: 7, user_id: 5, kind: 'accrual', commission_amount: '900719925474.10000199', settlement_status: 'pending', created_at: '2026-12-01T12:00:00Z' }
const rate = { group_id: 7, group_name: 'Assigned', purchase_multiplier: 1, sell_multiplier: 2, enabled: true }
let admin = 410
beforeEach(() => {
  vi.resetAllMocks()
  sessionStorage.clear()
  localStorage.setItem('auth_user', JSON.stringify({ id: ++admin }))
  api.listAgents.mockResolvedValue([1, 2, 3].map(user_id => ({ user_id, email: `agent${user_id}@test.invalid`, is_agent: user_id !== 3 })))
  api.listAgentRates.mockResolvedValue([rate])
  api.listAgentLedger.mockResolvedValue([row])
  api.getAgentTotals.mockResolvedValue({ commission: '1.00000000', pending: '0', settled: '1.00000000' })
  api.setAgentPurchaseRate.mockImplementation(async (agent_user_id, group_id, purchase_multiplier) => ({ agent_user_id, group_id, purchase_multiplier }))
  api.setAgentEnabled.mockImplementation(async (user_id, is_agent) => ({ user_id, is_agent }))
  api.setAgentGroupEnabled.mockImplementation(async (agent_user_id, group_id, enabled) => ({ agent_user_id, group_id, enabled }))
  api.settleAgent.mockImplementation(async (agent_user_id, period) => ({ agent_user_id, ...period, amount: '0.00000001', id: 8, entry_count: 2, replayed: true }))
})
async function render() {
  const view = mount(AdminAgentResellerView, { global: { stubs: {
    ConfirmDialog: { props: ['show', 'message'], template: `<button v-if="show" data-testid="confirm" @click="$emit('confirm')">{{ message }}</button>` },
    TotpStepUpDialog: { props: ['controller'], template: `<button v-if="controller.visible.value" data-testid="verify" @click="controller.onVerified()">verify</button>` },
  } } })
  await flushPromises()
  const get = (id: string) => view.get(`[data-testid="${id}"]`)
  async function click(id: string) {
    await get(id).trigger('click')
    await flushPromises()
  }
  return { view, click, get }
}

describe('admin agent sales', () => {
  it('discards late responses after switching users and validates purchase precision and ceiling', async () => {
    let resolve!: (value: unknown) => void
    api.listAgentRates.mockReturnValueOnce(new Promise(done => { resolve = done }))
    const { click, view, get } = await render()
    await click('profile-1')
    await click('profile-2')
    resolve([{ ...rate, group_name: 'Wrong user' }])
    await flushPromises()
    expect(view.text()).not.toContain('Wrong user')
    expect(view.text()).toContain(row.commission_amount)
    expect(get('new-group').findAll('option')).toHaveLength(2)
    for (const invalid of ['', '-1', '2.000001', '1.0000001']) {
      await get('rate-7').setValue(invalid)
      expect(get('save-7').attributes('disabled')).toBeDefined()
    }
    await get('rate-7').setValue('1.000001')
    await click('save-7')
    expect(api.setAgentPurchaseRate).toHaveBeenCalledWith(2, 7, 1.000001)
    await click('toggle-7')
    expect(api.setAgentGroupEnabled).toHaveBeenCalledWith(2, 7, false)
    await get('new-group').setValue('8')
    await get('new-rate').setValue('0.625')
    await view.findAll('form')[1].trigger('submit')
    await flushPromises()
    expect(api.setAgentPurchaseRate).toHaveBeenLastCalledWith(2, 8, 0.625)
  })

  it('requires confirmation and repeats only the intended change after step-up', async () => {
    const { click, view, get } = await render()
    await click('profile-3')
    expect(get('toggle-7').attributes('disabled')).toBeDefined()
    api.setAgentEnabled.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' })
    await click('access')
    expect(api.setAgentEnabled).not.toHaveBeenCalled()
    await click('confirm')
    expect(showSuccess).not.toHaveBeenCalled()
    await click('verify')
    expect(api.setAgentEnabled.mock.calls).toEqual([[3, true], [3, true]])
    expect(showSuccess).toHaveBeenCalledTimes(1)
    expect(view.find('select').exists()).toBe(true)
    api.setAgentEnabled.mockResolvedValueOnce({ user_id: 1, is_agent: false })
    await click('access')
    await click('confirm')
    expect(showError).toHaveBeenCalledOnce()
    expect(showSuccess).toHaveBeenCalledTimes(1)
  })

  it('rechecks grants on reload by exact ID and blocks writes if the user leaves the site', async () => {
    const { click, view, get } = await render()
    await click('profile-1')
    const email = 'agent1@test.invalid'
    api.listAgents.mockResolvedValueOnce([{ user_id: 2, is_agent: true }, { user_id: 1, email, is_agent: false }])
    await click('reload')
    expect(api.listAgents).toHaveBeenLastCalledWith(email)
    expect(get('rate-7').attributes('disabled')).toBeDefined()
    expect(get('access').text()).toContain('grant')
    expect(view.text()).toContain(row.commission_amount)
    api.listAgents.mockResolvedValueOnce([{ user_id: 2, email, is_agent: true }])
    await click('reload')
    expect(get('access').attributes('disabled')).toBeDefined()
    expect(view.text()).not.toContain(row.commission_amount)
    expect(view.find('[role="alert"]').exists()).toBe(true)
  })

  it('keeps the period on retry but clears it when switching users', async () => {
    const { click, view } = await render()
    await click('profile-1')
    const from = () => view.get<HTMLInputElement>('input[type=datetime-local]')
    await from().setValue('2025-10-10T10:10')
    await click('profile-1')
    expect(from().element.value).toBe('2025-10-10T10:10')
    await click('profile-2')
    expect(from().element.value).not.toBe('2025-10-10T10:10')
  })

  it('does not display the preceding receipt or release the key for a mismatched settlement', async () => {
    const { click, view } = await render()
    await click('profile-1')
    const [from, until] = view.findAll('input[type=datetime-local]')
    await from.setValue('2026-09-01T00:00')
    await until.setValue('2026-10-01T00:00')
    await click('settle')
    await click('confirm')
    expect(view.get('[role="status"]').text()).toContain('0.00000001')
    api.settleAgent.mockImplementationOnce(async (_, period) => ({ ...period, agent_user_id: 2, id: 1, amount: '1.00000000', entry_count: 1 }))
    await click('settle')
    await click('confirm')
    expect(showError).toHaveBeenCalledOnce()
    expect(view.find('[role="status"]').exists()).toBe(false)
    await click('settle')
    await click('confirm')
    expect(api.settleAgent.mock.calls[2]).toEqual(api.settleAgent.mock.calls[1])
  })

  it('clears old totals on read failure and blocks all writes', async () => {
    const { click, view, get } = await render()
    await click('profile-1')
    api.getAgentTotals.mockRejectedValueOnce(new Error('offline'))
    await click('profile-2')
    expect(view.find('[role="alert"]').exists()).toBe(true)
    expect(view.text()).not.toContain(row.commission_amount)
    expect(get('access').attributes('disabled')).toBeDefined()
    expect(view.find('input[type=number]').exists()).toBe(false)
  })

  it('reuses the exact period and operation on uncertain outcomes, releasing it only after confirmation', async () => {
    const { click, get, view } = await render()
    await click('profile-1')
    const [from, until] = view.findAll('input[type="datetime-local"]')
    await from.setValue('2025-01-01T00:00')
    await until.setValue('2026-12-01T00:00')
    expect(get('settle').attributes('disabled')).toBeDefined()
    await from.setValue('2026-11-01T00:00')
    api.settleAgent.mockRejectedValueOnce(new Error('timeout'))
    await click('settle')
    await click('confirm')
    expect(showSuccess).not.toHaveBeenCalled()
    await click('settle')
    await click('confirm')
    expect(api.settleAgent.mock.calls[1]).toEqual(api.settleAgent.mock.calls[0])
    expect(view.get('[role="status"]').text()).toContain('0.00000001')
    await click('settle')
    await click('confirm')
    expect(api.settleAgent.mock.calls[2][1].operation_id).not.toEqual(api.settleAgent.mock.calls[0][1].operation_id)
  })

  it('pages by last ID and suppresses reversal of refunds and already reversed entries', async () => {
    api.listAgentLedger.mockResolvedValueOnce(Array.from({ length: 100 }, (_, i) => ({ ...row, id: 102-i })))
    const { click, get, view } = await render()
    await click('profile-1')
    api.listAgentLedger.mockResolvedValueOnce([{ ...row, id: 2, kind: 'refund', original_id: 3 }])
    await click('more-agent-entries')
    expect(api.listAgentLedger).toHaveBeenLastCalledWith(1, 3)
    for (const id of ['reverse-2', 'reverse-3', 'more-agent-entries']) expect(view.find(`[data-testid="${id}"]`).exists()).toBe(false)
    api.reverseAgentUsage.mockRejectedValueOnce(new Error('timeout')).mockResolvedValueOnce({ agent_user_id: 1, entry_id: 4, reversed: true })
    await click('reverse-4')
    expect(get('confirm').text()).toContain(row.commission_amount)
    await click('confirm')
    await click('reverse-4')
    await click('confirm')
    expect(api.reverseAgentUsage.mock.calls[0]).toEqual(api.reverseAgentUsage.mock.calls[1])
    expect(api.reverseAgentUsage).toHaveBeenCalledWith(1, 4, expect.stringMatching(/^agent-reverse-/))
  })
})
