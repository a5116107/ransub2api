import { apiClient } from './client'
import { readLedger } from './ledger'
import type { PaginatedResponse } from '@/types'

export type InviteRole = 'admin' | 'member'
export interface TeamProfile {
  name: string
  description: string
  allow_member_key_creation: boolean
}
export interface Team extends TeamProfile {
  id: number
  owner_user_id: number
  my_role: 'owner' | InviteRole
  my_status: string
  status: 'active' | 'disabled'
  member_count: number
  max_members: number
}
export interface TeamMember {
  team_id: number
  user_id: number
  username: string
  role: Team['my_role']
  status: 'active' | 'suspended'
  quota_limit?: string
  quota_used?: string
}
export interface MemberPatch {
  quota_limit?: string
  role?: InviteRole
  status?: TeamMember['status']
}
export interface UsagePeriod {
  start_date: string
  end_date: string
}
export interface UsageTotals {
  requests: number
  input_tokens: number
  output_tokens: number
  cache_tokens: number
  total_cost: string
  actual_cost: string
}
export interface MemberUsage extends UsageTotals {
  user_id: number
  username: string
  role: TeamMember['role'] | 'removed'
  status: TeamMember['status'] | 'removed'
}
export interface UsageSummary extends UsagePeriod, UsageTotals {
  team_id: number
  members: MemberUsage[]
}

// Compare fixed-point amounts without converting to a binary float.
export function teamAmount(value: unknown): string | null {
  if (typeof value !== 'string' || !/^(?:(?:0|[1-9]\d{0,8})(?:\.\d{1,8})?|1000000000(?:\.0{1,8})?)$/.test(value)) return null
  return value.includes('.') ? value.replace(/0+$/, '').replace(/\.$/, '') : value
}
export interface InvitationPreview {
  team_id: number
  team_name: string
  inviter_name: string
  role: InviteRole
  expires_at: string
  valid: boolean
  already_member?: boolean
}
export interface Invitation extends Omit<InvitationPreview, 'valid' | 'already_member'> {
  id: number
  invitee_user_id?: number
  invitee_email?: string
  invite_type: 'link' | 'direct'
  status: 'pending' | 'accepted' | 'declined' | 'expired' | 'revoked'
  used_count: number
  max_uses: number
}
export interface NewInvitation {
  role: InviteRole
  invite_type: Invitation['invite_type']
  invitee_user_id?: number
  invitee_email?: string
  expires_in_hours: number
  max_uses: number
}

export function validInvitationToken(value: unknown): value is string {
  return typeof value === 'string' && /^tinv_[0-9a-f]{48}$/i.test(value)
}

const ledger = { transformResponse: readLedger }
const root = '/teams'
const invitations = `${root}/invitations`
export const invitationPageSize = 20
export const teamsAPI = {
  async listMyTeams() {
    return (await apiClient.get<{ items: Team[] }>(root)).data.items
  },
  async createTeam(name: string) {
    return (await apiClient.post<Team>(root, { name })).data
  },
  async getTeamDetail(id: number) {
    return (await apiClient.get<Team>(`${root}/${id}`)).data
  },
  async updateTeam(id: number, profile: Partial<TeamProfile>) {
    return (await apiClient.patch<Team>(`${root}/${id}`, profile)).data
  },
  async listMembers(id: number) {
    return (await apiClient.get<{ items: TeamMember[] }>(`${root}/${id}/members`, ledger)).data.items
  },
  async updateMember(id: number, user: number, patch: MemberPatch) {
    return (await apiClient.patch<TeamMember>(`${root}/${id}/members/${user}`, patch, ledger)).data
  },
  async resetMemberQuota(id: number, user: number) {
    return (await apiClient.post<TeamMember>(`${root}/${id}/members/${user}/reset-quota`, undefined, ledger)).data
  },
  async removeMember(id: number, user: number) {
    return (await apiClient.delete<{ message: string }>(`${root}/${id}/members/${user}`)).data
  },
  async leaveTeam(id: number) {
    return (await apiClient.post<{ message: string }>(`${root}/${id}/leave`)).data
  },
  async usageSummary(id: number, params: UsagePeriod) {
    return (await apiClient.get<UsageSummary>(`${root}/${id}/usage/summary`, { params, ...ledger })).data
  },
  async memberUsage(id: number, params: UsagePeriod) {
    return (await apiClient.get<{ items: MemberUsage[] }>(`${root}/${id}/usage/members`, { params, ...ledger })).data.items
  },
  async listMyInvitations() {
    return (await apiClient.get<{ items: Invitation[] }>(`${invitations}/mine`)).data.items
  },
  async getInvitationPreview(token: string) {
    return (await apiClient.get<InvitationPreview>(`${invitations}/preview`, { params: { token } })).data
  },
  async acceptInvitationById(id: number) {
    return (await apiClient.post<TeamMember>(`${invitations}/${id}/accept`)).data
  },
  async acceptInvitationByToken(token: string) {
    return (await apiClient.post<TeamMember>(`${invitations}/accept`, { token })).data
  },
  async declineInvitation(id: number) {
    await apiClient.post(`${invitations}/${id}/decline`)
  },
  async listTeamInvitations(id: number, page: number) {
    return (await apiClient.get<PaginatedResponse<Invitation>>(`${root}/${id}/invitations`, {
      params: { page, page_size: invitationPageSize },
    })).data
  },
  async createInvitation(id: number, payload: NewInvitation) {
    return (await apiClient.post<{ invitation: Invitation; token?: string }>(`${root}/${id}/invitations`, payload)).data
  },
  async revokeInvitation(id: number, invitationId: number) {
    await apiClient.delete(`${root}/${id}/invitations/${invitationId}`)
  },
}
