<template>
  <details class="mt-3 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="manual-applicability-form">
    <summary class="cursor-pointer text-sm font-medium">{{ t(`${prefix}.title`) }}</summary>
    <p class="input-hint mt-2">{{ t(`${prefix}.hint`) }}</p>
    <p v-if="current" class="mt-2 text-xs" data-testid="manual-current-status">{{ t(`${prefix}.${current.status}`) }}<template v-if="current.source_version"> · {{ current.source_version }}</template><template v-if="current.expires_at"> · {{ current.expires_at }}</template></p>
    <label class="mt-3 flex items-center gap-2 text-sm">
      <input v-model="editing" type="checkbox" data-testid="manual-edit" />{{ t(`${prefix}.edit`) }}
    </label>
    <fieldset v-if="editing" class="mt-3 space-y-3" :disabled="revoke">
      <label class="block text-xs">{{ t(`${prefix}.version`) }}<input v-model="version" class="input mt-1" maxlength="128" data-testid="manual-version" /></label>
      <label class="block text-xs">{{ t(`${prefix}.reason`) }}<textarea v-model="reason" class="input mt-1" maxlength="512" rows="2" data-testid="manual-reason" /></label>
      <label class="block text-xs">{{ t(`${prefix}.expiry`) }}<input v-model="expiry" type="datetime-local" class="input mt-1" data-testid="manual-expiry" /></label>
      <div v-for="(entry, index) in entries" :key="index" class="space-y-2 rounded bg-gray-50 p-3 dark:bg-dark-800" data-testid="manual-entry">
        <label class="block text-xs">{{ t(`${prefix}.model`) }}<input v-model="entry.model" class="input mt-1" maxlength="200" data-testid="manual-model" /></label>
        <label class="block text-xs">{{ t(`${prefix}.protocol`) }}
          <select :value="entry.protocol" class="input mt-1" data-testid="manual-protocol" @change="setProtocol(entry, ($event.target as HTMLSelectElement).value)"><option value="responses_http">Responses HTTP</option><option value="responses_ws_v2">Responses WS v2</option><option value="chat_http">Chat Completions</option><option value="messages_http">Messages</option><option value="gemini_http">Gemini</option></select>
        </label>
        <div class="grid grid-cols-1 gap-2 sm:grid-cols-2">
          <label v-if="responses(entry)" class="block text-xs">{{ t(`${prefix}.capability`) }}
            <select v-model="entry.capability" class="input mt-1" data-testid="manual-capability"><option value="text">{{ t(`${prefix}.capabilityText`) }}</option><option value="client_function">{{ t(`${prefix}.capabilityFunctions`) }}</option></select>
          </label>
          <p v-if="responses(entry) && entry.capability === 'client_function'" class="input-hint" data-testid="manual-capability-hint">{{ t(`${prefix}.capabilityHint`) }}</p>
          <label class="block text-xs">{{ t(`${prefix}.tier`) }}<input v-model="entry.service_tier" :readonly="entry.protocol === 'gemini_http'" class="input mt-1" data-testid="manual-tier" /></label>
          <label class="block text-xs">{{ t(`${prefix}.effort`) }}<input v-model="entry.reasoning_effort" :readonly="entry.protocol === 'gemini_http'" class="input mt-1" data-testid="manual-effort" /></label>
        </div>
        <div v-if="responses(entry)" class="space-y-2">
          <label class="block text-xs">{{ t(`${prefix}.summary`) }}
            <select v-model="entry.reasoning_summary" class="input mt-1" data-testid="manual-summary"><option value="">{{ t(`${prefix}.summaryAbsent`) }}</option><option value="none">none</option><option value="auto">auto</option><option value="concise">concise</option><option value="detailed">detailed</option></select>
          </label>
          <label class="flex items-start gap-2 text-xs"><input v-model="entry.include_encrypted_content" type="checkbox" class="mt-0.5" data-testid="manual-encrypted" />{{ t(`${prefix}.encrypted`) }}</label>
          <label class="block text-xs">{{ t(`${prefix}.verbosity`) }}
            <select v-model="entry.text_verbosity" class="input mt-1" data-testid="manual-verbosity"><option value="">{{ t(`${prefix}.verbosityAbsent`) }}</option><option value="low">low</option><option value="medium">medium</option><option value="high">high</option></select>
          </label>
        </div>
        <div v-if="entry.protocol === 'messages_http'" class="space-y-2" data-testid="manual-messages-options">
          <label class="block text-xs">{{ t(`${prefix}.speed`) }}<select v-model="entry.speed" class="input mt-1" data-testid="manual-speed"><option value="">{{ t(`${prefix}.summaryAbsent`) }}</option><option value="standard">{{ t(`${prefix}.speedStandard`) }}</option><option value="fast">{{ t(`${prefix}.speedFast`) }}</option></select></label>
          <label class="block text-xs">{{ t(`${prefix}.thinking`) }}<select v-model="entry.thinking_mode" class="input mt-1" data-testid="manual-thinking"><option value="">{{ t(`${prefix}.summaryAbsent`) }}</option><option value="disabled">disabled</option><option value="adaptive">adaptive</option><option value="enabled">enabled</option></select></label>
          <label v-if="entry.thinking_mode === 'enabled'" class="block text-xs">{{ t(`${prefix}.thinkingBudget`) }}<input v-model.number="entry.thinking_budget" type="number" min="1" step="1" class="input mt-1" data-testid="manual-thinking-budget" /></label>
          <label class="flex items-start gap-2 text-xs"><input v-model="entry.nativeEdit" type="checkbox" data-testid="manual-native-edit" @change="entry.nativeEdit && updateNativeOptions(entry)" />{{ t(`${prefix}.nativeEdit`) }}</label>
          <template v-if="entry.nativeEdit">
            <label class="block text-xs">{{ t(`${prefix}.nativeVersion`) }}<input v-model="entry.nativeVersion" maxlength="4096" class="input mt-1" data-testid="manual-native-version" @input="updateNativeOptions(entry)" /></label>
            <label class="block text-xs">{{ t(`${prefix}.nativeBeta`) }}<input v-model="entry.nativeBeta" maxlength="4096" class="input mt-1" data-testid="manual-native-beta" @input="updateNativeOptions(entry)" /></label>
            <label class="flex items-start gap-2 text-xs"><input v-model="entry.nativeQuery" type="checkbox" data-testid="manual-native-query" @change="updateNativeOptions(entry)" />beta=true</label>
          </template>
          <p class="input-hint" data-testid="manual-native-status">{{ t(`${prefix}.${entry.nativePending || !entry.protocol_options ? 'nativePending' : 'nativeBound'}`) }}</p>
        </div>
        <div v-if="entry.protocol === 'gemini_http'" class="space-y-2" data-testid="manual-gemini-options">
          <p class="input-hint">{{ t(`${prefix}.geminiHint`) }}</p>
          <label class="flex items-start gap-2 text-xs"><input v-model="entry.nativeEdit" type="checkbox" data-testid="manual-native-edit" @change="entry.nativeEdit && updateNativeOptions(entry)" />{{ t(`${prefix}.geminiEdit`) }}</label>
          <template v-if="entry.nativeEdit">
            <label class="flex items-start gap-2 text-xs"><input v-model="entry.geminiStream" type="checkbox" data-testid="manual-gemini-stream" @change="updateNativeOptions(entry)" />{{ t(`${prefix}.geminiStream`) }}</label>
            <label class="block text-xs">{{ t(`${prefix}.thinking`) }}<select v-model="entry.thinking_mode" class="input mt-1" data-testid="manual-gemini-thinking" @change="setGeminiThinking(entry)"><option value="">{{ t(`${prefix}.summaryAbsent`) }}</option><option value="level">{{ t(`${prefix}.geminiLevel`) }}</option><option value="budget">{{ t(`${prefix}.thinkingBudget`) }}</option></select></label>
            <label v-if="entry.thinking_mode === 'level'" class="block text-xs">{{ t(`${prefix}.effort`) }}<select v-model="entry.reasoning_effort" class="input mt-1" data-testid="manual-gemini-level" @change="updateNativeOptions(entry)"><option value="minimal">minimal</option><option value="low">low</option><option value="medium">medium</option><option value="high">high</option></select></label>
            <label v-if="entry.thinking_mode === 'budget'" class="block text-xs">{{ t(`${prefix}.geminiBudget`) }}<input v-model.number="entry.thinking_budget" type="number" min="-1" step="1" class="input mt-1" data-testid="manual-gemini-budget" @input="updateNativeOptions(entry)" /></label>
          </template>
          <p class="input-hint" data-testid="manual-native-status">{{ t(`${prefix}.${entry.nativePending || !entry.protocol_options ? 'nativePending' : 'nativeBound'}`) }}</p>
        </div>
        <label class="block text-xs">{{ t(`${prefix}.applies`) }}
          <select v-model="entry.group_rate_applies" class="input mt-1" data-testid="manual-applies"><option :value="true">{{ t('admin.accounts.upstreamBilling.applicability.covered') }}</option><option :value="false">{{ t('admin.accounts.upstreamBilling.applicability.excluded') }}</option><option :value="null">{{ t('admin.accounts.upstreamBilling.applicability.unknown') }}</option></select>
        </label>
        <button type="button" class="text-xs text-red-600" :disabled="entries.length === 1" @click="entries.splice(index, 1)">{{ t(`${prefix}.remove`) }}</button>
      </div>
      <button type="button" class="btn btn-secondary" :disabled="entries.length >= 128" data-testid="manual-add" @click="entries.push(emptyEntry())">{{ t(`${prefix}.add`) }}</button>
      <label class="flex items-start gap-2 text-xs"><input v-model="confirmed" type="checkbox" class="mt-0.5" data-testid="manual-confirm" />{{ t(`${prefix}.confirm`) }}</label>
    </fieldset>
    <label v-if="current && current.status !== 'revoked'" class="mt-3 flex items-center gap-2 text-xs text-red-600"><input v-model="revoke" type="checkbox" data-testid="manual-revoke" />{{ t(`${prefix}.revoke`) }}</label>
  </details>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Account, UpstreamBillingApplicabilityEntry, UpstreamBillingManualApplicabilityUpdate } from '@/types'
