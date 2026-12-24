<template>
  <details class="min-w-0 rounded-lg border border-gray-200 p-3 text-xs dark:border-dark-600" data-testid="upstream-evidence">
    <summary class="cursor-pointer font-medium" aria-live="polite">
      <strong v-if="status === 'error'" class="text-red-700 dark:text-red-300">{{ t('admin.accounts.testFailed') }} · </strong>
      <strong v-else-if="status === 'success'" class="text-green-700 dark:text-green-300">{{ t('admin.accounts.testCompleted') }} · </strong>
      {{ t('accountTestTiming.latestResponse') }} · HTTP {{ evidence.status }}
    </summary>
    <p class="mt-2 text-gray-600 dark:text-gray-400">{{ t('accountTestTiming.responseNote') }}</p>
    <dl class="mt-2 space-y-1">
      <div v-if="evidence.model" class="sm:flex sm:items-start sm:gap-2"><dt class="shrink-0 text-gray-500 dark:text-gray-400">{{ t('accountTestTiming.responseModel') }}</dt><dd class="min-w-0 break-all font-mono">{{ evidence.model }}</dd></div>
      <div v-if="evidence.requestId" class="sm:flex sm:items-start sm:gap-2"><dt class="shrink-0 text-gray-500 dark:text-gray-400">{{ t('accountTestTiming.requestId') }}</dt><dd class="min-w-0 break-all font-mono">{{ evidence.requestId }}</dd></div>
      <div v-if="evidence.errorCode" class="sm:flex sm:items-start sm:gap-2"><dt class="shrink-0 text-gray-500 dark:text-gray-400">{{ t('accountTestTiming.errorCode') }}</dt><dd class="min-w-0 break-all font-mono">{{ evidence.errorCode }}</dd></div>
    </dl>
  </details>
</template>
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { AccountTestStatus } from '@/composables/useAccountTestStream'
import type { AccountTestUpstreamEvidence } from '@/types/accountTestEvidence'

defineProps<{ evidence: AccountTestUpstreamEvidence; status: AccountTestStatus }>()
const { t } = useI18n()
</script>
