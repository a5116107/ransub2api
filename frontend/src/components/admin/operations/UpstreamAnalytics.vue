<template>
  <component :is="embedded ? 'div' : AppLayout">
    <div class="min-w-0 space-y-5">
      <header class="flex flex-wrap items-center justify-between gap-3">
        <h1 class="text-2xl font-semibold">{{ t('upstreamOps.overviewTitle') }}</h1>
        <button v-if="showRoster || showSection('diagnostics')" class="btn btn-secondary" data-testid="refresh-operations" :disabled="loading || (activeTab !== 'all' && supplyLoading)" @click="refreshView()">{{ t('upstreamOps.refresh') }}</button>
      </header>
      <nav class="flex flex-wrap items-center gap-2" data-testid="workbench-nav" :aria-label="t('upstreamOps.workbench.tabs.label')">
        <template v-for="tab in dailyTabs" :key="tab">
          <RouterLink v-if="tab === 'accounts' && router" to="/admin/accounts" class="btn btn-secondary text-sm" data-testid="workbench-accounts">{{ t('nav.accounts') }}</RouterLink>
          <button v-else-if="tab !== 'accounts' && toolVisible(UPSTREAM_WORKBENCH_PATH)" type="button" :aria-pressed="activeTab === tab" :data-testid="`workbench-tab-${tab}`" class="btn text-sm" :class="activeTab === tab ? 'btn-primary' : 'btn-secondary'" @click="selectView(tab)">{{ t(`upstreamOps.workbench.tabs.${tab}`) }}</button>
        </template>
        <details v-if="extraTabs.length" class="min-w-0" :open="showSection('diagnostics') || activeTab === 'configuration'">
          <summary class="cursor-pointer px-2 py-2 text-sm">{{ t('upstreamOps.workbench.more') }}</summary>
          <div class="flex flex-wrap gap-2 py-1">
            <button v-for="tab in extraTabs" :key="tab" type="button" :aria-pressed="activeTab === tab" :data-testid="`workbench-tab-${tab}`" class="btn text-xs" :class="activeTab === tab ? 'btn-primary' : 'btn-secondary'" @click="selectView(tab)">{{ t(`upstreamOps.workbench.tabs.${tab}`) }}</button>
          </div>
        </details>
      </nav>
      <dl v-if="showSection('diagnostics') && snapshot && !error" class="grid gap-3 sm:grid-cols-2 xl:grid-cols-4" data-testid="workbench-overview">
        <div class="card space-y-1 p-4" data-testid="workbench-kpi-sites">
          <dt class="text-xs text-gray-500">{{ t('upstreamOps.workbench.kpi.sitesTitle') }}</dt>
          <dd class="text-2xl font-semibold tabular-nums">{{ number(snapshot.usage.catalog_total ?? snapshot.usage.catalog?.length ?? 0, 0) }}</dd>
          <p class="text-xs text-gray-500">{{ t('upstreamOps.workbench.kpi.sitesSub', { schedulable: number(snapshot.usage.capacity?.schedulable, 0), accounts: number(snapshot.usage.capacity?.accounts ?? snapshot.usage.member_total, 0), concurrency: number(snapshot.usage.capacity?.configured_concurrency, 0) }) }}</p>
        </div>
        <div class="card space-y-1 p-4" data-testid="workbench-kpi-traffic">
          <dt class="text-xs text-gray-500">{{ t('upstreamOps.workbench.kpi.trafficTitle') }}</dt>
          <dd class="text-2xl font-semibold tabular-nums">{{ percent(validAttempts ? snapshot.attempts?.data?.summary?.confirmed_success_rate : null) }}</dd>
          <p class="text-xs text-gray-500">{{ t('upstreamOps.workbench.kpi.trafficSub', { requests: number(snapshot.usage.summary?.requests, 0), rate: percent(validAttempts ? snapshot.attempts?.data?.summary?.confirmed_success_rate : null), unknown: number(snapshot.usage.summary?.unknown_upstream_requests, 0) }) }}</p>
        </div>
        <div class="card space-y-1 p-4" data-testid="workbench-kpi-cache">
          <dt class="text-xs text-gray-500">{{ t('upstreamOps.workbench.kpi.cacheTitle') }}</dt>
          <dd class="text-2xl font-semibold tabular-nums">{{ cachePercent(cacheSummary?.read) }}</dd>
          <p class="text-xs text-gray-500">{{ t('upstreamOps.workbench.kpi.cacheSub', { requestRate: cachePercent(cacheSummary?.hit), coverage: cachePercent(cacheSummary?.coverage) }) }}</p>
          <p v-if="cacheSummary?.counts" class="break-words text-xs text-gray-500">{{ t('upstreamOps.rawCache.samples', { hits: cacheSummary.counts.hit_requests, observed: cacheSummary.counts.observed_requests, total: cacheSummary.counts.requests }) }}</p>
        </div>
        <div class="card space-y-1 p-4" data-testid="workbench-kpi-quality">
          <dt class="text-xs text-gray-500">{{ t('upstreamOps.workbench.kpi.qualityTitle') }}</dt>
          <dd class="text-2xl font-semibold tabular-nums">{{ number(snapshot.quality?.status === 'ready' ? snapshot.quality.data?.summary?.passed : null, 0) }}</dd>
          <p class="text-xs text-gray-500">{{ t('upstreamOps.workbench.kpi.qualitySub', { passed: number(snapshot.quality?.status === 'ready' ? snapshot.quality.data?.summary?.passed : null, 0), degraded: number(snapshot.quality?.status === 'ready' ? snapshot.quality.data?.summary?.degraded : null, 0), errors5xx: number(snapshot.errors?.status === 'ready' ? snapshot.errors.data?.upstream_5xx : null, 0) }) }}</p>
        </div>
      </dl>
      <section v-if="showRoster" class="card space-y-3 p-4" data-testid="supply-overview">
        <header class="flex flex-wrap items-center justify-between gap-2">
          <h2 class="font-semibold">{{ t(activeTab === 'issues' ? 'upstreamOps.supply.global' : 'upstreamOps.supply.title') }}<span v-if="products" class="ml-2 tabular-nums">{{ activeTab === 'issues' ? affectedCount : products.length }}</span></h2>
          <p v-if="supply" class="text-xs text-gray-500 dark:text-gray-400">{{ t('upstreamOps.supply.observedAt', { at: formatDateTimeToMinute(supply.observed_at) }) }}</p>
        </header>
        <p v-if="supplyLoading" role="status" class="text-sm">{{ t('common.loading') }}</p>
        <p v-else-if="supplyError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ supplyError }}</p>
        <template v-else-if="supply">
          <p v-if="!products" role="status" class="text-sm text-amber-800 dark:text-amber-300">{{ t('upstreamOps.supply.partial') }}</p>
          <p v-else-if="!products.length" class="text-sm text-gray-600 dark:text-gray-300">{{ t('upstreamOps.supply.empty') }} <a class="underline" href="/admin/groups">{{ t('nav.groups') }}</a></p>
          <template v-else>
            <div class="flex min-w-0 flex-wrap items-center gap-2 text-sm">
              <button v-if="activeTab !== 'issues' && toolVisible(UPSTREAM_WORKBENCH_PATH)" type="button" class="btn btn-secondary text-sm" data-testid="global-issues" @click="selectView('issues')">{{ t('upstreamOps.supply.affected', { count: affectedCount }) }}</button>
              <span v-else class="text-gray-500" data-testid="global-count">{{ t('upstreamOps.supply.total', { count: affectedCount, total: products.length }) }}</span>
              <span v-if="incompleteCount" class="text-amber-800 dark:text-amber-300" data-testid="global-partial">{{ t('upstreamOps.supply.unchecked', { count: incompleteCount }) }}</span>
              <span v-if="unauditedCount" class="text-gray-600 dark:text-gray-300">{{ t('upstreamOps.supply.unreviewed', { count: unauditedCount }) }}</span>
            </div>
            <div v-if="products.length > 10 || activeTab === 'issues'" class="flex min-w-0 flex-wrap items-center gap-2">
              <input v-if="products.length > 10" v-model.trim="productSearch" maxlength="120" class="input min-w-0 max-w-sm" type="search" :placeholder="t('upstreamOps.supply.search')" :aria-label="t('upstreamOps.supply.search')" />
              <select v-if="activeTab === 'issues'" v-model="cause" class="input min-w-0 max-w-sm" data-testid="issue-filter" :aria-label="t('upstreamOps.supply.allCauses')">
                <option value="">{{ t('upstreamOps.supply.allCauses') }}</option>
                <option v-for="[key, count] in causes" :key="key" :value="key">{{ reasonLabel(key) }} ({{ count }})</option>
              </select>
            </div>
            <p v-if="!visibleProducts.length" role="status" class="text-sm">{{ t(activeTab === 'issues' && !cause && !productSearch ? 'upstreamOps.supply.noKnownIssues' : 'upstreamOps.productImpact.noProducts') }}</p>
            <ul class="divide-y divide-gray-200 dark:divide-dark-700">
              <li v-for="product in currentProducts" :key="product.id" class="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 gap-y-1 py-3 text-sm sm:grid-cols-[minmax(0,1fr)_minmax(0,1.25fr)_auto]" data-testid="supply-product">
                <div class="min-w-0 break-words">
                  <strong class="font-semibold">{{ product.name }}</strong>
                  <p class="mt-1 text-xs text-gray-600 dark:text-gray-300">{{ platformLabel(product.platform) }} · {{ t('upstreamOps.supply.sale', { rate: product.rate_multiplier }) }}</p>
                </div>
                <div class="col-span-2 min-w-0 sm:col-span-1">
                  <p data-testid="main-concern" class="break-words font-medium" :class="product.reasons.length ? 'text-amber-800 dark:text-amber-300' : ''">{{ product.reasons.length ? reasonLabel(product.reasons[0]!) : enabledText(product) }}</p>
                </div>
                <button v-if="toolVisible(UPSTREAM_WORKBENCH_PATH)" type="button" class="btn btn-secondary col-start-2 row-start-1 max-w-28 justify-self-start text-sm sm:col-start-3" :id="`inspect-product-${product.id}`" :data-testid="`inspect-product-${product.id}`" :aria-label="t('upstreamOps.supplyInbox.inspect', { product: product.name })" :disabled="openingProduct === product.id" @click="openProduct(product.id)">{{ t(openingProduct === product.id ? 'common.loading' : 'upstreamOps.supply.inspect') }}</button>
                <details class="col-span-full min-w-0 text-sm" :data-testid="`supply-facts-${product.id}`">
                  <summary class="cursor-pointer text-primary-700 dark:text-primary-300">{{ t('upstreamOps.supply.checks') }}<span v-if="product.reasons.length > 1"> · {{ t('upstreamOps.supply.other', { count: product.reasons.length - 1 }) }}</span></summary>
                  <div class="mt-2 space-y-2 break-words rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
                    <p>{{ t(`upstreamOps.supply.basis.${product.downstream}`) }} · {{ t(`upstreamOps.supply.modes.${product.management}`) }} · {{ t(`upstreamOps.supply.${product.profit_control_enabled ? 'protected' : 'unprotected'}`) }}</p>
                    <p>{{ enabledText(product) }}<span v-if="product.review"> · {{ t('upstreamOps.supply.qualified', product.review) }}</span></p>
                    <p v-for="reason in product.reasons.slice(1).filter(key => !['sourceConflict', 'sourcePending'].includes(key))" :key="reason" class="text-amber-800 dark:text-amber-300">{{ reasonLabel(reason) }}</p>
                    <template v-if="product.risks">
                      <p v-if="product.risks.price && product.enabled_accounts" class="font-medium" data-testid="supply-price">{{ t('upstreamOps.supply.simulate', { ceiling: multiplier(product.risks.price.ceiling), count: product.risks.price.excluded, total: product.enabled_accounts }) }}</p>
                      <p v-if="product.risks.price && product.risks.price.lowest_ceiling < product.risks.price.ceiling">{{ t('upstreamOps.supply.lowest', { ceiling: multiplier(product.risks.price.lowest_ceiling), count: product.risks.price.excluded_at_lowest }) }}</p>
                      <ul v-if="product.checks.length" class="divide-y divide-gray-200 dark:divide-dark-700">
                        <li v-for="m in product.checks" :key="m.model" class="space-y-1 py-2" data-testid="model-check">
                          <div class="flex flex-wrap items-baseline gap-x-2">
                            <span class="min-w-0 font-semibold" data-testid="check-name">{{ m.model }}</span>
                            <span v-if="m.promised" class="text-xs text-primary-700 dark:text-primary-300">{{ t('upstreamOps.supply.promised') }}</span>
                            <span class="text-xs text-gray-600 dark:text-gray-300">{{ m.requests === null ? t('upstreamOps.supply.usageUnknown') : t('upstreamOps.supply.recent', { count: m.requests }) }}</span>
                          </div>
                          <p v-if="!m.supported" class="text-amber-800 dark:text-amber-300">{{ t('upstreamOps.supply.noSupport') }}</p>
                          <p v-else-if="m.missing === null">{{ t('upstreamOps.supply.planUnknown') }}</p>
                          <div v-else-if="m.missing" class="flex flex-wrap items-baseline gap-x-2">
                            <span class="text-amber-800 dark:text-amber-300">{{ t('upstreamOps.supply.missingChecks', { count: m.missing, total: m.supported }) }}</span>
                            <a v-for="a in m.links" :key="a.account_id" class="min-w-0 text-primary-700 underline dark:text-primary-300" :href="accountLocation(a.account_id, product.id)" @click="visitAccount($event, product.id, a.account_id)">{{ a.name || `#${a.account_id}` }}</a>
                            <span v-if="m.links.length && m.missing > m.links.length">{{ t('upstreamOps.supply.moreAccounts', { count: m.missing - m.links.length }) }}</span>
                          </div>
                          <p v-else>{{ t('upstreamOps.supply.planned', { supported: m.supported }) }}</p>
                        </li>
                      </ul>
                      <ul class="space-y-1">
                        <li v-for="a in product.risks.rates" :key="a.account_id">
                          <a :id="`account-${product.id}-${a.account_id}`" class="text-primary-700 underline dark:text-primary-300" :href="accountLocation(a.account_id, product.id)" :data-testid="`account-${product.id}-${a.account_id}`" @click="visitAccount($event, product.id, a.account_id)">{{ a.name || `#${a.account_id}` }}</a>
                          · {{ t('upstreamOps.supply.rates', { saved: multiplier(a.saved), effective: multiplier(a.effective), quote: multiplier(a.quote) }) }}
                        </li>
                      </ul>
                      <p v-if="product.risks.rates.length" class="text-xs text-gray-600 dark:text-gray-300">{{ t('upstreamOps.supply.quoteNote') }}</p>
                      <p data-testid="last-source">
                        <template v-if="product.risks.last_source">
                          {{ t('upstreamOps.supply.lastUse', { at: formatDateTimeToMinute(product.risks.last_source.observed_at), account: product.risks.last_source.account_id, model: product.risks.last_source.model }) }} ·
                          <span v-if="product.risks.last_source.status === 'verified'">{{ t('upstreamOps.supply.sourceVerified', { site: product.risks.last_source.provider_name || `#${product.risks.last_source.provider_id}`, group: product.risks.last_source.supplier_group_id }) }}</span>
                          <span v-else>{{ t(product.risks.last_source.status === 'conflict' ? 'upstreamOps.supply.sourceConflict' : 'upstreamOps.supply.sourcePending') }}</span>
                        </template>
                        <template v-else>{{ t(product.risks.last_source === null ? 'upstreamOps.supply.noUsage' : 'upstreamOps.supply.sourcePending') }}</template>
                      </p>
                      <p v-if="product.risks.judge_rules">{{ t('upstreamOps.supply.judgeCount', { count: product.risks.judge_rules }) }}</p>
                      <p v-if="product.risks.conflict_rules">{{ t('upstreamOps.supply.conflictCount', { count: product.risks.conflict_rules, rebound: product.risks.rebound_rules }) }}</p>
                      <p class="text-xs text-gray-600 dark:text-gray-300">{{ t('upstreamOps.supply.period', { since: formatDateTimeToMinute(product.risks.usage_since), at: formatDateTimeToMinute(product.risks.observed_at) }) }}</p>
                    </template>
                  </div>
                </details>
                <p v-if="failedLookup === product.id" role="alert" class="col-span-full text-sm text-amber-800 dark:text-amber-300">{{ t('upstreamOps.supply.lookupFailed') }}</p>
              </li>
            </ul>
            <nav v-if="visibleProducts.length > pageSize" class="flex flex-wrap items-center gap-2" :aria-label="t('upstreamOps.supply.title')">
              <button type="button" class="btn btn-secondary" :disabled="productPage === 1" @click="productPage--">{{ t('upstreamOps.previous') }}</button>
              <span class="text-sm">{{ productPage }} / {{ Math.ceil(visibleProducts.length / pageSize) }}</span>
              <button type="button" class="btn btn-secondary" data-testid="next-products" :disabled="productPage * pageSize >= visibleProducts.length" @click="productPage++">{{ t('upstreamOps.next') }}</button>
            </nav>
          </template>
          <p v-if="!products && supply.failed_product_ids?.length" role="alert" class="text-xs text-amber-800 dark:text-amber-300" data-testid="supply-failed">{{ t('upstreamOps.supply.failed', { ids: supply.failed_product_ids.join(', ') }) }}</p>
          <p v-if="activeTab !== 'issues' && linesExpired" role="status" class="text-sm text-amber-800 dark:text-amber-300">{{ t('upstreamOps.supply.refreshLines') }}</p>
          <details v-else-if="activeTab !== 'issues' && supply.lines.length" class="space-y-2">
            <summary class="cursor-pointer text-sm font-medium">{{ t('upstreamOps.supply.details') }}</summary>
            <dl class="grid grid-cols-2 gap-3 sm:grid-cols-5" data-testid="supply-counts"><div v-for="s in SUPPLY_STATES" :key="s"><dt class="text-xs text-gray-500">{{ t(`upstreamOps.supply.states.${s}`) }}</dt><dd class="text-xl font-semibold tabular-nums" :data-testid="`supply-count-${s}`">{{ supply.counts?.[s] ?? t('upstreamOps.unknown') }}</dd></div></dl>
            <div v-for="(line, li) in supply.lines" :key="li" class="space-y-2" data-testid="supply-line">
              <h3 class="text-sm font-medium">{{ t('upstreamOps.supply.line', { platform: line.platform, range: lineRange(line) }) }}<span v-if="line.no_sources" class="ml-2 text-xs text-amber-700">{{ t('upstreamOps.supply.noSources') }}</span></h3>
              <ul class="divide-y text-sm dark:divide-dark-700"><li v-for="(row, index) in line.rows" :key="`${row.product_id}-${row.account_id}-${index}`"><button type="button" class="flex w-full flex-wrap gap-3 p-2 text-left hover:bg-gray-50 dark:hover:bg-dark-800" data-testid="supply-row" @click="supplyRow = row"><span :data-testid="`supply-state-${row.state}`" class="font-medium">{{ t(`upstreamOps.supply.states.${row.state}`) }}</span><span>{{ productNames.get(row.product_id) || `#${row.product_id}` }}</span><span>{{ t('upstreamOps.supply.account') }} #{{ row.account_id }}</span><span>{{ row.public_model }}</span><span class="tabular-nums">{{ row.effective_rate ?? t('upstreamOps.unknown') }}</span></button></li></ul>
            </div>
          </details>
        </template>
      </section>
      <BaseDialog :show="!!supplyRow" placement="right" width="normal" :close-on-click-outside="true" :title="supplyRow ? t('upstreamOps.supply.drawerTitle', { account: supplyRow.account_id }) : ''" @close="supplyRow = null">
        <dl v-if="supplyRow" class="space-y-2 text-sm" data-testid="supply-drawer">
          <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.supply.reason') }}</dt><dd>{{ t(`upstreamOps.supply.states.${supplyRow.state}`) }} · {{ supplyRow.reason ?? t('upstreamOps.supply.noReason') }}</dd></div>
          <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.supply.product') }}</dt><dd>#{{ supplyRow.product_id }}</dd></div>
          <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.supply.model') }}</dt><dd>{{ supplyRow.public_model }}</dd></div>
          <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.supply.rate') }}</dt><dd>{{ supplyRow.effective_rate ?? t('upstreamOps.unknown') }}</dd></div>
          <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.supply.validUntil') }}</dt><dd>{{ supplyRow.valid_until ?? t('upstreamOps.unknown') }}</dd></div>
        </dl>
      </BaseDialog>
      <section v-if="showSection('inventory')" class="min-w-0 space-y-3" data-testid="workbench-stage-inventory">
        <details v-if="$slots.default" :open="activeTab === 'all'" class="card min-w-0 p-3" data-testid="provider-settings">
          <summary class="cursor-pointer text-sm font-medium">{{ t('upstreamOps.sources.sites.providers') }}</summary>
          <div class="mt-3"><slot :passive="activeTab === 'inventory'" /></div>
        </details>
        <ProcurementSourceInventory :expanded="activeTab === 'inventory'" />
      </section>
      <section v-if="showSection('products')" class="min-w-0 space-y-4" data-testid="workbench-stage-products">
        <p v-if="failedLookup" role="alert" class="text-sm text-amber-800 dark:text-amber-300">{{ t('upstreamOps.supply.lookupFailed') }}</p>
        <p v-if="openingProduct" role="status">{{ t('common.loading') }}</p>
        <ProcurementProductImpact v-else :initial-product="inspectedProduct" @selected="selectProduct" @check-price="(group, account, name) => catalogManager?.openForAccount(group, account, name)" />
        <ProcurementCatalogManager ref="catalogManager" :product-group-id="inspectedProduct?.id" :product-name="inspectedProduct?.name" />
      </section>
      <details v-if="showSection('issues')" class="min-w-0" :open="activeTab === 'all'" @toggle="manualOpen = ($event.target as HTMLDetailsElement).open">
        <summary class="cursor-pointer text-sm font-medium">{{ t('upstreamOps.supply.manualReview') }}</summary>
        <ProcurementSupplyIssues v-if="manualOpen || activeTab === 'all' || !route" @inspect="inspectProduct" />
      </details>
      <ChannelConfiguration v-if="activeTab === 'configuration'" />
      <template v-if="showSection('diagnostics')">
        <div class="px-1">
          <h2 class="text-base font-semibold">{{ t('upstreamOps.workbench.stages.overviewTitle') }}</h2>
          <p class="text-xs text-gray-500">{{ t('upstreamOps.workbench.stages.overviewDesc') }}</p>
        </div>
        <p class="rounded-xl bg-primary-50 p-4 text-sm leading-6 dark:bg-dark-800">{{ t('upstreamOps.attribution') }}</p>
        <form data-testid="upstream-filters" class="card grid gap-3 p-4 sm:grid-cols-2 lg:grid-cols-4" @submit.prevent="apply">
          <label>{{ t('upstreamOps.from') }}<input v-model="from" type="datetime-local" class="input w-full" required /></label>
          <label>{{ t('upstreamOps.until') }}<input v-model="until" type="datetime-local" class="input w-full" required /></label>
          <label>{{ t('upstreamOps.account') }}<input v-model.number="draft.account_id" type="number" min="0" class="input w-full" /></label>
          <label>{{ t('upstreamOps.group') }}<input v-model.number="draft.group_id" type="number" min="0" class="input w-full" /></label>
          <label>{{ t('upstreamOps.upstream') }}<input v-model="draft.upstream" maxlength="2048" class="input w-full" /></label>
          <label>{{ t('upstreamOps.model') }}<input v-model="draft.model" data-testid="model-filter" maxlength="200" class="input w-full" /></label>
          <label>{{ t('upstreamOps.modelScope') }}<select v-model="draft.model_scope" data-testid="model-scope" class="input w-full"><option value="public">{{ t('upstreamOps.public') }}</option><option value="recorded">{{ t('upstreamOps.recorded') }}</option><option value="upstream">{{ t('upstreamOps.upstreamModel') }}</option></select></label>
          <label>{{ t('upstreamOps.dimension') }}<select v-model="draft.dimension" class="input w-full"><option value="upstream">{{ t('upstreamOps.upstream') }}</option><option value="account">{{ t('upstreamOps.account') }}</option><option value="model">{{ t('upstreamOps.model') }}</option></select></label>
          <label>{{ t('upstreamOps.sort') }}<select v-model="draft.sort" data-testid="sort-filter" class="input w-full"><option v-for="key in sortKeys" :key="key" :value="key">{{ t(`upstreamOps.${key}`) }}</option></select></label>
          <label>{{ t('upstreamOps.direction') }}<select v-model="draft.direction" class="input w-full"><option value="desc">{{ t('upstreamOps.desc') }}</option><option value="asc">{{ t('upstreamOps.asc') }}</option></select></label>
          <button class="btn btn-primary self-end" :disabled="loading">{{ t('upstreamOps.apply') }}</button><button type="button" class="btn btn-secondary self-end" :disabled="loading" @click="last24h">{{ t('upstreamOps.last24h') }}</button>
        </form>
      </template>
      <p v-if="error" role="alert" class="text-red-600">{{ error }}</p><p v-if="loading" role="status">{{ t('upstreamOps.loading') }}</p>
      <template v-if="snapshot && !error && showSection('diagnostics')">
        <p class="break-words text-xs text-gray-500" data-testid="applied-scope">{{ snapshot.scope.from }} ≤ t &lt; {{ snapshot.scope.until }} · {{ t('upstreamOps.queried') }} {{ snapshot.queried_at }}</p>
          <section class="card space-y-3 p-4"><h2 class="font-semibold">{{ t('upstreamOps.discovery') }}</h2><p class="text-xs text-gray-500">{{ t('upstreamOps.discoveryNote') }}</p><div class="flex flex-wrap gap-2"><button v-for="c in snapshot.usage.catalog" :key="c.key" class="btn btn-secondary max-w-full break-all" @click="selectUpstream(c.key)">{{ c.name }} · {{ c.accounts }}</button></div><p class="text-xs">{{ applied.page }} · {{ snapshot.usage.catalog_total }}</p></section>
          <section v-if="applied.upstream || applied.account_id" class="card space-y-3 p-4"><h2 class="font-semibold">{{ t('upstreamOps.currentMembers') }}</h2><p class="text-xs text-gray-500">{{ t('upstreamOps.memberNote') }}</p><div class="flex flex-wrap gap-2"><button v-for="a in snapshot.usage.members" :key="a.id" class="btn btn-secondary" data-testid="member-drill" @click="selectAccount(a.id)">{{ a.name }} #{{ a.id }}</button></div><p class="text-xs">{{ applied.page }} · {{ snapshot.usage.member_total }}</p></section>
          <section class="card p-4" data-testid="upstream-summary"><h2>{{ t('upstreamOps.summary') }}</h2><p>{{ t('upstreamOps.requests') }} {{ snapshot.usage.summary.requests }} · {{ t('upstreamOps.unknownUpstream') }} {{ snapshot.usage.summary.unknown_upstream_requests }}</p></section>
          <section class="card min-w-0 space-y-3 p-4" data-testid="upstream-source-usage" aria-labelledby="upstream-source-usage-title">
            <div class="flex flex-wrap items-center justify-between gap-2"><h2 id="upstream-source-usage-title" class="font-semibold">{{ t('upstreamOps.sourceUsage.title') }}</h2><span v-if="sourceUsage" class="text-xs text-gray-500">{{ t('upstreamOps.sourceUsage.total', { count: number(sourceUsage.total, 0) }) }}</span></div>
            <p class="text-xs leading-5 text-gray-500">{{ t('upstreamOps.sourceUsage.scope') }}</p>
            <p v-if="!snapshot.source_usage" role="status" class="text-sm text-amber-700 dark:text-amber-400">{{ t('upstreamOps.sourceUsage.unavailable') }}</p>
            <p v-else-if="!sourceUsage" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t('upstreamOps.queryFailed') }}</p>
            <p v-else-if="!sourceUsage.rows.length" class="text-sm text-gray-500" data-testid="source-usage-empty">{{ t('upstreamOps.sourceUsage.empty') }}</p>
            <div v-else class="overflow-x-auto" tabindex="0" :aria-label="t('upstreamOps.sourceUsage.table')">
              <table class="w-full min-w-[920px] text-left text-sm" data-testid="source-usage-table">
                <caption class="sr-only">{{ t('upstreamOps.sourceUsage.table') }}</caption>
                <thead><tr class="border-b text-xs text-gray-500 dark:border-dark-700">
                  <th scope="col" class="p-2">{{ t('upstreamOps.sourceUsage.account') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.sourceUsage.supplierGroup') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.public') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.upstreamModel') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.sourceUsage.tier') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.requests') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.sourceUsage.input') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.sourceUsage.output') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.sourceUsage.cacheRead') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.sourceUsage.cacheWrite') }}</th><th scope="col" class="p-2">{{ t('upstreamOps.sourceUsage.latest') }}</th>
                </tr></thead>
                <tbody><tr v-for="row in sourceUsage.rows" :key="sourceUsageKey(row)" class="border-t align-top dark:border-dark-700" data-testid="source-usage-row">
                  <td class="max-w-48 break-words p-2">{{ row.account_current_name || '' }} <span class="text-xs text-gray-500">#{{ row.account_id }}</span></td>
                  <td class="max-w-44 break-words p-2" data-testid="source-usage-supplier-group">
                    <template v-if="row.supplier_group_status === 'verified' && row.supplier_group_id && row.supplier_site_ref && row.supplier_provider_id">
                      {{ t('upstreamOps.sourceUsage.groupNumber', { id: row.supplier_group_id }) }}
                      <span class="block text-xs text-gray-500">{{ row.supplier_current_name
                        ? t('upstreamOps.sourceUsage.siteName', { name: row.supplier_current_name, id: row.supplier_provider_id })
                        : t('upstreamOps.sourceUsage.historicalSite', { id: row.supplier_provider_id, ref: row.supplier_site_ref.slice(0, 12) }) }}</span>
                    </template>
                    <span v-else-if="row.supplier_group_status === 'conflict'" class="text-red-600 dark:text-red-400">{{ t('upstreamOps.sourceUsage.groupConflict') }}</span>
                    <span v-else class="text-amber-700 dark:text-amber-400">{{ t('upstreamOps.sourceUsage.groupPending') }}</span>
                  </td>
                  <td class="max-w-40 break-words p-2">{{ row.requested_model ?? t('upstreamOps.unknown') }}<span v-if="row.unknown_requested_model_requests" class="block text-xs text-amber-700 dark:text-amber-400">{{ t('upstreamOps.sourceUsage.unknownRows', { count: number(row.unknown_requested_model_requests, 0) }) }}</span></td>
                  <td class="max-w-40 break-words p-2">{{ row.upstream_model ?? t('upstreamOps.unknown') }}<span v-if="row.unknown_upstream_model_requests" class="block text-xs text-amber-700 dark:text-amber-400">{{ t('upstreamOps.sourceUsage.unknownRows', { count: number(row.unknown_upstream_model_requests, 0) }) }}</span></td>
                  <td class="break-words p-2">{{ row.service_tier ?? t('upstreamOps.unknown') }}<span v-if="row.unknown_service_tier_requests" class="block text-xs text-amber-700 dark:text-amber-400">{{ t('upstreamOps.sourceUsage.unknownRows', { count: number(row.unknown_service_tier_requests, 0) }) }}</span></td>
                  <td class="p-2 tabular-nums">{{ number(row.requests, 0) }}</td><td class="p-2 tabular-nums">{{ number(row.input_tokens, 0) }}</td><td class="p-2 tabular-nums">{{ number(row.output_tokens, 0) }}</td><td class="p-2 tabular-nums">{{ number(row.cache_read_tokens, 0) }}</td><td class="p-2 tabular-nums">{{ number(row.cache_creation_tokens, 0) }}</td><td class="max-w-40 break-words p-2 text-xs text-gray-500">{{ row.latest_sample_at ?? t('upstreamOps.unknown') }}</td>
                </tr></tbody>
              </table>
            </div>
            <p v-if="sourceUsage?.rows.length" class="text-xs text-gray-500" data-testid="source-usage-pagination">{{ t('upstreamOps.sourceUsage.page', { page: applied.page, total: number(sourceUsage.total, 0) }) }}</p>
          </section>
          <UpstreamLineCards :snapshot="snapshot" :read-elapsed-ms="readElapsedMs" @select="selectAccount" @edit="openAccountEditor" @configure="openPriceAuthorization" />
          <section v-if="snapshot.usage.capacity" class="card space-y-2 p-4"><h2 class="font-semibold">{{ t('upstreamOps.capacity') }}</h2><p>{{ t('upstreamOps.account') }} {{ snapshot.usage.capacity.accounts }} · {{ t('upstreamOps.schedulable') }} {{ snapshot.usage.capacity.schedulable }} · {{ t('upstreamOps.concurrency') }} {{ snapshot.usage.capacity.configured_concurrency }}</p><p class="text-xs text-gray-500">{{ t('upstreamOps.capacityNote') }}</p></section>
        <nav class="flex flex-wrap items-center gap-3" :aria-label="t('upstreamOps.lines.pagination')" data-testid="operations-pagination">
          <button class="btn btn-secondary" data-testid="operations-previous" :disabled="loading || applied.page <= 1" @click="page(-1)">{{ t('upstreamOps.previous') }}</button>
          <span class="text-sm">{{ t('upstreamOps.lines.page', { page: applied.page, total: snapshot.usage.member_total ?? 0 }) }}</span>
          <button class="btn btn-secondary" data-testid="operations-next" :disabled="loading || !hasNextPage" @click="page(1)">{{ t('upstreamOps.next') }}</button>
        </nav>
          <details class="card space-y-4 p-4" data-testid="operations-diagnostics">
            <summary class="flex cursor-pointer flex-wrap items-center gap-2">
              <span class="font-semibold">{{ t('upstreamOps.workbench.stages.diagnosticsTitle') }}</span>
              <span class="text-sm text-gray-500">{{ t('upstreamOps.workbench.stages.diagnosticsDesc') }}</span>
            </summary>
            <div class="space-y-4 pt-3">
          <h2 class="font-semibold">{{ t('upstreamOps.lines.aggregateDetails') }}</h2>
          <div class="flex flex-wrap items-center justify-between gap-3"><h2 class="font-semibold">{{ t('upstreamOps.compare') }} · {{ t(`upstreamOps.${applied.dimension}`) }}</h2><button class="btn btn-secondary" @click="overview">{{ t('upstreamOps.overview') }}</button></div>
          <p v-if="!snapshot.usage.rows.length">{{ t('upstreamOps.empty') }}</p>
          <div v-else class="overflow-x-auto"><table class="w-full min-w-[1000px] text-left text-sm"><thead><tr><th class="p-2">{{ t(`upstreamOps.${applied.dimension}`) }}</th><th v-for="key in amountKeys" :key="key" class="p-2">{{ t(`upstreamOps.${key}`) }}</th><th>P50 / P90 / P95 (ms)</th><th>{{ t('upstreamOps.duration') }}</th></tr></thead><tbody><tr v-for="row in snapshot.usage.rows" :key="row.key" class="border-t dark:border-dark-700"><td class="max-w-80 break-all p-2"><button v-if="applied.dimension !== 'model'" class="text-primary-600 underline" data-testid="drill-row" @click="drill(row)">{{ row.name }}</button><span v-else>{{ row.name }}</span></td><td v-for="key in amountKeys" :key="key" class="p-2">{{ key === 'requests' ? row.requests : formatMetric(row,key) }}</td><td>{{ number(row.p50_ms, 0) }} / {{ number(row.p90_ms, 0) }} / {{ number(row.p95_ms, 0) }}<span class="block text-xs">{{ t('upstreamOps.samples') }} {{ row.samples }} / {{ t('upstreamOps.unknown') }} {{ row.unknown_samples }}</span></td><td>{{ number(row.duration_p90_ms,0) }}</td></tr></tbody></table></div>
          <p class="text-xs text-gray-500">{{ t('upstreamOps.latencyNote') }}</p>
        <section v-if="snapshot.attempts" class="card min-w-0 space-y-4 p-4" data-testid="upstream-attempts" aria-labelledby="upstream-attempts-title">
          <h2 id="upstream-attempts-title" class="font-semibold">{{ t('upstreamOps.attempts.title') }}</h2>
          <p class="text-xs leading-5 text-gray-500">{{ t('upstreamOps.attempts.scope') }}</p>
          <p v-if="snapshot.attempts.status === 'unsupported_scope'" role="status">{{ t('upstreamOps.attempts.unsupported') }}</p>
          <p v-else-if="!validAttempts" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t('upstreamOps.queryFailed') }}</p>
          <template v-else-if="snapshot.attempts.data">
            <dl class="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6" data-testid="upstream-attempt-counts">
              <div v-for="key in attemptKeys" :key="key"><dt class="text-xs text-gray-500">{{ t(`upstreamOps.attempts.${key}`) }}</dt><dd :data-testid="`attempt-count-${key}`" class="text-xl font-semibold tabular-nums" :class="key === 'failed' ? 'text-red-600 dark:text-red-400' : key === 'succeeded' ? 'text-green-700 dark:text-green-400' : ''">{{ number(snapshot.attempts.data.summary[key], 0) }}</dd></div>
            </dl>
            <dl class="grid gap-3 sm:grid-cols-3">
              <div><dt class="text-sm text-gray-500">{{ t('upstreamOps.attempts.confirmedRate') }}</dt><dd class="text-xl font-semibold tabular-nums" data-testid="attempt-success-rate">{{ percent(snapshot.attempts.data.summary.confirmed_success_rate) }}</dd></div>
              <div><dt class="text-sm text-gray-500">{{ t('upstreamOps.attempts.outcomeCoverage') }}</dt><dd class="text-xl font-semibold tabular-nums">{{ percent(snapshot.attempts.data.summary.outcome_coverage) }}</dd></div>
              <div><dt class="text-sm text-gray-500">{{ t('upstreamOps.attempts.amplification') }}</dt><dd class="text-xl font-semibold tabular-nums">{{ number(snapshot.attempts.data.summary.attempts_per_request, 2) }}</dd></div>
            </dl>
            <p class="text-xs text-gray-500" data-testid="attempt-capture-coverage">{{ t('upstreamOps.attempts.capture', { complete: number(snapshot.attempts.data.capture.complete_traces, 0), total: number(snapshot.attempts.data.capture.traces, 0), unknown: number(snapshot.attempts.data.capture.unknown_traces, 0), coverage: percent(snapshot.attempts.data.capture.coverage) }) }}</p>
            <p v-if="snapshot.attempts.data.request_scope" class="text-xs leading-5 text-gray-500" data-testid="attempt-request-scope-coverage">{{ t('upstreamOps.attempts.requestScopeCoverage', { observed: number(snapshot.attempts.data.request_scope.observed_attempts, 0), total: number(snapshot.attempts.data.request_scope.attempts, 0), unknown: number(snapshot.attempts.data.request_scope.unknown_attempts, 0), coverage: percent(snapshot.attempts.data.request_scope.coverage) }) }}</p>
            <div data-testid="attempt-cache-summary"><UpstreamAttemptCacheMetrics :cache="snapshot.attempts.data.raw_cache" :attempts="snapshot.attempts.data.summary.attempts" /></div>
            <UpstreamTrafficSources :traffic="snapshot.attempts.data.traffic" :samples="snapshot.attempts.data.summary.attempts" />
            <p v-if="!snapshot.attempts.data.summary.attempts" data-testid="attempt-empty">{{ t('upstreamOps.attempts.empty') }}</p>
            <ul class="grid min-w-0 gap-3 lg:grid-cols-2">
              <li v-for="(row, index) in snapshot.attempts.data.rows" :key="index" class="min-w-0 space-y-2 rounded-lg border border-gray-200 p-3 text-sm dark:border-dark-600" data-testid="upstream-attempt-row">
                <p class="text-xs font-medium" data-testid="attempt-traffic-source">{{ t(`upstreamOps.traffic.${trafficSource(row.traffic_source)}`) }}</p>
                <p class="break-all font-medium">#{{ row.account_id }} · {{ t('upstreamOps.rawCache.credential') }} {{ row.credential_fingerprint?.slice(0, 12) ?? t('upstreamOps.unknown') }}</p>
                <p class="break-words text-xs text-gray-500">{{ row.transport }} / {{ row.protocol ?? t('upstreamOps.unknown') }} · {{ t('upstreamOps.attempts.ingressModel') }} {{ row.public_model || t('upstreamOps.unknown') }}</p>
                <dl class="grid grid-cols-3 gap-2 tabular-nums"><div v-for="key in attemptKeys" :key="key"><dt class="text-xs text-gray-500">{{ t(`upstreamOps.attempts.${key}`) }}</dt><dd>{{ number(row[key], 0) }}</dd></div></dl>
                <div v-if="row.upstream_model_status === 'observed' && row.upstream_model && row.upstream_protocol && row.service_tier && row.reasoning_effort && typeof row.upstream_stream === 'boolean' && validRequestScope(row)" class="space-y-1" data-testid="attempt-request-scope">
                  <p class="text-xs font-medium text-green-700 dark:text-green-400">{{ t('upstreamOps.attempts.requestMetadataObserved') }}</p>
                  <p class="break-all font-medium">{{ row.upstream_model }}</p>
                  <p class="break-words text-xs text-gray-500">{{ row.upstream_protocol }} · {{ row.service_tier }} · {{ row.reasoning_effort }} · {{ row.upstream_stream ? t('upstreamOps.rawCache.streaming') : t('upstreamOps.rawCache.nonStreaming') }}</p>
                  <template v-if="row.upstream_protocol === 'responses' || row.upstream_protocol === 'responses_compact'">
                    <p class="break-words text-xs text-gray-500" data-testid="attempt-responses-capability">{{ t('upstreamOps.attempts.responsesCapability') }} {{ t('upstreamOps.attempts.responsesCapabilityOptions.' + (row.capability ?? 'historical')) }}</p>
                    <div v-if="row.reasoning_summary != null" class="space-y-1 text-xs text-gray-500" data-testid="attempt-responses-output">
                      <p>{{ t('upstreamOps.attempts.responsesSummary') }} {{ t(`upstreamOps.attempts.responsesSummaryOptions.${row.reasoning_summary}`) }}</p>
                      <p>{{ t('upstreamOps.attempts.responsesEncrypted') }} {{ t(`upstreamOps.attempts.responsesEncryptedOptions.${row.encrypted_content}`) }}</p>
                      <p>{{ t('upstreamOps.attempts.responsesVerbosity') }} {{ t(`upstreamOps.attempts.responsesVerbosityOptions.${row.text_verbosity}`) }}</p>
                    </div>
                    <p v-else class="text-xs text-amber-700 dark:text-amber-400" data-testid="attempt-responses-output-unknown">{{ t('upstreamOps.attempts.responsesOutputUnknown') }}</p>
                  </template>
                  <template v-if="row.upstream_protocol === 'messages'">
                    <p class="break-words text-xs text-gray-500" data-testid="attempt-messages-speed">{{ t('upstreamOps.attempts.messagesSpeed', { value: row.speed }) }}</p>
                    <p class="break-words text-xs text-gray-500" data-testid="attempt-messages-thinking">{{ t('upstreamOps.attempts.messagesThinking', { value: row.thinking_mode }) }}</p>
                    <p v-if="row.thinking_mode === 'enabled'" class="break-words text-xs text-gray-500" data-testid="attempt-messages-budget">{{ t('upstreamOps.attempts.messagesBudget', { value: number(row.thinking_budget_tokens, 0) }) }}</p>
                  </template>
                  <template v-if="row.upstream_protocol === 'gemini_generate_content' || row.upstream_protocol === 'gemini_stream_generate_content'">
                    <p class="break-words text-xs text-gray-500" data-testid="attempt-gemini-thinking">{{ t('upstreamOps.attempts.geminiThinking') }} {{ t(`upstreamOps.attempts.geminiModes.${row.thinking_mode}`) }}</p>
                    <p v-if="row.thinking_mode === 'budget_fixed'" class="break-words text-xs text-gray-500" data-testid="attempt-gemini-budget">{{ t('upstreamOps.attempts.messagesBudget', { value: number(row.thinking_budget_tokens, 0) }) }}</p>
                    <p v-if="row.thinking_mode === 'level'" class="break-words text-xs text-gray-500" data-testid="attempt-gemini-level">{{ t('upstreamOps.attempts.geminiLevel', { value: row.thinking_level }) }}</p>
                    <p class="break-words text-xs text-gray-500" data-testid="attempt-gemini-thoughts">{{ t('upstreamOps.attempts.geminiThoughts') }} {{ t(`upstreamOps.attempts.geminiThoughtOptions.${row.include_thoughts}`) }}</p>
                  </template>
                </div>
                <p v-else class="text-xs text-amber-700 dark:text-amber-400" data-testid="attempt-request-scope-unknown">{{ t('upstreamOps.attempts.physicalScopeUnknown') }}</p>
                <UpstreamWaitMetrics :transport="row.transport" :waits="row.waits" scope="attempts" />
                <UpstreamAttemptCacheMetrics :cache="row.raw_cache" :attempts="row.attempts" />
                <UpstreamOutputMetrics :output="row.output" :attempts="row.attempts" />
                <p class="text-xs text-gray-500">{{ t('upstreamOps.attempts.supplierScopeUnknown') }}</p>
                <details class="text-xs"><summary class="cursor-pointer text-primary-600 dark:text-primary-400">{{ t('upstreamOps.rawCache.route') }}</summary><p class="mt-2 break-all">{{ row.route_fingerprint ?? t('upstreamOps.unknown') }}</p><p class="mt-1 break-words">{{ row.latest_sample_at ?? t('upstreamOps.unknown') }}</p></details>
              </li>
            </ul>
            <p class="text-xs text-gray-500">{{ t('upstreamOps.rawCache.page', { page: applied.page, total: snapshot.attempts.data.total }) }}</p>
          </template>
        </section>
        <section v-if="snapshot.raw_cache" class="card min-w-0 space-y-4 p-4" data-testid="upstream-raw-cache" aria-labelledby="upstream-raw-cache-title">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h2 id="upstream-raw-cache-title" class="font-semibold">{{ t('upstreamOps.rawCache.title') }}</h2>
            <span v-if="cacheData?.summary" class="rounded-full bg-primary-50 px-3 py-1 text-xs dark:bg-dark-800" data-testid="upstream-cache-status">{{ t(`upstreamOps.rawCache.${cacheSummary?.status ?? 'unknown'}`) }}</span>
          </div>
          <details class="text-xs text-gray-500">
            <summary class="cursor-pointer">{{ t('upstreamOps.rawCache.how') }}</summary>
            <p class="mt-1 leading-5">{{ t('upstreamOps.rawCache.scope') }}</p>
          </details>
          <p v-if="!cacheData?.summary" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t('upstreamOps.queryFailed') }}</p>
          <template v-else>
            <dl class="grid gap-3 sm:grid-cols-3">
              <div><dt class="text-sm text-gray-500">{{ t('upstreamOps.rawCache.tokenRate') }}</dt><dd class="text-2xl font-semibold tabular-nums" data-testid="upstream-cache-token-rate">{{ cachePercent(cacheSummary?.read) }}</dd></div>
              <div><dt class="text-sm text-gray-500">{{ t('upstreamOps.rawCache.requestRate') }}</dt><dd class="text-2xl font-semibold tabular-nums" data-testid="upstream-cache-request-rate">{{ cachePercent(cacheSummary?.hit) }}</dd></div>
              <div><dt class="text-sm text-gray-500">{{ t('upstreamOps.rawCache.coverage') }}</dt><dd class="text-2xl font-semibold tabular-nums" data-testid="upstream-cache-coverage">{{ cachePercent(cacheSummary?.coverage) }}</dd></div>
            </dl>
            <p v-if="cacheSummary?.counts" class="break-words text-sm">{{ t('upstreamOps.rawCache.counts', { hits: number(cacheData.summary.hit_requests, 0), observed: number(cacheData.summary.observed_requests, 0), total: number(cacheData.summary.requests, 0), unknown: number(cacheData.summary.unknown_requests, 0), unattributed: number(cacheData.summary.unattributed_requests, 0) }) }}</p>
            <UpstreamTrafficSources :traffic="cacheData.traffic" :samples="cacheData.summary.requests" />
            <p v-if="cacheSummary?.status === 'empty'" class="text-sm text-gray-500">{{ t('upstreamOps.empty') }}</p>
            <ul v-else class="grid min-w-0 gap-3 lg:grid-cols-2">
              <li v-for="({ row, cache }, index) in cacheRows" :key="index" class="min-w-0 space-y-2 rounded-lg border border-gray-200 p-3 text-sm dark:border-dark-600" data-testid="upstream-cache-row">
                <p class="text-xs font-medium" data-testid="cache-traffic-source">{{ t(`upstreamOps.traffic.${trafficSource(row.traffic_source)}`) }}</p>
                <p class="break-all font-medium">#{{ row.account_id }} · {{ t('upstreamOps.rawCache.credential') }} {{ row.credential_fingerprint?.slice(0, 12) ?? t('upstreamOps.unknown') }}</p>
                <p class="break-words">{{ row.public_model }} → {{ row.upstream_model ?? t('upstreamOps.unknown') }}</p>
                <p class="break-words text-xs text-gray-500">{{ row.protocol ?? t('upstreamOps.unknown') }} / {{ row.transport ?? t('upstreamOps.unknown') }} · {{ row.service_tier || t('upstreamOps.unknown') }} · {{ row.reasoning_effort || t('upstreamOps.unknown') }}</p>
                <p class="text-xs text-gray-500">{{ row.stream === true ? t('upstreamOps.rawCache.streaming') : row.stream === false ? t('upstreamOps.rawCache.nonStreaming') : t('upstreamOps.unknown') }}</p>
                <dl class="grid grid-cols-3 gap-2 tabular-nums">
                  <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.rawCache.tokenRate') }}</dt><dd>{{ cachePercent(cache?.read) }}</dd></div>
                  <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.rawCache.requestRate') }}</dt><dd>{{ cachePercent(cache?.hit) }}</dd></div>
                  <div><dt class="text-xs text-gray-500">{{ t('upstreamOps.rawCache.coverage') }}</dt><dd>{{ cachePercent(cache?.coverage) }}</dd></div>
                </dl>
                <p v-if="cache?.counts" class="break-words text-xs text-gray-500">{{ t('upstreamOps.rawCache.rowCounts', { hits: number(row.hit_requests, 0), observed: number(row.observed_requests, 0), total: number(row.requests, 0), read: number(row.read_tokens, 0), input: number(row.input_tokens, 0) }) }}</p>
                <UpstreamWaitMetrics :transport="row.transport" :waits="row.waits" scope="cache" />
                <p class="text-xs text-amber-700 dark:text-amber-400">{{ t('upstreamOps.rawCache.groupUnknown') }}</p>
                <details class="text-xs"><summary class="cursor-pointer text-primary-600 dark:text-primary-400">{{ t('upstreamOps.rawCache.route') }}</summary><p class="mt-2 break-all">{{ row.route_fingerprint ?? t('upstreamOps.unknown') }}</p><p class="mt-1 break-words">{{ cache?.counts?.latest_sample_at ?? t('upstreamOps.unknown') }}</p></details>
              </li>
            </ul>
            <p class="text-xs text-gray-500">{{ t('upstreamOps.rawCache.page', { page: applied.page, total: cacheData.total }) }}</p>
          </template>
        </section>
        <section class="card space-y-3 p-4"><h2 class="font-semibold">{{ t('upstreamOps.quality') }}</h2><p class="text-sm text-gray-500">{{ t('upstreamOps.qualityNote') }}</p><p v-if="snapshot.quality.status !== 'ready'" role="alert">{{ snapshot.quality.error }}</p><template v-else-if="snapshot.quality.data"><p>{{ t('upstreamOps.rounds') }} {{ snapshot.quality.data.summary.rounds }} · {{ t('upstreamOps.passed') }} {{ snapshot.quality.data.summary.passed }} · {{ t('upstreamOps.degraded') }} {{ snapshot.quality.data.summary.degraded }} · {{ t('upstreamOps.inconclusive') }} {{ snapshot.quality.data.summary.inconclusive }}</p><div class="overflow-x-auto"><table class="w-full min-w-[650px] text-left text-sm"><tbody><tr v-for="round in snapshot.quality.data.rows" :key="round.id"><td class="p-2">#{{ round.account_id }}</td><td>{{ round.measured_model }}</td><td>{{ round.observed_at }}</td><td><QualityRoundAssessment :round="round" :queried-at="snapshot.quality.queried_at" /></td><td><a v-if="toolVisible('/admin/account-quality')" class="underline text-primary-600" :href="`/admin/account-quality?plan_id=${round.plan_id}`">{{ t('upstreamOps.plan') }} #{{ round.plan_id }}</a></td></tr></tbody></table></div><p class="text-xs">{{ t('upstreamOps.pageScope') }} {{ applied.page }} · {{ snapshot.quality.data.total }}</p></template><a v-if="toolVisible('/admin/account-quality')" class="text-primary-600 underline" href="/admin/account-quality">{{ t('upstreamOps.quality') }}</a></section>
        <section class="card space-y-3 p-4"><h2 class="font-semibold">{{ t('upstreamOps.errors') }}</h2><p class="text-sm text-gray-500">{{ t('upstreamOps.errorNote') }}</p><p v-if="snapshot.errors.status !== 'ready'" role="alert">{{ snapshot.errors.error }}</p><template v-else-if="snapshot.errors.data"><p>{{ t('upstreamOps.errorRecords') }} {{ snapshot.errors.data.records }} · 5xx {{ snapshot.errors.data.upstream_5xx }}</p><p v-for="(row, i) in snapshot.errors.data.rows" :key="i" class="text-sm">{{ row.error_type }} / {{ row.error_phase }} / {{ row.status_code }}: {{ row.records }}</p></template><a class="text-primary-600 underline" href="/admin/ops">{{ t('upstreamOps.errors') }}</a></section>
            </div>
          </details>
      </template>
      <p v-if="editorLoading" role="status">{{ t('common.loading') }}</p><p v-if="editorError" role="alert" class="text-red-600">{{ editorError }}</p>
      <EditAccountModal v-if="editingAccount" :show="true" :account="editingAccount" :groups="editorGroups" :proxies="editorProxies" @close="closeEditors" @updated="accountSaved" />
      <NewAPIUpstreamConfigDialog v-if="configuringAccount" :show="true" :account="configuringAccount" @close="closeEditors" @saved="accountSaved" />
    </div>
  </component>
