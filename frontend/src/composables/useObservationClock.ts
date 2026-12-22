import { computed, onScopeDispose, ref, shallowRef } from 'vue'

// A read's server timestamp plus elapsed time since the request began. Counting
// the whole round trip is conservative: response latency never renews evidence.
export function useObservationClock() {
  const origin = shallowRef<{ server: number; started: number } | null>(null)
  const elapsed = ref(0)
  let timer: ReturnType<typeof setInterval> | undefined
  const observedNow = computed(() => origin.value ? origin.value.server + elapsed.value : Infinity)

  function tick() {
    if (!origin.value) return
    const next = performance.now() - origin.value.started
    elapsed.value = !Number.isFinite(next) || next < elapsed.value || next < 0 ? Infinity : next
  }

  function observe(observedAt: string, started: number) {
    clear()
    const server = Date.parse(observedAt)
    origin.value = Number.isFinite(server) && Number.isFinite(started) && started >= 0 ? { server, started } : null
    elapsed.value = 0
    tick()
    if (origin.value) timer = setInterval(tick, 1000)
  }

  function clear() {
    origin.value = null
    if (timer !== undefined) clearInterval(timer)
    timer = undefined
  }

  onScopeDispose(clear)
  return { observedNow, observe, tick, clear }
}
