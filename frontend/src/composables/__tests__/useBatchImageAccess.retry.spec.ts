import { beforeEach, describe, expect, it, vi } from 'vitest'

import { createPinia, setActivePinia } from 'pinia'
import { reactive } from 'vue'
import { useBatchImageAccess } from '../useBatchImageAccess'

const auth = reactive({ isAuthenticated: true, isAdmin: false, user: { id: 1 } })
const site = reactive({ publicSettingsLoaded: true, backendModeEnabled: false })
const eligible = { status: 'active', group: { platform: 'gemini', allow_batch_image_generation: true } }
const list = vi.hoisted(() => vi.fn())
vi.mock('@/api/keys', () => ({ keysAPI: { list } }))
vi.mock('@/stores', () => ({ useAuthStore: () => auth, useAppStore: () => site }))

beforeEach(() => {
  setActivePinia(createPinia())
  auth.isAuthenticated = true
  auth.user.id = 1
  site.backendModeEnabled = false
  list.mockReset()
})

describe('batch image access lookup', () => {
  it('retries a failed lookup when another consumer requests access', async () => {
    list.mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce({
      items: [eligible], pages: 1,
    })
    const access = useBatchImageAccess()
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(access.batchImageAccessLoaded.value).toBe(false)
    expect(await useBatchImageAccess().refreshBatchImageAccess()).toBe(true)
    expect(list).toHaveBeenCalledTimes(2)
    expect(access.canUseBatchImage.value).toBe(true)
  })

  it('continues caching a successful lookup with no eligible keys', async () => {
    list.mockResolvedValue({ items: [], pages: 1 })
    const access = useBatchImageAccess()
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(access.batchImageAccessLoaded.value).toBe(true)
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(list).toHaveBeenCalledTimes(1)
  })

  it('stops paging when access is withdrawn and retries after access returns', async () => {
    list.mockImplementationOnce(async () => {
      site.backendModeEnabled = true
      return { items: [{ status: 'disabled' }], pages: 2 }
    }).mockResolvedValue({ items: [eligible], pages: 1 })
    const access = useBatchImageAccess()
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(list).toHaveBeenCalledOnce()
    site.backendModeEnabled = false
    expect(await access.refreshBatchImageAccess()).toBe(true)
    expect(list).toHaveBeenCalledTimes(2)
  })

  it('drops eligibility on logout and reads again for a new user or a new session', async () => {
    list.mockResolvedValueOnce({ items: [eligible], pages: 1 }).mockResolvedValue({ items: [], pages: 1 })
    const access = useBatchImageAccess()
    expect(await access.refreshBatchImageAccess()).toBe(true)
    auth.isAuthenticated = false
    expect(access.canUseBatchImage.value).toBe(false)
    auth.isAuthenticated = true
    expect(await access.refreshBatchImageAccess()).toBe(false)
    auth.user.id = 2
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(list).toHaveBeenCalledTimes(3)
  })

  it('ignores a late page from another owner and preserves the new result', async () => {
    let finish!: (result: unknown) => void
    list.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
      .mockResolvedValue({ items: [], pages: 1 })
    const access = useBatchImageAccess()
    const first = access.refreshBatchImageAccess()
    auth.user.id = 2
    const current = access.refreshBatchImageAccess()
    finish({ items: [eligible], pages: 2 })
    expect(await first).toBe(false)
    expect(await current).toBe(false)
    expect(access.canUseBatchImage.value).toBe(false)
    expect(access.batchImageAccessLoaded.value).toBe(true)
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(list).toHaveBeenCalledTimes(2)
  })
})
