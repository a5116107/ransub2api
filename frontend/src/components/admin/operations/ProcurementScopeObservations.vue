<template>
  <section class="min-w-0 space-y-2 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="quality-scope-evidence">
    <h4 class="text-sm font-medium">{{ t(`${p}.qualityTitle`) }}</h4>
    <span class="inline-block max-w-full break-words rounded-full px-3 py-1 text-sm" :class="evidenceState(item.quality_evidence) === 'pass' ? 'bg-green-100 text-green-900 dark:bg-green-900/30 dark:text-green-200' : evidenceState(item.quality_evidence) === 'fail' ? 'bg-red-100 text-red-900 dark:bg-red-900/30 dark:text-red-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'" data-testid="quality-scope-status">{{ t(`${p}.qualityStates.${evidenceState(item.quality_evidence)}`) }}</span>
    <p class="text-sm font-medium text-amber-800 dark:text-amber-300">{{ t(`${p}.modelIdentityUnknown`) }}</p>
    <p v-if="item.quality_evidence" class="break-words text-sm">{{ t(`${p}.qualityReasons.${evidenceExpired(item.quality_evidence) ? 'expired' : item.quality_evidence.reason}`) }}</p>
    <details class="min-w-0 text-sm" data-testid="quality-evidence-details">
      <summary class="cursor-pointer">{{ t('upstreamOps.sources.details') }}</summary>
      <div class="mt-2 space-y-2">
        <template v-if="item.quality_evidence">
          <dl class="grid gap-3 text-sm sm:grid-cols-2">
            <div><dt class="text-gray-500">{{ t(`${p}.qualityRuleCoverage`) }}</dt><dd>{{ item.quality_evidence.confirmed_rules }} / {{ item.quality_evidence.rule_count }}</dd></div>
            <div><dt class="text-gray-500">{{ t(`${p}.qualitySampleCoverage`) }}</dt><dd>{{ item.quality_evidence.valid_samples }} / {{ item.quality_evidence.samples }}</dd></div>
            <div><dt class="text-gray-500">{{ t(`${p}.qualityEvaluatedAt`) }}</dt><dd class="break-all">{{ item.quality_evidence.evaluated_at }}</dd></div>
            <div><dt class="text-gray-500">{{ t(`${p}.qualityValidUntil`) }}</dt><dd class="break-all">{{ item.quality_evidence.valid_until ?? t('upstreamOps.unknown') }}</dd></div>
          </dl>
          <p v-if="item.quality_evidence.other_scope_rules" class="text-xs text-gray-500">{{ t(`${p}.qualityOtherScopes`, { count: item.quality_evidence.other_scope_rules }) }}</p>
          <details v-if="item.quality_evidence.rules.length" class="min-w-0 text-sm" data-testid="quality-scope-rules">
            <summary class="cursor-pointer">{{ t(`${p}.qualityRules`) }}</summary>
            <ul class="mt-2 space-y-2">
              <li v-for="rule in item.quality_evidence.rules" :key="rule.plan_id" class="break-words rounded border border-gray-200 p-2 dark:border-dark-600">
                #{{ rule.plan_id }} · {{ t(`${p}.qualityStates.${evidenceState(rule)}`) }} · {{ t(`${p}.qualityReasons.${evidenceExpired(rule) ? 'expired' : rule.reason}`) }}
                <p>{{ t(`${p}.qualitySampleCoverage`) }}: {{ rule.valid_samples }} / {{ rule.samples }}</p>
                <p class="break-all">{{ t(`${p}.qualityValidUntil`) }}: {{ rule.valid_until ?? t('upstreamOps.unknown') }}</p>
              </li>
            </ul>
          </details>
        </template>
        <p v-else class="text-sm">{{ t(`${p}.qualityLegacy`) }}</p>
        <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.qualityBoundary`) }}</p>
      </div>
    </details>
  </section>
  <section v-if="item.quality_evidence?.model_behavior" class="min-w-0 space-y-2 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="model-behavior-evidence">
    <h4 class="text-sm font-medium">{{ t(`${p}.modelBehaviorTitle`) }}</h4>
    <span class="inline-block max-w-full break-words rounded-full px-3 py-1 text-sm" :class="evidenceState(item.quality_evidence.model_behavior) === 'pass' ? 'bg-green-100 text-green-900 dark:bg-green-900/30 dark:text-green-200' : evidenceState(item.quality_evidence.model_behavior) === 'fail' ? 'bg-red-100 text-red-900 dark:bg-red-900/30 dark:text-red-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'" data-testid="model-behavior-status">{{ t(`${p}.gateStates.${evidenceState(item.quality_evidence.model_behavior)}`) }}</span>
    <p class="break-words text-sm">{{ t(`${p}.${evidenceExpired(item.quality_evidence.model_behavior) ? 'evaluatedGatesReasons.expired' : `modelBehaviorReasons.${item.quality_evidence.model_behavior.reason}`}`) }}</p>
    <p class="break-all text-xs">{{ t(`${p}.qualityValidUntil`) }}: {{ item.quality_evidence.model_behavior.valid_until ?? t('upstreamOps.unknown') }}</p>
  </section>
  <section class="min-w-0 space-y-2 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="availability-scope-evidence">
    <h4 class="text-sm font-medium">{{ t(`${p}.availabilityTitle`) }}</h4>
    <span class="inline-block max-w-full break-words rounded-full px-3 py-1 text-sm" :class="evidenceState(item.availability_evidence) === 'pass' ? 'bg-green-100 text-green-900 dark:bg-green-900/30 dark:text-green-200' : evidenceState(item.availability_evidence) === 'fail' ? 'bg-red-100 text-red-900 dark:bg-red-900/30 dark:text-red-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'" data-testid="availability-scope-status">{{ t(`${p}.availabilityStates.${evidenceState(item.availability_evidence)}`) }}</span>
    <p v-if="item.availability_evidence" class="break-words text-sm">{{ t(`${p}.availabilityReasons.${evidenceExpired(item.availability_evidence) ? 'expired' : item.availability_evidence.reason}`) }}</p>
    <details class="min-w-0 text-sm" data-testid="availability-evidence-details">
      <summary class="cursor-pointer">{{ t('upstreamOps.sources.details') }}</summary>
      <div class="mt-2 space-y-2">
        <template v-if="item.availability_evidence">
          <p class="text-sm">{{ t(`${p}.availabilityCoverage`, { confirmed: item.availability_evidence.confirmed_rules, total: item.availability_evidence.rule_count }) }}</p>
          <p class="break-all text-xs">{{ t(`${p}.qualityEvaluatedAt`) }}: {{ item.availability_evidence.evaluated_at }}</p>
          <p class="break-all text-xs">{{ t(`${p}.qualityValidUntil`) }}: {{ item.availability_evidence.valid_until ?? t('upstreamOps.unknown') }}</p>
        </template>
        <p v-else class="text-sm">{{ t(`${p}.availabilityLegacy`) }}</p>
        <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.availabilityBoundary`) }}</p>
      </div>
    </details>
  </section>

</template>
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { ProcurementClassification } from '@/api/admin/procurementCatalog'

const props = defineProps<{ item: Pick<ProcurementClassification, 'quality_evidence' | 'availability_evidence'>; observedNow: number; sourceValidUntil?: string | null }>()
const { t } = useI18n(), p = 'upstreamOps.procurement'
const evidenceExpired = (evidence?: { valid_until: string | null }) => Boolean((props.sourceValidUntil && Date.parse(props.sourceValidUntil) <= props.observedNow) || (evidence?.valid_until && Date.parse(evidence.valid_until) <= props.observedNow))
const evidenceState = (evidence?: { status: string; valid_until: string | null }) => evidence && !evidenceExpired(evidence) ? evidence.status : 'unknown'
</script>
