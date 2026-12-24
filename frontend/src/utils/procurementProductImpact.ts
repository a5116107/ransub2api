import type { ProcurementClassification, ProcurementManagementPreview, ProcurementManagementState, ProcurementManagementReview, ProcurementProductImpact, ProcurementWriterReview, ProcurementMonitoringSelection, ProcurementSharedMonitoringPreview, ProcurementSharedMonitoringState, ProcurementMembershipScopeSelection } from '@/api/admin/procurementCatalog'
import type { QualityRulePreset } from '@/api/admin/accountQuality'
import { openAIServiceTiers, openAIReasoningEfforts, validEvaluatedGates, validCandidate, validAvailabilityEvidence, validQualityEvidence, validProcurementQualification, validMessagesEvidenceScope, validGeminiEvidenceScope } from '@/utils/procurementScopeEvidence'
import type { MonitoringProbeCoverage } from '@/types/monitoringProbeBudget'
import { upstreamKeyCapacityState } from '@/utils/upstreamKeyCapacity'

const impactPriceClasses = [
  'admitted', 'rejected_threshold', 'rejected_procurement_range', 'rejected_procurement_source',
  'rejected_procurement_bucket', 'rejected_procurement_catalog_unavailable', 'rejected_procurement_policy_unavailable',
  'rejected_invalid_account_rate', 'rejected_upstream_rate_unavailable', 'rejected_account_sale_rate_mismatch'
] as const

function managementScopeKey({ source_mapping: source, request }: ProcurementMembershipScopeSelection) {
  return JSON.stringify([source.id, source.revision, source.group_revision, source.site_revision,
    request.account_id, request.public_model, Object.entries(request.scope).sort()])
}

// The server sorts the selections. A different order is fine; a different source or request is not.
function sameManagementScopes(actual?: ProcurementMembershipScopeSelection[], expected?: ProcurementMembershipScopeSelection[]) {
  if (!actual || !expected) return actual === expected
  if (actual.length !== expected.length) return false
  const pending = new Set(expected.map(managementScopeKey))
  return actual.every(item => pending.delete(managementScopeKey(item)))
}

type ManagementAuthority = Pick<ProcurementManagementState, 'group_id' | 'version' | 'revision' | 'mode' | 'scope_state' | 'scopes' | 'approved_source_group_ids'>

// Counts and last_run can move independently of the permissions the operator approved.
export function sameProcurementManagementAuthority(actual: ProcurementManagementState, expected: ManagementAuthority): boolean {
  return actual.group_id === expected.group_id && actual.version === expected.version &&
    actual.revision === expected.revision && actual.mode === expected.mode && actual.scope_state === expected.scope_state &&
    JSON.stringify(actual.approved_source_group_ids) === JSON.stringify(expected.approved_source_group_ids) &&
    sameManagementScopes(actual.scopes, expected.scopes)
}

function validManagementScopes(scopes: ProcurementMembershipScopeSelection[] | undefined, ids?: number[], limit = 100): boolean {
  if (!Array.isArray(scopes) || !scopes.length || scopes.length > limit) return false
  const seen = new Set<string>(), covered = new Map<number, number>()
  for (const entry of scopes) {
    const mapping = entry?.source_mapping, request = entry?.request, scope = request?.scope
    if (!entry || Object.keys(entry).sort().join(',') !== 'request,source_mapping' || !mapping ||
      Object.keys(mapping).sort().join(',') !== 'group_revision,id,revision,site_revision' || !Object.values(mapping).every(v => count(v) && v > 0) ||
      !request || Object.keys(request).sort().join(',') !== 'account_id,public_model,scope' || !count(request.account_id) || request.account_id < 1 ||
      ids && !ids.includes(request.account_id) || typeof request.public_model !== 'string' || !request.public_model || request.public_model.length > 200 ||
      !scope) return false
    const native = validMessagesEvidenceScope(scope) || validGeminiEvidenceScope(scope)
    if (scope.model !== request.public_model || !native && (![2, 3, 4, 5].includes(scope.version) || !['responses_http', 'responses_ws_v2', 'chat_http'].includes(scope.protocol) ||
      typeof scope.stream !== 'boolean' || !['text', 'client_function'].includes(scope.capability) ||
      !openAIServiceTiers.includes(scope.service_tier) || !openAIReasoningEfforts.includes(scope.reasoning_effort) ||
      scope.version !== (scope.capability === 'client_function' ? 5 : scope.text_verbosity ? 4 : scope.reasoning_summary || scope.include_encrypted_content ? 3 : 2) || Object.keys(scope).some(k => !['version', 'protocol', 'stream', 'model', 'service_tier', 'reasoning_effort', 'capability', 'reasoning_summary', 'include_encrypted_content', 'text_verbosity'].includes(k)) ||
      scope.reasoning_summary !== undefined && !['auto', 'concise', 'detailed'].includes(scope.reasoning_summary) ||
      scope.text_verbosity !== undefined && !['low', 'medium', 'high'].includes(scope.text_verbosity) ||
      scope.include_encrypted_content !== undefined && typeof scope.include_encrypted_content !== 'boolean')) return false
    const key = managementScopeKey(entry)
    // A platform account can serve many requests, but only one fixed group.
    // Keep legacy state readable for manual recovery; only block new confirmations.
    if (seen.has(key) || ids && covered.has(request.account_id) && covered.get(request.account_id) !== mapping.id) return false
    seen.add(key); covered.set(request.account_id, mapping.id)
  }
  return !ids || ids.every(id => covered.has(id))
}

export function validProcurementManagementState(value: ProcurementManagementState, groupID: number): boolean {
  if (!value || ![1, 2, 3, 4, 5].includes(value.version) || value.group_id !== groupID ||
    ![value.revision, value.current_owned, value.retained_owned, value.manual_memberships].every(count) ||
    !['manual', 'review', 'auto'].includes(value.mode) || value.mode === 'manual' && value.current_owned !== 0 ||
    value.revision === 0 && value.mode !== 'manual') return false
  if (value.last_run !== undefined) {
    const r = value.last_run
    if (value.version < 3 || !r || Object.keys(r).sort().join(',') !== 'added,at,narrowed,pending,protected,removed,state' || !['applied', 'failed'].includes(r.state) || !Number.isFinite(Date.parse(r.at)) || ![r.added, r.removed, r.narrowed, r.pending, r.protected].every(count) || r.added+r.removed+r.narrowed+r.pending+r.protected>(value.version === 5 ? 1000 : 100) || r.state === 'failed' && r.added+r.removed+r.narrowed+r.pending+r.protected !== 0) return false
  }
  if (value.version >= 4 && value.scope_state === 'saved') {
    if (!validDiscoveryGroups(value.approved_source_group_ids, groupID)) return false
  } else if (value.approved_source_group_ids !== undefined) return false
  if (value.version === 1) return value.mode !== 'auto' && value.scopes === undefined && value.scope_state === undefined
  return value.mode === (value.version >= 3 ? 'auto' : 'review') && value.revision > 0 && (value.scope_state === 'saved' ? validManagementScopes(value.scopes) : value.scope_state === 'invalid' && value.scopes === undefined)
}

