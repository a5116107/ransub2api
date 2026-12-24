<template>
  <div class="mt-2 min-w-0 space-y-2 text-xs [overflow-wrap:anywhere]">
    <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
      <button type="button" data-testid="quality-review-groups" class="min-h-8 text-left font-medium text-primary-700 underline dark:text-primary-300"
        :aria-expanded="open" @click="toggle">{{ t(`${key}.${open ? 'collapse' : 'check'}`) }}</button>
      <button v-if="open" type="button" data-testid="quality-review-refresh" class="min-h-8 underline" :disabled="loading" @click="read">
        {{ t(failed ? 'qualityOps.retry' : 'qualityOps.refresh') }}
      </button>
    </div>
    <div v-if="open" aria-live="polite">
      <p v-if="loading">{{ t('qualityOps.loading') }}</p>
      <p v-else-if="failed" role="alert">{{ t(`${key}.unavailable`) }}</p>
      <template v-else-if="result">
        <p v-if="!result.groups.length">{{ t(`${key}.empty`) }}</p>
        <template v-else>
          <p>{{ result.removed_at ? t(`${key}.removed`, { time: formatDateTime(result.removed_at) }) : t(`${key}.noDate`) }}</p>
          <div v-for="row in result.groups" :key="row.group_id" class="mt-2 rounded-lg bg-gray-100 px-3 py-2 leading-5 text-gray-800 dark:bg-dark-800 dark:text-gray-100">
            <div class="flex flex-wrap justify-between gap-x-2">
              <span>{{ row.group_name }} #{{ row.group_id }}</span>
              <strong v-if="!row.group_exists || row.joined_at" class="text-amber-800 dark:text-amber-300">{{ t(`${key}.${row.group_exists ? 'joined' : 'missing'}`) }}</strong>
              <span v-else>{{ t(`${key}.outside`) }}</span>
            </div>
            <p v-if="row.joined_at">{{ t(`${key}.joinedAt`, { time: formatDateTime(row.joined_at) }) }}</p>
          </div>
        </template>
        <p class="mt-2">{{ t(`${key}.asOf`, { time: formatDateTime(result.observed_at) }) }}</p>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { reviewQualityGroups, type QualityGroupReview } from '@/api/admin/accountQuality'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ planId: number; accountId: number }>()
const { t } = useI18n()
const key = 'qualityOps.groupReview'
const open = ref(false)
const failed = ref(false)
const loading = ref(false)
const result = shallowRef<QualityGroupReview | null>(null)
let controller: AbortController | undefined

function matches(value: QualityGroupReview) {
  const dated = (time: unknown) => typeof time === 'string' && Number.isFinite(Date.parse(time))
  if (value?.plan_id !== props.planId || value.account_id !== props.accountId || !dated(value.observed_at) ||
    !Array.isArray(value.groups) || (value.removed_at !== null && (!dated(value.removed_at) ||
      Date.parse(value.removed_at) > Date.parse(value.observed_at) || !value.groups.length))) return false
  const seen = new Set<number>()
  for (const row of value.groups) {
    if (!Number.isSafeInteger(row?.group_id) || row.group_id <= 0 || seen.has(row.group_id) ||
      typeof row.group_name !== 'string' || typeof row.group_exists !== 'boolean' ||
      (row.joined_at !== null && !dated(row.joined_at))) return false
    seen.add(row.group_id)
  }
  return true
}

function close() {
  controller?.abort()
  open.value = loading.value = failed.value = false
  result.value = null
}

async function read() {
  if (loading.value) return
  controller = new AbortController()
  const { signal } = controller
  failed.value = false
  loading.value = true
  result.value = null
  try {
    const data = await reviewQualityGroups(props.planId, signal)
    if (signal.aborted) return
    if (matches(data)) result.value = data
    else failed.value = true
  } catch {
    if (!signal.aborted) failed.value = true
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

function toggle() {
  if (open.value) return close()
  open.value = true
  void read()
}

watch([() => props.planId, () => props.accountId], close)
onBeforeUnmount(close)
</script>
