<template>
  <section v-if="item.product_procurement" class="space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="product-evaluated-gates">
    <div class="space-y-1 border-b border-gray-200 pb-2 dark:border-dark-600" data-testid="product-qualification">
      <h4 class="text-sm font-medium">{{ t(`${p}.qualificationTitle`) }}</h4>
      <span class="inline-block max-w-full break-words rounded-full px-3 py-1 text-sm" :class="gateBadgeClass(qualificationState === 'qualified' ? 'pass' : qualificationState === 'blocked' ? 'fail' : 'unknown')" data-testid="product-qualification-status">{{ t(`${p}.qualificationStates.${qualificationState}`) }}</span>
      <p class="break-words text-sm" data-testid="product-qualification-reason">{{ t(`${p}.qualificationReasons.${qualificationReason}`) }}</p>
      <p v-if="unmetGates.length" class="break-words text-xs" data-testid="product-qualification-unmet">{{ t(`${p}.qualificationUnmet`) }} {{ unmetGates.map(key => t(`${p}.gateNames.${key}`)).join(' · ') }}</p>
      <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.qualificationBoundary`) }}</p>
    </div>
    <h4 class="text-sm font-medium">{{ t(`${p}.evaluatedGatesTitle`) }}</h4>
    <span class="inline-block max-w-full break-words rounded-full px-3 py-1 text-sm" :class="gateBadgeClass(evaluatedGatesState(item))" data-testid="product-evaluated-gates-status">{{ t(`${p}.evaluatedGatesStates.${evaluatedGatesState(item)}`) }}</span>
    <template v-if="item.product_procurement.evaluated_gates && [3, 4, 5, 6, 7, 8, 9, 10, 11, 12].includes(item.product_procurement.evaluated_gates.version)">
      <p class="text-sm">{{ t(`${p}.evaluatedGatesCoverage`, { passed: item.product_procurement.evaluated_gates.passed_gates, required: item.product_procurement.evaluated_gates.required_gates }) }}</p>
      <p class="break-words text-sm">{{ t(`${p}.evaluatedGatesReasons.${evidenceExpired(item.product_procurement.evaluated_gates) ? 'expired' : item.product_procurement.evaluated_gates.reason}`) }}</p>
      <p class="break-all text-xs">{{ t(`${p}.qualityEvaluatedAt`) }}: {{ item.product_procurement.evaluated_gates.evaluated_at }}</p>
      <p v-if="item.product_procurement.evaluated_gates.valid_until" class="break-all text-xs">{{ t(`${p}.qualityValidUntil`) }}: {{ item.product_procurement.evaluated_gates.valid_until }}</p>
    </template>
    <p v-else class="text-sm">{{ t(`${p}.evaluatedGatesLegacy`) }}</p>
    <ul v-if="item.product_procurement.evaluated_gates && item.product_procurement.evaluated_gates.version >= 4" class="grid min-w-0 gap-2 sm:grid-cols-2" data-testid="product-evaluated-gate-list" :aria-label="t(`${p}.gateDetailsTitle`)">
      <li v-for="gate in item.product_procurement.evaluated_gates.gates" :key="gate.key" class="min-w-0 space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="product-evaluated-gate">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-sm font-medium">{{ t(`${p}.gateNames.${gate.key}`) }}</span>
          <span class="max-w-full break-words rounded-full px-2 py-1 text-xs" :class="gateBadgeClass(evidenceExpired(gate) ? 'unknown' : gate.state)">{{ t(`${p}.gateStates.${evidenceExpired(gate) ? 'unknown' : gate.state}`) }}</span>
        </div>
        <p class="break-words text-sm">{{ t(`${p}.evaluatedGatesReasons.${evidenceExpired(gate) ? 'expired' : gate.reason}`) }}</p>
        <template v-if="gate.key === 'cache' && item.product_procurement.cache">
          <p class="break-words text-xs" data-testid="product-cache-threshold">{{ t(`${p}.cacheThreshold`, { rate: percent(item.product_procurement.cache.requirement.min_token_hit_rate), rounds: item.product_procurement.cache.requirement.min_warm_rounds }) }}</p>
          <p v-if="item.product_procurement.cache.evidence?.state === 'current'" class="break-words text-xs" data-testid="product-cache-measured">{{ t(`${p}.cacheMeasured`, { rate: percent(item.product_procurement.cache.evidence.token_hit_rate), rounds: item.product_procurement.cache.evidence.warm_rounds }) }}</p>
          <p class="break-words text-xs text-gray-500">{{ t(`${p}.cacheBoundary`) }}</p>
        </template>
        <p class="break-all text-xs text-gray-500">{{ t(`${p}.qualityValidUntil`) }}: {{ gate.valid_until ?? t('upstreamOps.unknown') }}</p>
      </li>
    </ul>
    <p v-else-if="item.product_procurement.evaluated_gates?.version === 3" class="text-xs text-gray-500" data-testid="product-gate-details-legacy">{{ t(`${p}.gateDetailsLegacy`) }}</p>
    <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.evaluatedGatesBoundary`) }}</p>
  </section>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ProcurementClassification } from '@/api/admin/procurementCatalog'
import { validProcurementQualification } from '@/utils/procurementScopeEvidence'
const props = defineProps<{ item: ProcurementClassification; observedNow: number }>()
const { t } = useI18n(), p = 'upstreamOps.procurement'
const qualificationValid = computed(() => validProcurementQualification(props.item, props.item.qualification_evidence?.evaluated_at ?? ''))
const qualificationState = computed(() => qualificationValid.value && props.item.qualification_evidence ? evidenceExpired(props.item.qualification_evidence) ? 'pending' : props.item.qualification_evidence.state : 'not_evaluated')
const qualificationReason = computed(() => qualificationState.value === 'not_evaluated' ? 'not_evaluated' : evidenceExpired(props.item.qualification_evidence) ? 'expired' : props.item.qualification_evidence!.reason)
const unmetGates = computed(() => qualificationValid.value && !evidenceExpired(props.item.qualification_evidence) ? props.item.qualification_evidence?.unmet_gates ?? [] : [])
function evidenceExpired(evidence?: { valid_until: string | null }) { return Boolean(evidence?.valid_until && Date.parse(evidence.valid_until) <= props.observedNow) }
function evaluatedGatesState(item: ProcurementClassification) {
  const gates = item.product_procurement?.evaluated_gates
  return gates && [3, 4, 5, 6, 7, 8, 9, 10, 11, 12].includes(gates.version) && !evidenceExpired(gates) ? gates.state : 'unknown'
}
function percent(value?: number | null) { return typeof value === 'number' ? Math.round(value * 10000) / 100 : t('upstreamOps.unknown') }
function gateBadgeClass(state: string) {
  return state === 'pass' ? 'bg-green-100 text-green-900 dark:bg-green-900/30 dark:text-green-200' : state === 'fail' ? 'bg-red-100 text-red-900 dark:bg-red-900/30 dark:text-red-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'
}
</script>
