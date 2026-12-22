<template>
  <div class="space-y-1 rounded-lg border border-amber-200 bg-amber-50 p-3 text-xs text-amber-900 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200" role="status">
    <p class="font-semibold">{{ notice.pluginUnmetered ? t('modelTrace.pluginMeteringDeferred') : title }}</p>
    <p>{{ t(notice.reasonKey || 'modelTrace.budgetReasonUnknown') }} · {{ scopeLabel || t(`modelTrace.budgetScopes.${notice.scope}`) }}</p>
    <p v-if="notice.pluginUnmetered">{{ t('modelTrace.pluginMeteringResume') }}</p>
    <p v-else-if="notice.retryAt">{{ t('modelTrace.retryAfter') }} <time :datetime="notice.retryAt">{{ new Date(notice.retryAt).toLocaleString() }}</time></p>
    <p v-else>{{ t('modelTrace.retryUnknown') }}</p>
    <slot />
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { readProbeDeferral } from '@/utils/monitoringProbeBudget'
import type { MonitoringProbeBudgetDeferral } from '@/types/monitoringProbeBudget'

const props = defineProps<{ deferral: MonitoringProbeBudgetDeferral; title: string; scopeLabel?: string }>()
const { t } = useI18n()
const notice = computed(() => readProbeDeferral(props.deferral))
</script>
