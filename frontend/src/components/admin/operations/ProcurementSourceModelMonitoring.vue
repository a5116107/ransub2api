<template>
  <section class="min-w-0 space-y-3 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="source-monitoring">
    <div class="flex flex-wrap items-end gap-3">
      <div v-if="!product" class="min-w-0 flex-1 basis-64">
        <label :for="productInputID" class="mb-1 block text-sm">{{ t(p + '.product') }}</label>
        <Select :id="productInputID" v-model="productID" :disabled="planSaving" :options="productOptions" :aria-label="t(p + '.product')" :placeholder="t(p + '.noProduct')" searchable remote clearable :loading="productsReading" @open="loadProducts('')" @search="loadProducts" />
        <p v-if="productsError" role="alert" class="mt-1 text-sm text-red-700 dark:text-red-300">{{ t(p + '.productsFailed') }}</p>
      </div>
      <label class="min-w-0 text-sm">{{ t(p + '.mode') }}
        <select v-model="mode" :disabled="planSaving" class="input mt-1 block w-full">
          <option value="stream">{{ t(p + '.stream') }}</option>
          <option value="non_stream">{{ t(p + '.nonStream') }}</option>
        </select>
      </label>
      <button type="button" class="btn btn-secondary" :disabled="reading || planSaving" data-testid="source-monitoring-read" @click="read">{{ t(p + '.read') }}</button>
    </div>
    <p v-if="!snapshot" class="text-xs leading-5 text-gray-500">{{ t(p + '.scope') }}</p>
    <p v-if="reading" role="status">{{ t('common.loading') }}</p>
    <p v-else-if="error" role="alert" class="text-sm text-red-700 dark:text-red-300">{{ t(p + '.' + error) }}</p>
    <template v-else-if="snapshot">
      <p class="break-words text-sm font-medium text-amber-800 dark:text-amber-300" data-testid="source-monitoring-conclusion">{{ t(p + (reason ? '.reasons.' + reason : '.states.' + state)) }}</p>
      <p class="text-xs text-gray-500">{{ t(p + '.readAt') }} {{ formatDateTimeToMinute(snapshot.observed_at, locale) }}</p>
      <section v-if="state === 'matching'" class="min-w-0 space-y-3 rounded-lg border border-gray-200 bg-white p-2 sm:p-3 dark:border-dark-600 dark:bg-dark-900" data-testid="source-model-performance">
        <div class="flex flex-wrap items-baseline justify-between gap-1">
          <h4 class="break-all text-sm font-semibold">{{ t(p + '.performanceTitle') }} · {{ entry.model }}</h4>
          <span v-if="history?.status === 'ready'" class="text-xs text-gray-500">{{ t(p + '.performanceWindow', { from: formatDateTimeToMinute(history.window_from, locale), until: formatDateTimeToMinute(history.window_until, locale) }) }}</span>
        </div>
        <template v-if="history?.status === 'ready'">
          <div v-for="row in trends" :key="row.kind" class="min-w-0 space-y-1" :data-testid="`performance-${row.kind}`">
            <div class="flex flex-wrap items-center justify-between gap-2 text-sm">
              <strong>{{ t(p + '.performanceKinds.' + row.kind) }}</strong>
              <button v-if="canSchedule" type="button" class="btn btn-secondary text-xs" :aria-expanded="plannedKind === row.kind" :disabled="planSaving" :data-testid="`plan-${row.kind}`"
                :aria-label="t(p + '.planFor', { kind: t(p + '.performanceKinds.' + row.kind) })" @click="togglePlan(row.kind)">
                {{ t(p + (plannedKind === row.kind ? '.planClose' : '.planOpen')) }}
              </button>
            </div>
            <details v-if="row.latest" class="min-w-0 text-xs">
              <summary class="cursor-pointer rounded py-1 focus-visible:outline-primary-500">
                {{ t(p + '.performanceCount', { count: row.points.length }) }} · {{ row.latest.label }}
                <span aria-hidden="true" class="mt-1 flex h-4 gap-px overflow-hidden rounded-sm">
                  <span v-for="(point, index) in row.points" :key="index" class="min-w-0 flex-1" :class="performanceClass(point.state)" :title="point.label" />
                </span>
              </summary>
              <ol class="mt-1 max-h-40 space-y-1 overflow-y-auto" tabindex="0" :aria-label="t(p + '.performanceKinds.' + row.kind)">
                <li v-for="(point, index) in row.points" :key="index"><span class="mr-2 inline-block h-2 w-2 rounded-full" :class="performanceClass(point.state)" />{{ point.label }}</li>
              </ol>
            </details>
            <p v-else class="rounded bg-gray-100 px-2 py-1 text-xs text-gray-600 dark:bg-dark-700 dark:text-gray-300">{{ t(p + '.performanceEmpty') }}</p>
            <ScheduledTestsPanel v-if="canSchedule && plannedKind === row.kind && planConfig" :key="row.kind" show embedded targeted
              :account-id="item.account_id" :account-platform="item.platform" account-type="apikey" :default-model="entry.model" :model-options="[]"
              :pelican-config="planConfig" :disabled="scopeBusy || !!writingProductId" @close="plannedKind = null" @created="planCreated" @saving="planSaving = $event" />
          </div>
          <p v-if="savedPlan" role="status" class="break-words text-sm text-green-800 dark:text-green-200">{{ savedPlan }}</p>
          <div v-if="history.points.length" class="flex flex-wrap gap-x-3 gap-y-1 text-xs">
            <span v-for="status in performanceStates" :key="status"><span class="mr-1 inline-block h-2 w-2 rounded-full" :class="performanceClass(status)" />{{ t(p + '.performanceStates.' + status) }}</span>
          </div>
          <p v-if="history.unscoped" class="text-xs text-amber-800 dark:text-amber-300">{{ t(p + '.performanceUnscoped', { count: history.unscoped }) }}</p>
          <p class="text-xs text-gray-600 dark:text-gray-300">{{ t(p + '.performanceBoundary') }}</p>
        </template>
        <p v-else role="status" class="text-sm text-gray-600 dark:text-gray-300">{{ t(p + '.performanceStatuses.' + (history?.status ?? 'not_linked')) }}</p>
      </section>
      <template v-if="snapshot.result.product_procurement">
        <p class="break-words text-sm font-medium" data-testid="source-product-name">{{ selectedProduct?.name }} · {{ t(p + (snapshot.result.product_procurement.candidate?.in_product ? '.associated' : '.notAssociated')) }}</p>
        <ProcurementEvaluatedGates source-preview :item="snapshot.result" :observed-now="observedNow" />
        <details v-if="!poolPreview" class="space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="source-scope-authorization">
          <summary class="cursor-pointer text-sm font-medium">{{ t(p + '.authorizeScope') }}</summary>
          <p class="text-xs leading-5 text-gray-500">{{ t(p + '.authorizeBoundary') }}</p>
          <p v-if="!snapshot.result.product_procurement.candidate?.in_product" class="text-sm">{{ t(p + '.associateFirst') }}</p>
          <button type="button" class="btn btn-secondary" :disabled="scopeBusy || !canPrepareScope" data-testid="source-scope-preview" @click="prepareScope">{{ t(p + '.scopePreview') }}</button>
          <p v-if="scopeError" role="alert" class="text-sm text-amber-800 dark:text-amber-300">{{ t(p + '.' + scopeError) }}</p>
          <p v-if="scopeSaved" role="status" class="text-sm text-primary-700 dark:text-primary-300" data-testid="source-scope-saved">{{ t(p + '.scopeSaved') }}</p>
          <template v-if="scopeReview">
            <p class="break-words text-sm font-medium" data-testid="source-scope-selection">{{ t(p + '.scopeSelection', { group: item.external_group_name || item.external_group_id || `#${item.id}`, model: entry.model, account: item.account_id }) }}</p>
            <p class="text-sm">{{ t(p + '.scopeCount', { count: scopeReview.scopes?.length ?? 0 }) }}</p>
            <p v-if="!scopeReview.can_confirm" class="text-sm">{{ t(p + '.scopeBlocked') }}</p>
            <label class="flex items-start gap-2 text-sm"><input v-model="scopeConsent" type="checkbox" :disabled="scopeBusy || !canPrepareScope || !scopeReview.can_confirm || scopeExpired" data-testid="source-scope-consent" /><span>{{ t(p + '.scopeConsent') }}</span></label>
            <button type="button" class="btn btn-primary" :disabled="scopeBusy || !canPrepareScope || !scopeReview.can_confirm || !scopeConsent || scopeExpired" data-testid="source-scope-confirm" @click="saveScope">{{ t(p + '.scopeConfirm') }}</button>
            <p v-if="scopeExpired" role="status" class="text-sm">{{ t(p + '.scopeExpired') }}</p>
          </template>
        </details>
      </template>
      <ProcurementScopeObservations v-if="state === 'matching'" :item="snapshot.result" :observed-now="observedNow" :source-valid-until="snapshot.result.source_observation?.valid_until" />
      <section v-if="state === 'matching'" class="min-w-0 space-y-2 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="source-traffic">
        <h4 class="text-sm font-medium">{{ t(p + '.trafficTitle') }}</h4>
        <p class="text-sm text-gray-600 dark:text-gray-300" data-testid="source-traffic-state">{{ t(p + '.trafficStates.' + (traffic?.status ?? 'not_linked')) }}</p>
        <template v-if="trafficStats">
          <dl class="grid min-w-0 grid-cols-2 gap-3 text-sm sm:grid-cols-3">
            <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.attempts.cacheHitRate') }}</dt><dd class="font-semibold tabular-nums" data-testid="source-traffic-cache-hit">{{ observationPercent(trafficStats.raw_cache.attempt_hit_rate) }}</dd></div>
            <div><dt class="text-xs text-gray-500">{{ t(p + '.trafficSpeed') }}</dt><dd class="font-semibold tabular-nums" data-testid="source-traffic-speed">{{ trafficStats.output.rate.samples && trafficStats.output.rate.tokens_per_second != null ? `${trafficStats.output.rate.tokens_per_second.toLocaleString(locale, { maximumFractionDigits: 1 })} Token/s` : '—' }}</dd></div>
            <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.rawCache.tokenRate') }}</dt><dd class="font-semibold tabular-nums" data-testid="source-traffic-cache-rate">{{ observationPercent(trafficStats.raw_cache.token_read_rate) }}</dd></div>
            <div><dt class="text-xs text-gray-500">{{ t(p + '.trafficFirstText') }}</dt><dd class="font-semibold tabular-nums" data-testid="source-traffic-first-text">{{ trafficMS(trafficStats.waits.first_text.mean_ms) }}</dd></div>
            <div><dt class="text-xs text-gray-500">{{ t(p + '.trafficSuccess') }}</dt><dd class="font-semibold tabular-nums" data-testid="source-traffic-success">{{ observationPercent(trafficStats.confirmed_success_rate) }}</dd></div>
          </dl>
          <p class="break-words text-xs text-gray-500">{{ t(p + '.trafficCounts', { requests: trafficStats.logical_requests, attempts: trafficStats.attempts, succeeded: trafficStats.succeeded, failed: trafficStats.failed, interrupted: trafficStats.interrupted, unknown: trafficStats.unknown }) }}</p>
          <p class="break-words text-xs text-gray-500">{{ t(p + '.trafficCoverage', { cache: observationPercent(trafficStats.raw_cache.coverage), text: observationPercent(trafficStats.waits.first_text.coverage), speed: observationPercent(trafficStats.output.rate.coverage), outcome: observationPercent(trafficStats.outcome_coverage) }) }}</p>
          <p class="text-xs text-gray-500">{{ t(p + '.trafficRateBoundary') }}</p>
          <details class="min-w-0" data-testid="source-traffic-details">
            <summary class="cursor-pointer text-sm">{{ t('upstreamOps.sources.details') }}</summary>
            <div class="mt-2 min-w-0 space-y-2">
              <p class="break-words text-xs">{{ t(p + '.trafficWindow', { from: formatDateTimeToMinute(traffic!.window_from, locale), until: formatDateTimeToMinute(traffic!.window_until, locale) }) }}</p>
              <p class="break-words text-xs">{{ t(p + '.trafficModel') }} {{ traffic!.model }}</p>
              <p class="text-xs text-gray-500">{{ t(p + '.trafficBoundary') }}</p>
              <UpstreamAttemptCacheMetrics :cache="trafficStats.raw_cache" :attempts="trafficStats.attempts" />
              <UpstreamWaitMetrics :waits="trafficStats.waits" :transport="traffic?.transport ?? null" scope="attempts" />
              <UpstreamOutputMetrics :output="trafficStats.output" :attempts="trafficStats.attempts" />
            </div>
          </details>
        </template>
      </section>
      <section v-if="state === 'matching'" class="min-w-0 space-y-2 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="source-cache-history">
        <h4 class="text-sm font-medium">{{ t(p + '.cacheTitle') }}</h4>
        <p class="text-sm" data-testid="source-cache-status">{{ t(p + (cache?.status === 'historical' ? '.cacheHistorical' : cache?.status === 'invalid_record' ? '.cacheInvalid' : cache?.status === 'not_observed' ? '.cacheNotObserved' : '.cacheNotLinked')) }}</p>
        <template v-if="cache?.status === 'historical'">
          <p class="text-sm" data-testid="source-cache-verdict">{{ t('admin.groupCacheTest.upstream.verdict.' + cache.run?.verdict) }}</p>
          <p class="text-sm" data-testid="source-cache-current-observation">{{ t('admin.groupCacheTest.upstream.current.' + (cache.scope_status === 'matching' ? upstreamCacheObservationReason(cache.run, cache.validity, observedNow) : 'not_reviewed')) }}</p>
          <p class="text-sm" data-testid="source-cache-scope">{{ t(p + '.cacheScopes.' + cache.scope_status) }}</p>
          <p class="text-xs text-gray-500">{{ t(p + '.cacheRecord') }} #{{ cache.plan_id }} / #{{ cache.result_id }} · {{ formatDateTimeToMinute(cache.finished_at!, locale) }}</p>
          <details data-testid="source-cache-details">
            <summary class="cursor-pointer text-sm">{{ t('upstreamOps.sources.details') }}</summary>
            <UpstreamCacheProbeResult :value="cache.run" :validity="cache.validity" :account-id="item.account_id" :model="entry.model" :observed-now="observedNow" :scope-status="cache.scope_status" />
          </details>
        </template>
      </section>
      <ModelTraceScheduledResult v-if="state === 'matching' && snapshot.result.modeltrace_observation?.status === 'historical'" :result="snapshot.result.modeltrace_observation.run" :model="entry.model" :validity="snapshot.result.modeltrace_observation.validity" :scope-status="snapshot.result.modeltrace_observation.scope_status" :observed-now="observedNow" data-testid="source-modeltrace" />
      <section v-if="state === 'matching' && snapshot.result.tool_call_observation" class="min-w-0 space-y-2 border-t border-gray-200 pt-3 dark:border-dark-600">
        <div class="flex flex-wrap items-center gap-2">
          <h4 class="text-sm font-medium">{{ t(p + '.toolTitle') }}</h4>
          <span v-if="tool?.status === 'historical'" class="rounded-full px-3 py-1 text-sm" :class="toolCallVerdict(tool.probe) === 'pass' ? 'bg-green-100 text-green-900 dark:bg-green-900/30 dark:text-green-200' : toolCallVerdict(tool.probe) === 'fail' ? 'bg-red-100 text-red-900 dark:bg-red-900/30 dark:text-red-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'" data-testid="source-tool-verdict">{{ t(p + '.toolStates.' + toolCallVerdict(tool.probe)) }}</span>
        </div>
        <p class="text-sm text-amber-800 dark:text-amber-300" data-testid="source-tool-status">{{ t(p + (snapshot.result.tool_call_observation.status === 'historical' ? '.toolHistorical' : snapshot.result.tool_call_observation.status === 'scope_not_covered' ? '.toolScopeNotCovered' : '.toolNotObserved')) }}</p>
        <p v-if="tool?.status === 'historical'" class="text-xs text-gray-600 dark:text-gray-300" data-testid="source-tool-route">{{ t('admin.accounts.pelicanTest.tool.route.' + toolCallRouteReason(tool.probe, tool.validity)) }}</p>
        <p v-if="tool?.status === 'historical'" class="text-xs text-gray-600 dark:text-gray-300" role="status" data-testid="source-tool-freshness">{{ t('admin.accounts.pelicanTest.tool.freshness.' + toolCallFreshnessState(tool.probe, tool.validity, observedNow)) }}</p>
        <p v-if="tool?.finished_at" class="text-xs text-gray-500">{{ t(p + '.toolFinishedAt') }} {{ formatDateTimeToMinute(tool.finished_at, locale) }}</p>
        <details v-if="snapshot.result.tool_call_observation.status === 'historical'" data-testid="source-tool-details">
          <summary class="cursor-pointer text-sm">{{ t('upstreamOps.sources.details') }}</summary>
          <ToolCallProbeCard :result="snapshot.result.tool_call_observation.probe" :model="entry.model" :validity="snapshot.result.tool_call_observation.validity" :observed-now="observedNow" />
        </details>
      </section>
    </template>
    <button v-if="canRefresh" type="button" class="btn btn-secondary" data-testid="source-monitoring-refresh" @click="emit('refresh')">{{ t(p + '.refreshInventory') }}</button>
  </section>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useObservationClock } from '@/composables/useObservationClock'