function validDiscoveryGroups(ids: number[] | undefined, product: number): boolean {
  return Array.isArray(ids) && ids.length > 0 && ids.length <= 100 && ids.every((id, i) => count(id) && id > 0 && id !== product && (i === 0 || id > ids[i - 1]!))
}

export function validProcurementManagementPreview(value: ProcurementManagementPreview, groupID: number, ids: number[],
  expected?: { state: ProcurementManagementState; scopes?: ProcurementMembershipScopeSelection[] }): boolean {
  if (!value || ![1, 2].includes(value.version) || !validProcurementManagementState(value.state, groupID) ||
    !/^[a-f0-9]{64}$/.test(value.fingerprint) || !Number.isFinite(Date.parse(value.observed_at)) ||
    (value.version === 1 ? Date.parse(value.expires_at) - Date.parse(value.observed_at) !== 120000 :
      !Number.isFinite(Date.parse(value.expires_at)) || Date.parse(value.expires_at) - Date.parse(value.observed_at) > 30000 || value.can_confirm && Date.parse(value.expires_at) <= Date.parse(value.observed_at)) || typeof value.can_confirm !== 'boolean' ||
    !Array.isArray(value.memberships) || value.memberships.length !== ids.length || !ids.length || ids.length > 1000 ||
    new Set(ids).size !== ids.length || !value.review?.source_inventory || !Array.isArray(value.review.source_inventory.accounts) || !value.review.writer_review ||
    !validManagementReview(value.review, groupID, value.review.source_inventory.accounts.filter(a => a.in_product).length) ||
    value.review.mode !== value.state.mode) return false
  const reasons = ['scope_constraints_unconfirmed', 'scope_model_not_allowed', 'scope_review_expired', 'membership_missing', 'source_not_approved', 'inventory_incomplete', 'quality_membership_conflict', 'quality_unknown', 'native_membership_conflict', 'native_unknown', 'ownership_unknown']
  const protections = ['quality_protection', 'judge_dependency', 'native_protection', 'manual_restriction']
  const seen = new Set<number>()
  for (const row of value.memberships) {
    if (!row || !ids.includes(row.account_id) || seen.has(row.account_id) || typeof row.account_name !== 'string' || typeof row.claimable !== 'boolean' ||
      !Array.isArray(row.reasons) || row.reasons.some(r => !reasons.includes(r)) || !Array.isArray(row.protections) || row.protections.some(r => !protections.includes(r)) ||
      row.claimable !== (row.reasons.length === 0)) return false
    if (row.ownership !== null && (!row.ownership || row.ownership.version !== 1 || row.ownership.kind !== 'procurement' || !count(row.ownership.revision) || !row.ownership.revision)) return false
    const account = value.review.source_inventory.accounts.find(a => a.account_id === row.account_id)
    if (row.claimable && (!account?.in_product || account.in_approved_sources !== true || !value.review.inventory_complete || !value.review.writer_review.inventory_complete)) return false
    seen.add(row.account_id)
  }
  if (value.version === 1) {
    if (value.state.version === 2 || value.scopes !== undefined || value.scope_reviews !== undefined) return false
  } else {
    if (!validManagementScopes(value.scopes, ids) || !Array.isArray(value.scope_reviews) || value.scope_reviews.length !== value.scopes!.length) return false
    for (const [index, entry] of value.scopes!.entries()) {
      const row = value.scope_reviews[index], product = row?.product_procurement
      if (!validManagementScopeReview(row, entry, groupID, value.observed_at) ||
        value.memberships.find(m => m.account_id === row?.account_id)?.claimable && (!product?.candidate?.in_product || product.evaluated_gates?.state !== 'pass' || !product.evaluated_gates.valid_until || Date.parse(product.evaluated_gates.valid_until) < Date.parse(value.expires_at))) return false
    }
  }
  if (expected) {
    const { state } = expected
    if (state.mode === 'auto' || state.scope_state === 'invalid' || !sameProcurementManagementAuthority(value.state, state)) return false
    // Without an explicit selection, the account form inherits only that account's saved scopes.
    const requested = expected.scopes ?? state.scopes?.filter(s => ids.includes(s.request.account_id))
    if (!sameManagementScopes(value.scopes, requested)) return false
  }
  return value.can_confirm === value.memberships.every(m => m.claimable)
}

export function matchesProcurementReviewSave(draft: ProcurementManagementPreview, written: ProcurementManagementState | undefined, read: ProcurementManagementState): boolean {
  if (draft.version !== 1 && draft.version !== 2) return false
  const expected: ManagementAuthority = {
    group_id: draft.state.group_id, version: draft.version, mode: 'review', revision: draft.state.revision + 1,
    scope_state: draft.version === 2 ? 'saved' : undefined, scopes: draft.scopes
  }
  return [written, read].every(state => !!state && validProcurementManagementState(state, expected.group_id) && sameProcurementManagementAuthority(state, expected))
}

function validManagementScopeReview(row: ProcurementClassification | undefined, entry: ProcurementMembershipScopeSelection, groupID: number, observedAt: string): boolean {
  const product = row?.product_procurement, at = product?.evaluated_gates?.evaluated_at
  return !!row && row.account_id === entry.request.account_id && row.public_model === entry.request.public_model && !!at && validProcurementQualification(row, at) &&
    !!row.scope && JSON.stringify(Object.entries(row.scope).sort()) === JSON.stringify(Object.entries(entry.request.scope).sort()) && !!product && product.version === 3 && product.group_id === groupID &&
    product.price_basis === 'group_default' && product.sale_user_id === undefined && !!at && Number.isFinite(Date.parse(at)) && Date.parse(at) >= Date.parse(observedAt) &&
    !!row.source_observation && row.source_observation.dispatchable === false &&
    ['id', 'revision', 'group_revision', 'site_revision'].every(k => row.source_observation?.[k as keyof typeof row.source_observation] === entry.source_mapping[k as keyof typeof entry.source_mapping]) &&
    validCandidate(product, true) && validEvaluatedGates(row, at) &&
    (!row.quality_evidence || validQualityEvidence(row.quality_evidence, at)) && (!row.availability_evidence || validAvailabilityEvidence(row.availability_evidence, at))
}

