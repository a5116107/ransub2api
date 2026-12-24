import { smartToolAllowed, smartToolVisibility } from '@/utils/smartOpsSidebar'
import { SMART_OPS_MENU_ITEMS, DEFAULT_SMART_OPS_HIDDEN_MENU_ITEMS } from '@/constants/smartOpsMenu'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { beforeEach, describe, expect, it } from 'vitest'
import SmartOpsNav from '../SmartOpsNav.vue'
import { useAdminSettingsStore } from '@/stores/adminSettings'
import { useAuthStore } from '@/stores/auth'
import { useNewFeatureNoticeStore } from '@/stores/newFeatureNotices'
import { NEW_FEATURE_NOTICES } from '@/constants/newFeatureNotices'
import type { User } from '@/types'

const smartOpsPaths = ['/admin/lottery', '/admin/auto-config', '/admin/priority-scheduling',
  '/admin/qqbot/overview', '/admin/upstream-overview', '/admin/channel-config', '/admin/account-quality', '/admin/controlled-experiments', '/admin/token-guard', '/admin/token-guard-v2', '/admin/pelican-tests', '/admin/group-cache-tests']

async function mountAt(path: string, site = false) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [...smartOpsPaths, '/admin/request-captures', '/admin/ai-ops', '/admin/harvest-flow', '/admin/oauth-apps', '/admin/load-balancer'].map(route => ({ path: route, component: { template: '<div />' } }))
  })
  await router.push(path)
  await router.isReady()
  const i18n = createI18n({ legacy: false, locale: 'zh', missingWarn: false, fallbackWarn: false, messages: { zh: {} } })
  const auth = useAuthStore(), settings = useAdminSettingsStore()
  const provide = site ? { [smartToolVisibility]: (path: string) => smartToolAllowed(path, auth, settings) } : {}
  return mount(SmartOpsNav, { global: { plugins: [router, i18n], provide } })
}

const hrefs = (wrapper: Awaited<ReturnType<typeof mountAt>>) => wrapper.findAll('a').map(link => link.attributes('href'))

