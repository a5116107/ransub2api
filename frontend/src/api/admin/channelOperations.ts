export interface QualityRound { id: number; account_id: number; plan_id: number; measured_model: string | null; observed_at: string; probes: number; passed_probes: number; expected: number | null; outcome: 'passed' | 'degraded' | 'inconclusive'; round_complete: boolean; round_probes: number; round_expected: number | null; actions: Array<string | null> }
export interface Quality { source: string; scope: string; summary: { rounds: number; passed: number; degraded: number; inconclusive: number; latest_sample_at: string | null }; rows: QualityRound[]; has_more: boolean }
export interface ErrorLogs { source: string; scope: string; records: number; upstream_5xx: number; latest_sample_at: string | null; rows: Array<{ error_type: string; error_phase: string; status_code: number; records: number }>; bucket_total: number; error_rate: null }
export interface Section<T> { status: 'ready' | 'query_failed' | 'unsupported_scope'; data: T | null; error?: string; queried_at: string }

