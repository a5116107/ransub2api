import { computed, onScopeDispose, ref, watch } from 'vue'
import { defineStore, storeToRefs } from 'pinia'
import { keysAPI } from '@/api/keys'
import type { ApiKey } from '@/types'
import { useSelfServiceOwner } from './useSelfServiceOwner'

function keyAllowsBatchImage(key: ApiKey): boolean {
  return (
    key.status === 'active' &&
    key.group?.platform === 'gemini' &&
    key.group?.allow_batch_image_generation === true
  )
}

// Sidebar and dashboard share one lookup per signed-in owner, including a negative result.
const useBatchImageStore = defineStore('batchImageAccess', () => {
  const owner = useSelfServiceOwner()
  const eligible = ref<boolean | null>(null)
  let pending: Promise<boolean> | null = null
  let controller: AbortController | undefined

  function invalidate() {
    controller?.abort()
    controller = undefined
    pending = null
    eligible.value = null
  }
  watch(owner, invalidate, { flush: 'sync' })
  onScopeDispose(invalidate)

  async function lookup(signal: AbortSignal) {
    for (let page = 1; !signal.aborted; page++) {
      const response = await keysAPI.list(page, 100, {
        status: 'active', sort_by: 'created_at', sort_order: 'desc'
      }, { signal })
      if (signal.aborted) return false
      if (response.items?.some(keyAllowsBatchImage)) return true
      if (page >= response.pages || !response.items?.length) return false
    }
    return false
  }

  async function refreshBatchImageAccess(): Promise<boolean> {
    if (!owner.value) return false
    if (eligible.value !== null) return eligible.value
    if (pending) return pending

    controller = new AbortController()
    const { signal } = controller
    const request = lookup(signal).then(result => {
      if (signal.aborted) return false
      eligible.value = result
      return result
    }).catch(() => false).finally(() => {
      if (!signal.aborted) {
        pending = null
        controller = undefined
      }
    })
    if (!signal.aborted) pending = request
    return request
  }

  return {
    canUseBatchImage: computed(() => eligible.value === true),
    batchImageAccessLoaded: computed(() => eligible.value !== null),
    refreshBatchImageAccess,
  }
})

export function useBatchImageAccess() {
  const store = useBatchImageStore()
  return { ...storeToRefs(store), refreshBatchImageAccess: store.refreshBatchImageAccess }
}
