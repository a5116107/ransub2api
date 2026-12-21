import { inject, type InjectionKey } from 'vue'

// The app supplies live site preferences to nested operations panels. Standalone
// panels have no site shell; route authorization always remains independent.
export const smartToolVisibility: InjectionKey<(path: string) => boolean> = Symbol('smartToolVisibility')
export const useSmartToolVisibility = () => inject(smartToolVisibility, () => true)

export function smartToolAllowed(path: string, auth: { isAdmin: boolean; isSimpleMode: boolean }, settings: {
  smartOpsHiddenMenuItems: readonly string[]; requestCaptureEnabled: boolean
}) {
  return auth.isAdmin && !settings.smartOpsHiddenMenuItems.includes(path) &&
    (path !== '/admin/request-captures' || settings.requestCaptureEnabled) &&
    (path !== '/admin/lottery' || !auth.isSimpleMode)
}

interface SidebarEntry {
  path: string
  children?: SidebarEntry[]
}

// Apply presentation preferences after feature gates so showing an entry never
// overrides its feature's enablement conditions. Other menu groups are untouched.
export function filterSmartOpsSidebar<T extends SidebarEntry>(items: T[], hiddenPaths: readonly string[]): T[] {
  return items.flatMap(item => {
    if (item.path !== '/admin/smart-ops' || !item.children) return [item]
    const children = item.children.filter(child => !hiddenPaths.includes(child.path))
    return children.length ? [{ ...item, children }] : []
  })
}
