<template>
  <button type="button" class="btn btn-secondary" data-testid="open-upstream-pools" @click="open">
    {{ t('upstreamPools.title') }}
  </button>
  <BaseDialog :show="opened" :title="t('upstreamPools.title')" width="wide" @close="close">
    <div class="space-y-4 break-words text-sm" data-testid="upstream-pools" :aria-busy="!!busy">
      <div class="flex flex-wrap items-center gap-2">
        <input v-if="!draft" v-model.trim="search" type="search" class="input min-w-0 flex-1"
          :aria-label="t('common.search')" :placeholder="t('upstreamPools.search')" />
        <button type="button" class="btn btn-secondary" :disabled="!!busy || denied" @click="refresh">
          {{ t(busy === 'loading' ? 'common.loading' : 'common.refresh') }}
        </button>
      </div>
      <p v-if="error" role="alert" class="text-red-700 dark:text-red-300">{{ t(`upstreamPools.${error}`) }}</p>
      <p v-if="failed && !denied" role="alert">{{ t('upstreamPools.readFailed') }}</p>
      <p v-if="notice" role="status">{{ notice }}</p>
      <p v-if="data?.items.length && !data.can_edit_settings">{{ t('upstreamPools.readOnly') }}</p>
      <form v-if="draft" class="space-y-3" @submit.prevent="save">
        <strong>{{ draft.base.name }} #{{ draft.base.id }}</strong>
        <p>{{ t('upstreamPools.shared') }}</p>
        <p v-if="failed" role="status">{{ t('upstreamPools.verify') }}</p>
        <p v-else-if="!current" role="alert">{{ t('upstreamPools.missing') }}</p>
        <div v-else class="space-y-2 rounded-lg bg-gray-100 p-3 dark:bg-dark-700">
          <p>{{ t('upstreamPools.current') }}: {{ current.name }} · {{ usage(current) }}</p>
          <template v-if="changedVersion">
            <p role="alert">{{ t('upstreamPools.changed') }}</p>
            <button type="button" class="btn btn-secondary" :disabled="!!busy || !editable(current)" @click="rebase">{{ t('upstreamPools.compare') }}</button>
          </template>
        </div>
        <fieldset class="grid gap-3 sm:grid-cols-2" :disabled="!!busy">
          <label>{{ t('common.name') }}<input ref="nameInput" v-model="draft.name" class="input mt-1" required /></label>
          <label>{{ t('upstreamPools.limit') }}<input v-model.number="draft.limit" type="number" class="input mt-1" min="1" max="1000000" step="1" required /></label>
        </fieldset>
        <p v-if="invalid" role="alert">{{ t('upstreamPools.invalid') }}</p>
        <div class="flex gap-2">
          <button class="btn btn-primary" type="submit" :disabled="!canSave">{{ t(busy === 'saving' ? 'common.saving' : 'common.save') }}</button>
          <button class="btn btn-secondary" type="button" :disabled="!!busy" @click="cancel">{{ t('common.cancel') }}</button>
        </div>
      </form>
      <template v-else-if="data && !failed">
        <p v-if="!matches.length" role="status">{{ t(data.items.length ? 'upstreamPools.noMatch' : 'upstreamPools.empty') }}</p>
        <article v-for="{pool, lines} in matches" :key="pool.id" class="rounded-lg border p-3 dark:border-dark-700">
          <header class="flex flex-wrap items-center gap-3">
            <div class="min-w-0 flex-1">
              <strong>{{ pool.name }} #{{ pool.id }}</strong>
              <p class="text-xs text-gray-600 dark:text-gray-300">{{ pool.kind }} {{ pool.base_url }}</p>
            </div>
            <span>{{ t('upstreamPools.sharedUsage') }}: {{ usage(pool) }}</span>
            <button v-if="editable(pool)" type="button" class="btn btn-secondary" :disabled="!!busy"
              :aria-label="`${t('common.edit')} ${pool.name}`" @click="edit(pool)">{{ t('common.edit') }}</button>
          </header>
          <p v-if="!validPool(pool)" role="alert">{{ t('upstreamPools.incomplete') }}</p>
          <details v-if="lines.length" class="mt-2" :open="!!search || scopedLines">
            <summary class="cursor-pointer font-medium">{{ t('upstreamPools.lines') }} ({{ lines.length }} / {{ pool.lines?.length }})</summary>
            <div class="mt-2 grid gap-3 md:grid-cols-2">
              <section v-for="(line,index) in lines" :key="`${line.account_id}:${index}`" class="min-w-0 space-y-1 rounded-lg bg-gray-50 p-3 dark:bg-dark-700">
                <strong>{{ line.name || t('common.unknown') }} #{{ line.account_id }}</strong> {{ line.platform }}
                <p v-if="binding(line)?.deleted">{{ t('upstreamPools.deleted') }}</p>
                <p v-else-if="!line.platform">{{ t('upstreamPools.unavailable') }}</p>
                <p v-else>{{ t('upstreamPools.lineUsage') }}: {{ usage(line) }}</p>
                <p>{{ t('upstreamPools.channel') }}: {{ channel(line) }}</p>
                <p>{{ t('upstreamPools.remoteGroup') }}: {{ line.remote_group || '—' }} <span v-if="line.remote_id">#{{ line.remote_id }}</span></p>
                <p>{{ t('upstreamPools.localGroups') }}: {{ groupNames(line) }}</p>
                <p v-if="line.observed_rate != null">{{ t('upstreamPools.observedRate') }}: ×{{ line.observed_rate }} · {{ line.rate_at ? formatDateTime(line.rate_at) : t('common.unknown') }}</p>
                <details v-if="line.observed_models?.length">
                  <summary class="cursor-pointer">{{ t('upstreamPools.advertisedModels') }} ({{ line.observed_models.length }})</summary>
                  {{ line.observed_models.join(', ') }}
                </details>
              </section>
            </div>
          </details>
          <p v-else-if="pool.lines?.length === 0" class="mt-2">{{ t('upstreamPools.noLines') }}</p>
        </article>
      </template>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, inject, nextTick, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { routeLocationKey, routerKey } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { listUpstreamPools, updatePoolSettings, type PoolLine, type PoolList, type UpstreamPool } from '@/api/admin/upstreamPools'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ directAccount?: boolean; groups?: { id: number; name: string }[] | null }>()
