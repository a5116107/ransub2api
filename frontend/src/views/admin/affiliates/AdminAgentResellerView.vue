<template>
  <AppLayout>
    <div class="grid min-w-0 gap-5 xl:grid-cols-[18rem_minmax(0,1fr)]">
      <section class="card min-w-0 space-y-3 self-start p-4">
        <form class="flex gap-2" @submit.prevent="searchAgents">
          <input v-model="search" type="search" class="input min-w-0" :aria-label="label('search')" :placeholder="label('search')" />
          <button class="btn btn-secondary shrink-0" :disabled="saving || searching">{{ t('admin.affiliates.records.search') }}</button>
        </form>
        <p v-if="searching">{{ t('common.loading') }}</p>
        <p v-else-if="searchError" role="alert">{{ searchError }}</p>
        <p v-else-if="!profiles.length" class="text-sm">{{ label('empty') }}</p>
        <div class="max-h-64 space-y-2 overflow-y-auto xl:max-h-[65vh]">
          <button v-for="item in profiles" :key="item.user_id" class="w-full rounded-lg border p-3 text-left text-sm"
            :class="profile?.user_id === item.user_id ? 'border-primary-500 bg-primary-50 dark:bg-primary-900/20' : 'border-gray-200 dark:border-dark-700'"
            :disabled="saving" :data-testid="`profile-${item.user_id}`" @click="selectAgent(item)">
            <span class="break-all font-semibold">{{ item.username || item.email }}</span>
            <span class="block break-all text-xs">#{{ item.user_id }} · {{ label(item.is_agent ? 'agent' : 'customer') }} · {{ item.email }}</span>
          </button>
        </div>
      </section>
      <div v-if="profile" class="min-w-0 space-y-5" :aria-busy="busy">
        <section class="card flex flex-wrap items-center justify-between gap-3 p-4">
          <h2 class="break-all font-semibold">#{{ profile.user_id }} · {{ profile.email }}</h2>
          <div class="flex flex-wrap gap-2">
            <button class="btn btn-secondary" data-testid="reload" :disabled="busy" @click="selectAgent(profile)">{{ t('affiliate.sales.reload') }}</button>
            <button class="btn btn-primary" data-testid="access" :disabled="busy || !data" @click="toggleAccess(profile)">
              {{ label(profile.is_agent ? 'revoke' : 'grant') }}
            </button>
          </div>
        </section>
        <p v-if="loading">{{ t('common.loading') }}</p>
        <p v-if="readError" role="alert">{{ readError }}</p>
        <template v-if="data">
          <section class="card space-y-4 p-4">
            <h2 class="font-semibold">{{ label('groups') }}</h2>
            <p class="text-sm">{{ label('groupHint') }}</p>
            <form v-if="profile.is_agent" class="flex flex-wrap items-end gap-3" @submit.prevent="addGroup">
              <label class="min-w-0 text-sm">{{ label('chooseGroup') }}
                <select v-model="newGroup" data-testid="new-group" class="input block max-w-full" :disabled="busy">
                  <option :value="0">{{ label('chooseGroup') }}</option>
                  <option v-for="g in available" :key="g.id" :value="g.id">{{ g.name }}</option>
                </select>
              </label>
              <label class="text-sm">{{ t('affiliate.sales.purchase') }}
                <input v-model="newRate" class="input block w-36" type="number" data-testid="new-rate" min="0" max="100" step="0.000001" :disabled="busy" />
              </label>
              <button class="btn btn-primary" data-testid="add-group" :disabled="!canAdd">{{ label('assign') }}</button>
            </form>
            <p v-if="!data.rates.length" class="text-sm">{{ t('affiliate.sales.emptyGroups') }}</p>
            <div v-for="rate in data.rates" :key="rate.group_id" class="flex flex-wrap items-end gap-3 border-t pt-3 text-sm dark:border-dark-700">
              <div class="min-w-0 flex-1 basis-36 break-words">
                <strong>{{ rate.group_name }} · #{{ rate.group_id }}</strong>
                <p>{{ t('affiliate.sales.sell') }} ×{{ rate.sell_multiplier }}</p>
                <p v-if="!rate.enabled">{{ t('affiliate.sales.disabled') }}</p>
              </div>
              <label>{{ t('affiliate.sales.purchase') }}
                <input v-model="rate.draft" type="number" class="input block w-36" min="0" :max="rate.sell_multiplier" step="0.000001"
                  :data-testid="`rate-${rate.group_id}`" :aria-invalid="!validAgentRate(rate.draft, 0, rate.sell_multiplier)" :disabled="busy || !profile.is_agent" />
              </label>
              <button class="btn btn-secondary" :data-testid="`save-${rate.group_id}`" :disabled="!canSave(rate)" @click="saveRate(rate)">{{ t('common.save') }}</button>
              <button class="btn btn-secondary" :data-testid="`toggle-${rate.group_id}`" :disabled="busy || !profile.is_agent" @click="toggleGroup(rate)">
                {{ label(rate.enabled ? 'disable' : 'enable') }}
              </button>
            </div>
          </section>
          <section class="card space-y-4 p-4">
            <p class="text-sm">{{ label('period') }}</p>
            <div class="flex flex-wrap items-end gap-3">
              <label class="min-w-0 text-sm">{{ label('start') }}<input v-model="start" type="datetime-local" class="input block min-w-0" :disabled="busy" /></label>
              <label class="min-w-0 text-sm">{{ label('end') }}<input v-model="end" type="datetime-local" class="input block min-w-0" :disabled="busy" /></label>
              <button class="btn btn-primary" data-testid="settle" :disabled="busy || !period" @click="settle">{{ label('settle') }}</button>
            </div>
            <p v-if="receipt" role="status" class="break-all text-sm font-medium">{{ receipt }}</p>
            <AgentCommissionLedger :totals="data.totals" :entries="data.entries" :more="data.more" :busy="busy" @more="loadMore">
              <template #default="{ row }">
                <span v-if="row.settlement_batch_id" class="text-xs">#{{ row.settlement_batch_id }}</span>
                <button v-if="canReverse(row)" :data-testid="`reverse-${row.id}`" class="btn btn-secondary btn-sm" :disabled="busy" @click="reverse(row)">{{ label('reverse') }}</button>
              </template>
            </AgentCommissionLedger>
          </section>
        </template>
      </div>
      <p v-else class="card p-5 text-sm">{{ label('select') }}</p>
    </div>
    <ConfirmDialog :show="!!confirmation" :title="t('common.confirm')" :message="confirmation?.message ?? ''" danger @confirm="confirm" @cancel="confirmation = null" />
    <TotpStepUpDialog :controller="stepUp" />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import AgentCommissionLedger from '@/components/common/AgentCommissionLedger.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useStepUp, isStepUpBlocked, isStepUpCancelled, stepUpBlockReason } from '@/composables/useStepUp'
