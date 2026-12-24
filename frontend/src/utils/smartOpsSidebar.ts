import { inject, type InjectionKey } from 'vue'

// The app supplies live site preferences to nested operations panels. Standalone
// panels have no site shell; route authorization always remains independent.
export const smartToolVisibility: InjectionKey<(path: string) => boolean> = Symbol('smartToolVisibility')
export const useSmartToolVisibility = () => inject(smartToolVisibility, () => true)

interface SmartToolAuth { isAdmin: boolean; isSimpleMode: boolean }
interface SmartToolSettings { requestCaptureEnabled: boolean }

export function smartToolEnabled(path: string, auth: SmartToolAuth, settings: SmartToolSettings) {
  return auth.isAdmin &&
    (path !== '/admin/request-captures' || settings.requestCaptureEnabled) &&
    (!auth.isSimpleMode || (path !== '/admin/lottery' && path !== '/admin/oauth-apps'))
}

export function smartToolAllowed(path: string, auth: SmartToolAuth, settings: SmartToolSettings & {
  smartOpsHiddenMenuItems: readonly string[]
}) {
  return smartToolEnabled(path, auth, settings) && !settings.smartOpsHiddenMenuItems.includes(path)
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
