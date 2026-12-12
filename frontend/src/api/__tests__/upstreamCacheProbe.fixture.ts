import type { UpstreamCacheProbeRun } from '@/api/admin/upstreamCacheProbe'

export function upstreamCacheResult(): UpstreamCacheProbeRun {
  const at = new Date().toISOString()
  return {
    version: 1, account_id: 7, settings: { model: 'public-model', intervals_ms: [1000, 3000], prefix_blocks: 48, timeout_seconds: 60, reasoning_effort: '', service_tier: '' },
    started_at: at, finished_at: at, status: 'completed', verdict: 'hit_observed', reason: 'completed_observations', source: 'synthetic_upstream_reported_usage',
    cold_baseline: 'zero_read_observed', route_continuity: 'same_configured_route', upstream_group: 'not_observed', model_identity: 'not_verified', cache_domain: 'not_verified', valid_until: null,
    planned_warm_rounds: 2, observed_warm_rounds: 2, request_hit_rate: 1, token_hit_rate: .8,
    rounds: [0, 1000, 3000].map((interval, index) => ({ index: index + 1, interval_ms: interval, started_at: at, finished_at: at, status: 'completed', reason: 'usage_observed',
      scope: { version: 2, protocol: 'responses_http', model: 'wire-model', stream: true, service_tier: 'unspecified', reasoning_effort: 'unspecified', capability: 'text' },
      cache: { status: 'observed', source: 'canonical_responses_terminal_usage', scope: 'final_physical_http_responses_terminal_usage', input_tokens: 2000, read_tokens: index ? 1600 : 0, write_tokens: null, read_ratio: index ? .8 : 0, hit: !!index },
      output_tokens: 2, first_text_ms: 120, duration_ms: 150 }))
  }
}

export function upstreamCacheReuseResult() {
  const run = upstreamCacheResult()
  const at = (ms: number) => new Date(Date.UTC(2026, 11, 4) + ms).toISOString()
  run.started_at = at(0)
  run.finished_at = at(4500)
  run.rounds.forEach((round, index) => {
    const start = [10, 1150, 4300][index]!
    round.started_at = at(start - 10)
    round.finished_at = at(start + 140)
    Object.assign(round, { physical: { version: 1, started_at: at(start), finished_at: at(start + 140), idle_ms: index ? [null, 1000, 3010][index] : null } })
  })
  return Object.assign(run, { reuse: { version: 1, measured_warm_rounds: 2, hit_warm_rounds: 2, longest_tested_idle_ms: 3010, longest_hit_idle_ms: 3010 } })
}

export function upstreamGeminiCacheResult(): UpstreamCacheProbeRun {
  const run = upstreamCacheResult()
  run.rounds = run.rounds.map(round => ({ ...round,
    scope: { version: 2, protocol: 'gemini_http', model: 'gemini-2.5-flash', stream: true, service_tier: 'unspecified', reasoning_effort: 'unspecified', capability: 'text', thinking_mode: 'budget', thinking_budget: 1024, protocol_options: 'a'.repeat(64) },
    cache: { ...round.cache!, source: 'canonical_gemini_usage_metadata', scope: 'final_physical_http_gemini_usage_metadata' }
  }))
  return run
}

export function upstreamMessagesCacheResult(): UpstreamCacheProbeRun {
  const run = upstreamCacheResult()
  run.settings.service_tier = 'standard_only'
  run.rounds = run.rounds.map((round, index) => ({ ...round,
    scope: { version: 2, protocol: 'messages_http', model: 'claude-sonnet-4-6', stream: true, service_tier: 'standard_only', reasoning_effort: 'unspecified', capability: 'text', thinking_mode: 'disabled', protocol_options: 'a'.repeat(64) },
    cache: { ...round.cache!, source: 'canonical_messages_cumulative_usage', scope: 'final_physical_http_messages_cumulative_usage', write_tokens: index ? 0 : 2000 }
  }))
  return run
}
