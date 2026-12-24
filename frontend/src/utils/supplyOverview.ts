import { supplyHolds, type SupplyAccountImpact, type SupplyOverview, type SupplyOverviewProduct } from '@/api/admin/supplyOverview'
import { validSupplyIssueKind } from './procurementProductImpact'

const count = (value: number) => Number.isSafeInteger(value) && value >= 0
const rate = (value: number | null) => value === null || Number.isFinite(value) && value >= 0
const date = (value: string) => typeof value === 'string' && Number.isFinite(Date.parse(value))

// Keep the roster usable on mixed versions, but never show a malformed summary
// as a clean bill of health. Counts are accounts, not capacity or failover slots.
function validRisks(p: SupplyOverviewProduct) {
  const r = p.risks
  if (!r || !date(r.observed_at) || !date(r.usage_since) || Date.parse(r.usage_since) >= Date.parse(r.observed_at) ||
    typeof r.partial !== 'boolean' || ![r.judge_rules, r.conflict_rules, r.rebound_rules].every(count) || r.rebound_rules > r.conflict_rules ||
    !Array.isArray(r.models) || !Array.isArray(r.rates) || r.rates.length !== p.enabled_accounts) return false
  const price = r.price
  if (price !== null && (!price || price.ceiling == null || price.lowest_ceiling == null || !rate(price.ceiling) || !rate(price.lowest_ceiling) || price.lowest_ceiling > price.ceiling ||
    !count(price.excluded) || !count(price.excluded_at_lowest) || price.excluded > price.excluded_at_lowest || price.excluded_at_lowest > r.rates.length)) return false
  return r.models.every(m => m && typeof m.model === 'string' && m.model && typeof m.promised === 'boolean' && count(m.requests) && count(m.planned) && count(m.supported) && m.planned <= m.supported && m.supported <= p.enabled_accounts) &&
    new Set(r.models.map(m => m.model)).size === r.models.length &&
    r.rates.every(a => a && count(a.account_id) && a.account_id > 0 && typeof a.name === 'string' && [a.saved, a.effective, a.quote].every(rate)) &&
    new Set(r.rates.map(a => a.account_id)).size === r.rates.length
}

// Never infer a supplier from current membership. Older servers omit this field;
// only an explicit null with no traffic means that no usage was found.
function lastSource(r: NonNullable<SupplyOverviewProduct['risks']>) {
  const last = r.last_source
  if (last === null && !r.models.some(m => m.requests > 0)) return null
  if (!last || !date(last.observed_at) || Date.parse(last.observed_at) < Date.parse(r.usage_since) ||
    Date.parse(last.observed_at) > Date.parse(r.observed_at) || !count(last.account_id) || !last.account_id ||
    typeof last.model !== 'string' || !last.model.trim() || !r.models.some(m => m.requests > 0) && !r.partial) return undefined
  if (last.status === 'pending' || last.status === 'conflict') {
    return { status: last.status, observed_at: last.observed_at, account_id: last.account_id, model: last.model }
  }
  const decimal = (id: unknown) => typeof id === 'string' && /^[1-9]\d{0,18}$/.test(id) && (id.length < 19 || id <= '9223372036854775807')
  if (last.status === 'verified' && decimal(last.supplier_group_id) && decimal(last.provider_id) &&
    (last.provider_name === undefined || typeof last.provider_name === 'string')) return last
  return undefined
}

function validReview(p: SupplyOverviewProduct) {
  const review = p.review
  if (!p.has_saved_scopes || !review || !count(review.scopes) || !review.scopes || review.scopes > 1000 ||
    !count(review.qualified) || review.qualified > review.scopes || !date(review.expires_at) ||
    !Array.isArray(review.issues) || review.issues.length > 32) return false
  const seen = new Set<string>(), unresolved = new Set<number>(), capacity = new Set<number>()
  for (const issue of review.issues) {
    if (!issue || !validSupplyIssueKind(issue.kind, issue.state) || !Array.isArray(issue.scope_indices) ||
      !issue.scope_indices.length || issue.scope_indices.length > review.scopes) return false
    const key = `${issue.state}:${issue.kind}`
    if (seen.has(key)) return false
    seen.add(key)
    let previous = -1
    for (const index of issue.scope_indices) {
      if (!count(index) || index >= review.scopes || index <= previous) return false
      previous = index
      if (issue.kind.startsWith('key_capacity_')) {
        if (capacity.has(index)) return false
        capacity.add(index)
      } else unresolved.add(index)
    }
  }
  // Capacity only annotates qualified members. Other reasons may overlap, but
  // every non-qualified scope needs at least one reason of its own.
  return unresolved.size === review.scopes - review.qualified && [...capacity].every(i => !unresolved.has(i))
}

