import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { smartToolVisibility } from '@/utils/smartOpsSidebar'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AccountModal from '../AccountTestModal.vue'
import AdminModal from '../../admin/account/AccountTestModal.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const { getAvailableModels } = vi.hoisted(() => ({ getAvailableModels: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { getAvailableModels } } }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))

const fixtureDirectory = process.env.ACCOUNT_TIMING_FIXTURES_DIR
const legacy = 'data: {"type":"test_start","model":"synthetic-model"}\n\ndata: {"type":"content","text":"hello synthetic"}\n\ndata: {"type":"test_complete","success":true}\n\n'

function responseStream(text: string) {
  const bytes = new TextEncoder().encode(text)
  let offset = 0
  const reader = {
    read: vi.fn(async () => {
      if (offset >= bytes.length) return { done: true, value: undefined }
      const value = bytes.slice(offset, offset += 17)
      return { done: false, value }
    }),
    cancel: vi.fn().mockResolvedValue(undefined), releaseLock: vi.fn()
  }
  return { response: { ok: true, body: { getReader: () => reader } }, reader }
}

function mountModal(component: typeof AccountModal, locale = 'en', hideOps = false) {
  return mount(component, {
    props: { show: false, account: { id: 42, name: 'Synthetic', platform: 'openai', type: 'apikey', credentials: {}, extra: {} } as any },
    global: {
      provide: { [smartToolVisibility]: (path: string) => !hideOps || path !== '/admin/token-guard-v2' },
      plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })],
      stubs: { BaseDialog: { template: '<div><slot/><slot name="footer"/></div>' }, Select: true, TextArea: true, Icon: true }
    }
  })
}

beforeEach(() => {
  getAvailableModels.mockReset().mockResolvedValue([{ id: 'synthetic-model', display_name: 'Synthetic' }])
})
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })

