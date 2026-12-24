import { defineStore } from 'pinia'
import { ref, computed, watch, onScopeDispose } from 'vue'
import { announcementsAPI } from '@/api'
import type { UserAnnouncement } from '@/types'

const THROTTLE_MS = 20 * 60 * 1000 // 20 minutes

export const useAnnouncementStore = defineStore('announcements', () => {
  // One server-filtered snapshot. The bell is unread-first and capped; the header is not.
  const visibleAnnouncements = ref<UserAnnouncement[]>([])
  const announcements = computed(() => visibleAnnouncements.value.slice(0, 20))
  const headerAnnouncements = computed(() => visibleAnnouncements.value.filter(a => a.show_in_header).sort((a, b) => b.id - a.id))
  const fetching = ref(false)
  const bulkReads = ref(0)
  const loading = computed(() => fetching.value || bulkReads.value > 0)
  const currentPopup = ref<UserAnnouncement | null>(null)
  const shownPopupIds = new Set<number>()
  let popupTimer: ReturnType<typeof setTimeout> | undefined
  let lastFetchTime = 0
  let fetchGeneration = 0
  let session = 0

  // Getters
  const unreadCount = computed(() =>
    announcements.value.filter((a) => !a.read_at).length
  )

  // Actions
  async function fetchAnnouncements(force = false, maxAge = THROTTLE_MS) {
    removeExpired()
    const now = Date.now()
    if (!force && lastFetchTime > 0 && now - lastFetchTime < maxAge) {
      return
    }

    // Set immediately to prevent concurrent duplicate requests
    lastFetchTime = now
    const generation = ++fetchGeneration

    try {
      fetching.value = true
      const all = await announcementsAPI.list(false)
      if (generation !== fetchGeneration) return
      // An earlier list request can finish after a successful read acknowledgement.
      const read = new Map(visibleAnnouncements.value.filter(a => a.read_at).map(a => [a.id, a.read_at]))
      visibleAnnouncements.value = all.filter(isCurrent).map(a =>
        !a.read_at && read.has(a.id) ? { ...a, read_at: read.get(a.id) } : a
      )
    } catch (err: any) {
      if (generation !== fetchGeneration) return
      // Revert throttle timestamp on failure so retry is allowed
      lastFetchTime = 0
      console.error('Failed to fetch announcements:', err)
    } finally {
      if (generation === fetchGeneration) fetching.value = false
    }
  }

  function isCurrent(a: UserAnnouncement) {
    return !a.ends_at || Date.parse(a.ends_at) > Date.now()
  }

  function removeExpired() {
    const active = visibleAnnouncements.value.filter(isCurrent)
    if (active.length !== visibleAnnouncements.value.length) visibleAnnouncements.value = active
  }

  watch(visibleAnnouncements, (items, _, onCleanup) => {
    const end = Math.min(...items.map(a => a.ends_at ? Date.parse(a.ends_at) : Infinity))
    if (!Number.isFinite(end)) return
    let timer: ReturnType<typeof setTimeout>
    function expire() {
      const delay = end - Date.now()
      if (delay <= 0) removeExpired()
      else timer = setTimeout(expire, Math.min(delay, 2_147_483_647))
    }
    expire()
    onCleanup(() => clearTimeout(timer))
  }, { flush: 'sync' })

  // Resolve against current data on every advance instead of retaining stale queued objects.
  const popups = computed(() => announcements.value.filter(a => a.notify_mode === 'popup' && !a.read_at))
  function syncPopup() {
    if (popupTimer !== undefined) return
    const current = popups.value.find(a => a.id === currentPopup.value?.id && isCurrent(a))
    currentPopup.value = current ?? popups.value.find(a => !shownPopupIds.has(a.id) && isCurrent(a)) ?? null
    if (currentPopup.value) shownPopupIds.add(currentPopup.value.id)
  }
  watch(popups, syncPopup, { flush: 'sync' })

  function clearPopupTimer() {
    clearTimeout(popupTimer)
    popupTimer = undefined
  }
  onScopeDispose(clearPopupTimer)

  function dismissPopup() {
    const item = currentPopup.value
    if (!item) return
    currentPopup.value = null
    popupTimer = setTimeout(() => {
      popupTimer = undefined
      syncPopup()
    }, 300)
    if (isCurrent(item)) void markAsRead(item.id)
  }

  async function confirmRead(id: number, owner: number) {
    await announcementsAPI.markRead(id)
    if (owner !== session) return false
    const item = visibleAnnouncements.value.find(a => a.id === id)
    if (item) item.read_at ??= new Date().toISOString()
    return true
  }

  async function markAsRead(id: number) {
    try {
      return await confirmRead(id, session)
    } catch (err) {
      console.error('Failed to mark announcement as read:', err)
      return false
    }
  }

  async function markAllAsRead() {
    const unread = announcements.value.filter((a) => !a.read_at)
    if (unread.length === 0) return
    const owner = session

    try {
      bulkReads.value++
      const results = await Promise.allSettled(unread.map(a => confirmRead(a.id, owner)))
      const failure = results.find((result) => result.status === 'rejected')
      if (failure) throw failure.reason
    } catch (err: any) {
      console.error('Failed to mark all as read:', err)
      throw err
    } finally {
      if (owner === session) bulkReads.value--
    }
  }

  function reset() {
    session++
    fetchGeneration++
    clearPopupTimer()
    visibleAnnouncements.value = []
    lastFetchTime = 0
    shownPopupIds.clear()
    currentPopup.value = null
    fetching.value = false
    bulkReads.value = 0
  }

  return {
    // State
    visibleAnnouncements,
    announcements,
    headerAnnouncements,
    loading,
    currentPopup,
    // Getters
    unreadCount,
    // Actions
    fetchAnnouncements,
    dismissPopup,
    markAsRead,
    markAllAsRead,
    reset,
  }
})
