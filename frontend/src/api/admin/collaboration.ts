import { apiClient } from '../client'
import { readAgentLedger } from '../agentLedger'
import { saveSiteGroup, type Subsite, type SubsiteGroup } from '../subsites'
import type { AgentSettlementBatch } from './affiliates'

export interface CollaborationSettings {
  teams_enabled: boolean
  subsites_enabled: boolean
}
const settings = '/admin/collaboration/settings'
const root = '/admin/subsites'
export const collaborationAPI = {
  async settings() {
    return (await apiClient.get<CollaborationSettings>(settings)).data
  },
  async saveSettings({ teams_enabled, subsites_enabled }: CollaborationSettings) {
    return (await apiClient.put<CollaborationSettings>(settings, { teams_enabled, subsites_enabled })).data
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
    return (await apiClient.post<AgentSettlementBatch>(`${root}/${id}/settle`, payload, { transformResponse: readAgentLedger })).data
  },
}
