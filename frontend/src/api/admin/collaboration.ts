import { apiClient } from '../client'
import { readLedger } from '../ledger'
import { saveSiteGroup, type Subsite, type SubsiteGroup } from '../subsites'
import type { AgentSettlementBatch } from './affiliates'

export interface CollaborationSettings {
  teams_enabled: boolean
  subsites_enabled: boolean
  subsite_platform_domain_suffixes?: string[] | null
  subsite_platform_reserved_prefixes?: string[]
  subsite_platform_prefix_min_length?: number
}
const settings = '/admin/collaboration/settings'
const root = '/admin/subsites'
export const collaborationAPI = {
  async settings() {
    return (await apiClient.get<CollaborationSettings>(settings)).data
  },
  async saveSettings(settingsInput: CollaborationSettings) {
    return (await apiClient.put<CollaborationSettings>(settings, settingsInput)).data
  },
  async list() {
    return (await apiClient.get<Subsite[]>(root)).data
  },
  async setStatus(id: number, status: Exclude<Subsite['status'], 'pending'>) {
    return (await apiClient.put<{ updated: boolean }>(`${root}/${id}/status`, { status })).data
  },
  async groups(id: number) {
    return (await apiClient.get<SubsiteGroup[]>(`${root}/${id}/groups`)).data
  },
  saveGroup(id: number, group: SubsiteGroup) {
    return saveSiteGroup(`${root}/${id}/groups`, group)
  },
  async settle(id: number, payload: { start: string; end: string; operation_id: string }) {
    return (await apiClient.post<AgentSettlementBatch>(`${root}/${id}/settle`, payload, { transformResponse: readLedger })).data
  },
}
