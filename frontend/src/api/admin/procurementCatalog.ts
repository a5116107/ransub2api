import { apiClient } from '../client'
import type { UpstreamKeyCapacity } from './priorityScheduling'
import type { UpstreamCacheProbeRun, UpstreamCacheProbeValidity } from './upstreamCacheProbe'
import type { ModelTraceResult, ModelTraceProbeValidity } from './modelTrace'
import type { MonitoringProbeCoverage } from '@/types/monitoringProbeBudget'
import type { GroupProcurementPolicy, ProcurementCacheRequirement, ScheduledTestResult, ToolCallProbeResult } from '@/types'
import type { UpstreamAttemptMetrics, UpstreamAttemptCacheMetrics, UpstreamAttemptOutputMetrics, UpstreamWaitSet } from './upstreamOperations'

export interface ProcurementSourceTrafficObservation {
  version: number; status: 'observed' | 'no_samples' | 'scope_not_covered' | 'query_failed'
  source: string; sampling_basis: string; traffic_source: string; supplier_group_status: string; model_identity: string
  window_from: string; window_until: string; model?: string; transport?: string
  stats?: UpstreamAttemptMetrics & { raw_cache: UpstreamAttemptCacheMetrics; waits: UpstreamWaitSet; output: UpstreamAttemptOutputMetrics }
}

export interface ProcurementPerformanceObservation {
  version: 1
  status: 'ready' | 'scope_not_covered' | 'query_failed'
  window_from: string
  window_until: string
  unscoped: number
  points: Array<{ kind: 'pelican' | 'candy' | 'modeltrace'; started_at: string; state: 'pass' | 'mismatch' | 'error' | 'unknown' }>
}

