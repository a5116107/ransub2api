import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import AccountSourceClaims from '../AccountSourceClaims.vue'
import {
  listProcurementClaims, listProcurementSources, getUpstreamGroupCatalog, reviewProcurementRegistration,
  createProcurementSource, getProcurementSource,
  type ProcurementClaimAccount, type ProcurementRegistration, type ProcurementSourceMapping, type UpstreamGroupCatalogView
} from '@/api/admin/procurementSources'

vi.mock('vue-i18n', async original => ({ ...(await original<typeof import('vue-i18n')>()), useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/api/admin/procurementSources', async original => ({
  ...(await original<typeof import('@/api/admin/procurementSources')>()),
  listProcurementSources: vi.fn(), listProcurementClaims: vi.fn(), getUpstreamGroupCatalog: vi.fn(),
  reviewProcurementRegistration: vi.fn(), createProcurementSource: vi.fn(), getProcurementSource: vi.fn()
}))
const account = (id: number): ProcurementClaimAccount => ({ account_id: id, name: `Account ${id}`, platform: 'openai', catalog_supported: true })
const quote = (id: number): UpstreamGroupCatalogView => ({ version: 1, account_id: id, platform: 'openai', user_id: null, observed_at: '2026-11-20T00:00:00Z',
  catalog: { version: 1, provider: 'sub2api', scope: 'call_key', status: 'ok', attempted_at: '2026-11-20T00:00:00Z', received_at: '2026-11-20T00:00:00Z',
    fresh_until: '2026-11-20T00:10:00Z', groups: [{ id: '00042', name: 'VIP', personal_rate: 0.1, public_rate: 1 }], changes: [] },
  impact: { sources: [], products: [], truncated: false }
})
const checked = (id: number): ProcurementRegistration => ({ account_id: id, platform: 'openai', local_group_id: 7, local_group_name: 'Local',
  account_name: `Account ${id}`, action: id % 2 === 1 ? 'join' : 'declare', version_key: 'a'.repeat(64), mixed: false })
const receipt = (id: number) => ({ id: id + 20, site_code: 'supplier', site_name: 'A', site_id: 2, site_revision: 1, revision: 1, platform: 'openai',
  source_group_id: 6, source_group_revision: 1, external_group_id: '00042', external_group_name: 'VIP', account_id: id, local_group_id: 7,
  account_platform: 'openai', local_group_platform: 'openai', route_identity: 'current', in_local_group: true, enabled: true } as ProcurementSourceMapping)
const select = defineComponent({ props: ['id', 'options'], emits: ['open', 'update:modelValue'],
  template: `<select :id="id" @focus="$emit('open')" @change="$emit('update:modelValue', Number($event.target.value))"><option value="0"/><option v-for="o in options" :key="o.value" :value="o.value">{{o.label}}</option></select>` })
enableAutoUnmount(afterEach)
afterEach(() => vi.useRealTimers())
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listProcurementClaims).mockImplementation(async ids => ids.map(account))
  vi.mocked(getUpstreamGroupCatalog).mockImplementation(async id => quote(id))
  vi.mocked(reviewProcurementRegistration).mockImplementation(async target => checked(target.account_id))
  vi.mocked(createProcurementSource).mockImplementation(async command => receipt(command.account_id))
  vi.mocked(getProcurementSource).mockImplementation(async id => receipt(id - 20))
})
async function open(ids = [1, 2]) {
  const w = mount(AccountSourceClaims, { props: { ids, origin: 'selection', groups: [{ id: 7, platform: 'openai', name: 'Local' }] as never },
    global: { stubs: { BaseDialog: { template: '<div><slot/><slot name="footer"/></div>' }, Select: select } } })
  await flushPromises()
  return w
}
const field = (id: string) => `[data-testid="claim-${id}"]`
type Wrapper = Awaited<ReturnType<typeof open>>
async function setup(w: Wrapper) {
  await w.get(field('new')).trigger('click')
  await w.get(field('code')).setValue('supplier')
  await w.get(field('name')).setValue('A')
  await w.get(field('local')).setValue('7')
}
async function check(w: Wrapper) {
  await w.get(field('review')).trigger('click'); await flushPromises()
  await w.get(field('consent')).setValue(true)
}

