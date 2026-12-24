import { onBeforeUnmount, reactive, toRefs } from 'vue'
import { useI18n } from 'vue-i18n'
import { ADMIN_UI_REQUEST_HEADER } from '@/api/adminUIRequest'
import { buildApiUrl } from '@/api/client'
import { consumeAccountTestStream } from '@/utils/accountTestStream'
import type { Account } from '@/types'
import { useAccountTestTiming, type AccountTestTiming } from './useAccountTestTiming'

export type AccountTestStatus = 'idle' | 'connecting' | 'success' | 'error'
interface PreviewMedia {
  url: string
  mimeType?: string
}
export interface AccountTestOutput {
  status: AccountTestStatus
  errorMessage: string
  lines: { text: string; class: string }[]
  streamingContent: string
  generatedImages: PreviewMedia[]
  generatedAudios: PreviewMedia[]
  generatedVideos: PreviewMedia[]
}
interface TestEvent {
  type: string
  timing?: AccountTestTiming
  upstream_status?: unknown
  upstream_model?: unknown
  request_id?: unknown
  upstream_error_code?: unknown
  text?: string
  model?: string
  success?: boolean
  error?: string
  mime_type?: string
  image_url?: string
  audio_url?: string
  video_url?: string
}
interface TestRequest {
  model_id: string
  prompt: string
  mode?: string
  image_data_url?: string
  audio_data_url?: string
}

export function useAccountTestStream(options: { adminUI?: boolean; onTested?: () => void }) {
  const { t } = useI18n()
  const connectionTiming = useAccountTestTiming()
  const output = reactive<AccountTestOutput>({
    status: 'idle', errorMessage: '', lines: [], streamingContent: '',
    generatedImages: [], generatedAudios: [], generatedVideos: []
  })
  const { status, errorMessage } = toRefs(output)
  let active: AbortController | null = null

  function abortStream() {
    if (!active) return
    connectionTiming.cancel()
    status.value = 'idle'
    active.abort()
    active = null
  }
  onBeforeUnmount(abortStream)

  function resetState(starting = false) {
    abortStream()
    if (starting) connectionTiming.begin()
    else connectionTiming.reset()
    status.value = 'idle'
    output.lines = []
    output.streamingContent = ''
    errorMessage.value = ''
    output.generatedImages = []
    output.generatedAudios = []
    output.generatedVideos = []
  }

  function addLine(text: string, style = 'text-gray-300') {
    output.lines.push({ text, class: style })
  }

  function handleEvent(event: TestEvent, sending = 'admin.accounts.sendingTestMessage') {
    if (!connectionTiming.accept(event)) return
    switch (event.type) {
      case 'test_start':
        addLine(t('admin.accounts.testRequestStarted'), 'text-gray-400')
        if (event.model) addLine(t('admin.accounts.usingModel', { model: event.model }), 'text-cyan-400')
        addLine(t(sending), 'text-gray-400')
        addLine('')
        addLine(t('admin.accounts.response'), 'text-yellow-400')
        break
      case 'content':
        if (event.text) output.streamingContent += event.text
        break
      case 'status':
        if (event.text) addLine(event.text, 'text-cyan-300')
        break
      case 'image':
        if (event.image_url) {
          output.generatedImages.push({ url: event.image_url, mimeType: event.mime_type })
          addLine(t('admin.accounts.imageReceived', { count: output.generatedImages.length }), 'text-purple-300')
        }
        break
      case 'audio':
        if (options.adminUI && event.audio_url) {
          output.generatedAudios.push({ url: event.audio_url, mimeType: event.mime_type })
          addLine(t('admin.accounts.audioReceived', { count: output.generatedAudios.length }), 'text-purple-300')
        }
        break
      case 'video':
        if (options.adminUI && event.video_url) {
          output.generatedVideos.push({ url: event.video_url, mimeType: event.mime_type })
          addLine(t('admin.accounts.videoReceived', { count: output.generatedVideos.length }), 'text-purple-300')
        }
        break
      case 'test_complete':
      case 'error':
        if (output.streamingContent) {
          addLine(output.streamingContent, 'text-green-300')
          output.streamingContent = ''
        }
        if (event.type === 'test_complete' && event.success === true) {
          status.value = 'success'
        } else {
          status.value = 'error'
          errorMessage.value = event.error || t(event.type === 'error' ? 'common.unknownError' : 'admin.accounts.testFailed')
        }
        options.onTested?.()
        break
    }
  }

  async function runTest(account: Account, body: TestRequest, onEvent: (event: TestEvent) => void, modeLabel?: string) {
    if (status.value === 'connecting') return
    resetState(true)
    status.value = 'connecting'
    addLine(t('admin.accounts.startingTestForAccount', { name: account.name }), 'text-blue-400')
    addLine(t('admin.accounts.testAccountTypeLabel', { type: account.type }), 'text-gray-400')
    if (modeLabel) addLine(t('admin.accounts.grok.selectedTestMode', { mode: modeLabel }), 'text-gray-400')
    addLine('')

    const controller = new AbortController()
    active = controller
    try {
      const headers: Record<string, string> = {
        Authorization: `Bearer ${localStorage.getItem('auth_token')}`,
        'Content-Type': 'application/json'
      }
      if (options.adminUI) headers[ADMIN_UI_REQUEST_HEADER] = '1'
      const response = await fetch(buildApiUrl(`/admin/accounts/${account.id}/test`), {
        method: 'POST', headers, body: JSON.stringify(body), signal: controller.signal
      })
      if (!response.ok) throw new Error(`HTTP error! status: ${response.status}`)
      await consumeAccountTestStream(response, controller.signal, event => {
        if (active === controller) onEvent(event)
      })
      if (active !== controller) return
      connectionTiming.finish()
      if (status.value === 'connecting') {
        status.value = 'error'
        errorMessage.value = t('accountTestTiming.delivery.incomplete')
      }
    } catch (error) {
      if (active !== controller) return
      if (error instanceof DOMException && error.name === 'AbortError') {
        connectionTiming.cancel()
        status.value = 'idle'
        return
      }
      connectionTiming.fail()
      status.value = 'error'
      errorMessage.value = error instanceof Error ? error.message : t('common.unknownError')
      addLine(t('admin.accounts.errorPrefix', { message: errorMessage.value }), 'text-red-400')
    } finally {
      if (active === controller) active = null
    }
  }

  return { connectionTiming, status, output, abortStream, resetState, runTest, handleEvent }
}