export interface ProcurementBucket { code: string; name: string; min_rate: string | null; max_rate: string | null }
export interface ProcurementCatalog { version: number; revision: number; buckets: ProcurementBucket[] }
export interface ProcurementCatalogSnapshot { catalog: ProcurementCatalog; gaps: Array<{ min_rate: string | null; max_rate: string | null }> }
export interface ProcurementMonitoringSelection { product_id: number; preset_id: number }
export interface ProcurementSharedMonitoringPreview {
  version: number; scope: string; observed_at: string; state: string
  products: Array<{ product_id: number; name: string; preset_id: number; source_revision: number; state: string; accounts: number | null }>
  accounts: Array<{ account_id: number; name: string; product_ids: number[]; models: string[]; cron_expression: string; state: string; reason: string; existing_plan_id?: number; existing_enabled?: boolean }>
  requirements: number; shared_accounts: number
  current_minimum_requests_per_day: number | null; delta_minimum_requests_per_day: number | null
  coverage?: MonitoringProbeCoverage
  application_review?: {
    revision: number; observed_at: string; expires_at: string; fingerprint: string; can_confirm: boolean; release_ownership: boolean
    changes: Array<{ account_id: number; plan_id?: number; operation: string; reason: string }>
  }
}
export interface ProcurementSharedMonitoringMaintenance {
  enabled: boolean; state: 'waiting' | 'current' | 'updated' | 'blocked' | 'manual'; reason: string; changed_at: string
  created: number; updated: number; paused: number
}
export interface ProcurementSharedMonitoringState {
  version: number; revision: number; observed_at: string; products: ProcurementMonitoringSelection[]
  plans: Array<{ account_id: number; plan_id: number; state: string; enabled: boolean }>
  maintenance?: ProcurementSharedMonitoringMaintenance
}
export interface ProcurementSharedMonitoringApplyCommand {
  version: 2; products: ProcurementMonitoringSelection[]; release_ownership: boolean
  revision: number; observed_at: string; fingerprint: string; confirm: true
}
export async function readProcurementSharedMonitoring(signal?: AbortSignal): Promise<ProcurementSharedMonitoringState> {
  return (await apiClient.get<ProcurementSharedMonitoringState>('/admin/upstream-procurement/monitoring', { signal })).data
}
export async function applyProcurementSharedMonitoring(command: ProcurementSharedMonitoringApplyCommand): Promise<ProcurementSharedMonitoringState> {
  return (await apiClient.post<ProcurementSharedMonitoringState>('/admin/upstream-procurement/monitoring', command)).data
}
export async function previewProcurementSharedMonitoring(products: ProcurementMonitoringSelection[], signal?: AbortSignal, releaseOwnership = false): Promise<ProcurementSharedMonitoringPreview> {
  return (await apiClient.post<ProcurementSharedMonitoringPreview>('/admin/upstream-procurement/monitoring-preview', { version: 2, products, release_ownership: releaseOwnership }, { signal })).data
}
export interface ProcurementRequestScope {
  account_id: number
  public_model: string
  scope: {
    version: number; protocol: string; stream: boolean; model: string; service_tier: string; reasoning_effort: string; capability: string
    reasoning_summary?: string; include_encrypted_content?: boolean; text_verbosity?: string
    thinking_mode?: string; thinking_budget?: number; protocol_options?: string; speed?: 'standard' | 'fast'
  }
}
export interface ProcurementClassification extends ProcurementRequestScope {
  state: string; reason?: string; applicability: string; rate_source: string; effective_rate: string | null
  bucket: ProcurementBucket | null; qualification: string
  qualification_evidence?: ProcurementQualification
  quality_evidence?: QualityScopeEvidence
  availability_evidence?: AvailabilityScopeEvidence
  source_observation?: ProcurementSourceObservation
  tool_call_observation?: ProcurementToolCallObservation
  traffic_observation?: ProcurementSourceTrafficObservation
  performance_observation?: ProcurementPerformanceObservation
  cache_probe_observation?: ProcurementCacheProbeObservation
  modeltrace_observation?: ProcurementModelTraceObservation
  product_procurement?: {
    source_observation?: ProcurementSourceObservation
    source_approval?: { version: 1; mapping_id: number; local_group_id: number; state: 'pass' | 'fail' | 'unknown' }
    component_price?: ProcurementComponentPrice
    candidate?: { in_product: boolean; source_state: string }
    price_valid_until?: string | null
    account_controls?: { version: number; state: string; reason: string; evaluated_at: string; valid_until: string | null }
    evaluated_gates?: { version: number; state: string; reason: string; passed_gates: number; required_gates: number; evaluated_at: string; valid_until: string | null; gates?: ProcurementEvaluatedGate[] }
    answer_quality?: { version: number; required: boolean; state: string }
    model_behavior?: { version: number; required: boolean; state: string }
    cache?: ProcurementCachePreview
    availability?: { version: number; required: boolean; state: string }
    version: number; group_id: number; policy_revision: number; price_basis: string; sale_user_id?: number; default_d: number; threshold: number
    state: string; price_class: string; reason?: string; catalog_revision?: number
  }
}
export interface ProcurementQualification {
  reviewed_pool_id?: string
  version: 1; state: 'qualified' | 'blocked' | 'pending'; reason: string
  account_id: number; group_id: number; policy_revision: number; catalog_revision?: number
  public_model: string; source_mapping?: ProcurementSourceObservationSelection; scope: ProcurementRequestScope['scope']
  evaluated_at: string; valid_until: string | null; unmet_gates: Array<ProcurementEvaluatedGate['key'] | 'model_access'>
  model_identity: 'unknown'; dispatchable: false
}
export interface ProcurementCacheScopeEvidence {
  version: number; account_id: number; scope: ProcurementRequestScope['scope']; state: string; reason: string
  source: string; evaluated_at: string; valid_until: string | null; plan_id: number; result_id: number
  warm_rounds: number; token_hit_rate: number | null; request_hit_rate: number | null
}
export interface ProcurementCachePreview {
  version: number; state: 'pass' | 'fail' | 'unknown'; reason: string
  requirement: ProcurementCacheRequirement; evidence: ProcurementCacheScopeEvidence | null
}
export interface ProcurementComponentPrice {
  version: 1 | 2; state: 'pass' | 'fail' | 'unknown'; reason: string; currency: 'USD'; unit: 'per_1m_tokens'; basis: 'group_default_base_context' | 'group_default_text_charge_envelope' | 'user_group_base_context' | 'user_group_text_charge_envelope'
  billing_model: string; evaluated_at: string; valid_until: string | null
  coverage?: { context_bands: number; cache_modes: Array<'aggregate' | '5m' | '1h' | '30m' | '12h'> }
  components: Array<{ code: 'input' | 'output' | 'cache_read' | 'cache_write'; state: 'pass' | 'fail' | 'unknown'; purchase: string | null; sale: string | null; limit: string | null; witness?: { context_tokens: number; cache_mode: 'none' | 'aggregate' | '5m' | '1h' | '30m' | '12h' } }>
}
export interface ProcurementToolCallObservation {
  version: number; status: 'historical' | 'not_observed' | 'scope_not_covered'
  plan_id?: number; result_id?: number; started_at?: string; finished_at?: string
  probe?: ToolCallProbeResult; validity?: ScheduledTestResult['tool_call_validity']
}
export interface ProcurementSourceObservationSelection { id: number; revision: number; group_revision: number; site_revision: number }
export interface ProcurementCacheProbeObservation {
  version: 1; status: 'not_observed' | 'historical' | 'invalid_record'; scope_status: 'matching' | 'different' | 'unknown'
  plan_id?: number; result_id?: number; started_at?: string; finished_at?: string
  run?: UpstreamCacheProbeRun; validity?: UpstreamCacheProbeValidity
}
export interface ProcurementModelTraceObservation {
  version: 1; status: 'not_observed' | 'historical'; scope_status: 'matching' | 'different' | 'unknown'
  plan_id?: number; result_id?: number; started_at?: string; finished_at?: string
  run?: ModelTraceResult; validity?: ModelTraceProbeValidity
}
export interface ProcurementSourceObservation extends ProcurementSourceObservationSelection {
  version: 1; state: 'matching' | 'mapping_changed' | 'source_unavailable' | 'scope_unconfirmed'; reason?: string; selection: string; valid_until: string | null; dispatchable: false
}
export interface ProcurementEvaluatedGate {
  key: 'price' | 'account_controls' | 'answer_quality' | 'availability' | 'component_price' | 'source_registration' | 'source_group' | 'model_behavior' | 'cache'
  state: string; reason: string; valid_until: string | null
}
export interface AvailabilityScopeEvidence {
  version: number; status: string; reason: string; evaluated_at: string; valid_until: string | null
  rule_count: number; confirmed_rules: number
}
export interface QualityScopeRuleEvidence {
  plan_id: number; status: string; reason: string; samples: number; valid_samples: number; valid_until: string | null
}
export interface QualityScopeEvidence {
  model_behavior?: ModelBehaviorScopeEvidence
  version: number; status: string; reason: string; model_identity: string; evaluated_at: string; valid_until: string | null
  rule_count: number; confirmed_rules: number; samples: number; valid_samples: number; other_scope_rules: number
  rules: QualityScopeRuleEvidence[]
}
export interface ModelBehaviorScopeEvidence {
  version: number; account_id: number; scope: ProcurementRequestScope['scope'] | null
  status: string; reason: string; answer_state: string; fingerprint_state: string
  fingerprint_plan_id: number; fingerprint_result_id: number; model_identity: string
  evaluated_at: string; valid_until: string | null
}
export interface ProcurementPreviewCommand { requests: ProcurementRequestScope[]; product_group_id?: number; sale_user_id?: number; evaluate_candidate?: boolean; policy_draft?: GroupProcurementPolicy; profit_draft?: ProcurementProfitDraft; source_mapping?: ProcurementSourceObservationSelection }
export interface ProcurementProfitDraft {
  version: number; platform: string; rate_multiplier: number; profit_control_enabled: boolean; profit_min_margin: number; profit_safety_buffer: number
}
export interface ProcurementPolicyDraftPreview {
  version: number; based_on_revision: number; other_settings: string; profit_control_enabled: boolean; policy: GroupProcurementPolicy; profit_draft?: ProcurementProfitDraft
}
export interface ProcurementPreview extends ProcurementCatalogSnapshot { observed_at: string; results: ProcurementClassification[]; policy_draft?: ProcurementPolicyDraftPreview }

