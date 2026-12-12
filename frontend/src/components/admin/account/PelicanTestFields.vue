<template>
  <div class="space-y-3">
    <label class="block text-xs">{{ t('admin.accounts.pelicanTest.question') }}</label>
    <Select :model-value="modelValue.question_kind || 'pelican'" :options="questionOptions" :aria-label="t('admin.accounts.pelicanTest.question')" @update:model-value="selectQuestion" />
    <p v-if="isProbe" class="text-xs text-gray-500 dark:text-gray-400" data-testid="state-probe-hint">{{ t('admin.accounts.pelicanTest.stateProbeHint') }}</p>
    <template v-else-if="isCache">
      <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.groupCacheTest.upstream.schedule.hint') }}</p>
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2"><UpstreamCacheProbeFields :model-value="cacheInput" :platform="accountPlatform" :show-model="false" @update:model-value="updateCache" /></div>
      <Input :id="lifetimeId" data-testid="cache-evidence-lifetime" :model-value="String(modelValue.cache_probe_evidence_valid_for_seconds ?? 0)" type="number" :label="t('admin.groupCacheTest.upstream.schedule.lifetime')" :hint="t('admin.groupCacheTest.upstream.schedule.lifetimeHint')" :error="cacheLifetimeInvalid ? t('admin.accounts.pelicanTest.tool.lifetimeError') : ''" @update:model-value="updateCacheLifetime(Number($event))" />
      <p v-if="modelId?.trim() && !validUpstreamCacheScheduleInput(cacheInput)" role="alert" class="text-xs text-amber-700 dark:text-amber-300">{{ t('admin.groupCacheTest.upstream.schedule.invalidInput') }}</p>
    </template>
    <template v-else-if="isTool">
      <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.pelicanTest.tool.hint') }}</p>
      <Input :id="budgetId" :model-value="String(modelValue.tool_call_token_budget ?? 1024)" type="number" :label="t('admin.accounts.pelicanTest.tool.budget')" :hint="t('admin.accounts.pelicanTest.tool.budgetHint')" @update:model-value="update('tool_call_token_budget', Number($event))" />
      <Input :id="lifetimeId" data-testid="tool-evidence-lifetime" :model-value="String(modelValue.tool_call_evidence_valid_for_seconds ?? 0)" type="number" :label="t('admin.accounts.pelicanTest.tool.lifetime')" :hint="t('admin.accounts.pelicanTest.tool.lifetimeHint')" :error="lifetimeInvalid ? t('admin.accounts.pelicanTest.tool.lifetimeError') : ''" @update:model-value="update('tool_call_evidence_valid_for_seconds', Number($event))" />
    </template>
    <template v-else-if="isFingerprint">
      <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('modelTrace.schedule.hint') }}</p>
      <Input :id="lifetimeId" data-testid="modeltrace-evidence-lifetime" :model-value="String(modelValue.modeltrace?.evidence_valid_for_seconds ?? 0)" type="number" :label="t('modelTrace.schedule.lifetime')" :hint="t('modelTrace.schedule.lifetimeHint')" :error="fingerprintLifetimeInvalid ? t('admin.accounts.pelicanTest.tool.lifetimeError') : ''" @update:model-value="updateFingerprintLifetime(Number($event))" />
      <p class="text-xs text-gray-500" data-testid="modeltrace-transport-hint">{{ t('modelTrace.schedule.transportHint') }}</p>
      <label class="block text-xs">{{ t('modelTrace.effort') }}</label>
      <Select :model-value="modelValue.reasoning_effort" :options="reasoningOptions" :aria-label="t('modelTrace.effort')" @update:model-value="update('reasoning_effort', $event)" />
    </template>
    <template v-else>
      <PelicanPromptMode v-if="!modelValue.question_kind || modelValue.question_kind === 'pelican'" :model-value="modelValue.prompt_mode" @update:model-value="update('prompt_mode', $event)" />
      <TextArea v-if="modelValue.prompt_mode !== 'random'" :model-value="modelValue.prompt" :label="t('admin.accounts.pelicanTest.promptLabel')" :rows="3" @update:model-value="update('prompt', $event)" />
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <div>
          <label class="mb-1 block text-xs text-gray-600 dark:text-gray-400">{{ t('admin.accounts.pelicanTest.reasoning') }}</label>
          <Select :model-value="modelValue.reasoning_effort" :options="reasoningOptions" @update:model-value="update('reasoning_effort', $event)" />
        </div>
        <Input :model-value="String(modelValue.parallel_count)" type="number" :label="t('admin.accounts.pelicanTest.parallel')" :hint="t('admin.accounts.pelicanTest.parallelHint')" @update:model-value="update('parallel_count', Number($event))" />
      </div>
    </template>
    <div v-if="!isTool && !isCache && !isProbe && modelValue.question_kind !== 'ciallo' && modelValue.test_channel !== 'bps' && (accountPlatform === 'anthropic' || modelValue.messages_speed)">
      <label class="mb-1 block text-xs">{{ t('admin.accounts.upstreamBilling.manualApplicability.speed') }}</label>
      <Select :model-value="modelValue.messages_speed ?? ''" :options="speedOptions" :aria-label="t('admin.accounts.upstreamBilling.manualApplicability.speed')" data-testid="messages-probe-speed" @update:model-value="update('messages_speed', $event)" />
      <p class="mt-1 text-xs text-gray-500">{{ t('modelTrace.schedule.speedHint') }}</p>
    </div>
    <AvailabilityFields v-if="!isTool && !isCache && !isFingerprint" :model-value="modelValue.availability" :supported="!isProbe && modelValue.test_channel !== 'bps'" @update:model-value="updateAvailability" />
  </div>
