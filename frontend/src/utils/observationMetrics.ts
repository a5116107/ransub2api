import type { RawCacheStats } from '@/types'
import type { UpstreamAttemptCacheMetrics, UpstreamRawCache, UpstreamRawCacheMetrics, UpstreamWaitMetric, UpstreamWaitSet } from '@/api/admin/upstreamOperations'

// Go emits zoned RFC3339, sometimes with nanoseconds. Date.parse alone also
// accepts bare numbers, the zero time and dates rolled into the next month.
export function isObservationTime(value: unknown): value is string {
  if (typeof value !== 'string' || !/^[1-9]\d{3}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.test(value)) return false
  const date = value.slice(0, 10)
  return Number.isFinite(Date.parse(value)) && new Date(date).toISOString().startsWith(date)
}

const count = (n: unknown): n is number => Number.isSafeInteger(n) && (n as number) >= 0
const rate = (n: unknown): n is number => typeof n === 'number' && n >= 0 && n <= 1

// PostgreSQL numeric and Go float division can differ slightly. Never blur the
// boundaries between no denominator, a measured zero, partial and complete.
export function matchesRatio(n: unknown, numerator: number, denominator: number) {
  if (denominator === 0) return n === null
  const expected = numerator / denominator
  if (expected === 0 || expected === 1) return n === expected
  return typeof n === 'number' && n > 0 && (expected > 1 || n < 1) && Math.abs(n - expected) <= 1e-9 * expected
}

export function observationPercent(value: number | null | undefined, unknown = '—', digits: 1 | 2 = 1) {
  if (!rate(value)) return unknown
  const scale = 10 ** digits
  if (value > 0 && value < 1 / (100 * scale)) return `<${1 / scale}%`
  const units = value === 1 ? 100 * scale : Math.min(100 * scale - 1, Math.floor((value + Number.EPSILON) * 100 * scale))
  return `${(units / scale).toFixed(digits)}%`
}

// Observed input includes cache reads. Each miss contributes at least one
// unread token; each hit consumes at least one read. Never use billed buckets.
function validCache(c: Pick<RawCacheStats, 'coverage' | 'input_tokens' | 'read_tokens' | 'token_read_rate'>,
  total: number, observed: number, unknown: number, hits: number, hitRate: number | null) {
  const { input_tokens: input, read_tokens: read } = c
  return [total, observed, unknown, hits, input, read].every(count) && observed + unknown === total &&
    hits <= observed && hits <= read && (hits > 0 || read === 0) && input - read >= observed - hits &&
    (observed > 0 || input === 0) && matchesRatio(c.coverage, observed, total) &&
    matchesRatio(hitRate, hits, observed) && matchesRatio(c.token_read_rate, read, input)
}

export function validAttemptCache(c: UpstreamAttemptCacheMetrics | undefined, attempts: number): c is UpstreamAttemptCacheMetrics {
  return c?.version === 1 && c.source === 'canonical_physical_attempt_cache_reports' && c.attempts === attempts &&
    validCache(c, attempts, c.observed_attempts, c.unknown_attempts, c.hit_attempts, c.attempt_hit_rate) &&
    (c.latest_sample_at === null || (c.observed_attempts > 0 && isObservationTime(c.latest_sample_at)))
}

function requestCache<T extends RawCacheStats | UpstreamRawCacheMetrics>(c: T, total: number, sourceValid = true) {
  const { observed_requests: observed, unknown_requests: unknown, hit_requests: hits } = c
  const valid = sourceValid && validCache(c, total, observed, unknown, hits, c.request_hit_rate)
  // An explicit 0 reports out of N still proves zero coverage, even if stale
  // hit counters or timestamps make the rest of the response unusable.
  const status = !valid ? 'unknown' : !total ? 'empty' : !observed ? 'unknown' : unknown ? 'partial' : 'observed'
  return { status, counts: valid ? c : null, read: valid ? c.token_read_rate : null, hit: valid ? c.request_hit_rate : null,
    coverage: valid || (count(total) && total > 0 && observed === 0 && c.coverage === 0) ? c.coverage : null }
}

export function personalCache(c?: RawCacheStats, requests?: number) {
  if (!c || !count(c.total_requests) || (requests !== undefined && requests !== c.total_requests)) return null
  // Older summaries have ratios but none of the detail counters. Don't turn
  // incomplete current reports into this fallback, or fabricate sample counts.
  if (c.unknown_requests === undefined && c.hit_requests === undefined && c.input_tokens === undefined && c.read_tokens === undefined &&
      count(c.observed_requests) && c.observed_requests > 0 && c.observed_requests <= c.total_requests &&
      matchesRatio(c.coverage, c.observed_requests, c.total_requests) && rate(c.request_hit_rate) && rate(c.token_read_rate) &&
      matchesRatio(c.request_hit_rate, Math.round(c.request_hit_rate * c.observed_requests), c.observed_requests) &&
      (c.request_hit_rate === 0) === (c.token_read_rate === 0) && (c.token_read_rate !== 1 || c.request_hit_rate === 1)) {
    return { status: 'summaryOnly', counts: null, read: c.token_read_rate, hit: c.request_hit_rate, coverage: c.coverage }
  }
  return requestCache(c, c.total_requests)
}

export function isFinalCache(data?: UpstreamRawCache | null): data is UpstreamRawCache {
  return !!data && (data.source === undefined || data.source === 'canonical_final_transport_cache_reports') &&
    Array.isArray(data.rows) && data.rows.every(row => row && typeof row === 'object' && !Array.isArray(row))
}

export function finalCache(c?: UpstreamRawCacheMetrics, legacyLine = false) {
  if (!c) return null
  // The old line card received only a read share. Never downgrade malformed
  // counters or a current report to a plausible-looking historical value.
  if (legacyLine && rate(c.token_read_rate) && [c.requests, c.observed_requests, c.unknown_requests,
    c.unattributed_requests, c.hit_requests, c.input_tokens, c.read_tokens, c.coverage, c.request_hit_rate,
    c.latest_sample_at].every(value => value === undefined)) {
    return { status: 'summaryOnly', counts: null, read: c.token_read_rate, hit: null, coverage: null }
  }
  const sourceValid = count(c.unattributed_requests) && c.unattributed_requests <= c.unknown_requests &&
    (c.latest_sample_at === null || (c.observed_requests > 0 && isObservationTime(c.latest_sample_at)))
  return requestCache(c, c.requests, sourceValid)
}

export function waitSourceMatches(waits: UpstreamWaitSet | undefined, transport: string | null | undefined, scope: 'cache' | 'attempts'): waits is UpstreamWaitSet {
  if (waits?.version !== 1) return false
  if (transport === 'ws_turn') return waits.source === 'canonical_physical_ws_turn_generation_start'
  return transport === 'http' && waits.source === (scope === 'cache' ? 'canonical_final_physical_http_attempt' : 'canonical_physical_http_attempt')
}

export function validWait(m?: UpstreamWaitMetric): m is UpstreamWaitMetric {
  if (!m || !count(m.samples) || !count(m.unknown_samples)) return false
  const total = m.samples + m.unknown_samples
  return count(total) && matchesRatio(m.coverage, m.samples, total) && (m.samples === 0
    ? m.mean_ms === null && m.latest_sample_at === null
    : typeof m.mean_ms === 'number' && Number.isFinite(m.mean_ms) && m.mean_ms >= 0 && (m.latest_sample_at === null || isObservationTime(m.latest_sample_at)))
}
