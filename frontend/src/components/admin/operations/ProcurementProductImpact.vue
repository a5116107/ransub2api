<template>
  <section ref="supplyReviewRoot" class="card min-w-0 space-y-4 p-4" aria-labelledby="product-impact-title" data-testid="product-impact">
    <header>
      <h2 id="product-impact-title" class="font-semibold">{{ t(`${p}.title`) }}</h2>
      <p class="mt-1 text-sm leading-6 text-gray-500">{{ t(`${p}.intro`) }}</p>
    </header>
    <section class="min-w-0 space-y-3" aria-labelledby="product-selection-title" data-testid="product-step-select">
      <h3 id="product-selection-title" class="font-medium">{{ t(`${p}.workflow.product`) }}</h3>
      <form class="space-y-3" @submit.prevent="!managementBusy && preview()">
        <div class="grid min-w-0 items-end gap-3 sm:grid-cols-[minmax(0,1fr)_auto]">
          <div class="min-w-0">
            <label for="impact-product" class="sr-only">{{ t(`${p}.product`) }}</label>
            <Select id="impact-product" v-model="productID" :options="options" @update:model-value="selectProduct" :disabled="recipeBusy" :aria-label="t(`${p}.product`)" :placeholder="t(`${p}.choose`)"
              :searchable="true" :remote="true" :loading="productsBusy" :empty-text="t(`${p}.noProducts`)" aria-describedby="impact-product-help"
              @open="openProducts" @search="loadProducts">
              <template #selected>{{ selected?.name || t(`${p}.choose`) }}</template>
            </Select>
          </div>
          <button type="submit" class="btn btn-primary" :disabled="busy || managementBusy || recipeBusy || !productID" data-testid="product-impact-preview">{{ t(`${p}.${busy ? 'loading' : 'workflow.readSources'}`) }}</button>
        </div>
      </form>
      <dl v-if="contract" class="grid min-w-0 grid-cols-2 gap-3 text-sm sm:grid-cols-3" data-testid="product-contract">
        <div><dt class="text-xs text-gray-500">{{ t(`${p}.workflow.vendor`) }}</dt><dd class="break-words">{{ platformLabel(contract.platform) }}</dd></div>
        <div><dt class="text-xs text-gray-500">{{ t(`${p}.workflow.${result ? 'checkedRate' : 'saleRate'}`) }}</dt><dd class="break-words tabular-nums">{{ formatRate(contract.rate) }}{{ contract.rate == null ? '' : '×' }}</dd></div>
        <div><dt class="text-xs text-gray-500">{{ t(`${p}.workflow.protection`) }}</dt><dd>{{ contract.protection == null ? t('upstreamOps.unknown') : t(`${p}.${contract.protection ? 'gateOn' : 'gateOff'}`) }}</dd></div>
      </dl>
      <details v-if="selected?.model_pricing?.length && contract?.platform === selected.platform" class="text-sm" data-testid="product-priced-models">
        <summary class="cursor-pointer">{{ t(`${p}.workflow.configuredPrices`) }}</summary>
        <ul class="mt-2 list-inside list-disc space-y-1">
          <li v-for="(row, index) in selected.model_pricing" :key="row.id ?? index" class="break-words">{{ row.models.join(', ') }} · {{ t(`${p}.workflow.priceTiers`, { fast: formatRate(row.fast_multiplier), ultrafast: formatRate(row.ultrafast_multiplier), flex: formatRate(row.flex_multiplier) }) }}</li>
        </ul>
      </details>
      <p v-if="contract?.status === 'inactive'" class="text-sm text-amber-800 dark:text-amber-300">{{ t(`${p}.inactive`) }}</p>
      <p id="impact-product-help" class="text-xs text-gray-500">{{ t(`${p}.readOnly`) }}</p>
      <p v-if="productsTotal > products.length" class="text-xs text-gray-500">{{ t(`${p}.searchMore`, { count: products.length, total: productsTotal }) }}</p>
      <div v-if="productsError" class="flex flex-wrap items-center gap-2 text-sm" role="alert">
        <span class="text-red-600 dark:text-red-400">{{ t(`${p}.productsFailed`) }}</span>
        <button type="button" class="btn btn-secondary" :disabled="productsBusy" @click="loadProducts(lastSearch)">{{ t(`${p}.retry`) }}</button>
      </div>
      <p v-if="loadedProducts && !productsBusy && !productsError && !products.length" class="text-sm" role="status">{{ t(`${p}.noProducts`) }}</p>
      <div v-if="error" role="alert" class="space-y-2 text-sm text-red-600 dark:text-red-400" data-testid="product-impact-error">
        <p>{{ t(`${p}.${error}`) }}</p>
        <button type="button" class="btn btn-secondary" :disabled="busy || managementBusy || recipeBusy || !productID" @click="preview(lastPreviewPreset)">{{ t(`${p}.retry`) }}</button>
      </div>
    </section>
    <section v-if="result" class="min-w-0 space-y-3 border-t border-gray-200 pt-4 dark:border-dark-600" aria-labelledby="product-sources-title" data-testid="product-source-inventory">
      <h3 id="product-sources-title" class="font-medium">{{ t(`${p}.workflow.sources`) }}</h3>
      <p v-if="!sourceInventory" class="text-sm text-gray-500">{{ t(`${p}.review.sources.legacy`) }}</p>
      <template v-else>
        <p class="text-sm font-medium" data-testid="product-source-state">{{ t(`${p}.review.sources.states.${sourceInventory.state}`) }}</p>
        <p v-if="sourceInventory.state === 'approved_sources'" class="break-words text-sm tabular-nums" data-testid="product-source-counts">{{ t(`${p}.review.sources.counts`, { approved: sourceInventory.approved_accounts, unbound: sourceInventory.unbound_approved_accounts, bound: result.bound_accounts }) }}</p>
        <p v-if="sourceInventory.state === 'approved_sources' && sourceInventory.approved_accounts === 0" class="text-sm text-amber-800 dark:text-amber-300">{{ t(`${p}.review.sources.empty`) }}</p>
        <ul v-if="sourceInventory.groups.length" class="flex flex-wrap gap-2 text-xs" data-testid="product-source-groups">
          <li v-for="group in sourceInventory.groups" :key="group.id" class="min-w-0 max-w-full break-words rounded-lg bg-gray-50 px-2 py-1 dark:bg-dark-800">{{ group.name || t('upstreamOps.unknown') }} · #{{ group.id }} · {{ t(`${p}.review.sources.groupStates.${group.state}`) }}</li>
        </ul>
        <details v-if="sourceInventory.accounts.length" class="min-w-0 space-y-3" data-testid="product-source-details">
          <summary class="cursor-pointer text-sm font-medium">{{ t(`${p}.review.sources.details`) }}</summary>
          <ul class="grid min-w-0 gap-3 lg:grid-cols-2">
            <li v-for="account in sourceRows" :key="account.account_id" class="min-w-0 space-y-1 rounded-lg bg-gray-50 p-3 text-xs dark:bg-dark-800" data-testid="product-source-account">
              <p class="break-words text-sm font-medium"><a v-if="showAccounts" class="underline" :href="accountLocation(account.account_id, account.in_product ? productID : null)" :id="`impact-bound-${account.account_id}`" @click="journey.visit($event, account.account_id, account.in_product ? productID : null, { product: productID ?? undefined, detail: 'bound' })">{{ account.name }} · #{{ account.account_id }}</a><span v-else>{{ account.name }} · #{{ account.account_id }}</span></p>
              <p class="break-words">{{ t(`${p}.review.sources.${account.in_product ? 'bound' : 'unbound'}`) }} · {{ t(`${p}.review.sources.${account.in_approved_sources === null ? 'unconfirmed' : account.in_approved_sources ? 'approved' : 'outside'}`) }}</p>
              <p class="break-words text-gray-500">{{ t(`${p}.review.sources.nativeState`, { platform: account.platform, status: nativeStatus(account.status) }) }} · {{ t(`${p}.review.sources.${account.schedulable ? 'schedulingOn' : 'schedulingOff'}`) }}</p>
              <button v-if="account.in_product && result.report.platform === 'openai' && account.platform === 'openai'" type="button" class="text-sm text-primary-700 underline dark:text-primary-300" data-testid="price-for-account" @click="emit('checkPrice', result.report.group_id, account.account_id, account.name)">
                {{ t(`${p}.workflow.checkPrice`) }}<span class="sr-only"> {{ account.name }} #{{ account.account_id }}</span>
              </button>
              <label v-if="managementState && managementState.mode !== 'auto' && account.in_product && account.in_approved_sources === true" class="flex items-start gap-2 text-sm"><input v-model="selectedMemberships" type="checkbox" @change="membershipSelectionChanged" :value="account.account_id" :disabled="managementBusy" :data-testid="`management-select-${account.account_id}`" /><span>{{ t(`${p}.authorization.select`, { name: account.name }) }}</span></label>
            </li>
          </ul>
          <nav v-if="sourceInventory.accounts.length > pageSize" class="flex flex-wrap items-center gap-3 text-sm" :aria-label="t(`${p}.review.sources.pages`)">
            <button type="button" class="btn btn-secondary" :disabled="sourcePage <= 1" @click="sourcePage--">{{ t('upstreamOps.previous') }}</button>
            <span>{{ sourcePage }} / {{ Math.ceil(sourceInventory.accounts.length / pageSize) }}</span>
            <button type="button" class="btn btn-secondary" :disabled="sourcePage * pageSize >= sourceInventory.accounts.length" @click="sourcePage++">{{ t('upstreamOps.next') }}</button>
          </nav>
        </details>
        <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.review.sources.boundary`, { revision: sourceInventory.policy_revision }) }}</p>
      </template>
      <template v-if="activeSourceGroups.length">
        <label class="block text-sm">
          {{ t(`${p}.workflow.sourceGroup`) }}
          <select v-model="sourceGroupID" class="input mt-1 block w-full sm:max-w-sm" data-testid="product-source-group-select">
            <option value="">{{ t(`${p}.workflow.chooseSourceGroup`) }}</option>
            <option v-for="group in activeSourceGroups" :key="group.id" :value="group.id">{{ group.name || t('upstreamOps.unknown') }} · #{{ group.id }}</option>
          </select>
        </label>
        <ProcurementSourceInventory v-if="sourceScope" :scope="sourceScope" :scope-locked="managementBusy || recipeBusy" @scope-changed="refreshSavedScope" />
      </template>
      <a v-else-if="toolVisible('/admin/groups')" href="/admin/groups" class="block text-sm text-primary-700 underline dark:text-primary-300">{{ t(`${p}.workflow.editGroups`) }}</a>
      <button type="button" class="btn btn-primary" :disabled="busy || managementBusy || recipeBusy" data-testid="product-sources-next" @click="checkSupply">{{ t(`${p}.workflow.checkSupply`) }}</button>
    </section>
    <section v-if="productID" class="min-w-0 space-y-3 border-t border-gray-200 pt-4 dark:border-dark-600" :aria-labelledby="result ? 'management-authorization-title' : undefined" data-testid="management-authorization">
      <h3 v-if="result" id="management-authorization-title" ref="supplyHeading" tabindex="-1" class="font-medium">{{ t(`${p}.workflow.supply`) }}</h3>
      <div v-if="result && supplyRequested" class="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm">
        <p role="status" class="min-w-0 break-words font-medium" :class="supplyConclusion.key === 'available' ? 'text-primary-700 dark:text-primary-300' : 'text-amber-800 dark:text-amber-300'" data-testid="product-supply-conclusion">
          <span v-if="supplyConclusion.counts" class="tabular-nums">{{ t(`${p}.workflow.passed`, supplyConclusion.counts) }} · </span>{{ t(`${p}.workflow.${supplyConclusion.key}`) }}
        </p>
        <button v-if="supplyConclusion.gap" type="button" class="min-w-0 break-words py-1 text-left text-primary-700 underline dark:text-primary-300" data-testid="product-supply-inspect" @click="openSupplyScope(supplyConclusion.gap.scope_index)">
          {{ t(`${p}.workflow.inspect`, { model: supplyConclusion.gap.model, account: supplyConclusion.gap.accountID }) }}
        </button>
      </div>
      <details ref="managementDetails" class="min-w-0 space-y-3">
        <summary class="cursor-pointer text-sm font-medium">{{ t(`${p}.authorization.title`) }}</summary>
        <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.authorization.boundary`) }}</p>
        <p v-if="managementState" role="status" data-testid="management-state">{{ t(`${p}.authorization.modes.${managementState.mode}`) }} · {{ t(`${p}.authorization.counts`, { revision: managementState.revision, current: managementState.current_owned, retained: managementState.retained_owned, manual: managementState.manual_memberships }) }}</p>
        <p v-if="managementState && managementState.version >= 2" class="text-sm" :class="managementState.scope_state === 'invalid' ? 'text-amber-800 dark:text-amber-300' : 'text-gray-600 dark:text-gray-300'" data-testid="management-scope-state">{{ t(`${p}.authorization.scopeStates.${managementState.scope_state}`, { count: managementState.scopes?.length ?? 0 }) }}</p>
        <p v-if="!managementState" class="text-sm">{{ t(`${p}.authorization.unchecked`) }}</p>
        <div v-if="managementState?.mode === 'auto'" class="space-y-1 rounded-lg bg-blue-50 p-3 text-sm dark:bg-blue-900/20" data-testid="management-auto-result">
          <p>{{ t(`${p}.authorization.${managementState.version >= 4 ? 'discoveryScope' : 'autoScope'}`) }}</p>
          <p v-if="managementState.approved_source_group_ids" class="break-words" data-testid="management-approved-sources">{{ t(`${p}.authorization.discoveryGroups`, { groups: approvedSourceNames(managementState.approved_source_group_ids) }) }}</p>
          <template v-if="managementState.last_run">
            <p>{{ t(`${p}.authorization.autoRun.${managementState.last_run.state}`) }} · {{ formatDateTime(managementState.last_run.at) }}</p>
            <p v-if="managementState.last_run.state === 'applied'">{{ t(`${p}.authorization.autoCounts`, managementState.last_run) }}</p>
            <p v-if="managementClock - Date.parse(managementState.last_run.at) > 120000" class="text-amber-800 dark:text-amber-300">{{ t(`${p}.authorization.autoStale`) }}</p>
          </template>
          <p v-else>{{ t(`${p}.authorization.autoWaiting`) }}</p>
        </div>
        <p v-if="managementError" role="alert" class="text-sm text-amber-800 dark:text-amber-300" data-testid="management-error">{{ t(`${p}.authorization.${managementError}`) }}</p>
        <p v-if="managementSaved" role="status" class="text-sm text-primary-700 dark:text-primary-300" data-testid="management-saved">{{ t(`${p}.authorization.${managementSaved}`) }}</p>
        <div class="flex flex-wrap items-center gap-2">
          <button type="button" class="btn btn-secondary" :disabled="managementBusy || recipeBusy" data-testid="management-refresh" @click="managementAction('read')">{{ t(`${p}.authorization.${managementBusy ? 'loading' : 'refresh'}`) }}</button>
          <button v-if="managementState?.version === 2 && managementState.scope_state === 'saved'" type="button" class="btn btn-secondary" :disabled="busy || managementBusy || recipeBusy" data-testid="management-prepare-auto" @click="managementAction('prepareAuto')">{{ t(`${p}.authorization.prepareAuto`) }}</button>
          <button v-if="managementState?.version === 2 && managementState.scope_state === 'saved'" type="button" class="btn btn-secondary" :disabled="busy || managementBusy || recipeBusy" data-testid="management-prepare-sources" @click="managementAction('prepareSources')">{{ t(`${p}.authorization.prepareSources`) }}</button>
          <button v-if="managementState?.mode !== 'auto'" type="button" class="btn btn-secondary" :disabled="busy || managementBusy || recipeBusy || !managementState || !selectedMemberships.length" data-testid="management-preview" @click="managementAction('preview')">{{ t(`${p}.authorization.preview`, { count: selectedMemberships.length }) }}</button>
          <button v-if="managementState && managementState.version >= 2 && managementState.scope_state === 'saved'" type="button" class="btn btn-secondary" :disabled="busy || managementBusy || recipeBusy" data-testid="management-reconcile" @click="managementAction('reconcile')">{{ t(`${p}.authorization.reconciliation.refresh`) }}</button>
          <button v-if="managementState?.version === 2 && managementState.scope_state === 'saved'" type="button" class="btn btn-secondary" :disabled="busy || managementBusy || recipeBusy" data-testid="management-prepare-reconcile" @click="managementAction('prepareReconcile')">{{ t(`${p}.authorization.reconciliation.prepare`) }}</button>
          <button v-if="managementState && ['review', 'auto'].includes(managementState.mode)" type="button" class="btn btn-secondary" :disabled="busy || managementBusy || recipeBusy" data-testid="management-manual" @click="managementAction('manual')">{{ t(`${p}.authorization.manual`) }}</button>
        </div>
        <section v-if="managementReconciliation" class="min-w-0 space-y-3 rounded-lg bg-gray-50 p-3 dark:bg-dark-800" aria-labelledby="management-reconciliation-title" data-testid="management-reconciliation">
          <h4 id="management-reconciliation-title" class="font-medium">{{ t(`${p}.authorization.reconciliation.${automaticReview ? 'autoTitle' : 'title'}`) }}</h4>
          <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.authorization.reconciliation.${managementReconciliation.approved_source_group_ids ? 'discoveryBoundary' : managementReconciliation.version === 5 || managementState?.mode === 'auto' ? 'autoBoundary' : managementReconciliation.version === 4 ? 'executionBoundary' : 'boundary'}`) }}</p>
          <p v-if="managementReconciliation.approved_source_group_ids" class="break-words text-sm" data-testid="management-discovery-groups">{{ t(`${p}.authorization.discoveryGroups`, { groups: approvedSourceNames(managementReconciliation.approved_source_group_ids) }) }}</p>
          <p v-if="managementReconciliation.version === 7 || managementState?.version === 5" class="text-xs text-gray-500" data-testid="management-expanded-capacity">{{ t(`${p}.authorization.reconciliation.expandedCapacity`) }}</p>
          <p v-if="reconciliationExpired" role="status" class="text-sm text-amber-800 dark:text-amber-300" data-testid="management-reconciliation-expired">{{ t(`${p}.authorization.reconciliation.expired`) }}</p>
          <template v-else>
            <section v-if="managementReconciliation.current_supply" class="space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="management-current-supply">
              <h5 class="font-medium">{{ t(`${p}.authorization.supply.title`) }}</h5>
              <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t(`${p}.authorization.supply.policy`) }}</p>
              <dl v-if="supplyLines && currentSupply?.state === 'observed'" class="grid min-w-0 grid-cols-2 gap-2 lg:grid-cols-5" data-testid="supply-line-card">
                <div v-for="[key, value] in supplyLineCard" :key="key" class="min-w-0 rounded-lg border border-gray-200 p-2 dark:border-dark-600">
                  <dt class="break-words text-xs text-gray-500 dark:text-gray-400">{{ t(`${p}.authorization.supply.card.${key}`) }}</dt>
                  <dd class="break-words" :class="value === null ? 'text-sm font-medium' : 'text-lg font-semibold tabular-nums'" :data-testid="`supply-line-card-${key}`">{{ value ?? t(`${p}.authorization.supply.card.pending`) }}</dd>
                </div>
              </dl>
              <table v-if="supplyScopeRows.length" class="block w-full min-w-0 overflow-x-auto text-sm md:table" data-testid="supply-scope-table">
                <caption class="mb-2 block w-full text-left font-medium md:table-caption">{{ t(`${p}.authorization.supply.table.title`) }}</caption>
                <thead class="sr-only md:not-sr-only"><tr><th scope="col" class="text-left">{{ t(`${p}.authorization.supply.table.scope`) }}</th><th scope="col" class="text-left">{{ t(`${p}.authorization.supply.table.state`) }}</th><th scope="col" class="text-left">{{ t(`${p}.authorization.supply.table.action`) }}</th></tr></thead>
                <tbody>
                  <tr v-for="row in supplyScopeRows" :key="row.scope_index" class="border-t border-gray-200 dark:border-dark-600" data-testid="supply-scope-row">
                    <td class="break-words py-1 pr-2">{{ row.model || t('upstreamOps.unknown') }} · {{ row.account }}</td>
                    <td class="break-words py-1 pr-2" :class="row.state === 'evidence_failed' ? 'text-red-700 dark:text-red-300' : ''">{{ t(`${p}.authorization.supply.states.${row.state}`) }}</td>
                    <td class="py-1"><button type="button" class="text-primary-600 underline dark:text-primary-400" @click="openSupplyScope(row.scope_index)">{{ t(`${p}.authorization.supply.issues.inspect`) }}</button></td>
                  </tr>
                </tbody>
              </table>
              <p v-if="currentSupply?.state === 'observed'" data-testid="management-current-supply-summary" class="text-sm">{{ t(`${p}.authorization.supply.summary`, { qualified: currentSupply.scopes.filter(s => s.state === 'qualified_member').length, total: currentSupply.scopes.length }) }}</p>
              <p v-else role="status" class="text-sm text-amber-800 dark:text-amber-300">{{ t(`${p}.authorization.supply.unavailable`) }}</p>
              <p v-if="supplyLines" class="text-sm" data-testid="management-current-supply-lines">{{ t(`${p}.authorization.supply.lines`, { ...supplyLines }) }}</p>
              <p v-else-if="currentSupply?.state === 'observed'" role="status" class="text-sm text-amber-800 dark:text-amber-300" data-testid="management-current-supply-lines-unavailable">{{ t(`${p}.authorization.supply.linesUnavailable`) }}</p>
              <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t(`${p}.authorization.supply.boundary`) }}</p>
              <section class="min-w-0 space-y-3 border-t border-gray-200 pt-3 dark:border-dark-600" aria-labelledby="supply-issues-title" data-testid="supply-issues">
                <h6 id="supply-issues-title" class="font-medium">{{ t(`${p}.authorization.supply.issues.title`) }}</h6>
                <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t(`${p}.authorization.supply.issues.boundary`) }}</p>
                <p v-if="!supplyIssues" role="status" class="text-sm text-amber-800 dark:text-amber-300" data-testid="supply-issues-unavailable">{{ t(`${p}.authorization.supply.issues.unavailable`) }}</p>
                <p v-else-if="!supplyIssues.length" role="status" class="text-sm" data-testid="supply-issues-empty">{{ t(`${p}.authorization.supply.issues.${currentSupply?.scopes.length ? 'empty' : 'noScopes'}`) }}</p>
                <ul v-else class="grid min-w-0 gap-3 lg:grid-cols-2">
                  <li v-for="issue in supplyIssues" :key="`${issue.kind}:${issue.state}`" class="min-w-0 space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="supply-issue">
                    <div class="flex flex-wrap items-start justify-between gap-2">
                      <p class="min-w-0 break-words text-sm font-medium">{{ t(`${p}.authorization.supply.issues.kinds.${issue.kind}`) }}</p>
                      <span class="rounded-full px-2 py-1 text-xs" :class="issue.state === 'failed' ? 'bg-red-100 text-red-900 dark:bg-red-900/30 dark:text-red-200' : 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200'">{{ t(`${p}.authorization.supply.issues.states.${issue.state}`) }}</span>
                    </div>
                    <p class="text-xs leading-5 text-gray-600 dark:text-gray-300">{{ t(`${p}.authorization.supply.issues.impact`, supplyIssueImpact(issue)) }}</p>
                    <p class="text-sm leading-6">{{ t(`${p}.authorization.supply.issues.actions.${issue.kind}`) }}</p>
                    <button type="button" class="text-sm text-primary-600 underline dark:text-primary-400" @click="openSupplyScope(issue.scope_indices[0]!)">{{ t(`${p}.authorization.supply.issues.inspect`) }}</button>
                  </li>
                </ul>
              </section>
            </section>
            <dl class="grid min-w-0 grid-cols-2 gap-2 lg:grid-cols-5" data-testid="management-reconciliation-counts">
              <div v-for="(count, operation) in reconciliationCounts" :key="operation" class="min-w-0 rounded-lg border border-gray-200 p-2 dark:border-dark-600">
                <dt class="break-words text-xs text-gray-500">{{ t(`${p}.authorization.reconciliation.${automaticReview ? 'autoOperations' : 'operations'}.${operation}`) }}</dt>
                <dd class="text-xl font-semibold tabular-nums" :data-testid="`management-reconciliation-count-${operation}`">{{ count }}</dd>
              </div>
            </dl>
            <ul class="min-w-0 space-y-3">
              <li v-for="change in visibleReconciliationChanges" :key="change.account_id" class="min-w-0 space-y-2 rounded-lg border border-gray-200 p-3 text-sm dark:border-dark-600" data-testid="management-reconciliation-row">
                <div class="flex flex-wrap items-start justify-between gap-2">
                  <span class="min-w-0 break-words font-medium">{{ managementReconciliation.memberships.find(m => m.account_id === change.account_id)?.account_name || `#${change.account_id}` }} · #{{ change.account_id }}</span>
                  <span class="max-w-full break-words rounded-full px-2 py-1 text-xs" :class="change.operation === 'withdraw' ? 'bg-red-100 text-red-900 dark:bg-red-900/30 dark:text-red-200' : change.gate_state === 'partial' || ['protected', 'unconfirmed'].includes(change.operation) ? 'bg-amber-100 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200' : 'bg-blue-100 text-blue-900 dark:bg-blue-900/30 dark:text-blue-200'" data-testid="management-reconciliation-operation">{{ t(`${p}.authorization.reconciliation.${change.gate_state === 'partial' ? 'partialTitle' : `${automaticReview ? 'autoOperations' : 'operations'}.${change.operation}`}`) }}</span>
                </div>
                <p>{{ t(`${p}.authorization.reconciliation.memberships.${change.membership_state}`) }} · {{ t(`${p}.authorization.reconciliation.${automaticReview ? 'autoGates' : 'gates'}.${change.gate_state}`) }}</p>
                <p class="break-words">{{ t(`${p}.authorization.reconciliation.${automaticReview && change.reason === 'constraints_passed' ? 'autoPassed' : `reasons.${change.reason}`}`) }}</p>
                <p v-if="change.gate_state === 'partial'" class="break-words text-sm" data-testid="management-partial-models">{{ t(`${p}.authorization.reconciliation.partialModels`, { models: retainedModels(change.checks).join(', ') }) }}</p>
                <p v-if="change.restore_allowed_models" class="break-words" data-testid="management-restore-models">{{ t(`${p}.authorization.reconciliation.restoreModels`, { models: change.restore_allowed_models.join(', ') }) }}</p>
                <details class="min-w-0 space-y-2" data-testid="management-reconciliation-details">
                  <summary class="cursor-pointer">{{ t(`${p}.authorization.reconciliation.details`, { count: change.checks.length }) }}</summary>
                  <p v-for="protection in managementReconciliation.memberships.find(m => m.account_id === change.account_id)?.protections" :key="protection">{{ t(`${p}.authorization.protections.${protection}`) }}</p>
                  <div v-for="check in change.checks" :key="check.scope_index" :data-supply-scope="check.scope_index" tabindex="-1" class="min-w-0 space-y-2 border-t border-gray-200 pt-2 dark:border-dark-600" data-testid="management-reconciliation-check">
                    <p class="break-words font-medium">{{ managementReconciliation.scopes?.[check.scope_index]?.request.public_model }} · {{ t(`${p}.authorization.reconciliation.gates.${check.state}`) }}</p>
                    <div v-if="currentSupplyByScope.get(check.scope_index)" class="space-y-1" data-testid="management-current-supply-scope">
                      <p class="font-medium" :class="currentSupplyByScope.get(check.scope_index)!.state === 'evidence_failed' ? 'text-red-700 dark:text-red-300' : 'text-gray-700 dark:text-gray-300'">{{ t(`${p}.authorization.supply.states.${currentSupplyByScope.get(check.scope_index)!.state}`) }}</p>
                      <p class="break-words text-xs text-gray-500 dark:text-gray-400">{{ t(`${p}.workflow.source`, { id: managementReconciliation.scopes?.[check.scope_index]?.source_mapping.id }) }} · {{ managementReconciliation.scopes?.[check.scope_index]?.request.scope.protocol }} · {{ managementReconciliation.scopes?.[check.scope_index]?.request.scope.service_tier }} · {{ managementReconciliation.scopes?.[check.scope_index]?.request.scope.reasoning_effort }}</p>
                      <a v-if="showAccounts && supplyAccounts.has(change.account_id)" :href="accountLocation(change.account_id)" target="_blank" rel="noopener noreferrer" class="text-primary-700 underline dark:text-primary-300">{{ t('upstreamOps.procurement.openAccount', { id: change.account_id }) }}</a>
                      <p class="text-xs text-gray-500 dark:text-gray-400" data-testid="management-current-supply-capacity">{{ upstreamKeyCapacityLabel(currentSupplyByScope.get(check.scope_index)!.upstream_key_capacity, t) }}</p>
                    </div>
                    <p>{{ t(`${p}.authorization.reconciliation.reasons.${check.reason}`) }}</p>
                    <ProcurementEvaluatedGates v-if="check.review" :item="check.review" :observed-now="reconciliationObservedNow" />
                  </div>
                </details>
              </li>
            </ul>
            <nav v-if="reconciliationChanges.length > reconciliationPageSize" class="flex flex-wrap items-center justify-between gap-2" :aria-label="t(`${p}.authorization.reconciliation.pageRange`, { page: reconciliationPage, pages: reconciliationPages, total: reconciliationChanges.length })" data-testid="management-reconciliation-pagination">
              <button type="button" class="btn btn-secondary" :disabled="reconciliationPage <= 1" data-testid="management-reconciliation-previous" @click="reconciliationPage--">{{ t(`${p}.authorization.reconciliation.previousPage`) }}</button>
              <span class="text-sm" aria-live="polite">{{ t(`${p}.authorization.reconciliation.pageRange`, { page: reconciliationPage, pages: reconciliationPages, total: reconciliationChanges.length }) }}</span>
              <button type="button" class="btn btn-secondary" :disabled="reconciliationPage >= reconciliationPages" data-testid="management-reconciliation-next" @click="reconciliationPage++">{{ t(`${p}.authorization.reconciliation.nextPage`) }}</button>
            </nav>
            <p v-if="withdrawsLastMember" role="alert" class="text-sm font-medium text-amber-800 dark:text-amber-300" data-testid="management-empty-after-change">{{ t(`${p}.authorization.reconciliation.emptyAfterChange`) }}</p>
            <template v-if="managementReconciliation.version === 4 && managementReconciliation.can_confirm">
              <label class="flex min-w-0 items-start gap-2 text-sm">
                <input v-model="managementConsent" type="checkbox" :disabled="managementBusy || recipeBusy" data-testid="management-reconcile-consent" />
                <span>{{ t(`${p}.authorization.reconciliation.consent`) }}</span>
              </label>
              <button type="button" class="btn btn-primary" :disabled="busy || managementBusy || recipeBusy || !managementConsent" data-testid="management-apply-reconcile" @click="managementAction('applyReconcile')">{{ t(`${p}.authorization.reconciliation.apply`) }}</button>
            </template>
            <template v-else-if="[5,6,7].includes(managementReconciliation.version) && managementReconciliation.can_confirm">
              <label class="flex min-w-0 items-start gap-2 text-sm"><input v-model="managementConsent" type="checkbox" :disabled="managementBusy || recipeBusy" data-testid="management-auto-consent" /><span>{{ t(`${p}.authorization.${managementReconciliation.version >= 6 ? 'discoveryConsent' : 'autoConsent'}`) }}</span></label>
              <button type="button" class="btn btn-primary" :disabled="busy || managementBusy || recipeBusy || !managementConsent" data-testid="management-enable-auto" @click="managementAction('enableAuto')">{{ t(`${p}.authorization.${managementReconciliation.version >= 6 ? 'enableSources' : 'enableAuto'}`) }}</button>
            </template>
            <p v-else-if="managementReconciliation.version === 4" role="status" class="text-sm text-gray-500">{{ t(`${p}.authorization.reconciliation.noChanges`) }}</p>
          </template>
        </section>
        <p v-if="managementState?.mode !== 'auto'" class="text-xs leading-5 text-gray-500">{{ t(`${p}.authorization.choose`) }}</p>
        <div v-if="managementPreview" class="min-w-0 space-y-3 rounded-lg bg-gray-50 p-3 dark:bg-dark-800" data-testid="management-preview-result">
          <p class="text-sm font-medium">{{ t(`${p}.authorization.${managementPreview.can_confirm ? 'ready' : 'blocked'}`) }}</p>
          <p v-if="scopeReduction" role="status" class="text-sm text-amber-800 dark:text-amber-300" data-testid="management-scope-reduction">{{ t(`${p}.authorization.scopeReduction`, scopeReduction) }}</p>
          <p class="break-all text-xs">{{ t(`${p}.authorization.expires`, { time: managementPreview.expires_at }) }}</p>
          <ul class="min-w-0 space-y-2 text-sm">
            <li v-for="row in managementPreview.memberships" :key="row.account_id" class="break-words" data-testid="management-preview-row">
              <p class="font-medium">{{ row.account_name }} · #{{ row.account_id }} · {{ t(`${p}.authorization.${row.claimable ? 'claimable' : 'notClaimable'}`) }}</p>
              <p>{{ t(`${p}.authorization.${row.ownership ? 'retainedOwner' : 'manualOwner'}`, { revision: row.ownership?.revision }) }}</p>
              <p v-for="reason in row.reasons" :key="reason" class="text-amber-800 dark:text-amber-300">{{ t(`${p}.authorization.reasons.${reason}`) }}</p>
              <p v-for="protection in row.protections" :key="protection">{{ t(`${p}.authorization.protections.${protection}`) }}</p>
            </li>
          </ul>
          <label class="flex items-start gap-2 text-sm"><input v-model="managementConsent" type="checkbox" class="mt-1" :disabled="managementBusy || !managementPreview.can_confirm || managementExpired" data-testid="management-consent" /><span>{{ t(`${p}.authorization.consent`) }}</span></label>
          <p v-if="managementExpired" class="text-sm text-amber-800 dark:text-amber-300">{{ t(`${p}.authorization.expired`) }}</p>
          <button type="button" class="btn btn-primary" :disabled="managementBusy || !managementPreview.can_confirm || !managementConsent || managementExpired" data-testid="management-confirm" @click="managementAction('review')">{{ t(`${p}.authorization.confirm`) }}</button>
        </div>
      </details>
    </section>
    <div v-if="recipeError || recipeSaved" aria-live="polite">
      <p v-if="recipeError" role="alert" class="text-sm text-amber-800 dark:text-amber-300" data-testid="recipe-error">{{ t(`${p}.recipe.application.${recipeError}`) }}</p>
      <p v-if="recipeSaved" role="status" class="text-sm text-primary-700 dark:text-primary-300" data-testid="recipe-saved">{{ t(`${p}.recipe.application.saved`, { count: recipeSaved }) }}</p>
      <a v-if="toolVisible('/admin/account-quality')" href="/admin/account-quality" class="text-sm text-primary-600 underline dark:text-primary-400">{{ t(`${p}.recipe.application.manage`) }}</a>
    </div>
    <details class="min-w-0 space-y-4 border-t border-gray-200 pt-4 dark:border-dark-600" data-testid="product-advanced">
      <summary class="cursor-pointer text-sm font-medium">{{ t(`${p}.workflow.advanced`) }}</summary>
      <div class="min-w-0">
        <label for="impact-preset" class="mb-1 block text-sm font-medium">{{ t(`${p}.recipe.label`) }}</label>
        <select id="impact-preset" v-model="presetID" class="input w-full" :disabled="presetsBusy || recipeBusy" aria-describedby="impact-recipe-help" @focus="loadPresets">
          <option :value="null">{{ t(`${p}.recipe.none`) }}</option>
          <option v-for="preset in recipePresets" :key="preset.id" :value="preset.id">{{ preset.name }} · #{{ preset.id }}</option>
        </select>
        <p id="impact-recipe-help" class="mt-1 text-xs leading-5 text-gray-500">{{ t(`${p}.recipe.help`) }}</p>
        <p v-if="presetsBusy" role="status" class="text-sm">{{ t(`${p}.recipe.loading`) }}</p>
        <div v-else-if="presetsError" role="alert" class="text-sm text-amber-800 dark:text-amber-300">
          {{ t(`${p}.recipe.loadFailed`) }} <button type="button" class="underline" @click="loadPresets(true)">{{ t(`${p}.retry`) }}</button>
        </div>
        <p v-else-if="presetsLoaded && !recipePresets.length" class="text-sm">{{ t(`${p}.recipe.empty`) }}</p>
        <a v-if="toolVisible('/admin/account-quality')" href="/admin/account-quality" class="text-xs text-primary-600 underline dark:text-primary-400">{{ t(`${p}.recipe.configure`) }}</a>
        <button type="button" class="ml-3 text-xs underline" :disabled="presetsBusy || recipeBusy" @click="loadPresets(true)">{{ t(`${p}.recipe.refresh`) }}</button>
      </div>
      <ProcurementSharedMonitoringPreview :products="products" :presets="recipePresets" :loading="productsBusy || presetsBusy" :load-error="productsError || presetsError" :disabled="recipeSaving || managementBusy || busy" :initial-product-id="productID" :initial-preset-id="presetID" @load="openProducts(); loadPresets()" @search="loadProducts" @writing="sharedWriting = $event" />
      <button v-if="presetID !== null" type="button" data-testid="product-recipe-preview" class="btn btn-secondary" :disabled="busy || managementBusy || recipeBusy || !productID" @click="preview(presetID)">{{ t(`${p}.workflow.previewRecipe`) }}</button>
      <section v-if="result" class="min-w-0 space-y-4" aria-live="polite" data-testid="product-impact-result">
        <div class="flex flex-wrap items-start justify-between gap-2">
          <h3 class="min-w-0 break-words font-medium">{{ result.report.group_name }} <span class="text-sm text-gray-500">#{{ result.report.group_id }} · {{ result.report.platform }}</span></h3>
          <span class="rounded-full bg-gray-100 px-3 py-1 text-sm dark:bg-dark-700" data-testid="product-impact-gate">{{ t(`${p}.${result.gate_enabled ? 'gateOn' : 'gateOff'}`) }}</span>
        </div>
        <p class="break-words text-xs text-gray-500">{{ t(`${p}.snapshot`, { time: result.observed_at }) }}</p>
        <section v-if="result.monitoring_recipe" class="min-w-0 space-y-3 rounded-lg border border-gray-200 p-3 dark:border-dark-600" aria-labelledby="recipe-title" data-testid="product-monitoring-recipe">
          <h4 id="recipe-title" class="font-medium">{{ t(`${p}.recipe.title`) }} · {{ result.monitoring_recipe.preset_name }}</h4>
          <section class="min-w-0 space-y-2" aria-labelledby="recipe-distribution-title" data-testid="recipe-distribution">
            <h5 id="recipe-distribution-title" class="text-sm font-medium">{{ t(`${p}.recipe.distribution.title`) }}</h5>
            <p class="rounded-lg bg-gray-100 p-3 text-sm dark:bg-dark-700" data-testid="recipe-distribution-conclusion">{{ t(`${p}.recipe.distribution.states.${result.monitoring_recipe.distribution_review?.state ?? 'legacy'}`, { checked: result.monitoring_recipe.distribution_review?.examined_accounts, count: recipeConflicts.length }) }}</p>
            <ul v-if="recipeConflicts.length" class="min-w-0 space-y-2 text-sm">
              <li v-for="row in recipeConflictRows" :key="row.account_id" class="break-words" data-testid="recipe-distribution-conflict">
                {{ t(`${p}.recipe.distribution.conflict`, { account: sourceInventory?.accounts.find(a => a.account_id === row.account_id)?.name, id: row.account_id, plan: row.plan_id }) }} · {{ t(`${p}.recipe.distribution.${row.enabled ? 'enabled' : 'paused'}`) }}
              </li>
            </ul>
            <nav v-if="recipeConflicts.length > pageSize" class="flex flex-wrap items-center gap-3 text-sm" :aria-label="t(`${p}.recipe.distribution.pages`)">
              <button type="button" class="btn btn-secondary" :disabled="recipePage <= 1" @click="recipePage--">{{ t('upstreamOps.previous') }}</button>
              <span>{{ recipePage }} / {{ Math.ceil(recipeConflicts.length / pageSize) }}</span>
              <button type="button" class="btn btn-secondary" :disabled="recipePage * pageSize >= recipeConflicts.length" @click="recipePage++">{{ t('upstreamOps.next') }}</button>
            </nav>
            <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.recipe.distribution.boundary`) }}</p>
            <a v-if="recipeConflicts.length && toolVisible('/admin/account-quality')" href="/admin/account-quality" class="text-xs text-primary-600 underline dark:text-primary-400">{{ t(`${p}.recipe.distribution.manage`) }}</a>
          </section>
          <p class="rounded-lg bg-amber-50 p-3 text-sm font-medium text-amber-900 dark:bg-amber-900/20 dark:text-amber-200" data-testid="recipe-conclusion">{{ t(`${p}.recipe.states.${recipeState}`) }}</p>
          <template v-if="result.monitoring_recipe.demand">
            <dl class="grid min-w-0 grid-cols-2 gap-3 text-sm sm:grid-cols-4">
              <div v-for="[key, value] in recipeMetrics" :key="key" class="min-w-0"><dt class="text-xs text-gray-500">{{ t(`${p}.recipe.${key}`) }}</dt><dd class="break-all font-semibold tabular-nums" :data-testid="`recipe-${key}`">{{ key === 'delta' ? '+' : '' }}{{ value }}</dd></div>
            </dl>
            <p class="text-sm">{{ t(`${p}.recipe.plans`, { count: result.monitoring_recipe.demand.additional_plans }) }}</p>
            <p class="break-words text-xs text-gray-500">{{ t(`${p}.recipe.window`, { revision: result.monitoring_recipe.demand.coverage.budget_revision, start: result.monitoring_recipe.demand.coverage.schedule_window_start, end: result.monitoring_recipe.demand.coverage.schedule_window_end }) }}</p>
            <ul v-if="recipeReasons.length" class="list-inside list-disc text-sm"><li v-for="reason in recipeReasons" :key="reason">{{ budgetReason(reason) }}</li></ul>
            <p v-if="recipePartial" class="text-xs">{{ t(`${p}.recipe.unestimated`) }}</p>
          </template>
          <p class="break-words text-xs text-gray-500">{{ t(`${p}.recipe.identity`, { revision: result.monitoring_recipe.source_policy_revision, time: result.monitoring_recipe.preset_updated_at }) }}</p>
          <section class="min-w-0 space-y-3 border-t border-gray-200 pt-3 dark:border-dark-600" aria-labelledby="recipe-application-title" data-testid="recipe-application">
            <h5 id="recipe-application-title" class="text-sm font-medium">{{ t(`${p}.recipe.application.title`) }}</h5>
            <p class="text-sm" data-testid="recipe-application-state">{{ t(`${p}.recipe.application.${!result.monitoring_recipe.application_review ? 'legacy' : !result.monitoring_recipe.application_review.can_confirm ? 'blocked' : recipeExpired ? 'expired' : 'ready'}`) }}</p>
            <template v-if="result.monitoring_recipe.application_review?.can_confirm">
              <p v-if="!recipeExpired" class="break-words text-xs text-gray-500">{{ t(`${p}.recipe.application.expires`, { time: result.monitoring_recipe.application_review.expires_at }) }}</p>
              <label class="flex items-start gap-2 text-sm"><input v-model="recipeConsent" type="checkbox" class="mt-1" :disabled="recipeBusy || managementBusy || recipeExpired" data-testid="recipe-consent" /><span>{{ t(`${p}.recipe.application.consent`, { count: result.monitoring_recipe.accounts, delta: result.monitoring_recipe.demand?.delta_minimum_requests_per_day }) }}</span></label>
              <button type="button" class="btn btn-primary" :disabled="recipeBusy || managementBusy || recipeExpired || !recipeConsent" data-testid="recipe-confirm" @click="distributeRecipe">{{ t(`${p}.recipe.application.${recipeBusy ? 'saving' : 'confirm'}`) }}</button>
            </template>
            <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.recipe.application.boundary`) }}</p>
          </section>
          <p class="text-xs leading-5">{{ t(`${p}.recipe.boundary`) }}</p>
        </section>
        <p v-if="!result.report.effective_gate" class="text-sm" data-testid="product-impact-unsupported">{{ t(`${p}.unsupported`) }}</p>
        <template v-else>
          <p class="rounded-lg p-3 text-sm font-medium" :class="admitted ? 'bg-primary-50 text-primary-800 dark:bg-primary-900/20 dark:text-primary-200' : 'bg-amber-50 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200'" data-testid="product-impact-conclusion">
            {{ t(`${p}.${!result.considered_accounts ? 'empty' : !admitted ? 'allRejected' : 'priceRemaining'}`, { admitted, total: result.considered_accounts }) }}
          </p>
          <dl class="grid min-w-0 gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <div v-for="[key, value] in priceMetrics" :key="key" class="min-w-0 rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
              <dt class="text-xs text-gray-500">{{ t(`${p}.${key}`) }}</dt><dd class="mt-1 break-all text-lg font-semibold tabular-nums">{{ formatRate(value) }}</dd>
            </div>
          </dl>
          <p class="text-sm" data-testid="product-impact-overrides">{{ t(`${p}.overrides`, { count: result.user_override_count, admitted: minAdmitted, total: result.considered_accounts }) }}</p>
          <p v-if="admitted && !minAdmitted" class="text-sm font-medium text-amber-800 dark:text-amber-300">{{ t(`${p}.overrideEmpty`) }}</p>
          <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.candidateScope`, { total: result.bound_accounts, considered: result.considered_accounts }) }}</p>
          <ul class="grid min-w-0 gap-3 lg:grid-cols-2">
            <li v-for="row in pageRows" :key="row.account_id" class="min-w-0 space-y-3 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="product-impact-account">
              <p class="break-words text-sm font-medium"><a v-if="showAccounts" class="underline" :href="accountLocation(row.account_id, productID)" :id="`impact-price-${row.account_id}`" @click="journey.visit($event, row.account_id, productID, { product: productID ?? undefined, detail: 'price' })">{{ row.name }} <span class="text-gray-500">#{{ row.account_id }}</span></a><span v-else>{{ row.name }} <span class="text-gray-500">#{{ row.account_id }}</span></span></p>
              <span class="inline-block max-w-full break-words rounded-full px-2 py-1 text-xs" :class="row.class === 'admitted' ? 'bg-primary-50 text-primary-800 dark:bg-primary-900/20 dark:text-primary-200' : 'bg-amber-50 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200'">{{ t(`${p}.classes.${row.class}`) }}</span>
              <dl class="grid min-w-0 grid-cols-2 gap-3 text-sm">
                <div><dt class="text-xs text-gray-500">{{ t(`${p}.admissionU`) }}</dt><dd class="break-all font-semibold tabular-nums" data-testid="product-impact-u">{{ formatRate(row.effective_upstream_rate) }}</dd><dd class="text-xs text-gray-500">{{ t(`${p}.sources.${row.rate_source}`) }}</dd></div>
                <div><dt class="text-xs text-gray-500">{{ t(`${p}.estimateC`) }}</dt><dd class="break-all font-semibold tabular-nums" data-testid="product-impact-c">{{ formatRate(row.estimated_cost_rate) }}</dd><dd class="text-xs text-gray-500">{{ t(`${p}.estimates.${row.estimated_cost_source}`) }}</dd></div>
              </dl>
              <button v-if="result.report.platform === 'openai' && row.platform === 'openai'" type="button" class="text-sm text-primary-700 underline dark:text-primary-300" data-testid="price-for-account" @click="emit('checkPrice', result.report.group_id, row.account_id, row.name)">
                {{ t(`${p}.workflow.checkPrice`) }}<span class="sr-only"> {{ row.name }} #{{ row.account_id }}</span>
              </button>
              <p v-if="row.rejected_under_min_d" class="text-xs text-amber-800 dark:text-amber-300">{{ t(`${p}.rejectedAtMin`) }}</p>
              <ul v-if="row.warnings?.length" class="space-y-1 text-xs text-amber-800 dark:text-amber-300">
                <li v-for="warning in row.warnings" :key="warning">{{ t(`${p}.warnings.${knownWarning(warning)}`) }}</li>
              </ul>
            </li>
          </ul>
          <nav v-if="result.report.verdicts.length > pageSize" class="flex flex-wrap items-center gap-3 text-sm" :aria-label="t(`${p}.pages`)">
            <button type="button" class="btn btn-secondary" :disabled="page <= 1" @click="page--">{{ t('upstreamOps.previous') }}</button>
            <span>{{ page }} / {{ Math.ceil(result.report.verdicts.length / pageSize) }}</span>
            <button type="button" class="btn btn-secondary" :disabled="page * pageSize >= result.report.verdicts.length" @click="page++">{{ t('upstreamOps.next') }}</button>
          </nav>
        </template>
        <section class="min-w-0 space-y-3 border-t border-gray-200 pt-4 dark:border-dark-600" aria-labelledby="product-management-title" data-testid="product-management-review">
          <h3 id="product-management-title" class="font-medium">{{ t(`${p}.review.title`) }}</h3>
          <p v-if="!result.management_review" class="text-sm text-gray-500">{{ t(`${p}.review.legacy`) }}</p>
          <template v-else>
            <p class="rounded-lg bg-gray-50 p-3 text-sm leading-6 dark:bg-dark-800" data-testid="product-management-mode">{{ t(`${p}.review.${result.management_review.mode === 'auto' ? 'automaticMode' : result.management_review.mode === 'review' ? 'reviewMode' : 'manual'}`) }}</p>
            <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.review.${sourceInventory?.state === 'approved_sources' ? 'scopeApproved' : 'scope'}`, { count: result.management_review.rules_examined }) }}</p>
            <p v-if="!result.management_review.inventory_complete" class="text-sm text-amber-800 dark:text-amber-300" data-testid="product-management-incomplete">{{ t(`${p}.review.incomplete`) }}</p>
            <dl class="grid min-w-0 grid-cols-2 gap-3 lg:grid-cols-4">
              <div v-for="key in reviewCountKeys" :key="key" class="min-w-0 rounded-lg bg-gray-50 p-3 dark:bg-dark-800"><dt class="text-xs text-gray-500">{{ t(`${p}.review.${key}`) }}</dt><dd class="mt-1 text-xl font-semibold tabular-nums">{{ result.management_review[key] }}</dd></div>
            </dl>
            <p v-if="!result.management_review.rules.length" class="text-sm" data-testid="product-management-empty">{{ t(`${p}.review.empty`) }}</p>
            <details v-else class="min-w-0 space-y-3" data-testid="product-management-rules">
              <summary class="cursor-pointer text-sm font-medium">{{ t(`${p}.review.details`) }}</summary>
              <ul class="space-y-3">
                <li v-for="rule in reviewRows" :key="rule.plan_id" class="min-w-0 space-y-1 rounded-lg border border-gray-200 p-3 text-sm dark:border-dark-600" data-testid="product-management-rule">
                  <p class="break-words font-medium"><a v-if="showAccounts" class="underline" :href="accountLocation(rule.account_id)" :id="`impact-rule-${rule.account_id}-${rule.plan_id}`" @click="journey.visit($event, rule.account_id, null, { product: productID ?? undefined, detail: 'rule', plan: rule.plan_id })">{{ rule.account_name }}</a><span v-else>{{ rule.account_name }}</span> · <a v-if="toolVisible('/admin/account-quality')" class="underline" :href="`/admin/account-quality?plan_id=${rule.plan_id}`">{{ t(`${p}.review.rule`, { id: rule.plan_id }) }}</a><span v-else>{{ t(`${p}.review.rule`, { id: rule.plan_id }) }}</span></p>
                  <p class="break-words">{{ t(`${p}.review.actions.${rule.action}`) }} · {{ t(`${p}.review.${rule.enabled ? 'enabled' : 'paused'}`) }}</p>
                  <p class="break-words font-medium" :class="rule.risk === 'observation' ? 'text-gray-600 dark:text-gray-300' : 'text-amber-800 dark:text-amber-300'">{{ t(`${p}.review.risks.${rule.risk}`) }}</p>
                  <p v-if="rule.retained_ownership" class="text-xs leading-5">{{ t(`${p}.review.retained`) }}</p>
                  <p v-if="rule.judge_depends_on_product" class="text-xs leading-5 text-amber-800 dark:text-amber-300">{{ t(`${p}.review.judge`) }}</p>
                </li>
              </ul>
              <nav v-if="result.management_review.rules.length > pageSize" class="flex flex-wrap items-center gap-3 text-sm" :aria-label="t(`${p}.review.pages`)">
                <button type="button" class="btn btn-secondary" :disabled="reviewPage <= 1" @click="reviewPage--">{{ t('upstreamOps.previous') }}</button>
                <span>{{ reviewPage }} / {{ Math.ceil(result.management_review.rules.length / pageSize) }}</span>
                <button type="button" class="btn btn-secondary" :disabled="reviewPage * pageSize >= result.management_review.rules.length" @click="reviewPage++">{{ t('upstreamOps.next') }}</button>
              </nav>
            </details>
            <section class="min-w-0 space-y-3 rounded-lg border border-gray-200 p-3 dark:border-dark-600" aria-labelledby="product-writers-title" data-testid="product-writer-review">
              <h4 id="product-writers-title" class="text-sm font-medium">{{ t(`${p}.review.writers.title`) }}</h4>
              <p v-if="!writerReview" class="text-sm text-gray-500">{{ t(`${p}.review.writers.legacy`) }}</p>
              <template v-else>
                <p class="rounded-lg bg-amber-50 p-3 text-sm font-medium text-amber-900 dark:bg-amber-900/20 dark:text-amber-200" data-testid="product-writer-state">{{ t(`${p}.review.writers.states.${writerState}`) }}</p>
                <dl class="grid min-w-0 grid-cols-2 gap-3 lg:grid-cols-4">
                  <div v-for="key in writerCountKeys" :key="key" class="min-w-0 rounded-lg bg-gray-50 p-3 dark:bg-dark-800"><dt class="text-xs text-gray-500">{{ t(`${p}.review.writers.${key}`) }}</dt><dd class="mt-1 text-xl font-semibold tabular-nums">{{ writerReview[key] }}</dd></div>
                </dl>
                <details v-if="writerReview.writers.length" class="min-w-0 space-y-3" data-testid="product-writer-details">
                  <summary class="cursor-pointer text-sm font-medium">{{ t(`${p}.review.writers.details`) }}</summary>
                  <ul class="min-w-0 space-y-2">
                    <li v-for="row in writerRows" :key="`${row.kind}:${row.account_id}`" class="min-w-0 space-y-1 rounded-lg bg-gray-50 p-3 text-sm dark:bg-dark-800" data-testid="product-writer-row">
                      <p class="break-words font-medium">{{ row.account_id === null ? t(`${p}.review.writers.global`) : `${row.account_name} · #${row.account_id}` }}</p>
                      <p class="break-words">{{ t(`${p}.review.writers.kinds.${row.kind}`) }} · {{ t(`${p}.review.writers.${row.enabled === null ? 'unconfirmed' : row.enabled ? 'enabled' : 'inactive'}`) }}</p>
                      <p class="break-words font-medium">{{ t(`${p}.review.writers.risks.${row.risk}`) }}</p>
                      <ul class="list-inside list-disc text-xs leading-5"><li v-for="reason in row.reasons" :key="reason">{{ t(`${p}.review.writers.reasons.${reason}`) }}</li></ul>
                      <a v-if="toolVisible(writerLink(row.kind))" :href="writerLink(row.kind)" class="inline-block text-primary-600 underline dark:text-primary-400">{{ t(`${p}.review.writers.configure`) }}</a>
                    </li>
                  </ul>
                  <nav v-if="writerReview.writers.length > pageSize" class="flex flex-wrap items-center gap-3 text-sm" :aria-label="t(`${p}.review.writers.pages`)">
                    <button type="button" class="btn btn-secondary" :disabled="writerPage <= 1" @click="writerPage--">{{ t('upstreamOps.previous') }}</button>
                    <span>{{ writerPage }} / {{ Math.ceil(writerReview.writers.length / pageSize) }}</span>
                    <button type="button" class="btn btn-secondary" :disabled="writerPage * pageSize >= writerReview.writers.length" @click="writerPage++">{{ t('upstreamOps.next') }}</button>
                  </nav>
                </details>
                <p class="text-xs leading-5 text-gray-500">{{ t(`${p}.review.writers.boundary`, { count: writerReview.accounts_examined }) }}</p>
              </template>
            </section>
            <div class="min-w-0 space-y-2 rounded-lg bg-amber-50 p-3 text-sm text-amber-900 dark:bg-amber-900/20 dark:text-amber-200" data-testid="product-management-budget">
              <h4 class="font-medium">{{ t(`${p}.review.budgetTitle`) }}</h4>
              <p class="font-medium" data-testid="product-management-budget-state">{{ t(`${p}.review.budgetStates.${result.management_review.budget.state}`) }}</p>
              <p class="break-words tabular-nums">{{ t(`${p}.review.budgetCounts`, { minimum: result.management_review.budget.minimum_requests_per_day, capacity: result.management_review.budget.regular_day_capacity, unknown: result.management_review.budget.unestimated_sources }) }}</p>
              <p class="break-words text-xs">{{ t(`${p}.review.budgetWindow`, { revision: result.management_review.budget.revision, start: result.management_review.budget.window_start, end: result.management_review.budget.window_end }) }}</p>
              <ul v-if="budgetMessages.length" class="list-inside list-disc"><li v-for="reason in budgetMessages" :key="reason">{{ budgetReason(reason) }}</li></ul>
              <p class="text-xs leading-5">{{ t(`${p}.review.budgetBoundary`) }}</p>
            </div>
            <div class="flex flex-wrap gap-x-5 gap-y-2 text-sm">
              <a v-if="toolVisible('/admin/account-quality')" href="/admin/account-quality" class="text-primary-600 underline dark:text-primary-400" data-testid="product-management-quality-link">{{ t(`${p}.review.qualityLink`) }}</a>
              <a v-if="toolVisible('/admin/settings')" href="/admin/settings?tab=gateway#settings-section-upstream-billing-probe" class="text-primary-600 underline dark:text-primary-400" data-testid="product-management-budget-link">{{ t(`${p}.review.budgetLink`) }}</a>
            </div>
          </template>
        </section>
        <p class="rounded-lg bg-gray-50 p-3 text-sm leading-6 dark:bg-dark-800" data-testid="product-impact-boundary">{{ t(`${p}.boundary`) }}</p>
      </section>
    </details>
  </section>
