import { onScopeDispose, reactive, shallowReactive } from 'vue'
import { useIntervalFn } from '@vueuse/core'
import { getUpstreamGroupCatalog, type UpstreamGroupCatalogView } from '@/api/admin/procurementSources'

// A directory can contain the previous successful prices even after a failure.
// Keep those for history, but never offer them as current group choices.
export function useProcurementQuotes() {
  const quotes = shallowReactive<Record<number, UpstreamGroupCatalogView | undefined>>({})
  const quoteReading = reactive<Record<number, boolean>>({})
  const quoteErrors = reactive<Record<number, boolean>>({})
  const requests = new Map<number, AbortController>()
  const expiry = new Map<number, number>()
  const { resume, pause } = useIntervalFn(expire, 1000, { immediate: false })

  function expire() {
    const now = performance.now()
    for (const [id, until] of expiry) {
      if (now < until) continue
      expiry.delete(id)
      const quote = quotes[id]
      if (quote) quotes[id] = { ...quote, catalog: { ...quote.catalog, status: 'expired' } }
    }
    if (!expiry.size) pause()
  }

  async function readQuote(id: number, platform: string) {
    requests.get(id)?.abort()
    const controller = new AbortController()
    requests.set(id, controller)
    expiry.delete(id)
    quoteReading[id] = true
    delete quoteErrors[id]
    delete quotes[id]
    const started = performance.now()
    try {
      const read = await getUpstreamGroupCatalog(id, controller.signal)
      if (controller.signal.aborted) return
      if (read.platform !== platform || read.account_id !== id) throw new Error('Unexpected quote scope')
      quotes[id] = read
      if (read.catalog.status === 'ok') {
        expiry.set(id, started + (Date.parse(read.catalog.fresh_until!) - Date.parse(read.observed_at)))
        resume()
        expire()
      }
    } catch {
      if (!controller.signal.aborted) quoteErrors[id] = true
    } finally {
      if (requests.get(id) === controller) {
        delete quoteReading[id]
        requests.delete(id)
      }
    }
  }

  function clearQuotes() {
    requests.forEach(controller => controller.abort())
    requests.clear()
    expiry.clear()
    pause()
    for (const state of [quotes, quoteReading, quoteErrors]) {
      for (const key of Object.keys(state)) delete state[Number(key)]
    }
  }
  onScopeDispose(clearQuotes)
  return { quotes, quoteReading, quoteErrors, readQuote, clearQuotes, expire }
}
