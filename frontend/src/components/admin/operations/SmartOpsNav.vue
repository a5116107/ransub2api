<template>
  <nav :aria-label="t('accountOps.smartTitle')" class="mb-5 flex w-fit flex-wrap gap-1 rounded-xl border border-gray-200/70 bg-white/80 p-1 shadow-sm dark:border-dark-700 dark:bg-dark-900">
    <div v-for="item in items" :key="item.path" class="flex items-center">
      <RouterLink :to="item.path" class="rounded-lg px-4 py-2 text-sm transition-colors" :class="[isWorkbenchMenuActive(item.path, route) ? 'bg-gray-900 font-medium text-white dark:bg-gray-100 dark:text-gray-900' : 'text-gray-500 hover:bg-gray-100 dark:hover:bg-dark-800']"><span :aria-current="isWorkbenchMenuActive(item.path, route) ? 'page' : undefined">{{ t(item.label) }}</span></RouterLink>
      <NewFeatureBadge v-if="item.noticeId" :notice-id="item.noticeId" :user-id="authStore.user?.id" class="mx-1" />
    </div>
  </nav>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { useAdminSettingsStore } from '@/stores/adminSettings'
import { useAuthStore } from '@/stores/auth'
import NewFeatureBadge from '@/components/common/NewFeatureBadge.vue'
import { SMART_OPS_MENU_ITEMS } from '@/constants/smartOpsMenu'
import { isWorkbenchMenuActive } from '@/router/upstreamWorkbench'
const { t } = useI18n(), route = useRoute(), adminSettingsStore = useAdminSettingsStore()
const authStore = useAuthStore()
const items = computed(() => SMART_OPS_MENU_ITEMS.filter(item =>
  (item.path !== '/admin/oauth-apps' || (authStore.isAdmin && !authStore.isSimpleMode)) &&
  (!['/admin/qqbot/overview', '/admin/ai-ops', '/admin/load-balancer'].includes(item.path) || authStore.isAdmin) &&
  (item.path !== '/admin/request-captures' || adminSettingsStore.requestCaptureEnabled)
))
</script>