describe('supplier registration from a frozen account selection', () => {
  it('requires an explicit group when a directory has several groups, even with identical labels and rates', async () => {
    const catalog = quote(1); catalog.catalog.scope = 'management_user'; catalog.catalog.provider = 'new_api'
    catalog.catalog.groups.push({ ...catalog.catalog.groups[0]!, id: '42' })
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValueOnce(catalog)
    const w = await open(); await setup(w)
    expect(w.get<HTMLInputElement>(field('external')).element.value).toBe('')
    expect(w.get(field('review')).attributes('disabled')).toBeDefined()
    await w.get(field('options')).setValue('42')
    expect(w.get(field('row-2')).text()).toContain('claims.unmatched')
    await check(w)
    expect(reviewProcurementRegistration).toHaveBeenCalledTimes(1)
    await w.get(field('options')).setValue('00042')
    expect(w.find(field('save')).exists()).toBe(false)
    await check(w)
    await w.get(field('save')).trigger('click'); await flushPromises()
    expect(vi.mocked(createProcurementSource).mock.calls.map(([x]) => [x.account_id, x.external_group_id, x.join_local_group])).toEqual([[1, '00042', true], [2, '00042', false]])
    expect(getProcurementSource).toHaveBeenCalledTimes(2)
    await w.get(field('close')).trigger('click')
    expect(w.emitted('close')).toEqual([[[1, 2]]])
  })
  it('separates identical group IDs with different names before choosing or entering a group', async () => {
    const changed = quote(2)
    changed.catalog.groups[0]!.name = 'Another group'
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValueOnce(quote(1)).mockResolvedValueOnce(changed)
    const w = await open(); await setup(w)
    expect(w.get<HTMLInputElement>(field('external')).element.value).toBe('')
    expect(w.get(field('options') + ' option[value="00042"]').attributes('disabled')).toBeDefined()
    expect(w.get(field('row-1')).text()).toContain('VIP')
    expect(w.get(field('row-2')).text()).toContain('Another group')
    await w.get(field('external')).setValue('00042')
    await w.get(field('external-name')).setValue('VIP')
    expect(w.get(field('review')).attributes('disabled')).toBeDefined()
    expect(reviewProcurementRegistration).not.toHaveBeenCalled()
    await w.get(field('row-2') + ' input').setValue(false)
    await check(w)
    expect(reviewProcurementRegistration).toHaveBeenCalledTimes(1)
    await w.get(field('row-2') + ' input').setValue(true)
    expect(w.find(field('save')).exists()).toBe(false)
    expect(w.get(field('review')).attributes('disabled')).toBeDefined()
    await w.get(field('row-1') + ' input').setValue(false)
    expect(w.get(field('review')).attributes('disabled')).toBeDefined()
    await w.get(field('options')).setValue('')
    await w.get(field('options')).setValue('00042')
    await check(w)
    await w.get(field('save')).trigger('click'); await flushPromises()
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
    expect(createProcurementSource).toHaveBeenCalledWith(expect.objectContaining({ account_id: 2, external_group_id: '00042', external_group_name: 'Another group' }))
  })
  it('does not infer a supplier from its name and retains unchecked, registered, missing and other-provider accounts', async () => {
    vi.mocked(listProcurementClaims).mockResolvedValueOnce([account(1), account(2), { ...account(3), platform: 'gemini' }, { account_id: 4 },
      { ...account(5), mapping_id: 3, site_code: 'supplier-b', site_name: 'A', external_group_id: '0042' }])
    vi.mocked(listProcurementSources).mockResolvedValueOnce({ inventory: { sites: [{ id: 9, code: 'supplier-b', name: 'A' }, { id: 2, code: 'supplier', name: 'A' }] } } as never)
    const w = await open([1, 2, 3, 4, 5])
    expect(getUpstreamGroupCatalog).not.toHaveBeenCalled()
    await w.get('#claim-site').trigger('focus'); await flushPromises()
    expect(w.get('#claim-site').text()).toContain('supplier-b')
    await w.get('#claim-site').setValue('2')
    await w.get(field('platform')).setValue('openai'); await flushPromises()
    expect(getUpstreamGroupCatalog).toHaveBeenCalledTimes(2)
    await w.get(field('local')).setValue('7')
    await w.get(field('options')).setValue('00042')
    await w.get(field('row-2') + ' input').setValue(false)
    expect(w.get(field('row-3')).text()).toContain('claims.other')
    expect(w.get(field('row-4')).text()).toContain('claims.missing')
    expect(w.get(field('row-5')).text()).toContain('claims.registeredAt')
    await check(w); await w.get(field('save')).trigger('click'); await flushPromises()
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
    expect(createProcurementSource).toHaveBeenCalledWith(expect.objectContaining({ account_id: 1, site_code: 'supplier' }))
  })
  it('bounds batches, does not expand a 101st account, and discards late roster reads', async () => {
    let resolve!: (rows: ProcurementClaimAccount[]) => void
    vi.mocked(listProcurementClaims).mockReturnValueOnce(new Promise(done => { resolve = done }))
    const ids = Array.from({ length: 101 }, (_, i) => i + 1)
    const w = await open(ids)
    expect(listProcurementClaims).toHaveBeenCalledWith(ids.slice(0, 100), expect.any(AbortSignal))
    await w.get(field('next')).trigger('click'); await flushPromises()
    expect(listProcurementClaims).toHaveBeenLastCalledWith([101], expect.any(AbortSignal))
    resolve(ids.slice(0, 100).map(account)); await flushPromises()
    await setup(w); await check(w)
    expect(reviewProcurementRegistration).toHaveBeenCalledTimes(1)
    expect(reviewProcurementRegistration).toHaveBeenCalledWith({ account_id: 101, platform: 'openai', local_group_id: 7 }, expect.any(AbortSignal))
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('requires a manual group for unquoted imports, does not request unsupported quotes and never assumes zero cost', async () => {
    vi.mocked(listProcurementClaims).mockResolvedValueOnce([{ ...account(1), catalog_supported: false }, account(2)])
    const empty = quote(2); empty.catalog.status = 'not_observed'; empty.catalog.groups = []
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValueOnce(empty)
    const w = await open(); await setup(w)
    expect(getUpstreamGroupCatalog).toHaveBeenCalledTimes(1)
    expect(w.get(field('review')).attributes('disabled')).toBeDefined()
    await w.get(field('external')).setValue('00042')
    await w.get(field('external-name')).setValue('VIP')
    await check(w)
    for (const id of [1, 2]) expect(w.get(field(`row-${id}`)).text()).toContain('claims.manual')
    await w.get(field('save')).trigger('click'); await flushPromises()
    expect(createProcurementSource).toHaveBeenCalledTimes(2)
  })
  it('keeps partial results and only re-reads an ambiguous account without replaying the write', async () => {
    vi.mocked(createProcurementSource).mockRejectedValueOnce({ status: 503 })
    const w = await open(); await setup(w); await check(w)
    await w.get(field('save')).trigger('click'); await flushPromises()
    expect(w.get(field('row-1')).text()).toContain('saveUnconfirmed')
    expect(w.get(field('row-2')).text()).toContain('claims.saved')
    expect(w.find(field('save')).exists()).toBe(false)
    vi.mocked(reviewProcurementRegistration).mockResolvedValueOnce({ ...checked(1), action: 'registered', mapping_id: 21, version_key: undefined })
    await w.get(field('retry-1')).trigger('click'); await flushPromises()
    expect(w.get(field('row-1')).text()).toContain('claims.saved')
    expect(getProcurementSource).toHaveBeenLastCalledWith(21)
    expect(reviewProcurementRegistration).toHaveBeenCalledTimes(3)
    expect(createProcurementSource).toHaveBeenCalledTimes(2)
    await w.get(field('close')).trigger('click')
    expect(w.emitted('close')).toEqual([[[2, 1]]])
  })
  it('keeps a failed row selected and requires fresh consent to resubmit after a conflict', async () => {
    vi.mocked(createProcurementSource).mockRejectedValueOnce({ status: 409 })
    const w = await open(); await setup(w); await check(w)
    await w.get(field('save')).trigger('click'); await flushPromises()
    expect(w.get(field('row-1')).text()).toContain('conflict')
    await w.get(field('retry-1')).trigger('click'); await flushPromises()
    expect(w.get(field('save')).attributes('disabled')).toBeDefined()
    expect(reviewProcurementRegistration).toHaveBeenCalledTimes(3)
    expect(createProcurementSource).toHaveBeenCalledTimes(2)
    await w.get(field('close')).trigger('click')
    expect(w.emitted('close')).toEqual([[[2]]])
  })
  it('does not count a changed revision or mismatched registration as confirmed', async () => {
    vi.mocked(getProcurementSource).mockResolvedValueOnce({ ...receipt(1), revision: 3 }).mockResolvedValueOnce({ ...receipt(2), external_group_id: '42' })
    const w = await open(); await setup(w); await check(w)
    await w.get(field('save')).trigger('click'); await flushPromises()
    for (const id of [1, 2]) expect(w.get(field(`row-${id}`)).text()).toContain('saveUnconfirmed')
    await w.get(field('close')).trigger('click')
    expect(w.emitted('close')).toEqual([[[]]])
  })
  it('rejects account/group drift and mixed-version replies; respects protected groups and separate mixed-channel consent', async () => {
    vi.mocked(reviewProcurementRegistration)
      .mockResolvedValueOnce({ ...checked(1), account_name: undefined })
      .mockResolvedValueOnce({ ...checked(2), local_group_name: 'renamed' })
      .mockResolvedValueOnce({ ...checked(3), action: 'sales', version_key: undefined })
      .mockResolvedValueOnce({ ...checked(4), action: 'quality', version_key: undefined })
      .mockResolvedValueOnce({ ...checked(5), mixed: true })
    const w = await open([1, 2, 3, 4, 5]); await setup(w); await check(w)
    expect(w.get(field('row-1')).text()).toContain('claims.changed')
    expect(w.get(field('row-2')).text()).toContain('claims.changed')
    expect(w.get(field('row-3')).text()).toContain('registration.sales')
    expect(w.get(field('row-4')).text()).toContain('registration.quality')
    expect(w.get(field('save')).attributes('disabled')).toBeDefined()
    await w.get(field('risk')).setValue(true)
    await w.get(field('save')).trigger('click'); await flushPromises()
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
    expect(createProcurementSource).toHaveBeenCalledWith(expect.objectContaining({ account_id: 5, confirm_mixed_channel_risk: true }))
  })
  it('blocks expired and unreadable catalogs and never compares a public rate as a personal price', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'performance'] })
    const a = quote(1), b = quote(2), d = quote(4)
    a.catalog.fresh_until = '2026-11-20T00:00:01Z'
    b.catalog.groups[0]!.personal_rate = null
    d.catalog.status = 'authorization_changed'
    vi.mocked(getUpstreamGroupCatalog).mockResolvedValueOnce(a).mockResolvedValueOnce(b).mockRejectedValueOnce({ status: 503 }).mockResolvedValueOnce(d)
    const w = await open([1, 2, 3, 4]); await setup(w); await w.get(field('options')).setValue('00042')
    await check(w)
    expect(w.get(field('row-2')).text()).toContain('claims.unpriced')
    expect(w.get(field('row-3')).text()).toContain('catalog.failed')
    expect(w.get(field('row-4')).text()).toContain('authorization_changed')
    await vi.advanceTimersByTimeAsync(1000)
    expect(w.get(field('row-1')).text()).toContain('expired')
    expect(w.get(field('save')).attributes('disabled')).toBeDefined()
    expect(createProcurementSource).not.toHaveBeenCalled()
  })
  it('stops the batch on 403 and never renders a raw error', async () => {
    vi.mocked(createProcurementSource).mockRejectedValueOnce({ status: 403, message: 'unexpected private details' })
    const w = await open(); await setup(w); await check(w)
    await w.get(field('save')).trigger('click'); await flushPromises()
    expect(w.get(field('row-1')).text()).toContain('forbidden')
    expect(w.text()).not.toContain('private details')
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
  })
  it('stops readback and all later writes when the owner leaves', async () => {
    let resolve!: (result: ProcurementSourceMapping) => void
    vi.mocked(createProcurementSource).mockReturnValueOnce(new Promise(done => { resolve = done }))
    const w = await open(); await setup(w); await check(w)
    await w.get(field('save')).trigger('click'); w.unmount()
    resolve(receipt(1)); await flushPromises()
    expect(createProcurementSource).toHaveBeenCalledTimes(1)
    expect(getProcurementSource).not.toHaveBeenCalled()
  })
})
