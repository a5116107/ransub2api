<template>
  <AppLayout>
    <div class="space-y-5" :aria-busy="busy">
      <header class="flex flex-wrap items-center justify-between gap-3">
        <h1 class="text-xl font-semibold">{{ label('adminTitle') }}</h1>
        <button class="btn btn-secondary" data-testid="refresh" :disabled="busy" @click="refresh">{{ t('common.refresh') }}</button>
      </header>
      <p v-if="error" class="card break-words p-4" role="alert">{{ error }}</p>
      <p v-if="receipt" class="card break-all p-4" role="status">{{ receipt }}</p>
      <form v-if="draft" class="card flex flex-wrap items-center gap-4 p-5" @submit.prevent="saveSettings">
        <label><input v-model="draft.teams_enabled" data-testid="teams" type="checkbox" :disabled="busy" /> {{ label('teams') }}</label>
        <label><input v-model="draft.subsites_enabled" data-testid="subsites" type="checkbox" :disabled="busy" /> {{ label('subsites') }}</label>
        <details v-if="draft.subsite_platform_prefix_min_length !== undefined" class="w-full rounded-lg border p-3 dark:border-dark-700">
          <summary class="cursor-pointer font-medium">{{ label('platformDomains') }}</summary>
          <p class="mt-2 text-sm">{{ label('platformSettingsHint') }}</p>
          <p v-if="baseline?.subsite_platform_domain_suffixes === null" class="mt-2 text-sm" role="status">{{ label('platformSettingsInvalid') }}</p>
          <div class="mt-3 grid gap-3 sm:grid-cols-2">
            <label class="min-w-0">{{ label('platformSuffixes') }}
              <textarea v-model="suffixesText" rows="3" class="input mt-1 w-full" data-testid="platform-suffixes" :disabled="busy" />
            </label>
            <label class="min-w-0">{{ label('platformReserved') }}
              <textarea v-model="reservedText" rows="3" class="input mt-1 w-full" data-testid="platform-reserved" :disabled="busy" />
            </label>
            <label class="min-w-0">{{ label('platformMinimum') }}
              <input v-model.number="draft.subsite_platform_prefix_min_length" type="number" min="1" max="63" step="1" required
                class="input mt-1 block w-full sm:w-24" data-testid="platform-min" :disabled="busy" />
            </label>
          </div>
        </details>
        <button class="btn btn-primary" data-testid="save-settings" :disabled="busy || !settingsChanged">{{ t('common.save') }}</button>
      </form>
      <section v-if="sites" class="card space-y-3 p-5">
        <h2 class="font-semibold">{{ label('sites') }}</h2>
        <p v-if="!sites.length">{{ t('common.noData') }}</p>
        <div class="max-h-72 space-y-2 overflow-y-auto">
          <button v-for="s in sites" :key="s.id" class="block w-full break-all rounded-lg border p-3 text-left text-sm"
            :class="selected?.id === s.id ? 'border-primary-500' : 'border-gray-200 dark:border-dark-700'"
            :data-testid="`site-${s.id}`" :disabled="busy" :aria-pressed="selected?.id === s.id" @click="select(s)">
            #{{ s.id }} · {{ s.site_name }} · {{ label('owner') }} #{{ s.owner_user_id }} · {{ label(`status.${s.status}`) }}
          </button>
        </div>
      </section>
      <template v-if="selected">
        <section class="card flex flex-wrap items-center gap-3 p-5">
          <h2 class="break-all font-semibold">#{{ selected.id }} · {{ selected.site_name }}</h2>
          <template v-if="selected.status !== 'closed'">
            <button v-for="status in statuses.filter(s => s !== selected?.status)" :key="status" class="btn btn-secondary"
              :data-testid="status" :disabled="busy" @click="setStatus(status)">{{ label(`action.${status}`) }}</button>
          </template>
          <span v-else>{{ label('status.closed') }}</span>
        </section>
        <section class="card space-y-4 p-5">
          <h2 class="font-semibold">{{ label('grants') }}</h2>
          <p v-if="!assigned.length">{{ t('common.noData') }}</p>
          <div v-for="g in assigned" :key="g.group_id" class="flex flex-wrap items-center gap-2 break-all text-sm">
            #{{ g.group_id }} · {{ g.group_name }} · {{ g.display_name }} · {{ g.purchase_multiplier }}× / {{ g.sell_multiplier }}× · {{ t(g.enabled ? 'common.enabled' : 'common.disabled') }}
          </div>
          <form v-if="selected.status !== 'closed'" class="flex flex-wrap items-end gap-3" @submit.prevent="saveGroup">
            <label class="min-w-0">{{ agent('chooseGroup') }}
              <select class="input mt-2 block max-w-full" data-testid="group" :disabled="busy" :value="rate?.group_id ?? 0" @change="chooseGroup">
                <option :value="0">{{ agent('chooseGroup') }}</option>
                <option v-for="g in standard" :key="g.id" :value="g.id">#{{ g.id }} · {{ g.name }}</option>
              </select>
            </label>
            <template v-if="rate">
              <label class="min-w-0">{{ label('display') }}<input v-model.trim="rate.display_name" class="input mt-2 block" maxlength="100" :disabled="busy" /></label>
              <label>{{ t('affiliate.sales.purchase') }}<input v-model="rate.purchase_multiplier" class="input mt-2 block w-36" type="number" required data-testid="purchase" min="0" max="100" step="0.000001" :disabled="busy" /></label>
              <label>{{ t('affiliate.sales.sell') }}<input v-model="rate.sell_multiplier" class="input mt-2 block w-36" type="number" required data-testid="sell" :min="rate.purchase_multiplier" max="100" step="0.000001" :disabled="busy" /></label>
              <label><input v-model="rate.enabled" type="checkbox" data-testid="enabled" :disabled="busy" /> {{ label('enabled') }}</label>
              <button class="btn btn-primary" data-testid="save-rate" :disabled="!canSave">{{ t('common.save') }}</button>
            </template>
          </form>
        </section>
        <section class="card space-y-3 p-5">
          <p class="text-sm">{{ agent('period') }}</p>
          <div class="flex flex-wrap items-end gap-3">
            <label class="min-w-0 text-sm">{{ agent('start') }}<input v-model="start" type="datetime-local" class="input block min-w-0" :disabled="busy" /></label>
            <label class="min-w-0 text-sm">{{ agent('end') }}<input v-model="end" type="datetime-local" class="input block min-w-0" :disabled="busy" /></label>
            <button class="btn btn-primary" data-testid="settle" :disabled="busy || !period" @click="confirmSettlement(selected)">{{ agent('settle') }}</button>
          </div>
        </section>
      </template>
    </div>
    <ConfirmDialog :show="!!confirmation" :title="t('common.confirm')" :message="confirmation?.message ?? ''" danger @confirm="confirm" @cancel="confirmation = null" />
    <TotpStepUpDialog :controller="stepUp" />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useStepUp, isStepUpBlocked, isStepUpCancelled, stepUpBlockReason } from '@/composables/useStepUp'
