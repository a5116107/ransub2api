import { createPinia, setActivePinia } from 'pinia'
import { beforeEach as setupPiniaBeforeEach } from 'vitest'
setupPiniaBeforeEach(() => setActivePinia(createPinia()))
import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import PelicanTestFields from '../PelicanTestFields.vue'
import { CANDY_PROMPT } from '@/utils/intelligenceTest'
vi.mock('vue-i18n', async () => ({ ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'), useI18n: () => ({ t: (key: string) => key }) }))
const SelectStub = { name: 'Select', props: ['modelValue', 'options'], emits: ['update:modelValue'], template: '<div class="select-stub" />' }
const config = { question_kind: 'pelican' as const, prompt: 'draw a pelican', reasoning_effort: 'high', parallel_count: 4 }
function render(modelValue: Record<string, unknown> = config) {
  return mount(PelicanTestFields, { props: { modelValue: modelValue as any }, global: { stubs: { Select: SelectStub, TextArea: true, Input: true } } })
}
describe('PelicanTestFields question kinds', () => {
  it.each([undefined, 0, 2, 3] as const)('preserves cache plan version %s when editing old settings', async version => {
    const cache_probe = { model: 'fixture-model', version, ...(version === 3 ? { capability: 'client_function' } : {}), intervals_ms: [1000, 3000], prefix_blocks: 48, timeout_seconds: 60, reasoning_effort: '', service_tier: '' }
    const wrapper = render({ question_kind: 'upstream_cache', prompt: '', reasoning_effort: '', parallel_count: 1, cache_probe })
    const fields = wrapper.findComponent({ name: 'UpstreamCacheProbeFields' })
    expect(fields.props('modelValue').version).toBe(version)
    fields.vm.$emit('update:modelValue', { ...fields.props('modelValue'), prefix_blocks: 64 })
    expect((wrapper.emitted('update:modelValue')!.at(-1)![0] as any).cache_probe.version).toBe(version)
    wrapper.unmount()
  })
  it.each([1, 2] as const)('preserves v%s when editing the fingerprint lifetime', async version => {
    const wrapper = render({ question_kind: 'modeltrace', prompt: '', reasoning_effort: 'low', parallel_count: 1,
      modeltrace: { version, evidence_valid_for_seconds: 3600 }, modeltrace_result: { status: 'complete' } })
    wrapper.getComponent('[data-testid="modeltrace-evidence-lifetime"]').vm.$emit('update:modelValue', '120')
    const updated = wrapper.emitted('update:modelValue')!.at(-1)![0] as any
    expect(updated.modeltrace).toEqual({ version, evidence_valid_for_seconds: 120 })
    expect(updated).not.toHaveProperty('modeltrace_result')
    expect(wrapper.get('[data-testid="modeltrace-transport-hint"]').text()).toBe('modelTrace.schedule.transportHint')
    wrapper.unmount()
  })
  it('edits an explicit native Messages speed without retaining it on unrelated question kinds', async () => {
    const wrapper = render()
    await wrapper.setProps({ accountPlatform: 'anthropic' })
    const speed = wrapper.getComponent('[data-testid="messages-probe-speed"]')
    speed.vm.$emit('update:modelValue', 'fast')
    const selected = wrapper.emitted('update:modelValue')!.at(-1)![0] as any
    expect(selected.messages_speed).toBe('fast')
    expect(selected.reasoning_effort).toBe('high')
    await wrapper.setProps({ modelValue: selected })
    speed.vm.$emit('update:modelValue', '')
    expect(wrapper.emitted('update:modelValue')!.at(-1)![0]).not.toHaveProperty('messages_speed')
    wrapper.findAllComponents(SelectStub)[0]!.vm.$emit('update:modelValue', 'tool_call')
    expect(wrapper.emitted('update:modelValue')!.at(-1)![0]).not.toHaveProperty('messages_speed')
    wrapper.unmount()
  })
  it('keeps an explicit cache evidence lifetime separate from the physical probe settings and clears old results on edit', async () => {
    const wrapper = render({ question_kind: 'upstream_cache', prompt: '', parallel_count: 1, reasoning_effort: '', cache_probe_evidence_valid_for_seconds: 120,
      cache_probe: { model: 'fixture-model', intervals_ms: [1000, 3000], prefix_blocks: 48, timeout_seconds: 60, reasoning_effort: '', service_tier: '' }, cache_probe_result: { status: 'completed' } })
    const lifetime = wrapper.getComponent('[data-testid="cache-evidence-lifetime"]')
    expect(lifetime.props('modelValue')).toBe('120')
    lifetime.vm.$emit('update:modelValue', '3600')
    const updated = wrapper.emitted('update:modelValue')!.at(-1)![0] as any
    expect(updated.cache_probe_evidence_valid_for_seconds).toBe(3600)
    expect(updated.cache_probe.intervals_ms).toEqual([1000, 3000])
    expect(updated).not.toHaveProperty('cache_probe_result')
    await wrapper.setProps({ modelValue: updated })
    wrapper.findAllComponents(SelectStub)[0]!.vm.$emit('update:modelValue', 'candy')
    expect(wrapper.emitted('update:modelValue')!.at(-1)![0]).not.toHaveProperty('cache_probe_evidence_valid_for_seconds')
    wrapper.unmount()
  })
  it('offers v6 only to supported account schedules and removes old actions and evidence', async () => {
    const wrapper = render({ ...config, quality: { action: 'disable_scheduling' }, availability: { valid_for_seconds: 120 }, cache_probe_result: { status: 'completed' } })
    const question = wrapper.findAllComponents(SelectStub)[0]!
    expect(question.props('options').map((o: { value: string }) => o.value)).not.toContain('modeltrace')
    await wrapper.setProps({ allowModelTrace: true })
    question.vm.$emit('update:modelValue', 'modeltrace')
    const next = wrapper.emitted('update:modelValue')!.at(-1)![0] as any
    expect(next).toEqual({ question_kind: 'modeltrace', prompt: '', reasoning_effort: 'low', parallel_count: 1, test_channel: 'account', modeltrace: { version: 2, evidence_valid_for_seconds: 3600 } })
    await wrapper.setProps({ modelValue: { ...next, modeltrace_result: { status: 'complete' } } })
    expect(wrapper.findComponent({ name: 'AvailabilityFields' }).exists()).toBe(false)
    expect(wrapper.find('[data-testid="modeltrace-evidence-lifetime"]').exists()).toBe(true)
    question.vm.$emit('update:modelValue', 'candy')
    const ordinary = wrapper.emitted('update:modelValue')!.at(-1)![0] as any
    expect(ordinary).not.toHaveProperty('modeltrace')
    expect(ordinary).not.toHaveProperty('modeltrace_result')
    wrapper.unmount()
  })
  it('only offers account cache observations when enabled, and clears inherited action and result settings', async () => {
    const wrapper = render({ ...config, quality: { action: 'disable_scheduling' }, availability: { valid_for_seconds: 120 }, tool_call_token_budget: 100, actual_prompt: 'old generated content' })
    await wrapper.setProps({ allowCacheProbe: true, modelId: 'public-model', accountPlatform: 'gemini' } as any)
    const question = wrapper.findAllComponents(SelectStub)[0]
    expect(question.props('options').map((o: { value: string }) => o.value)).toContain('upstream_cache')
    question.vm.$emit('update:modelValue', 'upstream_cache')
    const next = wrapper.emitted('update:modelValue')?.at(-1)?.[0] as any
    expect(next).toMatchObject({ question_kind: 'upstream_cache', prompt: '', parallel_count: 1, cache_probe: { model: 'public-model', intervals_ms: [1000, 3000] } })
    expect(next.quality).toBeUndefined(); expect(next.availability).toBeUndefined(); expect(next.tool_call_token_budget).toBeUndefined(); expect(next.actual_prompt).toBeUndefined()
    await wrapper.setProps({ modelValue: { ...next, cache_probe_result: { verdict: 'hit_observed' } } })
    expect(wrapper.find('text-area-stub').exists()).toBe(false)
    expect(wrapper.find('[data-testid="upstream-cache-intervals"]').exists()).toBe(true)
    question.vm.$emit('update:modelValue', 'pelican')
    const ordinary = wrapper.emitted('update:modelValue')?.at(-1)?.[0] as any
    expect(ordinary).not.toHaveProperty('cache_probe'); expect(ordinary).not.toHaveProperty('cache_probe_result')
    wrapper.unmount()
  })
  it('offers an optional lifetime without an implicit default and removes it with the tool kind', async () => {
    const tool = { ...config, question_kind: 'tool_call', parallel_count: 1 }
    const wrapper = render(tool)
    const input = wrapper.find('[data-testid="tool-evidence-lifetime"]')
    expect(input).toBeDefined()
    const field = wrapper.findAllComponents({ name: 'Input' }).find(i => i.attributes('data-testid') === 'tool-evidence-lifetime')!
    expect(field.props('modelValue')).toBe('0')
    field.vm.$emit('update:modelValue', '120')
    expect(wrapper.emitted('update:modelValue')?.[0]?.[0]).toMatchObject({ tool_call_evidence_valid_for_seconds: 120 })
    await wrapper.setProps({ modelValue: { ...tool, tool_call_evidence_valid_for_seconds: 120 } as any })
    wrapper.findAllComponents(SelectStub)[0].vm.$emit('update:modelValue', 'candy')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).not.toHaveProperty('tool_call_evidence_valid_for_seconds')
    wrapper.unmount()
  })
  it('offers the state probe and switches to a prompt-free single run', async () => {
    const wrapper = render()
    expect(wrapper.find('text-area-stub').exists()).toBe(true)
    const question = wrapper.findAllComponents(SelectStub)[0]
    expect(question.props('options').map((o: { value: string }) => o.value)).toEqual(['candy', 'pelican', 'state_probe', 'tool_call'])
    question.vm.$emit('update:modelValue', 'state_probe')
    expect(wrapper.emitted('update:modelValue')?.[0]).toEqual([{ ...config, prompt_mode: 'custom', question_kind: 'state_probe', prompt: '', parallel_count: 1, reasoning_effort: 'high' }])
    wrapper.unmount()
  })
  it('hides the question and parallel fields for probe plans and restores them for candy', async () => {
    const wrapper = render({ ...config, prompt_mode: 'custom', question_kind: 'state_probe', prompt: '', parallel_count: 1 })
    expect(wrapper.find('[data-testid="state-probe-hint"]').exists()).toBe(true)
    expect(wrapper.find('text-area-stub').exists()).toBe(false)
    expect(wrapper.findAllComponents(SelectStub)).toHaveLength(1)
    wrapper.findAllComponents(SelectStub)[0].vm.$emit('update:modelValue', 'candy')
    expect(wrapper.emitted('update:modelValue')?.[0]?.[0]).toMatchObject({ question_kind: 'candy', prompt: CANDY_PROMPT })
    wrapper.unmount()
  })
  it('uses an independent bounded tool test, clears admission and removes stale budget when changing kind', async () => {
    const wrapper = render({ ...config, availability: { valid_for_seconds: 120 } })
    wrapper.findAllComponents(SelectStub)[0].vm.$emit('update:modelValue', 'tool_call')
    const tool = wrapper.emitted('update:modelValue')?.[0]?.[0] as any
    expect(tool).toMatchObject({ question_kind: 'tool_call', parallel_count: 1, prompt: '', tool_call_token_budget: 1024, reasoning_effort: 'low' })
    expect(tool.availability).toBeUndefined()
    expect(tool.quality).toBeUndefined()
    await wrapper.setProps({ modelValue: tool })
    expect(wrapper.find('text-area-stub').exists()).toBe(false)
    expect(wrapper.findAllComponents(SelectStub)).toHaveLength(1)
    wrapper.findAllComponents(SelectStub)[0].vm.$emit('update:modelValue', 'candy')
    expect((wrapper.emitted('update:modelValue')?.[1]?.[0] as any).tool_call_token_budget).toBeUndefined()
    wrapper.unmount()
  })
})
