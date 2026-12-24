<template>
  <div class="space-y-2">
    <label>{{ t('teams.issued') }}<input readonly :value="value" data-testid="issued" class="input mt-1 w-full" @focus="selectKey" /></label>
    <button class="btn btn-secondary" data-testid="hide-key" @click="$emit('close')">{{ t('common.close') }}</button>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
defineProps<{ value: string }>()
defineEmits<{ close: [] }>()
const { t } = useI18n()
function selectKey(event: Event) {
  (event.target as HTMLInputElement).select()
}
</script>