// Optional current-supply data must agree with its original scope evidence.
// Failure hides only this observation, never a saved form or membership action.
export function validProcurementSupplyObservation(value: ProcurementManagementPreview): boolean {
  const supply = value.current_supply
  if (!supply || value.version !== 3 || supply.version !== 1 || supply.source !== 'saved_product_scope' ||
    supply.selection_policy !== 'session_affinity_native_allocation' || supply.dispatchable !== false ||
    supply.group_id !== value.state.group_id || supply.management_revision !== value.state.revision || !count(supply.policy_revision) ||
    supply.observed_at !== value.observed_at || supply.read_completed_at !== value.read_completed_at || supply.expires_at !== value.expires_at ||
    !Array.isArray(supply.scopes) || supply.scopes.length > 1000 || !['observed', 'expired', 'unavailable'].includes(supply.state)) return false
  if (supply.state !== 'observed') return supply.scopes.length === 0 && supply.lines === undefined
  const completed = Date.parse(supply.read_completed_at)
  if (!Number.isFinite(completed) || completed < Date.parse(supply.observed_at) || !(completed < Date.parse(supply.expires_at)) ||
    supply.scopes.length !== value.scopes?.length) return false
  const seen = new Set<number>()
  for (const row of supply.scopes) {
    if (!row || !count(row.scope_index) || seen.has(row.scope_index) || value.scopes?.[row.scope_index]?.request.account_id !== row.account_id ||
      !['qualified_member', 'awaiting_membership', 'evidence_failed', 'evidence_pending', 'unconfirmed'].includes(row.state)) return false
    seen.add(row.scope_index)
    const change = value.reconciliation?.changes.find(c => c.account_id === row.account_id)
    const check = change?.checks.find(c => c.scope_index === row.scope_index), review = check?.review, evidence = review?.qualification_evidence
    if (!change || !check || row.membership_state !== change.membership_state) return false
    if (['qualified_member', 'awaiting_membership', 'evidence_failed'].includes(row.state)) {
      if (!review || !evidence || evidence.policy_revision !== supply.policy_revision || !validProcurementQualification(review, evidence.evaluated_at) ||
        !(Date.parse(evidence.evaluated_at) <= completed) || !evidence.valid_until || !(completed < Date.parse(evidence.valid_until))) return false
      if (row.state === 'evidence_failed') {
        if (evidence.state !== 'blocked' || row.reason !== 'evidence_failed') return false
      } else if (evidence.state !== 'qualified' || row.state === 'awaiting_membership' && (row.membership_state !== 'missing' || row.reason !== 'membership_missing') ||
        row.state === 'qualified_member' && (!['current_revision', 'manual', 'other_revision'].includes(row.membership_state) || row.reason !== 'qualified_and_in_product' ||
          !value.review.source_inventory?.accounts.some(a => a.account_id === row.account_id && a.in_product))) return false
    }
  }
  // Validate optional line counts at the observation boundary, not only when
  // the caller also asks for issues. Missing data on older backends stays unknown.
  const lines = supply.lines
  const qualified = new Set(supply.scopes.filter(s => s.state === 'qualified_member').map(s => s.account_id)).size
  if (lines !== undefined && (!lines || !count(lines.qualified_members) || !count(lines.distinct_lines) || !count(lines.unknown_identity) ||
    lines.qualified_members !== qualified || lines.distinct_lines + lines.unknown_identity > qualified ||
    qualified > lines.unknown_identity && lines.distinct_lines === 0)) return false
  return true
}

export function validSupplyIssueKind(kind: string, state: string) {
  const gates = ['price', 'account_controls', 'answer_quality', 'availability', 'component_price', 'model_behavior', 'source_registration', 'source_group', 'cache', 'model_access']
  const pending = ['scope_unconfirmed', 'evidence_unavailable', 'evidence_expired', 'key_capacity_unknown']
  return ['failed', 'pending', 'attention'].includes(state) &&
    (gates.includes(kind) && state !== 'attention' || pending.includes(kind) && state === 'pending' ||
      ['membership_missing', 'key_capacity_full'].includes(kind) && state === 'attention')
}

// This optional result is produced by the original same-snapshot review. It
// links to existing scopes; it is not another qualification calculation.
export function validProcurementSupplyIssues(value: ProcurementManagementPreview): boolean {
  const supply = value.current_supply
  if (!validProcurementSupplyObservation(value) || supply?.state !== 'observed' || !Array.isArray(supply.issues) || supply.issues.length > 32) return false
  const seen = new Set<string>(), covered = new Set<number>()
  const scopes = new Map(supply.scopes.map(s => [s.scope_index, s]))
  for (const issue of supply.issues) {
    if (!issue || !validSupplyIssueKind(issue.kind, issue.state) ||
      seen.has(`${issue.kind}:${issue.state}`) || !Array.isArray(issue.scope_indices) || !issue.scope_indices.length || issue.scope_indices.length > 1000) return false
    seen.add(`${issue.kind}:${issue.state}`)
    for (const [index, scopeIndex] of issue.scope_indices.entries()) {
      const scope = scopes.get(scopeIndex)
      if (!count(scopeIndex) || !scope || index > 0 && scopeIndex <= issue.scope_indices[index - 1]!) return false
      if (issue.kind.startsWith('key_capacity_') ? scope.state !== 'qualified_member' :
        issue.kind === 'membership_missing' ? scope.state !== 'awaiting_membership' :
          issue.kind === 'scope_unconfirmed' ? scope.state !== 'unconfirmed' : !['evidence_failed', 'evidence_pending'].includes(scope.state)) return false
      if (issue.state === 'failed' && scope.state !== 'evidence_failed') return false
      if (issue.kind === 'key_capacity_full' && upstreamKeyCapacityState(scope.upstream_key_capacity) !== 'full' ||
        issue.kind === 'key_capacity_unknown' && upstreamKeyCapacityState(scope.upstream_key_capacity) !== 'unknown') return false
      covered.add(scopeIndex)
    }
  }
  // An empty array must not hide known outstanding scopes. Old/invalid data
  // stays unconfirmed without disabling the original management controls.
  return supply.scopes.every(s => s.state === 'qualified_member' &&
    ['available', 'not_limited'].includes(upstreamKeyCapacityState(s.upstream_key_capacity)) || covered.has(s.scope_index))
}

export function procurementSupplyIssueImpact(value: ProcurementManagementPreview, indices: number[]) {
  const requests = indices.map(index => value.scopes![index]!.request)
  return { scopes: requests.length, accounts: new Set(requests.map(r => r.account_id)).size, models: new Set(requests.map(r => r.public_model)).size }
}

// Preserve the original read allowance: time spent waiting outside the server
// snapshot reduces its remaining lifetime. Receiving a result never renews it.
export function procurementSupplyReviewDeadline(value: ProcurementManagementPreview, elapsedMs: number, receivedAt: number): number {
  const completed = Date.parse(value.read_completed_at ?? ''), observed = Date.parse(value.observed_at)
  const expiry = Date.parse(value.expires_at)
  if (![completed, observed, expiry, elapsedMs, receivedAt].every(Number.isFinite) || elapsedMs < 0 || completed < observed) return receivedAt
  return receivedAt + Math.max(0, expiry - completed - Math.max(0, elapsedMs - (completed - observed)))
}