import { useAppStore } from '@/stores/app'
import { collaborationAPI as api, type CollaborationSettings } from '@/api/admin/collaboration'
import groupsAPI from '@/api/admin/groups'
import type { AdminGroup } from '@/types'
import type { Subsite, SubsiteGroup } from '@/api/subsites'
import { validAgentRate } from '@/api/ledger'
import { extractApiErrorMessage } from '@/utils/apiError'
import { useCommissionSettlement } from './affiliates/useCommissionSettlement'

const { t } = useI18n()
const label = (key: string) => t(`companySites.${key}`)
const agent = (key: string) => t(`admin.affiliates.agents.${key}`)
const app = useAppStore()
const stepUp = useStepUp()
const { start, end, period, resetPeriod, settlement } = useCommissionSettlement()
const baseline = ref<CollaborationSettings | null>(null)
const draft = ref<CollaborationSettings | null>(null)
const sites = ref<Subsite[] | null>(null)
const selected = ref<Subsite | null>(null)
const standard = ref<AdminGroup[]>([])
const assigned = ref<SubsiteGroup[]>([])
const rate = ref<SubsiteGroup | null>(null)
const statuses = ['active', 'suspended', 'closed'] as const
const error = ref('')
const receipt = ref('')
const loading = ref(false)
type Action = () => Promise<string | void>
const confirmation = ref<{ message: string; run: Action } | null>(null)
const busy = computed(() => loading.value || !!confirmation.value)
const canSave = computed(() => !busy.value && !!rate.value && selected.value?.status !== 'closed'
  && validAgentRate(rate.value.purchase_multiplier, 0, 100) && validAgentRate(rate.value.sell_multiplier, rate.value.purchase_multiplier, 100))

