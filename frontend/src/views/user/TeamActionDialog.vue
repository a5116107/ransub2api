<template>
  <BaseDialog :show="true" :title="title" width="narrow" @close="emit('cancel')">
    <form class="space-y-4" @submit.prevent="submit">
      <p class="break-words text-sm">{{ message }}</p>
      <label class="block">{{ t('teams.password') }}
        <input v-model="password" data-testid="team-password" type="password" autocomplete="current-password" required class="input mt-1 w-full" />
      </label>
      <label class="block">{{ t('teams.code') }}
        <input v-model.trim="code" data-testid="team-code" inputmode="numeric" autocomplete="one-time-code" class="input mt-1 w-full" />
      </label>
      <div class="flex flex-wrap justify-end gap-3">
        <button class="btn btn-secondary" type="button" @click="emit('cancel')">{{ t('common.cancel') }}</button>
        <button class="btn btn-primary" data-testid="team-confirm" :disabled="!password">{{ t('common.confirm') }}</button>
      </div>
    </form>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import type { TeamVerification } from '@/api/teams'

defineProps<{ title: string; message: string }>()
const emit = defineEmits<{ cancel: []; confirm: [proof: TeamVerification] }>()
const { t } = useI18n()
const password = ref('')
const code = ref('')
function submit() {
  if (!password.value) return
  emit('confirm', { password: password.value, ...(code.value ? { verification: { code: code.value } } : {}) })
  password.value = code.value = ''
}
</script>
