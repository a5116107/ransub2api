<template>
  <BaseDialog show width="wide" :title="t(c + 'title')" :show-close-button="!saving" :close-on-escape="!saving" @close="close">
    <div class="min-w-0 space-y-4 break-words text-sm" data-testid="claim-dialog">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <strong>{{ t(c + origin) }} · {{ t(c + 'range', { total: ids.length, from: start + 1, to: start + selected.length }) }}</strong>
        <div v-if="ids.length > supplyImpactLimit" class="flex gap-2">
          <button type="button" class="btn btn-secondary btn-sm" :disabled="saving || !start" @click="load(start - supplyImpactLimit)">{{ t('upstreamOps.previous') }}</button>
          <button type="button" class="btn btn-secondary btn-sm" data-testid="claim-next" :disabled="saving || start + selected.length === ids.length" @click="load(start + supplyImpactLimit)">{{ t('upstreamOps.next') }}</button>
        </div>
      </div>
      <p v-if="loading" role="status">{{ t('common.loading') }}</p>
      <div v-else-if="failure" role="alert" class="flex flex-wrap items-center gap-2 text-amber-800 dark:text-amber-300">
        {{ t(p + failure) }}
        <button class="btn btn-secondary btn-sm" type="button" @click="load(start)">{{ t(c + 'retry') }}</button>
      </div>
      <template v-else>
        <dl class="grid grid-cols-2 gap-2 rounded-xl bg-gray-50 p-3 text-center dark:bg-dark-800 sm:grid-cols-4" aria-live="polite" data-testid="claim-summary">
          <div v-for="(count, key) in totals" :key="key"><dt class="text-xs text-gray-600 dark:text-gray-300">{{ t(c + key) }}</dt><dd class="text-lg font-semibold tabular-nums" :class="{ 'text-amber-700 dark:text-amber-300': key === 'held' && count }">{{ count }}</dd></div>
        </dl>
        <fieldset v-if="platforms.length" class="grid min-w-0 gap-3 sm:grid-cols-2" :disabled="busy">
          <legend class="mb-2 text-gray-600 dark:text-gray-300">{{ t(c + 'hint') }}</legend>
          <div class="min-w-0 sm:col-span-2">
            <div class="mb-1 flex flex-wrap justify-between gap-1">
              <label v-if="!newSite" for="claim-site">{{ t(c + 'site') }}</label>
              <button type="button" class="text-primary-700 underline dark:text-primary-300" data-testid="claim-new" @click="newSite = !newSite">{{ t(c + (newSite ? 'site' : 'newSite')) }}</button>
            </div>
            <div v-if="newSite" class="grid gap-3 sm:grid-cols-2">
              <label class="min-w-0">{{ t(p + 'siteName') }}<input v-model.trim="name" class="input mt-1 w-full" data-testid="claim-name" maxlength="100" /></label>
              <label class="min-w-0">{{ t(p + 'siteCode') }}<input v-model.trim="code" class="input mt-1 w-full" data-testid="claim-code" maxlength="64" /><span class="input-hint">{{ t(p + 'siteCodeHelp') }}</span></label>
            </div>
            <template v-else>
              <Select id="claim-site" :model-value="site?.id" remote searchable :disabled="busy" :aria-label="t(c + 'site')" :options="siteOptions" :placeholder="t(c + 'chooseSite')" :loading="finding" @open="findSites('')" @search="findSites" @update:model-value="selectSite" />
              <p v-if="siteError" role="alert" class="text-amber-700 dark:text-amber-300">{{ t(p + 'failed') }}</p>
            </template>
          </div>
          <label class="min-w-0">{{ t(p + 'platform') }}
            <select v-model="platform" class="input mt-1 w-full" data-testid="claim-platform">
              <option disabled value="">{{ t(p + 'platform') }}</option>
              <option v-for="item in platforms" :key="item.value" :value="item.value">{{ item.label }}</option>
            </select>
          </label>
          <label class="min-w-0">{{ t(p + 'localGroup') }}
            <select v-model="local" class="input mt-1 w-full" data-testid="claim-local">
              <option disabled :value="0">{{ t(p + 'localGroup') }}</option>
              <option v-for="group in localGroups" :key="group.id" :value="group.id">{{ group.name }} · #{{ group.id }}</option>
            </select>
            <span v-if="platform && !localGroups.length" class="input-hint">{{ t(c + 'noGroups') }}</span>
          </label>
          <label v-if="options.length" class="min-w-0 sm:col-span-2">{{ t(c + 'group') }}
            <select class="input mt-1 w-full" data-testid="claim-options" :value="nameMismatch ? '' : external" @change="pick(($event.target as HTMLSelectElement).value)">
              <option value="">{{ t(c + 'group') }}</option>
              <option v-for="option in options" :key="option.id" :value="option.id" :disabled="option.conflict">{{ option.conflict ? t(c + 'split') : option.name }} · {{ option.id }}</option>
            </select>
          </label>
          <details v-if="platform" :open="!options.length" class="min-w-0 sm:col-span-2">
            <summary class="cursor-pointer text-sm text-primary-700 dark:text-primary-300">{{ t(c + 'manualEntry') }}</summary>
            <div class="mt-2 grid min-w-0 gap-3 sm:grid-cols-2">
              <label class="min-w-0">{{ t(p + 'externalID') }}<input v-model.trim="external" class="input mt-1 w-full" maxlength="256" data-testid="claim-external" @input="externalName = ''" /></label>
              <label class="min-w-0">{{ t(p + 'externalName') }}<input v-model.trim="externalName" class="input mt-1 w-full" maxlength="100" data-testid="claim-external-name" /></label>
            </div>
          </details>
        </fieldset>
        <div class="max-h-72 divide-y divide-gray-200 overflow-auto rounded-lg border border-gray-200 dark:divide-dark-600 dark:border-dark-600">
          <div v-for="item in rows" :key="item.id" class="flex min-w-0 flex-wrap items-start gap-2 p-3" :data-testid="`claim-row-${item.id}`">
            <label class="flex min-w-0 flex-1 items-start gap-2" style="flex-basis: 13rem">
              <input type="checkbox" class="mt-1" :disabled="busy || !item.selectable" :checked="item.checked" @change="toggle(item.id)" />
              <span class="min-w-0"><strong>{{ item.account.name || '—' }}</strong> · #{{ item.id }}
                <span class="block text-xs text-gray-500 dark:text-gray-400">{{ item.account.platform }} {{ item.quote }}</span>
              </span>
            </label>
            <span class="min-w-0 flex-1" style="flex-basis: 13rem" :class="item.ready || item.registered ? 'text-primary-700 dark:text-primary-300' : 'text-gray-600 dark:text-gray-300'">{{ item.message }}</span>
            <button v-if="item.retry" type="button" class="text-primary-700 underline dark:text-primary-300" :disabled="busy" :data-testid="`claim-retry-${item.id}`" @click="recheck(item.account)">{{ t(c + 'recheck') }}</button>
            <a v-if="item.account.platform" class="text-primary-700 underline dark:text-primary-300" :href="accountLocation(item.id)" target="_blank" rel="noopener">{{ t(p + 'openAccount') }}</a>
          </div>
        </div>
        <p v-if="checking" role="status">{{ t(c + 'checking') }}</p>
        <template v-if="ready.length && !checking">
          <p class="font-medium" data-testid="claim-destination">{{ target.site_name }} · {{ target.site_code }} / {{ externalName }} #{{ external }} → {{ destination?.name }} #{{ local }}</p>
          <p data-testid="claim-effect">{{ t(c + 'effect', { join: joining, declare: ready.length - joining }) }}</p>
          <label v-if="mixed" class="flex items-start gap-2 text-amber-700 dark:text-amber-300"><input v-model="risk" type="checkbox" class="mt-1" :disabled="saving" data-testid="claim-risk" />{{ t(p + 'wizard.mixedRisk') }}</label>
          <label class="flex items-start gap-2"><input v-model="consent" type="checkbox" class="mt-1" :disabled="saving" data-testid="claim-consent" />{{ t(c + 'confirm') }}</label>
        </template>
      </template>
    </div>
    <template #footer>
      <div class="flex w-full flex-wrap items-center justify-end gap-2 text-sm">
        <span v-if="confirmed.size" class="mr-auto" role="status">{{ t(c + 'done', { count: confirmed.size }) }} · <a class="underline" :href="`${UPSTREAM_WORKBENCH_PATH}?view=inventory`" target="_blank" rel="noopener">{{ t(c + 'inspect') }}</a></span>
        <button class="btn btn-secondary" type="button" data-testid="claim-close" :disabled="saving" @click="close">{{ t('common.close') }}</button>
        <button v-if="!reviewed && platforms.length" class="btn btn-primary" type="button" data-testid="claim-review" :disabled="busy || !valid || !candidates.length" @click="reviewAll">{{ t(c + 'check') }}</button>
        <button v-else-if="ready.length || saving" class="btn btn-primary" type="button" data-testid="claim-save" :disabled="!canSave" @click="save">{{ saving ? t(p + 'saving') : t(c + 'save', { count: ready.length }) }}</button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'
