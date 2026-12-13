import { mount, flushPromises } from '@vue/test-utils'
import { reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import UpstreamCacheProbe from '../UpstreamCacheProbe.vue'
import UpstreamCacheProbeResult from '../UpstreamCacheProbeResult.vue'
import ScheduledTestsPanel from '../../account/ScheduledTestsPanel.vue'
import { readUpstreamCacheProbeRun } from '@/api/admin/upstreamCacheProbe'
import { upstreamCacheResult, upstreamCacheReuseResult, upstreamGeminiCacheResult, upstreamMessagesCacheResult } from '@/api/__tests__/upstreamCacheProbe.fixture'
import zh from '@/i18n/locales/zh/admin/groupCacheTest'
import en from '@/i18n/locales/en/admin/groupCacheTest'

const mocks = vi.hoisted(() => ({ list: vi.fn(), run: vi.fn(), save: vi.fn(), auth: { isAdmin: true, user: { id: 1 } } }))
vi.mock('@/api/admin/accounts', async original => ({ ...await original<typeof import('@/api/admin/accounts')>(), list: mocks.list }))
vi.mock('@/api/admin/upstreamCacheProbe', async original => ({ ...await original<typeof import('@/api/admin/upstreamCacheProbe')>(), runUpstreamCacheProbe: mocks.run }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => mocks.auth }))
vi.mock('file-saver', () => ({ saveAs: mocks.save }))
vi.mock('vue-i18n', async original => ({ ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string, params?: { tokens?: number }) => params?.tokens === undefined ? key : `${key} ${params.tokens}`, te: () => true }) }))
const wrappers: ReturnType<typeof mount>[] = []
const render = async () => { const wrapper = mount(UpstreamCacheProbe); wrappers.push(wrapper); await flushPromises(); return wrapper }
beforeEach(() => { mocks.list.mockReset().mockImplementation((_page, _size, query) => Promise.resolve({ items: query.platform === 'openai' ? [{ id: 7, name: 'Upstream fixture', platform: 'openai' }] : query.platform === 'anthropic' ? [{ id: 8, name: 'Claude fixture', platform: 'anthropic' }] : [{ id: 9, name: 'Gemini fixture', platform: 'gemini' }] })); mocks.run.mockReset().mockResolvedValue(undefined); mocks.save.mockReset(); mocks.auth = reactive({ isAdmin: true, user: { id: 1 } }) })
afterEach(() => { wrappers.splice(0).forEach(w => w.unmount()) })