import { useProcurementConsentGroup } from '@/composables/useProcurementConsentGroup'
import { readProcurementSourceMonitoring, sourceMonitoringCommand, type ProcurementSourceMapping, type ProcurementSourceMonitoring } from '@/api/admin/procurementSources'
import type { AdminGroup, PelicanTestConfig, ScheduledTestPlan, UpstreamBillingApplicabilityEntry } from '@/types'
import { formatDateTimeToMinute } from '@/utils/format'
import { modelTracePlanDefaults, questionPrompt, toolCallFreshnessState, toolCallRouteReason, toolCallVerdict } from '@/utils/intelligenceTest'
import { useSmartToolVisibility } from '@/utils/smartOpsSidebar'
import type { ProcurementPerformanceObservation } from '@/api/admin/procurementCatalog'
import ProcurementScopeObservations from './ProcurementScopeObservations.vue'
import ToolCallProbeCard from '../account/ToolCallProbeCard.vue'
import ModelTraceScheduledResult from '../account/ModelTraceScheduledResult.vue'
import { observationPercent } from '@/utils/observationMetrics'
import UpstreamAttemptCacheMetrics from './UpstreamAttemptCacheMetrics.vue'
import UpstreamWaitMetrics from './UpstreamWaitMetrics.vue'
import UpstreamOutputMetrics from './UpstreamOutputMetrics.vue'
import UpstreamCacheProbeResult from './UpstreamCacheProbeResult.vue'
import { upstreamCacheObservationReason } from '@/api/admin/upstreamCacheProbe'
import Select from '@/components/common/Select.vue'
import { list as listGroups } from '@/api/admin/groups'
import ProcurementEvaluatedGates from './ProcurementEvaluatedGates.vue'
import { readProcurementManagement, previewProcurementManagement, saveProcurementManagement, type ProcurementManagementPreview, type ProcurementManagementState } from '@/api/admin/procurementCatalog'
import { validProcurementManagementState, validProcurementManagementPreview, matchesProcurementReviewSave } from '@/utils/procurementProductImpact'

