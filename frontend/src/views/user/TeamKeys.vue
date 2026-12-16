<template>
  <section class="card space-y-4 p-5" :aria-busy="busy">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <h2 class="font-semibold">{{ label('keys') }}</h2>
      <button class="btn btn-secondary" data-testid="load-keys" :disabled="busy" @click="load">{{ label('loadKeys') }}</button>
    </div>
    <p v-if="error" role="alert" class="break-words">{{ error }}</p>
    <div v-if="issued" class="space-y-2">
      <label>{{ label('issued') }}<input readonly :value="issued" data-testid="issued" class="input mt-1 w-full" @focus="selectKey" /></label>
      <button class="btn btn-secondary" data-testid="hide-key" @click="issued = ''">{{ t('common.close') }}</button>
    </div>
    <template v-if="rows">
      <button v-if="writable" class="btn btn-primary" data-testid="new-key" :disabled="busy" @click="edit(null)">{{ label('newKey') }}</button>
      <form v-if="editing && writable" class="space-y-3" @submit.prevent="save">
        <fieldset class="grid gap-3 sm:grid-cols-2" :disabled="busy">
          <legend v-if="selected" class="break-all">#{{ selected.id }} · {{ label('group') }} #{{ selected.group_id }}</legend>
          <label class="min-w-0">{{ label('keyName') }}
            <input v-model.trim="draft.name" required maxlength="100" data-testid="key-name" class="input mt-1 w-full" />
          </label>
          <label v-if="!selected" class="min-w-0">{{ label('group') }}
            <select v-model="group" data-testid="key-group" class="input mt-1 w-full" required>
              <option :value="0">—</option>
              <option v-for="item in groups" :key="item.id" :value="item.id">#{{ item.id }} · {{ item.name }}</option>
            </select>
          </label>
          <label v-for="key in limits" :key="key" class="min-w-0">{{ label(key) }}
            <input v-model.trim="draft[key]" inputmode="decimal" maxlength="19" required :data-testid="key" class="input mt-1 w-full" />
          </label>
          <label class="min-w-0">{{ label('concurrency') }}
            <input v-model.number="draft.concurrency_limit" type="number" required min="0" max="2147483647" class="input mt-1 w-full" />
          </label>
          <label v-if="selected" class="min-w-0">{{ label('expiry') }}
            <input v-model="expiry" type="datetime-local" class="input mt-1 w-full" />
          </label>
          <label v-else class="min-w-0">{{ label('days') }}
            <input v-model.number="days" type="number" min="1" max="36500" class="input mt-1 w-full" />
          </label>
          <label v-for="field in ipFields" :key="field" class="min-w-0">{{ label(field) }}
            <textarea v-model="ips[field]" class="input mt-1 w-full" />
          </label>
        </fieldset>
        <p class="text-sm">{{ label('keyHint') }}</p>
        <p v-if="limits.some(key => !validKeyLimit(draft[key]))" role="alert">{{ label('keyLimitError') }}</p>
        <div class="flex flex-wrap gap-2">
          <button class="btn btn-primary" data-testid="save-key" :disabled="busy || !valid">{{ t('common.save') }}</button>
          <button type="button" class="btn btn-secondary" :disabled="busy" @click="editing = false">{{ t('common.cancel') }}</button>
        </div>
      </form>
      <p v-if="!rows.length">{{ t('common.noData') }}</p>
      <div class="max-h-96 space-y-3 overflow-auto">
        <article v-for="row in rows" :key="row.id" class="space-y-2 break-all border-t pt-3 text-sm dark:border-dark-700" :data-testid="`key-${row.id}`">
          <p>#{{ row.id }} · {{ keyName(row.name) }} · {{ row.status }} · {{ label('group') }} #{{ row.group_id }} · {{ label('members') }} #{{ row.user_id }}</p>
          <p>{{ label('used') }} {{ row.quota_used }} / {{ row.quota || label('unlimited') }} <span v-if="row.expires_at">· {{ label('expires') }} {{ formatDateTime(row.expires_at) }}</span></p>
          <div v-if="writable" class="flex flex-wrap gap-2">
            <button class="btn btn-secondary" :disabled="busy" :data-testid="`edit-${row.id}`" @click="edit(row)">{{ t('common.edit') }}</button>
            <button class="btn btn-secondary" :disabled="busy" :data-testid="`toggle-${row.id}`" @click="ask(row, row.status === 'active' ? 'disableKey' : 'enableKey')">{{ label(row.status === 'active' ? 'disableKey' : 'enableKey') }}</button>
            <button class="btn btn-secondary" :disabled="busy" :data-testid="`rotate-${row.id}`" @click="ask(row, 'rotate')">{{ label('rotate') }}</button>
            <button class="btn btn-secondary" :disabled="busy" :data-testid="`delete-${row.id}`" @click="ask(row, 'deleteKey')">{{ label('deleteKey') }}</button>
          </div>
        </article>
      </div>
    </template>
    <TeamActionDialog v-if="action === 'newKey' || action === 'rotate'" :title="`${label(action)} · #${team.id} ${team.name}`"
      :message="action === 'rotate' ? `${label('rotateHint')} #${selected?.id}` : `${draft.name} · ${label('group')} #${group}`" @cancel="action = null" @confirm="apply" />
    <ConfirmDialog v-else-if="action" :show="true" :title="label(action)" :message="`#${selected?.id} ${keyName(selected?.name ?? '')} · ${label(action + 'Hint')}`" :danger="action !== 'enableKey'" @cancel="action = null" @confirm="apply()" />
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { teamsAPI as api, teamAmount, type KeySettings, type KeyPatch, type Team, type TeamKey, type TeamVerification } from '@/api/teams'
import { getAvailable } from '@/api/groups'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorCode, extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import TeamActionDialog from './TeamActionDialog.vue'