for (const [name, component] of [['account', AccountModal], ['admin', AdminModal]] as const) {
  describe(`${name} real modal event consumer`, () => {
    it('keeps legacy success and shows unavailable timing, never a fabricated zero', async () => {
      const { response, reader } = responseStream(legacy)
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
      const wrapper = mountModal(component)
      await wrapper.setProps({ show: true }); await flushPromises()
      await (wrapper.vm as any).startTest(); await flushPromises()
      expect(wrapper.get('[data-testid="account-test-timing"]').text()).toContain('—')
      expect(wrapper.text()).toContain('Timing was not supplied')
      expect(reader.releaseLock).toHaveBeenCalledOnce()
      expect(wrapper.find('details[open]').exists()).toBe(false)
      wrapper.unmount()
    })

    it.each(['zh', 'en'])('keeps only the last response separate from terminal failure (%s)', async locale => {
      const { response } = responseStream([
        { type: 'test_start', model: 'alias' },
        { type: 'upstream_response', upstream_status: 503, request_id: 'earlier' },
        { type: 'upstream_response', upstream_status: 200, upstream_model: 'actual', request_id: 'final-42', upstream_error_code: { text: 'private' } },
        { type: 'error', error: 'stream broke' },
        { type: 'upstream_response', upstream_status: 204, request_id: 'late' },
        { type: 'test_complete', success: true },
      ].map(event => 'data: ' + JSON.stringify(event) + '\n\n').join(''))
      const send = vi.fn().mockResolvedValue(response)
      vi.stubGlobal('fetch', send)
      const wrapper = mountModal(component, locale)
      await wrapper.setProps({ show: true }); await flushPromises()
      await (wrapper.vm as any).startTest(); await flushPromises()
      const panel = wrapper.get('[data-testid="upstream-evidence"]')
      expect(panel.get('summary').text()).toContain('HTTP 200')
      expect(panel.get('summary').text()).toMatch(locale === 'zh' ? /^账号测试失败/ : /^Test failed/)
      expect(wrapper.text()).toContain('stream broke')
      expect(panel.text()).toContain('final-42')
      expect(panel.text()).not.toMatch(/private|earlier|accountTestTiming\./)
      expect(panel.attributes('open')).toBeUndefined()
      expect((wrapper.vm as any).status).toBe('error')
      await panel.get('summary').trigger('click')
      expect(send).toHaveBeenCalledOnce()
      await wrapper.setProps({ account: { ...wrapper.props('account')!, id: 51 } }); await flushPromises()
      expect(wrapper.find('[data-testid="upstream-evidence"]').exists()).toBe(false)
      wrapper.unmount()
    })

    it('never interprets a malformed reply or test start as a successful response', async () => {
      const wrapper = mountModal(component)
      await wrapper.setProps({ show: true }); await flushPromises()
      const vm = wrapper.vm as any
      vm.handleEvent({ type: 'test_start', upstream_status: 200 })
      for (const value of ['200', 0, 200.5, 600]) vm.handleEvent({ type: 'upstream_response', upstream_status: value })
      await flushPromises()
      expect(wrapper.find('[data-testid="upstream-evidence"]').exists()).toBe(false)
      vm.handleEvent({ type: 'upstream_response', upstream_status: 403, upstream_model: 'https://private.invalid', upstream_error_code: 'USER_INACTIVE', request_id: 'a'.repeat(161) })
      await flushPromises()
      const panel = wrapper.get('[data-testid="upstream-evidence"]')
      expect(panel.text()).toContain('USER_INACTIVE')
      expect(panel.text()).not.toMatch(/private|aaaaaaa/)
      wrapper.unmount()
    })

    it('keeps retry available when operations is hidden, ignoring a late model list on switch', async () => {
      let resolve!: (models: unknown[]) => void
      getAvailableModels.mockReturnValueOnce(new Promise(done => { resolve = done }))
        .mockRejectedValueOnce({ reason: 'OPENAI_EXCEL_AUTH_FAILED', message: 'private' })
      const wrapper = mountModal(component, 'en', true)
      await wrapper.setProps({ show: true }); await flushPromises()
      await wrapper.setProps({ account: { ...wrapper.props('account')!, id: 51, extra: { openai_excel_bps_authorization_pending: true } } }); await flushPromises()
      resolve([{ id: 'stale' }]); await flushPromises()
      expect(wrapper.get('[role="alert"]').text()).not.toContain('private')
      expect(wrapper.find('a[href="/admin/token-guard-v2"]').exists()).toBe(false)
      expect((wrapper.vm as any).selectedModelId).toBe('')
      await wrapper.get('[role="alert"] button').trigger('click'); await flushPromises()
      expect(getAvailableModels.mock.calls).toEqual([[42], [51], [51]])
      expect((wrapper.vm as any).selectedModelId).toBe('synthetic-model')
      expect(wrapper.find('[role="alert"]').exists()).toBe(false)
      wrapper.unmount()
    })

    it('starts one test while the first request is in flight and clears it before retry', async () => {
      let resolve!: (value: unknown) => void
      const first = responseStream('data: {"type":"upstream_response","upstream_status":200}\n\ndata: {"type":"test_complete","success":true}\n\n')
      const fresh = responseStream(legacy)
      const send = vi.fn().mockImplementationOnce(() => new Promise(done => { resolve = done })).mockResolvedValue(fresh.response)
      vi.stubGlobal('fetch', send)
      const wrapper = mountModal(component)
      await wrapper.setProps({ show: true }); await flushPromises()
      const vm = wrapper.vm as any
      const a = vm.startTest(), b = vm.startTest()
      resolve(first.response)
      await Promise.all([a, b]); await flushPromises()
      expect(send).toHaveBeenCalledOnce()
      expect(wrapper.get('[data-testid="upstream-evidence"] summary').text()).toMatch(/^Test completed successfully/)
      await vm.startTest(); await flushPromises()
      expect(send).toHaveBeenCalledTimes(2)
      expect(wrapper.find('[data-testid="upstream-evidence"]').exists()).toBe(false)
      wrapper.unmount()
    })

    it('keeps per-entry notifications, media and final measurements after the result', async () => {
      const { response } = responseStream([
        { type: 'audio', audio_url: 'data:audio/ogg;base64,QUJD', mime_type: 'audio/ogg' },
        { type: 'video', video_url: 'data:video/mp4;base64,QUJD', mime_type: 'video/mp4' },
        { type: 'test_complete', success: true },
        { type: 'error', error: 'late-error' },
        { type: 'timing', timing: { version: 1, outcome: 'success', finished_at: '2026-01-01T01:02:03Z', total_ms: 83 } }
      ].map(event => `data: ${JSON.stringify(event)}\n\n`).join(''))
      const send = vi.fn().mockResolvedValue(response)
      vi.stubGlobal('fetch', send)
      const wrapper = mountModal(component)
      await wrapper.setProps({ show: true }); await flushPromises()
      await (wrapper.vm as any).startTest(); await flushPromises()
      expect(send.mock.calls[0][1].headers['X-Admin-UI-Request']).toBe(name === 'admin' ? '1' : undefined)
      expect(wrapper.emitted('tested')?.length ?? 0).toBe(name === 'admin' ? 0 : 1)
      expect(wrapper.findAll('audio,video')).toHaveLength(name === 'admin' ? 2 : 0)
      expect(wrapper.text()).not.toContain('late-error')
      expect(wrapper.get('[data-testid="account-test-timing"]').text()).toContain('83 ms')
      await wrapper.setProps({ account: { ...wrapper.props('account')!, id: 44 } }); await flushPromises()
      expect(wrapper.findAll('audio,video')).toHaveLength(0)
      wrapper.unmount()
    })

    it('rejects an incomplete stream and releases the reader', async () => {
      const { response, reader } = responseStream('data: {"type":"test_start"}\n\n: heartbeat\n\n')
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
      const wrapper = mountModal(component)
      await wrapper.setProps({ show: true }); await flushPromises()
      await (wrapper.vm as any).startTest(); await flushPromises()
      expect(wrapper.get('[data-testid="account-test-timing"]').text()).toContain('Stream ended before completion')
      expect(reader.releaseLock).toHaveBeenCalledOnce()
      wrapper.unmount()
    })

    it('labels browser cancellation and releases the reader when closed', async () => {
      let resolveRead: (value: unknown) => void = () => {}
      const reader = { read: vi.fn(() => new Promise(resolve => { resolveRead = resolve })), cancel: vi.fn(async () => { resolveRead({ done: true }) }), releaseLock: vi.fn() }
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true, body: { getReader: () => reader } }))
      const wrapper = mountModal(component)
      await wrapper.setProps({ show: true }); await flushPromises()
      const request = (wrapper.vm as any).startTest(); await flushPromises()
      await wrapper.setProps({ show: false }); await request
      await flushPromises()
      expect(wrapper.get('[data-testid="account-test-timing"]').text()).toContain('Canceled in this browser')
      expect(reader.cancel).toHaveBeenCalled()
      expect(reader.releaseLock).toHaveBeenCalledOnce()
      wrapper.unmount()
    })

    it('isolates a restarted request from a late event on the old stream', async () => {
      let resolveOldFetch: (value: unknown) => void = () => {}
      const old = responseStream('data: {"type":"error","error":"stale-error"}\n\n')
      const fresh = responseStream(legacy)
      const fetch = vi.fn().mockImplementationOnce(() => new Promise(resolve => { resolveOldFetch = resolve })).mockResolvedValueOnce(fresh.response)
      vi.stubGlobal('fetch', fetch)
      const wrapper = mountModal(component)
      await wrapper.setProps({ show: true }); await flushPromises()
      const oldRequest = (wrapper.vm as any).startTest(); await flushPromises()
      // Use the actual close/reopen flow: the admin modal correctly refuses a
      // second start while connecting. An old fetch may still resolve late.
      await wrapper.setProps({ show: false })
      await wrapper.setProps({ show: true }); await flushPromises()
      await (wrapper.vm as any).startTest()
      resolveOldFetch(old.response)
      await oldRequest; await flushPromises()
      expect(wrapper.text()).not.toContain('stale-error')
      expect(wrapper.text()).toContain('hello synthetic')
      expect(fetch.mock.calls[0][1].signal.aborted).toBe(true)
      expect(old.reader.read).not.toHaveBeenCalled()
      expect(old.reader.cancel).toHaveBeenCalled()
      expect(old.reader.releaseLock).toHaveBeenCalledOnce()
      expect(fresh.reader.releaseLock).toHaveBeenCalledOnce()
      wrapper.unmount()
    })

    it('aborts an active stream when the actual component unmounts', async () => {
      let finishRead: (value: unknown) => void = () => {}
      const reader = { read: vi.fn(() => new Promise(resolve => { finishRead = resolve })), cancel: vi.fn(async () => { finishRead({ done: true }) }), releaseLock: vi.fn() }
      const fetch = vi.fn().mockResolvedValue({ ok: true, body: { getReader: () => reader } })
      vi.stubGlobal('fetch', fetch)
      const wrapper = mountModal(component)
      await wrapper.setProps({ show: true }); await flushPromises()
      const request = (wrapper.vm as any).startTest(); await flushPromises()
      wrapper.unmount(); await request
      expect(fetch.mock.calls[0][1].signal.aborted).toBe(true)
      expect(reader.cancel).toHaveBeenCalled()
      expect(reader.releaseLock).toHaveBeenCalledOnce()
    })

    describe.skipIf(!fixtureDirectory)('captured real handler → service → synthetic HTTP/SSE → UI', () => {
      for (const locale of ['en', 'zh']) {
        for (const scenario of ['apikey-responses', 'oauth-responses', 'apikey-chat', 'upstream-error', 'incomplete', 'metadata-only', 'non-stream', 'timeout-headers', 'timeout-body', 'canceled-headers', 'canceled-body']) {
          it(`${locale}: ${scenario}`, async () => {
            const text = readFileSync(join(fixtureDirectory!, `${scenario}.sse`), 'utf8')
            const { response, reader } = responseStream(text)
            vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
            const wrapper = mountModal(component, locale)
            await wrapper.setProps({ show: true }); await flushPromises()
            await (wrapper.vm as any).startTest(); await flushPromises()
            const panel = wrapper.get('[data-testid="account-test-timing"]')
            expect(panel.text()).toContain(locale === 'en' ? 'Total' : '总耗时')
            expect(panel.text()).not.toContain('accountTestTiming.')
            expect(panel.text()).toMatch(/UTC|GMT/)
            expect(panel.find('details').attributes('open')).toBeUndefined()
            await panel.get('summary').trigger('click')
            if (scenario.endsWith('responses') || scenario === 'apikey-chat') {
              expect(wrapper.text()).toContain('hello synthetic')
              expect(panel.get('[data-metric="first_content"]').text()).toMatch(/\d/)
              expect(panel.get('[data-metric="stream_output"]').text()).toMatch(/\d/)
            }
            if (scenario === 'non-stream' || scenario === 'metadata-only') expect(panel.get('[data-metric="first_content"]').text()).toContain('—')
            if (scenario.startsWith('timeout-')) expect(panel.text()).toContain(locale === 'en' ? 'Timeout' : '超时')
            if (scenario.startsWith('canceled-')) expect(panel.text()).toContain(locale === 'en' ? 'Canceled' : '取消')
            expect(reader.releaseLock).toHaveBeenCalledOnce()
            wrapper.unmount()
          })
        }
      }
    })
  })
}
