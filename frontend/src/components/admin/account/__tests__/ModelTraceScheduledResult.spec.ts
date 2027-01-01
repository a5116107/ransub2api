import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import ModelTraceScheduledResult from '../ModelTraceScheduledResult.vue'
import { modelTraceScheduledFixture } from '@/api/__tests__/modelTrace.fixture'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'

describe('scheduled fingerprint conclusions', () => {
  it.each(['zh', 'en'])('shows a plain result and independent identity boundary in %s', async locale => {
    const { run, validity, at } = modelTraceScheduledFixture()
    const wrapper = mount(ModelTraceScheduledResult, { props: { result: run, validity, observedNow: Date.parse(at), scopeStatus: 'matching' }, global: { plugins: [createI18n({ legacy: false, locale, messages: { zh, en } })] } })
    expect(wrapper.get('[data-testid="modeltrace-current-verdict"]').text()).toBe(locale === 'zh' ? '行为指纹一致' : 'Behavior fingerprint consistent')
    expect(wrapper.get('[data-testid="modeltrace-non-identity"]').text()).toContain(locale === 'zh' ? '不是模型身份认证' : 'not model identity certification')
    const history = '[data-testid="modeltrace-historical-reason"]'
    const expiry = locale === 'zh' ? '有效至：' : 'Valid until:'
    const original = wrapper.get(history).text()
    expect(wrapper.text()).toContain(expiry)
    for (const scopeStatus of ['different', 'unknown']) {
      await wrapper.setProps({ scopeStatus })
      expect(wrapper.get('[data-testid="modeltrace-current-verdict"]').text()).toBe(locale === 'zh' ? '待核／证据未齐' : 'Unconfirmed / evidence missing')
      expect(wrapper.text()).not.toContain(original)
      expect(wrapper.text()).not.toContain(expiry)
      expect(wrapper.text()).toContain(locale === 'zh' ? '实际观测：' : 'Observed:')
      await wrapper.setProps({ scopeStatus: 'matching' })
      expect(wrapper.get(history).text()).toBe(original)
      expect(wrapper.text()).toContain(expiry)
    }
    await wrapper.setProps({ scopeStatus: undefined })
    expect(wrapper.get(history).text()).toBe(original)
    wrapper.unmount()
  })
  it.each(['zh', 'en'])('counts only samples attempted in the selected scope in %s', async locale => {
    const { run } = modelTraceScheduledFixture()
    const wrapper = mount(ModelTraceScheduledResult, { global: { plugins: [createI18n({ legacy: false, locale, messages: { zh, en } })] } })
    expect(wrapper.text()).not.toContain('/ 3')
    await wrapper.setProps({ result: { ...run, samples: [] } })
    expect(wrapper.text()).not.toContain('/ 3')
    await wrapper.setProps({ result: { ...run, samples: run.samples.map(s => ({ ...s, accepted: false })) } })
    expect(wrapper.text()).toContain('0 / 3')
    await wrapper.setProps({ result: run, scopeStatus: 'matching' })
    expect(wrapper.text()).toContain('3 / 3')
    for (const scopeStatus of ['different', 'unknown']) {
      await wrapper.setProps({ scopeStatus })
      expect(wrapper.text()).not.toContain('/ 3')
    }
    wrapper.unmount()
  })
  it('keeps a real mismatch and its lifetime without calling the comparison a pass', () => {
    const { run, validity, at } = modelTraceScheduledFixture()
    run.assessment!.candidate_alignment = 'different'
    run.analysis!.prediction = 'gpt-6-sol'
    const wrapper = mount(ModelTraceScheduledResult, { props: { result: run, validity: { ...validity, state: 'different', reason: 'fingerprint_different' }, observedNow: Date.parse(at) },
      global: { plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })] } })
    expect(wrapper.get('[data-testid="modeltrace-current-reason"]').text()).toContain('differs')
    expect(wrapper.text()).toContain('Valid until:')
    expect(wrapper.text()).not.toContain('This round passed')
    wrapper.unmount()
  })
  it('retains a past diagnostic in history, but not against an unrelated selection', async () => {
    const { run } = modelTraceScheduledFixture()
    run.assessment!.reason = 'algorithm_unreviewed'
    const wrapper = mount(ModelTraceScheduledResult, { props: { result: run }, global: { plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })] } })
    expect(wrapper.text()).toContain('This historical algorithm')
    await wrapper.setProps({ scopeStatus: 'different' })
    expect(wrapper.text()).not.toContain('This historical algorithm')
    wrapper.unmount()
  })
  it.each(['scope', 'expired', 'invalid', 'no-clock', 'bad-clock', 'refresh-fault'])('keeps %s neutral, with no stale green conclusion', async scenario => {
    const { run, validity, at } = modelTraceScheduledFixture()
    const wrapper = mount(ModelTraceScheduledResult, { props: { result: run, validity: scenario === 'refresh-fault' ? undefined : validity,
      scopeStatus: scenario === 'scope' ? 'different' : 'matching', observedNow: scenario === 'no-clock' ? undefined : Date.parse(scenario === 'expired' ? validity.valid_until! : at), canRefresh: true },
      global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh } })] } })
    if (scenario === 'bad-clock') await wrapper.setProps({ observedNow: NaN })
    if (scenario === 'invalid') await wrapper.setProps({ validity: { ...validity, version: 9 } })
    expect(wrapper.get('[data-testid="modeltrace-current-verdict"]').text()).toBe('待核／证据未齐')
    expect(wrapper.find('[data-testid="modeltrace-historical-reason"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('有效至：')
    await wrapper.get('[data-testid="modeltrace-review"]').trigger('click')
    expect(wrapper.emitted('refresh')).toHaveLength(1)
    wrapper.unmount()
  })
})
