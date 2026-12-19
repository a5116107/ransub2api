<template>
  <div v-if="page.pages > 1" class="flex flex-wrap items-center gap-2">
    <button class="btn btn-secondary" :disabled="busy || page.page <= 1" @click="$emit('load', page.page - 1)">{{ t('teams.previous') }}</button>
    <span>{{ page.page }} / {{ page.pages }}</span>
    <button class="btn btn-secondary" :disabled="busy || page.page >= page.pages" @click="$emit('load', page.page + 1)">{{ t('teams.next') }}</button>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
defineProps<{ page: { page: number; pages: number }; busy: boolean }>()
defineEmits<{ load: [page: number] }>()
const { t } = useI18n()
</script>
