<template>
  <section class="space-y-4 border-t border-gray-100 pt-5 dark:border-dark-700" data-testid="monitoring-probe-budget">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <h3 class="font-semibold text-gray-900 dark:text-white">{{ t(`${prefix}.title`) }}</h3>
      <button type="button" class="btn btn-secondary btn-sm" :disabled="loading || saving || previewing" data-testid="probe-budget-refresh" @click="load">{{ t('common.refresh') }}</button>
    </div>
    <p class="text-sm text-gray-600 dark:text-gray-300">{{ t(`${prefix}.scopeHint`) }}</p>
    <p v-if="loading" class="text-sm text-gray-500" role="status">{{ t('common.loading') }}</p>
    <p v-if="error" role="alert" class="text-sm text-red-700 dark:text-red-300">{{ error }}</p>
    <p v-if="notice" role="status" class="text-sm text-emerald-700 dark:text-emerald-300">{{ notice }}</p>
    <template v-if="summary">
      <p class="text-sm font-medium text-gray-800 dark:text-gray-200" data-testid="probe-budget-mode" aria-live="polite">
        {{ t(`${prefix}.${summary.settings.enabled ? 'enforced' : 'observeOnly'}`) }}
        <strong v-if="limitsReached" data-testid="probe-budget-limit-reached">{{ t(`${prefix}.limitReached`, { items: limitsReached }) }}</strong>
      </p>
      <div v-for="row in counterRows" :key="row.id" class="grid gap-4" :class="row.id === 'tokens' ? 'sm:grid-cols-2' : 'sm:grid-cols-3'" :data-testid="`probe-budget-${row.id}`">
        <div v-for="counter in row.items" :key="counter.label" class="min-w-0">
          <p class="text-sm text-gray-700 dark:text-gray-200">{{ t(`${prefix}.${counter.label}`) }}</p>
          <p class="font-mono text-sm text-gray-900 dark:text-white">{{ displayUsage(counter.used) }} / {{ row.id === 'tokens' && counter.limit === 0 ? t(`${prefix}.unlimited`) : displayUsage(counter.limit) }}</p>
          <progress v-if="hasLimit(counter)" class="h-2 w-full accent-blue-600" :aria-label="t(`${prefix}.${counter.label}`)" :value="counter.used" :max="counter.limit" />
        </div>
      </div>
      <p class="rounded-lg border border-amber-200 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200" data-testid="probe-budget-coverage">{{ t(`${prefix}.usageCoverage`, { reported: displayUsage(summary.usage_reported), unknown: displayUsage(summary.usage_unknown), pending: displayUsage(summary.usage_pending) }) }}</p>
      <p class="text-xs text-gray-600 dark:text-gray-300">{{ t(`${prefix}.observedAt`, { value: summary.observed_at }) }}</p>
    </template>
    <fieldset v-if="confirmed" :disabled="loading || saving || previewing" class="space-y-4">
      <div class="flex items-center justify-between gap-4">
        <label id="probe-budget-enabled-label" class="font-medium text-gray-900 dark:text-white">{{ t(`${prefix}.enabled`) }}</label>
        <Toggle v-model="form.enabled" aria-labelledby="probe-budget-enabled-label" data-testid="probe-budget-enabled" />
      </div>
      <div class="grid gap-4 sm:grid-cols-2">
        <div v-for="field in fields" :key="field.key" class="min-w-0">
          <label :for="`probe-budget-${field.key}`" class="mb-2 block text-sm font-medium text-gray-700 dark:text-gray-300">{{ t(`${prefix}.${field.key}`) }}</label>
          <input :id="`probe-budget-${field.key}`" v-model.number="form[field.key]" type="number" :min="field.min" :max="field.max" step="1" class="input w-full" />
        </div>
      </div>
      <p class="text-sm text-gray-600 dark:text-gray-300">{{ t(`${prefix}.reserveHint`) }}</p>
      <p class="text-sm text-gray-600 dark:text-gray-300">{{ t(`${prefix}.tokenHint`) }}</p>
      <p class="text-sm text-gray-600 dark:text-gray-300">{{ t(`${prefix}.deferralHint`) }}</p>
      <div class="rounded-lg border border-amber-200 bg-amber-50 p-4 text-sm text-amber-950 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-100" data-testid="probe-budget-capacity" aria-live="polite">
        <h4 class="font-semibold">{{ t(`${prefix}.capacityTitle`) }}</h4>
        <template v-if="coverage && coverageMatches">
          <p class="mt-2 font-medium" data-testid="probe-budget-capacity-verdict">{{ t(`${prefix}.${coverage.blocking_reasons.length ? 'capacityExceeded' : knownScopesInactive ? 'capacityInactive' : 'capacityPartial'}`) }}</p>
          <ul v-if="coverage.blocking_reasons.length || coverage.warnings.length" class="mt-2 list-inside list-disc space-y-1" data-testid="probe-budget-capacity-reasons">
            <li v-for="reason in [...coverage.blocking_reasons, ...coverage.warnings]" :key="reason">{{ capacityReason(reason) }}</li>
          </ul>
          <dl class="mt-3 grid gap-3 sm:grid-cols-2">
            <div><dt>{{ t(`${prefix}.capacityTargets`) }}</dt><dd class="font-mono">{{ coverage.inventory_complete ? '' : '≥ ' }}{{ coverage.accounts }} / {{ coverage.interval_minutes }} {{ t(`${prefix}.capacityMinutes`) }}</dd></div>
            <div><dt>{{ t(`${prefix}.capacitySweep`) }}</dt><dd class="font-mono">≥ {{ coverage.minimum_requests_per_sweep }}</dd></div>
            <div><dt>{{ t(`${prefix}.capacityDay`) }}</dt><dd class="font-mono">≥ {{ coverage.minimum_requests_per_day }}</dd></div>
            <div><dt>{{ t(`${prefix}.capacityRegular`) }}</dt><dd class="font-mono">{{ coverage.regular_minute_capacity }} / {{ coverage.regular_day_capacity }}</dd></div>
          </dl>
          <p class="mt-3">{{ t(`${prefix}.capacityBatches`, { batches: coverage.minimum_sweep_batches, rate: coverage.runner_accounts_per_minute }) }}</p>
          <p class="mt-2">{{ t(`${prefix}.capacityInventory`, { newapi: coverage.new_api_accounts, unknown: coverage.unresolved_accounts }) }}</p>
          <div class="mt-4 border-t border-amber-300 pt-3 dark:border-amber-800" data-testid="probe-budget-billing-scopes">
            <h5 class="font-semibold">{{ t(`${prefix}.billingScopesTitle`) }}</h5>
            <template v-if="billingScopes">
              <p class="mt-2 font-medium" data-testid="billing-scopes-verdict">{{ t(`${prefix}.${billingScopes.over_limit_sites || billingScopes.over_limit_credential_groups ? 'billingScopesExceeded' : 'billingScopesPartial'}`) }}</p>
              <dl class="mt-3 grid gap-3 sm:grid-cols-2">
                <div data-testid="billing-scopes-sites"><dt>{{ t(`${prefix}.billingScopesSites`, { count: billingScopes.sites, exceeded: billingScopes.over_limit_sites }) }}</dt><dd class="font-mono">≥ {{ billingScopes.max_site_requests_per_sweep }} / {{ billingScopes.site_sweep_capacity }}</dd></div>
                <div data-testid="billing-scopes-credentials"><dt>{{ t(`${prefix}.billingScopesCredentials`, { count: billingScopes.credential_groups, exceeded: billingScopes.over_limit_credential_groups }) }}</dt><dd class="font-mono">≥ {{ billingScopes.max_credential_requests_per_sweep }} / {{ billingScopes.credential_sweep_capacity }}</dd></div>
              </dl>
              <p class="mt-2">{{ t(`${prefix}.billingScopesUnknown`, { management: billingScopes.new_api_authorization_groups, sites: billingScopes.unresolved_sites, credentials: billingScopes.unresolved_credentials, authorizations: billingScopes.unresolved_new_api_authorizations }) }}</p>
            </template>
            <p v-else class="mt-2 font-medium">{{ t(`${prefix}.billingScopesUnavailable`) }}</p>
            <p class="mt-2 text-xs">{{ t(`${prefix}.billingScopesHint`) }}</p>
          </div>
          <div class="mt-4 border-t border-amber-300 pt-3 dark:border-amber-800" data-testid="probe-budget-periodic-sites">
            <h5 class="font-semibold">{{ t(`${prefix}.periodicSitesTitle`) }}</h5>
            <template v-if="periodicSites">
              <p class="mt-2 font-medium" data-testid="periodic-sites-verdict">{{ t(`${prefix}.${periodicSites.over_limit_sites ? 'periodicSitesExceeded' : 'periodicSitesPartial'}`) }}</p>
              <dl class="mt-3 grid gap-3 sm:grid-cols-2">
                <div data-testid="periodic-sites-capacity"><dt>{{ t(`${prefix}.periodicSitesCapacity`, { sites: periodicSites.sites, exceeded: periodicSites.over_limit_sites }) }}</dt><dd class="font-mono">≥ {{ periodicSites.max_requests_per_day }} / {{ periodicSites.site_day_capacity }}</dd></div>
                <div data-testid="periodic-sites-contributions"><dt>{{ t(`${prefix}.periodicSitesContributions`) }}</dt><dd class="font-mono">{{ periodicSites.billing_requests_per_day }} / {{ periodicSites.active_model_requests_per_day }} / {{ periodicSites.origin_ping_requests_per_day }} / {{ periodicSites.scheduled_requests_per_day }}</dd></div>
              </dl>
              <p class="mt-2">{{ t(`${prefix}.periodicSitesUnknown`, { billing: periodicSites.unresolved_billing_targets, active: periodicSites.unresolved_active_targets, scheduled: periodicSites.unresolved_scheduled_targets }) }}</p>
            </template>
            <p v-else class="mt-2 font-medium">{{ t(`${prefix}.periodicSitesUnavailable`) }}</p>
            <p class="mt-2 text-xs">{{ t(`${prefix}.periodicSitesHint`) }}</p>
          </div>
          <div class="mt-4 border-t border-amber-300 pt-3 dark:border-amber-800" data-testid="probe-budget-periodic-credentials">
            <h5 class="font-semibold">{{ t(`${prefix}.periodicCredentialsTitle`) }}</h5>
            <template v-if="periodicCredentials">
              <p class="mt-2 font-medium" data-testid="periodic-credentials-verdict">{{ t(`${prefix}.${periodicCredentials.over_limit_credential_groups ? 'periodicCredentialsExceeded' : 'periodicCredentialsPartial'}`) }}</p>
              <dl class="mt-3 grid gap-3 sm:grid-cols-2">
                <div data-testid="periodic-credentials-capacity"><dt>{{ t(`${prefix}.periodicCredentialsCapacity`, { groups: periodicCredentials.credential_groups, exceeded: periodicCredentials.over_limit_credential_groups }) }}</dt><dd class="font-mono">≥ {{ periodicCredentials.max_attributions_per_day }} / {{ periodicCredentials.key_day_capacity }}</dd></div>
                <div data-testid="periodic-credentials-contributions"><dt>{{ t(`${prefix}.periodicCredentialsContributions`) }}</dt><dd class="font-mono">{{ periodicCredentials.billing_attributions_per_day }} / {{ periodicCredentials.active_model_attributions_per_day }} / {{ periodicCredentials.origin_ping_attributions_per_day }} / {{ periodicCredentials.scheduled_attributions_per_day }}</dd></div>
              </dl>
              <p class="mt-2">{{ t(`${prefix}.periodicCredentialsUnknown`, { management: periodicCredentials.new_api_authorization_groups, billing: periodicCredentials.unresolved_billing_targets, active: periodicCredentials.unresolved_active_targets, scheduled: periodicCredentials.unresolved_scheduled_targets }) }}</p>
            </template>
            <p v-else class="mt-2 font-medium">{{ t(`${prefix}.periodicCredentialsUnavailable`) }}</p>
            <p class="mt-2 text-xs">{{ t(`${prefix}.periodicCredentialsHint`) }}</p>
          </div>
          <div class="mt-4 border-t border-amber-300 pt-3 dark:border-amber-800" data-testid="probe-budget-candidate-capacity">
            <h5 class="font-semibold">{{ t(`${prefix}.candidateCapacityTitle`) }}</h5>
            <dl v-if="candidateCapacity" class="mt-3 grid gap-3 sm:grid-cols-2">
              <div v-for="kind in (['sites', 'shared_keys'] as const)" :key="kind">
                <dt>{{ t(`${prefix}.${kind === 'sites' ? 'candidateSites' : 'candidateCredentials'}`) }}</dt>
                <dd class="mt-1 font-medium" :data-testid="`candidate-${kind}-verdict`">{{ candidateVerdict(candidateCapacity[kind]) }}</dd>
                <dd class="mt-1">{{ t(`${prefix}.candidateValuesLabel`) }}</dd>
                <dd class="font-mono" :data-testid="`candidate-${kind}-values`">{{ candidateCapacity[kind].minimum_requests_per_day }} / {{ displayUsage(candidateCapacity[kind].assignable_requests_per_day) }} / {{ displayUsage(candidateCapacity[kind].shortfall_requests_per_day) }}</dd>
                <dd class="mt-1 text-xs">{{ t(`${prefix}.candidateCounts`, { evaluated: candidateCapacity[kind].evaluated_targets, unknown: candidateCapacity[kind].unresolved_targets, buckets: candidateCapacity[kind].candidate_buckets }) }}</dd>
              </div>
            </dl>
            <p v-else class="mt-2 font-medium">{{ t(`${prefix}.candidateUnavailable`) }}</p>
            <p class="mt-2 text-xs">{{ t(`${prefix}.candidateHint`) }}</p>
          </div>
          <div class="mt-4 border-t border-amber-300 pt-3 dark:border-amber-800" data-testid="probe-budget-scheduled-capacity">
            <h5 class="font-semibold">{{ t(`${prefix}.capacitySchedules`) }}</h5>
            <p class="mt-2">{{ t(`${prefix}.capacityPlanInventory`, { accounts: displayUsage(coverage.account_plans), groups: displayUsage(coverage.group_plans), unknown: displayUsage(coverage.unresolved_plans) }) }}</p>
            <p class="mt-2 break-words text-xs">{{ t(`${prefix}.capacityScheduleWindow`, { start: displayWindow(coverage.schedule_window_start), end: displayWindow(coverage.schedule_window_end) }) }}</p>
            <dl class="mt-3 grid gap-3 sm:grid-cols-2">
              <div><dt>{{ t(`${prefix}.capacityScheduleRuns`) }}</dt><dd class="font-mono">{{ displayUsage(coverage.scheduled_runs) }}</dd></div>
              <div><dt>{{ t(`${prefix}.capacityScheduleSamples`) }}</dt><dd class="font-mono">{{ displayUsage(coverage.scheduled_samples) }}</dd></div>
              <div><dt>{{ t(`${prefix}.capacityJudgeCalls`) }}</dt><dd class="font-mono">{{ displayUsage(coverage.minimum_judge_requests) }}</dd></div>
              <div><dt>{{ t(`${prefix}.capacityScheduleCalls`) }}</dt><dd class="font-mono">{{ displayUsage(coverage.minimum_scheduled_requests) }}</dd></div>
              <div class="sm:col-span-2" data-testid="probe-budget-candy-capacity"><dt>{{ t(`${prefix}.capacityCandy`) }}</dt><dd>{{ t(`${prefix}.capacityCandyInventory`, { probes: displayUsage(coverage.candy_probes), unknown: displayUsage(coverage.unresolved_candy_probes) }) }}</dd><dd class="font-mono">{{ t(`${prefix}.capacityCandyCalls`, { calls: displayUsage(coverage.minimum_candy_requests) }) }}</dd></div>
              <div class="sm:col-span-2" data-testid="probe-budget-active-capacity">
                <dt>{{ t(`${prefix}.capacityActive`) }}</dt>
                <dd>{{ t(`${prefix}.capacityActiveInventory`, { monitors: displayUsage(coverage.active_monitors), quota: displayUsage(coverage.active_quota_monitors), unknown: displayUsage(coverage.unresolved_active_monitors) }) }}</dd>
                <dd class="font-mono">{{ t(`${prefix}.capacityActiveCalls`, { runs: displayUsage(coverage.active_monitor_runs), calls: displayUsage(coverage.minimum_active_requests) }) }}</dd>
                <dd class="mt-1 text-xs">{{ t(`${prefix}.capacityActiveLimits`) }}</dd>
              </div>
              <div class="font-semibold sm:col-span-2"><dt>{{ t(`${prefix}.capacityTotalCalls`) }}</dt><dd class="font-mono" data-testid="probe-budget-total-calls">{{ displayUsage(coverage.minimum_total_requests_per_day) }} / {{ coverage.regular_day_capacity }}</dd></div>
            </dl>
            <p v-if="coverage.plan_inventory_complete !== true" class="mt-2">{{ t(`${prefix}.capacityPlansUnknown`) }}</p>
            <p v-if="coverage.candy_inventory_complete !== true" class="mt-2">{{ t(`${prefix}.capacityCandyUnknown`) }}</p>
            <p v-if="coverage.active_inventory_complete !== true" class="mt-2">{{ t(`${prefix}.capacityActiveUnknown`) }}</p>
          </div>
          <p v-if="!coverage.enforced" class="mt-2 font-medium">{{ t(`${prefix}.capacityObserve`) }}</p>
          <p v-if="!coverage.inventory_complete" class="mt-2">{{ t(`${prefix}.capacityTruncated`) }}</p>
          <p class="mt-2 text-xs">{{ t(`${prefix}.observedAt`, { value: coverage.observed_at }) }}</p>
        </template>
        <p v-else class="mt-2" data-testid="probe-budget-capacity-stale">{{ t(`${prefix}.capacityStale`) }}</p>
        <template v-if="coverage && (coverageMatches || refreshedDraftKey === formKey)">
          <div class="mt-4 border-t border-amber-300 pt-3 dark:border-amber-800" data-testid="probe-budget-unestimated-demand">
            <h5 class="font-semibold">{{ t(`${prefix}.capacityUnestimatedTitle`) }}</h5>
            <p class="mt-2 text-xs">{{ t(`${prefix}.capacityUnestimatedHint`) }}</p>
            <dl class="mt-3 space-y-3">
              <div v-for="source in unestimatedSources" :key="source" :data-source="source">
                <dt class="flex flex-wrap items-center justify-between gap-2">
                  <span class="font-medium">{{ t(`${prefix}.capacitySourceNames.${source}`) }}</span>
                  <span class="rounded-md bg-amber-100 px-2 py-0.5 text-xs font-medium dark:bg-amber-900/50">{{ t(`${prefix}.${source === 'unknown' ? 'unknownUsage' : 'capacityUnestimatedStatus'}`) }}</span>
                </dt>
                <dd class="mt-1 text-xs">{{ t(`${prefix}.capacitySourceHints.${source}`) }}</dd>
              </div>
            </dl>
            <div class="mt-4 rounded-lg border border-amber-300 p-3 dark:border-amber-800" data-testid="probe-budget-cn-runtime">
              <h5 class="font-semibold">{{ t(`${prefix}.cnRuntimeTitle`) }}</h5>
              <p class="mt-2 text-xs">{{ t(`${prefix}.cnRuntimeHint`) }}</p>
              <dl class="mt-3 grid gap-3 sm:grid-cols-2">
                <div><dt>{{ t(`${prefix}.cnRuntimeState`) }}</dt><dd class="font-medium" data-testid="cn-runtime-state">{{ t(`${prefix}.cnRuntimeStates.${cnRuntimeState}`) }}</dd></div>
                <div><dt>{{ t(`${prefix}.cnRuntimeInterval`) }}</dt><dd class="font-mono">{{ cnRuntimeInterval }} {{ t(`${prefix}.cnRuntimeSeconds`) }}</dd></div>
                <div class="min-w-0"><dt>{{ t(`${prefix}.cnRuntimeInstance`) }}</dt><dd class="break-all font-mono text-xs">{{ cnRuntime?.instance_id || t(`${prefix}.unknownUsage`) }}</dd></div>
                <div><dt>{{ t(`${prefix}.cnRuntimeObservedAt`) }}</dt><dd class="break-words text-xs">{{ displayWindow(cnRuntime?.observed_at) }}</dd></div>
              </dl>
              <template v-if="cnInventory">
                <p class="mt-3 font-medium" data-testid="cn-runtime-inventory">{{ t(`${prefix}.${cnInventory.complete ? 'cnRuntimeComplete' : 'cnRuntimePartial'}`, { targets: cnInventory.targets, balance: cnInventory.balance_targets, quota: cnInventory.quota_targets }) }}</p>
                <p class="mt-1 text-xs">{{ t(`${prefix}.cnRuntimeScanAt`, { value: cnInventory.observed_at }) }}</p>
                <p v-if="cnPriority" class="mt-2 font-medium" data-testid="cn-runtime-priority">{{ t(`${prefix}.cnRuntimePriority`, cnPriority) }}</p>
                <p v-else class="mt-2 text-xs" data-testid="cn-runtime-priority-unknown">{{ t(`${prefix}.cnRuntimePriorityUnknown`) }}</p>
                <p class="mt-1 text-xs">{{ t(`${prefix}.cnRuntimePriorityHint`) }}</p>
              </template>
              <p v-else class="mt-3 text-xs">{{ t(`${prefix}.cnRuntimeUnobserved`) }}</p>
            </div>
            <div v-for="usage in usageRuntimes" :key="usage.kind" class="mt-4 rounded-lg border border-amber-300 p-3 dark:border-amber-800" :data-testid="`probe-budget-${usage.kind}-runtime`">
              <h5 class="font-semibold">{{ t(`${prefix}.${usage.kind}RuntimeTitle`) }}</h5>
              <p class="mt-2 text-xs">{{ t(`${prefix}.${usage.kind}RuntimeHint`) }}</p>
              <dl class="mt-3 grid gap-3 sm:grid-cols-2">
                <div><dt>{{ t(`${prefix}.cnRuntimeState`) }}</dt><dd class="font-medium" :data-testid="`${usage.kind}-runtime-state`">{{ t(`${prefix}.cnRuntimeStates.${usage.state}`) }}</dd></div>
                <div><dt>{{ t(`${prefix}.usagePeriodicState`) }}</dt><dd class="font-medium" :data-testid="`${usage.kind}-periodic-state`">{{ t(`${prefix}.ollamaPeriodicStates.${usage.periodicState}`) }}</dd></div>
                <div class="min-w-0"><dt>{{ t(`${prefix}.cnRuntimeInstance`) }}</dt><dd class="break-all font-mono text-xs">{{ usage.runtime?.instance_id || t(`${prefix}.unknownUsage`) }}</dd></div>
                <div><dt>{{ t(`${prefix}.cnRuntimeObservedAt`) }}</dt><dd class="break-words text-xs">{{ displayWindow(usage.runtime?.observed_at) }}</dd></div>
              </dl>
              <template v-if="usage.kind === 'ollama'">
                <p v-if="usage.queue" class="mt-3 font-medium" data-testid="ollama-runtime-queue">{{ t(`${prefix}.ollamaQueue`, usage.queue) }}</p>
                <p v-else class="mt-3 text-xs">{{ t(`${prefix}.ollamaQueueUnknown`) }}</p>
              </template>
              <template v-else>
                <p v-if="usage.refreshes !== null" class="mt-3 font-medium" data-testid="opencode-runtime-active">{{ t(`${prefix}.usageActiveRefreshes`, { count: usage.refreshes }) }}</p>
                <p v-else class="mt-3 text-xs">{{ t(`${prefix}.usageActiveUnknown`) }}</p>
              </template>
              <p class="mt-3 font-medium" :data-testid="`${usage.kind}-scan-state`">{{ t(`${prefix}.ollamaScanStates.${usage.scanState}`) }}</p>
              <template v-if="usage.scan">
                <p class="mt-1" :data-testid="`${usage.kind}-runtime-scan`">{{ t(`${prefix}.ollamaScan`, { candidates: usage.scan.candidates, groups: usage.scan.due_groups, limit: usage.runtime?.scan_limit }) }}</p>
                <p v-if="usage.scan.limit_reached" class="mt-1 font-medium">{{ t(`${prefix}.ollamaScanLimited`) }}</p>
              </template>
              <p v-if="usage.lastScan" class="mt-1 text-xs">{{ t(`${prefix}.ollamaScanAt`, { value: usage.lastScan.observed_at }) }}</p>
              <p v-if="usage.cadence" class="mt-1 text-xs">{{ t(`${prefix}.ollamaCadence`, usage.cadence) }}</p>
            </div>
            <div class="mt-4 rounded-lg border border-amber-300 p-3 dark:border-amber-800" data-testid="probe-budget-responses-runtime">
              <h5 class="font-semibold">{{ t(`${prefix}.responsesRuntimeTitle`) }}</h5>
              <p class="mt-2 text-xs">{{ t(`${prefix}.responsesRuntimeHint`) }}</p>
              <dl class="mt-3 grid gap-3 sm:grid-cols-2">
                <div><dt>{{ t(`${prefix}.cnRuntimeState`) }}</dt><dd class="font-medium" data-testid="responses-runtime-state">{{ t(`${prefix}.responsesRuntimeStates.${responsesRuntimeState}`) }}</dd></div>
                <div class="min-w-0"><dt>{{ t(`${prefix}.cnRuntimeInstance`) }}</dt><dd class="break-all font-mono text-xs">{{ responsesRuntime?.instance_id || t(`${prefix}.unknownUsage`) }}</dd></div>
                <div><dt>{{ t(`${prefix}.cnRuntimeObservedAt`) }}</dt><dd class="break-words text-xs">{{ displayWindow(responsesRuntime?.observed_at) }}</dd></div>
              </dl>
              <p v-if="responsesCounts" class="mt-3 font-medium" data-testid="responses-runtime-counts">{{ t(`${prefix}.responsesRuntimeCounts`, responsesCounts) }}</p>
              <p v-else class="mt-3 text-xs">{{ t(`${prefix}.responsesRuntimeUnknownCounts`) }}</p>
              <p v-if="responsesCounts?.started === 0" class="mt-1 text-xs">{{ t(`${prefix}.responsesRuntimeUnobserved`) }}</p>
              <p class="mt-2 text-xs" data-testid="responses-runtime-timeouts">{{ responsesTimeouts ? t(`${prefix}.responsesRuntimeTimeouts`, responsesTimeouts) : t(`${prefix}.unknownUsage`) }}</p>
              <p class="mt-1 break-words text-xs" data-testid="responses-runtime-times">{{ t(`${prefix}.responsesRuntimeTimes`, { started: displayWindow(responsesLastStarted), finished: displayWindow(responsesLastFinished) }) }}</p>
            </div>
          </div>
          <MonitoringProbeQueueRuntime :queues="coverage.group_probe_queues" />
        </template>
        <p class="mt-3">{{ t(`${prefix}.capacityLimits`) }}</p>
      </div>
      <div class="flex flex-wrap justify-end gap-3 border-t border-gray-100 pt-4 dark:border-dark-700">
        <button type="button" class="btn btn-secondary btn-sm" data-testid="probe-budget-preview" :disabled="!canSubmit" @click="preview">{{ previewing ? t('common.loading') : t(`${prefix}.capacityPreview`) }}</button>
        <button type="button" class="btn btn-primary btn-sm" data-testid="probe-budget-save" :disabled="!canSubmit" @click="save">{{ saving ? t('common.saving') : t('common.save') }}</button>
      </div>
    </fieldset>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api'