</template>

<script setup lang="ts">
import { accountLocation, focusAccountLink, useAccountJourney } from '@/router/upstreamWorkbench'
import { platformLabel } from '@/utils/platformColors'
import { useSmartToolVisibility } from '@/utils/smartOpsSidebar'
import { useProcurementConsentGroup } from '@/composables/useProcurementConsentGroup'
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import ProcurementSharedMonitoringPreview from './ProcurementSharedMonitoringPreview.vue'
import ProcurementSourceInventory from './ProcurementSourceInventory.vue'
import { list as listGroups } from '@/api/admin/groups'
import { listQualityPresets, type QualityRulePreset } from '@/api/admin/accountQuality'
import { applyProcurementRecipe, previewProcurementProductImpact, readProcurementManagement, previewProcurementManagement, saveProcurementManagement, type ProcurementManagementCommand, type ProcurementManagementPreview, type ProcurementManagementState, type ProcurementProductImpact, type ProcurementRecipeApplication, type ProcurementSupplyIssue } from '@/api/admin/procurementCatalog'
import ProcurementEvaluatedGates from './ProcurementEvaluatedGates.vue'
import { validProcurementProductImpact, validProcurementManagementState, validProcurementManagementPreview, sameProcurementManagementAuthority, matchesProcurementReviewSave, validProcurementManagementReconciliation, validProcurementSupplyObservation, validProcurementSupplyIssues, procurementSupplyIssueImpact, procurementSupplyReviewDeadline, observationRecipePreset } from '@/utils/procurementProductImpact'
import { upstreamKeyCapacityLabel, upstreamKeyCapacityState } from '@/utils/upstreamKeyCapacity'
import type { AdminGroup } from '@/types'
import { formatDateTime } from '@/utils/format'