export function validProcurementManagementReconciliation(value: ProcurementManagementPreview, groupID: number): boolean {
  const r = value?.reconciliation
  const automatic = value?.state?.mode === 'auto' || [5, 6, 7].includes(value?.version)
  const discovery = [6, 7].includes(value?.version) || value?.state?.version >= 4
  const limit = value?.version === 7 || value?.state?.version === 5 ? 1000 : 100
  const scopes = value?.scopes ?? (discovery ? [] : undefined)
  if (!value || ![3, 4, 5, 6, 7].includes(value.version) || !validProcurementManagementState(value.state, groupID) || value.state.version < 2 || value.state.scope_state !== 'saved' ||
    [5,6,7].includes(value.version) && value.state.mode !== 'review' || value.version === 4 && value.state.mode !== 'review' ||
    !(discovery && Array.isArray(scopes) && scopes.length === 0 || validManagementScopes(scopes, undefined, limit)) || !discovery && JSON.stringify(scopes) !== JSON.stringify(value.state.scopes) || typeof value.can_confirm !== 'boolean' || value.version === 3 && value.can_confirm ||
    (value.can_confirm ? !/^[a-f0-9]{64}$/.test(value.fingerprint) : value.fingerprint !== '') || value.scope_reviews !== undefined ||
    !Number.isFinite(Date.parse(value.observed_at)) || !value.read_completed_at || !Number.isFinite(Date.parse(value.read_completed_at)) || Date.parse(value.read_completed_at) < Date.parse(value.observed_at) ||
    !Number.isFinite(Date.parse(value.expires_at)) || Date.parse(value.expires_at) - Date.parse(value.observed_at) > 30000 ||
    !r || ![1,2].includes(r.version) || r.version===2 && !automatic || r.scope !== (discovery ? 'approved_source_authority' : automatic ? 'saved_auto_authority' : 'saved_review_authority') || r.qualification !== 'not_evaluated' || r.can_apply !== (value.version === 4 && value.can_confirm) || r.dispatchable !== false ||
    !Array.isArray(r.changes) || !Array.isArray(value.memberships) || !value.review?.source_inventory || !Array.isArray(value.review.source_inventory.accounts) ||
    !validManagementReview(value.review, groupID, value.review.source_inventory.accounts.filter(a => a.in_product).length) || value.review.mode !== value.state.mode) return false
  if (discovery) {
    if (!validDiscoveryGroups(value.approved_source_group_ids,groupID) || value.state.version >= 4 && JSON.stringify(value.approved_source_group_ids)!==JSON.stringify(value.state.approved_source_group_ids)) return false
    const key = (s: ProcurementMembershipScopeSelection) => JSON.stringify([s.request.public_model,Object.entries(s.request.scope).sort()])
    const templates=new Set(value.state.scopes!.map(key))
    if (scopes!.some(s=>!templates.has(key(s)))) return false
    for (const id of new Set(scopes!.map(s=>s.request.account_id))) {
      if (new Set(scopes!.filter(s=>s.request.account_id===id).map(key)).size!==templates.size) return false
    }
  } else if (value.approved_source_group_ids !== undefined) return false
  const ids = discovery ? value.memberships.map(m=>m?.account_id) : [...new Set(scopes!.map(s => s.request.account_id))].sort((a, b) => a - b), seen = new Set<number>()
  if (discovery && (ids.length>limit || ids.some((id,i)=>!count(id) || id<1 || i>0 && id<=ids[i-1]!) || scopes!.some(s=>!ids.includes(s.request.account_id)))) return false
  if (r.changes.length !== ids.length || value.memberships.length !== ids.length) return false
  const expired = Date.parse(value.read_completed_at) >= Date.parse(value.expires_at)
  if (value.can_confirm && (expired || Date.parse(value.expires_at) <= Date.parse(value.observed_at) || ![5,6,7].includes(value.version) && !r.changes.some(c => ['restore', 'withdraw'].includes(c?.operation)))) return false
  const reasons = ['constraints_passed', 'constraints_failed', 'constraints_unconfirmed', 'scope_model_not_allowed', 'source_changed', 'scope_review_expired']
  const changeReasons = ['constraints_passed', 'constraints_failed', 'constraints_unconfirmed', 'ownership_unknown', 'native_protection', 'manual_membership', 'other_revision', 'other_writer', 'inventory_unconfirmed', 'scope_review_expired', 'scope_model_not_exact', ...(automatic ? ['qualification_pending','model_partial_qualified'] : []), ...(discovery ? ['source_unavailable'] : [])]
  if ((r.version===2)!==r.changes.some(c=>c?.gate_state==='partial')) return false
  for (const [index, change] of r.changes.entries()) {
    const member = value.memberships[index]
    if (!change) return false
    if ((value.version === 4 || automatic) && (change.operation === 'restore' || automatic && change.operation === 'retain' && change.gate_state!=='partial')) {
      const models = [...new Set(scopes!.filter(s => s.request.account_id === change.account_id).map(s => s.request.public_model))].sort()
      if (change.restore_priority !== (change.operation === 'restore' ? 50 : undefined) || models.some(m => m.endsWith('*')) || JSON.stringify(change.restore_allowed_models) !== JSON.stringify(models)) return false
    } else if (change.restore_priority !== undefined || change.restore_allowed_models !== undefined) return false
    const inventory = value.review.source_inventory.accounts.find(a => a.account_id === change.account_id)
    if ( change.account_id !== ids[index] || !member || member.account_id !== change.account_id || typeof member.account_name !== 'string' ||
      typeof member.claimable !== 'boolean' || !Array.isArray(member.reasons) || !Array.isArray(member.protections) ||
      member.ownership !== null && (!member.ownership || member.ownership.version !== 1 || member.ownership.kind !== 'procurement' || !count(member.ownership.revision) || !member.ownership.revision) ||
      !['retain', 'withdraw', 'restore', 'protected', 'unconfirmed'].includes(change.operation) || !changeReasons.includes(change.reason) ||
      !['pass', 'fail', 'unknown', ...(r.version===2?['partial']:[])].includes(change.gate_state) || !Array.isArray(change.checks) || !discovery && !change.checks.length) return false
    const membershipState = member.reasons.includes('ownership_unknown') ? 'unknown' : !inventory?.in_product ? 'missing' : !member.ownership ? 'manual' : member.ownership.revision === value.state.revision ? 'current_revision' : 'other_revision'
    if (change.membership_state !== membershipState) return false
    let state = change.checks.length ? 'pass' : 'unknown'
    const modelStates=new Map<string,boolean>()
    if (!change.checks.length && (!discovery || scopes!.some(s=>s.request.account_id===change.account_id) || !['source_unavailable','native_protection','manual_membership','other_revision','other_writer','ownership_unknown','inventory_unconfirmed','scope_review_expired'].includes(change.reason) || ['restore','retain'].includes(change.operation))) return false
    for (const check of change.checks) {
      if (!check || !count(check.scope_index) || check.scope_index >= scopes!.length || seen.has(check.scope_index) || scopes![check.scope_index]!.request.account_id !== change.account_id ||
        !reasons.includes(check.reason) || check.state !== (check.reason === 'constraints_passed' ? 'pass' : ['constraints_failed', 'scope_model_not_allowed'].includes(check.reason) ? 'fail' : 'unknown') ||
        check.reason === 'scope_review_expired' && !expired || check.reason === 'source_changed' && check.review !== undefined ||
        !check.review && !['source_changed', 'scope_review_expired'].includes(check.reason) || check.review && !validManagementScopeReview(check.review, scopes![check.scope_index]!, groupID, value.observed_at)) return false
      const gates = check.review?.product_procurement?.evaluated_gates
      if (discovery && check.state==='pass' && !value.approved_source_group_ids!.includes(check.review?.product_procurement?.source_approval?.local_group_id ?? 0)) return false
      if (automatic && check.state === 'pass' && check.review?.qualification !== 'qualified' ||
        check.state === 'pass' && (gates?.state !== 'pass' || !gates.valid_until || Date.parse(gates.valid_until) < Date.parse(value.expires_at)) ||
        check.reason === 'constraints_failed' && gates?.state !== 'fail') return false
      if (check.state === 'fail' || check.state === 'unknown' && state === 'pass') state = check.state
      const model=scopes![check.scope_index]!.request.public_model
      modelStates.set(model,(modelStates.get(model) ?? true) && check.state==='pass' && !model.includes('*'))
      seen.add(check.scope_index)
    }
    const partial=automatic && membershipState==='current_revision' && state!=='pass' && [...modelStates.values()].some(Boolean)
    if (change.gate_state==='partial') {
      if (!partial || change.operation!=='retain' || change.reason!=='model_partial_qualified' || member.protections.length || member.reasons.some(reason=>['inventory_incomplete','quality_unknown','native_unknown','quality_membership_conflict','native_membership_conflict'].includes(reason)) || expired) return false
      state='partial'
    } else if (change.reason==='model_partial_qualified') return false
    if (change.gate_state !== state || expired && !['protected', 'unconfirmed'].includes(change.operation) ||
      ['retain', 'restore'].includes(change.operation) && (state !== 'partial' && (state !== 'pass' || change.reason !== 'constraints_passed') || member.protections.length > 0) ||
      change.operation === 'retain' && membershipState !== 'current_revision' || change.operation === 'restore' && membershipState !== 'missing' ||
      change.operation === 'withdraw' && (membershipState !== 'current_revision' || (state === 'fail' ? change.reason !== 'constraints_failed' : !automatic || state !== 'unknown' || !(change.reason === 'qualification_pending' || discovery && !change.checks.length && change.reason === 'source_unavailable')) || member.protections.length > 0) ||
      change.operation === 'protected' && (!['manual_membership', 'other_revision', 'native_protection', 'other_writer'].includes(change.reason) ||
        change.reason === 'manual_membership' && membershipState !== 'manual' || change.reason === 'other_revision' && membershipState !== 'other_revision' ||
        change.reason === 'native_protection' && !member.protections.length || change.reason === 'other_writer' && !member.reasons.some(r => ['quality_membership_conflict', 'native_membership_conflict'].includes(r)))) return false
  }
  return seen.size === scopes!.length
}

