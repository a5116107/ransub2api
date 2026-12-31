<template>
  <AppLayout>
    <div class="min-w-0 space-y-5" :aria-busy="busy">
      <header class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 class="text-xl font-semibold">{{ label('title') }}</h1>
          <p class="text-sm text-gray-500 dark:text-dark-400">{{ label('description') }}</p>
        </div>
        <button data-testid="refresh-sites" class="btn btn-secondary" :disabled="busy" @click="refresh">{{ t('common.refresh') }}</button>
      </header>
      <p v-if="error" role="alert" class="card break-words p-4">{{ error }}</p>
      <p v-if="busy" role="status">{{ t('common.loading') }}</p>
      <p v-if="openingFeeUnavailable" role="status" class="card p-4">{{ label('openingFeeUnavailable') }}</p>
      <form v-if="canApply" class="card grid min-w-0 gap-4 p-5 sm:grid-cols-2" @submit.prevent="create">
        <label class="min-w-0 flex-1">{{ label('site_name') }}
          <input v-model.trim="name" data-testid="site-name" required maxlength="100" class="input mt-2 w-full" :disabled="busy" />
        </label>
        <label class="min-w-0">{{ label('domains') }}
          <select v-model="domainMode" data-testid="opening-domain-mode" class="input mt-2 w-full" :disabled="busy">
            <option value="none">{{ label('bindDomainLater') }}</option>
            <option v-if="platformSuffixes.length" value="platform">{{ label('usePlatformDomain') }}</option>
            <option value="custom">{{ label('useOwnDomain') }}</option>
          </select>
        </label>
        <div v-if="domainMode === 'platform'" class="grid min-w-0 gap-3 sm:col-span-2 sm:grid-cols-2">
          <label class="min-w-0">{{ label('platformPrefix') }}
            <input v-model.trim="platformPrefix" class="input mt-2 w-full" data-testid="opening-platform-prefix" required
              :minlength="platformMinimum" maxlength="63" pattern="[a-zA-Z0-9][a-zA-Z0-9\-]*" autocapitalize="none" :spellcheck="false" :disabled="busy" />
          </label>
          <label class="min-w-0">{{ label('platformSuffix') }}
            <select v-model="platformSuffix" class="input mt-2 w-full" data-testid="opening-platform-suffix" :disabled="busy">
              <option value="" disabled>{{ label('platformSuffix') }}</option>
              <option v-for="suffix in platformSuffixes" :key="suffix" :value="suffix">{{ suffix }}</option>
            </select>
          </label>
          <p class="min-w-0 break-all text-sm sm:col-span-2" aria-live="polite">
            {{ platformValid ? `${platformPrefix.toLowerCase()}.${platformSuffix}` : label(platformPrefix ? 'platformPrefixInvalid' : 'platformMinimumHint', { count: platformMinimum }) }}
          </p>
        </div>
        <label v-if="domainMode === 'custom'" class="min-w-0 sm:col-span-2">{{ label('domain') }}
          <input v-model.trim="customDomain" data-testid="opening-custom-domain" required maxlength="254"
            class="input mt-2 w-full" placeholder="ai.example.com" autocapitalize="none" :spellcheck="false" :disabled="busy" />
        </label>
        <div class="sm:col-span-2">
          <p class="mb-2 text-sm" data-testid="opening-fee">{{ t('companySites.openingFee', { amount: openingFee }) }}</p>
          <label v-if="paidQuote && paidOpeningAvailable" class="mb-2 flex items-start gap-2 text-sm">
            <input v-model="paymentConfirmed" data-testid="confirm-opening-fee" type="checkbox" class="mt-1 shrink-0" :disabled="busy" required />
            {{ t('companySites.confirmOpeningFee', { amount: openingFee }) }}
          </label>
          <button class="btn btn-primary" data-testid="apply" :disabled="busy || !name || !canPay || (domainMode === 'custom' && !customDomain) || (domainMode === 'platform' && !platformValid)">{{ label('apply') }}</button>
          <p v-if="paidQuote && !paidOpeningAvailable" class="mt-2 text-sm">{{ label('paidOpeningUnavailable') }}</p>
        </div>
      </form>
      <template v-if="site">
        <section class="card flex flex-wrap items-center justify-between gap-3 p-4">
          <label class="min-w-0">{{ label('site') }}
            <select class="input mt-1 block max-w-full" data-testid="site" :disabled="busy" :value="site.id" @change="selectSite">
              <option v-for="s in sites" :key="s.id" :value="s.id">#{{ s.id }} · {{ s.site_name }}</option>
            </select>
          </label>
          <strong>{{ label(`status.${site.status}`) }}</strong>
        </section>
        <nav class="flex flex-wrap gap-2" :aria-label="label('title')">
          <button v-for="key in tabs" :key="key" class="btn btn-sm" :data-testid="`tab-${key}`"
            :class="tab === key ? 'btn-primary' : 'btn-secondary'" :aria-pressed="tab === key" :disabled="busy" @click="openTab(key)">
            {{ label(key) }}
          </button>
        </nav>
        <form v-if="tab === 'brand'" class="card grid min-w-0 gap-4 p-5 sm:grid-cols-2" @submit.prevent="saveBrand">
          <label v-for="field in brandFields" :key="field.key" class="min-w-0">{{ label(field.key) }}
            <input v-model.trim="site[field.key]" class="input mt-2 w-full" :data-testid="field.key" :type="field.url ? 'url' : 'text'"
              :required="field.key === 'site_name'" :maxlength="field.limit" :disabled="busy || !editable" />
          </label>
          <p class="text-sm sm:col-span-2">{{ label('urlHint') }}</p>
          <button v-if="editable" data-testid="brand-save" class="btn btn-primary sm:col-span-2" :disabled="busy || !site.site_name">{{ t('common.save') }}</button>
        </form>
        <section v-else-if="tab === 'domains'" class="card space-y-4 p-5">
          <form v-if="editable" class="flex flex-wrap gap-3" @submit.prevent="addDomain">
            <input v-model.trim="domain" required class="input min-w-0 flex-1" placeholder="ai.example.com" :aria-label="label('domain')" data-testid="domain" :disabled="busy" />
            <button class="btn btn-primary" data-testid="add-domain" :disabled="busy || !domain || domains.length >= 10">{{ label('addDomain') }}</button>
          </form>
          <div v-if="receipt" class="rounded-lg bg-gray-50 p-4 dark:bg-dark-800">
            <p>{{ label('dnsHint') }}</p>
            <code class="mt-2 block break-all">_sub2api-verification.{{ receipt.domain }} TXT {{ receipt.verification_token }}</code>
          </div>
          <p v-if="!domains.length">{{ t('common.noData') }}</p>
          <ul class="space-y-3">
            <li v-for="d in domains" :key="d.id" class="flex flex-wrap items-center justify-between gap-3 border-b pb-3 dark:border-dark-700">
              <span class="min-w-0 break-all">{{ d.domain }} · {{ label(`status.${d.status}`) }}<template v-if="d.domain_kind === 'platform'"> · {{ label('platformDomainLabel') }}</template></span>
              <button v-if="editable && d.status === 'pending'" class="btn btn-secondary" :data-testid="`verify-${d.id}`" :disabled="busy" @click="verify(d.id)">{{ label('verify') }}</button>
            </li>
          </ul>
          <p class="text-sm">{{ label('tlsHint') }}</p>
        </section>
        <section v-else-if="tab === 'groups'" class="card space-y-4 p-5">
          <p class="text-sm">{{ label('pricingHint') }}</p>
          <p v-if="!groups.length">{{ t('common.noData') }}</p>
          <form v-for="g in groups" :key="g.group_id" class="flex flex-wrap items-end gap-3 border-b pb-4 dark:border-dark-700" @submit.prevent="saveGroup(g)">
            <label class="min-w-0 flex-1 basis-48 break-all">{{ g.group_name }} · #{{ g.group_id }}
              <input v-model.trim="g.display_name" :data-testid="`display-${g.group_id}`" :disabled="!canPrice" maxlength="100" class="input mt-2 w-full" />
            </label>
            <p>{{ t('affiliate.sales.purchase') }} ×{{ g.purchase_multiplier }}</p>
            <label>{{ t('affiliate.sales.sell') }}
              <input v-model="g.sell_multiplier" type="number" class="input mt-2 block w-36" :data-testid="`sell-${g.group_id}`"
                :disabled="!canPrice" required :min="g.purchase_multiplier" max="100" step="0.000001" />
            </label>
            <label><input v-model="g.enabled" type="checkbox" :disabled="!canPrice" /> {{ label('enabled') }}</label>
            <button class="btn btn-primary" :data-testid="`save-${g.group_id}`" :disabled="!canPrice || !validAgentRate(g.sell_multiplier, g.purchase_multiplier, 100)">{{ t('common.save') }}</button>
          </form>
        </section>
        <section v-else-if="tab === 'customers'" class="card space-y-4 p-5 text-sm">
          <p v-if="!customers.length">{{ t('common.noData') }}</p>
          <ul class="divide-y dark:divide-dark-700">
            <li v-for="customer in customers" :key="customer.id" class="flex flex-wrap justify-between gap-2 py-3">
              <span class="break-all">#{{ customer.id }} · {{ customer.username || customer.email }} · {{ customer.status }}</span>
              <span class="break-all tabular-nums">{{ label('balance') }} ${{ customer.balance }}</span>
            </li>
          </ul>
          <div class="flex flex-wrap items-center gap-3">
            <button class="btn btn-secondary" data-testid="prev" :disabled="busy || page === 1" @click="paginate(page - 1)">{{ label('previous') }}</button>
            <span>{{ page }}</span>
            <button class="btn btn-secondary" data-testid="next" :disabled="busy || customers.length < customerPageSize" @click="paginate(page + 1)">{{ label('next') }}</button>
          </div>
        </section>
        <section v-else-if="ledger" class="card space-y-4 p-5">
          <p class="text-sm">{{ label('settlementHint') }}</p>
          <AgentCommissionLedger :entries="ledger.entries" :totals="ledger.totals" :more="false" :busy="busy">
            <template #default="{ row }">
              <span class="break-all text-xs tabular-nums">{{ label('actual') }} ${{ row.actual_cost }} · {{ label('purchase') }} ${{ row.purchase_amount }}</span>
            </template>
          </AgentCommissionLedger>
        </section>
      </template>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import AgentCommissionLedger from '@/components/common/AgentCommissionLedger.vue'
