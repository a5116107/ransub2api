import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { createPinia } from 'pinia'
import { flushPromises, mount } from '@vue/test-utils'
import { RouterView } from 'vue-router'
import router from '@/router'
import { channelConfigurationLocation, isWorkbenchMenuActive, upstreamWorkbenchView } from '../upstreamWorkbench'
import { loadLocaleMessages } from '@/i18n'

const state = vi.hoisted(() => ({
  auth: { isAuthenticated: true, isAdmin: true, isObserver: false, isSimpleMode: false, canManageAccounts: true, hasPendingAuthSession: false, checkAuth: vi.fn() },
  app: { siteName: 'Fixture', publicSettingsLoaded: true, cachedPublicSettings: {}, backendModeEnabled: false },
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => state.auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => state.app }))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))
vi.mock('@/stores/adminCompliance', () => ({ useAdminComplianceStore: () => ({ initialized: true }) }))
vi.mock('@/composables/useNavigationLoading', () => ({ useNavigationLoadingState: () => ({ startNavigation: vi.fn(), endNavigation: vi.fn() }) }))
vi.mock('@/composables/useRoutePrefetch', () => ({ useRoutePrefetch: () => ({ triggerPrefetch: vi.fn(), cancelPendingPrefetch: vi.fn() }) }))
vi.mock('@/views/admin/UpstreamChannelOperationsView.vue', () => ({ default: defineComponent({ template: '<main data-testid="canonical-workbench" />' }) }))
vi.mock('@/views/user/DashboardView.vue', () => ({ default: defineComponent({ template: '<main data-testid="user-dashboard" />' }) }))
vi.mock('@/views/auth/LoginView.vue', () => ({ default: defineComponent({ template: '<main data-testid="login" />' }) }))

let wrapper: ReturnType<typeof mount> | undefined
beforeEach(async () => { Object.assign(state.auth, { isAuthenticated: true, isAdmin: true, isObserver: false }); localStorage.clear(); vi.spyOn(window, 'scrollTo').mockImplementation(() => {}); await loadLocaleMessages('en') })
afterEach(() => { wrapper?.unmount(); wrapper = undefined; vi.restoreAllMocks() })

describe('legacy channel routes converge without losing filters or authorization', () => {
  it.each([
    ['/admin/channel-config', 'profit'], ['/admin/channel-operations', 'channels'], ['/admin/upstream-channels', 'channels'],
    ['/admin/profit-operations', 'profit'], ['/admin/account-ops', 'accounts'],
  ])('opens the single workbench from %s', async (path, panel) => {
    await router.push(path + '?channel_id=7&account_id=42&page=2&model=fixture&panel=profit&view=inventory#channel-heading')
    await router.isReady()
    wrapper = mount(RouterView, { global: { plugins: [createPinia(), router] } }); await flushPromises()
    expect(router.currentRoute.value.path).toBe('/admin/upstream-overview')
    expect(router.currentRoute.value.query).toEqual({ channel_id: '7', account_id: '42', page: '2', model: 'fixture', panel, view: 'configuration' })
    expect(router.currentRoute.value.hash).toBe('#channel-heading')
    expect(router.currentRoute.value.meta.requiresAdmin).toBe(true)
    expect(wrapper.get('[data-testid="canonical-workbench"]').exists()).toBe(true)
  })
  it.each(['observer', 'user', 'anonymous'])('preserves the original admin boundary for %s', async role => {
    Object.assign(state.auth, { isAuthenticated: role !== 'anonymous', isAdmin: false, isObserver: role === 'observer' })
    await router.push('/admin/channel-config?channel_id=7#channel-heading'); await router.isReady()
    expect(router.currentRoute.value.path).toBe(role === 'anonymous' ? '/login' : '/dashboard')
    if (role === 'anonymous') expect(router.currentRoute.value.query.redirect).toContain('view=configuration')
  })
  it('does not convert malformed or repeated view selectors into extra configuration access', () => {
    for (const value of [undefined, null, 'unknown', ['configuration', 'products']]) expect(upstreamWorkbenchView(value)).toBe('overview')
    expect(upstreamWorkbenchView('all')).toBe('all')
    expect(channelConfigurationLocation({ query: { channel_id: '7', panel: 'accounts' }, hash: '#x' })).toEqual({ path: '/admin/upstream-overview', query: { channel_id: '7', panel: 'accounts', view: 'configuration' }, hash: '#x' })
    const current = { path: '/admin/upstream-overview', query: { view: 'configuration' } }
    expect(isWorkbenchMenuActive('/admin/channel-config', current)).toBe(true)
    expect(isWorkbenchMenuActive('/admin/upstream-overview', current)).toBe(false)
  })
})