import { isObservationTime } from '@/utils/observationMetrics'
import Toggle from '@/components/common/Toggle.vue'
import MonitoringProbeQueueRuntime from './MonitoringProbeQueueRuntime.vue'
import type { MonitoringProbeBudgetSummary, MonitoringProbeCoverage, MonitoringProbeCandidateDimension, UsageMonitoringRuntime, OllamaMonitoringRuntime } from '@/types/monitoringProbeBudget'

const { t } = useI18n()
const prefix = 'admin.settings.upstreamBillingProbe.budget'
const form = reactive({ enabled: false, revision: 0, requests_per_minute: 600, requests_per_day: 100000,
  tokens_per_minute: 0, tokens_per_day: 0, site_tokens_per_minute: 0, key_tokens_per_minute: 0,
  site_requests_per_minute: 600, key_requests_per_minute: 200, concurrency: 16,
  site_concurrency: 4, key_concurrency: 2, recovery_reserve_percent: 20 })
const fields = [
  { key: 'requests_per_minute', min: 1, max: 1000000 },
  { key: 'requests_per_day', min: 1, max: 1000000000 },
  { key: 'site_requests_per_minute', min: 1, max: 1000000 },
  { key: 'key_requests_per_minute', min: 1, max: 1000000 },
  { key: 'tokens_per_minute', min: 0, max: 1000000000000 },
  { key: 'tokens_per_day', min: 0, max: 1000000000000 },
  { key: 'site_tokens_per_minute', min: 0, max: 1000000000000 },
  { key: 'key_tokens_per_minute', min: 0, max: 1000000000000 },
  { key: 'concurrency', min: 1, max: 1024 },
  { key: 'site_concurrency', min: 1, max: 1024 },
  { key: 'key_concurrency', min: 1, max: 1024 },
  { key: 'recovery_reserve_percent', min: 0, max: 80 },
] as const
const summary = ref<MonitoringProbeBudgetSummary | null>(null)
const loading = ref(false)
const refreshAfterConflict = ref(false)
const saving = ref(false)
// Keep the last confirmed settings separate from counters: failed reads and
// conflicts withdraw observations but do not discard the user's dirty fields.
const confirmed = ref<MonitoringProbeBudgetSummary['settings'] | null>(null)
const previewing = ref(false)
const coverage = ref<MonitoringProbeCoverage | null>(null)
const coverageKey = ref('')
// Runtime observations are fresh on a read even if the draft still differs
// from the saved policy. Only a matching policy can supply a capacity verdict.
const formKey = computed(() => JSON.stringify(form))
const refreshedDraftKey = ref('')
const coverageMatches = computed(() => coverageKey.value === formKey.value)
const billingScopes = computed(() => {
  const s = coverage.value?.billing_scopes
  if (!s || s.version !== 1) return null
  const counts = [s.sites, s.credential_groups, s.new_api_authorization_groups,
    s.max_site_requests_per_sweep, s.max_credential_requests_per_sweep, s.site_sweep_capacity,
    s.credential_sweep_capacity, s.over_limit_sites, s.over_limit_credential_groups,
    s.unresolved_sites, s.unresolved_credentials, s.unresolved_new_api_authorizations]
  if (!counts.every(n => Number.isSafeInteger(n) && n >= 0) || s.over_limit_sites > s.sites ||
    s.over_limit_credential_groups > s.credential_groups || s.new_api_authorization_groups > s.credential_groups) return null
  return s
})
const candidateCapacity = computed(() => {
  const value = coverage.value?.candidate_capacity
  if (!value || value.version !== 1 || value.scope !== 'scheduled_choices_v1' ||
    !validCandidateDimension(value.sites) || !validCandidateDimension(value.shared_keys)) return null
  return value
})
function validCandidateDimension(value: MonitoringProbeCandidateDimension | null | undefined): boolean {
  if (!value || typeof value.bounded !== 'boolean') return false
  const counts = [value.evaluated_targets, value.unresolved_targets, value.cohorts, value.candidate_buckets, value.minimum_requests_per_day]
  if (!counts.every(n => Number.isSafeInteger(n) && n >= 0) || value.cohorts > value.evaluated_targets ||
    (value.cohorts === 0) !== (value.evaluated_targets === 0) ||
    (value.cohorts === 0) !== (value.candidate_buckets === 0) ||
    (value.cohorts === 0) !== (value.minimum_requests_per_day === 0)) return false
  const assigned = value.assignable_requests_per_day
  const shortfall = value.shortfall_requests_per_day
  if (assigned === null || shortfall === null) return assigned === null && shortfall === null && value.bounded
  return Number.isSafeInteger(assigned) && assigned >= 0 && Number.isSafeInteger(shortfall) && shortfall >= 0 &&
    assigned <= value.minimum_requests_per_day && shortfall === value.minimum_requests_per_day - assigned
}
function candidateVerdict(value: MonitoringProbeCandidateDimension): string {
  const suffix = (value.shortfall_requests_per_day ?? 0) > 0 ? 'candidateExceeded'
    : value.bounded ? 'candidateBounded' : value.unresolved_targets > 0 ? 'candidatePartial' : 'candidateNoShortfall'
  return t(`${prefix}.${suffix}`)
}
const periodicSites = computed(() => {
  const s = coverage.value?.periodic_sites
  if (!s || s.version !== 2 || s.scope !== 'billing_v1_and_scheduled') return null
  const counts = [s.sites, s.billing_requests_per_day, s.active_model_requests_per_day,
    s.origin_ping_requests_per_day, s.max_requests_per_day, s.site_day_capacity,
    s.over_limit_sites, s.unresolved_billing_targets, s.unresolved_active_targets,
    s.scheduled_requests_per_day, s.unresolved_scheduled_targets]
  if (!counts.every(n => Number.isSafeInteger(n) && n >= 0) || s.over_limit_sites > s.sites ||
    (s.sites === 0) !== (s.max_requests_per_day === 0) ||
    (s.over_limit_sites > 0) !== (s.max_requests_per_day > s.site_day_capacity)) return null
  return s
})
const periodicCredentials = computed(() => {
  const s = coverage.value?.periodic_credentials
  if (!s || s.version !== 2 || s.scope !== 'billing_v1_and_scheduled') return null
  const counts = [s.credential_groups, s.new_api_authorization_groups, s.billing_attributions_per_day,
    s.active_model_attributions_per_day, s.origin_ping_attributions_per_day, s.max_attributions_per_day,
    s.key_day_capacity, s.over_limit_credential_groups, s.unresolved_billing_targets, s.unresolved_active_targets,
    s.scheduled_attributions_per_day, s.unresolved_scheduled_targets]
  if (!counts.every(n => Number.isSafeInteger(n) && n >= 0) || s.over_limit_credential_groups > s.credential_groups ||
    s.new_api_authorization_groups > s.credential_groups ||
    (s.credential_groups === 0) !== (s.max_attributions_per_day === 0) ||
    (s.over_limit_credential_groups > 0) !== (s.max_attributions_per_day > s.key_day_capacity)) return null
  return s
})
const knownScopesInactive = computed(() => {
  const c = coverage.value
  return c && c.inventory_complete === true && c.plan_inventory_complete === true &&
    !c.billing_enabled && c.account_plans === 0 && c.group_plans === 0 &&
    c.candy_probes === 0 && c.candy_inventory_complete === true &&
    c.active_monitors === 0 && c.active_inventory_complete === true
})
const unestimatedSources = computed(() => {
  const sources = coverage.value?.unestimated_demand_sources
  if (!Array.isArray(sources) || sources.length === 0) return ['unknown']
  const known = new Set(['account_quota_cycle', 'ollama_usage', 'opencode_usage', 'responses_capability', 'event_diagnostics', 'v3_idle_probes'])
  return [...new Set(sources.map(source => typeof source === 'string' && known.has(source) ? source : 'unknown'))]
})
const cnRuntime = computed(() => {
  const runtime = coverage.value?.cn_quota_cycle
  return runtime?.version === 1 && runtime.scope === 'responding_process' ? runtime : null
})
const cnRuntimeState = computed(() => {
  const state = cnRuntime.value?.state
  return state && ['running', 'stopping', 'stopped', 'disabled', 'role_disabled', 'not_started', 'unavailable', 'coordination_unavailable'].includes(state) ? state : 'unknown'
})
const cnRuntimeInterval = computed(() => {
  const value = cnRuntime.value?.interval_seconds
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : t(`${prefix}.unknownUsage`)
})
const cnInventory = computed(() => {
  const scan = cnRuntime.value?.last_scan
  return scan && typeof scan.complete === 'boolean' && isObservationTime(scan.observed_at) &&
    [scan.targets, scan.balance_targets, scan.quota_targets].every(value => Number.isSafeInteger(value) && value >= 0) &&
    scan.targets === scan.balance_targets + scan.quota_targets ? scan : null
})
const cnPriority = computed(() => {
  const scan = cnInventory.value
  return scan?.priority_version === 1 &&
    [scan.review_targets, scan.routine_targets].every(value => typeof value === 'number' && Number.isSafeInteger(value) && value >= 0) &&
    scan.review_targets! + scan.routine_targets! === scan.targets
    ? { review: scan.review_targets!, routine: scan.routine_targets! } : null
})
// Both activity-driven runners expose the same bounded observation. Neither
// this presentation nor a successful scan forecasts future physical calls.
function usageRuntimeView(kind: 'ollama' | 'opencode', raw: UsageMonitoringRuntime | OllamaMonitoringRuntime | null | undefined) {
  const runtime = raw?.version === 1 && raw.scope === 'responding_process' && isObservationTime(raw.observed_at) ? raw : null
  const state = runtime?.state && ['running', 'stopping', 'stopped', 'not_started', 'unavailable'].includes(runtime.state) ? runtime.state : 'unknown'
  const periodicState = runtime?.periodic_state && ['enabled', 'disabled', 'role_disabled', 'not_started', 'stopping', 'stopped'].includes(runtime.periodic_state) ? runtime.periodic_state : 'unknown'
  const refreshes = runtime && Number.isSafeInteger(runtime.active_refreshes) && runtime.active_refreshes >= 0 && runtime.active_refreshes <= 4 ? runtime.active_refreshes : null
  const queue = runtime && 'pending_rate_limit_probes' in runtime && 'active_rate_limit_probes' in runtime &&
    [runtime.pending_rate_limit_probes, runtime.active_rate_limit_probes].every(value => Number.isSafeInteger(value) && typeof value === 'number' && value >= 0) &&
    typeof runtime.active_rate_limit_probes === 'number' && runtime.active_rate_limit_probes <= 1 && refreshes !== null
    ? { pending: runtime.pending_rate_limit_probes as number, active: runtime.active_rate_limit_probes, refreshes } : null
  const lastScan = runtime?.last_scan && isObservationTime(runtime.last_scan.observed_at) ? runtime.last_scan : null
  const scanState = lastScan?.state && ['observed', 'disabled', 'not_leader', 'coordination_unavailable', 'settings_unavailable', 'inventory_unavailable'].includes(lastScan.state) ? lastScan.state : 'unknown'
  const limit = runtime?.scan_limit
  const scan = lastScan && scanState === 'observed' && typeof lastScan.limit_reached === 'boolean' &&
    [lastScan.candidates, lastScan.due_groups, limit].every(value => Number.isSafeInteger(value) && typeof value === 'number' && value >= 0) &&
    limit! > 0 && lastScan.candidates! <= limit! && lastScan.due_groups! <= lastScan.candidates! ? lastScan : null
  const cadence = lastScan && [lastScan.interval_minutes, lastScan.debounce_minutes].every(value => Number.isSafeInteger(value) && typeof value === 'number' && value > 0) &&
    lastScan.debounce_minutes! < lastScan.interval_minutes! ? { interval: lastScan.interval_minutes, debounce: lastScan.debounce_minutes } : null
  return { kind, runtime, state, periodicState, refreshes, queue, lastScan, scanState, scan, cadence }
}
const usageRuntimes = computed(() => [usageRuntimeView('ollama', coverage.value?.ollama_usage), usageRuntimeView('opencode', coverage.value?.opencode_usage)])
const responsesRuntime = computed(() => {
  const runtime = coverage.value?.responses_capability
  return runtime?.version === 1 && runtime.scope === 'responding_process' && isObservationTime(runtime.observed_at) ? runtime : null
})
const responsesCounts = computed(() => {
  const r = responsesRuntime.value
  return r && typeof r.instance_id === 'string' && r.instance_id.trim() !== '' &&
    [r.started_events, r.finished_events, r.active_events].every(value => Number.isSafeInteger(value) && value >= 0) &&
    r.started_events === r.finished_events + r.active_events
    ? { started: r.started_events, finished: r.finished_events, active: r.active_events } : null
})
const responsesRuntimeState = computed(() => {
  const state = responsesRuntime.value?.state, counts = responsesCounts.value
  if (state === 'unavailable') return state
  if (counts && (state === 'idle' && counts.active === 0 || state === 'active' && counts.active > 0)) return state
  return 'unknown'
})
const responsesTimeouts = computed(() => {
  const r = responsesRuntime.value
  return r && [r.lifecycle_timeout_seconds, r.http_timeout_seconds].every(value => Number.isSafeInteger(value) && value > 0) &&
    r.http_timeout_seconds <= r.lifecycle_timeout_seconds
    ? { lifecycle: r.lifecycle_timeout_seconds, http: r.http_timeout_seconds } : null
})
const responsesLastStarted = computed(() => responsesCounts.value && responsesCounts.value.started > 0 ? responsesRuntime.value?.last_started_at ?? undefined : undefined)
const responsesLastFinished = computed(() => responsesCounts.value && responsesCounts.value.finished > 0 ? responsesRuntime.value?.last_finished_at ?? undefined : undefined)
const error = ref('')
const notice = ref('')
const counterRows = computed(() => {
  const current = summary.value
  if (!current) return []
  const { settings } = current
  return [
    { id: 'usage', items: [
      { label: 'minuteUsage', used: current.minute_used, limit: settings.requests_per_minute },
      { label: 'dayUsage', used: current.day_used, limit: settings.requests_per_day },
      { label: 'activeUsage', used: current.active_requests, limit: settings.concurrency },
    ] },
    { id: 'tokens', items: [
      { label: 'minuteTokens', used: current.minute_tokens, limit: settings.tokens_per_minute },
      { label: 'dayTokens', used: current.day_tokens, limit: settings.tokens_per_day },
    ] },
  ]
})
function hasLimit({ used, limit }: { used: number; limit: number }) {
  return measured(used) && measured(limit) && limit > 0
}
function measured(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
}
const limitsReached = computed(() => {
  if (summary.value?.settings.enabled !== true) return ''
  return counterRows.value.flatMap(row => row.items)
    .filter(counter => hasLimit(counter) && counter.used >= counter.limit)
    .map(({ label }) => t(`${prefix}.${label}`)).join(' · ')
})
function displayUsage(value: number | null | undefined) {
  return measured(value) ? value : t(`${prefix}.unknownUsage`)
}