const toolVisible = useSmartToolVisibility()
const showAccounts = computed(() => toolVisible('/admin/accounts'))
const { t } = useI18n(), p = 'upstreamOps.productImpact'
const props = defineProps<{ initialProduct?: AdminGroup | null }>()
const productID = ref<number | null>(null), products = ref<AdminGroup[]>([]), productsTotal = ref(0)
const emit = defineEmits<{
  selected: [product: AdminGroup | null]
  checkPrice: [groupID: number, accountID: number, name: string]
}>()
function selectProduct(id: number | null) {
  emit('selected', products.value.find(row => row.id === id) ?? (selected.value?.id === id ? selected.value : null))
}
const loadedProducts = ref(false), productsBusy = ref(false), productsError = ref(false)
const presetID = ref<number | null>(null), presets = ref<QualityRulePreset[]>([]), presetsBusy = ref(false), presetsError = ref(false), presetsLoaded = ref(false)
const recipePresets = computed(() => presets.value.filter(observationRecipePreset))
let presetsController: AbortController | undefined
async function loadPresets(force: boolean | Event = false) {
  if (recipeBusy.value || presetsBusy.value || presetsLoaded.value && force !== true) return
  if (force === true) invalidateRecipePreview()
  presetsController = new AbortController(); presetsBusy.value = true; presetsError.value = false
  try {
    const next = await listQualityPresets(presetsController.signal)
    if (!Array.isArray(next)) throw new Error('invalid presets')
    if (alive) {
      presets.value = next; presetsLoaded.value = true
      if (presetID.value != null && !recipePresets.value.some(p => p.id === presetID.value)) presetID.value = null
    }
  } catch { if (alive) presetsError.value = true }
  finally { if (alive) presetsBusy.value = false }
}
const result = ref<ProcurementProductImpact | null>(null), busy = ref(false), error = ref(''), page = ref(1), reviewPage = ref(1), sourcePage = ref(1), writerPage = ref(1), recipePage = ref(1), pageSize = 20
let alive = true, productsGeneration = 0, previewGeneration = 0, lastSearch = ''
let productsController: AbortController | undefined, previewController: AbortController | undefined
const selected = ref<AdminGroup | null>(null)
// The list describes the base rate. The impact snapshot includes the time-of-day adjustment.
const contract = computed(() => {
  const item = selected.value, impact = result.value
  if (!item || busy.value || recipeBusy.value || error.value || recipeError.value) return null
  return impact
    ? { platform: impact.report.platform, rate: impact.report.default_d, protection: impact.gate_enabled, status: impact.group_status }
    : { platform: item.platform, rate: item.rate_multiplier, protection: item.profit_control_enabled, status: item.status }
})
const managementState = ref<ProcurementManagementState | null>(null), managementPreview = ref<ProcurementManagementPreview | null>(null)
const sourceGroupID = ref<number | ''>(''), lastPreviewPreset = ref<number | null>(null), supplyRequested = ref(false)
const supplyHeading = ref<HTMLElement | null>(null), managementDetails = ref<HTMLDetailsElement | null>(null)
const selectedMemberships = ref<number[]>([]), managementBusy = ref(false), managementError = ref(''), managementSaved = ref('')
// Membership can cover a subset; paid checks always cover every approved account.
const { consentFor, clearConsent } = useProcurementConsentGroup()
const managementConsent = consentFor('membership'), recipeConsent = consentFor('plans')
watch([productID, sourceGroupID, selectedMemberships], clearConsent, { flush: 'sync' })
const managementClock = ref(Date.now()), managementDeadline = ref(0)
const managementReconciliation = ref<ProcurementManagementPreview | null>(null), reconciliationDeadline = ref(0), reconciliationReceived = ref(0)
const reconciliationChanges = computed(() => managementReconciliation.value?.reconciliation?.changes ?? [])
const reconciliationCounts = computed(() => {
  const counts = { retain: 0, withdraw: 0, restore: 0, protected: 0, unconfirmed: 0 }
  for (const change of reconciliationChanges.value) counts[change.operation]++
  return counts
})
const withdrawsLastMember = computed(() => {
  const preview = managementReconciliation.value
  if (!preview?.can_confirm || !preview.review.inventory_complete) return false
  const { current_owned, retained_owned, manual_memberships } = preview.state
  const { withdraw, restore } = reconciliationCounts.value
  return withdraw > 0 && !restore && !retained_owned && !manual_memberships && withdraw === current_owned &&
    withdraw === preview.review.source_inventory?.accounts.filter(account => account.in_product).length
})
const reconciliationPage = ref(1), reconciliationPageSize = 20
const reconciliationPages = computed(() => Math.max(1, Math.ceil(reconciliationChanges.value.length / reconciliationPageSize)))
const visibleReconciliationChanges = computed(() => reconciliationChanges.value.slice((reconciliationPage.value - 1) * reconciliationPageSize, reconciliationPage.value * reconciliationPageSize))
watch(managementReconciliation, () => { reconciliationPage.value = 1 })
const automaticReview = computed(() => ['saved_auto_authority','approved_source_authority'].includes(managementReconciliation.value?.reconciliation?.scope ?? ''))
function approvedSourceNames(ids: number[]): string {
  const groups=managementReconciliation.value?.review.source_inventory?.groups ?? result.value?.management_review?.source_inventory?.groups ?? []
  return ids.map(id=>{const group=groups.find(g=>g.id===id);return group?.name ? `${group.name} #${id}` : `#${id}`}).join(', ')
}
function retainedModels(checks: NonNullable<ProcurementManagementPreview['reconciliation']>['changes'][number]['checks']): string[] {
  const models=new Map<string,boolean>()
  for(const check of checks) {
    const model=managementReconciliation.value?.scopes?.[check.scope_index]?.request.public_model
    if(model) models.set(model,(models.get(model) ?? true) && check.state==='pass')
  }
  return [...models].filter(([,passed])=>passed).map(([model])=>model).sort()
}
const reconciliationExpired = computed(() => managementClock.value >= reconciliationDeadline.value)
const reconciliationObservedNow = computed(() => Date.parse(managementReconciliation.value?.read_completed_at ?? '') + Math.max(0, managementClock.value - reconciliationReceived.value))
const currentSupply = computed(() => managementReconciliation.value && validProcurementSupplyObservation(managementReconciliation.value) ? managementReconciliation.value.current_supply : null)
const supplyAccounts = computed(() => new Set(managementReconciliation.value?.review.source_inventory?.accounts.map(row => row.account_id)))
const currentSupplyByScope = computed(() => new Map(currentSupply.value?.state === 'observed' ? currentSupply.value.scopes.map(row => [row.scope_index, row]) : []))
const supplyReviewRoot = ref<HTMLElement | null>(null)
const supplyIssues = computed(() => !reconciliationExpired.value && managementReconciliation.value && validProcurementSupplyIssues(managementReconciliation.value) ? currentSupply.value?.issues : null)
// Line counts are trusted only from the same validated, unexpired snapshot.
const supplyLines = computed(() => supplyIssues.value ? currentSupply.value?.lines ?? null : null)
// Independent backups and margin have no authoritative source yet: render as pending, never derive them from route counts.
const supplyLineCard = computed((): Array<[string, number | null]> => {
  const lines = supplyLines.value
  if (!lines) return []
  return [['qualified', lines.qualified_members], ['configured', lines.distinct_lines], ['needsAttention', supplyIssues.value?.length ?? 0], ['backups', null], ['margin', null]]
})
const supplyScopeRows = computed(() => {
  const snapshot = managementReconciliation.value
  if (!snapshot || reconciliationExpired.value || currentSupply.value?.state !== 'observed') return []
  const accounts = new Map(snapshot.memberships.map(m => [m.account_id, m.account_name]))
  return currentSupply.value.scopes.map(row => {
    const capacity = row.state === 'qualified_member' ? upstreamKeyCapacityState(row.upstream_key_capacity) : null
    return { scope_index: row.scope_index, state: row.state, model: snapshot.scopes![row.scope_index]!.request.public_model,
      accountID: row.account_id, account: `${accounts.get(row.account_id) || ''} #${row.account_id}`.trim(), capacity,
      passed: capacity === 'available' || capacity === 'not_limited' }
  })
})
const supplyConclusion = computed(() => {
  if (managementBusy.value) return { key: 'checkingSupply' }
  if (managementError.value) return { key: 'supplyReadFailed' }
  if (result.value?.group_status === 'inactive') return { key: 'supplyInactive' }
  const state = managementState.value
  if (!state) return { key: 'supplyUnconfirmed' }
  if (state.scope_state === 'invalid') return { key: 'invalidScopes' }
  if (state.scope_state !== 'saved') return { key: 'noSavedScopes' }
  if (managementReconciliation.value?.version !== 3) return { key: 'supplyUnconfirmed' }
  if (reconciliationExpired.value || currentSupply.value?.state === 'expired') return { key: 'supplyExpired' }
  const rows = supplyScopeRows.value
  if (!rows.length) return { key: currentSupply.value?.state === 'observed' ? 'noQualifiedSupply' : 'supplyUnconfirmed' }
  const counts = { passed: rows.filter(row => row.passed).length, total: rows.length }
  const gap = rows.find(row => !row.passed)
  if (!gap) return { key: 'available', counts }
  if (counts.passed) return { key: 'availablePartial', counts, gap }
  if (rows.some(row => row.capacity === 'unknown' || row.state === 'unconfirmed' || row.state === 'evidence_pending')) return { key: 'supplyUnconfirmed', counts, gap }
  if (rows.some(row => row.capacity === 'full')) return { key: 'supplyFull', counts, gap }
  return { key: rows.some(row => row.state === 'awaiting_membership') ? 'awaitingMembership' : 'noQualifiedSupply', counts, gap }
})
function supplyIssueImpact(issue: ProcurementSupplyIssue) {
  return procurementSupplyIssueImpact(managementReconciliation.value!, issue.scope_indices)
}
async function openSupplyScope(scopeIndex: number) {
  managementClock.value = Date.now()
  const snapshot = managementReconciliation.value
  if (!snapshot || reconciliationExpired.value) return
  const row = reconciliationChanges.value.findIndex(c => c.checks.some(check => check.scope_index === scopeIndex))
  if (row < 0) return
  if (managementDetails.value) managementDetails.value.open = true
  reconciliationPage.value = Math.floor(row / reconciliationPageSize) + 1
  await nextTick()
  if (snapshot !== managementReconciliation.value || reconciliationExpired.value) return
  const target = supplyReviewRoot.value?.querySelector<HTMLElement>(`[data-supply-scope="${scopeIndex}"]`)
  const details = target?.closest('details')
  if (details) details.open = true
  target?.focus({ preventScroll: true })
  target?.scrollIntoView?.({ block: 'nearest' })
}

