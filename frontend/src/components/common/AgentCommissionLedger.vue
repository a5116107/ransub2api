<template>
  <h3 class="border-t border-gray-100 pt-4 font-semibold dark:border-dark-700">{{ t('affiliate.sales.history') }}</h3>
  <dl class="grid gap-3 text-sm sm:grid-cols-3">
    <div v-for="key in totalKeys" :key="key" class="rounded-lg bg-gray-50 p-3 dark:bg-dark-900">
      <dt>{{ t(key === 'commission' ? 'affiliate.sales.total' : `affiliate.sales.${key}`) }}</dt>
      <dd class="break-all font-semibold tabular-nums">${{ totals[key] }}</dd>
    </div>
  </dl>
  <p v-if="!entries.length" class="text-sm">{{ t('affiliate.sales.empty') }}</p>
  <ul class="divide-y divide-gray-100 text-sm dark:divide-dark-700">
    <li v-for="row in entries" :key="row.id" class="flex flex-wrap justify-between gap-2 py-3">
      <div class="min-w-0 break-words">
        {{ row.group_name || `#${row.group_id}` }} · {{ row.user_email || `#${row.user_id}` }}
        <p class="text-xs text-gray-500 dark:text-dark-400">{{ formatDateTime(row.created_at) }} · #{{ row.id }}</p>
      </div>
      <div class="max-w-full break-all text-right tabular-nums">
        <span v-if="row.kind === 'refund'">{{ t('affiliate.sales.refund') }} </span>${{ row.commission_amount }}
        <p class="text-xs text-gray-500 dark:text-dark-400">{{ t(`affiliate.sales.${row.settlement_status}`) }}</p>
      </div>
      <slot :row="row" />
    </li>
  </ul>
  <button v-if="more" data-testid="more-agent-entries" class="btn btn-secondary" :disabled="busy" @click="emit('more')">
    {{ t('affiliate.sales.more') }}
  </button>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { formatDateTime } from '@/utils/format'
import type { AgentLedgerTotals, AgentUsageSettlement } from '@/types'

defineProps<{ totals: AgentLedgerTotals; entries: AgentUsageSettlement[]; more: boolean; busy: boolean }>()
const emit = defineEmits<{ more: [] }>()
const { t } = useI18n()
const totalKeys = ['commission', 'pending', 'settled'] as const
</script>
