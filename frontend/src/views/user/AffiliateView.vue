<template>
  <AppLayout>
    <div class="space-y-6">
      <div v-if="loading" class="flex justify-center py-12">
        <div
          class="h-8 w-8 animate-spin rounded-full border-2 border-primary-500 border-t-transparent"
        ></div>
      </div>

      <div v-else-if="!detail" role="alert" class="card p-5">
        {{ t('affiliate.loadFailed') }}
        <button class="btn btn-secondary btn-sm" @click="loadAffiliateDetail('reload')">{{ t('affiliate.sales.reload') }}</button>
      </div>
      <template v-else>
        <p v-if="!canInvite && !detail.is_agent" class="card p-5">{{ t('affiliate.sales.notAgent') }}</p>
        <div v-if="rebatesEnabled" class="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <div class="card p-5">
            <p class="flex items-center gap-1.5 text-sm text-gray-500 dark:text-dark-400">
              <Icon name="dollar" size="sm" class="text-primary-500" />
              {{ t('affiliate.stats.rebateRate') }}
            </p>
            <p class="mt-2 text-2xl font-semibold text-primary-600 dark:text-primary-400">
              {{ formattedRebateRate }}<span class="ml-0.5 text-base font-medium">%</span>
            </p>
            <p class="mt-1 text-xs text-gray-400 dark:text-dark-500">
              {{ t('affiliate.stats.rebateRateHint') }}
            </p>
          </div>
          <div class="card p-5">
            <p class="text-sm text-gray-500 dark:text-dark-400">{{ t('affiliate.stats.invitedUsers') }}</p>
            <p class="mt-2 text-2xl font-semibold text-gray-900 dark:text-white">
              {{ formatCount(detail.aff_count) }}
            </p>
          </div>
          <div class="card p-5">
            <p class="text-sm text-gray-500 dark:text-dark-400">{{ t('affiliate.stats.availableQuota') }}</p>
            <p class="mt-2 text-2xl font-semibold text-emerald-600 dark:text-emerald-400">
              {{ formatCurrency(detail.aff_quota) }}
            </p>
          </div>
          <div class="card p-5">
            <p class="text-sm text-gray-500 dark:text-dark-400">{{ t('affiliate.stats.totalQuota') }}</p>
            <p class="mt-2 text-2xl font-semibold text-gray-900 dark:text-white">
              {{ formatCurrency(detail.aff_history_quota) }}
            </p>
            <p v-if="detail.aff_frozen_quota > 0" class="mt-1 text-xs text-amber-600 dark:text-amber-400">
              {{ t('affiliate.stats.frozenQuota') }}: {{ formatCurrency(detail.aff_frozen_quota) }}
            </p>
          </div>
        </div>

        <div v-if="canInvite" class="card p-6">
          <h3 class="text-base font-semibold text-gray-900 dark:text-white">
            {{ t(agentSelling ? 'affiliate.sales.title' : 'affiliate.title') }}
          </h3>
          <p class="mt-1 text-sm text-gray-500 dark:text-dark-400">
            {{ t(agentSelling ? 'affiliate.sales.description' : 'affiliate.description') }}
          </p>

          <div class="mt-5 grid gap-4 md:grid-cols-2">
            <div class="space-y-2">
              <p class="text-sm font-medium text-gray-700 dark:text-gray-300">{{ t('affiliate.yourCode') }}</p>
              <div class="flex flex-col items-stretch gap-2 rounded-xl border border-gray-200 bg-gray-50 px-3 py-2 dark:border-dark-700 dark:bg-dark-900 sm:flex-row sm:items-center">
                <code class="min-w-0 break-all text-sm font-semibold text-gray-900 dark:text-white sm:flex-1 sm:truncate">{{ detail.aff_code }}</code>
                <button class="btn btn-secondary btn-sm w-full sm:w-auto sm:shrink-0" @click="copyCode">
                  <Icon name="copy" size="sm" />
                  <span>{{ t('affiliate.copyCode') }}</span>
                </button>
              </div>
            </div>

            <div class="space-y-2">
              <p class="text-sm font-medium text-gray-700 dark:text-gray-300">{{ t('affiliate.inviteLink') }}</p>
              <div class="flex flex-col items-stretch gap-2 rounded-xl border border-gray-200 bg-gray-50 px-3 py-2 dark:border-dark-700 dark:bg-dark-900 sm:flex-row sm:items-center">
                <code class="min-w-0 break-all text-sm text-gray-700 dark:text-gray-300 sm:flex-1 sm:truncate">{{ inviteLink }}</code>
                <button class="btn btn-secondary btn-sm w-full sm:w-auto sm:shrink-0" @click="copyInviteLink">
                  <Icon name="copy" size="sm" />
                  <span>{{ t('affiliate.copyLink') }}</span>
                </button>
              </div>
            </div>
          </div>

          <div v-if="rebatesEnabled" class="mt-5 rounded-xl border border-primary-200 bg-primary-50 p-4 dark:border-primary-900/40 dark:bg-primary-900/20">
            <p class="text-sm font-medium text-primary-800 dark:text-primary-200">{{ t('affiliate.tips.title') }}</p>
            <ul class="mt-2 space-y-1 text-sm text-primary-700 dark:text-primary-300">
              <li>1. {{ t('affiliate.tips.line1') }}</li>
              <li>2. {{ t('affiliate.tips.line2', { rate: `${formattedRebateRate}%` }) }}</li>
              <li>3. {{ t('affiliate.tips.line3') }}</li>
              <li v-if="detail.aff_frozen_quota > 0">4. {{ t('affiliate.tips.line4') }}</li>
            </ul>
          </div>
        </div>

        <section v-if="detail.is_agent === true" class="card space-y-4 p-4 sm:p-6" :aria-busy="agentBusy">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="font-semibold">{{ t('affiliate.sales.prices') }}</h3>
            <button class="btn btn-secondary btn-sm" data-testid="reload-agent" :disabled="agentBusy || transferring" @click="loadAffiliateDetail('reload')">
              {{ t('affiliate.sales.reload') }}
            </button>
          </div>
          <p v-if="!agentSelling" class="text-sm text-gray-500 dark:text-dark-400">{{ t('affiliate.sales.off') }}</p>
          <p v-if="agentError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ agentError }}</p>
          <template v-if="agent">
            <p v-if="!agent.groups.length" class="text-sm">{{ t('affiliate.sales.emptyGroups') }}</p>
            <div v-for="group in agent.groups" :key="group.group_id" class="border-t border-gray-100 pt-4 dark:border-dark-700">
              <div class="flex flex-wrap items-end justify-between gap-3">
                <div class="min-w-0 break-words">
                  <strong>{{ group.group_name }}</strong>
                  <p class="text-sm text-gray-500 dark:text-dark-400">
                    {{ t('affiliate.sales.purchase') }} ×{{ group.purchase_multiplier }}
                    <span v-if="!group.enabled"> · {{ t('affiliate.sales.disabled') }}</span>
                  </p>
                </div>
                <div class="flex max-w-full items-end gap-2">
                  <label class="min-w-0 text-sm">
                    {{ t('affiliate.sales.sell') }}
                    <input :id="`agent-rate-${group.group_id}`" v-model="group.draft" type="number" inputmode="decimal"
                      class="input mt-1 w-36 max-w-full" step="0.000001" :min="group.purchase_multiplier" max="100"
                      :disabled="agentBusy || !agentSelling || !group.enabled" :aria-invalid="!validRate(group)" />
                  </label>
                  <button class="btn btn-primary shrink-0" data-testid="save-agent-rate" :disabled="!canSave(group)" @click="saveRate(group)">
                    {{ t('common.save') }}
                  </button>
                </div>
              </div>
              <p v-if="!validRate(group)" class="mt-2 text-sm text-red-600 dark:text-red-400">{{ t('affiliate.sales.validation') }}</p>
            </div>
            <h3 class="border-t border-gray-100 pt-4 font-semibold dark:border-dark-700">{{ t('affiliate.sales.history') }}</h3>
            <dl class="grid gap-3 text-sm sm:grid-cols-3">
              <div v-for="key in totalKeys" :key="key" class="rounded-lg bg-gray-50 p-3 dark:bg-dark-900">
                <dt>{{ t(key === 'commission' ? 'affiliate.sales.total' : `affiliate.sales.${key}`) }}</dt>
                <dd class="break-all font-semibold tabular-nums">${{ agent.totals[key] }}</dd>
              </div>
            </dl>
            <p v-if="!agent.entries.length" class="text-sm">{{ t('affiliate.sales.empty') }}</p>
            <ul class="divide-y divide-gray-100 text-sm dark:divide-dark-700">
              <li v-for="row in agent.entries" :key="row.id" class="flex flex-wrap justify-between gap-2 py-3">
                <div class="min-w-0 break-words">
                  {{ row.group_name || `#${row.group_id}` }} · {{ row.user_email || `#${row.user_id}` }}
                  <p class="text-xs text-gray-500 dark:text-dark-400">{{ formatDateTime(row.created_at) }} · #{{ row.id }}</p>
                </div>
                <div class="max-w-full break-all text-right tabular-nums">
                  <span v-if="row.kind === 'refund'">{{ t('affiliate.sales.refund') }} </span>${{ row.commission_amount }}
                  <p class="text-xs text-gray-500 dark:text-dark-400">{{ t(`affiliate.sales.${row.settlement_status}`) }}</p>
                </div>
              </li>
            </ul>
            <button v-if="agent.more" data-testid="more-agent-entries" class="btn btn-secondary" :disabled="agentBusy" @click="loadMore">
              {{ t('affiliate.sales.more') }}
            </button>
          </template>
        </section>

        <div v-if="rebatesEnabled || detail.aff_quota > 0 || detail.aff_frozen_quota > 0" class="card p-6">
          <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div>
              <h3 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('affiliate.transfer.title') }}</h3>
              <p class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ t('affiliate.transfer.description') }}</p>
            </div>
            <button
              class="btn btn-primary"
              :disabled="transferring || agentBusy || detail.aff_quota <= 0"
              @click="transferQuota"
            >
              <Icon v-if="transferring" name="refresh" size="sm" class="animate-spin" />
              <Icon v-else name="dollar" size="sm" />
              <span>{{ transferring ? t('affiliate.transfer.transferring') : t('affiliate.transfer.button') }}</span>
            </button>
          </div>
          <p v-if="detail.aff_quota <= 0" class="mt-3 text-sm text-amber-600 dark:text-amber-400">
            {{ t('affiliate.transfer.empty') }}
          </p>
        </div>

        <div v-if="canInvite || detail.invitees.length" class="card p-6">
          <h3 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('affiliate.invitees.title') }}</h3>
          <div v-if="detail.invitees.length === 0" class="mt-4 rounded-xl border border-dashed border-gray-300 p-6 text-center text-sm text-gray-500 dark:border-dark-700 dark:text-dark-400">
            {{ t('affiliate.invitees.empty') }}
          </div>
          <div v-else class="mt-4 overflow-x-auto">
            <table class="w-full min-w-[560px] text-left text-sm">
              <thead>
                <tr class="border-b border-gray-200 text-gray-500 dark:border-dark-700 dark:text-dark-400">
                  <th class="px-3 py-2 font-medium">{{ t('affiliate.invitees.columns.email') }}</th>
                  <th class="px-3 py-2 font-medium">{{ t('affiliate.invitees.columns.username') }}</th>
                  <th v-if="rebatesEnabled" class="px-3 py-2 font-medium text-right">{{ t('affiliate.invitees.columns.rebate') }}</th>
                  <th class="px-3 py-2 font-medium">{{ t('affiliate.invitees.columns.joinedAt') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="item in detail.invitees"
                  :key="item.user_id"
                  class="border-b border-gray-100 last:border-b-0 dark:border-dark-800"
                >
                  <td class="px-3 py-3 text-gray-900 dark:text-white">{{ item.email || '-' }}</td>
                  <td class="px-3 py-3 text-gray-700 dark:text-gray-300">{{ item.username || '-' }}</td>
                  <td v-if="rebatesEnabled" class="px-3 py-3 text-right font-medium text-emerald-600 dark:text-emerald-400">{{ formatCurrency(item.total_rebate) }}</td>
                  <td class="px-3 py-3 text-gray-700 dark:text-gray-300">{{ formatDateTime(item.created_at) || '-' }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </template>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import userAPI from '@/api/user'
import type { AgentGroupRate, AgentLedgerTotals, AgentUsageSettlement, UserAffiliateDetail } from '@/types'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { useClipboard } from '@/composables/useClipboard'
import { formatCurrency, formatDateTime } from '@/utils/format'
import { extractApiErrorMessage } from '@/utils/apiError'

const { t } = useI18n()
const appStore = useAppStore()
const authStore = useAuthStore()
const { copyToClipboard } = useClipboard()

const loading = ref(true)
const transferring = ref(false)
const detail = ref<UserAffiliateDetail | null>(null)

const rebatesEnabled = computed(() => appStore.cachedPublicSettings?.affiliate_enabled === true)
const agentSelling = computed(() => detail.value?.is_agent === true && appStore.cachedPublicSettings?.agent_reseller_enabled === true)
const canInvite = computed(() => rebatesEnabled.value || agentSelling.value)
const totalKeys = ['commission', 'pending', 'settled'] as const
const pageSize = 100
type EditableRate = AgentGroupRate & { draft: number | '' }
const agent = ref<{
  groups: EditableRate[]
  totals: AgentLedgerTotals
  entries: AgentUsageSettlement[]
  more: boolean
} | null>(null)
const agentError = ref('')
const agentBusy = ref(false)

function validRate({ draft, purchase_multiplier }: EditableRate) {
  return typeof draft === 'number' && draft >= purchase_multiplier && draft <= 100 && Number(draft.toFixed(6)) === draft
}

function canSave(group: EditableRate) {
  return !agentBusy.value && agentSelling.value && group.enabled && validRate(group) && group.draft !== group.sell_multiplier
}

async function loadAgent() {
  if (agentBusy.value || detail.value?.is_agent !== true) return
  agentBusy.value = true
  agentError.value = ''
  agent.value = null
  try {
    const [groups, totals, entries] = await Promise.all([
      userAPI.getMyAgentGroupRates(), userAPI.getMyAgentTotals(), userAPI.getMyAgentSettlements(pageSize),
    ])
    agent.value = {
      groups: groups.map(group => ({ ...group, draft: group.sell_multiplier })),
      totals, entries, more: entries.length === pageSize,
    }
  } catch (error) {
    agentError.value = extractApiErrorMessage(error, t('affiliate.sales.loadFailed'))
  } finally {
    agentBusy.value = false
  }
}

async function loadMore() {
  const data = agent.value
  const last = data?.entries.at(-1)
  if (!data?.more || !last || agentBusy.value) return
  agentBusy.value = true
  try {
    const entries = await userAPI.getMyAgentSettlements(pageSize, last.id)
    data.entries.push(...entries)
    data.more = entries.length === pageSize
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('affiliate.sales.loadFailed')))
  } finally {
    agentBusy.value = false
  }
}

async function saveRate(group: EditableRate) {
  if (group.draft === '' || !canSave(group)) return
  const rate = group.draft
  agentBusy.value = true
  try {
    const result = await userAPI.updateMyAgentSellMultiplier(group.group_id, rate)
    if (result?.group_id !== group.group_id || result.sell_multiplier !== rate) {
      appStore.showError(t('affiliate.sales.saveFailed'))
      return
    }
    group.sell_multiplier = rate
    appStore.showSuccess(t('affiliate.sales.saved'))
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('affiliate.sales.saveFailed')))
  } finally {
    agentBusy.value = false
  }
}

