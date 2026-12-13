<template>
  <section v-if="result" class="mt-5 space-y-3" aria-live="polite" data-testid="upstream-cache-result">
      <h3 class="text-sm font-medium">{{ t('admin.groupCacheTest.upstream.account') }} #{{ result.account_id }} · {{ result.settings.model }}<span v-if="result.settings.speed" data-testid="upstream-cache-result-speed"> · {{ result.settings.speed }}</span></h3>
      <p v-if="result.status === 'completed'" class="rounded-lg border p-3 text-sm" :class="currentReason === 'observation_current' ? 'border-emerald-200 text-emerald-800 dark:border-emerald-800 dark:text-emerald-200' : 'border-amber-200 text-amber-800 dark:border-amber-800 dark:text-amber-200'" data-testid="upstream-cache-current-observation">{{ t('admin.groupCacheTest.upstream.current.' + currentReason) }}<span v-if="validity?.valid_until"> · {{ validity.valid_until }}</span></p>
      <div class="flex flex-wrap items-center gap-3 rounded-lg p-4" :class="verdictClass"><strong data-testid="upstream-cache-verdict">{{ t('admin.groupCacheTest.upstream.verdict.' + result.verdict) }}</strong><span class="text-sm">{{ t('admin.groupCacheTest.upstream.coverage', { observed: result.observed_warm_rounds, planned: result.planned_warm_rounds }) }}</span><span class="text-sm">{{ t('admin.groupCacheTest.upstream.requestRate') }} {{ percent(result.request_hit_rate) }} · {{ t('admin.groupCacheTest.upstream.tokenRate') }} {{ percent(result.token_hit_rate) }}</span></div>
      <p class="text-sm">{{ t('admin.groupCacheTest.upstream.cold.' + result.cold_baseline) }} · {{ t('admin.groupCacheTest.upstream.route.' + result.route_continuity) }}</p>
      <p v-if="result.reuse" class="text-sm" data-testid="upstream-cache-reuse">{{ t('admin.groupCacheTest.upstream.reuse.' + (result.reuse.longest_hit_idle_ms === null ? 'noHit' : 'observed'), { seconds: ((result.reuse.longest_hit_idle_ms ?? result.reuse.longest_tested_idle_ms) / 1000).toFixed(3), measured: result.reuse.measured_warm_rounds, hits: result.reuse.hit_warm_rounds }) }}</p>
      <p v-else class="text-sm" data-testid="upstream-cache-reuse-unknown">{{ t('admin.groupCacheTest.upstream.reuse.unknown') }}</p>
      <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.groupCacheTest.upstream.boundary') }}</p>
      <p v-if="result.settings.capability === 'client_function'" class="text-sm" data-testid="cache-probe-function-boundary">{{ t('admin.groupCacheTest.upstream.functionBoundary') }}</p>
      <p class="text-sm" data-testid="upstream-cache-route-validity">{{ t('admin.groupCacheTest.upstream.readRoute.' + (validity?.route.reason ?? 'route_not_observed')) }}<span v-if="validity"> · {{ validity.evaluated_at }}</span></p>
      <p v-if="result.status !== 'completed'" role="status" class="text-sm text-amber-700 dark:text-amber-300">{{ t('admin.groupCacheTest.upstream.states.' + result.status) }} · {{ reason(result.reason) }}</p>
      <MonitoringProbeBudgetNotice v-if="result.budget_deferral" :deferral="result.budget_deferral" :title="t('modelTrace.budgetPaused')" data-testid="scheduled-budget-deferral" />
      <div class="overflow-x-auto"><table class="w-full whitespace-nowrap text-left text-sm tabular-nums"><thead><tr><th class="p-2">{{ t('admin.groupCacheTest.round') }}</th><th class="p-2">{{ t('admin.groupCacheTest.upstream.interval') }}</th><th class="p-2">{{ t('admin.groupCacheTest.upstream.physicalIdle') }}</th><th class="p-2">{{ t('admin.groupCacheTest.input') }}</th><th class="p-2">{{ t('admin.groupCacheTest.cacheRead') }}</th><th class="p-2">{{ t('admin.groupCacheTest.cacheWrite') }}</th><th class="p-2">{{ t('admin.groupCacheTest.hitRate') }}</th><th class="p-2">{{ t('admin.groupCacheTest.firstText') }}</th></tr></thead><tbody><tr v-for="round in result.rounds" :key="round.index" class="border-t border-gray-100 dark:border-dark-700"><td class="p-2">{{ round.index }} · {{ t('admin.groupCacheTest.upstream.states.' + round.status) }}</td><td class="p-2">{{ round.interval_ms }} ms</td><td class="p-2">{{ idle(round.physical?.idle_ms) }}</td><td class="p-2">{{ round.cache?.input_tokens ?? '—' }}</td><td class="p-2">{{ round.cache?.read_tokens ?? '—' }}</td><td class="p-2">{{ round.cache?.write_tokens ?? '—' }}</td><td class="p-2">{{ percent(round.cache?.read_ratio ?? null) }}</td><td class="p-2">{{ round.first_text_ms === null ? '—' : round.first_text_ms.toFixed(0) + ' ms' }}</td></tr></tbody></table></div>
      <p v-if="(result.settings.version ?? 0) >= 2 && result.rounds[0]?.scope" class="text-xs text-gray-600 dark:text-gray-300" data-testid="cache-probe-actual-transport">{{ t(result.rounds[0].scope.protocol === 'responses_ws_v2' ? 'modelTrace.schedule.cacheWSResult' : 'modelTrace.schedule.cacheHTTPResult') }}</p>
      <details v-for="round in result.rounds" :key="'detail-' + round.index" class="rounded-lg bg-gray-50 p-3 text-xs dark:bg-dark-900"><summary class="cursor-pointer">{{ t('admin.groupCacheTest.roundDetails', { index: round.index }) }} · {{ reason(round.reason) }}</summary><dl class="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 break-words"><dt>{{ t('admin.groupCacheTest.upstream.scope') }}</dt><dd>{{ round.scope ? [round.scope.protocol, round.scope.model, round.scope.service_tier, round.scope.reasoning_effort, round.scope.thinking_mode === 'budget' ? t('admin.groupCacheTest.upstream.thinkingBudget', { tokens: round.scope.thinking_budget ?? 0 }) : ''].filter(Boolean).join(' · ') : '—' }}</dd><dt>{{ t('admin.groupCacheTest.upstream.source') }}</dt><dd>{{ round.cache?.source || '—' }} · {{ round.cache?.status || '—' }}</dd><dt>{{ t('admin.groupCacheTest.upstream.observedAt') }}</dt><dd>{{ round.started_at }} → {{ round.finished_at || '—' }}</dd><dt>{{ t('admin.groupCacheTest.upstream.physicalAt') }}</dt><dd>{{ round.physical ? round.physical.started_at + ' → ' + round.physical.finished_at : '—' }}</dd><dt>{{ t('admin.groupCacheTest.duration') }}</dt><dd>{{ round.duration_ms === null ? '—' : round.duration_ms.toFixed(0) + ' ms' }}</dd></dl></details>
    </section>
  <p v-else role="status" class="text-sm text-gray-500 dark:text-gray-400" :data-testid="value === undefined ? 'upstream-cache-missing' : 'upstream-cache-invalid'">{{ t('admin.groupCacheTest.upstream.schedule.' + (value === undefined ? 'notObserved' : 'invalidResult')) }}</p>
