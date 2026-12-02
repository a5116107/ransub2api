import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, RouterLinkStub, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'

import InteractiveTerminal from '../InteractiveTerminal.vue'
import ProviderMatrix from '../ProviderMatrix.vue'
import CapabilitiesSection from '../CapabilitiesSection.vue'
import { listPlatforms } from '@/constants/platformCatalog'
import en from '@/i18n/locales/en/landing'
import zh from '@/i18n/locales/zh/landing'

const wrappers: VueWrapper[] = []
const writeText = vi.fn<(value: string) => Promise<void>>()
const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')

function options(locale: 'en' | 'zh' = 'en') {
  return {
    plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })],
    stubs: { Icon: true, RouterLink: RouterLinkStub },
  }
}

function terminal(locale: 'en' | 'zh' = 'en', base = 'https://gateway.example/') {
  const wrapper = mount(InteractiveTerminal, { props: { apiBaseUrl: base }, global: options(locale) })
  wrappers.push(wrapper)
  return wrapper
}

function button(wrapper: VueWrapper, text: string) {
  const result = wrapper.findAll('button').find((item) => item.text().includes(text))
  if (!result) throw new Error(`Missing button: ${text}`)
  return result
}

beforeEach(() => {
  vi.useFakeTimers()
  writeText.mockReset().mockResolvedValue(undefined)
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
})

afterEach(() => {
  wrappers.splice(0).forEach((wrapper) => wrapper.unmount())
  vi.useRealTimers()
  vi.unstubAllGlobals()
  if (originalClipboard) Object.defineProperty(navigator, 'clipboard', originalClipboard)
  else Reflect.deleteProperty(navigator, 'clipboard')
})

describe('home experience uses examples, never production monitoring', () => {
  it.each(['en', 'zh'] as const)('labels simulated results and prices explicitly in %s', (locale) => {
    const messages = locale === 'en' ? en : zh
    const wrapper = terminal(locale)
    expect(wrapper.text()).toContain(messages.home.simulator.demoNotice)
    expect(wrapper.text()).not.toContain('LIVE TRACE')
    const capabilities = mount(CapabilitiesSection, { global: options(locale) })
    wrappers.push(capabilities)
    expect(capabilities.text()).toContain(messages.home.bento.demoNotice)
  })

  it('changes only the local example, with an accessible selected state and no requests', async () => {
    const fetch = vi.fn()
    vi.stubGlobal('fetch', fetch)
    const wrapper = terminal()
    expect(button(wrapper, 'Claude').attributes('aria-pressed')).toBe('true')
    await button(wrapper, 'Codex').trigger('click')
    expect(button(wrapper, 'Codex').attributes('aria-pressed')).toBe('true')
    expect(button(wrapper, 'Claude').attributes('aria-pressed')).toBe('false')
    expect(wrapper.text()).toContain('https://gateway.example/v1/responses')
    await vi.advanceTimersByTimeAsync(600)
    expect(button(wrapper, 'Simulate').exists()).toBe(true)
    expect(fetch).not.toHaveBeenCalled()
    wrapper.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('copies the configured base URL and expires feedback even after changing models', async () => {
    const wrapper = terminal()
    await button(wrapper, 'Copy Base URL').trigger('click')
    await flushPromises()
    expect(writeText).toHaveBeenCalledOnce()
    expect(writeText).toHaveBeenCalledWith('https://gateway.example')
    expect(button(wrapper, 'Copied').exists()).toBe(true)
    await button(wrapper, 'Codex').trigger('click')
    await vi.advanceTimersByTimeAsync(1600)
    expect(button(wrapper, 'Copy Base URL').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('Copied')
  })

  it('uses the current site as the base when no separate API URL is configured', async () => {
    const wrapper = terminal('en', '')
    await button(wrapper, 'Copy Base URL').trigger('click')
    expect(writeText).toHaveBeenCalledWith(window.location.origin)
  })

  it('does not leave stale feedback when copying a new URL', async () => {
    const wrapper = terminal()
    await button(wrapper, 'Copy Base URL').trigger('click')
    await flushPromises()
    await wrapper.setProps({ apiBaseUrl: 'https://other.example/' })
    expect(wrapper.text()).not.toContain('Copied')
    await button(wrapper, 'Copy Base URL').trigger('click')
    expect(writeText).toHaveBeenLastCalledWith('https://other.example')
  })

  it('does not create a feedback timer when a pending clipboard write finishes after unmount', async () => {
    let finish!: () => void
    writeText.mockImplementation(() => new Promise<void>((resolve) => { finish = resolve }))
    const wrapper = terminal()
    await button(wrapper, 'Copy Base URL').trigger('click')
    wrapper.unmount()
    finish()
    await flushPromises()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('ignores a late clipboard result for a URL that has changed', async () => {
    let finish!: () => void
    writeText.mockImplementation(() => new Promise<void>((resolve) => { finish = resolve }))
    const wrapper = terminal()
    await button(wrapper, 'Copy Base URL').trigger('click')
    await wrapper.setProps({ apiBaseUrl: 'https://other.example' })
    finish()
    await flushPromises()
    expect(wrapper.text()).not.toContain('Copied')
    expect(vi.getTimerCount()).toBe(0)
  })

  it('does not report copy success on clipboard failure', async () => {
    writeText.mockRejectedValue(new Error('clipboard denied'))
    const wrapper = terminal()
    await button(wrapper, 'Copy Base URL').trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('Copied')
    expect(vi.getTimerCount()).toBe(0)
  })

  it('shows each supported platform once and exposes selection without automatic scrolling', async () => {
    const wrapper = mount(ProviderMatrix, { global: options() })
    wrappers.push(wrapper)
    const platforms = listPlatforms()
    expect(wrapper.findAll('button')).toHaveLength(platforms.length)
    expect(wrapper.findAll('button').map((item) => item.attributes('aria-label'))).toEqual(platforms.map((platform) => platform.display_name))
    expect(wrapper.find('[class*="marquee"]').exists()).toBe(false)
    const target = platforms.find((platform) => platform.gateway === 'gemini')!
    const choice = button(wrapper, target.display_name)
    await choice.trigger('click')
    expect(choice.attributes('aria-pressed')).toBe('true')
    expect(wrapper.get('h3').text()).toBe(target.display_name)
    expect(wrapper.text()).toContain('/v1beta/models')
  })

  it('keeps illustrative billing changes local and announces the toggle state', async () => {
    const wrapper = mount(CapabilitiesSection, { global: options() })
    wrappers.push(wrapper)
    const toggle = button(wrapper, 'Off-Peak')
    expect(toggle.attributes('aria-pressed')).toBe('true')
    await toggle.trigger('click')
    expect(toggle.attributes('aria-pressed')).toBe('false')
    expect(wrapper.text()).toContain('$0.84')
    await button(wrapper, 'Simulate 429').trigger('click')
    expect(wrapper.text()).toContain('429 Bypass')
  })
})
