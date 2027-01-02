import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import SubsiteConsoleView from '../SubsiteConsoleView.vue'

const { api, app, auth } = await vi.hoisted(async () => {
  const { reactive } = await import('vue')
  return {
    api: {
      list: vi.fn(), detail: vi.fn(), openingConfig: vi.fn(), create: vi.fn(), brand: vi.fn(), domains: vi.fn(), addDomain: vi.fn(),
      verify: vi.fn(), groups: vi.fn(), saveGroup: vi.fn(), customers: vi.fn(), ledger: vi.fn(),
    },
    app: reactive({ fetchPublicSettings: vi.fn(), showSuccess: vi.fn(), cachedPublicSettings: { subsites_enabled: true } }),
    auth: reactive({ user: { id: 12 } }),
  }
})
vi.mock('@/api/subsites', () => ({ subsitesAPI: api, customerPageSize: 50 }))
vi.mock('@/stores/app', () => ({ useAppStore: () => app }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('vue-i18n', async original => ({
  ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
const active = { id: 8, owner_user_id: 12, status: 'active', site_name: 'Current' }
const closed = { ...active, id: 6, status: 'closed', site_name: 'History' }
const group = { group_id: 9, group_name: 'Text', display_name: '', enabled: true, purchase_multiplier: 1, sell_multiplier: 2 }
const receipt = { id: 3, domain: 'example.org', status: 'pending', subsite_id: 8, verification_token: 'fixture-only' }

beforeEach(() => {
  vi.resetAllMocks()
  auth.user.id = 12
  app.cachedPublicSettings.subsites_enabled = true
  app.fetchPublicSettings.mockResolvedValue({ subsites_enabled: true })
  api.list.mockResolvedValue([closed, active])
  api.openingConfig.mockResolvedValue({ opening_fee: '0.00' })
  api.detail.mockImplementation(async id => ({ ...(id === 6 ? closed : active) }))
  api.domains.mockImplementation(async () => [])
  api.groups.mockImplementation(async () => [{ ...group }])
  api.addDomain.mockResolvedValue(receipt)
  api.saveGroup.mockResolvedValue({ updated: true })
  api.brand.mockResolvedValue({ updated: true })
})
async function render() {
  const view = mount(SubsiteConsoleView)
  await flushPromises()
  const get = (id: string) => view.get(`[data-testid="${id}"]`)
  const click = async (id: string) => {
    await get(id).trigger('click')
    await flushPromises()
  }
  const submit = async () => {
    await view.get('form').trigger('submit')
    await flushPromises()
  }
  return { view, get, click, submit }
}

describe('site owner console', () => {
  it.each([null, {}, { subsites_enabled: false }])('does not read or offer creation with settings %j', async settings => {
    app.fetchPublicSettings.mockResolvedValue(settings)
    const { view } = await render()
    expect(api.list).not.toHaveBeenCalled()
    expect(view.find('form').exists()).toBe(false)
    expect(view.find('[role=alert]').exists()).toBe(true)
  })

  it('starts on the open site and locks closed history without enabling a duplicate application', async () => {
    const { view, get, click } = await render()
    expect(api.detail).toHaveBeenCalledWith(8)
    await get('site').setValue('6')
    await flushPromises()
    expect(get('site_name').attributes('disabled')).toBeDefined()
    expect(view.find('[data-testid=apply]').exists()).toBe(false)
    await click('tab-domains')
    expect(view.find('[data-testid=add-domain]').exists()).toBe(false)
    await click('tab-groups')
    expect(get('save-9').attributes('disabled')).toBeDefined()
    expect(api.groups).toHaveBeenCalledWith(6)
  })

  it('shows a paid quote without allowing this form to submit', async () => {
    api.list.mockResolvedValue([])
    api.openingConfig.mockResolvedValue({ opening_fee: '4.56' })
    const { view, get, submit } = await render()
    expect(get('opening-fee').exists()).toBe(true)
    expect(view.text()).toContain('companySites.paidOpeningUnavailable')
    await get('site-name').setValue('Current')
    expect(get('apply').attributes('disabled')).toBeDefined()
    await submit()
    expect(api.create).not.toHaveBeenCalled()
  })

  it('requires explicit payment consent again after a paid quote changes', async () => {
    api.list.mockResolvedValue([])
    api.openingConfig.mockResolvedValue({ opening_fee: '4.56', paid_opening_available: true })
    api.create.mockRejectedValueOnce({ status: 409, reason: 'SITE_OPENING_FEE_CHANGED' })
    const { view, get, submit, click } = await render()
    await get('site-name').setValue('Current')
    await submit()
    expect(api.create).not.toHaveBeenCalled()
    await get('confirm-opening-fee').setValue(true)
    await submit()
    expect(api.create).toHaveBeenCalledWith('Current', 4.56, true)
    expect(view.find('[data-testid=apply]').exists()).toBe(false)
    api.openingConfig.mockResolvedValue({ opening_fee: '5.67', paid_opening_available: true })
    await click('refresh-sites')
    expect((get('confirm-opening-fee').element as HTMLInputElement).checked).toBe(false)
    expect(get('apply').attributes('disabled')).toBeDefined()
    expect(api.create).toHaveBeenCalledTimes(1)
  })

  it.each([{ status: 409, reason: 'SITE_OPENING_FEE_UNAVAILABLE' }, { status: 404 }, new Error('timeout')])(
    'keeps closed-site history usable when the quote fails (%j)', async failure => {
      api.list.mockResolvedValue([closed])
      api.openingConfig.mockRejectedValue(failure)
      api.ledger.mockResolvedValue({ totals: { commission: '5.00', pending: '0', settled: '0' }, entries: [] })
      const { view, click } = await render()
      expect(view.text()).toContain('companySites.openingFeeUnavailable')
      expect(view.find('[data-testid=apply]').exists()).toBe(false)
      await click('tab-ledger')
      expect(api.ledger).toHaveBeenCalledWith(closed.id)
      expect(view.text()).toContain('5.00')
    },
  )

  it('does not block history on a pending quote or restore the old form after an access change', async () => {
    let finish!: (value: unknown) => void
    api.list.mockResolvedValue([closed])
    api.openingConfig.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    api.ledger.mockResolvedValue({ totals: { commission: '5.00', pending: '0', settled: '0' }, entries: [] })
    const { view, click } = await render()
    await click('tab-ledger')
    expect(api.ledger).toHaveBeenCalledWith(closed.id)
    auth.user.id = 15
    app.cachedPublicSettings.subsites_enabled = false
    await flushPromises()
    expect(api.openingConfig.mock.calls[0][0].aborted).toBe(true)
    app.cachedPublicSettings.subsites_enabled = true
    await flushPromises()
    api.list.mockResolvedValue([])
    api.openingConfig.mockResolvedValue({ opening_fee: '4.56' })
    await click('refresh-sites')
    finish({ opening_fee: '0.00' })
    await flushPromises()
    expect(view.text()).not.toContain('5.00')
    expect(view.text()).toContain('companySites.paidOpeningUnavailable')
  })

  it('does not start a quote after unmount while waiting for closed-site detail', async () => {
    let finish!: (value: unknown) => void
    api.list.mockResolvedValue([closed])
    api.detail.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const { view } = await render()
    expect(api.detail).toHaveBeenCalledWith(closed.id)
    view.unmount()
    finish(closed)
    await flushPromises()
    expect(api.openingConfig).not.toHaveBeenCalled()
  })

  it('requires a refreshed quote after a zero-price submission conflicts', async () => {
    api.list.mockResolvedValue([])
    api.create.mockRejectedValueOnce({ status: 409, reason: 'SITE_OPENING_FEE_CHANGED' })
    const { view, get, submit, click } = await render()
    await get('site-name').setValue('Current')
    await submit()
    expect(view.get('[role=alert]').text()).toContain('companySites.openingFeeChanged')
    expect(view.find('[data-testid=apply]').exists()).toBe(false)
    api.openingConfig.mockResolvedValue({ opening_fee: '4.56' })
    await click('refresh-sites')
    expect(get('apply').attributes('disabled')).toBeDefined()
    expect(api.create).toHaveBeenCalledTimes(1)
    api.openingConfig.mockResolvedValue({ opening_fee: '0.00' })
    await click('refresh-sites')
    expect(get('apply').attributes('disabled')).toBeUndefined()
    expect(api.create).toHaveBeenCalledTimes(1)
  })

  it('opens the domain tab with the one-time receipt and clears it on refresh', async () => {
    const pending = { ...active, status: 'pending' }
    const initial = { ...receipt, verification_token: 'a'.repeat(48) }
    api.list.mockResolvedValueOnce([]).mockResolvedValue([pending])
    api.detail.mockResolvedValue(pending)
    api.domains.mockResolvedValue([{ ...receipt, verification_token: undefined }])
    api.create.mockResolvedValue({ ...pending, initial_domain: initial })
    const { view, get, submit, click } = await render()
    expect((get('opening-domain-mode').element as HTMLSelectElement).value).toBe('none')
    expect(view.find('[data-testid=opening-custom-domain]').exists()).toBe(false)
    await get('site-name').setValue('Shop')
    await get('opening-domain-mode').setValue('custom')
    expect(get('apply').attributes('disabled')).toBeDefined()
    await get('opening-custom-domain').setValue('Example.ORG.')
    await submit()
    expect(api.create).toHaveBeenCalledWith('Shop', 0, false, 'Example.ORG.')
    expect(api.list).toHaveBeenCalledTimes(1)
    expect(get('tab-domains').attributes('aria-pressed')).toBe('true')
    expect(view.text()).toContain(`_sub2api-verification.example.org TXT ${initial.verification_token}`)
    await click('refresh-sites')
    expect(view.text()).toContain('example.org')
    expect(view.text()).not.toContain(initial.verification_token)
  })

  const platformQuote = {
    opening_fee: '4.56', paid_opening_available: true,
    platform_domain_suffixes: ['example.org', 'hosted.example.org'],
    platform_reserved_prefixes: ['admin'], platform_prefix_min_length: 5,
  }

  it('lets the owner choose an available platform address and shows no TXT action', async () => {
    const pending = { ...active, status: 'pending' }
    const domain = { ...receipt, domain: 'north.hosted.example.org', domain_kind: 'platform', status: 'verified', verification_token: undefined }
    api.list.mockResolvedValueOnce([]).mockResolvedValue([pending])
    api.openingConfig.mockResolvedValue(platformQuote)
    api.create.mockResolvedValue({ ...pending, initial_domain: domain })
    api.detail.mockResolvedValue(pending)
    api.domains.mockResolvedValue([domain])
    const { view, get, submit } = await render()
    await get('site-name').setValue('Shop')
    await get('opening-domain-mode').setValue('platform')
    await get('opening-platform-prefix').setValue('admin')
    await get('confirm-opening-fee').setValue(true)
    expect(get('apply').attributes('disabled')).toBeDefined()
    await get('opening-platform-prefix').setValue('North')
    await get('opening-platform-suffix').setValue('hosted.example.org')
    expect(view.text()).toContain(domain.domain)
    await submit()
    expect(api.create).toHaveBeenCalledWith('Shop', 4.56, true, { prefix: 'north', suffix: 'hosted.example.org' })
    expect(get('tab-domains').attributes('aria-pressed')).toBe('true')
    expect(view.text()).toContain(domain.domain)
    expect(view.text()).not.toContain('TXT')
    expect(view.find('[data-testid=verify-3]').exists()).toBe(false)
  })

  it('does not offer platform domains with an old or empty quote', async () => {
    api.list.mockResolvedValue([])
    const { view } = await render()
    expect(view.find('option[value="platform"]').exists()).toBe(false)
  })

  it.each(['replacement', 'none', 'offline'])('drops stale consent when a suffix is withdrawn (%s)', async refresh => {
    api.list.mockResolvedValue([])
    api.openingConfig.mockResolvedValueOnce(platformQuote)
    if (refresh === 'offline') api.openingConfig.mockRejectedValue(new Error('offline'))
    else api.openingConfig.mockResolvedValue({
      ...platformQuote, opening_fee: '5.67', platform_domain_suffixes: refresh === 'replacement' ? ['new.example.org'] : [],
    })
    api.create.mockRejectedValueOnce({ status: 409, reason: 'SITE_PLATFORM_DOMAIN_UNAVAILABLE' })
    const { view, get, submit } = await render()
    await get('site-name').setValue('Shop')
    await get('opening-domain-mode').setValue('platform')
    await get('opening-platform-prefix').setValue('north')
    await get('confirm-opening-fee').setValue(true)
    await submit()
    expect(view.get('[role=alert]').text()).toBe('companySites.platformUnavailable')
    expect(view.text()).not.toContain('north.example.org')
    expect(api.create).toHaveBeenCalledTimes(1)
    if (refresh !== 'offline') {
      if (refresh === 'replacement') {
        expect((get('opening-platform-suffix').element as HTMLSelectElement).value).toBe('')
      } else {
        expect(view.find('option[value="platform"]').exists()).toBe(false)
        expect((get('opening-domain-mode').element as HTMLSelectElement).value).toBe('none')
      }
      expect((get('confirm-opening-fee').element as HTMLInputElement).checked).toBe(false)
      expect(get('apply').attributes('disabled')).toBeDefined()
    } else {
      expect(view.find('[data-testid=apply]').exists()).toBe(false)
      expect(view.text()).toContain('companySites.openingFeeUnavailable')
    }
  })

  it('keeps the form after a taken domain without retrying or retaining consent', async () => {
    api.list.mockResolvedValue([])
    api.openingConfig.mockResolvedValue({ opening_fee: '4.56', paid_opening_available: true })
    api.create.mockRejectedValue({ status: 409, reason: 'SITE_DOMAIN_TAKEN' })
    const { view, get, submit } = await render()
    await get('site-name').setValue('Shop')
    await get('opening-domain-mode').setValue('custom')
    await get('opening-custom-domain').setValue('example.org')
    await get('confirm-opening-fee').setValue(true)
    await submit()
    expect(view.get('[role=alert]').text()).toBe('companySites.domainTaken')
    expect((get('site-name').element as HTMLInputElement).value).toBe('Shop')
    expect((get('opening-custom-domain').element as HTMLInputElement).value).toBe('example.org')
    expect((get('confirm-opening-fee').element as HTMLInputElement).checked).toBe(false)
    expect(get('apply').attributes('disabled')).toBeDefined()
    expect(api.create).toHaveBeenCalledTimes(1)
    expect(api.create).toHaveBeenCalledWith('Shop', 4.56, true, 'example.org')
  })

  it('does not display a domain receipt after an access change, even if the original user returns', async () => {
    let finish!: (value: unknown) => void
    api.list.mockResolvedValue([])
    api.create.mockReturnValue(new Promise(resolve => { finish = resolve }))
    const { view, get, submit } = await render()
    await get('site-name').setValue('Shop')
    await get('opening-domain-mode').setValue('custom')
    await get('opening-custom-domain').setValue('example.org')
    await submit()
    auth.user.id = 15
    auth.user.id = 12
    finish({ ...active, status: 'pending', initial_domain: { ...receipt, verification_token: 'a'.repeat(48) } })
    await flushPromises()
    expect(view.find('[data-testid=tab-domains]').exists()).toBe(false)
    expect(view.text()).not.toContain('a'.repeat(48))
  })

  it('withholds a receipt belonging to a different site', async () => {
    api.list.mockResolvedValue([])
    api.create.mockResolvedValue({ ...active, status: 'pending', initial_domain: { ...receipt, subsite_id: 99, verification_token: 'a'.repeat(48) } })
    const { view, get, submit } = await render()
    await get('site-name').setValue('Shop')
    await get('opening-domain-mode').setValue('custom')
    await get('opening-custom-domain').setValue('example.org')
    await submit()
    expect(view.get('[role=alert]').text()).toBe('companySites.unconfirmed')
    expect(view.text()).not.toContain('a'.repeat(48))
  })

  it('submits only once while an application is in progress', async () => {
    let finish!: (value: unknown) => void
    api.list.mockResolvedValue([])
    api.create.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const { view, get } = await render()
    await get('site-name').setValue('Current')
    const form = view.get('form')
    await Promise.all([form.trigger('submit'), form.trigger('submit')])
    expect(api.create).toHaveBeenCalledTimes(1)
    expect(api.create).toHaveBeenCalledWith('Current', 0)
    finish({ ...active, status: 'pending' })
    await flushPromises()
  })

  it('allows reapplication only after closure, then reads the pending site and sanitized branding', async () => {
    const pending = { ...active, status: 'pending' }
    api.list.mockResolvedValueOnce([closed]).mockResolvedValue([closed, pending])
    api.create.mockResolvedValue(pending)
    const { get, submit, click } = await render()
    api.detail.mockResolvedValue(pending)
    await get('site-name').setValue(' Current ')
    await submit()
    expect(api.create).toHaveBeenCalledWith('Current', 0)
    expect(api.detail).toHaveBeenLastCalledWith(8)
    await get('site_name').setValue('Renamed')
    api.detail.mockResolvedValue({ ...pending, site_name: 'Updated' })
    await submit()
    expect(api.brand).toHaveBeenCalledWith(8, expect.objectContaining({ site_name: 'Renamed' }))
    expect((get('site_name').element as HTMLInputElement).value).toBe('Updated')
    await click('tab-groups')
    expect(get('save-9').attributes('disabled')).toBeDefined()
  })

  it('keeps the one-time record during DNS delay and clears it on verification or site change', async () => {
    const { get, click, submit, view } = await render()
    await click('tab-domains')
    await get('domain').setValue(receipt.domain)
    await submit()
    expect(api.addDomain).toHaveBeenCalledWith(8, receipt.domain)
    expect(view.text()).toContain(`_sub2api-verification.${receipt.domain} TXT ${receipt.verification_token}`)
    api.verify.mockRejectedValueOnce({ status: 400, message: 'pending DNS' }).mockResolvedValue({ verified: true })
    await click('verify-3')
    expect(view.text()).toContain(receipt.verification_token)
    await click('verify-3')
    expect(api.verify).toHaveBeenCalledWith(8, 3)
    expect(view.text()).not.toContain(receipt.verification_token)
    await get('domain').setValue(receipt.domain)
    await submit()
    await get('site').setValue('6')
    await flushPromises()
    expect(view.text()).not.toContain(receipt.verification_token)
  })

  it('checks precision and old purchase rate, and requires a refresh on a price conflict', async () => {
    const { get, click, submit, view } = await render()
    await click('tab-groups')
    for (const input of ['', '0.999999', '1.1111111', '101']) {
      await get('sell-9').setValue(input)
      expect(get('save-9').attributes('disabled')).toBeDefined()
      await submit()
    }
    expect(api.saveGroup).not.toHaveBeenCalled()
    await get('sell-9').setValue('1.000001')
    api.saveGroup.mockRejectedValueOnce({ status: 409 })
    await submit()
    expect(api.saveGroup).toHaveBeenCalledWith(8, { ...group, sell_multiplier: 1.000001 })
    expect(view.get('[role=alert]').text()).toContain('conflict')
    expect(view.find('form').exists()).toBe(false)
    expect(app.showSuccess).not.toHaveBeenCalled()
    await click('refresh-sites')
    await click('tab-groups')
    await submit()
    expect(app.showSuccess).toHaveBeenCalledOnce()
  })

  it('pages customers and drops private records on permission change', async () => {
    api.customers.mockResolvedValueOnce(Array.from({ length: 50 }, (_, id) => ({ id, username: 'First' })))
      .mockResolvedValueOnce([{ id: 99, username: 'Last' }]).mockRejectedValueOnce({ status: 403 })
    const { get, click, view } = await render()
    await click('tab-customers')
    await click('next')
    expect(api.customers).toHaveBeenLastCalledWith(8, 2)
    expect(view.text()).toContain('Last')
    expect(view.text()).not.toContain('First')
    expect(get('next').attributes('disabled')).toBeDefined()
    await click('prev')
    expect(view.text()).not.toContain('Last')
    expect(view.find('form').exists()).toBe(false)
  })

  it('discards a late list response after the site feature is disabled', async () => {
    let finish!: (value: unknown) => void
    api.list.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const { view } = await render()
    app.cachedPublicSettings.subsites_enabled = false
    await flushPromises()
    finish([active])
    await flushPromises()
    expect(api.detail).not.toHaveBeenCalled()
    expect(view.find('form').exists()).toBe(false)
  })

  it('removes the selected site and customers when switching account', async () => {
    api.customers.mockResolvedValueOnce([{ id: 7, username: 'PrivateCustomer' }])
    const { view, click } = await render()
    await click('tab-customers')
    expect(view.text()).toContain('PrivateCustomer')
    auth.user.id = 15
    await flushPromises()
    expect(view.text()).not.toContain('PrivateCustomer')
    expect(view.find('[data-testid=site]').exists()).toBe(false)
  })

  it('reads only the chosen ledger and discards it on failed reload or changed ownership', async () => {
    api.ledger.mockResolvedValue({ totals: { commission: '900719925474.10000199', pending: '-0.00000001', settled: '0' }, entries: [] })
    const { view, click } = await render()
    expect(api.ledger).not.toHaveBeenCalled()
    await click('tab-ledger')
    expect(view.text()).toContain('900719925474.10000199')
    api.detail.mockResolvedValueOnce({ ...active, owner_user_id: 999 })
    await click('refresh-sites')
    expect(view.text()).not.toContain('900719925474.10000199')
    expect(api.ledger).toHaveBeenCalledOnce()
    expect(view.find('form').exists()).toBe(false)
    api.list.mockRejectedValueOnce(new Error('offline'))
    await click('refresh-sites')
    expect(view.find('form').exists()).toBe(false)
  })
})
