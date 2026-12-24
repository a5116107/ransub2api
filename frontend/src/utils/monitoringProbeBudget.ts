import { isObservationTime } from './observationMetrics'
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

export function readProbeDeferral(value?: MonitoringProbeBudgetDeferral | null) {
  const known = value && scopesByReason.get(value.reason)?.includes(value.scope)
  const pluginUnmetered = known && value.reason === 'plugin_metering_unavailable'
  return {
    pluginUnmetered,
    scope: known ? value.scope : 'unknown',
    reasonKey: pluginUnmetered ? 'modelTrace.pluginMeteringReason' : known ? `admin.settings.upstreamBillingProbe.budget.${value.reason}` : undefined,
    retryAt: known && !pluginUnmetered && isObservationTime(value.retry_at) ? value.retry_at : undefined,
  }
}
