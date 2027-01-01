<template>
  <div
    data-testid="ticket-attachment-picker"
    @dragover.prevent="dragging = true"
    @dragleave="dragging = false"
    @drop.prevent.stop="onDrop"
  >
    <div
      class="rounded-xl transition-colors"
      :class="dragging ? 'bg-primary-50 outline-dashed outline-2 outline-primary-400 dark:bg-primary-900/20' : ''"
    >
      <div class="flex flex-wrap items-center gap-2">
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="disabled || items.length >= maxPerMessage"
          data-testid="ticket-attachment-add"
          @click="fileInput?.click()"
        >
          <Icon name="upload" size="xs" class="mr-1 inline h-4 w-4" />
          {{ t('supportTickets.attachments.add') }}
        </button>
        <span class="text-xs text-gray-400">
          {{ t('supportTickets.attachments.hint', { max: maxPerMessage, size: maxSizeLabel }) }}
        </span>
        <input
          ref="fileInput"
          type="file"
          class="hidden"
          :accept="SUPPORT_TICKET_ATTACHMENT_ACCEPT"
          multiple
          data-testid="ticket-attachment-input"
          @change="onPick"
        />
      </div>
      <ul v-if="items.length" class="mt-2 flex flex-wrap gap-2" data-testid="ticket-attachment-list">
        <li
          v-for="item in items"
          :key="item.key"
          class="relative h-16 w-16 overflow-hidden rounded-lg ring-1 ring-gray-200 dark:ring-dark-600"
          data-testid="ticket-attachment-item"
          :data-status="item.status"
        >
          <img :src="item.previewUrl" :alt="item.file.name" class="h-full w-full object-cover" />
          <span
            v-if="item.status === 'uploading'"
            class="absolute inset-0 flex items-center justify-center bg-black/40 text-[10px] text-white"
          >{{ t('supportTickets.attachments.uploading') }}</span>
          <span
            v-else-if="item.status === 'error'"
            class="absolute inset-0 flex items-center justify-center bg-red-600/60 px-1 text-center text-[10px] text-white"
          >{{ t('supportTickets.attachments.failed') }}</span>
          <button
            type="button"
            class="absolute right-0.5 top-0.5 flex h-5 w-5 items-center justify-center rounded-full bg-black/60 text-white hover:bg-black/80"
            :aria-label="t('supportTickets.attachments.remove')"
            :disabled="disabled"
            data-testid="ticket-attachment-remove"
            @click="removeItem(item)"
          >
            <Icon name="x" size="xs" class="h-3 w-3" />
          </button>
        </li>
      </ul>
      <p v-if="errorText" class="mt-1 text-xs text-red-600 dark:text-red-400" data-testid="ticket-attachment-error">{{ errorText }}</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import {
  SUPPORT_TICKET_ATTACHMENT_ACCEPT,
  SUPPORT_TICKET_ATTACHMENT_DEFAULT_MAX_BYTES,
  SUPPORT_TICKET_ATTACHMENT_DEFAULT_MAX_PER_MESSAGE,
  deleteTicketAttachment,
  uploadTicketAttachment,
  type SupportTicketAttachment,
} from '@/api/supportTickets'
import { getStoredUserID } from '@/api/tokenRefresh'
import { supportTicketErrorMessage } from './supportTickets'

export interface TicketAttachmentPickerState {
  /** Ids of uploads ready to bind to the message being composed. */
  ids: number[]
  /** An upload is still in flight; sending must wait. */
  pending: boolean
  /** An upload failed; sending must wait until it is removed or retried. */
  failed: boolean
}

interface PickerItem {
  key: number
  owner: number | null
  admin: boolean
  file: File
  previewUrl: string
  status: 'uploading' | 'ready' | 'error'
  attachment?: SupportTicketAttachment
}

const props = withDefaults(defineProps<{
  /** Upload through the admin endpoints (admin reply box). */
  admin?: boolean
  maxBytes?: number
  maxPerMessage?: number
  disabled?: boolean
}>(), { admin: false, disabled: false })

const emit = defineEmits<{ (e: 'change', state: TicketAttachmentPickerState): void }>()

const { t } = useI18n()
const fileInput = ref<HTMLInputElement | null>(null)
const items = ref<PickerItem[]>([])
const errorText = ref('')
const dragging = ref(false)
let nextKey = 1

