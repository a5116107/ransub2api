import { apiClient } from './client'
import { readLedger } from './ledger'
import type { AgentGroupRate, AgentLedgerTotals, AgentUsageSettlement } from '@/types'

interface Brand {
  site_name: string
  site_subtitle: string
  logo_url: string
  contact_url: string
  footer_text: string
}
export interface Subsite extends Brand {
  id: number
  owner_user_id: number
  status: 'pending' | 'active' | 'suspended' | 'closed'
}
export interface SubsiteDomain {
  id: number
  subsite_id: number
  domain: string
  status: 'pending' | 'verified' | 'active' | 'revoked'
  domain_kind?: 'custom' | 'platform'
}
export interface SubsiteDomainReceipt extends SubsiteDomain {
  verification_token: string
}
export interface SubsiteApplication extends Subsite {
  initial_domain?: SubsiteDomain & { verification_token?: string }
}
export interface SubsiteGroup extends AgentGroupRate {
  display_name: string
}
export interface SubsiteCustomer {
  id: number
  username: string
  email: string
  status: string
  balance: string
}
export interface SubsiteLedger {
  totals: AgentLedgerTotals
  entries: AgentUsageSettlement[]
}

export async function saveSiteGroup(path: string, { group_id, display_name, enabled, purchase_multiplier, sell_multiplier }: SubsiteGroup) {
  return (await apiClient.put<{ updated: boolean }>(path, {
    group_id, display_name, enabled, purchase_multiplier, sell_multiplier,
  })).data
}

const root = '/my-sites'
export const customerPageSize = 50
export const subsitesAPI = {
  async list() {
    return (await apiClient.get<Subsite[]>(root)).data
  },
  async openingConfig(signal: AbortSignal) {
    return (await apiClient.get<{
      opening_fee: string
      paid_opening_available?: boolean
      platform_domain_suffixes?: string[]
      platform_prefix_min_length?: number
      platform_reserved_prefixes?: string[]
    }>(`${root}/opening-config`, { signal })).data
  },
  async create(site_name: string, expected_fee: number, payOpeningFee = false, domain?: string | { prefix: string; suffix: string }) {
    return (await apiClient.post<SubsiteApplication>(root, {
      site_name, expected_fee,
      ...(payOpeningFee ? { pay_opening_fee: true } : {}),
      ...(typeof domain === 'string' ? { domain_mode: 'custom', custom_domain: domain } :
        domain ? { domain_mode: 'platform', platform_prefix: domain.prefix, platform_suffix: domain.suffix } : {}),
    })).data
  },
  async detail(id: number) {
    return (await apiClient.get<Subsite>(`${root}/${id}`)).data
  },
  async brand(id: number, { site_name, site_subtitle, logo_url, contact_url, footer_text }: Brand) {
    return (await apiClient.put<{ updated: boolean }>(`${root}/${id}/brand`, {
      site_name, site_subtitle, logo_url, contact_url, footer_text,
    })).data
  },
  async domains(id: number) {
    return (await apiClient.get<SubsiteDomain[]>(`${root}/${id}/domains`)).data
  },
  async addDomain(id: number, domain: string) {
    return (await apiClient.post<SubsiteDomainReceipt>(`${root}/${id}/domains`, { domain })).data
  },
  async verify(id: number, domainId: number) {
    return (await apiClient.post<{ verified: boolean }>(`${root}/${id}/domains/${domainId}/verify`)).data
  },
  async groups(id: number) {
    return (await apiClient.get<SubsiteGroup[]>(`${root}/${id}/groups`)).data
  },
  saveGroup(id: number, group: SubsiteGroup) {
    return saveSiteGroup(`${root}/${id}/groups`, group)
  },
  async customers(id: number, page: number) {
    return (await apiClient.get<SubsiteCustomer[]>(`${root}/${id}/customers`, {
      params: { page, page_size: customerPageSize }, transformResponse: readLedger,
    })).data
  },
  async ledger(id: number) {
    return (await apiClient.get<SubsiteLedger>(`${root}/${id}/ledger`, { transformResponse: readLedger })).data
  },
}
