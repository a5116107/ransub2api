import { ref } from 'vue'
import type { AccountTestUpstreamEvidence } from '@/types/accountTestEvidence'

// Keep the server's diagnostic identifier limits. Never render a URL, raw
// response, header or arbitrary object from a diagnostic event.
function identifier(value: unknown) {
  return typeof value === 'string' && /^[A-Za-z0-9_.:/-]{1,160}$/.test(value) && !value.includes('://') ? value : undefined
}

export interface AccountTestMetric {
  start_ms?: number
  end_ms?: number
  duration_ms?: number
  segments?: number
  reason?: string
}
export interface AccountTestTiming {
  version: number
  started_at: string
  finished_at?: string
  total_ms?: number
  outcome: string
  mode: string
  connection: AccountTestMetric
  response_headers: AccountTestMetric
  first_content: AccountTestMetric
  stream_output: AccountTestMetric
  local_processing: AccountTestMetric
}
export type AccountTestDelivery = 'idle' | 'running' | 'finished' | 'legacy' | 'incomplete' | 'canceled' | 'error'

export function useAccountTestTiming() {
  const timing = ref<AccountTestTiming | null>(null)
  const evidence = ref<AccountTestUpstreamEvidence | null>(null)
  const delivery = ref<AccountTestDelivery>('idle')
  let terminal = false
  function reset() { timing.value = null; evidence.value = null; delivery.value = 'idle'; terminal = false }
  function begin() { reset(); delivery.value = 'running' }
  function accept(event: {
    type: string; timing?: AccountTestTiming; upstream_status?: unknown; upstream_model?: unknown
    request_id?: unknown; upstream_error_code?: unknown
  }) {
    // The server can still send final measurements after the business result.
    if (terminal && event.type !== 'timing') return false
    if (event.type === 'upstream_response') {
      const status = event.upstream_status
      evidence.value = typeof status === 'number' && Number.isInteger(status) && status >= 100 && status <= 599
        ? { status, model: identifier(event.upstream_model), requestId: identifier(event.request_id), errorCode: identifier(event.upstream_error_code) }
        : null
    }
    // Only timing fields consumed by the dedicated panel enter its view model.
    if (event.type === 'timing' && event.timing?.version === 1) timing.value = event.timing
    if (event.type === 'test_complete' || event.type === 'error') terminal = true
    return true
  }
  function finish() {
    if (delivery.value !== 'running') return
    delivery.value = timing.value?.finished_at ? 'finished' : terminal && !timing.value ? 'legacy' : 'incomplete'
  }
  function cancel() { if (delivery.value === 'running') delivery.value = timing.value?.finished_at ? 'finished' : 'canceled' }
  function fail() { if (delivery.value === 'running') delivery.value = timing.value?.finished_at ? 'finished' : 'error' }
  return { timing, evidence, delivery, reset, begin, accept, finish, cancel, fail }
}