import { affiliatesAPI as api, type AgentProfile } from '@/api/admin/affiliates'
import groupsAPI from '@/api/admin/groups'
import { validAgentRate } from '@/api/agentLedger'
import type { AdminGroup, AgentGroupRate, AgentLedgerTotals, AgentUsageSettlement } from '@/types'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import { completeAffiliateOperation, prepareAffiliateOperation } from './affiliateWithdrawOperation'

type Rate = AgentGroupRate & { draft: number | '' }
type Change = () => Promise<string | void>
const { t } = useI18n()
const label = (key: string) => t(`admin.affiliates.agents.${key}`)
const app = useAppStore()
const stepUp = useStepUp()
const search = ref('')
const profiles = ref<AgentProfile[]>([])
const profile = ref<AgentProfile | null>(null)
const data = ref<{ groups: AdminGroup[]; rates: Rate[]; entries: AgentUsageSettlement[]; totals: AgentLedgerTotals; more: boolean } | null>(null)
const searching = ref(false)
const loading = ref(false)
const saving = ref(false)
const searchError = ref('')
const readError = ref('')
const receipt = ref('')
const confirmation = ref<{ message: string; run: Change } | null>(null)
const busy = computed(() => saving.value || loading.value || !!confirmation.value)
const newGroup = ref(0)
const newRate = ref<number | ''>(1)
const available = computed(() => data.value?.groups.filter(g => g.subscription_type === 'standard' && !data.value?.rates.some(r => r.group_id === g.id)) ?? [])
const canAdd = computed(() => !busy.value && profile.value?.is_agent && available.value.some(g => g.id === newGroup.value) && validAgentRate(newRate.value, 0, 100))
const reversed = computed(() => new Set(data.value?.entries.map(entry => entry.original_id)))
const canReverse = (row: AgentUsageSettlement) => row.kind === 'accrual' && !reversed.value.has(row.id)
let selection = 0

