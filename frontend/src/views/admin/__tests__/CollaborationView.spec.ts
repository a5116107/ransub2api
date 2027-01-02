import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import CollaborationView from '../CollaborationView.vue'

const { api, publish } = vi.hoisted(() => ({
  api: {
    settings: vi.fn(), saveSettings: vi.fn(), list: vi.fn(), setStatus: vi.fn(),
    groups: vi.fn(), saveGroup: vi.fn(), settle: vi.fn(),
  },
  publish: vi.fn(),
}))
vi.mock('@/api/admin/collaboration', () => ({ collaborationAPI: api }))
vi.mock('@/api/admin/affiliates', () => ({ default: {}, affiliatesAPI: {} }))
vi.mock('@/api/admin/groups', () => ({ default: { getAll: async () => [
  { id: 7, name: 'Standard', subscription_type: 'standard' },
  { id: 8, name: 'Subscription', subscription_type: 'subscription' },
] } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ fetchPublicSettings: publish }) }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string, args: unknown) => key + (args ? JSON.stringify(args) : '') }),
}))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))

const settings = { teams_enabled: false, subsites_enabled: true }
const site = { id: 11, site_name: 'East', owner_user_id: 3, status: 'pending' }
const closed = { ...site, id: 12, site_name: 'West', status: 'closed' }
const group = { group_id: 7, group_name: 'Standard', enabled: true, display_name: 'East rate', purchase_multiplier: 1, sell_multiplier: 2 }
const batch = (period: { start: string; end: string }) => ({
  id: 81, entry_count: 3, agent_user_id: 3, period_start: period.start, period_end: period.end,
  amount: '-0.00000001', replayed: true,
})
let admin = 520
beforeEach(() => {
  vi.resetAllMocks()
  sessionStorage.clear()
  localStorage.setItem('auth_user', JSON.stringify({ id: ++admin }))
  api.settings.mockResolvedValue(settings)
  api.list.mockResolvedValue([site, closed])
  api.groups.mockImplementation(async id => id === 11 ? [group] : [])
  api.setStatus.mockResolvedValue({ updated: true })
  api.saveGroup.mockResolvedValue({ updated: true })
  api.saveSettings.mockImplementation(async next => {
    api.settings.mockResolvedValue(next)
    return next
  })
  api.settle.mockImplementation(async (_, period) => batch(period))
})
async function render() {
  const view = mount(CollaborationView, { global: { stubs: {
    ConfirmDialog: { props: ['show', 'message'], template: `<button v-if="show" data-testid="confirm" @click="$emit('confirm')">{{ message }}</button>` },
    TotpStepUpDialog: { props: ['controller'], template: `<button v-if="controller.visible.value" data-testid="verify" @click="controller.onVerified()">verify</button>` },
  } } })
  await flushPromises()
  const get = (id: string) => view.get(`[data-testid="${id}"]`)
  async function click(id: string) {
    await get(id).trigger('click')
    await flushPromises()
  }
  async function submit(form = 0) {
    await view.findAll('form')[form].trigger('submit')
    await flushPromises()
  }
  async function settle() {
    const [start, end] = view.findAll('input[type="datetime-local"]')
    await start.setValue('2026-11-01T00:00')
    await end.setValue('2026-12-01T00:00')
    await click('settle')
    await click('confirm')
  }
  return { view, get, click, submit, settle }
}

