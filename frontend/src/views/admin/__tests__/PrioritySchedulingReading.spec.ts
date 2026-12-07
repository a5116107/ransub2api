import { describe, expect, it, vi } from 'vitest'
import { client as apiClient, settle as flushPromises, analysis, deferred, fixture, overrideGet, reads, render, unmount, wrapper } from './prioritySchedulingFixture'

describe('priority performance reading lifecycle', () => {
  it('shows shared Key occupancy separately from account capacity and withdraws readings after a failed refresh', async () => {
    const shared = { version: 1 as const, state: 'full' as const, reason: 'capacity_full', source: 'redis' as const, revision: 1, observed_at: '2026-11-11T01:00:00Z', pool: 1, limit: 2, in_use: 2, remaining: 0 }
    let used = 2
    overrideGet((url, options) => {
      if (url !== '/admin/priority-scheduling/analysis') return
      const result = analysis(options.params, 5)
      result.snapshot.candidates.forEach((row, index) => {
        row.upstream_key_capacity = index < 2 ? { ...shared, in_use: used, remaining: 2 - used, state: used === 2 ? 'full' : 'available', reason: used === 2 ? 'capacity_full' : 'capacity_observed' }
          : index === 2 ? { ...shared, pool: 2, state: 'available', reason: 'capacity_observed', in_use: 1, remaining: 1 }
            : index === 3 ? { version: 1, state: 'not_limited', source: 'configuration', reason: 'not_configured', revision: 0, pool: 3 }
              : { version: 1, state: 'unknown', source: 'regional', reason: 'read_unavailable', revision: 1, pool: 4 }
      })
      return { data: result }
    })
    render(); await flushPromises()
    let readings = wrapper!.findAll('[data-testid="upstream-key-capacity"]')
    expect(readings).toHaveLength(5)
    expect(readings[0].text()).toContain('priorityScheduling.sharedKey.full #1 2 2')
    expect(readings[1].text()).toBe(readings[0].text())
    expect(readings[2].text()).toContain('priorityScheduling.sharedKey.observed #2 1 2')
    expect(readings[3].text()).toContain('priorityScheduling.sharedKey.notLimited')
    expect(readings[4].text()).toContain('priorityScheduling.sharedKey.unknown')
    expect(wrapper!.get('[data-testid="shared-key-hint"]').text()).toContain('priorityScheduling.sharedKey.hint')
    vi.mocked(apiClient.get).mockRejectedValueOnce(Error('fixture unavailable'))
    await (wrapper!.vm as any).refresh(); await flushPromises()
    readings = wrapper!.findAll('[data-testid="upstream-key-capacity"]')
    expect(readings.every(row => row.text() === 'priorityScheduling.sharedKey.stale')).toBe(true)
    used = 1
    await (wrapper!.vm as any).refresh(); await flushPromises()
    expect(wrapper!.findAll('[data-testid="upstream-key-capacity"]')[0].text()).toContain('priorityScheduling.sharedKey.observed #1 1 2')
  })

  it.each([
    { version: 2 }, { source: 'regional' }, { revision: 0 }, { observed_at: 'invalid' },
    { observed_at: undefined }, { limit: 0 }, { limit: 1000001 }, { in_use: -1 },
    { in_use: '2' }, { remaining: 1 }, { reason: 'unknown' }, { state: 'available' },
  ])('keeps malformed shared occupancy unconfirmed: %j', async patch => {
    overrideGet((url, options) => {
      if (url !== '/admin/priority-scheduling/analysis') return
      const result = analysis(options.params, 1)
      result.snapshot.candidates[0].upstream_key_capacity = { version: 1, state: 'full', reason: 'capacity_full', source: 'redis', revision: 1, observed_at: '2026-11-11T01:00:00Z', pool: 1, limit: 2, in_use: 2, remaining: 0, ...patch } as any
      return { data: result }
    })
    render(); await flushPromises()
    expect(wrapper!.get('[data-testid="upstream-key-capacity"]').text()).toBe('priorityScheduling.sharedKey.unknown')
  })

  it('does not attach current capacity to a historical native selection or invent data for older backends', async () => {
    render(); await flushPromises()
    expect(wrapper!.find('[data-testid="upstream-key-capacity"]').exists()).toBe(false)
    const value = (wrapper!.vm as any).snapshot
    value.selection_policy = 'capacity_first'
    value.candidates[0].upstream_key_capacity = { version: 1, state: 'full', limit: 1, in_use: 1, remaining: 0 }
    await flushPromises()
    expect(wrapper!.find('[data-testid="upstream-key-capacity"]').exists()).toBe(false)
  })

  it('paginates the shared performance table and preserves the reader and unsaved draft on polling', async () => {
    vi.useFakeTimers(); overrideGet((url,options)=>url==='/admin/priority-scheduling/analysis'?{data:analysis(options.params,65)}:undefined)
    render(); await flushPromises()
    const pager=wrapper!.getComponent('[data-testid="candidate-pagination"]')
    pager.vm.$emit('update:pageSize',10);pager.vm.$emit('update:page',3);await flushPromises()
    await wrapper!.get('[data-testid="target_tps"]').setValue(45)
    await vi.advanceTimersByTimeAsync(30000);await flushPromises()
    expect(reads()).toHaveLength(2)
    expect(pager.props()).toMatchObject({page:3,pageSize:10})
    expect(wrapper!.get('[data-testid="candidate-table"]').text()).toContain('Fixture 21')
    expect((wrapper!.vm as any).draft.target_tps).toBe(45)
  })

  it('retains rows through pending reads and reports stale data on failure, then recovers', async () => {
    render();await flushPromises()
    const pending=deferred<any>();vi.mocked(apiClient.get).mockReturnValueOnce(pending.promise)
    const refresh=(wrapper!.vm as any).refresh();await flushPromises()
    expect(wrapper!.get('[data-testid="candidate-table"]').text()).toContain('Fixture 1')
    pending.reject(Error('fixture unavailable'));await refresh;await flushPromises()
    expect(wrapper!.get('[data-testid="candidate-status"]').text()).toContain('priorityScheduling.reading.stale')
    expect(wrapper!.get('[data-testid="candidate-table"]').text()).toContain('accountPerformance.unavailable')
    await (wrapper!.vm as any).refresh();await flushPromises()
    expect(wrapper!.get('[data-testid="candidate-table"]').text()).toContain('25.0 t/s')
  })

  it('does not overlap a slow read or restart polling after unmount', async () => {
    vi.useFakeTimers();const pending=deferred<any>()
    overrideGet((url)=>url==='/admin/priority-scheduling/analysis'?pending.promise:undefined)
    render();await flushPromises();await vi.advanceTimersByTimeAsync(90000)
    expect(reads()).toHaveLength(1)
    unmount();pending.resolve({data:analysis({model:'fixture-model',group_id:17,minutes:60})});await flushPromises()
    await vi.advanceTimersByTimeAsync(60000);expect(reads()).toHaveLength(1)
  })

  it.each(['logout','unmount'])('does not publish delayed initialization after %s', async action => {
    const pending=deferred<any>();vi.mocked(apiClient.get).mockReturnValueOnce(pending.promise)
    render();await flushPromises()
    if(action==='logout')fixture.auth.user=null;else unmount()
    pending.resolve({data:{group_ids:[],models:[]}});await flushPromises()
    expect(reads()).toHaveLength(0)
  })

  it('pauses polling while the tab is hidden', async () => {
    vi.useFakeTimers();render();await flushPromises()
    vi.spyOn(document,'visibilityState','get').mockReturnValue('hidden')
    await vi.advanceTimersByTimeAsync(60000);expect(reads()).toHaveLength(1)
  })
})
