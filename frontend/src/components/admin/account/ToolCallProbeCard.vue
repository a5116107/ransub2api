<template>
  <section class="space-y-3 rounded-xl border border-gray-200 bg-gray-50 p-3 dark:border-dark-600 dark:bg-dark-800" data-testid="tool-call-result" :aria-label="t('admin.accounts.pelicanTest.tool.title')">
    <header class="flex flex-wrap items-center justify-between gap-2">
      <h4 class="text-sm font-medium">{{ t('admin.accounts.pelicanTest.tool.title') }}</h4>
      <span class="rounded-full px-2 py-0.5 text-xs font-medium" :class="tone" data-testid="tool-verdict">{{ t(`admin.accounts.pelicanTest.tool.${status}`) }}</span>
    </header>
    <p class="break-all text-xs text-gray-600 dark:text-gray-300">{{ t('admin.accounts.pelicanTest.tool.model') }}: {{ model || '—' }}<template v-if="result?.model && result.model !== model"> → {{ result.model }}</template> · Responses HTTP</p>
    <div class="grid grid-cols-1 gap-2 sm:grid-cols-2">
      <div v-for="phase in phases" :key="phase.key" class="rounded-lg border border-gray-200 bg-white p-2 dark:border-dark-600 dark:bg-dark-700">
        <p class="text-xs text-gray-500 dark:text-gray-400">{{ t(`admin.accounts.pelicanTest.tool.${phase.key}`) }}</p>
        <p class="mt-1 text-sm font-medium" :class="phase.ok ? 'text-green-700 dark:text-green-400' : 'text-gray-600 dark:text-gray-300'">{{ t(`admin.accounts.pelicanTest.tool.${phase.ok ? 'verified' : 'unconfirmed'}`) }}</p>
      </div>
    </div>
    <p v-if="reason" class="text-xs" data-testid="tool-reason">{{ reason }}</p>
    <p class="text-xs text-gray-600 dark:text-gray-300" data-testid="tool-route">{{ routeConclusion }}</p>
    <p class="text-xs text-gray-600 dark:text-gray-300" data-testid="tool-freshness" role="status">{{ t(`admin.accounts.pelicanTest.tool.freshness.${freshness}`) }}<template v-if="freshness === 'within_window' || freshness === 'expired'"> · {{ t('admin.accounts.pelicanTest.tool.expiresAt') }} {{ formatDateTimeToMinute(validity!.freshness!.expires_at, locale) }}</template></p>
    <p class="text-xs text-gray-600 dark:text-gray-300" data-testid="tool-usage">{{ t('admin.accounts.pelicanTest.tool.usage', { used: observedUsage, budget: result?.token_budget ?? '—' }) }}</p>
    <ul v-if="rounds.length" class="space-y-1 text-xs text-gray-500 dark:text-gray-400">
      <li v-for="(round, index) in rounds" :key="index" class="break-words">{{ t('admin.accounts.pelicanTest.tool.round', { round: index + 1, input: round.input_tokens ?? '—', output: round.output_tokens ?? '—', cached: round.cached_tokens ?? '—', ms: round.latency_ms }) }}</li>
    </ul>
    <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.pelicanTest.tool.scope') }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useObservationClock } from '@/composables/useObservationClock'
import { formatDateTimeToMinute } from '@/utils/format'
import type { ScheduledTestResult, ToolCallProbeResult } from '@/types'
import { toolCallFreshnessState, toolCallRouteReason, toolCallVerdict } from '@/utils/intelligenceTest'

const props = defineProps<{ result?: ToolCallProbeResult; model?: string; validity?: ScheduledTestResult['tool_call_validity']; observedNow?: number }>()
const { t, te, locale } = useI18n()
const { observedNow: detailNow, observe, clear } = useObservationClock()
watch(() => props.validity, v => {
  clear()
  if (v?.freshness && Number.isFinite(v.readStarted)) observe(v.evaluated_at, v.readStarted!)
}, { immediate: true })
const freshness = computed(() => toolCallFreshnessState(props.result, props.validity, props.observedNow ?? (Number.isFinite(props.validity?.readStarted) ? detailNow.value : undefined)))
const status = computed(() => toolCallVerdict(props.result))
const rounds = computed(() => Array.isArray(props.result?.rounds) ? props.result.rounds.filter(r => r && typeof r === 'object') : [])
const observedUsage = computed(() => rounds.value.some(r => r.input_tokens != null || r.output_tokens != null) ? props.result?.observed_tokens : '—')
const routeConclusion = computed(() => t(`admin.accounts.pelicanTest.tool.route.${toolCallRouteReason(props.result, props.validity)}`))
const tone = computed(() => status.value === 'pass' ? 'bg-green-100 text-green-700 dark:bg-green-500/20 dark:text-green-400' : status.value === 'fail' ? 'bg-red-100 text-red-700 dark:bg-red-500/20 dark:text-red-400' : 'bg-gray-200 text-gray-700 dark:bg-dark-600 dark:text-gray-300')
const reason = computed(() => {
  if (status.value === 'inconclusive' && props.result?.status !== 'inconclusive') return t('admin.accounts.pelicanTest.tool.reasons.not_observed')
  const key = `admin.accounts.pelicanTest.tool.reasons.${props.result?.reason || 'not_observed'}`
  return t(te(key) ? key : 'admin.accounts.pelicanTest.tool.reasons.not_observed')
})
const phases = computed(() => [
  { key: 'arguments', ok: props.result?.version === 1 && status.value === props.result.status && props.result.arguments_verified === true },
  { key: 'result', ok: props.result?.version === 1 && status.value === props.result.status && props.result.result_verified === true }
])
</script>
