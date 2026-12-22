import { apiClient } from '../client'
import type { ProcurementSupplyIssue } from './procurementCatalog'

// Mirrors backend/internal/service/supply_overview.go (SupplyOverview).
export const SUPPLY_STATES = ['pending', 'verifying', 'sellable', 'observing', 'disabled'] as const
export type SupplyState = (typeof SUPPLY_STATES)[number]

export interface SupplyLastSource {
  observed_at: string
  account_id: number
  model: string
  status: 'verified' | 'pending' | 'conflict'
  provider_id?: string
  provider_name?: string
  supplier_group_id?: string
}

export interface SupplyOverviewProduct {
  id: number
  name: string
  platform: string
  rate_multiplier: number
  downstream: 'key' | 'subscription' | 'none'
  management: 'manual' | 'review' | 'auto'
  has_saved_scopes: boolean
  bound_accounts: number
  enabled_accounts: number
  profit_control_enabled: boolean
  risks?: {
    observed_at: string
    usage_since: string
    last_source?: SupplyLastSource | null
    partial: boolean
    judge_rules: number
    conflict_rules: number
    rebound_rules: number
    models: { model: string; requests: number; promised: boolean; supported: number; planned: number }[]
    /** Up to three missing accounts per model. Null: incomplete plans; absent: older host. */
    unplanned_accounts?: Record<string, number[]> | null
    rates: { account_id: number; name: string; saved: number | null; effective: number | null; quote: number | null }[]
    price: { ceiling: number; lowest_ceiling: number; excluded: number; excluded_at_lowest: number } | null
  }
  review?: { scopes: number; qualified: number; expires_at: string; issues: ProcurementSupplyIssue[] }
}

export interface SupplyOverviewRow {
  product_id: number
  account_id: number
  public_model: string
  state: SupplyState
  /** Decimal string; null when the rate is unknown. */
  effective_rate: string | null
  reason?: string
  valid_until: string | null
}

export interface SupplyOverviewLine {
  platform: string
  /** Decimal strings; null when the bound is open. */
  min_rate: string | null
  max_rate: string | null
  unbounded: boolean
  invalid: boolean
  product_ids: number[]
  no_sources: boolean
  rows: SupplyOverviewRow[]
}

export interface SupplyOverview {
  dispatchable: boolean
  observed_at: string
  /** Older hosts only returned reviewed scopes, never a complete product roster. */
  products?: SupplyOverviewProduct[]
  /** Backend pre-fills all five states with 0. */
  counts: Record<SupplyState, number>
  lines: SupplyOverviewLine[]
  failed_product_ids?: number[]
}

export async function getSupplyOverview(signal?: AbortSignal): Promise<SupplyOverview> {
  return (await apiClient.get<SupplyOverview>('/admin/supply/overview', { signal })).data
}

export const supplyHolds = ['performance', 'ai', 'expired', 'limited', 'overloaded', 'cooldown'] as const

export interface SupplyAccountImpact {
  account_ids: number[]
  group_ids?: number[]
  switches?: { account_id: number; schedulable: boolean; active: boolean; holds?: (typeof supplyHolds[number])[]; guard_restore?: 'possible' | 'unknown' }[]
  observed_at: string
  products: {
    id: number; name: string; selected: number; enabled: number; if_closed: number; if_opened: number
    models?: {
      last: string[]; reduced: string[]; partial: boolean; expires_at: string
      single_site?: string[]; shared_key?: string[]
    }
  }[]
  timers: { account_id: number; action: 'open' | 'close'; recurrence: 'once' | 'daily'; execute_at: string }[]
  conflicts: { account_id: number; plan_id: number; group_id: number; joined_at: string; removed_at: string | null }[]
  history_incomplete: boolean
}

export const supplyImpactLimit = 100

export async function getSupplyAccountImpact(ids: number[], signal: AbortSignal): Promise<SupplyAccountImpact> {
  return (await apiClient.get<SupplyAccountImpact>('/admin/supply/account-impact', { params: { ids: ids.join(',') }, signal })).data
}
