<template>
  <BaseDialog :show="true" :title="t('accountPerformance.title') + ' · ' + accountName" width="wide" @close="emit('close')">
    <div class="space-y-4">
      <p v-if="loading">{{ t('accountPerformance.loading') }}</p>
      <p v-if="error" role="alert" data-testid="performance-warning" class="text-sm text-red-600">{{ error }}</p>
      <p v-if="released" role="status" class="text-sm text-primary-700 dark:text-primary-300" data-testid="release-result">{{ t('accountPerformance.released') }}</p>
      <template v-if="metrics">
        <div v-if="metrics.paused || released" class="space-y-2 rounded-lg border border-amber-300 p-3">
          <p class="text-sm">{{ t('accountPerformance.releaseScope') }}</p>
          <AccountSupplyImpact :key="metrics.revision" :account-ids="[accountId]" performance-only />
        </div>
        <AccountPerformanceCell :metrics="metrics" :can-configure="false" :notice-user-id="noticeUserId" :upstream-error-threshold="upstreamErrorThreshold" />
        <p class="text-xs text-gray-500">{{ t('accountPerformance.samples',{tps:metrics.tps_samples,ttft:metrics.ttft_samples,quality:metrics.quality_samples}) }}</p>
        <p v-if="metrics.paused" class="text-sm text-amber-600">{{ t('accountPerformance.reason',{reason:metrics.reason}) }}</p>
        <label class="flex items-center gap-2 text-sm"><input v-model="config.enabled" type="checkbox" data-testid="monitor-enabled">{{ t('accountPerformance.enabled') }}</label>
        <table class="w-full table-fixed break-words text-left text-sm">
          <thead><tr><th></th><th>{{ t('accountPerformance.min') }}</th><th>{{ t('accountPerformance.max') }}</th></tr></thead>
          <tbody><tr v-for="metric in metricKeys" :key="metric" :data-threshold="metric">
            <th class="py-2 pr-2"><span class="inline-flex max-w-full flex-wrap items-center gap-1">
              {{ t('accountPerformance.' + metric, { minutes: windowMinutes }) }} {{ metric==='ttft' ? '(' + t('accountPerformance.ms') + ')' : isPercentageMetric(metric)?'(%)':'' }}
              <NewFeatureBadge v-if="metric==='upstream_error' && noticeUserId != null" :notice-id="NEW_FEATURE_NOTICES.accountUpstreamHTTPErrorThreshold" :user-id="noticeUserId" compact />
            </span></th>
            <td v-for="bound in bounds" :key="bound" class="p-1"><input v-model="fields[metric][bound]" type="number" min="0" :max="isPercentageMetric(metric)?100:1000000000" step="any" :aria-label="t('accountPerformance.'+metric, { minutes: windowMinutes })+' '+t('accountPerformance.'+bound)" :placeholder="t('accountPerformance.noBound')" class="input w-full min-w-0" :data-testid="metric+'-'+bound"></td>
          </tr></tbody>
        </table>
        <details class="space-y-2 text-sm">
          <summary class="cursor-pointer">{{ t('accountPerformance.howItWorks') }}</summary>
          <p class="text-xs text-gray-500">{{ t('accountPerformance.semantics', { minutes: windowMinutes }) }}</p>
          <p class="text-xs text-gray-500">{{ t('accountPerformance.qualityNote') }}</p>
          <p class="text-xs text-gray-500" data-testid="upstream-threshold-samples">{{ t('accountPerformance.upstreamThresholdSamples', { failures: metrics.upstream_error?.failures ?? '—', total: metrics.upstream_error?.total ?? '—' }) }}</p>
          <p class="text-xs text-gray-500" data-testid="upstream-threshold-note">{{ t('accountPerformance.upstreamThresholdNote', { minutes: windowMinutes }) }}</p>
          <p class="rounded-lg bg-amber-50 p-3 text-xs text-amber-800 dark:bg-amber-900/20 dark:text-amber-200">{{ t('accountPerformance.latchNote') }}</p>
        </details>
        <h4 class="text-sm font-semibold">{{ t('accountPerformance.audit') }}</h4>
        <p v-if="auditError" class="text-xs text-red-600">{{ t('accountPerformance.auditUnavailable') }}</p>
        <p v-else-if="!events.length" class="text-xs text-gray-500">{{ t('accountPerformance.noEvents') }}</p>
        <ul v-else class="max-h-32 overflow-auto text-xs text-gray-500"><li v-for="event in events" :key="event.id">{{ event.created_at }} · {{ t('accountPerformance.'+event.action+'Event') }} · r{{ event.revision }} / #{{ event.pause_generation }}</li></ul>
      </template>
    </div>
    <template #footer>
      <button type="button" class="btn btn-secondary" :disabled="busy||loading" data-testid="performance-reload" @click="reload()">{{ t('accountPerformance.refresh') }}</button>
      <button v-if="metrics?.paused" type="button" class="btn btn-secondary" :disabled="busy||loading||mustReload" data-testid="performance-release" @click="release">{{ t('accountPerformance.release') }}</button>
      <button type="button" class="btn btn-primary" :disabled="busy||loading||mustReload||!metrics" data-testid="performance-save" @click="save">{{ t('accountPerformance.save') }}</button>
    </template>
  </BaseDialog>
