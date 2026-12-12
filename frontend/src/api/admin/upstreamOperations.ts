import { apiClient } from '../client'
import type { UpstreamBillingProbeSnapshot } from '@/types'
import type { Section, Quality, ErrorLogs } from './channelOperations'
export interface OperationsQuery { from: string; until: string; upstream: string; account_id: number; group_id: number; model: string; model_scope: 'public'|'recorded'|'upstream'; dimension: 'upstream'|'account'|'model'; sort: string; direction: 'asc'|'desc'; page: number; page_size: number }
export interface UpstreamMetrics { requests: number; attributed_requests: number; unknown_upstream_requests: number; samples: number; unknown_samples: number; p50_ms: number|null; p90_ms: number|null; p95_ms: number|null; duration_p90_ms: number|null; latest_config_updated_at: string|null; oldest_config_updated_at: string|null }
export interface OperationsRow extends UpstreamMetrics { key: string; name: string }
export interface AccountBasis { id: number; name: string; key: string; attribution: string; updated_at: string; deleted: boolean; status?: string; schedulable?: boolean; concurrency?: number; platform?: string; type?: string; rate_multiplier?: number; cost_multiplier?: number | null; billing_probe?: UpstreamBillingProbeSnapshot | null; billing_probe_enabled?: boolean; new_api_apply_usd_rate?: boolean | null; metrics?: UpstreamMetrics }
export interface ModelTestArtwork { id: number; account_id: number; group_id: number; model: string | null; reasoning_effort: string | null; started_at: string; latency_ms?: number }
export interface ModelTestRow extends ModelTestArtwork { plan_id: number; status: string; finished_at: string; has_output: boolean; attempts: Array<{account_id: number}>; artwork: ModelTestArtwork | null }
export interface ModelTestSnapshot { version: number; source: string; rows: ModelTestRow[]; total: number }
export interface AvailabilityProbe {
 version: number; status: string; reason: string; started_at: string; finished_at: string; attempt_count: number
 scope?: {version: number; protocol: string; model: string; stream: boolean; service_tier: string; reasoning_effort: string; capability: string}
}
export interface AvailabilityLineModel { model_id: string; status: string; reason: string; observation: AvailabilityProbe | null; decision?: AvailabilityProbe; valid_until?: string }
export interface AvailabilityLineReport { plan_id: number; account_id: number; configured: boolean; enabled: boolean; evaluated_at: string; models: AvailabilityLineModel[] }
export interface AvailabilityLineSnapshot { version: number; source: string; reports: AvailabilityLineReport[]; plan_total: number; model_total: number; models_loaded: number; truncated: boolean }
export type UpstreamTrafficSource = 'gateway_ingress' | 'account_connection_test' | 'unknown'
export interface UpstreamTrafficSummary {
 version: number; source: string; samples: number; known_samples: number; unknown_samples: number; coverage: number | null
 rows: Array<{ traffic_source: UpstreamTrafficSource; samples: number }>
}
export interface UpstreamRawCacheMetrics {
 requests: number; observed_requests: number; unknown_requests: number; unattributed_requests: number
 hit_requests: number; input_tokens: number; read_tokens: number
 coverage: number | null; request_hit_rate: number | null; token_read_rate: number | null; latest_sample_at: string | null
}
export interface UpstreamRawCacheRow extends UpstreamRawCacheMetrics {
 traffic_source?: UpstreamTrafficSource
 account_id: number; credential_fingerprint: string | null; route_fingerprint: string | null
 public_model: string; upstream_model: string | null; service_tier: string | null; reasoning_effort: string | null
 protocol: string | null; transport: string | null; stream: boolean; upstream_group_status: 'not_observed'
 waits?: UpstreamWaitSet
}
export interface UpstreamWaitMetric { samples: number; unknown_samples: number; mean_ms: number | null; coverage: number | null; latest_sample_at: string | null }
export interface UpstreamWaitSet {
 version: number; source: string
 first_byte: UpstreamWaitMetric; first_event: UpstreamWaitMetric
 first_reasoning: UpstreamWaitMetric; first_text: UpstreamWaitMetric
}
export interface UpstreamRawCache {
 traffic?: UpstreamTrafficSummary
 source: string; scope: string; retention_days: number; summary: UpstreamRawCacheMetrics
 total: number; rows: UpstreamRawCacheRow[]
}
export interface UpstreamAttemptMetrics {
 attempts: number; logical_requests: number; succeeded: number; failed: number; interrupted: number; unknown: number
 unattributed_attempts: number; outcome_coverage: number | null; confirmed_success_rate: number | null
 attempts_per_request: number | null; latest_sample_at: string | null
}
export interface UpstreamAttemptCacheMetrics {
 version: number; source: string; attempts: number; observed_attempts: number; unknown_attempts: number
 hit_attempts: number; input_tokens: number; read_tokens: number; coverage: number | null
 attempt_hit_rate: number | null; token_read_rate: number | null; latest_sample_at: string | null
}
export interface UpstreamOutputDistribution {
 samples: number; unknown_samples: number; partial_samples: number; coverage: number | null
 mean_ms: number | null; p95_ms: number | null; max_ms: number | null; partial_max_ms: number | null
 latest_sample_at: string | null; latest_partial_at: string | null
}
export interface UpstreamAttemptOutputMetrics {
 version: number; source: string; attempts: number
 max_gap: UpstreamOutputDistribution; tail_wait: UpstreamOutputDistribution
 rate: { samples: number; unknown_samples: number; coverage: number | null; tokens_per_second: number | null; non_reasoning_tokens: number | null; window_ms: number | null; latest_sample_at: string | null }
}
export interface UpstreamAttemptRow extends UpstreamAttemptMetrics {
 traffic_source?: UpstreamTrafficSource
 account_id: number; credential_fingerprint: string | null; route_fingerprint: string | null
 transport: string; protocol: string | null; public_model: string; stream: boolean
 upstream_model_status: 'observed' | 'not_observed'; upstream_group_status: 'not_observed'
 upstream_model?: string | null; upstream_protocol?: string | null; service_tier?: string | null
 reasoning_effort?: string | null; upstream_stream?: boolean | null
 reasoning_summary?: string | null; encrypted_content?: string | null; text_verbosity?: string | null; capability?: string | null
 speed?: string | null; thinking_mode?: string | null; thinking_budget_tokens?: number | null
 thinking_level?: string | null; include_thoughts?: string | null
 raw_cache?: UpstreamAttemptCacheMetrics
 output?: UpstreamAttemptOutputMetrics
 waits?: UpstreamWaitSet
}
export interface UpstreamAttempts {
 traffic?: UpstreamTrafficSummary
 version: number; source: string; scope: string; retention_days: number
 summary: UpstreamAttemptMetrics; capture: { traces: number; complete_traces: number; unknown_traces: number; coverage: number | null }
 request_scope?: { attempts: number; observed_attempts: number; unknown_attempts: number; coverage: number | null }
 raw_cache?: UpstreamAttemptCacheMetrics
 total: number; rows: UpstreamAttemptRow[]
}
export interface UpstreamSourceUsageRow {
 account_id: number; account_current_name: string | null
 requested_model: string | null; upstream_model: string | null; service_tier: string | null
 supplier_group_status?: 'verified' | 'pending' | 'conflict'
 supplier_site_ref?: string | null; supplier_provider_id?: string | null
 supplier_group_id?: string | null; supplier_current_name?: string | null
 requests: number; input_tokens: number; output_tokens: number
 cache_creation_tokens: number; cache_read_tokens: number
 unknown_requested_model_requests: number; unknown_upstream_model_requests: number; unknown_service_tier_requests: number
 latest_sample_at: string | null
}
export interface UpstreamSourceUsage {
 version: number; source: string; account_name_scope: string; supplier_mapping_scope: string; request_scope: string
 total: number; rows: UpstreamSourceUsageRow[]
}
export interface OperationsSnapshot { availability?: Section<AvailabilityLineSnapshot>; model_tests?: Section<ModelTestSnapshot>; scope: OperationsQuery; queried_at: string; attribution: string; usage: { summary: UpstreamMetrics; rows: OperationsRow[]; total: number; accounts: AccountBasis[]; members: AccountBasis[]; member_total: number; capacity: {accounts: number; schedulable: number; configured_concurrency: number}; catalog: Array<{key: string; name: string; accounts: number}>; catalog_total: number; account_details_limit: number }; source_usage?: Section<UpstreamSourceUsage>; attempts?: Section<UpstreamAttempts>; raw_cache?: Section<UpstreamRawCache>; quality: Section<Quality & { total: number }>; errors: Section<ErrorLogs> }
export async function readOperations(params: OperationsQuery, signal?: AbortSignal): Promise<OperationsSnapshot> { return (await apiClient.get<OperationsSnapshot>('/admin/upstream-operations/snapshot',{params,signal})).data }
