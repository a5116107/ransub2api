<template>
  <details :open="!!scope || expanded || !!journey.position()?.source" class="min-w-0" :class="scope ? 'rounded-lg border border-gray-200 p-2 sm:p-3 dark:border-dark-600' : 'card p-2 sm:p-4'" data-testid="source-inventory" @toggle="opened">
    <summary class="cursor-pointer font-semibold">{{ t(p + '.title') }} <span v-if="!scope" class="ml-2 text-xs font-normal text-gray-500">{{ t(p + '.subtitle') }}</span></summary>
    <div class="mt-4 space-y-4">
      <p v-if="showForm || scope" class="text-sm text-gray-600 dark:text-gray-300">{{ t(p + '.scope') }}</p>
      <form class="grid min-w-0 grid-cols-2 items-end gap-3 lg:grid-cols-6" @submit.prevent="load(1, true)">
        <label class="col-span-2 min-w-0 text-sm lg:col-span-3">{{ t(p + '.search') }}<input v-model="search" class="input mt-1 w-full" maxlength="200" :disabled="saving" data-testid="source-search" /></label>
        <label v-if="!scope" class="col-span-2 min-w-0 text-sm lg:col-span-1">{{ t(p + '.platform') }}<select v-model="filterPlatform" class="input mt-1 w-full" :disabled="saving"><option value="">{{ t(p + '.all') }}</option><option v-for="option in CONCRETE_PLATFORM_OPTIONS" :key="option.value" :value="option.value">{{ option.label }}</option></select></label>
        <button type="submit" class="btn btn-secondary" :disabled="reading || saving" data-testid="source-refresh">{{ t(p + '.read') }}</button>
        <button v-if="!scope" type="button" class="btn btn-primary" :disabled="saving" @click="toggleForm">{{ t(p + '.register') }}</button>
      </form>
      <p v-if="snapshot && !scope && (applied.search !== search || applied.platform !== filterPlatform)" class="text-xs text-amber-800 dark:text-amber-300" role="status">{{ t(p + '.sites.unapplied') }}</p>
      <fieldset v-if="!scope && snapshot && !reading && !error" :disabled="saving" class="flex min-w-0 flex-wrap gap-2 text-sm" data-testid="source-matrix-filter">
        <legend class="sr-only">{{ t(p + '.matrix.filter') }}</legend>
        <button type="button" class="btn" :class="matrixFilter === 'all' ? 'btn-primary' : 'btn-secondary'" :aria-pressed="matrixFilter === 'all'" id="inventory-filter-all" data-testid="source-filter-all" @click="filterSites('all')">{{ inventory ? t(p + '.sites.all', { count: inventory.site_count }) : t(p + '.sites.thisPage') }}</button>
        <button type="button" class="btn" :class="matrixFilter === 'problem' ? 'btn-primary' : 'btn-secondary'" :aria-pressed="matrixFilter === 'problem'" id="inventory-filter-problem" data-testid="source-filter-problem" @click="filterSites('problem')">{{ inventory ? t(p + '.sites.affected', { count: inventory.problem_sites }) : t(p + '.matrix.problem') }}</button>
        <span v-if="inventory" class="self-center text-xs text-gray-500" data-testid="source-totals">{{ t(p + '.sites.total', { rows: inventory.rows, problems: inventory.problems }) }}</span>
        <button v-for="kind in inventory ? [] : ['listable', 'unprofitable']" :key="kind" type="button" class="btn btn-secondary" disabled :data-testid="`source-filter-${kind}`">{{ t(p + '.matrix.' + kind) }} · {{ t(p + '.matrix.pending') }}</button>
      </fieldset>
      <p v-if="reading" role="status">{{ t(p + '.loading') }}</p>
      <p v-if="error && !(submitted && showForm)" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t(p + '.' + error) }}</p>
      <p v-if="missingOrigin && !error" role="status" class="text-sm text-amber-700 dark:text-amber-300">{{ t(p + '.sites.missing') }}</p>
      <form v-if="showForm" class="space-y-4 rounded-lg border border-gray-200 p-4 dark:border-dark-600" data-testid="source-form" @submit.prevent="save">
        <div class="flex flex-wrap justify-between gap-2">
          <h3 class="font-medium">{{ t(p + '.register') }}</h3>
          <a v-if="showAccounts" href="/admin/accounts" class="text-sm text-primary-700 underline dark:text-primary-300">{{ t(p + '.claims.fromAccounts') }}</a>
        </div>
        <fieldset class="grid min-w-0 gap-3 sm:grid-cols-2" data-testid="source-step-account">
          <legend class="mb-2 text-sm font-medium">{{ t(p + '.wizard.step1') }}</legend>
          <label class="text-sm">{{ t(p + '.siteName') }}<input v-model="draft.site_name" class="input mt-1 w-full" maxlength="100" required :disabled="saving" data-testid="source-site-name" /></label>
          <label class="text-sm">{{ t(p + '.siteCode') }}<input v-model="draft.site_code" class="input mt-1 w-full" pattern="[a-z0-9][a-z0-9_-]{0,63}" maxlength="64" required :disabled="saving" data-testid="source-site-code" /><span class="mt-1 block text-xs text-gray-500">{{ t(p + '.siteCodeHelp') }}</span></label>
          <label class="text-sm">{{ t(p + '.platform') }}<select v-model="draft.platform" class="input mt-1 w-full" :disabled="saving" data-testid="source-platform"><option v-for="option in CONCRETE_PLATFORM_OPTIONS" :key="option.value" :value="option.value">{{ option.label }}</option></select></label>
          <div class="min-w-0"><label for="source-account" class="mb-1 block text-sm">{{ t(p + '.account') }}</label>
            <Select id="source-account" v-model="draft.account_id" :options="accountOptions" :aria-label="t(p + '.account')" :placeholder="t(p + '.choose')" remote searchable :loading="accountsLoading" :disabled="saving" @open="loadAccounts('')" @search="loadAccounts" />
          </div>
        </fieldset>
        <fieldset v-if="draft.account_id" class="grid min-w-0 gap-3 sm:grid-cols-2" data-testid="source-step-upstream">
          <legend class="mb-2 text-sm font-medium">{{ t(p + '.wizard.step2') }}</legend>
          <p v-if="quoteReading[draft.account_id]" role="status" class="text-sm sm:col-span-2">{{ t('common.loading') }}</p>
          <p v-else-if="quoteErrors[draft.account_id]" role="alert" class="text-sm text-red-600 sm:col-span-2 dark:text-red-400">{{ t(p + '.catalog.failed') }}</p>
          <label v-else-if="groupChoices.length" class="min-w-0 text-sm sm:col-span-2">{{ t(p + '.wizard.upstreamGroup') }}<select :value="draft.external_group_id" class="input mt-1 w-full" :disabled="saving" data-testid="source-upstream-group" @change="pickUpstreamGroup(($event.target as HTMLSelectElement).value)"><option value="">{{ t(p + '.choose') }}</option><option v-for="row in groupChoices" :key="row.id" :value="row.id">{{ row.name || row.id }} · {{ row.personal_rate === null ? t(p + '.claims.unpriced') : quoteRate(row.personal_rate) }}</option></select></label>
          <p v-else-if="currentCatalog" class="text-sm text-amber-800 sm:col-span-2 dark:text-amber-300" data-testid="source-catalog-hold">{{ t(p + (currentCatalog.status === 'ok' ? '.catalog.empty' : '.catalog.states.' + currentCatalog.status)) }}</p>
          <label class="min-w-0 text-sm">{{ t(p + '.externalID') }}<input v-model="draft.external_group_id" class="input mt-1 w-full" maxlength="256" required :disabled="saving" data-testid="source-external-id" @input="pickedGroup = ''; draft.external_group_name = ''" /></label>
          <label class="min-w-0 text-sm">{{ t(p + '.externalName') }}<input v-model="draft.external_group_name" data-testid="source-external-name" class="input mt-1 w-full" maxlength="100" :disabled="saving" /></label>
        </fieldset>
        <fieldset v-if="draft.external_group_id" class="min-w-0" data-testid="source-step-line">
          <legend class="mb-2 text-sm font-medium">{{ t(p + '.wizard.step3') }}</legend>
          <label for="source-local-group" class="mb-1 block text-sm">{{ t(p + '.localGroup') }}</label>
          <Select id="source-local-group" v-model="draft.local_group_id" :options="groupOptions" :aria-label="t(p + '.localGroup')" :placeholder="t(p + '.choose')" remote searchable :loading="groupsLoading" :disabled="saving" @open="loadGroups('')" @search="loadGroups" />
        </fieldset>
        <p v-if="optionsError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t(p + '.optionsFailed') }}</p>
        <p class="text-xs text-gray-500">{{ t(p + '.optionsScope') }}</p>
        <p v-if="saved" role="status" class="break-words text-sm text-primary-700 dark:text-primary-300" data-testid="source-saved">{{ t(p + (found ? '.registration.found' : '.saved')) }} · {{ saved.site_name }} / {{ saved.external_group_name || saved.external_group_id }} / {{ saved.account_name }}</p>
        <p v-if="submitted && error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t(p + '.' + error) }}</p>
        <div v-if="draft.account_id && draft.local_group_id && !saved" class="space-y-2 text-sm" data-testid="registration-review">
          <p v-if="reviewing" role="status">{{ t('common.loading') }}</p>
          <p v-else-if="reviewChanged && !submitted" role="alert" class="text-amber-800 dark:text-amber-300">{{ t(p + '.claims.changed') }}</p>
          <p v-else-if="review && !submitted" role="status" :class="!review.version_key && 'text-amber-800 dark:text-amber-300'">
            {{ t(p + '.registration.' + review.action) }}
            <strong v-if="existing" class="block break-words">{{ existing.site_name }} / {{ existing.external_group_name || existing.external_group_id }}</strong>
            <a v-if="showAccounts && (review.action === 'quality' || review.action === 'registered')" class="text-primary-700 underline dark:text-primary-300" :href="accountLocation(draft.account_id)" target="_blank" rel="noopener">{{ t(p + '.openAccount') }}</a>
          </p>
          <p v-else-if="!submitted" role="alert" class="text-amber-800 dark:text-amber-300">{{ t(p + '.registration.failed') }}</p>
          <button v-if="!reviewing && !saving && (!review || submitted)" type="button" class="btn btn-secondary btn-sm" data-testid="source-recheck" @click="reviewSelection">{{ t('upstreamOps.accountLink.recheck') }}</button>
        </div>
        <label v-if="review?.mixed && !reviewChanged && !submitted" class="flex items-start gap-2 text-sm text-amber-800 dark:text-amber-300"><input v-model="mixedRiskConfirmed" type="checkbox" class="mt-1" :disabled="saving" data-testid="source-mixed-risk" /><span>{{ t(p + '.wizard.mixedRisk') }}</span></label>
        <label v-show="review?.version_key && !reviewChanged && !submitted && !saved" class="flex items-start gap-2 text-sm"><input v-model="consent" type="checkbox" class="mt-1" :disabled="saving || !review?.version_key || !!submitted" data-testid="source-consent" /><span>{{ t(p + '.consent') }}</span></label>
        <div class="flex flex-wrap gap-2">
          <button v-show="!saved" type="submit" class="btn btn-primary" data-testid="source-save" :disabled="!canSave">{{ t(p + (saving ? '.saving' : '.save')) }}</button>
          <button v-if="saved" type="button" class="btn btn-primary" data-testid="source-next" @click="nextRegistration">{{ t(p + '.registration.next') }}</button>
          <button type="button" class="btn btn-secondary" :disabled="saving" @click="showForm = false">{{ t(saved ? 'common.close' : 'common.cancel') }}</button>
        </div>
      </form>
      <template v-if="snapshot && !reading && !error">
        <p v-if="!inventory" class="text-xs text-gray-500">{{ t(p + '.observed') }} {{ snapshot.observed_at }} · {{ t(p + '.page', { page: snapshot.page, total: snapshot.total }) }}</p>
        <p v-if="!sites.length && matrixFilter === 'problem' && (!inventory || !snapshot.total)" role="status" class="rounded-lg border border-dashed p-5 text-center text-sm text-gray-500" data-testid="source-filter-empty">{{ t(p + (inventory ? '.sites.noProblems' : '.matrix.noProblems')) }}</p>
        <p v-else-if="!sites.length" class="rounded-lg border border-dashed p-5 text-center text-sm text-gray-500">{{ t(p + (snapshot.total ? '.sites.missing' : '.empty')) }}</p>
        <details v-for="site in sites" :key="site.id" :open="!!scope && sites.length === 1 || inventory?.site_id === site.id" class="min-w-0 rounded-lg border border-gray-200 dark:border-dark-600" data-testid="source-site">
          <summary :id="inventory ? `inventory-site-${site.id}` : undefined" class="cursor-pointer break-words px-3 py-3 font-medium" @click="toggleSite($event, site.id)">
            {{ site.name }} <span class="inline-block max-w-full break-all align-middle text-xs font-normal text-gray-500">{{ site.code }}</span>
            <span v-if="site.summary" class="mt-1 flex flex-wrap items-center md:ml-3 md:mt-0 md:inline-flex gap-x-3 gap-y-1 text-xs font-normal text-gray-600 dark:text-gray-300">
              <span v-if="site.summary.problems" class="rounded-md bg-amber-50 px-2 py-1 font-medium text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">{{ t(p + '.sites.issueCount', { count: site.summary.problems }) }}</span>
              <span class="min-w-0 break-words">{{ site.summary.platforms.map(platformLabel).join(' · ') }}</span>
              <span>{{ t(p + '.sites.groups', { count: site.summary.groups }) }}</span>
              <span v-if="site.summary.pending">{{ t(p + '.sites.pending', { count: site.summary.pending }) }}</span>
              <span v-if="site.summary.paused">{{ t(p + '.sites.paused', { count: site.summary.paused }) }}</span>
            </span>
          </summary>
          <nav v-if="site.summary && inventory?.site_id === site.id && detailPages > 1" class="flex flex-wrap items-center gap-2 px-3 pb-2 text-sm" :aria-label="t(p + '.sites.detailPages')">
            <button class="btn btn-secondary" :disabled="saving || inventory.site_page <= 1" data-testid="site-previous" @click="openSite(site.id, inventory.site_page - 1)">{{ t('upstreamOps.previous') }}</button>
            <span>{{ t(p + '.sites.page', { page: inventory.site_page, pages: detailPages }) }}</span>
            <button class="btn btn-secondary" :disabled="saving || inventory.site_page >= detailPages" data-testid="site-next" @click="openSite(site.id, inventory.site_page + 1)">{{ t('upstreamOps.next') }}</button>
          </nav>
          <details v-for="vendor in site.vendors" :key="vendor.platform" class="min-w-0 border-t px-1 py-3 sm:px-4 dark:border-dark-600" open>
            <summary class="cursor-pointer text-sm font-medium">{{ platformLabel(vendor.platform) }}</summary>
            <section v-for="cell in vendor.cells" :key="String(cell.rate)" class="mt-3 min-w-0" data-testid="source-rate-cell">
            <h4 class="text-xs font-medium text-gray-600 dark:text-gray-300" :title="cell.rate === null ? undefined : t(p + '.matrix.rateBasis')">{{ cell.rate === null ? t(p + '.matrix.rateUnknown') : t(p + '.matrix.rate') + ' ' + cell.rate }} · {{ inventory ? t(p + '.sites.groups', { count: cell.groups.length }) : cell.groups.length }}</h4>
            <div v-for="group in cell.groups" :key="group.id" class="mt-3 min-w-0 space-y-3 rounded-lg bg-gray-50 px-1 py-3 sm:px-3 dark:bg-dark-800" data-testid="source-group">
              <h4 class="break-words font-medium">{{ group.name || group.externalID }}</h4>
              <article v-for="item in group.items" :key="item.id" class="min-w-0 space-y-2 rounded-lg bg-white px-1 py-3 sm:px-3 dark:bg-dark-700" data-testid="source-row">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="min-w-0 break-words text-sm font-medium">{{ item.account_name || t(p + '.noAccount') }}</span>
                  <span :class="statusClass(item)" class="rounded-full px-2 py-1 text-xs font-medium" data-testid="source-conclusion">{{ t(p + '.states.' + item.conclusion) }}</span>
                  <a v-if="showAccounts && !scope && item.id && !item.account_deleted" :id="`source-account-${item.id}-${item.account_id}`" :href="accountLocation(item.account_id, item.in_local_group ? item.local_group_id : null)"
                    @click="journey.visit($event, item.account_id, item.in_local_group ? item.local_group_id : null, { source: item.id, page: snapshot.page, site: inventory?.site_id, sitePage: inventory?.site_page, ...applied, problems: matrixFilter === 'problem' })" class="text-sm text-primary-700 underline dark:text-primary-300">{{ t(p + '.openAccount') }}</a>
                </div>
                <p class="break-words text-sm">{{ reason(item.reasons[0]) }}</p>
                <p v-if="inventory && selectionState(item) === 'mismatch'" class="text-sm text-red-700 dark:text-red-300">{{ t(p + '.evidence.selections.mismatch') }}</p>
                <p v-else-if="inventory && (selectionState(item) === 'expired' || modelState(item) === 'expired')" class="text-sm text-amber-800 dark:text-amber-300">{{ t(p + '.sites.expired') }}</p>
                <component :is="inventory ? 'details' : 'div'" class="min-w-0 space-y-2">
                  <summary v-if="inventory" class="cursor-pointer text-sm text-gray-600 dark:text-gray-300">{{ t(p + '.sites.details') }}</summary>
                  <p class="break-all text-xs text-gray-500">{{ t(p + '.externalID') }} {{ group.externalID }} · {{ t(p + '.localGroup') }} {{ group.localName }}</p>
                <p v-if="item.evidence" class="break-words text-sm" :class="item.evidence.selection.status === 'mismatch' ? 'text-red-700 dark:text-red-300' : 'text-gray-700 dark:text-gray-300'" data-testid="source-selection">{{ t(p + '.evidence.selectionTitle') }}：{{ t(p + '.evidence.selections.' + selectionState(item)) }}</p>
                <details class="text-xs text-gray-500"><summary class="cursor-pointer">{{ t(p + '.details') }}</summary><dl class="mt-2 space-y-1">
                  <div><dt class="inline">{{ t(p + '.route') }}：</dt><dd class="inline">{{ t(p + '.routes.' + item.route_identity) }}</dd></div>
                  <div><dt class="inline">{{ t(p + '.fixedGroup') }}：</dt><dd class="inline">{{ t(p + '.unverified') }}</dd></div>
                  <div v-for="code in item.reasons.slice(1)" :key="code"><dd>{{ reason(code) }}</dd></div>
                  <div><dt class="inline">{{ t(p + '.updated') }}：</dt><dd class="inline">{{ item.updated_at }}</dd></div>
                </dl></details>
                <details v-if="item.evidence" :open="!!scope && snapshot.items.length === 1" class="min-w-0 rounded-lg border border-gray-200 px-1 py-3 sm:px-3 text-sm dark:border-dark-600" data-testid="source-model-evidence">
                  <summary class="cursor-pointer font-medium">{{ t(p + '.evidence.modelsTitle') }} · {{ t(p + '.evidence.modelStates.' + modelState(item)) }}</summary>
                  <div class="mt-3 min-w-0 space-y-3">
                    <p v-if="cell.rate !== null" class="text-xs text-gray-500">{{ t(p + '.matrix.rateBasis') }}</p>
                    <p class="text-xs text-gray-500">{{ t(p + '.evidence.scope') }}</p>
                    <p v-if="item.evidence.selection.group_id" class="break-all text-xs">{{ t(p + '.externalID') }}：{{ item.evidence.selection.group_id }}</p>
                    <p v-if="item.evidence.selection.observed_at" class="text-xs text-gray-500">{{ t(p + '.evidence.selectionAt') }} {{ formatDateTimeToMinute(item.evidence.selection.observed_at, locale) }} · {{ t(p + '.catalog.expires') }} {{ formatDateTimeToMinute(item.evidence.selection.expires_at, locale) }}</p>
                    <p v-if="item.evidence.models.observed_at" class="break-words text-xs text-gray-500">{{ t(p + '.evidence.declarationAt') }} {{ formatDateTimeToMinute(item.evidence.models.observed_at, locale) }} · {{ t(p + '.catalog.expires') }} {{ formatDateTimeToMinute(item.evidence.models.expires_at, locale) }} · {{ item.evidence.models.source_version }}</p>
                    <template v-if="modelState(item) === 'declared' && item.evidence.models.entries.length">
                      <label class="block text-sm">{{ t(p + '.evidence.findModel') }}<input v-model="modelSearch[item.id]" class="input mt-1 w-full" maxlength="200" @input="modelPages[item.id] = 1" /></label>
                      <article v-for="(entry, index) in visibleModels(item)" :key="index" class="min-w-0 space-y-1 rounded-lg bg-gray-50 px-1 py-3 sm:px-3 text-xs dark:bg-dark-800" data-testid="source-model-scope">
                        <p class="break-all font-medium">{{ entry.model }}</p><p :class="entry.conclusion === 'conflict' || entry.conclusion === 'excluded' ? 'text-red-700 dark:text-red-300' : 'text-amber-800 dark:text-amber-300'" data-testid="source-model-verdict">{{ t(p + '.evidence.verdicts.' + entry.conclusion) }}</p>
                        <p data-testid="source-model-capability">{{ t('admin.accounts.upstreamBilling.manualApplicability.capability') }}：{{ t('admin.accounts.upstreamBilling.manualApplicability.' + (entry.capability === 'client_function' ? 'capabilityFunctions' : 'capabilityText')) }}</p>
                        <p class="break-words">{{ t(p + '.evidence.protocol') }}：{{ entry.protocol }} · {{ t(p + '.evidence.tier') }}：{{ entry.service_tier }}</p><p class="break-words">{{ t(p + '.evidence.effort') }}：{{ entry.reasoning_effort }} · {{ t(p + '.evidence.context') }}：{{ entry.context }}</p>
                        <p v-if="['messages_http', 'gemini_http'].includes(entry.protocol)" class="break-words text-xs" data-testid="native-declaration-scope">{{ t('admin.accounts.upstreamBilling.manualApplicability.nativeScope', { speed: entry.speed || t('admin.accounts.upstreamBilling.manualApplicability.summaryAbsent'), mode: entry.thinking_mode || t('admin.accounts.upstreamBilling.manualApplicability.summaryAbsent'), budget: entry.thinking_budget ?? '—', options: t('admin.accounts.upstreamBilling.manualApplicability.' + (entry.protocol_options ? 'nativeOptionsBound' : 'nativeOptionsUnknown')) }) }}</p>
                        <p v-if="entry.reasoning_summary">{{ t('admin.accounts.upstreamBilling.manualApplicability.summary') }}：{{ entry.reasoning_summary }}</p><p v-if="entry.text_verbosity">{{ t('admin.accounts.upstreamBilling.manualApplicability.verbosity') }}：{{ entry.text_verbosity }}</p><p v-if="entry.include_encrypted_content">{{ t('admin.accounts.upstreamBilling.manualApplicability.encrypted') }}</p>
                        <details v-if="entry.unit_quote" class="border-t border-gray-200 pt-2 dark:border-dark-600" data-testid="source-unit-quote">
                          <summary class="cursor-pointer font-medium">{{ t(p + '.unitQuote.title') }} · {{ t(p + '.unitQuote.states.' + unitQuoteState(item, entry.unit_quote)) }}</summary>
                          <div class="mt-2 space-y-2">
                            <p class="text-amber-800 dark:text-amber-300">{{ t(p + '.unitQuote.scope') }}</p>
                            <template v-if="entry.unit_quote.components.length && unitQuoteState(item, entry.unit_quote) !== 'evidence_expired'">
                              <p>{{ t(p + '.unitQuote.unit') }}</p>
                              <dl class="grid min-w-0 grid-cols-2 gap-3"><div v-for="component in entry.unit_quote.components" :key="component.code" class="min-w-0"><dt>{{ t(p + '.unitQuote.components.' + component.code) }}</dt><dd class="break-words font-medium" data-testid="source-unit-amount">{{ unitAmount(component.amount) }}</dd><dd v-if="component.status !== 'estimated'" class="mt-1 text-gray-500">{{ t(p + '.unitQuote.componentStates.' + component.status) }}</dd></div></dl>
                              <p>{{ t(p + '.unitQuote.groupRate') }} {{ entry.unit_quote.effective_group_rate }}</p>
                              <p v-if="entry.unit_quote.catalog_updated_at" class="text-gray-500">{{ t(p + '.unitQuote.updated') }} {{ formatDateTimeToMinute(entry.unit_quote.catalog_updated_at, locale) }}</p>
                              <details class="text-gray-500"><summary class="cursor-pointer">{{ t(p + '.unitQuote.version') }}</summary><code class="mt-1 block break-all">{{ entry.unit_quote.baseline_hash }}</code></details>
                            </template>
                            <details v-if="entry.unit_quote.reference_comparison && unitQuoteState(item, entry.unit_quote) !== 'evidence_expired'" data-testid="source-price-reference">
                              <summary class="cursor-pointer font-medium">{{ t(p + '.unitQuote.reference.' + (entry.unit_quote.reference_comparison.version === 2 ? 'ceilingTitle' : 'title')) }} · {{ t(p + '.unitQuote.reference.states.' + entry.unit_quote.reference_comparison.state) }}</summary>
                              <p class="mt-2 text-gray-500">{{ t(p + '.unitQuote.reference.' + (entry.unit_quote.reference_comparison.version === 2 ? 'ceilingScope' : 'scope')) }}</p>
                              <p class="mt-2 text-amber-800 dark:text-amber-300" data-testid="source-fee-boundary">{{ t(p + '.unitQuote.reference.feeBoundary') }}</p>
                              <dl class="mt-2 space-y-2"><div v-for="component in entry.unit_quote.reference_comparison.components" :key="component.code" data-testid="source-price-reference-component">
                                <dt class="font-medium">{{ t(p + '.unitQuote.components.' + component.code) }} · {{ t(p + '.unitQuote.reference.components.' + component.state) }}</dt>
                                <dd class="break-words">{{ t(p + '.unitQuote.reference.supplier') }} {{ component.supplier_price ?? '—' }} · {{ t(p + '.unitQuote.reference.catalog') }} {{ component.catalog_price ?? '—' }}</dd>
                              </div></dl>
                            </details>
                          </div>
                        </details>
                        <button type="button" class="btn btn-secondary" :aria-expanded="selectedModel === entry" :disabled="!!writingProductID"
                          :data-testid="selectedModel === entry ? 'source-monitoring-hide' : 'source-monitoring-read'" @click="selectedModel = selectedModel === entry ? null : entry">
                          {{ t(p + '.modelMonitoring.' + (selectedModel === entry ? 'hide' : 'show')) }}
                        </button>
                        <ProcurementSourceModelMonitoring v-if="selectedModel === entry" read-on-open :item="item" :entry="entry" :product="scope?.product" :scope-locked="scopeLocked"
                          :writing-product-id="writingProductID" @refresh="refreshRegistration" @scope-changed="scopeChanged" />
                      </article>
                      <p v-if="!filteredModels(item).length" class="text-xs text-gray-500">{{ t(p + '.evidence.noMatch') }}</p>
                      <nav v-if="filteredModels(item).length > 10" class="flex flex-wrap items-center gap-2" :aria-label="t(p + '.evidence.pagination')"><button type="button" class="btn btn-secondary" :disabled="(modelPages[item.id] ?? 1) <= 1" @click="modelPages[item.id] = (modelPages[item.id] ?? 1) - 1">{{ t('upstreamOps.previous') }}</button><span>{{ modelPages[item.id] ?? 1 }} / {{ Math.ceil(filteredModels(item).length / 10) }}</span><button type="button" class="btn btn-secondary" :disabled="(modelPages[item.id] ?? 1) * 10 >= filteredModels(item).length" @click="modelPages[item.id] = (modelPages[item.id] ?? 1) + 1">{{ t('upstreamOps.next') }}</button></nav>
                    </template>
                    <p v-else class="text-xs text-amber-800 dark:text-amber-300">{{ t(p + '.evidence.noCurrentScopes') }}</p>
                  </div>
                </details>
                <details v-if="!scope && item.account_id && !item.account_deleted" class="min-w-0 rounded-lg border border-gray-200 p-3 text-sm dark:border-dark-600" :data-testid="`source-quote-${item.account_id}`" @toggle="quoteOpened($event, item)">
                  <summary class="cursor-pointer font-medium">{{ t(p + '.catalog.title') }}</summary>
                  <div class="mt-3 min-w-0 space-y-3">
                    <button type="button" class="btn btn-secondary" :disabled="quoteReading[item.account_id]" data-testid="source-quote-refresh" @click="refreshQuote(item)">{{ t(p + '.catalog.read') }}</button>
                    <p v-if="quoteReading[item.account_id]" role="status">{{ t('common.loading') }}</p>
                    <p v-else-if="quoteErrors[item.account_id]" role="alert" class="text-red-600 dark:text-red-400">{{ t(p + '.catalog.failed') }}</p>
                    <template v-else-if="quotes[item.account_id]">
                      <p class="font-medium" :class="quotes[item.account_id]!.catalog.status === 'ok' ? 'text-primary-700 dark:text-primary-300' : 'text-amber-700 dark:text-amber-300'" data-testid="source-quote-status">{{ t(p + '.catalog.states.' + quotes[item.account_id]!.catalog.status) }}</p>
                      <p class="text-xs text-gray-500">{{ t(p + '.catalog.' + quotes[item.account_id]!.catalog.scope) }}</p>
                      <p v-if="quotes[item.account_id]!.catalog.received_at" class="break-words text-xs text-gray-500">{{ t(p + '.catalog.lastRead') }} {{ formatDateTimeToMinute(quotes[item.account_id]!.catalog.received_at, locale) }} · {{ t(p + '.catalog.expires') }} {{ formatDateTimeToMinute(quotes[item.account_id]!.catalog.fresh_until, locale) }}</p>
                      <label class="block">{{ t(p + '.catalog.find') }}<input v-model="quoteSearch[item.account_id]" class="input mt-1 w-full" maxlength="256" @input="quotePages[item.account_id] = 1" /></label>
                      <div v-for="groupQuote in visibleQuotes(item.account_id)" :key="groupQuote.id" class="min-w-0 space-y-1 rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
                        <p class="break-words font-medium">{{ groupQuote.name || groupQuote.id }}</p><p class="break-all text-xs text-gray-500">{{ groupQuote.id }}</p>
                        <dl class="flex flex-wrap gap-x-5 gap-y-1"><div><dt class="text-xs text-gray-500">{{ t(p + '.catalog.personal') }}</dt><dd class="font-medium" data-testid="source-personal-rate">{{ quoteRate(groupQuote.personal_rate) }}</dd></div><div><dt class="text-xs text-gray-500">{{ t(p + '.catalog.public') }}</dt><dd data-testid="source-public-rate">{{ quoteRate(groupQuote.public_rate) }}</dd></div></dl>
                      </div>
                      <p v-if="!filteredQuotes(item.account_id).length" class="text-gray-500">{{ t(p + '.catalog.empty') }}</p>
                      <nav v-if="filteredQuotes(item.account_id).length > 20" class="flex flex-wrap items-center gap-2" :aria-label="t(p + '.catalog.pagination')"><button type="button" class="btn btn-secondary" :disabled="(quotePages[item.account_id] ?? 1) <= 1" @click="quotePages[item.account_id] = (quotePages[item.account_id] ?? 1) - 1">{{ t('upstreamOps.previous') }}</button><span>{{ quotePages[item.account_id] ?? 1 }} / {{ Math.ceil(filteredQuotes(item.account_id).length / 20) }}</span><button type="button" class="btn btn-secondary" :disabled="(quotePages[item.account_id] ?? 1) * 20 >= filteredQuotes(item.account_id).length" @click="quotePages[item.account_id] = (quotePages[item.account_id] ?? 1) + 1">{{ t('upstreamOps.next') }}</button></nav>
                      <details><summary class="cursor-pointer">{{ t(p + '.catalog.changes') }} · {{ quotes[item.account_id]!.catalog.changes.length }}</summary>
                        <p class="mt-2 text-xs text-gray-500">{{ t(p + '.catalog.historyLimit') }}</p>
                        <p v-if="!quotes[item.account_id]!.catalog.changes.length" class="mt-2 text-xs text-gray-500">{{ t(p + '.catalog.noChanges') }}</p>
                        <ol class="mt-2 space-y-2"><li v-for="(change, index) in quotes[item.account_id]!.catalog.changes" :key="index" class="break-words rounded bg-gray-50 p-2 text-xs dark:bg-dark-800"><span class="font-medium">{{ t(p + '.catalog.kinds.' + change.kind) }}</span> · {{ change.group_id }} · {{ formatDateTimeToMinute(change.at, locale) }}<br />{{ t(p + '.catalog.personal') }} {{ quoteRate(change.before?.personal_rate ?? null) }} → {{ quoteRate(change.after?.personal_rate ?? null) }}<template v-if="change.before?.name !== change.after?.name"><br />{{ change.before?.name || '—' }} → {{ change.after?.name || '—' }}</template><template v-if="change.before?.public_rate !== change.after?.public_rate"><br />{{ t(p + '.catalog.public') }} {{ quoteRate(change.before?.public_rate ?? null) }} → {{ quoteRate(change.after?.public_rate ?? null) }}</template></li></ol>
                      </details>
                      <div class="space-y-1 border-t border-gray-200 pt-3 text-xs dark:border-dark-600"><p class="font-medium">{{ t(p + '.catalog.impact') }}</p><p class="text-gray-500">{{ t(p + '.catalog.impactScope') }}</p><p>{{ t(p + '.catalog.sources') }}：{{ quotes[item.account_id]!.impact.sources.map(row => row.name).join(' · ') || '—' }}</p><p>{{ t(p + '.catalog.products') }}：{{ quotes[item.account_id]!.impact.products.map(row => row.name).join(' · ') || '—' }}</p><p v-if="quotes[item.account_id]!.impact.truncated" class="text-amber-700 dark:text-amber-300">{{ t(p + '.catalog.truncated') }}</p></div>
                    </template>
                  </div>
                </details>
                <div v-if="!scope && item.id" class="flex flex-wrap gap-3 text-xs">
                  <button type="button" :disabled="saving || uncertain" class="text-primary-700 underline disabled:opacity-50 dark:text-primary-300" @click="pending = { item, kind: 'toggle' }">{{ t(p + (item.enabled ? '.pause' : '.resume')) }}</button>
                  <button type="button" :disabled="saving || uncertain" class="text-red-600 underline disabled:opacity-50 dark:text-red-400" @click="pending = { item, kind: 'remove' }">{{ t(p + '.remove') }}</button>
                </div>
                </component>
              </article>
            </div>
            </section>
          </details>
        </details>
        <nav v-if="!inventory || snapshot.page > 1 || snapshot.total > snapshot.page_size" class="flex flex-wrap items-center gap-3" :aria-label="t(p + (inventory ? '.sites.pages' : '.pagination'))">
          <button class="btn btn-secondary" :disabled="reading || saving || snapshot.page <= 1" data-testid="source-previous" @click="load(snapshot.page - 1)">{{ t('upstreamOps.previous') }}</button>
          <span class="text-sm">{{ inventory ? t(p + '.sites.page', { page: snapshot.page, pages: Math.ceil(snapshot.total / snapshot.page_size) }) : t(p + '.page', { page: snapshot.page, total: snapshot.total }) }}</span>
          <button class="btn btn-secondary" :disabled="reading || saving || snapshot.page * snapshot.page_size >= snapshot.total" data-testid="source-next" @click="load(snapshot.page + 1)">{{ t('upstreamOps.next') }}</button>
        </nav>
        <p v-if="inventory" class="text-xs text-gray-500">{{ t(p + '.observed') }} {{ formatDateTimeToMinute(snapshot.observed_at, locale) }}</p>
      </template>
      <ConfirmDialog :show="!!pending" :title="t(p + '.confirmTitle')" :message="t(p + '.confirmAction')" :danger="pending?.kind === 'remove'" @confirm="mutate" @cancel="pending = null" />
    </div>
  </details>
