<template>
  <section class="min-w-0 space-y-3 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="source-monitoring">
    <div class="flex flex-wrap items-end gap-3">
      <label class="min-w-0 text-sm">{{ t(p + '.mode') }}
        <select v-model="mode" class="input mt-1 block w-full">
          <option value="stream">{{ t(p + '.stream') }}</option>
          <option value="non_stream">{{ t(p + '.nonStream') }}</option>
        </select>
      </label>
      <button type="button" class="btn btn-secondary" :disabled="reading" data-testid="source-monitoring-read" @click="read">{{ t(p + '.read') }}</button>
    </div>
    <p class="text-xs leading-5 text-gray-500">{{ t(p + '.scope') }}</p>
    <p v-if="reading" role="status">{{ t('common.loading') }}</p>
    <p v-else-if="error" role="alert" class="text-sm text-red-700 dark:text-red-300">{{ t(p + '.' + error) }}</p>
    <template v-else-if="snapshot">
      <p class="break-words text-sm font-medium text-amber-800 dark:text-amber-300" data-testid="source-monitoring-conclusion">{{ t(p + (reason ? '.reasons.' + reason : '.states.' + state)) }}</p>
      <p class="text-xs text-gray-500">{{ t(p + '.readAt') }} {{ formatDateTimeToMinute(snapshot.observed_at, locale) }}</p>
      <ProcurementScopeObservations v-if="state === 'matching'" :item="snapshot.result" :observed-now="observedNow" :source-valid-until="snapshot.result.source_observation?.valid_until" />
    </template>
    <button v-if="canRefresh" type="button" class="btn btn-secondary" data-testid="source-monitoring-refresh" @click="emit('refresh')">{{ t(p + '.refreshInventory') }}</button>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useObservationClock } from '@/composables/useObservationClock'
import { readProcurementSourceMonitoring, sourceMonitoringCommand, type ProcurementSourceMapping, type ProcurementSourceMonitoring } from '@/api/admin/procurementSources'
import type { UpstreamBillingApplicabilityEntry } from '@/types'
import { formatDateTimeToMinute } from '@/utils/format'
import ProcurementScopeObservations from './ProcurementScopeObservations.vue'

const props = defineProps<{ item: ProcurementSourceMapping; entry: UpstreamBillingApplicabilityEntry }>()
const emit = defineEmits<{ refresh: [] }>()
const { t, locale } = useI18n(), p = 'upstreamOps.sources.monitoring'
const { observedNow, observe, clear: clearClock } = useObservationClock()
const mode = ref('stream'), reading = ref(false), error = ref(''), snapshot = ref<ProcurementSourceMonitoring | null>(null)
const identity = computed(() => JSON.stringify(sourceMonitoringCommand(props.item, props.entry, mode.value === 'stream')))
const state = computed(() => {
  const source = snapshot.value?.result.source_observation
  return source?.state === 'matching' && source.valid_until && Date.parse(source.valid_until) <= observedNow.value ? 'expired' : source?.state
})
const reason = computed(() => state.value === 'expired' ? undefined : snapshot.value?.result.source_observation?.reason)
const canRefresh = computed(() => !reading.value && (error.value === 'changed' || state.value === 'mapping_changed' || state.value === 'expired' || reason.value === 'model_scope_not_declared' || reason.value === 'mapping_unavailable'))
let controller: AbortController | undefined
function clear() { controller?.abort(); controller = undefined; snapshot.value = null; clearClock(); reading.value = false; error.value = '' }
watch([identity, () => props.item, () => props.entry], clear, { flush: 'sync' })
async function read() {
  clear()
  const request = new AbortController(); controller = request; reading.value = true
  const started = performance.now()
  try {
    const data = await readProcurementSourceMonitoring(props.item, props.entry, mode.value === 'stream', request.signal)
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
onBeforeUnmount(clear)
</script>