const finiteRate = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value) && value >= 0
const count = (value: unknown): value is number => Number.isSafeInteger(value) && Number(value) >= 0

function validWriterReview(review: ProcurementWriterReview): boolean {
  if (!review || review.version !== 1 || review.scope !== 'supply_candidates_and_explicit_writer_targets' ||
    typeof review.inventory_complete !== 'boolean' || !count(review.accounts_examined) || review.accounts_examined > 1000 ||
    ![review.membership_conflicts, review.account_protections, review.historical_only, review.unknown].every(count) ||
    !Array.isArray(review.writers) || review.writers.length > 4002) return false
  const keys = new Set<string>(), accounts = new Set<number>()
  const kinds = ['excel_bps_403', 'oauth_degradation', 'astra_scheduling', 'two_fa_admission', 'account_configuration']
  const reasons = ['configuration_unreadable', 'saved_state_unreadable', 'admission_plan_mismatch', 'not_applicable',
    'moves_all_memberships', 'native_history_not_exclusion', 'removes_product_on_trigger', 'native_account_controls',
    'astra_membership_owner', 'paused_enrollment_can_resume']
  for (const row of review.writers) {
    if (!row || !kinds.includes(row.kind) || typeof row.account_name !== 'string' ||
      row.account_id !== null && (!count(row.account_id) || !row.account_id) ||
      row.enabled !== null && typeof row.enabled !== 'boolean' ||
      !['membership_conflict', 'account_protection', 'historical_only', 'unknown'].includes(row.risk) ||
      ![row.writes_product, row.retained_ownership].every(v => typeof v === 'boolean') ||
      !Array.isArray(row.reasons) || !row.reasons.length || row.reasons.some(r => !reasons.includes(r)) || new Set(row.reasons).size !== row.reasons.length ||
      row.risk !== 'unknown' && row.enabled === null || row.enabled !== true && row.writes_product ||
      row.risk === 'membership_conflict' && !row.writes_product && !row.retained_ownership ||
      row.risk !== 'membership_conflict' && row.writes_product || row.risk === 'historical_only' && row.retained_ownership ||
      row.account_id === null && (!['oauth_degradation', 'astra_scheduling'].includes(row.kind) || row.risk !== 'unknown' || row.enabled !== null || row.account_name !== '' || row.retained_ownership) ||
      row.kind === 'account_configuration' && row.risk !== 'unknown') return false
    const key = `${row.kind}:${row.account_id}`
    if (keys.has(key)) return false
    keys.add(key)
    if (row.account_id !== null) accounts.add(row.account_id)
  }
  return accounts.size <= review.accounts_examined &&
    review.writers.filter(r => r.risk === 'membership_conflict').length === review.membership_conflicts &&
    review.writers.filter(r => r.risk === 'account_protection').length === review.account_protections &&
    review.writers.filter(r => r.risk === 'historical_only').length === review.historical_only &&
    review.writers.filter(r => r.risk === 'unknown').length === review.unknown
}