async function searchAgents() {
  if (saving.value || searching.value || confirmation.value) return
  selection++
  loading.value = false
  profile.value = null
  data.value = null
  profiles.value = []
  searchError.value = ''
  searching.value = true
  try {
    profiles.value = await api.listAgents(search.value.trim())
  } catch (error) {
    searchError.value = extractApiErrorMessage(error, label('failed'))
  } finally {
    searching.value = false
  }
}

function selectAgent(item: AgentProfile) {
  if (saving.value || confirmation.value) return
  if (profile.value?.user_id !== item.user_id) {
    const now = new Date()
    start.value = localTime(new Date(now.getFullYear(), now.getMonth(), 1))
    end.value = localTime(now)
  }
  receipt.value = ''
  profile.value = item
  void readAgent(item)
}

async function readAgent(item: AgentProfile) {
  const id = item.user_id
  const generation = ++selection
  data.value = null
  newGroup.value = 0
  newRate.value = 1
  loading.value = true
  readError.value = ''
  try {
    // The ledger remains readable after revocation, so it cannot establish agent status.
    const [matches, groups, rates, entries, totals] = await Promise.all([
      api.listAgents(item.email), groupsAPI.getAll(), api.listAgentRates(id), api.listAgentLedger(id), api.getAgentTotals(id),
    ])
    if (generation !== selection) return
    const current = matches.find(candidate => candidate.user_id === id)
    if (!current || typeof current.is_agent !== 'boolean') throw new Error(label('failed'))
    Object.assign(item, current)
    data.value = { groups, rates: rates.map(r => ({ ...r, draft: r.purchase_multiplier })), entries, totals, more: entries.length === 100 }
  } catch (error) {
    if (generation === selection) readError.value = extractApiErrorMessage(error, label('failed'))
  } finally {
    if (generation === selection) loading.value = false
  }
}

async function loadMore() {
  const current = data.value
  const last = current?.entries.at(-1)
  if (busy.value || !current?.more || !last || !profile.value) return
  loading.value = true
  try {
    const page = await api.listAgentLedger(profile.value.user_id, last.id)
    if (data.value !== current) return
    current.entries.push(...page)
    current.more = page.length === 100
  } catch (error) {
    if (data.value === current) app.showError(extractApiErrorMessage(error, label('failed')))
  } finally {
    if (data.value === current) loading.value = false
  }
}

function ensure(confirmed: boolean) {
  if (!confirmed) throw new Error(label('unconfirmed'))
}

async function change(run: Change) {
  const item = profile.value
  if (!item || !data.value || busy.value) return
  saving.value = true
  receipt.value = ''
  try {
    const result = await stepUp.run(run)
    receipt.value = result || ''
    app.showSuccess(result || label('saved'))
    await readAgent(item)
  } catch (error) {
    if (isStepUpCancelled(error)) return
    if (isStepUpBlocked(error)) {
      app.showError(t(stepUpBlockReason(error) === 'STEP_UP_ADMIN_API_KEY_FORBIDDEN' ? 'stepUp.adminApiKeyForbidden' : 'stepUp.notEnabled'))
    } else {
      app.showError(extractApiErrorMessage(error, label('unconfirmed')))
    }
  } finally {
    saving.value = false
  }
}

