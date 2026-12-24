<template>
  <component
    :is="embedded ? 'div' : BaseDialog"
    :show="show"
    :title="t('admin.scheduledTests.title')"
    width="wide"
    @close="emit('close')"
  >
    <div class="space-y-4">
      <p v-if="pelicanConfig && !targeted" class="text-xs text-gray-500">{{ t('admin.accounts.pelicanTest.scheduleHint') }}</p>
      <!-- Add Plan Button -->
      <div v-if="!targeted" class="flex items-center justify-between">
        <p class="text-sm text-gray-500 dark:text-gray-400">
          {{ t('admin.scheduledTests.title') }}
        </p>
        <button
          @click="showAddForm = !showAddForm"
          :disabled="disabled"
          class="btn btn-primary flex items-center gap-1.5 text-sm"
        >
          <Icon name="plus" size="sm" :stroke-width="2" />
          {{ t('admin.scheduledTests.addPlan') }}
        </button>
      </div>

      <!-- Add Plan Form -->
      <div
        v-if="showAddForm"
        data-testid="scheduled-plan-create"
        class="rounded-xl border border-primary-200 bg-primary-50/50 p-2 sm:p-4 dark:border-primary-800 dark:bg-primary-900/20"
      >
        <div v-if="targeted" class="mb-3 space-y-1 text-sm [overflow-wrap:anywhere]">
          <strong>{{ t('upstreamOps.sources.monitoring.planTarget', { account: accountId, model: defaultModel, kind: t('upstreamOps.sources.monitoring.performanceKinds.' + pelicanConfig?.question_kind) }) }}</strong>
          <p class="text-xs text-amber-800 dark:text-amber-300">{{ t('upstreamOps.sources.monitoring.planCost', { effort: newConfig.reasoning_effort }) }}</p>
        </div>
        <div v-else class="mb-3 text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t('admin.scheduledTests.addPlan') }}
        </div>
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div v-if="!targeted">
            <label :for="newFieldIds.model" class="mb-1 block text-xs font-medium text-gray-600 dark:text-gray-400">
              {{ t('admin.scheduledTests.model') }}
            </label>
            <Input v-if="pelicanConfig" :id="newFieldIds.model" v-model="newPlan.model_id" />
            <Select v-else
              :id="newFieldIds.model"
              v-model="newPlan.model_id"
              :options="modelOptions"
              :placeholder="t('admin.scheduledTests.model')"
              :searchable="modelOptions.length > 5"
            />
          </div>
          <label v-if="targeted" class="min-w-0 text-sm">{{ t('upstreamOps.sources.monitoring.planFrequency') }}
            <select v-model="newPlan.cron_expression" class="input mt-1 w-full" :disabled="creating || disabled" data-testid="target-plan-frequency">
              <option v-for="preset in PELICAN_SCHEDULES" :key="preset.key" :value="preset.cron">{{ t('pelicanTests.schedules.' + preset.key) }}</option>
            </select>
          </label>
          <div v-else>
            <label :for="newFieldIds.cron" class="mb-1 flex items-center gap-1 text-xs font-medium text-gray-600 dark:text-gray-400">
              {{ t('admin.scheduledTests.cronExpression') }}
              <HelpTooltip>
                <template #trigger>
                  <span class="inline-flex h-4 w-4 cursor-help items-center justify-center rounded-full border border-gray-400/70 text-[10px] font-semibold text-gray-400 transition-colors hover:border-primary-500 hover:text-primary-600 dark:border-gray-500 dark:text-gray-500 dark:hover:border-primary-400 dark:hover:text-primary-400">
                    ?
                  </span>
                </template>
                <div class="space-y-1.5">
                  <p class="font-medium">{{ t('admin.scheduledTests.cronTooltipTitle') }}</p>
                  <p>{{ t('admin.scheduledTests.cronTooltipMeaning') }}</p>
                  <p>{{ t('admin.scheduledTests.cronTooltipExampleEvery30Min') }}</p>
                  <p>{{ t('admin.scheduledTests.cronTooltipExampleHourly') }}</p>
                  <p>{{ t('admin.scheduledTests.cronTooltipExampleDaily') }}</p>
                  <p>{{ t('admin.scheduledTests.cronTooltipExampleWeekly') }}</p>
                  <p>{{ t('admin.scheduledTests.cronTooltipRange') }}</p>
                </div>
              </HelpTooltip>
            </label>
            <Input
              :id="newFieldIds.cron"
              v-model="newPlan.cron_expression"
              :placeholder="'*/30 * * * *'"
              :hint="t('admin.scheduledTests.cronHelp')"
            />
          </div>
          <div v-if="!targeted">
            <label :for="newFieldIds.retention" class="mb-1 flex items-center gap-1 text-xs font-medium text-gray-600 dark:text-gray-400">
              {{ t('admin.scheduledTests.maxResults') }}
              <HelpTooltip>
                <template #trigger>
                  <span class="inline-flex h-4 w-4 cursor-help items-center justify-center rounded-full border border-gray-400/70 text-[10px] font-semibold text-gray-400 transition-colors hover:border-primary-500 hover:text-primary-600 dark:border-gray-500 dark:text-gray-500 dark:hover:border-primary-400 dark:hover:text-primary-400">
                    ?
                  </span>
                </template>
                <div class="space-y-1.5">
                  <p class="font-medium">{{ t('admin.scheduledTests.maxResultsTooltipTitle') }}</p>
                  <p>{{ t('admin.scheduledTests.maxResultsTooltipMeaning') }}</p>
                  <p>{{ t('admin.scheduledTests.maxResultsTooltipBody') }}</p>
                  <p>{{ t('admin.scheduledTests.maxResultsTooltipExample') }}</p>
                  <p>{{ t('admin.scheduledTests.maxResultsTooltipRange') }}</p>
                </div>
              </HelpTooltip>
            </label>
            <Input
              :id="newFieldIds.retention"
              v-model="newPlan.max_results"
              type="number"
              placeholder="100"
            />
          </div>
          <div class="flex items-end">
            <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
              <Toggle v-model="newPlan.enabled" :disabled="creating || disabled" />
              {{ t('admin.scheduledTests.enabled') }}
            </label>
          </div>
          <div v-if="!targeted && newPelican.question_kind !== UPSTREAM_CACHE_QUESTION && newPelican.question_kind !== MODELTRACE_QUESTION" class="flex items-end">
            <div>
              <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
                <Toggle v-model="newPlan.auto_recover" :disabled="!!newPelican.availability || newPelican.question_kind === TOOL_CALL_QUESTION" />
                {{ t('admin.scheduledTests.autoRecover') }}
              </label>
              <p class="mt-0.5 text-xs text-gray-400 dark:text-gray-500">
                {{ t('admin.scheduledTests.autoRecoverHelp') }}
              </p>
            </div>
          </div>
        </div>
        <PelicanTestFields v-if="pelicanConfig && !targeted" v-model="newPelican" :model-id="newModel" :account-platform="accountPlatform" :allow-cache-probe="cacheSupported" :allow-model-trace="modelTraceSupported" class="mt-3" />
        <MonitoringProbePlanBudget :draft="{ plan_id: 0, account_id: accountId || 0, ...newPlan, model_id: newModel, auto_recover: newAutoRecover, max_results: Number(newPlan.max_results) || 100, ...(pelicanConfig ? { pelican_config: newConfig } : {}) }" :disabled="disabled || creating" />
        <p v-if="targeted && targetError" role="alert" class="mt-2 text-sm text-amber-800 dark:text-amber-300">{{ t('upstreamOps.sources.monitoring.' + targetError) }}</p>
        <div class="mt-3 flex flex-wrap justify-end gap-2">
          <button type="button" :disabled="creating"
            @click="cancelCreate"
            class="rounded-lg bg-gray-100 px-3 py-1.5 text-sm font-medium text-gray-700 transition-colors hover:bg-gray-200 dark:bg-dark-600 dark:text-gray-300 dark:hover:bg-dark-500"
          >
            {{ t('common.cancel') }}
          </button>
          <button type="button" data-testid="scheduled-plan-save"
            @click="handleCreate"
            :disabled="disabled || !!targetError || !newModel || !newPlan.cron_expression || creating || (!!pelicanConfig && !pelicanAvailabilityValid(newConfig))"
            class="flex items-center gap-1.5 rounded-lg bg-primary-500 px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-primary-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Icon v-if="creating" name="refresh" size="sm" class="animate-spin" :stroke-width="2" />
            {{ targeted ? t('upstreamOps.sources.monitoring.' + (newPlan.enabled ? 'planEnable' : 'planPaused')) : t('common.save') }}
          </button>
        </div>
      </div>

      <!-- Loading State -->
      <div v-if="!targeted && loading" class="flex items-center justify-center py-8">
        <Icon name="refresh" size="md" class="animate-spin text-gray-400" :stroke-width="2" />
        <span class="ml-2 text-sm text-gray-500">{{ t('common.loading') }}...</span>
      </div>

      <!-- Empty State -->
      <div
        v-else-if="!targeted && plans.length === 0"
        class="rounded-xl border border-dashed border-gray-300 py-10 text-center dark:border-dark-600"
      >
        <Icon name="calendar" size="lg" class="mx-auto mb-2 text-gray-400" :stroke-width="1.5" />
        <p class="text-sm text-gray-500 dark:text-gray-400">
          {{ t('admin.scheduledTests.noPlans') }}
        </p>
      </div>

      <!-- Plans List -->
      <div v-else-if="!targeted" class="space-y-3">
        <div
          v-for="plan in plans"
          :key="plan.id"
          class="rounded-xl border border-gray-200 bg-white transition-all dark:border-dark-600 dark:bg-dark-800"
        >
          <!-- Plan Header -->
          <div
            class="flex cursor-pointer items-center justify-between px-4 py-3"
            @click="toggleExpand(plan.id)"
          >
            <div class="flex flex-1 items-center gap-4">
              <!-- Model -->
              <div class="min-w-0">
                <div class="text-sm font-medium text-gray-900 dark:text-gray-100">
                  {{ plan.model_id }}
                </div>
                <div class="mt-0.5 font-mono text-xs text-gray-500 dark:text-gray-400">
                  {{ plan.cron_expression }}
                </div>
              </div>

              <!-- Enabled Toggle -->
              <div class="flex items-center gap-1.5" @click.stop>
                <Toggle
                  :model-value="plan.enabled"
                  @update:model-value="(val: boolean) => handleToggleEnabled(plan, val)"
                />
                <span class="text-xs text-gray-500 dark:text-gray-400">
                  {{ plan.enabled ? t('admin.scheduledTests.enabled') : '' }}
                </span>
              </div>

              <!-- Auto Recover Badge -->
              <span
                v-if="plan.auto_recover"
                class="inline-flex items-center rounded-full bg-emerald-100 px-2 py-0.5 text-xs font-medium text-emerald-700 dark:bg-emerald-500/20 dark:text-emerald-400"
              >
                {{ t('admin.scheduledTests.autoRecover') }}
              </span>
              <span
                v-if="plan.pelican_config?.question_kind === STATE_PROBE_QUESTION"
                class="inline-flex items-center rounded-full bg-violet-100 px-2 py-0.5 text-xs font-medium text-violet-700 dark:bg-violet-500/20 dark:text-violet-300"
                data-testid="state-probe-plan-badge"
              >
                {{ t('admin.accounts.pelicanTest.stateProbeBadge') }}
              </span>
              <span v-if="plan.pelican_config?.question_kind === UPSTREAM_CACHE_QUESTION" class="text-xs text-gray-500 dark:text-gray-400" data-testid="cache-plan-badge">{{ t('admin.groupCacheTest.upstream.schedule.title') }}</span>
            </div>

            <div class="flex items-center gap-3">
              <!-- Last Run -->
              <div v-if="plan.last_run_at" class="hidden text-right text-xs text-gray-500 dark:text-gray-400 sm:block">
                <div>{{ t('admin.scheduledTests.lastRun') }}</div>
                <div>{{ formatDateTime(plan.last_run_at) }}</div>
              </div>

              <!-- Next Run -->
              <div v-if="plan.enabled && plan.next_run_at" class="hidden text-right text-xs text-gray-500 dark:text-gray-400 sm:block">
                <div>{{ t('admin.scheduledTests.nextRun') }}</div>
                <div>{{ formatDateTime(plan.next_run_at) }}</div>
              </div>

              <!-- Actions -->
              <div class="flex items-center gap-1" @click.stop>
                <button
                  @click="startEdit(plan)"
                  class="rounded-lg p-1.5 text-gray-400 transition-colors hover:bg-blue-50 hover:text-blue-500 dark:hover:bg-blue-900/20"
                  :title="t('admin.scheduledTests.editPlan')"
                >
                  <Icon name="edit" size="sm" :stroke-width="2" />
                </button>
                <button
                  @click="confirmDeletePlan(plan)"
                  class="rounded-lg p-1.5 text-gray-400 transition-colors hover:bg-red-50 hover:text-red-500 dark:hover:bg-red-900/20"
                  :title="t('admin.scheduledTests.deletePlan')"
                >
                  <Icon name="trash" size="sm" :stroke-width="2" />
                </button>
              </div>

              <!-- Expand indicator -->
              <Icon
                name="chevronDown"
                size="sm"
                :class="[
                  'text-gray-400 transition-transform duration-200',
                  expandedPlanId === plan.id ? 'rotate-180' : ''
                ]"
              />
            </div>
          </div>

          <!-- Edit Form -->
          <div
            v-if="editingPlanId === plan.id"
            data-testid="scheduled-plan-edit"
            class="border-t border-blue-100 bg-blue-50/50 px-4 py-3 dark:border-blue-900 dark:bg-blue-900/10"
            @click.stop
          >
            <div class="mb-2 text-xs font-medium text-gray-600 dark:text-gray-400">
              {{ t('admin.scheduledTests.editPlan') }}
            </div>
            <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div>
                <label :for="editFieldIds.model" class="mb-1 block text-xs font-medium text-gray-600 dark:text-gray-400">
                  {{ t('admin.scheduledTests.model') }}
                </label>
                <Input v-if="pelicanConfig" :id="editFieldIds.model" v-model="editForm.model_id" />
                <Select v-else
                  :id="editFieldIds.model"
                  v-model="editForm.model_id"
                  :options="modelOptions"
                  :placeholder="t('admin.scheduledTests.model')"
                  :searchable="modelOptions.length > 5"
                />
              </div>
              <div>
                <label :for="editFieldIds.cron" class="mb-1 flex items-center gap-1 text-xs font-medium text-gray-600 dark:text-gray-400">
                  {{ t('admin.scheduledTests.cronExpression') }}
                  <HelpTooltip>
                    <template #trigger>
                      <span class="inline-flex h-4 w-4 cursor-help items-center justify-center rounded-full border border-gray-400/70 text-[10px] font-semibold text-gray-400 transition-colors hover:border-primary-500 hover:text-primary-600 dark:border-gray-500 dark:text-gray-500 dark:hover:border-primary-400 dark:hover:text-primary-400">
                        ?
                      </span>
                    </template>
                    <div class="space-y-1.5">
                      <p class="font-medium">{{ t('admin.scheduledTests.cronTooltipTitle') }}</p>
                      <p>{{ t('admin.scheduledTests.cronTooltipMeaning') }}</p>
                      <p>{{ t('admin.scheduledTests.cronTooltipExampleEvery30Min') }}</p>
                      <p>{{ t('admin.scheduledTests.cronTooltipExampleHourly') }}</p>
                      <p>{{ t('admin.scheduledTests.cronTooltipExampleDaily') }}</p>
                      <p>{{ t('admin.scheduledTests.cronTooltipExampleWeekly') }}</p>
                      <p>{{ t('admin.scheduledTests.cronTooltipRange') }}</p>
                    </div>
                  </HelpTooltip>
                </label>
                <Input
                  :id="editFieldIds.cron"
                  v-model="editForm.cron_expression"
                  :placeholder="'*/30 * * * *'"
                  :hint="t('admin.scheduledTests.cronHelp')"
                />
              </div>
              <div>
                <label :for="editFieldIds.retention" class="mb-1 flex items-center gap-1 text-xs font-medium text-gray-600 dark:text-gray-400">
                  {{ t('admin.scheduledTests.maxResults') }}
                  <HelpTooltip>
                    <template #trigger>
                      <span class="inline-flex h-4 w-4 cursor-help items-center justify-center rounded-full border border-gray-400/70 text-[10px] font-semibold text-gray-400 transition-colors hover:border-primary-500 hover:text-primary-600 dark:border-gray-500 dark:text-gray-500 dark:hover:border-primary-400 dark:hover:text-primary-400">
                        ?
                      </span>
                    </template>
                    <div class="space-y-1.5">
                      <p class="font-medium">{{ t('admin.scheduledTests.maxResultsTooltipTitle') }}</p>
                      <p>{{ t('admin.scheduledTests.maxResultsTooltipMeaning') }}</p>
                      <p>{{ t('admin.scheduledTests.maxResultsTooltipBody') }}</p>
                      <p>{{ t('admin.scheduledTests.maxResultsTooltipExample') }}</p>
                      <p>{{ t('admin.scheduledTests.maxResultsTooltipRange') }}</p>
                    </div>
                  </HelpTooltip>
                </label>
                <Input
                  :id="editFieldIds.retention"
                  v-model="editForm.max_results"
                  type="number"
                  placeholder="100"
                />
              </div>
              <div class="flex items-end">
                <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
                  <Toggle v-model="editForm.enabled" />
                  {{ t('admin.scheduledTests.enabled') }}
                </label>
              </div>
              <div v-if="editPelican.question_kind !== UPSTREAM_CACHE_QUESTION && editPelican.question_kind !== MODELTRACE_QUESTION" class="flex items-end">
                <div>
                  <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
                    <Toggle v-model="editForm.auto_recover" :disabled="!!editPelican.availability || editPelican.question_kind === TOOL_CALL_QUESTION" />
                    {{ t('admin.scheduledTests.autoRecover') }}
                  </label>
                  <p class="mt-0.5 text-xs text-gray-400 dark:text-gray-500">
                    {{ t('admin.scheduledTests.autoRecoverHelp') }}
                  </p>
                </div>
              </div>
            </div>
            <PelicanTestFields v-if="pelicanConfig" v-model="editPelican" :model-id="editModel" :account-platform="accountPlatform" :allow-cache-probe="cacheSupported" :allow-model-trace="modelTraceSupported" class="mt-3" />
            <MonitoringProbePlanBudget :draft="{ plan_id: editingPlanId || 0, account_id: accountId || 0, ...editForm, model_id: editModel, auto_recover: editAutoRecover, max_results: Number(editForm.max_results) || 100, ...(pelicanConfig ? { pelican_config: editConfig } : {}) }" :disabled="disabled || updating" />
            <div class="mt-3 flex justify-end gap-2">
              <button
                @click="cancelEdit"
                class="rounded-lg bg-gray-100 px-3 py-1.5 text-sm font-medium text-gray-700 transition-colors hover:bg-gray-200 dark:bg-dark-600 dark:text-gray-300 dark:hover:bg-dark-500"
              >
                {{ t('common.cancel') }}
              </button>
              <button
                @click="handleEdit"
                :disabled="disabled || !editModel || !editForm.cron_expression || updating || (!!pelicanConfig && !pelicanAvailabilityValid(editConfig))"
                class="flex items-center gap-1.5 rounded-lg bg-primary-500 px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-primary-600 disabled:cursor-not-allowed disabled:opacity-50"
              >
                <Icon v-if="updating" name="refresh" size="sm" class="animate-spin" :stroke-width="2" />
                {{ t('common.save') }}
              </button>
            </div>
          </div>

          <!-- Expanded Results Section -->
          <div
            v-if="expandedPlanId === plan.id"
            class="border-t border-gray-100 px-4 py-3 dark:border-dark-700"
          >
            <div class="mb-2 text-xs font-medium text-gray-600 dark:text-gray-400">
              {{ t('admin.scheduledTests.results') }}
            </div>

            <!-- Results Loading -->
            <div v-if="loadingResults" class="flex items-center justify-center py-4">
              <Icon name="refresh" size="sm" class="animate-spin text-gray-400" :stroke-width="2" />
              <span class="ml-2 text-xs text-gray-500">{{ t('common.loading') }}...</span>
            </div>

            <!-- No Results -->
            <div
              v-else-if="results.length === 0"
              class="py-4 text-center text-xs text-gray-500 dark:text-gray-400"
            >
              {{ t('admin.scheduledTests.noResults') }}
            </div>

            <!-- Results List -->
            <div v-else class="space-y-2" :class="results.some(result => result.pelican_config?.question_kind === MODELTRACE_QUESTION) ? '' : 'max-h-64 overflow-y-auto'">
              <div
                v-for="result in results"
                :key="result.id"
                class="rounded-lg border border-gray-100 bg-gray-50 p-3 dark:border-dark-700 dark:bg-dark-900"
              >
                <div class="flex items-center justify-between">
                  <div class="flex items-center gap-2">
                    <!-- Status Badge -->
                    <span
                      :class="['inline-flex items-center rounded-full px-2 py-0.5 text-xs font-medium', statusClass(result)]"
                      data-testid="result-status"
                    >
                      {{ statusLabel(result) }}
                    </span>

                    <!-- Latency -->
                    <span v-if="result.latency_ms > 0" class="text-xs text-gray-500 dark:text-gray-400">
                      {{ pelicanConfig ? `${t('admin.accounts.pelicanTest.duration')} ${(result.latency_ms / 1000).toFixed(1)} s` : `${result.latency_ms}ms` }}
                    </span>
                  </div>

                  <!-- Started At -->
                  <span class="text-xs text-gray-400">
                    <span v-if="pelicanConfig">{{ t('admin.accounts.pelicanTest.generatedAt') }}：</span>{{ formatDateTime(result.started_at) }}
                  </span>
                </div>

                <ModelTraceScheduledResult v-if="result.pelican_config?.question_kind === MODELTRACE_QUESTION" :result="result.pelican_config.modeltrace_result" :model="result.pelican_config.model_id" :validity="result.modeltrace_validity" :can-refresh="true" :loading="reviewingModelTrace === result.id" @refresh="reviewModelTrace(result)" />
                <ToolCallProbeCard v-if="result.pelican_config?.question_kind === TOOL_CALL_QUESTION" class="mt-2" :result="result.pelican_config.tool_call_result" :model="result.pelican_config.model_id" :validity="result.tool_call_validity" />
                <UpstreamCacheProbeResult v-if="result.pelican_config?.question_kind === UPSTREAM_CACHE_QUESTION" :value="result.pelican_config.cache_probe_result" :validity="result.cache_probe_validity" :model="result.pelican_config.model_id" :account-id="accountId" />
                <div v-if="pelicanConfig" class="mt-2 text-xs text-gray-500 dark:text-gray-400">
                  {{ t('admin.accounts.pelicanTest.sourceScheduled') }} · {{ result.pelican_config?.model_id || '—' }} / {{ result.pelican_config?.reasoning_effort || '—' }}
                </div>
                <button v-if="pelicanConfig && result.pelican_config?.question_kind !== UPSTREAM_CACHE_QUESTION" type="button" class="mt-2 text-xs text-primary-600" :disabled="disabled" @click="previewResult(result)">
                  {{ t('admin.accounts.pelicanTest.preview') }}
                </button>
                <MonitoringProbeBudgetNotice v-if="result.pelican_config?.question_kind !== UPSTREAM_CACHE_QUESTION && result.pelican_config?.question_kind !== MODELTRACE_QUESTION && resultBudgetDeferral(result)" :deferral="resultBudgetDeferral(result)!" :title="t('modelTrace.budgetPaused')" class="mt-2" data-testid="scheduled-budget-deferral" />
                <p v-if="resultSpeedDeferral(result)" class="mt-2 text-xs text-amber-800 dark:text-amber-200" role="status" data-testid="scheduled-speed-deferral">{{ resultSpeedDeferral(result) }}</p>
                <!-- Response / Error (collapsible) -->
                <div v-if="result.error_message && result.pelican_config?.question_kind !== UPSTREAM_CACHE_QUESTION && result.pelican_config?.question_kind !== MODELTRACE_QUESTION && stateProbeVerdict(result) !== 'degraded' && !resultBudgetDeferral(result) && !resultSpeedDeferral(result)" class="mt-2">
                  <div
                    class="cursor-pointer text-xs font-medium text-red-600 dark:text-red-400"
                    @click="toggleResultDetail(result.id)"
                  >
                    {{ t('admin.scheduledTests.errorMessage') }}
                    <Icon
                      name="chevronDown"
                      size="sm"
                      :class="[
                        'inline transition-transform duration-200',
                        expandedResultIds.has(result.id) ? 'rotate-180' : ''
                      ]"
                    />
                  </div>
                  <pre
                    v-if="expandedResultIds.has(result.id)"
                    class="mt-1 max-h-32 overflow-auto whitespace-pre-wrap rounded bg-red-50 p-2 text-xs text-red-700 dark:bg-red-900/20 dark:text-red-300"
                  >{{ result.error_message }}</pre>
                </div>
                <div v-else-if="result.response_text" class="mt-2">
                  <div
                    class="cursor-pointer text-xs font-medium text-gray-600 dark:text-gray-400"
                    @click="toggleResultDetail(result.id)"
                  >
                    {{ t('admin.scheduledTests.responseText') }}
                    <Icon
                      name="chevronDown"
                      size="sm"
                      :class="[
                        'inline transition-transform duration-200',
                        expandedResultIds.has(result.id) ? 'rotate-180' : ''
                      ]"
                    />
                  </div>
                  <pre
                    v-if="expandedResultIds.has(result.id)"
                    class="mt-1 max-h-32 overflow-auto whitespace-pre-wrap rounded bg-gray-100 p-2 text-xs text-gray-700 dark:bg-dark-800 dark:text-gray-300"
                  >{{ result.response_text }}</pre>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- Delete Confirmation -->
    <ConfirmDialog v-if="!targeted"
      :show="showDeleteConfirm"
      :title="t('admin.scheduledTests.deletePlan')"
      :message="t('admin.scheduledTests.confirmDelete')"
      :confirm-text="t('common.delete')"
      :cancel-text="t('common.cancel')"
      :danger="true"
      @confirm="handleDelete"
      @cancel="showDeleteConfirm = false"
    />
  </component>
