<template>
  <section v-if="metrics.length" class="space-y-2 border-t border-gray-100 pt-2 dark:border-dark-700" :data-testid="`${testPrefix}s`">
    <h3 class="text-sm font-medium">{{ t('upstreamOps.rawCache.waitTitle') }}</h3>
    <details class="text-xs text-gray-500">
      <summary class="cursor-pointer">{{ t('upstreamOps.rawCache.how') }}</summary>
      <p class="mt-1 leading-5">{{ t(noteKey) }}</p>
    </details>
    <dl class="grid min-w-0 gap-3 sm:grid-cols-2">
      <div v-for="metric in metrics" :key="metric.key" :data-testid="`${testPrefix}-${metric.key}`" class="min-w-0 space-y-1">
        <dt class="text-xs text-gray-500">{{ t(`upstreamOps.rawCache.${isWS && metric.key === 'first_event' ? 'wsFirstEvent' : metric.key}`) }}</dt>
        <dd class="break-words font-medium tabular-nums">{{ metric.mean == null ? t('upstreamOps.unknown') : `${number(metric.mean, 1)} ms` }} <span class="text-xs font-normal text-gray-500">{{ t(`upstreamOps.rawCache.${metric.status}`) }}</span></dd>
        <dd class="break-words text-xs text-gray-500">{{ t('upstreamOps.rawCache.waitSamples', { samples: number(metric.samples, 0), unknown: number(metric.unknown, 0), coverage: percent(metric.coverage) }) }}</dd>
        <dd class="break-words text-xs text-gray-500">{{ t('upstreamOps.rawCache.waitLatest', { at: metric.latest ?? t('upstreamOps.unknown') }) }}</dd>
      </div>
    </dl>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { observationPercent, validWait, waitSourceMatches } from '@/utils/observationMetrics'
import { useI18n } from 'vue-i18n'
import type { UpstreamWaitSet } from '@/api/admin/upstreamOperations'

const props = defineProps<{ transport?: string | null; waits?: UpstreamWaitSet; scope: 'cache' | 'attempts' }>()
const { t } = useI18n()
const isWS = computed(() => props.transport === 'ws_turn')
const testPrefix = computed(() => props.scope === 'attempts' ? 'upstream-attempt-wait' : 'upstream-wait')
const noteKey = computed(() => props.scope === 'attempts'
  ? isWS.value ? 'upstreamOps.attempts.wsWaitScope' : 'upstreamOps.attempts.waitScope'
  : isWS.value ? 'upstreamOps.rawCache.wsWaitScope' : 'upstreamOps.rawCache.waitScope')
const metrics = computed(() => {
  const waits = props.waits
  if (!waitSourceMatches(waits, props.transport, props.scope)) return []
  const keys = isWS.value ? ['first_event', 'first_reasoning', 'first_text'] as const : ['first_byte', 'first_event', 'first_reasoning', 'first_text'] as const
  return keys.map(key => {
    const metric = validWait(waits[key]) ? waits[key] : null
    const mean = metric?.mean_ms ?? null
    return { key, mean, samples: metric?.samples, unknown: metric?.unknown_samples, coverage: metric?.coverage,
      latest: metric?.latest_sample_at,
      status: mean == null ? 'unknown' : metric?.unknown_samples ? 'partial' : 'waitObserved' }
  })
})
function number(value: number | null | undefined, decimals: number) {
  return value == null || !Number.isFinite(value) ? t('upstreamOps.unknown') : value.toLocaleString(undefined, { minimumFractionDigits: decimals, maximumFractionDigits: decimals })
}
const percent = (value?: number | null) => observationPercent(value, t('upstreamOps.unknown'))
</script>