function confirm() {
  const action = confirmation.value
  confirmation.value = null
  if (action) void change(action.run)
}

function toggleAccess(item: AgentProfile) {
  const id = item.user_id
  const enabled = !item.is_agent
  confirmation.value = {
    message: t('admin.affiliates.agents.confirmAccess', { email: item.email, id, action: label(enabled ? 'grant' : 'revoke') }),
    run: async () => {
      const result = await api.setAgentEnabled(id, enabled)
      ensure(result?.user_id === id && result.is_agent === enabled)
      item.is_agent = enabled
    },
  }
}

function canSave(row: Rate) {
  return !busy.value && profile.value?.is_agent && row.draft !== row.purchase_multiplier && validAgentRate(row.draft, 0, row.sell_multiplier)
}
function addGroup() {
  if (canAdd.value && newRate.value !== '') setPurchase(newGroup.value, newRate.value)
}
function saveRate(row: Rate) {
  if (canSave(row) && row.draft !== '') setPurchase(row.group_id, row.draft)
}
function setPurchase(group: number, rate: number) {
  const id = profile.value!.user_id
  void change(async () => {
    const result = await api.setAgentPurchaseRate(id, group, rate)
    ensure(result?.agent_user_id === id && result.group_id === group && result.purchase_multiplier === rate)
  })
}
function toggleGroup(row: Rate) {
  if (!profile.value?.is_agent) return
  const id = profile.value.user_id
  const enabled = !row.enabled
  void change(async () => {
    const result = await api.setAgentGroupEnabled(id, row.group_id, enabled)
    ensure(result?.agent_user_id === id && result.group_id === row.group_id && result.enabled === enabled)
  })
}

const localTime = (date: Date) => new Date(+date - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16)
const start = ref('')
const end = ref('')
const period = computed(() => {
  const from = new Date(start.value)
  const to = new Date(end.value)
  const duration = +to - +from
  if (!(duration > 0 && duration <= 366 * 86400000) || localTime(from) !== start.value || localTime(to) !== end.value) return null
  return { period_start: from.toISOString(), period_end: to.toISOString() }
})
function settle() {
  const id = profile.value?.user_id
  const range = period.value
  if (!id || !range) return
  confirmation.value = {
    message: t('admin.affiliates.agents.confirmSettle', { id, start: start.value, end: end.value }),
    run: async () => {
      const op = prepareAffiliateOperation('agent-settle', `${id}:${range.period_start}:${range.period_end}`)
      const result = await api.settleAgent(id, { ...range, operation_id: op.key })
      ensure(result?.agent_user_id === id && Number.isSafeInteger(result.id) && result.id > 0
        && Number.isSafeInteger(result.entry_count) && result.entry_count > 0 && result.entry_count <= 50000
        && typeof result.amount === 'string' && /^-?\d+(?:\.\d{1,8})?$/.test(result.amount)
        && Date.parse(result.period_start) === Date.parse(range.period_start) && Date.parse(result.period_end) === Date.parse(range.period_end))
      completeAffiliateOperation(op)
      const info = t('admin.affiliates.agents.batch', { id: result.id, count: result.entry_count, amount: `$${result.amount}` })
      return result.replayed ? `${label('replay')} · ${info}` : info
    },
  }
}
function reverse(row: AgentUsageSettlement) {
  const id = profile.value?.user_id
  if (!id || !canReverse(row)) return
  confirmation.value = {
    message: t('admin.affiliates.agents.confirmReverse', { id, entry: row.id, amount: `$${row.commission_amount}` }),
    run: async () => {
      const op = prepareAffiliateOperation('agent-reverse', `${id}:${row.id}`)
      const result = await api.reverseAgentUsage(id, row.id, op.key)
      ensure(result?.agent_user_id === id && result.entry_id === row.id && result.reversed === true)
      completeAffiliateOperation(op)
    },
  }
}
onMounted(searchAgents)
</script>