</template>

<script setup lang="ts">
import { computed, ref, reactive, watch, onBeforeUnmount, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import Select, { type SelectOption } from '@/components/common/Select.vue'
import Input from '@/components/common/Input.vue'
import Toggle from '@/components/common/Toggle.vue'
import { Icon } from '@/components/icons'
import { scheduledTestsAPI } from '@/api/admin/scheduledTests'
import { useAppStore } from '@/stores/app'
import { formatDateTime } from '@/utils/format'
import PelicanTestFields from './PelicanTestFields.vue'
import MonitoringProbeBudgetNotice from './MonitoringProbeBudgetNotice.vue'
import MonitoringProbePlanBudget from './MonitoringProbePlanBudget.vue'
import ToolCallProbeCard from './ToolCallProbeCard.vue'
import ModelTraceScheduledResult from './ModelTraceScheduledResult.vue'
import UpstreamCacheProbeResult from '../operations/UpstreamCacheProbeResult.vue'
import { validUpstreamCacheScheduleInput } from '@/api/admin/upstreamCacheProbe'
import { PELICAN_SCHEDULES, STATE_PROBE_QUESTION, TOOL_CALL_QUESTION, UPSTREAM_CACHE_QUESTION, MODELTRACE_QUESTION, stateProbeVerdict, toolCallVerdict, validToolCallEvidenceLifetime, type StateProbeVerdict } from '@/utils/intelligenceTest'
import { validAvailability } from '@/utils/availability'
import type { PelicanTestConfig, ScheduledTestPlan, ScheduledTestResult } from '@/types'

const { t } = useI18n()
const appStore = useAppStore()
const newFieldIds = { model: useId(), cron: useId(), retention: useId() }
const editFieldIds = { model: useId(), cron: useId(), retention: useId() }

const probeVerdictLabel: Record<StateProbeVerdict, string> = { healthy: 'verdictHealthy', degraded: 'verdictDegraded', inconclusive: 'verdictInconclusive' }
const probeVerdictClass: Record<StateProbeVerdict, string> = {
  healthy: 'bg-green-100 text-green-700 dark:bg-green-500/20 dark:text-green-400',
  degraded: 'bg-red-100 text-red-700 dark:bg-red-500/20 dark:text-red-400',
  inconclusive: 'bg-gray-100 text-gray-600 dark:bg-dark-600 dark:text-gray-300'
}
const resultBudgetDeferral = (result: ScheduledTestResult) => result.budget_deferral ?? result.quality_judgment?.budget_deferral
const resultSpeedDeferral = (result: ScheduledTestResult) => {
  if (result.status !== 'skipped' || !result.pelican_config?.messages_speed) return ''
  if (result.error_message === 'messages_speed_route_deferred') return t('modelTrace.schedule.speedRouteDeferred')
  if (result.error_message === 'messages_speed_configuration_invalid') return t('modelTrace.schedule.speedConfigInvalid')
  return ''
}
const statusClass = (result: ScheduledTestResult) => {
  if (resultSpeedDeferral(result)) return probeVerdictClass.inconclusive
  if (result.pelican_config?.question_kind === MODELTRACE_QUESTION || result.pelican_config?.question_kind === UPSTREAM_CACHE_QUESTION) return probeVerdictClass.inconclusive
  if (result.pelican_config?.question_kind === TOOL_CALL_QUESTION) {
    const verdict = toolCallVerdict(result.pelican_config.tool_call_result)
    return probeVerdictClass[verdict === 'pass' ? 'healthy' : verdict === 'fail' ? 'degraded' : 'inconclusive']
  }
  const verdict = stateProbeVerdict(result)
  if (verdict) return probeVerdictClass[verdict]
  if (resultBudgetDeferral(result)) return probeVerdictClass.inconclusive
  if (result.status === 'success') return 'bg-green-100 text-green-700 dark:bg-green-500/20 dark:text-green-400'
  if (result.status === 'running') return 'bg-blue-100 text-blue-700 dark:bg-blue-500/20 dark:text-blue-400'
  return 'bg-red-100 text-red-700 dark:bg-red-500/20 dark:text-red-400'
}
const statusLabel = (result: ScheduledTestResult) => {
  if (resultSpeedDeferral(result)) return t('admin.scheduledTests.deferred')
  if (result.pelican_config?.question_kind === MODELTRACE_QUESTION) return t('modelTrace.schedule.title')
  if (result.pelican_config?.question_kind === UPSTREAM_CACHE_QUESTION) return t('admin.groupCacheTest.upstream.schedule.observation')
  if (result.pelican_config?.question_kind === TOOL_CALL_QUESTION) return t(`admin.accounts.pelicanTest.tool.${toolCallVerdict(result.pelican_config.tool_call_result)}`)
  const verdict = stateProbeVerdict(result)
  if (verdict) return t(`admin.accounts.pelicanTest.probe.${probeVerdictLabel[verdict]}`)
  if (resultBudgetDeferral(result)) return t('admin.scheduledTests.deferred')
  if (result.status === 'success') return t('admin.scheduledTests.success')
  if (result.status === 'running') return t('admin.scheduledTests.running')
  return t('admin.scheduledTests.failed')
}

const props = defineProps<{
  show: boolean
  accountId: number | null
  accountPlatform?: string
  accountType?: string
  modelOptions: SelectOption[]
  embedded?: boolean
  pelicanConfig?: PelicanTestConfig
  defaultModel?: string
  targeted?: boolean
  disabled?: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'created', plan: ScheduledTestPlan): void
  (e: 'saving', saving: boolean): void
  (e: 'preview', result: ScheduledTestResult): void
  (e: 'history', results: ScheduledTestResult[]): void
}>()
const modelTraceSupported = computed(() => props.accountType === 'apikey' && ['openai', 'anthropic', 'gemini'].includes(props.accountPlatform ?? ''))
const cacheSupported = computed(() => props.accountType === 'apikey' && ['openai', 'anthropic', 'gemini'].includes(props.accountPlatform ?? ''))