describe('SmartOpsNav', () => {
  beforeEach(() => {
    localStorage.clear()
    setActivePinia(createPinia())
    useAuthStore().user = { id: 41, role: 'admin' } as User
  })

  it('applies live site preferences to all 17 paths without overriding permissions or feature flags', async () => {
    const settings = useAdminSettingsStore(), auth = useAuthStore()
    const all = SMART_OPS_MENU_ITEMS.map(item => item.path)
    expect(all).toHaveLength(17)
    expect(DEFAULT_SMART_OPS_HIDDEN_MENU_ITEMS).toHaveLength(8)
    const wrapper = await mountAt('/admin/lottery', true)
    expect(hrefs(wrapper)).toEqual(all.filter(path => !DEFAULT_SMART_OPS_HIDDEN_MENU_ITEMS.includes(path)))
    expect(wrapper.find('details').attributes('open')).toBeUndefined()
    settings.smartOpsHiddenMenuItems = []; await nextTick()
    expect(hrefs(wrapper)).toEqual(all.filter(path => path !== '/admin/request-captures'))
    settings.setRequestCaptureEnabledLocal(true); await nextTick()
    expect(hrefs(wrapper)).toEqual(all)
    const simple = { isAdmin: true, isSimpleMode: true }
    expect(smartToolAllowed('/admin/lottery', simple, settings)).toBe(false)
    expect(smartToolAllowed('/admin/oauth-apps', simple, settings)).toBe(false)
    expect(smartToolAllowed('/admin/load-balancer', simple, settings)).toBe(true)
    settings.smartOpsHiddenMenuItems = [...all, '/admin/future']; await nextTick()
    expect(hrefs(wrapper)).toEqual([])
    expect(wrapper.text()).toContain('lottery.adminTitle')
    settings.smartOpsHiddenMenuItems = []; auth.user = { id: 55, role: 'observer' } as User; await nextTick()
    expect(wrapper.find('nav').exists()).toBe(false)
    wrapper.unmount()
  })

  it.each([
    ['/admin/upstream-overview', '/admin/upstream-overview'],
    ['/admin/upstream-overview?view=configuration', '/admin/channel-config'],
  ])('marks only the active tool link for %s', async (path, active) => {
    const wrapper = await mountAt(path, true)
    const current = wrapper.findAll('[aria-current="page"]')
    expect(current).toHaveLength(1)
    expect(current[0].attributes('href')).toBe(active)
    useAdminSettingsStore().smartOpsHiddenMenuItems = [active]
    await nextTick()
    expect(wrapper.find('[aria-current="page"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps lottery administration reachable and marks the selected pool management page', async () => {
    const wrapper = await mountAt('/admin/lottery')
    expect(hrefs(wrapper)).toContain('/admin/lottery')
    expect(wrapper.find('[aria-current="page"]').text()).toBe('lottery.adminTitle')
  })

  it('keeps credential operations and hides request capture while the feature is off', async () => {
    const wrapper = await mountAt('/admin/token-guard-v2')
    expect(hrefs(wrapper)).toEqual([...smartOpsPaths, '/admin/ai-ops', '/admin/harvest-flow', '/admin/oauth-apps', '/admin/load-balancer'])
    expect(wrapper.find('[aria-current="page"]').text()).toBe('tokenGuardV2.title')
  })

  it('lists request capture before the ticket harvest flow when the feature is on', async () => {
    useAdminSettingsStore().setRequestCaptureEnabledLocal(true)
    const wrapper = await mountAt('/admin/request-captures')
    expect(hrefs(wrapper)).toEqual([...smartOpsPaths, '/admin/request-captures', '/admin/ai-ops', '/admin/harvest-flow', '/admin/oauth-apps', '/admin/load-balancer'])
    expect(wrapper.find('[aria-current="page"]').text()).toBe('admin.requestCapture.title')
  })

  it('follows the feature switch without remounting', async () => {
    const wrapper = await mountAt('/admin/pelican-tests')
    expect(hrefs(wrapper)).not.toContain('/admin/request-captures')
    useAdminSettingsStore().setRequestCaptureEnabledLocal(true)
    await nextTick()
    expect(hrefs(wrapper)).toContain('/admin/request-captures')
  })

  it('hides the AI operations entry from observers', async () => {
    useAuthStore().user = { id: 42, role: 'observer' } as User
    const wrapper = await mountAt('/admin/pelican-tests')
    expect(hrefs(wrapper)).not.toContain('/admin/ai-ops')
    expect(hrefs(wrapper)).not.toContain('/admin/qqbot/overview')
    expect(hrefs(wrapper)).not.toContain('/admin/load-balancer')
    expect(hrefs(wrapper)).not.toContain('/admin/oauth-apps')
  })

  it('keeps the AI notice in the normal nav flow so dismissing it reserves no space', async () => {
    const wrapper = await mountAt('/admin/ai-ops')
    const entry = wrapper.get('a[href="/admin/ai-ops"]')
    const badge = wrapper.get('a[href="/admin/ai-ops"] + [data-testid="new-feature-badge"]')
    expect(entry.classes()).not.toContain('pr-16')
    expect(badge.classes()).not.toContain('absolute')
    await badge.trigger('click')
    await nextTick()
    expect(wrapper.find('a[href="/admin/ai-ops"] + [data-testid="new-feature-badge"]').exists()).toBe(false)
    expect(entry.classes()).not.toContain('pr-16')
  })

  it('shares the AI notice dismissal across entries and retains it after reloading preferences', async () => {
    useNewFeatureNoticeStore().dismiss(41, NEW_FEATURE_NOTICES.protocolFeatureSwitches)
    const first = await mountAt('/admin/ai-ops')
    const second = await mountAt('/admin/auto-config')
    expect(first.find('a[href="/admin/ai-ops"] + [data-testid="new-feature-badge"]').exists()).toBe(true)
    expect(second.find('a[href="/admin/ai-ops"] + [data-testid="new-feature-badge"]').exists()).toBe(true)
    await first.get('a[href="/admin/ai-ops"] + [data-testid="new-feature-badge"]').trigger('click')
    await nextTick()
    expect(second.find('a[href="/admin/ai-ops"] + [data-testid="new-feature-badge"]').exists()).toBe(false)
    first.unmount(); second.unmount()
    setActivePinia(createPinia())
    useAuthStore().user = { id: 41, role: 'admin' } as User
    const reloaded = await mountAt('/admin/ai-ops')
    expect(reloaded.find('a[href="/admin/ai-ops"] + [data-testid="new-feature-badge"]').exists()).toBe(false)
    expect(useNewFeatureNoticeStore().isDismissed(41, NEW_FEATURE_NOTICES.protocolFeatureSwitches)).toBe(true)
    reloaded.unmount()
  })

  it('uses the provider reconciliation notice on the existing profit entry', async () => {
    const wrapper = await mountAt('/admin/channel-config')
    await wrapper.get('a[href="/admin/channel-config"] + [data-testid="new-feature-badge"]').trigger('click')
    expect(useNewFeatureNoticeStore().isDismissed(41, NEW_FEATURE_NOTICES.channelConfig)).toBe(true)
    wrapper.unmount()
  })

  it('shares quality rest dismissal across navigation entries without dismissing other features', async () => {
    const first = await mountAt('/admin/account-quality')
    const second = await mountAt('/admin/auto-config')
    const selector = 'a[href="/admin/account-quality"] + [data-testid="new-feature-badge"]'
    expect(second.find(selector).exists()).toBe(true)
    await first.get(selector).trigger('click'); await nextTick()
    expect(second.find(selector).exists()).toBe(false)
    expect(useNewFeatureNoticeStore().isDismissed(41, NEW_FEATURE_NOTICES.qualityRetestRest)).toBe(true)
    expect(useNewFeatureNoticeStore().isDismissed(41, NEW_FEATURE_NOTICES.aiOpsCodex)).toBe(false)
    first.unmount(); second.unmount()
  })
})