function capacityReason(reason: string) {
  const known = ['runner_capacity', 'minute_capacity', 'periodic_minute_capacity', 'day_capacity', 'site_capacity', 'key_capacity', 'billing_scope_unresolved', 'periodic_site_capacity', 'periodic_site_unresolved', 'periodic_key_capacity', 'periodic_key_unresolved', 'candidate_site_capacity', 'candidate_key_capacity', 'candidate_scope_unresolved', 'candidate_capacity_bounded', 'runner_no_headroom', 'invalid_interval', 'scheduled_unresolved', 'scheduled_inventory_truncated', 'candy_unresolved', 'candy_inventory_truncated', 'active_unresolved', 'active_inventory_truncated', 'active_quota_unestimated']
  return t(`${prefix}.capacityReason.${known.includes(reason) ? reason : 'unknown'}`)
}

function displayWindow(value: string | undefined) {
  return value && isObservationTime(value) ? value : t(`${prefix}.unknownUsage`)
}

function validBudget(value: MonitoringProbeBudgetSummary['settings']) {
  return typeof value?.enabled === 'boolean' && Number.isSafeInteger(value.revision) && value.revision >= 0 &&
    fields.every(({ key, min, max }) => Number.isInteger(value[key]) && value[key] >= min && value[key] <= max)
}

