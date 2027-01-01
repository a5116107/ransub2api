import { computed } from 'vue'
import { useAppStore, useAuthStore } from '@/stores'

// The observer's own usage is a separate read-only surface, not customer self-service.
export function useSelfServiceOwner() {
  const auth = useAuthStore()
  const app = useAppStore()
  return computed(() => {
    if (!auth.isAuthenticated) return null
    if (!auth.isAdmin && (!app.publicSettingsLoaded || app.backendModeEnabled)) return null
    return auth.user?.id ?? null
  })
}
