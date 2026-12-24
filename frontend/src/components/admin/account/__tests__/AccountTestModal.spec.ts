import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AccountTestModal from '../AccountTestModal.vue'

const { getAvailableModels, copyToClipboard } = vi.hoisted(() => ({
  getAvailableModels: vi.fn(),
  copyToClipboard: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getAvailableModels
    }
  }
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const messages: Record<string, string> = {
    'admin.accounts.imagePromptDefault': 'Generate a cute orange cat astronaut sticker on a clean pastel background.'
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.accounts.imageReceived' && params?.count) {
          return `received-${params.count}`
        }
        if (key === 'admin.accounts.imagePreviewAlt' && params?.index) {
          return `test-image-${params.index}`
        }
        return messages[key] || key
      }
    })
  }
})

function createStreamResponse(lines: string[]) {
  const encoder = new TextEncoder()
  const chunks = lines.map((line) => encoder.encode(line))
  let index = 0

  return {
    ok: true,
    body: {
      getReader: () => ({
        read: vi.fn().mockImplementation(async () => {
          if (index < chunks.length) {
            return { done: false, value: chunks[index++] }
          }
          return { done: true, value: undefined }
        })
      })
    }
  } as Response
}

function mountModal(account: Record<string, unknown> = {
  id: 42,
  name: 'Gemini Image Test',
  platform: 'gemini',
  type: 'apikey',
  status: 'active'
}) {
  return mount(AccountTestModal, {
    props: {
      show: false,
      account
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: { template: '<div class="select-stub"></div>' },
        TextArea: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template: '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />'
        },
        Icon: true
      }
    }
  })
}

describe('AccountTestModal', () => {
  beforeEach(() => {
    getAvailableModels.mockResolvedValue([
      { id: 'gemini-2.0-flash', display_name: 'Gemini 2.0 Flash' },
      { id: 'gemini-2.5-flash-image', display_name: 'Gemini 2.5 Flash Image' },
      { id: 'gemini-3.1-flash-image', display_name: 'Gemini 3.1 Flash Image' }
    ])
    copyToClipboard.mockReset()
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: vi.fn((key: string) => (key === 'auth_token' ? 'test-token' : null)),
        setItem: vi.fn(),
        removeItem: vi.fn(),
        clear: vi.fn()
      },
      configurable: true
    })
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gemini-2.5-flash-image"}\n',
        'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('gemini 图片模型测试会携带提示词并渲染图片预览', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a tiny orange cat astronaut')

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gemini-3.1-flash-image',
      prompt: 'draw a tiny orange cat astronaut'
    })

    const preview = wrapper.find('img[alt="test-image-1"]')
    expect(preview.exists()).toBe(true)
    expect(preview.attributes('src')).toBe('data:image/png;base64,QUJD')
  })

  it('grok 账号测试默认选择 Grok 模型', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'grok-4.3', display_name: 'Grok 4.3' },
      { id: 'grok-build-0.1', display_name: 'Grok Build 0.1' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"grok-4.3"}\n',
        'data: {"type":"content","text":"ok"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 13,
      name: 'Grok Account',
      platform: 'grok',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'grok-4.3',
      prompt: '',
      mode: 'text'
    })
  })

  it.each(['image', 'stt'])('isolates a late %s file read and clears an oversized replacement', async mode => {
    const readers: LocalRead[] = []
    class LocalRead {
      result = `data:application/octet-stream;base64,QUJ${readers.length}`
      onload?: () => void
      readAsDataURL() { readers.push(this) }
      abort = vi.fn()
    }
    vi.stubGlobal('FileReader', LocalRead)
    getAvailableModels.mockResolvedValue([{ id: 'grok-4.3' }, { id: 'grok-imagine' }])
    const account = { id: 42, name: 'Grok', platform: 'grok', type: 'apikey', status: 'active' }
    const wrapper = mountModal(account)
    const vm = wrapper.vm as any
    const choose = async (size = 10) => {
      const input = wrapper.get('input[type="file"]')
      Object.defineProperty(input.element, 'files', { configurable: true, value: [{ size, name: 'selected-file' }] })
      await input.trigger('change'); await flushPromises()
    }
    try {
      await wrapper.setProps({ show: true }); await flushPromises()
      vm.grokTestMode = mode; await flushPromises()
      await choose()
      expect(vm.canStartTest).toBe(false)
      await wrapper.setProps({ account: { ...account, id: 43 } } as any); await flushPromises()
      vm.grokTestMode = mode; await flushPromises()
      readers[0]!.onload?.(); await flushPromises()
      expect(wrapper.find('img').exists()).toBe(false)
      expect(vm.upload).toBeNull()
      await choose(); readers[1]!.onload?.(); await flushPromises()
      expect(vm.canStartTest).toBe(true)
      await vm.startTest(); await flushPromises()
      const payload = JSON.parse(vi.mocked(global.fetch).mock.calls[0]![1]!.body as string)
      expect(payload[mode === 'image' ? 'image_data_url' : 'audio_data_url']).toBe(readers[1]!.result)
      await choose(7 * 1024 * 1024)
      await vm.startTest(); await flushPromises()
      const retried = JSON.parse(vi.mocked(global.fetch).mock.calls[1]![1]!.body as string)
      expect(retried.image_data_url).toBeUndefined()
      expect(retried.audio_data_url).toBeUndefined()
      expect(readers[0]!.abort).toHaveBeenCalledOnce()
      await choose(); await choose()
      readers[3]!.onload?.(); readers[2]!.onload?.(); await flushPromises()
      expect(vm.upload.data).toBe(readers[3]!.result)
      await wrapper.get('input[type="file"]').trigger('cancel')
      expect(vm.upload).toBeNull()
      await choose()
      vm.grokTestMode = 'text'; await flushPromises()
      readers[4]!.onload?.(); await flushPromises()
      expect(readers[4]!.abort).toHaveBeenCalledOnce()
      expect(vm.upload).toBeNull()
      vm.grokTestMode = mode; await flushPromises()
      await choose()
      vm.handleClose()
      readers[5]!.onload?.(); await flushPromises()
      expect(readers[5]!.abort).toHaveBeenCalledOnce()
      expect(vm.upload).toBeNull()
      expect(global.fetch).toHaveBeenCalledTimes(2)
    } finally {
      wrapper.unmount()
      vi.unstubAllGlobals()
    }
  })

  it('OpenAI Compact 探测会携带 compact 测试模式', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 42,
      name: 'OpenAI OAuth',
      platform: 'openai',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'compact'
    await (wrapper.vm as any).startTest()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toMatchObject({
      model_id: 'gpt-5.4',
      prompt: '',
      mode: 'compact'
    })
  })
})