function ensure(ok: boolean) {
  if (!ok) throw new Error(label('unconfirmed'))
}
function matchesSwitches(a: CollaborationSettings, b?: Partial<CollaborationSettings> | null) {
  return a.teams_enabled === b?.teams_enabled && a.subsites_enabled === b?.subsites_enabled
}
function matches(a: CollaborationSettings, b?: CollaborationSettings | null) {
  return matchesSwitches(a, b) && a.subsite_platform_prefix_min_length === b?.subsite_platform_prefix_min_length &&
    JSON.stringify(a.subsite_platform_domain_suffixes) === JSON.stringify(b?.subsite_platform_domain_suffixes) &&
    JSON.stringify(a.subsite_platform_reserved_prefixes) === JSON.stringify(b?.subsite_platform_reserved_prefixes)
}
const suffixesText = ref('')
const reservedText = ref('')
const lines = (text: string) => text.split(/\r?\n/).map(s => s.trim()).filter(Boolean)
const suffixesChanged = computed(() => baseline.value?.subsite_platform_domain_suffixes === null ||
  suffixesText.value !== (baseline.value?.subsite_platform_domain_suffixes?.join('\n') ?? ''))
const settingsChanged = computed(() => !!draft.value && (!matches(draft.value, baseline.value) ||
  suffixesChanged.value ||
  reservedText.value !== (baseline.value?.subsite_platform_reserved_prefixes?.join('\n') ?? '')))
