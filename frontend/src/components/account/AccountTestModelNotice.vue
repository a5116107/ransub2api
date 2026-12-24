<template>
  <div v-if="pending || error" :role="error ? 'alert' : 'status'" class="text-sm text-amber-700 dark:text-amber-300"
    :class="{ 'rounded-lg border border-amber-300 bg-amber-50 p-3 dark:border-amber-900 dark:bg-amber-900/20': error }">
    <p>{{ t(error || 'admin.accounts.bpsAuthorizing') }}</p>
    <div v-if="error || showOperations" class="mt-2 flex flex-wrap gap-4">
      <button v-if="error" type="button" class="underline" @click="$emit('retry')">{{ t('admin.accounts.retryModels') }}</button>
      <a v-if="showOperations" href="/admin/token-guard-v2" target="_blank" rel="noopener noreferrer" class="underline">{{ t('admin.accounts.openCredentialOperations') }}</a>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Account } from '@/types'
import { useSmartToolVisibility } from '@/utils/smartOpsSidebar'

const props = defineProps<{ account: Account | null; error: string }>()
defineEmits<{ retry: [] }>()
const { t } = useI18n()
const toolVisible = useSmartToolVisibility()
// Managed authorization connections do not wait for the legacy Excel grant.
const pending = computed(() => props.account?.extra?.openai_excel_bps_authorization_pending === true &&
  props.account?.extra?.openai_connections_managed !== true)
const showOperations = computed(() => (pending.value || props.error.startsWith('admin.accounts.excelAuthErrors.')) &&
  toolVisible('/admin/token-guard-v2'))
</script>
