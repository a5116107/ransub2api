import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it, vi } from 'vitest'
import ToolCallProbeCard from '../ToolCallProbeCard.vue'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'
import type { ScheduledTestResult, ToolCallProbeResult } from '@/types'

const result: ToolCallProbeResult = {
  version: 1, status: 'pass', reason: 'completed', protocol: 'responses_http', model: 'mapped-model',
  token_budget: 1024, observed_tokens: 24, arguments_verified: true, result_verified: true,
  rounds: Array.from({ length: 2 }, () => ({ http_status: 200, latency_ms: 35, input_tokens: 10, output_tokens: 2, cached_tokens: null }))
}
function card(value?: ToolCallProbeResult, locale = 'zh', validity?: ScheduledTestResult['tool_call_validity']) {
  return mount(ToolCallProbeCard, { props: { result: value, model: 'public-model', validity }, global: { plugins: [createI18n({ legacy: false, locale, messages: { zh, en } })] } })
}
describe('independent tool-call conclusions', () => {
  const scoped = { ...result, scope: { version: 1, template: 'add_numbers_v1', model: 'mapped-model', protocol: 'responses_http', reasoning_effort: 'low', stream: true, max_output_tokens: 512 } }
  const timedSample = { ...scoped, rule_version: '2026-11-28T01:00:00Z', valid_for_seconds: 60 }
  const timedValidity = () => ({ version: 1, status: 'matching' as const, reason: 'historical_only', evaluated_at: '2026-11-29T01:00:00Z', readStarted: performance.now(),
    freshness: { status: 'within_window' as const, valid_for_seconds: 60, observed_at: '2026-11-29T01:00:00Z', expires_at: '2026-11-29T01:01:00Z' } })
  it('keeps the default historical without implying a freshness policy', () => {
    const w = card(scoped)
    expect(w.get('[data-testid="tool-freshness"]').text()).toContain('仅历史')
    w.unmount()
  })
  it.each(['zh', 'en'])('expires a frozen sample without changing its historical verdict in %s', async locale => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    let clock = 0
    const spy = vi.spyOn(performance, 'now').mockImplementation(() => clock)
    let w: ReturnType<typeof card> | undefined
    try {
      w = card(timedSample, locale, timedValidity())
      expect(w.get('[data-testid="tool-freshness"]').text()).toContain(locale === 'zh' ? '样本在时限内' : 'Sample within window')
      clock = 60_000
      await vi.advanceTimersByTimeAsync(1000)
      expect(w.get('[data-testid="tool-freshness"]').text()).toContain(locale === 'zh' ? '样本已过期' : 'Sample expired')
      await w.setProps({ model: 'another display label' })
      expect(w.get('[data-testid="tool-freshness"]').text()).toContain(locale === 'zh' ? '样本已过期' : 'Sample expired')
      expect(w.get('[data-testid="tool-verdict"]').text()).toBe(locale === 'zh' ? '通过' : 'Passed')
    } finally { w?.unmount(); spy.mockRestore(); vi.useRealTimers() }
  })
  it.each(['missing-clock', 'old-server', 'expiry', 'future', 'mismatch', 'unknown-version', 'route-change', 'paused'])('keeps invalid or unconfirmed freshness neutral: %s', mode => {
    const value = timedValidity()
    if (mode === 'missing-clock') delete (value as Partial<typeof value>).readStarted
    if (mode === 'old-server') delete (value as Partial<typeof value>).freshness
    if (mode === 'expiry') value.freshness.expires_at = '2026-11-29T01:02:00Z'
    if (mode === 'future') value.freshness.observed_at = '2026-11-29T01:00:01Z'
    if (mode === 'mismatch') value.freshness.valid_for_seconds = 120
    if (mode === 'unknown-version') value.version = 2
    if (mode === 'route-change') Object.assign(value, { status: 'changed', reason: 'route_changed' })
    if (mode === 'paused') Object.assign(value, { status: 'unknown', reason: 'rule_paused' })
    const w = card(timedSample, 'zh', value)
    expect(w.get('[data-testid="tool-freshness"]').text()).toContain('时效未确认')
    w.unmount()
  })
  it.each(['zh', 'en'])('separates historical success from read-time route changes in %s', async locale => {
    const wrapper = card(scoped, locale, { version: 1, status: 'matching', reason: 'historical_only', evaluated_at: '2026-11-29T01:00:00Z' })
    expect(wrapper.get('[data-testid="tool-route"]').text()).toContain(locale === 'zh' ? '仅为历史结果' : 'Historical result only')
    await wrapper.setProps({ validity: { version: 1, status: 'changed', reason: 'route_changed', evaluated_at: '2026-11-29T01:01:00Z' } })
    expect(wrapper.get('[data-testid="tool-route"]').text()).toContain(locale === 'zh' ? '旧检测结果不适用' : 'old result does not apply')
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe(locale === 'zh' ? '通过' : 'Passed')
    wrapper.unmount()
  })
  it.each([
    { version: 2, status: 'matching', reason: 'historical_only', evaluated_at: '2026-11-29T01:00:00Z' },
    { version: 1, status: 'changed', reason: 'historical_only', evaluated_at: '2026-11-29T01:00:00Z' },
    { version: 1, status: 'matching', reason: '<script>private</script>', evaluated_at: '2026-11-29T01:00:00Z' }
  ])('keeps unsupported or contradictory read evidence neutral', value => {
    const wrapper = card(scoped, 'zh', value as ScheduledTestResult['tool_call_validity'])
    expect(wrapper.get('[data-testid="tool-route"]').text()).toContain('未完整确认')
    expect(wrapper.text()).not.toContain('private')
    wrapper.unmount()
  })
  it('never infers a route from an old result without physical scope', () => {
    const wrapper = card(result, 'zh', { version: 1, status: 'matching', reason: 'historical_only', evaluated_at: '2026-11-29T01:00:00Z' })
    expect(wrapper.get('[data-testid="tool-route"]').text()).toContain('未完整确认')
    wrapper.unmount()
  })
  it.each(['zh', 'en'])('shows both stages, model mapping and actual usage in %s', locale => {
    const wrapper = card(result, locale)
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe(locale === 'zh' ? '通过' : 'Passed')
    expect(wrapper.text()).toContain('public-model → mapped-model')
    expect(wrapper.text()).toContain('1024')
    expect(wrapper.text()).toContain('24')
    expect(wrapper.text()).toContain('—')
    expect(wrapper.text()).not.toContain('admin.accounts.')
    wrapper.unmount()
  })
  it('keeps missing evidence neutral instead of showing a passing text result', () => {
    const wrapper = card()
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe('证据不足')
    expect(wrapper.text()).not.toContain('已验证')
    wrapper.unmount()
  })
  it('shows a budget deferral, not an upstream failure or a completed second turn', () => {
    const wrapper = card({ ...result, status: 'deferred', reason: 'token_budget_reached', result_verified: false })
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe('检测延期')
    expect(wrapper.get('[data-testid="tool-reason"]').text()).toContain('第二轮未发送')
    expect(wrapper.text()).toContain('未确认')
    wrapper.unmount()
  })
  it('does not display untrusted raw reason text or markup', () => {
    const wrapper = card({ ...result, status: 'inconclusive', reason: '<script>secret</script>' })
    expect(wrapper.text()).not.toContain('secret')
    expect(wrapper.find('script').exists()).toBe(false)
    wrapper.unmount()
  })
  it.each([
    { ...result, version: 2 },
    { ...result, arguments_verified: false },
    { ...result, result_verified: false },
    { ...result, rounds: result.rounds.slice(0, 1) },
    { ...result, observed_tokens: 0 },
    { ...result, protocol: 'unknown' },
    { ...result, rounds: [null, null] } as unknown as ToolCallProbeResult,
    { ...result, arguments_verified: 'true' } as unknown as ToolCallProbeResult,
    { ...result, token_budget: 1000001 }
  ])('keeps contradictory or unsupported evidence neutral', value => {
    const wrapper = card(value)
    expect(wrapper.get('[data-testid="tool-verdict"]').text()).toBe('证据不足')
    expect(wrapper.get('[data-testid="tool-reason"]').text()).not.toContain('两轮完整结束')
    wrapper.unmount()
  })
  it('explains shared monitoring deferral without publishing raw internal errors', () => {
    const wrapper = card({ ...result, status: 'deferred', reason: 'monitoring_budget_deferred', result_verified: false })
    expect(wrapper.get('[data-testid="tool-reason"]').text()).toContain('不计为上游故障')
    wrapper.unmount()
  })
  it('shows missing usage as unknown while retaining actual zero reports', () => {
    for (const input of [null, 0]) {
      const wrapper = card({ ...result, status: 'deferred', reason: 'usage_unavailable', observed_tokens: 0,
        rounds: [{ http_status: 200, latency_ms: 5, input_tokens: input, output_tokens: null, cached_tokens: null }] })
      expect(wrapper.get('[data-testid="tool-usage"]').text()).toContain(input === null ? '已观察 —' : '已观察 0')
      wrapper.unmount()
    }
  })
})
