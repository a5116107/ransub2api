<template>
  <div class="contents">
    <p class="text-xs text-gray-500 dark:text-gray-400 sm:col-span-2" data-testid="cache-probe-transport-hint">{{ t((modelValue.version ?? 0) >= 2 ? 'modelTrace.schedule.cacheTransportHint' : 'modelTrace.schedule.cacheLegacyHint') }}</p>
    <label v-if="platform === 'openai' || modelValue.capability" class="text-sm"><span>{{ t('admin.groupCacheTest.upstream.capability') }}</span><select :value="modelValue.capability ?? ''" class="input mt-1" data-testid="upstream-cache-capability" @change="updateCapability(($event.target as HTMLSelectElement).value)"><option value="">{{ t('admin.groupCacheTest.upstream.capabilityText') }}</option><option value="client_function">{{ t('admin.groupCacheTest.upstream.capabilityFunction') }}</option></select><span v-if="modelValue.capability" class="mt-1 block text-xs text-gray-500">{{ t('admin.groupCacheTest.upstream.functionBoundary') }}</span></label>
    <label v-if="showModel" class="text-sm"><span>{{ t('admin.groupCacheTest.model') }}</span><input :value="modelValue.model" class="input mt-1" :maxlength="maxModelLength" required data-testid="upstream-cache-model" @input="update('model', ($event.target as HTMLInputElement).value)" /></label>
    <label class="text-sm"><span>{{ t('admin.groupCacheTest.upstream.intervals') }}</span><input v-model="intervalText" class="input mt-1" placeholder="1, 3" required data-testid="upstream-cache-intervals" @input="updateIntervals" /></label>
    <label class="text-sm"><span>{{ t('admin.groupCacheTest.upstream.prefix') }}</span><input :value="modelValue.prefix_blocks" class="input mt-1" type="number" min="16" max="128" required data-testid="upstream-cache-prefix" @input="update('prefix_blocks', Number(($event.target as HTMLInputElement).value))" /></label>
    <label class="text-sm"><span>{{ t('admin.groupCacheTest.upstream.timeout') }}</span><input :value="modelValue.timeout_seconds" class="input mt-1" type="number" min="10" max="120" required data-testid="upstream-cache-timeout" @input="update('timeout_seconds', Number(($event.target as HTMLInputElement).value))" /></label>
    <label class="text-sm"><span>{{ t('admin.groupCacheTest.reasoning') }}</span><select data-testid="upstream-cache-effort" :value="modelValue.reasoning_effort" class="input mt-1" @change="update('reasoning_effort', ($event.target as HTMLSelectElement).value)"><option value="">{{ t('admin.groupCacheTest.unspecified') }}</option><option v-for="effort in effortLevels" :key="effort" :value="effort">{{ effort }}</option></select></label>
    <label class="text-sm"><span>{{ t('admin.groupCacheTest.tier') }}</span><select data-testid="upstream-cache-tier" :value="modelValue.service_tier" class="input mt-1" @change="update('service_tier', ($event.target as HTMLSelectElement).value)"><option value="">{{ t('admin.groupCacheTest.unspecified') }}</option><option v-for="tier in serviceTiers" :key="tier" :value="tier">{{ tier === 'priority' ? 'priority / fast' : tier }}</option></select></label>
    <label v-if="platform === 'anthropic' || modelValue.speed" class="text-sm"><span>{{ t('admin.accounts.upstreamBilling.manualApplicability.speed') }}</span><select :value="modelValue.speed ?? ''" class="input mt-1" data-testid="upstream-cache-speed" @change="update('speed', ($event.target as HTMLSelectElement).value)"><option value="">{{ t('admin.groupCacheTest.unspecified') }}</option><option value="standard">{{ t('admin.accounts.upstreamBilling.manualApplicability.speedStandard') }}</option><option value="fast">{{ t('admin.accounts.upstreamBilling.manualApplicability.speedFast') }}</option></select><span class="mt-1 block text-xs text-gray-500">{{ t('modelTrace.schedule.speedHint') }}</span></label>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UpstreamCacheProbeInput } from '@/api/admin/upstreamCacheProbe'

const props = withDefaults(defineProps<{ modelValue: UpstreamCacheProbeInput; platform?: string; showModel?: boolean; maxModelLength?: number }>(), { showModel: true, maxModelLength: 200 })
const emit = defineEmits<{ 'update:modelValue': [value: UpstreamCacheProbeInput] }>()
const { t } = useI18n()
const intervalText = ref(props.modelValue.intervals_ms.map(ms => ms / 1000).join(', '))
const parseIntervals = () => intervalText.value.split(',').map(s => /^\d+(\.\d{1,3})?$/.test(s.trim()) ? Math.round(Number(s.trim()) * 1000) : NaN)
const effortLevels = computed(() => props.platform === 'anthropic' ? ['low', 'medium', 'high', 'xhigh', 'max'] : props.platform === 'gemini' ? ['minimal', 'low', 'medium', 'high'] : ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'])
const serviceTiers = computed(() => props.platform === 'anthropic' ? ['auto', 'standard_only'] : props.platform === 'gemini' ? [] : ['default', 'priority'])
function update(key: keyof UpstreamCacheProbeInput, value: string | number) {
  const input = { ...props.modelValue, [key]: value }
  if (key === 'speed' && value === '') delete input.speed
  emit('update:modelValue', input)
}
function updateIntervals() { emit('update:modelValue', { ...props.modelValue, intervals_ms: parseIntervals() }) }
function updateCapability(capability: string) {
  const input: UpstreamCacheProbeInput = { ...props.modelValue, version: capability === 'client_function' ? 3 : 2 }
  if (capability === 'client_function') { input.capability = capability; delete input.speed } else delete input.capability
  emit('update:modelValue', input)
}
watch(() => props.modelValue.intervals_ms, values => {
  const current = parseIntervals()
  if (current.length !== values.length || values.some((n, i) => !Object.is(n, current[i]))) intervalText.value = values.map(ms => ms / 1000).join(', ')
}, { deep: true })
</script>
