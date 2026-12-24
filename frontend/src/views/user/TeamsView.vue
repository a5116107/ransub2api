<template>
  <AppLayout>
    <main class="space-y-5" :aria-busy="busy">
      <header class="flex flex-wrap items-center justify-between gap-3">
        <h1 class="text-xl font-semibold"><RouterLink to="/teams">{{ label('title') }}</RouterLink></h1>
        <button data-testid="refresh" class="btn btn-secondary" :disabled="busy" @click="refresh">{{ t('common.refresh') }}</button>
      </header>
      <p v-if="error" role="alert" class="card break-words p-4">{{ error }}</p>
      <template v-if="home">
        <form class="card flex flex-wrap items-end gap-3 p-5" @submit.prevent="create">
          <label class="min-w-0 grow">{{ label('name') }}
            <input v-model.trim="name" data-testid="name" class="input mt-2 w-full" maxlength="100" required :disabled="busy" />
          </label>
          <button data-testid="create" class="btn btn-primary" :disabled="busy || !name">{{ label('create') }}</button>
        </form>
        <p v-if="!home.teams.length">{{ t('common.noData') }}</p>
        <section class="grid gap-4 md:grid-cols-2">
          <RouterLink v-for="row in home.teams" :key="row.id" class="card min-w-0 space-y-2 break-all p-5"
            :data-testid="`team-${row.id}`" :to="`/teams/${row.id}`">
            <h2 class="font-semibold">#{{ row.id }} · {{ row.name }}</h2>
            <p>{{ label(`role.${row.my_role}`) }} · {{ label(`status.${teamStatus(row)}`) }} · {{ label('members') }} {{ row.member_count }}/{{ row.max_members }}</p>
            <p>{{ row.description }}</p>
          </RouterLink>
        </section>
        <section class="card space-y-3 p-5">
          <h2 class="font-semibold">{{ label('pending') }}</h2>
          <p v-if="!home.invitations.length">{{ t('common.noData') }}</p>
          <article v-for="row in home.invitations" :key="row.id" class="flex flex-wrap items-center gap-3 border-t py-3 dark:border-dark-700">
            <div class="min-w-0 grow break-all">
              <p>{{ row.team_name }} · {{ label(`role.${row.role}`) }}</p>
              <p v-if="row.quota_period" class="break-all text-sm">{{ label(row.quota_period) }} · {{ teamAmount(row.quota_limit) === '0' ? label('unlimited') : row.quota_limit }}
                <span v-if="row.allowed_group_ids?.length"> · {{ label('group') }} #{{ row.allowed_group_ids.join(', #') }}</span>
              </p>
              <p class="text-sm">{{ label('invitedBy') }} {{ row.inviter_name }} · {{ label('expires') }} {{ formatDateTime(row.expires_at) }}</p>
            </div>
            <button v-if="row.invitee_user_id === auth.user?.id && !row.invitee_email" class="btn btn-primary" :disabled="busy"
              :data-testid="`join-${row.id}`" @click="join(row, row.id)">{{ label('accept') }}</button>
            <p v-else class="text-sm">{{ label('emailHint') }}</p>
            <button class="btn btn-secondary" :disabled="busy" :data-testid="`decline-${row.id}`" @click="decline(row.id)">{{ label('decline') }}</button>
          </article>
        </section>
      </template>
      <section v-if="preview" class="card space-y-3 break-words p-5">
        <h2 class="break-all font-semibold">{{ label('invitation') }} · {{ preview.team_name }}</h2>
        <p>{{ label('invitedBy') }} {{ preview.inviter_name }} · {{ label(`role.${preview.role}`) }}</p>
        <p>{{ label('expires') }} {{ formatDateTime(preview.expires_at) }}</p>
        <RouterLink v-if="preview.already_member" class="btn btn-secondary" :to="`/teams/${preview.team_id}`">{{ label('workspace') }}</RouterLink>
        <button v-else-if="preview.valid === true" data-testid="join" :disabled="busy" class="btn btn-primary" @click="join(preview)">{{ label('accept') }}</button>
        <p v-else>{{ label('invalid') }}</p>
      </section>
      <TeamWorkspaceView v-if="team" :team="team" :members="members" @refresh="refresh" />
    </main>
  </AppLayout>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import TeamWorkspaceView from './TeamWorkspaceView.vue'