const props = defineProps<{ team: Team; manager: boolean }>()
const { t } = useI18n()
const label = (key: string) => t(`teams.${key}`)
const auth = useAuthStore()
const uid = auth.user!.id
const id = props.team.id
const writable = computed(() => props.team.status === 'active' && (props.manager || props.team.allow_member_key_creation === true))
const rows = ref<TeamKey[] | null>(null)
const groups = ref<Awaited<ReturnType<typeof getAvailable>>>([])
const group = ref(0)
const selected = ref<TeamKey | null>(null)
const editing = ref(false)
const limits = ['quota', 'rate_limit_5h', 'rate_limit_1d', 'rate_limit_7d'] as const
const ipFields = ['ip_whitelist', 'ip_blacklist'] as const
const ips = ref({ ip_whitelist: '', ip_blacklist: '' })
const days = ref<number | ''>('')
const expiry = ref('')
const draft = ref<KeySettings>(settings(null))
const issued = ref('')
const error = ref('')
const busy = ref(false)
type Operation = 'newKey' | 'rotate' | 'enableKey' | 'disableKey' | 'deleteKey' | 'edit'
const action = ref<Operation | null>(null)
let active = true
onBeforeUnmount(() => { active = false; issued.value = '' })
function selectKey(event: Event) {
  (event.target as HTMLInputElement).select()
}
// The service stores Go html.EscapeString(name). Decode one layer for plain text and edits.
function keyName(name: string) {
  return name.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&#34;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&')
}
function amount(n = 0) {
  return n > 0 && n < 0.000001 ? n.toFixed(8) : String(n)
}
// TeamKeyLimits accepts only decimals that survive a float64 round trip.
function validKeyLimit(raw: string) {
  const value = teamAmount(raw)
  return value !== null && teamAmount(amount(Number(value))) === value
}
function settings(row: TeamKey | null): KeySettings {
  return {
    name: keyName(row?.name ?? ''), concurrency_limit: row?.concurrency_limit ?? 0,
    quota: amount(row?.quota), rate_limit_5h: amount(row?.rate_limit_5h), rate_limit_1d: amount(row?.rate_limit_1d), rate_limit_7d: amount(row?.rate_limit_7d),
    ip_whitelist: row?.ip_whitelist ?? [], ip_blacklist: row?.ip_blacklist ?? [],
  }
}
const valid = computed(() => draft.value.name && limits.every(key => validKeyLimit(draft.value[key]))
  && Number.isInteger(draft.value.concurrency_limit) && draft.value.concurrency_limit >= 0 && draft.value.concurrency_limit <= 2147483647
  && (!expiry.value || Number.isFinite(Date.parse(expiry.value)))
  && (selected.value ? Object.keys(changes()).length > 0 : groups.value.some(g => g.id === group.value)))