</template>
<script setup lang="ts">
import { computed, useId } from 'vue'
import PelicanPromptMode from './PelicanPromptMode.vue'
import { questionPrompt, STATE_PROBE_QUESTION, TOOL_CALL_QUESTION, UPSTREAM_CACHE_QUESTION, MODELTRACE_QUESTION, validToolCallEvidenceLifetime } from '@/utils/intelligenceTest'
import { useI18n } from 'vue-i18n'
import Input from '@/components/common/Input.vue'
import Select from '@/components/common/Select.vue'
import TextArea from '@/components/common/TextArea.vue'
import AvailabilityFields from './AvailabilityFields.vue'
import UpstreamCacheProbeFields from '../operations/UpstreamCacheProbeFields.vue'
import { defaultUpstreamCacheProbeInput, validUpstreamCacheScheduleInput, type UpstreamCacheProbeInput } from '@/api/admin/upstreamCacheProbe'
import type { AvailabilityPolicy, PelicanTestConfig } from '@/types'
const props = defineProps<{ modelValue: PelicanTestConfig; allowCacheProbe?: boolean; allowModelTrace?: boolean; modelId?: string; accountPlatform?: string }>()
const emit = defineEmits<{ 'update:modelValue': [value: PelicanTestConfig] }>()
const { t } = useI18n()
const budgetId = useId(), lifetimeId = useId()
const isProbe = computed(() => props.modelValue.question_kind === STATE_PROBE_QUESTION)
const isTool = computed(() => props.modelValue.question_kind === TOOL_CALL_QUESTION)
const isCache = computed(() => props.modelValue.question_kind === UPSTREAM_CACHE_QUESTION)
const isFingerprint = computed(() => props.modelValue.question_kind === MODELTRACE_QUESTION)
const fingerprintLifetimeInvalid = computed(() => (props.modelValue.modeltrace?.evidence_valid_for_seconds ?? 0) !== 0 && !validToolCallEvidenceLifetime(props.modelValue.modeltrace?.evidence_valid_for_seconds))
const cacheLifetimeInvalid = computed(() => (props.modelValue.cache_probe_evidence_valid_for_seconds ?? 0) !== 0 && !validToolCallEvidenceLifetime(props.modelValue.cache_probe_evidence_valid_for_seconds))
const cacheInput = computed(() => ({ ...defaultUpstreamCacheProbeInput(), ...props.modelValue.cache_probe, version: props.modelValue.cache_probe ? props.modelValue.cache_probe.version : 2 as const, model: props.modelId?.trim() ?? props.modelValue.cache_probe?.model ?? '' }))
const lifetimeInvalid = computed(() => (props.modelValue.tool_call_evidence_valid_for_seconds ?? 0) !== 0 && !validToolCallEvidenceLifetime(props.modelValue.tool_call_evidence_valid_for_seconds))
const reasoningOptions = computed(() => ['low', 'medium', 'high'].map(value => ({ value, label: t(`admin.accounts.pelicanTest.reasoning${value[0].toUpperCase()}${value.slice(1)}`) })))
const speedOptions = computed(() => [{ value: '', label: t('admin.groupCacheTest.unspecified') }, { value: 'standard', label: t('admin.accounts.upstreamBilling.manualApplicability.speedStandard') }, { value: 'fast', label: t('admin.accounts.upstreamBilling.manualApplicability.speedFast') }])
const questionOptions = computed(() => [
  ...['candy', 'pelican'].map(value => ({ value, label: t(`admin.accounts.pelicanTest.${value}Question`) })),
  { value: STATE_PROBE_QUESTION, label: t('admin.accounts.pelicanTest.stateProbeQuestion') },
  { value: TOOL_CALL_QUESTION, label: t('admin.accounts.pelicanTest.tool.title') },
  ...(props.allowModelTrace ? [{ value: MODELTRACE_QUESTION, label: t('modelTrace.schedule.title') }] : []),
  ...(props.allowCacheProbe ? [{ value: UPSTREAM_CACHE_QUESTION, label: t('admin.groupCacheTest.upstream.schedule.title') }] : [])
])
function selectQuestion(value: string | number | boolean | null) {
  const config = { ...props.modelValue }
  delete config.tool_call_token_budget
  delete config.tool_call_evidence_valid_for_seconds
  delete config.tool_call_result
  delete config.cache_probe
  delete config.cache_probe_result
  delete config.cache_probe_evidence_valid_for_seconds
  delete config.modeltrace
  delete config.modeltrace_result
  delete config.messages_speed
  if (value === MODELTRACE_QUESTION) {
    if (!props.allowModelTrace) return
    emit('update:modelValue', { question_kind: MODELTRACE_QUESTION, prompt: '', reasoning_effort: 'low', parallel_count: 1, test_channel: 'account', modeltrace: { version: 2, evidence_valid_for_seconds: 3600 }, ...(config.rule_name ? { rule_name: config.rule_name } : {}) })
    return
  }
  if (value === UPSTREAM_CACHE_QUESTION) {
    if (!props.allowCacheProbe) return
    emit('update:modelValue', { question_kind: UPSTREAM_CACHE_QUESTION, prompt: '', reasoning_effort: '', parallel_count: 1, test_channel: 'account', cache_probe: defaultUpstreamCacheProbeInput(props.modelId?.trim()), ...(config.rule_name ? { rule_name: config.rule_name } : {}) })
    return
  }
  if (isCache.value) config.reasoning_effort = 'medium'
  if (value === TOOL_CALL_QUESTION) {
    emit('update:modelValue', { ...config, prompt_mode: 'custom', question_kind: TOOL_CALL_QUESTION, prompt: '', parallel_count: 1, reasoning_effort: 'low', availability: undefined, quality: undefined, model_ids: undefined, test_channel: 'account', tool_call_token_budget: 1024 })
    return
  }
  if (value === STATE_PROBE_QUESTION) {
    // 探针不需要题目；同一账号同一时刻只能跑一次探针，并行固定为 1。
    emit('update:modelValue', { ...config, prompt_mode: 'custom', question_kind: STATE_PROBE_QUESTION, prompt: '', parallel_count: 1, reasoning_effort: props.modelValue.reasoning_effort || 'medium' })
    return
  }
  if (value !== 'candy' && value !== 'pelican') return
  emit('update:modelValue', { ...config, prompt_mode: 'custom', question_kind: value, prompt: questionPrompt(value) })
}
function update(key: keyof PelicanTestConfig, value: string | number | boolean | null) {
  const config = { ...props.modelValue, [key]: value }
  if (key === 'messages_speed') {
    if (value === '') delete config.messages_speed
    delete config.modeltrace_result
    delete config.quality_measurement
  }
  emit('update:modelValue', config)
}
function updateAvailability(value: AvailabilityPolicy | undefined) {
  emit('update:modelValue', { ...props.modelValue, availability: value })
}
function updateFingerprintLifetime(seconds: number) {
  const config = { ...props.modelValue, modeltrace: { version: props.modelValue.modeltrace?.version ?? 2, evidence_valid_for_seconds: seconds } }
  delete config.modeltrace_result
  emit('update:modelValue', config)
}
function updateCache(value: UpstreamCacheProbeInput) {
  const config = { ...props.modelValue, cache_probe: value, reasoning_effort: value.reasoning_effort }
  delete config.cache_probe_result
  emit('update:modelValue', config)
}
function updateCacheLifetime(seconds: number) {
  const config = { ...props.modelValue, cache_probe_evidence_valid_for_seconds: seconds }
  delete config.cache_probe_result
  emit('update:modelValue', config)
}
</script>