const configDefaults = (): PelicanTestConfig => ({ prompt: '', reasoning_effort: 'medium', parallel_count: 1, ...props.pelicanConfig })
const newPelican = ref(configDefaults())
const editPelican = ref(configDefaults())

let alive = true
let revision = 0

// State
const loading = ref(false)
const creating = ref(false)
const targetError = ref('')
const loadingResults = ref(false)
const plans = ref<ScheduledTestPlan[]>([])
const results = ref<ScheduledTestResult[]>([])
const expandedPlanId = ref<number | null>(null)
let resultsRequestId = 0
watch(expandedPlanId, () => {
  resultsRequestId++
  results.value = []
  loadingResults.value = false
}, { flush: 'sync' })
onBeforeUnmount(() => { resultsRequestId++ })
const expandedResultIds = reactive(new Set<number>())
const showAddForm = ref(false)
const showDeleteConfirm = ref(false)
const deletingPlan = ref<ScheduledTestPlan | null>(null)
const editingPlanId = ref<number | null>(null)
const updating = ref(false)
const editForm = reactive({
  model_id: props.defaultModel || '',
  cron_expression: '*/30 * * * *',
  max_results: '100' as string,
  enabled: true,
  auto_recover: false
})

const newPlan = reactive({
  model_id: props.defaultModel || '',
  cron_expression: '*/30 * * * *',
  max_results: '100' as string,
  enabled: true,
  auto_recover: false
})