const maxBytes = computed(() => props.maxBytes ?? SUPPORT_TICKET_ATTACHMENT_DEFAULT_MAX_BYTES)
const maxPerMessage = computed(() => props.maxPerMessage ?? SUPPORT_TICKET_ATTACHMENT_DEFAULT_MAX_PER_MESSAGE)
const maxSizeLabel = computed(() => {
  const mb = maxBytes.value / (1024 * 1024)
  return `${Number.isInteger(mb) ? mb : mb.toFixed(1)}MB`
})

function publish() {
  emit('change', {
    ids: items.value.filter((item) => item.status === 'ready' && item.attachment).map((item) => item.attachment!.id),
    pending: items.value.some((item) => item.status === 'uploading'),
    failed: items.value.some((item) => item.status === 'error'),
  })
}

function isAcceptedImage(file: File): boolean {
  return ['image/png', 'image/jpeg', 'image/gif', 'image/webp'].includes(file.type)
}

/** Adds files from any source: file dialog, clipboard paste or drag & drop. */
function addFiles(files: Iterable<File>) {
  if (props.disabled) return
  errorText.value = ''
  for (const file of files) {
    if (!isAcceptedImage(file)) {
      errorText.value = t('supportTickets.attachments.typeOnly')
      continue
    }
    if (file.size > maxBytes.value) {
      errorText.value = t('supportTickets.attachments.tooLarge', { size: maxSizeLabel.value })
      continue
    }
    if (items.value.length >= maxPerMessage.value) {
      errorText.value = t('supportTickets.attachments.tooMany', { max: maxPerMessage.value })
      break
    }
    const item: PickerItem = {
      key: nextKey++, file, previewUrl: URL.createObjectURL(file), status: 'uploading',
      owner: getStoredUserID(), admin: props.admin,
    }
    items.value.push(item)
    publish()
    void upload(items.value[items.value.length - 1])
  }
}

async function release(item: PickerItem, attachment = item.attachment) {
  if (!attachment || !item.owner || getStoredUserID() !== item.owner) return
  // A submitted upload may already be bound. Only the server decides deletion.
  await deleteTicketAttachment(attachment.id, item.admin).catch(() => {})
}

async function upload(item: PickerItem) {
  try {
    const attachment = await uploadTicketAttachment(item.file, item.admin)
    if (!items.value.includes(item)) {
      // The composer discarded this file while the upload was in flight.
      await release(item, attachment)
      return
    }
    if (item.owner !== getStoredUserID()) return
    item.attachment = attachment
    item.status = 'ready'
  } catch (err) {
    if (!items.value.includes(item) || item.owner !== getStoredUserID()) return
    item.status = 'error'
    errorText.value = supportTicketErrorMessage(err, t)
  }
  publish()
}

async function removeItem(item: PickerItem) {
  if (props.disabled) return
  items.value = items.value.filter((candidate) => candidate.key !== item.key)
  URL.revokeObjectURL(item.previewUrl)
  publish()
  await release(item)
}

function onPick(event: Event) {
  const input = event.target as HTMLInputElement
  if (input.files) addFiles(input.files)
  input.value = ''
}

/** Paste entry point; parents forward the composer's paste events here. */
function handlePaste(event: ClipboardEvent) {
  const files = [...(event.clipboardData?.files ?? [])]
  if (!files.length) return
  event.preventDefault()
  addFiles(files)
}

function onDrop(event: DragEvent) {
  dragging.value = false
  const files = [...(event.dataTransfer?.files ?? [])]
  if (files.length) addFiles(files)
}

function detach() {
  const previous = items.value
  items.value = []
  for (const item of previous) URL.revokeObjectURL(item.previewUrl)
  errorText.value = ''
  return previous
}

/** After a successful send the uploads belong to the message. */
function clear() {
  detach()
  publish()
}

/** Drop unsent uploads, without racing a message that is still being sent. */
async function discard() {
  if (props.disabled) return
  const previous = detach()
  publish()
  await Promise.all(previous.map(item => release(item)))
}

onBeforeUnmount(() => {
  const previous = detach()
  if (!props.disabled) for (const item of previous) void release(item)
})

defineExpose({ addFiles, handlePaste, handleDrop: onDrop, clear, discard })
</script>