function useSettings(settings: CollaborationSettings) {
  baseline.value = settings
  draft.value = { ...settings }
  suffixesText.value = settings.subsite_platform_domain_suffixes?.join('\n') ?? ''
  reservedText.value = settings.subsite_platform_reserved_prefixes?.join('\n') ?? ''
}
function clearSelection() {
  selected.value = null
  assigned.value = []
  rate.value = null
}
async function run(action: Action, write = false) {
  if (busy.value) return
  loading.value = true
  receipt.value = ''
  error.value = ''
  try {
    const result = await action()
    if (write) receipt.value = result || label('saved')
  } catch (e) {
    if (isStepUpCancelled(e)) return
    if (isStepUpBlocked(e)) {
      error.value = t(stepUpBlockReason(e) === 'STEP_UP_ADMIN_API_KEY_FORBIDDEN' ? 'stepUp.adminApiKeyForbidden' : 'stepUp.notEnabled')
      return
    }
    error.value = extractApiErrorMessage(e, write ? label('unconfirmed') : label('failed'))
  } finally {
    loading.value = false
  }
}
function refresh() {
  void run(async () => {
    clearSelection()
    draft.value = baseline.value = null
    sites.value = null
    const [settings, rows, groups] = await Promise.all([api.settings(), api.list(), groupsAPI.getAll()])
    ensure(typeof settings?.teams_enabled === 'boolean' && typeof settings.subsites_enabled === 'boolean')
    standard.value = groups.filter(g => g.subscription_type === 'standard')
    useSettings(settings)
    sites.value = rows
  })
}
function saveSettings() {
  if (!draft.value || !baseline.value || !settingsChanged.value) return
  const next: CollaborationSettings = { teams_enabled: draft.value.teams_enabled, subsites_enabled: draft.value.subsites_enabled }
  if (suffixesChanged.value) {
    next.subsite_platform_domain_suffixes = lines(suffixesText.value)
  }
  if (reservedText.value !== (baseline.value.subsite_platform_reserved_prefixes?.join('\n') ?? '')) {
    next.subsite_platform_reserved_prefixes = lines(reservedText.value)
  }
  if (draft.value.subsite_platform_prefix_min_length !== baseline.value.subsite_platform_prefix_min_length) {
    next.subsite_platform_prefix_min_length = draft.value.subsite_platform_prefix_min_length
  }
  void run(async () => {
    const saved = await stepUp.run(async () => {
      // The settings may have changed while the administrator was verifying.
      if (!baseline.value || !matches(baseline.value, await api.settings())) {
        draft.value = baseline.value = null
        throw new Error(label('settingsConflict'))
      }
      return api.saveSettings(next)
    })
    draft.value = baseline.value = null
    ensure(matchesSwitches(next, saved))
    if (next.subsite_platform_domain_suffixes) {
      const expected = [...new Set(next.subsite_platform_domain_suffixes.map(value =>
        new URL(`https://${value}`).hostname.toLowerCase().replace(/\.$/, '')))]
      ensure(JSON.stringify(saved.subsite_platform_domain_suffixes) === JSON.stringify(expected))
    }
    if (next.subsite_platform_reserved_prefixes) {
      const expected = [...new Set(next.subsite_platform_reserved_prefixes.map(value => value.toLowerCase()))]
      ensure(Array.isArray(saved.subsite_platform_reserved_prefixes) && saved.subsite_platform_reserved_prefixes.length > 0 &&
        (!expected.length || JSON.stringify(saved.subsite_platform_reserved_prefixes) === JSON.stringify(expected)))
    }
    if (next.subsite_platform_prefix_min_length !== undefined) {
      ensure(saved.subsite_platform_prefix_min_length === next.subsite_platform_prefix_min_length)
    }
    const [read, published] = await Promise.all([api.settings(), app.fetchPublicSettings(true)])
    ensure(matches(saved, read))
    useSettings(read)
    if (!matchesSwitches(next, published)) throw new Error(label('publishPending'))
  }, true)
}
function select(site: Subsite) {
  void run(async () => {
    clearSelection()
    assigned.value = await api.groups(site.id)
    selected.value = site
    resetPeriod()
  })
}
function setStatus(status: typeof statuses[number]) {
  const site = selected.value
  if (!site || site.status === 'closed' || status === site.status) return
  confirmation.value = {
    message: t('companySites.confirmStatus', { id: site.id, name: site.site_name, action: label(`action.${status}`) }),
    run: async () => {
      ensure((await stepUp.run(() => api.setStatus(site.id, status)))?.updated === true)
      clearSelection()
      sites.value = null
      const rows = await api.list()
      const updated = rows.find(s => s.id === site.id)
      ensure(updated?.status === status && updated.owner_user_id === site.owner_user_id)
      sites.value = rows
      assigned.value = await api.groups(site.id)
      selected.value = updated!
    },
  }
}
function chooseGroup(event: Event) {
  const id = Number((event.target as HTMLSelectElement).value)
  const group = standard.value.find(g => g.id === id)
  const current = assigned.value.find(g => g.group_id === id)
  rate.value = !group ? null : current ? { ...current } : {
    group_id: id, group_name: group.name, display_name: '', enabled: false, purchase_multiplier: 1, sell_multiplier: 1,
  }
}
function saveGroup() {
  const site = selected.value
  if (!site || !canSave.value || !rate.value) return
  const next = { ...rate.value }
  void run(async () => {
    ensure((await stepUp.run(() => api.saveGroup(site.id, next)))?.updated === true)
    clearSelection()
    const rows = await api.groups(site.id)
    const saved = rows.find(g => g.group_id === next.group_id)
    assigned.value = rows
    selected.value = site
    ensure(saved?.purchase_multiplier === next.purchase_multiplier && saved.sell_multiplier === next.sell_multiplier
      && saved.enabled === next.enabled && saved.display_name === next.display_name)
  }, true)
}
function confirmSettlement(site: Subsite) {
  const pending = settlement(site.owner_user_id, site.id)
  if (pending) confirmation.value = { message: pending.message, run: () => stepUp.run(pending.run) }
}
function confirm() {
  const pending = confirmation.value
  confirmation.value = null
  if (pending) void run(pending.run, true)
}
onMounted(refresh)
</script>