const recipeSaving = ref(false), sharedWriting = ref(false)
const recipeBusy = computed(() => recipeSaving.value || sharedWriting.value)
const recipeError = ref(''), recipeSaved = ref(0), recipeDeadline = ref(0)
let recipeGeneration = 0, recipeController: AbortController | undefined
const recipeExpired = computed(() => managementClock.value >= recipeDeadline.value)
watch(recipeExpired, expired => { if (expired) recipeConsent.value = false }, { flush: 'sync' })
function invalidateRecipe() {
  recipeGeneration++; recipeController?.abort(); recipeSaving.value = false; recipeConsent.value = false; recipeError.value = ''; recipeSaved.value = 0; recipeDeadline.value = 0
}
watch(sharedWriting, active => {
  if (!active) return
  invalidateRecipe()
  withdrawSupply()
  replaceSources(null)
}, { flush: 'sync' })
watch([productID, presetID], invalidateRecipe, { flush: 'sync' })
function validRecipeApplication(value: ProcurementRecipeApplication, id: number, preset: number, ids: number[]): boolean {
  return !!value && value.version === 1 && value.group_id === id && value.preset_id === preset && Array.isArray(value.plans) &&
    value.plans.length === ids.length && new Set(value.plans.map(p => p?.account_id)).size === ids.length &&
    new Set(value.plans.map(p => p?.plan_id)).size === ids.length && value.plans.every(p => !!p && ids.includes(p.account_id) && Number.isSafeInteger(p.plan_id) && p.plan_id > 0)
}
async function distributeRecipe() {
  managementClock.value = Date.now()
  const draft = result.value, r = draft?.monitoring_recipe, review = r?.application_review
  if (!draft || !r || !productID.value || recipeBusy.value || managementBusy.value || !review?.can_confirm || !recipeConsent.value || recipeExpired.value) return
  const id = productID.value, preset = r.preset_id, ids = draft.management_review!.source_inventory!.accounts.filter(a => a.in_approved_sources === true).map(a => a.account_id)
  const generation = ++recipeGeneration
  recipeController?.abort(); recipeController = new AbortController()
  const signal = recipeController.signal
  withdrawSupply()
  recipeSaving.value = true; recipeConsent.value = false; recipeError.value = ''; recipeSaved.value = 0
  let written = false
  try {
    const saved = await applyProcurementRecipe(id, { version: 1, preset_id: preset, observed_at: review.observed_at, fingerprint: review.fingerprint }, signal)
    written = true
    if (!alive || generation !== recipeGeneration) return
    result.value = null
    if (!validRecipeApplication(saved, id, preset, ids)) throw new Error('invalid distribution response')
    const next = await previewProcurementProductImpact(id, signal, preset)
    if (!validProcurementProductImpact(next, id, preset) || !saved.plans.every(row => next.monitoring_recipe?.distribution_review?.conflicts.some(p => p.account_id === row.account_id && p.plan_id === row.plan_id && p.enabled))) throw new Error('unverified distribution')
    if (alive && generation === recipeGeneration) { replaceSources(next); recipeSaved.value = saved.plans.length; recipeDeadline.value = 0 }
  } catch (e) {
    if (alive && generation === recipeGeneration) {
      replaceSources(null)
      const status = (e as { status?: number })?.status
      recipeError.value = written ? 'savedReadFailed' : status === 409 ? 'conflict' : status === 403 ? 'forbidden' : 'failed'
    }
  } finally { if (alive && generation === recipeGeneration) recipeSaving.value = false }
}
let managementGeneration = 0, managementController: AbortController | undefined
const managementExpired = computed(() => !!managementPreview.value && managementClock.value >= managementDeadline.value)
const scopeReduction = computed(() => {
  const preview = managementPreview.value
  if (!preview?.scopes || !preview.state.scopes) return null
  const kept = preview.scopes.length, removed = preview.state.scopes.length - kept
  return removed > 0 ? { kept, removed } : null
})
watch([managementExpired, reconciliationExpired], () => {
  if (managementExpired.value || managementReconciliation.value && reconciliationExpired.value) managementConsent.value = false
})
const managementTimer = setInterval(() => { managementClock.value = Date.now() }, 1000)
function membershipSelectionChanged() {
  withdrawSupply()
  managementPreview.value = null; managementSaved.value = ''
}
watch(productID, () => {
  managementGeneration++; managementController?.abort()
  managementState.value = null; managementPreview.value = null; managementReconciliation.value = null; selectedMemberships.value = []; managementConsent.value = false
  managementError.value = ''; managementSaved.value = ''; managementBusy.value = false
  if (productID.value) void managementAction('read')
})
function withdrawSupply() {
  supplyRequested.value = false
  managementReconciliation.value = null
  managementConsent.value = false
}
function replaceSources(next: ProcurementProductImpact | null) {
  result.value = next
  managementPreview.value = null; managementConsent.value = false
  if (!activeSourceGroups.value.some(group => group.id === sourceGroupID.value)) sourceGroupID.value = ''
  if (!selectedMemberships.value.length) return
  const eligible = new Set(sourceInventory.value?.accounts.filter(a => a.in_product && a.in_approved_sources === true).map(a => a.account_id))
  const remaining = selectedMemberships.value.filter(id => eligible.has(id))
  if (remaining.length !== selectedMemberships.value.length) selectedMemberships.value = remaining
}
async function checkSupply() {
  const impact = result.value
  if (!productID.value || !impact || busy.value || managementBusy.value || recipeBusy.value) return
  supplyRequested.value = true
  await nextTick()
  if (!alive || impact !== result.value) return
  supplyHeading.value?.focus()
  await managementAction('read')
  if (!alive || impact !== result.value) return
  if (managementState.value?.scope_state === 'saved') await managementAction('reconcile')
  if (impact === result.value && managementDetails.value && !supplyConclusion.value.counts) managementDetails.value.open = true
}
function refreshSavedScope(id: number, state: ProcurementManagementState | 'saving' | null) {
  if (!alive || id !== productID.value) return
  managementGeneration++; managementController?.abort()
  managementBusy.value = state === 'saving'
  recipeDeadline.value = 0
  managementSaved.value = ''; managementError.value = ''
  managementPreview.value = null; managementReconciliation.value = null; managementConsent.value = false
  managementState.value = state === 'saving' ? null : state
  if (managementState.value) supplyRequested.value = false
}
async function managementAction(action: 'read' | 'preview' | 'review' | 'manual' | 'reconcile' | 'prepareReconcile' | 'applyReconcile' | 'prepareAuto' | 'prepareSources' | 'enableAuto') {
  if (!productID.value || managementBusy.value || recipeBusy.value) return
  if (busy.value && action !== 'review' && action !== 'read') return
  if (action === 'preview' && (!result.value || !selectedMemberships.value.length)) return
  managementClock.value = Date.now()
  const id = productID.value, generation = ++managementGeneration, ids = selectedMemberships.value.slice()
  const draft = managementPreview.value, state = managementState.value, reconciliation = managementReconciliation.value
  const counts = reconciliationCounts.value
  if (action === 'review' && (!draft?.can_confirm || !managementConsent.value || managementExpired.value)) return
  if (action === 'applyReconcile' && (!reconciliation || reconciliation.version !== 4 || !reconciliation.can_confirm || !managementConsent.value || reconciliationExpired.value)) return
  if (action === 'enableAuto' && (!reconciliation || ![5,6,7].includes(reconciliation.version) || !reconciliation.can_confirm || !managementConsent.value || reconciliationExpired.value)) return
  if (action === 'manual' && !state) return
  managementController?.abort(); managementController = new AbortController()
  const signal = managementController.signal
  managementBusy.value = true; managementError.value = ''; managementSaved.value = ''; managementReconciliation.value = null
  let saved = false
  try {
    if (action === 'reconcile' || action === 'prepareReconcile' || action === 'prepareAuto' || action === 'prepareSources') {
      managementPreview.value = null; managementConsent.value = false
      const started = performance.now(), next = await previewProcurementManagement(id, action === 'reconcile' ? 'saved' : action === 'prepareSources' ? 'sources' : action === 'prepareAuto' ? 'auto' : 'reconcile', signal)
      if (!validProcurementManagementReconciliation(next, id) || next.version !== (action === 'reconcile' ? 3 : action === 'prepareSources' ? 7 : action === 'prepareAuto' ? 5 : 4)) throw new Error('invalid saved review')
      if (alive && generation === managementGeneration) {
        if (action !== 'reconcile' && (!state || !sameProcurementManagementAuthority(next.state, state))) {
          managementError.value = 'sourceChanged'
          return
        }
        reconciliationReceived.value = Date.now()
        reconciliationDeadline.value = procurementSupplyReviewDeadline(next, performance.now() - started, reconciliationReceived.value)
        managementReconciliation.value = next; managementState.value = next.state; managementClock.value = Date.now()
      }
    } else if (action === 'preview') {
      managementPreview.value = null; managementConsent.value = false
      const startedAt = Date.now()
      const next = await previewProcurementManagement(id, ids, signal)
      if (!state || !validProcurementManagementPreview(next, id, ids, { state })) throw new Error('invalid review preview')
      if (alive && generation === managementGeneration) {
        managementPreview.value = next; managementState.value = next.state
        managementDeadline.value = startedAt + Date.parse(next.expires_at) - Date.parse(next.observed_at)
        managementClock.value = Date.now()
      }
    } else {
      let command: ProcurementManagementCommand | undefined
      if (action === 'manual' && state) command = { version: 1, mode: 'manual', expected_revision: state.revision }
      if (action === 'review' && draft) {
        command = { mode: 'review', expected_revision: draft.state.revision, account_ids: ids, observed_at: draft.observed_at,
          fingerprint: draft.fingerprint, ...(draft.version === 2 ? { version: 2, scopes: draft.scopes! } : { version: 1 }) }
      }
      if (reconciliation && (action === 'enableAuto' || action === 'applyReconcile')) {
        const confirmation = { expected_revision: reconciliation.state.revision, observed_at: reconciliation.observed_at, fingerprint: reconciliation.fingerprint }
        command = action === 'applyReconcile' ? { ...confirmation, version: 3, mode: 'reconcile' }
          : reconciliation.version >= 6 ? { ...confirmation, version: reconciliation.version === 7 ? 6 : 5, mode: 'auto', discover_sources: true }
            : { ...confirmation, version: 4, mode: 'auto' }
      }
      let refreshImpact = false
      if (command) recipeDeadline.value = 0
      const written = command && await saveProcurementManagement(id, command, signal)
      saved = !!command
      if (saved && alive && generation === managementGeneration) {
        // A successful write invalidates every pre-save snapshot, including a
        // still-pending read. Its late response must not restore the old mode.
        refreshImpact = !!result.value || busy.value
        previewController?.abort(); previewGeneration++
        withdrawSupply()
        busy.value = false; result.value = null; error.value = ''
      }
      if (saved && (!written || !validProcurementManagementState(written, id))) throw new Error('invalid review save')
      const next = await readProcurementManagement(id, signal)
      if (!validProcurementManagementState(next, id)) throw new Error('invalid review state')
      if (alive && generation === managementGeneration) {
        managementState.value = next; managementPreview.value = null; managementConsent.value = false
        if (command && written) {
          const replies = [written, next], revision = command.expected_revision + 1
          if (command.mode === 'review' && draft && matchesProcurementReviewSave(draft, written, next)) {
            managementSaved.value = 'saved'
          } else if (command.mode === 'manual') {
            if (replies.every(row => sameProcurementManagementAuthority(row, { group_id: id, version: 1, mode: 'manual', revision }))) {
              managementSaved.value = 'manualSaved'
            }
          } else if (command.mode === 'auto' && reconciliation) {
            // Discovery can add accounts, never replace the original model templates.
            const version = command.version === 6 ? 5 : command.version === 5 ? 4 : 3
            if (replies.every(row => sameProcurementManagementAuthority(row, { ...reconciliation.state, mode: 'auto', version, revision,
              approved_source_group_ids: reconciliation.approved_source_group_ids }))) {
              managementSaved.value = version >= 4 ? 'sourcesSaved' : 'autoSaved'
            }
          } else if (command.mode === 'reconcile' && reconciliation) {
            const before = reconciliation.state
            const owned = before.current_owned + counts.restore - counts.withdraw
            if (replies.every(row => sameProcurementManagementAuthority(row, before) && row.current_owned === owned &&
              row.retained_owned === before.retained_owned && row.manual_memberships === before.manual_memberships)) {
              managementSaved.value = 'reconciliation.saved'
            }
          }
        }
        if (saved && !managementSaved.value) managementError.value = 'conflict'
        if (managementSaved.value && refreshImpact) await preview(lastPreviewPreset.value)
      }
    }
  } catch (e) {
    if (alive && generation === managementGeneration) {
      const status = (e as { status?: number })?.status
      managementError.value = saved ? 'savedReadFailed' : status === 409 ? 'conflict' : status === 403 ? 'forbidden' : 'failed'
      managementPreview.value = null; managementConsent.value = false
      if (saved || action === 'read') managementState.value = null
    }
  } finally { if (alive && generation === managementGeneration) managementBusy.value = false }
}
onBeforeUnmount(() => { clearInterval(managementTimer); managementGeneration++; managementController?.abort(); recipeGeneration++; recipeController?.abort() })
const options = computed(() => {
  const rows = products.value.slice()
  if (selected.value && !rows.some(row => row.id === selected.value?.id)) rows.unshift(selected.value)
  return rows.map(row => ({ value: row.id, label: `${row.name} · ${row.platform} #${row.id}${row.status === 'inactive' ? ' · ' + t(`${p}.disabledProduct`) : ''}` }))
})
const admitted = computed(() => result.value?.report.verdicts.filter(row => row.class === 'admitted').length ?? 0)
const minAdmitted = computed(() => result.value?.report.verdicts.filter(row => row.class === 'admitted' && !row.rejected_under_min_d).length ?? 0)
const pageRows = computed(() => result.value?.report.verdicts.slice((page.value - 1) * pageSize, page.value * pageSize) ?? [])
const reviewRows = computed(() => result.value?.management_review?.rules.slice((reviewPage.value - 1) * pageSize, reviewPage.value * pageSize) ?? [])
const sourceInventory = computed(() => result.value?.management_review?.source_inventory)
const activeSourceGroups = computed(() => sourceInventory.value?.state === 'approved_sources' ? sourceInventory.value.groups.filter(group => group.state === 'active') : [])
const sourceScope = computed(() => {
  const report = result.value?.report, groupID = sourceGroupID.value
  if (!report || report.group_id !== productID.value || groupID === '' || !activeSourceGroups.value.some(group => group.id === groupID)) return undefined
  return { product: { id: report.group_id, name: report.group_name, platform: report.platform }, groupID }
})
const writerReview = computed(() => result.value?.management_review?.writer_review)
const writerRows = computed(() => writerReview.value?.writers.slice((writerPage.value - 1) * pageSize, writerPage.value * pageSize) ?? [])
const writerState = computed(() => {
  const review = writerReview.value
  if (!review) return 'unknown'
  return review.membership_conflicts ? 'conflict' : review.unknown || !review.inventory_complete ? 'unknown' : review.account_protections ? 'protected' : 'no_membership_conflict'
})
const writerCountKeys = ['membership_conflicts', 'account_protections', 'historical_only', 'unknown'] as const
function writerLink(kind: string): string {
  if (kind === 'two_fa_admission') return '/admin/account-quality'
  if (kind === 'account_configuration' || kind === 'excel_bps_403') return '/admin/accounts'
  return kind === 'astra_scheduling' ? '/admin/harvest-flow' : '/admin/auto-config'
}
const sourceRows = computed(() => sourceInventory.value?.accounts.slice((sourcePage.value - 1) * pageSize, sourcePage.value * pageSize) ?? [])
const nativeStatus = (status: string) => ['active', 'inactive', 'expired', 'error'].includes(status) ? t(`admin.accounts.status.${status}`) : t('upstreamOps.unknown')
const reviewCountKeys = ['conflicting_rules', 'protection_rules', 'unknown_rules', 'judge_dependency_rules'] as const
const budgetMessages = computed(() => [...new Set([...(result.value?.management_review?.budget.reasons ?? []), ...(result.value?.management_review?.budget.warnings ?? [])])])
const budgetReasons = new Set(['runner_capacity', 'minute_capacity', 'day_capacity', 'site_capacity', 'key_capacity', 'billing_scope_unresolved', 'periodic_site_capacity', 'periodic_site_unresolved', 'periodic_key_capacity', 'periodic_key_unresolved', 'runner_no_headroom', 'invalid_interval', 'scheduled_unresolved', 'scheduled_inventory_truncated', 'candy_unresolved', 'candy_inventory_truncated', 'active_unresolved', 'active_inventory_truncated', 'active_quota_unestimated'])
const budgetReason = (reason: string) => t(`admin.settings.upstreamBillingProbe.budget.capacityReason.${budgetReasons.has(reason) ? reason : 'unknown'}`)
const recipeCoverage = computed(() => result.value?.monitoring_recipe?.demand?.coverage)
const recipeConflicts = computed(() => result.value?.monitoring_recipe?.distribution_review?.conflicts ?? [])
const recipeConflictRows = computed(() => recipeConflicts.value.slice((recipePage.value - 1) * pageSize, recipePage.value * pageSize))
const recipePartial = computed(() => {
  const c = recipeCoverage.value
  return !!c && (c.inventory_complete !== true || c.plan_inventory_complete !== true || c.candy_inventory_complete !== true || c.active_inventory_complete !== true ||
    c.warnings.length > 0 || !Array.isArray(c.unestimated_demand_sources) || c.unestimated_demand_sources.length > 0)
})
const recipeState = computed(() => {
  const r = result.value?.monitoring_recipe, c = recipeCoverage.value
  return r?.state !== 'previewed' ? r?.state : !c?.enforced ? 'not_enforced' : !c.can_save ? 'insufficient' : recipePartial.value ? 'partial' : 'lower_bound_fits'
})
const recipeReasons = computed(() => [...new Set([...(recipeCoverage.value?.blocking_reasons ?? []), ...(recipeCoverage.value?.warnings ?? [])])])
const recipeMetrics = computed(() => [
  ['current', result.value?.monitoring_recipe?.demand?.current_minimum_requests_per_day], ['delta', result.value?.monitoring_recipe?.demand?.delta_minimum_requests_per_day],
  ['proposed', recipeCoverage.value?.minimum_total_requests_per_day], ['capacity', recipeCoverage.value?.regular_day_capacity]
] as const)
const priceMetrics = computed<Array<[string, number]>>(() => !result.value ? [] : [
  ['saleD', result.value.report.default_d], ['threshold', result.value.report.threshold_default],
  ['minimumD', result.value.report.min_effective_d], ['minimumThreshold', result.value.report.threshold_min_d]
])
const warnings = new Set(['probe_snapshot_missing', 'probe_snapshot_stale', 'probe_failed', 'probe_unsupported', 'probe_rate_evidence_invalid', 'probe_request_scope_not_evaluated', 'manual_rate_1_suspected_unmaintained'])
const knownWarning = (warning: string) => warnings.has(warning) ? warning : 'unknown'
const formatRate = (value: number | null | undefined) => value == null ? t('upstreamOps.unknown') : new Intl.NumberFormat(undefined, { maximumFractionDigits: 8 }).format(value)
watch(productID, id => {
  selected.value = products.value.find(row => row.id === id) ?? (selected.value?.id === id ? selected.value : null)
  previewController?.abort(); previewGeneration++; busy.value = false; result.value = null; error.value = ''; page.value = 1; reviewPage.value = 1; sourcePage.value = 1; writerPage.value = 1; recipePage.value = 1
  lastPreviewPreset.value = null; sourceGroupID.value = ''; supplyRequested.value = false
  if (managementDetails.value) managementDetails.value.open = false
}, { flush: 'sync' })
function invalidateRecipePreview() {
  if (lastPreviewPreset.value === null) return
  withdrawSupply()
  previewController?.abort(); previewGeneration++; busy.value = false; replaceSources(null); error.value = ''; lastPreviewPreset.value = null
  recipeConsent.value = false; recipeDeadline.value = 0
}
watch(presetID, invalidateRecipePreview, { flush: 'sync' })
function openProducts() { if (!loadedProducts.value && !productsBusy.value) void loadProducts('') }
async function loadProducts(search: string) {
  lastSearch = search
  productsController?.abort(); productsController = new AbortController()
  const generation = ++productsGeneration
  productsBusy.value = true; productsError.value = false
  try {
    const next = await listGroups(1, 100, { search, sort_by: 'name', sort_order: 'asc' }, { signal: productsController.signal })
    if (!next || !Array.isArray(next.items) || !Number.isSafeInteger(next.total) || next.total < next.items.length ||
      next.items.some(row => !Number.isSafeInteger(row.id) || row.id < 1 || typeof row.name !== 'string' || typeof row.platform !== 'string')) throw new Error('invalid product list')
    if (alive && generation === productsGeneration) { products.value = next.items; productsTotal.value = next.total; loadedProducts.value = true }
  } catch { if (alive && generation === productsGeneration) productsError.value = true }
  finally { if (alive && generation === productsGeneration) productsBusy.value = false }
}
async function preview(preset: number | null = null) {
  if (busy.value || recipeBusy.value || !productID.value) return
  invalidateRecipe()
  withdrawSupply()
  const startedAt = Date.now()
  const id = productID.value, generation = ++previewGeneration
  previewController?.abort(); previewController = new AbortController()
  lastPreviewPreset.value = preset
  busy.value = true; error.value = ''; result.value = null; page.value = 1; reviewPage.value = 1; sourcePage.value = 1; writerPage.value = 1; recipePage.value = 1
  try {
    const next = preset === null ? await previewProcurementProductImpact(id, previewController.signal) : await previewProcurementProductImpact(id, previewController.signal, preset)
    if (!validProcurementProductImpact(next, id, preset ?? undefined)) throw new Error('invalid product impact')
    if (alive && generation === previewGeneration) {
      replaceSources(next)
      const review = next.monitoring_recipe?.application_review
      recipeDeadline.value = review ? startedAt + Date.parse(review.expires_at) - Date.parse(review.observed_at) : 0
      managementClock.value = Date.now()
    }
  } catch (e) {
    if (alive && generation === previewGeneration) {
      const status = (e as { status?: number })?.status, reason = (e as { reason?: string })?.reason
      replaceSources(null)
      error.value = reason === 'PROCUREMENT_MONITORING_RECIPE_INVALID' || reason === 'PROCUREMENT_MONITORING_RECIPE_NOT_FOUND' ? 'recipe.invalid' : status === 403 ? 'forbidden' : status === 404 ? 'notFound' : reason === 'PROCUREMENT_PRODUCT_IMPACT_TOO_LARGE' ? 'tooLarge' : 'failed'
    }
  } finally { if (alive && generation === previewGeneration) busy.value = false }
}
const journey = useAccountJourney()
watch(() => props.initialProduct, async product => {
  if (!product) { productID.value = null; return }
  if (product.id === productID.value) return
  productID.value = product.id
  selected.value = product
  const pos = journey.position()
  if (!pos?.detail || pos.product !== product.id || !pos.account) return
  // A fresh, read-only impact report: never restore a draft, selection or consent.
  await preview()
  if (!alive || productID.value !== product.id || !result.value) return
  const { account, plan, detail } = pos
  const index = detail === 'price' ? result.value.report.verdicts.findIndex(a => a.account_id === account)
    : detail === 'bound' ? sourceInventory.value?.accounts.findIndex(a => a.account_id === account)
      : result.value.management_review?.rules.findIndex(r => r.plan_id === plan && r.account_id === account)
  if (index == null || index < 0) return
  const targetPage = detail === 'price' ? page : detail === 'bound' ? sourcePage : reviewPage
  targetPage.value = Math.floor(index / pageSize) + 1
  await focusAccountLink(`impact-${detail}-${account}${plan ? `-${plan}` : ''}`)
}, { immediate: true })
onBeforeUnmount(() => { alive = false; productsController?.abort(); previewController?.abort(); presetsController?.abort() })
</script>
