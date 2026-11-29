import { effectScope, type EffectScope } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useObservationClock } from '../useObservationClock'

const scopes: EffectScope[] = []
const serverAt = '2026-11-28T01:00:00Z'
const epoch = Date.parse(serverAt)
function clock() {
  const scope = effectScope()
  scopes.push(scope)
  return { ...scope.run(useObservationClock)!, stop: () => scope.stop() }
}
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval', 'performance'] })
  vi.setSystemTime(epoch)
})
afterEach(() => {
  scopes.splice(0).forEach((scope) => scope.stop())
  vi.restoreAllMocks()
  vi.useRealTimers()
})

describe('observation time stays in the server clock domain', () => {
  it('has no live evidence before a read or after it is cleared', () => {
    const c = clock()
    expect(vi.getTimerCount()).toBe(0)
    expect(c.observedNow.value).toBe(Infinity)
    c.observe(serverAt, performance.now())
    expect(vi.getTimerCount()).toBe(1)
    expect(c.observedNow.value).toBe(epoch)
    c.clear()
    expect(vi.getTimerCount()).toBe(0)
    expect(c.observedNow.value).toBe(Infinity)
  })

  it.each([-86400000, 86400000])('ignores a browser wall-clock change of %d ms', async (offset) => {
    const c = clock()
    c.observe(serverAt, performance.now())
    vi.setSystemTime(epoch + offset)
    await vi.advanceTimersByTimeAsync(61000)
    expect(c.observedNow.value).toBe(epoch + 61000)
  })

  it('charges the entire in-flight read time against freshness', async () => {
    const c = clock(), started = performance.now()
    await vi.advanceTimersByTimeAsync(61000)
    c.observe(serverAt, started)
    expect(c.observedNow.value).toBe(epoch + 61000)
  })

  it('never extends evidence when a monotonic reading regresses', async () => {
    const c = clock()
    let monotonic = 100
    vi.spyOn(performance, 'now').mockImplementation(() => monotonic)
    c.observe(serverAt, 0)
    monotonic = 50
    await vi.advanceTimersByTimeAsync(1000)
    expect(c.observedNow.value).toBe(Infinity)
    monotonic = -1
    await vi.advanceTimersByTimeAsync(1000)
    expect(c.observedNow.value).toBe(Infinity)
    monotonic = 200
    await vi.advanceTimersByTimeAsync(1000)
    expect(c.observedNow.value).toBe(Infinity)
    c.observe(serverAt, 200)
    expect(c.observedNow.value).toBe(epoch)
  })

  it.each([
    ['invalid', 0], [serverAt, NaN], [serverAt, Infinity], [serverAt, -1],
  ] as const)('treats invalid clock inputs as expired: %s / %s', (stamp, started) => {
    const c = clock()
    c.observe(stamp, started)
    expect(c.observedNow.value).toBe(Infinity)
  })

  it('releases the interval with its consumer scope', () => {
    const c = clock()
    c.observe(serverAt, performance.now())
    c.observe(serverAt, performance.now())
    expect(vi.getTimerCount()).toBe(1)
    c.stop()
    expect(vi.getTimerCount()).toBe(0)
    expect(c.observedNow.value).toBe(Infinity)
  })
})
