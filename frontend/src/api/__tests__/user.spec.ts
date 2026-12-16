import { AxiosError } from 'axios'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

describe('user api oauth binding urls', () => {
  beforeEach(() => {
    vi.resetModules()
    vi.stubEnv('VITE_API_BASE_URL', 'https://api.example.com/api/v1')
  })

  afterEach(() => {
    vi.unstubAllEnvs()
  })

  it('builds third-party bind urls against the bind start endpoint', async () => {
    const { buildOAuthBindingStartURL } = await import('@/api/user')

    expect(buildOAuthBindingStartURL('linuxdo', { redirectTo: '/settings/profile' })).toBe(
      'https://api.example.com/api/v1/auth/oauth/linuxdo/bind/start?redirect=%2Fsettings%2Fprofile&intent=bind_current_user'
    )
    expect(
      buildOAuthBindingStartURL('wechat', {
        redirectTo: '/settings/profile',
        wechatOAuthSettings: {
          wechat_oauth_open_enabled: true,
          wechat_oauth_mp_enabled: false,
          wechat_oauth_mobile_enabled: false
        }
      })
    ).toBe(
      'https://api.example.com/api/v1/auth/oauth/wechat/bind/start?redirect=%2Fsettings%2Fprofile&intent=bind_current_user&mode=open'
    )
  })
})

describe('agent self service', () => {
  async function setup() {
    const { apiClient } = await import('@/api/client')
    const { default: user } = await import('@/api/user')
    const calls: { url?: string; method?: string; data?: string; params?: unknown }[] = []
    const replies: { body: string; status?: number }[] = []
    apiClient.defaults.adapter = async config => {
      calls.push({ url: config.url, method: config.method, data: config.data, params: config.params })
      const { body, status = 200 } = replies.shift()!
      const response = { config, status, headers: {}, data: body, statusText: '' }
      if (status >= 400) throw new AxiosError('HTTP error', undefined, config, undefined, response)
      return response
    }
    return { user, calls, replies }
  }

  beforeEach(() => { vi.resetModules() })

  it('reads assigned groups and sends only the selling rate to the selected group', async () => {
    const { user, calls, replies } = await setup()
    replies.push({ body: '{"code":0,"data":[]}' }, { body: '{"code":0,"data":{"group_id":7,"sell_multiplier":1.000001}}' })
    expect(await user.getMyAgentGroupRates()).toEqual([])
    expect(await user.updateMyAgentSellMultiplier(7, 1.000001)).toEqual({ group_id: 7, sell_multiplier: 1.000001 })
    expect(calls[0]).toMatchObject({ method: 'get', url: '/user/aff/agent/groups' })
    expect(calls[1]).toMatchObject({ method: 'put', url: '/user/aff/agent/groups/7/rate', data: '{"sell_multiplier":1.000001}' })
  })

  it('preserves eight decimal digits and negative adjustments when paging', async () => {
    const { user, calls, replies } = await setup()
    replies.push(
      { body: '{"code":0,"data":{"commission":900719925474.10000199,"pending":-0.00000001,"settled":900719925474.10000200}}' },
      { body: '{"code":0,"data":[{"id":2,"commission_amount":-0.00000001}]}' },
    )
    expect(await user.getMyAgentTotals()).toEqual({ commission: '900719925474.10000199', pending: '-0.00000001', settled: '900719925474.10000200' })
    expect(await user.getMyAgentSettlements(100, 3)).toEqual([{ id: 2, commission_amount: '-0.00000001' }])
    expect(calls[0]).toMatchObject({ method: 'get', url: '/user/aff/agent/totals' })
    expect(calls[1]).toMatchObject({ method: 'get', url: '/user/aff/agent/settlements', params: { limit: 100, before_id: 3 } })
  })

  it('keeps the original HTTP status on JSON and non-JSON errors', async () => {
    const { user, replies } = await setup()
    replies.push({ status: 502, body: '<html>unavailable</html>' }, { status: 403, body: '{"message":"inactive agent"}' })
    await expect(user.getMyAgentTotals()).rejects.toMatchObject({ status: 502 })
    await expect(user.getMyAgentSettlements(100)).rejects.toMatchObject({ status: 403, message: 'inactive agent' })
  })
})
