import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createHash, webcrypto } from 'node:crypto'
import UpstreamBillingManualApplicabilityForm from '../UpstreamBillingManualApplicabilityForm.vue'
import type { Account, UpstreamBillingManualApplicabilityUpdate } from '@/types'

enableAutoUnmount(afterEach)
afterEach(() => vi.unstubAllGlobals())
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
const account = (current?: Account['extra']) => ({ id: 42, type: 'apikey', extra: current } as Account)
const build = (wrapper: ReturnType<typeof mount>) => (wrapper.vm as unknown as { buildUpdate: () => UpstreamBillingManualApplicabilityUpdate | undefined }).buildUpdate()

describe('manual rate applicability editor', () => {
  it('fences late protocol digest results and blocks a save while recalculation is pending', async () => {
    const pending: ((value: ArrayBuffer) => void)[] = []
    vi.stubGlobal('crypto', { subtle: { digest: vi.fn(() => new Promise<ArrayBuffer>(resolve => pending.push(resolve))) } })
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(), show: true } })
    await wrapper.get('[data-testid="manual-edit"]').setValue(true)
    await wrapper.get('[data-testid="manual-version"]').setValue('native-race')
    await wrapper.get('[data-testid="manual-reason"]').setValue('reviewed native scope')
    await wrapper.get('[data-testid="manual-model"]').setValue('native-model')
    await wrapper.get('[data-testid="manual-confirm"]').setValue(true)
    await wrapper.get('[data-testid="manual-protocol"]').setValue('messages_http')
    expect(() => build(wrapper)).toThrow()
    await wrapper.get('[data-testid="manual-native-beta"]').setValue('newer-options')
    expect(pending).toHaveLength(2)
    pending[1]!(new Uint8Array(32).fill(0xbb).buffer)
    await vi.waitFor(() => expect(build(wrapper)).toMatchObject({ entries: [{ protocol_options: 'bb'.repeat(32) }] }))
    pending[0]!(new Uint8Array(32).fill(0xaa).buffer)
    await vi.waitFor(() => expect(build(wrapper)).toMatchObject({ entries: [{ protocol_options: 'bb'.repeat(32) }] }))
    await wrapper.get('[data-testid="manual-native-beta"]').setValue('pending-options')
    expect(() => build(wrapper)).toThrow()
    await wrapper.get('[data-testid="manual-protocol"]').setValue('responses_http')
    pending[2]!(new Uint8Array(32).fill(0xcc).buffer)
    await vi.waitFor(() => {
      const update = build(wrapper)
      expect(update && 'entries' in update && update.entries[0]).not.toHaveProperty('protocol_options')
    })
  })
  it('builds exact native protocol options from readable controls without sending UI fields or borrowing Responses dimensions', async () => {
    vi.stubGlobal('crypto', webcrypto)
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(), show: true } })
    await wrapper.get('[data-testid="manual-edit"]').setValue(true)
    await wrapper.get('[data-testid="manual-version"]').setValue('review-native')
    await wrapper.get('[data-testid="manual-reason"]').setValue('reviewed native contract')
    await wrapper.get('[data-testid="manual-model"]').setValue('claude-sonnet-4-6')
    await wrapper.get('[data-testid="manual-summary"]').setValue('auto')
    await wrapper.get('[data-testid="manual-confirm"]').setValue(true)
    await wrapper.get('[data-testid="manual-protocol"]').setValue('messages_http')
    await vi.waitFor(() => expect(wrapper.get('[data-testid="manual-native-status"]').text()).toContain('nativeBound'))
    expect(wrapper.find('[data-testid="manual-summary"]').exists()).toBe(false)
    await wrapper.get('[data-testid="manual-thinking"]').setValue('enabled')
    await wrapper.get('[data-testid="manual-thinking-budget"]').setValue(2048)
    await wrapper.get('[data-testid="manual-effort"]').setValue('high')
    const expected = createHash('sha256').update('beta=true\0' + '2023-06-01\0').digest('hex')
    const saved = build(wrapper)
    expect(saved).toMatchObject({ entries: [{ protocol: 'messages_http', thinking_mode: 'enabled', thinking_budget: 2048, capability: 'text', protocol_options: expected, reasoning_effort: 'high' }] })
    const payload = JSON.stringify(saved)
    expect(payload).not.toContain('nativeVersion'); expect(payload).not.toContain('2023-06-01'); expect(payload).not.toContain('reasoning_summary')
    await wrapper.get('[data-testid="manual-native-beta"]').setValue('feature-fixture')
    await vi.waitFor(() => expect(wrapper.get('[data-testid="manual-native-status"]').text()).toContain('nativeBound'))
    expect(build(wrapper)).toMatchObject({ entries: [{ protocol_options: createHash('sha256').update('beta=true\0' + '2023-06-01\0feature-fixture').digest('hex') }] })
    await wrapper.get('[data-testid="manual-protocol"]').setValue('responses_http')
    const restored = build(wrapper)
    expect(restored && 'entries' in restored && restored.entries[0]).not.toHaveProperty('thinking_mode')
    expect(restored && 'entries' in restored && restored.entries[0]).not.toHaveProperty('protocol_options')
  })
  it('does not invent options when reopening an existing native attestation or after a digest failure', async () => {
    const options = 'a'.repeat(64)
    const extra = { upstream_billing_manual_applicability: { status: 'active', revision: 'native-1', source_version: 'review-native', reason: 'reviewed', expires_at: new Date(Date.now() + 3600000).toISOString(), entries: [{ model: 'native-model', protocol: 'messages_http', service_tier: 'unspecified', reasoning_effort: 'high', context: 'all', capability: 'text', protocol_options: options, group_rate_applies: true, conclusion: 'covered' }] } } as Account['extra']
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(extra), show: true } })
    expect(build(wrapper)).toBeUndefined()
    await wrapper.get('[data-testid="manual-edit"]').setValue(true)
    await wrapper.get('[data-testid="manual-confirm"]').setValue(true)
    expect(build(wrapper)).toMatchObject({ entries: [{ protocol_options: options }] })
    vi.stubGlobal('crypto', { subtle: { digest: vi.fn().mockRejectedValue(new Error('local fixture failure')) } })
    await wrapper.get('[data-testid="manual-native-edit"]').setValue(true)
    await vi.waitFor(() => expect(() => build(wrapper)).toThrow())
    expect(wrapper.get('[data-testid="manual-native-status"]').text()).toContain('nativePending')
  })
  it('requires explicit function scope and clears it for Chat without upgrading text-only contracts', async () => {
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(), show: true } })
    await wrapper.get('[data-testid="manual-edit"]').setValue(true)
    await wrapper.get('[data-testid="manual-version"]').setValue('review-functions')
    await wrapper.get('[data-testid="manual-reason"]').setValue('reviewed function contract')
    await wrapper.get('[data-testid="manual-model"]').setValue('wire-fixture')
    await wrapper.get('[data-testid="manual-confirm"]').setValue(true)
    const plain = build(wrapper)
    expect(plain && 'entries' in plain && plain.entries[0]).not.toHaveProperty('capability')
    await wrapper.get('[data-testid="manual-capability"]').setValue('client_function')
    expect(wrapper.get('[data-testid="manual-capability-hint"]').text()).toContain('capabilityHint')
    expect(build(wrapper)).toMatchObject({ entries: [{ capability: 'client_function' }] })
    await wrapper.get('[data-testid="manual-add"]').trigger('click')
    await wrapper.findAll('[data-testid="manual-model"]')[1]!.setValue('other-fixture')
    expect(build(wrapper)).toMatchObject({ entries: [{ capability: 'client_function' }, { capability: 'text' }] })
    await wrapper.findAll('[data-testid="manual-protocol"]')[0]!.setValue('chat_http')
    const chat = build(wrapper)
    expect(chat && 'entries' in chat && chat.entries[0]).not.toHaveProperty('capability')
    expect(wrapper.findAll('[data-testid="manual-capability"]')).toHaveLength(1)
  })

  it('reopens a function contract without borrowing the neighboring text declaration', async () => {
    const extra = { upstream_billing_manual_applicability: { status: 'active', revision: 'functions-1', source_version: 'review-1', reason: 'reviewed', expires_at: new Date(Date.now() + 3600000).toISOString(),
      entries: [{ model: 'wire-fixture', protocol: 'responses_http', service_tier: 'unspecified', reasoning_effort: 'unspecified', context: 'all', capability: 'client_function', group_rate_applies: true, conclusion: 'covered' }] } } as Account['extra']
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(extra), show: true } })
    expect(build(wrapper)).toBeUndefined()
    await wrapper.get('[data-testid="manual-edit"]').setValue(true)
    expect((wrapper.get('[data-testid="manual-capability"]').element as HTMLSelectElement).value).toBe('client_function')
    await wrapper.get('[data-testid="manual-confirm"]').setValue(true)
    expect(build(wrapper)).toMatchObject({ expected_revision: 'functions-1', entries: [{ capability: 'client_function' }] })
  })

  it('does not silently renew on an ordinary save', () => {
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(), show: true } })
    expect(build(wrapper)).toBeUndefined()
  })

  it('requires reviewed evidence and explicit confirmation, then returns exact scopes', async () => {
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(), show: true } })
    await wrapper.get('[data-testid="manual-edit"]').setValue(true)
    expect(() => build(wrapper)).toThrow('manualApplicability.invalid')
    await wrapper.get('[data-testid="manual-version"]').setValue('review-1')
    await wrapper.get('[data-testid="manual-reason"]').setValue('reviewed supplier contract')
    await wrapper.get('[data-testid="manual-model"]').setValue('wire-fixture')
    await wrapper.get('[data-testid="manual-confirm"]').setValue(true)
    expect(build(wrapper)).toMatchObject({ expected_revision: '', confirm_current_binding: true, source_version: 'review-1', entries: [{ model: 'wire-fixture', protocol: 'responses_http', context: 'all', service_tier: 'unspecified', group_rate_applies: true }] })
    await wrapper.get('[data-testid="manual-add"]').trigger('click')
    expect(wrapper.findAll('[data-testid="manual-entry"]')).toHaveLength(2)
    expect(() => build(wrapper)).toThrow()
  })

  it('revokes with the observed revision, without requiring new evidence', async () => {
    const current = { upstream_billing_manual_applicability: { status: 'expired', revision: 'revision-1', source_version: 'old' } } as Account['extra']
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(current), show: true } })
    expect(build(wrapper)).toBeUndefined()
    await wrapper.get('[data-testid="manual-revoke"]').setValue(true)
    expect(build(wrapper)).toEqual({ revoke: true, expected_revision: 'revision-1' })
    await wrapper.setProps({ account: { ...account(), id: 43 } })
    expect(build(wrapper)).toBeUndefined()
  })

  it('edits exact Responses output options without granting them to Chat', async () => {
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(), show: true } })
    await wrapper.get('[data-testid="manual-edit"]').setValue(true)
    await wrapper.get('[data-testid="manual-version"]').setValue('output-review-1')
    await wrapper.get('[data-testid="manual-reason"]').setValue('reviewed encrypted output and summary')
    await wrapper.get('[data-testid="manual-model"]').setValue('wire-fixture')
    await wrapper.get('[data-testid="manual-summary"]').setValue('auto')
    await wrapper.get('[data-testid="manual-verbosity"]').setValue('medium')
    await wrapper.get('[data-testid="manual-encrypted"]').setValue(true)
    await wrapper.get('[data-testid="manual-confirm"]').setValue(true)
    expect(build(wrapper)).toMatchObject({ entries: [{ reasoning_summary: 'auto', text_verbosity: 'medium', include_encrypted_content: true }] })
    await wrapper.get('[data-testid="manual-protocol"]').setValue('chat_http')
    expect(wrapper.find('[data-testid="manual-summary"]').exists()).toBe(false)
    const update = build(wrapper)
    expect(update && 'entries' in update && update.entries[0]).not.toHaveProperty('reasoning_summary')
    expect(update && 'entries' in update && update.entries[0]).not.toHaveProperty('include_encrypted_content')
    expect(update && 'entries' in update && update.entries[0]).not.toHaveProperty('text_verbosity')
  })

  it('keeps the opened revision when a background refresh changes the account', async () => {
    const initial = { upstream_billing_manual_applicability: { status: 'active', revision: 'revision-1', source_version: 'review-1' } } as Account['extra']
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(initial), show: true } })
    await wrapper.get('[data-testid="manual-revoke"]').setValue(true)
    const refreshed = { upstream_billing_manual_applicability: { status: 'active', revision: 'revision-2', source_version: 'review-2' } } as Account['extra']
    await wrapper.setProps({ account: account(refreshed) })
    expect(build(wrapper)).toEqual({ revoke: true, expected_revision: 'revision-1' })
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await wrapper.get('[data-testid="manual-revoke"]').setValue(true)
    expect(build(wrapper)).toEqual({ revoke: true, expected_revision: 'revision-2' })
  })

  it('preserves output options across reopening and an explicit reconfirmation', async () => {
    const extra = { upstream_billing_manual_applicability: {
      revision: 'output-1', status: 'active', source_version: 'contract-output-1', reason: 'reviewed',
      expires_at: new Date(Date.now() + 3600000).toISOString(),
      entries: [{ model: 'wire-fixture', protocol: 'responses_http', service_tier: 'priority', reasoning_effort: 'high', context: 'all', group_rate_applies: true, conclusion: 'covered', reasoning_summary: 'auto', include_encrypted_content: true, text_verbosity: 'medium' }]
    } } as Account['extra']
    const wrapper = mount(UpstreamBillingManualApplicabilityForm, { props: { account: account(extra), show: true } })
    expect(build(wrapper)).toBeUndefined()
    await wrapper.get('[data-testid="manual-edit"]').setValue(true)
    expect((wrapper.get('[data-testid="manual-summary"]').element as HTMLSelectElement).value).toBe('auto')
    expect((wrapper.get('[data-testid="manual-verbosity"]').element as HTMLSelectElement).value).toBe('medium')
    expect((wrapper.get('[data-testid="manual-encrypted"]').element as HTMLInputElement).checked).toBe(true)
    await wrapper.get('[data-testid="manual-confirm"]').setValue(true)
    expect(build(wrapper)).toMatchObject({ expected_revision: 'output-1', entries: [{ reasoning_summary: 'auto', include_encrypted_content: true, text_verbosity: 'medium' }] })
  })
})
