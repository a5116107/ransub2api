<template>
  <section class="card space-y-3 break-words p-5" :aria-busy="busy">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="font-semibold">{{ label('accessRequests') }}</h2>
      <button class="btn btn-secondary" data-testid="load-requests" :disabled="busy" @click="load(1)">{{ label('loadRequests') }}</button>
    </div>
    <p v-if="error" role="alert">{{ error }}</p>
    <TeamIssuedKey v-if="issued" :value="issued" @close="issued = ''" />
    <template v-if="page">
      <p>{{ label('myPending') }} {{ page.my_pending }} · {{ label('ready') }} {{ page.ready_to_claim }}
        <span v-if="manager"> · {{ label('review') }} {{ page.pending_review }}</span>
      </p>
      <div v-if="canQuota || canKey" class="flex flex-wrap gap-2">
        <button v-if="canQuota" data-testid="request-quota" class="btn btn-secondary" :disabled="busy" @click="start('quota')">{{ label('requestQuota') }}</button>
        <button v-if="canKey" data-testid="request-key" class="btn btn-secondary" :disabled="busy" @click="start('key')">{{ label('requestKey') }}</button>
      </div>
      <form v-if="kind" @submit.prevent="submit">
        <fieldset class="space-y-3" :disabled="busy">
          <label v-if="kind === 'quota'" class="block">{{ label('increase') }} · {{ self.quota_limit }} →
            <input v-model.trim="amount" data-testid="requested-quota" class="input mt-1 w-full" required inputmode="decimal" maxlength="19" />
          </label>
          <template v-else>
            <label class="block">{{ label('keyName') }}<input v-model.trim="name" data-testid="requested-name" class="input mt-1 w-full" required maxlength="100" /></label>
            <label class="block">{{ label('group') }}
              <select v-model="group" class="input mt-1 w-full" data-testid="requested-group" required>
                <option :value="0">—</option>
                <option v-for="g in groups" :key="g.id" :value="g.id">#{{ g.id }} · {{ g.name }}</option>
              </select>
            </label>
          </template>
          <label class="block">{{ label('reason') }}<textarea v-model.trim="reason" data-testid="request-reason" class="input mt-1 w-full" required maxlength="500" /></label>
          <p>{{ label('requestHint') }}</p>
          <div class="flex flex-wrap gap-2">
            <button class="btn btn-primary" data-testid="submit-request" :disabled="!payload">{{ label('submitRequest') }}</button>
            <button class="btn btn-secondary" type="button" @click="kind = null">{{ t('common.cancel') }}</button>
          </div>
        </fieldset>
      </form>
      <article v-for="row in page.items" :key="row.id" class="space-y-2 border-t pt-3 dark:border-dark-700">
        <h3 class="font-medium">#{{ row.id }} · {{ row.username }} (#{{ row.user_id }}) · {{ label(row.status === 'pending' ? 'pendingReview' : `status.${row.status}`) }}</h3>
        <p>{{ summary(row) }} <span v-if="row.key_id">· #{{ row.key_id }}</span></p>
        <p>{{ row.reason }}</p>
        <p v-if="row.review_note">{{ label('reviewNote') }} · {{ row.review_note }}</p>
        <p v-if="row.status === 'pending' || row.can_claim">{{ label('expires') }} · {{ formatDateTime(row.expires_at) }}</p>
        <div class="flex flex-wrap gap-2">
          <template v-if="row.can_review">
            <button v-for="decision in decisions" :key="decision" class="btn btn-secondary" :data-testid="`${decision}-${row.id}`" :disabled="busy" @click="choose(row, decision)">{{ label(decision) }}</button>
          </template>
          <button v-if="row.can_cancel" class="btn btn-secondary" :data-testid="`cancel-${row.id}`" :disabled="busy" @click="choose(row, 'cancel')">{{ label('revoke') }}</button>
          <button v-if="row.can_claim" class="btn btn-primary" :data-testid="`claim-${row.id}`" :disabled="busy" @click="claim = row">{{ label('claim') }}</button>
        </div>
        <form v-if="pending?.row === row" class="space-y-2" @submit.prevent="decide">
          <label v-if="pending.action !== 'cancel'" class="block">{{ label(pending.action === 'reject' ? 'rejectReason' : 'reviewNote') }}
            <textarea v-model.trim="note" class="input mt-1 w-full" data-testid="decision-note" :required="pending.action === 'reject'" maxlength="500" />
          </label>
          <div class="flex flex-wrap gap-2">
            <button class="btn btn-primary" data-testid="confirm-decision" :disabled="busy || (pending.action === 'reject' && !note)">{{ t('common.confirm') }} · {{ pending.action === 'cancel' ? label('revoke') : label(pending.action) }}</button>
            <button class="btn btn-secondary" type="button" @click="pending = null">{{ t('common.cancel') }}</button>
          </div>
        </form>
      </article>
      <TeamPageButtons :page="page" :busy="busy" @load="load" />
    </template>
    <TeamActionDialog v-if="claim" :title="`${label('claim')} · ${team.name}`" :message="summary(claim)" @cancel="claim = null" @confirm="collect" />
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { availableTeamGroups, keyName, teamAmount, teamsAPI as api, validIssuedKey, type AccessPage, type Team, type TeamAccess, type TeamAccessInput, type TeamDecision, type TeamMember, type TeamVerification } from '@/api/teams'
import { extractApiErrorCode, extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'
import TeamActionDialog from './TeamActionDialog.vue'
import TeamIssuedKey from './TeamIssuedKey.vue'
import TeamPageButtons from './TeamPageButtons.vue'

const props = defineProps<{ team: Team; self: TeamMember; manager: boolean }>()
const emit = defineEmits<{ refresh: [] }>()
const { t } = useI18n()
const label = (key: string) => t(`teams.${key}`)
const id = props.team.id
const uid = props.self.user_id
const page = ref<AccessPage>()
const busy = ref(false)
const error = ref('')
const issued = ref('')
const kind = ref<TeamAccess['kind'] | null>(null)
const name = ref('')
const amount = ref('')
const group = ref(0)
const groups = ref<Awaited<ReturnType<typeof availableTeamGroups>>>([])
const reason = ref('')
const decisions = ['approve', 'reject'] as const
const pending = ref<{ row: TeamAccess; action: TeamDecision } | null>(null)
const note = ref('')
const claim = ref<TeamAccess | null>(null)
let active = true
onBeforeUnmount(() => { active = false; issued.value = '' })
const current = computed(() => teamAmount(props.self.quota_limit))
const canQuota = computed(() => props.self.role !== 'owner' && current.value && current.value !== '0')
const canKey = computed(() => props.self.role === 'member' && props.team.allow_member_key_creation === false)
function units(value: string) {
  const [whole, fraction = ''] = value.split('.')
  return BigInt(whole + fraction.padEnd(8, '0'))
}
const payload = computed<TeamAccessInput | null>(() => {
  if (!reason.value) return null
  if (kind.value === 'quota' && canQuota.value && current.value) {
    const target = teamAmount(amount.value)
    if (target && units(target) > units(current.value)) return { kind: 'quota', reason: reason.value, requested_quota: target }
  }
  if (kind.value === 'key' && canKey.value && name.value && groups.value.some(g => g.id === group.value)) {
    return { kind: 'key', reason: reason.value, key_name: name.value, group_id: group.value }
  }
  return null
})
function summary(row: TeamAccess) {
  return row.kind === 'key' ? `${row.key_name} · ${label('group')} #${row.group_id}` : `${label(row.quota_period)} · ${row.base_quota} → ${row.requested_quota}`
}
function ensure(valid: boolean) {
  if (!valid) throw new Error(label('unconfirmed'))
}
async function run(work: () => Promise<void>) {
  if (!active || busy.value) return
  busy.value = true
  error.value = issued.value = ''
  try { await work() } catch (e) {
    if (active) error.value = extractApiErrorCode(e) === 'TEAM_PASSWORD_REQUIRED' ? label('wrongPassword') : extractApiErrorMessage(e, label('failed'))
  } finally { busy.value = false }
}
async function read(n: number) {
  pending.value = claim.value = kind.value = null
  page.value = undefined
  const result = await api.access(id, n)
  if (!active) return
  ensure(result?.page === n && Array.isArray(result.items) && result.items.every(row => {
    const mine = row.user_id === uid
    return row.team_id === id && Number.isSafeInteger(row.id) && row.id > 0 && (props.manager || mine)
      && (row.kind === 'quota' || (row.kind === 'key' && Number.isSafeInteger(row.group_id) && row.group_id > 0 && !!row.key_name))
      && (!row.can_review || (props.manager && !mine && row.status === 'pending'))
      && (!row.can_claim || (mine && row.status === 'approved' && row.kind === 'key'))
      && (!row.can_cancel || (mine && (row.status === 'pending' || row.can_claim)))
  }))
  page.value = result
}
function load(n: number) { void run(() => read(n)) }
function start(type: TeamAccess['kind']) {
  void run(async () => {
    kind.value = null
    pending.value = null
    name.value = amount.value = reason.value = ''
    group.value = 0
    if (type === 'key') {
      groups.value = await availableTeamGroups(props.team.my_allowed_group_ids)
      if (!groups.value.length) throw new Error(label('noGroups'))
    }
    if (active) kind.value = type
  })
}
function submit() {
  const input = payload.value
  if (!input) return
  void run(async () => {
    const res = await api.requestAccess(id, input)
    if (!active) return
    ensure(Number.isSafeInteger(res?.id) && res.id > 0)
    await read(1)
  })
}
function choose(row: TeamAccess, action: TeamDecision) {
  note.value = ''
  kind.value = null
  pending.value = { row, action }
}
function decide() {
  if (!pending.value) return
  const { row, action } = pending.value
  if (action === 'reject' && !note.value) return
  void run(async () => {
    const res = await api.decideAccess(id, row.id, action, action === 'cancel' ? '' : note.value)
    if (!active) return
    ensure(res?.id === row.id)
    if (action === 'approve' && row.kind === 'quota') emit('refresh')
    else await read(1)
  })
}
function collect(proof: TeamVerification) {
  const row = claim.value
  claim.value = null
  if (!row?.can_claim || row.kind !== 'key' || row.user_id !== uid) return
  void run(async () => {
    const result = await api.claimKey(id, row.id, proof)
    if (!active) return
    ensure(result?.team_id === id && result.user_id === uid && Number.isSafeInteger(result.id) && result.id > 0
      && result.group_id === row.group_id && typeof result.name === 'string' && keyName(result.name) === row.key_name)
    if (!validIssuedKey(result.key)) throw new Error(label('unconfirmed'))
    issued.value = result.key
    await read(1)
  })
}
</script>