const emit = defineEmits<{ open: [value: boolean]; changed: [] }>()
const { t } = useI18n()
const auth = useAuthStore()
const route = inject(routeLocationKey, undefined), router = inject(routerKey, undefined)
const opened = ref(false), search = ref(''), busy = ref('')
const failed = ref(false), denied = ref(false), error = ref(''), notice = ref('')
const data = shallowRef<PoolList>()
const draft = ref<{ base: UpstreamPool; name: string; limit: number | ''; uncertain?: { name: string; limit: number } }>()
const nameInput = ref<HTMLInputElement>()
let session: AbortController | undefined

function filterID(key: string) {
  const value = route?.query[key]
  if (value === undefined || value === '0') return ''
  return typeof value === 'string' && /^[1-9]\d*$/.test(value) ? value : 'invalid'
}
const poolID = computed(() => filterID('pool_id'))
const accountID = computed(() => filterID('account_id'))
const channelID = computed(() => filterID('channel_id'))
const scopedLines = computed(() => !!(accountID.value || channelID.value))
const groupMap = computed(() => new Map(props.groups?.map(group => [String(group.id), group.name])))
function groupNames(line: PoolLine) {
  return line.group_ids?.map(id => groupMap.value.get(String(id)) || `#${id}`).join(' / ') || '—'
}
function usage(item: PoolLine | UpstreamPool) {
  return `${item.in_use ?? t('common.unknown')} / ${item.concurrency > 0 ? item.concurrency : '—'}`
}
function binding(line: PoolLine) { return data.value?.bindings[line.account_id] }
function channel(line: PoolLine) {
  const b = binding(line)
  return b?.channel?.name || (b?.channel_id === 0 ? t('upstreamPools.unbound') : t('common.unknown'))
}
const scoped = computed(() => (data.value?.items ?? []).flatMap(pool => {
  if (poolID.value && String(pool.id) !== poolID.value) return []
  const lines = (pool.lines ?? []).filter(line =>
    (!accountID.value || String(line.account_id) === accountID.value) &&
    (!channelID.value || String(binding(line)?.channel_id) === channelID.value))
  return scopedLines.value && !lines.length ? [] : [{ pool, lines }]
}))
const matches = computed(() => {
  const q = search.value.toLowerCase()
  if (!q) return scoped.value
  const includes = (...fields: unknown[]) => fields.some(field => String(field ?? '').toLowerCase().includes(q))
  return scoped.value.flatMap(({ pool, lines }) => {
    if (includes(pool.name, `#${pool.id}`, pool.kind, pool.base_url)) return [{ pool, lines }]
    const found = lines.filter(l => includes(l.name, `#${l.account_id}`, l.platform, l.remote_group, l.remote_id, channel(l), groupNames(l), l.observed_models))
    return found.length ? [{ pool, lines: found }] : []
  })
})
function validPool(pool: UpstreamPool) {
  return Array.isArray(pool.lines) && pool.lines.length <= 100 && Number.isSafeInteger(pool.revision) && pool.revision > 0 &&
    /^[1-9]\d*$/.test(String(pool.id)) && Number.isInteger(pool.concurrency) && pool.concurrency > 0 && pool.concurrency <= 1_000_000
}
function editable(pool: UpstreamPool) { return data.value?.can_edit_settings === true && validPool(pool) }
const current = computed(() => scoped.value.find(({ pool }) => pool.id === draft.value?.base.id)?.pool)
const changedVersion = computed(() => !!current.value && current.value.revision !== draft.value?.base.revision)
const invalid = computed(() => {
  const d = draft.value
  return !d || !d.name.trim() || d.name.includes('\0') || new TextEncoder().encode(d.name.trim()).length > 200 ||
    !d.limit || !Number.isInteger(d.limit) || d.limit < 1 || d.limit > 1_000_000
})
const dirty = computed(() => !!draft.value && (draft.value.name.trim() !== draft.value.base.name || draft.value.limit !== draft.value.base.concurrency))
const canSave = computed(() => !busy.value && !failed.value && current.value && editable(current.value) && dirty.value && !invalid.value && !changedVersion.value)

