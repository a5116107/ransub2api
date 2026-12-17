import { NEW_FEATURE_NOTICES } from './newFeatureNotices'

interface SmartOpsMenuItem {
  path: string
  label: string
  noticeId?: string
}

export const SMART_OPS_MENU_ITEMS: readonly SmartOpsMenuItem[] = [
  { path: '/admin/lottery', label: 'lottery.adminTitle' },
  { path: '/admin/auto-config', label: 'autoConfig.title', noticeId: NEW_FEATURE_NOTICES.oauthInitialModelSelection },
  { path: '/admin/priority-scheduling', label: 'priorityScheduling.title' },
  { path: '/admin/qqbot/overview', label: 'qqbot.title', noticeId: NEW_FEATURE_NOTICES.qqCommunity },
  { path: '/admin/upstream-overview', label: 'upstreamOps.overviewTitle' },
  { path: '/admin/channel-config', label: 'channelConfig.title', noticeId: NEW_FEATURE_NOTICES.channelConfig },
  { path: '/admin/account-quality', label: 'qualityOps.title', noticeId: NEW_FEATURE_NOTICES.qualityRetestRest },
  { path: '/admin/controlled-experiments', label: 'controlledExperiments.title' },
  { path: '/admin/token-guard', label: 'tokenGuard.title' }, { path: '/admin/token-guard-v2', label: 'tokenGuardV2.title' },
  { path: '/admin/pelican-tests', label: 'pelicanTests.title' },
  { path: '/admin/group-cache-tests', label: 'admin.groupCacheTest.title' },
  { path: '/admin/request-captures', label: 'admin.requestCapture.title' },
  { path: '/admin/ai-ops', label: 'aiOps.title', noticeId: NEW_FEATURE_NOTICES.aiOpsCodex },
  { path: '/admin/harvest-flow', label: 'nav.harvestFlow' },
  { path: '/admin/oauth-apps', label: 'apps.title', noticeId: NEW_FEATURE_NOTICES.oauthApplications },
  { path: '/admin/load-balancer', label: 'loadBalancer.title', noticeId: NEW_FEATURE_NOTICES.loadBalancer },
]

// Used only when no visibility preferences are saved; an explicit [] shows all entries.
export const DEFAULT_SMART_OPS_HIDDEN_MENU_ITEMS: readonly string[] = [
  '/admin/lottery',
  '/admin/qqbot/overview',
  '/admin/controlled-experiments',
  '/admin/token-guard',
  '/admin/harvest-flow',
  '/admin/group-cache-tests',
  '/admin/request-captures',
  '/admin/oauth-apps',
]
