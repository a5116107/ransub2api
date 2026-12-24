<template>
  <section class="min-w-0 space-y-2 break-words text-sm" data-testid="supply-impact" :aria-busy="loading">
    <p v-if="loading" role="status">{{ t('common.loading') }}</p>
    <p v-else-if="accountIds.length > limit" role="alert">{{ t(`${key}.tooMany`) }}</p>
    <div v-else-if="!result" class="flex flex-wrap items-center gap-2">
      <p role="alert">{{ t(`${key}.impactFailed`) }}</p>
      <button type="button" class="btn btn-secondary btn-sm" @click="load">{{ t('upstreamOps.refresh') }}</button>
    </div>
    <p v-else-if="editStale" role="alert" class="text-amber-800 dark:text-amber-300">{{ t(`${key}.editStale`) }}</p>
    <template v-else>
      <div class="flex flex-wrap items-baseline justify-between gap-2">
        <h3 class="font-medium">{{ t(`${key}.products`, { count: result.products.length }) }}</h3>
        <button type="button" class="text-xs text-primary-700 underline dark:text-primary-300" @click="load">{{ t('upstreamOps.refresh') }}</button>
      </div>
      <ul v-if="restrictions.length" class="max-h-36 space-y-1 overflow-auto text-amber-800 dark:text-amber-300" data-testid="account-restrictions">
        <li v-for="entry in restrictions" :key="entry.id">
          <span v-if="accountIds.length > 1">#{{ entry.id }} · </span>{{ entry.labels.join(' · ') }}
        </li>
      </ul>
      <a v-if="restrictions.some(r => r.guard) && toolVisible('/admin/token-guard')" href="/admin/token-guard#restore-scheduling"
        class="inline-block text-primary-700 underline dark:text-primary-300" rel="noopener noreferrer" target="_blank">{{ t(`${key}.reviewGuard`) }}</a>
      <p v-if="!result.products.length">{{ t(`${key}.noProducts`) }}</p>
      <ul v-else class="max-h-64 space-y-2 overflow-auto">
        <li v-for="p in products" :key="p.id" :data-testid="edit ? `edit-${p.removed ? 'removed' : 'kept'}-${p.id}` : undefined" class="rounded-lg bg-gray-50 px-3 py-2 dark:bg-dark-800">
          <a v-if="!edit && toolVisible(UPSTREAM_WORKBENCH_PATH)" class="font-medium text-primary-700 underline dark:text-primary-300" :id="inline ? `linked-product-${p.id}` : undefined"
            :href="`${UPSTREAM_WORKBENCH_PATH}?view=products&product_id=${p.id}`"
            @click="inline && journey.openTool($event, accountIds[0]!, 'product')">{{ p.name }}</a>
          <strong v-else>{{ p.name }}</strong>
          <div v-if="edit" class="tabular-nums">
            <p v-if="p.removed" class="text-amber-800 dark:text-amber-300">
              {{ t(`${key}.editRemoved`, { now: p.enabled, after: p.after }) }}
              <strong v-if="p.losesLast" class="block">{{ t(`${key}.editLast`) }}</strong>
            </p>
            <p v-else>
              {{ t(`${key}.editKept`, { now: p.enabled, after: p.after }) }}
              <strong v-if="p.losesLast" class="block text-amber-800 dark:text-amber-300">{{ t(`${key}.editDisabled`) }}</strong>
            </p>
          </div>
          <p v-else-if="!performanceOnly && p.if_closed === 0" class="font-medium text-amber-800 dark:text-amber-300">{{ t(`${key}.${p.enabled ? 'lastEnabled' : 'alreadyEmpty'}`) }}</p>
          <p v-if="!performanceOnly && !edit" class="tabular-nums">{{ t(`${key}.counts`, { now: p.enabled, off: p.if_closed, on: p.if_opened }) }}</p>
          <div v-for="loss in p.losses" :key="loss.label" class="mt-1 [overflow-wrap:anywhere] text-amber-800 dark:text-amber-300">
            <strong>{{ t(`${key}.${loss.label}`) }}</strong> {{ loss.names.slice(0, 2).join(' · ') }}
            <details v-if="loss.names.length > 2">
              <summary class="cursor-pointer text-xs">{{ t(`${key}.modelMore`, { count: loss.names.length - 2 }) }}</summary>
              {{ loss.names.slice(2).join(' · ') }}
            </details>
          </div>
          <span v-if="p.pending" class="text-xs text-gray-600 dark:text-gray-300">{{ t(`${key}.modelPending`) }}</span>
        </li>
      </ul>
      <p v-if="!performanceOnly && result.products.length" class="text-xs text-gray-600 dark:text-gray-300">{{ t(`${key}.impactNote`) }}</p>
      <p v-if="edit && result.timers.length" class="text-xs">{{ t(`${key}.editTimers`, { count: result.timers.length }) }}</p>
      <template v-else-if="!performanceOnly && result.timers.length">
        <p class="font-medium text-amber-800 dark:text-amber-300">{{ t(`${key}.cancelTimers`, { count: result.timers.length }) }}</p>
        <ul v-if="!inline" class="max-h-36 space-y-1 overflow-auto text-xs">
          <li v-for="task in result.timers" :key="`${task.account_id}-${task.action}`">
            #{{ task.account_id }} · {{ t(`admin.accounts.timer.${task.action}Action`) }} · {{ t(`${key}.${task.recurrence}`) }} · {{ formatDateTime(task.execute_at) }}
          </li>
        </ul>
      </template>
      <p v-else-if="!edit && !inline && !performanceOnly">{{ t(`${key}.noTimers`) }}</p>
      <p v-if="result.history_incomplete" role="alert" class="text-amber-800 dark:text-amber-300">{{ t(`${key}.historyUnknown`) }}</p>
      <details v-if="result.conflicts.length" class="space-y-2">
        <summary class="cursor-pointer font-medium text-amber-800 dark:text-amber-300">{{ t(`${key}.conflict`) }} · {{ result.conflicts.length }}</summary>
        <div v-for="row in result.conflicts" :key="`${row.plan_id}-${row.group_id}`" class="text-xs">
          <span>#{{ row.account_id }} · {{ t('nav.groups') }} #{{ row.group_id }}</span>
          <a v-if="!edit && toolVisible('/admin/account-quality')" class="ml-2 text-primary-700 underline dark:text-primary-300"
            :href="`/admin/account-quality?account_id=${row.account_id}&plan_id=${row.plan_id}`"
            :id="inline ? `linked-plan-${row.plan_id}-${row.group_id}` : undefined"
            @click="inline && journey.openTool($event, row.account_id, 'quality', row.group_id)">{{ t(`${key}.checkPlan`, { id: row.plan_id }) }}</a>
          <p>{{ t(`${key}.conflictTimes`, { removed: row.removed_at ? formatDateTime(row.removed_at) : t('upstreamOps.unknown'), joined: formatDateTime(row.joined_at) }) }}</p>
        </div>
      </details>
      <p class="text-xs text-gray-500 dark:text-gray-400">{{ t(`${key}.asOf`, { time: formatDateTime(result.observed_at) }) }}</p>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getSupplyAccountImpact, supplyImpactLimit as limit, type SupplyAccountImpact } from '@/api/admin/supplyOverview'