function validateForm() {
  if (!validBudget(form)) {
    error.value = t(`${prefix}.invalid`)
    return false
  }
  return true
}

function validCoverage(value: MonitoringProbeCoverage | null | undefined, revision: number): value is MonitoringProbeCoverage {
  return value?.budget_revision === revision && isObservationTime(value.observed_at) &&
    typeof value.can_save === 'boolean' && Array.isArray(value.blocking_reasons) && Array.isArray(value.warnings)
}

async function compileCoverage() {
  const draft = { ...form }
  const result = await adminAPI.accounts.previewMonitoringProbeCoverage(draft)
  if (!validCoverage(result, draft.revision)) throw new Error('Invalid monitoring budget preview')
  coverage.value = result
  coverageKey.value = JSON.stringify(draft)
  refreshedDraftKey.value = ''
  return result
}

const canSubmit = computed(() => confirmed.value && !refreshAfterConflict.value &&
  !loading.value && !saving.value && !previewing.value)

async function preview() {
  if (!canSubmit.value || !validateForm()) return
  previewing.value = true
  error.value = notice.value = ''
  try { await compileCoverage() }
  catch (cause: unknown) {
    const conflict = (cause as { status?: number })?.status === 409
    if (conflict) clearObservation(true)
    else coverage.value = null
    error.value = t(`${prefix}.${conflict ? 'conflict' : 'capacityPreviewFailed'}`)
  } finally { previewing.value = false }
}

