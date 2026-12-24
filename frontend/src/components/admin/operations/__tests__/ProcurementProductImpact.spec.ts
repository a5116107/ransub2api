import { ref } from 'vue'
import { smartToolVisibility } from '@/utils/smartOpsSidebar'
import { createMemoryHistory, createRouter } from 'vue-router'
import { mount, flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import ProcurementProductImpactView from '../ProcurementProductImpact.vue'
import ProcurementSourceInventoryView from '../ProcurementSourceInventory.vue'
import ProcurementSourceModelMonitoring from '../ProcurementSourceModelMonitoring.vue'
import Select from '@/components/common/Select.vue'
import { list as listGroups } from '@/api/admin/groups'
import { listProcurementSources, readProcurementSourceMonitoring, type ProcurementSourceMapping } from '@/api/admin/procurementSources'
import { applyProcurementRecipe, previewProcurementProductImpact, readProcurementManagement, previewProcurementManagement, saveProcurementManagement, readProcurementSharedMonitoring, configureProcurementSharedMonitoringMaintenance, type ProcurementManagementState, type ProcurementManagementPreview, type ProcurementManagementReview, type ProcurementProductImpact, type ProcurementSourceInventory, type ProcurementWriterReview } from '@/api/admin/procurementCatalog'
import { validProcurementProductImpact, validProcurementManagementPreview, validProcurementManagementState, validProcurementManagementReconciliation, validProcurementSupplyObservation, validProcurementSupplyIssues } from '@/utils/procurementProductImpact'
import zh from '@/i18n/locales/zh/upstreamOps'
import en from '@/i18n/locales/en/upstreamOps'
import { listQualityPresets, type QualityRulePreset } from '@/api/admin/accountQuality'
import { observationRecipePreset } from '@/utils/procurementProductImpact'
import type { MonitoringProbeCoverage } from '@/types/monitoringProbeBudget'

vi.mock('vue-i18n', async importOriginal => ({ ...(await importOriginal<typeof import('vue-i18n')>()), useI18n: () => ({ t: (key: string, values?: Record<string, unknown>) => `${key}${values ? ' ' + JSON.stringify(values) : ''}` }) }))
vi.mock('@/api/admin/groups', () => ({ list: vi.fn() }))
vi.mock('@/api/admin/accountQuality', () => ({ listQualityPresets: vi.fn() }))
vi.mock('@/api/admin/procurementSources', async original => ({ ...(await original<typeof import('@/api/admin/procurementSources')>()), listProcurementSources: vi.fn(), readProcurementSourceMonitoring: vi.fn() }))
vi.mock('@/api/admin/procurementCatalog', () => ({ applyProcurementRecipe: vi.fn(), previewProcurementProductImpact: vi.fn(), readProcurementManagement: vi.fn(), previewProcurementManagement: vi.fn(), saveProcurementManagement: vi.fn(), readProcurementSharedMonitoring: vi.fn(), configureProcurementSharedMonitoringMaintenance: vi.fn() }))
const p = 'upstreamOps.productImpact.'
const wrappers: ReturnType<typeof mount>[] = []
const product = (id = 2) => ({ id, name: `Sales ${id}`, platform: 'openai', status: 'active' })
const fixture = (): ProcurementProductImpact => ({
  version: 1, observed_at: '2026-11-20T04:30:00Z', group_status: 'active', gate_enabled: false,
  bound_accounts: 3, considered_accounts: 2, user_override_count: 1,
  report: { group_id: 2, group_name: 'Fixed sale', platform: 'openai', effective_gate: true, assumed_enabled: true,
    default_d: .2, min_effective_d: .1, threshold_default: .17, threshold_min_d: .085, model_counts_scope: 'account_price_only',
    verdicts: [9, 14].map(id => ({ account_id: id, name: 'Supplier ' + id, platform: 'openai', class: 'rejected_threshold',
      account_rate: 1, effective_upstream_rate: 1, rate_source: 'manual', warnings: ['manual_rate_1_suspected_unmaintained'],
      estimated_cost_rate: .1, estimated_cost_source: 'saved' })) }
})
const reviewFixture = (): ProcurementManagementReview => ({
  version: 1, mode: 'manual', scope: 'current_bindings_and_saved_rule_targets', inventory_complete: true,
  rules_examined: 3, conflicting_rules: 1, protection_rules: 1, unknown_rules: 0, judge_dependency_rules: 1,
  rules: [
    { plan_id: 12, account_id: 14, account_name: 'Former supplier', enabled: false, action: 'observe_only', risk: 'membership_conflict', writes_product: false, retained_ownership: true, saved_product_ownership: true, judge_depends_on_product: false },
    { plan_id: 16, account_id: 9, account_name: 'Current supplier', enabled: true, action: 'disable_scheduling', risk: 'account_protection', writes_product: false, retained_ownership: false, saved_product_ownership: false, judge_depends_on_product: false },
    { plan_id: 18, account_id: 9, account_name: 'Current supplier', enabled: true, action: 'observe_only', risk: 'observation', writes_product: false, retained_ownership: false, saved_product_ownership: false, judge_depends_on_product: true }
  ],
  budget: { state: 'partial', revision: 3, enforced: true, inventory_complete: true, minimum_requests_per_day: 3000,
    regular_day_capacity: 80000, unestimated_sources: 4, reasons: [], warnings: [], window_start: '2026-11-21T00:00:00Z', window_end: '2026-11-22T00:00:00Z' }
})
const inventoryFixture = (): ProcurementSourceInventory => ({
  version: 1, state: 'approved_sources', policy_revision: 4, approved_accounts: 2, unbound_approved_accounts: 1,
  groups: [{ id: 8, name: 'Approved supply group', state: 'active' }],
  accounts: [9, 14, 20, 30].map(id => ({ account_id: id, name: id === 30 ? 'Not yet in product' : 'Supplier ' + id,
    platform: 'openai', status: id === 20 ? 'inactive' : 'active', schedulable: id !== 20, in_product: id !== 30, in_approved_sources: id === 9 || id === 30 }))
})
const writerFixture = (): ProcurementWriterReview => ({
  version: 1, scope: 'supply_candidates_and_explicit_writer_targets', inventory_complete: true, accounts_examined: 3,
  membership_conflicts: 2, account_protections: 1, historical_only: 1, unknown: 1,
  writers: [
    { kind: 'excel_bps_403', account_id: 9, account_name: 'Current supplier', enabled: true, risk: 'membership_conflict', writes_product: true, retained_ownership: false, reasons: ['moves_all_memberships'] },
    { kind: 'astra_scheduling', account_id: 30, account_name: 'External saved owner', enabled: false, risk: 'membership_conflict', writes_product: false, retained_ownership: true, reasons: ['astra_membership_owner'] },
    { kind: 'oauth_degradation', account_id: 9, account_name: 'Current supplier', enabled: false, risk: 'historical_only', writes_product: false, retained_ownership: false, reasons: ['native_history_not_exclusion'] },
    { kind: 'two_fa_admission', account_id: 14, account_name: 'Unbound enrollment', enabled: false, risk: 'account_protection', writes_product: false, retained_ownership: false, reasons: ['paused_enrollment_can_resume'] },
    { kind: 'oauth_degradation', account_id: null, account_name: '', enabled: null, risk: 'unknown', writes_product: false, retained_ownership: false, reasons: ['configuration_unreadable'] }
  ]
})
const managementStateFixture = (): ProcurementManagementState => ({ version: 1, group_id: 2, revision: 0, mode: 'manual', current_owned: 0, retained_owned: 0, manual_memberships: 3 })
const managementPreviewFixture = (): ProcurementManagementPreview => {
  const review = reviewFixture()
  review.source_inventory = inventoryFixture(); review.scope = 'current_bindings_and_approved_sources_and_saved_rule_targets'
  review.writer_review = { ...writerFixture(), membership_conflicts: 0, account_protections: 0, historical_only: 0, unknown: 0, writers: [] }
  return { version: 1, state: managementStateFixture(), observed_at: '2026-11-20T04:30:00Z', expires_at: '2026-11-20T04:32:00Z', fingerprint: 'a'.repeat(64), can_confirm: true,
    memberships: [{ account_id: 9, account_name: 'Current supplier', ownership: null, claimable: true, reasons: [], protections: ['quality_protection', 'judge_dependency'] }], review }
}
const scopedManagementPreviewFixture = (): ProcurementManagementPreview => {
  const value = managementPreviewFixture(), at = value.observed_at, until = '2026-11-20T04:30:30Z'
  const mapping = { id: 7, revision: 1, group_revision: 2, site_revision: 3 }
  const scope = { version: 2, protocol: 'responses_http', stream: true, model: 'sol', service_tier: 'unspecified', reasoning_effort: 'unspecified', capability: 'text' }
  const selection = { source_mapping: mapping, request: { account_id: 9, public_model: 'sol', scope } }
  const source = { version: 1, ...mapping, state: 'matching' as const, reason: 'source_scope_matching', selection: 'receipt_confirmed', valid_until: '2026-11-20T04:31:00Z', dispatchable: false as const }
  value.version = 2; value.expires_at = until; value.scopes = [selection]
  value.state = { ...managementStateFixture(), version: 2, revision: 1, mode: 'review', current_owned: 1, scope_state: 'saved', scopes: [selection] }
  value.review.mode = 'review'
  value.scope_reviews = [{ ...selection.request, state: 'not_configured', applicability: 'unknown', rate_source: 'unknown', effective_rate: null, bucket: null, qualification: 'not_evaluated', source_observation: source,
    product_procurement: { version: 3, group_id: 2, policy_revision: 1, price_basis: 'group_default', default_d: 2, threshold: 1.8, state: 'constraints_passed', price_class: 'admitted', price_valid_until: until,
      source_observation: source, source_approval: { version: 1, mapping_id: 7, local_group_id: 4, state: 'pass' }, candidate: { in_product: true, source_state: 'pass' },
      account_controls: { version: 1, state: 'pass', reason: 'account_controls_passed', evaluated_at: at, valid_until: until },
      answer_quality: { version: 1, required: false, state: 'not_required' }, availability: { version: 1, required: false, state: 'not_required' },
      evaluated_gates: { version: 6, state: 'pass', reason: 'all_evaluated_gates_passed', passed_gates: 4, required_gates: 4, evaluated_at: at, valid_until: until,
        gates: ['price', 'account_controls', 'source_registration', 'source_group'].map(key => ({ key, state: 'pass', reason: key === 'price' ? 'price_constraints_passed' : key + '_passed', valid_until: key === 'source_registration' ? source.valid_until : until })) }
    } }]
  return value
}
const reconciliationFixture = (operation: 'retain' | 'protected' | 'restore' | 'unconfirmed' = 'retain'): ProcurementManagementPreview => {
  const value = scopedManagementPreviewFixture(), review = value.scope_reviews![0]!
  value.version = 3; value.can_confirm = false; value.fingerprint = ''; value.read_completed_at = value.observed_at
  value.memberships[0]!.protections = []
  value.memberships[0]!.ownership = { version: 1, kind: 'procurement', revision: value.state.revision }
  value.reconciliation = { version: 1, scope: 'saved_review_authority', qualification: 'not_evaluated', dispatchable: false, can_apply: false,
    changes: [{ account_id: 9, operation, reason: 'constraints_passed', gate_state: 'pass', membership_state: 'current_revision', checks: [{ scope_index: 0, state: 'pass', reason: 'constraints_passed', review }] }] }
  delete value.scope_reviews
  const change = value.reconciliation.changes[0]!
  if (operation === 'protected') {
    value.memberships[0]!.ownership = null
    change.membership_state = 'manual'; change.reason = 'manual_membership'
  } else if (operation === 'restore') {
    value.memberships[0]!.ownership = null; value.memberships[0]!.claimable = false; value.memberships[0]!.reasons = ['membership_missing']
    value.review.source_inventory!.accounts.find(a => a.account_id === 9)!.in_product = false
    value.review.source_inventory!.unbound_approved_accounts++
    change.membership_state = 'missing'
    review.product_procurement!.candidate!.in_product = false
  } else if (operation === 'unconfirmed') {
    change.gate_state = 'unknown'; change.reason = 'constraints_unconfirmed'
    change.checks = [{ scope_index: 0, state: 'unknown', reason: 'source_changed' }]
  }
  return value
}
async function selectedManagement(w: ReturnType<typeof mount>) {
  const next = fixture(); next.management_review = managementPreviewFixture().review
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
  await choose(w); await preview(w)
  await w.get('[data-testid="management-select-9"]').setValue(true)
  await w.get('[data-testid="management-preview"]').trigger('click'); await flushPromises()
}
function view(visible: (path: string) => boolean = () => true) {
  const w = mount(ProcurementProductImpactView, { global: { provide: { [smartToolVisibility]: visible } } })
  wrappers.push(w); return w
}
async function choose(w: ReturnType<typeof mount>, id = 2) {
  w.getComponent(Select).vm.$emit('open'); await flushPromises()
  w.getComponent(Select).vm.$emit('update:modelValue', id); await flushPromises()
}
async function preview(w: ReturnType<typeof mount>) { await w.get('[data-testid="product-step-select"] form').trigger('submit'); await flushPromises() }
const recipeButton = '[data-testid="product-recipe-preview"]'
async function previewRecipe(w: ReturnType<typeof mount>) { await w.get(recipeButton).trigger('click'); await flushPromises() }
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listGroups).mockResolvedValue({ items: [product()], total: 1 } as never)
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(fixture())
  vi.mocked(readProcurementManagement).mockResolvedValue(managementStateFixture())
  vi.mocked(previewProcurementManagement).mockResolvedValue(managementPreviewFixture())
  vi.mocked(listQualityPresets).mockResolvedValue([])
  vi.mocked(listProcurementSources).mockImplementation(async ({ local_group_id }) =>
    ({ version: 1, observed_at: new Date().toISOString(), total: 0, items: [], page: 1, page_size: 20, local_group_id }))
})
it('opens an existing product passed by the issue overview without publishing, probing or trusting its old review', async () => {
  const w = mount(ProcurementProductImpactView, { props: { initialProduct: product(2) as never } }); wrappers.push(w)
  await flushPromises()
  expect(w.getComponent(Select).props('modelValue')).toBe(2)
  expect(w.get('#impact-product').text()).toContain('Sales 2')
  expect(w.find('#management-authorization-title').exists()).toBe(false)
  expect(readProcurementManagement).toHaveBeenCalledWith(2, expect.any(AbortSignal))
  expect(previewProcurementManagement).not.toHaveBeenCalled()
  expect(previewProcurementProductImpact).not.toHaveBeenCalled()
  expect(saveProcurementManagement).not.toHaveBeenCalled()
})

it('offers a precise price check only from supported, bound accounts in the current product', async () => {
  const next = fixture()
  next.management_review = managementPreviewFixture().review
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
  const w = view(); await choose(w); await preview(w)
  const sources = w.findAll('[data-testid="product-source-account"]')
  expect(sources[3]!.find('[data-testid="price-for-account"]').exists()).toBe(false)
  await sources[0]!.get('[data-testid="price-for-account"]').trigger('click')
  await w.findAll('[data-testid="product-impact-account"]')[1]!.get('[data-testid="price-for-account"]').trigger('click')
  expect(w.emitted('checkPrice')).toEqual([[2, 9, 'Supplier 9'], [2, 14, 'Supplier 14']])
  expect(previewProcurementManagement).not.toHaveBeenCalled()
  expect(saveProcurementManagement).not.toHaveBeenCalled()
  expect(applyProcurementRecipe).not.toHaveBeenCalled()
  const other = fixture(); other.report.platform = 'gemini'
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(other); await preview(w)
  expect(w.find('[data-testid="product-impact-account"]').exists()).toBe(true)
  expect(w.find('[data-testid="price-for-account"]').exists()).toBe(false)
})

it('switches from the listed base to the observed default, provider, status and real protection switch', async () => {
  vi.mocked(listGroups).mockResolvedValue({ items: [{ ...product(), rate_multiplier: .15, profit_control_enabled: true }], total: 1 } as never)
  const impact = fixture()
  impact.group_status = 'inactive'; impact.report.platform = 'gemini'; impact.management_review = managementPreviewFixture().review
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(impact)
  const w = view(); await choose(w)
  const header = w.get('[data-testid="product-step-select"]')
  expect(header.text()).toContain('workflow.saleRate')
  expect(header.text()).toContain('0.15×')
  await preview(w)
  expect(header.text()).toContain('workflow.checkedRate')
  expect(header.text()).toContain('0.2×')
  expect(header.text()).not.toContain('0.15×')
  expect(header.text()).toContain(p + 'gateOff')
  expect(header.text()).toContain(p + 'inactive')
  await w.get('[data-testid="product-source-group-select"]').setValue('8'); await flushPromises()
  expect(listProcurementSources).toHaveBeenCalledWith(expect.objectContaining({ platform: 'gemini' }), expect.any(AbortSignal))
  vi.mocked(previewProcurementProductImpact).mockRejectedValueOnce({ status: 403 }); await preview(w)
  expect(w.find('[data-testid="product-contract"]').exists()).toBe(false)
  expect(w.find('[data-testid="product-source-inventory"]').exists()).toBe(false)
})

