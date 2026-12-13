import type { ModelTraceResult, ModelTraceProbeValidity } from '@/api/admin/modelTrace'

export function modelTraceScheduledFixture() {
  const at = '2026-12-05T12:00:00.000Z', observed = '2026-12-05T11:59:00.000Z'
  const scope = { version: 2, protocol: 'responses_http', stream: true, model: 'gpt-6-astra', service_tier: 'unspecified', reasoning_effort: 'low', capability: 'text' }
  const run: ModelTraceResult = {
    requested_model: 'public-model', reasoning_effort: 'low', status: 'complete', disagreement: false, created_at: observed, observed_at: observed, finished_at: observed,
    rule_version: '2026-12-05T11:00:00.000Z', valid_for_seconds: 3600, scope,
    bank: { source_commit: 'reviewed-fixture', sha256: 'fixture', built_at: observed, algorithm: 'modeltrace-absolute-dominance-v6', models: ['gpt-6-astra', 'gpt-6-sol'] },
    assessment: { version: 1, state: 'unconfirmed', reason: 'fingerprint_reference_only', library_coverage: 'covered', candidate_alignment: 'matching', route_continuity: 'configuration_consistent', identity: 'unknown', dispatchable: false, mapped_model: scope.model },
    analysis: { algorithm: 'modeltrace-absolute-dominance-v6', decision: 'accept', prediction: scope.model, probability: 0.9, used_outputs: 3, candidates: [], families: [] },
    samples: [0, 1, 2].map(i => ({ challenge: { id: `fixture-${i}`, expected_count: 320 + i, prompt: '' }, text: '', mapped_model: scope.model, environment: { protocol: 'responses', system_prompt: 'none', oauth: false }, accepted: true, parsed_numbers: 330, minimum_numbers: 180, started_at: observed, latency_ms: 100, scope }))
  }
  const validity: ModelTraceProbeValidity = { version: 1, state: 'consistent', reason: 'fingerprint_consistent', identity: 'unknown', evaluated_at: at, valid_until: '2026-12-05T12:59:00.000Z', route: { status: 'matching', reason: 'route_matches' } }
  return { run, validity, at }
}