import { validAgentRate } from '@/api/ledger'
import { customerPageSize, subsitesAPI as api, type Subsite, type SubsiteCustomer, type SubsiteDomain, type SubsiteDomainReceipt, type SubsiteGroup, type SubsiteLedger } from '@/api/subsites'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorCode, extractApiErrorMessage } from '@/utils/apiError'

const { t } = useI18n()
const label = (key: string, params: Record<string, unknown> = {}) => t(`companySites.${key}`, params)
const app = useAppStore()
const auth = useAuthStore()
const tabs = ['brand', 'domains', 'groups', 'customers', 'ledger'] as const
type Tab = typeof tabs[number]
const brandFields = [
  { key: 'site_name', limit: 100, url: false }, { key: 'site_subtitle', limit: 200, url: false },
  { key: 'logo_url', limit: 512, url: true }, { key: 'contact_url', limit: 512, url: true },
  { key: 'footer_text', limit: 500, url: false },
] as const
const sites = ref<Subsite[] | null>(null)
const site = ref<Subsite | null>(null)
const tab = ref<Tab>('brand')
const busy = ref(false)
const error = ref('')
const name = ref('')
const domainMode = ref<'none' | 'custom' | 'platform'>('none')
const platformSuffixes = ref<string[]>([])
const platformReserved = ref<string[]>([])
const platformMinimum = ref(5)
const platformPrefix = ref('')
const platformSuffix = ref('')
const platformValid = computed(() => {
  const prefix = platformPrefix.value.toLowerCase()
  return platformSuffixes.value.includes(platformSuffix.value) && prefix.length >= platformMinimum.value &&
    prefix.length <= 63 && prefix.length + 1 + platformSuffix.value.length <= 253 && /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(prefix) && !platformReserved.value.includes(prefix)
})
const customDomain = ref('')
const openingFee = ref<string | null>(null)
const openingFeeUnavailable = ref(false)
const paidOpeningAvailable = ref(false)
const paymentConfirmed = ref(false)
const domain = ref('')
const domains = ref<SubsiteDomain[]>([])
const receipt = ref<SubsiteDomainReceipt | null>(null)
const groups = ref<SubsiteGroup[]>([])
const page = ref(1)
const customers = ref<SubsiteCustomer[]>([])
const ledger = ref<SubsiteLedger | null>(null)
let accessVersion = 0
let quoteRequest: AbortController | undefined
const canApply = computed(() => openingFee.value !== null && sites.value?.every(s => s.status === 'closed') === true)
const paidQuote = computed(() => openingFee.value !== null && openingFee.value !== '0.00')
const canPay = computed(() => !paidQuote.value || (paidOpeningAvailable.value && paymentConfirmed.value))
const editable = computed(() => !!site.value && ['pending', 'active', 'suspended'].includes(site.value.status))
const canPrice = computed(() => !busy.value && site.value?.status === 'active')