// Missing account IDs are optional evidence, never a reason to discard prices.
// An older host could report zero when promised models fell below its top 20.
function modelChecks(r: NonNullable<SupplyOverviewProduct['risks']>) {
  const raw = r.unplanned_accounts
  const gaps = raw && typeof raw === 'object' && !Array.isArray(raw) ? new Map(Object.entries(raw)) : null
  const accounts = new Map(r.rates.map(a => [a.account_id, a]))
  const checks = r.models.map(m => {
    const missing = m.supported - m.planned
    const ids = gaps?.get(m.model)
    const verified = raw === undefined ? !r.partial : !!gaps && (missing === 0 ? ids === undefined :
      Array.isArray(ids) && ids.length === Math.min(missing, 3) && new Set(ids).size === ids.length && ids.every(id => accounts.has(id)))
    return {
      ...m,
      requests: !m.requests && r.partial && raw === undefined ? null : m.requests,
      missing: verified ? missing : null,
      links: verified && ids ? ids.map(id => accounts.get(id)!) : []
    }
  })
  const needsCheck = (m: typeof checks[number]) => !m.supported || m.missing !== 0
  return checks.sort((a, b) => Number(needsCheck(b)) - Number(needsCheck(a)) || (b.requests ?? -1) - (a.requests ?? -1))
}

export function salesProducts(snapshot: SupplyOverview | null) {
  const rows = snapshot?.products
  if (!Array.isArray(rows) || new Set(rows.map(row => row?.id)).size !== rows.length ||
    rows.some(row => !row || !count(row.id) || !row.id || typeof row.name !== 'string' || !row.name.trim() || typeof row.platform !== 'string' ||
      !Number.isFinite(row.rate_multiplier) || row.rate_multiplier < 0 || !['key','subscription','none'].includes(row.downstream) ||
      !['manual','review','auto'].includes(row.management) || typeof row.has_saved_scopes !== 'boolean' || typeof row.profit_control_enabled !== 'boolean' ||
      !count(row.bound_accounts) || !count(row.enabled_accounts) || row.enabled_accounts > row.bound_accounts)) return null
  const failed = new Set(snapshot?.failed_product_ids)
  return rows.map(p => {
    const risks = p.risks && validRisks(p) ? { ...p.risks, last_source: lastSource(p.risks) } : undefined
    return { ...p, risks, checks: risks ? modelChecks(risks) : [], review: !failed.has(p.id) && validReview(p) ? p.review : undefined }
  })
}

export function supplyConcerns(p: NonNullable<ReturnType<typeof salesProducts>>[number], failed: boolean, serverTime: number) {
  const r = p.risks, price = r?.price
  const review = p.review && Date.parse(p.review.expires_at) > serverTime ? p.review : undefined
  const reasons = new Set<string>()
  if (!p.bound_accounts) reasons.add('noAccounts')
  else if (!p.enabled_accounts) reasons.add('noneEnabled')
  else if (p.enabled_accounts === 1) reasons.add('single')
  if (failed) reasons.add('reviewFailed')
  else if (p.has_saved_scopes && !review) reasons.add('reviewUnknown')
  else if (p.management !== 'manual' && !p.has_saved_scopes) reasons.add('noScopes')
  for (const issue of review?.issues ?? []) reasons.add(`${issue.state}:${issue.kind}`)
  if (price?.excluded) {
    const all = price.excluded === p.enabled_accounts
    reasons.add(p.profit_control_enabled ? (all ? 'protectedNone' : 'protectedSome') : (all ? 'allExcluded' : 'someExcluded'))
  }
  if (price && price.excluded_at_lowest > price.excluded) reasons.add('discount')
  if (r?.models.some(m => !m.supported)) reasons.add('unsupported')
  if (p.checks.some(m => m.missing)) reasons.add('unplanned')
  if (r?.conflict_rules) reasons.add('conflicts')
  if (r?.judge_rules) reasons.add('judges')
  if (r?.rates.some(a => a.quote !== null && a.saved !== null && a.quote !== a.saved)) reasons.add('differentRates')
  if (r?.last_source?.status === 'conflict') reasons.add('sourceConflict')
  if (r && (r.last_source === undefined || r.last_source?.status === 'pending')) reasons.add('sourcePending')
  const riskUnknown = !r || r.partial || !price || p.checks.some(m => m.missing === null)
  const incomplete = riskUnknown || reasons.has('sourcePending') || !p.checks.length || !!failed || (p.has_saved_scopes && !review)
  if (riskUnknown) reasons.add('riskUnknown')
  else if (!p.checks.length && p.enabled_accounts) reasons.add('unknownModels')
  return { ...p, review, incomplete, reasons: [...reasons] }
}

