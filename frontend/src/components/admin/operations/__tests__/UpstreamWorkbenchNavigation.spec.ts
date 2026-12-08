import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'
import Workbench from '../UpstreamAnalytics.vue'
import { readOperations } from '@/api/admin/upstreamOperations'

vi.mock('vue-i18n', async original => ({ ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/api/admin/upstreamOperations', () => ({ readOperations: vi.fn() }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: defineComponent({ template: '<main><slot /></main>' }) }))
vi.mock('../SmartOpsNav.vue', () => ({ default: defineComponent({ template: '<nav />' }) }))
vi.mock('../ChannelConfiguration.vue', () => ({ default: defineComponent({ template: '<section data-testid="configuration"><input data-testid="config-draft" /></section>' }) }))
vi.mock('../ProcurementSourceInventory.vue', () => ({ default: defineComponent({ template: '<section data-testid="inventory" />' }) }))
vi.mock('../ProcurementProductImpact.vue', () => ({ default: defineComponent({ template: '<section />' }) }))
vi.mock('../ProcurementCatalogManager.vue', () => ({ default: defineComponent({ template: '<section />' }) }))
vi.mock('../ProcurementSupplyIssues.vue', () => ({ default: defineComponent({ template: '<section />' }) }))
const wrappers: ReturnType<typeof mount>[] = []
beforeEach(() => { vi.resetAllMocks(); vi.mocked(readOperations).mockResolvedValue({ scope: {}, usage: { summary: {}, members: [], rows: [], accounts: [], catalog: [] }, quality: { status: 'unsupported_scope' }, errors: { status: 'unsupported_scope' } } as never) })
afterEach(() => wrappers.splice(0).forEach(w => w.unmount()))
async function open(url: string) {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/admin/upstream-overview', component: Workbench }] })
  await router.push(url)
  const w = mount(RouterView, { global: { plugins: [router] } }); wrappers.push(w)
  await vi.waitFor(() => expect(w.find('[data-testid="workbench-nav"]').exists()).toBe(true)); await flushPromises()
  return { router, w }
}
describe('single workbench view navigation', () => {
  it('cold-opens configuration without overview calls, restores filters, and survives back/forward', async () => {
    const { router, w } = await open('/admin/upstream-overview?view=configuration&channel_id=7&panel=profit#profit-heading')
    await vi.waitFor(() => expect(w.find('[data-testid="configuration"]').exists()).toBe(true))
    expect(readOperations).not.toHaveBeenCalled()
    expect(w.find('[data-testid="refresh-operations"]').exists()).toBe(false)
    await w.get('[data-testid="workbench-tab-inventory"]').trigger('click'); await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ view: 'inventory', channel_id: '7', panel: 'profit' })
    expect(router.currentRoute.value.hash).toBe('#profit-heading')
    expect(w.find('[data-testid="configuration"]').exists()).toBe(false)
    router.back(); await vi.waitFor(() => expect(w.find('[data-testid="configuration"]').exists()).toBe(true))
    expect(router.currentRoute.value.query.view).toBe('configuration')
    router.forward(); await vi.waitFor(() => expect(w.find('[data-testid="inventory"]').exists()).toBe(true))
  })
  it('keeps the default all view free of configuration and cancels a pending overview when settings opens', async () => {
    let deliver!: (value: unknown) => void
    vi.mocked(readOperations).mockImplementationOnce(() => new Promise(resolve => { deliver = resolve as typeof deliver }))
    const { w } = await open('/admin/upstream-overview')
    const signal = vi.mocked(readOperations).mock.calls[0]![1]!
    expect(w.find('[data-testid="configuration"]').exists()).toBe(false)
    await w.get('[data-testid="workbench-tab-configuration"]').trigger('click'); await flushPromises()
    expect(signal.aborted).toBe(true)
    deliver({ usage: { summary: { requests: 999 } } }); await flushPromises()
    expect(w.find('[data-testid="workbench-overview"]').exists()).toBe(false)
    expect(w.text()).not.toContain('999')
  })
})