function validManagementReview(review: ProcurementManagementReview, groupID: number, boundAccounts: number): boolean {
  if (!review || review.version !== 1 || !['manual', 'review', 'auto'].includes(review.mode) || !['current_bindings_and_saved_rule_targets', 'current_bindings_and_approved_sources_and_saved_rule_targets'].includes(review.scope) ||
    typeof review.inventory_complete !== 'boolean' || !count(review.rules_examined) || review.rules_examined > 1000 ||
    ![review.conflicting_rules, review.protection_rules, review.unknown_rules, review.judge_dependency_rules].every(count) ||
    !Array.isArray(review.rules) || review.rules.length !== review.rules_examined ||
    review.writer_review != null && !validWriterReview(review.writer_review)) return false
  const inventory = review.source_inventory
  const includesApproved = inventory?.state === 'approved_sources'
  if (review.scope !== (includesApproved ? 'current_bindings_and_approved_sources_and_saved_rule_targets' : 'current_bindings_and_saved_rule_targets')) return false
  if (inventory != null) {
    if (inventory.version !== 1 || !['original_pool', 'approved_sources', 'unavailable'].includes(inventory.state) || !count(inventory.policy_revision) ||
      !Array.isArray(inventory.groups) || inventory.groups.length > 64 || !Array.isArray(inventory.accounts) || inventory.accounts.length > 1000) return false
    const groupIDs = new Set<number>(), accountIDs = new Set<number>()
    for (const group of inventory.groups) {
      if (!group || !count(group.id) || !group.id || groupIDs.has(group.id) || typeof group.name !== 'string' ||
        !['active', 'inactive', 'unavailable', 'self_source', 'platform_mismatch'].includes(group.state) ||
        includesApproved && (group.state !== 'active' || group.id === groupID)) return false
      groupIDs.add(group.id)
    }
    for (const account of inventory.accounts) {
      if (!account || !count(account.account_id) || !account.account_id || accountIDs.has(account.account_id) || typeof account.name !== 'string' ||
        typeof account.platform !== 'string' || typeof account.status !== 'string' || typeof account.schedulable !== 'boolean' || typeof account.in_product !== 'boolean' ||
        (includesApproved ? typeof account.in_approved_sources !== 'boolean' : account.in_approved_sources !== null) ||
        !account.in_product && (!includesApproved || !account.in_approved_sources)) return false
      accountIDs.add(account.account_id)
    }
    if (inventory.accounts.filter(a => a.in_product).length !== boundAccounts) return false
    if (includesApproved) {
      if (!inventory.policy_revision || !count(inventory.approved_accounts) || !count(inventory.unbound_approved_accounts) ||
        inventory.approved_accounts > 0 && !inventory.groups.length ||
        inventory.accounts.filter(a => a.in_approved_sources).length !== inventory.approved_accounts ||
        inventory.accounts.filter(a => a.in_approved_sources && !a.in_product).length !== inventory.unbound_approved_accounts) return false
    } else if (inventory.approved_accounts !== null || inventory.unbound_approved_accounts !== null ||
      inventory.state === 'original_pool' && inventory.groups.length > 0) return false
  }
  const ids = new Set<number>(), actions = ['connectivity', 'remove_groups', 'isolate_models', 'disable_scheduling', 'remove_models', 'enable_bps', 'observe_only', 'openai_two_fa_admission']
  for (const rule of review.rules) {
    if (!rule || !count(rule.plan_id) || !rule.plan_id || ids.has(rule.plan_id) || !count(rule.account_id) || !rule.account_id || typeof rule.account_name !== 'string' ||
      ![rule.enabled, rule.writes_product, rule.retained_ownership, rule.saved_product_ownership, rule.judge_depends_on_product].every(v => typeof v === 'boolean') ||
      !['membership_conflict', 'account_protection', 'observation', 'unknown'].includes(rule.risk) ||
      (rule.risk === 'unknown' ? rule.action !== 'unknown' : !actions.includes(rule.action)) ||
      !rule.enabled && (rule.writes_product || rule.judge_depends_on_product) || rule.saved_product_ownership && !rule.retained_ownership ||
      rule.writes_product && !['remove_groups', 'isolate_models', 'unknown'].includes(rule.action) ||
      rule.risk === 'membership_conflict' && !rule.writes_product && !rule.saved_product_ownership ||
      ['account_protection', 'observation'].includes(rule.risk) && (rule.writes_product || rule.saved_product_ownership) ||
      rule.risk === 'observation' && rule.retained_ownership) return false
    ids.add(rule.plan_id)
  }
  if (review.rules.filter(r => r.risk === 'membership_conflict').length !== review.conflicting_rules ||
    review.rules.filter(r => r.risk === 'account_protection').length !== review.protection_rules ||
    review.rules.filter(r => r.risk === 'unknown').length !== review.unknown_rules ||
    review.rules.filter(r => r.judge_depends_on_product).length !== review.judge_dependency_rules) return false
  const b = review.budget
  if (!b || ![b.revision, b.minimum_requests_per_day, b.regular_day_capacity, b.unestimated_sources].every(count) || !b.regular_day_capacity ||
    typeof b.enforced !== 'boolean' || typeof b.inventory_complete !== 'boolean' ||
    !Array.isArray(b.reasons) || !Array.isArray(b.warnings) || [...b.reasons, ...b.warnings].some(r => typeof r !== 'string') ||
    !Number.isFinite(Date.parse(b.window_start)) || !Number.isFinite(Date.parse(b.window_end)) || Date.parse(b.window_end) - Date.parse(b.window_start) !== 86400000) return false
  const state = !b.enforced ? 'not_enforced' : b.reasons.length ? 'insufficient' : !b.inventory_complete || b.unestimated_sources || b.warnings.length ? 'partial' : 'known_lower_bound_fits'
  return b.state === state
}

// Fail closed on an unknown/inconsistent contract; never turn a missing result
// into a zero-cost supplier or a green eligibility badge.
export function observationRecipePreset(preset: QualityRulePreset): boolean {
  const config = preset?.pelican_config
  return !!preset && count(preset.id) && preset.id > 0 && preset.enabled === true && typeof preset.name === 'string' &&
    !!config && ['candy', 'random_reasoning'].includes(config.question_kind ?? '') &&
    (!config.test_channel || config.test_channel === 'account') && config.quality?.action === 'observe_only'
}

function validMonitoringRecipe(value: ProcurementProductImpact, presetID?: number): boolean {
  const r = value.monitoring_recipe, source = value.management_review?.source_inventory
  if (presetID == null) return r == null
  if (!r || ![1, 2, 3].includes(r.version) || r.preset_id !== presetID || typeof r.preset_name !== 'string' ||
    !Number.isFinite(Date.parse(r.preset_updated_at)) || !count(r.source_policy_revision) || !source ||
    r.source_policy_revision !== source.policy_revision) return false
  if (r.version === 1) {
    if (r.distribution_review != null) return false
  } else {
    const d = r.distribution_review
    if (!d || !['ready', 'conflict', 'unknown'].includes(d.state) || !count(d.examined_accounts) || d.examined_accounts > 1000 ||
      !Array.isArray(d.conflicts) || d.conflicts.length > d.examined_accounts) return false
    if (d.state === 'unknown') {
      if (d.examined_accounts !== 0 || d.conflicts.length !== 0) return false
    } else {
      if (source.state !== 'approved_sources' || !count(r.accounts) || !r.accounts || d.examined_accounts !== r.accounts ||
        (d.state === 'conflict') !== (d.conflicts.length > 0)) return false
      const plans = new Set<number>()
      let previousAccount = 0
      for (const row of d.conflicts) {
        if (!row || !count(row.account_id) || row.account_id <= previousAccount || !count(row.plan_id) || !row.plan_id ||
          plans.has(row.plan_id) || typeof row.enabled !== 'boolean' ||
          !source.accounts.some(a => a.account_id === row.account_id && a.in_approved_sources === true)) return false
        previousAccount = row.account_id
        plans.add(row.plan_id)
      }
    }
  }
  const application = r.application_review
  if (r.version < 3 && application != null) return false
  if (source.state !== 'approved_sources') return r.state === 'sources_unavailable' && r.accounts === null && r.demand == null && application == null
  if (r.accounts !== source.approved_accounts || !count(r.accounts)) return false
  if (r.accounts === 0) return r.state === 'no_approved_accounts' && r.demand == null && application == null
  const d = r.demand, c = d?.coverage
  if (r.state !== 'previewed' || !d || !c || d.additional_plans !== r.accounts ||
    ![d.current_minimum_requests_per_day, d.delta_minimum_requests_per_day, c.minimum_total_requests_per_day, c.regular_day_capacity, c.budget_revision].every(count) ||
    c.minimum_total_requests_per_day !== d.current_minimum_requests_per_day + d.delta_minimum_requests_per_day ||
    !validProcurementRecipeCoverage(c)) return false
  if (r.version === 3) {
    if (!application || typeof application.can_confirm !== 'boolean' || !/^[a-f0-9]{64}$/.test(application.fingerprint) ||
      !Number.isFinite(Date.parse(application.observed_at)) || Date.parse(application.expires_at) - Date.parse(application.observed_at) !== 120000 ||
      Date.parse(application.observed_at) !== Date.parse(c.observed_at) || Date.parse(value.observed_at) < Date.parse(application.observed_at) ||
      application.can_confirm !== (value.group_status === 'active' && r.distribution_review?.state === 'ready' && c.enforced && c.can_save)) return false
  }
  return true
}