const ScheduledTestsPanel = defineAsyncComponent(() => import('../account/ScheduledTestsPanel.vue'))
const props = defineProps<{
  item: ProcurementSourceMapping
  entry: UpstreamBillingApplicabilityEntry
  product?: Pick<AdminGroup, 'id' | 'name' | 'platform'>
  readOnOpen?: boolean
  scopeLocked?: boolean
  writingProductId?: number | null
}>()
const emit = defineEmits<{ refresh: []; scopeChanged: [productID: number, state: ProcurementManagementState | 'saving' | null] }>()
const { t, locale } = useI18n(), p = 'upstreamOps.sources.monitoring'
const { observedNow, observe, tick, clear: clearClock } = useObservationClock()
const scopeClock = useObservationClock()
const { consentFor } = useProcurementConsentGroup()
const scopeConsent = consentFor('fixed-source')
const scopeReview = ref<ProcurementManagementPreview | null>(null), scopeBusy = ref(false), scopeError = ref(''), scopeSaved = ref(false)
let scopeController: AbortController | undefined
let scopeWriteProductID: number | null = null
const scopeExpired = computed(() => !!scopeReview.value && Date.parse(scopeReview.value.expires_at) <= scopeClock.observedNow.value)
watch(scopeExpired, expired => { if (expired) scopeConsent.value = false })
function finishScopeWrite(state: ProcurementManagementState | null) {
  const id = scopeWriteProductID
  scopeWriteProductID = null
  if (id !== null) emit('scopeChanged', id, state)
}
function clearScope() {
  scopeController?.abort()
  scopeController = undefined
  scopeReview.value = null
  scopeBusy.value = false
  scopeConsent.value = false
  scopeSaved.value = false
  scopeError.value = ''
  scopeClock.clear()
  finishScopeWrite(null)
}
async function prepareScope() {
  tick()
  const id = productID.value
  if (!id || !canPrepareScope.value || scopeBusy.value) return
  clearScope()
  const request = new AbortController(); scopeController = request; scopeBusy.value = true
  try {
    const state = await readProcurementManagement(id, request.signal)
    if (scopeController !== request || request.signal.aborted) return
    tick()
    if (!canPrepareScope.value || !validProcurementManagementState(state, id) || state.mode === 'auto' || state.scope_state === 'invalid') throw new Error('scope authority not editable')
    const selected = sourceMonitoringCommand(props.item, props.entry, mode.value === 'stream', id)
    const selection = { source_mapping: selected.source_mapping!, request: selected.requests[0]! }
    if (state.scopes?.some(s => s.request.account_id === selection.request.account_id && s.source_mapping.id !== selection.source_mapping.id)) {
      scopeError.value = 'scopeSourceChanged'
      return
    }
    const key = JSON.stringify(Object.entries(selection.request.scope).sort())
    const scopes = (state.scopes ?? []).filter(s => s.source_mapping.id !== selection.source_mapping.id ||
      s.request.account_id !== selection.request.account_id || JSON.stringify(Object.entries(s.request.scope).sort()) !== key)
    scopes.push(selection)
    const ids = [...new Set(scopes.map(s => s.request.account_id))].sort((a,b) => a-b), started = performance.now()
    const next = await previewProcurementManagement(id, ids, request.signal, scopes)
    if (!validProcurementManagementPreview(next, id, ids, { state, scopes }) || next.version !== 2) throw new Error('scope preview invalid')
    if (scopeController === request && !request.signal.aborted) { scopeClock.observe(next.observed_at, started); scopeReview.value = next }
  } catch { if (scopeController === request && !request.signal.aborted) scopeError.value = 'scopeFailed' }
  finally { if (scopeController === request) { scopeBusy.value = false; scopeController = undefined } }
}
async function saveScope() {
  tick(); scopeClock.tick()
  const id = productID.value, preview = scopeReview.value
  if (!id || !canPrepareScope.value || !preview?.can_confirm || !scopeConsent.value || scopeExpired.value || scopeBusy.value) return
  const request = new AbortController(); scopeController = request; scopeBusy.value = true; scopeError.value = ''
  scopeReview.value = null; scopeConsent.value = false
  scopeWriteProductID = id
  emit('scopeChanged', id, 'saving')
  try {
    const written = await saveProcurementManagement(id, { version: 2, mode: 'review', expected_revision: preview.state.revision, account_ids: preview.memberships.map(m => m.account_id), observed_at: preview.observed_at, fingerprint: preview.fingerprint, scopes: preview.scopes! }, request.signal)
    if (scopeController !== request || request.signal.aborted) return
    const read = await readProcurementManagement(id, request.signal)
    if (!matchesProcurementReviewSave(preview, written, read)) throw new Error('unverified scope save')
    if (scopeController === request && !request.signal.aborted) {
      scopeSaved.value = true
      finishScopeWrite(read)
    }
  } catch {
    if (scopeController === request && !request.signal.aborted) {
      scopeError.value = 'scopeFailed'
      finishScopeWrite(null)
    }
  }
  finally { if (scopeController === request) { scopeBusy.value = false; scopeController = undefined } }
}
const mode = ref('stream'), reading = ref(false), error = ref(''), snapshot = ref<ProcurementSourceMonitoring | null>(null)
const pickedProductID = ref<number | null>(null), products = ref<Array<{ id: number; name: string; platform: string }>>([]), pickedProduct = ref<{ id: number; name: string } | null>(null)
const productID = computed({
  get: () => props.product?.id ?? pickedProductID.value,
  set: (id: number | null) => { if (!props.product) pickedProductID.value = id }
})
const selectedProduct = computed(() => props.product ?? pickedProduct.value)
const productInputID = `source-product-${useId()}`
const productsReading = ref(false), productsError = ref(false)
const productOptions = computed(() => {
  const rows: Array<{ value: number | null; label: string }> = [{ value: null, label: t(p + '.noProduct') }, ...products.value.map(row => ({ value: row.id, label: row.name }))]
  if (selectedProduct.value && !rows.some(row => row.value === selectedProduct.value!.id)) rows.unshift({ value: selectedProduct.value.id, label: selectedProduct.value.name })
  return rows
})
let productsController: AbortController | undefined
async function loadProducts(search: string) {
  productsController?.abort()
  const request = new AbortController(); productsController = request
  productsReading.value = true; productsError.value = false
  try {
    const next = await listGroups(1, 100, { search, sort_by: 'name', sort_order: 'asc' }, { signal: request.signal })
    if (!next || !Array.isArray(next.items) || !Number.isSafeInteger(next.total) || next.total < next.items.length || next.items.some(row => !Number.isSafeInteger(row.id) || row.id < 1 || typeof row.name !== 'string' || typeof row.platform !== 'string')) throw new Error('Invalid product list')
    if (productsController === request && !request.signal.aborted) products.value = next.items.filter(row => row.platform === props.item.platform)
  } catch {
    if (productsController === request && !request.signal.aborted) { products.value = []; productsError.value = true }
  } finally {
    if (productsController === request) { productsReading.value = false; productsController = undefined }
  }
}
watch(pickedProductID, id => { pickedProduct.value = products.value.find(row => row.id === id) ?? (pickedProduct.value?.id === id ? pickedProduct.value : null) }, { flush: 'sync' })
const identity = computed(() => JSON.stringify(sourceMonitoringCommand(props.item, props.entry, mode.value === 'stream', productID.value ?? undefined)))
const state = computed(() => {
  const source = snapshot.value?.result.source_observation
  return source?.state === 'matching' && source.valid_until && Date.parse(source.valid_until) <= observedNow.value ? 'expired' : source?.state
})
const reason = computed(() => state.value === 'expired' ? undefined : snapshot.value?.result.source_observation?.reason)
// Every model preview contains the entire product's previously saved scopes.
// Retire siblings at write start, without interrupting the writer's read-back.
watch(() => props.writingProductId, id => {
  if (id && id === productID.value && scopeWriteProductID === null) clearScope()
})
const poolPreview = computed(() => snapshot.value?.result.qualification_evidence?.reviewed_pool_id !== undefined ||
  snapshot.value?.result.product_procurement?.account_controls?.reason === 'shared_capacity_unavailable')
