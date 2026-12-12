import type { LocationQuery, LocationQueryValue } from 'vue-router'

export const UPSTREAM_WORKBENCH_PATH = '/admin/upstream-overview'
export const upstreamWorkbenchViews = ['all', 'overview', 'inventory', 'products', 'issues', 'diagnostics', 'configuration'] as const
export type UpstreamWorkbenchView = typeof upstreamWorkbenchViews[number]

export function upstreamWorkbenchView(value: LocationQueryValue | LocationQueryValue[] | undefined): UpstreamWorkbenchView {
  return upstreamWorkbenchViews.find(view => view === value) ?? 'all'
}

export function channelConfigurationLocation(to: { query: LocationQuery; hash: string }, panel?: 'channels' | 'profit' | 'accounts') {
  return { path: UPSTREAM_WORKBENCH_PATH, query: { ...to.query, view: 'configuration', ...(panel ? { panel } : {}) }, hash: to.hash }
}

// Legacy paths remain preference keys and deep links, not parallel pages.
export function isWorkbenchMenuActive(path: string, current: { path: string; query: LocationQuery }): boolean {
  if (current.path !== UPSTREAM_WORKBENCH_PATH) return current.path === path
  if (upstreamWorkbenchView(current.query.view) === 'configuration') return path === '/admin/channel-config'
  return path === UPSTREAM_WORKBENCH_PATH
}