function validProcurementRecipeCoverage(c: MonitoringProbeCoverage): boolean {
  return !!c && [c.minimum_total_requests_per_day, c.regular_day_capacity, c.budget_revision].every(count) &&
    typeof c.enforced === 'boolean' && typeof c.can_save === 'boolean' && Array.isArray(c.blocking_reasons) && Array.isArray(c.warnings) &&
    [...c.blocking_reasons, ...c.warnings].every(v => typeof v === 'string') &&
    c.can_save === (!c.enforced || c.blocking_reasons.length === 0) && Number.isFinite(Date.parse(c.observed_at)) &&
    !!c.schedule_window_start && !!c.schedule_window_end && Date.parse(c.schedule_window_end) - Date.parse(c.schedule_window_start) === 86400000
}

export function validProcurementSharedMonitoringState(v: ProcurementSharedMonitoringState): boolean {
  if (!v || v.version !== 1 || !count(v.revision) || !Number.isFinite(Date.parse(v.observed_at)) ||
    !Array.isArray(v.products) || v.products.length > 20 || !Array.isArray(v.plans) || v.plans.length > 1000 ||
    v.revision === 0 && (v.products.length > 0 || v.plans.length > 0)) return false
  if (v.maintenance !== undefined) {
    const m = v.maintenance
    if (!m || typeof m.enabled !== 'boolean' || !['waiting', 'current', 'updated', 'blocked', 'manual'].includes(m.state) ||
      !['awaiting_tick', 'compatible', 'manual', 'sources_unavailable', 'invalid_preset', 'inputs_changed', 'write_failed', 'budget_disabled', 'budget_exceeded', 'too_many_accounts', 'product_missing', 'managed_plan_missing', 'managed_plan_changed', 'managed_plan_running', 'existing_observation_plan', 'invalid_requirements', 'observation_settings_conflict', 'native_model_limit', 'schedule_timezones_conflict', 'invalid_merged_plan'].includes(m.reason) ||
      !Number.isFinite(Date.parse(m.changed_at)) || !count(m.created) || !count(m.updated) || !count(m.paused) || m.created + m.updated + m.paused > 1000 ||
      m.enabled === (m.state === 'manual') || v.revision === 0) return false
    const changes = m.created + m.updated + m.paused
    if (m.state === 'manual' && (m.reason !== 'manual' || changes !== 0) ||
      m.state === 'waiting' && (m.reason !== 'awaiting_tick' || changes !== 0) ||
      m.state === 'current' && (m.reason !== 'compatible' || changes !== 0) ||
      m.state === 'updated' && (m.reason !== 'compatible' || changes === 0) ||
      m.state === 'blocked' && (['manual', 'awaiting_tick', 'compatible'].includes(m.reason) || changes !== 0)) return false
  }
  let previous = 0
  for (const p of v.products) {
    if (!p || !count(p.product_id) || p.product_id <= previous || !count(p.preset_id) || !p.preset_id) return false
    previous = p.product_id
  }
  previous = 0
  const ids = new Set<number>()
  for (const p of v.plans) {
    if (!p || !count(p.account_id) || p.account_id <= previous || !count(p.plan_id) || !p.plan_id || ids.has(p.plan_id) ||
      !['managed', 'paused', 'managed_plan_missing', 'managed_plan_changed', 'managed_plan_running'].includes(p.state) || typeof p.enabled !== 'boolean' ||
      p.state === 'managed' && !p.enabled || p.state === 'paused' && p.enabled || p.state === 'managed_plan_missing' && p.enabled) return false
    previous = p.account_id; ids.add(p.plan_id)
  }
  return true
}