const canPrepareScope = computed(() => !poolPreview.value && !props.scopeLocked && !props.writingProductId && state.value === 'matching' && snapshot.value?.result.product_procurement?.candidate?.in_product === true &&
  snapshot.value.result.product_procurement.source_approval?.state === 'pass')
const tool = computed(() => snapshot.value?.result.tool_call_observation)
const cache = computed(() => snapshot.value?.result.cache_probe_observation)
const traffic = computed(() => snapshot.value?.result.traffic_observation)
const trafficStats = computed(() => traffic.value?.status === 'observed' ? traffic.value.stats : undefined)
type Point = ProcurementPerformanceObservation['points'][number]
const history = computed(() => snapshot.value?.result.performance_observation)
const performanceStates = ['pass', 'mismatch', 'error', 'unknown'] as const
const trends = computed(() => (['candy', 'pelican', 'modeltrace'] as const).map(kind => {
  const points = history.value?.points.filter(point => point.kind === kind).map(point => ({ ...point, label: pointLabel(point) })) ?? []
  return { kind, points, latest: points.at(-1) }
}))
function pointLabel(point: Point) {
  const key = point.state === 'pass' || point.state === 'mismatch' ? `performanceResults.${point.kind}.${point.state}` : `performanceStates.${point.state}`
  return `${t(`${p}.${key}`)} · ${formatDateTimeToMinute(point.started_at, locale.value)}`
}
function performanceClass(state: Point['state']) {
  return { pass: 'bg-emerald-500', mismatch: 'bg-red-500', error: 'bg-amber-500', unknown: 'bg-gray-400 dark:bg-gray-500' }[state]
}
const toolVisible = useSmartToolVisibility()
const canSchedule = computed(() => state.value === 'matching' && history.value?.status === 'ready' && toolVisible('/admin/accounts') &&
  ['openai', 'anthropic', 'gemini'].includes(props.item.platform) && (props.entry.capability ?? 'text') === 'text' && new TextEncoder().encode(props.entry.model).length <= 100)