export interface ProcurementProductImpact {
  version: number
  observed_at: string
  group_status: string
  gate_enabled: boolean
  bound_accounts: number
  considered_accounts: number
  user_override_count: number
  management_review?: ProcurementManagementReview | null
  monitoring_recipe?: ProcurementMonitoringRecipe | null
  report: {
    group_id: number; group_name: string; platform: string; effective_gate: boolean; assumed_enabled?: boolean
    default_d: number; min_effective_d: number; threshold_default: number; threshold_min_d: number; model_counts_scope: string
    verdicts: Array<{
      account_id: number; name: string; platform: string; class: string; account_rate?: number; effective_upstream_rate?: number
      rate_source: string; warnings?: string[]; rejected_under_min_d?: boolean
      estimated_cost_rate: number; estimated_cost_source: string
    }>
  }
}

export interface ProcurementManagementReview {
  version: number; mode: string; scope: string; inventory_complete: boolean
  rules_examined: number; conflicting_rules: number; protection_rules: number; unknown_rules: number; judge_dependency_rules: number
  rules: Array<{
    plan_id: number; account_id: number; account_name: string; enabled: boolean; action: string; risk: string
    writes_product: boolean; retained_ownership: boolean; saved_product_ownership: boolean; judge_depends_on_product: boolean
  }>
  source_inventory?: ProcurementSourceInventory | null
  writer_review?: ProcurementWriterReview | null
  budget: {
    state: string; revision: number; enforced: boolean; inventory_complete: boolean
    minimum_requests_per_day: number; regular_day_capacity: number; unestimated_sources: number
    reasons: string[]; warnings: string[]; window_start: string; window_end: string
  }
}

