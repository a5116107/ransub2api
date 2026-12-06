<template>
  <details class="card min-w-0 p-4" data-testid="procurement-manager" @toggle="toggle">
    <summary class="cursor-pointer font-semibold">{{ t(`${p}.${previewOnly ? 'draftTitle' : 'title'}`) }}</summary>
    <div class="mt-4 min-w-0 space-y-4">
      <p v-if="!previewOnly" class="text-sm leading-6 text-gray-600 dark:text-gray-300">{{ t(`${p}.scope`) }}</p>
      <p v-if="previewOnly" class="rounded-lg bg-amber-50 p-3 text-xs leading-5 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200" data-testid="policy-draft-boundary">{{ t(`${p}.${profitDraft ? 'draftProfitBoundary' : 'draftBoundary'}`) }}</p>
      <p v-if="previewOnly && draftInvalid" role="status" class="text-xs text-amber-800 dark:text-amber-300">{{ t(`${p}.draftIncomplete`) }}</p>
      <p v-if="error" role="alert" class="break-words text-sm text-red-600 dark:text-red-400" data-testid="procurement-error">{{ t(`${p}.${error}`) }}</p>
      <p v-if="busy" role="status" class="text-sm">{{ t('upstreamOps.loading') }}</p>
      <button v-if="!saved" type="button" class="btn btn-secondary" :disabled="busy" @click="load">{{ t(`${p}.load`) }}</button>
      <template v-else>
        <p class="text-xs text-gray-500" data-testid="procurement-revision">{{ t(`${p}.revision`, { revision: saved.catalog.revision }) }}</p>
        <button type="button" class="btn btn-secondary text-sm" :disabled="busy" data-testid="catalog-reload" @click="load">{{ t(`${p}.reload`) }}</button>
        <template v-if="!previewOnly">
        <p v-if="!saved.catalog.buckets.length" role="status" class="text-sm">{{ t(`${p}.empty`) }}</p>
        <div v-if="saved.gaps.length" class="space-y-1 rounded-lg bg-amber-50 p-3 text-sm text-amber-900 dark:bg-amber-900/20 dark:text-amber-200" data-testid="procurement-gaps">
          <p class="font-medium">{{ t(`${p}.gaps`) }}</p>
          <ul class="flex flex-wrap gap-x-4 gap-y-1"><li v-for="(gap, index) in saved.gaps" :key="index">[{{ gap.min_rate ?? '0' }}, {{ gap.max_rate ?? '∞' }})</li></ul>
        </div>
        <form class="space-y-3" @submit.prevent="save">
          <fieldset :disabled="busy" class="min-w-0 space-y-3">
            <legend class="mb-2 text-sm font-medium">{{ t(`${p}.edit`) }}</legend>
            <div v-for="(row, index) in rows" :key="row.key" class="min-w-0 space-y-3 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="procurement-bucket">
              <div class="grid min-w-0 gap-3 sm:grid-cols-2">
                <label class="min-w-0 text-sm">{{ t(`${p}.code`) }}<input v-model="row.code" class="input mt-1 w-full" maxlength="64" required data-testid="bucket-code" /></label>
                <label class="min-w-0 text-sm">{{ t(`${p}.name`) }}<input v-model="row.name" class="input mt-1 w-full" maxlength="100" required data-testid="bucket-name" /></label>
                <label class="min-w-0 text-sm">{{ t(`${p}.min`) }}<input v-model="row.min" class="input mt-1 w-full" inputmode="decimal" maxlength="17" placeholder="0" data-testid="bucket-min" :aria-invalid="Boolean(validation)" /></label>
                <label class="min-w-0 text-sm">{{ t(`${p}.max`) }}<input v-model="row.max" class="input mt-1 w-full" inputmode="decimal" maxlength="17" :disabled="row.unbounded" :required="!row.unbounded" data-testid="bucket-max" :aria-invalid="Boolean(validation)" /></label>
              </div>
              <div class="flex flex-wrap items-center justify-between gap-3">
                <label class="flex items-start gap-2 text-sm"><input v-model="row.unbounded" type="checkbox" class="mt-1" data-testid="bucket-unbounded" />{{ t(`${p}.unbounded`) }}</label>
                <button type="button" class="btn btn-secondary text-sm" :aria-label="t(`${p}.removeNamed`, { name: row.name || index + 1 })" @click="rows.splice(index, 1)">{{ t(`${p}.remove`) }}</button>
              </div>
            </div>
            <p v-if="validation" role="alert" class="text-sm text-amber-800 dark:text-amber-300" data-testid="procurement-validation">{{ t(`${p}.${validation}`) }}</p>
            <div class="flex flex-wrap gap-2">
              <button type="button" class="btn btn-secondary" :disabled="rows.length >= 64" data-testid="bucket-add" @click="add">{{ t(`${p}.add`) }}</button>
              <button type="submit" class="btn btn-primary" :disabled="!dirty || Boolean(validation) || conflict" data-testid="catalog-save">{{ t(`${p}.save`) }}</button>
            </div>
          </fieldset>
        </form>
        <div v-if="conflict" role="alert" class="space-y-3 rounded-lg bg-amber-50 p-3 text-sm text-amber-900 dark:bg-amber-900/20 dark:text-amber-200" data-testid="catalog-conflict">
          <p>{{ t(`${p}.conflict`) }}</p>
          <p v-if="latest">{{ t(`${p}.revision`, { revision: latest.catalog.revision }) }}</p>
          <ul v-if="latest" class="space-y-1"><li v-for="bucket in latest.catalog.buckets" :key="bucket.code" class="break-words">{{ bucket.code }} · {{ bucket.name }} [{{ bucket.min_rate ?? '0' }}, {{ bucket.max_rate ?? '∞' }})</li></ul>
          <p v-if="latest && !latest.catalog.buckets.length">{{ t(`${p}.empty`) }}</p>
          <div class="flex flex-wrap gap-2">
            <button type="button" class="btn btn-secondary" :disabled="busy" data-testid="catalog-read-latest" @click="readLatest">{{ t(`${p}.loadLatest`) }}</button>
            <button v-if="latest" type="button" class="btn btn-secondary" :disabled="busy" data-testid="catalog-review" @click="review">{{ t(`${p}.review`) }}</button>
          </div>
        </div>
        <p v-if="success" role="status" class="text-sm text-green-700 dark:text-green-400">{{ t(`${p}.saved`) }}</p>
        </template>
        <component :is="previewOnly ? 'div' : 'form'" class="min-w-0 space-y-3 border-t border-gray-200 pt-4 dark:border-dark-600" @submit.prevent="preview" @keydown.enter="handlePreviewEnter">
          <fieldset :disabled="busy || dirty || conflict || disabled || draftInvalid" class="min-w-0 space-y-3">
            <legend class="mb-2 text-sm font-medium">{{ t(`${p}.preview`) }}</legend>
            <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.previewHint`) }}</p>
            <p v-if="dirty || conflict" class="text-sm text-amber-800 dark:text-amber-300">{{ t(`${p}.saveBeforePreview`) }}</p>
            <div class="grid min-w-0 gap-3 sm:grid-cols-2 lg:grid-cols-3">
              <label class="min-w-0 text-sm">{{ t(`${p}.product`) }}<input v-model="probe.product" inputmode="numeric" maxlength="16" class="input mt-1 w-full" data-testid="procurement-product" aria-describedby="procurement-product-hint" :aria-invalid="Number.isNaN(productID)" :disabled="previewOnly" /></label>
              <label class="min-w-0 text-sm">{{ t(`${p}.saleUser`) }}<input v-model="probe.saleUser" inputmode="numeric" maxlength="16" class="input mt-1 w-full" data-testid="procurement-sale-user" :aria-invalid="Number.isNaN(saleUserID)" /><span class="mt-1 block text-xs text-gray-500">{{ t(`${p}.saleUserHint`) }}</span></label>
              <label class="min-w-0 text-sm">{{ t('upstreamOps.account') }}<input v-model.number="probe.account" type="number" min="1" step="1" class="input mt-1 w-full" required data-testid="procurement-account" /></label>
              <label class="min-w-0 text-sm">{{ t('upstreamOps.public') }}<input v-model="probe.publicModel" class="input mt-1 w-full" maxlength="200" required data-testid="procurement-public-model" /></label>
              <label class="min-w-0 text-sm">{{ t(`${p}.wireModel`) }}<input v-model="probe.model" class="input mt-1 w-full" maxlength="200" required data-testid="procurement-wire-model" /></label>
              <label class="min-w-0 text-sm">{{ t(`${p}.protocol`) }}<select v-model="probe.protocol" class="input mt-1 w-full" data-testid="procurement-protocol"><option value="responses_http">Responses HTTP</option><option value="responses_ws_v2">Responses WS v2</option><option value="chat_http">Chat Completions</option></select></label>
              <label class="min-w-0 text-sm">{{ t(`${p}.tier`) }}<input v-model="probe.tier" class="input mt-1 w-full" maxlength="64" required data-testid="procurement-tier" /></label>
              <label class="min-w-0 text-sm">{{ t(`${p}.effort`) }}<input v-model="probe.effort" class="input mt-1 w-full" maxlength="64" required data-testid="procurement-effort" /></label>
              <label v-if="responses" class="min-w-0 text-sm">{{ t('admin.accounts.upstreamBilling.manualApplicability.capability') }}<select v-model="probe.capability" class="input mt-1 w-full" data-testid="procurement-capability"><option value="text">{{ t('admin.accounts.upstreamBilling.manualApplicability.capabilityText') }}</option><option value="client_function">{{ t('admin.accounts.upstreamBilling.manualApplicability.capabilityFunctions') }}</option></select></label>
              <label v-if="responses" class="min-w-0 text-sm">{{ t(`${p}.summary`) }}<select v-model="probe.summary" class="input mt-1 w-full"><option value="">{{ t(`${p}.unspecified`) }}</option><option v-for="value in ['none','auto','concise','detailed']" :key="value" :value="value">{{ value }}</option></select></label>
              <label v-if="responses" class="min-w-0 text-sm">{{ t(`${p}.verbosity`) }}<select v-model="probe.verbosity" class="input mt-1 w-full" data-testid="procurement-verbosity"><option value="">{{ t(`${p}.unspecified`) }}</option><option v-for="value in ['low','medium','high']" :key="value" :value="value">{{ value }}</option></select></label>
            </div>
            <p id="procurement-product-hint" class="text-xs leading-5 text-gray-500">{{ t(`${p}.${previewOnly ? 'draftProductHint' : 'productHint'}`) }}</p>
            <div class="flex flex-wrap gap-4 text-sm">
              <label class="flex items-start gap-2"><input v-model="probe.candidate" type="checkbox" class="mt-1" :disabled="previewOnly || productID === undefined || Number.isNaN(productID)" data-testid="procurement-candidate" />{{ t(`${p}.${previewOnly ? 'draftCandidate' : 'candidateMode'}`) }}</label>
              <label class="flex items-start gap-2"><input v-model="probe.stream" type="checkbox" class="mt-1" :disabled="probe.protocol === 'responses_ws_v2'" />{{ t(`${p}.stream`) }}</label>
              <label v-if="responses" class="flex items-start gap-2"><input v-model="probe.encrypted" type="checkbox" class="mt-1" />{{ t(`${p}.encrypted`) }}</label>
            </div>
            <button :type="previewOnly ? 'button' : 'submit'" class="btn btn-secondary" :disabled="!validProbe" data-testid="catalog-preview" @click="previewOnly && preview()">{{ t(`${p}.previewAction`) }}</button>
          </fieldset>
        </component>
        <section v-if="result" aria-live="polite" class="min-w-0 space-y-3 rounded-lg bg-gray-50 p-3 dark:bg-dark-800" data-testid="catalog-preview-result">
          <p v-if="result.policy_draft" class="break-words rounded-lg bg-amber-50 p-3 text-sm text-amber-900 dark:bg-amber-900/20 dark:text-amber-200" data-testid="policy-draft-result">{{ t(`${p}.draftResult`, { from: result.policy_draft.based_on_revision, to: result.policy_draft.policy.revision }) }} · {{ t(`${p}.${result.policy_draft.profit_draft ? result.policy_draft.profit_control_enabled ? 'draftProfitGateOn' : 'draftProfitGateOff' : result.policy_draft.profit_control_enabled ? 'draftGateOn' : 'draftGateOff'}`) }}</p>
          <p v-if="result.policy_draft?.profit_draft" class="break-words text-sm" data-testid="profit-draft-values">{{ t(`${p}.draftProfitValues`, { rate: result.policy_draft.profit_draft.rate_multiplier, margin: result.policy_draft.profit_draft.profit_min_margin.toLocaleString(undefined, { style: 'percent', maximumFractionDigits: 2 }), buffer: result.policy_draft.profit_draft.profit_safety_buffer.toLocaleString(undefined, { style: 'percent', maximumFractionDigits: 2 }) }) }}</p>
          <p class="break-words text-xs text-gray-500">{{ t(`${p}.revision`, { revision: result.catalog.revision }) }} · {{ result.observed_at }}</p>
          <div v-for="(item, index) in result.results" :key="index" class="min-w-0 space-y-2">
            <span class="inline-block max-w-full break-words rounded-full px-3 py-1 text-sm" :class="item.state === 'classified' ? 'bg-green-100 text-green-900 dark:bg-green-900/30 dark:text-green-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'" data-testid="catalog-preview-state">{{ t(`${p}.states.${knownState(item.state)}`) }}</span>
            <p class="break-words text-sm">#{{ item.account_id }} · {{ item.public_model }} → {{ item.scope.model }} · {{ item.scope.protocol }} · {{ item.scope.service_tier }} · {{ item.scope.reasoning_effort }}</p>
            <dl class="grid gap-3 text-sm sm:grid-cols-2">
              <div><dt class="text-gray-500">{{ t(`${p}.effectiveRate`) }}</dt><dd class="break-all font-medium">{{ item.effective_rate ?? t('upstreamOps.unknown') }}</dd></div>
              <div><dt class="text-gray-500">{{ t(`${p}.rateSource`) }}</dt><dd>{{ t(`${p}.sources.${item.rate_source === 'manual' || item.rate_source === 'upstream_probe_sync' ? item.rate_source : 'unknown'}`) }}</dd></div>
              <div><dt class="text-gray-500">{{ t(`${p}.bucket`) }}</dt><dd class="break-words">{{ item.bucket ? `${item.bucket.code} · ${item.bucket.name} [${item.bucket.min_rate ?? '0'}, ${item.bucket.max_rate ?? '∞'})` : t('upstreamOps.unknown') }}</dd></div>
              <div><dt class="text-gray-500">{{ t(`${p}.applicability`) }}</dt><dd>{{ item.applicability === 'covered' ? t(`${p}.covered`) : t('upstreamOps.unknown') }}</dd></div>
            </dl>
            <p v-if="item.reason" class="break-all font-mono text-xs">{{ item.reason }}</p>
            <ProcurementScopeObservations :item="item" :observed-now="observedNow" />
            <div v-if="item.product_procurement" class="min-w-0 space-y-2 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="product-procurement">
              <p class="break-words text-sm font-medium">{{ t(`${p}.productResult`, { id: item.product_procurement.group_id, revision: item.product_procurement.policy_revision }) }}</p>
              <div v-if="item.product_procurement.candidate" class="space-y-1 rounded-lg border border-amber-200 p-2 text-sm dark:border-amber-800" data-testid="product-candidate">
                <p>{{ t(`${p}.${item.product_procurement.candidate.in_product ? 'candidateAssociated' : 'candidateNotAssociated'}`) }}</p>
                <p>{{ t(`${p}.candidateSourceStates.${candidateSourceState(item.product_procurement.candidate)}`) }}</p>
                <p class="text-xs leading-5">{{ t(`${p}.candidateBoundary`) }}</p>
              </div>
              <p v-if="item.product_procurement.catalog_revision !== undefined" class="text-xs text-gray-500">{{ t(`${p}.revision`, { revision: item.product_procurement.catalog_revision }) }}</p>
              <span class="inline-block max-w-full break-words rounded-full px-3 py-1 text-sm" :class="productPriceState(item) === 'constraints_passed' ? 'bg-green-100 text-green-900 dark:bg-green-900/30 dark:text-green-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'" data-testid="product-procurement-state">{{ t(`${p}.productStates.${productPriceState(item)}`) }}</span>
              <p class="break-all text-xs" data-testid="product-price-validity">{{ t(`${p}.priceSnapshotBoundary`) }} {{ item.product_procurement.price_valid_until ?? t('upstreamOps.unknown') }}</p>
              <ProcurementEvaluatedGates :item="item" :observed-now="observedNow" />
              <p class="break-words text-sm" data-testid="product-account-controls">{{ t(`${p}.accountControlsTitle`) }}: {{ t(`${p}.accountControlsStates.${accountControlsState(item)}`) }}</p>
              <p class="break-words text-sm" data-testid="product-account-controls-reason">{{ t(`${p}.accountControlsReasons.${accountControlsReason(item)}`) }}</p>
              <p v-if="item.product_procurement.account_controls?.valid_until" class="break-all text-xs">{{ t(`${p}.qualityValidUntil`) }}: {{ item.product_procurement.account_controls.valid_until }}</p>
              <p class="break-words text-sm" data-testid="product-answer-quality">{{ t(`${p}.answerQualityTitle`) }}: {{ t(`${p}.answerQualityStates.${productEvidenceState(item.product_procurement.answer_quality, item.quality_evidence)}`) }}</p>
              <p class="break-words text-sm" data-testid="product-availability">{{ t(`${p}.availabilityGateTitle`) }}: {{ t(`${p}.availabilityGateStates.${productEvidenceState(item.product_procurement.availability, item.availability_evidence)}`) }}</p>
              <dl class="grid gap-3 text-sm sm:grid-cols-2">
                <div><dt class="text-gray-500">{{ t(`${p}.${item.product_procurement.sale_user_id ? 'productUserSale' : 'productSale'}`) }}</dt><dd>{{ item.product_procurement.default_d }}</dd></div>
                <div><dt class="text-gray-500">{{ t(`${p}.productThreshold`) }}</dt><dd>{{ item.product_procurement.threshold }}</dd></div>
              </dl>
              <details class="min-w-0 text-sm" data-testid="product-component-price">
                <summary class="cursor-pointer font-medium">{{ t(`${p}.componentPrice.title`) }} · {{ t(`${p}.componentPrice.states.${!item.product_procurement.component_price || evidenceExpired(item.product_procurement.component_price) ? 'unknown' : item.product_procurement.component_price.state}`) }}</summary>
                <div class="mt-2 space-y-2">
                  <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.componentPrice.${item.product_procurement.sale_user_id ? item.product_procurement.component_price?.version === 2 ? 'userEnvelopeScope' : 'userScope' : item.product_procurement.component_price?.version === 2 ? 'envelopeScope' : 'scope'}`) }}</p>
                  <template v-if="item.product_procurement.component_price">
                    <p>{{ t(`${p}.componentPrice.reasons.${evidenceExpired(item.product_procurement.component_price) ? 'price_expired' : item.product_procurement.component_price.reason}`) }}</p>
                    <template v-if="!evidenceExpired(item.product_procurement.component_price)">
                      <p v-if="item.product_procurement.component_price.billing_model" class="break-all">{{ t(`${p}.componentPrice.model`) }} {{ item.product_procurement.component_price.billing_model }}</p>
                      <p v-if="item.product_procurement.component_price.coverage" data-testid="product-component-coverage">{{ t(`${p}.componentPrice.coverage`, { count: item.product_procurement.component_price.coverage.context_bands }) }}</p>
                      <dl class="space-y-2"><div v-for="component in item.product_procurement.component_price.components" :key="component.code" class="break-words" data-testid="product-component-row">
                        <dt class="font-medium">{{ t(`upstreamOps.sources.unitQuote.components.${component.code}`) }} · {{ t(`${p}.componentPrice.rowStates.${component.state}`) }}</dt>
                        <dd>{{ t(`${p}.componentPrice.purchase`) }} {{ component.purchase ?? t('upstreamOps.unknown') }}</dd>
                        <dd>{{ t(`${p}.componentPrice.${item.product_procurement.component_price.version === 2 ? 'minimumSale' : 'sale'}`) }} {{ component.sale ?? t('upstreamOps.unknown') }}</dd>
                        <dd>{{ t(`${p}.componentPrice.limit`) }} {{ component.limit ?? t('upstreamOps.unknown') }}</dd>
                        <dd v-if="component.witness" data-testid="product-component-witness">{{ t(`${p}.componentPrice.witness`, { context: component.witness.context_tokens }) }} · {{ t(`${p}.componentPrice.cacheModes.${component.witness.cache_mode}`) }}</dd>
                      </div></dl>
                    </template>
                  </template>
                  <p v-else>{{ t(`${p}.componentPrice.reasons.not_returned`) }}</p>
                </div>
              </details>
              <p v-if="item.product_procurement.reason && !['candidate_sources_unconfirmed', 'candidate_source_not_approved'].includes(item.product_procurement.reason)" class="break-all font-mono text-xs">{{ item.product_procurement.reason === 'rejected_procurement_bucket' ? t(`${p}.bucketRejected`) : item.product_procurement.reason === 'rejected_procurement_catalog_unavailable' ? t(`${p}.catalogUnavailable`) : item.product_procurement.reason }}</p>
              <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.${item.product_procurement.sale_user_id ? 'productUserBasis' : 'productDefaultBasis'}`, { user: item.product_procurement.sale_user_id }) }}</p>
            </div>
          </div>
          <p class="text-sm leading-6 text-amber-800 dark:text-amber-300">{{ t(`${p}.notQualified`) }}</p>
        </section>
      </template>
    </div>
  </details>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useObservationClock } from '@/composables/useObservationClock'
import { readProcurementCatalog, saveProcurementCatalog, previewProcurementScopes, type ProcurementCatalog, type ProcurementCatalogSnapshot, type ProcurementRequestScope, type ProcurementPreview, type ProcurementProfitDraft } from '@/api/admin/procurementCatalog'
import { validProcurementSnapshot, validateProcurementCatalog } from '@/utils/procurementCatalog'
import { cloneProcurementPolicy, procurementPolicyCommand, validateProcurementPolicy, validProcurementProfitDraft } from '@/utils/procurementPolicy'
import type { GroupProcurementPolicy } from '@/types'
import { validAvailabilityEvidence, validQualityEvidence, validProcurementComponentPrice, validAccountControls, validEvaluatedGates, validPriceSnapshot, validCandidate, validProcurementQualification } from '@/utils/procurementScopeEvidence'
import ProcurementScopeObservations from './ProcurementScopeObservations.vue'
import ProcurementEvaluatedGates from './ProcurementEvaluatedGates.vue'

const props = withDefaults(defineProps<{ previewOnly?: boolean; productGroupId?: number; policyDraft?: GroupProcurementPolicy | null; profitDraft?: ProcurementProfitDraft; disabled?: boolean }>(), { previewOnly: false, disabled: false })
const emit = defineEmits<{ policyConflict: [] }>()
const { t } = useI18n(), p = 'upstreamOps.procurement'
const { observedNow, observe, clear: clearClock } = useObservationClock()
const saved = ref<ProcurementCatalogSnapshot | null>(null), latest = ref<ProcurementCatalogSnapshot | null>(null)
const busy = ref(false), error = ref(''), conflict = ref(false), success = ref(false), result = ref<ProcurementPreview | null>(null)
let rowKey = 0, alive = true, generation = 0
const controller = new AbortController()
const rows = ref<Array<{ key: number; code: string; name: string; min: string; max: string; unbounded: boolean }>>([])
const probe = ref({ product: '', saleUser: '', candidate: false, account: 0, publicModel: '', model: '', protocol: 'responses_http', tier: 'unspecified', effort: 'unspecified', stream: false, summary: '', verbosity: '', encrypted: false, capability: 'text' })
const productID = computed(() => probe.value.product.trim() === '' ? undefined : /^[1-9]\d*$/.test(probe.value.product.trim()) && Number.isSafeInteger(Number(probe.value.product)) ? Number(probe.value.product) : NaN)
const saleUserID = computed(() => probe.value.saleUser.trim() === '' ? undefined : /^[1-9]\d*$/.test(probe.value.saleUser.trim()) && Number.isSafeInteger(Number(probe.value.saleUser)) ? Number(probe.value.saleUser) : NaN)
watch(productID, id => { if (id === undefined || Number.isNaN(id)) probe.value.candidate = false }, { flush: 'sync' })
const responses = computed(() => probe.value.protocol !== 'chat_http')
const candidate = computed<ProcurementCatalog>(() => ({ version: 1, revision: saved.value?.catalog.revision ?? 0, buckets: rows.value.map(row => ({ code: row.code, name: row.name, min_rate: row.min === '' ? null : row.min, max_rate: row.unbounded ? null : row.max })) }))
const validation = computed(() => validateProcurementCatalog(candidate.value))
const dirty = computed(() => Boolean(saved.value) && JSON.stringify(candidate.value) !== JSON.stringify(saved.value?.catalog))
const draftInvalid = computed(() => props.previewOnly && (!props.policyDraft || Boolean(validateProcurementPolicy(props.policyDraft)) || !Number.isSafeInteger(props.productGroupId) || props.productGroupId! < 1 || props.profitDraft !== undefined && !validProcurementProfitDraft(props.profitDraft)))
const validProbe = computed(() => !props.disabled && !draftInvalid.value && (!probe.value.candidate && saleUserID.value === undefined || productID.value !== undefined) && !Number.isNaN(saleUserID.value) && !Number.isNaN(productID.value) && Number.isSafeInteger(probe.value.account) && probe.value.account > 0 && probe.value.publicModel.trim() !== '' && probe.value.model.trim() !== '' && probe.value.tier !== '' && probe.value.effort !== '')
watch([rows, probe], () => { generation++; result.value = null; success.value = false }, { deep: true, flush: 'sync' })
watch(() => [props.productGroupId, props.policyDraft, props.profitDraft, props.disabled], () => {
  if (!props.previewOnly) return
  generation++; result.value = null; error.value = ''
  probe.value.product = String(props.productGroupId ?? '')
  probe.value.candidate = true
}, { deep: true, immediate: true, flush: 'sync' })
function handlePreviewEnter(event: KeyboardEvent) {
  if (!props.previewOnly) return
  event.preventDefault(); event.stopPropagation(); void preview()
}
function accept(next: ProcurementCatalogSnapshot) {
  if (!validProcurementSnapshot(next)) throw new Error('unsupported catalog response')
  return next
}
function adopt(next: ProcurementCatalogSnapshot) {
  saved.value = next
  rows.value = next.catalog.buckets.map(b => ({ key: ++rowKey, code: b.code, name: b.name, min: b.min_rate ?? '', max: b.max_rate ?? '', unbounded: b.max_rate === null }))
  conflict.value = false; latest.value = null; result.value = null
}
async function load() {
  if (busy.value) return
  busy.value = true; error.value = ''; result.value = null; success.value = false
  try { const next = accept(await readProcurementCatalog(controller.signal)); if (alive) adopt(next) }
  catch { if (alive) error.value = 'readFailed' }
  finally { if (alive) busy.value = false }
}
function toggle(event: Event) { if ((event.target as HTMLDetailsElement).open && !saved.value) void load() }
function add() { rows.value.push({ key: ++rowKey, code: '', name: '', min: '', max: '', unbounded: false }) }
async function readLatest() {
  if (busy.value) return
  busy.value = true; error.value = ''; latest.value = null; result.value = null
  try { const next = accept(await readProcurementCatalog(controller.signal)); if (alive) latest.value = next }
  catch { if (alive) error.value = 'readFailed' }
  finally { if (alive) busy.value = false }
}
function review() {
  if (!latest.value || busy.value) return
  saved.value = latest.value; latest.value = null; conflict.value = false; result.value = null; error.value = ''
}
async function save() {
  if (props.previewOnly || busy.value || !dirty.value || validation.value || conflict.value) return
  busy.value = true; error.value = ''; success.value = false; result.value = null
  try {
    const next = accept(await saveProcurementCatalog(candidate.value, controller.signal))
    if (alive) { adopt(next); success.value = true }
  } catch (e) {
    if (!alive) return
    const detail = e as { status?: number; reason?: string }
    if (detail.status === 409 && detail.reason === 'PROCUREMENT_CATALOG_CONFLICT') { conflict.value = true; latest.value = null }
    else error.value = 'saveFailed'
  } finally { if (alive) busy.value = false }
}
async function preview() {
  if (busy.value || dirty.value || conflict.value || !validProbe.value || !saved.value) return
  const options = responses.value ? { reasoning_summary: probe.value.summary || undefined, text_verbosity: probe.value.verbosity || undefined, include_encrypted_content: probe.value.encrypted || undefined } : {}
  const capability = responses.value ? probe.value.capability : 'text'
  const request: ProcurementRequestScope = { account_id: probe.value.account, public_model: probe.value.publicModel, scope: {
    version: capability === 'client_function' ? 5 : options.text_verbosity ? 4 : options.reasoning_summary || options.include_encrypted_content ? 3 : 2,
    model: probe.value.model, protocol: probe.value.protocol, stream: probe.value.protocol === 'responses_ws_v2' || probe.value.stream,
    service_tier: probe.value.tier, reasoning_effort: probe.value.effort, capability, ...options
  } }
  const id = generation
  const product = productID.value, saleUser = saleUserID.value, evaluateCandidate = probe.value.candidate
  const draft = props.previewOnly && props.policyDraft ? cloneProcurementPolicy(props.policyDraft) : undefined
  const profit = draft && props.profitDraft ? { ...props.profitDraft } : undefined
  busy.value = true; error.value = ''; result.value = null; clearClock()
  const started = performance.now()
  try {
    const next = await previewProcurementScopes({ requests: [request], ...(product === undefined ? {} : { product_group_id: product }), ...(saleUser === undefined ? {} : { sale_user_id: saleUser }), ...(evaluateCandidate ? { evaluate_candidate: true } : {}), ...(draft ? { policy_draft: draft } : {}), ...(profit ? { profit_draft: profit } : {}) }, controller.signal)
    if (!validProcurementSnapshot(next) || next.catalog.revision !== saved.value.catalog.revision || !Number.isFinite(Date.parse(next.observed_at)) || !Array.isArray(next.results) || next.results.length !== 1 ||
      next.results[0]?.account_id !== request.account_id || next.results[0]?.public_model !== request.public_model || !next.results[0]?.scope ||
      !Object.entries(request.scope).every(([key, value]) => next.results[0]!.scope[key as keyof ProcurementRequestScope['scope']] === value) || !validProcurementQualification(next.results[0]!, next.observed_at)) throw new Error('unknown preview response')
    const projection = next.results[0]!.product_procurement
    if (draft) {
      const simulation = next.policy_draft, prepared = { ...draft, revision: draft.revision + 1 }
      if (!simulation || Object.keys(simulation).sort().join(',') !== (profit ? 'based_on_revision,other_settings,policy,profit_control_enabled,profit_draft,version' : 'based_on_revision,other_settings,policy,profit_control_enabled,version') ||
        simulation.version !== (profit ? 2 : 1) || simulation.based_on_revision !== draft.revision || simulation.other_settings !== (profit ? 'saved_except_profit' : 'saved_product') || typeof simulation.profit_control_enabled !== 'boolean' ||
        !simulation.policy || validateProcurementPolicy(simulation.policy) || procurementPolicyCommand(prepared, simulation.policy) !== undefined ||
        Object.keys(simulation.policy).sort().join(',') !== Object.keys(prepared).filter(k => prepared[k as keyof GroupProcurementPolicy] !== undefined).sort().join(',') || projection?.policy_revision !== prepared.revision ||
        profit && (!validProcurementProfitDraft(simulation.profit_draft) || Object.entries(profit).some(([key, value]) => simulation.profit_draft![key as keyof ProcurementProfitDraft] !== value) || simulation.profit_control_enabled !== profit.profit_control_enabled) ||
        projection.answer_quality?.required !== (prepared.quality === 'current_answer') || projection.availability?.required !== (prepared.availability === 'current_state') || (prepared.model_behavior === 'answer_fingerprint' ? projection.model_behavior?.required !== true : projection.model_behavior !== undefined) || (prepared.cache?.mode === 'current_probe' ? !projection.cache || Object.entries(prepared.cache).some(([key, value]) => projection.cache!.requirement[key as keyof typeof prepared.cache] !== value) || projection.evaluated_gates?.version !== (prepared.model_behavior === 'answer_fingerprint' ? 11 : 9) : projection.cache !== undefined || !(prepared.model_behavior === 'answer_fingerprint' ? [7] : [4, 5]).includes(projection.evaluated_gates?.version ?? 0))) throw new Error('inconsistent policy simulation')
    } else if (next.policy_draft !== undefined) throw new Error('unexpected policy simulation')
    if (projection?.component_price !== undefined && !validProcurementComponentPrice(projection.component_price, next.observed_at)) throw new Error('unknown component price')
    if (projection?.component_price && !projection.component_price.basis.startsWith(saleUser === undefined ? 'group_default_' : 'user_group_')) throw new Error('wrong component sale basis')
    const quality = next.results[0]!.quality_evidence
    const availability = next.results[0]!.availability_evidence
    if (projection?.account_controls !== undefined && !validAccountControls(projection.account_controls, next.observed_at)) throw new Error('unknown account controls')
    if (quality !== undefined && !validQualityEvidence(quality, next.observed_at)) throw new Error('unknown quality evidence')
    if (availability !== undefined && !validAvailabilityEvidence(availability, next.observed_at)) throw new Error('unknown availability evidence')
    if (product === undefined ? projection !== undefined : !projection || projection.version !== (evaluateCandidate ? 2 : 1) || !validCandidate(projection, evaluateCandidate) || projection.group_id !== product || projection.price_basis !== (saleUser === undefined ? 'group_default' : 'user_group') || projection.sale_user_id !== saleUser ||
      projection.catalog_revision !== undefined && (projection.catalog_revision !== next.catalog.revision || !Number.isSafeInteger(projection.catalog_revision)) ||
      !Number.isSafeInteger(projection.policy_revision) || projection.policy_revision < 0 || !Number.isFinite(projection.default_d) || projection.default_d < 0 || !Number.isFinite(projection.threshold) || projection.threshold < 0 ||
      !['constraints_passed', 'blocked', 'disabled', 'product_inactive', 'not_associated', 'not_evaluated'].includes(projection.state) ||
      projection.state === 'constraints_passed' && projection.price_class !== 'admitted') throw new Error('unknown product projection')
    const answerGate = projection?.answer_quality
    if (answerGate !== undefined && (!answerGate || answerGate.version !== 1 || typeof answerGate.required !== 'boolean' ||
      !['not_required', 'pass', 'fail', 'unknown'].includes(answerGate.state) || answerGate.required === (answerGate.state === 'not_required') ||
      answerGate.required && answerGate.state !== 'unknown' && (!quality || quality.status !== answerGate.state))) throw new Error('unknown answer quality gate')
    const availabilityGate = projection?.availability
    if (availabilityGate !== undefined && (!availabilityGate || availabilityGate.version !== 1 || typeof availabilityGate.required !== 'boolean' ||
      !['not_required', 'pass', 'fail', 'unknown'].includes(availabilityGate.state) || availabilityGate.required === (availabilityGate.state === 'not_required') ||
      availabilityGate.required && availabilityGate.state !== 'unknown' && (!availability || availability.status !== availabilityGate.state))) throw new Error('unknown availability gate')
    if (projection && (projection.price_valid_until !== undefined || [3, 4, 5].includes(projection.evaluated_gates?.version ?? 0)) && !validPriceSnapshot(projection, next.observed_at)) throw new Error('unknown price deadline')
    if (!validEvaluatedGates(next.results[0]!, next.observed_at)) throw new Error('inconsistent evaluated product gates')
    if (alive && generation === id) {
      observe(next.observed_at, started)
      result.value = next
    }
  } catch (e) {
    if (alive && generation === id) {
      if (draft && (e as { status?: number })?.status === 409) { error.value = 'draftConflict'; emit('policyConflict') }
      else error.value = 'previewFailed'
    }
  }
  finally { if (alive) busy.value = false }
}
function candidateSourceState(candidate: { source_state: string }): string {
  return result.value && observedNow.value - Date.parse(result.value.observed_at) < 30000 ? candidate.source_state : 'unknown'
}
function knownState(value: string) { return ['classified','unclassified','scope_unconfirmed','rate_unavailable','account_unavailable','not_configured'].includes(value) ? value : 'unknown' }
function evidenceExpired(evidence?: { valid_until: string | null }) {
  return Boolean(evidence?.valid_until && Date.parse(evidence.valid_until) <= observedNow.value)
}
function productEvidenceState(gate?: { required: boolean; state: string }, evidence?: { valid_until: string | null }) {
  return gate?.required && evidenceExpired(evidence) ? 'unknown' : gate?.state ?? 'unknown'
}
function productPriceState(item: ProcurementPreview['results'][number]) {
  const product = item.product_procurement
  if (!product || ![3, 4, 5, 6, 7, 8, 9, 10, 11, 12].includes(product.evaluated_gates?.version ?? 0)) return 'unknown'
  if (['disabled', 'not_evaluated'].includes(product.state)) return product.state
  if (!product.price_valid_until) return 'unknown'
  return evidenceExpired({ valid_until: product.price_valid_until }) ? 'expired' : product.state
}
function accountControlsState(item: ProcurementPreview['results'][number]) {
  const controls = item.product_procurement?.account_controls
  return controls && !evidenceExpired(controls) ? controls.state : 'unknown'
}
function accountControlsReason(item: ProcurementPreview['results'][number]) {
  const controls = item.product_procurement?.account_controls
  return controls ? evidenceExpired(controls) ? 'expired' : controls.reason : 'not_checked'
}
onBeforeUnmount(() => { alive = false; controller.abort() })
</script>
