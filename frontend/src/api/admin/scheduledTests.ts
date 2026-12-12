/**
 * Admin Scheduled Tests API endpoints
 * Handles scheduled test plan management for account connectivity monitoring
 */

import { apiClient } from '../client'
import { readUpstreamCacheProbeRun, validUpstreamCacheProbeValidity } from './upstreamCacheProbe'
import { validModelTraceValidity } from './modelTrace'
import type {
  ScheduledTestPlan,
  ScheduledTestResult,
  CreateScheduledTestPlanRequest,
  UpdateScheduledTestPlanRequest
} from '@/types'

function readResult<T extends ScheduledTestResult>(result: T): T {
  if (result.modeltrace_validity !== undefined && (result.pelican_config?.question_kind !== 'modeltrace' || !validModelTraceValidity(result.pelican_config.modeltrace_result, result.modeltrace_validity))) {
    result = { ...result, modeltrace_validity: undefined }
  }
  const config = result.pelican_config
  if (config?.cache_probe_result !== undefined) {
    try {
      const run = readUpstreamCacheProbeRun(config.cache_probe_result)
      const account = (result as T & { account_id?: number }).account_id
      if (config.question_kind !== 'upstream_cache' || config.model_id !== run.settings.model || account !== undefined && account !== run.account_id ||
        config.cache_probe && Object.keys(run.settings).some(key => JSON.stringify(config.cache_probe?.[key as keyof typeof run.settings]) !== JSON.stringify(run.settings[key as keyof typeof run.settings]))) {
        throw new Error('INVALID_UPSTREAM_CACHE_PROBE_RESULT')
      }
    } catch {
      // Withdraw this record only; one malformed observation must not hide the
      // other accounts' history. Undefined means missing, null means rejected.
      return { ...result, cache_probe_validity: undefined, pelican_config: { ...config, cache_probe_result: null } }
    }
  }
  if (result.cache_probe_validity !== undefined && (config?.question_kind !== 'upstream_cache' || !validUpstreamCacheProbeValidity(result.cache_probe_validity) ||
    result.cache_probe_validity.route.status === 'matching' && config?.cache_probe_result?.status !== 'completed')) {
    return { ...result, cache_probe_validity: undefined }
  }
  return result
}

/**
 * List all scheduled test plans for an account
 * @param accountId - Account ID
 * @returns List of scheduled test plans
 */
export async function listByAccount(accountId: number): Promise<ScheduledTestPlan[]> {
  const { data } = await apiClient.get<ScheduledTestPlan[]>(
    `/admin/accounts/${accountId}/scheduled-test-plans`
  )
  return data ?? []
}

/**
 * Create a new scheduled test plan
 * @param req - Plan creation request
 * @returns Created plan
 */
export async function create(req: CreateScheduledTestPlanRequest, options?: { signal?: AbortSignal }): Promise<ScheduledTestPlan> {
  const { data } = await apiClient.post<ScheduledTestPlan>(
    '/admin/scheduled-test-plans',
    req,
    options
  )
  return data
}

/**
 * Update an existing scheduled test plan
 * @param id - Plan ID
 * @param req - Fields to update
 * @returns Updated plan
 */
export async function update(id: number, req: UpdateScheduledTestPlanRequest): Promise<ScheduledTestPlan> {
  const { data } = await apiClient.put<ScheduledTestPlan>(
    `/admin/scheduled-test-plans/${id}`,
    req
  )
  return data
}

/**
 * Delete a scheduled test plan
 * @param id - Plan ID
 */
export async function deletePlan(id: number, ownership?: { fence: string; confirm: true }): Promise<void> {
  if (ownership) await apiClient.delete(`/admin/scheduled-test-plans/${id}`, { data: ownership })
  else await apiClient.delete(`/admin/scheduled-test-plans/${id}`)
}

/**
 * List test results for a plan
 * @param planId - Plan ID
 * @param limit - Optional max number of results to return
 * @returns List of test results
 */
export async function listResults(planId: number, limit?: number, includeContent = true): Promise<ScheduledTestResult[]> {
  const { data } = await apiClient.get<ScheduledTestResult[]>(
    `/admin/scheduled-test-plans/${planId}/results`,
    {
      params: { limit, include_content: includeContent }
    }
  )
  return (data ?? []).map(readResult)
}

export async function getResult(planId: number, resultId: number): Promise<ScheduledTestResult> {
  const started = performance.now()
  const { data } = await apiClient.get<ScheduledTestResult>(`/admin/scheduled-test-plans/${planId}/results/${resultId}`)
  if (data.tool_call_validity) data.tool_call_validity = { ...data.tool_call_validity, readStarted: started }
  if (data.modeltrace_validity) data.modeltrace_validity = { ...data.modeltrace_validity, readStarted: started }
  if (data.cache_probe_validity) data.cache_probe_validity = { ...data.cache_probe_validity, readStarted: started }
  return readResult(data)
}

export interface PelicanHistoryResult extends ScheduledTestResult {
  account_id: number
  account_name: string
}
// accountId narrows the history to one account; omit it for every account.
export async function listPelicanHistory(beforeId = 0, accountId?: number): Promise<{ items: PelicanHistoryResult[]; next_cursor: number }> {
  const params = accountId ? { before_id: beforeId, account_id: accountId } : { before_id: beforeId }
  const { data } = await apiClient.get<{ items: PelicanHistoryResult[]; next_cursor: number }>('/admin/pelican-test-results', { params })
  return { ...data, items: (data.items ?? []).map(readResult) }
}

export const scheduledTestsAPI = {
  listPelicanHistory,
  getResult,
  listByAccount,
  create,
  update,
  delete: deletePlan,
  listResults
}

export default scheduledTestsAPI
