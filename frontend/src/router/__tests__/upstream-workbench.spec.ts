import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, reactive } from 'vue'
import { createPinia } from 'pinia'
import { flushPromises, mount } from '@vue/test-utils'
import { RouterView } from 'vue-router'
import router from '@/router'
import App from '@/App.vue'
import { channelConfigurationLocation, isWorkbenchMenuActive, upstreamWorkbenchView } from '../upstreamWorkbench'
import { loadLocaleMessages } from '@/i18n'

const state = vi.hoisted(() => ({
  announcements: { reset: vi.fn(), fetchAnnouncements: vi.fn() },
  tickets: { reset: vi.fn(), refresh: vi.fn() },
  subscriptions: { clear: vi.fn(), fetchActiveSubscriptions: vi.fn(async () => []), startPolling: vi.fn() },
  app: { fetchPublicSettings: vi.fn(), siteName: 'Fixture', publicSettingsLoaded: true, cachedPublicSettings: {}, backendModeEnabled: false },
}))
const app = reactive(state.app)
const auth = reactive({ user: { id: 7 }, isAuthenticated: true, isAdmin: true, isObserver: false, isSimpleMode: false, canManageAccounts: true, hasPendingAuthSession: false, checkAuth: vi.fn() })
const compliance = reactive({ reset: vi.fn(), initialized: true, shouldShow: false, fetchStatus: vi.fn().mockResolvedValue({}) })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/api/setup', () => ({ getSetupStatus: async () => ({ needs_setup: false }) }))
vi.mock('@/stores/announcements', () => ({ useAnnouncementStore: () => state.announcements }))
vi.mock('@/stores/supportTickets', () => ({ useSupportTicketStore: () => state.tickets }))
vi.mock('@/stores/subscriptions', () => ({ useSubscriptionStore: () => state.subscriptions }))
vi.mock('@/stores/app', () => ({ useAppStore: () => app }))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))
vi.mock('@/stores/adminCompliance', () => ({ useAdminComplianceStore: () => compliance }))
vi.mock('@/composables/useNavigationLoading', () => ({ useNavigationLoadingState: () => ({ startNavigation: vi.fn(), endNavigation: vi.fn() }) }))
vi.mock('@/composables/useRoutePrefetch', () => ({ useRoutePrefetch: () => ({ triggerPrefetch: vi.fn(), cancelPendingPrefetch: vi.fn() }) }))
vi.mock('@/views/admin/UpstreamChannelOperationsView.vue', () => ({ default: defineComponent({ template: '<main data-testid="canonical-workbench" />' }) }))
vi.mock('@/views/admin/AccountsView.vue', () => ({ default: defineComponent({ template: '<main data-testid="accounts" />' }) }))
vi.mock('@/views/user/DashboardView.vue', () => ({ default: defineComponent({ template: '<main data-testid="user-dashboard" />' }) }))
vi.mock('@/views/auth/LoginView.vue', () => ({ default: defineComponent({ template: '<main data-testid="login" />' }) }))

let wrapper: ReturnType<typeof mount> | undefined
beforeEach(async () => { Object.assign(auth, { isAuthenticated: true, isAdmin: true, isObserver: false }); localStorage.clear(); vi.spyOn(window, 'scrollTo').mockImplementation(() => {}); await loadLocaleMessages('en') })
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  compliance.shouldShow = false
  compliance.initialized = true
  app.backendModeEnabled = false
  app.publicSettingsLoaded = true
  vi.useRealTimers()
  vi.clearAllMocks()
  vi.restoreAllMocks()
})

