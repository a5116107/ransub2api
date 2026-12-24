<template>
  <section class="min-w-0 space-y-2 border-t border-gray-200 pt-3 text-sm dark:border-dark-600" data-testid="upstream-attempt-cache">
    <div class="flex flex-wrap items-center gap-2">
      <h3 class="font-medium">{{ t('upstreamOps.attempts.cacheTitle') }}</h3>
      <span class="rounded-full bg-primary-50 px-2 py-1 text-xs dark:bg-dark-800">{{ t(`upstreamOps.rawCache.${status}`) }}</span>
    </div>
    <dl class="grid grid-cols-3 gap-2 tabular-nums">
      <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.rawCache.tokenRate') }}</dt><dd data-testid="attempt-cache-token-rate">{{ percent(report?.token_read_rate) }}</dd></div>
      <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.attempts.cacheHitRate') }}</dt><dd data-testid="attempt-cache-hit-rate">{{ percent(report?.attempt_hit_rate) }}</dd></div>
      <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.rawCache.coverage') }}</dt><dd data-testid="attempt-cache-coverage">{{ percent(report?.coverage) }}</dd></div>
    </dl>
    <p v-if="report" class="break-words text-xs text-gray-500">{{ t('upstreamOps.attempts.cacheCounts', { hits: report.hit_attempts, observed: report.observed_attempts, total: report.attempts, unknown: report.unknown_attempts, read: report.read_tokens, input: report.input_tokens }) }}</p>
    <p v-if="report?.latest_sample_at" class="break-words text-xs text-gray-500">{{ t('upstreamOps.rawCache.waitLatest', { at: report.latest_sample_at }) }}</p>
    <details class="text-xs text-gray-500">
      <summary class="cursor-pointer">{{ t('upstreamOps.rawCache.how') }}</summary>
      <p class="mt-1 leading-5">{{ t('upstreamOps.attempts.cacheScope') }}</p>
    </details>
  </section>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { observationPercent, validAttemptCache } from '@/utils/observationMetrics'
import { useI18n } from 'vue-i18n'
import type { UpstreamAttemptCacheMetrics } from '@/api/admin/upstreamOperations'

const props = defineProps<{ cache?: UpstreamAttemptCacheMetrics; attempts: number }>()
const { t } = useI18n()
const report = computed(() => validAttemptCache(props.cache, props.attempts) ? props.cache : null)
const status = computed(() => !report.value ? 'unknown' : !report.value.attempts ? 'empty' : !report.value.observed_attempts ? 'unknown' : report.value.unknown_attempts ? 'partial' : 'observed')
const percent = (value?: number | null) => observationPercent(value, t('upstreamOps.unknown'))
</script>
