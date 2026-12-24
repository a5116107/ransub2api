<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.testAccountConnection')"
    width="normal"
    @close="handleClose"
  >
    <div class="space-y-4">
      <AccountTestTiming :timing="connectionTiming.timing.value" :delivery="connectionTiming.delivery.value" />
      <AccountTestEvidence v-if="connectionTiming.evidence.value" :evidence="connectionTiming.evidence.value" :status="status" />
      <AccountTestModelNotice :account="account" :error="modelLoadError" @retry="loadAvailableModels" />
      <!-- Account Info Card -->
      <div
        v-if="account"
        class="flex items-center justify-between rounded-xl border border-gray-200 bg-gradient-to-r from-gray-50 to-gray-100 p-3 dark:border-dark-500 dark:from-dark-700 dark:to-dark-600"
      >
        <div class="flex min-w-0 items-center gap-3">
          <div
            class="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg bg-gradient-to-br from-primary-500 to-primary-600"
          >
            <Icon name="play" size="md" class="text-white" :stroke-width="2" />
          </div>
          <div class="min-w-0">
            <div class="break-words font-semibold text-gray-900 dark:text-gray-100">{{ account.name }}</div>
            <div class="flex flex-wrap items-center gap-1.5 text-xs text-gray-500 dark:text-gray-400">
              <span
                class="rounded bg-gray-200 px-1.5 py-0.5 text-[10px] font-medium uppercase dark:bg-dark-500"
              >
                {{ account.type }}
              </span>
              <span>{{ t('admin.accounts.account') }}</span>
            </div>
          </div>
        </div>
        <span
          :class="[
            'rounded-full px-2.5 py-1 text-xs font-semibold',
            account.status === 'active'
              ? 'bg-green-100 text-green-700 dark:bg-green-500/20 dark:text-green-400'
              : 'bg-gray-100 text-gray-600 dark:bg-gray-700 dark:text-gray-400'
          ]"
        >
          {{ account.status }}
        </span>
      </div>

      <!-- Grok: mode first, then optional model / mode params -->
      <div v-if="isGrokAccount" class="space-y-1.5">
        <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t('admin.accounts.grok.testMode') }}
        </label>
        <Select
          v-model="grokTestMode"
          :options="grokTestModeOptions"
          :disabled="status === 'connecting'"
        />
        <p class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.grok.testModeHint') }}
        </p>
      </div>

      <div v-if="showModelSelect" class="space-y-1.5">
        <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t('admin.accounts.selectTestModel') }}
        </label>
        <Select
          v-model="selectedModelId"
          :options="modelOptionsForMode"
          :disabled="loadingModels || status === 'connecting'"
          value-key="id"
          label-key="display_name"
          :placeholder="loadingModels ? t('common.loading') + '...' : t('admin.accounts.selectTestModel')"
        />
      </div>

      <div v-if="isOpenAIAccount" class="space-y-1.5">
        <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t('admin.accounts.openai.testMode') }}
        </label>
        <Select
          v-model="testMode"
          :options="openAITestModeOptions"
          :disabled="status === 'connecting'"
        />
      </div>

      <div v-if="supportsPromptInput" class="space-y-1.5">
        <TextArea
          v-model="testPrompt"
          :label="promptInputLabel"
          :placeholder="promptInputPlaceholder"
          :hint="promptInputHint"
          :disabled="status === 'connecting'"
          rows="3"
        />
      </div>
      <p
        v-else-if="isGrokAccount && promptInputHint"
        class="text-xs text-gray-500 dark:text-gray-400"
      >
        {{ promptInputHint }}
      </p>

      <!-- Optional media uploads for real generation / transcription -->
      <div v-if="supportsImageUpload || supportsAudioUpload" class="space-y-1.5">
        <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ supportsImageUpload ? imageUploadLabel : t('admin.accounts.grok.audioUploadLabel') }}
        </label>
        <div class="flex items-center gap-3">
          <button type="button" class="btn btn-secondary btn-sm shrink-0" :disabled="status === 'connecting'" @click="fileInput?.click()">
            {{ t(supportsImageUpload ? 'admin.accounts.grok.chooseImageFile' : 'admin.accounts.grok.chooseAudioFile') }}
          </button>
          <span class="min-w-0 truncate text-xs text-gray-500 dark:text-gray-400">
            {{ upload ? t('common.selectedFile', { name: upload.name }) : t('common.noFileSelected') }}
          </span>
          <input
            ref="fileInput"
            type="file"
            :accept="supportsImageUpload ? 'image/png,image/jpeg,image/webp,image/gif' : 'audio/*,.wav,.mp3,.m4a,.ogg,.webm'"
            class="hidden"
            :disabled="status === 'connecting'"
            @change="onFileChange"
            @cancel="clearMediaUploads"
          />
        </div>
        <p class="text-xs text-gray-500 dark:text-gray-400">{{ supportsImageUpload ? imageUploadHint : t('admin.accounts.grok.audioUploadHint') }}</p>
        <div v-if="supportsImageUpload && upload" class="overflow-hidden rounded-lg border border-gray-200 dark:border-dark-500">
          <img :src="upload.data" :alt="t('admin.accounts.grok.uploadPreviewAlt')" class="max-h-40 w-full object-contain bg-gray-50 dark:bg-dark-700" />
        </div>
      </div>

      <AccountTestOutput :output="output" />

      <!-- Test Info -->
      <div class="flex items-center justify-between px-1 text-xs text-gray-500 dark:text-gray-400">
        <div class="flex items-center gap-3">
          <span class="flex items-center gap-1">
            <Icon name="grid" size="sm" :stroke-width="2" />
            {{ t('admin.accounts.testModel') }}
          </span>
        </div>
        <span class="flex items-center gap-1">
          <Icon name="chat" size="sm" :stroke-width="2" />
          {{ testModeSummary }}
        </span>
      </div>
    </div>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button
          @click="handleClose"
          class="rounded-lg bg-gray-100 px-4 py-2 text-sm font-medium text-gray-700 transition-colors hover:bg-gray-200 dark:bg-dark-600 dark:text-gray-300 dark:hover:bg-dark-500"
        >
          {{ t('common.close') }}
        </button>
        <button
          @click="startTest"
          :disabled="!canStartTest"
          :class="[
            'flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-medium transition-all',
            !canStartTest
              ? 'cursor-not-allowed bg-primary-400 text-white'
              : status === 'success'
                ? 'bg-green-500 text-white hover:bg-green-600'
                : status === 'error'
                  ? 'bg-orange-500 text-white hover:bg-orange-600'
                  : 'bg-primary-500 text-white hover:bg-primary-600'
          ]"
        >
          <Icon
            v-if="status === 'connecting'"
            name="refresh"
            size="sm"
            class="animate-spin"
            :stroke-width="2"
          />
          <Icon v-else-if="status === 'idle'" name="play" size="sm" :stroke-width="2" />
          <Icon v-else name="refresh" size="sm" :stroke-width="2" />
          <span>
            {{
              status === 'connecting'
                ? t('admin.accounts.testing')
                : status === 'idle'
                  ? t('admin.accounts.startTest')
                  : t('admin.accounts.retry')
            }}
          </span>
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import AccountTestTiming from '@/components/account/AccountTestTiming.vue'
import AccountTestOutput from '@/components/account/AccountTestOutput.vue'
import { useAccountTestStream } from '@/composables/useAccountTestStream'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'
import TextArea from '@/components/common/TextArea.vue'
import { Icon } from '@/components/icons'
import AccountTestEvidence from '@/components/account/AccountTestEvidence.vue'
import AccountTestModelNotice from '@/components/account/AccountTestModelNotice.vue'
import { useAccountTestModels } from '@/composables/useAccountTestModels'
import type { Account } from '@/types'