function mountApp() {
  return mount(App, { global: {
    plugins: [createPinia(), router], mocks: { $t: (key: string) => key },
    stubs: { NavigationProgress: true, Toast: true, AdminComplianceDialog: true, AnnouncementPopup: true,
      EmptyState: { template: `<button data-testid="retry" @click="$emit('action')" />` } }
  } })
}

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
    Object.assign(auth, { isAuthenticated: role !== 'anonymous', isAdmin: false, isObserver: role === 'observer' })
    await router.push('/admin/channel-config?channel_id=7#channel-heading'); await router.isReady()
    expect(router.currentRoute.value.path).toBe(role === 'anonymous' ? '/login' : '/dashboard')
    if (role === 'anonymous') expect(router.currentRoute.value.query.redirect).toContain('view=configuration')
  })
  it('skips self-service on observer restore, navigation and foreground until site settings permit it', async () => {
    Object.assign(auth, { isAdmin: false, isObserver: true })
    app.publicSettingsLoaded = false
    await router.push('/admin/accounts')
    wrapper = mountApp()
    await flushPromises()
    app.backendModeEnabled = true
    app.publicSettingsLoaded = true
    await router.push('/admin/accounts?page=2')
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(wrapper.get('[data-testid="accounts"]').exists()).toBe(true)
    expect(state.subscriptions.fetchActiveSubscriptions).not.toHaveBeenCalled()
    expect(state.subscriptions.startPolling).not.toHaveBeenCalled()
    expect(state.announcements.fetchAnnouncements).not.toHaveBeenCalled()
    expect(state.tickets.refresh).not.toHaveBeenCalled()

    vi.useFakeTimers()
    app.backendModeEnabled = false
    await flushPromises()
    expect(state.subscriptions.startPolling).toHaveBeenCalledOnce()
    vi.clearAllMocks()
    app.backendModeEnabled = true
    await flushPromises()
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(61000)
    expect(state.subscriptions.clear).toHaveBeenCalledOnce()
    expect(state.announcements.reset).toHaveBeenCalledOnce()
    expect(state.announcements.fetchAnnouncements).not.toHaveBeenCalled()
    expect(state.tickets.refresh).not.toHaveBeenCalled()
  })
  it('retains administrator self-service in backend mode', async () => {
    app.backendModeEnabled = true
    await router.push('/admin/accounts')
    wrapper = mountApp()
    await flushPromises()
    expect(state.subscriptions.startPolling).toHaveBeenCalledOnce()
    expect(state.announcements.fetchAnnouncements).toHaveBeenCalledOnce()
  })
  it('waits for first confirmation, preserves open forms on a later lock and removes the view on role loss', async () => {
    compliance.shouldShow = true
    await router.push('/admin/upstream-channels?channel_id=7#check')
    wrapper = mountApp()
    await flushPromises()
    const view = '[data-testid="canonical-workbench"]'
    expect(wrapper.find(view).exists()).toBe(false)
    expect(compliance.fetchStatus).not.toHaveBeenCalled()
    compliance.shouldShow = false
    await flushPromises()
    const original = wrapper.get(view).element
    expect(router.currentRoute.value.query.channel_id).toBe('7')
    expect(router.currentRoute.value.hash).toBe('#check')
    compliance.shouldShow = true
    await flushPromises()
    expect(wrapper.get(view).element).toBe(original)
    compliance.shouldShow = false
    auth.isAdmin = false
    await flushPromises()
    expect(wrapper.find(view).exists()).toBe(false)
    expect(router.currentRoute.value.path).toBe('/dashboard')
  })
  it.each(['observer', 'user', 'signed-out'])('rechecks a restored admin already changed to %s before mount', async role => {
    await router.push('/admin/upstream-overview')
    Object.assign(auth, { isAdmin: false, isObserver: role === 'observer', isAuthenticated: role !== 'signed-out' })
    wrapper = mountApp()
    await flushPromises()
    expect(wrapper.find('[data-testid="canonical-workbench"]').exists()).toBe(false)
    expect(router.currentRoute.value.path).toBe(role === 'observer' ? '/admin/accounts' : role === 'user' ? '/dashboard' : '/login')
  })
  it('keeps an unreadable status retryable before mounting the destination', async () => {
    await router.push('/admin/upstream-overview')
    compliance.initialized = false
    compliance.fetchStatus.mockRejectedValueOnce(new Error('offline'))
    wrapper = mountApp()
    await flushPromises()
    expect(wrapper.find('[data-testid="canonical-workbench"]').exists()).toBe(false)
    compliance.fetchStatus.mockImplementationOnce(async () => { compliance.initialized = true })
    await wrapper.get('[data-testid="retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="canonical-workbench"]').exists()).toBe(true)
  })
  it('allows the scoped account page after a pending administrator becomes an observer', async () => {
    compliance.shouldShow = true
    await router.push('/admin/accounts')
    wrapper = mountApp()
    await flushPromises()
    expect(wrapper.find('[data-testid="accounts"]').exists()).toBe(false)
    auth.isAdmin = false
    auth.isObserver = true
    await flushPromises()
    expect(compliance.reset).toHaveBeenCalledOnce()
    expect(wrapper.get('[data-testid="accounts"]').exists()).toBe(true)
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
