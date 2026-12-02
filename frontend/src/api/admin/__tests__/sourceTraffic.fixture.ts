import type { ProcurementSourceTrafficObservation } from '../procurementCatalog'

export function sourceTrafficFixture(at: string): ProcurementSourceTrafficObservation {
  const sample = new Date(Date.parse(at) - 1000).toISOString()
  const wait = () => ({ samples: 1, unknown_samples: 1, coverage: 0.5, mean_ms: 0, latest_sample_at: sample })
  const distribution = () => ({ samples: 0, unknown_samples: 2, partial_samples: 0, coverage: 0, mean_ms: null, p95_ms: null, max_ms: null, partial_max_ms: null, latest_sample_at: null, latest_partial_at: null })
  return { version: 1, status: 'observed', source: 'retained_physical_transport_attempts', sampling_basis: 'recorded_model_and_options', traffic_source: 'gateway_ingress',
    supplier_group_status: 'not_observed', model_identity: 'unknown', window_from: new Date(Date.parse(at) - 3600000).toISOString(), window_until: at, model: 'wire-model', transport: 'http',
    stats: { attempts: 2, logical_requests: 1, succeeded: 1, failed: 1, interrupted: 0, unknown: 0, unattributed_attempts: 0, outcome_coverage: 1, confirmed_success_rate: 0.5, attempts_per_request: 2, latest_sample_at: sample,
      raw_cache: { version: 1, source: 'canonical_physical_attempt_cache_reports', attempts: 2, observed_attempts: 1, unknown_attempts: 1, hit_attempts: 1, input_tokens: 1000, read_tokens: 500, coverage: 0.5, attempt_hit_rate: 1, token_read_rate: 0.5, latest_sample_at: sample },
      waits: { version: 1, source: 'canonical_physical_http_attempt', first_byte: wait(), first_event: wait(), first_reasoning: wait(), first_text: wait() },
      output: { version: 1, source: 'canonical_physical_attempt_output', attempts: 2, max_gap: distribution(), tail_wait: distribution(),
        rate: { samples: 0, unknown_samples: 2, coverage: 0, tokens_per_second: null, non_reasoning_tokens: null, window_ms: null, latest_sample_at: null } } }
  }
}
