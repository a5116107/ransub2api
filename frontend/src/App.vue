<script setup lang="ts">
import { useSelfServiceOwner } from '@/composables/useSelfServiceOwner'
import { RouterView, useRouter, useRoute } from 'vue-router'
import { signedInHome } from '@/router/setupRedirect'
import { journeyOwner } from '@/router/upstreamWorkbench'
import { smartToolAllowed, smartToolVisibility } from '@/utils/smartOpsSidebar'
import { computed, onMounted, onBeforeUnmount, provide, ref, watch } from 'vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Toast from '@/components/common/Toast.vue'
import NavigationProgress from '@/components/common/NavigationProgress.vue'
import AdminComplianceDialog from '@/components/admin/AdminComplianceDialog.vue'
import { resolveRouteDocumentTitle } from '@/router/title'
import AnnouncementPopup from '@/components/common/AnnouncementPopup.vue'
import { useAppStore, useAuthStore, useSubscriptionStore, useAnnouncementStore, useAdminComplianceStore, useAdminSettingsStore, useSupportTicketStore } from '@/stores'
import { getSetupStatus } from '@/api/setup'
import { updateFavicon } from '@/utils/branding'
import { FeatureFlags, isFeatureFlagEnabled } from '@/utils/featureFlags'
import { resolveSiteBillingMode } from '@/utils/siteBillingMode'
import { lotteryAPI } from '@/api/lottery'
import { useLotteryStore } from '@/stores/lottery'

const router = useRouter()
const route = useRoute()
const appStore = useAppStore()
const authStore = useAuthStore()
const selfServiceOwner = useSelfServiceOwner()
const subscriptionStore = useSubscriptionStore()
const announcementStore = useAnnouncementStore()
const adminComplianceStore = useAdminComplianceStore()
const supportTicketStore = useSupportTicketStore()
const adminSettingsStore = useAdminSettingsStore()
provide(journeyOwner, () => authStore.isAdmin ? authStore.user?.id : undefined)
provide(smartToolVisibility, path => smartToolAllowed(path, authStore, adminSettingsStore))
let claimingLotteryInvitation = false
async function claimLotteryInvitation() {
  if (claimingLotteryInvitation || !selfServiceOwner.value) return
  try {
    if (!localStorage.getItem('lottery_invitation_pending')) return
    claimingLotteryInvitation = true
    const owner = selfServiceOwner.value
    await lotteryAPI.claimInvitation()
    if (owner !== selfServiceOwner.value) return
    localStorage.removeItem('lottery_invitation_pending')
    await useLotteryStore().refresh(true)
  } catch {
    // Keep the receipt marker for the next login or foreground retry.
  } finally { claimingLotteryInvitation = false }
}

function updateDocumentTitle() {
  const customMenuItems = [
    ...(appStore.cachedPublicSettings?.custom_menu_items ?? []),
    ...(authStore.isAdmin ? adminSettingsStore.customMenuItems : []),
  ]
  document.title = resolveRouteDocumentTitle(route, appStore.siteName, customMenuItems, {
    billingMode: resolveSiteBillingMode(appStore.cachedPublicSettings),
  })
}

// Watch for site settings changes and update favicon/title
watch(
  () => appStore.siteLogo,
  (newLogo) => {
    if (newLogo) {
      updateFavicon(newLogo)
    }
  },
  { immediate: true }
)

watch(
  [
    () => route.fullPath,
    () => route.meta.title,
    () => route.meta.titleKey,
    () => appStore.siteName,
    () => appStore.cachedPublicSettings?.custom_menu_items,
    () => appStore.cachedPublicSettings?.subscription_enabled,
    () => appStore.cachedPublicSettings?.payment_balance_disabled,
    () => authStore.isAdmin,
    () => adminSettingsStore.customMenuItems,
  ],
  updateDocumentTitle,
  { deep: true }
)

// Watch for authentication state and manage subscription data + announcements
function onVisibilityChange() {
  if (document.visibilityState === 'visible' && selfServiceOwner.value) {
    void claimLotteryInvitation()
    announcementStore.fetchAnnouncements(false, 60_000)
    supportTicketStore.refresh()
  }
}

// Public settings may arrive after login; fetch the ticket badge once they say the feature is on.
watch(
  () => appStore.cachedPublicSettings?.support_ticket_enabled,
  (enabled) => {
    if (enabled && selfServiceOwner.value) supportTicketStore.refresh(true)
  }
)

function checkAdminStatus() {
  // An unavailable status has a retry action, not a partially loaded admin page.
  void adminComplianceStore.fetchStatus().catch(() => {})
}