// A partial selection can hide the loss of the last enabled account. Do not
// merge responses across batches or keep a previous result on contract drift.
export function validAccountImpact(value: SupplyAccountImpact, ids: number[]) {
  if (!value || !date(value.observed_at) || !Array.isArray(value.account_ids) || value.account_ids.length !== ids.length ||
    !ids.every((id, i) => id === value.account_ids[i]) || typeof value.history_incomplete !== 'boolean' ||
    !Array.isArray(value.products) || !Array.isArray(value.timers) || !Array.isArray(value.conflicts)) return false
  if (value.switches !== undefined && (!Array.isArray(value.switches) || value.switches.length !== ids.length ||
    !value.switches.every((a, i) => a && a.account_id === ids[i] && typeof a.schedulable === 'boolean' && typeof a.active === 'boolean' &&
      (a.holds === undefined || Array.isArray(a.holds) && a.holds.length === new Set(a.holds).size && a.holds.every(h => supplyHolds.includes(h)))))) return false
  const groups = value.group_ids
  if (groups !== undefined && (ids.length !== 1 || !Array.isArray(groups) || !groups.every(id => count(id) && id > 0) ||
    new Set(groups).size !== groups.length || !value.switches)) return false
  const selected = new Set(ids), products = new Set<number>(), timers = new Set<string>(), conflicts = new Set<string>()
  for (const p of value.products) {
    if (!p || !count(p.id) || !p.id || products.has(p.id) || typeof p.name !== 'string' || !p.name.trim() ||
      ![p.selected, p.enabled, p.if_closed, p.if_opened].every(count) || !p.selected || p.selected > ids.length ||
      p.if_closed > p.enabled || p.if_opened < p.enabled || p.if_opened - p.if_closed > p.selected) return false
    if (groups) {
      const state = value.switches![0]!
      if (!groups.includes(p.id) || p.enabled - p.if_closed !== Number(state.active && state.schedulable) ||
        p.if_opened - p.if_closed !== Number(state.active)) return false
    }
    products.add(p.id)
  }
  for (const task of value.timers) {
    if (!task || !selected.has(task.account_id) || !date(task.execute_at) || !['once', 'daily'].includes(task.recurrence) ||
      !['open', 'close'].includes(task.action) || timers.has(`${task.account_id}:${task.action}`)) return false
    timers.add(`${task.account_id}:${task.action}`)
  }
  for (const row of value.conflicts) {
    if (!row || !selected.has(row.account_id) || !count(row.group_id) || !row.group_id || !count(row.plan_id) || !row.plan_id ||
      !date(row.joined_at) || (row.removed_at !== null && !date(row.removed_at)) || conflicts.has(`${row.plan_id}:${row.group_id}`)) return false
    conflicts.add(`${row.plan_id}:${row.group_id}`)
  }
  return true
}

// A malformed optional warning must not hide the actual switch and timers.
export function guardRestoreReason(value: unknown) {
  if (value === undefined) return ''
  return value === 'possible' ? 'guardRestore' : 'guardUnknown'
}

// These optional warnings refine the existing reduced list. Reject conflicting
// labels without suppressing an otherwise valid loss of the last supplier.
export function modelConcentration(product: SupplyAccountImpact['products'][number]) {
  const m = product.models
  if (!m) return null
  const { shared_key: keys = [], single_site: sites = [] } = m
  if (!Array.isArray(keys) || !Array.isArray(sites) || (keys.length && product.if_closed < 2) ||
    keys.length + sites.length > m.reduced.length) return null
  const remaining = new Set(m.reduced)
  for (const name of [...keys, ...sites]) if (!remaining.delete(name)) return null
  return { keys, sites, other: [...remaining] }
}

// Model losses are optional. A stale or malformed section must not hide the
// switch and timer snapshot needed for readback after a partial batch.
export function modelLossLifetime(product: SupplyAccountImpact['products'][number], observed: string) {
  const m = product.models
  if (!m || !date(m.expires_at) || typeof m.partial !== 'boolean' || !Array.isArray(m.last) || !Array.isArray(m.reduced) ||
    product.enabled <= product.if_closed || (!product.if_closed && m.reduced.length)) return 0
  const names = [...m.last, ...m.reduced]
  const lifetime = Date.parse(m.expires_at) - Date.parse(observed)
  return names.length && names.length <= 1000 && new Set(names).size === names.length &&
    names.every(name => typeof name === 'string' && name && name === name.trim()) &&
    lifetime > 0 && lifetime <= 30000 ? lifetime : 0
}
