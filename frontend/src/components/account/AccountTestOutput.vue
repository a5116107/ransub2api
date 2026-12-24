<template>
  <div class="group relative">
    <div
      ref="terminalRef"
      class="max-h-[240px] min-h-[120px] overflow-y-auto break-words rounded-xl border border-gray-700 bg-gray-900 p-4 font-mono text-sm dark:border-gray-800 dark:bg-black"
    >
      <!-- Status Line -->
      <div v-if="output.status === 'idle'" class="flex items-center gap-2 text-gray-500">
        <Icon name="play" size="sm" :stroke-width="2" />
        <span>{{ t('admin.accounts.readyToTest') }}</span>
      </div>
      <div v-else-if="output.status === 'connecting'" class="flex items-center gap-2 text-yellow-400">
        <Icon name="refresh" size="sm" class="animate-spin" :stroke-width="2" />
        <span>{{ t('admin.accounts.connectingToApi') }}</span>
      </div>

      <!-- Output Lines -->
      <div v-for="(line, index) in output.lines" :key="index" :class="line.class">
        {{ line.text }}
      </div>

      <!-- Streaming Content -->
      <div v-if="output.streamingContent" class="text-green-400">
        {{ output.streamingContent }}<span class="animate-pulse">_</span>
      </div>

      <!-- Result Status -->
      <div
        v-if="output.status === 'success'"
        class="mt-3 flex items-center gap-2 break-all border-t border-gray-700 pt-3 text-green-400"
      >
        <Icon name="check" size="sm" :stroke-width="2" />
        <span>{{ t('admin.accounts.testCompleted') }}</span>
      </div>
      <div
        v-else-if="output.status === 'error'"
        class="mt-3 flex items-center gap-2 break-all border-t border-gray-700 pt-3 text-red-400"
      >
        <Icon name="x" size="sm" :stroke-width="2" />
        <span>{{ output.errorMessage }}</span>
      </div>
    </div>

    <!-- Copy Button -->
    <button
      v-if="output.lines.length > 0"
      type="button"
      @click="copyOutput"
      class="absolute right-2 top-2 rounded-lg bg-gray-800/80 p-1.5 text-gray-400 opacity-0 transition-all hover:bg-gray-700 hover:text-white focus:opacity-100 group-hover:opacity-100"
      :title="t('admin.accounts.copyOutput')"
    >
      <Icon name="link" size="sm" :stroke-width="2" />
    </button>
  </div>

  <div v-if="output.generatedImages.length > 0" class="space-y-2">
    <div class="text-xs font-medium text-gray-600 dark:text-gray-300">
      {{ t('admin.accounts.imagePreview') }}
    </div>
    <div class="flex flex-wrap justify-center gap-3">
      <button
        v-for="(image, index) in output.generatedImages"
        type="button"
        :key="`${image.url}-${index}`"
        class="group/img relative cursor-pointer overflow-hidden rounded-xl border border-gray-200 bg-white shadow-sm transition hover:border-primary-300 hover:shadow-md dark:border-dark-500 dark:bg-dark-700"
        @click="previewImageUrl = image.url"
      >
        <img
          :src="image.url"
          :alt="t('admin.accounts.imagePreviewAlt', { index: index + 1 })"
          class="max-h-[360px] w-full object-contain"
        />
        <div class="absolute inset-0 flex items-center justify-center bg-black/0 transition-colors group-hover/img:bg-black/20">
          <Icon name="eye" size="lg" class="text-white opacity-0 drop-shadow-lg transition-opacity group-hover/img:opacity-100" :stroke-width="2" />
        </div>
        <div class="border-t border-gray-100 px-3 py-1.5 text-xs text-gray-500 dark:border-dark-500 dark:text-gray-300">
          {{ image.mimeType || 'image/*' }}
        </div>
      </button>
    </div>
  </div>

  <div v-if="output.generatedAudios.length > 0" class="space-y-2">
    <div class="text-xs font-medium text-gray-600 dark:text-gray-300">
      {{ t('admin.accounts.audioPreview') }}
    </div>
    <div
      v-for="(audio, index) in output.generatedAudios"
      :key="`audio-${index}`"
      class="rounded-xl border border-gray-200 bg-white p-3 dark:border-dark-500 dark:bg-dark-700"
    >
      <audio :src="audio.url" controls class="w-full" :type="audio.mimeType" />
      <div class="mt-1 text-xs text-gray-500 dark:text-gray-300">{{ audio.mimeType || 'audio/*' }}</div>
    </div>
  </div>

  <div v-if="output.generatedVideos.length > 0" class="space-y-2">
    <div class="text-xs font-medium text-gray-600 dark:text-gray-300">
      {{ t('admin.accounts.videoPreview') }}
    </div>
    <div
      v-for="(video, index) in output.generatedVideos"
      :key="`video-${index}`"
      class="overflow-hidden rounded-xl border border-gray-200 bg-black dark:border-dark-500"
    >
      <video :src="video.url" controls class="max-h-[360px] w-full" :type="video.mimeType" />
      <div class="border-t border-gray-100 bg-white px-3 py-1.5 text-xs text-gray-500 dark:border-dark-500 dark:bg-dark-700 dark:text-gray-300">
        {{ video.mimeType || 'video/*' }}
      </div>
    </div>
  </div>

  <!-- Image Lightbox -->
  <Teleport to="body">
    <Transition name="fade">
      <div
        v-if="previewImageUrl"
        class="fixed inset-0 z-[100] flex items-center justify-center bg-black/80 p-4"
        @click.self="previewImageUrl = ''"
      >
        <button
          type="button"
          :aria-label="t('common.close')"
          class="absolute right-4 top-4 rounded-full bg-black/50 p-2 text-white transition-colors hover:bg-black/70"
          @click="previewImageUrl = ''"
        >
          <Icon name="x" size="lg" :stroke-width="2" />
        </button>
        <img
          :src="previewImageUrl"
          :alt="t('admin.accounts.imageLightboxAlt')"
          class="max-h-[90vh] max-w-[90vw] rounded-lg object-contain shadow-2xl"
        />
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import { useClipboard } from '@/composables/useClipboard'
import type { AccountTestOutput } from '@/composables/useAccountTestStream'

const props = defineProps<{ output: AccountTestOutput }>()
const { t } = useI18n()
const { copyToClipboard } = useClipboard()
const terminalRef = ref<HTMLElement | null>(null)
const previewImageUrl = ref('')
watch(() => props.output.generatedImages, () => { previewImageUrl.value = '' })
watch(() => [props.output.lines.length, props.output.streamingContent, props.output.status], () => {
  if (terminalRef.value) terminalRef.value.scrollTop = terminalRef.value.scrollHeight
}, { flush: 'post' })

function copyOutput() {
  copyToClipboard(props.output.lines.map(line => line.text).join('\n'), t('admin.accounts.outputCopied'))
}
</script>

<style scoped>
.fade-enter-active,
.fade-leave-active {
  transition: opacity 0.2s ease;
}
.fade-enter-from,
.fade-leave-to {
  opacity: 0;
}
</style>
