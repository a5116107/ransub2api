import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { useAnnouncementStore } from '@/stores/announcements'
import AnnouncementTicker from '../AnnouncementTicker.vue'

const motion = vi.hoisted(() => ({ reduce: false }))
vi.mock('@vueuse/core', async importOriginal => ({
  ...await importOriginal<typeof import('@vueuse/core')>(),
  useMediaQuery: () => motion.reduce
}))
vi.mock('@/api', () => ({ announcementsAPI: {} }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const notice = {
  id: 3, title: 'Maintenance', content: 'Details', notify_mode: 'silent' as const,
  created_at: '2026-12-01', updated_at: '2026-12-01', show_in_header: true
}

enableAutoUnmount(afterEach)
beforeEach(() => { setActivePinia(createPinia()) })
afterEach(() => { motion.reduce = false; vi.useRealTimers() })

describe('announcement ticker', () => {
  it('cycles automatically with only the announcement detail button', async () => {
    const second = { ...notice, id: 2, title: 'Pricing', content: '**Updated** [prices](/plans) <script>hidden</script>\nMore' }
    useAnnouncementStore().visibleAnnouncements = [notice, second]
    const wrapper = mount(AnnouncementTicker, { global: { stubs: { Transition: true } } })
    expect(wrapper.findAll('button')).toHaveLength(1)
    expect(wrapper.get('.subject').text()).toBe('Maintenance')
    await wrapper.get('.moving').trigger('animationend')
    expect(wrapper.emitted('open')).toBeUndefined()
    expect(wrapper.get('.subject').text()).toBe('Pricing')
    expect(wrapper.get('.summary').text()).toBe('Updated prices')
    expect(wrapper.find('script, a').exists()).toBe(false)
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('open')).toEqual([[second]])
    await wrapper.get('.moving').trigger('animationend')
    expect(wrapper.get('.subject').text()).toBe('Maintenance')
  })

  it('offers manual navigation without opening or marking a reduced-motion notice', async () => {
    motion.reduce = true
    const store = useAnnouncementStore()
    const second = { ...notice, id: 2, title: 'Pricing' }
    store.visibleAnnouncements = [notice, second]
    const wrapper = mount(AnnouncementTicker, { global: { stubs: { Transition: true } } })
    await wrapper.get('[aria-label="announcements.next"]').trigger('click')
    expect(wrapper.get('.subject').text()).toBe('Pricing')
    expect(wrapper.emitted('open')).toBeUndefined()
    await wrapper.get('.rail').trigger('click')
    expect(wrapper.emitted('open')).toEqual([[second]])
    store.visibleAnnouncements = [notice]
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.advance').exists()).toBe(false)
    expect(wrapper.get('.subject').text()).toBe('Maintenance')
  })

  it('ignores a click after expiry even before a suspended tab runs the timeout', async () => {
    vi.useFakeTimers()
    const end = Date.now() + 1000
    useAnnouncementStore().visibleAnnouncements = [{ ...notice, ends_at: new Date(end).toISOString() }]
    const wrapper = mount(AnnouncementTicker)
    vi.setSystemTime(end)
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('open')).toBeUndefined()
  })

  it('keeps one short title still and removes it at expiry without a refresh', async () => {
    vi.useFakeTimers()
    useAnnouncementStore().visibleAnnouncements = [
      { ...notice, ends_at: new Date(Date.now() + 1000).toISOString() }
    ]
    const wrapper = mount(AnnouncementTicker, { global: { stubs: { Transition: true } } })
    expect(wrapper.findAll('button')).toHaveLength(1)
    expect(wrapper.find('.moving').exists()).toBe(false)
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.find('button').exists()).toBe(false)
  })
})