export interface ProcurementSourceInventory {
  version: number; state: string; policy_revision: number
  approved_accounts: number | null; unbound_approved_accounts: number | null
  groups: Array<{ id: number; name: string; state: string }>
  accounts: Array<{ account_id: number; name: string; platform: string; status: string; schedulable: boolean; in_product: boolean; in_approved_sources: boolean | null }>
}

export interface ProcurementWriterReview {
  version: number; scope: string; inventory_complete: boolean; accounts_examined: number
  membership_conflicts: number; account_protections: number; historical_only: number; unknown: number
  writers: Array<{
    kind: string; account_id: number | null; account_name: string; enabled: boolean | null; risk: string
    writes_product: boolean; retained_ownership: boolean; reasons: string[]
  }>
}

export interface ProcurementMonitoringRecipe {
  version: number; preset_id: number; preset_name: string; preset_updated_at: string; source_policy_revision: number
  state: string; accounts: number | null
  distribution_review?: {
    state: 'ready' | 'conflict' | 'unknown'; examined_accounts: number
    conflicts: Array<{ account_id: number; plan_id: number; enabled: boolean }>
  }
  application_review?: { observed_at: string; expires_at: string; fingerprint: string; can_confirm: boolean }
  demand?: {
    additional_plans: number; current_minimum_requests_per_day: number; delta_minimum_requests_per_day: number
    coverage: MonitoringProbeCoverage
  }
}

export interface ProcurementRecipeApplication {
  version: number; group_id: number; preset_id: number; plans: Array<{ account_id: number; plan_id: number }>
}
export async function applyProcurementRecipe(id: number, command: { version: 1; preset_id: number; observed_at: string; fingerprint: string }, signal?: AbortSignal): Promise<ProcurementRecipeApplication> {
  return (await apiClient.post<ProcurementRecipeApplication>(`/admin/upstream-procurement/products/${id}/monitoring-recipe`, command, { signal })).data
}

export async function previewProcurementProductImpact(id: number, signal?: AbortSignal, presetID?: number): Promise<ProcurementProductImpact> {
  return (await apiClient.get<ProcurementProductImpact>(`/admin/upstream-procurement/products/${id}/impact`, {
    signal, ...(presetID == null ? {} : { params: { monitoring_preset_id: presetID } })
  })).data
}

export async function readProcurementCatalog(signal?: AbortSignal): Promise<ProcurementCatalogSnapshot> {
  return (await apiClient.get<ProcurementCatalogSnapshot>('/admin/upstream-procurement/catalog', { signal })).data
}

