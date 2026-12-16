<template>
  <section class="card space-y-3 p-5" :aria-busy="loading">
    <h2 class="font-semibold">{{ label(manager ? 'teamUsage' : 'myUsage') }}</h2>
    <p class="text-sm">{{ label('periodHint') }}</p>
    <form data-testid="usage" class="flex flex-wrap items-end gap-3" @submit.prevent="query(false)">
      <label v-for="key in dates" :key="key" class="min-w-0">{{ label(key) }}
        <input v-model="period[key]" class="input mt-1 block w-full" type="date" :data-testid="key" :disabled="loading" required />
      </label>
      <button class="btn btn-primary" data-testid="summary" :disabled="!valid || loading">{{ label('summary') }}</button>
      <button v-if="manager" type="button" class="btn btn-secondary" data-testid="details" :disabled="!valid || loading" @click="query(true)">{{ label('details') }}</button>
    </form>
    <p v-if="!valid" role="alert">{{ label('invalidDates') }}</p>
    <p v-if="error" role="alert">{{ error }}</p>
    <div v-if="rows" data-testid="usage-results" class="overflow-x-auto">
      <table class="w-full text-left text-sm tabular-nums">
        <thead><tr><th class="py-2">{{ label('members') }}</th><th v-for="key in metrics" :key="key" class="whitespace-nowrap px-3 text-right">{{ label(key) }}</th></tr></thead>
        <tbody>
          <tr v-for="row in rows" :key="row.id" class="border-t dark:border-dark-700">
            <th class="min-w-32 break-words py-2 font-medium">{{ row.name }}</th>
            <td v-for="key in metrics" :key="key" class="px-3 text-right">{{ row.totals[key] }}</td>
          </tr>
        </tbody>
      </table>
      <p v-if="!rows.length">{{ t('common.noData') }}</p>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { teamsAPI as api, type Team, type UsageTotals } from '@/api/teams'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = defineProps<{ team: Team; manager: boolean }>()
const auth = useAuthStore()
const { t } = useI18n()
const label = (key: string) => t(`teams.${key}`)
const dates = ['start_date', 'end_date'] as const
const counts = ['requests', 'input_tokens', 'output_tokens', 'cache_tokens'] as const
const metrics = [...counts, 'total_cost', 'actual_cost'] as const
const day = 86_400_000
const today = Date.now()
const period = reactive({ start_date: new Date(today - 29 * day).toISOString().slice(0, 10), end_date: new Date(today).toISOString().slice(0, 10) })
const valid = computed(() => {
  const span = Date.parse(period.end_date) - Date.parse(period.start_date)
  return span >= 0 && span < 366 * day && dates.every(key => /^\d{4}-\d{2}-\d{2}$/.test(period[key]) && period[key] >= '0001-01-01')
})
const rows = ref<{ id: number; name: string; totals: UsageTotals }[] | null>(null)
const loading = ref(false)
const error = ref('')
let active = true
onBeforeUnmount(() => { active = false })
watch(period, () => {
  rows.value = null
  error.value = ''
})
function validTotals(row: UsageTotals) {
  return counts.every(key => Number.isSafeInteger(row[key]) && row[key] >= 0)
    && [row.total_cost, row.actual_cost].every(value => typeof value === 'string' && /^-?\d+(?:\.\d{1,8})?$/.test(value))
}
async function query(detailsOnly: boolean) {
  if (loading.value || !valid.value || (detailsOnly && !props.manager)) return
  rows.value = null
  loading.value = true
  error.value = ''
  const params = { ...period }
  const id = props.team.id
  try {
    const summary = detailsOnly ? null : await api.usageSummary(id, params)
    const members = detailsOnly ? await api.memberUsage(id, params) : summary?.members
    if (!active || dates.some(key => params[key] !== period[key])) return
    if ((!detailsOnly && (!summary || summary.team_id !== id || dates.some(key => summary[key] !== params[key]) || !validTotals(summary)))
      || !Array.isArray(members) || new Set(members.map(row => row.user_id)).size !== members.length
      || members.some(row => !Number.isSafeInteger(row.user_id) || row.user_id <= 0 || (!props.manager && row.user_id !== auth.user?.id) || !validTotals(row))) {
      throw new Error(label('unconfirmed'))
    }
    const result = members.map(row => ({
      id: row.user_id, totals: row as UsageTotals,
      name: `#${row.user_id} · ${row.status === 'removed' || row.role === 'removed' ? label('removed') : row.username}`,
    }))
    if (summary) result.unshift({ id: 0, name: label('total'), totals: summary })
    rows.value = result
  } catch (e) {
    if (active) error.value = extractApiErrorMessage(e, label('failed'))
  } finally {
    loading.value = false
  }
}
</script>
