import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { affiliatesAPI } from '@/api/admin/affiliates'
import { collaborationAPI } from '@/api/admin/collaboration'
import { completeAffiliateOperation, prepareAffiliateOperation } from './affiliateWithdrawOperation'

const localTime = (date: Date) => new Date(+date - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16)

export function useCommissionSettlement() {
  const { t } = useI18n()
  const start = ref('')
  const end = ref('')
  function resetPeriod() {
    const now = new Date()
    start.value = localTime(new Date(now.getFullYear(), now.getMonth(), 1))
    end.value = localTime(now)
  }
  const period = computed(() => {
    const from = new Date(start.value)
    const to = new Date(end.value)
    const duration = +to - +from
    if (!(duration > 0 && duration <= 366 * 86400000) || localTime(from) !== start.value || localTime(to) !== end.value) return null
    return { start: from.toISOString(), end: to.toISOString() }
  })
  function settlement(owner: number, site?: number) {
    const range = period.value
    if (!range || !Number.isSafeInteger(owner) || owner <= 0) return null
    if (site !== undefined && (!Number.isSafeInteger(site) || site <= 0)) return null
    const key = site ? 'companySites.confirmSettle' : 'admin.affiliates.agents.confirmSettle'
    const scope = `${site ? `${site}:` : ''}${owner}:${range.start}:${range.end}`
    let op: ReturnType<typeof prepareAffiliateOperation> | undefined
    return {
      message: t(key, { id: owner, site, start: start.value, end: end.value }),
      run: async () => {
        op ??= prepareAffiliateOperation(site ? 'site-settle' : 'agent-settle', scope)
        const result = site
          ? await collaborationAPI.settle(site, { ...range, operation_id: op.key })
          : await affiliatesAPI.settleAgent(owner, { period_start: range.start, period_end: range.end, operation_id: op.key })
        const valid = result?.agent_user_id === owner && typeof result.replayed === 'boolean'
          && Number.isSafeInteger(result.id) && result.id > 0
          && Number.isSafeInteger(result.entry_count) && result.entry_count > 0 && result.entry_count <= 50000
          && typeof result.amount === 'string' && /^-?\d+(?:\.\d{1,8})?$/.test(result.amount)
          && Date.parse(result.period_start) === Date.parse(range.start) && Date.parse(result.period_end) === Date.parse(range.end)
        if (!valid) throw new Error(t('admin.affiliates.agents.unconfirmed'))
        completeAffiliateOperation(op)
        const info = t('admin.affiliates.agents.batch', { id: result.id, count: result.entry_count, amount: `$${result.amount}` })
        return result.replayed ? `${t('admin.affiliates.agents.replay')} · ${info}` : info
      },
    }
  }
  return { start, end, period, resetPeriod, settlement }
}