const plannedKind = ref<Point['kind'] | null>(null)
const savedPlan = ref(''), planSaving = ref(false)
function togglePlan(kind: Point['kind']) {
  tick()
  savedPlan.value = ''
  plannedKind.value = canSchedule.value && plannedKind.value !== kind ? kind : null
}
watch(canSchedule, allowed => {
  if (!allowed) { plannedKind.value = null; planSaving.value = false }
}, { flush: 'sync' })
const planConfig = computed<PelicanTestConfig | null>(() => {
  const kind = plannedKind.value
  if (!kind) return null
  const { reasoning_effort, speed } = props.entry
  const config: PelicanTestConfig = kind === 'modeltrace' ? modelTracePlanDefaults() : {
    question_kind: kind, prompt: questionPrompt(kind), reasoning_effort: 'medium', parallel_count: 1, test_channel: 'account'
  }
  if (['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'].includes(reasoning_effort)) config.reasoning_effort = reasoning_effort
  if (speed && props.item.platform === 'anthropic') config.messages_speed = speed
  return config
})
function planCreated(plan: ScheduledTestPlan) {
  planSaving.value = false
  savedPlan.value = t(p + (plan.enabled ? '.planSavedEnabled' : '.planSavedPaused'), { id: plan.id, model: plan.model_id })
  plannedKind.value = null
}
function trafficMS(n: number | null | undefined) { return n != null && Number.isFinite(n) && n >= 0 ? `${n.toLocaleString(locale.value, { maximumFractionDigits: 1 })} ms` : '—' }
const canRefresh = computed(() => !reading.value && (error.value === 'changed' || state.value === 'mapping_changed' || state.value === 'expired' || reason.value === 'model_scope_not_declared' || reason.value === 'mapping_unavailable'))
let controller: AbortController | undefined
function clear() {
  plannedKind.value = null
  savedPlan.value = ''
  controller?.abort()
  controller = undefined
  snapshot.value = null
  clearClock()
  clearScope()
  reading.value = false
  error.value = ''
}
watch([identity, () => props.item, () => props.entry], clear, { flush: 'sync' })
async function read() {
  clear()
  const request = new AbortController(); controller = request; reading.value = true
  const started = performance.now()
  try {
    const data = productID.value === null ? await readProcurementSourceMonitoring(props.item, props.entry, mode.value === 'stream', request.signal) :
      await readProcurementSourceMonitoring(props.item, props.entry, mode.value === 'stream', request.signal, productID.value)
    if (controller === request && !request.signal.aborted) {
      observe(data.observed_at, started)
      snapshot.value = data
    }
  } catch (e) {
    if (controller === request && !request.signal.aborted) {
      const failure = e as { status?: number; response?: { status?: number } }
      const code = failure?.status ?? failure?.response?.status
      error.value = code === 409 ? 'changed' : code === 403 ? 'forbidden' : 'failed'
    }
  } finally {
    if (controller === request) { reading.value = false; controller = undefined }
  }
}
onMounted(() => { if (props.readOnOpen) void read() })
onBeforeUnmount(() => { clear(); productsController?.abort(); productsController = undefined })
</script>