</template>

<script setup lang="ts">
import { accountLocation, focusAccountLink, journeyOwner, useAccountJourney } from '@/router/upstreamWorkbench'
import { computed, inject, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import { CONCRETE_PLATFORM_OPTIONS } from '@/constants/platforms'
import { formatDateTimeToMinute } from '@/utils/format'
import { useProcurementQuotes } from '@/composables/useProcurementQuotes'
import { prepareRegistration, inspectRegistration, confirmedRegistration, saveRegistration, type RegistrationAttempt } from '@/utils/procurementRegistration'
import { useSmartToolVisibility } from '@/utils/smartOpsSidebar'
import { useObservationClock } from '@/composables/useObservationClock'
import { useProcurementConsentGroup } from '@/composables/useProcurementConsentGroup'
import { list as listGroups } from '@/api/admin/groups'
import { list as listAccounts } from '@/api/admin/accounts'
import {
  listProcurementSources, type ProcurementRegistration, getProcurementSource, setProcurementSourceEnabled, deleteProcurementSource,
  type ProcurementSourceMapping, type ProcurementSourcePage, type ProcurementSiteSummary, type ProcurementSourceUnitQuote
} from '@/api/admin/procurementSources'
import type { AccountListItem, AdminGroup, GroupPlatform, UpstreamBillingApplicabilityEntry } from '@/types'
import ProcurementSourceModelMonitoring from './ProcurementSourceModelMonitoring.vue'
import type { ProcurementManagementState } from '@/api/admin/procurementCatalog'

const { t, locale } = useI18n(), p = 'upstreamOps.sources'
const toolVisible = useSmartToolVisibility()
const showAccounts = computed(() => toolVisible('/admin/accounts'))
const { scope, scopeLocked, expanded } = defineProps<{ expanded?: boolean; scope?: { product: Pick<AdminGroup, 'id' | 'name' | 'platform'>; groupID: number }; scopeLocked?: boolean }>()
const emit = defineEmits<{ scopeChanged: [productID: number, state: ProcurementManagementState | 'saving' | null] }>()
const writingProductID = ref<number | null>(null)
function scopeChanged(id: number, state: ProcurementManagementState | 'saving' | null) {
  writingProductID.value = state === 'saving' ? id : null
  emit('scopeChanged', id, state)
}
const { observedNow, observe, clear: clearClock } = useObservationClock()
const currentUntil = (until: string | null | undefined) => typeof until === 'string' && Date.parse(until) > observedNow.value
function selectionState(item: ProcurementSourceMapping) {
  const selection = item.evidence?.selection
  return selection && ['supplier_declared', 'receipt_confirmed'].includes(selection.status) && !currentUntil(selection.expires_at) ? 'expired' : selection?.status
}
function modelState(item: ProcurementSourceMapping) {
  const models = item.evidence?.models
  return models?.status === 'declared' && !currentUntil(models.expires_at) ? 'expired' : models?.status
}
function unitQuoteState(item: ProcurementSourceMapping, quote: ProcurementSourceUnitQuote) {
  return (['estimated', 'partial'].includes(quote.status) || quote.reference_comparison !== undefined) &&
    (!currentUntil(quote.expires_at) || !['supplier_declared', 'receipt_confirmed'].includes(selectionState(item) ?? '') || modelState(item) !== 'declared') ? 'evidence_expired' : quote.status
}
const unitAmount = (value: number | null) => value === null ? '—' : new Intl.NumberFormat(locale.value, { maximumSignificantDigits: 8 }).format(value)
const search = ref(''), filterPlatform = ref(''), snapshot = ref<ProcurementSourcePage | null>(null)
const applied = ref({ search: '', platform: '' })
const missingOrigin = ref(false)
const inventory = computed(() => snapshot.value?.inventory)
const detailPages = computed(() => {
  const data = inventory.value, site = data?.sites.find(s => s.id === data.site_id)
  return data && site ? Math.ceil((data.problems_only ? site.problems : site.rows) / snapshot.value!.page_size) : 0
})
// The filter counts registration issues, not qualification or margin.
const matrixFilter = ref<'all' | 'problem'>('all')
const { consentFor } = useProcurementConsentGroup()
const consent = consentFor('registration')
const reading = ref(false), saving = ref(false), showForm = ref(false), uncertain = ref(false), error = ref(''), optionsError = ref(false)
const saved = ref<ProcurementSourceMapping | null>(null), found = ref(false), mixedRiskConfirmed = ref(false)
const review = ref<ProcurementRegistration | null>(null), reviewing = ref(false)
const existing = ref<ProcurementSourceMapping | null>(null)
const submitted = ref<RegistrationAttempt | null>(null)
let reviewController: AbortController | undefined
const blankRegistration = { site_code: '', site_name: '', platform: 'openai', external_group_id: '', external_group_name: '', local_group_id: 0, account_id: 0 }
const draft = reactive({ ...blankRegistration })
const groups = ref<AdminGroup[]>([]), accounts = ref<AccountListItem[]>([]), groupsLoading = ref(false), accountsLoading = ref(false)
const pending = ref<{ item: ProcurementSourceMapping; kind: 'remove' | 'toggle' } | null>(null)
const { quotes, quoteErrors, quoteReading, readQuote, clearQuotes, expire } = useProcurementQuotes()
const pickedGroup = ref('')
const currentCatalog = computed(() => quotes[draft.account_id]?.catalog)
const groupChoices = computed(() => currentCatalog.value?.status === 'ok' ? currentCatalog.value.groups : [])
watch(groupChoices, choices => {
  if (!pickedGroup.value || saved.value || submitted.value) return
  const selected = choices.find(row => row.id === pickedGroup.value)
  if (!selected || selected.name !== draft.external_group_name) pickUpstreamGroup('')
}, { flush: 'sync' })
const quotePages = reactive<Record<number, number>>({}), quoteSearch = reactive<Record<number, string>>({})
const modelPages = reactive<Record<number, number>>({}), modelSearch = reactive<Record<number, string>>({})
// Keep only the selected declaration alive, even for same-name models.
const selectedModel = shallowRef<UpstreamBillingApplicabilityEntry | null>(null)
watch([snapshot, modelSearch, modelPages], () => { selectedModel.value = null }, { flush: 'sync' })
const filteredModels = (item: ProcurementSourceMapping) => (item.evidence?.models.entries ?? []).filter(row => `${row.model} ${row.service_tier} ${row.protocol}`.toLowerCase().includes((modelSearch[item.id] ?? '').trim().toLowerCase()))
const visibleModels = (item: ProcurementSourceMapping) => filteredModels(item).slice(((modelPages[item.id] ?? 1) - 1) * 10, (modelPages[item.id] ?? 1) * 10)
function quoteOpened(event: Event, item: ProcurementSourceMapping) {
  if ((event.target as HTMLDetailsElement).open && !quotes[item.account_id] && !quoteReading[item.account_id]) void refreshQuote(item)
}
function refreshQuote(item: ProcurementSourceMapping) {
  quotePages[item.account_id] = 1
  return readQuote(item.account_id, item.platform)
}
const quoteRate = (rate: number | null) => rate === null ? '—' : String(rate)
const filteredQuotes = (id: number) => (quotes[id]?.catalog.groups ?? []).filter(row => `${row.id} ${row.name}`.toLowerCase().includes((quoteSearch[id] ?? '').trim().toLowerCase()))
const visibleQuotes = (id: number) => filteredQuotes(id).slice(((quotePages[id] ?? 1) - 1) * 20, (quotePages[id] ?? 1) * 20)
function clearSourceDetails() { clearQuotes(); for (const state of [quotePages, quoteSearch, modelPages, modelSearch]) for (const key of Object.keys(state)) delete state[Number(key)] }
let alive = true, hasOpened = false, generation = 0, groupsGeneration = 0, accountsGeneration = 0
let controller: AbortController | undefined, groupsController: AbortController | undefined, accountsController: AbortController | undefined
watch(() => draft.platform, () => { draft.local_group_id = 0; draft.account_id = 0; groups.value = []; accounts.value = []; groupsController?.abort(); groupsGeneration++; accountsController?.abort(); accountsGeneration++ })
watch(() => draft.account_id, id => { draft.external_group_id = ''; draft.external_group_name = ''; draft.local_group_id = 0; pickedGroup.value = ''; if (id) void readQuote(id, draft.platform) })
function pickUpstreamGroup(id: string) {
  const quote = groupChoices.value.find(row => row.id === id)
  pickedGroup.value = quote?.id ?? ''
  draft.external_group_id = quote?.id ?? ''; draft.external_group_name = quote?.name ?? ''
}
watch(draft, () => {
  consent.value = false; saved.value = null; mixedRiskConfirmed.value = false
  if (submitted.value) {
    const prior = submitted.value.command
    submitted.value = null; uncertain.value = false; error.value = ''
    if (draft.account_id === prior.account_id && draft.local_group_id === prior.local_group_id && draft.platform === prior.platform) void reviewSelection()
  }
})
watch([showForm, () => draft.platform, () => draft.account_id, () => draft.local_group_id], reviewSelection)
const reviewChanged = computed(() => {
  const checked = review.value
  if (!checked?.version_key || checked.account_name === undefined && checked.local_group_name === undefined) return false
  return checked.account_name !== accounts.value.find(row => row.id === draft.account_id)?.name ||
    checked.local_group_name !== groups.value.find(row => row.id === draft.local_group_id)?.name
})
watch(reviewChanged, () => { consent.value = false; mixedRiskConfirmed.value = false }, { flush: 'sync' })
const canSave = computed(() => !!(showForm.value && !reviewChanged.value && !saving.value && !reading.value && !uncertain.value && !submitted.value &&
  !reviewing.value && !saved.value && consent.value && draft.external_group_id && review.value?.version_key &&
  (review.value.action === 'join' || review.value.action === 'declare') && (!review.value.mixed || mixedRiskConfirmed.value)))

async function reviewSelection() {
  reviewController?.abort()
  review.value = null; existing.value = null; reviewing.value = false; consent.value = false; mixedRiskConfirmed.value = false
  const { account_id, local_group_id, platform } = draft
  if (!showForm.value || !account_id || !local_group_id) return
  const signal = (reviewController = new AbortController()).signal
  const last = submitted.value
  reviewing.value = true
  try {
    const { current, existing: read } = await inspectRegistration({ account_id, local_group_id, platform }, signal)
    if (signal.aborted || submitted.value !== last) return
    review.value = current
    existing.value = read
    if (read && last && confirmedRegistration(read, last)) {
      saved.value = read; found.value = true
      matrixFilter.value = 'all'; await load(1)
    }
    if (!last || signal.aborted || submitted.value !== last) return
    submitted.value = null; uncertain.value = false
    if (['conflict', 'saveUnconfirmed', 'forbidden'].includes(error.value)) error.value = ''
  } catch {
    if (!signal.aborted) review.value = null
  } finally {
    if (!signal.aborted) reviewing.value = false
  }
}
const groupOptions = computed(() => groups.value.map(row => ({ value: row.id, label: `${row.name} · #${row.id}` })))
const accountOptions = computed(() => accounts.value.map(row => ({ value: row.id, label: `${row.name} · #${row.id}` })))
// Rate cells use only the effective supplier quote from current, valid selection evidence; anything else is unknown.
function groupRate(item: ProcurementSourceMapping): number | null {
  const s = item.evidence?.selection, r = s?.effective_group_rate
  return s && ['supplier_declared', 'receipt_confirmed'].includes(selectionState(item) ?? '') && typeof r === 'number' && Number.isFinite(r) && r >= 0 ? r : null
}
const sites = computed(() => {
  type Group = { id: number; name: string; externalID: string; localName: string; items: ProcurementSourceMapping[] }
  type Cell = { rate: number | null; groups: Group[] }
  const out: Array<{ id: number; code: string; name: string; summary?: ProcurementSiteSummary; vendors: Array<{ platform: string; cells: Cell[] }> }> =
    inventory.value?.sites.map(summary => ({ id: summary.id, code: summary.code, name: summary.name, summary, vendors: [] })) ?? []
  for (const item of snapshot.value?.items ?? []) {
    if (!inventory.value && matrixFilter.value === 'problem' && !['blocked', 'review_required'].includes(item.conclusion)) continue
    let site = out.find(row => row.id === item.site_id)
    if (!site) { site = { id: item.site_id, code: item.site_code, name: item.site_name, vendors: [] }; out.push(site) }
    let vendor = site.vendors.find(row => row.platform === item.platform)
    if (!vendor) { vendor = { platform: item.platform, cells: [] }; site.vendors.push(vendor) }
    const rate = groupRate(item)
    let cell = vendor.cells.find(row => row.rate === rate)
    if (!cell) { cell = { rate, groups: [] }; vendor.cells.push(cell); vendor.cells.sort((a, b) => a.rate === null ? 1 : b.rate === null ? -1 : a.rate - b.rate) }
    let group = cell.groups.find(row => row.id === item.source_group_id)
    if (!group) { group = { id: item.source_group_id, name: item.external_group_name, externalID: item.external_group_id, localName: item.local_group_name, items: [] }; cell.groups.push(group) }
    group.items.push(item)
  }
  return out
})
const knownReasons = new Set(['fixed_group_selection_unverified', 'source_mapping_paused', 'source_account_not_mapped', 'source_account_deleted', 'local_group_deleted', 'source_platform_mismatch', 'source_account_not_in_local_group', 'source_account_inactive', 'local_group_inactive', 'source_account_route_changed', 'source_account_route_unknown'])
const reason = (code?: string) => t(p + '.reasons.' + (knownReasons.has(code ?? '') ? code : 'unknown'))
const platformLabel = (platform: string) => CONCRETE_PLATFORM_OPTIONS.find(option => option.value === platform)?.label ?? platform
const statusClass = (item: ProcurementSourceMapping) => item.conclusion === 'blocked'
  ? 'bg-red-50 text-red-800 dark:bg-red-900/20 dark:text-red-200'
  : item.conclusion === 'paused' ? 'bg-gray-100 text-gray-700 dark:bg-dark-600 dark:text-gray-200' : 'bg-amber-50 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200'
const status = (e: unknown) => (e as { status?: number; response?: { status?: number } })?.status ?? (e as { response?: { status?: number } })?.response?.status
function filterSites(filter: 'all' | 'problem') {
  if (saving.value || reading.value || matrixFilter.value === filter) return
  matrixFilter.value = filter
  if (inventory.value) void load().then(async ok => {
    if (!ok) return
    await nextTick()
    if (alive) document.getElementById(`inventory-filter-${filter}`)?.focus()
  })
}
function toggleSite(event: MouseEvent, id: number) {
  if (!inventory.value) return
  event.preventDefault()
  if (saving.value || reading.value) return
  if (inventory.value.site_id === id && snapshot.value) {
    clearSourceDetails(); clearClock()
    snapshot.value = { ...snapshot.value, items: [], inventory: { ...inventory.value, site_id: 0, site_page: 0 } }
    return
  }
  void openSite(id, 1)
}
function refreshRegistration() {
  if (saving.value || !snapshot.value) return
  const current = inventory.value
  if (current?.site_id) void openSite(current.site_id, current.site_page)
  else void load(snapshot.value.page)
}
async function openSite(id: number, page: number) {
  if (!snapshot.value || saving.value || reading.value) return
  if (await load(snapshot.value.page, false, { site_id: id, site_page: page })) {
    await nextTick()
    document.getElementById(`inventory-site-${id}`)?.focus()
  }
}
async function load(page = 1, explicit = false, detail?: { site_id: number; site_page: number }, oldPosition = false): Promise<boolean> {
  const seq = ++generation
  clearClock()
  clearSourceDetails()
  controller?.abort(); controller = new AbortController()
  reading.value = true; error.value = ''; snapshot.value = null; missingOrigin.value = false
  if (explicit) matrixFilter.value = 'all'
  if (explicit) applied.value = { search: search.value, platform: scope?.product.platform ?? filterPlatform.value }
  const started = performance.now()
  try {
    const next = await listProcurementSources({ ...applied.value, page, page_size: 20,
      ...(scope ? { local_group_id: scope.groupID } : oldPosition ? {} : { view: matrixFilter.value === 'problem' ? 'problems' : 'sites', ...detail }) }, controller.signal)
    if (!alive || seq !== generation) return false
    if (next.items.length) observe(next.observed_at, started)
    snapshot.value = next
    if (explicit) {
      uncertain.value = false; saved.value = null
      if (submitted.value && showForm.value) void reviewSelection()
    }
    return true
  } catch (e) {
    if (alive && seq === generation) {
      const code = status(e)
      error.value = code === 403 ? 'forbidden' : code === 422 ? 'sites.narrow' : code === 409 && detail ? 'sites.missing' : 'failed'
    }
    return false
  } finally { if (alive && seq === generation) reading.value = false }
}
const journey = useAccountJourney()
const owner = inject(journeyOwner, () => undefined)
watch(owner, () => {
  reviewController?.abort(); groupsController?.abort(); accountsController?.abort(); controller?.abort()
  generation++; groupsGeneration++; accountsGeneration++
  clearSourceDetails(); clearClock()
  showForm.value = false; submitted.value = null; saved.value = null; existing.value = null; review.value = null
  snapshot.value = null; pending.value = null; groups.value = []; accounts.value = []
  reading.value = false; groupsLoading.value = false; accountsLoading.value = false; uncertain.value = false; error.value = ''
  Object.assign(draft, blankRegistration)
}, { flush: 'sync' })
onMounted(async () => {
  const pos = journey.position()
  if (scope) return
  if (!pos?.source || typeof pos.page !== 'number' || !Number.isSafeInteger(pos.page) || pos.page < 1) {
    if (expanded && !hasOpened) { hasOpened = true; await load() }
    return
  }
  hasOpened = true
  search.value = typeof pos.search === 'string' ? pos.search.slice(0, 200) : ''
  filterPlatform.value = CONCRETE_PLATFORM_OPTIONS.find(option => option.value === pos.platform)?.value ?? ''
  applied.value = { search: search.value, platform: filterPlatform.value }
  matrixFilter.value = pos.problems === true ? 'problem' : 'all'
  const old = pos.site === undefined && pos.sitePage === undefined
  if (!old && (typeof pos.site !== 'number' || !Number.isSafeInteger(pos.site) || pos.site < 1 ||
    typeof pos.sitePage !== 'number' || !Number.isSafeInteger(pos.sitePage) || pos.sitePage < 1)) { error.value = 'sites.missing'; return }
  const detail = old ? undefined : { site_id: Number(pos.site), site_page: Number(pos.sitePage) }
  if (await load(pos.page, false, detail, old)) {
    const id = `source-account-${pos.source}-${pos.account}`
    const exact = snapshot.value?.items.some(item => item.id === pos.source && item.account_id === pos.account && !item.account_deleted)
    if (exact) await focusAccountLink(id)
    missingOrigin.value = !exact || !document.getElementById(id)
  }
})
watch(() => expanded, visible => {
  if (visible && !scope && !hasOpened) { hasOpened = true; void load() }
})
function opened(event: Event) {
  if ((event.currentTarget as HTMLDetailsElement).open && !hasOpened) { hasOpened = true; void load() }
}
watch([() => scope?.product.id, () => scope?.product.platform, () => scope?.groupID], () => {
  if (!scope) return
  hasOpened = true; search.value = ''; void load(1, true)
}, { immediate: true })
async function nextRegistration() {
  draft.account_id = 0; draft.local_group_id = 0
  await nextTick()
  document.getElementById('source-account')?.focus()
}
function toggleForm() {
  if (!showForm.value && saved.value) void nextRegistration()
  if (!showForm.value && !draft.site_code && !draft.site_name) {
    const active = inventory.value?.sites.find(s => s.id === inventory.value?.site_id)
    if (active) { draft.site_code = active.code; draft.site_name = active.name }
  }
  showForm.value = !showForm.value
  if (showForm.value && !groups.value.length) void loadGroups('')
}
async function loadGroups(query: string) {
  const seq = ++groupsGeneration, platform = draft.platform
  groupsController?.abort(); groupsController = new AbortController(); groupsLoading.value = true; optionsError.value = false
  try {
    const next = await listGroups(1, 100, { platform: platform as GroupPlatform, search: query }, { signal: groupsController.signal })
    if (!next || !Array.isArray(next.items) || next.items.some(row => !Number.isSafeInteger(row.id) || row.id < 1 || row.platform !== platform || typeof row.name !== 'string')) throw new Error('Invalid groups')
    if (alive && seq === groupsGeneration) groups.value = next.items
  } catch { if (alive && seq === groupsGeneration) optionsError.value = true }
  finally { if (alive && seq === groupsGeneration) groupsLoading.value = false }
}
async function loadAccounts(query: string) {
  const seq = ++accountsGeneration, platform = draft.platform
  accountsController?.abort(); accountsController = new AbortController(); accountsLoading.value = true; optionsError.value = false
  try {
    const next = await listAccounts(1, 100, { platform, search: query, lite: 'true' }, { signal: accountsController.signal })
    if (!next || !Array.isArray(next.items) || next.items.some(row => !Number.isSafeInteger(row.id) || row.id < 1 || row.platform !== platform || typeof row.name !== 'string')) throw new Error('Invalid accounts')
    if (alive && seq === accountsGeneration) accounts.value = next.items
  } catch { if (alive && seq === accountsGeneration) optionsError.value = true }
  finally { if (alive && seq === accountsGeneration) accountsLoading.value = false }
}
async function save() {
  expire()
  const checked = review.value
  if (!canSave.value || !checked?.version_key || checked.account_id !== draft.account_id ||
    checked.local_group_id !== draft.local_group_id || checked.platform !== draft.platform) return
  saving.value = true; saved.value = null; found.value = false; error.value = ''
  const attempt = prepareRegistration(draft, checked)
  submitted.value = attempt
  try {
    const read = await saveRegistration(attempt, () => alive && !!submitted.value)
    if (!read) return
    matrixFilter.value = 'all'
    if (!await load(1)) throw new Error('Read-back failed')
    if (!alive || !submitted.value) return
    saved.value = read; consent.value = false; uncertain.value = false; submitted.value = null
    existing.value = read
    review.value = { ...checked, action: 'registered', mixed: false, mapping_id: read.id, version_key: undefined }
  } catch (e) {
    if (alive && submitted.value) { consent.value = false; uncertain.value = true; error.value = status(e) === 409 ? 'conflict' : status(e) === 403 ? 'forbidden' : 'saveUnconfirmed' }
  } finally { if (alive) saving.value = false }
}
async function mutate() {
  if (!pending.value || saving.value) return
  const action = pending.value; pending.value = null; saving.value = true; saved.value = null
  try {
    if (action.kind === 'remove') {
      await deleteProcurementSource(action.item)
      let absent = false
      try { await getProcurementSource(action.item.id) } catch (e) { if (status(e) === 404) absent = true; else throw e }
      if (!absent) throw new Error('Deletion not confirmed')
    } else {
      const written = await setProcurementSourceEnabled(action.item)
      const read = await getProcurementSource(written.id)
      if (read.revision !== written.revision || read.enabled !== written.enabled) throw new Error('Saved state changed')
    }
    if (alive && !await load(snapshot.value?.page ?? 1)) throw new Error('Read-back failed')
  } catch (e) { if (alive) { clearClock(); snapshot.value = null; uncertain.value = true; error.value = status(e) === 409 ? 'conflict' : 'saveUnconfirmed' } }
  finally { if (alive) saving.value = false }
}
onBeforeUnmount(() => { alive = false; reviewController?.abort(); clearSourceDetails(); generation++; controller?.abort(); groupsGeneration++; groupsController?.abort(); accountsGeneration++; accountsController?.abort() })
</script>
