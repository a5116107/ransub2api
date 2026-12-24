<template>
  <section class="card space-y-4 p-5" :aria-busy="busy">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="font-semibold">{{ label('wallet') }}</h2>
      <button class="btn btn-secondary" data-testid="ledger" :disabled="busy" @click="load(1)">{{ label('ledger') }}</button>
    </div>
    <p v-if="team.balance != null && team.frozen_balance != null && !receipt" class="break-all text-sm tabular-nums">{{ label('snapshot') }} {{ team.balance }} · {{ label('frozen') }} {{ team.frozen_balance }} USD</p>
    <div v-if="page" class="max-h-80 space-y-2 overflow-auto text-sm">
      <p v-if="!page.items.length">{{ t('common.noData') }}</p>
      <article v-for="row in page.items" :key="row.id" class="break-all border-t py-2 tabular-nums dark:border-dark-700" data-testid="entry">
        <p>{{ formatDateTime(row.created_at) }} · {{ label(row.action) }} #{{ row.actor_user_id }} · {{ row.amount }} USD</p>
        <p>{{ label('after') }} {{ row.team_balance_after }} <span v-if="row.actor_user_id === uid && row.user_balance_after != null && row.action !== 'admin_adjust'">· {{ label('personal') }} {{ row.user_balance_after }}</span></p>
        <p>{{ row.ref_id }} · {{ row.note }}</p>
      </article>
      <div class="flex gap-2">
        <button class="btn btn-secondary" :disabled="busy || page.page <= 1" @click="load(page.page - 1)">{{ label('previous') }}</button>
        <button class="btn btn-secondary" :disabled="busy || page.page * walletPageSize >= page.total" @click="load(page.page + 1)">{{ label('next') }}</button>
      </div>
    </div>
    <template v-if="team.status === 'active' || owner || needsReview">
      <p class="text-sm">{{ label(team.status === 'active' ? 'walletHint' : 'debtHint') }}</p>
      <div v-if="direction === 'deposit'" class="space-y-2 text-sm">
        <button class="btn btn-secondary" type="button" data-testid="deposit-preview" :disabled="busy" @click="loadPreview">
          {{ label(preview ? 'refreshDeposit' : 'previewDeposit') }}
        </button>
        <div v-if="preview" class="space-y-1 break-words tabular-nums" role="status" data-testid="deposit-summary">
          <p>{{ label('depositAvailable') }} {{ preview.available }} USD · {{ label('pendingDebits') }} {{ preview.pending_debits }} USD</p>
          <p>{{ label('remainingReserve') }} {{ preview.reserved_amount }} USD · {{ label('frozen') }} {{ preview.frozen_balance }} USD</p>
          <p v-if="blocked">{{ label('depositBlocked') }}</p>
          <template v-else-if="preview.waiting_requests">
            <p>{{ label('depositRunning') }} {{ preview.waiting_requests }} · {{ label('waitingLimit') }} {{ preview.waiting_limit }} USD</p>
            <label v-if="canWait" class="flex items-start gap-2">
              <input v-model="wait" type="checkbox" class="mt-1" data-testid="deposit-wait" :disabled="busy" />
              {{ label('waitForSettlement') }}
            </label>
          </template>
          <p v-if="overLimit">{{ label('depositOverLimit') }}</p>
        </div>
      </div>
      <form class="flex flex-wrap items-end gap-3" @submit.prevent="prepare">
        <label>{{ label('direction') }}
          <select v-model="direction" class="input mt-1 block" data-testid="direction" :disabled="busy || needsReview">
            <option value="deposit">{{ label('deposit') }}</option>
            <option v-if="owner" value="withdraw">{{ label('withdraw') }}</option>
          </select>
        </label>
        <label class="min-w-0 grow">{{ label('amount') }}
          <input v-model.trim="amount" class="input mt-1 w-full" inputmode="decimal" data-testid="amount" maxlength="19" required :disabled="busy || needsReview" />
        </label>
        <button class="btn btn-primary" data-testid="transfer" :disabled="busy || !canPay">{{ label(pending ? 'retry' : direction) }}</button>
      </form>
      <div v-if="needsReview" class="space-y-2 break-all text-sm" data-testid="pending-transfer">
        <p v-if="storageError" role="alert">{{ label('storageError') }}</p>
        <p v-if="pending">{{ label('pendingTransfer') }} {{ pending.ref_id }}</p>
        <button class="btn btn-secondary" :disabled="busy" data-testid="clear-transfer" @click="clearing = true">{{ label('clearTransfer') }}</button>
      </div>
      <p v-if="receipt" class="break-all text-sm" data-testid="receipt">{{ receipt }}</p>
    </template>
    <details v-if="owner" class="space-y-3">
      <summary class="cursor-pointer" data-testid="ownership">{{ label('ownership') }}</summary>
      <div v-if="team.status === 'active'" class="flex flex-wrap items-end gap-2">
        <label class="min-w-0">{{ label('recipient') }}
          <select v-model="target" class="input mt-1 block w-full" data-testid="recipient" :disabled="busy">
            <option :value="0">—</option>
            <option v-for="row in eligible" :key="row.user_id" :value="row.user_id">#{{ row.user_id }} · {{ row.username }}</option>
          </select>
        </label>
        <button class="btn btn-secondary" data-testid="handover" :disabled="busy || !target || needsReview" @click="action = 'handover'">{{ label('handover') }}</button>
      </div>
      <button class="btn btn-secondary" data-testid="dissolve" :disabled="busy || needsReview" @click="action = 'dissolve'">{{ label('dissolve') }}</button>
    </details>
    <p v-if="error" role="alert" class="break-words">{{ error }}</p>
    <ConfirmDialog v-if="clearing" :show="true" :title="label('clearTransfer')" :message="label('clearHint')" danger @confirm="clearPending" @cancel="clearing = false" />
    <TeamActionDialog v-if="action" :title="`${label(action)} · #${team.id} ${team.name}`" :message="prompt" @cancel="action = null" @confirm="confirm" />
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { teamsAPI as api, teamAmount, teamAmountUnits, validBalance, walletPageSize, type Team, type TeamMember, type TeamVerification, type WalletRequest } from '@/api/teams'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorCode, extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import TeamActionDialog from './TeamActionDialog.vue'