export interface ProcurementMembershipScopeSelection {
  source_mapping: { id: number; revision: number; group_revision: number; site_revision: number }
  request: ProcurementRequestScope
}
export interface ProcurementManagementState {
  version: 1 | 2 | 3 | 4 | 5; group_id: number; revision: number; mode: 'manual' | 'review' | 'auto'
  current_owned: number; retained_owned: number; manual_memberships: number
  scopes?: ProcurementMembershipScopeSelection[]; scope_state?: 'saved' | 'invalid'
  last_run?: { state: 'applied' | 'failed'; at: string; added: number; removed: number; narrowed: number; pending: number; protected: number }
  approved_source_group_ids?: number[]
}
export interface ProcurementMembershipReview {
  account_id: number; account_name: string; ownership: { version: 1; kind: 'procurement'; revision: number } | null
  claimable: boolean; reasons: string[]; protections: string[]
}
export interface ProcurementManagementPreview {
  current_supply?: ProcurementSupplyObservation
  version: 1 | 2 | 3 | 4 | 5 | 6 | 7; state: ProcurementManagementState; observed_at: string; expires_at: string; fingerprint: string
  approved_source_group_ids?: number[]
  can_confirm: boolean; memberships: ProcurementMembershipReview[]; review: ProcurementManagementReview
  scopes?: ProcurementMembershipScopeSelection[]; scope_reviews?: ProcurementClassification[]
  read_completed_at?: string
  reconciliation?: {
    version: 1 | 2; scope: 'saved_review_authority' | 'saved_auto_authority' | 'approved_source_authority'; qualification: 'not_evaluated'; dispatchable: false; can_apply: boolean
    changes: Array<{
      account_id: number; operation: 'retain' | 'withdraw' | 'restore' | 'protected' | 'unconfirmed'; reason: string
      gate_state: 'pass' | 'fail' | 'unknown' | 'partial'; membership_state: 'missing' | 'manual' | 'current_revision' | 'other_revision' | 'unknown'
      checks: Array<{ scope_index: number; state: 'pass' | 'fail' | 'unknown'; reason: string; review?: ProcurementClassification }>
      restore_priority?: number; restore_allowed_models?: string[]
    }>
  }
}
export interface ProcurementSupplyObservation {
  version: 1; state: 'observed' | 'expired' | 'unavailable'; source: 'saved_product_scope'
  selection_policy: 'session_affinity_native_allocation'; dispatchable: false
  group_id: number; management_revision: number; policy_revision: number
  observed_at: string; read_completed_at: string; expires_at: string
  scopes: Array<{
    account_id: number; scope_index: number; membership_state: string
    state: 'qualified_member' | 'awaiting_membership' | 'evidence_failed' | 'evidence_pending' | 'unconfirmed'
    reason: string; upstream_key_capacity?: UpstreamKeyCapacity
  }>
  issues?: ProcurementSupplyIssue[] | null
  lines?: ProcurementSupplyLines
}
// Configured routes only, not independent providers, cache domains or capacity.
// Route identities are deduplicated server-side and never leave the backend.
export interface ProcurementSupplyLines {
  qualified_members: number
  distinct_lines: number
  unknown_identity: number
}
export interface ProcurementSupplyIssue {
  kind: 'price' | 'account_controls' | 'answer_quality' | 'availability' | 'component_price' | 'model_behavior' |
    'source_registration' | 'source_group' | 'cache' | 'model_access' | 'membership_missing' | 'scope_unconfirmed' |
    'evidence_unavailable' | 'evidence_expired' | 'key_capacity_full' | 'key_capacity_unknown'
  state: 'failed' | 'pending' | 'attention'
  scope_indices: number[]
}
export type ProcurementManagementCommand = { version: 1; mode: 'manual'; expected_revision: number } |
  { version: 1; mode: 'review'; expected_revision: number; account_ids: number[]; observed_at: string; fingerprint: string } |
  { version: 2; mode: 'review'; expected_revision: number; account_ids: number[]; observed_at: string; fingerprint: string; scopes: ProcurementMembershipScopeSelection[] } |
  { version: 3; mode: 'reconcile'; expected_revision: number; observed_at: string; fingerprint: string } |
  { version: 4; mode: 'auto'; expected_revision: number; observed_at: string; fingerprint: string } |
  { version: 5 | 6; mode: 'auto'; discover_sources: true; expected_revision: number; observed_at: string; fingerprint: string }
export async function readProcurementManagement(id: number, signal?: AbortSignal): Promise<ProcurementManagementState> {
  return (await apiClient.get<ProcurementManagementState>(`/admin/upstream-procurement/products/${id}/management`, { signal })).data
}
export async function previewProcurementManagement(id: number, account_ids: number[] | 'saved' | 'reconcile' | 'auto' | 'sources', signal?: AbortSignal, scopes?: ProcurementMembershipScopeSelection[]): Promise<ProcurementManagementPreview> {
  return (await apiClient.post<ProcurementManagementPreview>(`/admin/upstream-procurement/products/${id}/management/preview`, account_ids === 'saved' ? { review_saved: true } : account_ids === 'reconcile' ? { reconcile_saved: true } : account_ids === 'sources' ? { version: 2, prepare_auto: true, discover_sources: true } : account_ids === 'auto' ? { prepare_auto: true } : { account_ids, ...(scopes ? { scopes } : {}) }, { signal })).data
}
export async function saveProcurementManagement(id: number, command: ProcurementManagementCommand, signal?: AbortSignal): Promise<ProcurementManagementState> {
  return (await apiClient.put<ProcurementManagementState>(`/admin/upstream-procurement/products/${id}/management`, command, { signal })).data
}
export async function saveProcurementCatalog(catalog: ProcurementCatalog, signal?: AbortSignal): Promise<ProcurementCatalogSnapshot> {
  return (await apiClient.put<ProcurementCatalogSnapshot>('/admin/upstream-procurement/catalog', catalog, { signal })).data
}
export async function previewProcurementScopes(command: ProcurementPreviewCommand, signal?: AbortSignal): Promise<ProcurementPreview> {
  return (await apiClient.post<ProcurementPreview>('/admin/upstream-procurement/preview', command, { signal })).data
}

export async function configureProcurementSharedMonitoringMaintenance(enabled: boolean, expected_revision: number): Promise<ProcurementSharedMonitoringState> {
  return (await apiClient.put<ProcurementSharedMonitoringState>('/admin/upstream-procurement/monitoring', { version: 1, enabled, expected_revision, confirm: true })).data
}
