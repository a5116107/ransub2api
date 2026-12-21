import { mount, flushPromises } from '@vue/test-utils'
import { createRouter, createMemoryHistory } from 'vue-router'
import { describe, it, expect, vi } from 'vitest'
import ChannelConfig from '@/components/admin/operations/ChannelConfiguration.vue'
import { profitScopeFromQuery } from '../channelConfigScope'
vi.mock('vue-i18n',()=>({useI18n:()=>({t:(key:string)=>key})}))
vi.mock('@/stores/auth',()=>({useAuthStore:()=>({user:{id:1}})}))
vi.mock('@/components/layout/AppLayout.vue',()=>({default:{template:'<main><slot /></main>'}}))
vi.mock('@/components/admin/operations/SmartOpsNav.vue',()=>({default:{template:'<nav />'}}))
vi.mock('@/components/common/NewFeatureBadge.vue',()=>({default:{template:'<span />'}}))
vi.mock('@/components/admin/operations/UpstreamChannelManager.vue',()=>({default:{template:'<div data-testid="manager" />'}}))
vi.mock('@/components/admin/operations/ProfitAnalytics.vue',()=>({default:{props:['scope'],template:'<div data-testid="profit" :data-channel="scope.channel_id" />'}}))
vi.mock('@/components/admin/operations/AccountOperations.vue',()=>({default:{props:['channelId','accountId'],template:'<div data-testid="accounts" :data-channel="channelId" :data-account="accountId" />'}}))
describe('channel configuration',()=>{
 it('preserves legacy query filters without adopting arbitrary fields',()=>{
  expect(profitScopeFromQuery({channel_id:'7',account_id:'42',page:'2',model:'fixture',from:'2026-11-01T00:00:00Z',panel:'profit',token:'discard'})).toEqual({channel_id:7,account_id:42,page:2,model:'fixture',from:'2026-11-01T00:00:00Z'})
 })
 it.each(['', '?panel=accounts', '?panel=channels', '?panel=profit'])('shows profit then combined channel management at %s', async query => {
  const router = createRouter({ history: createMemoryHistory(), routes: [{path:'/admin/channel-config',component:ChannelConfig},{path:'/admin/channels/pricing',component:{template:'<div />'}}] })
  await router.push('/admin/channel-config' + query)
  const w = mount(ChannelConfig, {global:{plugins:[router]}})
  await vi.waitFor(() => expect(w.find('[data-testid="accounts"]').exists()).toBe(true))
  const panels = w.get('[data-testid="channel-config-panels"]').element.children
  expect([...panels].map(p => [p.tagName, p.getAttribute('data-testid')])).toEqual([
   ['SECTION','config-panel-profit'], ['SECTION','config-panel-channels']
  ])
  expect(w.get('[data-testid="profit"]').isVisible()).toBe(true)
  expect(w.get('[data-testid="accounts"]').isVisible()).toBe(true)
  const directory = w.get('[data-testid="channel-directory"]')
  ;(directory.element as HTMLDetailsElement).open = true
  await directory.trigger('toggle'); await flushPromises()
  await vi.waitFor(() => expect(w.find('[data-testid="manager"]').exists()).toBe(true))
  w.unmount()
 })
 it('shares the original channel filter with earnings and rules while preserving canonical view, panel and hash', async () => {
  const router = createRouter({history:createMemoryHistory(),routes:[{path:'/admin/upstream-overview',component:ChannelConfig},{path:'/admin/channels/pricing',component:{template:'<div />'}}]})
  await router.push('/admin/upstream-overview?view=configuration&panel=accounts&channel_id=7&account_id=42#channel-heading')
  const w = mount(ChannelConfig,{global:{plugins:[router]}})
  await vi.waitFor(() => expect(w.find('[data-testid="accounts"]').exists()).toBe(true))
  expect(w.get('[data-testid="profit"]').attributes('data-channel')).toBe('7')
  expect(w.get('[data-testid="accounts"]').attributes('data-account')).toBe('42')
  expect(w.get('#channel-account-42').attributes('href')).toBe('/admin/accounts?account_id=42')
  await w.get('[data-testid="configuration-channel"]').setValue(9)
  await w.find('form').trigger('submit'); await flushPromises()
  expect(router.currentRoute.value.path).toBe('/admin/upstream-overview')
  expect(router.currentRoute.value.query).toMatchObject({view:'configuration',panel:'accounts',channel_id:'9',account_id:'0'})
  expect(router.currentRoute.value.hash).toBe('#channel-heading')
  expect(w.get('[data-testid="profit"]').attributes('data-channel')).toBe('9')
  expect(w.get('[data-testid="accounts"]').attributes('data-channel')).toBe('9')
  expect(w.find('[data-testid="workbench-nav"]').exists()).toBe(false)
  w.unmount()
 })
})