it('guides an existing product through approved sources before checking supply, without starting detection or saving', async () => {
  const next = fixture()
  next.management_review = managementPreviewFixture().review
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
  const w = view()

  expect(w.get('[data-testid="product-step-select"]').find('#impact-product').exists()).toBe(true)
  expect(w.find('[data-testid="product-source-inventory"]').exists()).toBe(false)
  await choose(w)
  expect(w.find('[data-testid="product-sources-next"]').exists()).toBe(false)
  await preview(w)

  const sources = w.get('[data-testid="product-source-inventory"]')
  const supply = w.get('[data-testid="management-authorization"]')
  expect(sources.text()).toContain('Approved supply group')
  expect(supply.get('#management-authorization-title').text()).toContain('workflow.supply')
  expect(sources.element.compareDocumentPosition(supply.element) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(w.find('[data-testid="product-monitoring-recipe"]').exists()).toBe(false)
  await sources.get('[data-testid="product-sources-next"]').trigger('click'); await flushPromises()
  expect(supply.get('[data-testid="product-supply-conclusion"]').text()).toContain('workflow.noSavedScopes')
  expect((supply.get('details').element as HTMLDetailsElement).open).toBe(true)
  expect(previewProcurementManagement).not.toHaveBeenCalled()
  expect(saveProcurementManagement).not.toHaveBeenCalled()
  expect(applyProcurementRecipe).not.toHaveBeenCalled()
})

it('checks the saved product scopes from the guided path and keeps all saves separate', async () => {
  const next = fixture(), saved = reconciliationFixture()
  next.management_review = managementPreviewFixture().review
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
  vi.mocked(readProcurementManagement).mockResolvedValue(saved.state)
  vi.mocked(previewProcurementManagement).mockResolvedValue(saved)
  const w = view(); await choose(w); await preview(w)
  expect(previewProcurementManagement).not.toHaveBeenCalled()
  await w.get('[data-testid="product-sources-next"]').trigger('click'); await flushPromises()
  expect(previewProcurementManagement).toHaveBeenCalledWith(2, 'saved', expect.any(AbortSignal))
  expect(w.get('[data-testid="management-reconciliation"]').text()).toContain('authorization.reconciliation.title')
  expect(w.find('[data-testid="management-enable-auto"]').exists()).toBe(false)
  expect(saveProcurementManagement).not.toHaveBeenCalled()
})

it('opens the existing source inventory only for active approved groups of the selected product', async () => {
  const next = fixture()
  next.management_review = managementPreviewFixture().review
  next.management_review.source_inventory!.groups.push({ id: 12, name: 'Second approved group', state: 'active' })
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
  vi.mocked(listGroups).mockResolvedValue({ items: [product(), product(3)], total: 2 } as never)
  const w = view(); await choose(w); await preview(w)
  const select = w.get<HTMLSelectElement>('[data-testid="product-source-group-select"]')
  expect([...select.element.options].map(option => option.value)).toEqual(['', '8', '12'])
  expect(listProcurementSources).not.toHaveBeenCalled()
  await select.setValue('8'); await flushPromises()
  expect(listProcurementSources).toHaveBeenLastCalledWith({ search: '', platform: 'openai', page: 1, page_size: 20, local_group_id: 8 }, expect.any(AbortSignal))
  expect(w.getComponent(ProcurementSourceInventoryView).props('scope')).toMatchObject({ groupID: 8, product: { id: 2 } })
  await select.setValue('12'); await flushPromises()
  expect(listProcurementSources).toHaveBeenLastCalledWith(expect.objectContaining({ local_group_id: 12 }), expect.any(AbortSignal))
  await select.setValue(''); await flushPromises()
  expect(w.findComponent(ProcurementSourceInventoryView).exists()).toBe(false)
  expect(listProcurementSources).toHaveBeenCalledTimes(2)
  await select.setValue('8'); await flushPromises()
  w.getComponent(Select).vm.$emit('update:modelValue', 3); await flushPromises()
  expect(w.findComponent(ProcurementSourceInventoryView).exists()).toBe(false)
  expect(saveProcurementManagement).not.toHaveBeenCalled()
})

afterEach(() => { wrappers.splice(0).forEach(w => w.unmount()); vi.useRealTimers() })

const presetFixture = (): QualityRulePreset => ({ id: 7, name: 'Observe two models', model_id: 'model-a', cron_expression: '0 * * * *', enabled: true, max_results: 100,
  created_at: '2026-11-20T00:00:00Z', updated_at: '2026-11-20T00:00:00Z',
  pelican_config: { question_kind: 'candy', prompt: 'Private prompt', reasoning_effort: 'medium', parallel_count: 2, quality: { action: 'observe_only' } } })
const recipeFixture = (): ProcurementProductImpact => {
  const next = fixture(), review = reviewFixture()
  review.source_inventory = inventoryFixture(); review.scope = 'current_bindings_and_approved_sources_and_saved_rule_targets'
  next.management_review = review
  const coverage = { observed_at: next.observed_at, budget_revision: 3, enforced: true, can_save: true, blocking_reasons: [], warnings: [],
    inventory_complete: true, plan_inventory_complete: true, candy_inventory_complete: true, active_inventory_complete: true,
    minimum_total_requests_per_day: 3384, regular_day_capacity: 80000, schedule_window_start: review.budget.window_start, schedule_window_end: review.budget.window_end,
    unestimated_demand_sources: ['event_demand'] } as unknown as MonitoringProbeCoverage
  next.monitoring_recipe = { version: 1, preset_id: 7, preset_name: 'Observe two models', preset_updated_at: presetFixture().updated_at, source_policy_revision: 4,
    state: 'previewed', accounts: 2, demand: { additional_plans: 2, current_minimum_requests_per_day: 3000, delta_minimum_requests_per_day: 384, coverage } }
  return next
}

const reviewedRecipeFixture = (): ProcurementProductImpact => {
  const next = recipeFixture()
  next.monitoring_recipe!.version = 2
  next.monitoring_recipe!.distribution_review = { state: 'ready', examined_accounts: 2, conflicts: [] }
  return next
}

describe('read-only product monitoring recipe', () => {
  async function selectRecipe(w: ReturnType<typeof mount>) {
    await w.get('#impact-preset').trigger('focus'); await flushPromises(); await w.get('#impact-preset').setValue('7')
  }
  it.each([true, false])('separates an enabled=%s observation-plan conflict from sufficient budget', async enabled => {
    const next = reviewedRecipeFixture()
    next.monitoring_recipe!.demand!.coverage.unestimated_demand_sources = []
    next.monitoring_recipe!.distribution_review = { state: 'conflict', examined_accounts: 2, conflicts: [{ account_id: 9, plan_id: 18, enabled }] }
    vi.mocked(listQualityPresets).mockResolvedValue([presetFixture()]); vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await selectRecipe(w); await previewRecipe(w)
    expect(w.get('[data-testid="recipe-conclusion"]').text()).toContain(p + 'recipe.states.lower_bound_fits')
    expect(w.get('[data-testid="recipe-distribution-conclusion"]').text()).toContain(p + 'recipe.distribution.states.conflict')
    expect(w.get('[data-testid="recipe-distribution-conflict"]').text()).toContain('Supplier 9')
    expect(w.get('[data-testid="recipe-distribution-conflict"]').text()).toContain(`"plan":18`)
    expect(w.get('[data-testid="recipe-distribution-conflict"]').text()).toContain(p + `recipe.distribution.${enabled ? 'enabled' : 'paused'}`)
    expect(w.get('[data-testid="recipe-distribution"]').find('a').attributes('href')).toBe('/admin/account-quality')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it.each(['ready', 'unknown', 'legacy'])('reports %s uniqueness without claiming automatic distribution', async state => {
    const next = state === 'legacy' ? recipeFixture() : reviewedRecipeFixture()
    if (state === 'unknown') next.monitoring_recipe!.distribution_review = { state: 'unknown', examined_accounts: 0, conflicts: [] }
    vi.mocked(listQualityPresets).mockResolvedValue([presetFixture()]); vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await selectRecipe(w); await previewRecipe(w)
    expect(w.get('[data-testid="recipe-distribution-conclusion"]').text()).toContain(p + `recipe.distribution.states.${state}`)
    expect(w.findAll('[data-testid="recipe-distribution-conflict"]')).toHaveLength(0)
  })
  it('rejects incomplete, mismatched or contradictory uniqueness snapshots and recovers without losing the recipe', async () => {
    expect(validProcurementProductImpact(reviewedRecipeFixture(), 2, 7)).toBe(true)
    for (const mutate of [
      (v: ProcurementProductImpact) => { delete v.monitoring_recipe!.distribution_review },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.version = 1 },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.distribution_review!.examined_accounts = 1 },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.distribution_review!.state = 'conflict' },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.distribution_review!.conflicts.push({ account_id: 9, plan_id: 18, enabled: true }) },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.distribution_review = { state: 'unknown', examined_accounts: 2, conflicts: [] } },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.distribution_review = { state: 'conflict', examined_accounts: 2, conflicts: [{ account_id: 20, plan_id: 18, enabled: true }] } },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.distribution_review = { state: 'conflict', examined_accounts: 2, conflicts: [{ account_id: 9, plan_id: 0, enabled: false }] } },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.distribution_review = { state: 'conflict', examined_accounts: 2, conflicts: [{ account_id: 9, plan_id: 18, enabled: true }, { account_id: 9, plan_id: 19, enabled: false }] } }
    ]) {
      const next = reviewedRecipeFixture(); mutate(next)
      expect(validProcurementProductImpact(next, 2, 7)).toBe(false)
    }
    const bad = reviewedRecipeFixture(); delete bad.monitoring_recipe!.distribution_review
    vi.mocked(listQualityPresets).mockResolvedValue([presetFixture()]); vi.mocked(previewProcurementProductImpact).mockResolvedValueOnce(bad).mockResolvedValue(reviewedRecipeFixture())
    const w = view(); await choose(w); await selectRecipe(w); await previewRecipe(w)
    expect(w.get('[data-testid="product-impact-error"]').text()).toContain(p + 'failed')
    expect((w.get('#impact-preset').element as HTMLSelectElement).value).toBe('7')
    await previewRecipe(w)
    expect(w.get('[data-testid="recipe-distribution-conclusion"]').text()).toContain(p + 'recipe.distribution.states.ready')
  })
  it('keeps empty or unknown approved inventory unreviewed instead of inventing ready', async () => {
    for (const state of ['no_approved_accounts', 'sources_unavailable']) {
      const next = reviewedRecipeFixture(), source = next.management_review!.source_inventory!
      next.monitoring_recipe!.state = state
      delete next.monitoring_recipe!.demand
      next.monitoring_recipe!.distribution_review = { state: 'unknown', examined_accounts: 0, conflicts: [] }
      source.accounts = source.accounts.filter(a => a.in_product)
      if (state === 'no_approved_accounts') {
        source.accounts.forEach(a => { a.in_approved_sources = false })
        source.approved_accounts = 0; source.unbound_approved_accounts = 0
        next.monitoring_recipe!.accounts = 0
      } else {
        source.state = 'unavailable'; source.groups[0].state = 'inactive'
        source.accounts.forEach(a => { a.in_approved_sources = null })
        source.approved_accounts = null; source.unbound_approved_accounts = null
        next.management_review!.scope = 'current_bindings_and_saved_rule_targets'
        next.monitoring_recipe!.accounts = null
      }
      expect(validProcurementProductImpact(next, 2, 7)).toBe(true)
      next.monitoring_recipe!.distribution_review = { state: 'ready', examined_accounts: 0, conflicts: [] }
      expect(validProcurementProductImpact(next, 2, 7)).toBe(false)
    }
  })
  it('paginates many plan conflicts and resets the page on a new snapshot', async () => {
    const next = reviewedRecipeFixture(), source = next.management_review!.source_inventory!
    for (let id = 100; id < 121; id++) source.accounts.push({ account_id: id, name: 'Approved ' + id, platform: 'openai', status: 'active', schedulable: false, in_product: false, in_approved_sources: true })
    source.approved_accounts = 23; source.unbound_approved_accounts = 22
    const recipe = next.monitoring_recipe!
    recipe.accounts = 23; recipe.demand!.additional_plans = 23
    recipe.distribution_review = { state: 'conflict', examined_accounts: 23, conflicts: source.accounts.filter(a => a.account_id >= 100).map(a => ({ account_id: a.account_id, plan_id: a.account_id + 100, enabled: false })) }
    vi.mocked(listQualityPresets).mockResolvedValue([presetFixture()]); vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await selectRecipe(w); await previewRecipe(w)
    expect(w.findAll('[data-testid="recipe-distribution-conflict"]')).toHaveLength(20)
    const navigation = w.get('[data-testid="recipe-distribution"] nav')
    expect(navigation.text()).toContain('1 / 2')
    await navigation.findAll('button')[1].trigger('click')
    expect(w.findAll('[data-testid="recipe-distribution-conflict"]')).toHaveLength(1)
    expect(w.get('[data-testid="recipe-distribution-conflict"]').text()).toContain('Approved 120')
    await previewRecipe(w)
    expect(w.get('[data-testid="recipe-distribution"] nav').text()).toContain('1 / 2')
  })
  it('loads presets lazily, excludes action/state/BPS/disabled rules, and never writes or displays private questions', async () => {
    const valid = presetFixture(), action = structuredClone(valid), probe = structuredClone(valid), bps = structuredClone(valid)
    action.id = 8; action.pelican_config.quality!.action = 'disable_scheduling'
    probe.id = 9; probe.pelican_config.question_kind = 'state_probe'
    bps.id = 10; bps.pelican_config.test_channel = 'bps'
    vi.mocked(listQualityPresets).mockResolvedValue([valid, action, probe, bps, { ...valid, id: 11, enabled: false }])
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(recipeFixture())
    const w = view(); await choose(w)
    expect(listQualityPresets).not.toHaveBeenCalled()
    await selectRecipe(w)
    expect(w.findAll('#impact-preset option')).toHaveLength(2)
    await previewRecipe(w)
    expect(previewProcurementProductImpact).toHaveBeenLastCalledWith(2, expect.any(AbortSignal), 7)
    expect(w.get('[data-testid="recipe-current"]').text()).toBe('3000')
    expect(w.get('[data-testid="recipe-delta"]').text()).toBe('+384')
    expect(w.get('[data-testid="recipe-proposed"]').text()).toBe('3384')
    expect(w.get('[data-testid="recipe-conclusion"]').text()).toContain(p + 'recipe.states.partial')
    expect(w.text()).not.toContain('Private prompt')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
    expect(observationRecipePreset({ ...valid, pelican_config: { ...valid.pelican_config, question_kind: 'random_reasoning' } })).toBe(true)
  })
  it('invalidates in-flight and loaded results on recipe changes, and restores legacy requests on clearing', async () => {
    vi.mocked(listQualityPresets).mockResolvedValue([presetFixture()])
    const w = view(); await choose(w); await selectRecipe(w)
    let release!: (value: ProcurementProductImpact) => void
    vi.mocked(previewProcurementProductImpact).mockReturnValueOnce(new Promise(resolve => { release = resolve }))
    await w.get(recipeButton).trigger('click'); await w.get('#impact-preset option').setSelected()
    release(recipeFixture()); await flushPromises()
    expect(w.find('[data-testid="product-impact-result"]').exists()).toBe(false)
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(fixture())
    await preview(w)
    expect(previewProcurementProductImpact).toHaveBeenLastCalledWith(2, expect.any(AbortSignal))
  })
  it('retries preset and preview failures without losing selection or granting eligibility', async () => {
    vi.mocked(listQualityPresets).mockRejectedValueOnce(new Error('read failed')).mockResolvedValue([presetFixture()])
    const w = view(); await choose(w); await w.get('#impact-preset').trigger('focus'); await flushPromises()
    expect(w.text()).toContain(p + 'recipe.loadFailed')
    await w.get('#impact-preset').trigger('focus'); await flushPromises(); await w.get('#impact-preset').setValue('7')
    vi.mocked(previewProcurementProductImpact).mockRejectedValueOnce({ status: 503 }).mockResolvedValue(recipeFixture())
    await previewRecipe(w); expect(w.get('[data-testid="product-impact-error"]').text()).toContain(p + 'failed')
    expect((w.get('#impact-preset').element as HTMLSelectElement).value).toBe('7')
    await previewRecipe(w); expect(w.find('[data-testid="product-monitoring-recipe"]').exists()).toBe(true)
    vi.mocked(previewProcurementProductImpact).mockRejectedValue({ status: 400, reason: 'PROCUREMENT_MONITORING_RECIPE_INVALID' })
    await previewRecipe(w); expect(w.get('[data-testid="product-impact-error"]').text()).toContain(p + 'recipe.invalid')
  })
  it.each(['not_enforced', 'insufficient', 'lower_bound_fits'])('displays the %s capacity conclusion without a qualification badge', async state => {
    const next = recipeFixture(), c = next.monitoring_recipe!.demand!.coverage
    c.enforced = state !== 'not_enforced'; c.can_save = state !== 'insufficient'; c.blocking_reasons = state === 'insufficient' ? ['day_capacity'] : []
    c.unestimated_demand_sources = []
    vi.mocked(listQualityPresets).mockResolvedValue([presetFixture()]); vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await selectRecipe(w); await previewRecipe(w)
    expect(w.get('[data-testid="recipe-conclusion"]').text()).toContain(p + `recipe.states.${state}`)
  })
  it('rejects missing, future, mismatched or contradictory recipe results rather than falling back to saved-only counts', () => {
    expect(validProcurementProductImpact(recipeFixture(), 2, 7)).toBe(true)
    for (const mutate of [
      (v: ProcurementProductImpact) => { delete v.monitoring_recipe },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.version = 2 },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.preset_id = 8 },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.source_policy_revision++ },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.demand!.delta_minimum_requests_per_day = 0 },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.demand!.coverage.can_save = false },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.accounts = 0 }
    ]) { const next = recipeFixture(); mutate(next); expect(validProcurementProductImpact(next, 2, 7)).toBe(false) }
    expect(validProcurementProductImpact(recipeFixture(), 2)).toBe(false)
  })
  it.each([zh, en])('provides translated recipe inputs, unknown states and capacity boundaries', locale => {
    for (const key of ['label', 'none', 'title', 'help', 'loading', 'loadFailed', 'empty', 'configure', 'invalid', 'boundary', 'plans', 'current', 'delta', 'proposed', 'capacity', 'identity', 'window', 'unestimated']) expect(locale.productImpact.recipe[key as keyof typeof locale.productImpact.recipe]).toBeTypeOf('string')
    for (const value of Object.values(locale.productImpact.recipe.states)) expect(value).toBeTypeOf('string')
    for (const value of Object.values(locale.productImpact.recipe.distribution.states)) expect(value).toBeTypeOf('string')
    for (const key of ['title', 'conflict', 'enabled', 'paused', 'boundary', 'manage', 'pages'] as const) expect(locale.productImpact.recipe.distribution[key]).toBeTypeOf('string')
  })
})