const props = defineProps<{ team: Team; owner: boolean; members: TeamMember[] }>()
const emit = defineEmits<{ refresh: [] }>()
const { t } = useI18n()
const label = (key: string) => t(`teams.${key}`)
const auth = useAuthStore()
const app = useAppStore()
const router = useRouter()
const uid = auth.user!.id
const id = props.team.id
const storageKey = `team-transfer:${uid}:${id}`
const action = ref<WalletRequest['action'] | 'handover' | 'dissolve' | null>(null)
const busy = ref(false)
const clearing = ref(false)
const error = ref('')
const receipt = ref('')
const page = ref<Awaited<ReturnType<typeof api.walletEntries>> | null>(null)
const target = ref(0)
const eligible = computed(() => props.members.filter(row => row.status === 'active' && row.user_id !== uid))
let active = true
onBeforeUnmount(() => { active = false })
const pending = ref<WalletRequest | null>(null)
const storageError = ref(false)
const needsReview = computed(() => storageError.value || !!pending.value)
try {
  const raw = sessionStorage.getItem(storageKey)
  if (raw !== null) {
    const saved = JSON.parse(raw)
    const value = teamAmount(saved.amount)
    if (!['deposit', 'withdraw'].includes(saved.action) || !value || value === '0' || typeof saved.ref_id !== 'string'
      || !/^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/.test(saved.ref_id)) throw new Error()
    pending.value = { action: saved.action, amount: value, ref_id: saved.ref_id }
  }
} catch { storageError.value = true }
const direction = ref<WalletRequest['action']>(pending.value?.action ?? 'deposit')
const amount = ref(pending.value?.amount ?? '')
const preview = ref<Awaited<ReturnType<typeof api.depositPreview>> | null>(null)
const wait = ref(false)
const blocked = computed(() => !!preview.value && (preview.value.frozen_mismatch || preview.value.review_requests > 0 || teamAmount(preview.value.frozen_balance) !== '0'))
const canWait = computed(() => !blocked.value && !!preview.value?.waiting_requests && teamAmount(preview.value.waiting_limit) !== '0')
const overLimit = computed(() => {
  const value = teamAmount(amount.value)
  if (!value || !preview.value || pending.value || blocked.value) return false
  const limit = preview.value.waiting_limit ?? preview.value.available
  return teamAmountUnits(value) > teamAmountUnits(limit)
})
function clearPreview() {
  preview.value = null
  wait.value = false
}
watch(direction, clearPreview)
async function loadPreview() {
  if (busy.value || direction.value !== 'deposit' || auth.user?.id !== uid) return
  busy.value = true
  error.value = ''
  clearPreview()
  try {
    const result = await api.depositPreview(id)
    if (!active || auth.user?.id !== uid || direction.value !== 'deposit') return
    if (!result || !validBalance(result.balance) || !teamAmount(result.available)
      || ![result.frozen_balance, result.pending_debits, result.reserved_amount].every(v => validBalance(v) && !v.startsWith('-'))
      || ![result.active_requests, result.waiting_requests, result.review_requests].every(n => Number.isSafeInteger(n) && n >= 0)
      || typeof result.frozen_mismatch !== 'boolean' || result.waiting_requests > result.active_requests
      || (result.waiting_requests ? !teamAmount(result.waiting_limit) : result.waiting_limit !== undefined)) throw new Error(label('unconfirmed'))
    preview.value = result
  } catch (e) {
    if (active) error.value = extractApiErrorMessage(e, label('failed'))
  } finally { busy.value = false }
}
const canPay = computed(() => {
  // The previous receipt may already exist even if today's limit is zero.
  if (!pending.value && preview.value && (blocked.value || overLimit.value || (preview.value.waiting_requests && !wait.value))) return false
  const value = teamAmount(amount.value)
  return !storageError.value && value !== null && value !== '0' && (direction.value === 'deposit' ? props.owner || props.team.status === 'active' : props.owner)
})
const prompt = computed(() => {
  if (action.value === 'dissolve') return label('dissolveHint')
  if (action.value === 'handover') return `${label('transferHint')} #${target.value}`
  return `${label(direction.value)} ${amount.value} USD · ${label(wait.value && canWait.value ? 'waitForSettlement' : 'walletHint')}`
})
function prepare() {
  if (!busy.value && canPay.value) action.value = direction.value
}
function clearPending() {
  clearPreview()
  clearing.value = false
  try {
    sessionStorage.removeItem(storageKey)
    storageError.value = false
    pending.value = null
    amount.value = ''
  } catch { storageError.value = true }
}
async function load(index: number) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  page.value = null
  try {
    const result = await api.walletEntries(id, index)
    if (!active) return
    if (result?.page !== index || !Array.isArray(result.items) || result.items.some(row => row.team_id !== id)) throw new Error(label('unconfirmed'))
    page.value = result
  } catch (e) {
    if (active) error.value = extractApiErrorMessage(e, label('failed'))
  } finally { busy.value = false }
}
async function pay(proof: TeamVerification) {
  const value = teamAmount(amount.value)
  if (!canPay.value || !value) return
  if (!pending.value && !crypto.randomUUID) throw new Error(label('storageError'))
  const request = pending.value ?? { action: direction.value, amount: value, ref_id: crypto.randomUUID() }
  try {
    const raw = sessionStorage.getItem(storageKey)
    if (raw !== null) {
      const saved = JSON.parse(raw)
      if (saved.ref_id !== request.ref_id || saved.action !== request.action || teamAmount(saved.amount) !== value) throw new Error()
    }
    sessionStorage.setItem(storageKey, JSON.stringify(request))
  } catch { storageError.value = true; return }
  pending.value = request
  page.value = null
  receipt.value = ''
  const waitForSettlement = wait.value && canWait.value
  clearPreview()
  const result = await api.transferFunds(id, request, proof, waitForSettlement)
  if (!active) return
  const row = result?.ledger
  const signed = request.action === 'withdraw' ? `-${value}` : value
  if (row?.team_id !== id || row.actor_user_id !== uid || row.ref_id !== request.ref_id || row.action !== request.action
    || typeof row.amount !== 'string' || (row.amount.startsWith('-') ? `-${teamAmount(row.amount.slice(1))}` : teamAmount(row.amount)) !== signed
    || !validBalance(result.team_balance) || !validBalance(result.user_balance)
    || row.team_balance_after !== result.team_balance || row.user_balance_after !== result.user_balance) throw new Error(label('unconfirmed'))
  receipt.value = `${label(result.idempotent_replay ? 'replayed' : 'saved')} · ${row.ref_id} · ${label('after')} ${result.team_balance} · ${label('personal')} ${result.user_balance}`
  clearPending()
  void auth.refreshUser().catch(() => { if (active) error.value = label('refreshBalance') })
}
async function confirm(proof: TeamVerification) {
  const operation = action.value
  if (!active || busy.value || !operation || auth.user?.id !== uid) return
  action.value = null
  busy.value = true
  error.value = ''
  try {
    if (operation === 'deposit' || operation === 'withdraw') {
      await pay(proof)
    } else if (props.owner && !needsReview.value && operation === 'handover' && eligible.value.some(row => row.user_id === target.value)) {
      const result = await api.transferOwnership(id, target.value, proof)
      if (!active) return
      if (result?.id !== id || result.owner_user_id !== target.value || result.my_role !== 'admin') throw new Error(label('unconfirmed'))
      emit('refresh')
    } else if (props.owner && !needsReview.value && operation === 'dissolve') {
      const result = await api.dissolveTeam(id, proof)
      if (!active) return
      if (result?.team_id !== id || result.owner_user_id !== uid || !validBalance(result.refunded_amount) || result.refunded_amount.startsWith('-') || !validBalance(result.owner_balance)) throw new Error(label('unconfirmed'))
      app.showSuccess(`${label('refund')} ${result.refunded_amount} USD`)
      void auth.refreshUser().catch(() => app.showError(label('refreshBalance')))
      await router.replace('/teams')
    }
  } catch (e) {
    if (active) error.value = extractApiErrorCode(e) === 'TEAM_PASSWORD_REQUIRED' ? label('wrongPassword') : extractApiErrorMessage(e, label('failed'))
  } finally { busy.value = false }
}
</script>
