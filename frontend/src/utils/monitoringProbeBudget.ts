import type { MonitoringProbeBudgetDeferral } from '@/types/monitoringProbeBudget'

const windows = ['global_minute', 'global_day', 'site_minute', 'key_minute']
const scopesByReason = new Map<string, string[]>([
  ['request_limit', windows],
  ['token_limit', windows],
  ['recovery_reserve', ['global_minute', 'global_day', 'global']],
  ['concurrency_limit', ['global', 'site', 'key']],
  ['budget_unavailable', ['system']],
  ['plugin_metering_unavailable', ['plugin']],
])

// Go emits zoned RFC3339, sometimes with nanoseconds. Date.parse alone also
// accepts bare numbers, the zero time and dates rolled into the next month.
export function isProbeTimestamp(value: unknown): value is string {
  if (typeof value !== 'string' || !/^[1-9]\d{3}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.test(value)) return false
  const date = value.slice(0, 10)
  return Number.isFinite(Date.parse(value)) && new Date(date).toISOString().startsWith(date)
}

export function readProbeDeferral(value?: MonitoringProbeBudgetDeferral | null) {
  const known = value && scopesByReason.get(value.reason)?.includes(value.scope)
  const pluginUnmetered = known && value.reason === 'plugin_metering_unavailable'
  return {
    pluginUnmetered,
    scope: known ? value.scope : 'unknown',
    reasonKey: pluginUnmetered ? 'modelTrace.pluginMeteringReason' : known ? `admin.settings.upstreamBillingProbe.budget.${value.reason}` : undefined,
    retryAt: known && !pluginUnmetered && isProbeTimestamp(value.retry_at) ? value.retry_at : undefined,
  }
}