describe('collaboration administration', () => {
  it('does not invent defaults when reading a legacy response or a failed request', async () => {
    api.settings.mockResolvedValueOnce({ teams_enabled: false }).mockRejectedValueOnce(new Error('offline'))
    const { view, click } = await render()
    expect(view.find('form').exists()).toBe(false)
    await click('refresh')
    expect(view.get('[role="alert"]').text()).toContain('offline')
    expect(view.find('form').exists()).toBe(false)
    await click('refresh')
    expect(view.find('form').exists()).toBe(true)
    expect(api.saveSettings).not.toHaveBeenCalled()
  })

  it('checks both switches again after the step-up prompt before overwriting them', async () => {
    const { view, click, get, submit } = await render()
    await get('teams').setValue(true)
    api.saveSettings.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' })
    await submit()
    api.settings.mockResolvedValueOnce({ ...settings, subsites_enabled: false })
    await click('verify')
    expect(api.saveSettings).toHaveBeenCalledTimes(1)
    expect(view.get('[role="alert"]').text()).toContain('settingsConflict')
    expect(view.find('form').exists()).toBe(false)
  })

  it.each([true, false])('requires both admin and public confirmation, published=%s', async current => {
    const { view, get, submit } = await render()
    const next = { ...settings, teams_enabled: true }
    publish.mockResolvedValue(current ? next : settings)
    await get('teams').setValue(true)
    await submit()
    expect(api.saveSettings).toHaveBeenCalledWith(next)
    expect(api.settings).toHaveBeenCalledTimes(3)
    expect(publish).toHaveBeenCalledWith(true)
    expect(view.find('[role="status"]').exists()).toBe(current)
    if (!current) expect(view.get('[role="alert"]').text()).toContain('publishPending')
  })

  const platformSettings = {
    ...settings, subsite_platform_domain_suffixes: ['example.org'],
    subsite_platform_reserved_prefixes: ['admin'], subsite_platform_prefix_min_length: 5,
  }

  it('saves platform settings and accepts only the normalized values read back', async () => {
    api.settings.mockResolvedValue(platformSettings)
    const saved = { ...platformSettings, subsite_platform_domain_suffixes: ['host.example.org'], subsite_platform_prefix_min_length: 7 }
    api.saveSettings.mockImplementationOnce(async () => {
      api.settings.mockResolvedValue(saved)
      return saved
    })
    publish.mockResolvedValue(settings)
    const { view, get, submit } = await render()
    await get('platform-suffixes').setValue('Host.Example.org.\nhost.example.org')
    await get('platform-min').setValue('7')
    await submit()
    expect(api.saveSettings).toHaveBeenCalledWith({ ...settings,
      subsite_platform_domain_suffixes: ['Host.Example.org.', 'host.example.org'], subsite_platform_prefix_min_length: 7 })
    expect(view.get('[role=status]').text()).toBe('companySites.saved')
    expect((get('platform-suffixes').element as HTMLTextAreaElement).value).toBe('host.example.org')
  })

  it('does not claim success when an old endpoint ignores platform fields', async () => {
    api.settings.mockResolvedValue(platformSettings)
    api.saveSettings.mockImplementationOnce(async () => settings)
    publish.mockResolvedValue(settings)
    const { view, get, submit } = await render()
    await get('platform-suffixes').setValue('host.example.org')
    await submit()
    expect(view.get('[role=alert]').text()).toBe('companySites.unconfirmed')
    expect(view.find('[role=status]').exists()).toBe(false)
  })

  it('can repair an invalid suffix list by saving it empty', async () => {
    api.settings.mockResolvedValue({ ...platformSettings, subsite_platform_domain_suffixes: null })
    const saved = { ...platformSettings, subsite_platform_domain_suffixes: [] }
    api.saveSettings.mockImplementationOnce(async () => {
      api.settings.mockResolvedValue(saved)
      return saved
    })
    publish.mockResolvedValue(settings)
    const { view, get, submit } = await render()
    expect(view.text()).toContain('platformSettingsInvalid')
    expect(get('save-settings').attributes('disabled')).toBeUndefined()
    await submit()
    expect(api.saveSettings).toHaveBeenCalledWith({ ...settings, subsite_platform_domain_suffixes: [] })
    expect(view.get('[role=status]').text()).toBe('companySites.saved')
    expect(view.text()).not.toContain('platformSettingsInvalid')
  })

  it('clears pricing and settlement when switching sites fails', async () => {
    const { view, click, get } = await render()
    await click('site-11')
    await get('group').setValue('7')
    expect(view.text()).toContain('East rate')
    api.groups.mockRejectedValueOnce(new Error('offline'))
    await click('site-12')
    expect(view.text()).not.toContain('East rate')
    expect(view.find('[data-testid="settle"]').exists()).toBe(false)
    expect(get('site-11').attributes('aria-pressed')).toBe('false')
  })

  it('confirms the site before closing and leaves only historical settlement available', async () => {
    const { view, click, get, settle } = await render()
    await click('site-11')
    await click('closed')
    expect(api.setStatus).not.toHaveBeenCalled()
    expect(get('confirm').text()).toContain('East')
    api.list.mockResolvedValueOnce([{ ...site, status: 'closed' }, closed])
    await click('confirm')
    expect(api.setStatus).toHaveBeenCalledWith(11, 'closed')
    for (const id of ['active', 'suspended', 'group']) expect(view.find(`[data-testid="${id}"]`).exists()).toBe(false)
    await settle()
    expect(api.settle).toHaveBeenCalledWith(11, expect.any(Object))
  })

  it('rejects a different owner on status readback', async () => {
    const { view, click } = await render()
    await click('site-11')
    await click('active')
    api.list.mockResolvedValueOnce([{ ...site, status: 'active', owner_user_id: 4 }])
    await click('confirm')
    expect(view.get('[role="alert"]').text()).toContain('unconfirmed')
    expect(view.find('[role="status"]').exists()).toBe(false)
  })

  it('does not replay a completed write on a readback challenge', async () => {
    const { view, click } = await render()
    await click('site-11')
    await click('suspended')
    api.list.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' })
    await click('confirm')
    expect(view.find('[data-testid="verify"]').exists()).toBe(false)
    expect(view.find('[role="alert"]').exists()).toBe(true)
    expect(api.setStatus).toHaveBeenCalledTimes(1)
  })

  it('only offers standard groups and checks rates before saving', async () => {
    const { get, click, view, submit } = await render()
    await click('site-11')
    expect(get('group').text()).not.toContain('Subscription')
    await get('group').setValue('7')
    for (const invalid of ['', '-1', '2.000001', '0.1234567']) {
      await get('purchase').setValue(invalid)
      await submit(1)
    }
    await get('purchase').setValue('0.123456')
    await get('sell').setValue('100.000001')
    await submit(1)
    expect(api.saveGroup).not.toHaveBeenCalled()
    await get('sell').setValue('100')
    const expected = { ...group, purchase_multiplier: 0.123456, sell_multiplier: 100 }
    api.groups.mockResolvedValueOnce([expected])
    await submit(1)
    expect(api.saveGroup).toHaveBeenCalledWith(11, expected)
    expect(view.find('[role="status"]').exists()).toBe(true)
    expect(view.text()).toContain('0.123456')
  })

  it.each([{ display_name: 'other' }, { enabled: false }, { sell_multiplier: 3 }])('rejects changed price fields %j', async change => {
    const { get, click, view, submit } = await render()
    await click('site-11')
    await get('group').setValue('7')
    api.groups.mockResolvedValueOnce([{ ...group, ...change }])
    await submit(1)
    expect(view.get('[role="alert"]').text()).toContain('unconfirmed')
    expect(view.find('[role="status"]').exists()).toBe(false)
  })

  it('isolates retries by site for the same owner and range, releasing only confirmed batches', async () => {
    const { view, click, settle } = await render()
    api.settle.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockRejectedValueOnce(new Error('timeout'))
    await click('site-11')
    await settle()
    await click('verify')
    const calls = api.settle.mock.calls
    expect(calls[1]).toEqual(calls[0])
    expect(calls[0][1].operation_id).toMatch(/^site-settle-/)
    await click('site-12')
    await settle()
    expect(calls[2][1].operation_id).not.toBe(calls[0][1].operation_id)
    await click('site-11')
    api.settle.mockImplementationOnce(async (_, period) => ({ ...batch(period), agent_user_id: 4 }))
    await settle()
    expect(calls[3]).toEqual(calls[0])
    expect(view.find('[role="status"]').exists()).toBe(false)
    await settle()
    expect(calls[4]).toEqual(calls[0])
    expect(view.get('[role="status"]').text()).toContain('-0.00000001')
    await settle()
    expect(calls[5][1].operation_id).not.toBe(calls[0][1].operation_id)
  })
})