</template>
<script setup lang="ts">
import { useSmartToolVisibility } from '@/utils/smartOpsSidebar'
import { computed, defineAsyncComponent, inject, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { RouterLink, routeLocationKey, routerKey } from 'vue-router'
import { accountLocation, focusAccountLink, positiveRouteID, useAccountJourney, UPSTREAM_WORKBENCH_PATH, upstreamWorkbenchView, type UpstreamWorkbenchView } from '@/router/upstreamWorkbench'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import { formatDateTimeToMinute } from '@/utils/format'
import { useObservationClock } from '@/composables/useObservationClock'
import { salesProducts, supplyConcerns } from '@/utils/supplyOverview'
import { platformLabel } from '@/utils/platformColors'
import UpstreamLineCards from './UpstreamLineCards.vue'
import * as accountsAPI from '@/api/admin/accounts'
import * as groupsAPI from '@/api/admin/groups'
import * as proxiesAPI from '@/api/admin/proxies'
import type { Account, AdminGroup, Proxy } from '@/types'
const EditAccountModal = defineAsyncComponent(() => import('@/components/account/EditAccountModal.vue'))
const NewAPIUpstreamConfigDialog = defineAsyncComponent(() => import('@/components/account/NewAPIUpstreamConfigDialog.vue'))
const ChannelConfiguration = defineAsyncComponent(() => import('./ChannelConfiguration.vue').then(module => module.default))
import ProcurementCatalogManager from './ProcurementCatalogManager.vue'
import ProcurementSourceInventory from './ProcurementSourceInventory.vue'
import ProcurementProductImpact from './ProcurementProductImpact.vue'
import ProcurementSupplyIssues from './ProcurementSupplyIssues.vue'
import QualityRoundAssessment from './QualityRoundAssessment.vue'
import UpstreamWaitMetrics from './UpstreamWaitMetrics.vue'
import UpstreamOutputMetrics from './UpstreamOutputMetrics.vue'
import { finalCache, isFinalCache, observationPercent } from '@/utils/observationMetrics'
import UpstreamAttemptCacheMetrics from './UpstreamAttemptCacheMetrics.vue'
import UpstreamTrafficSources from './UpstreamTrafficSources.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { SUPPLY_STATES, getSupplyOverview, type SupplyOverview, type SupplyOverviewProduct, type SupplyOverviewLine, type SupplyOverviewRow } from '@/api/admin/supplyOverview'
import { readOperations, type OperationsQuery, type OperationsSnapshot, type OperationsRow, type UpstreamMetrics, type UpstreamAttemptRow, type UpstreamSourceUsageRow } from '@/api/admin/upstreamOperations'
withDefaults(defineProps<{ embedded?: boolean }>(), { embedded: false })
const toolVisible = useSmartToolVisibility()
const { t } = useI18n()
const dailyTabs = ['overview', 'products', 'inventory', 'accounts', 'issues'] as const
const extraTabs = computed(() => (['diagnostics', 'configuration', 'all'] as const).filter(tab =>
  tab === 'configuration' ? toolVisible('/admin/channel-config') : toolVisible(UPSTREAM_WORKBENCH_PATH)))
const route = inject(routeLocationKey, undefined), router = inject(routerKey, undefined)
const activeTab = ref<UpstreamWorkbenchView>(route?.path === UPSTREAM_WORKBENCH_PATH ? upstreamWorkbenchView(route.query.view) : 'all')
watch(() => route?.query.view, view => {
  if (route?.path === UPSTREAM_WORKBENCH_PATH) activeTab.value = upstreamWorkbenchView(view)
})
function selectView(view: UpstreamWorkbenchView) {
  if (route?.path === UPSTREAM_WORKBENCH_PATH && router) {
    return router.push({ path: route.path, query: { ...route.query, view: view === 'overview' ? undefined : view,
      product_id: view === 'products' ? inspectedProduct.value?.id : undefined }, hash: route.hash })
  }
  activeTab.value = view
}
const catalogManager = ref<InstanceType<typeof ProcurementCatalogManager> | null>(null)
const inspectedProduct = ref<AdminGroup | null>(null)
function selectProduct(product: AdminGroup | null) {
  inspectedProduct.value = product
  failedLookup.value = null
  if (activeTab.value !== 'products' || !router || !route) return
  if (positiveRouteID(route.query.product_id) === product?.id) return
  journey.remember({})
  void router.replace({ query: { ...route.query, product_id: product?.id }, hash: route.hash })
}
async function inspectProduct(product: AdminGroup) {
  inspectedProduct.value = product
  await selectView('products')
  await nextTick()
  const heading = document.getElementById('product-impact-title')
  heading?.setAttribute('tabindex', '-1')
  heading?.focus({ preventScroll: true })
  heading?.scrollIntoView?.({ block: 'start' })
}
const showSection = (section: Exclude<UpstreamWorkbenchView, 'all' | 'configuration'>) => activeTab.value === 'all' || activeTab.value === section
const attemptKeys = ['attempts', 'logical_requests', 'succeeded', 'failed', 'interrupted', 'unknown'] as const
const validAttempts = computed(() => {
  const section = snapshot.value?.attempts
  return section?.status === 'ready' && section.data?.version === 1 && section.data.source === 'retained_physical_transport_attempts'
})
const amountKeys = ['requests'] as const
const sortKeys = [...amountKeys, 'name']
const at = new Date(), start = new Date(at.getTime()-86400000)
const local = (d: Date) => new Date(d.getTime()-d.getTimezoneOffset()*60000).toISOString().slice(0,16)
const from=ref(local(start)), until=ref(local(at))
const initial: OperationsQuery = { from:start.toISOString(),until:at.toISOString(),upstream:'',account_id:0,group_id:0,model:'',model_scope:'public',dimension:'upstream',sort:'requests',direction:'desc',page:1,page_size:20 }
const draft=ref<OperationsQuery>({...initial}), applied=ref<OperationsQuery>({...initial})
const readElapsedMs=ref(0)
const snapshot=ref<OperationsSnapshot|null>(null), loading=ref(false), error=ref('')
let request=0, alive=true, controller: AbortController|undefined
const editingAccount=ref<Account|null>(null), configuringAccount=ref<Account|null>(null)
const editorGroups=ref<AdminGroup[]>([]), editorProxies=ref<Proxy[]>([]), editorLoading=ref(false), editorError=ref('')
let editorRequest=0
function closeEditors(){editorRequest++;editingAccount.value=null;configuringAccount.value=null;editorError.value='';editorLoading.value=false}
async function openAccountEditor(id:number){
 closeEditors();const generation=++editorRequest;editorLoading.value=true
 try{const [account,groups,proxies]=await Promise.all([accountsAPI.getById(id),groupsAPI.getAllIncludingInactive(),proxiesAPI.getAll()]);if(!alive||generation!==editorRequest)return;editingAccount.value=account;editorGroups.value=groups;editorProxies.value=proxies}
 catch{if(alive&&generation===editorRequest)editorError.value=t('upstreamOps.queryFailed')}
 finally{if(alive&&generation===editorRequest)editorLoading.value=false}
}
async function openPriceAuthorization(id:number){
 closeEditors();const generation=++editorRequest;editorLoading.value=true
 try{const account=await accountsAPI.getById(id);if(alive&&generation===editorRequest)configuringAccount.value=account}
 catch{if(alive&&generation===editorRequest)editorError.value=t('upstreamOps.queryFailed')}
 finally{if(alive&&generation===editorRequest)editorLoading.value=false}
}
async function accountSaved(){closeEditors();await load()}

function number(v: number|null|undefined, decimals=6) { return v==null || !Number.isFinite(v) ? t('upstreamOps.unknown') : v.toLocaleString(undefined,{minimumFractionDigits:decimals,maximumFractionDigits:decimals}) }
function percent(value: number | null | undefined) { return value != null && Number.isFinite(value) && value >= 0 && value <= 1 ? `${(value * 100).toFixed(1)}%` : t('upstreamOps.unknown') }
const cacheData = computed(() => {
  const section = snapshot.value?.raw_cache
  return section?.status === 'ready' && isFinalCache(section.data) ? section.data : null
})
const sourceUsage = computed(() => snapshot.value?.source_usage?.status === 'ready' ? snapshot.value.source_usage.data : null)
const hasNextPage = computed(() => {
  const current = snapshot.value
  if (!current) return false
  const { usage, quality, attempts } = current
  const totals = [usage.member_total, usage.total, usage.catalog_total, sourceUsage.value?.total,
    quality.status === 'ready' ? quality.data?.total : null, cacheData.value?.summary ? cacheData.value.total : null,
    validAttempts.value ? attempts?.data?.total : null]
  return totals.some(total => total != null && Number.isSafeInteger(total) && total > applied.value.page * applied.value.page_size)
})
const cacheSummary = computed(() => finalCache(cacheData.value?.summary))
const cacheRows = computed(() => cacheData.value?.rows.map(row => ({ row, cache: finalCache(row) })) ?? [])
const cachePercent = (value?: number | null) => observationPercent(value, t('upstreamOps.unknown'))
function trafficSource(source: string | undefined) { return source === 'gateway_ingress' || source === 'account_connection_test' ? source : 'unknown' }
function validRequestScope(row: UpstreamAttemptRow) {
 const responseOptions = [row.reasoning_summary, row.encrypted_content, row.text_verbosity]
 if(row.capability != null && (!['responses','responses_compact'].includes(row.upstream_protocol ?? '') ||
  !['text','client_function','unconfirmed'].includes(row.capability) || responseOptions.some(value => value == null))) return false
 if(responseOptions.some(value => value != null)) {
  if(!['responses','responses_compact'].includes(row.upstream_protocol ?? '') ||
   !['unspecified','none','auto','concise','detailed'].includes(row.reasoning_summary ?? '') ||
   !['not_requested','requested'].includes(row.encrypted_content ?? '') ||
   !['unspecified','low','medium','high'].includes(row.text_verbosity ?? '')) return false
 }
 if(row.upstream_protocol === 'gemini_generate_content' || row.upstream_protocol === 'gemini_stream_generate_content') {
  if(row.service_tier !== 'unspecified' || row.reasoning_effort !== 'unspecified' || row.speed != null || !['unspecified','enabled','disabled'].includes(row.include_thoughts ?? '') || row.upstream_stream !== (row.upstream_protocol === 'gemini_stream_generate_content')) return false
  if(row.thinking_mode === 'level') return ['minimal','low','medium','high','MINIMAL','LOW','MEDIUM','HIGH'].includes(row.thinking_level ?? '') && row.thinking_budget_tokens == null
  if(row.thinking_level != null) return false
  if(row.thinking_mode === 'budget_fixed') return Number.isSafeInteger(row.thinking_budget_tokens) && row.thinking_budget_tokens! > 0
  return ['unspecified','budget_dynamic','budget_zero'].includes(row.thinking_mode ?? '') && row.thinking_budget_tokens == null
 }
 if(row.upstream_protocol !== 'messages') return true
 if(row.thinking_level != null || row.include_thoughts != null) return false
 if(!['unspecified','auto','standard_only'].includes(row.service_tier ?? '') || !['unspecified','low','medium','high','max'].includes(row.reasoning_effort ?? '') || !['unspecified','standard','fast'].includes(row.speed ?? '')) return false
 if(row.thinking_mode === 'enabled') return Number.isSafeInteger(row.thinking_budget_tokens) && row.thinking_budget_tokens! > 0
 return ['unspecified','disabled','adaptive'].includes(row.thinking_mode ?? '') && row.thinking_budget_tokens == null
}
function formatMetric(m:UpstreamMetrics,key:typeof amountKeys[number]) {return number(m[key],0)}
function sourceUsageKey(row: UpstreamSourceUsageRow) { return JSON.stringify([row.account_id, row.requested_model, row.upstream_model, row.service_tier, row.supplier_group_status, row.supplier_provider_id, row.supplier_site_ref, row.supplier_group_id]) }
const supply = ref<SupplyOverview | null>(null), supplyError = ref(''), supplyLoading = ref(false)
const supplyRow = ref<SupplyOverviewRow | null>(null), productSearch = ref('')
const openingProduct = ref<number | null>(null), failedLookup = ref<number | null>(null)
let supplyController: AbortController | undefined, lookupController: AbortController | undefined
const showRoster = computed(() => showSection('overview') || activeTab.value === 'issues')
const manualOpen = ref(false), cause = ref(''), productPage = ref(1), pageSize = 20
const products = computed(() => salesProducts(supply.value))
const productNames = computed(() => new Map(products.value?.map(p => [p.id, p.name])))
const { observedNow: serverTime, observe, clear: clearClock } = useObservationClock()
const linesExpired = computed(() => supply.value?.lines.some(line => line.rows.some(row =>
  (row.state === 'sellable' || row.state === 'observing') && !(Date.parse(row.valid_until ?? '') > serverTime.value))))
watch(linesExpired, expired => { if (expired) supplyRow.value = null })
const journey = useAccountJourney()
function rosterPosition(product: number) {
  return { product, search: productSearch.value, page: productPage.value, cause: cause.value }
}
function visitAccount(event: MouseEvent, product: number, account: number) {
  journey.visit(event, account, product, rosterPosition(product))
}
const results = computed(() => {
  const failed = new Set(supply.value?.failed_product_ids)
  return (products.value ?? []).map(p => supplyConcerns(p, failed.has(p.id), serverTime.value))
    .sort((a, b) => Number(a.downstream === 'none') - Number(b.downstream === 'none') || a.enabled_accounts - b.enabled_accounts)
})
const affectedCount = computed(() => results.value.filter(p => p.reasons.length).length)
const incompleteCount = computed(() => results.value.filter(p => p.incomplete).length)
const unauditedCount = computed(() => results.value.filter(p => !p.has_saved_scopes).length)
const causes = computed(() => {
  const counts = new Map<string, number>()
  for (const p of results.value) for (const key of p.reasons) counts.set(key, (counts.get(key) ?? 0) + 1)
  return counts
})
const visibleProducts = computed(() => {
  const query = (products.value?.length ?? 0) > 10 ? productSearch.value.toLowerCase() : ''
  return results.value.filter(p => (activeTab.value !== 'issues' || (cause.value ? p.reasons.includes(cause.value) : p.reasons.length)) &&
    (!query || `${p.name} ${platformLabel(p.platform)} #${p.id}`.toLowerCase().includes(query)))
})
const currentProducts = computed(() => {
  const rows = visibleProducts.value.slice((productPage.value - 1) * pageSize, productPage.value * pageSize)
  const first = cause.value
  if (activeTab.value !== 'issues' || !first) return rows
  return rows.map(p => ({ ...p, reasons: [first, ...p.reasons.filter(reason => reason !== first)] }))
})
watch([cause, productSearch], () => { productPage.value = 1 }, { flush: 'sync' })
watch(results, () => {
  if (!supply.value) return
  if (cause.value && !causes.value.has(cause.value)) cause.value = ''
  productPage.value = Math.max(1, Math.min(productPage.value, Math.ceil(visibleProducts.value.length / pageSize)))
})
function reasonLabel(reason: string) {
  const [state, kind] = reason.split(':')
  if (!kind) return t(`upstreamOps.supply.${reason}`)
  const path = 'upstreamOps.productImpact.authorization.supply.issues'
  return `${t(`${path}.states.${state}`)} · ${t(`${path}.kinds.${kind}`)}`
}
const multiplier = (rate: number | null) => rate === null ? t('upstreamOps.unknown') : `${Number(rate.toFixed(6))}×`
const enabledText = (product: SupplyOverviewProduct) => t('upstreamOps.supply.enabled', { count: product.enabled_accounts, total: product.bound_accounts })
async function openProduct(id: number, restore = false) {
  lookupController?.abort()
  const signal = (lookupController = new AbortController()).signal
  openingProduct.value = id; failedLookup.value = null
  try {
    const group = await groupsAPI.getById(id, signal)
    if (!alive || signal.aborted) return
    if (group.id !== id || group.status !== 'active') throw new Error('Product changed')
    if (restore) inspectedProduct.value = group
    else {
      journey.remember(rosterPosition(id))
      await inspectProduct(group)
    }
  } catch {
    if (alive && !signal.aborted) failedLookup.value = id
  } finally {
    if (alive && !signal.aborted) openingProduct.value = null
  }
}
function clearSupply() {
  clearClock()
  supplyController?.abort(); supplyLoading.value = false; supplyError.value = ''
  supply.value = null; supplyRow.value = null
  lookupController?.abort(); openingProduct.value = null; failedLookup.value = null
}
async function loadSupply(restore = false) {
  clearSupply()
  const signal = (supplyController = new AbortController()).signal
  supplyLoading.value = true
  try {
    const started = performance.now()
    const next = await getSupplyOverview(signal)
    if (!next || !Array.isArray(next.lines) || next.lines.some(line => !line || !Array.isArray(line.rows) || line.rows.some(row => !row || !SUPPLY_STATES.includes(row.state))) ||
      (next.failed_product_ids !== undefined && (!Array.isArray(next.failed_product_ids) || next.failed_product_ids.some(id => !Number.isSafeInteger(id) || id <= 0))) || next.dispatchable !== false || !Number.isFinite(Date.parse(next.observed_at))) throw new Error('Invalid overview')
    if (!alive || signal.aborted) return
    supply.value = next
    supplyLoading.value = false
    observe(next.observed_at, started)
    if (restore && products.value) {
      const pos = journey.position()
      productSearch.value = typeof pos?.search === 'string' ? pos.search.slice(0, 120) : ''
      cause.value = activeTab.value === 'issues' && typeof pos?.cause === 'string' && causes.value.has(pos.cause) ? pos.cause : ''
      const target = pos?.product ?? positiveRouteID(route?.query.group_id)
      const index = visibleProducts.value.findIndex(p => p.id === target)
      const requestedPage = typeof pos?.page === 'number' && Number.isSafeInteger(pos.page) && pos.page > 0 ? pos.page : positiveRouteID(route?.query.page) ?? 1
      productPage.value = index >= 0 ? Math.floor(index / pageSize) + 1 : requestedPage
      if (index >= 0) void focusAccountLink(pos?.account ? `account-${target}-${pos.account}` : `inspect-product-${target}`)
    }
  } catch {
    if (alive && !signal.aborted) supplyError.value = t('upstreamOps.supply.loadFailed')
  } finally {
    if (alive && !signal.aborted) supplyLoading.value = false
  }
}
function lineRange(line:SupplyOverviewLine){if(line.invalid)return t('upstreamOps.supply.invalid');if(line.unbounded)return t('upstreamOps.supply.unbounded');return `${line.min_rate ?? '0'}–${line.max_rate ?? '∞'}`}
function refreshView(restore = false) {
  if (restore && activeTab.value === 'products' && route?.path === UPSTREAM_WORKBENCH_PATH) {
    const pos = journey.position()
    const raw = route?.query.product_id
    const id = raw === undefined && pos?.detail && typeof pos.product === 'number' ? pos.product : positiveRouteID(raw)
    if (inspectedProduct.value?.id !== id) inspectedProduct.value = null
    if (!id && raw !== undefined) failedLookup.value = -1
    if (id && !inspectedProduct.value) void openProduct(id, true)
  }
  if (showRoster.value) void loadSupply(restore)
  if (showSection('diagnostics')) void load()
}
async function load() {
 const id=++request, started=performance.now(); controller?.abort(); controller=new AbortController(); loading.value=true; error.value=''; snapshot.value=null
 try { const next=await readOperations({...applied.value},controller.signal); if(alive && request===id) { readElapsedMs.value=Math.max(0,performance.now()-started); snapshot.value=next } }
 catch { if(alive && request===id) error.value=t('upstreamOps.queryFailed') }
 finally { if(alive && request===id) loading.value=false }
}
function apply() { const a=new Date(from.value), b=new Date(until.value); if(!Number.isFinite(a.getTime())||!Number.isFinite(b.getTime())||b<=a||b.getTime()-a.getTime()>31*86400000){error.value=t('upstreamOps.invalidRange');return} applied.value={...draft.value,from:a.toISOString(),until:b.toISOString(),page:1};void load() }
function last24h(){const end=new Date();applied.value={...draft.value,from:new Date(end.getTime()-86400000).toISOString(),until:end.toISOString(),page:1};from.value=local(new Date(applied.value.from));until.value=local(end);void load()}
function page(delta:number){applied.value={...applied.value,page:applied.value.page+delta};void load()}
function drill(row:OperationsRow){if(applied.value.dimension==='upstream'){applied.value={...applied.value,upstream:row.key,account_id:0,dimension:'account',page:1}}else if(applied.value.dimension==='account'){applied.value={...applied.value,account_id:Number(row.key),dimension:'model',page:1}}draft.value={...applied.value};void load()}
function selectUpstream(key:string){applied.value={...applied.value,upstream:key,account_id:0,dimension:'account',page:1};draft.value={...applied.value};void load()}
function selectAccount(id:number){applied.value={...applied.value,account_id:id,dimension:'model',page:1};draft.value={...applied.value};void load()}
function overview(){applied.value={...applied.value,upstream:'',account_id:0,dimension:'upstream',page:1};draft.value={...applied.value};void load()}
watch([activeTab, () => route?.query.product_id], ([view], [previous]) => {
  if (view === previous && view !== 'products') return
  if (view !== 'products') inspectedProduct.value = null
  manualOpen.value = false
  clearSupply()
  request++; controller?.abort(); loading.value = false; error.value = ''; snapshot.value = null; closeEditors()
  refreshView(true)
})
onMounted(() => refreshView(true))
onBeforeUnmount(() => { alive = false; clearSupply(); request++; controller?.abort(); closeEditors() })
</script>