function reset() {
  session?.abort()
  session = undefined
  if (opened.value) emit('open', false)
  opened.value = failed.value = denied.value = false
  data.value = draft.value = undefined
  search.value = busy.value = error.value = notice.value = ''
}
function mayLeave() {
  return busy.value !== 'saving' && (!dirty.value || window.confirm(t('upstreamPools.discard')))
}
// The same panel can be mounted under accounts or the workbench. Guard both
// route changes and in-place scope changes, not a forced sign-out or role loss.
const removeGuard = router?.beforeEach((to, from) => {
  if (!opened.value || !auth.isAdmin || !auth.user || to.path === '/login') return true
  const leaving = to.path !== from.path || ['view', 'pool_id', 'account_id', 'channel_id', 'group_id'].some(key => to.query[key] !== from.query[key])
  return !leaving || mayLeave()
})
function preventUnload(event: BeforeUnloadEvent) {
  event.preventDefault()
  event.returnValue = true
}
watch(dirty, value => {
  if (value) window.addEventListener('beforeunload', preventUnload)
  else window.removeEventListener('beforeunload', preventUnload)
})
function close() {
  if (!mayLeave()) return
  reset()
  if (poolID.value && route) void router?.replace({ query: { ...route.query, pool_id: undefined }, hash: route.hash })
}
function open() {
  if (!auth.isAdmin || opened.value) return
  session = new AbortController()
  opened.value = true
  emit('open', true)
  void refresh()
}
watch([poolID, accountID, channelID], () => {
  reset()
  if (poolID.value) open()
}, { immediate: true })
watch([() => auth.user?.id, () => auth.isAdmin], reset, { flush: 'sync' })
// Standalone official account links open the shared pool directly. A return
// from an existing workbench journey must keep its own focus and position.
if (props.directAccount && accountID.value) open()
onBeforeUnmount(() => {
  removeGuard?.()
  window.removeEventListener('beforeunload', preventUnload)
  reset()
})

