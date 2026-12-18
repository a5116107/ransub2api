// Retain the source digits of decimal JSON numbers, including negative ledger adjustments.
const amounts = new Set([
  'commission_amount', 'commission', 'pending', 'settled', 'amount', 'balance', 'actual_cost', 'purchase_amount',
  'quota', 'previous_quota', 'quota_limit', 'quota_used', 'total_cost', 'team_balance', 'team_balance_after', 'user_balance', 'user_balance_after',
  'pending_debits', 'reserved_amount', 'available', 'waiting_limit',
  'refunded_amount', 'owner_balance', 'daily_limit_usd', 'monthly_limit_usd', 'frozen_balance',
])
export function readLedger(raw: string, _headers: unknown, status?: number) {
  // Leave HTTP errors to the shared interceptor, including non-JSON gateway errors.
  if (status && status >= 400) {
    try { return JSON.parse(raw) } catch { return raw }
  }
  return JSON.parse(raw, (key: string, value: unknown, context?: { source?: string }) => {
    if (typeof value !== 'number' || !amounts.has(key)) return value
    if (context?.source) return context.source
    // Older engines have no source text. Do not present rounded large amounts as exact.
    if (Math.abs(value) >= 2 ** 26) throw new RangeError('Ledger precision unavailable')
    return value.toFixed(8)
  })
}

export function validAgentRate(value: number | '', min: number, max: number) {
  return typeof value === 'number' && value >= min && value <= max && Number(value.toFixed(6)) === value
}