import { accountLocation, UPSTREAM_WORKBENCH_PATH } from '@/router/upstreamWorkbench'
import { CONCRETE_PLATFORM_OPTIONS } from '@/constants/platforms'
import { supplyImpactLimit } from '@/api/admin/supplyOverview'
import { listProcurementClaims, listProcurementSources, type ProcurementClaimAccount, type ProcurementRegistration, type ProcurementSiteSummary } from '@/api/admin/procurementSources'
import { useProcurementQuotes } from '@/composables/useProcurementQuotes'
import { prepareRegistration, inspectRegistration, saveRegistration, confirmedRegistration, type RegistrationAttempt } from '@/utils/procurementRegistration'
import type { AdminGroup } from '@/types'

const props = defineProps<{ ids: number[]; origin: 'all' | 'selection' | 'import'; groups: AdminGroup[] }>()
const emit = defineEmits<{ close: [confirmed: number[]] }>()
const { t } = useI18n(), p = 'upstreamOps.sources.', c = p + 'claims.'
const start = ref(0), selected = computed(() => props.ids.slice(start.value, start.value + supplyImpactLimit))
const accounts = shallowRef<ProcurementClaimAccount[]>([]), excluded = reactive(new Set<number>())
const loading = ref(false), failure = ref(''), checking = ref(false), saving = ref(false), reviewed = ref(false)
const consent = ref(false), risk = ref(false), platform = ref(''), local = ref(0), external = ref(''), externalName = ref('')
const newSite = ref(false), name = ref(''), code = ref(''), site = shallowRef<ProcurementSiteSummary>()
const finding = ref(false), siteError = ref(false), sites = shallowRef<ProcurementSiteSummary[]>([])
const { quotes, quoteReading, quoteErrors, readQuote, clearQuotes, expire } = useProcurementQuotes()
const checks = reactive(new Map<number, ProcurementRegistration>())
const problems = reactive(new Map<number, string>())
// Retain receipts across changes of batch, supplier or group. An uncertain write
// is never a fresh candidate until a read of its original target has completed.
const attempts = reactive(new Map<number, RegistrationAttempt>())
const confirmed = reactive(new Set<number>())
const busy = computed(() => loading.value || checking.value || saving.value)
const siteOptions = computed(() => {
  const options = sites.value.map(s => ({ value: s.id, label: `${s.name} · ${s.code}` }))
  if (site.value && !options.some(o => o.value === site.value?.id)) options.unshift({ value: site.value.id, label: `${site.value.name} · ${site.value.code}` })
  return options
})
const target = computed(() => newSite.value ? { site_name: name.value, site_code: code.value } : { site_name: site.value?.name ?? '', site_code: site.value?.code ?? '' })
const platforms = computed(() => CONCRETE_PLATFORM_OPTIONS.filter(option => accounts.value.some(a => !a.mapping_id && a.platform === option.value && !confirmed.has(a.account_id))))
const localGroups = computed(() => props.groups.filter(g => g.platform === platform.value))
const destination = computed(() => localGroups.value.find(g => g.id === local.value))
// A supplier's group codes are not globally unique. Avoid silently using
// the first account's label for another account with a conflicting quote.
const catalogGroups = computed(() => {
  const choices = new Map<string, { id: string; name: string; conflict: boolean }>()
  for (const a of accounts.value) {
    const cat = quotes[a.account_id]?.catalog
    if (a.mapping_id || excluded.has(a.account_id) || cat?.status !== 'ok') continue
    for (const { id, name } of cat.groups) {
      const current = choices.get(id)
      if (!current) choices.set(id, { id, name, conflict: false })
      else if (current.name !== name) current.conflict = true
    }
  }
  return choices
})
const options = computed(() => Array.from(catalogGroups.value.values()))
const chosen = computed(() => catalogGroups.value.get(external.value))
const nameMismatch = computed(() => !!(chosen.value?.name && externalName.value && externalName.value !== chosen.value.name))
const valid = computed(() => !!(destination.value && target.value.site_name && /^[a-z0-9][a-z0-9_-]{0,63}$/.test(target.value.site_code) &&
  external.value && !chosen.value?.conflict && !nameMismatch.value))
