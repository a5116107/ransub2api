<template>
  <div class="space-y-4" :aria-busy="busy">
    <section class="card space-y-3 break-all p-5">
      <h2 class="font-semibold">#{{ team.id }} · {{ team.name }}</h2>
      <p>{{ label(`role.${team.my_role}`) }} · {{ label(`status.${team.status}`) }} · {{ label('members') }} {{ team.member_count }}/{{ team.max_members }}</p>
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
    </section>
    <section class="card space-y-3 p-5">
      <h2 class="font-semibold">{{ label('members') }}</h2>
      <ul class="max-h-72 space-y-2 overflow-y-auto">
        <li v-for="person in members" :key="person.user_id" class="break-all text-sm">
          #{{ person.user_id }} · {{ person.username }} · {{ label(`role.${person.role}`) }} · {{ label(`status.${person.status}`) }}
        </li>
      </ul>
    </section>
    <p v-if="error" role="alert" class="card break-words p-4">{{ error }}</p>
    <template v-if="manager">
      <section v-if="canEdit" class="card space-y-3 p-5">
        <h2 class="font-semibold">{{ label('send') }}</h2>
        <form data-testid="invite" class="flex flex-wrap items-end gap-3" @submit.prevent="send">
          <label>{{ label('target') }}
            <select v-model="mode" data-testid="mode" class="input mt-1 block" :disabled="busy" @change="target = ''">
              <option v-for="option in modes" :key="option" :value="option">{{ label(`mode.${option}`) }}</option>
            </select>
          </label>
          <label v-if="mode !== 'link'" class="min-w-0 grow">{{ label(`mode.${mode}`) }}
            <input v-model.trim="target" class="input mt-1 w-full" required data-testid="target" :type="mode === 'user' ? 'text' : 'email'"
              :inputmode="mode === 'user' ? 'numeric' : 'email'" maxlength="254" :disabled="busy" />
          </label>
          <label v-else>{{ label('uses') }}<input v-model="uses" class="input mt-1 block w-28" data-testid="uses" type="number" min="1" max="1000" required :disabled="busy" /></label>
          <label>{{ label('inviteRole') }}
            <select v-model="role" data-testid="role" class="input mt-1 block" :disabled="busy">
              <option value="member">{{ label('role.member') }}</option>
              <option v-if="owner" value="admin">{{ label('role.admin') }}</option>
            </select>
          </label>
          <label>{{ label('hours') }}<input v-model="hours" class="input mt-1 block w-28" type="number" min="1" max="720" required :disabled="busy" /></label>
          <button class="btn btn-primary" data-testid="send" :disabled="busy || !request">{{ label('send') }}</button>
        </form>
        <div v-if="link" class="space-y-2 text-sm">
          <label>{{ label('linkHint') }}<input readonly :value="link" data-testid="link" class="input mt-1 w-full" @focus="selectLink" /></label>
          <button class="btn btn-secondary" @click="link = ''">{{ t('common.close') }}</button>
        </div>
      </section>
      <section class="card space-y-3 p-5">
        <h2 class="font-semibold">{{ label('sent') }}</h2>
        <template v-if="sent">
          <p v-if="!sent.items.length">{{ t('common.noData') }}</p>
          <article v-for="row in sent.items" :key="row.id" class="flex flex-wrap items-center gap-3 border-t py-3 dark:border-dark-700">
            <div class="min-w-0 grow break-all text-sm">
              <p>#{{ row.id }} · {{ row.invitee_email || (row.invitee_user_id ? `#${row.invitee_user_id}` : label('mode.link')) }} · {{ label(`role.${row.role}`) }}</p>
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
import { teamsAPI as api, validInvitationToken, invitationPageSize, type Team, type TeamMember, type TeamProfile, type NewInvitation, type InviteRole } from '@/api/teams'
import { extractApiErrorMessage } from '@/utils/apiError'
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
const modes = ['user', 'email', 'link'] as const
const mode = ref<typeof modes[number]>('user')
const role = ref<InviteRole>('member')
const target = ref('')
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
  const base = { role: role.value, expires_in_hours: hours.value, max_uses: 1 }
  if (mode.value === 'link') {
    if (!Number.isInteger(uses.value) || uses.value < 1 || uses.value > 1000) return null
    return { ...base, invite_type: 'link', max_uses: uses.value }
  }
  if (mode.value === 'email') return target.value ? { ...base, invite_type: 'direct', invitee_email: target.value } : null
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
    if (active) error.value = extractApiErrorMessage(e, label('failed'))
  } finally {
    busy.value = false
  }
}
function save() {
  if (!canEdit.value || !draft.name || !Object.keys(changes.value).length) return
  void run(async () => {
    const patch = changes.value
    const saved = await api.updateTeam(props.team.id, patch)
    if (!active) return
    ensure(saved?.id === props.team.id && Object.entries(patch).every(([key, value]) => saved[key as keyof TeamProfile] === value))
    app.showSuccess(label('saved'))
    emit('refresh')
  })
}
async function readPage(page: number) {
  sent.value = null
  const result = await api.listTeamInvitations(props.team.id, page)
  if (!active) return
  ensure(result?.page === page && Array.isArray(result.items) && result.items.every(row => row.team_id === props.team.id))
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
    const { invitation, token } = await api.createInvitation(props.team.id, payload)
    if (!active) return
    ensure(invitation?.team_id === props.team.id && invitation.role === payload.role && invitation.invite_type === payload.invite_type
      && invitation.status === 'pending' && invitation.invitee_user_id === payload.invitee_user_id && invitation.invitee_email === payload.invitee_email)
    if (!payload.invitee_user_id) {
      if (!validInvitationToken(token)) throw new Error(label('unconfirmed'))
      const href = router.resolve({ name: 'TeamInviteAccept', params: { token } }).href
      link.value = new URL(href, window.location.origin).href
    }
    target.value = ''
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
onMounted(() => paginate(1))
</script>