function rejectAccess(e: unknown) {
  if (![401, 403].includes((e as { status?: number })?.status ?? 0)) return false
  denied.value = true
  draft.value = data.value = undefined
  search.value = notice.value = ''
  error.value = 'denied'
  return true
}
async function refresh() {
  if (!session || busy.value || denied.value) return
  const { signal } = session
  busy.value = 'loading'
  try {
    const result = await listUpstreamPools(signal)
    if (signal.aborted) return
    if (!Array.isArray(result?.items) || !result.bindings) throw new Error('Missing pool list')
    data.value = result
    failed.value = false
    const pending = draft.value?.uncertain
    if (pending && current.value?.name === pending.name && current.value.concurrency === pending.limit &&
        draft.value?.name.trim() === pending.name && draft.value.limit === pending.limit) {
      draft.value = undefined
      error.value = ''
      notice.value = t('upstreamPools.matched')
      emit('changed')
    }
  } catch (e) {
    if (!signal.aborted && !rejectAccess(e)) failed.value = true
  } finally {
    if (!signal.aborted) busy.value = ''
  }
}
function edit(pool: UpstreamPool) {
  draft.value = { base: pool, name: pool.name, limit: pool.concurrency }
  error.value = notice.value = ''
  void nextTick(() => nameInput.value?.focus())
}
function cancel() {
  draft.value = undefined
  error.value = ''
}
function rebase() {
  const d = draft.value, latest = current.value
  if (!d || !latest) return
  // Carry only the edits, never silently restore a field changed by another admin.
  if (d.name.trim() === d.base.name) d.name = latest.name
  if (d.limit === d.base.concurrency) d.limit = latest.concurrency
  d.base = latest
  d.uncertain = undefined
  error.value = ''
}
async function save() {
  const d = draft.value
  if (!session || !canSave.value || !d || !d.limit) return
  const { signal } = session
  busy.value = 'saving'
  error.value = ''
  d.uncertain = undefined
  let readBack = true
  try {
    const saved = await updatePoolSettings(d.base.id, { name: d.name.trim(), concurrency: d.limit, revision: d.base.revision }, signal)
    if (signal.aborted) return
    if (saved?.name !== d.name.trim() || saved.concurrency !== d.limit || !Number.isSafeInteger(saved.revision)) throw new Error('Unconfirmed settings')
    draft.value = undefined
    search.value = ''
    notice.value = t('upstreamPools.saved', { name: saved.name, limit: saved.concurrency })
    emit('changed')
  } catch (e) {
    if (signal.aborted || rejectAccess(e)) return
    const { reason, status } = e as { reason?: string; status?: number }
    if (reason === 'UPSTREAM_POOL_NAME_EXISTS' || status === 400) {
      error.value = status === 400 ? 'invalid' : 'duplicate'
      readBack = false
      void nextTick(() => nameInput.value?.focus())
    } else if (reason === 'UPSTREAM_POOL_BUSY') error.value = 'busy'
    else if (reason === 'UPSTREAM_POOL_UNAVAILABLE') error.value = 'readOnly'
    else if (status === 409 || status === 404) error.value = 'conflict'
    else {
      d.uncertain = { name: d.name.trim(), limit: d.limit }
      error.value = 'uncertain'
    }
  } finally {
    if (!signal.aborted) busy.value = ''
  }
  if (readBack) await refresh()
}
</script>