const { t } = useI18n()

const props = defineProps<{
  show: boolean
  account: Account | null
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const { connectionTiming, status, output, abortStream, resetState, runTest, handleEvent } = useAccountTestStream({ adminUI: true })
const {
  availableModels, selectedModelId, loadingModels, modelLoadError, loadAvailableModels,
  isOpenAIAccount, supportsImageTest: supportsStandardImageTest
} = useAccountTestModels(props)
const testPrompt = ref('')
const testMode = ref<'default' | 'compact'>('default')
const grokTestMode = ref<'text' | 'image' | 'video' | 'search' | 'tts' | 'stt' | 'realtime'>('text')
const upload = ref<{ name: string; data: string } | null>(null)
const fileInput = ref<HTMLInputElement | null>(null)
const pendingRead = shallowRef<FileReader | null>(null)
const isGrokAccount = computed(() => props.account?.platform === 'grok')
const openAITestModeOptions = computed(() => [
  { value: 'default', label: t('admin.accounts.openai.testModeDefault') },
  { value: 'compact', label: t('admin.accounts.openai.testModeCompact') }
])
const grokTestModeOptions = computed(() => [
  { value: 'text', label: t('admin.accounts.grok.testModeText') },
  { value: 'image', label: t('admin.accounts.grok.testModeImage') },
  { value: 'video', label: t('admin.accounts.grok.testModeVideo') },
  { value: 'search', label: t('admin.accounts.grok.testModeSearch') },
  { value: 'tts', label: t('admin.accounts.grok.testModeTTS') },
  { value: 'stt', label: t('admin.accounts.grok.testModeSTT') },
  { value: 'realtime', label: t('admin.accounts.grok.testModeRealtime') }
])
const isGrokImageModel = (id: string) => {
  const modelID = id.toLowerCase()
  return (
    modelID === 'grok-imagine' ||
    modelID === 'grok-imagine-edit' ||
    modelID.startsWith('grok-imagine-image')
  )
}
const isGrokVideoModel = (id: string) => {
  const modelID = id.toLowerCase()
  return modelID.startsWith('grok-imagine-video') || modelID.startsWith('grok-video')
}
const isGrokTextModel = (id: string) => !isGrokImageModel(id) && !isGrokVideoModel(id)

const supportsImageTest = computed(
  () => supportsStandardImageTest.value || (isGrokAccount.value && grokTestMode.value === 'image')
)

// Model select only when the mode needs a model.
const showModelSelect = computed(() => {
  if (!isGrokAccount.value) return true
  return grokTestMode.value === 'text' || grokTestMode.value === 'image' || grokTestMode.value === 'video'
})

const modelOptionsForMode = computed(() => {
  if (!isGrokAccount.value) return availableModels.value
  if (grokTestMode.value === 'image') {
    return availableModels.value.filter((m) => isGrokImageModel(m.id))
  }
  if (grokTestMode.value === 'video') {
    return availableModels.value.filter((m) => isGrokVideoModel(m.id))
  }
  if (grokTestMode.value === 'text') {
    return availableModels.value.filter((m) => isGrokTextModel(m.id))
  }
  return []
})

const supportsPromptInput = computed(() => {
  if (!isGrokAccount.value) {
    return supportsImageTest.value
  }
  return (
    grokTestMode.value === 'image' ||
    grokTestMode.value === 'video' ||
    grokTestMode.value === 'search' ||
    grokTestMode.value === 'tts'
  )
})

const supportsImageUpload = computed(
  () => isGrokAccount.value && (grokTestMode.value === 'image' || grokTestMode.value === 'video')
)
const supportsAudioUpload = computed(() => isGrokAccount.value && grokTestMode.value === 'stt')
const imageUploadLabel = computed(() =>
  grokTestMode.value === 'video'
    ? t('admin.accounts.grok.videoFirstFrameLabel')
    : t('admin.accounts.grok.imageUploadLabel')
)

const imageUploadHint = computed(() =>
  grokTestMode.value === 'video'
    ? t('admin.accounts.grok.videoFirstFrameHint')
    : t('admin.accounts.grok.imageUploadHint')
)

const clearMediaUploads = () => {
  const previous = pendingRead.value
  pendingRead.value = null
  previous?.abort()
  upload.value = null
  if (fileInput.value) fileInput.value.value = ''
}

const onFileChange = (event: Event) => {
  const file = (event.target as HTMLInputElement).files?.[0]
  if (status.value === 'connecting') return
  resetState()
  clearMediaUploads()
  if (!file) return
  if (file.size > 6 * 1024 * 1024) {
    output.errorMessage = t('admin.accounts.grok.mediaTooLarge')
    status.value = 'error'
    return
  }
  const reader = new FileReader()
  pendingRead.value = reader
  reader.onload = () => {
    if (pendingRead.value !== reader) return
    pendingRead.value = null
    upload.value = { name: file.name, data: String(reader.result || '') }
  }
  const failed = () => {
    if (pendingRead.value !== reader) return
    pendingRead.value = null
    output.errorMessage = t('admin.accounts.grok.fileReadFailed')
    status.value = 'error'
  }
  reader.onerror = failed
  try { reader.readAsDataURL(file) } catch { failed() }
}

const promptInputLabel = computed(() => {
  if (grokTestMode.value === 'video') {
    return t('admin.accounts.videoPromptLabel')
  }
  if (grokTestMode.value === 'search') {
    return t('admin.accounts.grok.searchQueryLabel')
  }
  if (grokTestMode.value === 'tts') {
    return t('admin.accounts.grok.ttsTextLabel')
  }
  return t('admin.accounts.imagePromptLabel')
})

const promptInputPlaceholder = computed(() => {
  if (grokTestMode.value === 'video') {
    return t('admin.accounts.videoPromptPlaceholder')
  }
  if (supportsImageTest.value) {
    return t('admin.accounts.imagePromptPlaceholder')
  }
  if (grokTestMode.value === 'search') {
    return t('admin.accounts.grok.searchQueryPlaceholder')
  }
  if (grokTestMode.value === 'tts') {
    return t('admin.accounts.grok.ttsTextPlaceholder')
  }
  return ''
})

const promptInputHint = computed(() => {
  if (grokTestMode.value === 'video') {
    return t('admin.accounts.videoTestHint')
  }
  if (supportsImageTest.value) {
    return t('admin.accounts.imageTestHint')
  }
  if (grokTestMode.value === 'search') {
    return t('admin.accounts.grok.searchTestHint')
  }
  if (grokTestMode.value === 'tts') {
    return t('admin.accounts.grok.ttsTestHint')
  }
  if (grokTestMode.value === 'stt') {
    return t('admin.accounts.grok.sttTestHint')
  }
  if (grokTestMode.value === 'realtime') {
    return t('admin.accounts.grok.realtimeTestHint')
  }
  return ''
})

const testModeSummary = computed(() => {
  if (isGrokAccount.value) {
    switch (grokTestMode.value) {
      case 'video':
        return t('admin.accounts.videoTestMode')
      case 'image':
        return t('admin.accounts.imageTestMode')
      case 'search':
        return t('admin.accounts.grok.searchTestMode')
      case 'tts':
        return t('admin.accounts.grok.ttsTestMode')
      case 'stt':
        return t('admin.accounts.grok.sttTestMode')
      case 'realtime':
        return t('admin.accounts.grok.realtimeTestMode')
      default:
        return t('admin.accounts.grok.textTestMode')
    }
  }
  if (supportsImageTest.value) return t('admin.accounts.imageTestMode')
  return t('admin.accounts.testPrompt')
})

const canStartTest = computed(() =>
  status.value !== 'connecting' && !pendingRead.value && (!showModelSelect.value || !!selectedModelId.value)
)

const applyDefaultPromptForMode = () => {
  if (!supportsPromptInput.value) return
  if (testPrompt.value.trim()) return
  if (grokTestMode.value === 'video') {
    testPrompt.value = t('admin.accounts.videoPromptDefault')
  } else if (supportsImageTest.value) {
    testPrompt.value = t('admin.accounts.imagePromptDefault')
  } else if (grokTestMode.value === 'search') {
    testPrompt.value = t('admin.accounts.grok.searchQueryDefault')
  } else if (grokTestMode.value === 'tts') {
    testPrompt.value = t('admin.accounts.grok.ttsTextDefault')
  }
}

const pickDefaultModelForMode = () => {
  const opts = modelOptionsForMode.value
  if (!opts.length) {
    selectedModelId.value = ''
    return
  }
  if (opts.some((m) => m.id === selectedModelId.value)) return
  if (grokTestMode.value === 'text') {
    const preferred =
      opts.find((m) => m.id.includes('grok-4.5')) ||
      opts.find((m) => m.id === 'grok') ||
      opts[0]
    selectedModelId.value = preferred.id
    return
  }
  selectedModelId.value = opts[0].id
}

watch(availableModels, () => {
  if (isGrokAccount.value && availableModels.value.length) {
    pickDefaultModelForMode()
    applyDefaultPromptForMode()
  }
})

watch(grokTestMode, () => {
  if (!isGrokAccount.value) return
  resetState()
  testPrompt.value = ''
  clearMediaUploads()
  pickDefaultModelForMode()
  applyDefaultPromptForMode()
})

const grokRequestMessages = {
  text: 'admin.accounts.sendingTestMessage',
  image: 'admin.accounts.sendingImageRequest',
  video: 'admin.accounts.sendingVideoRequest',
  search: 'admin.accounts.grok.sendingSearchRequest',
  tts: 'admin.accounts.grok.sendingTTSRequest',
  stt: 'admin.accounts.grok.sendingSTTRequest',
  realtime: 'admin.accounts.grok.sendingRealtimeRequest'
}

const startTest = () => {
  if (!props.show || !props.account || !canStartTest.value) return
  const mode = grokTestMode.value
  const sending = isGrokAccount.value ? grokRequestMessages[mode]
    : supportsImageTest.value ? 'admin.accounts.sendingImageRequest' : 'admin.accounts.sendingTestMessage'
  const modeLabel = isGrokAccount.value ? grokTestModeOptions.value.find(o => o.value === mode)?.label : undefined
  return runTest(props.account, {
    model_id: showModelSelect.value ? selectedModelId.value : '',
    prompt: supportsPromptInput.value ? testPrompt.value.trim() : '',
    mode: isGrokAccount.value ? mode : isOpenAIAccount.value ? testMode.value : undefined,
    image_data_url: supportsImageUpload.value ? upload.value?.data : undefined,
    audio_data_url: supportsAudioUpload.value ? upload.value?.data : undefined
  }, event => handleEvent(event, sending), modeLabel)
}

const handleClose = () => {
  abortStream()
  clearMediaUploads()
  emit('close')
}

onBeforeUnmount(clearMediaUploads)
watch([() => props.show, () => props.account?.id], () => {
  clearMediaUploads()
  if (!props.show || !props.account) return abortStream()
  testPrompt.value = ''
  testMode.value = 'default'
  grokTestMode.value = 'text'
  resetState()
})
</script>
