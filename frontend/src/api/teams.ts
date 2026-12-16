import { apiClient } from './client'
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
    return (await apiClient.get<{ items: TeamMember[] }>(`${root}/${id}/members`)).data.items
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
