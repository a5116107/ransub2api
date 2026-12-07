import type { UpstreamKeyCapacity } from '@/api/admin/priorityScheduling'

// Shared by diagnostics and saved-product reads. Neither view reserves slots.
export function upstreamKeyCapacityLabel(value: UpstreamKeyCapacity | undefined, t: (key: string, params?: Record<string, unknown>) => string, stale = false): string {
  if (stale) return t('priorityScheduling.sharedKey.stale')
  if (value?.version === 1) {
    const observed = !!value.observed_at && Number.isFinite(Date.parse(value.observed_at))
    if (value.state === 'not_limited' && value.limit == null && value.in_use == null && value.remaining == null &&
      (value.source === 'configuration' && value.revision === 0 && value.reason === 'not_configured' ||
        value.source === 'redis' && value.revision > 0 && observed && value.reason === 'no_shared_limit')) {
      return t('priorityScheduling.sharedKey.notLimited')
    }
    const { limit, in_use: used, remaining } = value
    if (value.source === 'redis' && Number.isSafeInteger(value.revision) && value.revision > 0 && observed &&
      Number.isSafeInteger(limit) && limit! > 0 && limit! <= 1000000 && Number.isSafeInteger(used) && used! >= 0 &&
      Number.isSafeInteger(remaining) && remaining === Math.max(0, limit! - used!) &&
      (value.state === 'full' && value.reason === 'capacity_full' && remaining === 0 ||
        value.state === 'available' && value.reason === 'capacity_observed' && remaining > 0)) {
      const pool = Number.isSafeInteger(value.pool) && value.pool! > 0 ? `#${value.pool}` : '—'
      return t(`priorityScheduling.sharedKey.${value.state === 'full' ? 'full' : 'observed'}`, { pool, used, limit })
    }
  }
  return t('priorityScheduling.sharedKey.unknown')
}
