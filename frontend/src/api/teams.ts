import { apiClient } from './client'
import { getAvailable } from './groups'
import { readLedger } from './ledger'
import type { PaginatedResponse } from '@/types'

export type InviteRole = 'admin' | 'member'
export type TeamQuotaPeriod = 'lifetime' | 'monthly'
export interface TeamPolicy {
  quota_limit?: string
  quota_period?: TeamQuotaPeriod
  allowed_group_ids?: number[]
}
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
  my_quota_period?: TeamQuotaPeriod
  my_allowed_group_ids?: number[]
  status: 'active' | 'disabled'
  paused_by_owner?: boolean
  member_count: number
  max_members: number
  max_api_keys: number
  daily_limit_usd?: string
  monthly_limit_usd?: string
  balance?: string
  frozen_balance?: string
}
export type TeamPatch = Partial<TeamProfile & Pick<Team, 'max_members' | 'max_api_keys' | 'daily_limit_usd' | 'monthly_limit_usd'>> & {
  clear_daily_limit?: boolean
  clear_monthly_limit?: boolean
  status?: Team['status']
}
export interface TeamMember extends TeamPolicy {
  team_id: number
  user_id: number
  username: string
  role: Team['my_role']
  status: 'active' | 'suspended'
  quota_used?: string
}
export interface MemberPatch extends TeamPolicy {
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

export function teamAmountUnits(value: string) {
  const [whole, fraction = ''] = value.split('.')
  return BigInt(whole + fraction.padEnd(8, '0'))
}

export function validBalance(value: unknown): value is string {
  return typeof value === 'string' && /^-?\d+(?:\.\d{1,8})?$/.test(value)
}

export interface TeamVerification {
  password: string
  verification?: { code: string }
}
interface DepositPreview {
  balance: string
  frozen_balance: string
  pending_debits: string
  reserved_amount: string
  available: string
  waiting_limit?: string
  active_requests: number
  waiting_requests: number
  review_requests: number
  frozen_mismatch: boolean
}
export interface WalletRequest {
  action: 'deposit' | 'withdraw'
  amount: string
  ref_id: string
}
export interface WalletEntry {
  id: number
  team_id: number
  actor_user_id: number
  action: string
  amount: string
  team_balance_after: string
  user_balance_after?: string
  ref_id: string
  note: string
  created_at: string
}
interface WalletReceipt {
  ledger: WalletEntry
  team_balance: string
  user_balance: string
  idempotent_replay?: boolean
}
export type TeamAccessInput = { kind: 'quota'; requested_quota: string; reason: string }
  | { kind: 'key'; key_name: string; group_id: number; reason: string }
export type TeamDecision = 'approve' | 'reject' | 'cancel'
export type TeamAccess = TeamAccessInput & {
  id: number
  team_id: number
  user_id: number
  username: string
  base_quota: string
  quota_period: TeamQuotaPeriod
  status: 'pending' | 'approved' | 'rejected' | 'expired' | 'claimed' | 'cancelled'
  expires_at: string
  review_note?: string
  key_id?: number
  can_review: boolean
  can_claim: boolean
  can_cancel: boolean
}
export interface AccessPage extends PaginatedResponse<TeamAccess> {
  pending_review: number
  ready_to_claim: number
  my_pending: number
}
export interface TeamActivity {
  id: number
  actor_id: number
  actor_name: string
  action: string
  target_id?: number
  target_name?: string
  object_id?: number
  created_at: string
  details: { kind?: 'quota' | 'key'; amount?: string; quota?: string; previous_quota?: string; group_ids?: number[]; changes?: string[] }
}
export interface TeamAttention {
  pending_invitations: number
  near_limit: { user_id: number; username: string; used: string; limit: string }[]
}
export interface TeamKey {
  id: number
  team_id: number
  user_id: number
  group_id: number
  status: string
  name: string
  key?: string
  quota: number
  quota_used: number
  concurrency_limit: number
  rate_limit_5h: number
  rate_limit_1d: number
  rate_limit_7d: number
  expires_at?: string | null
  ip_whitelist?: string[] | null
  ip_blacklist?: string[] | null
}
export interface KeySettings {
  name: string
  quota: string
  concurrency_limit: number
  rate_limit_5h: string
  rate_limit_1d: string
  rate_limit_7d: string
  ip_whitelist: string[]
  ip_blacklist: string[]
}
export type KeyPatch = Partial<KeySettings> & { status?: 'active' | 'disabled'; expires_at?: string }
export const walletPageSize = 20
export interface InvitationPreview {
  team_id: number
  team_name: string
  inviter_name: string
  role: InviteRole
  expires_at: string
  valid: boolean
  already_member?: boolean
}
export const deliveryStatuses = ['not_requested', 'queued', 'submitted', 'unavailable', 'failed', 'limited', 'unknown'] as const
export type DeliveryStatus = typeof deliveryStatuses[number]
export interface Invitation extends Omit<InvitationPreview, 'valid' | 'already_member'>, TeamPolicy {
  id: number
  invitee_user_id?: number
  invitee_email?: string
  delivery_status?: DeliveryStatus
  invite_type: 'link' | 'direct'
  status: 'pending' | 'accepted' | 'declined' | 'expired' | 'revoked'
  used_count: number
  max_uses: number
}
export interface NewInvitation extends TeamPolicy {
  send_email?: boolean
  role: InviteRole
  invite_type: Invitation['invite_type']
  invitee_user_id?: number
  invitee_email?: string
  expires_in_hours: number
  max_uses: number
}

export function matchesPolicy(actual: TeamPolicy, expected: TeamPolicy) {
  const groups = expected.allowed_group_ids
  return (expected.quota_limit === undefined || teamAmount(actual.quota_limit) === teamAmount(expected.quota_limit))
    && (expected.quota_period === undefined || actual.quota_period === expected.quota_period)
    && (groups === undefined || (Array.isArray(actual.allowed_group_ids) && actual.allowed_group_ids.length === groups.length
      && groups.every(id => actual.allowed_group_ids?.includes(id))))
}

export async function availableTeamGroups(allowed?: number[]) {
  const groups = await getAvailable()
  return groups.filter(g => g.status === 'active' && g.subscription_type === 'standard' && (!allowed?.length || allowed.includes(g.id)))
}

export function teamStatus(team: Team) {
  return team.status === 'disabled' && team.paused_by_owner === true ? 'ownerPaused' : team.status
}

// The service stores Go html.EscapeString(name). Decode one layer for plain text and edits.
export function keyName(name: string) {
  return name.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&#34;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&')
}

export function validIssuedKey(value: unknown): value is string {
  return typeof value === 'string' && /^tk_[a-f0-9]{64}$/.test(value)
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
    return (await apiClient.get<{ items: Team[] }>(root, ledger)).data.items
  },
  async createTeam(name: string) {
    return (await apiClient.post<Team>(root, { name }, ledger)).data
  },
  async getTeamDetail(id: number) {
    return (await apiClient.get<Team>(`${root}/${id}`, ledger)).data
  },
  async updateTeam(id: number, profile: TeamPatch) {
    return (await apiClient.patch<Team>(`${root}/${id}`, profile, ledger)).data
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
  async depositPreview(id: number) {
    return (await apiClient.get<DepositPreview>(`${root}/${id}/wallet/deposit/preview`, ledger)).data
  },
  async walletEntries(id: number, page: number) {
    return (await apiClient.get<PaginatedResponse<WalletEntry>>(`${root}/${id}/wallet/ledger`, {
      ...ledger, params: { page, page_size: walletPageSize },
    })).data
  },
  async transferFunds(id: number, { action, amount, ref_id }: WalletRequest, proof: TeamVerification, wait = false) {
    const settlement = action === 'deposit' && wait ? { wait_for_settlement: true } : {}
    return (await apiClient.post<WalletReceipt>(`${root}/${id}/wallet/${action}`, { amount, ref_id, ...proof, ...settlement }, ledger)).data
  },
  async transferOwnership(id: number, target_user_id: number, proof: TeamVerification) {
    return (await apiClient.post<Team>(`${root}/${id}/transfer-ownership`, { target_user_id, ...proof }, ledger)).data
  },
  async dissolveTeam(id: number, proof: TeamVerification) {
    return (await apiClient.delete<{ team_id: number; owner_user_id: number; refunded_amount: string; owner_balance: string }>(`${root}/${id}`, { data: proof, ...ledger })).data
  },
  async access(id: number, page: number) {
    return (await apiClient.get<AccessPage>(`${root}/${id}/requests`, { params: { page, page_size: 20 } })).data
  },
  async requestAccess(id: number, input: TeamAccessInput) {
    return (await apiClient.post<{ id: number }>(`${root}/${id}/requests`, input)).data
  },
  async decideAccess(id: number, request: number, action: TeamDecision, note: string) {
    return (await apiClient.post<{ id: number }>(`${root}/${id}/requests/${request}/decision`, { action, note })).data
  },
  async claimKey(id: number, request: number, proof: TeamVerification) {
    return (await apiClient.post<TeamKey>(`${root}/${id}/requests/${request}/claim`, proof)).data
  },
  async activity(id: number, page: number) {
    return (await apiClient.get<PaginatedResponse<TeamActivity>>(`${root}/${id}/activity`, { ...ledger, params: { page, page_size: 20 } })).data
  },
  async attention(id: number) {
    return (await apiClient.get<TeamAttention>(`${root}/${id}/attention`)).data
  },
  async teamKeys(id: number) {
    return (await apiClient.get<{ items: TeamKey[]; total: number }>(`${root}/${id}/api-keys`)).data
  },
  async createKey(id: number, settings: KeySettings & { group_id: number; expires_in_days?: number }, proof: TeamVerification) {
    return (await apiClient.post<TeamKey>(`${root}/${id}/api-keys`, { ...settings, ...proof })).data
  },
  async updateKey(id: number, keyId: number, patch: KeyPatch | (TeamVerification & { regenerate_key: true })) {
    return (await apiClient.put<TeamKey>(`${root}/${id}/api-keys/${keyId}`, patch)).data
  },
  async deleteKey(id: number, keyId: number) {
    return (await apiClient.delete<{ deleted: boolean }>(`${root}/${id}/api-keys/${keyId}`)).data
  },
  async listMyInvitations() {
    return (await apiClient.get<{ items: Invitation[] }>(`${invitations}/mine`, ledger)).data.items
  },
  async getInvitationPreview(token: string) {
    return (await apiClient.get<InvitationPreview>(`${invitations}/preview`, { params: { token } })).data
  },
  async acceptInvitationById(id: number) {
    return (await apiClient.post<TeamMember>(`${invitations}/${id}/accept`, undefined, ledger)).data
  },
  async acceptInvitationByToken(token: string) {
    return (await apiClient.post<TeamMember>(`${invitations}/accept`, { token }, ledger)).data
  },
  async declineInvitation(id: number) {
    await apiClient.post(`${invitations}/${id}/decline`)
  },
  async listTeamInvitations(id: number, page: number) {
    return (await apiClient.get<PaginatedResponse<Invitation>>(`${root}/${id}/invitations`, {
      ...ledger, params: { page, page_size: invitationPageSize },
    })).data
  },
  async createInvitation(id: number, payload: NewInvitation) {
    return (await apiClient.post<{ invitation: Invitation; token?: string }>(`${root}/${id}/invitations`, payload, ledger)).data
  },
  async revokeInvitation(id: number, invitationId: number) {
    await apiClient.delete(`${root}/${id}/invitations/${invitationId}`)
  },
}
