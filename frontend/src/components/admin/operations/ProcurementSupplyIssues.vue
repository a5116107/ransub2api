<template>
  <section class="card min-w-0 space-y-4 p-4" aria-labelledby="supply-inbox-title" data-testid="supply-inbox">
    <header class="space-y-2">
      <h2 id="supply-inbox-title" class="font-semibold">{{ t(`${p}.title`) }}</h2>
      <p class="text-sm leading-6 text-gray-600 dark:text-gray-300">{{ t(`${p}.boundary`) }}</p>
    </header>
    <form class="flex flex-wrap items-end gap-3" @submit.prevent="loadProducts(1)">
      <label class="min-w-0 flex-1 text-sm" for="supply-inbox-search">{{ t(`${p}.search`) }}<input id="supply-inbox-search" v-model="search" type="search" maxlength="100" class="input mt-1 w-full" /></label>
      <button type="submit" class="btn btn-secondary" :disabled="loading" data-testid="supply-inbox-search">{{ t(`${p}.searchAction`) }}</button>
    </form>
    <p v-if="listError" role="alert" class="text-sm text-amber-800 dark:text-amber-300" data-testid="supply-inbox-list-error">{{ t(`${p}.listFailed`) }}</p>
    <p v-if="loading" role="status">{{ t(`${p}.loading`) }}</p>
    <div class="flex flex-wrap items-center gap-3">
      <button type="button" class="btn btn-secondary" :disabled="loading || busy || !products.length" data-testid="supply-inbox-check" @click="checkProducts">{{ t(`${p}.${busy ? 'checking' : 'check'}`) }}</button>
      <button v-if="busy" type="button" class="btn btn-secondary" data-testid="supply-inbox-cancel" @click="cancelCheck">{{ t(`${p}.cancel`) }}</button>
      <p v-if="rows.length" role="status" class="text-sm" data-testid="supply-inbox-summary">{{ t(`${p}.summary`, { checked: currentRows.length, total: products.length, issues: issues.length }) }}</p>
    </div>
    <p v-if="loaded && !loading && !listError && !products.length" class="text-sm" data-testid="supply-inbox-empty">{{ t(`${p}.noProducts`) }}</p>
    <p v-if="rows.length && !busy && !issues.length" role="status" class="text-sm" data-testid="supply-inbox-no-issues">{{ t(`${p}.${currentRows.length === products.length && products.length > 0 ? 'noIssues' : 'incomplete'}`) }}</p>
    <ul v-if="issues.length" class="grid min-w-0 gap-3 lg:grid-cols-2">
      <li v-for="issue in issues" :key="`${issue.kind}:${issue.state}`" class="min-w-0 space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="supply-inbox-issue">
        <div class="flex flex-wrap items-start justify-between gap-2">
          <h3 class="min-w-0 break-words text-sm font-medium">{{ t(`${ip}.kinds.${issue.kind}`) }}</h3>
          <span class="rounded-full px-2 py-1 text-xs" :class="issue.state === 'failed' ? 'bg-red-100 text-red-900 dark:bg-red-900/30 dark:text-red-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'">{{ t(`${ip}.states.${issue.state}`) }}</span>
        </div>
        <p class="text-xs leading-5 text-gray-600 dark:text-gray-300">{{ t(`${p}.impact`, { products: issue.targets.length, scopes: issue.scopes, accounts: issue.accounts.size, models: issue.models.size }) }}</p>
        <p class="text-sm leading-6">{{ t(`${ip}.actions.${issue.kind}`) }}</p>
        <div class="flex flex-wrap gap-2">
          <button v-for="target in issue.targets" :key="target.id" type="button" class="btn btn-secondary max-w-full break-words text-xs" @click="emit('inspect', target)">{{ t(`${p}.inspect`, { product: target.name }) }}</button>
        </div>
      </li>
    </ul>
    <details v-if="products.length" class="min-w-0 space-y-3" data-testid="supply-inbox-coverage">
      <summary class="cursor-pointer text-sm font-medium">{{ t(`${p}.coverage`) }}</summary>
      <ul class="min-w-0 space-y-2">
        <li v-for="product in products" :key="product.id" class="min-w-0 space-y-1 rounded-lg border border-gray-200 p-3 text-sm dark:border-dark-600" data-testid="supply-inbox-product">
          <p class="break-words font-medium">{{ product.name }} · #{{ product.id }}</p>
          <p>{{ t(`${p}.states.${rowState(product.id)}`) }}</p>
          <p v-if="currentRows.find(row => row.product.id === product.id)" class="break-words text-xs text-gray-500 dark:text-gray-400">{{ t(`${p}.time`, { at: formatDateTime(rows.find(row => row.product.id === product.id)!.preview!.read_completed_at!) }) }}</p>
          <button type="button" class="text-xs text-primary-600 underline dark:text-primary-400" @click="emit('inspect', product)">{{ t(`${p}.inspect`, { product: product.name }) }}</button>
        </li>
      </ul>
    </details>
    <nav v-if="loaded && total > pageSize" class="flex flex-wrap items-center gap-3" :aria-label="t(`${p}.pagination`)" data-testid="supply-inbox-pagination">
      <button type="button" class="btn btn-secondary" :disabled="loading || page <= 1" data-testid="supply-inbox-previous" @click="loadProducts(page - 1)">{{ t('upstreamOps.previous') }}</button>
      <span class="text-sm">{{ t(`${p}.page`, { page, pages: Math.ceil(total / pageSize), total }) }}</span>
      <button type="button" class="btn btn-secondary" :disabled="loading || page * pageSize >= total" data-testid="supply-inbox-next" @click="loadProducts(page + 1)">{{ t('upstreamOps.next') }}</button>
    </nav>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { list as listGroups } from '@/api/admin/groups'
