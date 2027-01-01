import { apiClient } from '../client'
import type { ChannelBinding } from './upstreamChannels'

type ID = number | string
export interface PoolSettings {
  name: string
  concurrency: number
  revision: number
}
export interface PoolLine {
  account_id: ID
  name: string
  platform: string
  group_ids: ID[] | null
  remote_group: string
  remote_id?: string
  concurrency: number
  in_use: number | null
  observed_rate?: number
  rate_at?: string
  observed_models?: string[]
}
export interface UpstreamPool extends PoolSettings {
  id: ID
  kind: string
  base_url: string
  in_use: number | null
  lines: PoolLine[] | null
}
export interface PoolList {
  items: UpstreamPool[]
  bindings: Record<string, Pick<ChannelBinding, 'deleted' | 'channel'> & { channel_id: ID }>
  can_edit_settings?: boolean
}

const endpoint = '/admin/accounts/upstream-pools'

// Preserve BIGINT identities, including account IDs used as directory keys. Never
// send a rounded ID in a PUT or combine adjacent accounts on older browsers.
function readPools(raw: string, _headers: unknown, status?: number) {
  if (status && status >= 400) {
    try { return JSON.parse(raw) } catch { return raw }
  }
  return JSON.parse(raw, (_key: string, value: unknown, context?: { source?: string }) => {
    if (typeof value !== 'number' || !Number.isInteger(value) || Number.isSafeInteger(value)) return value
    if (!context?.source) throw new RangeError('Pool identity precision unavailable')
    return context.source
  })
}

export async function listUpstreamPools(signal: AbortSignal) {
  return (await apiClient.get<PoolList>(endpoint, { signal, transformResponse: readPools })).data
}

export async function updatePoolSettings(id: ID, { name, concurrency, revision }: PoolSettings, signal: AbortSignal) {
  return (await apiClient.put<PoolSettings>(`${endpoint}/${id}`, { name, concurrency, revision }, { signal })).data
}
