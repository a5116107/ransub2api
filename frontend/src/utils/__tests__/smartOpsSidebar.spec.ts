import { describe, expect, it } from 'vitest'
import { filterSmartOpsSidebar, smartToolEnabled } from '../smartOpsSidebar'
import { DEFAULT_SMART_OPS_HIDDEN_MENU_ITEMS, SMART_OPS_MENU_ITEMS } from '@/constants/smartOpsMenu'

const smartOps = { path: '/admin/smart-ops', children: [{ path: '/admin/channel-config' }, { path: '/admin/group-cache-tests' }, { path: '/admin/qqbot/overview' }] }
const settings = { path: '/admin/settings' }
describe('smart operations sidebar visibility', () => {
  it('matches the nine actual sidebar defaults when preferences are absent', () => {
    const allEntries = { path: '/admin/smart-ops', children: SMART_OPS_MENU_ITEMS.map(item => ({ ...item })) }
    const visible = filterSmartOpsSidebar([allEntries], DEFAULT_SMART_OPS_HIDDEN_MENU_ITEMS)
    expect(visible[0]?.children?.map(item => item.path)).toEqual([
      '/admin/auto-config',
      '/admin/priority-scheduling',
      '/admin/upstream-overview',
      '/admin/channel-config',
      '/admin/account-quality',
      '/admin/token-guard-v2',
      '/admin/pelican-tests',
      '/admin/ai-ops',
      '/admin/load-balancer',
    ])
  })
  it('gates entries by role, simple mode and capture switch before site preferences', () => {
    const admin = { isAdmin: true, isSimpleMode: false }
    const enabled = { requestCaptureEnabled: true }
    const paths = SMART_OPS_MENU_ITEMS.map(item => item.path)
    expect(paths.filter(path => smartToolEnabled(path, { ...admin, isAdmin: false }, enabled))).toEqual([])
    expect(paths.filter(path => !smartToolEnabled(path, { ...admin, isSimpleMode: true }, enabled)))
      .toEqual(['/admin/lottery', '/admin/oauth-apps'])
    expect(paths.filter(path => !smartToolEnabled(path, admin, { requestCaptureEnabled: false })))
      .toEqual(['/admin/request-captures'])
    expect(paths.every(path => smartToolEnabled(path, admin, enabled))).toBe(true)
  })
  it('honors an explicit show-all preference and hides only the chosen children', () => {
    expect(filterSmartOpsSidebar([smartOps, settings], [])).toEqual([smartOps, settings])
    expect(filterSmartOpsSidebar([smartOps, settings], ['/admin/channel-config', '/admin/settings'])).toEqual([
      { ...smartOps, children: [{ path: '/admin/group-cache-tests' }, { path: '/admin/qqbot/overview' }] }, settings,
    ])
    expect(smartOps.children).toHaveLength(3)
  })
  it('removes an empty group and restores it when preferences are cleared', () => {
    expect(filterSmartOpsSidebar([smartOps, settings], smartOps.children.map(item => item.path))).toEqual([settings])
    expect(filterSmartOpsSidebar([smartOps, settings], [])).toEqual([smartOps, settings])
  })
  it('does not resurrect feature-gated entries when all menus are selected', () => {
    const gated = { ...smartOps, children: [] }
    expect(filterSmartOpsSidebar([gated, settings], [])).toEqual([settings])
    expect(filterSmartOpsSidebar([smartOps], ['/admin/future-entry'])).toEqual([smartOps])
  })
})