const newAutoRecover = computed(() => props.targeted || newPelican.value.question_kind === UPSTREAM_CACHE_QUESTION || newPelican.value.question_kind === MODELTRACE_QUESTION ? false : newPlan.auto_recover)
const editAutoRecover = computed(() => editPelican.value.question_kind === UPSTREAM_CACHE_QUESTION || editPelican.value.question_kind === MODELTRACE_QUESTION ? false : editForm.auto_recover)
const newModel = computed(() => props.targeted ? props.defaultModel ?? '' : newPelican.value.question_kind === UPSTREAM_CACHE_QUESTION ? newPlan.model_id.trim() : newPlan.model_id)
const editModel = computed(() => editPelican.value.question_kind === UPSTREAM_CACHE_QUESTION ? editForm.model_id.trim() : editForm.model_id)
function configForModel(config: PelicanTestConfig, model: string): PelicanTestConfig {
  if (config.question_kind !== UPSTREAM_CACHE_QUESTION) return config
  const snapshot = { ...config, ...(config.cache_probe ? { cache_probe: { ...config.cache_probe, model } } : {}) }
  delete snapshot.cache_probe_result
  delete snapshot.actual_prompt
  return snapshot
}
const newConfig = computed(() => props.targeted ? configDefaults() : configForModel(newPelican.value, newModel.value))
const editConfig = computed(() => configForModel(editPelican.value, editModel.value))

