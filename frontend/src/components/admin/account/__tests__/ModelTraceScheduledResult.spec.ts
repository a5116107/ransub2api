import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import ModelTraceScheduledResult from '../ModelTraceScheduledResult.vue'
import { modelTraceScheduledFixture } from '@/api/__tests__/modelTrace.fixture'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'

describe('scheduled fingerprint conclusions', () => {
  it.each(['zh', 'en'])('shows a plain result and independent identity boundary in %s', locale => {
    const { run, validity, at } = modelTraceScheduledFixture()
    const wrapper = mount(ModelTraceScheduledResult, { props: { result: run, validity, observedNow: Date.parse(at), scopeStatus: 'matching' }, global: { plugins: [createI18n({ legacy: false, locale, messages: { zh, en } })] } })
    expect(wrapper.get('[data-testid="modeltrace-current-verdict"]').text()).toBe(locale === 'zh' ? '行为指纹一致' : 'Behavior fingerprint consistent')
    expect(wrapper.get('[data-testid="modeltrace-non-identity"]').text()).toContain(locale === 'zh' ? '不是模型身份认证' : 'not model identity certification')
    wrapper.unmount()
  })
  it.each(['scope', 'expired', 'invalid', 'no-clock', 'refresh-fault'])('keeps %s neutral, with no stale green conclusion', async scenario => {
    const { run, validity, at } = modelTraceScheduledFixture()
    const wrapper = mount(ModelTraceScheduledResult, { props: { result: run, validity: scenario === 'refresh-fault' ? undefined : validity,
      scopeStatus: scenario === 'scope' ? 'different' : 'matching', observedNow: scenario === 'no-clock' ? undefined : Date.parse(scenario === 'expired' ? validity.valid_until! : at), canRefresh: true },
      global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh } })] } })
    if (scenario === 'invalid') await wrapper.setProps({ validity: { ...validity, version: 9 } })
    expect(wrapper.get('[data-testid="modeltrace-current-verdict"]').text()).toBe('待核／证据未齐')
    await wrapper.get('[data-testid="modeltrace-review"]').trigger('click')
    expect(wrapper.emitted('refresh')).toHaveLength(1)
    wrapper.unmount()
  })
})