import { validGeminiEvidenceScope } from '@/utils/procurementScopeEvidence'

const props = defineProps<{ account: Account; show: boolean }>()
const { t } = useI18n()
const prefix = 'admin.accounts.upstreamBilling.manualApplicability'
const current = ref(props.account.extra?.upstream_billing_manual_applicability)
type Entry = Omit<UpstreamBillingApplicabilityEntry, 'conclusion' | 'reasoning_summary' | 'text_verbosity' | 'capability' | 'thinking_mode' | 'speed'> & { reasoning_summary: NonNullable<UpstreamBillingApplicabilityEntry['reasoning_summary']> | ''; text_verbosity: NonNullable<UpstreamBillingApplicabilityEntry['text_verbosity']> | ''; capability: NonNullable<UpstreamBillingApplicabilityEntry['capability']>; thinking_mode?: NonNullable<UpstreamBillingApplicabilityEntry['thinking_mode']> | ''; speed?: 'standard' | 'fast' | ''; geminiStream?: boolean; nativeEdit?: boolean; nativeVersion?: string; nativeBeta?: string; nativeQuery?: boolean; nativePending?: boolean; nativeSequence?: number }
const emptyEntry = (): Entry => ({ model: '', protocol: 'responses_http', service_tier: 'unspecified', reasoning_effort: 'unspecified', context: 'all', group_rate_applies: true, reasoning_summary: '', include_encrypted_content: false, text_verbosity: '', capability: 'text' })
const editing = ref(false), revoke = ref(false), confirmed = ref(false)
const version = ref(''), reason = ref(''), expiry = ref('')
const entries = ref<Entry[]>([emptyEntry()])
const responses = (entry: { protocol: string }) => ['responses_http', 'responses_ws_v2'].includes(entry.protocol)
function setProtocol(entry: Entry, protocol: string) {
  entry.protocol = protocol
  if (protocol !== 'messages_http' && protocol !== 'gemini_http') { entry.speed = undefined; entry.nativeSequence = (entry.nativeSequence ?? 0) + 1; entry.nativePending = false; return }
  entry.capability = 'text'; entry.service_tier = 'unspecified'; entry.reasoning_effort = 'unspecified'
  entry.speed = undefined; entry.thinking_mode = ''; entry.thinking_budget = undefined; entry.geminiStream = true
  entry.nativeEdit = true; entry.nativeVersion = '2023-06-01'; entry.nativeBeta = ''; entry.nativeQuery = true
  void updateNativeOptions(entry)
}
function setGeminiThinking(entry: Entry) {
  entry.reasoning_effort = entry.thinking_mode === 'level' ? 'low' : 'unspecified'
  entry.thinking_budget = entry.thinking_mode === 'budget' ? -1 : undefined
  void updateNativeOptions(entry)
}
async function updateNativeOptions(entry: Entry) {
  const sequence = (entry.nativeSequence ?? 0) + 1
  entry.nativeSequence = sequence; entry.nativePending = true; entry.protocol_options = undefined
  try {
    const version = entry.nativeVersion ?? '', beta = entry.nativeBeta ?? ''
    if (version.length > 4096 || beta.length > 4096 || /[\r\n\0]/.test(version + beta)) return
    let raw = `${entry.nativeQuery ? 'beta=true' : ''}\0${version}\0${beta}`
    if (entry.protocol === 'gemini_http') {
      const base = String(props.account.credentials?.base_url || 'https://generativelanguage.googleapis.com').trim().replace(/\/+$/, '')
      const target = new URL(`${base}/v1beta/models/scope:${entry.geminiStream ? 'streamGenerateContent?alt=sse' : 'generateContent'}`)
      const marker = target.pathname.indexOf('/models/')
      if (target.username || target.password || target.hash || marker < 0 || !['', 'level', 'budget'].includes(entry.thinking_mode ?? '') ||
        entry.thinking_mode === 'budget' && (!Number.isSafeInteger(entry.thinking_budget) || entry.thinking_budget! < -1) ||
        entry.thinking_mode === 'level' && !['minimal', 'low', 'medium', 'high'].includes(entry.reasoning_effort)) return
      raw = JSON.stringify({ path: target.pathname.slice(0, marker) + '/models/', query: entry.geminiStream ? 'alt=sse' : '',
        ...(entry.thinking_mode ? { thinkingConfig: entry.thinking_mode === 'level' ? { thinkingLevel: entry.reasoning_effort } : { thinkingBudget: entry.thinking_budget } } : {}) })
    }
    const hash = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(raw))
    if (entry.nativeSequence === sequence && ['messages_http', 'gemini_http'].includes(entry.protocol)) entry.protocol_options = Array.from(new Uint8Array(hash), b => b.toString(16).padStart(2, '0')).join('')
  } catch { /* Keep the current scope unconfirmed after a local hashing failure. */ }
  finally { if (entry.nativeSequence === sequence) entry.nativePending = false }
}
watch([() => props.account.id, () => props.show], () => {
  // Keep the opened evidence and revision together until the form is reopened.
  // A list refresh must neither discard a draft nor authorize it with a new CAS.
  current.value = props.account.extra?.upstream_billing_manual_applicability
  editing.value = false; revoke.value = false; confirmed.value = false
  version.value = current.value?.source_version ?? ''
  reason.value = current.value?.reason ?? ''
  const date = new Date(current.value?.expires_at ?? Date.now() + 3600000)
  expiry.value = Number.isFinite(date.getTime()) ? new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16) : ''
  entries.value = current.value?.entries?.length
    ? current.value.entries.map(({ conclusion: _conclusion, ...entry }) => ({ ...entry, reasoning_summary: entry.reasoning_summary ?? '', text_verbosity: entry.text_verbosity ?? '', capability: entry.capability ?? 'text', nativeVersion: '2023-06-01', nativeBeta: '', nativeQuery: true, geminiStream: true }))
    : [emptyEntry()]
}, { immediate: true })

