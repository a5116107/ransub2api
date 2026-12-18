import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import LoadBalancerView from '../LoadBalancerView.vue'
import NewFeatureBadge from '@/components/common/NewFeatureBadge.vue'
import { NEW_FEATURE_NOTICES } from '@/constants/newFeatureNotices'
import { getClusterState, getClusterReleases, createClusterTask, decideClusterDrain, reconcileClusterTask } from '@/api/admin/loadBalancer'
import type { ClusterState } from '@/api/admin/loadBalancer'
vi.mock('vue-i18n', async (original) => ({ ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key, te: () => true }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: { id: 41, role: 'admin' } }) }))
vi.mock('@/api/admin/loadBalancer', () => ({ getClusterState: vi.fn(), getClusterReleases: vi.fn(), createClusterTask: vi.fn(), refreshCluster: vi.fn(), cancelClusterTask: vi.fn(), reconcileClusterTask: vi.fn(), decideClusterDrain: vi.fn() }))
const mounted: ReturnType<typeof mount>[] = []
const data = (): ClusterState => ({ configured: true, routing_enabled: true, site_id: 'demo', tasks: [], nodes: [
  { id: 'a', name: 'Primary A', role: 'full', stale: false, telemetry: { sampled_at: Date.now()/1000, ready: true, health: true, maintenance: false, traffic_control: true, active_requests: 3, version: '2.0.0', database: { ok: true }, redis: { ok: true } } },
  { id: 'b', name: 'Gateway B', role: 'gateway', stale: false, telemetry: { sampled_at: Date.now()/1000, ready: true, health: true, maintenance: false, traffic_control: true, active_requests: 0, version: '2.0.0' } },
] })
function withMigrations(): ClusterState {
  return {
    ...data(), worker_management: true, migration_write_enabled: true, drain_timeout_seconds: 300,
    tasks: [{ id: 'preview', kind: 'schema_preview', node_ids: ['a', 'b'], version: '2.1.0', state: 'complete',
      cancel_requested: false, created_at: 1, updated_at: 1, schema_plan: { pending: ['sample.sql'] }, steps: [] }],
  }
}
async function render(pinia = createPinia()) {
  const page = mount(LoadBalancerView, {
    global: {
      plugins: [pinia],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        SmartOpsNav: true,
        BaseDialog: { name: 'BaseDialog', props: ['show', 'closeOnEscape', 'showCloseButton'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
      },
    },
  })
  mounted.push(page); await flushPromises(); return page
}
function button(page: ReturnType<typeof mount>, text: string) { return page.findAll('button').find(b => b.text() === text)! }
beforeEach(() => { vi.resetAllMocks(); vi.useFakeTimers(); localStorage.clear(); vi.mocked(getClusterState).mockResolvedValue(data()); vi.mocked(getClusterReleases).mockResolvedValue([{ version: '2.1.0', published_at: '' }]) })
afterEach(() => { while (mounted.length) mounted.pop()!.unmount(); vi.useRealTimers() })
describe('site load balancer', () => {
  it('shows unavailable setup instead of invented nodes', async () => {
    vi.mocked(getClusterState).mockResolvedValue({ configured: false, nodes: [], tasks: [] })
    const page = await render(); expect(page.find('[data-testid="controller-unconfigured"]').exists()).toBe(true)
    expect(page.findAll('[role="tab"]')).toHaveLength(0)
  })
  it('prevents draining the last ready node and disables actions on lost observations', async () => {
    const state = data(); state.nodes[1].telemetry.ready = false
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.routing').trigger('click')
    expect(button(page, 'loadBalancer.drain').attributes('disabled')).toBeDefined()
    vi.mocked(getClusterState).mockRejectedValue(new Error('offline'))
    await vi.advanceTimersByTimeAsync(5000); await flushPromises()
    expect(page.get('[role="alert"]').text()).toContain('loadBalancer.loadFailed')
    expect(button(page, 'loadBalancer.resume').attributes('disabled')).toBeDefined()
  })
  it('defaults to the newest stable release and preselects eligible nodes', async () => {
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    expect((page.get('select').element as HTMLSelectElement).value).toBe('2.1.0')
    expect(page.findAll('input[type="checkbox"]:checked')).toHaveLength(2)
    await button(page, 'loadBalancer.selectEligibleNodes').trigger('click')
    expect(page.findAll('input[type="checkbox"]:checked')).toHaveLength(2)
    expect(button(page, 'loadBalancer.startUpgrade').attributes('disabled')).toBeUndefined()
  })
  it('submits a bounded per-upgrade drain timeout', async () => {
    const state = withMigrations(); state.drain_timeout_seconds = 600
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    const field = page.get('#lb-drain-timeout')
    await field.setValue('9')
    expect(button(page, 'loadBalancer.startUpgrade').attributes('disabled')).toBeDefined()
    await field.setValue('900')
    await vi.advanceTimersByTimeAsync(5000); await flushPromises()
    await button(page, 'loadBalancer.startUpgrade').trigger('click')
    const authorize = page.get('[data-testid="authorize-migration-write"]')
    expect((authorize.element as HTMLInputElement).checked).toBe(false)
    expect(button(page, 'loadBalancer.confirm').attributes('disabled')).toBeDefined()
    await authorize.setValue(true)
    expect(page.text()).toContain('loadBalancer.upgradeSchemaWarning')
    expect(page.text()).toContain('sample.sql')
    await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    expect(createClusterTask).toHaveBeenCalledWith(expect.objectContaining({ kind: 'upgrade', drain_timeout_seconds: 900, apply_migrations: true, preview_id:'preview' }))
  })
  it('requires an explicit confirmation for the standalone migration action', async () => {
    const state = withMigrations()
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    await button(page, 'loadBalancer.prepareDatabase').trigger('click')
    const authorize = page.get('[data-testid="authorize-migration-write"]')
    expect((authorize.element as HTMLInputElement).checked).toBe(false)
    expect(button(page, 'loadBalancer.confirm').attributes('disabled')).toBeDefined()
    await authorize.setValue(true)
    await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    expect(createClusterTask).toHaveBeenCalledWith(expect.objectContaining({
      kind: 'schema_apply', apply_migrations: true, preview_id: 'preview', node_ids: ['a','b'],
    }))
  })
  it('explains when root inventory disables migration writes', async () => {
    const state = withMigrations(); state.migration_write_enabled = false
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    expect(page.text()).toContain('loadBalancer.migrationWriteDisabled')
    expect(button(page, 'loadBalancer.prepareDatabase').attributes('disabled')).toBeDefined()
    expect(button(page, 'loadBalancer.startUpgrade').attributes('disabled')).toBeDefined()
  })
  it('blocks migration upgrades until the preview and selected nodes cover the whole site', async () => {
    const state = withMigrations(); state.tasks[0].node_ids = ['b']
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    expect(button(page, 'loadBalancer.startUpgrade').attributes('disabled')).toBeDefined()
    vi.mocked(getClusterState).mockResolvedValue({
      ...state,
      tasks: [{ ...state.tasks[0], node_ids: ['a','b'] }],
    })
    await vi.advanceTimersByTimeAsync(5000); await flushPromises()
    expect(button(page, 'loadBalancer.startUpgrade').attributes('disabled')).toBeUndefined()
    await page.findAll('input[type="checkbox"]')[1].setValue(false)
    expect(button(page, 'loadBalancer.startUpgrade').attributes('disabled')).toBeDefined()
  })
  it.each(['replaced node', 'mismatched plan', 'missing plan'])('rejects an incomplete preview: %s', async problem => {
    const state = withMigrations()
    if (problem === 'replaced node') state.tasks[0].node_ids = ['a', 'old']
    if (problem === 'mismatched plan') state.tasks[0].schema_plan!.preview_match = false
    if (problem === 'missing plan') delete state.tasks[0].schema_plan
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    expect(page.text()).toContain('loadBalancer.checkAllNodesForUpgrade')
    expect(button(page, 'loadBalancer.startUpgrade').attributes('disabled')).toBeDefined()
    if (problem !== 'missing plan') expect(button(page, 'loadBalancer.prepareDatabase').attributes('disabled')).toBeDefined()
  })
  it.each(['startUpgrade', 'prepareDatabase'])('keeps the reviewed files and rejects a changed preview for %s', async action => {
    const next = withMigrations()
    next.tasks[0].id = 'replacement'
    next.tasks[0].schema_plan = { pending: ['changed.sql'] }
    vi.mocked(getClusterState).mockResolvedValueOnce(withMigrations()).mockResolvedValue(next)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    await button(page, 'loadBalancer.' + action).trigger('click')
    const authorize = page.get('[data-testid="authorize-migration-write"]')
    await authorize.setValue(true)
    expect(button(page, 'loadBalancer.confirm').attributes('disabled')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(5000); await flushPromises()
    expect(page.get('code').text()).toBe('sample.sql')
    expect(authorize.attributes('disabled')).toBeDefined()
    expect(button(page, 'loadBalancer.confirm').attributes('disabled')).toBeDefined()
    expect(createClusterTask).not.toHaveBeenCalled()
  })
  it('preserves the entire authorized request after a lost reply', async () => {
    vi.mocked(getClusterState).mockResolvedValue(withMigrations())
    vi.mocked(createClusterTask).mockRejectedValueOnce(new Error('reply lost'))
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    await button(page, 'loadBalancer.startUpgrade').trigger('click')
    const authorize = page.get('[data-testid="authorize-migration-write"]')
    await authorize.setValue(true)
    await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    const original = JSON.parse(JSON.stringify(vi.mocked(createClusterTask).mock.calls[0][0]))
    expect(authorize.attributes('disabled')).toBeDefined()
    expect(original.apply_migrations).toBe(true)
    await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    expect(createClusterTask).toHaveBeenNthCalledWith(2, original)
  })
  it('keeps a new pending mutation actionable despite a previous reconciliation', async () => {
    const pending = { node_id: 'b', action: 'cleanup' }
    const task = { id: 'old', kind: 'upgrade' as const, node_ids: ['b'], state: 'complete',
      cancel_requested: false, created_at: 1, updated_at: 3, reconciled_at: 2, steps: [] }
    vi.mocked(getClusterState).mockResolvedValue({ ...data(), tasks: [{ ...task, pending_mutation: pending }] })
    const page = await render()
    await button(page, 'loadBalancer.tabs.routing').trigger('click')
    expect(button(page, 'loadBalancer.drain').attributes('disabled')).toBeDefined()
    await button(page, 'loadBalancer.tabs.tasks').trigger('click')
    vi.mocked(getClusterState).mockResolvedValue({ ...data(), tasks: [{ ...task, reconciled_at: 4 }] })
    await button(page, 'loadBalancer.reconcile').trigger('click')
    await flushPromises()
    expect(reconcileClusterTask).toHaveBeenCalledWith('old')
    expect(page.text()).not.toContain('loadBalancer.reconcile')
    await button(page, 'loadBalancer.tabs.routing').trigger('click')
    expect(button(page, 'loadBalancer.drain').attributes('disabled')).toBeUndefined()
  })
  it('offers no reconciliation during live cleanup even with a manual recovery marker', async () => {
    const task = { id: 'live', kind: 'upgrade' as const, node_ids: ['b'], state: 'cleaning',
      recovery: 'manual_recovery_required', cancel_requested: false, created_at: 1, updated_at: 3, steps: [] }
    vi.mocked(getClusterState).mockResolvedValue({ ...data(), tasks: [task] })
    const page = await render()
    await button(page, 'loadBalancer.tabs.tasks').trigger('click')
    expect(page.text()).not.toContain('loadBalancer.reconcile')
  })
  it('shows live drain progress and lets an operator continue the timed-out task', async () => {
    const state = data()
    state.tasks = [{ id: 'task-1', kind: 'upgrade', node_ids: ['b'], version: '2.1.0', state: 'drain_timeout_waiting', cancel_requested: false, created_at: 1, updated_at: 2, drain_progress: { node_id: 'b', started_at: 1, round: 1, remaining_seconds: 0, waited_seconds: 300, active_requests: 7, timeout_seconds: 300 }, steps: [] }]
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.tasks').trigger('click')
    expect(page.find('[data-testid="drain-progress"]').exists()).toBe(true)
    await button(page, 'loadBalancer.extendDrain').trigger('click'); await flushPromises()
    expect(decideClusterDrain).toHaveBeenCalledWith('task-1', { node_id: 'b', round: 1 }, 'continue')
  })
  it('does not retarget an open force dialog when the task advances', async () => {
    const state = data()
    const progress = { node_id: 'b', round: 1, remaining_seconds: 0, started_at: 1, waited_seconds: 300, active_requests: 7, timeout_seconds: 300 }
    const task = { id: 't', kind: 'upgrade' as const, node_ids: ['b','a'], state: 'drain_timeout_waiting', cancel_requested: false, created_at: 1, updated_at: 2, drain_progress: progress, steps: [] }
    vi.mocked(getClusterState).mockResolvedValue({ ...state, tasks: [task] })
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    await button(page, 'loadBalancer.forceAfterTimeout').trigger('click')
    expect(page.text()).toContain('loadBalancer.forceDrainWarning')
    expect(decideClusterDrain).not.toHaveBeenCalled()
    vi.mocked(getClusterState).mockResolvedValue({ ...state, tasks: [{ ...task, drain_progress: { ...progress, node_id: 'a' } }] })
    await vi.advanceTimersByTimeAsync(5000); await flushPromises()
    expect(page.get('[data-testid="confirm-force-drain"]').attributes('disabled')).toBeDefined()
  })
  it('shares and remembers the drain notice independently from older notices', async () => {
    localStorage.setItem('sub2api:new-feature-notices:v1:41', JSON.stringify([NEW_FEATURE_NOTICES.loadBalancer]))
    vi.mocked(getClusterState).mockResolvedValue({ ...data(), drain_timeout_seconds: 300 })
    const pinia = createPinia()
    const a = await render(pinia), b = await render(pinia)
    for (const page of [a, b]) await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    const badge = (page: ReturnType<typeof mount>) => page.findAllComponents(NewFeatureBadge).find(x => x.props('noticeId') === NEW_FEATURE_NOTICES.loadBalancerDrain)!
    await badge(a).get('[data-testid="new-feature-badge"]').trigger('click')
    expect(badge(b).find('[data-testid="new-feature-badge"]').exists()).toBe(false)
    const next = await render(createPinia()); await button(next, 'loadBalancer.tabs.upgrades').trigger('click')
    expect(badge(next).find('[data-testid="new-feature-badge"]').exists()).toBe(false)
    expect(next.findAll('[data-testid="new-feature-badge"]')).toHaveLength(1)
  })
  it('keeps normal upgrades gated but allows an explicit force task without readiness', async () => {
    const state = data(); state.routing_enabled = false
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    expect(page.get('[data-testid="maintenance-setup"]').text()).toContain('loadBalancer.legacyRouting')
    expect(button(page, 'loadBalancer.startUpgrade').attributes('disabled')).toBeDefined()
    expect(button(page, 'loadBalancer.forceUpgrade').attributes('disabled')).toBeUndefined()
    await button(page, 'loadBalancer.forceUpgrade').trigger('click')
    expect(page.text()).toContain('loadBalancer.forceUpgradeWarning')
    expect(page.find('#lb-drain-timeout').exists()).toBe(false)
    await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    expect(vi.mocked(createClusterTask).mock.calls[0][0]).not.toHaveProperty('apply_migrations')
    expect(createClusterTask).toHaveBeenCalledWith(expect.objectContaining({ kind: 'force_upgrade', version: '2.1.0', node_ids: ['a', 'b'] }))
  })
  it('checks all enrolled entries and syncs the worker release without changing the app selection', async () => {
    const state = data(); state.worker_management = true; state.routing_enabled = false
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    expect(page.text()).toContain('loadBalancer.checkRoutingFirst')
    await button(page, 'loadBalancer.clearSelection').trigger('click')
    await button(page, 'loadBalancer.checkIngress').trigger('click')
    await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    expect(createClusterTask).toHaveBeenCalledWith(expect.objectContaining({ kind: 'check_ingress', node_ids: ['a','b'] }))
    await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    await button(page, 'loadBalancer.syncWorkers').trigger('click')
    await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    expect(createClusterTask).toHaveBeenCalledWith(expect.objectContaining({ kind: 'sync_workers', version: '2.1.0', node_ids: ['a','b'] }))
  })
  it('distinguishes a failed health probe from an unsupported application', async () => {
    const state = data(); state.nodes[1].telemetry.health = false; state.nodes[1].telemetry.traffic_control = false
    vi.mocked(getClusterState).mockResolvedValue(state)
    const page = await render(); await button(page, 'loadBalancer.tabs.upgrades').trigger('click')
    expect(page.text()).toContain('loadBalancer.nodeOffline')
    expect(page.text()).not.toContain('loadBalancer.unsupportedDrain')
  })
  it('reuses the operation ID after an uncertain submission', async () => {
    vi.mocked(createClusterTask).mockRejectedValue(new Error('timeout'))
    const page = await render(); await button(page, 'loadBalancer.tabs.routing').trigger('click')
    await button(page, 'loadBalancer.drain').trigger('click'); await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    await button(page, 'loadBalancer.confirm').trigger('click'); await flushPromises()
    expect(createClusterTask).toHaveBeenCalledTimes(2)
    expect(vi.mocked(createClusterTask).mock.calls[0][0].id).toBe(vi.mocked(createClusterTask).mock.calls[1][0].id)
  })
  it('rechecks node eligibility before confirming an open drain dialog', async () => {
    const initial = data(), unavailable = data()
    unavailable.nodes[1].telemetry.ready = false
    vi.mocked(getClusterState).mockResolvedValueOnce(initial).mockResolvedValueOnce(unavailable)
    const page = await render(); await button(page, 'loadBalancer.tabs.routing').trigger('click')
    await button(page, 'loadBalancer.drain').trigger('click')
    await vi.advanceTimersByTimeAsync(5000); await flushPromises()
    expect(page.get('[data-testid="confirmation-unavailable"]').text()).toContain('loadBalancer.confirmUnavailable')
    expect(button(page, 'loadBalancer.confirm').attributes('disabled')).toBeDefined()
    expect(createClusterTask).not.toHaveBeenCalled()
  })
  it('locks confirmation controls while a task submission is in flight', async () => {
    let resolveTask!: (value: unknown) => void
    vi.mocked(createClusterTask).mockImplementation(() => new Promise(resolve => { resolveTask = resolve }) as never)
    const page = await render(); await button(page, 'loadBalancer.tabs.routing').trigger('click')
    await button(page, 'loadBalancer.drain').trigger('click'); await button(page, 'loadBalancer.confirm').trigger('click')
    await flushPromises()
    expect(createClusterTask).toHaveBeenCalledTimes(1)
    expect(button(page, 'loadBalancer.close').attributes('disabled')).toBeDefined()
    expect(button(page, 'loadBalancer.confirm').attributes('disabled')).toBeDefined()
    resolveTask({})
    await flushPromises()
  })
  it('supports roving tab keyboard navigation', async () => {
    const page = await render()
    const tabs = page.findAll('[role="tab"]')
    expect(tabs).toHaveLength(6)
    await tabs[0].trigger('keydown', { key: 'ArrowRight' }); await flushPromises()
    expect(page.find('#lb-tab-routing').attributes('aria-selected')).toBe('true')
    await page.find('#lb-tab-routing').trigger('keydown', { key: 'End' }); await flushPromises()
    expect(page.find('#lb-tab-tasks').attributes('aria-selected')).toBe('true')
    await page.find('#lb-tab-tasks').trigger('keydown', { key: 'Home' }); await flushPromises()
    expect(page.find('#lb-tab-overview').attributes('aria-selected')).toBe('true')
  })
  it('registers an independent notice with shared dismissal and persistence', async () => {
    localStorage.setItem('sub2api:new-feature-notices:v1:41', JSON.stringify([NEW_FEATURE_NOTICES.serverlessIPRouting]))
    const pinia=createPinia(); const a=await render(pinia); const b=await render(pinia)
    await button(a, 'loadBalancer.tabs.upgrades').trigger('click')
    await button(b, 'loadBalancer.tabs.upgrades').trigger('click')
    const badges = a.findAllComponents(NewFeatureBadge)
    expect(badges.map(badge => badge.props('noticeId'))).toContain(NEW_FEATURE_NOTICES.loadBalancer)
    expect(badges.map(badge => badge.props('noticeId'))).toContain(NEW_FEATURE_NOTICES.loadBalancerForceUpgrade)
    await badges.find(badge => badge.props('noticeId') === NEW_FEATURE_NOTICES.loadBalancer)!.get('[data-testid="new-feature-badge"]').trigger('click')
    expect(b.findAll('[data-testid="new-feature-badge"]')).toHaveLength(1)
    await badges.find(badge => badge.props('noticeId') === NEW_FEATURE_NOTICES.loadBalancerForceUpgrade)!.get('[data-testid="new-feature-badge"]').trigger('click')
    expect(b.findAll('[data-testid="new-feature-badge"]')).toHaveLength(0)
    const reloaded=await render(createPinia()); expect(reloaded.findAll('[data-testid="new-feature-badge"]')).toHaveLength(0)
    const next=mount(NewFeatureBadge,{props:{noticeId:'next-independent-fixture',userId:41},global:{plugins:[createPinia()]}});mounted.push(next)
    expect(next.find('[data-testid="new-feature-badge"]').exists()).toBe(true)
  })
})
