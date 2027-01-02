<template>
  <section class="space-y-2 rounded-xl border border-gray-200 bg-gray-50 p-3 dark:border-dark-600 dark:bg-dark-800" data-testid="modeltrace-scheduled-result" :aria-label="t(p + '.title')">
    <header class="flex flex-wrap items-center justify-between gap-2">
      <h4 class="text-sm font-medium">{{ t(p + '.title') }}</h4>
      <span class="rounded-full px-2 py-0.5 text-xs font-medium" :class="tone" role="status" data-testid="modeltrace-current-verdict">{{ t(p + '.states.' + state) }}</span>
    </header>
    <p class="break-words text-xs text-gray-600 dark:text-gray-300">{{ model || result?.requested_model || '—' }}<template v-if="result?.scope"> → {{ result.scope.model }} · {{ result.scope.protocol }} · {{ result.scope.reasoning_effort }}<span v-if="result.scope.speed"> · {{ result.scope.speed }}</span></template></p>
    <p class="text-xs" data-testid="modeltrace-current-reason">{{ t(p + '.reasons.' + reason) }}</p>
    <p v-if="historicalReason" class="text-xs text-gray-600 dark:text-gray-300" data-testid="modeltrace-historical-reason">{{ historicalReason }}</p>
    <p v-if="sampleCount !== null" class="text-xs text-gray-500 dark:text-gray-400">{{ t(p + '.samples', { count: sampleCount }) }}</p>
    <p v-if="result?.observed_at" class="text-xs text-gray-500 dark:text-gray-400">{{ t(p + '.observedAt') }} {{ formatDateTimeToMinute(result.observed_at, locale) }}</p>
    <p v-if="validity?.valid_until && state !== 'unknown'" class="text-xs text-gray-500 dark:text-gray-400">{{ t(p + '.validUntil') }} {{ formatDateTimeToMinute(validity.valid_until, locale) }}</p>
    <MonitoringProbeBudgetNotice v-if="result?.budget_deferral" :deferral="result.budget_deferral" :title="t('modelTrace.budgetPaused')" />
    <p class="text-xs text-amber-800 dark:text-amber-200" data-testid="modeltrace-non-identity">{{ t(p + '.nonIdentity') }}</p>
    <button v-if="canRefresh" type="button" class="btn btn-secondary text-xs" :disabled="loading" data-testid="modeltrace-review" @click="emit('refresh')">{{ loading ? t('common.loading') : t(p + '.review') }}</button>
    <details v-if="result?.bank" class="text-xs text-gray-500 dark:text-gray-400">
      <summary class="cursor-pointer">{{ t('modelTrace.bank') }}</summary>
      <p class="mt-1 break-all">{{ result.bank.algorithm }} · {{ result.bank.source_commit }} · {{ result.bank.sha256 }}</p>
      <p v-if="result.analysis?.top_candidate">{{ t('modelTrace.selective.nearest') }} {{ result.analysis.top_candidate }}</p>
    </details>
  </section>
</template>

<script setup lang="ts">
import { computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useObservationClock } from '@/composables/useObservationClock'
import { validModelTraceValidity, type ModelTraceResult, type ModelTraceProbeValidity } from '@/api/admin/modelTrace'
import { formatDateTimeToMinute } from '@/utils/format'
import MonitoringProbeBudgetNotice from './MonitoringProbeBudgetNotice.vue'

const props = defineProps<{ result?: ModelTraceResult | null; model?: string; validity?: ModelTraceProbeValidity; observedNow?: number; scopeStatus?: string; canRefresh?: boolean; loading?: boolean }>()
const emit = defineEmits<{ refresh: [] }>()
const { t, te, locale } = useI18n(), p = 'modelTrace.schedule'
const { observedNow: detailNow, observe, clear } = useObservationClock()
watch(() => props.validity, v => {
  clear()
  if (v && Number.isFinite(v.readStarted)) observe(v.evaluated_at, v.readStarted!)
}, { immediate: true })
const valid = computed(() => validModelTraceValidity(props.result, props.validity))
const scopeMatches = computed(() => props.scopeStatus === undefined || props.scopeStatus === 'matching')
const reason = computed(() => {
  if (!scopeMatches.value) return props.scopeStatus === 'different' ? 'scope_different' : 'scope_unconfirmed'
  if (!valid.value) return 'not_reviewed'
  const v = props.validity!
  if (v.state === 'unknown') return v.reason
  const now = props.observedNow ?? (Number.isFinite(v.readStarted) ? detailNow.value : undefined)
  if (now === undefined || !Number.isFinite(now) || now < Date.parse(v.evaluated_at)) return 'not_reviewed'
  return now >= Date.parse(v.valid_until!) ? 'measurement_expired' : v.reason
})
const state = computed(() => reason.value === 'fingerprint_consistent' ? 'consistent' : reason.value === 'fingerprint_different' ? 'different' : 'unknown')
const tone = computed(() => state.value === 'consistent' ? 'bg-green-100 text-green-800 dark:bg-green-900/30 dark:text-green-200' : state.value === 'different' ? 'bg-red-100 text-red-800 dark:bg-red-900/30 dark:text-red-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200')
const sampleCount = computed(() => {
  const samples = props.result?.samples
  if (!scopeMatches.value || !Array.isArray(samples) || !samples.length) return null
  return samples.filter(s => s?.accepted === true).length
})
const historicalReason = computed(() => {
  const diagnostic = props.result?.assessment?.reason
  if (!scopeMatches.value || !diagnostic) return ''
  if (diagnostic === 'fingerprint_reference_only' && state.value !== 'consistent') return ''
  const key = 'modelTrace.assessment.reasons.' + diagnostic
  return te(key) ? t(key) : ''
})
</script>