export function validProcurementSharedMonitoringPreview(v: ProcurementSharedMonitoringPreview, selections: ProcurementMonitoringSelection[], releaseOwnership = false): boolean {
  if (!v || ![1, 2].includes(v.version) || v.scope !== 'approved_sources_only' || !Number.isFinite(Date.parse(v.observed_at)) ||
    !Array.isArray(v.products) || v.version === 1 && !v.products.length || v.products.length !== selections.length || v.products.length > 20 ||
    !Array.isArray(v.accounts) || v.accounts.length > 1000 || !count(v.requirements) || !count(v.shared_accounts)) return false
  const productCounts = new Map<number, number>()
  let previous = 0
  for (const row of v.products) {
    if (!row || !count(row.product_id) || row.product_id <= previous || typeof row.name !== 'string' || !count(row.source_revision) ||
      !selections.some(s => s.product_id === row.product_id && s.preset_id === row.preset_id) ||
      !['approved_sources', 'sources_unavailable', 'no_approved_accounts', 'product_inactive'].includes(row.state) ||
      row.accounts !== null && (!count(row.accounts) || row.accounts > 1000) ||
      row.state === 'approved_sources' && (!count(row.accounts) || row.accounts === 0) ||
      row.state === 'no_approved_accounts' && row.accounts !== 0 || row.state === 'sources_unavailable' && row.accounts !== null) return false
    productCounts.set(row.product_id, 0); previous = row.product_id
  }
  let requirements = 0, shared = 0
  previous = 0
  const managedConflicts = ['managed_plan_missing', 'managed_plan_changed', 'managed_plan_running']
  const reasons = ['compatible', 'invalid_requirements', 'invalid_preset', 'observation_settings_conflict', 'native_model_limit', 'schedule_timezones_conflict', 'invalid_merged_plan', 'existing_observation_plan', ...(v.version === 2 ? managedConflicts : [])]
  for (const row of v.accounts) {
    if (!row || !count(row.account_id) || row.account_id <= previous || typeof row.name !== 'string' ||
      !Array.isArray(row.product_ids) || !row.product_ids.length || row.product_ids.length > 20 ||
      !row.product_ids.every((id, i) => productCounts.has(id) && (i === 0 || id > row.product_ids[i - 1]!)) ||
      !['compatible', 'conflict'].includes(row.state) || !reasons.includes(row.reason) ||
      (row.state === 'compatible') !== (row.reason === 'compatible') ||
      !Array.isArray(row.models) || row.models.length > 50 || new Set(row.models).size !== row.models.length || !row.models.every(m => typeof m === 'string' && m.length > 0) ||
      typeof row.cron_expression !== 'string' || (row.models.length > 0) !== (row.cron_expression.length > 0) ||
      row.state === 'compatible' && !row.models.length ||
      v.version === 1 && row.reason !== 'existing_observation_plan' && (row.existing_plan_id != null || row.existing_enabled != null) ||
      v.version === 2 && ((row.existing_plan_id == null) !== (row.existing_enabled == null) || row.existing_plan_id != null && (!count(row.existing_plan_id) || row.existing_plan_id === 0 || typeof row.existing_enabled !== 'boolean')) ||
      row.reason === 'existing_observation_plan' && (!count(row.existing_plan_id) || !row.existing_plan_id || typeof row.existing_enabled !== 'boolean')) return false
    for (const id of row.product_ids) productCounts.set(id, productCounts.get(id)! + 1)
    requirements += row.product_ids.length; shared += Number(row.product_ids.length > 1); previous = row.account_id
  }
  if (v.products.some(p => (p.accounts ?? 0) !== productCounts.get(p.product_id)) || requirements !== v.requirements || shared !== v.shared_accounts) return false
  const incomplete = v.products.some(p => p.state !== 'approved_sources')
  let orphanConflict = false
  if (v.version === 2) {
    const r = v.application_review
    if (!r || !count(r.revision) || r.revision >= Number.MAX_SAFE_INTEGER || typeof r.can_confirm !== 'boolean' || typeof r.release_ownership !== 'boolean' || r.release_ownership !== releaseOwnership ||
      releaseOwnership && selections.length > 0 || Date.parse(r.observed_at) !== Date.parse(v.observed_at) ||
      Date.parse(r.expires_at) - Date.parse(r.observed_at) !== 120000 || !/^[0-9a-f]{64}$/.test(r.fingerprint) ||
      !Array.isArray(r.changes) || r.changes.length > 1000) return false
    const seen = new Set<number>()
    previous = 0
    for (const c of r.changes) {
      if (!c || !count(c.account_id) || c.account_id <= previous || !['create', 'update', 'retain', 'pause', 'retain_paused', 'release', 'conflict'].includes(c.operation) ||
        !['compatible', ...reasons].includes(c.reason) || (c.operation === 'conflict') !== (c.reason !== 'compatible') ||
        c.operation === 'create' && c.plan_id != null || !['create', 'conflict'].includes(c.operation) && (!count(c.plan_id) || !c.plan_id) ||
        c.plan_id != null && (!count(c.plan_id) || !c.plan_id)) return false
      const account = v.accounts.find(a => a.account_id === c.account_id)
      if (account ? (account.reason !== c.reason || (account.state === 'compatible' ? !['create', 'update', 'retain'].includes(c.operation) : c.operation !== 'conflict')) : !['pause', 'retain_paused', 'release', 'conflict'].includes(c.operation)) return false
      if (c.operation === 'release' && !releaseOwnership || releaseOwnership && c.operation !== 'release' && c.operation !== 'conflict') return false
      orphanConflict ||= !account && c.operation === 'conflict'
      previous = c.account_id; seen.add(c.account_id)
    }
    if (v.accounts.some(a => !seen.has(a.account_id))) return false
  } else if (v.application_review != null) return false
  if (v.state !== (incomplete ? 'incomplete' : orphanConflict || v.accounts.some(a => a.state === 'conflict') ? 'conflict' : 'compatible')) return false
  const computable = !incomplete && !orphanConflict && (v.accounts.length > 0 || v.version === 2) && v.accounts.every(a => a.models.length > 0 && !managedConflicts.includes(a.reason))
  if (!computable) return v.application_review?.can_confirm !== true && v.coverage == null && v.current_minimum_requests_per_day === null && v.delta_minimum_requests_per_day === null
  const c = v.coverage
  return !!c && validProcurementRecipeCoverage(c) && Date.parse(c.observed_at) === Date.parse(v.observed_at) &&
    count(v.current_minimum_requests_per_day) && typeof v.delta_minimum_requests_per_day === 'number' && (v.version === 1 ? count(v.delta_minimum_requests_per_day) : Number.isSafeInteger(v.delta_minimum_requests_per_day)) &&
    (v.version !== 2 || v.application_review!.can_confirm === (v.state === 'compatible' && (selections.length === 0 || c.enforced && c.can_save))) &&
    c.minimum_total_requests_per_day === v.current_minimum_requests_per_day + v.delta_minimum_requests_per_day
}

export function validProcurementProductImpact(value: ProcurementProductImpact, groupID: number, presetID?: number): boolean {
  if (!value || value.version !== 1 || !Number.isFinite(Date.parse(value.observed_at)) ||
    !['active', 'inactive'].includes(value.group_status) || typeof value.gate_enabled !== 'boolean' ||
    !count(value.bound_accounts) || value.bound_accounts > 1000 || !count(value.considered_accounts) ||
    value.considered_accounts > value.bound_accounts || !count(value.user_override_count) ||
    value.management_review != null && !validManagementReview(value.management_review, groupID, value.bound_accounts) ||
    !validMonitoringRecipe(value, presetID)) return false
  const report = value.report
  if (!report || report.group_id !== groupID || typeof report.group_name !== 'string' || typeof report.platform !== 'string' ||
    typeof report.effective_gate !== 'boolean' || report.assumed_enabled != null && typeof report.assumed_enabled !== 'boolean' || report.model_counts_scope !== 'account_price_only' ||
    ![report.default_d, report.min_effective_d, report.threshold_default, report.threshold_min_d].every(finiteRate) ||
    report.min_effective_d > report.default_d || report.threshold_min_d > report.threshold_default ||
    !Array.isArray(report.verdicts) || report.verdicts.length !== value.considered_accounts) return false
  const supported = ['openai', 'anthropic', 'gemini', 'grok', 'antigravity'].includes(report.platform)
  if (report.effective_gate !== supported || Boolean(report.assumed_enabled) !== (supported && !value.gate_enabled)) return false
  const ids = new Set<number>()
  return report.verdicts.every(row => {
    if (!row || !count(row.account_id) || row.account_id === 0 || ids.has(row.account_id) || typeof row.name !== 'string' ||
      typeof row.platform !== 'string' || !(impactPriceClasses as readonly string[]).includes(row.class) ||
      !['manual', 'upstream_probe_sync'].includes(row.rate_source) || !finiteRate(row.estimated_cost_rate) ||
      !['saved', 'default', 'invalid_fallback'].includes(row.estimated_cost_source) ||
      row.account_rate != null && !finiteRate(row.account_rate) || row.effective_upstream_rate != null && !finiteRate(row.effective_upstream_rate) ||
      row.rejected_under_min_d != null && typeof row.rejected_under_min_d !== 'boolean' ||
      row.warnings != null && (!Array.isArray(row.warnings) || row.warnings.some(warning => typeof warning !== 'string')) ||
      row.class === 'admitted' && supported && row.effective_upstream_rate == null) return false
    ids.add(row.account_id)
    return true
  })
}