function clearObservation(conflict = false) {
  if (conflict) refreshAfterConflict.value = true
  summary.value = null
  coverage.value = null
}

async function readObservation(savedRevision?: number) {
  clearObservation()
  const next = await adminAPI.accounts.getMonitoringProbeBudget()
  const previous = confirmed.value
  if (!validBudget(next?.settings) || !isObservationTime(next.observed_at) ||
      next.settings.revision < form.revision || (savedRevision !== undefined && next.settings.revision !== savedRevision) ||
      (refreshAfterConflict.value && previous && next.settings.revision <= previous.revision)) return false
  const edits: Partial<typeof form> = {}
  const conflicts: string[] = []
  if (previous && savedRevision === undefined) {
    if (form.enabled !== previous.enabled && next.settings.enabled === previous.enabled) edits.enabled = form.enabled
    for (const { key } of fields) {
      if (form[key] === previous[key]) continue
      if (next.settings[key] === previous[key]) edits[key] = form[key]
      else if (form[key] !== next.settings[key]) conflicts.push(`${t(`${prefix}.${key}`)}: ${next.settings[key]}`)
    }
  }
  refreshAfterConflict.value = false
  confirmed.value = next.settings
  Object.assign(form, next.settings)
  summary.value = next
  coverage.value = validCoverage(next.coverage, next.settings.revision) ? next.coverage : null
  coverageKey.value = formKey.value
  Object.assign(form, edits)
  refreshedDraftKey.value = formKey.value
  if (conflicts.length) error.value = t(`${prefix}.draftConflict`, { values: conflicts.join(' · ') })
  else if (Object.keys(edits).length) notice.value = t(`${prefix}.draftKept`)
  return true
}

