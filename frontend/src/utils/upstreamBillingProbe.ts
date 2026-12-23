import type { UpstreamBalanceSnapshot, UpstreamBillingProbeResult, UpstreamBillingProbeSnapshot } from '@/types'
import { isObservationTime } from './observationMetrics'

// A retained quote can still be within its time window but no longer describe
// this group. Never use the provider's free-form error as UI text or a key.
export function blockedUpstreamQuote(snapshot?: UpstreamBillingProbeSnapshot) {
  if (snapshot?.status !== 'failed' && snapshot?.status !== 'unsupported') return
  const current = snapshot.status === 'failed' ? snapshot.last_error : undefined
  for (const reason of [current, snapshot.quote_block]) {
    switch (reason) {
      case 'group_selection_unconfirmed':
        return { label: 'admin.accounts.upstreamBilling.groupUnconfirmed', hint: 'admin.accounts.upstreamBilling.groupUnconfirmedHint' }
      case 'applicability_declaration_replayed':
        return { label: 'admin.accounts.upstreamBilling.quoteConflict', hint: 'admin.accounts.upstreamBilling.quoteConflictHint' }
    }
  }
}

// Older successful snapshots only recorded the next scheduled check. A
// failed attempt never extends the life of its last successful observation.
export function billingWindow(snapshot: UpstreamBillingProbeSnapshot | UpstreamBalanceSnapshot | undefined, now: number) {
  const received = isObservationTime(snapshot?.received_at) ? Date.parse(snapshot.received_at) : Number.NaN
  let until = isObservationTime(snapshot?.fresh_until) ? Date.parse(snapshot.fresh_until) : Number.NaN
  if (snapshot?.status === 'ok' && snapshot.fresh_until === undefined &&
    'next_probe_at' in snapshot && isObservationTime(snapshot.next_probe_at)) {
    until = received + 2 * (Date.parse(snapshot.next_probe_at) - received)
  }
  const valid = received <= now + 5 * 60_000 && until > received
  return { received, until, valid, fresh: valid && now <= until }
}

// A manual probe may return HTTP 200 for a rejection or a budget delay.
// Never count a saved balance as a new result when its lookup was skipped.
export function readBillingProbe(accountID: number, result?: UpstreamBillingProbeResult):
  Pick<UpstreamBillingProbeResult, 'snapshot' | 'deferred'> & {
    notice?: string
    balance?: UpstreamBillingProbeSnapshot['balance']
  } {
  const unknown = { notice: 'admin.accounts.upstreamBilling.rateUnavailable' }
  if (!result || result.account_id !== accountID || result.error) return unknown
  const { snapshot, deferred } = result
  if (deferred) {
    if (!deferred.reason || !deferred.scope) return unknown
    if (!snapshot) return { deferred, notice: 'admin.settings.upstreamBillingProbe.budget.deferred' }
    // Only a confirmed rejection can be saved when just the balance is deferred.
    const block = blockedUpstreamQuote(snapshot)
    return block && snapshot.status === 'failed' ? { snapshot, deferred, notice: block.hint } : unknown
  }
  if (!snapshot) return unknown
  const saved = snapshot.balance
  const balance = saved?.last_attempt_at && snapshot.last_attempt_at && saved.last_attempt_at !== snapshot.last_attempt_at
    ? undefined : saved
  if (snapshot.status === 'failed' || snapshot.status === 'unsupported') {
    return { snapshot, balance, notice: blockedUpstreamQuote(snapshot)?.hint ?? unknown.notice }
  }
  const data = snapshot.data
  const quotes = data?.billing_mode === 'multi_group' ? data.groups : [data]
  const hasWindow = snapshot.received_at !== undefined || snapshot.fresh_until !== undefined || snapshot.next_probe_at !== undefined
  if (snapshot.status !== 'ok' || (hasWindow && !billingWindow(snapshot, Date.now()).fresh) ||
      !Array.isArray(quotes) || !quotes.length) return { ...unknown, balance }
  for (const quote of quotes) {
    const rate = quote?.effective_rate_multiplier
    if (!quote || typeof rate !== 'number' || !Number.isFinite(rate) || rate < 0 ||
        (quote.provider === 'new_api' && quote.group_rate_source !== 'user_groups')) return { ...unknown, balance }
  }
  return { snapshot, balance }
}