describe('Excel authorization model errors', () => {
  it('shows the authorization state, blocks an empty test and allows reloading', async () => {
    getAvailableModels.mockReset()
    getAvailableModels.mockRejectedValueOnce({reason: 'OPENAI_EXCEL_AUTH_VERIFICATION_REQUIRED', message: 'private error must not be rendered'})
    const wrapper = mountModal()
    await wrapper.setProps({show: true})
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('admin.accounts.excelAuthErrors.OPENAI_EXCEL_AUTH_VERIFICATION_REQUIRED')
    expect(wrapper.text()).not.toContain('private error')
    expect(wrapper.get('[role="alert"] a').attributes('href')).toBe('/admin/token-guard-v2')
    const start = wrapper.findAll('button').find(b => b.text().includes('admin.accounts.startTest'))!
    expect(start.attributes('disabled')).toBeDefined()
    getAvailableModels.mockResolvedValueOnce([{id:'gpt-6-astra',display_name:'Astra'}])
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(start.attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })
})


it('does not show legacy BPS authorization progress for managed authorization connections', async () => {
  getAvailableModels.mockResolvedValue([{id:'gpt-6-sol',display_name:'Sol'}])
  const wrapper = mountModal({id:42,name:'Managed BPS',platform:'openai',type:'oauth',status:'active',extra:{openai_excel_bps:true,openai_excel_bps_authorization_pending:true,openai_connections_managed:true}})
  await wrapper.setProps({show:true})
  await flushPromises()
  expect(wrapper.text()).not.toContain('admin.accounts.bpsAuthorizing')
  wrapper.unmount()
})

it('keeps native model testing available during automatic BPS authorization', async () => {
  getAvailableModels.mockResolvedValue([{id:'gpt-6-sol',display_name:'Sol'}])
  const wrapper = mountModal({id:42,name:'Automatic BPS',platform:'openai',type:'oauth',status:'active',extra:{openai_excel_bps:true,openai_excel_bps_authorization_pending:true}})
  await wrapper.setProps({show:true})
  await flushPromises()
  expect(wrapper.get('[role="status"]').text()).toContain('admin.accounts.bpsAuthorizing')
  const start=wrapper.findAll('button').find(b=>b.text().includes('admin.accounts.startTest'))!
  expect(start.attributes('disabled')).toBeUndefined()
  wrapper.unmount()
})
