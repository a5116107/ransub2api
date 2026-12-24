<template>
  <nav v-if="authStore.isAdmin && (items.length || current)" :aria-label="t('accountOps.smartTitle')" class="mb-4 min-w-0 text-sm">
    <div class="flex flex-wrap items-baseline gap-3">
      <span v-if="current" class="font-medium">{{ t(current.label) }}</span>
      <details v-if="items.length" class="min-w-0">
        <summary class="cursor-pointer py-1 text-primary-700 dark:text-primary-300">{{ t('upstreamOps.workbench.moreTools') }}</summary>
        <div class="mt-2 flex flex-wrap gap-2">
          <div v-for="item in items" :key="item.path" class="flex items-center">
            <RouterLink
              :to="item.path"
              :aria-current="current === item ? 'page' : undefined"
              class="rounded-lg px-3 py-2 hover:bg-gray-100 dark:hover:bg-dark-800"
              :class="{ 'font-medium text-primary-700 dark:text-primary-300': current === item }"
            >{{ t(item.label) }}</RouterLink>
            <NewFeatureBadge v-if="item.noticeId" :notice-id="item.noticeId" :user-id="authStore.user?.id" class="mx-1" />
          </div>
        </div>
      </details>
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
import { smartToolEnabled, useSmartToolVisibility } from '@/utils/smartOpsSidebar'
import { SMART_OPS_MENU_ITEMS } from '@/constants/smartOpsMenu'
import { isWorkbenchMenuActive } from '@/router/upstreamWorkbench'
const { t } = useI18n(), route = useRoute(), adminSettingsStore = useAdminSettingsStore()
const authStore = useAuthStore()
const visible = useSmartToolVisibility()
const enabled = computed(() => SMART_OPS_MENU_ITEMS.filter(item => smartToolEnabled(item.path, authStore, adminSettingsStore)))
const current = computed(() => enabled.value.find(item => isWorkbenchMenuActive(item.path, route)))
const items = computed(() => enabled.value.filter(item => visible(item.path)))
</script>