const applicableRecipeFixture = (): ProcurementProductImpact => {
  const next = reviewedRecipeFixture()
  next.monitoring_recipe!.version = 3
  next.monitoring_recipe!.application_review = { observed_at: next.observed_at, expires_at: new Date(Date.parse(next.observed_at) + 120000).toISOString(), fingerprint: 'b'.repeat(64), can_confirm: true }
  return next
}
const applicationFixture = () => ({ version: 1, group_id: 2, preset_id: 7, plans: [{ account_id: 9, plan_id: 101 }, { account_id: 30, plan_id: 102 }] })
const savedRecipeFixture = (): ProcurementProductImpact => {
  const next = applicableRecipeFixture()
  next.monitoring_recipe!.application_review!.can_confirm = false
  next.monitoring_recipe!.distribution_review = { state: 'conflict', examined_accounts: 2, conflicts: applicationFixture().plans.map(row => ({ ...row, enabled: true })) }
  return next
}
async function applicationView() {
  vi.mocked(listQualityPresets).mockResolvedValue([presetFixture()])
  vi.mocked(previewProcurementProductImpact).mockResolvedValue(applicableRecipeFixture())
  const w = view(); await choose(w)
  await w.get('#impact-preset').trigger('focus'); await flushPromises(); await w.get('#impact-preset').setValue('7'); await previewRecipe(w)
  return w
}
async function confirmRecipe(w: ReturnType<typeof mount>) {
  await w.get('[data-testid="recipe-consent"]').setValue(true)
  await w.get('[data-testid="recipe-confirm"]').trigger('click'); await flushPromises()
}
describe('explicit first monitoring-plan distribution', () => {
  async function fixedModelPanel() {
    const w = await applicationView(), draft = scopedManagementPreviewFixture()
    draft.state = managementStateFixture(); draft.review.mode = 'manual'
    const row = draft.scope_reviews![0]!, at = draft.observed_at, until = draft.expires_at
    row.product_procurement!.source_approval!.local_group_id = 8
    vi.mocked(listProcurementSources).mockResolvedValue({ version: 1, total: 1, page: 1, page_size: 20, observed_at: at, local_group_id: 8, items: [{
      id: 7, revision: 1, site_id: 2, site_code: 'a', site_name: 'Site A', site_revision: 3, platform: 'openai',
      source_group_id: 3, source_group_enabled: true, source_group_revision: 2, external_group_id: '42', external_group_name: 'Group A',
      local_group_id: 8, local_group_name: 'Approved supply group', local_group_platform: 'openai', local_group_status: 'active', local_group_deleted: false,
      account_id: 9, account_name: 'Supplier 9', account_platform: 'openai', account_status: 'active', account_deleted: false, in_local_group: true,
      updated_at: at, enabled: true, conclusion: 'pending_verification', reasons: ['fixed_group_selection_unverified'],
      route_identity: 'current', source_identity: 'declared', fixed_group_selection: 'unverified', dispatchable: false,
      evidence: { version: 1, assessed_at: at,
        selection: { status: 'supplier_declared', source: 'new_api.management', group_id: '42', observed_at: at, expires_at: until },
        models: { status: 'declared', source: 'new_api.pricing', source_version: '1', observed_at: at, expires_at: until, entries: [
          { model: 'sol', protocol: 'responses_http', service_tier: 'unspecified', reasoning_effort: 'unspecified', context: 'all', group_rate_applies: false, conclusion: 'covered' }
        ] } }
    }] })
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue({ observed_at: at, result: row })
    vi.mocked(previewProcurementManagement).mockResolvedValueOnce(draft)
    await w.get('[data-testid="product-source-group-select"]').setValue('8'); await flushPromises()
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    await w.get('[data-testid="source-scope-preview"]').trigger('click'); await flushPromises()
    return w
  }
  it('drops another model’s preview on a same-product write, even if the outcome is unknown', async () => {
    const w = await fixedModelPanel(), model = w.getComponent(ProcurementSourceModelMonitoring)
    const consent = w.get<HTMLInputElement>('[data-testid="source-scope-consent"]')
    await consent.setValue(true)
    model.vm.$emit('scopeChanged', 3, 'saving'); await flushPromises()
    expect(consent.element.checked).toBe(true)
    model.vm.$emit('scopeChanged', 3, null); await flushPromises()
    model.vm.$emit('scopeChanged', 2, 'saving'); await flushPromises()
    expect(w.find('[data-testid="source-scope-consent"]').exists()).toBe(false)
    model.vm.$emit('scopeChanged', 2, null); await flushPromises()
    expect(w.find('[data-testid="source-scope-confirm"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-scope-preview"]').attributes('disabled')).toBeUndefined()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('ignores a sibling preview that arrives after a fixed-group save started', async () => {
    const w = await fixedModelPanel(), model = w.getComponent(ProcurementSourceModelMonitoring)
    let finish!: (value: ProcurementManagementPreview) => void
    vi.mocked(previewProcurementManagement).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await w.get('[data-testid="source-scope-preview"]').trigger('click'); await flushPromises()
    const signal = vi.mocked(previewProcurementManagement).mock.calls.at(-1)![2]!
    expect(signal.aborted).toBe(false)
    model.vm.$emit('scopeChanged', 2, 'saving'); await flushPromises()
    expect(signal.aborted).toBe(true)
    const draft = scopedManagementPreviewFixture()
    model.vm.$emit('scopeChanged', 2, draft.state); await flushPromises()
    draft.state = managementStateFixture(); draft.review.mode = 'manual'
    draft.scope_reviews![0]!.product_procurement!.source_approval!.local_group_id = 8
    finish(draft); await flushPromises()
    expect(w.find('[data-testid="source-scope-confirm"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-scope-preview"]').attributes('disabled')).toBeUndefined()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('keeps only one consent across the fixed model, member and paid plan controls', async () => {
    const w = await fixedModelPanel()
    const scope = w.get<HTMLInputElement>('[data-testid="source-scope-consent"]')
    const plans = w.get<HTMLInputElement>('[data-testid="recipe-consent"]')
    await plans.setValue(true); await scope.setValue(true)
    expect(w.get('[data-testid="source-scope-confirm"]').attributes('disabled')).toBeUndefined()
    expect(plans.element.checked).toBe(false)
    await plans.setValue(true)
    expect(scope.element.checked).toBe(false)
    await w.get('[data-testid="source-scope-confirm"]').trigger('click')
    await w.get('[data-testid="management-select-9"]').setValue(true)
    await w.get('[data-testid="management-preview"]').trigger('click'); await flushPromises()
    const member = w.get<HTMLInputElement>('[data-testid="management-consent"]')
    await scope.setValue(true); await member.setValue(true)
    expect(scope.element.checked).toBe(false)
    await scope.setValue(true); expect(member.element.checked).toBe(false)
    await scope.setValue(false); expect(member.element.checked).toBe(false)
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('retires the single-product preview while shared maintenance is changing, including an unknown result', async () => {
    vi.mocked(readProcurementSharedMonitoring).mockResolvedValue({ version: 1, revision: 1, observed_at: fixture().observed_at, products: [{ product_id: 2, preset_id: 7 }], plans: [] })
    let fail!: (e: unknown) => void
    vi.mocked(configureProcurementSharedMonitoringMaintenance).mockReturnValue(new Promise((_, reject) => { fail = reject }))
    const w = await applicationView(), shared = w.get<HTMLDetailsElement>('[data-testid="shared-monitoring"]')
    shared.element.open = true; await shared.trigger('toggle'); await flushPromises()
    await w.get('[data-testid="shared-maintenance-consent"]').setValue(true)
    await w.get('[data-testid="shared-maintenance-toggle"]').trigger('click'); await flushPromises()
    expect(configureProcurementSharedMonitoringMaintenance).toHaveBeenCalledTimes(1)
    expect(w.find('[data-testid="recipe-confirm"]').exists()).toBe(false)
    expect(w.get(recipeButton).attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="management-refresh"]').attributes('disabled')).toBeDefined()
    fail({ status: 503 }); await flushPromises()
    expect(w.get('[data-testid="shared-error"]').text()).toContain('saveUnknown')
    expect(w.find('[data-testid="recipe-confirm"]').exists()).toBe(false)
    await previewRecipe(w)
    expect(w.get<HTMLInputElement>('[data-testid="recipe-consent"]').element.checked).toBe(false)
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
  })
  it('separates shared maintenance from paid plans without leaking consent between panels', async () => {
    vi.mocked(readProcurementSharedMonitoring).mockResolvedValue({ version: 1, revision: 1, observed_at: fixture().observed_at, products: [{ product_id: 2, preset_id: 7 }], plans: [] })
    const w = await applicationView(), other = await applicationView()
    const shared = w.get<HTMLDetailsElement>('[data-testid="shared-monitoring"]')
    shared.element.open = true; await shared.trigger('toggle'); await flushPromises()
    const plans = w.get<HTMLInputElement>('[data-testid="recipe-consent"]')
    const independent = other.get<HTMLInputElement>('[data-testid="recipe-consent"]')
    const maintenance = w.get<HTMLInputElement>('[data-testid="shared-maintenance-consent"]')
    await plans.setValue(true); await independent.setValue(true); await maintenance.setValue(true)
    expect(plans.element.checked).toBe(false)
    expect(independent.element.checked).toBe(true)
    await plans.setValue(true); expect(maintenance.element.checked).toBe(false)
    shared.element.open = false; await shared.trigger('toggle')
    expect(plans.element.checked).toBe(true)
    shared.element.open = true; await shared.trigger('toggle'); await maintenance.setValue(true)
    w.getComponent(Select).vm.$emit('update:modelValue', 3); await flushPromises()
    expect(maintenance.element.checked).toBe(false)
    expect(independent.element.checked).toBe(true)
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
  })
  it.each(['source', 'member'])('withdraws consent for all paid plans when changing the %s selection', async change => {
    const w = await applicationView()
    const consent = w.get<HTMLInputElement>('[data-testid="recipe-consent"]')
    await consent.setValue(true)
    if (change === 'source') await w.get('[data-testid="product-source-group-select"]').setValue('8')
    else await w.get('[data-testid="management-select-9"]').setValue(true)
    expect(consent.element.checked).toBe(false)
    expect(w.get('[data-testid="recipe-confirm"]').attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="recipe-application"]').text()).toContain('"count":2')
    await w.get('[data-testid="recipe-confirm"]').trigger('click'); await flushPromises()
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('keeps only one consent active and retires the paid preview after an uncertain membership write', async () => {
    const w = await applicationView()
    await w.get('[data-testid="management-select-9"]').setValue(true)
    await w.get('[data-testid="management-preview"]').trigger('click'); await flushPromises()
    const member = w.get<HTMLInputElement>('[data-testid="management-consent"]')
    const plans = w.get<HTMLInputElement>('[data-testid="recipe-consent"]')
    await member.setValue(true); await plans.setValue(true)
    expect(member.element.checked).toBe(false)
    expect(w.get('[data-testid="management-confirm"]').attributes('disabled')).toBeDefined()
    await member.setValue(true)
    expect(plans.element.checked).toBe(false)
    vi.mocked(saveProcurementManagement).mockRejectedValue({ status: 503 })
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
    expect(plans.element.disabled).toBe(true)
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
  })
  it.each(['saved', 'unconfirmed'])('requires a new paid preview after a fixed-group write: %s', async outcome => {
    const w = await applicationView()
    await w.get('[data-testid="product-source-group-select"]').setValue('8'); await flushPromises()
    const inventory = w.getComponent(ProcurementSourceInventoryView)
    await w.get('[data-testid="recipe-consent"]').setValue(true)
    inventory.vm.$emit('scopeChanged', 2, 'saving'); await flushPromises()
    inventory.vm.$emit('scopeChanged', 2, outcome === 'saved' ? scopedManagementPreviewFixture().state : null); await flushPromises()
    expect(w.get<HTMLInputElement>('[data-testid="recipe-consent"]').element.checked).toBe(false)
    expect(w.get('[data-testid="recipe-application-state"]').text()).toContain('application.expired')
    await w.get('[data-testid="recipe-confirm"]').trigger('click'); await flushPromises()
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
    await previewRecipe(w)
    expect(w.get<HTMLInputElement>('[data-testid="recipe-consent"]').element.disabled).toBe(false)
    expect(w.get('[data-testid="recipe-confirm"]').attributes('disabled')).toBeDefined()
    vi.mocked(applyProcurementRecipe).mockResolvedValue(applicationFixture())
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(savedRecipeFixture())
    await confirmRecipe(w)
    expect(applyProcurementRecipe).toHaveBeenCalledTimes(1)
    expect(w.get('[data-testid="recipe-saved"]').text()).toContain('"count":2')
    expect(w.get('[data-testid="recipe-application-state"]').text()).toContain('application.blocked')
  })
  it('requires consent, writes only the reviewed preset and verifies every plan in an independent read', async () => {
    const w = await applicationView()
    expect(validProcurementProductImpact(applicableRecipeFixture(), 2, 7)).toBe(true)
    expect(w.get('[data-testid="recipe-confirm"]').attributes('disabled')).toBeDefined()
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
    vi.mocked(applyProcurementRecipe).mockResolvedValue(applicationFixture())
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(savedRecipeFixture())
    await confirmRecipe(w)
    const r = applicableRecipeFixture().monitoring_recipe!.application_review!
    expect(applyProcurementRecipe).toHaveBeenCalledTimes(1)
    expect(applyProcurementRecipe).toHaveBeenCalledWith(2, { version: 1, preset_id: 7, observed_at: r.observed_at, fingerprint: r.fingerprint }, expect.any(AbortSignal))
    expect(previewProcurementProductImpact).toHaveBeenCalledTimes(2)
    expect(w.get('[data-testid="recipe-saved"]').text()).toContain(p + 'recipe.application.saved')
    expect(w.get('[data-testid="recipe-saved"]').text()).toContain('"count":2')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
    expect(w.find('[data-testid="recipe-consent"]').exists()).toBe(false)
  })
  it.each(['legacy1', 'legacy2', 'inactive', 'conflict', 'not_enforced', 'insufficient', 'unknown'])('never offers first distribution for %s', async state => {
    const next = applicableRecipeFixture(), r = next.monitoring_recipe!
    if (state.startsWith('legacy')) { r.version = state === 'legacy1' ? 1 : 2; delete r.application_review; if (r.version === 1) delete r.distribution_review }
    else {
      r.application_review!.can_confirm = false
      if (state === 'inactive') next.group_status = 'inactive'
      if (state === 'conflict') r.distribution_review = { state: 'conflict', examined_accounts: 2, conflicts: [{ account_id: 9, plan_id: 18, enabled: false }] }
      if (state === 'not_enforced') r.demand!.coverage.enforced = false
      if (state === 'insufficient') { r.demand!.coverage.can_save = false; r.demand!.coverage.blocking_reasons = ['day_capacity'] }
      if (state === 'unknown') r.distribution_review = { state: 'unknown', examined_accounts: 0, conflicts: [] }
    }
    const w = await applicationView(); vi.mocked(previewProcurementProductImpact).mockResolvedValue(next); await previewRecipe(w)
    expect(w.find('[data-testid="recipe-consent"]').exists()).toBe(false)
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
  })
  it('expires conservatively from request start, clears consent and requires a fresh preview', async () => {
    vi.useFakeTimers()
    const w = await applicationView()
    await w.get('[data-testid="recipe-consent"]').setValue(true)
    await vi.advanceTimersByTimeAsync(121000)
    expect(w.get('[data-testid="recipe-confirm"]').attributes('disabled')).toBeDefined()
    expect(w.text()).toContain(p + 'recipe.application.expired')
    await w.get('[data-testid="recipe-confirm"]').trigger('click'); await flushPromises()
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
    await previewRecipe(w)
    expect(w.get<HTMLInputElement>('[data-testid="recipe-consent"]').element.checked).toBe(false)
    let finish!: (v: ProcurementProductImpact) => void
    vi.mocked(previewProcurementProductImpact).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await w.get(recipeButton).trigger('click'); await vi.advanceTimersByTimeAsync(121000)
    finish(applicableRecipeFixture()); await flushPromises()
    expect(w.get('[data-testid="recipe-confirm"]').attributes('disabled')).toBeDefined()
  })
  it.each([409, 403, 503])('clears the confirmation after HTTP %s and does not blindly replay', async status => {
    const w = await applicationView()
    vi.mocked(applyProcurementRecipe).mockRejectedValue({ status })
    await confirmRecipe(w)
    expect(w.get('[data-testid="recipe-error"]').text()).toContain(p + `recipe.application.${status === 409 ? 'conflict' : status === 403 ? 'forbidden' : 'failed'}`)
    expect(w.find('[data-testid="recipe-consent"]').exists()).toBe(false)
    expect((w.get('#impact-preset').element as HTMLSelectElement).value).toBe('7')
    expect(applyProcurementRecipe).toHaveBeenCalledTimes(1)
    await previewRecipe(w)
    expect(w.get<HTMLInputElement>('[data-testid="recipe-consent"]').element.checked).toBe(false)
  })
  it.each(['read_failure', 'missing_plan', 'paused_plan', 'different_plan', 'malformed_write'])('reports the saved result as unverified after %s', async fault => {
    const w = await applicationView()
    const saved = applicationFixture(), next = savedRecipeFixture()
    if (fault === 'read_failure') vi.mocked(previewProcurementProductImpact).mockRejectedValue({ status: 503 })
    else {
      if (fault === 'missing_plan') next.monitoring_recipe!.distribution_review!.conflicts.pop()
      if (fault === 'paused_plan') next.monitoring_recipe!.distribution_review!.conflicts[0].enabled = false
      if (fault === 'different_plan') next.monitoring_recipe!.distribution_review!.conflicts[0].plan_id = 999
      vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    }
    vi.mocked(applyProcurementRecipe).mockResolvedValue(fault === 'malformed_write' ? { ...saved, plans: [saved.plans[0], saved.plans[0]] } : saved)
    await confirmRecipe(w)
    expect(w.find('[data-testid="recipe-saved"]').exists()).toBe(false)
    expect(w.get('[data-testid="recipe-error"]').text()).toContain(p + 'recipe.application.savedReadFailed')
    expect(w.find('[data-testid="recipe-consent"]').exists()).toBe(false)
  })
  it('serializes write controls and ignores a late completion after the selected product changes', async () => {
    const w = await applicationView()
    let finish!: (v: ReturnType<typeof applicationFixture>) => void
    vi.mocked(applyProcurementRecipe).mockReturnValue(new Promise(resolve => { finish = resolve }))
    await confirmRecipe(w)
    expect(w.get('#impact-preset').attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="product-impact-preview"]').attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="management-refresh"]').attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="recipe-confirm"]').attributes('disabled')).toBeDefined()
    w.getComponent(Select).vm.$emit('update:modelValue', 3); await flushPromises()
    finish(applicationFixture()); await flushPromises()
    expect(w.find('[data-testid="recipe-saved"]').exists()).toBe(false)
    expect(w.find('[data-testid="product-impact-result"]').exists()).toBe(false)
    expect(previewProcurementProductImpact).toHaveBeenCalledTimes(1)
  })
  it('rejects corrupt, contradictory or future confirmation contracts rather than creating permissions', () => {
    for (const mutate of [
      (v: ProcurementProductImpact) => { delete v.monitoring_recipe!.application_review },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.version = 2 },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.version = 4 },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.application_review!.fingerprint = 'z'.repeat(64) },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.application_review!.expires_at = 'invalid' },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.application_review!.can_confirm = false },
      (v: ProcurementProductImpact) => { v.group_status = 'inactive' },
      (v: ProcurementProductImpact) => { v.monitoring_recipe!.application_review!.expires_at = v.monitoring_recipe!.application_review!.observed_at }
    ]) { const next = applicableRecipeFixture(); mutate(next); expect(validProcurementProductImpact(next, 2, 7)).toBe(false) }
  })
  it.each([zh, en])('provides consent, cost, conflict and uncertain-write explanations', locale => {
    for (const key of ['title', 'ready', 'blocked', 'legacy', 'consent', 'confirm', 'saving', 'expires', 'expired', 'saved', 'conflict', 'forbidden', 'failed', 'savedReadFailed', 'boundary', 'manage']) {
      expect((locale.productImpact.recipe.application as Record<string, unknown>)[key]).toBeTypeOf('string')
    }
  })
})

describe('explicit review authorization without automatic execution', () => {
  it.each([zh, en])('covers all review action and conclusion labels, including the manual button on mobile', locale => {
    for (const key of ['manual', 'ready', 'blocked', 'choose', 'loading', 'refresh', 'preview', 'consent', 'confirm', 'counts', 'saved', 'conflict', 'expired', 'forbidden', 'failed', 'savedReadFailed']) {
      expect((locale.productImpact.authorization as Record<string, unknown>)[key]).toBeTypeOf('string')
    }
  })

  it('keeps old products manual and requires explicit selection, preview and consent before writing', async () => {
    const w = view(); await selectedManagement(w)
    expect(readProcurementManagement).toHaveBeenCalledWith(2, expect.any(AbortSignal))
    expect(previewProcurementManagement).toHaveBeenCalledWith(2, [9], expect.any(AbortSignal))
    expect(w.get('[data-testid="management-preview-result"]').text()).toContain(p + 'authorization.ready')
    expect(w.get('[data-testid="management-confirm"]').attributes('disabled')).toBeDefined()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
    const state: ProcurementManagementState = { ...managementStateFixture(), revision: 1, mode: 'review', current_owned: 1, manual_memberships: 2 }
    vi.mocked(saveProcurementManagement).mockResolvedValue(state); vi.mocked(readProcurementManagement).mockResolvedValue(state)
    await w.get('[data-testid="management-consent"]').setValue(true)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledWith(2, { version: 1, mode: 'review', expected_revision: 0, account_ids: [9], observed_at: '2026-11-20T04:30:00Z', fingerprint: 'a'.repeat(64) }, expect.any(AbortSignal))
    expect(w.get('[data-testid="management-saved"]').text()).toContain(p + 'authorization.saved')
    expect(w.get('[data-testid="management-state"]').text()).toContain(p + 'authorization.modes.review')
    expect(w.get('[data-testid="management-authorization"]').text()).not.toContain(p + 'authorization.unchecked')
    expect(w.find('[data-testid="management-preview-result"]').exists()).toBe(false)
  })
  it('preserves selection on 409, clears consent and requires another preview', async () => {
    const w = view(); await selectedManagement(w)
    vi.mocked(saveProcurementManagement).mockRejectedValue({ status: 409 })
    await w.get('[data-testid="management-consent"]').setValue(true); await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-error"]').text()).toContain(p + 'authorization.conflict')
    expect(w.get<HTMLInputElement>('[data-testid="management-select-9"]').element.checked).toBe(true)
    expect(w.find('[data-testid="management-preview-result"]').exists()).toBe(false)
    await w.get('[data-testid="management-preview"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-confirm"]').attributes('disabled')).toBeDefined()
  })
  it.each(['result', 'error'])('replaces an in-flight pre-save impact read and ignores its late %s', async ending => {
    const w = view(); await selectedManagement(w)
    let resolveOld!: (value: ProcurementProductImpact) => void
    let rejectOld!: (error: unknown) => void
    let oldSignal: AbortSignal | undefined
    vi.mocked(previewProcurementProductImpact).mockImplementationOnce((_id, signal) => {
      oldSignal = signal
      return new Promise((resolve, reject) => { resolveOld = resolve; rejectOld = reject })
    })
    await w.get('form').trigger('submit'); await flushPromises()
    const saved: ProcurementManagementState = { ...managementStateFixture(), revision: 1, mode: 'review', current_owned: 1, manual_memberships: 2 }
    const next = fixture(); next.management_review = { ...managementPreviewFixture().review, mode: 'review' }
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    vi.mocked(saveProcurementManagement).mockResolvedValue(saved); vi.mocked(readProcurementManagement).mockResolvedValue(saved)
    await w.get('[data-testid="management-consent"]').setValue(true)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(oldSignal?.aborted).toBe(true)
    expect(previewProcurementProductImpact).toHaveBeenCalledTimes(3)
    expect(w.get('[data-testid="product-management-mode"]').text()).toContain(p + 'review.reviewMode')
    const stale = fixture(); stale.management_review = managementPreviewFixture().review
    if (ending === 'result') resolveOld(stale)
    else rejectOld({ status: 503 })
    await flushPromises()
    expect(w.get('[data-testid="product-management-mode"]').text()).toContain(p + 'review.reviewMode')
    expect(w.get('[data-testid="management-state"]').text()).toContain(p + 'authorization.modes.review')
    expect(w.find('[data-testid="product-impact-error"]').exists()).toBe(false)
  })
  it('invalidates the old impact when a successful write returns an unreadable body', async () => {
    const w = view(); await selectedManagement(w)
    vi.mocked(saveProcurementManagement).mockResolvedValue(undefined as never)
    await w.get('[data-testid="management-consent"]').setValue(true)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-error"]').text()).toContain(p + 'authorization.savedReadFailed')
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(false)
    expect(w.find('[data-testid="product-impact-result"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-state"]').exists()).toBe(false)
  })
  it('does not retain pre-save impact when the write succeeds but read-back fails', async () => {
    const w = view(); await selectedManagement(w)
    vi.mocked(saveProcurementManagement).mockResolvedValue({ ...managementStateFixture(), revision: 1, mode: 'review', current_owned: 1, manual_memberships: 2 })
    vi.mocked(readProcurementManagement).mockRejectedValue(new Error('read failed'))
    await w.get('[data-testid="management-consent"]').setValue(true)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-error"]').text()).toContain(p + 'authorization.savedReadFailed')
    expect(w.find('[data-testid="product-impact-result"]').exists()).toBe(false)
  })
  it('does not call a successful write activated when independent read-back fails', async () => {
    const w = view(); await selectedManagement(w)
    vi.mocked(saveProcurementManagement).mockResolvedValue({ ...managementStateFixture(), revision: 1, mode: 'review', current_owned: 1, manual_memberships: 2 })
    vi.mocked(readProcurementManagement).mockRejectedValue(new Error('read failed'))
    await w.get('[data-testid="management-consent"]').setValue(true); await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-error"]').text()).toContain(p + 'authorization.savedReadFailed')
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-state"]').exists()).toBe(false)
    vi.mocked(readProcurementManagement).mockResolvedValue({ ...managementStateFixture(), revision: 1, mode: 'review', current_owned: 1, manual_memberships: 2 })
    await w.get('[data-testid="management-refresh"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-state"]').text()).toContain(p + 'authorization.modes.review')
    expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
  })
  it.each(['retained', 'removed', 'forbidden'])('retires old consent and keeps only visible approved selections after refresh: %s', async outcome => {
    const w = view(); await selectedManagement(w)
    await w.get('[data-testid="management-consent"]').setValue(true)
    const impact = fixture(); impact.management_review = managementPreviewFixture().review
    const inventory = impact.management_review.source_inventory!
    if (outcome === 'removed') { inventory.accounts[0]!.in_approved_sources = false; inventory.approved_accounts-- }
    if (outcome === 'forbidden') vi.mocked(previewProcurementProductImpact).mockRejectedValueOnce({ status: 403 })
    else vi.mocked(previewProcurementProductImpact).mockResolvedValueOnce(impact)
    await preview(w)
    expect(w.find('[data-testid="management-preview-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-preview"]').attributes('disabled') === undefined).toBe(outcome === 'retained')
    if (outcome === 'retained') expect(w.get<HTMLInputElement>('[data-testid="management-select-9"]').element.checked).toBe(true)
    else expect(w.find('[data-testid="management-select-9"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('keeps the verified receipt when reloading the list removes a checkbox', async () => {
    const w = view(); await selectedManagement(w)
    const saved: ProcurementManagementState = { ...managementStateFixture(), revision: 1, mode: 'review', current_owned: 1, manual_memberships: 2 }
    vi.mocked(saveProcurementManagement).mockResolvedValue(saved); vi.mocked(readProcurementManagement).mockResolvedValue(saved)
    const impact = fixture(); impact.management_review = { ...managementPreviewFixture().review, mode: 'review' }
    const inventory = impact.management_review.source_inventory!
    inventory.accounts[0]!.in_approved_sources = false; inventory.approved_accounts--
    vi.mocked(previewProcurementProductImpact).mockResolvedValueOnce(impact)
    await w.get('[data-testid="management-consent"]').setValue(true)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-select-9"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(true)
    expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
  })
  it('charges preview latency against the consent window and rechecks it at the click, between clock ticks', async () => {
    vi.useFakeTimers()
    let reply!: (result: ProcurementManagementPreview) => void
    vi.mocked(previewProcurementManagement).mockImplementationOnce(() => new Promise(resolve => { reply = resolve }))
    const w = view(); await vi.advanceTimersByTimeAsync(150); await selectedManagement(w)
    await vi.advanceTimersByTimeAsync(119000); reply(managementPreviewFixture()); await flushPromises()
    const consent = w.get<HTMLInputElement>('[data-testid="management-consent"]')
    await consent.setValue(true)
    expect(consent.element.checked).toBe(true)
    await vi.advanceTimersByTimeAsync(1001)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
    expect(consent.element.checked).toBe(false)
    expect(w.text()).toContain(p + 'authorization.expired')
  })
  it('expires the confirmation locally without assuming the browser clock matches the server', async () => {
    vi.useFakeTimers(); const w = view(); await selectedManagement(w)
    await w.get('[data-testid="management-consent"]').setValue(true)
    expect(w.get('[data-testid="management-confirm"]').attributes('disabled')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(121000)
    expect(w.get('[data-testid="management-confirm"]').attributes('disabled')).toBeDefined()
    expect(w.text()).toContain(p + 'authorization.expired')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('returns to manual with revision CAS without clearing retained ownership', async () => {
    const active: ProcurementManagementState = { ...managementStateFixture(), revision: 4, mode: 'review', current_owned: 1, retained_owned: 1, manual_memberships: 1 }
    vi.mocked(readProcurementManagement).mockResolvedValue(active)
    const w = view(); await choose(w)
    const manual: ProcurementManagementState = { ...active, revision: 5, mode: 'manual', current_owned: 0, retained_owned: 2 }
    vi.mocked(saveProcurementManagement).mockResolvedValue(manual); vi.mocked(readProcurementManagement).mockResolvedValue(manual)
    await w.get('[data-testid="management-manual"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledWith(2, { version: 1, mode: 'manual', expected_revision: 4 }, expect.any(AbortSignal))
    expect(w.get('[data-testid="management-state"]').text()).toContain('"retained":2')
  })
  it.each(['unchanged', 'wrong-revision'])('does not report a return to manual when both replies are %s', async reason => {
    const active = scopedManagementPreviewFixture().state
    const wrong = reason === 'unchanged' ? active : { ...managementStateFixture(), revision: active.revision + 2 }
    vi.mocked(readProcurementManagement).mockResolvedValueOnce(active).mockResolvedValueOnce(wrong)
    vi.mocked(saveProcurementManagement).mockResolvedValue(wrong)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-manual"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-error"]').text()).toContain('authorization.conflict')
  })
  it.each([403, 503])('shows %s and recovers a state read without requesting a write', async status => {
    vi.mocked(readProcurementManagement).mockRejectedValue({ status })
    const w = view(); await choose(w)
    expect(w.get('[data-testid="management-error"]').text()).toContain(p + `authorization.${status === 403 ? 'forbidden' : 'failed'}`)
    vi.mocked(readProcurementManagement).mockResolvedValue(managementStateFixture())
    await w.get('[data-testid="management-refresh"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-error"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('blocks malformed, future and contradictory previews rather than displaying a green result', () => {
    expect(validProcurementManagementPreview(managementPreviewFixture(), 2, [9])).toBe(true)
    for (const mutate of [
      (p: ProcurementManagementPreview) => { p.version = 2 as never },
      (p: ProcurementManagementPreview) => { p.memberships[0]!.reasons = ['future'] },
      (p: ProcurementManagementPreview) => { p.memberships[0]!.claimable = false },
      (p: ProcurementManagementPreview) => { p.memberships[0]!.ownership = { version: 2, kind: 'procurement', revision: 1 } as never },
      (p: ProcurementManagementPreview) => { p.review.source_inventory!.accounts = null as never },
      (p: ProcurementManagementPreview) => { p.state.mode = 'automatic' as never },
      (p: ProcurementManagementPreview) => { p.expires_at = p.observed_at }
    ]) { const p = managementPreviewFixture(); mutate(p); expect(validProcurementManagementPreview(p, 2, [9])).toBe(false) }
  })
})

describe('administrator product price impact in the existing operations journey', () => {
  it('re-reads impact and restores account focus without replaying membership or plan writes', async () => {
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/admin/upstream-overview', component: ProcurementProductImpactView }] })
    await router.push({ path: '/admin/upstream-overview', state: { supplyPosition: { product: 2, account: 9, detail: 'price' } } })
    const w = mount(ProcurementProductImpactView, { attachTo: document.body, props: { initialProduct: product() as never }, global: { plugins: [router] } })
    wrappers.push(w); await flushPromises()
    expect(previewProcurementProductImpact).toHaveBeenCalledTimes(1)
    expect(w.get('#impact-price-9').attributes('href')).toBe('/admin/accounts?account_id=9&group_id=2')
    expect(document.activeElement?.id).toBe('impact-price-9')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
  })
  it('keeps non-quality writers unchecked on the previous management response', async () => {
    const next = fixture(); next.management_review = reviewFixture()
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.get('[data-testid="product-writer-review"]').text()).toContain(p + 'review.writers.legacy')
  })
  it('separates automatic membership conflicts, native controls, history and unknown settings with original configuration links', async () => {
    const next = fixture(), review = reviewFixture(); next.management_review = review; review.writer_review = writerFixture()
    expect(validProcurementProductImpact(next, 2)).toBe(true)
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    const section = w.get('[data-testid="product-writer-review"]')
    expect(section.get('[data-testid="product-writer-state"]').text()).toContain(p + 'review.writers.states.conflict')
    expect(section.text()).toContain('External saved owner')
    expect(section.text()).toContain(p + 'review.writers.reasons.native_history_not_exclusion')
    expect(section.text()).toContain(p + 'review.writers.reasons.paused_enrollment_can_resume')
    expect(section.findAll('[data-testid="product-writer-row"]')).toHaveLength(5)
    expect(section.findAll('a').map(a => a.attributes('href'))).toEqual(['/admin/accounts', '/admin/harvest-flow', '/admin/auto-config', '/admin/account-quality', '/admin/auto-config'])
    expect(section.findAll('button')).toHaveLength(0)
  })
  it.each(['unknown', 'protected', 'no_membership_conflict'])('shows %s without inferring automatic takeover', async state => {
    const next = fixture(), review = reviewFixture(), writers = writerFixture(); next.management_review = review; review.writer_review = writers
    Object.assign(writers, { membership_conflicts: 0, historical_only: 0, account_protections: state === 'protected' ? 1 : 0, unknown: state === 'unknown' ? 1 : 0,
      writers: state === 'unknown' ? writers.writers.slice(4) : state === 'protected' ? writers.writers.slice(3, 4) : [] })
    expect(validProcurementProductImpact(next, 2)).toBe(true)
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.get('[data-testid="product-writer-state"]').text()).toContain(p + `review.writers.states.${state}`)
  })
  it('does not call a partial writer read conflict-free', async () => {
    const next = fixture(), review = reviewFixture(); next.management_review = review
    review.writer_review = { ...writerFixture(), inventory_complete: false, writers: [], membership_conflicts: 0, account_protections: 0, historical_only: 0, unknown: 0 }
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.get('[data-testid="product-writer-state"]').text()).toContain(p + 'review.writers.states.unknown')
  })
  it.each(['version', 'scope', 'counts', 'duplicate', 'unknown-reason', 'global-kind', 'global-name', 'safe-unknown', 'bad-risk', 'historical-owner', 'disabled-write', 'zero-account', 'missing-reasons', 'inventory-count'])('rejects an inconsistent %s writer review', kind => {
    const next = fixture(), review = reviewFixture(), writers = writerFixture(); next.management_review = review; review.writer_review = writers
    if (kind === 'version') writers.version++
    if (kind === 'scope') writers.scope = 'all_accounts'
    if (kind === 'counts') writers.membership_conflicts++
    if (kind === 'duplicate') writers.writers.push(writers.writers[0]!)
    if (kind === 'unknown-reason') writers.writers[0]!.reasons = ['future']
    if (kind === 'global-kind') writers.writers[4]!.kind = 'excel_bps_403'
    if (kind === 'global-name') writers.writers[4]!.account_name = 'private configuration'
    if (kind === 'safe-unknown') writers.writers[4]!.risk = 'historical_only'
    if (kind === 'bad-risk') writers.writers[0]!.risk = 'qualified'
    if (kind === 'historical-owner') writers.writers[2]!.retained_ownership = true
    if (kind === 'disabled-write') writers.writers[0]!.enabled = false
    if (kind === 'zero-account') writers.writers[0]!.account_id = 0
    if (kind === 'missing-reasons') writers.writers[0]!.reasons = []
    if (kind === 'inventory-count') writers.accounts_examined = 2
    expect(validProcurementProductImpact(next, 2)).toBe(false)
  })
  it('paginates writers separately and clears stale pages on refresh', async () => {
    const next = fixture(), review = reviewFixture(), writers = writerFixture(); next.management_review = review; review.writer_review = writers
    Object.assign(writers, { accounts_examined: 21, membership_conflicts: 21, account_protections: 0, historical_only: 0, unknown: 0,
      writers: Array.from({ length: 21 }, (_, index) => ({ ...writers.writers[0]!, account_id: index + 100 })) })
    expect(validProcurementProductImpact(next, 2)).toBe(true)
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    const details = w.get('[data-testid="product-writer-details"]')
    expect(details.findAll('[data-testid="product-writer-row"]')).toHaveLength(20)
    await details.get('nav button:last-child').trigger('click')
    expect(details.findAll('[data-testid="product-writer-row"]')).toHaveLength(1)
    expect(w.findAll('[data-testid="product-management-rule"]')).toHaveLength(3)
    await preview(w)
    expect(w.findAll('[data-testid="product-writer-row"]')).toHaveLength(20)
  })
  it('shows approved, unbound and retained outside-source accounts without implying qualified supply', async () => {
    const next = fixture(), review = reviewFixture(); next.management_review = review
    review.source_inventory = inventoryFixture(); review.scope = 'current_bindings_and_approved_sources_and_saved_rule_targets'
    expect(validProcurementProductImpact(next, 2)).toBe(true)
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    const section = w.get('[data-testid="product-source-inventory"]')
    expect(section.text()).toContain('Approved supply group')
    expect(section.text()).toContain('Not yet in product')
    expect(section.text()).toContain(p + 'review.sources.unbound')
    expect(section.text()).toContain(p + 'review.sources.outside')
    expect(section.text()).toContain(p + 'review.sources.boundary')
    expect(section.findAll('[data-testid="product-source-account"]')).toHaveLength(4)
    expect(w.get('[data-testid="product-management-mode"]').text()).toContain(p + 'review.manual')
  })
  it.each(['original_pool', 'unavailable'])('keeps %s approval unknown, not zero or an unrestricted new pool', async state => {
    const next = fixture(), review = reviewFixture(); next.management_review = review
    const inventory = inventoryFixture(); review.source_inventory = inventory
    Object.assign(inventory, { state, approved_accounts: null, unbound_approved_accounts: null })
    inventory.accounts = inventory.accounts.filter(a => a.in_product).map(a => ({ ...a, in_approved_sources: null }))
    if (state === 'original_pool') inventory.groups = []
    expect(validProcurementProductImpact(next, 2)).toBe(true)
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.get('[data-testid="product-source-inventory"]').text()).toContain(p + 'review.sources.states.' + state)
    expect(w.find('[data-testid="product-source-counts"]').exists()).toBe(false)
    expect(w.find('[data-testid="product-source-group-select"]').exists()).toBe(false)
    expect(listProcurementSources).not.toHaveBeenCalled()
  })
  it('leaves source inventory unchecked on the previous management-review response', async () => {
    const next = fixture(); next.management_review = reviewFixture(); vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.get('[data-testid="product-source-inventory"]').text()).toContain(p + 'review.sources.legacy')
  })
  it.each(['version', 'state', 'counts', 'unbound-count', 'duplicate', 'unbound-unapproved', 'unknown-approved', 'group-state', 'scope', 'bound-count', 'missing-groups', 'zero-policy', 'group-empty', 'self-source'])('rejects the inconsistent %s source inventory', kind => {
    const next = fixture(), review = reviewFixture(); next.management_review = review
    const inventory = inventoryFixture(); review.source_inventory = inventory; review.scope = 'current_bindings_and_approved_sources_and_saved_rule_targets'
    if (kind === 'version') inventory.version++
    if (kind === 'state') inventory.state = 'qualified'
    if (kind === 'counts') inventory.approved_accounts!++
    if (kind === 'unbound-count') inventory.unbound_approved_accounts!++
    if (kind === 'duplicate') inventory.accounts[0]!.account_id = 14
    if (kind === 'unbound-unapproved') inventory.accounts[3]!.in_approved_sources = false
    if (kind === 'unknown-approved') inventory.accounts[0]!.in_approved_sources = null
    if (kind === 'group-state') inventory.groups[0]!.state = 'inactive'
    if (kind === 'scope') review.scope = 'current_bindings_and_saved_rule_targets'
    if (kind === 'bound-count') inventory.accounts[2]!.in_product = false
    if (kind === 'missing-groups') delete (inventory as Partial<ProcurementSourceInventory>).groups
    if (kind === 'zero-policy') inventory.policy_revision = 0
    if (kind === 'group-empty') inventory.groups = []
    if (kind === 'self-source') inventory.groups[0]!.id = 2
    expect(validProcurementProductImpact(next, 2)).toBe(false)
  })
  it('paginates the source union independently and clears its page on refresh', async () => {
    const next = fixture(), review = reviewFixture(), inventory = inventoryFixture(); next.management_review = review; review.source_inventory = inventory
    review.scope = 'current_bindings_and_approved_sources_and_saved_rule_targets'
    inventory.accounts = Array.from({ length: 21 }, (_, index) => ({ ...inventory.accounts[0]!, account_id: index + 100, in_product: index < 3, in_approved_sources: true }))
    inventory.approved_accounts = 21; inventory.unbound_approved_accounts = 18
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    const details = w.get('[data-testid="product-source-details"]')
    expect(details.findAll('[data-testid="product-source-account"]')).toHaveLength(20)
    await details.get('nav button:last-child').trigger('click')
    expect(details.findAll('[data-testid="product-source-account"]')).toHaveLength(1)
    expect(w.findAll('[data-testid="product-management-rule"]')).toHaveLength(3)
    await preview(w)
    expect(w.findAll('[data-testid="product-source-account"]')).toHaveLength(20)
  })
  it('keeps management readiness unknown on a price-only server', async () => {
    const w = view(); await choose(w); await preview(w)
    expect(w.get('[data-testid="product-management-review"]').text()).toContain(p + 'review.legacy')
  })
  it('separates paused ownership, current protections and judging dependencies without a takeover action', async () => {
    const next = fixture(); next.management_review = reviewFixture()
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    const review = w.get('[data-testid="product-management-review"]')
    expect(review.text()).toContain(p + 'review.manual')
    expect(review.text()).toContain('Former supplier')
    expect(review.text()).toContain(p + 'review.paused')
    expect(review.text()).toContain(p + 'review.retained')
    expect(review.text()).toContain(p + 'review.risks.account_protection')
    expect(review.text()).toContain(p + 'review.judge')
    expect(w.get('[data-testid="product-management-quality-link"]').attributes('href')).toBe('/admin/account-quality')
    expect(w.get('[data-testid="product-management-budget-link"]').attributes('href')).toBe('/admin/settings?tab=gateway#settings-section-upstream-billing-probe')
    expect(review.findAll('button')).toHaveLength(0)
  })
  it.each(['not_enforced', 'insufficient', 'partial', 'known_lower_bound_fits'])('shows the %s shared budget independently of prices', async state => {
    const next = fixture(), review = reviewFixture(); next.management_review = review
    Object.assign(review.budget, { state, enforced: state !== 'not_enforced', unestimated_sources: state === 'partial' ? 4 : 0,
      reasons: state === 'insufficient' ? ['day_capacity'] : [] })
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    expect(validProcurementProductImpact(next, 2)).toBe(true)
    const w = view(); await choose(w); await preview(w)
    expect(w.get('[data-testid="product-management-budget-state"]').text()).toContain(p + `review.budgetStates.${state}`)
    expect(w.get('[data-testid="product-impact-conclusion"]').text()).toContain(p + 'allRejected')
  })
  it('keeps empty inventory and a truncated read distinct from no conflicts', async () => {
    const next = fixture(), review = reviewFixture(); next.management_review = review
    Object.assign(review, { rules_examined: 0, conflicting_rules: 0, protection_rules: 0, unknown_rules: 0, judge_dependency_rules: 0, rules: [], inventory_complete: false })
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.get('[data-testid="product-management-empty"]').text()).toContain(p + 'review.empty')
    expect(w.get('[data-testid="product-management-incomplete"]').text()).toContain(p + 'review.incomplete')
  })
  it.each(['version', 'mode', 'scope', 'counts', 'duplicate', 'action', 'paused-writer', 'missing-owner', 'unknown-risk', 'budget-state', 'missing-budget', 'invalid-window', 'unestimated-pass', 'unknown-pass'])('rejects a contradictory %s management contract', async kind => {
    const next = fixture(), review = reviewFixture(); next.management_review = review
    if (kind === 'version') review.version++
    if (kind === 'mode') review.mode = 'automatic'
    if (kind === 'scope') review.scope = 'all_approved_suppliers'
    if (kind === 'counts') review.conflicting_rules++
    if (kind === 'duplicate') review.rules[1]!.plan_id = 12
    if (kind === 'action') review.rules[0]!.action = 'future-action'
    if (kind === 'paused-writer') review.rules[0]!.writes_product = true
    if (kind === 'missing-owner') review.rules[0]!.retained_ownership = false
    if (kind === 'unknown-risk') review.rules[0]!.risk = 'qualified'
    if (kind === 'budget-state') review.budget.state = 'ready'
    if (kind === 'missing-budget') delete (review as Partial<ProcurementManagementReview>).budget
    if (kind === 'invalid-window') review.budget.window_end = review.budget.window_start
    if (kind === 'unestimated-pass') review.budget.state = 'known_lower_bound_fits'
    if (kind === 'unknown-pass') Object.assign(review.rules[0]!, { risk: 'unknown', action: 'observe_only' })
    expect(validProcurementProductImpact(next, 2)).toBe(false)
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.find('[data-testid="product-management-review"]').exists()).toBe(false)
    expect(w.get('[data-testid="product-impact-error"]').text()).toContain(p + 'failed')
  })
  it('paginates rule details independently and resets the page after refresh', async () => {
    const next = fixture(), review = reviewFixture(); next.management_review = review
    review.rules = Array.from({ length: 21 }, (_, index) => ({ ...review.rules[0]!, plan_id: index + 1 }))
    Object.assign(review, { rules_examined: 21, conflicting_rules: 21, protection_rules: 0, judge_dependency_rules: 0 })
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    const details = w.get('[data-testid="product-management-rules"]')
    expect(details.findAll('[data-testid="product-management-rule"]')).toHaveLength(20)
    await details.get('nav button:last-child').trigger('click')
    expect(details.findAll('[data-testid="product-management-rule"]')).toHaveLength(1)
    await preview(w)
    expect(w.findAll('[data-testid="product-management-rule"]')).toHaveLength(20)
  })
  it('uses product names, checks read-only activation and separates U from C and D', async () => {
    const w = view()
    expect(listGroups).not.toHaveBeenCalled()
    expect(previewProcurementProductImpact).not.toHaveBeenCalled()
    await choose(w)
    expect(listGroups).toHaveBeenCalledWith(1, 100, { search: '', sort_by: 'name', sort_order: 'asc' }, { signal: expect.any(AbortSignal) })
    expect(w.getComponent(Select).props('options')).toEqual([{ value: 2, label: 'Sales 2 · openai #2' }])
    await preview(w)
    expect(previewProcurementProductImpact).toHaveBeenCalledWith(2, expect.any(AbortSignal))
    expect(w.get('[data-testid="product-impact-gate"]').text()).toContain(p + 'gateOff')
    expect(w.get('[data-testid="product-impact-conclusion"]').text()).toContain(p + 'allRejected')
    expect(w.findAll('[data-testid="product-impact-u"]').map(row => row.text())).toEqual(['1', '1'])
    expect(w.findAll('[data-testid="product-impact-c"]').map(row => row.text())).toEqual(['0.1', '0.1'])
    expect(w.text()).toContain(p + 'saleD')
    expect(w.text()).toContain(p + 'minimumD')
    expect(w.get('[data-testid="product-impact-boundary"]').text()).toContain(p + 'boundary')
  })
  it('keeps explicit zero distinct from missing U and flags lowest-user-price exclusion', async () => {
    const next = fixture(), first = next.report.verdicts[0]!, second = next.report.verdicts[1]!
    Object.assign(first, { effective_upstream_rate: 0, estimated_cost_rate: 0, class: 'admitted', rejected_under_min_d: true })
    delete second.effective_upstream_rate; second.class = 'rejected_upstream_rate_unavailable'
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.findAll('[data-testid="product-impact-u"]').map(row => row.text())).toEqual(['0', 'upstreamOps.unknown'])
    expect(w.get('[data-testid="product-impact-conclusion"]').text()).toContain(p + 'priceRemaining')
    expect(w.text()).toContain(p + 'overrideEmpty')
  })
  it.each(['empty', 'inactive', 'unsupported'])('explains the %s product without claiming live supply', async state => {
    const next = fixture()
    if (state === 'empty') { next.bound_accounts = 0; next.considered_accounts = 0; next.report.verdicts = [] }
    if (state === 'inactive') next.group_status = 'inactive'
    if (state === 'unsupported') Object.assign(next.report, { platform: 'composite', effective_gate: false, assumed_enabled: false })
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.text()).toContain(p + state)
    if (state === 'unsupported') expect(w.find('[data-testid="product-impact-conclusion"]').exists()).toBe(false)
  })
  it.each([403, 404, 503, 400])('retains selection after HTTP %s and recovers on retry', async status => {
    vi.mocked(previewProcurementProductImpact).mockRejectedValueOnce({ status, reason: status === 400 ? 'PROCUREMENT_PRODUCT_IMPACT_TOO_LARGE' : undefined })
    const w = view(); await choose(w); await preview(w)
    expect(w.find('[data-testid="product-impact-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="product-impact-error"]').text()).toContain(p + ({ 403: 'forbidden', 404: 'notFound', 503: 'failed', 400: 'tooLarge' }[status]))
    expect(w.getComponent(Select).props('modelValue')).toBe(2)
    await preview(w)
    expect(w.find('[data-testid="product-impact-result"]').exists()).toBe(true)
  })
  it('retains selected names and newer search results when an older request finishes late', async () => {
    const w = view(); await choose(w)
    let resolveOld!: (value: unknown) => void
    vi.mocked(listGroups).mockImplementationOnce(() => new Promise(resolve => { resolveOld = resolve as never }))
    w.getComponent(Select).vm.$emit('search', 'old'); await flushPromises()
    vi.mocked(listGroups).mockResolvedValueOnce({ items: [product(3)], total: 120 } as never)
    w.getComponent(Select).vm.$emit('search', 'new'); await flushPromises()
    resolveOld({ items: [product(99)], total: 1 }); await flushPromises()
    expect(w.getComponent(Select).props('options')).toEqual([
      { value: 2, label: 'Sales 2 · openai #2' }, { value: 3, label: 'Sales 3 · openai #3' }
    ])
    expect(w.text()).toContain(p + 'searchMore')
  })
  it('clears a prior result on product change and ignores the old in-flight preview', async () => {
    let resolve!: (value: ProcurementProductImpact) => void
    vi.mocked(previewProcurementProductImpact).mockImplementationOnce(() => new Promise(done => { resolve = done }))
    const w = view(); await choose(w); await w.get('form').trigger('submit')
    expect(w.get('[data-testid="product-impact-preview"]').attributes('disabled')).toBeDefined()
    w.getComponent(Select).vm.$emit('update:modelValue', 3); await flushPromises()
    resolve(fixture()); await flushPromises()
    expect(w.find('[data-testid="product-impact-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="product-impact-preview"]').attributes('disabled')).toBeUndefined()
  })
  it('explains empty/failed product lists and retries without paid probing', async () => {
    vi.mocked(listGroups).mockRejectedValueOnce(new Error('fixture'))
    const w = view(); await choose(w)
    expect(w.text()).toContain(p + 'productsFailed')
    vi.mocked(listGroups).mockResolvedValueOnce({ items: [], total: 0 } as never)
    w.getComponent(Select).vm.$emit('search', 'none'); await flushPromises()
    expect(w.text()).toContain(p + 'noProducts')
    expect(previewProcurementProductImpact).not.toHaveBeenCalled()
  })
  it.each(['version', 'group', 'counts', 'nan', 'unknown-class', 'missing-u', 'missing-c', 'gate', 'string-flag', 'duplicate', 'scope'])('rejects an inconsistent %s response instead of rendering a pass', async kind => {
    const next = fixture()
    if (kind === 'version') next.version++
    if (kind === 'group') next.report.group_id++
    if (kind === 'counts') next.considered_accounts++
    if (kind === 'nan') next.report.default_d = NaN
    if (kind === 'unknown-class') next.report.verdicts[0]!.class = 'future-pass'
    if (kind === 'missing-u') { next.report.verdicts[0]!.class = 'admitted'; delete next.report.verdicts[0]!.effective_upstream_rate }
    if (kind === 'missing-c') delete (next.report.verdicts[0]! as Partial<typeof next.report.verdicts[0]>).estimated_cost_rate
    if (kind === 'gate') next.report.assumed_enabled = false
    if (kind === 'string-flag') Object.assign(next.report, { assumed_enabled: 'true' })
    if (kind === 'duplicate') next.report.verdicts[1]!.account_id = 9
    if (kind === 'scope') next.report.model_counts_scope = 'full_qualification'
    expect(validProcurementProductImpact(next, 2)).toBe(false)
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.find('[data-testid="product-impact-result"]').exists()).toBe(false)
    expect(w.get('[data-testid="product-impact-error"]').text()).toContain(p + 'failed')
  })
  it('paginates all returned accounts without changing global totals', async () => {
    const next = fixture(); next.bound_accounts = 21; next.considered_accounts = 21
    next.report.verdicts = Array.from({ length: 21 }, (_, index) => ({ ...next.report.verdicts[0]!, account_id: index + 1 }))
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(next)
    const w = view(); await choose(w); await preview(w)
    expect(w.findAll('[data-testid="product-impact-account"]')).toHaveLength(20)
    await w.get('nav button:last-child').trigger('click')
    expect(w.findAll('[data-testid="product-impact-account"]')).toHaveLength(1)
    expect(w.get('[data-testid="product-impact-conclusion"]').text()).toContain('"total":21')
  })
  it('has equivalent Chinese/English product terminology without conflating cost and admission', () => {
    expect(Object.keys(zh.productImpact).sort()).toEqual(Object.keys(en.productImpact).sort())
    expect(zh.productImpact.boundary).toContain('C 不会替代 U')
    expect(en.productImpact.boundary).toContain('C never replaces U')
    expect(Object.keys(zh.productImpact.classes).sort()).toEqual(Object.keys(en.productImpact.classes).sort())
  })
})