function changes(): KeyPatch {
  const current = settings(selected.value)
  const patch: KeyPatch = Object.fromEntries(Object.entries(draft.value).filter(([key, value]) => !Array.isArray(value) && current[key as keyof KeySettings] !== value))
  for (const field of ipFields) {
    const list = ips.value[field].split(/[\n,]/).map(v => v.trim()).filter(Boolean)
    if (JSON.stringify(list) !== JSON.stringify(current[field])) patch[field] = list
  }
  if (expiry.value) patch.expires_at = new Date(expiry.value).toISOString()
  return patch
}
function ensure(ok: boolean) {
  if (!ok) throw new Error(label('unconfirmed'))
}
function matchesSettings(result: TeamKey, patch: KeyPatch) {
  return (patch.status === undefined || result.status === patch.status)
    && (patch.name === undefined || keyName(result.name) === patch.name)
    && (patch.concurrency_limit === undefined || result.concurrency_limit === patch.concurrency_limit)
    && (patch.expires_at === undefined || (!!result.expires_at && Date.parse(result.expires_at) === Date.parse(patch.expires_at)))
    && limits.every(key => patch[key] === undefined || (Number.isFinite(result[key])
      && teamAmount(amount(result[key])) === teamAmount(patch[key])))
    && ipFields.every(key => patch[key] === undefined || JSON.stringify(result[key] ?? []) === JSON.stringify(patch[key]))
}
function visible(row: TeamKey) {
  return row?.team_id === id && Number.isSafeInteger(row.id) && row.id > 0 && typeof row.name === 'string'
    && Number.isSafeInteger(row.user_id) && row.user_id > 0 && (props.manager || row.user_id === uid)
}
async function run(work: () => Promise<void>) {
  if (busy.value || !active) return
  busy.value = true
  error.value = issued.value = ''
  try { await work() } catch (e) {
    if (active) error.value = extractApiErrorCode(e) === 'TEAM_PASSWORD_REQUIRED' ? label('wrongPassword') : extractApiErrorMessage(e, label('failed'))
  } finally { busy.value = false }
}
async function read() {
  rows.value = null
  const result = await api.teamKeys(id)
  if (!active) return
  ensure(Array.isArray(result?.items) && result.items.length === result.total && result.items.every(row => visible(row) && !row.key))
  rows.value = result.items
}
function load() {
  editing.value = false
  void run(read)
}
function edit(row: TeamKey | null) {
  void run(async () => {
    editing.value = false
    if (!row) {
      const available = await getAvailable()
      if (!active) return
      groups.value = available.filter(item => item.subscription_type === 'standard' && item.status === 'active')
      if (!groups.value.length) throw new Error(label('noGroups'))
    }
    selected.value = row
    draft.value = settings(row)
    for (const field of ipFields) ips.value[field] = draft.value[field].join('\n')
    days.value = expiry.value = ''
    group.value = 0
    editing.value = true
  })
}
function ask(row: TeamKey, operation: Operation) {
  editing.value = false
  selected.value = row
  action.value = operation
}
function save() {
  if (!valid.value || busy.value) return
  action.value = selected.value ? 'edit' : 'newKey'
  if (selected.value) apply()
}
function apply(proof?: TeamVerification) {
  const operation = action.value
  const row = selected.value
  action.value = null
  if (!operation || !writable.value || auth.user?.id !== uid || (row && !visible(row))) return
  void run(async () => {
    let result: TeamKey
    if (operation === 'newKey' && proof && valid.value) {
      const payload = { ...draft.value, ...changes(), group_id: group.value, ...(days.value ? { expires_in_days: days.value } : {}) }
      result = await api.createKey(id, payload, proof)
      if (!active) return
      ensure(visible(result) && result.user_id === uid && result.group_id === payload.group_id && matchesSettings(result, payload)
        && (!payload.expires_in_days || (!!result.expires_at && Number.isFinite(Date.parse(result.expires_at)))))
    } else if (row && operation === 'deleteKey') {
      const deleted = await api.deleteKey(id, row.id)
      if (!active) return
      ensure(deleted?.deleted === true)
      await read()
      if (active) ensure(!rows.value?.some(item => item.id === row.id))
      return
    } else if (row) {
      if (operation === 'rotate' && !proof) return
      const patch: KeyPatch = operation === 'edit' ? changes() : { status: operation === 'enableKey' ? 'active' : 'disabled' }
      result = await api.updateKey(id, row.id, operation === 'rotate' && proof ? { regenerate_key: true, ...proof } : patch)
      if (!active) return
      ensure(visible(result) && result.id === row.id && result.user_id === row.user_id && result.group_id === row.group_id)
      if (operation !== 'rotate') ensure(!result.key && matchesSettings(result, patch))
    } else return
    if (operation === 'newKey' || operation === 'rotate') {
      if (!result.key || !/^tk_[a-f0-9]{64}$/.test(result.key)) throw new Error(label('unconfirmed'))
      issued.value = result.key
    }
    editing.value = false
    await read()
  })
}
</script>