import { UPSTREAM_WORKBENCH_PATH, focusAccountLink, useAccountJourney } from '@/router/upstreamWorkbench'
import { formatDateTime } from '@/utils/format'
import { useSmartToolVisibility } from '@/utils/smartOpsSidebar'
import { guardRestoreReason, modelConcentration, modelLossLifetime, validAccountImpact } from '@/utils/supplyOverview'

const props = defineProps<{
  accountIds: number[]; inline?: boolean; performanceOnly?: boolean
  edit?: { original: number[]; next: number[]; wasActive: boolean; active: boolean }
}>()
const emit = defineEmits<{ switchRead: [enabled: boolean] }>()
const key = 'upstreamOps.accountLink'
const { t } = useI18n()
const toolVisible = useSmartToolVisibility()
const journey = useAccountJourney()
const result = shallowRef<SupplyAccountImpact | null>(null)
const editStale = computed(() => {
  const edit = props.edit, data = result.value
  if (!edit || !data) return false
  const groups = data.group_ids
  return !groups || data.switches?.[0]?.active !== edit.wasActive || groups.length !== edit.original.length ||
    groups.some(id => !edit.original.includes(id))
})
const currentModels = shallowRef(new Set<number>())
let expiry: ReturnType<typeof setTimeout> | undefined
// Translate the database lifetime to elapsed time. Include request time and
// don't extend it when the browser clock lags behind the database.
function expireModels(data: SupplyAccountImpact, start: number, wall: number) {
  const deadlines = data.products.map(p => ({ id: p.id, ttl: modelLossLifetime(p, data.observed_at) }))
  function update() {
    const elapsed = Math.max(performance.now() - start, Date.now() - wall)
    const live = deadlines.filter(d => d.ttl > elapsed)
    currentModels.value = new Set(live.map(d => d.id))
    if (live.length) expiry = setTimeout(update, Math.ceil(Math.min(...live.map(d => d.ttl)) - elapsed))
  }
  update()
}
const products = computed(() => {
  const edit = props.edit, data = result.value
  if (!data || editStale.value) return []
  const kept = new Set(edit?.next)
  const rows = data.products.map(product => {
    const removed = !!edit && !kept.has(product.id)
    const after = product.if_closed + Number(!removed && !!edit?.active && !!data.switches?.[0]?.schedulable)
    const closing = !props.performanceOnly && after < product.enabled
    const models = closing && currentModels.value.has(product.id) ? product.models : undefined
    const risk = models && modelConcentration(product)
    const losses = models ? [
      { label: 'modelLast', names: models.last },
      { label: 'modelSharedKey', names: risk?.keys ?? [] },
      { label: 'modelSingleSite', names: risk?.sites ?? [] },
      { label: 'modelReduced', names: risk?.other ?? models.reduced }
    ].filter(loss => loss.names.length) : []
    const losesLast = product.enabled > 0 && !after
    const priority = models?.last.length ? 4 : losesLast ? 3 : risk?.keys.length || risk?.sites.length ? 2 : models ? 1 : 0
    return { ...product, removed, after, losesLast, priority, losses, pending: closing && (!models || models.partial || !risk) }
  })
  return rows.sort((a, b) => b.priority - a.priority || Number(b.removed) - Number(a.removed))
})
const restrictions = computed(() => (result.value?.switches ?? []).map(a => {
  const labels = (a.holds ?? []).map(h => t(`${key}.holds.${h}`))
  if (!a.active && !props.inline) labels.unshift(t(`${key}.inactive`))
  if ((props.performanceOnly || props.edit) && !a.schedulable) labels.unshift(t(`${key}.switchOff`))
  const guard = guardRestoreReason(a.guard_restore)
  if (guard) labels.push(t(`${key}.${guard}`))
  return { id: a.account_id, labels, guard }
}).filter(entry => entry.labels.length))
const loading = ref(false)
let request: AbortController | undefined
async function load() {
  const origin = props.inline && !request ? journey.position() : null
  request?.abort()
  clearTimeout(expiry)
  currentModels.value = new Set()
  result.value = null
  loading.value = false
  const ids = [...props.accountIds]
  if (!ids.length || ids.length > limit || ids.some(id => !Number.isSafeInteger(id) || id < 1) || new Set(ids).size !== ids.length) return
  const signal = (request = new AbortController()).signal
  loading.value = true
  try {
    const start = performance.now(), wall = Date.now()
    const data = await getSupplyAccountImpact(ids, signal)
    if (signal.aborted || !validAccountImpact(data, ids) || (props.performanceOnly && !data.switches)) return
    if (!props.performanceOnly) expireModels(data, start, wall)
    result.value = data
    if (props.inline && data.switches?.[0]) emit('switchRead', data.switches[0].schedulable)
  } catch {
    // Never replace an unavailable review with zero products or zero timers.
    if (!signal.aborted) result.value = null
  } finally {
    if (!signal.aborted) loading.value = false
  }
  if (!signal.aborted && result.value && origin?.account === ids[0]) {
    if (origin.product) await focusAccountLink(`linked-product-${origin.product}`)
    if (origin.plan && origin.source) await focusAccountLink(`linked-plan-${origin.plan}-${origin.source}`)
  }
}
watch(() => props.accountIds.join(','), load, { immediate: true })
onBeforeUnmount(() => { request?.abort(); clearTimeout(expiry) })
</script>