async function load() {
  if (loading.value || saving.value || previewing.value) return
  loading.value = true
  error.value = notice.value = ''
  try {
    if (!await readObservation()) error.value = t(`${prefix}.loadFailed`)
  } catch {
    error.value = t(`${prefix}.loadFailed`)
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!canSubmit.value) return
  notice.value = ''
  if (!validateForm()) return
  saving.value = true
  error.value = ''
  let previewCompleted = false
  try {
    const capacity = await compileCoverage()
    previewCompleted = true
    if (!capacity.can_save) {
      error.value = t(`${prefix}.capacityBlocked`)
      return
    }
    const saved = await adminAPI.accounts.updateMonitoringProbeBudget({ ...form })
    if (!validBudget(saved) || saved.revision !== form.revision + 1) {
      clearObservation()
      error.value = t(`${prefix}.saveFailed`)
      return
    }
    refreshAfterConflict.value = false
    confirmed.value = saved
    Object.assign(form, saved)
    notice.value = t(`${prefix}.saved`)
    // A failed read must not turn a completed policy write into a failed save.
    try {
      if (!await readObservation(form.revision)) error.value = t(`${prefix}.summaryFailed`)
    } catch { error.value = t(`${prefix}.summaryFailed`) }
  } catch (cause: unknown) {
    const failure = cause as { status?: number; reason?: string }
    const changedCapacity = failure?.reason === 'MONITORING_PROBE_COVERAGE_IMPOSSIBLE'
    if (failure?.status === 409) clearObservation(true)
    else if (changedCapacity || !previewCompleted) coverage.value = null
    error.value = t(`${prefix}.${failure?.status === 409 ? 'conflict' : changedCapacity ? 'capacityBlocked' : !previewCompleted ? 'capacityPreviewFailed' : 'saveFailed'}`)
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