function clearDetails() {
  site.value = null
  domain.value = ''
  domains.value = []
  receipt.value = null
  groups.value = []
  page.value = 1
  customers.value = []
  ledger.value = null
}
function ensure(ok: boolean) {
  if (!ok) throw new Error(label('unconfirmed'))
}
function clearQuote() {
  quoteRequest?.abort()
  quoteRequest = undefined
  openingFee.value = null
  paidOpeningAvailable.value = false
  platformSuffixes.value = []
  platformReserved.value = []
  platformMinimum.value = 5
  paymentConfirmed.value = false
  openingFeeUnavailable.value = false
}
async function loadQuote() {
  const request = new AbortController()
  quoteRequest = request
  try {
    const quote = await api.openingConfig(request.signal)
    if (request.signal.aborted) return
    ensure(typeof quote?.opening_fee === 'string' && /^(?:0|[1-9][0-9]{0,5})\.[0-9]{2}$/.test(quote.opening_fee))
    openingFee.value = quote.opening_fee
    paidOpeningAvailable.value = quote.paid_opening_available === true
    platformSuffixes.value = quote.platform_domain_suffixes ?? []
    platformReserved.value = quote.platform_reserved_prefixes ?? []
    platformMinimum.value = quote.platform_prefix_min_length ?? 5
    if (!platformSuffixes.value.includes(platformSuffix.value)) {
      platformSuffix.value = domainMode.value === 'platform' ? '' : platformSuffixes.value[0] ?? ''
    }
    if (!platformSuffixes.value.length && domainMode.value === 'platform') domainMode.value = 'none'
  } catch {
    if (!request.signal.aborted) openingFeeUnavailable.value = true
  } finally {
    if (quoteRequest === request) quoteRequest = undefined
  }
}
async function run(action: () => Promise<void>) {
  if (busy.value) return
  const version = accessVersion
  busy.value = true
  error.value = ''
  try {
    await action()
  } catch (e) {
    if (version !== accessVersion) return
    const status = (e as { status?: number })?.status
    const reason = extractApiErrorCode(e)
    if (reason === 'SITE_OPENING_FEE_CHANGED' || reason === 'SITE_OPENING_FEE_UNAVAILABLE' || reason === 'SITE_PAID_OPENING_UNAVAILABLE') {
      clearQuote()
      error.value = label(reason === 'SITE_OPENING_FEE_CHANGED' ? 'openingFeeChanged' :
        reason === 'SITE_OPENING_FEE_UNAVAILABLE' ? 'openingFeeUnavailable' : 'paidOpeningUnavailable')
    } else if (reason === 'SITE_PLATFORM_DOMAIN_UNAVAILABLE' || reason === 'SITE_PLATFORM_PREFIX_INVALID') {
      clearQuote()
      await loadQuote()
      if (version === accessVersion) error.value = label(reason === 'SITE_PLATFORM_DOMAIN_UNAVAILABLE' ? 'platformUnavailable' : 'platformPrefixInvalid')
    } else if (reason === 'SITE_DOMAIN_TAKEN') {
      error.value = label('domainTaken')
    } else {
      if (status === 401 || status === 403 || status === 409 || status === 503 || !site.value) {
        clearQuote()
        clearDetails()
        sites.value = null
      }
      error.value = status === 409 ? label('conflict') : extractApiErrorMessage(e, label('failed'))
    }
  } finally {
    busy.value = false
  }
}
async function readSite(id: number, key: Tab) {
  clearDetails()
  const current = await api.detail(id)
  ensure(current?.id === id && current.owner_user_id === auth.user?.id && !!sites.value?.some(s => s.id === id))
  if (key === 'domains') domains.value = await api.domains(id)
  if (key === 'groups') groups.value = await api.groups(id)
  if (key === 'customers') customers.value = await api.customers(id, 1)
  if (key === 'ledger') ledger.value = await api.ledger(id)
  ensure(current.owner_user_id === auth.user?.id && !!sites.value)
  sites.value = sites.value!.map(s => s.id === id ? current : s)
  tab.value = key
  site.value = { ...current }
}
async function reload(preferred?: number, key: Tab = 'brand') {
  clearQuote()
  clearDetails()
  sites.value = null
  const version = accessVersion
  const settings = await app.fetchPublicSettings(true)
  if (!settings) throw new Error(label('failed'))
  if (settings.subsites_enabled !== true || version !== accessVersion) throw new Error(label('unavailable'))
  const rows = await api.list()
  if (version !== accessVersion) return
  ensure(Array.isArray(rows) && rows.every(s => s.owner_user_id === auth.user?.id))
  sites.value = rows
  const item = rows.find(s => s.id === preferred) ?? rows.find(s => s.status !== 'closed') ?? rows[0]
  if (item) await readSite(item.id, item.id === preferred ? key : 'brand')
  if (version === accessVersion && rows.every(s => s.status === 'closed')) void loadQuote()
}
function refresh() {
  void run(() => reload(site.value?.id, tab.value))
}
function selectSite(event: Event) {
  const id = Number((event.target as HTMLSelectElement).value)
  if (sites.value?.some(s => s.id === id)) void run(() => readSite(id, 'brand'))
}
function openTab(key: Tab) {
  const id = site.value?.id
  if (id && key !== tab.value) void run(() => readSite(id, key))
}
function create() {
  const fee = openingFee.value
  const owner = auth.user?.id
  const version = accessVersion
  const custom = domainMode.value === 'custom' ? customDomain.value : undefined
  const platform = domainMode.value === 'platform' ? { prefix: platformPrefix.value.toLowerCase(), suffix: platformSuffix.value } : undefined
  if (!owner || fee === null || !canApply.value || !name.value || !canPay.value || custom === '' || (platform && !platformValid.value)) return
  void run(async () => {
    paymentConfirmed.value = false
    const requested = platform ?? custom
    const created = requested ? await api.create(name.value, Number(fee), fee !== '0.00', requested) :
      fee === '0.00' ? await api.create(name.value, 0) : await api.create(name.value, Number(fee), true)
    if (version !== accessVersion || owner !== auth.user?.id) return
    ensure(created?.id > 0 && created.owner_user_id === owner && created.status === 'pending')
    const { initial_domain: added, ...current } = created
    if (custom) {
      ensure(!!added && added.id > 0 && added.subsite_id === current.id && added.status === 'pending' &&
        !!added.domain && /^[0-9a-f]{48}$/.test(added.verification_token ?? ''))
    } else if (platform) {
      ensure(!!added && added.id > 0 && added.subsite_id === current.id && added.status === 'verified' &&
        added.domain_kind === 'platform' && added.domain === `${platform.prefix}.${platform.suffix}` && !added.verification_token)
    }
    clearOpeningForm()
    if (custom && added?.verification_token) {
      // The token is only returned here. Show it without waiting for another read.
      clearQuote()
      clearDetails()
      sites.value = [...(sites.value ?? []), current]
      site.value = { ...current }
      tab.value = 'domains'
      showDomainReceipt({ ...added, verification_token: added.verification_token })
    } else {
      await reload(current.id, platform ? 'domains' : 'brand')
    }
  })
}
function clearOpeningForm() {
  name.value = ''
  domainMode.value = 'none'
  customDomain.value = ''
  platformPrefix.value = ''
  platformSuffix.value = ''
}
function saveBrand() {
  const current = site.value
  if (!current || !editable.value || !current.site_name) return
  void run(async () => {
    ensure((await api.brand(current.id, current))?.updated === true)
    await reload(current.id)
    app.showSuccess(label('saved'))
  })
}
function showDomainReceipt(added: SubsiteDomainReceipt) {
  receipt.value = added
  domains.value.push({ id: added.id, subsite_id: added.subsite_id, domain: added.domain, status: added.status })
}
function addDomain() {
  const id = site.value?.id
  if (!id || !editable.value || !domain.value || domains.value.length >= 10) return
  void run(async () => {
    const added = await api.addDomain(id, domain.value)
    ensure(added?.subsite_id === id && added.id > 0 && !!added.domain && !!added.verification_token && site.value?.id === id)
    showDomainReceipt(added)
    domain.value = ''
  })
}
function verify(domainId: number) {
  const id = site.value?.id
  if (!id || !editable.value) return
  void run(async () => {
    ensure((await api.verify(id, domainId))?.verified === true)
    await readSite(id, 'domains')
    app.showSuccess(label('saved'))
  })
}
function saveGroup(group: SubsiteGroup) {
  const id = site.value?.id
  if (!id || !canPrice.value || !validAgentRate(group.sell_multiplier, group.purchase_multiplier, 100)) return
  void run(async () => {
    ensure((await api.saveGroup(id, group))?.updated === true)
    await readSite(id, 'groups')
    app.showSuccess(label('saved'))
  })
}
function paginate(next: number) {
  const id = site.value?.id
  if (!id || next < 1) return
  void run(async () => {
    customers.value = []
    const result = await api.customers(id, next)
    ensure(site.value?.id === id)
    customers.value = result
    page.value = next
  })
}
watch([() => auth.user?.id, () => app.cachedPublicSettings?.subsites_enabled], ([userId, enabled], [previous]) => {
  if (enabled === true && userId === previous) return
  accessVersion++
  sites.value = null
  clearOpeningForm()
  clearQuote()
  clearDetails()
  error.value = label(enabled === true ? 'failed' : 'unavailable')
}, { flush: 'sync' })
onBeforeUnmount(() => {
  accessVersion++
  clearQuote()
})
onMounted(refresh)
</script>