function pelicanAvailabilityValid(config: PelicanTestConfig) {
  if (config.messages_speed && (!['standard', 'fast'].includes(config.messages_speed) || props.accountPlatform !== 'anthropic' || props.accountType !== 'apikey' || config.test_channel === 'bps' || [UPSTREAM_CACHE_QUESTION, TOOL_CALL_QUESTION, STATE_PROBE_QUESTION, 'ciallo'].includes(config.question_kind ?? ''))) return false
  if (config.cache_probe?.speed && (props.accountPlatform !== 'anthropic' || props.accountType !== 'apikey')) return false
  if (config.question_kind !== UPSTREAM_CACHE_QUESTION && (config.cache_probe_evidence_valid_for_seconds ?? 0) !== 0) return false
  if (config.question_kind === MODELTRACE_QUESTION) return modelTraceSupported.value && !!config.modeltrace && [1, 2].includes(config.modeltrace.version) && (config.modeltrace.evidence_valid_for_seconds === 0 || validToolCallEvidenceLifetime(config.modeltrace.evidence_valid_for_seconds)) &&
    !config.quality && !config.availability && !config.cache_probe && !config.prompt_mode && config.parallel_count === 1 && !config.model_ids?.length && config.test_channel !== 'bps'
  if (config.modeltrace) return false
  if (config.question_kind === UPSTREAM_CACHE_QUESTION) return cacheSupported.value && !!config.cache_probe && validUpstreamCacheScheduleInput(config.cache_probe) &&
    ((config.cache_probe_evidence_valid_for_seconds ?? 0) === 0 || validToolCallEvidenceLifetime(config.cache_probe_evidence_valid_for_seconds)) &&
    !config.availability && !config.quality && config.parallel_count === 1 && !config.model_ids?.length && !config.prompt_mode &&
    !config.tool_call_token_budget && !config.tool_call_evidence_valid_for_seconds && config.test_channel !== 'bps'
  if (config.question_kind === TOOL_CALL_QUESTION) return !config.availability && !config.quality && config.parallel_count === 1 && Number.isInteger(config.tool_call_token_budget ?? 1024) && (config.tool_call_token_budget ?? 1024) >= 1 && (config.tool_call_token_budget ?? 1024) <= 1000000 && ((config.tool_call_evidence_valid_for_seconds ?? 0) === 0 || validToolCallEvidenceLifetime(config.tool_call_evidence_valid_for_seconds))
  if ((config.tool_call_evidence_valid_for_seconds ?? 0) !== 0 || (config.cache_probe_evidence_valid_for_seconds ?? 0) !== 0) return false
  return validAvailability(config.availability, config.question_kind !== STATE_PROBE_QUESTION && config.test_channel !== 'bps')
}
watch(() => !!newPelican.value.availability, enabled => { if (enabled) newPlan.auto_recover = false }, { flush: 'sync' })
watch(() => !!editPelican.value.availability, enabled => { if (enabled) editForm.auto_recover = false }, { flush: 'sync' })
watch(() => newPelican.value.question_kind, kind => { if (kind === TOOL_CALL_QUESTION || kind === UPSTREAM_CACHE_QUESTION || kind === MODELTRACE_QUESTION) newPlan.auto_recover = false }, { flush: 'sync' })
watch(() => editPelican.value.question_kind, kind => { if (kind === TOOL_CALL_QUESTION || kind === UPSTREAM_CACHE_QUESTION || kind === MODELTRACE_QUESTION) editForm.auto_recover = false }, { flush: 'sync' })