describe('upstream cache probe panel', () => {
  it('saves explicit function cache scope, displays its limits and clears it when switching provider', async () => {
    const wrapper = mount(UpstreamCacheProbe, { global: { stubs: { ScheduledTestsPanel: true } } }); wrappers.push(wrapper); await flushPromises()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await wrapper.get('[data-testid="upstream-cache-capability"]').setValue('client_function')
    await wrapper.get('[data-testid="upstream-cache-schedule"]').trigger('click')
    expect(wrapper.findComponent(ScheduledTestsPanel).props('pelicanConfig')).toMatchObject({ cache_probe: { version: 3, capability: 'client_function' } })
    const run = upstreamCacheResult(); run.settings.version = 3; run.settings.capability = 'client_function'
    run.rounds.forEach(round => Object.assign(round.scope!, { version: 5, capability: 'client_function' }))
    mocks.run.mockImplementation(async (_id, _input, _signal, changed) => changed(run))
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(mocks.run).toHaveBeenCalledWith(7, expect.objectContaining({ version: 3, capability: 'client_function' }), expect.anything(), expect.anything())
    expect(wrapper.get('[data-testid="cache-probe-function-boundary"]').text()).toContain('functionBoundary')
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('8')
    expect(wrapper.find('[data-testid="upstream-cache-capability"]').exists()).toBe(false)
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(mocks.run.mock.calls.at(-1)![1]).not.toHaveProperty('capability')
    expect(mocks.run.mock.calls.at(-1)![1].version).toBe(2)
  })
  it('shows the actual native WS route without borrowing HTTP counters', () => {
    const run = upstreamCacheReuseResult()
    run.settings.version = 2
    for (const round of run.rounds) { round.scope!.protocol = 'responses_ws_v2'; round.cache!.scope = 'physical_websocket_turn_responses_terminal_usage' }
    const wrapper = mount(UpstreamCacheProbeResult, { props: { value: run } }); wrappers.push(wrapper)
    expect(wrapper.get('[data-testid="cache-probe-actual-transport"]').text()).toBe('modelTrace.schedule.cacheWSResult')
    expect(wrapper.find('[data-testid="upstream-cache-invalid"]').exists()).toBe(false)
  })
  it('carries an explicit Messages speed into manual and scheduled inputs and clears it on a provider change', async () => {
    const wrapper = mount(UpstreamCacheProbe, { global: { stubs: { ScheduledTestsPanel: true } } }); wrappers.push(wrapper); await flushPromises()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('8')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await wrapper.get('[data-testid="upstream-cache-speed"]').setValue('fast')
    await wrapper.get('[data-testid="upstream-cache-schedule"]').trigger('click')
    expect(wrapper.findComponent(ScheduledTestsPanel).props('pelicanConfig')).toMatchObject({ cache_probe: { speed: 'fast' } })
    const result = upstreamMessagesCacheResult()
    result.account_id = 8; result.settings.speed = 'fast'
    result.rounds.forEach(round => Object.assign(round.scope!, { version: 6, speed: 'fast' }))
    mocks.run.mockImplementation(async (_id, _input, _signal, changed) => changed(result))
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(mocks.run).toHaveBeenCalledWith(8, expect.objectContaining({ speed: 'fast' }), expect.anything(), expect.anything())
    expect(wrapper.get('[data-testid="upstream-cache-result-speed"]').text()).toContain('fast')
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    expect(wrapper.find('[data-testid="upstream-cache-speed"]').exists()).toBe(false)
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(mocks.run.mock.calls.at(-1)![1]).not.toHaveProperty('speed')
  })
  it('withdraws a current cache conclusion at expiry or on invalid refresh, preserving historical counters', async () => {
    const run = upstreamCacheReuseResult()
    run.rule_version = '2026-12-03T23:00:00Z'; run.valid_for_seconds = 60
    const validity = { version: 2, state: 'current', reason: 'observation_current', evaluated_at: run.finished_at!, valid_until: new Date(Date.parse(run.rounds[0]!.physical!.finished_at) + 60000).toISOString(), route: { status: 'matching', reason: 'route_matches' } }
    const wrapper = mount(UpstreamCacheProbeResult, { props: { value: run, validity, observedNow: Date.parse(validity.evaluated_at) } }); wrappers.push(wrapper)
    expect(wrapper.get('[data-testid="upstream-cache-current-observation"]').text()).toContain('observation_current')
    await wrapper.setProps({ observedNow: Date.parse(validity.valid_until) })
    expect(wrapper.get('[data-testid="upstream-cache-current-observation"]').text()).toContain('measurement_expired')
    expect(wrapper.get('[data-testid="upstream-cache-verdict"]').text()).toContain('hit_observed')
    expect(wrapper.get('[data-testid="upstream-cache-verdict"]').element.parentElement?.className).toContain('bg-gray-50')
    await wrapper.setProps({ validity: { ...validity, state: 'current', reason: 'measurement_running' } })
    expect(wrapper.get('[data-testid="upstream-cache-current-observation"]').text()).toContain('not_reviewed')
    await wrapper.setProps({ validity, observedNow: Date.parse(validity.evaluated_at) })
    expect(wrapper.get('[data-testid="upstream-cache-current-observation"]').text()).toContain('observation_current')
    await wrapper.setProps({ scopeStatus: 'different' })
    expect(wrapper.get('[data-testid="upstream-cache-current-observation"]').text()).toContain('not_reviewed')
    await wrapper.setProps({ scopeStatus: 'matching' })
    expect(wrapper.get('[data-testid="upstream-cache-current-observation"]').text()).toContain('observation_current')
    await wrapper.setProps({ validity: { ...validity, state: 'unknown', reason: 'measurement_running', valid_until: undefined } })
    expect(wrapper.get('[data-testid="upstream-cache-current-observation"]').text()).toContain('measurement_running')
  })
  it('withdraws the physical reuse conclusion when the SSE transport fails after progress', async () => {
    mocks.run.mockImplementation(async (_id, _input, _signal, changed) => { changed(upstreamCacheReuseResult()); throw new Error('fixture disconnect') })
    const wrapper = await render()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(wrapper.get('[data-testid="upstream-cache-verdict"]').text()).toContain('insufficient')
    expect(wrapper.find('[data-testid="upstream-cache-reuse"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="upstream-cache-invalid"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="upstream-cache-reuse-unknown"]').exists()).toBe(true)
  })
  it('distinguishes configured waiting from measured idle and leaves old records unknown', async () => {
    const wrapper = mount(UpstreamCacheProbeResult, { props: { value: upstreamCacheReuseResult() } }); wrappers.push(wrapper)
    expect(wrapper.get('[data-testid="upstream-cache-reuse"]').text()).toContain('upstream.reuse.observed')
    expect(wrapper.get('table').text()).toContain('3010 ms')
    expect(wrapper.get('table').text()).toContain('3000 ms')
    await wrapper.setProps({ value: upstreamCacheResult() })
    expect(wrapper.find('[data-testid="upstream-cache-reuse"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="upstream-cache-reuse-unknown"]').text()).toContain('upstream.reuse.unknown')
  })
  it('opens the existing scheduler using the selected upstream account and probe inputs, never a downstream key', async () => {
    const wrapper = mount(UpstreamCacheProbe, { global: { stubs: { ScheduledTestsPanel: true } } }); wrappers.push(wrapper); await flushPromises()
    expect(wrapper.get('[data-testid="upstream-cache-schedule"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('9')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('gemini-public-model')
    await wrapper.get('[data-testid="upstream-cache-schedule"]').trigger('click')
    const panel = wrapper.findComponent(ScheduledTestsPanel)
    expect(panel.props()).toMatchObject({ accountId: 9, accountPlatform: 'gemini', accountType: 'apikey', defaultModel: 'gemini-public-model', pelicanConfig: { question_kind: 'upstream_cache', parallel_count: 1, cache_probe: { model: 'gemini-public-model' } } })
    expect(mocks.run).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('8')
    expect(wrapper.findComponent(ScheduledTestsPanel).props('accountId')).toBe(8)
    expect(wrapper.findComponent(ScheduledTestsPanel).props('accountPlatform')).toBe('anthropic')
    await wrapper.get('[data-testid="upstream-cache-schedule"]').trigger('click')
    expect(wrapper.findComponent(ScheduledTestsPanel).exists()).toBe(false)
  })
  it('loads native Gemini and shows the actual budget with no false priority service tier', async () => {
    const wrapper = await render()
    expect(mocks.list).toHaveBeenCalledWith(1, 100, expect.objectContaining({ platform: 'gemini', type: 'apikey' }), expect.anything())
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    const selects = [wrapper.get('[data-testid="upstream-cache-account"]'), wrapper.get('[data-testid="upstream-cache-effort"]'), wrapper.get('[data-testid="upstream-cache-tier"]')]
    await selects[2]!.setValue('priority')
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('9')
    expect(selects[2]!.element.value).toBe('')
    expect(selects[2]!.findAll('option')).toHaveLength(1)
    expect(selects[1]!.text()).not.toContain('xhigh')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    mocks.run.mockImplementation(async (_id, _input, _signal, changed) => changed({ ...upstreamGeminiCacheResult(), account_id: 9 }))
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(mocks.run).toHaveBeenCalledWith(9, expect.objectContaining({ service_tier: '' }), expect.anything(), expect.anything())
    expect(wrapper.get('[data-testid="upstream-cache-result"]').text()).toContain('1024')
    expect(wrapper.get('[data-testid="upstream-cache-verdict"]').text()).toContain('hit_observed')
  })
  it('loads both native providers and resets incompatible tier and effort choices when switching', async () => {
    const wrapper = await render()
    expect(mocks.list).toHaveBeenCalledWith(1, 100, expect.objectContaining({ platform: 'anthropic', type: 'apikey' }), expect.anything())
    const select = wrapper.get('[data-testid="upstream-cache-account"]')
    expect(select.text()).toContain('Claude')
    await select.setValue('7')
    const selects = [wrapper.get('[data-testid="upstream-cache-account"]'), wrapper.get('[data-testid="upstream-cache-effort"]'), wrapper.get('[data-testid="upstream-cache-tier"]')]
    await selects[1]!.setValue('minimal'); await selects[2]!.setValue('priority')
    await select.setValue('8')
    expect(selects[1]!.element.value).toBe(''); expect(selects[2]!.element.value).toBe('')
    expect(selects[2]!.text()).toContain('standard_only'); expect(selects[2]!.text()).not.toContain('priority')
    expect(selects[1]!.text()).not.toContain('minimal')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await selects[2]!.setValue('standard_only'); await selects[1]!.setValue('high')
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(mocks.run).toHaveBeenCalledWith(8, expect.objectContaining({ reasoning_effort: 'high', service_tier: 'standard_only' }), expect.anything(), expect.anything())
  })
  it('requires an explicit upstream target and valid intervals, without fetching a downstream key', async () => {
    const wrapper = await render()
    expect(mocks.list).toHaveBeenCalledWith(1, 100, expect.objectContaining({ platform: 'openai', type: 'apikey' }), expect.anything())
    expect(wrapper.get('[data-testid="upstream-cache-start"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await wrapper.get('[data-testid="upstream-cache-intervals"]').setValue('1, 3')
    expect(wrapper.get('[data-testid="upstream-cache-start"]').attributes('disabled')).toBeUndefined()
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(mocks.run).toHaveBeenCalledWith(7, expect.objectContaining({ model: 'public-model', intervals_ms: [1000, 3000] }), expect.any(AbortSignal), expect.any(Function))
    await wrapper.get('[data-testid="upstream-cache-intervals"]').setValue('1,')
    expect(wrapper.get('[data-testid="upstream-cache-start"]').attributes('disabled')).toBeDefined()
  })
  it('shows account loading failures and recovers without keeping a stale selection', async () => {
    mocks.list.mockRejectedValueOnce(new Error('fixture'))
    const wrapper = await render()
    expect(wrapper.get('[role="alert"]').text()).toContain('upstream.loadError')
    await wrapper.findAll('button').find(b => b.text().endsWith('reload'))!.trigger('click'); await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
  })
  it('cancels the active call when unmounted', async () => {
    let signal: AbortSignal | undefined
    mocks.run.mockImplementation((_id, _input, current) => { signal = current; return new Promise(() => {}) })
    const wrapper = await render()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await wrapper.get('form').trigger('submit'); await flushPromises()
    wrapper.unmount()
    expect(signal?.aborted).toBe(true)
  })
  it('has equal Chinese and English conclusion labels', () => {
    expect(Object.keys(zh.groupCacheTest.upstream.verdict)).toEqual(Object.keys(en.groupCacheTest.upstream.verdict))
    expect(zh.groupCacheTest.upstream.boundary).toContain('不授予')
    expect(en.groupCacheTest.upstream.boundary).toContain('do not grant')
    expect(readUpstreamCacheProbeRun).toBeTypeOf('function')
  })
  it.each(['disconnect', 'cancel'])('withdraws optimistic results after %s and ignores late progress', async scenario => {
    let reject: (error: Error) => void = () => {}, progress: (run: ReturnType<typeof upstreamCacheResult>) => void = () => {}
    let signal: AbortSignal | undefined
    mocks.run.mockImplementation((_id, _input, current, changed) => {
      signal = current; progress = changed
      changed(upstreamCacheResult())
      return new Promise((_resolve, fail) => { reject = fail })
    })
    const wrapper = await render()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await wrapper.get('form').trigger('submit'); await flushPromises()
    expect(wrapper.get('[data-testid="upstream-cache-verdict"]').text()).toContain('hit_observed')
    if (scenario === 'cancel') {
      await wrapper.findAll('button').find(b => b.text().endsWith('.stop'))!.trigger('click')
      expect(signal?.aborted).toBe(true)
    }
    reject(new Error('fixture network ended')); await flushPromises()
    if (scenario === 'cancel') { progress(upstreamCacheResult()); await flushPromises() }
    expect(wrapper.get('[data-testid="upstream-cache-verdict"]').text()).toContain('insufficient')
    expect(wrapper.get('[role="alert"]').text()).toContain(scenario === 'cancel' ? 'stopped' : 'runError')
    expect(wrapper.get('[data-testid="upstream-cache-start"]').attributes('disabled')).toBeUndefined()
    await wrapper.findAll('button').find(b => b.text().endsWith('.export'))!.trigger('click')
    const blob = mocks.save.mock.calls[0]![0] as Blob
    const raw = await new Promise<string>((resolve, reject) => { const reader = new FileReader(); reader.onload = () => resolve(String(reader.result)); reader.onerror = reject; reader.readAsText(blob) })
    expect(readUpstreamCacheProbeRun(JSON.parse(raw)).verdict).toBe('insufficient')
  })
  it('clears private upstream results and cancels requests when the administrator changes', async () => {
    let signal: AbortSignal | undefined, progress: (run: ReturnType<typeof upstreamCacheResult>) => void = () => {}
    mocks.run.mockImplementation((_id, _input, current, changed) => { signal = current; progress = changed; changed(upstreamCacheResult()); return new Promise(() => {}) })
    const wrapper = await render()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await wrapper.get('form').trigger('submit'); await flushPromises()
    mocks.auth.user.id = 2; await flushPromises()
    expect(signal?.aborted).toBe(true)
    progress(upstreamCacheResult()); await flushPromises()
    expect(wrapper.find('[data-testid="upstream-cache-result"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="upstream-cache-account"]').element).toHaveProperty('selectedIndex', 0)
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    expect(wrapper.get('[data-testid="upstream-cache-start"]').attributes('disabled')).toBeUndefined()
  })
  it.each(['changed', 'unconfirmed'])('preserves a withdrawn %s result across disconnect and late progress', async continuity => {
    let reject: (error: Error) => void = () => {}, progress: (run: ReturnType<typeof upstreamCacheResult>) => void = () => {}
    const run = upstreamCacheResult()
    Object.assign(run, { status: 'stopped', verdict: 'insufficient', reason: continuity === 'changed' ? 'route_changed' : 'account_unavailable', route_continuity: continuity, request_hit_rate: null, token_hit_rate: null })
    mocks.run.mockImplementation((_id, _input, _signal, changed) => {
      progress = changed; changed(run)
      return new Promise((_resolve, fail) => { reject = fail })
    })
    const wrapper = await render()
    await wrapper.get('[data-testid="upstream-cache-account"]').setValue('7')
    await wrapper.get('[data-testid="upstream-cache-model"]').setValue('public-model')
    await wrapper.get('form').trigger('submit'); await flushPromises()
    reject(new Error('fixture disconnected')); await flushPromises()
    progress(upstreamCacheResult()); await flushPromises()
    expect(wrapper.get('[data-testid="upstream-cache-verdict"]').text()).toContain('insufficient')
    expect(wrapper.get('[data-testid="upstream-cache-result"]').text()).toContain('upstream.route.' + continuity)
    await wrapper.findAll('button').find(b => b.text().endsWith('.export'))!.trigger('click')
    const blob = mocks.save.mock.calls[0]![0] as Blob
    const raw = await new Promise<string>((resolve, reject) => { const reader = new FileReader(); reader.onload = () => resolve(String(reader.result)); reader.onerror = reject; reader.readAsText(blob) })
    expect(readUpstreamCacheProbeRun(JSON.parse(raw)).reason).toBe(run.reason)
  })
})