function buildUpdate(): UpstreamBillingManualApplicabilityUpdate | undefined {
  const expected_revision = current.value?.revision ?? ''
  if (revoke.value) return { revoke: true, expected_revision }
  if (!editing.value) return undefined // An ordinary save never renews a TTL.
  const end = new Date(expiry.value).getTime(), duration = end - Date.now()
  if (!confirmed.value || !version.value.trim() || !reason.value.trim() || !Number.isFinite(duration) || duration <= 0 || duration > 86400000 || entries.value.some(entry => !entry.model.trim())) {
    throw new Error(t(`${prefix}.invalid`))
  }
  if (entries.value.some(entry => entry.protocol === 'messages_http' && (entry.nativePending || !/^[a-f0-9]{64}$/.test(entry.protocol_options ?? '') || entry.thinking_mode === 'enabled' && (!Number.isSafeInteger(entry.thinking_budget) || entry.thinking_budget! <= 0)))) throw new Error(t(`${prefix}.invalid`))
  if (entries.value.some(entry => entry.protocol === 'gemini_http' && (entry.nativePending || !validGeminiEvidenceScope({ version: 2, protocol: entry.protocol, model: entry.model, stream: true, capability: 'text', service_tier: entry.service_tier, reasoning_effort: entry.reasoning_effort, ...(entry.thinking_mode ? { thinking_mode: entry.thinking_mode } : {}), ...(entry.thinking_mode === 'budget' && entry.thinking_budget !== undefined ? { thinking_budget: entry.thinking_budget } : {}), protocol_options: entry.protocol_options })))) throw new Error(t(`${prefix}.invalid`))
  const explicit = entries.value.some(entry => ['messages_http', 'gemini_http'].includes(entry.protocol) || responses(entry) && entry.capability === 'client_function')
  return { expected_revision, confirm_current_binding: true, source_version: version.value.trim(), reason: reason.value.trim(), expires_at: new Date(end).toISOString(), entries: entries.value.map(({ reasoning_summary, include_encrypted_content, text_verbosity, capability, thinking_mode, thinking_budget, protocol_options, speed, geminiStream: _stream, nativeEdit: _edit, nativeVersion: _version, nativeBeta: _beta, nativeQuery: _query, nativePending: _pending, nativeSequence: _sequence, ...entry }) => ({
    ...entry,
    ...(explicit ? { capability: responses(entry) ? capability : 'text' as const } : {}),
    ...(responses(entry) && reasoning_summary ? { reasoning_summary } : {}),
    ...(responses(entry) && include_encrypted_content ? { include_encrypted_content: true } : {}),
    ...(responses(entry) && text_verbosity ? { text_verbosity } : {}),
    ...(entry.protocol === 'gemini_http' ? { ...(thinking_mode ? { thinking_mode } : {}), ...(thinking_mode === 'budget' && thinking_budget !== undefined ? { thinking_budget } : {}), protocol_options } : {}),
    ...(entry.protocol === 'messages_http' ? { ...(thinking_mode ? { thinking_mode } : {}), ...(thinking_mode === 'enabled' ? { thinking_budget } : {}), ...(speed ? { speed } : {}), protocol_options } : {})
  })) }
}
defineExpose({ buildUpdate })
</script>
