import { inject, nextTick, type InjectionKey } from 'vue'
import { routerKey, type LocationQuery, type LocationQueryValue } from 'vue-router'

export const UPSTREAM_WORKBENCH_PATH = '/admin/upstream-overview'
export const upstreamWorkbenchViews = ['overview', 'products', 'inventory', 'issues', 'diagnostics', 'configuration', 'all'] as const
export type UpstreamWorkbenchView = typeof upstreamWorkbenchViews[number]

export function upstreamWorkbenchView(value: LocationQueryValue | LocationQueryValue[] | undefined): UpstreamWorkbenchView {
  return upstreamWorkbenchViews.find(view => view === value) ?? 'overview'
}

export function channelConfigurationLocation(to: { query: LocationQuery; hash: string }, panel?: 'channels' | 'profit' | 'accounts') {
  return { path: UPSTREAM_WORKBENCH_PATH, query: { ...to.query, view: 'configuration', ...(panel ? { panel } : {}) }, hash: to.hash }
}

export function accountLocation(accountId: number, groupId?: number | null) {
  return `/admin/accounts?account_id=${accountId}${groupId ? `&group_id=${groupId}` : ''}`
}

export function positiveRouteID(value: LocationQueryValue | LocationQueryValue[] | undefined) {
  return typeof value === 'string' && /^[1-9]\d*$/.test(value) && Number.isSafeInteger(Number(value)) ? Number(value) : null
}

export const journeyOwner: InjectionKey<() => number | undefined> = Symbol('journeyOwner')

function plainClick(event: MouseEvent) {
  return !event.defaultPrevented && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey
}

// Store only presentation state on the originating history entry. Navigation always
// targets a known route, never a return URL supplied in the query string.
export function useAccountJourney() {
  const router = inject(routerKey, undefined)
  const history = router?.options.history
  const owner = inject(journeyOwner, () => undefined)
  function remember(position: { product?: number; account?: number; page?: number; cause?: string; search?: string;
    source?: number; site?: number; sitePage?: number; platform?: string; problems?: boolean; plan?: number; detail?: string }) {
    // Save only short display filters, not arbitrary text, URLs or pasted credentials.
    const { search, ...fields } = position
    const safeSearch = search && /^[\p{L}\p{N} #.·_-]{1,60}$/u.test(search) && !/(?:sk-|bearer|[a-z0-9_-]{24})/i.test(search) ? search : ''
    if (history) history.replace(history.location, { ...history.state, supplyPosition: { ...fields, search: safeSearch, owner: owner() } })
  }
  function position() {
    const value = history?.state.supplyPosition
    return value && typeof value === 'object' && !Array.isArray(value) && value.owner === owner() ? value : null
  }
  function visit(event: MouseEvent, account: number, group: number | null | undefined, from: Parameters<typeof remember>[0]) {
    if (!router || !plainClick(event)) return
    event.preventDefault()
    if (fromAccount(account)) {
      router.back()
      return
    }
    remember({ ...from, account })
    const { path, query } = router.resolve(accountLocation(account, group))
    void router.push({ path, query, state: { fromOperations: true, accountOwner: owner() } })
  }
  function openTool(event: MouseEvent, account: number, tool: 'quality' | 'channel' | 'product', group?: number) {
    if (!router || !plainClick(event)) return
    const target = event.currentTarget
    if (!(target instanceof HTMLAnchorElement)) return
    const href = target.getAttribute('href')
    const paths = { quality: '/admin/account-quality', channel: '/admin/upstream-channels', product: UPSTREAM_WORKBENCH_PATH }
    if (!href?.startsWith(`${paths[tool]}?`)) return
    const { path, query } = router.resolve(href)
    const product = positiveRouteID(query.product_id), plan = positiveRouteID(query.plan_id)
    if (tool === 'product' ? !product || query.view !== 'products' : positiveRouteID(query.account_id) !== account) return
    event.preventDefault()
    remember({ account, detail: tool, product: product ?? undefined, plan: plan ?? undefined, source: group })
    void router.push({ path, query, state: { accountOrigin: account, accountOwner: owner() } })
  }
  function fromAccount(account: number) {
    return history?.state.accountOrigin === account && history.state.accountOwner === owner()
  }
  function hasOrigin() {
    return history?.state.fromOperations === true && history.state.accountOwner === owner()
  }
  return { remember, position, visit, openTool, fromAccount, hasOrigin }
}

export async function focusAccountLink(id: string) {
  await nextTick()
  const link = document.getElementById(id)
  if (!link) return
  for (let node = link.parentElement; node; node = node.parentElement) {
    if (node instanceof HTMLDetailsElement) node.open = true
  }
  link.focus({ preventScroll: true })
  link.scrollIntoView?.({ block: 'center' })
}

// Legacy paths remain preference keys and deep links, not parallel pages.
export function isWorkbenchMenuActive(path: string, current: { path: string; query: LocationQuery }): boolean {
  if (current.path !== UPSTREAM_WORKBENCH_PATH) return current.path === path
  if (upstreamWorkbenchView(current.query.view) === 'configuration') return path === '/admin/channel-config'
  return path === UPSTREAM_WORKBENCH_PATH
}
