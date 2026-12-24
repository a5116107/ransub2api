import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { adminAPI } from '@/api/admin'
import type { Account, ClaudeModel } from '@/types'

const geminiOrder = new Map([
  'gemini-3.1-flash-image', 'gemini-2.5-flash-image', 'gemini-3.5-flash', 'gemini-2.5-flash',
  'gemini-2.5-pro', 'gemini-3-flash-preview', 'gemini-3-pro-preview', 'gemini-2.0-flash'
].map((id, index) => [id, index]))
const priority = (model: ClaudeModel) => geminiOrder.get(model.id) ?? geminiOrder.size
const authReasons = new Set([
  'OPENAI_EXCEL_AUTH_PENDING', 'OPENAI_EXCEL_AUTH_FAILED', 'OPENAI_EXCEL_AUTH_VERIFICATION_REQUIRED',
  'OPENAI_EXCEL_AUTH_CONFIG_REQUIRED', 'OPENAI_EXCEL_AUTH_REQUIRED', 'OPENAI_EXCEL_AUTH_UNAVAILABLE'
])

export function useAccountTestModels(props: { show: boolean; account: Account | null }) {
  const availableModels = ref<ClaudeModel[]>([])
  const selectedModelId = ref('')
  const loadingModels = ref(false)
  const modelLoadError = ref('')
  const isOpenAIAccount = computed(() => props.account?.platform === 'openai')
  const gemini = computed(() => props.account?.platform === 'gemini' || props.account?.platform === 'antigravity')
  const supportsImageTest = computed(() => {
    const id = selectedModelId.value.toLowerCase()
    return (gemini.value && id.startsWith('gemini-') && id.includes('-image')) ||
      (isOpenAIAccount.value && id.startsWith('gpt-image-'))
  })
  let generation = 0
  async function loadAvailableModels() {
    const current = ++generation
    availableModels.value = []
    selectedModelId.value = ''
    modelLoadError.value = ''
    const account = props.account
    if (!props.show || !account) {
      loadingModels.value = false
      return
    }
    loadingModels.value = true
    try {
      const models = await adminAPI.accounts.getAvailableModels(account.id)
      if (current !== generation) return
      const list = gemini.value ? [...models].sort((a, b) => priority(a) - priority(b)) : models
      const preferred = account.platform === 'gemini' ? list[0] : list.find(m => m.id.includes('sonnet'))
      availableModels.value = list
      selectedModelId.value = preferred?.id || list[0]?.id || ''
    } catch (error) {
      if (current !== generation) return
      const reason = typeof error === 'object' && error && 'reason' in error ? error.reason : ''
      modelLoadError.value = typeof reason === 'string' && authReasons.has(reason)
        ? `admin.accounts.excelAuthErrors.${reason}` : 'admin.accounts.modelsLoadFailed'
    } finally {
      if (current === generation) loadingModels.value = false
    }
  }
  onBeforeUnmount(() => { generation++ })
  watch([() => props.show, () => props.account?.id], loadAvailableModels, { immediate: true })
  return { availableModels, selectedModelId, loadingModels, modelLoadError, loadAvailableModels, isOpenAIAccount, supportsImageTest }
}
