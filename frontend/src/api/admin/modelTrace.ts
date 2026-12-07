import { buildApiUrl } from '@/api/client'
import { ADMIN_UI_REQUEST_HEADER } from '@/api/adminUIRequest'
import type { MonitoringProbeBudgetDeferral } from '@/types/monitoringProbeBudget'
import type { ProcurementRequestScope } from './procurementCatalog'

export interface ModelTraceProbeSettings { version: 1 | 2; evidence_valid_for_seconds: number }
export interface ModelTraceProbeValidity {
  version: number; state: 'consistent' | 'different' | 'unknown'; reason: string; identity: 'unknown'
  evaluated_at: string; valid_until: string | null
  route: { status: 'matching' | 'changed' | 'unavailable' | 'unknown'; reason: string }
  readStarted?: number
}

export interface ModelTraceChallenge {
  id: string
  prompt: string
  expected_count: number
}

export interface ModelTraceBank {
  source_commit: string
  sha256: string
  built_at: string
  algorithm: string
  models: string[]
}

export interface ModelTraceCandidate {
  model: string
  family: string
  probability: number
  conditional_probability?: number
}

export interface ModelTraceAnalysis {
  // Absent on historical v1 records. Never reinterpret them using v6 gates.
  algorithm?: string
  decision?: 'accept' | 'reject'
  reject_reason?: string
  top_candidate?: string
  unknown_probability?: number
  runner_up_candidate?: string
  runner_up_probability?: number
  rival_dominance_ratio?: number
  unknown_dominance_ratio?: number
  thresholds?: { tau_abs: number; dom_rival: number; dom_u: number }
  prediction: string
  probability: number
  used_outputs: number
  candidates: ModelTraceCandidate[]
  families: ModelTraceCandidate[]
}

export interface ModelTraceSample {
  scope?: ProcurementRequestScope['scope']
  challenge: ModelTraceChallenge
  text: string
  mapped_model: string
  environment: { protocol: string; system_prompt: string; oauth: boolean }
  parsed_numbers: number
  minimum_numbers: number
  accepted: boolean
  error?: string
  budget_deferral?: MonitoringProbeBudgetDeferral
  analysis?: ModelTraceAnalysis
  started_at: string
  latency_ms: number
}

export interface ModelTraceAssessment {
  version: 1
  state: 'unconfirmed'
  reason: string
  library_coverage: 'covered' | 'not_covered'
  candidate_alignment: 'matching' | 'different' | 'not_comparable'
  route_continuity: 'configuration_consistent' | 'changed' | 'unconfirmed'
  identity: 'unknown'
  dispatchable: false
  mapped_model: string
}

export interface ModelTraceResult {
  rule_version?: string
  valid_for_seconds?: number
  observed_at?: string
  finished_at?: string
  scope?: ProcurementRequestScope['scope']
  requested_model: string
  reasoning_effort: string
  bank: ModelTraceBank
  samples: ModelTraceSample[]
  analysis?: ModelTraceAnalysis
  status: 'complete' | 'partial' | 'insufficient'
  disagreement: boolean
  created_at: string
  budget_deferral?: MonitoringProbeBudgetDeferral
  assessment?: ModelTraceAssessment
}

const validityReasons: Readonly<Record<string, ModelTraceProbeValidity['state']>> = {
  fingerprint_consistent: 'consistent', fingerprint_different: 'different', measurement_unconfirmed: 'unknown', measurement_superseded: 'unknown', measurement_running: 'unknown', rule_paused: 'unknown', rule_changed: 'unknown',
  route_unconfirmed: 'unknown', route_changed: 'unknown', account_unavailable: 'unknown', historical_only: 'unknown', measurement_expired: 'unknown', fingerprint_bank_changed: 'unknown',
  model_not_in_bank: 'unknown', outside_library_or_incompatible: 'unknown', insufficient_margin_over_rival: 'unknown', below_absolute_probability_floor: 'unknown',
  sample_disagreement: 'unknown', environment_modified: 'unknown', samples_incomplete: 'unknown'
}

