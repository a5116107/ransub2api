import { defineStore } from 'pinia'
import { computed, ref, shallowRef } from 'vue'
import adminComplianceAPI, { type AdminComplianceStatus } from '@/api/admin/compliance'
import { getLocale } from '@/i18n'

const FALLBACK_ZH_PHRASE = '我已阅读、理解并同意 Sub2API 部署与运营合规承诺'
const FALLBACK_EN_PHRASE = 'I have read, understood, and agree to the Sub2API Deployment and Operation Compliance Commitment'

export const useAdminComplianceStore = defineStore('adminCompliance', () => {
  const status = ref<AdminComplianceStatus | null>(null)
  const pending = shallowRef<Promise<AdminComplianceStatus> | null>(null)
  const loading = computed(() => pending.value !== null)
  const submitting = ref(false)
  const initialized = computed(() => status.value !== null)
  let stateVersion = 0

  const shouldShow = computed(() => status.value?.required === true)
  const currentLocale = computed(() => getLocale())
  const expectedPhrase = computed(() => {
    if (currentLocale.value === 'zh') {
      return status.value?.ack_phrase_zh || FALLBACK_ZH_PHRASE
    }
    return status.value?.ack_phrase_en || FALLBACK_EN_PHRASE
  })

  // Login and navigation share a read. A 423, acceptance or logout supersedes it.
  function fetchStatus(): Promise<AdminComplianceStatus> {
    if (pending.value) return pending.value
    const request = adminComplianceAPI.getStatus().then(nextStatus => {
      if (pending.value === request) status.value = nextStatus
      return nextStatus
    }).finally(() => {
      if (pending.value === request) pending.value = null
    })
    pending.value = request
    return request
  }

  async function accept(phrase: string): Promise<AdminComplianceStatus> {
    const version = stateVersion
    submitting.value = true
    try {
      const nextStatus = await adminComplianceAPI.accept({
        phrase,
        language: currentLocale.value
      })
      if (version !== stateVersion) return nextStatus
      pending.value = null
      status.value = nextStatus
      return nextStatus
    } finally {
      if (version === stateVersion) submitting.value = false
    }
  }

  function requireAcknowledgement(partialStatus?: Partial<AdminComplianceStatus>): void {
    pending.value = null
    status.value = {
      required: true,
      version: partialStatus?.version || status.value?.version || 'v2026.06.10',
      document_path_zh: partialStatus?.document_path_zh || status.value?.document_path_zh || 'docs/legal/admin-compliance.zh.md',
      document_path_en: partialStatus?.document_path_en || status.value?.document_path_en || 'docs/legal/admin-compliance.en.md',
      document_url_zh: partialStatus?.document_url_zh || status.value?.document_url_zh || 'https://github.com/Wei-Shaw/sub2api/blob/main/docs/legal/admin-compliance.zh.md',
      document_url_en: partialStatus?.document_url_en || status.value?.document_url_en || 'https://github.com/Wei-Shaw/sub2api/blob/main/docs/legal/admin-compliance.en.md',
      ack_phrase_zh: partialStatus?.ack_phrase_zh || status.value?.ack_phrase_zh || FALLBACK_ZH_PHRASE,
      ack_phrase_en: partialStatus?.ack_phrase_en || status.value?.ack_phrase_en || FALLBACK_EN_PHRASE,
      acknowledgement: status.value?.acknowledgement
    }
  }

  function reset(): void {
    stateVersion++
    status.value = null
    pending.value = null
    submitting.value = false
  }

  return {
    status,
    loading,
    submitting,
    initialized,
    shouldShow,
    expectedPhrase,
    fetchStatus,
    accept,
    requireAcknowledgement,
    reset
  }
})
