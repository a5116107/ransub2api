import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import TeamsView from '../TeamsView.vue'

const { api, app, auth } = await vi.hoisted(async () => {
  const { reactive } = await import('vue')
  return {
    api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() },
    app: reactive({ fetchPublicSettings: vi.fn(), showSuccess: vi.fn(), cachedPublicSettings: { teams_enabled: true } }),
    auth: reactive({ user: { id: 2 }, isSimpleMode: false }),
  }
})
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => app }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('vue-i18n', async original => ({
  ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<div><slot /></div>' } }))

const token = `tinv_${'a'.repeat(48)}`
const team = { id: 9, name: 'East', description: 'Design', status: 'active', owner_user_id: 2, my_role: 'owner', my_status: 'active', allow_member_key_creation: false }
const member = { team_id: 9, user_id: 2, role: 'owner', username: 'Local', status: 'active' }
const invite = { id: 7, invitee_user_id: 2, role: 'member', invite_type: 'direct', team_id: 9, team_name: 'East', status: 'pending', expires_at: '2027-01-01T00:00:00Z' }
const email = { ...invite, id: 8, invitee_user_id: undefined, invitee_email: 'local@example.invalid' }
let data: Record<string, unknown>
let cleanup: () => void
beforeEach(() => {
  vi.resetAllMocks()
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
  const view = mount(TeamsView, { global: { plugins: [router] } })
  cleanup = () => view.unmount()
  await flushPromises()
  const get = (id: string) => view.get(`[data-testid="${id}"]`)
  const has = (id: string) => view.find(`[data-testid="${id}"]`).exists()
  async function click(id: string) {
    await get(id).trigger('click')
    await flushPromises()
  }
  async function submit(index = 0) {
    await view.findAll('form')[index].trigger('submit')
    await flushPromises()
  }
  return { view, router, get, has, click, submit }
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
    await submit(1)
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
    expect(api.post).toHaveBeenCalledWith('/teams', { name: 'East' })
    expect(router.currentRoute.value.path).toBe('/teams/9')
  })

  it('joins a numeric invitation only for the recipient and requires the original email link', async () => {
    const { has, click, router } = await render()
    expect(has('join-8')).toBe(false)
    api.post.mockResolvedValue({ data: { ...member, role: 'member' } })
    await click('join-7')
    expect(api.post).toHaveBeenCalledWith('/teams/invitations/7/accept')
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
    expect(api.post).toHaveBeenCalledWith('/teams/invitations/accept', { token })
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
    expect(api.patch).toHaveBeenCalledWith('/teams/9', { name: 'West' })
    expect(app.showSuccess).toHaveBeenCalledOnce()
    expect(app.fetchPublicSettings).toHaveBeenCalledTimes(2)
  })

  it('sends a single-use direct invitation without exposing a link', async () => {
    const { get, submit, has } = await render('/teams/9')
    await get('target').setValue('2')
    expect(get('send').attributes('disabled')).toBeDefined()
    await get('target').setValue('6')
    api.post.mockResolvedValue({ data: { invitation: { ...invite, invitee_user_id: 6 } } })
    await submit(1)
    expect(api.post).toHaveBeenCalledWith('/teams/9/invitations', { invite_type: 'direct', role: 'member', invitee_user_id: 6, max_uses: 1, expires_in_hours: 168 })
    expect(has('link')).toBe(false)
  })

  it('shows a one-time link and removes it after revoking the invitation', async () => {
    const { get, submit, click, has } = await render('/teams/9')
    await get('mode').setValue('link')
    await get('uses').setValue('2')
    const row = { ...invite, invite_type: 'link', invitee_user_id: undefined, max_uses: 2 }
    api.post.mockResolvedValue({ data: { invitation: row, token } })
    data['/teams/9/invitations'] = { page: 1, items: [row] }
    await submit(1)
    expect(api.post).toHaveBeenCalledWith('/teams/9/invitations', { invite_type: 'link', role: 'member', max_uses: 2, expires_in_hours: 168 })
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
    expect(api.get).toHaveBeenLastCalledWith('/teams/9/invitations', { params: { page: 2, page_size: 20 } })
    expect(view.text()).toContain('teams.unconfirmed')
    expect(has('revoke-7')).toBe(false)
  })
})