// This checks the versioned server projection, not a client-side classifier.
// No status, percentage or historical result grants model identity or admission.
export function validModelTraceValidity(run: ModelTraceResult | null | undefined, v: ModelTraceProbeValidity | undefined, observedAt?: string): v is ModelTraceProbeValidity {
  if (!v || v.version !== 1 || v.identity !== 'unknown' || !Object.prototype.hasOwnProperty.call(validityReasons, v.reason) || v.state !== validityReasons[v.reason] ||
    !Number.isFinite(Date.parse(v.evaluated_at)) || observedAt !== undefined && v.evaluated_at !== observedAt ||
    !v.route || !['matching', 'changed', 'unavailable', 'unknown'].includes(v.route.status) || typeof v.route.reason !== 'string' ||
    Object.keys(v.route).some(k => !['status', 'reason'].includes(k)) ||
    v.valid_until !== null && (typeof v.valid_until !== 'string' || !Number.isFinite(Date.parse(v.valid_until)))) return false
  if (v.state === 'unknown') return !['fingerprint_consistent', 'fingerprint_different'].includes(v.reason)
  const a = run?.assessment, scope = run?.scope
  return !!run && v.route.status === 'matching' && v.route.reason === 'route_matches' && !!scope && scope.capability === 'text' && scope.stream === true &&
    run.status === 'complete' && run.disagreement === false && !run.budget_deferral && run.bank?.algorithm === 'modeltrace-absolute-dominance-v6' &&
    run.analysis?.algorithm === run.bank.algorithm && run.analysis.decision === 'accept' && run.analysis.used_outputs === 3 &&
    !!a && a.version === 1 && a.identity === 'unknown' && a.dispatchable === false && a.route_continuity === 'configuration_consistent' && a.library_coverage === 'covered' &&
    scope.model === a.mapped_model && Array.isArray(run.bank.models) && run.bank.models.includes(a.mapped_model) &&
    a.candidate_alignment === (v.state === 'consistent' ? 'matching' : 'different') &&
    (v.state === 'consistent' ? run.analysis.prediction === a.mapped_model : !!run.analysis.prediction && run.analysis.prediction !== a.mapped_model) &&
    Array.isArray(run.samples) && run.samples.length === 3 && run.samples.every(s => s?.accepted === true && !s.error && !s.budget_deferral && s.mapped_model === a.mapped_model && s.environment?.system_prompt === 'none' && s.environment.oauth === false) &&
    Number.isSafeInteger(run.valid_for_seconds) && run.valid_for_seconds! >= 60 && run.valid_for_seconds! <= 604800 && typeof run.rule_version === 'string' && Number.isFinite(Date.parse(run.rule_version)) &&
    typeof run.observed_at === 'string' && typeof run.finished_at === 'string' && Number.isFinite(Date.parse(run.finished_at)) &&
    Date.parse(run.observed_at) <= Date.parse(run.finished_at) && Date.parse(run.finished_at) <= Date.parse(v.evaluated_at) &&
    typeof v.valid_until === 'string' && Date.parse(v.valid_until) === Date.parse(run.observed_at) + run.valid_for_seconds! * 1000 && Date.parse(v.valid_until) > Date.parse(v.evaluated_at)
}

type ModelTraceEvent =
  | { type: 'modeltrace_start'; data: { challenges: ModelTraceChallenge[]; bank: ModelTraceBank } }
  | { type: 'modeltrace_sample'; data: ModelTraceSample }
  | { type: 'modeltrace_complete'; data: ModelTraceResult }

// A completed SSE event is required. A disconnected stream must never become a
// successful round or silently save partial samples as a completed attribution.
export async function runModelTrace(
  accountId: number,
  modelId: string,
  reasoningEffort: string,
  signal: AbortSignal,
  onEvent: (event: ModelTraceEvent) => void
): Promise<ModelTraceResult> {
  const response = await fetch(buildApiUrl(`/admin/accounts/${accountId}/modeltrace-test`), {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${localStorage.getItem('auth_token') || ''}`,
      'Content-Type': 'application/json',
      [ADMIN_UI_REQUEST_HEADER]: '1'
    },
    body: JSON.stringify({ model_id: modelId, reasoning_effort: reasoningEffort }),
    signal
  })
  if (!response.ok) {
    // Use HTTP status only: upstream/provider error bodies must not be copied
    // into browser history or interpreted as attribution results.
    throw new Error(`HTTP ${response.status}`)
  }
  const reader = response.body?.getReader()
  if (!reader) throw new Error('MODELTRACE_NO_STREAM')
  const decoder = new TextDecoder()
  let buffer = ''
  let result: ModelTraceResult | undefined
  function consume(line: string) {
    if (!line.startsWith('data:')) return
    const event = JSON.parse(line.slice(5).trim()) as ModelTraceEvent | { type: 'error'; error?: string }
    if (event.type === 'error') throw new Error('MODELTRACE_STREAM_ERROR')
    if (event.type === 'modeltrace_start' || event.type === 'modeltrace_sample' || event.type === 'modeltrace_complete') {
      onEvent(event)
      if (event.type === 'modeltrace_complete') result = event.data
    }
  }
  try {
    while (!result) {
      const { value, done } = await reader.read()
      buffer += decoder.decode(value, { stream: !done })
      if (buffer.length > 4 * 1024 * 1024) throw new Error('MODELTRACE_STREAM_LIMIT')
      const lines = buffer.split('\n')
      buffer = lines.pop() || ''
      lines.forEach(consume)
      if (done) { if (buffer.trim()) consume(buffer); break }
    }
    if (signal.aborted) throw new DOMException('Aborted', 'AbortError')
    if (!result) throw new Error('MODELTRACE_INCOMPLETE_STREAM')
    return result
  } finally {
    await reader.cancel().catch(() => undefined)
    reader.releaseLock()
  }
}
