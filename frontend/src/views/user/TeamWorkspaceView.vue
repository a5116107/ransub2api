<template>
  <div class="space-y-4" :aria-busy="busy">
    <section class="card space-y-3 break-all p-5">
      <h2 class="font-semibold">#{{ team.id }} · {{ team.name }}</h2>
      <p>{{ label(`role.${team.my_role}`) }} · {{ label(`status.${teamStatus(team)}`) }} · {{ label('members') }} {{ team.member_count }}/{{ team.max_members }}</p>
      <p v-if="team.description">{{ team.description }}</p>
      <details v-if="canEdit">
        <summary class="cursor-pointer">{{ t('common.edit') }}</summary>
        <form class="mt-3 space-y-3" @submit.prevent="save">
          <label class="block">{{ label('name') }}
            <input v-model.trim="draft.name" class="input mt-1 w-full" maxlength="100" required data-testid="edit-name" :disabled="busy" />
          </label>
          <label class="block">{{ label('description') }}
            <textarea v-model.trim="draft.description" class="input mt-1 w-full" maxlength="1000" :disabled="busy" />
          </label>
          <label class="block"><input v-model="draft.allow_member_key_creation" type="checkbox" :disabled="busy" /> {{ label('allowKeys') }}</label>
          <button class="btn btn-primary" data-testid="save" :disabled="busy || !draft.name || !Object.keys(changes).length">{{ t('common.save') }}</button>
        </form>
      </details>
      <details v-if="owner && canEdit">
        <summary class="cursor-pointer" data-testid="budgets">{{ label('budgets') }}</summary>
        <form class="mt-3 grid gap-3 sm:grid-cols-2" @submit.prevent="saveBudget">
          <label v-for="key in capacities" :key="key" class="min-w-0">{{ label(key) }}
            <input v-model.number="capacity[key]" type="number" required min="1" max="10000" class="input mt-1 w-full" :data-testid="key" :disabled="busy" />
          </label>
          <label v-for="key in periods" :key="key" class="min-w-0">{{ label(key) }}
            <input v-model.trim="limits[key]" inputmode="decimal" maxlength="19" class="input mt-1 w-full" :data-testid="key" :disabled="busy" />
          </label>
          <p class="text-sm sm:col-span-2">{{ label('budgetHint') }}</p>
          <div class="flex flex-wrap gap-2 sm:col-span-2">
            <button class="btn btn-primary" data-testid="save-budget" :disabled="busy || !budgetPatch">{{ t('common.save') }}</button>
            <button v-if="canPause" type="button" class="btn btn-secondary" data-testid="pause-team" :disabled="busy" @click="pendingStatus = 'disabled'">{{ label('pauseTeam') }}</button>
          </div>
        </form>
      </details>
      <button v-if="canResume" class="btn btn-secondary" data-testid="resume-team" :disabled="busy" @click="pendingStatus = 'active'">{{ label('resumeTeam') }}</button>
      <ConfirmDialog v-if="pendingStatus" :show="true" :title="`${label(pendingStatus === 'active' ? 'resumeTeam' : 'pauseTeam')} · #${team.id}`"
        :message="label(pendingStatus === 'active' ? 'resumeHint' : 'pauseHint')" :danger="pendingStatus === 'disabled'"
        @cancel="pendingStatus = null" @confirm="confirmStatus" />
    </section>
    <section class="card space-y-3 p-5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h2 class="font-semibold">{{ label('members') }}</h2>
        <button v-if="!owner && team.status === 'active'" class="btn btn-secondary" data-testid="leave" :disabled="busy" @click="ask('leave', self)">{{ label('leave') }}</button>
      </div>
      <ul class="max-h-96 divide-y overflow-y-auto dark:divide-dark-700">
        <li v-for="person in members" :key="person.user_id" class="space-y-2 py-3 text-sm" :data-testid="`member-${person.user_id}`">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="min-w-0 break-all">
              <p>#{{ person.user_id }} · {{ person.username }} · {{ label(`role.${person.role}`) }} · {{ label(`status.${person.status}`) }}</p>
              <p v-if="(manager || person.user_id === self.user_id) && person.quota_used != null && person.quota_limit != null" class="tabular-nums">
                {{ label('used') }} {{ person.quota_used }} / {{ teamAmount(person.quota_limit) === '0' ? label('unlimited') : person.quota_limit }}
                <span v-if="person.quota_period"> · {{ label(person.quota_period) }} · {{ groupScope(person) }}</span>
              </p>
            </div>
            <button v-if="manageable(person)" class="btn btn-secondary" :disabled="busy" :data-testid="`manage-${person.user_id}`" @click="edit(person)">
              {{ selected === person ? t('common.close') : label('manage') }}
            </button>
          </div>
          <div v-if="selected === person && manageable(person)" class="space-y-3 rounded-lg bg-gray-50 p-3 dark:bg-dark-900">
            <form data-testid="quota-form" class="flex flex-wrap items-end gap-2" @submit.prevent="policyPatch && updateMember(person, policyPatch)">
              <TeamPolicyFields v-model:quota="memberDraft.quota_limit" v-model:period="memberDraft.quota_period"
                v-model:selected="memberDraft.allowed_group_ids" :original="person.allowed_group_ids ?? []" :busy="busy" editing
                :groups="groups" :extended="hasPolicy(person)" />
              <button class="btn btn-primary" data-testid="apply-limit" :disabled="busy || !policyPatch">{{ t('common.save') }}</button>
            </form>
            <div class="flex flex-wrap gap-2">
              <button class="btn btn-secondary" data-testid="reset" :disabled="busy" @click="ask('reset', person)">{{ label('reset') }}</button>
              <template v-if="person.user_id !== self.user_id">
                <button v-if="owner" class="btn btn-secondary" data-testid="change-role" :disabled="busy" @click="ask(person.role === 'member' ? 'promote' : 'demote', person)">
                  {{ label(person.role === 'member' ? 'promote' : 'demote') }}
                </button>
                <button class="btn btn-secondary" data-testid="change-status" :disabled="busy" @click="ask(person.status === 'active' ? 'suspend' : 'resume', person)">
                  {{ label(person.status === 'active' ? 'suspend' : 'resume') }}
                </button>
                <button class="btn btn-secondary" data-testid="remove" :disabled="busy" @click="ask('remove', person)">{{ label('remove') }}</button>
              </template>
            </div>
          </div>
        </li>
      </ul>
      <ConfirmDialog v-if="pending" :show="true" :title="`${label(pending.action)} · #${pending.person.user_id}`"
        :message="label(`confirm.${pending.action}`)" :danger="!['promote', 'resume'].includes(pending.action)" @cancel="pending = null" @confirm="confirmMember" />
    </section>
    <p v-if="error" role="alert" class="card break-words p-4">{{ error }}</p>
    <TeamUsage :team="team" :manager="manager" />
    <TeamAccessPanel v-if="team.status === 'active' && policyAvailable" :team="team" :self="self" :manager="manager" @refresh="emit('refresh')" />
    <TeamActivityPanel v-if="manager && policyAvailable" :team-id="team.id" />
    <TeamKeys v-if="team.status === 'active'" :team="team" :manager="manager" />
    <TeamWallet v-if="manager" :team="team" :owner="owner" :members="members" @refresh="emit('refresh')" />
    <template v-if="manager">
      <section v-if="canEdit" class="card space-y-3 p-5">
        <h2 class="font-semibold">{{ label('send') }}</h2>
        <form data-testid="invite" class="flex flex-wrap items-end gap-3" @submit.prevent="send">
          <label>{{ label('target') }}
            <select v-model="mode" data-testid="mode" class="input mt-1 block" :disabled="busy" @change="target = ''; sendEmail = false">
              <option v-for="option in modes" :key="option" :value="option">{{ label(`mode.${option}`) }}</option>
            </select>
          </label>
          <label v-if="mode !== 'link'" class="min-w-0 grow">{{ label(`mode.${mode}`) }}
            <input v-model.trim="target" class="input mt-1 w-full" required data-testid="target" :type="mode === 'user' ? 'text' : 'email'"
              :inputmode="mode === 'user' ? 'numeric' : 'email'" maxlength="254" :disabled="busy" />
          </label>
          <label v-else>{{ label('uses') }}<input v-model="uses" class="input mt-1 block w-28" data-testid="uses" type="number" min="1" max="1000" required :disabled="busy" /></label>
          <label v-if="mode === 'email'"><input v-model="sendEmail" type="checkbox" data-testid="send-email" :disabled="busy" /> {{ label('sendEmail') }}</label>
          <label>{{ label('inviteRole') }}
            <select v-model="role" data-testid="role" class="input mt-1 block" :disabled="busy">
              <option value="member">{{ label('role.member') }}</option>
              <option v-if="owner" value="admin">{{ label('role.admin') }}</option>
            </select>
          </label>
          <label>{{ label('hours') }}<input v-model="hours" class="input mt-1 block w-28" type="number" min="1" max="720" required :disabled="busy" /></label>
          <TeamPolicyFields v-if="policyAvailable" v-model:quota="inviteDraft.quota_limit" v-model:period="inviteDraft.quota_period"
            v-model:selected="inviteDraft.allowed_group_ids" :original="[]" :busy="busy" :groups="groups" extended />
          <button class="btn btn-primary" data-testid="send" :disabled="busy || !request">{{ label('send') }}</button>
        </form>
        <div v-if="link" class="space-y-2 text-sm">
          <p v-if="createdMail" role="status" data-testid="created-delivery">{{ deliveryLabel(createdMail.delivery_status) }}</p>
          <label>{{ label('linkHint') }}<input readonly :value="link" data-testid="link" class="input mt-1 w-full" @focus="selectLink" /></label>
          <button class="btn btn-secondary" @click="link = ''">{{ t('common.close') }}</button>
        </div>
      </section>
      <section class="card space-y-3 p-5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h2 class="font-semibold">{{ label('sent') }}</h2>
          <button class="btn btn-secondary" data-testid="refresh-invitations" :disabled="busy" @click="paginate(sent?.page ?? 1)">{{ label('refreshInvitations') }}</button>
        </div>
        <template v-if="sent">
          <p v-if="!sent.items.length">{{ t('common.noData') }}</p>
          <article v-for="row in sent.items" :key="row.id" class="flex flex-wrap items-center gap-3 border-t py-3 dark:border-dark-700">
            <div class="min-w-0 grow break-all text-sm">
              <p>#{{ row.id }} · {{ row.invitee_email || (row.invitee_user_id ? `#${row.invitee_user_id}` : label('mode.link')) }} · {{ label(`role.${row.role}`) }}</p>
              <p v-if="row.invitee_email && row.delivery_status" :data-testid="`delivery-${row.id}`">{{ deliveryLabel(row.delivery_status) }}</p>
              <p v-if="row.quota_period">{{ label(row.quota_period) }} · {{ teamAmount(row.quota_limit) === '0' ? label('unlimited') : row.quota_limit }} · {{ groupScope(row) }}</p>
              <p>{{ label(`status.${row.status}`) }} · {{ row.used_count }}/{{ row.max_uses }} · {{ label('expires') }} {{ formatDateTime(row.expires_at) }}</p>
            </div>
            <button v-if="row.status === 'pending' && (owner || row.role === 'member')" class="btn btn-secondary" :disabled="busy"
              :data-testid="`revoke-${row.id}`" @click="revoke(row.id)">{{ label('revoke') }}</button>
          </article>
          <div class="flex flex-wrap gap-2">
            <button class="btn btn-secondary" data-testid="previous" :disabled="busy || sent.page <= 1" @click="paginate(sent.page - 1)">{{ label('previous') }}</button>
            <button class="btn btn-secondary" data-testid="next" :disabled="busy || sent.page * invitationPageSize >= sent.total" @click="paginate(sent.page + 1)">{{ label('next') }}</button>
          </div>
        </template>
      </section>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import TeamUsage from './TeamUsage.vue'
