import { reactive } from 'vue'
import { createMemoryHistory, createRouter, routeLocationKey } from 'vue-router'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import UpstreamPools from '../UpstreamPools.vue'

const { get, put } = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }))
const auth = reactive({ isAdmin: true, user: { id: 1 } })
vi.mock('@/api/client', () => ({ apiClient: { get, put } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/utils/format', () => ({ formatDateTime: (date: string) => date }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
const endpoint = '/admin/accounts/upstream-pools'
const line = { account_id: 41, name: 'line A', platform: 'openai', concurrency: 3, in_use: 0, remote_group: 'shared', remote_id: '42', group_ids: [6] }
const first = { id: 31, revision: 5, name: 'Station A', in_use: null, concurrency: 6, lines: [line] }
const bindings = { 41: { channel_id: 7, channel: { name: 'north' } }, 42: { channel_id: 0 } }
function response(items: unknown[] = [first], editable = true) {
  return { data: { items, bindings, can_edit_settings: editable } }
}
function mountPanel(query: Record<string, string> = {}) {
  return mount(UpstreamPools, {
    props: { groups: [{ id: 6, name: 'local group' }] },
    global: { provide: { [routeLocationKey as symbol]: reactive({ query }) }, stubs: { teleport: true, transition: false } }
  })
}
async function open() {
  const w = mountPanel()
  expect(get).not.toHaveBeenCalled()
  await w.get('[data-testid=open-upstream-pools]').trigger('click')
  await flushPromises()
  return w
}
async function edit() {
  const w = await open()
  await w.get('article button').trigger('click')
  await w.get('input[type=number]').setValue('8')
  return w
}
beforeEach(() => {
  auth.isAdmin = true
  auth.user.id = 1
  get.mockReset().mockResolvedValue(response())
  put.mockReset()
})

describe('upstream pool settings', () => {
  it('loads on demand and keeps null, zero, duplicate lines, empty and incomplete pools distinct', async () => {
    get.mockResolvedValue(response([
      { ...first, lines: [line, { ...line, remote_group: 'second' }] },
      { ...first, id: 32, name: 'Empty', in_use: 2, lines: [] },
      { ...first, id: 33, name: 'Legacy', lines: null }
    ]))
    const w = await open()
    expect(get).toHaveBeenCalledWith(endpoint, expect.objectContaining({ signal: expect.any(AbortSignal) }))
    const rows = w.findAll('article')
    expect(rows[0].text()).toContain('common.unknown / 6')
    expect(rows[0].text()).toContain('0 / 3')
    expect(rows[0].findAll('section')).toHaveLength(2)
    expect(rows[1].text()).toContain('2 / 6')
    expect(rows[1].text()).toContain('upstreamPools.noLines')
    expect(rows[2].text()).toContain('upstreamPools.incomplete')
    expect(rows[2].find('button').exists()).toBe(false)
    await w.get('input[type=search]').setValue('second')
    expect(w.findAll('section')).toHaveLength(1)
    expect(w.text()).toContain('local group')
    await w.get('input[type=search]').setValue('absent')
    expect(w.text()).toContain('upstreamPools.noMatch')
  })
  it('limits deep links to the pool, account and live channel, without granting old servers write access', async () => {
    const lines = [line, { ...line, name: 'other', account_id: 42 }]
    get.mockResolvedValue({ data: { items: [{ ...first, lines }, { ...first, id: 32, name: 'Station B', lines }], bindings } })
    const w = mountPanel({ pool_id: '31', account_id: '41', channel_id: '7' })
    await flushPromises()
    expect(w.findAll('article')).toHaveLength(1)
    expect(w.findAll('section')).toHaveLength(1)
    expect(w.text()).toContain('north')
    expect(w.text()).toContain('upstreamPools.readOnly')
    expect(w.find('article button').exists()).toBe(false)
    const other = mountPanel({ pool_id: '31', account_id: '41', channel_id: '8' })
    await flushPromises()
    expect(other.text()).toContain('upstreamPools.noMatch')
  })
  it('keeps deleted accounts and last channel separate from missing and unbound accounts', async () => {
    const rows = [41, 42, 43].map(account_id => ({ ...line, account_id, name: '', platform: '', group_ids: null }))
    get.mockResolvedValue({ data: { items: [{ ...first, lines: rows }], bindings: { ...bindings, 41: { ...bindings[41], deleted: true } } } })
    const w = await open()
    const lines = w.findAll('section')
    expect(lines[0].text()).toContain('upstreamPools.deleted')
    expect(lines[0].text()).toContain('north')
    expect(lines[1].text()).toContain('upstreamPools.unbound')
    expect(lines[2].text()).toContain('upstreamPools.unavailable')
    expect(lines[2].text()).not.toContain('upstreamPools.unbound')
  })
  it('keeps exact BIGINT account, pool and channel identities or fails closed without token source', async () => {
    await open()
    const read = get.mock.calls[0][1].transformResponse
    const raw = '{"id":9007199254740993,"account_id":9007199254740992,"channel_id":9007199254740995}'
    if (JSON.parse('1', (...args) => args.length) === 2) expect(() => read(raw)).toThrow(RangeError)
    else expect(read(raw)).toEqual({ id: '9007199254740993', account_id: '9007199254740992', channel_id: '9007199254740995' })
    expect(read('unavailable', null, 503)).toBe('unavailable')
  })
  it('keeps a failed read distinct from an empty list and allows retry', async () => {
    get.mockRejectedValueOnce({ status: 503 }).mockResolvedValueOnce(response([]))
    const w = await open()
    expect(w.text()).toContain('upstreamPools.readFailed')
    expect(w.text()).not.toContain('upstreamPools.empty')
    await w.get('[data-testid=upstream-pools] button').trigger('click'); await flushPromises()
    expect(w.text()).toContain('upstreamPools.empty')
  })
  it('validates bytes and integer bounds before sending only the three official settings', async () => {
    const w = await edit()
    for (const name of [' ', 'a\0b', '中'.repeat(67)]) {
      await w.get('form input').setValue(name)
      await w.get('form').trigger('submit')
    }
    await w.get('form input').setValue('  Revised  ')
    for (const n of ['', '0', '1.1', '1000001']) {
      await w.get('input[type=number]').setValue(n)
      await w.get('form').trigger('submit')
    }
    expect(put).not.toHaveBeenCalled()
    await w.get('input[type=number]').setValue('12')
    const revised = { name: 'Revised', concurrency: 12, revision: 6 }
    put.mockResolvedValue({ data: revised })
    get.mockResolvedValue(response([{ ...first, ...revised }]))
    await Promise.all([w.get('form').trigger('submit'), w.get('form').trigger('submit')]); await flushPromises()
    expect(put).toHaveBeenCalledTimes(1)
    expect(put).toHaveBeenCalledWith(`${endpoint}/31`, { ...revised, revision: 5 }, expect.anything())
    expect(w.get('article').text()).toContain('Revised')
    expect(w.get('section').text()).toContain('line A')
  })
  it('does not retry a conflict or overwrite the other admin’s rename on explicit merge', async () => {
    const w = await edit()
    put.mockRejectedValueOnce({ status: 409, reason: 'UPSTREAM_POOL_CONFLICT' })
    get.mockResolvedValue(response([{ ...first, name: 'Other name', revision: 6 }]))
    await w.get('form').trigger('submit'); await flushPromises()
    expect(w.text()).toContain('Other name')
    expect(w.get('button[type=submit]').attributes('disabled')).toBeDefined()
    await w.get('form').trigger('submit')
    await w.get('form button').trigger('click')
    expect(put).toHaveBeenCalledTimes(1)
    expect((w.get('form input').element as HTMLInputElement).value).toBe('Other name')
    put.mockRejectedValueOnce({ status: 409, reason: 'UPSTREAM_POOL_BUSY' })
    await w.get('form').trigger('submit'); await flushPromises()
    expect(put).toHaveBeenLastCalledWith(`${endpoint}/31`, { name: 'Other name', concurrency: 8, revision: 6 }, expect.anything())
    expect(w.text()).toContain('upstreamPools.busy')
  })
  it('distinguishes duplicate names from confirmed writes followed by failed refresh', async () => {
    const w = await edit()
    put.mockRejectedValueOnce({ status: 409, reason: 'UPSTREAM_POOL_NAME_EXISTS' })
    await w.get('form').trigger('submit'); await flushPromises()
    expect(w.text()).toContain('upstreamPools.duplicate')
    expect(get).toHaveBeenCalledTimes(1)
    put.mockResolvedValue({ data: { name: first.name, concurrency: 8, revision: 6 } })
    get.mockRejectedValueOnce({ status: 503 })
    await w.get('form').trigger('submit'); await flushPromises()
    expect(w.text()).toContain('upstreamPools.saved')
    expect(w.text()).toContain('upstreamPools.readFailed')
    expect(w.find('form').exists()).toBe(false)
  })
  it('reads back a lost response without another PUT', async () => {
    const w = await edit()
    put.mockRejectedValueOnce({ status: 0 })
    get.mockResolvedValue(response([{ ...first, concurrency: 8, revision: 6 }]))
    await w.get('form').trigger('submit'); await flushPromises()
    expect(put).toHaveBeenCalledTimes(1)
    expect(w.text()).toContain('upstreamPools.matched')
    expect(w.text()).not.toContain('upstreamPools.saved')
  })
  it('guards navigation during edits and saves but clears on role loss', async () => {
    const router = createRouter({ history: createMemoryHistory(), routes: [
      { path: '/admin/accounts', component: UpstreamPools }, { path: '/other', component: { template: '<div />' } }
    ] })
    await router.push('/admin/accounts?account_id=41')
    const w = mount(UpstreamPools, { props: { directAccount: true }, global: { plugins: [router], stubs: { teleport: true } } })
    await flushPromises()
    await w.get('article button').trigger('click')
    await w.get('form input').setValue('draft')
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    try {
      await router.push('/admin/accounts?pool_id=32')
      await router.push('/other')
      expect(router.currentRoute.value.fullPath).toBe('/admin/accounts?account_id=41')
      expect(confirm).toHaveBeenCalledTimes(2)
      expect((w.get('form input').element as HTMLInputElement).value).toBe('draft')
      put.mockImplementationOnce(() => new Promise(() => {}))
      await w.get('form').trigger('submit')
      confirm.mockReturnValue(true)
      await router.push('/other')
      expect(router.currentRoute.value.path).toBe('/admin/accounts')
      auth.isAdmin = false
      await flushPromises()
      expect(w.find('form').exists()).toBe(false)
      expect(put.mock.calls[0][2].signal.aborted).toBe(true)
      await router.push('/other')
      expect(router.currentRoute.value.path).toBe('/other')
    } finally { confirm.mockRestore() }
  })
  it('shows both values for a same-field conflict and requires a manual merge and submit', async () => {
    const w = await edit()
    get.mockResolvedValue(response([{ ...first, revision: 6, concurrency: 9 }]))
    put.mockRejectedValueOnce({ status: 409, reason: 'UPSTREAM_POOL_CONFLICT' })
    await w.get('form').trigger('submit'); await flushPromises()
    expect(w.text()).toContain('/ 9')
    expect((w.get('input[type=number]').element as HTMLInputElement).value).toBe('8')
    await w.get('form button').trigger('click')
    expect(put).toHaveBeenCalledTimes(1)
    expect(w.get('button[type=submit]').attributes('disabled')).toBeUndefined()
  })
  it('does not use later edits to confirm a lost response following a read failure', async () => {
    const w = await edit()
    put.mockRejectedValueOnce({ status: 0 })
    get.mockRejectedValueOnce({ status: 503 })
    await w.get('form').trigger('submit'); await flushPromises()
    expect(w.get('button[type=submit]').attributes('disabled')).toBeDefined()
    await w.get('input[type=number]').setValue(9)
    get.mockResolvedValueOnce(response([{ ...first, revision: 6, concurrency: 9 }]))
    await w.get('[data-testid=upstream-pools] button').trigger('click'); await flushPromises()
    expect(w.text()).not.toContain('upstreamPools.matched')
    expect(w.text()).toContain('upstreamPools.changed')
  })
  it('withdraws data and the draft on a permission failure', async () => {
    const w = await edit()
    put.mockRejectedValueOnce({ status: 403 })
    await w.get('form').trigger('submit'); await flushPromises()
    expect(w.text()).toContain('upstreamPools.denied')
    expect(w.text()).not.toContain('Station A')
    expect(w.find('form').exists()).toBe(false)
    expect(get).toHaveBeenCalledTimes(1)
  })
  it('cancels pending reads on identity change and ignores late results', async () => {
    let resolve!: (value: unknown) => void
    get.mockReturnValueOnce(new Promise(r => { resolve = r }))
    const w = await open()
    const signal = get.mock.calls[0][1].signal
    auth.user.id = 2
    await flushPromises()
    expect(signal.aborted).toBe(true)
    get.mockResolvedValueOnce(response([]))
    await w.get('[data-testid=open-upstream-pools]').trigger('click'); await flushPromises()
    resolve(response()); await flushPromises()
    expect(w.text()).toContain('upstreamPools.empty')
    expect(w.text()).not.toContain('Station A')
  })
})