import { readProcurementManagement, previewProcurementManagement, type ProcurementManagementPreview, type ProcurementSupplyIssue } from '@/api/admin/procurementCatalog'
import { validProcurementManagementState, validProcurementManagementReconciliation, validProcurementSupplyIssues, procurementSupplyIssueImpact, procurementSupplyReviewDeadline } from '@/utils/procurementProductImpact'
import type { AdminGroup } from '@/types'
import { formatDateTime } from '@/utils/format'

type CheckState = 'queued' | 'checking' | 'ready' | 'manual' | 'scope_missing' | 'inactive' | 'unavailable' | 'failed' | 'timeout' | 'cancelled'
type ProductCheck = { product: AdminGroup; state: CheckState; preview?: ProcurementManagementPreview; deadline?: number }
const emit = defineEmits<{ inspect: [product: AdminGroup] }>()
const { t } = useI18n(), p = 'upstreamOps.supplyInbox', ip = 'upstreamOps.productImpact.authorization.supply.issues'
const search = ref(''), appliedSearch = ref(''), products = ref<AdminGroup[]>([]), rows = ref<ProductCheck[]>([])
const page = ref(1), total = ref(0), loaded = ref(false), loading = ref(false), listError = ref(false), busy = ref(false), now = ref(performance.now())
const pageSize = 20
let generation = 0, alive = true, controller: AbortController | undefined, deadlineTimer: ReturnType<typeof setTimeout> | undefined
const clock = setInterval(() => { now.value = performance.now() }, 1000)
const currentRows = computed(() => rows.value.filter(row => row.state === 'ready' && row.deadline! > now.value && row.preview!.current_supply!.scopes.length > 0))
const issues = computed(() => {
  const grouped = new Map<string, { kind: ProcurementSupplyIssue['kind']; state: ProcurementSupplyIssue['state']; targets: AdminGroup[]; scopes: number; accounts: Set<number>; models: Set<string> }>()
  for (const row of currentRows.value) {
    const preview = row.preview!
    for (const issue of preview.current_supply!.issues!) {
      const key = `${issue.state}:${issue.kind}`
      let item = grouped.get(key)
      if (!item) { item = { kind: issue.kind, state: issue.state, targets: [], scopes: 0, accounts: new Set(), models: new Set() }; grouped.set(key, item) }
      item.targets.push(row.product)
      item.scopes += procurementSupplyIssueImpact(preview, issue.scope_indices).scopes
      for (const index of issue.scope_indices) {
        const request = preview.scopes![index]!.request
        item.accounts.add(request.account_id); item.models.add(request.public_model)
      }
    }
  }
  const rank = { failed: 0, attention: 1, pending: 2 }
  return [...grouped.values()].sort((a, b) => rank[a.state] - rank[b.state] || a.kind.localeCompare(b.kind))
})
function rowState(id: number): string {
  const row = rows.value.find(row => row.product.id === id)
  if (!row) return 'unchecked'
  if (row.state !== 'ready') return row.state
  if (row.deadline! <= now.value) return 'expired'
  return row.preview!.current_supply!.scopes.length ? 'ready' : 'no_scopes'
}
function invalidate() {
  generation++; controller?.abort(); clearTimeout(deadlineTimer); busy.value = false; rows.value = []
}
function cancelCheck() {
  generation++; controller?.abort(); clearTimeout(deadlineTimer); busy.value = false
  rows.value = products.value.map(product => ({ product, state: 'cancelled' }))
}
async function loadProducts(nextPage: number) {
  const query = nextPage === 1 ? search.value.trim() : appliedSearch.value
  invalidate()
  const current = generation
  controller = new AbortController()
  loading.value = true; listError.value = false; products.value = []
  try {
    const data = await listGroups(nextPage, pageSize, { search: query, sort_by: 'name', sort_order: 'asc' }, { signal: controller.signal })
    if (!data || !Array.isArray(data.items) || data.items.length > pageSize || !Number.isSafeInteger(data.total) || data.total < data.items.length ||
      new Set(data.items.map(p => p?.id)).size !== data.items.length || data.items.some(p => !p || !Number.isSafeInteger(p.id) || p.id <= 0 || typeof p.name !== 'string' || typeof p.platform !== 'string' || !['active', 'inactive'].includes(p.status))) throw new Error('invalid product page')
    if (alive && current === generation) { products.value = data.items; total.value = data.total; page.value = nextPage; appliedSearch.value = query; loaded.value = true }
  } catch { if (alive && current === generation) { listError.value = true; total.value = 0 } }
  finally { if (alive && current === generation) loading.value = false }
}
async function checkProducts() {
  if (busy.value || loading.value || !products.value.length) return
  invalidate()
  const current = generation, signal = (controller = new AbortController()).signal
  rows.value = products.value.map(product => ({ product, state: 'queued' }))
  busy.value = true; now.value = performance.now()
  deadlineTimer = setTimeout(() => {
    if (current !== generation) return
    generation++; controller?.abort(); busy.value = false
    rows.value = rows.value.map(row => ['queued', 'checking'].includes(row.state) ? { product: row.product, state: 'timeout' } : row)
  }, 30000)
  let next = 0
  async function worker() {
    while (alive && current === generation && next < products.value.length) {
      const index = next++, product = products.value[index]!
      if (product.status !== 'active') { rows.value[index] = { product, state: 'inactive' }; continue }
      rows.value[index] = { product, state: 'checking' }
      let result: ProductCheck
      try {
        const state = await readProcurementManagement(product.id, signal)
        if (!alive || current !== generation || signal.aborted) return
        if (!validProcurementManagementState(state, product.id)) throw new Error('invalid management state')
        if (state.mode === 'manual') result = { product, state: 'manual' }
        else if (state.scope_state !== 'saved') result = { product, state: 'scope_missing' }
        else {
          const started = performance.now(), preview = await previewProcurementManagement(product.id, 'saved', signal)
          if (!alive || current !== generation || signal.aborted) return
          if (!validProcurementManagementReconciliation(preview, product.id) || preview.version !== 3 || !validProcurementSupplyIssues(preview)) result = { product, state: 'unavailable' }
          else result = { product, state: 'ready', preview, deadline: procurementSupplyReviewDeadline(preview, performance.now() - started, performance.now()) }
        }
      } catch { result = { product, state: 'failed' } }
      if (alive && current === generation && !signal.aborted) { rows.value[index] = result; now.value = performance.now() }
    }
  }
  try { await Promise.all([worker(), worker()]) }
  finally { if (alive && current === generation) { busy.value = false; clearTimeout(deadlineTimer) } }
}
onMounted(() => { void loadProducts(1) })
onBeforeUnmount(() => { alive = false; invalidate(); clearInterval(clock) })
</script>