import TeamAccessPanel from './TeamAccessPanel.vue'
import TeamActivityPanel from './TeamActivityPanel.vue'
import TeamKeys from './TeamKeys.vue'
import TeamPolicyFields from '@/components/teams/TeamPolicyFields.vue'
import TeamWallet from './TeamWallet.vue'
import { teamsAPI as api, teamAmount, teamStatus, availableTeamGroups, matchesPolicy, type TeamPolicy, type MemberPatch, type TeamPatch, validInvitationToken, invitationPageSize, type Team, type TeamMember, type TeamProfile, type NewInvitation, type InviteRole, deliveryStatuses, type DeliveryStatus } from '@/api/teams'
import { extractApiErrorCode, extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ team: Team; members: TeamMember[] }>()
const emit = defineEmits<{ refresh: [] }>()
const { t } = useI18n()
const label = (key: string) => t(`teams.${key}`)
const router = useRouter()
const auth = useAuthStore()
const app = useAppStore()
const owner = computed(() => props.team.my_role === 'owner' && props.team.owner_user_id === auth.user?.id)
const manager = computed(() => owner.value || props.team.my_role === 'admin')
const canEdit = computed(() => manager.value && props.team.status === 'active')
const draft = reactive<TeamProfile>({ name: props.team.name, description: props.team.description, allow_member_key_creation: props.team.allow_member_key_creation })
const changes = computed(() => Object.fromEntries(Object.entries(draft).filter(([key, value]) => props.team[key as keyof TeamProfile] !== value)))
const groups = ref<Awaited<ReturnType<typeof availableTeamGroups>> | null>([])
const policyAvailable = computed(() => !!props.team.my_quota_period && Array.isArray(props.team.my_allowed_group_ids))
function hasPolicy(row: TeamPolicy) {
  return (row.quota_period === 'lifetime' || row.quota_period === 'monthly') && Array.isArray(row.allowed_group_ids)
}
function groupScope(row: TeamPolicy) {
  return row.allowed_group_ids?.length ? `${label('group')} #${row.allowed_group_ids.join(', #')}` : label('inheritGroups')
}
function draftPolicy(row?: TeamPolicy): Required<TeamPolicy> {
  return { quota_limit: row ? row.quota_limit ?? '' : '0', quota_period: row?.quota_period ?? 'lifetime', allowed_group_ids: [...row?.allowed_group_ids ?? []] }
}
const inviteDraft = ref(draftPolicy())
const modes = ['user', 'email', 'link'] as const
const mode = ref<typeof modes[number]>('user')
const role = ref<InviteRole>('member')
const target = ref('')
const sendEmail = ref(false)
const createdMail = ref<{ id: number; delivery_status?: DeliveryStatus } | null>(null)
function deliveryLabel(status?: DeliveryStatus) {
  return label(`delivery.${status && deliveryStatuses.includes(status) ? status : 'unknown'}`)
}
const hours = ref(168)
const uses = ref(1)
const link = ref('')
const sent = ref<Awaited<ReturnType<typeof api.listTeamInvitations>> | null>(null)
const error = ref('')
const busy = ref(false)
let active = true
onBeforeUnmount(() => { active = false })
const request = computed<NewInvitation | null>(() => {
  if (!canEdit.value || (role.value === 'admin' && !owner.value)) return null
  if (!Number.isInteger(hours.value) || hours.value < 1 || hours.value > 720) return null
  const quota_limit = teamAmount(inviteDraft.value.quota_limit)
  if (quota_limit === null) return null
  const policy = policyAvailable.value ? { ...inviteDraft.value, quota_limit } : {}
  const base = { ...policy, role: role.value, expires_in_hours: hours.value, max_uses: 1 }
  if (mode.value === 'link') {
    if (!Number.isInteger(uses.value) || uses.value < 1 || uses.value > 1000) return null
    return { ...base, invite_type: 'link', max_uses: uses.value }
  }
  if (mode.value === 'email') return target.value ? { ...base, invite_type: 'direct', invitee_email: target.value, ...(sendEmail.value ? { send_email: true } : {}) } : null
  const id = Number(target.value)
  if (!Number.isSafeInteger(id) || id <= 0 || String(id) !== target.value || id === auth.user?.id) return null
  return { ...base, invite_type: 'direct', invitee_user_id: id }
})
function ensure(valid: boolean) {
  if (!valid) throw new Error(label('unconfirmed'))
}
async function run(action: () => Promise<void>) {
  if (!active || busy.value) return
  busy.value = true
  error.value = ''
  try {
    await action()
  } catch (e) {
    if (active) error.value = extractApiErrorCode(e) === 'TEAM_MEMBER_BUSY' ? label('unsettled') : extractApiErrorMessage(e, label('failed'))
  } finally {
    busy.value = false
  }
}
// The parent verifies active membership against the detail before mounting.
const self = computed(() => props.members.find(row => row.user_id === auth.user?.id)!)
const selected = ref<TeamMember | null>(null)
const memberDraft = ref(draftPolicy())
const policyPatch = computed<TeamPolicy | null>(() => {
  const person = selected.value
  const draft = memberDraft.value
  const quota = teamAmount(draft.quota_limit)
  if (!person || quota === null) return null
  const patch: TeamPolicy = {}
  if (teamAmount(person.quota_limit) !== quota) patch.quota_limit = quota
  if (hasPolicy(person)) {
    if (draft.quota_period !== person.quota_period) patch.quota_period = draft.quota_period
    if (!matchesPolicy(person, { allowed_group_ids: draft.allowed_group_ids })) patch.allowed_group_ids = draft.allowed_group_ids
  }
  return Object.keys(patch).length ? patch : null
})
type MemberAction = 'promote' | 'demote' | 'suspend' | 'resume' | 'reset' | 'remove' | 'leave'
const pending = ref<{ action: MemberAction; person: TeamMember } | null>(null)
function manageable(person: TeamMember) {
  return canEdit.value && (owner.value || (person.role === 'member' && person.user_id !== props.team.owner_user_id))
}
function edit(person: TeamMember) {
  selected.value = selected.value === person ? null : person
  memberDraft.value = draftPolicy(person)
}
function updateMember(person: TeamMember, patch: MemberPatch | null) {
  if (!manageable(person)) return
  if (patch?.role && !owner.value) return
  if ((patch?.role || patch?.status) && person.user_id === props.team.owner_user_id) return
  void run(async () => {
    const result = patch ? await api.updateMember(props.team.id, person.user_id, patch) : await api.resetMemberQuota(props.team.id, person.user_id)
    if (!active) return
    ensure(result?.team_id === props.team.id && result.user_id === person.user_id
      && result.role === (patch?.role ?? person.role) && result.status === (patch?.status ?? person.status)
      && matchesPolicy(result, patch ?? person)
      && (patch !== null || teamAmount(result.quota_used) === '0'))
    app.showSuccess(label('saved'))
    emit('refresh')
  })
}
function ask(action: MemberAction, person: TeamMember) {
  pending.value = { action, person }
}
function confirmMember() {
  if (!pending.value || props.team.status !== 'active') return
  const { action, person } = pending.value
  pending.value = null
  if (action === 'leave' || action === 'remove') {
    const leave = action === 'leave'
    if (leave ? owner.value || person !== self.value : !manageable(person) || person === self.value) return
    void run(async () => {
      const result = leave ? await api.leaveTeam(props.team.id) : await api.removeMember(props.team.id, person.user_id)
      if (!active) return
      ensure(!!result?.message)
      if (leave) await router.replace('/teams')
      else emit('refresh')
    })
    return
  }
  const patches: Record<typeof action, MemberPatch | null> = {
    promote: { role: 'admin' }, demote: { role: 'member' }, suspend: { status: 'suspended' }, resume: { status: 'active' }, reset: null,
  }
  updateMember(person, patches[action])
}
const canPause = computed(() => owner.value && canEdit.value && props.team.paused_by_owner === false)
const canResume = computed(() => owner.value && teamStatus(props.team) === 'ownerPaused')
const pendingStatus = ref<Team['status'] | null>(null)
const capacities = ['max_members', 'max_api_keys'] as const
const capacity = reactive({ max_members: props.team.max_members, max_api_keys: props.team.max_api_keys })
const periods = ['daily_limit_usd', 'monthly_limit_usd'] as const
const limits = reactive({ daily_limit_usd: props.team.daily_limit_usd ?? '', monthly_limit_usd: props.team.monthly_limit_usd ?? '' })
const budgetPatch = computed(() => {
  const patch: TeamPatch = {}
  for (const key of capacities) {
    if (!Number.isInteger(capacity[key]) || capacity[key] < 1 || capacity[key] > 10000) return null
    if (capacity[key] !== props.team[key]) patch[key] = capacity[key]
  }
  for (const key of periods) {
    const amount = teamAmount(limits[key])
    if (limits[key] && amount === null) return null
    if (amount === teamAmount(props.team[key])) continue
    if (amount !== null) patch[key] = amount
    else patch[key === 'daily_limit_usd' ? 'clear_daily_limit' : 'clear_monthly_limit'] = true
  }
  return Object.keys(patch).length ? patch : null
})
function saveBudget() {
  if (owner.value && budgetPatch.value) updateProfile(budgetPatch.value)
}
function confirmStatus() {
  const status = pendingStatus.value
  pendingStatus.value = null
  if (status) updateProfile({ status })
}
function save() {
  if (draft.name && Object.keys(changes.value).length) updateProfile(changes.value)
}
function updateProfile(patch: TeamPatch) {
  if (patch.status === 'active' ? !canResume.value : !canEdit.value) return
  if (patch.status === 'disabled' && !canPause.value) return
  void run(async () => {
    const saved = await api.updateTeam(props.team.id, patch)
    if (!active) return
    ensure(saved?.id === props.team.id && saved.owner_user_id === props.team.owner_user_id && saved.my_role === props.team.my_role
      && Object.entries(patch).every(([key, value]) => {
        if (key === 'status') return saved.status === value && saved.paused_by_owner === (value === 'disabled')
        if (key === 'clear_daily_limit') return saved.daily_limit_usd == null
        if (key === 'clear_monthly_limit') return saved.monthly_limit_usd == null
        if (key === 'daily_limit_usd' || key === 'monthly_limit_usd') return teamAmount(saved[key]) === value
        return saved[key as keyof Team] === value
      }))
    app.showSuccess(label('saved'))
    emit('refresh')
  })
}
async function readPage(page: number) {
  sent.value = null
  const result = await api.listTeamInvitations(props.team.id, page)
  if (!active) return
  ensure(result?.page === page && Array.isArray(result.items) && result.items.every(row => row.team_id === props.team.id))
  if (createdMail.value) {
    const current = result.items.find(row => row.id === createdMail.value?.id)
    if (current?.delivery_status) createdMail.value.delivery_status = current.delivery_status
  }
  sent.value = result
}
function paginate(page: number) {
  if (manager.value) void run(() => readPage(page))
}
function selectLink(event: Event) {
  (event.target as HTMLInputElement).select()
}
function send() {
  const payload = request.value
  if (!payload) return
  void run(async () => {
    link.value = ''
    createdMail.value = null
    const { invitation, token } = await api.createInvitation(props.team.id, payload)
    if (!active) return
    ensure(invitation?.team_id === props.team.id && invitation.role === payload.role && invitation.invite_type === payload.invite_type
      && matchesPolicy(invitation, payload) && invitation.status === 'pending' && invitation.invitee_user_id === payload.invitee_user_id && invitation.invitee_email === payload.invitee_email)
    if (!payload.invitee_user_id) {
      if (!validInvitationToken(token)) throw new Error(label('unconfirmed'))
      const href = router.resolve({ name: 'TeamInviteAccept', params: { token } }).href
      link.value = new URL(href, window.location.origin).href
    }
    if (payload.send_email) createdMail.value = { id: invitation.id, delivery_status: invitation.delivery_status }
    sendEmail.value = false
    target.value = ''
    inviteDraft.value = draftPolicy()
    await readPage(1)
  })
}
function revoke(id: number) {
  const page = sent.value?.page
  if (!page) return
  void run(async () => {
    await api.revokeInvitation(props.team.id, id)
    if (!active) return
    link.value = ''
    await readPage(page)
    if (active) ensure(!sent.value?.items.some(row => row.id === id && row.status === 'pending'))
  })
}
onMounted(async () => {
  paginate(1)
  if (!canEdit.value || (!policyAvailable.value && !props.members.some(hasPolicy))) return
  try {
    const available = await availableTeamGroups()
    if (active) groups.value = available
  } catch {
    if (active) groups.value = null
  }
})
</script>