const adminId = computed(() => authStore.isAdmin ? authStore.user?.id : undefined)
watch(adminId, (id, previous) => {
  if (previous !== undefined) adminComplianceStore.reset()
  if (id !== undefined && !adminComplianceStore.initialized) checkAdminStatus()
}, { immediate: true })

// Wait only at entry. A later 423 must not discard a form or replay a write.
const waitingForConfirmation = ref(false)
const confirmed = computed(() => adminComplianceStore.initialized && !adminComplianceStore.shouldShow)
watch([() => route.path, adminId, confirmed], ([path, id, ready], [previous, owner]) => {
  if (ready || path !== previous || id !== owner) {
    waitingForConfirmation.value = !ready && id !== undefined &&
      !!(route.meta.requiresAdmin || route.meta.requiresAccountManagement)
  }
}, { immediate: true })

// A profile refresh can remove access without triggering a navigation guard.
const lostAccess = computed(() => (route.meta.requiresAdmin && !authStore.isAdmin) ||
  (route.meta.requiresAccountManagement && !authStore.canManageAccounts) ||
  (route.path === '/usage' && !authStore.isAuthenticated))
watch(lostAccess, denied => {
  if (denied) {
    void router.replace(authStore.isAuthenticated ? signedInHome(authStore.isAdmin, authStore.isObserver) : '/login')
  }
}, { immediate: true })

function onAdminComplianceRequired(event: Event) {
  if (!authStore.isAdmin) return
  const detail = (event as CustomEvent<Record<string, string>>).detail || {}
  adminComplianceStore.requireAcknowledgement(detail)
}

// Feature settings and permissions can change together; start one poller for this owner.
watch(
  () => selfServiceOwner.value && isFeatureFlagEnabled(FeatureFlags.subscription) ? selfServiceOwner.value : null,
  (owner, _, onCleanup) => {
    if (!owner) return
    subscriptionStore.fetchActiveSubscriptions().catch((error) => {
      console.error('Failed to preload subscriptions:', error)
    })
    subscriptionStore.startPolling()
    onCleanup(subscriptionStore.clear)
  },
  { immediate: true }
)

watch(
  selfServiceOwner,
  (owner, previous, onCleanup) => {
    if (!owner) return
    void claimLotteryInvitation()
    if (previous === undefined) {
      announcementStore.fetchAnnouncements()
    } else {
      const timer = setTimeout(() => announcementStore.fetchAnnouncements(true), 3000)
      onCleanup(() => clearTimeout(timer))
    }

    // A stationary tab still needs scheduled notices. The store owns the throttle.
    const refresh = setInterval(() => {
      if (document.visibilityState === 'visible') void announcementStore.fetchAnnouncements()
    }, 60_000)
    supportTicketStore.refresh(true)
    document.addEventListener('visibilitychange', onVisibilityChange)
    onCleanup(() => {
      clearInterval(refresh)
      announcementStore.reset()
      supportTicketStore.reset()
      document.removeEventListener('visibilitychange', onVisibilityChange)
    })
  },
  { immediate: true }
)

// Route change trigger (throttled by store)
const removeAfterEach = router.afterEach(() => {
  if (selfServiceOwner.value) {
    announcementStore.fetchAnnouncements()
    supportTicketStore.refresh()
  }
})

onBeforeUnmount(() => {
  removeAfterEach()
  window.removeEventListener('admin-compliance-required', onAdminComplianceRequired)
})

onMounted(async () => {
  window.addEventListener('admin-compliance-required', onAdminComplianceRequired)

  // Check if setup is needed
  try {
    const status = await getSetupStatus()
    if (status.needs_setup && route.path !== '/setup') {
      router.replace('/setup')
      return
    }
  } catch {
    // If setup endpoint fails, assume normal mode and continue
  }

  // Load public settings into appStore (will be cached for other components)
  await appStore.fetchPublicSettings()

  // Re-resolve document title now that site settings are available
  updateDocumentTitle()
})
</script>

<template>
  <NavigationProgress />
  <RouterView v-if="!lostAccess && !waitingForConfirmation" :key="route.meta.requiresAccountManagement ? adminId : undefined" />
  <EmptyState v-else-if="!lostAccess && !adminComplianceStore.initialized"
    :title="adminComplianceStore.loading ? $t('common.loading') : $t('adminCompliance.statusFailed')"
    :action-text="adminComplianceStore.loading ? undefined : $t('common.tryAgain')"
    :action-icon="false" @action="checkAdminStatus" />
  <Toast />
  <AnnouncementPopup v-if="selfServiceOwner" />
  <AdminComplianceDialog />
</template>