import { teamsAPI as api, teamStatus, teamAmount, matchesPolicy, validInvitationToken, type Invitation, type InvitationPreview, type Team, type TeamMember } from '@/api/teams'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const app = useAppStore()
const { t } = useI18n()
const label = (key: string) => t(`teams.${key}`)
const name = ref('')
const home = ref<{ teams: Team[]; invitations: Invitation[] } | null>(null)
const team = ref<Team | null>(null)
const members = ref<TeamMember[]>([])
const preview = ref<InvitationPreview | null>(null)
const busy = ref(false)
const error = ref('')
let generation = 0

function ensure(valid: boolean): asserts valid {
  if (!valid) throw new Error(label('unconfirmed'))
}
function clear() {
  generation++
  name.value = error.value = ''
  home.value = team.value = preview.value = null
  members.value = []
  busy.value = false
}
async function run(action: (current: () => boolean) => Promise<void>) {
  if (busy.value) return
  const visit = generation
  const current = () => visit === generation
  busy.value = true
  error.value = ''
  try {
    await action(current)
  } catch (e) {
    if (current()) error.value = extractApiErrorMessage(e, label('failed'))
  } finally {
    if (current()) busy.value = false
  }
}
function refresh() {
  clear()
  if (!auth.user?.id || auth.isSimpleMode) {
    error.value = label('unavailable')
    return
  }
  void run(async current => {
    const settings = await app.fetchPublicSettings(true)
    if (!current()) return
    if (settings?.teams_enabled !== true) throw new Error(label(settings ? 'unavailable' : 'failed'))
    const { token, id } = route.params
    if (token !== undefined) {
      if (!validInvitationToken(token)) throw new Error(label('invalid'))
      const result = await api.getInvitationPreview(token)
      if (!current()) return
      ensure(Number.isSafeInteger(result?.team_id) && result.team_id > 0)
      preview.value = result
    } else if (id !== undefined) {
      const target = Number(id)
      ensure(Number.isSafeInteger(target) && target > 0 && String(target) === id)
      const [detail, roster] = await Promise.all([api.getTeamDetail(target), api.listMembers(target)])
      if (!current()) return
      ensure(detail?.id === target && detail.my_status === 'active' && Array.isArray(roster)
        && roster.every(row => row.team_id === target && Number.isSafeInteger(row.user_id) && row.user_id > 0
          && (row.role === 'owner') === (row.user_id === detail.owner_user_id))
        && new Set(roster.map(row => row.user_id)).size === roster.length
        && roster.some(row => row.user_id === auth.user?.id && row.status === 'active' && row.role === detail.my_role))
      members.value = roster
      team.value = detail
    } else {
      const [teams, invitations] = await Promise.all([api.listMyTeams(), api.listMyInvitations()])
      if (!current()) return
      ensure(Array.isArray(teams) && Array.isArray(invitations))
      home.value = { teams, invitations }
    }
  })
}
function create() {
  if (!home.value || !name.value) return
  void run(async current => {
    const created = await api.createTeam(name.value)
    if (!current()) return
    ensure(Number.isSafeInteger(created?.id) && created.id > 0 && created.owner_user_id === auth.user?.id && created.my_role === 'owner')
    await router.push(`/teams/${created.id}`)
  })
}
function join(row: Invitation | InvitationPreview, invitationId?: number) {
  void run(async current => {
    const token = route.params.token
    const result = invitationId === undefined && validInvitationToken(token)
      ? await api.acceptInvitationByToken(token)
      : invitationId && home.value ? await api.acceptInvitationById(invitationId) : null
    if (!current()) return
    ensure(result !== null && result?.team_id === row.team_id && result.user_id === auth.user?.id && result.status === 'active' && result.role === row.role
      && (!('id' in row) || matchesPolicy(result, row)))
    await router.replace(`/teams/${result.team_id}`)
  })
}
function decline(id: number) {
  void run(async current => {
    await api.declineInvitation(id)
    if (!current()) return
    const invitations = await api.listMyInvitations()
    if (!current() || !home.value) return
    ensure(Array.isArray(invitations) && !invitations.some(row => row.id === id))
    home.value.invitations = invitations
  })
}
watch([() => auth.user?.id, () => route.path], refresh, { immediate: true })
watch(() => app.cachedPublicSettings?.teams_enabled, enabled => {
  if (enabled === true) return
  clear()
  error.value = label('unavailable')
}, { flush: 'sync' })
onBeforeUnmount(clear)
</script>