function pick(id: string) {
  const group = catalogGroups.value.get(id)
  if (group?.conflict) return
  external.value = id
  externalName.value = group?.name ?? ''
}
function selectSite(id: number) { site.value = sites.value.find(s => s.id === id) ?? (site.value?.id === id ? site.value : undefined) }
let lookup: AbortController | undefined
async function findSites(search: string) {
  lookup?.abort()
  const signal = (lookup = new AbortController()).signal
  finding.value = true; siteError.value = false
  try {
    const result = await listProcurementSources({ view: 'sites', search, platform: '', page: 1, page_size: 20 }, signal)
    if (!result.inventory) throw new Error('Missing inventory')
    if (!signal.aborted) sites.value = result.inventory.sites
  } catch {
    if (!signal.aborted) { siteError.value = true; sites.value = [] }
  } finally { if (!signal.aborted) finding.value = false }
}

function describe(account: ProcurementClaimAccount) {
  const id = account.account_id, check = checks.get(id), issue = problems.get(id), catalog = quotes[id]?.catalog
  const groups = catalog?.status === 'ok' ? catalog.groups : []
  const option = groups.find(g => g.id === external.value)
  const shown = option ?? (!external.value && groups.length === 1 ? groups[0] : undefined)
  const conflict = shown && catalogGroups.value.get(shown.id)?.conflict
  const registered = !attempts.has(id) && (!!account.mapping_id || confirmed.has(id))
  const selectable = !registered && !!account.platform && (!platform.value || account.platform === platform.value)
  const checked = selectable && !excluded.has(id)
  const mismatch = catalog?.status === 'ok' && external.value && !option
  const expired = catalog && !['ok', 'not_observed'].includes(catalog.status)
  const blocked = !!(expired || quoteErrors[id] || mismatch || conflict || nameMismatch.value || quoteReading[id] || account.catalog_supported && !catalog)
  const ready = !!(checked && !blocked && !issue && !attempts.has(id) && check?.version_key)
  let message = t(c + 'pending'), quote = ''
  if (confirmed.has(id)) message = t(c + 'saved')
  else if (attempts.has(id)) message = t(p + (issue || 'claims.review'))
  else if (account.mapping_id) message = t(c + 'registeredAt', { site: `${account.site_name} (${account.site_code})`, group: account.external_group_id })
  else if (!account.platform) message = t(c + 'missing')
  else if (!selectable) message = t(c + 'other')
  else if (!checked) message = t(c + 'skipped')
  else if (quoteReading[id]) message = t('common.loading')
  else if (quoteErrors[id]) message = t(p + 'catalog.failed')
  else if (expired) message = t(p + 'catalog.states.' + catalog.status)
  else if (conflict) {
    message = t(c + 'split')
    quote = `${shown.name} · #${shown.id}`
  } else if (option && nameMismatch.value) message = t(c + 'reselect')
  else if (mismatch) message = t(c + 'unmatched')
  else if (issue) message = t(p + issue)
  else if (check) message = t((ready ? c : p + 'registration.') + check.action)
  if (checked && !blocked && platform.value) {
    if (option) quote = option.personal_rate === null ? t(c + 'unpriced') : `${option.personal_rate}×`
    else if (!account.catalog_supported || catalog?.status === 'not_observed') quote = t(c + 'manual')
  }
  const retry = !registered && (attempts.has(id) || checked && (!!issue || !!expired || !!quoteErrors[id]))
  return { id, account, checked, selectable, registered, ready, check, retry, quote, message, blocked }
}
const rows = computed(() => accounts.value.map(describe))
const ready = computed(() => rows.value.filter(r => r.ready))
const candidates = computed(() => rows.value.filter(r => r.checked && !r.blocked && !attempts.has(r.id)))
const joining = computed(() => ready.value.filter(r => r.check?.action === 'join').length)
const mixed = computed(() => ready.value.some(r => r.check?.mixed))
const totals = computed(() => {
  const registered = rows.value.filter(r => r.registered).length
  const count = rows.value.filter(r => r.registered || r.checked || !r.account.platform).length
  return { selected: count, ready: ready.value.length, held: count - registered - ready.value.length, registered }
})
const canSave = computed(() => !busy.value && reviewed.value && valid.value && ready.value.length > 0 && consent.value && (!mixed.value || risk.value))
function invalidate() {
  consent.value = false; risk.value = false; reviewed.value = false; checks.clear()
  for (const id of problems.keys()) if (!attempts.has(id)) problems.delete(id)
}
function toggle(id: number) {
  if (excluded.has(id)) excluded.delete(id)
  else excluded.add(id)
  invalidate()
}
watch([target, external, externalName, local, destination], invalidate, { flush: 'sync' })
watch(() => ready.value.map(r => r.id).join(','), () => { consent.value = false; risk.value = false }, { flush: 'sync' })
let request = new AbortController()
function reset() {
  request.abort(); request = new AbortController()
  checking.value = false; clearQuotes(); invalidate()
  return request.signal
}
function stop() { request.abort(); lookup?.abort(); clearQuotes() }
function close() {
  if (saving.value) return
  stop()
  emit('close', [...confirmed])
}
onBeforeUnmount(stop)
onMounted(() => load(0))
async function load(offset: number) {
  const signal = reset()
  start.value = offset; loading.value = true; failure.value = ''; accounts.value = []
  platform.value = ''
  try {
    const data = await listProcurementClaims(selected.value, signal)
    if (signal.aborted) return
    accounts.value = data
    if (platforms.value.length === 1) platform.value = platforms.value[0]!.value
  } catch (e) {
    if (!signal.aborted) failure.value = denied(e) ? 'forbidden' : 'failed'
  } finally { if (!signal.aborted) loading.value = false }
}
function denied(e: unknown) { return (e as { status?: number })?.status === 403 }
// Limit reads to four at a time. Writes are deliberately serial and always
// use the reviewed IDs, never the current page of the underlying account list.
async function each(list: ProcurementClaimAccount[], signal: AbortSignal, run: (a: ProcurementClaimAccount) => Promise<void>) {
  checking.value = true
  try {
    for (let i = 0; i < list.length && !signal.aborted; i += 4) await Promise.all(list.slice(i, i + 4).map(run))
  } finally { if (!signal.aborted) checking.value = false }
}
watch(platform, async value => {
  if (!value) { local.value = 0; pick(''); return }
  const signal = reset()
  local.value = 0; pick('')
  const pending = accounts.value.filter(a => a.platform === value && !a.mapping_id && !confirmed.has(a.account_id))
  const list = pending.filter(a => a.catalog_supported)
  await each(list, signal, a => readQuote(a.account_id, value))
  if (signal.aborted || list.length !== pending.length || options.value.length !== 1) return
  if (list.every(a => quotes[a.account_id]?.catalog.scope === 'call_key' && quotes[a.account_id]?.catalog.status === 'ok' && quotes[a.account_id]?.catalog.groups.length === 1)) pick(options.value[0]!.id)
})
function record(account: ProcurementClaimAccount, read: { site_code: string; site_name: string; external_group_id: string; id: number }) {
  accounts.value = accounts.value.map(a => a.account_id !== account.account_id ? a : {
    ...account, site_code: read.site_code, site_name: read.site_name, external_group_id: read.external_group_id, mapping_id: read.id
  })
}
function applyCheck(account: ProcurementClaimAccount, current: ProcurementRegistration) {
  if (current.account_name !== account.name || current.local_group_name !== destination.value?.name) {
    problems.set(account.account_id, 'claims.changed')
  } else checks.set(account.account_id, current)
}
async function review(account: ProcurementClaimAccount, signal: AbortSignal) {
  const id = account.account_id
  checks.delete(id); problems.delete(id)
  try {
    const { current, existing } = await inspectRegistration({ account_id: id, local_group_id: local.value, platform: platform.value }, signal)
    if (signal.aborted) return
    if (existing) record(account, existing)
    else applyCheck(account, current)
  } catch (e) {
    if (!signal.aborted) problems.set(id, denied(e) ? 'forbidden' : 'registration.failed')
  }
}
async function reviewAll() {
  if (busy.value || !valid.value) return
  expire(); invalidate()
  const signal = request.signal
  await each(candidates.value.map(r => r.account), signal, a => review(a, signal))
  if (!signal.aborted) reviewed.value = true
}
async function recheck(account: ProcurementClaimAccount) {
  if (busy.value) return
  const id = account.account_id, last = attempts.get(id), signal = request.signal
  consent.value = false; risk.value = false; checking.value = true
  try {
    let checked: ProcurementRegistration | undefined
    if (last) {
      const { current, existing } = await inspectRegistration(last.command, signal)
      if (signal.aborted) return
      if (existing) {
        if (confirmedRegistration(existing, last)) confirmed.add(id)
        record(account, existing)
      } else if (current.platform === platform.value && current.local_group_id === local.value) checked = current
      attempts.delete(id); problems.delete(id)
      if (existing) return
    }
    if (account.platform !== platform.value || excluded.has(id)) return
    checks.delete(id)
    if (account.catalog_supported) await readQuote(id, platform.value)
    if (signal.aborted || describe(account).blocked || !valid.value) return
    if (checked) applyCheck(account, checked)
    else await review(account, signal)
  } catch (e) {
    if (!signal.aborted) problems.set(id, denied(e) ? 'forbidden' : 'saveUnconfirmed')
  } finally { if (!signal.aborted) checking.value = false }
}
async function save() {
  expire()
  if (!canSave.value) return
  const signal = request.signal
  const batch = ready.value.map(item => ({ account: item.account, attempt: prepareRegistration({ ...target.value,
    account_id: item.id, platform: platform.value, local_group_id: local.value, external_group_id: external.value, external_group_name: externalName.value
  }, item.check!) }))
  saving.value = true; consent.value = false; risk.value = false
  try {
    for (const { account, attempt } of batch) {
      if (signal.aborted) return
      expire()
      if (!describe(account).ready) continue
      const id = account.account_id
      attempts.set(id, attempt)
      checks.delete(id)
      try {
        const read = await saveRegistration(attempt, () => !signal.aborted)
        if (!read || signal.aborted) return
        confirmed.add(id); record(account, read); attempts.delete(id)
      } catch (e) {
        if (signal.aborted) return
        problems.set(id, denied(e) ? 'forbidden' : (e as { status?: number })?.status === 409 ? 'conflict' : 'saveUnconfirmed')
        if (denied(e)) { invalidate(); return }
      }
    }
  } finally { if (!signal.aborted) saving.value = false }
}
</script>