describe('persisted source scope review compatibility', () => {
  it.each(['valid', 'missing-gate', 'foreign-account', 'contradiction'])('validates the saved cache requirement in %s scope review', mode => {
    const value = scopedManagementPreviewFixture(), row = value.scope_reviews![0]!, product = row.product_procurement!, gates = product.evaluated_gates!
    product.cache = { version: 1, state: 'pass', reason: 'cache_passed', requirement: { mode: 'current_probe', min_token_hit_rate: 0.8, min_warm_rounds: 2 }, evidence: { version: 1, account_id: row.account_id, scope: { ...row.scope }, state: 'current', reason: 'observation_current', source: 'synthetic_upstream_reported_usage', evaluated_at: value.observed_at, valid_until: value.expires_at, plan_id: 5, result_id: 51, warm_rounds: 2, token_hit_rate: 0.8, request_hit_rate: 1 } }
    gates.version = 10; gates.passed_gates++; gates.required_gates++
    gates.gates!.push({ key: 'cache', state: 'pass', reason: 'cache_passed', valid_until: value.expires_at })
    if (mode === 'missing-gate') gates.gates!.pop()
    if (mode === 'foreign-account') product.cache.evidence!.account_id++
    if (mode === 'contradiction') product.cache.evidence!.token_hit_rate = 0.1
    expect(validProcurementManagementPreview(value, 2, [9])).toBe(mode === 'valid')
  })

  it('validates v2 saved state and its current gate preview without granting qualification', () => {
    const preview = scopedManagementPreviewFixture()
    expect(validProcurementManagementState(preview.state, 2)).toBe(true)
    expect(validProcurementManagementPreview(preview, 2, [9])).toBe(true)
    expect(preview.scope_reviews![0]!.qualification).toBe('not_evaluated')
  })
  it.each(['state-version', 'missing-scopes', 'missing-reviews', 'foreign-account', 'foreign-source', 'duplicate-scope', 'missing-gate', 'forged-green', 'future-assessment', 'extended-expiry', 'wrong-model', 'unknown-capability'])('rejects %s rather than downgrading to unscoped confirmation', kind => {
    const value = scopedManagementPreviewFixture()
    if (kind === 'state-version') value.state.version = 1
    if (kind === 'missing-scopes') delete value.scopes
    if (kind === 'missing-reviews') delete value.scope_reviews
    if (kind === 'foreign-account') value.scopes![0]!.request.account_id = 88
    if (kind === 'foreign-source') value.scope_reviews![0]!.source_observation = { ...value.scope_reviews![0]!.source_observation!, id: 99 }
    if (kind === 'duplicate-scope') value.scopes!.push(value.scopes![0]!)
    if (kind === 'missing-gate') value.scope_reviews![0]!.product_procurement!.evaluated_gates!.gates!.pop()
    if (kind === 'forged-green') value.scope_reviews![0]!.product_procurement!.candidate!.source_state = 'fail'
    if (kind === 'future-assessment') value.scope_reviews![0]!.product_procurement!.evaluated_gates!.evaluated_at = '2099-01-01T00:00:00Z'
    if (kind === 'extended-expiry') value.expires_at = '2026-11-20T04:32:00Z'
    if (kind === 'wrong-model') value.scopes![0]!.request.scope.model = 'other'
    if (kind === 'unknown-capability') value.scopes![0]!.request.scope.capability = 'image'
    expect(validProcurementManagementPreview(value, 2, [9])).toBe(false)
  })
  // Two fixed groups at one site share a local group, never a platform account.
  function withSibling() {
    const draft = scopedManagementPreviewFixture()
    const sibling = structuredClone(draft.scopes![0]!), row = structuredClone(draft.scope_reviews![0]!)
    sibling.request.account_id = row.account_id = 14
    sibling.source_mapping.id = row.source_observation!.id = 11
    row.product_procurement!.source_observation!.id = row.product_procurement!.source_approval!.mapping_id = 11
    draft.scopes!.push(sibling); draft.scope_reviews!.push(row)
    const inventory = draft.review.source_inventory!
    inventory.groups[0]!.id = 4
    const account = inventory.accounts.find(a => a.account_id === 14)!
    account.in_approved_sources = true; inventory.approved_accounts = 3
    draft.memberships.push({ account_id: 14, account_name: account.name, ownership: { version: 1, kind: 'procurement', revision: 1 }, claimable: true, reasons: [], protections: [] })
    draft.state.scopes = [sibling]
    return draft
  }
  async function previewFixedGroup(state: ProcurementManagementState, draft: ProcurementManagementPreview) {
    const current = scopedManagementPreviewFixture()
    vi.mocked(readProcurementSourceMonitoring).mockResolvedValue({ observed_at: current.observed_at, result: current.scope_reviews![0]! })
    vi.mocked(readProcurementManagement).mockResolvedValue(state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const item = { id: 7, account_id: 9, revision: 1, source_group_revision: 2, site_revision: 3, local_group_id: 4, platform: 'openai', external_group_name: 'Group A' } as ProcurementSourceMapping
    const w = mount(ProcurementSourceModelMonitoring, { props: { product: product(), item,
      entry: { model: 'sol', protocol: 'responses_http', service_tier: 'unspecified', reasoning_effort: 'unspecified', context: 'all', group_rate_applies: false, conclusion: 'covered' } } })
    wrappers.push(w)
    await w.get('[data-testid="source-monitoring-read"]').trigger('click'); await flushPromises()
    await w.get('[data-testid="source-scope-preview"]').trigger('click'); await flushPromises()
    return w
  }
  it('selects only one fixed group even when another approved account is in the same local group', async () => {
    const draft = withSibling()
    draft.state = managementStateFixture(); draft.review.mode = 'manual'
    draft.scopes!.pop(); draft.scope_reviews!.pop(); draft.memberships.pop()
    const w = await previewFixedGroup(draft.state, draft)
    expect(previewProcurementManagement).toHaveBeenCalledWith(2, [9], expect.any(AbortSignal), draft.scopes)
    expect(w.get('[data-testid="source-scope-consent"]').attributes('disabled')).toBeUndefined()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('stops before preview if the same account already has another fixed group, and recovers after a fresh read', async () => {
    const draft = scopedManagementPreviewFixture(), stale = structuredClone(draft.state)
    stale.scopes![0]!.source_mapping.id = 11
    const w = await previewFixedGroup(stale, draft)
    expect(previewProcurementManagement).not.toHaveBeenCalled()
    expect(w.get('[role="alert"]').text()).toContain('scopeSourceChanged')
    expect(w.find('[data-testid="source-scope-confirm"]').exists()).toBe(false)
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    await w.get('[data-testid="source-scope-preview"]').trigger('click'); await flushPromises()
    expect(w.find('[role="alert"]').exists()).toBe(false)
    expect(w.get('[data-testid="source-scope-consent"]').attributes('disabled')).toBeUndefined()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('preserves the already saved sibling and accepts server ordering only after matching both groups', async () => {
    const draft = withSibling()
    const w = await previewFixedGroup(draft.state, draft)
    expect(previewProcurementManagement).toHaveBeenCalledWith(2, [9, 14], expect.any(AbortSignal), [...draft.scopes!].reverse())
    expect(w.get('[data-testid="source-scope-authorization"]').text()).toContain('Group A')
    const saved = { ...draft.state, revision: 2, current_owned: 2, scopes: [...draft.scopes!].reverse() }
    vi.mocked(saveProcurementManagement).mockResolvedValue({ ...saved, scopes: draft.scopes })
    vi.mocked(readProcurementManagement).mockResolvedValue(saved)
    await w.get('[data-testid="source-scope-consent"]').setValue(true)
    await w.get('[data-testid="source-scope-confirm"]').trigger('click'); await flushPromises()
    expect(w.emitted('scopeChanged')).toEqual([[2, 'saving'], [2, saved]])
    expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
    expect(saveProcurementManagement).toHaveBeenCalledWith(2, expect.objectContaining({ version: 2, mode: 'review', account_ids: [9, 14], scopes: draft.scopes }), expect.any(AbortSignal))
  })
  it.each(['swapped', 'expanded', 'omitted', 'stream', 'site_revision', 'revision', 'group_revision', 'concurrent'])('rejects a self-consistent but different fixed-group preview: %s', async change => {
    const draft = scopedManagementPreviewFixture()
    draft.state = structuredClone(draft.state)
    const selection = draft.scopes![0]!, row = draft.scope_reviews![0]!
    if (change === 'swapped') {
      selection.source_mapping.id = row.source_observation!.id = 11
      row.product_procurement!.source_observation!.id = row.product_procurement!.source_approval!.mapping_id = 11
    }
    if (change === 'expanded' || change === 'omitted') {
      const second = structuredClone(selection), other = structuredClone(row)
      second.request.scope.stream = other.scope.stream = false
      if (change === 'omitted') draft.state.scopes!.push(second)
      else { draft.scopes!.push(second); draft.scope_reviews!.push(other) }
    }
    const state = structuredClone(draft.state)
    if (change === 'stream') selection.request.scope.stream = row.scope.stream = false
    if (change === 'site_revision' || change === 'revision' || change === 'group_revision') {
      selection.source_mapping[change]++
      row.source_observation![change] = row.product_procurement!.source_observation![change] = selection.source_mapping[change]
    }
    if (change === 'concurrent') draft.state.revision++
    expect(validProcurementManagementPreview(draft, 2, [9])).toBe(true)
    const w = await previewFixedGroup(state, draft)
    expect(w.find('[data-testid="source-scope-confirm"]').exists()).toBe(false)
    expect(w.get('[role="alert"]').text()).toContain('scopeFailed')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('rechecks the local scope deadline on confirmation even without a timer tick', async () => {
    vi.useFakeTimers()
    const draft = scopedManagementPreviewFixture()
    const w = await previewFixedGroup(draft.state, draft)
    await w.get('[data-testid="source-scope-consent"]').setValue(true)
    const afterExpiry = vi.spyOn(performance, 'now').mockReturnValue(performance.now() + 30001)
    try { await w.get('[data-testid="source-scope-confirm"]').trigger('click'); await flushPromises() }
    finally { afterExpiry.mockRestore() }
    expect(saveProcurementManagement).not.toHaveBeenCalled()
    expect(w.emitted('scopeChanged')).toBeUndefined()
  })
  it('keeps manual recovery available but never confirms two fixed groups for the same account', async () => {
    const draft = withSibling()
    draft.scopes![1]!.request.account_id = draft.scope_reviews![1]!.account_id = 9
    draft.memberships.pop(); draft.state.scopes = draft.scopes
    expect(validProcurementManagementState(draft.state, 2)).toBe(true)
    expect(validProcurementManagementPreview(draft, 2, [9])).toBe(false)
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await selectedManagement(w)
    expect(w.find('[data-testid="management-confirm"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-manual"]').exists()).toBe(true)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('shows how many saved items will leave review before the user confirms a subset', async () => {
    const draft = withSibling()
    draft.state.scopes = [...draft.scopes!]; draft.state.current_owned = 2
    draft.scopes!.pop(); draft.scope_reviews!.pop(); draft.memberships.pop()
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await selectedManagement(w)
    expect(w.get('[data-testid="management-scope-reduction"]').text()).toContain('scopeReduction {"kept":1,"removed":1}')
    expect(w.get('[data-testid="management-confirm"]').attributes('disabled')).toBeDefined()
    await w.get('[data-testid="management-select-9"]').setValue(false)
    expect(w.find('[data-testid="management-scope-reduction"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('rejects an unselected request for an inherited account even if the extra request passes all checks', async () => {
    const draft = scopedManagementPreviewFixture()
    draft.state = structuredClone(draft.state)
    const other = structuredClone(draft.scopes![0]!), row = structuredClone(draft.scope_reviews![0]!)
    other.request.scope.stream = row.scope.stream = false
    draft.scopes!.push(other); draft.scope_reviews!.push(row)
    expect(validProcurementManagementPreview(draft, 2, [9])).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await selectedManagement(w)
    expect(w.find('[data-testid="management-confirm"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it.each(['wrong-source', 'wrong-revision'])('matches the independent read to consent, not just a matching pair of %s responses', async change => {
    const draft = scopedManagementPreviewFixture()
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await selectedManagement(w)
    const saved = structuredClone(draft.state); saved.revision = change === 'wrong-revision' ? 3 : 2
    if (change === 'wrong-source') saved.scopes![0]!.source_mapping.id = 11
    vi.mocked(saveProcurementManagement).mockResolvedValue(saved); vi.mocked(readProcurementManagement).mockResolvedValue(saved)
    await w.get('[data-testid="management-consent"]').setValue(true)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-error"]').text()).toContain('authorization.conflict')
  })
  it('round-trips inherited scopes and verifies the independent read-back', async () => {
    const draft = scopedManagementPreviewFixture()
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await selectedManagement(w)
    expect(w.get('[data-testid="management-scope-state"]').text()).toContain(p + 'authorization.scopeStates.saved')
    const saved = { ...draft.state, revision: 2 }
    vi.mocked(saveProcurementManagement).mockResolvedValue(saved)
    vi.mocked(readProcurementManagement).mockResolvedValue(saved)
    await w.get('[data-testid="management-consent"]').setValue(true)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledWith(2, { version: 2, mode: 'review', expected_revision: 1, account_ids: [9], scopes: draft.scopes, observed_at: draft.observed_at, fingerprint: draft.fingerprint }, expect.any(AbortSignal))
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(true)
  })
  it.each(['scope', 'scope-state', 'version'])('does not confirm a same-revision %s mismatch on independent read-back', async kind => {
    const draft = scopedManagementPreviewFixture()
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await selectedManagement(w)
    const written: ProcurementManagementState = { ...draft.state, revision: 2 }, next = structuredClone(written)
    if (kind === 'scope') next.scopes![0]!.source_mapping.id++
    if (kind === 'scope-state') { next.scope_state = 'invalid'; delete next.scopes }
    if (kind === 'version') { next.version = 1; delete next.scopes; delete next.scope_state }
    vi.mocked(saveProcurementManagement).mockResolvedValue(written); vi.mocked(readProcurementManagement).mockResolvedValue(next)
    await w.get('[data-testid="management-consent"]').setValue(true)
    await w.get('[data-testid="management-confirm"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-error"]').text()).toContain(p + 'authorization.conflict')
  })
  it('keeps damaged scope recovery usable through the original manual action', async () => {
    const state: ProcurementManagementState = { ...managementStateFixture(), version: 2, revision: 4, mode: 'review', scope_state: 'invalid' }
    expect(validProcurementManagementState(state, 2)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(state)
    const w = view(); await choose(w)
    expect(w.get('[data-testid="management-scope-state"]').text()).toContain(p + 'authorization.scopeStates.invalid')
    const manual: ProcurementManagementState = { ...managementStateFixture(), revision: 5 }
    vi.mocked(saveProcurementManagement).mockResolvedValue(manual); vi.mocked(readProcurementManagement).mockResolvedValue(manual)
    await w.get('[data-testid="management-manual"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledWith(2, { version: 1, mode: 'manual', expected_revision: 4 }, expect.any(AbortSignal))
    expect(w.find('[data-testid="management-scope-state"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(true)
  })
  it.each([zh, en])('includes plain-language saved/invalid scopes and original blocking reasons', messages => {
    for (const text of Object.values(messages.productImpact.authorization.scopeStates)) expect(text).toBeTypeOf('string')
    for (const key of ['scope_constraints_unconfirmed', 'scope_model_not_allowed', 'scope_review_expired']) expect(messages.productImpact.authorization.reasons[key as keyof typeof messages.productImpact.authorization.reasons]).toBeTypeOf('string')
  })
})


describe('saved-authority reconciliation', () => {
  const partialModelPreview = (): ProcurementManagementPreview => {
    const value=reconciliationFixture('retain'),at=value.observed_at,until=value.expires_at
    value.state.version=3;value.state.mode='auto';value.review.mode='auto'
    value.reconciliation!.scope='saved_auto_authority';value.reconciliation!.version=2
    const change=value.reconciliation!.changes[0]!,row=change.checks[0]!.review!,product=row.product_procurement!
    const other=structuredClone(row),selection=structuredClone(value.scopes![0]!)
    other.public_model=other.scope.model=selection.request.public_model=selection.request.scope.model='other-model'
    value.scopes!.push(selection);value.state.scopes=structuredClone(value.scopes)
    change.checks.push({scope_index:1,state:'unknown',reason:'constraints_unconfirmed',review:other})
    row.quality_evidence={version:1,status:'pass',reason:'all_rules_passed',model_identity:'unknown',evaluated_at:at,valid_until:until,rule_count:1,confirmed_rules:1,samples:1,valid_samples:1,other_scope_rules:0,rules:[{plan_id:10,status:'pass',reason:'all_samples_passed',samples:1,valid_samples:1,valid_until:until}],model_behavior:{version:1,account_id:9,scope:{...row.scope},status:'pass',reason:'answer_fingerprint_passed',answer_state:'pass',fingerprint_state:'consistent',fingerprint_plan_id:11,fingerprint_result_id:12,model_identity:'unknown',evaluated_at:at,valid_until:until}}
    row.availability_evidence={version:1,status:'pass',reason:'all_rules_passed',evaluated_at:at,valid_until:until,rule_count:1,confirmed_rules:1}
    product.answer_quality={version:1,required:true,state:'pass'};product.availability={version:1,required:true,state:'pass'};product.model_behavior={version:1,required:true,state:'pass'}
    product.component_price={version:2,state:'pass',reason:'text_charge_envelope_covered',currency:'USD',unit:'per_1m_tokens',basis:'group_default_text_charge_envelope',billing_model:row.scope.model,evaluated_at:at,valid_until:until,coverage:{context_bands:1,cache_modes:['aggregate','5m','1h','30m','12h']},components:(['input','output','cache_read','cache_write'] as const).map(code=>({code,state:'pass',purchase:'0',sale:'1',limit:'1',witness:{context_tokens:code==='output'?0:1,cache_mode:code==='cache_write'?'aggregate':'none'}}))}
    product.cache={version:1,state:'pass',reason:'cache_passed',requirement:{mode:'current_probe',min_token_hit_rate:.8,min_warm_rounds:2},evidence:{version:1,account_id:9,scope:{...row.scope},state:'current',reason:'observation_current',source:'synthetic_upstream_reported_usage',evaluated_at:at,valid_until:until,plan_id:13,result_id:14,warm_rounds:2,token_hit_rate:.8,request_hit_rate:1}}
    product.evaluated_gates={version:12,state:'pass',reason:'all_evaluated_gates_passed',passed_gates:9,required_gates:9,evaluated_at:at,valid_until:until,gates:['price','account_controls','answer_quality','availability','component_price','model_behavior','source_registration','source_group','cache'].map(key=>({key,state:'pass',reason:key==='price'?'price_constraints_passed':key+'_passed',valid_until:key==='source_registration'?row.source_observation!.valid_until!:until}))}
    row.qualification='qualified';row.qualification_evidence={version:1,state:'qualified',reason:'all_supply_evidence_passed',account_id:9,group_id:2,policy_revision:1,public_model:row.public_model,source_mapping:{...value.scopes![0]!.source_mapping},scope:{...row.scope},evaluated_at:at,valid_until:until,unmet_gates:[],model_identity:'unknown',dispatchable:false}
    change.gate_state='partial';change.reason='model_partial_qualified'
    return value
  }
  it('shows model-local retention without marking the entire account qualified or submitting changes', async () => {
    const draft=partialModelPreview()
    expect(validProcurementManagementReconciliation(draft,2)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w=view();await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click');await flushPromises()
    expect(w.get('[data-testid="management-reconciliation-operation"]').text()).toContain('partialTitle')
    expect(w.get('[data-testid="management-partial-models"]').text()).toContain('sol')
    expect(w.get('[data-testid="management-partial-models"]').text()).not.toContain('other-model')
    expect(w.find('[data-testid="management-apply-reconcile"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  const currentSupplyPreview = (): ProcurementManagementPreview => {
    const value = partialModelPreview()
    value.current_supply = { version: 1, state: 'observed', source: 'saved_product_scope', selection_policy: 'session_affinity_native_allocation', dispatchable: false,
      group_id: value.state.group_id, management_revision: value.state.revision, policy_revision: 1,
      observed_at: value.observed_at, read_completed_at: value.read_completed_at!, expires_at: value.expires_at,
      scopes: value.scopes!.map((scope, index) => ({ scope_index: index, account_id: scope.request.account_id, membership_state: 'current_revision', state: index === 0 ? 'qualified_member' : 'evidence_pending', reason: index === 0 ? 'qualified_and_in_product' : 'evidence_unavailable',
        upstream_key_capacity: { version: 1, state: 'full', reason: 'capacity_full', source: 'redis', revision: 1, observed_at: value.observed_at, pool: 1, limit: 2, in_use: 2, remaining: 0 } })) }
    return value
  }
  async function guidedSupply(value: ProcurementManagementPreview, status: 'active' | 'inactive' = 'active') {
    const impact = fixture(); impact.group_status = status; impact.management_review = managementPreviewFixture().review
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(impact)
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w); await preview(w)
    await w.get('[data-testid="product-sources-next"]').trigger('click'); await flushPromises()
    return w
  }
  const conclusion = '[data-testid="product-supply-conclusion"]', inspectGap = '[data-testid="product-supply-inspect"]'
  it('links an observed item to just its account and respects live tool visibility across the product', async () => {
    const show = ref(true), value = currentSupplyPreview(), impact = fixture()
    impact.management_review = managementPreviewFixture().review
    impact.management_review.writer_review = { ...writerFixture(), accounts_examined: 4 }
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(impact)
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(path => path !== '/admin/accounts' || show.value); await choose(w); await preview(w)
    await w.get('[data-testid="product-sources-next"]').trigger('click'); await flushPromises()
    await w.get(inspectGap).trigger('click'); await flushPromises()
    const account = w.get('[data-supply-scope="0"] a')
    expect(account.attributes()).toMatchObject({ href: '/admin/accounts?account_id=9', target: '_blank', rel: 'noopener noreferrer' })
    expect(w.find('[data-testid="management-select-9"]').exists()).toBe(false)
    show.value = false; await flushPromises()
    expect(w.findAll('a[href^="/admin/accounts"]')).toHaveLength(0)
    expect(w.get('[data-testid="product-source-account"]').text()).toContain('Supplier 9')
    expect(w.text()).toContain('Former supplier')
    expect(w.get('[data-testid="product-management-quality-link"]').attributes('href')).toBe('/admin/account-quality')
    expect(w.find('[data-testid="price-for-account"]').exists()).toBe(true)
    show.value = true; await flushPromises()
    expect(w.get('[data-supply-scope="0"] a').attributes('href')).toBe('/admin/accounts?account_id=9')
    expect(previewProcurementManagement).toHaveBeenCalledTimes(1)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('counts each saved request separately, focuses the first gap even without optional issues, and expires both', async () => {
    vi.useFakeTimers()
    const value = currentSupplyPreview()
    Object.assign(value.current_supply!.scopes[0]!.upstream_key_capacity!, { state: 'available', reason: 'capacity_observed', in_use: 1, remaining: 1 })
    const w = await guidedSupply(value)
    expect(w.get(conclusion).text()).toContain('workflow.availablePartial')
    expect(w.get(conclusion).text()).toContain('"passed":1,"total":2')
    expect(w.get(conclusion).classes()).toContain('text-amber-800')
    expect(w.get(inspectGap).text()).toContain('other-model')
    expect(w.get(inspectGap).text()).toContain('"account":9')
    const details = w.get<HTMLDetailsElement>('[data-testid="management-authorization"] > details')
    expect(details.element.open).toBe(false)
    await w.get(inspectGap).trigger('click'); await flushPromises()
    expect(details.element.open).toBe(true)
    expect(w.get('[data-supply-scope="1"]').element.closest('details')!.open).toBe(true)
    expect(w.findAll('[data-testid="supply-scope-row"]')).toHaveLength(2)
    await vi.advanceTimersByTimeAsync(31000)
    expect(w.get(conclusion).text()).toContain('workflow.supplyExpired')
    expect(w.get(conclusion).text()).not.toContain('passed')
    expect(w.find(inspectGap).exists()).toBe(false)
    expect(previewProcurementManagement).toHaveBeenCalledTimes(1)
    expect(previewProcurementManagement).toHaveBeenCalledWith(2, 'saved', expect.any(AbortSignal))
    expect(saveProcurementManagement).not.toHaveBeenCalled()
    expect(applyProcurementRecipe).not.toHaveBeenCalled()
  })
  it.each(['available', 'supplyFull', 'supplyUnconfirmed', 'supplyInactive'])('distinguishes an all-pass product from capacity, unknown and disabled states: %s', async key => {
    const value = currentSupplyPreview(), supply = value.current_supply!
    value.scopes!.pop(); value.state.scopes = structuredClone(value.scopes); supply.scopes.pop()
    value.reconciliation!.version = 1; value.reconciliation!.changes[0]!.checks.pop()
    Object.assign(value.reconciliation!.changes[0]!, { gate_state: 'pass', reason: 'constraints_passed', restore_allowed_models: ['sol'] })
    if (key === 'supplyUnconfirmed') delete supply.scopes[0]!.upstream_key_capacity
    else if (key !== 'supplyFull') supply.scopes[0]!.upstream_key_capacity = { version: 1, state: 'not_limited', source: 'configuration', revision: 0, reason: 'not_configured' }
    const w = await guidedSupply(value, key === 'supplyInactive' ? 'inactive' : 'active')
    expect(w.get(conclusion).text()).toContain('workflow.' + key)
    expect(w.get(conclusion).classes().includes('text-primary-700')).toBe(key === 'available')
    if (key === 'supplyInactive') expect(w.get(conclusion).text()).not.toContain('passed')
    else expect(w.get(conclusion).text()).toContain(`"passed":${key === 'available' ? 1 : 0},"total":1`)
    expect(w.find(inspectGap).exists()).toBe(key === 'supplyFull' || key === 'supplyUnconfirmed')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('withdraws supply while refreshing approved sources and requires an explicit recheck after a failed read', async () => {
    const w = await guidedSupply(currentSupplyPreview())
    expect(w.find(conclusion).exists()).toBe(true)
    let fail!: (error: unknown) => void
    vi.mocked(previewProcurementProductImpact).mockImplementationOnce(() => new Promise((_, reject) => { fail = reject }))
    await preview(w)
    expect(w.find(conclusion).exists()).toBe(false)
    expect(w.find('[data-testid="management-current-supply"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-manual"]').attributes('disabled')).toBeDefined()
    fail({ status: 403 }); await flushPromises()
    expect(w.find(conclusion).exists()).toBe(false)
    await preview(w)
    expect(w.find(conclusion).exists()).toBe(false)
    expect(previewProcurementManagement).toHaveBeenCalledTimes(1)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('suspends old supply as soon as a scope save starts, until the new authority is confirmed', async () => {
    const impact = fixture(), value = currentSupplyPreview(), capacity = value.current_supply!.scopes[0]!.upstream_key_capacity!
    impact.management_review = managementPreviewFixture().review
    Object.assign(capacity, { state: 'available', reason: 'capacity_observed', in_use: 1, remaining: 1 })
    vi.mocked(previewProcurementProductImpact).mockResolvedValue(impact)
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w); await preview(w)
    await w.get('[data-testid="product-source-group-select"]').setValue('8'); await flushPromises()
    const next = w.get('[data-testid="product-sources-next"]')
    await next.trigger('click'); await flushPromises()
    expect(w.get('[data-testid="product-supply-conclusion"]').text()).toContain('workflow.available')
    const inventory = w.getComponent(ProcurementSourceInventoryView)

    inventory.vm.$emit('scopeChanged', 2, 'saving'); await flushPromises()
    expect(next.attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="product-supply-conclusion"]').text()).toContain('workflow.checkingSupply')
    expect(w.find('[data-testid="management-current-supply"]').exists()).toBe(false)
    await next.trigger('click'); await flushPromises()
    expect(previewProcurementManagement).toHaveBeenCalledTimes(1)

    inventory.vm.$emit('scopeChanged', 2, null); await flushPromises()
    expect(next.attributes('disabled')).toBeUndefined()
    expect(w.get('[data-testid="product-supply-conclusion"]').text()).toContain('workflow.supplyUnconfirmed')
    expect(w.find('[data-testid="management-current-supply"]').exists()).toBe(false)
    await next.trigger('click'); await flushPromises()
    expect(w.get('[data-testid="product-supply-conclusion"]').text()).toContain('workflow.available')
  })
  it('requires a fresh supply check after a confirmed fixed-group save', async () => {
    const value = currentSupplyPreview(), w = await guidedSupply(value)
    await w.get('[data-testid="product-source-group-select"]').setValue('8'); await flushPromises()
    const inventory = w.getComponent(ProcurementSourceInventoryView)
    expect(w.get(conclusion).text()).toContain('"total":2')
    inventory.vm.$emit('scopeChanged', 2, 'saving'); await flushPromises()
    inventory.vm.$emit('scopeChanged', 2, scopedManagementPreviewFixture().state); await flushPromises()
    expect(w.find(conclusion).exists()).toBe(false)
    expect(w.find('[data-testid="management-current-supply"]').exists()).toBe(false)
    expect(w.get('[data-testid="product-sources-next"]').attributes('disabled')).toBeUndefined()
    expect(previewProcurementManagement).toHaveBeenCalledTimes(1)
  })
  it('groups current supply issues and opens the original scope evidence without writing', async () => {
    const value = currentSupplyPreview()
    value.current_supply!.issues = [
      { kind: 'key_capacity_full', state: 'attention', scope_indices: [0] },
      { kind: 'evidence_unavailable', state: 'pending', scope_indices: [1] }
    ]
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    const rows = w.findAll('[data-testid="supply-issue"]')
    expect(rows).toHaveLength(2)
    expect(rows[0]!.text()).toContain('issues.kinds.key_capacity_full')
    expect(rows[1]!.text()).toContain('issues.impact {"scopes":1,"accounts":1,"models":1}')
    await rows[1]!.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-reconciliation-details"]').attributes('open')).toBeDefined()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('distinguishes missing, malformed and current empty issue lists without losing the saved controls', async () => {
    const value = currentSupplyPreview()
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="supply-issues-unavailable"]').exists()).toBe(true)
    value.current_supply!.issues = [{ kind: 'cache', state: 'failed', scope_indices: [999] }]
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="supply-issues-unavailable"]').exists()).toBe(true)
    expect(w.find('[data-testid="supply-issues-empty"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-reconcile"]').exists()).toBe(true)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it.each(['absent', 'null', 'kind', 'state', 'duplicate', 'bad-index', 'duplicate-index', 'unsorted', 'missing-scope', 'wrong-scope-state', 'hidden-pending', 'hidden-full', 'expired', 'bad-supply', 'bad-capacity', 'wrong-capacity'])('keeps incomplete issue data unconfirmed: %s', kind => {
    const value = currentSupplyPreview(), supply = value.current_supply!
    supply.issues = [{ kind: 'key_capacity_full', state: 'attention', scope_indices: [0] }, { kind: 'evidence_unavailable', state: 'pending', scope_indices: [1] }]
    expect(validProcurementSupplyIssues(value)).toBe(true)
    if (kind === 'absent') delete supply.issues
    if (kind === 'null') supply.issues = null
    if (kind === 'kind') supply.issues![0]!.kind = 'future_reason' as 'cache'
    if (kind === 'state') supply.issues![0]!.state = 'failed'
    if (kind === 'duplicate') supply.issues!.push(structuredClone(supply.issues![0]!))
    if (kind === 'bad-index') supply.issues![1]!.scope_indices = [-1]
    if (kind === 'duplicate-index') supply.issues![1]!.scope_indices = [1, 1]
    if (kind === 'unsorted') supply.issues![1]!.scope_indices = [1, 0]
    if (kind === 'missing-scope') supply.issues![1]!.scope_indices = [999]
    if (kind === 'wrong-scope-state') supply.issues![0]!.scope_indices = [1]
    if (kind === 'hidden-pending') supply.issues!.pop()
    if (kind === 'hidden-full') supply.issues!.shift()
    if (kind === 'expired') supply.state = 'expired'
    if (kind === 'bad-supply') supply.policy_revision++
    if (kind === 'bad-capacity') supply.scopes[0]!.upstream_key_capacity!.remaining = 1
    if (kind === 'wrong-capacity') Object.assign(supply.scopes[0]!.upstream_key_capacity!, { state: 'available', reason: 'capacity_observed', in_use: 1, remaining: 1 })
    expect(validProcurementSupplyIssues(value)).toBe(false)
    expect(validProcurementManagementReconciliation(value, 2)).toBe(true)
  })
  it.each([[1, 1, 0], [1, 0, 1]])('accepts line counts that agree with qualified members: %i/%i/%i', (qualified_members, distinct_lines, unknown_identity) => {
    const value = currentSupplyPreview(), supply = value.current_supply!
    supply.issues = [{ kind: 'key_capacity_full', state: 'attention', scope_indices: [0] }, { kind: 'evidence_unavailable', state: 'pending', scope_indices: [1] }]
    expect(validProcurementSupplyIssues(value)).toBe(true)
    supply.lines = { qualified_members, distinct_lines, unknown_identity }
    expect(validProcurementSupplyObservation(value)).toBe(true)
    expect(validProcurementSupplyIssues(value)).toBe(true)
  })
  it.each(['null', 'members-mismatch', 'over-count', 'zero-lines', 'negative', 'fraction', 'missing-field'])('keeps inconsistent line counts unconfirmed: %s', kind => {
    const value = currentSupplyPreview(), supply = value.current_supply!
    supply.issues = [{ kind: 'key_capacity_full', state: 'attention', scope_indices: [0] }, { kind: 'evidence_unavailable', state: 'pending', scope_indices: [1] }]
    supply.lines = { qualified_members: 1, distinct_lines: 1, unknown_identity: 0 }
    expect(validProcurementSupplyIssues(value)).toBe(true)
    if (kind === 'null') supply.lines = null as unknown as typeof supply.lines
    if (kind === 'members-mismatch') supply.lines!.qualified_members = 2
    if (kind === 'over-count') supply.lines!.unknown_identity = 1
    if (kind === 'zero-lines') supply.lines!.distinct_lines = 0
    if (kind === 'negative') supply.lines!.unknown_identity = -1
    if (kind === 'fraction') supply.lines!.distinct_lines = 0.5
    if (kind === 'missing-field') delete (supply.lines as Partial<typeof supply.lines>)!.distinct_lines
    expect(validProcurementSupplyObservation(value)).toBe(false)
    expect(validProcurementSupplyIssues(value)).toBe(false)
    expect(validProcurementManagementReconciliation(value, 2)).toBe(true)
  })
  it('rejects line counts that omit known routes when some identities are unknown', () => {
    const value = currentSupplyPreview(), supply = value.current_supply!
    const scope = structuredClone(value.scopes![0]!)
    scope.request.account_id = 10
    value.scopes!.push(scope)
    const change = structuredClone(value.reconciliation!.changes[0]!)
    change.account_id = 10
    change.checks = [change.checks[0]!]
    change.checks[0]!.scope_index = 2
    const review = change.checks[0]!.review!
    review.account_id = review.qualification_evidence!.account_id = 10
    review.quality_evidence!.model_behavior!.account_id = 10
    review.product_procurement!.cache!.evidence!.account_id = 10
    value.reconciliation!.changes.push(change)
    value.review.source_inventory!.accounts.push({ ...value.review.source_inventory!.accounts[0]!, account_id: 10 })
    supply.scopes.push({ ...structuredClone(supply.scopes[0]!), account_id: 10, scope_index: 2 })
    supply.issues = [{ kind: 'key_capacity_full', state: 'attention', scope_indices: [0, 2] }, { kind: 'evidence_unavailable', state: 'pending', scope_indices: [1] }]
    supply.lines = { qualified_members: 2, distinct_lines: 1, unknown_identity: 1 }
    expect(validProcurementSupplyObservation(value)).toBe(true)
    expect(validProcurementSupplyIssues(value)).toBe(true)
    supply.lines.distinct_lines = 0
    expect(validProcurementSupplyObservation(value)).toBe(false)
    expect(validProcurementSupplyIssues(value)).toBe(false)
  })
  it('rejects old line counts on an expired supply snapshot', () => {
    const value = currentSupplyPreview(), supply = value.current_supply!
    supply.state = 'expired'; supply.scopes = []
    expect(validProcurementSupplyObservation(value)).toBe(true)
    supply.lines = { qualified_members: 1, distinct_lines: 1, unknown_identity: 0 }
    expect(validProcurementSupplyObservation(value)).toBe(false)
  })
  it('shows configured line counts only from the validated snapshot and never as backups or writes', async () => {
    const value = currentSupplyPreview(), supply = value.current_supply!
    supply.issues = [{ kind: 'key_capacity_full', state: 'attention', scope_indices: [0] }, { kind: 'evidence_unavailable', state: 'pending', scope_indices: [1] }]
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-current-supply-lines"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-current-supply-lines-unavailable"]').text()).toContain('supply.linesUnavailable')
    expect(w.find('[data-testid="supply-line-card"]').exists()).toBe(false)
    const counted = structuredClone(value); counted.current_supply!.lines = { qualified_members: 1, distinct_lines: 1, unknown_identity: 0 }
    vi.mocked(previewProcurementManagement).mockResolvedValueOnce(counted)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-current-supply-lines"]').text()).toContain('supply.lines {"qualified_members":1,"distinct_lines":1,"unknown_identity":0}')
    expect(w.get('[data-testid="supply-line-card-qualified"]').text()).toBe('1')
    expect(w.get('[data-testid="supply-line-card-configured"]').text()).toBe('1')
    expect(w.get('[data-testid="supply-line-card-needsAttention"]').text()).toBe('2')
    expect(w.get('[data-testid="supply-line-card-backups"]').text()).toContain('supply.card.pending')
    expect(w.get('[data-testid="supply-line-card-margin"]').text()).toContain('supply.card.pending')
    expect(w.get('[data-testid="supply-line-card-margin"]').classes()).toContain('text-sm')
    expect(w.get('[data-testid="supply-line-card-qualified"]').classes()).toContain('text-lg')
    const inflated = structuredClone(value); inflated.current_supply!.lines = { qualified_members: 2, distinct_lines: 2, unknown_identity: 0 }
    vi.mocked(previewProcurementManagement).mockResolvedValueOnce(inflated)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-current-supply-lines"]').exists()).toBe(false)
    expect(w.find('[data-testid="supply-line-card"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('lists one validated row per scope and locates its evidence without writing', async () => {
    const value = currentSupplyPreview()
    value.current_supply!.issues = [{ kind: 'key_capacity_full', state: 'attention', scope_indices: [0] }, { kind: 'evidence_unavailable', state: 'pending', scope_indices: [1] }]
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockRejectedValueOnce(Error('read unavailable'))
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="supply-scope-table"]').exists()).toBe(false)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    const rows = w.findAll('[data-testid="supply-scope-row"]')
    expect(rows).toHaveLength(value.current_supply!.scopes.length)
    expect(rows[0]!.text()).toContain('upstreamOps.productImpact.authorization.supply.states.qualified_member')
    expect(rows[1]!.text()).toContain('upstreamOps.productImpact.authorization.supply.states.evidence_pending')
    expect(rows[1]!.text()).toContain(`#${value.current_supply!.scopes[1]!.account_id}`)
    await rows[1]!.get('button').trigger('click'); await flushPromises()
    expect(w.get('[data-supply-scope="1"]').element.closest('details')!.open).toBe(true)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('shows a current empty result only for fully covered scopes without an outstanding capacity issue', async () => {
    const value = currentSupplyPreview(), supply = value.current_supply!
    value.scopes!.pop(); value.state.scopes = structuredClone(value.scopes)
    value.reconciliation!.changes[0]!.checks.pop(); supply.scopes.pop()
    value.reconciliation!.version = 1
    Object.assign(value.reconciliation!.changes[0]!, { gate_state: 'pass', reason: 'constraints_passed', restore_allowed_models: ['sol'] })
    Object.assign(supply.scopes[0]!.upstream_key_capacity!, { state: 'available', reason: 'capacity_observed', in_use: 1, remaining: 1 })
    supply.issues = []
    expect(validProcurementManagementReconciliation(value, 2)).toBe(true)
    expect(validProcurementSupplyIssues(value)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="supply-issues-empty"]').text()).toContain('issues.empty')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('locates an affected scope on another account page and withdraws issues on refresh failure', async () => {
    const value = expandedPreview(25, true)
    value.current_supply = { ...currentSupplyPreview().current_supply!, management_revision: value.state.revision,
      observed_at: value.observed_at, read_completed_at: value.read_completed_at!, expires_at: value.expires_at,
      scopes: value.scopes!.map((s, index) => ({ account_id: s.request.account_id, scope_index: index, membership_state: 'current_revision', state: 'evidence_pending', reason: 'evidence_unavailable' })),
      issues: [{ kind: 'evidence_unavailable', state: 'pending', scope_indices: Array.from({ length: 24 }, (_, i) => i) }, { kind: 'cache', state: 'pending', scope_indices: [24] }] }
    expect(validProcurementManagementReconciliation(value, 2)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    await w.findAll('[data-testid="supply-issue"]')[1]!.get('button').trigger('click'); await flushPromises()
    expect(w.findAll('[data-testid="management-reconciliation-row"]')).toHaveLength(5)
    expect(w.get('[data-supply-scope="24"]').element.closest('details')!.open).toBe(true)
    vi.mocked(previewProcurementManagement).mockRejectedValueOnce(Error('read unavailable'))
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="supply-issues"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('separates qualified membership and shared Key capacity without assigning a product primary or writing', async () => {
    const value = currentSupplyPreview()
    expect(validProcurementManagementReconciliation(value, 2)).toBe(true)
    expect(validProcurementSupplyObservation(value)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-current-supply-summary"]').text()).toContain('upstreamOps.productImpact.authorization.supply.summary {"qualified":1,"total":2}')
    const sections = w.findAll('[data-testid="management-current-supply-scope"]')
    expect(sections).toHaveLength(2)
    expect(sections[0]!.text()).toContain('upstreamOps.productImpact.authorization.supply.states.qualified_member')
    expect(sections[1]!.text()).toContain('upstreamOps.productImpact.authorization.supply.states.evidence_pending')
    expect(w.findAll('[data-testid="management-current-supply-capacity"]')[0]!.text()).toContain('priorityScheduling.sharedKey.full')
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it.each(['version', 'source', 'policy', 'product', 'management', 'clock', 'expiry', 'permission', 'duplicate', 'scope', 'ownership', 'borrowed', 'false-ready'])('keeps inconsistent current supply unconfirmed: %s', kind => {
    const value = currentSupplyPreview(), current = value.current_supply!
    if (kind === 'version') current.version = 2 as 1
    if (kind === 'source') current.source = 'historical' as typeof current.source
    if (kind === 'policy') current.policy_revision++
    if (kind === 'product') current.group_id++
    if (kind === 'management') current.management_revision++
    if (kind === 'clock') current.read_completed_at = 'invalid'
    if (kind === 'expiry') current.expires_at = current.read_completed_at
    if (kind === 'permission') current.dispatchable = true as false
    if (kind === 'duplicate') current.scopes[1] = { ...current.scopes[0]! }
    if (kind === 'scope') current.scopes[0]!.scope_index = 77
    if (kind === 'ownership') current.scopes[0]!.membership_state = 'manual'
    if (kind === 'borrowed') current.scopes[0]!.account_id++
    if (kind === 'false-ready') current.scopes[1]!.state = 'qualified_member'
    expect(validProcurementSupplyObservation(value)).toBe(false)
  })
  it('withdraws optional current supply on refresh failure and expiry, then accepts a fresh read', async () => {
    vi.useFakeTimers(); vi.setSystemTime(new Date('2026-11-20T04:30:00Z'))
    const value = currentSupplyPreview()
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-current-supply-summary"]').exists()).toBe(true)
    vi.mocked(previewProcurementManagement).mockRejectedValueOnce(Error('fixture unavailable'))
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-current-supply-summary"]').exists()).toBe(false)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-current-supply-summary"]').exists()).toBe(true)
    await vi.advanceTimersByTimeAsync(30001); await flushPromises()
    expect(w.find('[data-testid="management-current-supply-summary"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-reconciliation-expired"]').exists()).toBe(true)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it.each(['old-contract','all-models-pass','same-model','restore','missing-link','manual-link','manual-stop','rewrite-models','unknown-writer','wrong-reason'])('rejects unsafe model-local retention: %s', kind => {
    const draft=partialModelPreview(),change=draft.reconciliation!.changes[0]!
    if(kind==='old-contract')draft.reconciliation!.version=1
    if(kind==='all-models-pass'){change.checks.pop();draft.scopes!.pop();draft.state.scopes=structuredClone(draft.scopes)}
    if(kind==='same-model') {const s=draft.scopes![1]!;s.request.public_model=s.request.scope.model='sol';s.request.scope.reasoning_effort='high';const r=change.checks[1]!.review!;r.public_model='sol';r.scope={...s.request.scope};draft.state.scopes=structuredClone(draft.scopes)}
    if(kind==='restore')change.operation='restore'
    if(kind==='missing-link')change.membership_state='missing'
    if(kind==='manual-link')draft.memberships[0]!.ownership=null
    if(kind==='manual-stop')draft.memberships[0]!.protections=['manual_restriction']
    if(kind==='rewrite-models')change.restore_allowed_models=['sol']
    if(kind==='unknown-writer')draft.memberships[0]!.reasons=['native_unknown']
    if(kind==='wrong-reason')change.reason='constraints_passed'
    expect(validProcurementManagementReconciliation(draft,2)).toBe(false)
  })
  const autoPreview = (): ProcurementManagementPreview => {
    const value = reconciliationFixture('unconfirmed')
    value.version = 5; value.can_confirm = true; value.fingerprint = 'c'.repeat(64)
    value.reconciliation!.scope = 'saved_auto_authority'
    return value
  }
  it.each(['auto', 'sources', 'reconcile', 'manual', 'retained', 'incomplete', 'mismatch', 'read'])('checks the last product link before confirmation: %s', async mode => {
    vi.useFakeTimers()
    const draft = autoPreview()
    const inventory = draft.review.source_inventory!
    const account = inventory.accounts.find(a => a.account_id === 9)!
    inventory.accounts = inventory.accounts.filter(a => a.in_approved_sources)
    draft.state.manual_memberships = 0
    const change = draft.reconciliation!.changes[0]!
    change.operation = 'withdraw'; change.reason = 'qualification_pending'
    if (mode === 'manual' || mode === 'retained') {
      inventory.accounts.push({ ...account, account_id: 14, in_approved_sources: false })
      if (mode === 'manual') draft.state.manual_memberships = 1
      else draft.state.retained_owned = 1
    } else if (mode === 'incomplete') draft.review.inventory_complete = false
    else if (mode === 'mismatch') draft.state.current_owned = 2
    else if (mode === 'sources') {
      draft.version = 7; draft.approved_source_group_ids = [8]
      draft.reconciliation!.scope = 'approved_source_authority'
    } else if (mode === 'reconcile' || mode === 'read') {
      draft.version = mode === 'read' ? 3 : 4
      draft.reconciliation!.scope = 'saved_review_authority'
      draft.reconciliation!.can_apply = draft.can_confirm = mode !== 'read'
      if (!draft.can_confirm) draft.fingerprint = ''
      change.gate_state = 'fail'; change.reason = 'constraints_failed'
      change.checks = [{ scope_index: 0, state: 'fail', reason: 'scope_model_not_allowed', review: scopedManagementPreviewFixture().scope_reviews![0] }]
    }
    expect(validProcurementManagementReconciliation(draft, 2)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await choose(w)
    const action = mode === 'read' ? 'reconcile' : mode === 'reconcile' || mode === 'sources' ? `prepare-${mode}` : 'prepare-auto'
    await w.get(`[data-testid="management-${action}"]`).trigger('click'); await flushPromises()
    expect(w.get('[data-testid="management-reconciliation-count-withdraw"]').text()).toBe('1')
    const warning = '[data-testid="management-empty-after-change"]'
    expect(w.find(warning).exists()).toBe(['auto', 'sources', 'reconcile'].includes(mode))
    await vi.advanceTimersByTimeAsync(31000)
    expect(w.find(warning).exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('requires separate approved-source consent and reads back frozen sources without replacing templates', async () => {
    const draft = autoPreview()
    draft.version=7;draft.approved_source_group_ids=[4]
    draft.scopes=[];draft.memberships=[];draft.reconciliation!.changes=[]
    draft.reconciliation!.scope='approved_source_authority'
    expect(validProcurementManagementReconciliation(draft,2)).toBe(true)
    delete draft.scopes
    expect(validProcurementManagementReconciliation(draft,2)).toBe(true)
    const saved:ProcurementManagementState={...draft.state,version:5,mode:'auto',revision:2,approved_source_group_ids:[4]}
    expect(validProcurementManagementState(saved,2)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValueOnce(draft.state).mockResolvedValueOnce(saved)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    vi.mocked(saveProcurementManagement).mockResolvedValue(saved)
    const w=view();await choose(w)
    await w.get('[data-testid="management-prepare-sources"]').trigger('click');await flushPromises()
    expect(previewProcurementManagement).toHaveBeenLastCalledWith(2,'sources',expect.any(AbortSignal))
    expect(w.get('[data-testid="management-enable-auto"]').attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="management-discovery-groups"]').text()).toContain('discoveryGroups')
    await w.get('[data-testid="management-auto-consent"]').setValue(true)
    await w.get('[data-testid="management-enable-auto"]').trigger('click');await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledWith(2,{version:6,mode:'auto',discover_sources:true,expected_revision:1,observed_at:draft.observed_at,fingerprint:draft.fingerprint},expect.any(AbortSignal))
    expect(w.get('[data-testid="management-approved-sources"]').text()).toContain('discoveryGroups')
    expect(w.get('[data-testid="management-auto-result"]').text()).toContain('discoveryScope')
    expect(w.find('[data-testid="management-error"]').exists()).toBe(false)
  })
  const expandedPreview = (size: number, live = false): ProcurementManagementPreview => {
    const value = autoPreview(), sample = value.scopes![0]!
    value.version = live ? 3 : 7; value.approved_source_group_ids = [4]
    value.scopes = []; value.memberships = []; value.reconciliation!.changes = []
    value.reconciliation!.scope = 'approved_source_authority'
    value.state.current_owned = size; value.state.manual_memberships = 0
    if (live) {
      Object.assign(value.state, { version: 5, mode: 'auto', approved_source_group_ids: [4] })
      value.review.mode = 'auto'; value.can_confirm = false; value.fingerprint = ''
    }
    const inventory = value.review.source_inventory!
    inventory.accounts = []; inventory.approved_accounts = size; inventory.unbound_approved_accounts = 0
    for (let index = 0; index < size; index++) {
      const id = 9 + index, selection = structuredClone(sample)
      selection.request.account_id = id; selection.source_mapping.id = 7 + index
      value.scopes.push(selection)
      value.memberships.push({ account_id: id, account_name: 'Supplier ' + id, ownership: { version: 1, kind: 'procurement', revision: 1 }, claimable: true, reasons: [], protections: [] })
      inventory.accounts.push({ account_id: id, name: 'Supplier ' + id, platform: 'openai', status: 'active', schedulable: true, in_product: true, in_approved_sources: true })
      value.reconciliation!.changes.push({ account_id: id, operation: 'unconfirmed', reason: 'constraints_unconfirmed', gate_state: 'unknown', membership_state: 'current_revision', checks: [{ scope_index: index, state: 'unknown', reason: 'source_changed' }] })
    }
    return value
  }
  it.each([101, 1000])('accepts %d complete expanded-source rows only under explicit new authority', size => {
    const value = expandedPreview(size)
    expect(validProcurementManagementReconciliation(value, 2)).toBe(true)
    value.version = 6
    expect(validProcurementManagementReconciliation(value, 2)).toBe(false)
    value.version = 7; value.scopes!.push(structuredClone(value.scopes![0]!))
    expect(validProcurementManagementReconciliation(value, 2)).toBe(false)
  })
  it('keeps expanded report counts bounded without widening saved templates or legacy authority', () => {
    const value = expandedPreview(101, true).state
    value.last_run = { state: 'applied', at: '2026-12-06T00:00:00Z', added: 0, removed: 0, narrowed: 0, pending: 1000, protected: 0 }
    expect(validProcurementManagementState(value, 2)).toBe(true)
    value.last_run.added = 1
    expect(validProcurementManagementState(value, 2)).toBe(false)
    value.last_run.added = 0; value.last_run.pending = 101; value.version = 4
    expect(validProcurementManagementState(value, 2)).toBe(false)
    value.version = 5; value.last_run.pending = 0
    const sample = value.scopes![0]!
    value.scopes = Array.from({ length: 101 }, (_, index) => ({ ...sample, request: { ...sample.request, public_model: 'text-' + index, scope: { ...sample.request.scope, model: 'text-' + index } } }))
    expect(validProcurementManagementState(value, 2)).toBe(false)
  })
  it('paginates expanded account details, keeps full counts, and resets after refresh', async () => {
    const value = expandedPreview(101, true)
    expect(validProcurementManagementReconciliation(value, 2)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(value.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(value)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.findAll('[data-testid="management-reconciliation-row"]')).toHaveLength(20)
    expect(w.get('[data-testid="management-reconciliation-count-unconfirmed"]').text()).toBe('101')
    expect(w.get('[data-testid="management-reconciliation-previous"]').attributes('disabled')).toBeDefined()
    for (let page = 1; page < 6; page++) await w.get('[data-testid="management-reconciliation-next"]').trigger('click')
    expect(w.findAll('[data-testid="management-reconciliation-row"]')).toHaveLength(1)
    expect(w.get('[data-testid="management-reconciliation-row"]').text()).toContain('#109')
    expect(w.get('[data-testid="management-reconciliation-next"]').attributes('disabled')).toBeDefined()
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.findAll('[data-testid="management-reconciliation-row"]')).toHaveLength(20)
    expect(w.get('[data-testid="management-reconciliation-previous"]').attributes('disabled')).toBeDefined()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it.each(['missing-groups','empty-groups','self-group','repeated-groups','new-model','stale-version'])('rejects invalid discovery authority: %s', kind => {
    const draft=autoPreview();draft.version=6;draft.approved_source_group_ids=[4];draft.reconciliation!.scope='approved_source_authority'
    if(kind==='missing-groups')delete draft.approved_source_group_ids
    if(kind==='empty-groups')draft.approved_source_group_ids=[]
    if(kind==='self-group')draft.approved_source_group_ids=[2]
    if(kind==='repeated-groups')draft.approved_source_group_ids=[4,4]
    if(kind==='new-model') {draft.scopes=structuredClone(draft.scopes);draft.scopes![0]!.request.public_model='unreviewed';draft.scopes![0]!.request.scope.model='unreviewed'}
    if(kind==='stale-version')draft.version=5
    expect(validProcurementManagementReconciliation(draft,2)).toBe(false)
  })
  it('requires distinct automatic consent and verifies the saved automatic authority', async () => {
    const draft = autoPreview(), saved: ProcurementManagementState = { ...draft.state, version: 3, mode: 'auto', revision: 2, last_run: { state: 'applied', at: draft.observed_at, added: 0, removed: 0, narrowed: 0, pending: 1, protected: 0 } }
    expect(validProcurementManagementReconciliation(draft, 2)).toBe(true)
    expect(validProcurementManagementState(saved, 2)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValueOnce(draft.state).mockResolvedValueOnce(saved)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    vi.mocked(saveProcurementManagement).mockResolvedValue(saved)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-prepare-auto"]').trigger('click'); await flushPromises()
    expect(previewProcurementManagement).toHaveBeenLastCalledWith(2, 'auto', expect.any(AbortSignal))
    expect(w.get('[data-testid="management-enable-auto"]').attributes('disabled')).toBeDefined()
    await w.get('[data-testid="management-auto-consent"]').setValue(true)
    await w.get('[data-testid="management-enable-auto"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledWith(2, { version: 4, mode: 'auto', expected_revision: 1, observed_at: draft.observed_at, fingerprint: draft.fingerprint }, expect.any(AbortSignal))
    expect(w.get('[data-testid="management-auto-result"]').text()).toContain('authorization.autoRun.applied')
    expect(w.find('[data-testid="management-prepare-reconcile"]').exists()).toBe(false)
  })
  it.each(['mode', 'version', 'unsafe-apply', 'missing-scope', 'missing-fingerprint', 'expired', 'incorrect-pass'])('rejects unsafe automatic preview: %s', kind => {
    const draft = autoPreview()
    if (kind === 'mode') draft.state.mode = 'manual'
    if (kind === 'version') draft.state.version = 1
    if (kind === 'unsafe-apply') draft.reconciliation!.can_apply = true
    if (kind === 'missing-scope') delete draft.scopes
    if (kind === 'missing-fingerprint') draft.fingerprint = ''
    if (kind === 'expired') draft.read_completed_at = draft.expires_at
    if (kind === 'incorrect-pass') { draft.reconciliation!.changes[0]!.checks[0]!.state = 'pass'; draft.reconciliation!.changes[0]!.checks[0]!.reason = 'constraints_passed' }
    expect(validProcurementManagementReconciliation(draft, 2)).toBe(false)
  })
  it('renders an expired automatic preview without a generic error or confirmation', async () => {
    const draft = autoPreview()
    draft.can_confirm = false; draft.fingerprint = ''; draft.read_completed_at = draft.expires_at
    for (const change of draft.reconciliation!.changes) {
      change.operation = 'unconfirmed'; change.gate_state = 'unknown'; change.reason = 'scope_review_expired'
      for (const check of change.checks) { check.state = 'unknown'; check.reason = 'scope_review_expired' }
    }
    expect(validProcurementManagementReconciliation(draft, 2)).toBe(true)
    vi.mocked(readProcurementManagement).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-prepare-auto"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-reconciliation-expired"]').exists()).toBe(true)
    expect(w.find('[data-testid="management-error"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-enable-auto"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it.each(['failed', 'empty', 'old', 'invalid-count'] as const)('shows %s background status without inventing success', async kind => {
    const draft = autoPreview(), saved: ProcurementManagementState = { ...draft.state, version: 3, mode: 'auto', last_run: { state: 'failed', at: new Date().toISOString(), added: 0, removed: 0, narrowed: 0, pending: 0, protected: 0 } }
    if (kind === 'empty') delete saved.last_run
    if (kind === 'old') saved.last_run!.at = new Date(Date.now()-180000).toISOString()
    if (kind === 'invalid-count') saved.last_run!.added = 1
    expect(validProcurementManagementState(saved, 2)).toBe(kind !== 'invalid-count')
    vi.mocked(readProcurementManagement).mockResolvedValue(saved)
    const w = view(); await choose(w)
    if (kind === 'invalid-count') expect(w.find('[data-testid="management-auto-result"]').exists()).toBe(false)
    else expect(w.get('[data-testid="management-auto-result"]').text()).toContain(kind === 'empty' ? 'authorization.autoWaiting' : kind === 'old' ? 'authorization.autoStale' : 'authorization.autoRun.failed')
  })
	const executable = (): ProcurementManagementPreview => {
		const value = reconciliationFixture('restore')
		value.version = 4; value.can_confirm = true; value.fingerprint = 'b'.repeat(64)
		value.reconciliation!.can_apply = true
		value.reconciliation!.changes[0]!.restore_priority = 50
		value.reconciliation!.changes[0]!.restore_allowed_models = ['sol']
		return value
	}
  it.each(['auto', 'sources', 'reconcile'] as const)('withdraws %s consent if the saved selection changed, then allows a fresh preview', async mode => {
    const draft = mode === 'auto' ? autoPreview() : mode === 'sources' ? expandedPreview(1) : executable()
    const previous = structuredClone(draft.state)
    if (mode === 'auto') previous.scopes![0]!.source_mapping.id++
    else if (mode === 'sources') previous.scopes![0]!.request.scope.stream = false
    else previous.revision++
    vi.mocked(readProcurementManagement).mockResolvedValueOnce(previous).mockResolvedValue(draft.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    const w = view(); await choose(w)
    const prepare = `[data-testid="management-prepare-${mode}"]`
    const confirm = mode === 'reconcile' ? '[data-testid="management-apply-reconcile"]' : '[data-testid="management-enable-auto"]'
    await w.get(prepare).trigger('click'); await flushPromises()
    expect(w.find(confirm).exists()).toBe(false)
    expect(w.get('[data-testid="management-error"]').text()).toContain('authorization.sourceChanged')
    await w.get('[data-testid="management-refresh"]').trigger('click'); await flushPromises()
    await w.get(prepare).trigger('click'); await flushPromises()
    expect(w.get(confirm).attributes('disabled')).toBeDefined()
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('does not confirm group enrollment if the write returned different groups even when the read matches', async () => {
    const draft = expandedPreview(1)
    const saved: ProcurementManagementState = { ...draft.state, version: 5, mode: 'auto', revision: 2, approved_source_group_ids: [4] }
    vi.mocked(readProcurementManagement).mockResolvedValueOnce(draft.state).mockResolvedValueOnce(saved)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    vi.mocked(saveProcurementManagement).mockResolvedValue({ ...saved, approved_source_group_ids: [4, 7] })
    const w = view(); await choose(w)
    await w.get('[data-testid="management-prepare-sources"]').trigger('click'); await flushPromises()
    await w.get('[data-testid="management-auto-consent"]').setValue(true)
    await w.get('[data-testid="management-enable-auto"]').trigger('click'); await flushPromises()
    expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-error"]').text()).toContain('authorization.conflict')
  })
  it.each(['retained_owned', 'manual_memberships'] as const)('does not confirm a one-time adjustment if the write changed %s', async field => {
    const draft = executable(), saved = { ...draft.state, current_owned: draft.state.current_owned + 1 }
    vi.mocked(readProcurementManagement).mockResolvedValueOnce(draft.state).mockResolvedValueOnce(saved)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    vi.mocked(saveProcurementManagement).mockResolvedValue({ ...saved, [field]: saved[field] + 1 })
    const w = view(); await choose(w)
    await w.get('[data-testid="management-prepare-reconcile"]').trigger('click'); await flushPromises()
    await w.get('[data-testid="management-reconcile-consent"]').setValue(true)
    await w.get('[data-testid="management-apply-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-saved"]').exists()).toBe(false)
    expect(w.get('[data-testid="management-error"]').text()).toContain('authorization.conflict')
  })
  it.each(['manual', 'auto', 'sources'] as const)('names the actual %s scope before and after confirmation', async mode => {
    const draft = mode === 'sources' ? expandedPreview(1) : autoPreview()
    const saved: ProcurementManagementState = mode === 'manual' ? { ...managementStateFixture(), revision: 2 } :
      { ...draft.state, version: mode === 'sources' ? 5 : 3, mode: 'auto', revision: 2, approved_source_group_ids: draft.approved_source_group_ids }
    vi.mocked(readProcurementManagement).mockResolvedValueOnce(draft.state).mockResolvedValueOnce(saved)
    vi.mocked(previewProcurementManagement).mockResolvedValue(draft)
    vi.mocked(saveProcurementManagement).mockResolvedValue(saved)
    const w = view(); await choose(w)
    if (mode === 'manual') await w.get('[data-testid="management-manual"]').trigger('click')
    else {
      await w.get(`[data-testid="management-prepare-${mode}"]`).trigger('click'); await flushPromises()
      const confirm = w.get('[data-testid="management-enable-auto"]')
      expect(confirm.text()).toContain(mode === 'sources' ? 'authorization.enableSources' : 'authorization.enableAuto')
      expect(confirm.attributes('disabled')).toBeDefined()
      await w.get('[data-testid="management-auto-consent"]').setValue(true)
      await confirm.trigger('click')
    }
    await flushPromises()
    expect(w.get('[data-testid="management-saved"]').text()).toContain('authorization.' + ({ manual: 'manualSaved', auto: 'autoSaved', sources: 'sourcesSaved' })[mode])
    expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
  })
	it('requires explicit consent, sends only the saved-authority confirmation and independently reads back', async () => {
		const next = executable(), saved = { ...next.state, current_owned: next.state.current_owned + 1 }
		vi.mocked(readProcurementManagement).mockResolvedValueOnce(next.state).mockResolvedValueOnce(saved)
		vi.mocked(previewProcurementManagement).mockResolvedValue(next)
		vi.mocked(saveProcurementManagement).mockResolvedValue(saved)
		const w = view(); await choose(w)
		await w.get('[data-testid="management-prepare-reconcile"]').trigger('click'); await flushPromises()
		expect(previewProcurementManagement).toHaveBeenLastCalledWith(2, 'reconcile', expect.any(AbortSignal))
		expect(w.get('[data-testid="management-apply-reconcile"]').attributes('disabled')).toBeDefined()
		await w.get('[data-testid="management-reconcile-consent"]').setValue(true)
		await w.get('[data-testid="management-apply-reconcile"]').trigger('click'); await flushPromises()
		expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
		expect(saveProcurementManagement).toHaveBeenCalledWith(2, { version: 3, mode: 'reconcile', expected_revision: 1, observed_at: next.observed_at, fingerprint: next.fingerprint }, expect.any(AbortSignal))
		expect(readProcurementManagement).toHaveBeenCalledTimes(2)
		expect(w.get('[data-testid="management-saved"]').text()).toContain('authorization.reconciliation.saved')
	})
	it.each(['fingerprint', 'models', 'priority', 'qualification', 'no-op'] as const)('rejects an invalid executable %s contract', part => {
		const next = executable()
		if (part === 'fingerprint') next.fingerprint = ''
		if (part === 'models') next.reconciliation!.changes[0]!.restore_allowed_models = ['other']
		if (part === 'priority') next.reconciliation!.changes[0]!.restore_priority = 7
		if (part === 'qualification') Object.assign(next.reconciliation!, { qualification: 'pass' })
		if (part === 'no-op') next.reconciliation!.changes[0]!.operation = 'unconfirmed'
		expect(validProcurementManagementReconciliation(next, 2)).toBe(false)
	})
	it('withdraws the confirmation control at expiry and never sends a stale consent', async () => {
		vi.useFakeTimers()
		const next = executable()
		vi.mocked(readProcurementManagement).mockResolvedValue(next.state)
		vi.mocked(previewProcurementManagement).mockResolvedValue(next)
		const w = view(); await choose(w)
		await w.get('[data-testid="management-prepare-reconcile"]').trigger('click'); await flushPromises()
		await w.get('[data-testid="management-reconcile-consent"]').setValue(true)
		await vi.advanceTimersByTimeAsync(31000)
		expect(w.find('[data-testid="management-apply-reconcile"]').exists()).toBe(false)
		expect(saveProcurementManagement).not.toHaveBeenCalled()
	})
	it.each(['failed', 'count-mismatch'] as const)('does not claim success after %s independent read-back', async scenario => {
		const next = executable(), saved = { ...next.state, current_owned: next.state.current_owned + 1 }
		vi.mocked(readProcurementManagement).mockResolvedValueOnce(next.state)
		if (scenario === 'failed') vi.mocked(readProcurementManagement).mockRejectedValueOnce(new Error('read failed'))
		else vi.mocked(readProcurementManagement).mockResolvedValueOnce(next.state)
		vi.mocked(previewProcurementManagement).mockResolvedValue(next)
		vi.mocked(saveProcurementManagement).mockResolvedValue(saved)
		const w = view(); await choose(w)
		await w.get('[data-testid="management-prepare-reconcile"]').trigger('click'); await flushPromises()
		await w.get('[data-testid="management-reconcile-consent"]').setValue(true)
		await w.get('[data-testid="management-apply-reconcile"]').trigger('click'); await flushPromises()
		expect(w.find('[data-testid="management-saved"]').exists()).toBe(false)
		expect(saveProcurementManagement).toHaveBeenCalledTimes(1)
	})
  it.each(['retain', 'restore', 'protected', 'unconfirmed'] as const)('validates the read-only %s conclusion without treating it as qualification', operation => {
    expect(validProcurementManagementReconciliation(reconciliationFixture(operation), 2)).toBe(true)
  })
  it.each([
    (v: ProcurementManagementPreview) => { Object.assign(v.reconciliation!, { can_apply: true }) },
    (v: ProcurementManagementPreview) => { Object.assign(v.reconciliation!, { dispatchable: true }) },
    (v: ProcurementManagementPreview) => { Object.assign(v.reconciliation!, { qualification: 'pass' }) },
    (v: ProcurementManagementPreview) => { Object.assign(v.reconciliation!.changes, { 0: null }) },
    (v: ProcurementManagementPreview) => { Object.assign(v.reconciliation!.changes[0]!, { operation: 'protected', reason: 'manual_membership' }) },
    (v: ProcurementManagementPreview) => { v.can_confirm = true },
    (v: ProcurementManagementPreview) => { v.fingerprint = 'a'.repeat(64) },
    (v: ProcurementManagementPreview) => { v.reconciliation!.changes[0]!.account_id = 100 },
    (v: ProcurementManagementPreview) => { v.reconciliation!.changes[0]!.checks.push(v.reconciliation!.changes[0]!.checks[0]!) },
    (v: ProcurementManagementPreview) => { v.reconciliation!.changes[0]!.checks = [] },
    (v: ProcurementManagementPreview) => { v.reconciliation!.changes[0]!.operation = 'restore' },
    (v: ProcurementManagementPreview) => { v.reconciliation!.changes[0]!.gate_state = 'unknown' },
    (v: ProcurementManagementPreview) => { v.state.scopes = [] },
    (v: ProcurementManagementPreview) => { v.read_completed_at = 'invalid' },
    (v: ProcurementManagementPreview) => { v.reconciliation!.changes[0]!.checks[0]!.reason = 'source_changed' },
    (v: ProcurementManagementPreview) => { v.reconciliation!.changes[0]!.checks[0]!.review!.source_observation!.revision++ }
  ])('rejects malformed, unbound or executable-looking response %#', mutate => {
    const value = reconciliationFixture(); mutate(value)
    expect(validProcurementManagementReconciliation(value, 2)).toBe(false)
  })
  it.each(['retain', 'restore', 'protected', 'unconfirmed'] as const)('shows %s without selecting a current member or exposing a write control', async operation => {
    const next = reconciliationFixture(operation)
    vi.mocked(readProcurementManagement).mockResolvedValue(next.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(next)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(previewProcurementManagement).toHaveBeenLastCalledWith(2, 'saved', expect.any(AbortSignal))
    expect(w.get('[data-testid="management-reconciliation-operation"]').text()).toContain(p + 'authorization.reconciliation.operations.' + operation)
    expect(w.get('[data-testid="management-reconciliation-count-' + operation + '"]').text()).toBe('1')
    expect(w.find('[data-testid="management-confirm"]').exists()).toBe(false)
    expect(saveProcurementManagement).not.toHaveBeenCalled()
  })
  it('removes old conclusions on failed recheck and recovers only from a new response', async () => {
    const next = reconciliationFixture()
    vi.mocked(readProcurementManagement).mockResolvedValue(next.state)
    vi.mocked(previewProcurementManagement).mockResolvedValueOnce(next).mockRejectedValueOnce({ status: 503 }).mockResolvedValueOnce(next)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-reconciliation"]').exists()).toBe(true)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-reconciliation"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-error"]').exists()).toBe(true)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    expect(w.find('[data-testid="management-reconciliation"]').exists()).toBe(true)
  })
  it('hides expired conclusions instead of retaining a green result', async () => {
    vi.useFakeTimers()
    const next = reconciliationFixture()
    vi.mocked(readProcurementManagement).mockResolvedValue(next.state)
    vi.mocked(previewProcurementManagement).mockResolvedValue(next)
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    await vi.advanceTimersByTimeAsync(31000)
    expect(w.find('[data-testid="management-reconciliation-operation"]').exists()).toBe(false)
    expect(w.find('[data-testid="management-reconciliation-expired"]').exists()).toBe(true)
  })
  it('ignores a late review when the selected product changes', async () => {
    const next = reconciliationFixture()
    vi.mocked(readProcurementManagement).mockResolvedValue(next.state)
    let resolve!: (v: ProcurementManagementPreview) => void
    vi.mocked(previewProcurementManagement).mockImplementationOnce(() => new Promise(r => { resolve = r }))
    const w = view(); await choose(w)
    await w.get('[data-testid="management-reconcile"]').trigger('click'); await flushPromises()
    await choose(w, 3); resolve(next); await flushPromises()
    expect(w.find('[data-testid="management-reconciliation"]').exists()).toBe(false)
  })
})
