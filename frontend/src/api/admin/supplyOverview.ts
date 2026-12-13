import { apiClient } from '../client'

// Mirrors backend/internal/service/supply_overview.go (SupplyOverview).
export const SUPPLY_STATES = ['pending', 'verifying', 'sellable', 'observing', 'disabled'] as const
export type SupplyState = (typeof SUPPLY_STATES)[number]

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
  /** Backend pre-fills all five states with 0. */
  counts: Record<SupplyState, number>
  lines: SupplyOverviewLine[]
  failed_product_ids?: number[]
}

export async function getSupplyOverview(): Promise<SupplyOverview> {
  return (await apiClient.get<SupplyOverview>('/admin/supply/overview')).data
}