</template>

<script setup lang="ts">
import { computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { readUpstreamCacheProbeRun, validUpstreamCacheProbeValidity, upstreamCacheObservationReason } from '@/api/admin/upstreamCacheProbe'
import { useObservationClock } from '@/composables/useObservationClock'
import MonitoringProbeBudgetNotice from '../account/MonitoringProbeBudgetNotice.vue'

const props = defineProps<{ value?: unknown; accountId?: number | null; model?: string; validity?: unknown; observedNow?: number; scopeStatus?: string }>()
const { t, te } = useI18n()
const { observedNow: detailNow, observe, clear } = useObservationClock()
watch(() => props.validity, value => {
  clear()
  if (validUpstreamCacheProbeValidity(value) && value.readStarted !== undefined) observe(value.evaluated_at, value.readStarted)
}, { immediate: true })
const result = computed(() => {
  if (props.value == null) return null
  try {
    const run = readUpstreamCacheProbeRun(props.value)
    if (props.accountId != null && run.account_id !== props.accountId || props.model !== undefined && run.settings.model !== props.model) return null
    return run
  } catch { return null }
})
const currentReason = computed(() => props.scopeStatus !== undefined && props.scopeStatus !== 'matching' ? 'not_reviewed' : upstreamCacheObservationReason(result.value, validity.value, props.observedNow ?? (validity.value?.readStarted !== undefined ? detailNow.value : undefined)))
const verdictClass = computed(() => currentReason.value !== 'observation_current' ? 'bg-gray-50 text-gray-700 dark:bg-dark-800 dark:text-gray-300' : result.value?.verdict === 'hit_observed' ? 'bg-emerald-50 text-emerald-800 dark:bg-emerald-950/30 dark:text-emerald-300' : result.value?.verdict === 'no_hit_observed' ? 'bg-red-50 text-red-800 dark:bg-red-950/30 dark:text-red-300' : 'bg-amber-50 text-amber-800 dark:bg-amber-950/30 dark:text-amber-300')
const validity = computed(() => validUpstreamCacheProbeValidity(props.validity) && (props.validity.route.status !== 'matching' || result.value?.status === 'completed') ? props.validity : null)
const percent = (value: number | null) => value === null ? '—' : (value * 100).toFixed(1) + '%'
const idle = (value: number | null | undefined) => value == null ? '—' : Number(value.toFixed(3)) + ' ms'
const reason = (code: string) => { const key = 'admin.groupCacheTest.upstream.reasons.' + code; return te(key) ? t(key) : t('admin.groupCacheTest.upstream.reasons.unknown') }
</script>