const resetNewPlan = () => {
  newPlan.model_id = props.defaultModel || ''
  newPelican.value = configDefaults()
  newPlan.cron_expression = '*/30 * * * *'
  newPlan.max_results = '100'
  targetError.value = ''
  newPlan.enabled = !props.targeted
  newPlan.auto_recover = false
}

function cancelCreate() {
  showAddForm.value = false
  resetNewPlan()
  if (props.targeted) emit('close')
}

const loadPlans = async () => {
  if (!props.accountId) return
  const accountId = props.accountId
  const version = revision
  loading.value = true
  try {
    const data = await scheduledTestsAPI.listByAccount(accountId)
    if (alive && props.show && props.accountId === accountId && revision === version) {
      plans.value = data.filter((plan) => !plan.pelican_config?.quality && Boolean(plan.pelican_config) === Boolean(props.pelicanConfig))
      if (props.pelicanConfig && plans.value.length > 0 && expandedPlanId.value === null) {
        await expandPlan(plans.value[0].id)
      }
    }
  } catch (error: any) {
    appStore.showError(error?.message || 'Failed to load plans')
  } finally {
    loading.value = false
  }
}

const handleCreate = async () => {
  if (!props.accountId || !newModel.value || !newPlan.cron_expression || (props.pelicanConfig && !pelicanAvailabilityValid(newConfig.value))) return
  if (props.disabled || creating.value || targetError.value) return
  const account = props.accountId, model = newModel.value, config = newConfig.value
  if (props.targeted && (!props.pelicanConfig || !['candy', 'pelican', MODELTRACE_QUESTION].includes(config.question_kind ?? '') ||
    config.model_ids?.length || config.model_id && config.model_id !== model || config.parallel_count !== 1 || config.quality || config.availability || config.test_channel !== 'account')) return
  const version = ++revision
  creating.value = true
  if (props.targeted) emit('saving', true)
  try {
    const maxResults = Number(newPlan.max_results) || 100
    const created = await scheduledTestsAPI.create({
      account_id: account,
      model_id: model,
      cron_expression: newPlan.cron_expression,
      enabled: newPlan.enabled,
      max_results: maxResults,
      auto_recover: newAutoRecover.value,
      ...(props.pelicanConfig ? { pelican_config: newConfig.value } : {})
    })
    if (props.targeted) {
      // A stale or ambiguous write never closes a new target or auto-retries.
      if (!alive || version !== revision) return
      const saved = (await scheduledTestsAPI.listByAccount(account)).find(row => row.id === created.id)
      if (!alive || version !== revision) return
      const actual = saved?.pelican_config
      if (!saved || !Number.isSafeInteger(saved.id) || saved.id < 1 || saved.account_id !== account || saved.model_id !== model || saved.enabled !== newPlan.enabled ||
        saved.cron_expression !== newPlan.cron_expression || saved.max_results !== maxResults || saved.auto_recover !== false ||
        !actual || actual.question_kind !== config.question_kind || actual.model_ids?.length || actual.quality || actual.availability || actual.parallel_count !== 1 ||
        actual.test_channel !== config.test_channel || actual.prompt !== config.prompt || actual.reasoning_effort !== config.reasoning_effort || actual.messages_speed !== config.messages_speed ||
        actual.modeltrace?.version !== config.modeltrace?.version || actual.modeltrace?.evidence_valid_for_seconds !== config.modeltrace?.evidence_valid_for_seconds) {
        targetError.value = 'planUnverified'
        return
      }
      emit('created', saved)
      return
    }
    appStore.showSuccess(t('admin.scheduledTests.createSuccess'))
    showAddForm.value = false
    resetNewPlan()
    await loadPlans()
  } catch (error: any) {
    if (props.targeted) {
      if (alive && version === revision) targetError.value = (error?.response?.status ?? error?.status) === 403 ? 'forbidden' : 'planUnverified'
      return
    }
    appStore.showError(error?.message || 'Failed to create plan')
  } finally {
    creating.value = false
    if (props.targeted && alive) emit('saving', false)
  }
}

