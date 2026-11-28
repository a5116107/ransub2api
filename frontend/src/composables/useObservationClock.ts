import { computed, onScopeDispose, ref, shallowRef } from 'vue'

// A read's server timestamp plus elapsed time since the request began. Counting
// the whole round trip is conservative: response latency never renews evidence.
export function useObservationClock() {
  const origin = shallowRef<{ server: number; started: number } | null>(null)
  const elapsed = ref(0)
  const observedNow = computed(() => origin.value ? origin.value.server + elapsed.value : Infinity)

  function tick() {
    if (!origin.value) return
    const next = performance.now() - origin.value.started
    elapsed.value = !Number.isFinite(next) || next < elapsed.value || next < 0 ? Infinity : next
  }

  function observe(observedAt: string, started: number) {
    const server = Date.parse(observedAt)
    origin.value = Number.isFinite(server) && Number.isFinite(started) && started >= 0 ? { server, started } : null
    elapsed.value = 0
    tick()
  }

  function clear() { origin.value = null }

  const timer = setInterval(tick, 1000)
  onScopeDispose(() => { clearInterval(timer); clear() })
  return { observedNow, observe, clear }
}