const inviteLink = computed(() => {
  if (!detail.value) return ''
  if (typeof window === 'undefined') return `/register?aff=${encodeURIComponent(detail.value.aff_code)}`
  return `${window.location.origin}/register?aff=${encodeURIComponent(detail.value.aff_code)}`
})

// Rebate rate is a percentage in the range [0, 100]; backend already clamps it.
// We trim trailing zeros (e.g. 20.00 → "20", 12.50 → "12.5") for a cleaner UI.
const formattedRebateRate = computed(() => {
  const v = detail.value?.effective_rebate_rate_percent ?? 0
  const rounded = Math.round(v * 100) / 100
  return Number.isInteger(rounded) ? String(rounded) : rounded.toString()
})

function formatCount(value: number): string {
  return value.toLocaleString()
}

async function loadAffiliateDetail(mode: 'initial' | 'reload' | 'transfer' = 'initial'): Promise<void> {
  loading.value = mode !== 'transfer'
  try {
    if (mode === 'reload' && !await appStore.fetchPublicSettings(true)) {
      throw new Error(t('affiliate.loadFailed'))
    }
    detail.value = await userAPI.getAffiliateDetail()
    if (!detail.value.is_agent) agent.value = null
    else if (mode !== 'transfer' || !agent.value) void loadAgent()
  } catch (error) {
    detail.value = null
    agent.value = null
    appStore.showError(extractApiErrorMessage(error, t('affiliate.loadFailed')))
  } finally {
    loading.value = false
  }
}

async function copyCode(): Promise<void> {
  if (!detail.value?.aff_code) return
  await copyToClipboard(detail.value.aff_code, t('affiliate.codeCopied'))
}

async function copyInviteLink(): Promise<void> {
  if (!inviteLink.value) return
  await copyToClipboard(inviteLink.value, t('affiliate.linkCopied'))
}

async function transferQuota(): Promise<void> {
  if (!detail.value || detail.value.aff_quota <= 0 || transferring.value) return
  transferring.value = true
  try {
    const resp = await userAPI.transferAffiliateQuota()
    appStore.showSuccess(t('affiliate.transfer.success', { amount: formatCurrency(resp.transferred_quota) }))
    await Promise.all([
      loadAffiliateDetail('transfer'),
      authStore.refreshUser().catch(() => undefined),
    ])
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('affiliate.transferFailed')))
  } finally {
    transferring.value = false
  }
}

onMounted(() => {
  void loadAffiliateDetail()
})
</script>