</template>
<script setup lang="ts">
import { computed, onMounted, ref, reactive } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import { emptyPerformanceConfig, performanceWindowMinutes, type AccountPerformance, type PerformanceConfig, type PerformanceEvent } from '@/types/accountPerformance'
import BaseDialog from '@/components/common/BaseDialog.vue'
import NewFeatureBadge from '@/components/common/NewFeatureBadge.vue'
import { NEW_FEATURE_NOTICES } from '@/constants/newFeatureNotices'
import AccountSupplyImpact from '@/components/admin/account/AccountSupplyImpact.vue'
import AccountPerformanceCell from './AccountPerformanceCell.vue'
const props=defineProps<{accountId:number;accountName:string;noticeUserId?:number|null;upstreamErrorThreshold?:number|null}>()
const emit=defineEmits<{close:[];updated:[]}>()
const {t}=useI18n()
const metrics=ref<AccountPerformance|null>(null),events=ref<PerformanceEvent[]>([])
const windowMinutes = computed(() => performanceWindowMinutes(metrics.value ?? undefined))
const config=ref<PerformanceConfig>(emptyPerformanceConfig())
const loading=ref(false),busy=ref(false),error=ref(''),auditError=ref(false)
const released=ref(false),mustReload=ref(false)
const metricKeys=['tps','degradation','ttft','upstream_error'] as const,bounds=['min','max'] as const
const fields=reactive<Record<typeof metricKeys[number],Record<typeof bounds[number],string|number>>>({tps:{min:'',max:''},degradation:{min:'',max:''},ttft:{min:'',max:''},upstream_error:{min:'',max:''}})
const isPercentageMetric=(metric:typeof metricKeys[number])=>metric==='degradation'||metric==='upstream_error'
async function reload(){
 loading.value=true;error.value='';released.value=false
 try{
  const data=await adminAPI.accounts.getPerformance([props.accountId]);const m=data[props.accountId]
  if(!m || m.account_id!==props.accountId || !Number.isSafeInteger(m.revision) || m.revision<0 ||
     !Number.isSafeInteger(m.pause_generation) || m.pause_generation<0 || typeof m.paused!=='boolean' ||
     typeof m.config?.enabled!=='boolean') throw new Error('invalid account metrics')
  mustReload.value=false
  metrics.value=m;config.value={...emptyPerformanceConfig(),...m.config}
  for(const key of metricKeys)for(const bound of bounds)fields[key][bound]=m.config[key]?.[bound]??''
  auditError.value=false
  try{events.value=await adminAPI.accounts.getPerformanceEvents(props.accountId)}catch{auditError.value=true}
 }catch{metrics.value=null;error.value=t('accountPerformance.unavailable')}finally{loading.value=false}
}
async function save(){
 if(busy.value||loading.value||mustReload.value)return
 const next=emptyPerformanceConfig();next.enabled=config.value.enabled
 for(const key of metricKeys){
  for(const bound of bounds){const raw=fields[key][bound];next[key][bound]=raw===''?null:Number(raw)}
  const {min,max}=next[key]
  if([min,max].some(n=>n!==null&&(!Number.isFinite(n)||n<0||n>(isPercentageMetric(key)?100:1e9)))||(min!==null&&max!==null&&min>max)){error.value=t('accountPerformance.invalid');return}
 }
 if(!metrics.value)return
 busy.value=true;error.value='';released.value=false
 try{await adminAPI.accounts.savePerformance(props.accountId,next,metrics.value.revision);emit('updated');await reload()}catch{mustReload.value=true;error.value=t('accountPerformance.failed')}finally{busy.value=false}
}
async function release() {
  const before = metrics.value
  if (!before?.paused || busy.value || loading.value || mustReload.value) return
  busy.value = true
  error.value = ''
  try {
    await adminAPI.accounts.releasePerformance(props.accountId, before.revision, before.pause_generation)
    await reload()
    const after = metrics.value
    if (!after || after.paused || after.config.enabled || after.revision !== before.revision + 1 ||
        after.pause_generation !== before.pause_generation || after.paused_at !== null) {
      mustReload.value = true
      error.value = t('accountPerformance.releaseUnknown')
      return
    }
    released.value = true
    emit('updated')
  } catch {
    mustReload.value = true
    error.value = t('accountPerformance.releaseUnknown')
  } finally {
    busy.value = false
  }
}
onMounted(reload)
</script>