const handleToggleEnabled = async (plan: ScheduledTestPlan, enabled: boolean) => {
  if (props.disabled) return
  revision++
  withdrawModelTrace(plan.id)
  try {
    const updated = await scheduledTestsAPI.update(plan.id, { enabled })
    const index = plans.value.findIndex((p) => p.id === plan.id)
    if (index !== -1) {
      plans.value[index] = updated
    }
    appStore.showSuccess(t('admin.scheduledTests.updateSuccess'))
  } catch (error: any) {
    appStore.showError(error?.message || 'Failed to update plan')
  }
}

const startEdit = (plan: ScheduledTestPlan) => {
  editingPlanId.value = plan.id
  editForm.model_id = plan.model_id
  editForm.cron_expression = plan.cron_expression
  editForm.max_results = String(plan.max_results)
  editForm.enabled = plan.enabled
  editForm.auto_recover = plan.auto_recover
  if (plan.pelican_config) editPelican.value = { ...plan.pelican_config }
}

const cancelEdit = () => {
  editingPlanId.value = null
}

const handleEdit = async () => {
  if (!editingPlanId.value || !editModel.value || !editForm.cron_expression || (props.pelicanConfig && !pelicanAvailabilityValid(editConfig.value))) return
  if (props.disabled || updating.value) return
  revision++
  withdrawModelTrace(editingPlanId.value)
  updating.value = true
  try {
    const updated = await scheduledTestsAPI.update(editingPlanId.value, {
      model_id: editModel.value,
      cron_expression: editForm.cron_expression,
      max_results: Number(editForm.max_results) || 100,
      enabled: editForm.enabled,
      auto_recover: editAutoRecover.value,
      ...(props.pelicanConfig ? { pelican_config: editConfig.value } : {})
    })
    const index = plans.value.findIndex((p) => p.id === editingPlanId.value)
    if (index !== -1) {
      plans.value[index] = updated
    }
    appStore.showSuccess(t('admin.scheduledTests.updateSuccess'))
    editingPlanId.value = null
  } catch (error: any) {
    appStore.showError(error?.message || 'Failed to update plan')
  } finally {
    updating.value = false
  }
}

