import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import { readLedger } from '@/api/ledger'
import { teamAmount } from '@/api/teams'
import TeamsView from '../TeamsView.vue'

const { api, app, auth } = await vi.hoisted(async () => {
  const { reactive } = await import('vue')
  return {
    api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() },
    app: reactive({ fetchPublicSettings: vi.fn(), showSuccess: vi.fn(), cachedPublicSettings: { teams_enabled: true } }),
    auth: reactive({ refreshUser: vi.fn(), user: { id: 2 }, isSimpleMode: false }),
  }
})
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => app }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('vue-i18n', async original => ({
  ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<div><slot /></div>' } }))

vi.mock('@/components/common/ConfirmDialog.vue', () => ({ default: {
  props: ['message'], template: `<div>{{ message }}<button data-testid="confirm" @click="$emit('confirm')" /><button data-testid="cancel" @click="$emit('cancel')" /></div>`,
} }))
const token = `tinv_${'a'.repeat(48)}`
const team = { id: 9, max_members: 20, max_api_keys: 50, name: 'East', description: 'Design', status: 'active', paused_by_owner: false, owner_user_id: 2, my_role: 'owner', my_status: 'active', allow_member_key_creation: false }
const member = { team_id: 9, user_id: 2, role: 'owner', username: 'Local', status: 'active' }
const invite = { id: 7, invitee_user_id: 2, role: 'member', invite_type: 'direct', team_id: 9, team_name: 'East', status: 'pending', expires_at: '2027-01-01T00:00:00Z' }
const email = { ...invite, id: 8, invitee_user_id: undefined, invitee_email: 'local@example.invalid' }
let data: Record<string, unknown>
let cleanup: () => void
beforeEach(() => {
  vi.resetAllMocks()
  sessionStorage.clear()
  auth.refreshUser.mockResolvedValue({ id: 2 })
  auth.user.id = 2
  app.cachedPublicSettings.teams_enabled = true
  app.fetchPublicSettings.mockResolvedValue({ teams_enabled: true })
  data = {
    '/teams': { items: [team] },
    '/teams/invitations/mine': { items: [invite, email] },
    '/teams/invitations/preview': { ...invite, valid: true },
    '/teams/9': team,
    '/teams/9/members': { items: [member] },
    '/teams/9/invitations': { page: 1, total: 1, items: [invite] },
  }
  api.get.mockImplementation(async path => ({ data: data[path] }))
})
afterEach(() => cleanup())
async function render(path = '/teams') {
  const router = createRouter({ history: createMemoryHistory(), routes: [
    { path: '/teams', component: TeamsView },
    { path: '/teams/:id', component: TeamsView },
    { path: '/teams/invite/:token', name: 'TeamInviteAccept', component: TeamsView },
  ] })
  await router.push(path)
  const view = mount(TeamsView, { global: { plugins: [router], stubs: { BaseDialog: { template: '<div><slot /></div>' } } } })
  cleanup = () => view.unmount()
  await flushPromises()
  const get = (id: string) => view.get(`[data-testid="${id}"]`)
  const has = (id: string) => view.find(`[data-testid="${id}"]`).exists()
  async function click(id: string) {
    await get(id).trigger('click')
    await flushPromises()
  }
  async function submit(id = path === '/teams' ? 'create' : 'save') {
    get(id).element.closest('form')!.dispatchEvent(new Event('submit', { cancelable: true }))
    await flushPromises()
  }
  async function verify() {
    await get('team-password').setValue('fixture-value')
    await get('team-code').setValue('fixture-code')
    await submit('team-confirm')
  }
  return { view, router, get, has, click, submit, verify }
}

describe('teams and invitations', () => {
  it.each([{}, null, { teams_enabled: 'true' }])('requires explicit feature access for deep links %j', async settings => {
    app.fetchPublicSettings.mockResolvedValue(settings)
    const { view } = await render('/teams/9')
    expect(view.find('[role=alert]').exists()).toBe(true)
    expect(api.get).not.toHaveBeenCalled()
  })

  it('discards late listings after disabling teams', async () => {
    let finish!: (result: unknown) => void
    api.get.mockReturnValueOnce(new Promise(done => { finish = done }))
    const { view } = await render()
    app.cachedPublicSettings.teams_enabled = false
    finish({ data: data['/teams'] })
    await flushPromises()
    expect(view.text()).not.toContain('East')
    expect(view.text()).toContain('teams.unavailable')
  })

  it('does not expose a previous user’s membership or a late invite link', async () => {
    let finish!: (result: unknown) => void
    api.post.mockReturnValueOnce(new Promise(done => { finish = done }))
    const { get, submit, view, has } = await render('/teams/9')
    await get('mode').setValue('email')
    await get('target').setValue(email.invitee_email)
    await submit('send')
    auth.user.id = 5
    finish({ data: { invitation: email, token } })
    await flushPromises()
    expect(has('link')).toBe(false)
    expect(view.text()).not.toContain('Local')
    expect(view.text()).toContain('teams.unconfirmed')
  })

  it('only navigates to a new team owned by the caller', async () => {
    const { get, submit, router, view } = await render()
    api.post.mockResolvedValueOnce({ data: { ...team, owner_user_id: 4 } }).mockResolvedValueOnce({ data: team })
    await get('name').setValue(' East ')
    await submit()
    expect(view.text()).toContain('teams.unconfirmed')
    expect(router.currentRoute.value.path).toBe('/teams')
    await submit()
    expect(api.get).toHaveBeenCalledWith('/teams', { transformResponse: readLedger })
    expect(api.post).toHaveBeenCalledWith('/teams', { name: 'East' }, { transformResponse: readLedger })
    expect(router.currentRoute.value.path).toBe('/teams/9')
  })

  it('joins a numeric invitation only for the recipient and requires the original email link', async () => {
    const { has, click, router } = await render()
    expect(has('join-8')).toBe(false)
    api.post.mockResolvedValue({ data: { ...member, role: 'member' } })
    await click('join-7')
    expect(api.post).toHaveBeenCalledWith('/teams/invitations/7/accept', undefined, { transformResponse: readLedger })
    expect(router.currentRoute.value.path).toBe('/teams/9')
  })

  it('confirms a decline against the refreshed invitation list', async () => {
    const { click, has, view } = await render()
    await click('decline-7')
    expect(view.text()).toContain('teams.unconfirmed')
    data['/teams/invitations/mine'] = { items: [email] }
    await click('decline-7')
    expect(api.post).toHaveBeenCalledWith('/teams/invitations/7/decline')
    expect(has('decline-7')).toBe(false)
  })

  it('previews a link, then accepts only on click and rejects a wrong team receipt', async () => {
    const { click, view, router } = await render(`/teams/invite/${token}`)
    expect(api.get).toHaveBeenCalledWith('/teams/invitations/preview', { params: { token } })
    expect(api.post).not.toHaveBeenCalled()
    api.post.mockResolvedValueOnce({ data: { ...member, role: 'member', team_id: 1 } }).mockResolvedValueOnce({ data: { ...member, role: 'member' } })
    await click('join')
    expect(view.text()).toContain('teams.unconfirmed')
    await click('join')
    expect(api.post).toHaveBeenCalledWith('/teams/invitations/accept', { token }, { transformResponse: readLedger })
    expect(router.currentRoute.value.path).toBe('/teams/9')
  })

  it.each([{ valid: false }, { valid: true, already_member: true }])('suppresses acceptance for %j', async state => {
    data['/teams/invitations/preview'] = { ...invite, ...state }
    const { has } = await render(`/teams/invite/${token}`)
    expect(has('join')).toBe(false)
  })

  it('restricts an ordinary member to the roster and skips the manager endpoint', async () => {
    data['/teams/9'] = { ...team, my_role: 'member', owner_user_id: 3 }
    data['/teams/9/members'] = { items: [{ ...member, role: 'member' }] }
    const { has, view } = await render('/teams/9')
    expect(view.text()).toContain('Local')
    expect(has('edit-name')).toBe(false)
    expect(has('invite')).toBe(false)
    expect(api.get).toHaveBeenCalledTimes(2)
  })

  it('prevents an admin from assigning or revoking other admins', async () => {
    data['/teams/9'] = { ...team, my_role: 'admin', owner_user_id: 3 }
    data['/teams/9/members'] = { items: [{ ...member, role: 'admin' }] }
    data['/teams/9/invitations'] = { page: 1, items: [{ ...invite, role: 'admin' }] }
    const { get, has } = await render('/teams/9')
    expect(get('role').findAll('option')).toHaveLength(1)
    expect(has('revoke-7')).toBe(false)
  })

  it('sends only changed profile fields and refreshes after confirmation', async () => {
    const { get, submit } = await render('/teams/9')
    await get('edit-name').setValue('West')
    api.patch.mockResolvedValue({ data: { ...team, name: 'West' } })
    await submit()
    expect(api.patch).toHaveBeenCalledWith('/teams/9', { name: 'West' }, { transformResponse: readLedger })
    expect(app.showSuccess).toHaveBeenCalledOnce()
    expect(app.fetchPublicSettings).toHaveBeenCalledTimes(2)
  })

  it('sends a single-use direct invitation without exposing a link', async () => {
    const { get, submit, has } = await render('/teams/9')
    await get('target').setValue('2')
    expect(get('send').attributes('disabled')).toBeDefined()
    await get('target').setValue('6')
    api.post.mockResolvedValue({ data: { invitation: { ...invite, invitee_user_id: 6 } } })
    await submit('send')
    expect(api.post).toHaveBeenCalledWith('/teams/9/invitations', { invite_type: 'direct', role: 'member', invitee_user_id: 6, max_uses: 1, expires_in_hours: 168 }, { transformResponse: readLedger })
    expect(has('link')).toBe(false)
  })

  it('requests email only by explicit choice and updates queued delivery without losing the link', async () => {
    const { get, submit, has, click } = await render('/teams/9')
    expect(has('send-email')).toBe(false)
    await get('mode').setValue('email')
    expect((get('send-email').element as HTMLInputElement).checked).toBe(false)
    await get('send-email').setValue(true)
    await get('mode').setValue('link')
    expect(has('send-email')).toBe(false)
    await get('mode').setValue('email')
    expect((get('send-email').element as HTMLInputElement).checked).toBe(false)
    await get('target').setValue(email.invitee_email)
    await get('send-email').setValue(true)
    const queued = { ...email, delivery_status: 'queued' }
    api.post.mockResolvedValue({ data: { invitation: queued, token } })
    data['/teams/9/invitations'] = { page: 1, total: 1, items: [queued] }
    await submit('send')
    expect(api.post).toHaveBeenCalledWith('/teams/9/invitations', expect.objectContaining({ send_email: true, invitee_email: email.invitee_email }), { transformResponse: readLedger })
    expect((get('send-email').element as HTMLInputElement).checked).toBe(false)
    expect(get('created-delivery').text()).toBe('teams.delivery.queued')
    data['/teams/9/invitations'] = { page: 1, total: 1, items: [{ ...email, delivery_status: 'submitted' }] }
    await click('refresh-invitations')
    expect(get('created-delivery').text()).toBe('teams.delivery.submitted')
    expect(get('delivery-8').text()).toBe('teams.delivery.submitted')
    expect(has('link')).toBe(true)
  })

  it.each(['limited', 'failed', 'unavailable', 'unknown', undefined, 'unexpected'])('keeps the private link when delivery is %s', async delivery_status => {
    const { get, submit, has } = await render('/teams/9')
    await get('mode').setValue('email')
    await get('target').setValue(email.invitee_email)
    await get('send-email').setValue(true)
    api.post.mockResolvedValue({ data: { invitation: { ...email, delivery_status }, token } })
    await submit('send')
    expect(get('created-delivery').text()).toBe(`teams.delivery.${!delivery_status || delivery_status === 'unexpected' ? 'unknown' : delivery_status}`)
    expect(has('link')).toBe(true)
  })

  it('shows a one-time link and removes it after revoking the invitation', async () => {
    const { get, submit, click, has } = await render('/teams/9')
    await get('mode').setValue('link')
    await get('uses').setValue('2')
    const row = { ...invite, invite_type: 'link', invitee_user_id: undefined, max_uses: 2 }
    api.post.mockResolvedValue({ data: { invitation: row, token } })
    data['/teams/9/invitations'] = { page: 1, items: [row] }
    await submit('send')
    expect(api.post).toHaveBeenCalledWith('/teams/9/invitations', { invite_type: 'link', role: 'member', max_uses: 2, expires_in_hours: 168 }, { transformResponse: readLedger })
    expect((get('link').element as HTMLInputElement).value).toContain(`/teams/invite/${token}`)
    data['/teams/9/invitations'] = { page: 1, items: [{ ...row, status: 'revoked' }] }
    await click('revoke-7')
    expect(api.delete).toHaveBeenCalledWith('/teams/9/invitations/7')
    expect(has('link')).toBe(false)
    expect(has('revoke-7')).toBe(false)
  })

  it('rejects foreign rows when paging sent invitations', async () => {
    data['/teams/9/invitations'] = { page: 1, total: 21, items: [invite] }
    const { view, click, has } = await render('/teams/9')
    data['/teams/9/invitations'] = { page: 2, total: 21, items: [{ ...invite, team_id: 4 }] }
    await click('next')
    expect(api.get).toHaveBeenLastCalledWith('/teams/9/invitations', { transformResponse: readLedger, params: { page: 2, page_size: 20 } })
    expect(view.text()).toContain('teams.unconfirmed')
    expect(has('revoke-7')).toBe(false)
  })
})

const peer = { ...member, user_id: 7, username: 'Peer', role: 'member', quota_limit: '10.00000000', quota_used: '0.00000001' }
const totals = { requests: 1, input_tokens: 12, output_tokens: 15, cache_tokens: 3, total_cost: '999999999.99999999', actual_cost: '0.00000001' }
const dates = { start_date: '2024-01-01', end_date: '2024-12-31' }
const summary = { team_id: 9, ...dates, ...totals, members: [{ ...peer, ...totals }] }
describe('team members and usage', () => {
  beforeEach(() => {
    data['/teams/9/members'] = { items: [member, peer] }
    data['/teams/9/usage/summary'] = summary
  })
  it('preserves the wire decimals in the actual list and usage transformers', async () => {
    const { get, submit } = await render('/teams/9')
    await get('start_date').setValue(dates.start_date)
    await get('end_date').setValue(dates.end_date)
    await submit('summary')
    for (const path of ['/teams/9/members', '/teams/9/usage/summary']) {
      const decode = api.get.mock.calls.find(call => call[0] === path)![1].transformResponse
      expect(decode).toBe(readLedger)
      expect(decode('{"quota_limit":999999999.99999999,"quota_used":0.00000001,"actual_cost":0.00000001,"total_cost":100000000.00000001}')).toEqual({
        quota_limit: '999999999.99999999', quota_used: '0.00000001', actual_cost: '0.00000001', total_cost: '100000000.00000001',
      })
    }
  })
  it.each(['', '-1', ' 0', '1e-8', '01', '0.000000001', '1000000000.00000001'])('rejects %s without rounding', value => {
    expect(teamAmount(value)).toBeNull()
  })
  it('preserves unknown groups and checks the receipt before refreshing a policy', async () => {
    data['/groups/available'] = [{ id: 8, name: 'Text', status: 'active', subscription_type: 'standard' }]
    data['/teams/9/members'] = { items: [member, { ...peer, quota_period: 'lifetime', allowed_group_ids: [11] }] }
    const { get, click, submit, has } = await render('/teams/9')
    await click('manage-7')
    expect(get('member-group-11').attributes('aria-pressed')).toBe('true')
    await click('member-group-8')
    await get('member-period').setValue('monthly')
    const patch = { quota_period: 'monthly', allowed_group_ids: [11, 8] }
    api.patch.mockResolvedValueOnce({ data: { ...peer, ...patch, allowed_group_ids: [8] } })
      .mockResolvedValueOnce({ data: { ...peer, ...patch } })
    await submit('apply-limit')
    expect(api.patch).toHaveBeenCalledWith('/teams/9/members/7', patch, { transformResponse: readLedger })
    expect(app.showSuccess).not.toHaveBeenCalled()
    expect(has('member-period')).toBe(true)
    await submit('apply-limit')
    expect(app.showSuccess).toHaveBeenCalledOnce()
  })
  it('only removes a member restriction after explicitly clearing the last group', async () => {
    data['/groups/available'] = []
    data['/teams/9/members'] = { items: [member, { ...peer, quota_period: 'monthly', allowed_group_ids: [8] }] }
    const { click, submit, get } = await render('/teams/9')
    await click('manage-7')
    await click('member-group-8')
    expect(get('quota-form').text()).toContain('teams.clearGroups')
    api.patch.mockResolvedValue({ data: { ...peer, quota_period: 'monthly', allowed_group_ids: [] } })
    await submit('apply-limit')
    expect(api.patch).toHaveBeenCalledWith('/teams/9/members/7', { allowed_group_ids: [] }, { transformResponse: readLedger })
  })
  it('sends an exact initial policy and withholds links on a mismatched receipt', async () => {
    data['/teams/9'] = { ...team, my_quota_period: 'lifetime', my_allowed_group_ids: [] }
    data['/groups/available'] = [{ id: 8, name: 'Text', status: 'active', subscription_type: 'standard' }]
    const { get, click, submit, has } = await render('/teams/9')
    await get('mode').setValue('link')
    await get('invite-limit').setValue('0.000000001')
    expect(get('send').attributes('disabled')).toBeDefined()
    await get('invite-limit').setValue('999999999.99999999')
    await get('invite-period').setValue('monthly')
    await click('invite-group-8')
    const policy = { quota_limit: '999999999.99999999', quota_period: 'monthly', allowed_group_ids: [8] }
    const row = { ...invite, ...policy, invite_type: 'link', invitee_user_id: undefined }
    api.post.mockResolvedValueOnce({ data: { invitation: { ...row, quota_period: 'lifetime' }, token } })
      .mockResolvedValueOnce({ data: { invitation: row, token } })
    await submit('send')
    expect(api.post).toHaveBeenCalledWith('/teams/9/invitations', expect.objectContaining(policy), { transformResponse: readLedger })
    expect(has('link')).toBe(false)
    await submit('send')
    expect(has('link')).toBe(true)
    expect((get('invite-limit').element as HTMLInputElement).value).toBe('0')
  })
  it('allows only quota controls for the owner and verifies the exact receipt', async () => {
    const { click, get, has, submit, view } = await render('/teams/9')
    expect(has('leave')).toBe(false)
    await click('manage-2')
    for (const id of ['change-role', 'change-status', 'remove']) expect(has(id)).toBe(false)
    await get('quota').setValue('0.000000001')
    await submit('apply-limit')
    expect(api.patch).not.toHaveBeenCalled()
    const quota_limit = '999999999.99999999'
    await get('quota').setValue(quota_limit)
    api.patch.mockResolvedValueOnce({ data: { ...member, quota_limit: '1000000000' } }).mockResolvedValueOnce({ data: { ...member, quota_limit } })
    await submit('apply-limit')
    expect(view.text()).toContain('teams.unconfirmed')
    expect(app.showSuccess).not.toHaveBeenCalled()
    await submit('apply-limit')
    expect(api.patch).toHaveBeenCalledWith('/teams/9/members/2', { quota_limit }, { transformResponse: readLedger })
    expect(app.showSuccess).toHaveBeenCalledOnce()
  })
  it('limits admins to managing members and separates quota reset from quota updates', async () => {
    data['/teams/9'] = { ...team, my_role: 'admin', owner_user_id: 3 }
    data['/teams/9/members'] = { items: [{ ...member, role: 'admin' }, { ...member, user_id: 3 }, { ...member, role: 'admin', user_id: 5 }, peer] }
    const { get, click, has } = await render('/teams/9')
    for (const id of [2,3,5]) expect(has(`manage-${id}`)).toBe(false)
    await click('manage-7')
    expect(has('change-role')).toBe(false)
    await get('quota').setValue('0')
    await click('reset')
    await click('cancel')
    expect(api.post).not.toHaveBeenCalled()
    api.post.mockResolvedValue({ data: { ...peer, quota_used: '0.00000000' } })
    await click('reset')
    await click('confirm')
    expect(api.post).toHaveBeenCalledWith('/teams/9/members/7/reset-quota', undefined, { transformResponse: readLedger })
    expect(api.patch).not.toHaveBeenCalled()
    expect(app.showSuccess).toHaveBeenCalledOnce()
  })
  it.each([['change-status', 'status', 'suspended'], ['change-role', 'role', 'admin']])('confirms only the intended %s field', async (button, key, value) => {
    const { click } = await render('/teams/9')
    await click('manage-7')
    await click(button)
    expect(api.patch).not.toHaveBeenCalled()
    api.patch.mockResolvedValue({ data: { ...peer, [key]: value } })
    await click('confirm')
    expect(api.patch).toHaveBeenCalledWith('/teams/9/members/7', { [key]: value }, { transformResponse: readLedger })
    expect(app.showSuccess).toHaveBeenCalledOnce()
  })
  it('leaves the member in place on unsettled charges, then refreshes after removal', async () => {
    const { click, view, has } = await render('/teams/9')
    await click('manage-7')
    api.delete.mockRejectedValueOnce({ status: 409, reason: 'TEAM_MEMBER_BUSY' }).mockResolvedValueOnce({ data: { message: 'Removed' } })
    await click('remove')
    await click('confirm')
    expect(view.text()).toContain('teams.unsettled')
    expect(has('member-7')).toBe(true)
    data['/teams/9/members'] = { items: [member] }
    await click('remove')
    await click('confirm')
    expect(api.delete).toHaveBeenCalledWith('/teams/9/members/7')
    expect(has('member-7')).toBe(false)
  })
  it('hides peer quota, blocks peer usage and returns to the list after leaving', async () => {
    data['/teams/9'] = { ...team, my_role: 'member', owner_user_id: 3 }
    data['/teams/9/members'] = { items: [{ ...member, role: 'member' }, peer] }
    const { click, get, has, view, router, submit } = await render('/teams/9')
    expect(has('manage-7') || has('details')).toBe(false)
    expect(get('member-7').text()).not.toContain(peer.quota_used)
    await get('start_date').setValue(dates.start_date)
    await get('end_date').setValue(dates.end_date)
    await submit('summary')
    expect(view.text()).toContain('teams.unconfirmed')
    expect(has('usage-results')).toBe(false)
    api.post.mockResolvedValue({ data: { message: 'Left' } })
    await click('leave')
    await click('confirm')
    expect(api.post).toHaveBeenCalledWith('/teams/9/leave')
    expect(router.currentRoute.value.path).toBe('/teams')
  })
  it('enforces 366 inclusive UTC days and replaces the complete snapshot on details-only queries', async () => {
    const { get, click, has, submit } = await render('/teams/9')
    await get('start_date').setValue(dates.start_date)
    await get('end_date').setValue('2025-01-01')
    await submit('summary')
    expect(api.get).toHaveBeenCalledTimes(3)
    await get('end_date').setValue(dates.end_date)
    await submit('summary')
    expect(api.get).toHaveBeenLastCalledWith('/teams/9/usage/summary', { params: dates, transformResponse: readLedger })
    expect(get('usage-results').text()).toContain(totals.total_cost)
    expect(get('usage-results').text()).toContain('teams.total')
    data['/teams/9/usage/members'] = { items: [{ ...peer, ...totals, status: 'removed' }] }
    await click('details')
    expect(get('usage-results').text()).toContain('teams.removed')
    expect(get('usage-results').text()).not.toContain('Peer')
    expect(get('usage-results').find('tbody').text()).not.toContain('teams.total')
    expect(get('usage-results').findAll('tbody tr')).toHaveLength(1)
    await get('end_date').setValue('2023-12-31')
    expect(has('usage-results')).toBe(false)
    expect(get('summary').attributes('disabled')).toBeDefined()
  })
  it('discards stale usage after a user change', async () => {
    const { get, has, submit } = await render('/teams/9')
    await get('start_date').setValue(dates.start_date)
    await get('end_date').setValue(dates.end_date)
    let finish!: (result: unknown) => void
    api.get.mockReturnValueOnce(new Promise(done => { finish = done }))
    await submit('summary')
    auth.user.id = 5
    finish({ data: summary })
    await flushPromises()
    expect(has('usage-results')).toBe(false)
  })
})

const entry = { id: 3, team_id: 9, actor_user_id: 2, action: 'deposit', amount: '0.00000001', team_balance_after: '1.00000001', user_balance_after: '0.99999999' }
const wallet = { team_balance: entry.team_balance_after, user_balance: entry.user_balance_after }
const keyRow = { id: 4, team_id: 9, user_id: 2, name: 'Office', group_id: 8, status: 'active', quota: 0.00000001, quota_used: 0, concurrency_limit: 0, rate_limit_5h: 0, rate_limit_1d: 0, rate_limit_7d: 0, key: '' }
const keyList = '/teams/9/api-keys'
const storage = 'team-transfer:2:9'
describe('team wallet, ownership and keys', () => {
  beforeEach(() => {
    data['/teams/9/members'] = { items: [member, peer] }
    data[keyList] = { items: [keyRow], total: 1 }
    data['/groups/available'] = [
      { id: 8, status: 'active', subscription_type: 'standard' },
      { id: 9, status: 'active', subscription_type: 'subscription' },
      { id: 10, status: 'inactive', subscription_type: 'standard' },
    ]
  })
  const previewPath = '/teams/9/wallet/deposit/preview'
  const waiting = { balance: '999999999.00000005', pending_debits: '0.00000001', frozen_balance: '0.00000000',
    reserved_amount: '0.00000003', available: '0.00000000', waiting_limit: '999999999.00000001',
    active_requests: 2, waiting_requests: 2, review_requests: 0, frozen_mismatch: false }
  it('uses precise preview limits and opts into waiting only on explicit confirmation', async () => {
    const parsed = readLedger('{"available":0.00000001,"waiting_limit":999999999.00000001,"pending_debits":0.00000002,"reserved_amount":0.00000003}', {})
    expect(parsed).toEqual({ available: '0.00000001', waiting_limit: '999999999.00000001', pending_debits: '0.00000002', reserved_amount: '0.00000003' })
    data[previewPath] = waiting
    const { get, has, click, submit, verify } = await render('/teams/9')
    expect(api.get.mock.calls.some(([path]) => path === previewPath)).toBe(false)
    await click('deposit-preview')
    expect(api.get).toHaveBeenCalledWith(previewPath, { transformResponse: readLedger })
    expect(get('deposit-summary').text()).toContain(waiting.waiting_limit)
    expect(get('deposit-summary').text()).toContain(`teams.remainingReserve ${waiting.reserved_amount} USD`)
    await get('amount').setValue(waiting.waiting_limit)
    expect(get('transfer').attributes('disabled')).toBeDefined()
    await get('deposit-wait').setValue(true)
    expect(get('transfer').attributes('disabled')).toBeUndefined()
    await get('amount').setValue(waiting.balance)
    expect(get('transfer').attributes('disabled')).toBeDefined()
    await get('amount').setValue(entry.amount)
    await submit('transfer')
    expect(api.post).not.toHaveBeenCalled()
    api.post.mockRejectedValueOnce(new Error('timeout'))
    await verify()
    expect(api.post.mock.calls[0][1].wait_for_settlement).toBe(true)
    expect(has('deposit-summary')).toBe(false)
    const saved = JSON.parse(sessionStorage.getItem(storage)!)
    expect(saved).toEqual({ action: 'deposit', amount: entry.amount, ref_id: expect.any(String) })
    data[previewPath] = { ...waiting, waiting_limit: undefined, waiting_requests: 0, review_requests: 1 }
    await click('deposit-preview')
    expect(has('deposit-wait')).toBe(false)
    api.post.mockResolvedValueOnce({ data: { ...wallet, ledger: { ...entry, ref_id: saved.ref_id }, idempotent_replay: true } })
    await submit('transfer')
    await verify()
    expect(api.post.mock.calls[1][1]).not.toHaveProperty('wait_for_settlement')
    expect(get('receipt').text()).toContain('teams.replayed')
  })
  it('clears stale choices, rejects malformed previews and never sends a wait on withdrawals', async () => {
    data[previewPath] = waiting
    const { get, has, click, view, submit, verify } = await render('/teams/9')
    await click('deposit-preview')
    await get('deposit-wait').setValue(true)
    await click('deposit-preview')
    expect((get('deposit-wait').element as HTMLInputElement).checked).toBe(false)
    data[previewPath] = { ...waiting, reserved_amount: '-0.00000001' }
    await click('deposit-preview')
    expect(has('deposit-summary')).toBe(false)
    data[previewPath] = { ...waiting, available: '1.000000001' }
    await click('deposit-preview')
    expect(has('deposit-summary')).toBe(false)
    expect(view.text()).toContain('teams.unconfirmed')
    data[previewPath] = { ...waiting, frozen_mismatch: true, waiting_requests: 0, waiting_limit: undefined }
    await click('deposit-preview')
    await get('amount').setValue(entry.amount)
    expect(get('deposit-summary').text()).toContain('teams.depositBlocked')
    expect(has('deposit-wait')).toBe(false)
    expect(get('transfer').attributes('disabled')).toBeDefined()
    data[previewPath] = waiting
    await click('deposit-preview')
    await get('deposit-wait').setValue(true)
    await get('direction').setValue('withdraw')
    expect(has('deposit-preview') || has('deposit-summary')).toBe(false)
    api.post.mockRejectedValueOnce(new Error('timeout'))
    await submit('transfer')
    await verify()
    expect(api.post.mock.calls[0][1]).not.toHaveProperty('wait_for_settlement')
  })
  it('blocks new payments and ownership changes when the saved operation is unreadable', async () => {
    sessionStorage.setItem(storage, '{')
    const { view, get, click } = await render('/teams/9')
    await get('amount').setValue('1')
    await get('recipient').setValue('7')
    await click('ledger')
    expect(view.text()).toContain('teams.storageError')
    for (const id of ['transfer', 'dissolve', 'handover']) expect(get(id).attributes('disabled')).toBeDefined()
    await click('clear-transfer')
    await click('confirm')
    expect(sessionStorage.getItem(storage)).toBeNull()
    expect(get('dissolve').attributes('disabled')).toBeUndefined()
    expect(api.post).not.toHaveBeenCalled()
  })
  it('keeps a confirmed receipt and refreshes the balance when clearing storage fails', async () => {
    const { view, get, has, submit, verify, click } = await render('/teams/9')
    api.post.mockImplementation(async (_, body) => ({ data: { ...wallet, ledger: { ...entry, ref_id: body.ref_id } } }))
    await get('amount').setValue(entry.amount)
    await submit('transfer')
    const remove = vi.spyOn(Storage.prototype, 'removeItem').mockImplementationOnce(() => { throw new Error('denied') })
    try { await verify() } finally { remove.mockRestore() }
    expect(has('receipt')).toBe(true)
    expect(auth.refreshUser).toHaveBeenCalledOnce()
    expect(view.text()).toContain('teams.storageError')
    expect(get('transfer').attributes('disabled')).toBeDefined()
    await click('clear-transfer')
    await click('confirm')
    expect(sessionStorage.getItem(storage)).toBeNull()
    expect(api.post).toHaveBeenCalledOnce()
  })
  it('rejects an invalid transaction balance and keeps the operation for reconciliation', async () => {
    const { get, has, submit, verify } = await render('/teams/9')
    await get('amount').setValue(entry.amount)
    api.post.mockImplementation(async (_, body) => ({ data: { ...wallet, team_balance: '1.000000001',
      ledger: { ...entry, ref_id: body.ref_id, team_balance_after: '1.000000001' } } }))
    await submit('transfer')
    await verify()
    expect(has('receipt')).toBe(false)
    expect(has('pending-transfer')).toBe(true)
    expect(auth.refreshUser).not.toHaveBeenCalled()
  })
  it('reuses only the pending transfer reference through timeout, remount and replay', async () => {
    const { get, submit, verify, click, has } = await render('/teams/9')
    await get('amount').setValue(entry.amount)
    api.post.mockRejectedValueOnce(new Error('timeout'))
    await submit('transfer')
    await verify()
    const pending = JSON.parse(sessionStorage.getItem(storage)!)
    expect(pending).toEqual({ action: 'deposit', amount: entry.amount, ref_id: expect.any(String) })
    expect(has('team-password')).toBe(false)
    await click('refresh')
    expect(get('amount').attributes('disabled')).toBeDefined()
    api.post.mockResolvedValueOnce({ data: { ...wallet, ledger: { ...entry, ref_id: 'different' } } })
    await submit('transfer')
    await verify()
    expect(has('receipt')).toBe(false)
    api.post.mockResolvedValueOnce({ data: { ...wallet, ledger: { ...entry, ref_id: pending.ref_id }, idempotent_replay: true } })
    await submit('transfer')
    await verify()
    expect(api.post.mock.calls.map(call => call[1].ref_id)).toEqual(Array(3).fill(pending.ref_id))
    expect(api.post).toHaveBeenCalledWith('/teams/9/wallet/deposit', { amount: entry.amount, password: 'fixture-value', verification: { code: 'fixture-code' }, ref_id: pending.ref_id }, { transformResponse: readLedger })
    expect(get('receipt').text()).toContain('teams.replayed')
    expect(sessionStorage.getItem(storage)).toBeNull()
    expect(auth.refreshUser).toHaveBeenCalledOnce()
  })
  it('requires a negative withdrawal entry and clears only after explicit review', async () => {
    const { get, submit, verify, click, has } = await render('/teams/9')
    await get('direction').setValue('withdraw')
    await get('amount').setValue(entry.amount)
    api.post.mockImplementation(async (_, body) => ({ data: { ...wallet, ledger: { ...entry, ref_id: body.ref_id, action: 'withdraw' } } }))
    await submit('transfer')
    await verify()
    expect(has('receipt')).toBe(false)
    await click('clear-transfer')
    await click('cancel')
    expect(has('pending-transfer')).toBe(true)
    await click('clear-transfer')
    await click('confirm')
    expect(sessionStorage.getItem(storage)).toBeNull()
  })
  it('hides other personal balances and rejects cross-team ledger responses', async () => {
    data['/teams/9/wallet/ledger'] = { page: 1, items: [{ ...entry, actor_user_id: 3 }] }
    const { click, get, has } = await render('/teams/9')
    await click('ledger')
    expect(get('entry').text()).not.toContain(entry.user_balance_after)
    data['/teams/9/wallet/ledger'] = { page: 1, items: [{ ...entry, team_id: 2 }] }
    await click('ledger')
    expect(has('entry')).toBe(false)
  })
  it('updates owner-only capacity, preserves exact limits and explicitly clears the prior budget', async () => {
    data['/teams/9'] = { ...team, daily_limit_usd: '10.00000000' }
    const { get, submit, click } = await render('/teams/9')
    await get('max_api_keys').setValue('10001')
    await submit('save-budget')
    expect(api.patch).not.toHaveBeenCalled()
    await get('max_api_keys').setValue('5')
    await get('daily_limit_usd').setValue('')
    await get('monthly_limit_usd').setValue('999999999.99999999')
    const updated = { ...team, max_api_keys: 5, monthly_limit_usd: '999999999.99999999' }
    api.patch.mockResolvedValueOnce({ data: updated })
    await submit('save-budget')
    expect(api.patch).toHaveBeenCalledWith('/teams/9', { max_api_keys: 5, clear_daily_limit: true, monthly_limit_usd: updated.monthly_limit_usd }, { transformResponse: readLedger })
    expect(app.showSuccess).toHaveBeenCalledOnce()
    await click('pause-team')
    await click('cancel')
    expect(api.patch).toHaveBeenCalledOnce()
  })
  it('confirms pause and resume separately and reloads the available actions', async () => {
    const { click, has, view } = await render('/teams/9')
    await click('pause-team')
    expect(api.patch).not.toHaveBeenCalled()
    const paused = { ...team, status: 'disabled', paused_by_owner: true }
    data['/teams/9'] = paused
    api.patch.mockResolvedValueOnce({ data: paused })
    await click('confirm')
    expect(api.patch).toHaveBeenLastCalledWith('/teams/9', { status: 'disabled' }, { transformResponse: readLedger })
    expect(view.text()).toContain('teams.status.ownerPaused')
    expect(has('budgets') || has('load-keys') || has('edit-name')).toBe(false)
    await click('resume-team')
    await click('cancel')
    expect(api.patch).toHaveBeenCalledOnce()
    await click('resume-team')
    data['/teams/9'] = team
    api.patch.mockResolvedValueOnce({ data: team })
    await click('confirm')
    expect(api.patch).toHaveBeenLastCalledWith('/teams/9', { status: 'active' }, { transformResponse: readLedger })
    expect(app.showSuccess).toHaveBeenCalledTimes(2)
    expect(has('pause-team')).toBe(true)
    expect(has('resume-team')).toBe(false)
  })
  it.each([false, undefined, 'true'])('does not offer recovery without an explicit owner pause (%s)', async flag => {
    data['/teams/9'] = { ...team, status: 'disabled', paused_by_owner: flag }
    const { has } = await render('/teams/9')
    expect(has('resume-team') || has('pause-team')).toBe(false)
  })
  it('does not offer a reversible pause on older nodes', async () => {
    data['/teams/9'] = { ...team, paused_by_owner: undefined }
    const { has } = await render('/teams/9')
    expect(has('pause-team')).toBe(false)
    expect(has('budgets')).toBe(true)
  })
  it('shows the owner pause in the list but prevents administrators from resuming', async () => {
    const paused = { ...team, my_role: 'admin', owner_user_id: 7, status: 'disabled', paused_by_owner: true }
    data['/teams'] = { items: [paused] }
    data['/teams/9'] = paused
    data['/teams/9/members'] = { items: [{ ...member, role: 'admin' }, { ...peer, role: 'owner' }] }
    const { get, has, router } = await render()
    expect(get('team-9').text()).toContain('teams.status.ownerPaused')
    await router.push('/teams/9')
    await flushPromises()
    expect(has('resume-team')).toBe(false)
    expect(has('ledger')).toBe(true)
  })
  it.each([true, false])('rejects inconsistent pause receipts (resume=%s)', async resume => {
    const paused = { ...team, status: 'disabled', paused_by_owner: true }
    data['/teams/9'] = resume ? paused : team
    const { click, view } = await render('/teams/9')
    await click(resume ? 'resume-team' : 'pause-team')
    api.patch.mockResolvedValueOnce({ data: { ...(resume ? team : paused), paused_by_owner: resume } })
    await click('confirm')
    expect(app.showSuccess).not.toHaveBeenCalled()
    expect(view.text()).toContain('teams.unconfirmed')
  })
  it('limits handover to active peers, verifies the new owner and reloads permissions', async () => {
    data['/teams/9/members'] = { items: [member, peer, { ...peer, user_id: 8, status: 'suspended' }] }
    const { get, click, verify, has } = await render('/teams/9')
    expect(get('recipient').findAll('option')).toHaveLength(2)
    await get('recipient').setValue('7')
    await click('handover')
    const transferred = { ...team, my_role: 'admin', owner_user_id: 7 }
    data['/teams/9'] = transferred
    data['/teams/9/members'] = { items: [{ ...member, role: 'admin' }, { ...peer, role: 'owner' }] }
    api.post.mockResolvedValue({ data: transferred })
    await verify()
    expect(api.post).toHaveBeenCalledWith('/teams/9/transfer-ownership', expect.objectContaining({ target_user_id: 7 }), { transformResponse: readLedger })
    expect(has('ownership') || has('budgets')).toBe(false)
    expect(get('direction').findAll('option')).toHaveLength(1)
  })
  it('allows dissolution of a disabled team only after password confirmation and checks the refund', async () => {
    data['/teams/9'] = { ...team, status: 'disabled' }
    const { has, click, verify, router } = await render('/teams/9')
    expect(has('load-keys') || has('manage-7') || has('handover')).toBe(false)
    await click('dissolve')
    expect(api.delete).not.toHaveBeenCalled()
    api.delete.mockResolvedValue({ data: { team_id: 9, owner_user_id: 2, refunded_amount: '1.00000001', owner_balance: '9' } })
    await verify()
    expect(api.delete).toHaveBeenCalledWith('/teams/9', { data: { password: 'fixture-value', verification: { code: 'fixture-code' } }, transformResponse: readLedger })
    expect(router.currentRoute.value.path).toBe('/teams')
    expect(app.showSuccess).toHaveBeenCalledWith('teams.refund 1.00000001 USD')
  })
  it.each([
    ['quota', '[data-testid="quota"]', '40.01'],
    ['rate_limit_5h', '[data-testid="rate_limit_5h"]', '0.00000001'],
    ['rate_limit_1d', '[data-testid="rate_limit_1d"]', '20'],
    ['rate_limit_7d', '[data-testid="rate_limit_7d"]', '40'],
    ['concurrency_limit', 'input[type=number]', '5'],
    ['expires_at', 'input[type=datetime-local]', '2032-06-01T19:02'],
    ['ip_whitelist', 'textarea', '192.0.2.12'],
  ])('retains the draft when the server ignores %s', async (field, selector, value) => {
    const { get, click, submit, view, has } = await render('/teams/9')
    await click('load-keys')
    await click('edit-4')
    const form = get('save-key').element.closest('form')!
    const input = form.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector)!
    input.value = value
    input.dispatchEvent(new Event('input'))
    await flushPromises()
    api.put.mockResolvedValue({ data: keyRow })
    await submit('save-key')
    expect(api.put.mock.calls[0][1]).toHaveProperty(field)
    expect(view.text()).toContain('teams.unconfirmed')
    expect(has('save-key')).toBe(true)
    expect(input.value).toBe(value)
  })
  it('rejects non-round-trippable key limits and accepts exact decimals and escaped names', async () => {
    data[keyList] = { items: [{ ...keyRow, name: 'R&amp;D' }], total: 1 }
    const { get, click, submit, has } = await render('/teams/9')
    await click('load-keys')
    await click('edit-4')
    expect((get('key-name').element as HTMLInputElement).value).toBe('R&D')
    await get('quota').setValue('999999999.99999999')
    expect(get('save-key').attributes('disabled')).toBeDefined()
    await get('quota').setValue('0.10000000')
    await get('key-name').setValue('A & B')
    api.put.mockResolvedValue({ data: { ...keyRow, name: 'A &amp; B', quota: 0.1 } })
    await submit('save-key')
    expect(api.put).toHaveBeenCalledWith(`${keyList}/4`, { name: 'A & B', quota: '0.10000000' })
    expect(has('save-key')).toBe(false)
  })
  it('keeps member keys read-only and rejects keys outside the caller scope', async () => {
    data['/teams/9'] = { ...team, my_role: 'member', owner_user_id: 3 }
    data['/teams/9/members'] = { items: [{ ...member, role: 'member' }] }
    const { click, has } = await render('/teams/9')
    await click('load-keys')
    expect(has('key-4')).toBe(true)
    for (const id of ['new-key', 'toggle-4', 'edit-4', 'ledger', 'transfer', 'dissolve']) expect(has(id)).toBe(false)
    data[keyList] = { items: [{ ...keyRow, user_id: 5 }], total: 1 }
    await click('load-keys')
    expect(has('key-4')).toBe(false)
  })
  it('intersects personal standard groups with the team member restriction', async () => {
    data['/teams/9'] = { ...team, my_quota_period: 'monthly', my_allowed_group_ids: [12, 9] }
    data['/groups/available'] = [...data['/groups/available'] as object[], { id: 12, name: 'Allowed', status: 'active', subscription_type: 'standard' }]
    const { click, get } = await render('/teams/9')
    await click('load-keys')
    await click('new-key')
    expect(get('key-group').findAll('option').map(item => item.attributes('value'))).toEqual(['0', '12'])
  })
  it('offers only active standard groups, shows a new key once and suppresses foreign rotations', async () => {
    const { click, get, has, submit, verify } = await render('/teams/9')
    await click('load-keys')
    await click('new-key')
    expect(get('key-group').findAll('option')).toHaveLength(2)
    await get('key-name').setValue(keyRow.name)
    await get('key-group').setValue('8')
    await get('quota').setValue('0.00000001')
    const key = `tk_${'b'.repeat(64)}`
    api.post.mockResolvedValue({ data: { ...keyRow, key } })
    await submit('save-key')
    await verify()
    expect(api.post).toHaveBeenCalledWith(keyList, expect.objectContaining({ group_id: 8, quota: '0.00000001' }))
    expect(has('issued')).toBe(true)
    await click('hide-key')
    await click('rotate-4')
    api.put.mockResolvedValue({ data: { ...keyRow, key, team_id: 4 } })
    await verify()
    expect(has('issued')).toBe(false)
    expect(api.put).toHaveBeenCalledWith(`${keyList}/4`, expect.objectContaining({ regenerate_key: true }))
  })
  it('edits only changed fields and confirms deletion against the list', async () => {
    const { click, get, submit, has } = await render('/teams/9')
    await click('load-keys')
    await click('edit-4')
    expect(has('key-group')).toBe(false)
    await get('key-name').setValue('Updated')
    api.put.mockResolvedValue({ data: { ...keyRow, name: 'Updated' } })
    await submit('save-key')
    expect(api.put).toHaveBeenCalledWith(`${keyList}/4`, { name: 'Updated' })
    await click('delete-4')
    data[keyList] = { items: [], total: 0 }
    api.delete.mockResolvedValue({ data: { deleted: true } })
    await click('confirm')
    expect(api.delete).toHaveBeenCalledWith(`${keyList}/4`)
    expect(has('key-4')).toBe(false)
  })
})


describe('team access requests and activity', () => {
  const path = '/teams/9/requests'
  const policy = { my_quota_period: 'monthly', my_allowed_group_ids: [8] }
  const row = { id: 11, team_id: 9, user_id: 2, kind: 'key', key_name: 'build', group_id: 8, reason: 'restricted', status: 'approved', can_claim: true, can_cancel: true, can_review: false, expires_at: '2027-01-02T00:00:00Z' }
  const page = { page: 1, pages: 1, total: 1, my_pending: 0, ready_to_claim: 1, pending_review: 0, items: [row] }
  const key = { team_id: 9, user_id: 2, id: 17, group_id: 8, name: 'build', key: `tk_${'d'.repeat(64)}` }
  function asMember() {
    data['/teams/9'] = { ...team, ...policy, owner_user_id: 3, my_role: 'member' }
    data['/teams/9/members'] = { items: [{ ...member, role: 'member', quota_limit: '999999999.00000001', quota_period: 'monthly', allowed_group_ids: [8] }] }
    data[path] = page
    data['/groups/available'] = [8, 9].map(id => ({ id, name: `Group ${id}`, status: 'active', subscription_type: 'standard' }))
  }
  it('submits an exact increase and restricts the key application to allowed groups', async () => {
    asMember()
    data[path] = { ...page, ready_to_claim: 0, total: 0, items: [] }
    const { click, submit, has, get } = await render('/teams/9')
    expect(has('load-activity')).toBe(false)
    expect(has('request-key')).toBe(false)
    await click('load-requests')
    await click('request-quota')
    await get('request-reason').setValue('capacity')
    for (const amount of ['999999999.00000001', '999999999.000000009', '0']) {
      await get('requested-quota').setValue(amount)
      await submit('submit-request')
    }
    expect(api.post).not.toHaveBeenCalled()
    api.post.mockResolvedValue({ data: { id: 7 } })
    await get('requested-quota').setValue('999999999.00000002')
    await submit('submit-request')
    expect(api.post).toHaveBeenCalledWith(path, { kind: 'quota', requested_quota: '999999999.00000002', reason: 'capacity' })
    await click('request-key')
    expect(get('requested-group').text()).not.toContain('Group 9')
    await get('requested-name').setValue('build')
    await get('requested-group').setValue('8')
    await get('request-reason').setValue('test')
    await submit('submit-request')
    expect(api.post).toHaveBeenLastCalledWith(path, { kind: 'key', key_name: 'build', group_id: 8, reason: 'test' })
  })
  it('claims only the approved key, keeps it after a failed reload and clears it on close', async () => {
    asMember()
    const { click, has, verify, get } = await render('/teams/9')
    await click('load-requests')
    await click('claim-11')
    api.post.mockResolvedValueOnce({ data: key })
    api.get.mockRejectedValueOnce(new Error('offline'))
    await verify()
    expect(api.post).toHaveBeenCalledWith(`${path}/11/claim`, { password: 'fixture-value', verification: { code: 'fixture-code' } })
    expect((get('issued').element as HTMLInputElement).value).toBe(key.key)
    expect(has('team-password')).toBe(false)
    await click('hide-key')
    expect(has('issued')).toBe(false)
  })
  it.each([{ id: 0 }, { id: 1.5 }, { team_id: 8 }, { user_id: 8 }, { group_id: 9 }, { name: 'wrong' }, { key: 'bad' }])('discards mismatched key receipts %o', async patch => {
    asMember()
    const { click, verify, has, view } = await render('/teams/9')
    await click('load-requests')
    await click('claim-11')
    api.post.mockResolvedValueOnce({ data: { ...key, ...patch } })
    await verify()
    expect(view.text()).toContain('teams.unconfirmed')
    expect(has('issued')).toBe(false)
  })
  it('hides cross-team and peer requests and allows cancellation by the applicant', async () => {
    asMember()
    const { click, submit, view } = await render('/teams/9')
    for (const patch of [{ team_id: 8 }, { user_id: 8 }, { can_review: true }, { group_id: 0 }]) {
      data[path] = { ...page, items: [{ ...row, ...patch }] }
      await click('load-requests')
      expect(view.text()).not.toContain('restricted')
    }
    data[path] = page
    await click('load-requests')
    await click('cancel-11')
    api.post.mockResolvedValueOnce({ data: { id: 11 } })
    await submit('confirm-decision')
    expect(api.post).toHaveBeenCalledWith(`${path}/11/decision`, { action: 'cancel', note: '' })
  })
  it('preserves the last decimal digit of quota changes in the activity ledger', () => {
    const data = readLedger('{"details":{"previous_quota":999999999.00000001,"quota":999999999.00000002}}', {})
    expect(data.details).toEqual({ previous_quota: '999999999.00000001', quota: '999999999.00000002' })
  })
  it('requires a rejection note and loads activity with the attention summary on demand', async () => {
    data['/teams/9'] = { ...team, ...policy }
    data[path] = { ...page, items: [{ ...row, user_id: 7, status: 'pending', can_claim: false, can_cancel: false, can_review: true }] }
    data['/teams/9/activity'] = { page: 1, total: 1, items: [{ id: 81, action: 'request_created', actor_id: 7, details: { kind: 'key' }, created_at: '2026-12-01T00:00:00Z' }] }
    data['/teams/9/attention'] = { pending_invitations: 2, near_limit: [{ user_id: 7, username: 'Peer', used: '900000000.00000001', limit: '999999999.00000001' }] }
    const { click, submit, get, has, view } = await render('/teams/9')
    await click('load-requests')
    expect(has('request-key')).toBe(false)
    await click('reject-11')
    await submit('confirm-decision')
    expect(api.post).not.toHaveBeenCalled()
    await get('decision-note').setValue('review later')
    api.post.mockResolvedValue({ data: { id: 11 } })
    await submit('confirm-decision')
    expect(api.post).toHaveBeenCalledWith(`${path}/11/decision`, { action: 'reject', note: 'review later' })
    await click('approve-11')
    await submit('confirm-decision')
    expect(api.post).toHaveBeenLastCalledWith(`${path}/11/decision`, { action: 'approve', note: '' })
    await click('load-activity')
    expect(view.text()).toContain('teams.events.request_created')
    expect(view.text()).toContain('Peer #7 · 900000000.00000001 / 999999999.00000001')
  })
})