const confirmDeletePlan = (plan: ScheduledTestPlan) => {
  deletingPlan.value = plan
  showDeleteConfirm.value = true
}

const handleDelete = async () => {
  if (!deletingPlan.value || props.disabled) return
  revision++
  try {
    await scheduledTestsAPI.delete(deletingPlan.value.id)
    appStore.showSuccess(t('admin.scheduledTests.deleteSuccess'))
    plans.value = plans.value.filter((p) => p.id !== deletingPlan.value!.id)
    if (expandedPlanId.value === deletingPlan.value.id) {
      expandedPlanId.value = null
      results.value = []
    }
  } catch (error: any) {
    appStore.showError(error?.message || 'Failed to delete plan')
  } finally {
    showDeleteConfirm.value = false
    deletingPlan.value = null
  }
}

const expandPlan = async (planId: number) => {
  const accountId = props.accountId
  expandedPlanId.value = planId
  expandedResultIds.clear()
  loadingResults.value = true
  const requestId = resultsRequestId
  try {
    const data = await scheduledTestsAPI.listResults(planId, 20, !props.pelicanConfig)
    if (requestId === resultsRequestId && alive && props.show && props.accountId === accountId && expandedPlanId.value === planId) { results.value = data; emit('history', data) }
  } catch (error: any) {
    if (requestId !== resultsRequestId) return
    appStore.showError(error?.message || 'Failed to load results')
    results.value = []
  } finally {
    if (requestId === resultsRequestId) loadingResults.value = false
  }
}

const toggleExpand = async (planId: number) => {
  if (expandedPlanId.value === planId) {
    expandedPlanId.value = null
    results.value = []
    expandedResultIds.clear()
    return
  }
  await expandPlan(planId)
}

const toggleResultDetail = (resultId: number) => {
  if (expandedResultIds.has(resultId)) {
    expandedResultIds.delete(resultId)
  } else {
    expandedResultIds.add(resultId)
  }
}
const reviewingModelTrace = ref<number | null>(null)
function withdrawModelTrace(planId?: number) {
  results.value = results.value.map(row => row.pelican_config?.question_kind === MODELTRACE_QUESTION && (planId === undefined || row.plan_id === planId) ? { ...row, modeltrace_validity: undefined } : row)
  emit('history', results.value)
}
const reviewModelTrace = async (result: ScheduledTestResult) => {
  if (props.disabled || reviewingModelTrace.value !== null) return
  const accountId = props.accountId, version = resultsRequestId, configRevision = revision
  // A refresh failure must withdraw the prior green immediately.
  withdrawModelTrace(result.plan_id)
  reviewingModelTrace.value = result.id
  try {
    const full = await scheduledTestsAPI.getResult(result.plan_id, result.id)
    if (alive && props.show && props.accountId === accountId && version === resultsRequestId && configRevision === revision) {
      results.value = results.value.map(row => row.id === result.id ? full : row)
      emit('history', results.value)
    }
  } catch (error: unknown) {
    appStore.showError(error instanceof Error ? error.message : t('modelTrace.schedule.reasons.not_reviewed'))
  } finally { reviewingModelTrace.value = null }
}
const previewResult = async (result: ScheduledTestResult) => {
  if (props.disabled) return
  const accountId = props.accountId
  try {
    const full = await scheduledTestsAPI.getResult(result.plan_id, result.id)
    if (alive && props.show && props.accountId === accountId) emit('preview', full)
  } catch (error: any) {
    appStore.showError(error?.message || 'Failed to load result')
  }
}

watch(() => [props.show, props.accountId, props.targeted ? props.defaultModel : null, props.targeted ? props.pelicanConfig?.question_kind : null] as const, async ([visible, accountId]) => {
  revision++
  plans.value = []
  results.value = []
  emit('history', [])
  expandedPlanId.value = null
  expandedResultIds.clear()
  showAddForm.value = !!props.targeted && visible
  showDeleteConfirm.value = false
  editingPlanId.value = null
  resetNewPlan()
  if (visible && accountId && !props.targeted) await loadPlans()
}, { immediate: true })

// Refresh background results while the embedded Pelican tab is open.
const refreshTimer = setInterval(async () => {
  if (props.targeted || !props.show || !props.pelicanConfig || loading.value || creating.value || updating.value) return
  await loadPlans()
  const id = expandedPlanId.value
  const requestId = resultsRequestId
  if (!id) return
  try {
    const data = await scheduledTestsAPI.listResults(id, 20, false)
    if (requestId === resultsRequestId && alive && props.show && expandedPlanId.value === id) results.value = data
  } catch { /* Manual expansion still surfaces errors. */ }
}, 15000)
onBeforeUnmount(() => { alive = false; clearInterval(refreshTimer) })
</script>
