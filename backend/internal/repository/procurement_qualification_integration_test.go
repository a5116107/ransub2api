//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func ProcurementQualificationTestFixture(t *testing.T, sourceGroups ...int64) (*sql.DB, *dbent.Client, *service.ProcurementPreviewCommand, *service.ChannelService, *atomic.Int64, int64) {
	t.Helper()
	ctx := t.Context()
	var sends atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			t.Errorf("expected POST /v1/responses, got %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get(service.APIKeyGroupHeader) != "42" {
			t.Error("expected request for fixed group 42")
		}
		sends.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":1600},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	plan, answer, fingerprintPlan, _ := procurementModelBehaviorFixtureAt(t, false, func(id int64) {
		credentials, err := json.Marshal(map[string]any{"base_url": upstream.URL, "header_override_enabled": true,
			"header_overrides": map[string]string{"X-Sub2API-Group-ID": "42"},
			"model_mapping":    map[string]string{"fixture-model": "gpt-6-astra", "alias-two": "gpt-6-astra", "gpt-6-astra": "gpt-6-astra", "gpt-6-sol": "gpt-6-sol"}})
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET credentials=credentials||$2::jsonb,rate_multiplier=0.02,concurrency=4 WHERE id=$1`, id, string(credentials))
		require.NoError(t, err)
	})
	scope := *answer.PelicanConfig.QualityMeasurement.Scope
	var at time.Time
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()-interval '1 second'`).Scan(&at))
	fresh := at.Add(time.Hour)
	entry := map[string]any{"model": scope.Model, "protocol": scope.Protocol, "service_tier": scope.ServiceTier, "reasoning_effort": scope.ReasoningEffort, "context": "all", "group_rate_applies": true,
		"price_reference": map[string]any{"version": 2, "currency": "USD", "unit": "per_1m_tokens_upper_bound_before_group_rate", "coverage": map[string]string{"context": "all", "cache_retention": "all", "extra_fees": "none"}, "components": map[string]string{"input": "0", "output": "0", "cache_read": "0", "cache_write": "0"}}}
	snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &fresh, Data: map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": "42", "resolved_rate_multiplier": .02, "peak_rate_enabled": false, "observed_at": at.Format(time.RFC3339Nano),
		"rate_applicability": map[string]any{"schema_version": 1, "source_version": "qualification-fixture", "observed_at": at, "expires_at": fresh, "entries": []any{entry}}}}
	raw, err := json.Marshal(map[string]any{service.UpstreamBillingProbeExtraKey: snapshot, service.UpstreamBillingProbeEnabledExtraKey: true, service.UpstreamBillingRateSyncEnabledExtraKey: true})
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET extra=COALESCE(extra,'{}')||$2::jsonb WHERE id=$1`, plan.AccountID, string(raw))
	require.NoError(t, err)
	var sourceGroup int64
	if len(sourceGroups) > 0 {
		sourceGroup = sourceGroups[0]
	} else {
		require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('qualification source','openai') RETURNING id`).Scan(&sourceGroup))
		t.Cleanup(func() {
			_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM groups WHERE id=$1`, sourceGroup)
		})
	}
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, plan.AccountID, sourceGroup)
	require.NoError(t, err)
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(integrationDB))
	mapping, err := repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "qualification-source", SiteName: "Qualification source", Platform: "openai", ExternalGroupID: "42", LocalGroupID: sourceGroup, AccountID: plan.AccountID, Confirm: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM procurement_supplier_sites WHERE id=$1`, mapping.SourceSiteID)
	})
	var policy domain.ProcurementPolicy
	require.NoError(t, json.Unmarshal([]byte(`{"version":10,"revision":1,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"current_answer","availability":"current_state","source_group_ids":[],"evidence_template":{"version":1,"code":"custom"},"text_cost":"required","model_behavior":"answer_fingerprint","cache":{"mode":"current_probe","min_token_hit_rate":0.8,"min_warm_rounds":2}}`), &policy))
	policy.SourceGroupIDs = []int64{sourceGroup}
	product := &service.Group{Name: fmt.Sprint("qualification product ", plan.AccountID), Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: .5, ProfitControlEnabled: true, ProcurementPolicy: &policy}
	require.NoError(t, NewGroupRepository(integrationEntClient, integrationDB).Create(ctx, product))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM groups WHERE id=$1`, product.ID)
	})
	plans := NewScheduledTestPlanRepository(integrationDB)
	due := at.Add(-time.Minute)
	cachePlan := runQualificationCacheProbe(t, plans, plan.AccountID, due, service.UpstreamCacheProbeInput{Model: scope.Model, PrefixBlocks: 16, IntervalsMS: []int{0, 0}, TimeoutSeconds: 10})
	require.EqualValues(t, 3, sends.Load())
	availabilityPlan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: plan.AccountID, ModelID: scope.Model, Enabled: true, CronExpression: "*/5 * * * *", MaxResults: 10, NextRunAt: &due,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", ModelID: scope.Model, ParallelCount: 1, Availability: &service.AvailabilityPolicy{ValidForSeconds: 3600}}})
	require.NoError(t, err)
	var observed time.Time
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&observed))
	lease := observed.Add(time.Minute)
	claimed, err := plans.ClaimPelican(ctx, availabilityPlan, observed, lease, observed.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, claimed)
	_, err = plans.ApplyAvailabilityOutcomes(ctx, availabilityPlan, lease, []service.AvailabilityModelOutcome{{ModelID: scope.Model, Probe: &service.AvailabilityProbeResult{Version: 1, Status: "pass", Reason: "completed_response", StartedAt: observed, FinishedAt: observed, AttemptCount: 1, Scope: &scope}}})
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE account_availability_states SET state=jsonb_set(state,'{decision_route_version}',to_jsonb($2::int)) WHERE plan_id=$1`, availabilityPlan.ID, service.QualityRouteEvidenceVersion)
	require.NoError(t, err)
	require.NoError(t, plans.FinishPelican(ctx, availabilityPlan.ID, lease, observed))
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model_pricing.json"), []byte(`{"gpt-6-astra":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025}}`), 0600))
	pricing := service.NewPricingService(&config.Config{Pricing: config.PricingConfig{DataDir: dir, UpdateIntervalHours: 24}}, nil)
	require.NoError(t, pricing.Initialize())
	t.Cleanup(pricing.Stop)
	channelService := service.NewChannelService(repo, NewGroupRepository(integrationEntClient, integrationDB), nil, pricing, nil)
	command := &service.ProcurementPreviewCommand{ProductGroupID: &product.ID, EvaluateCandidate: true, SourceMapping: &service.ProcurementSourceObservationSelection{ID: mapping.ID, Revision: mapping.Revision, GroupRevision: mapping.SourceGroupRevision, SiteRevision: mapping.SiteRevision}, Requests: []service.ProfitPreviewRequestScope{{AccountID: plan.AccountID, PublicModel: scope.Model, Scope: scope}}}
	var cacheResultID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT max(id) FROM scheduled_test_results WHERE plan_id=$1`, cachePlan.ID).Scan(&cacheResultID))
	cacheTx, err := integrationDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	cacheRead, cacheErr := readScheduledTestResultInTx(ctx, cacheTx, cachePlan.ID, cacheResultID)
	require.NoError(t, cacheTx.Rollback())
	require.NoError(t, cacheErr)
	t.Logf("cache route capture status=%s reason=%s", cacheRead.route.assessment.Status, cacheRead.route.assessment.Reason)
	if cacheRead.route.assessment.Reason == "invalid_route_evidence" {
		var capture service.QualityRouteEvidence
		var blob []byte
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT pelican_config->'_quality_observed_route' FROM scheduled_test_results WHERE id=$1`, cacheResultID).Scan(&blob))
		require.NoError(t, json.Unmarshal(blob, &capture))
		run := cacheRead.result.PelicanConfig.CacheProbeResult
		t.Logf("cache private binding matches=%v top-start=%s top-finish=%s run-start=%s run-finish=%s observed=%s", capture.MatchesResult(cacheRead.result), cacheRead.result.StartedAt.Format(time.RFC3339Nano), cacheRead.result.FinishedAt.Format(time.RFC3339Nano), run.StartedAt.Format(time.RFC3339Nano), run.FinishedAt.Format(time.RFC3339Nano), capture.ObservedAt.Format(time.RFC3339Nano))
	}
	return integrationDB, integrationEntClient, command, channelService, &sends, fingerprintPlan.ID
}

func runQualificationCacheProbe(t *testing.T, plans service.ScheduledTestPlanRepository, accountID int64, due time.Time, input service.UpstreamCacheProbeInput) *service.ScheduledTestPlan {
	t.Helper()
	ctx := t.Context()
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowPrivateHosts: true, AllowInsecureHTTP: true}}}
	cachePlan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: input.Model, Enabled: true, CronExpression: "*/30 * * * *", MaxResults: 10, NextRunAt: &due,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ModelID: input.Model, ParallelCount: 1, CacheProbeEvidenceValidForSeconds: 7200,
			CacheProbe: &input}})
	require.NoError(t, err)
	tester := service.NewAccountTestService(NewAccountRepository(integrationEntClient, integrationDB, nil), nil, nil, nil, nil, NewHTTPUpstream(cfg), cfg, nil)
	tester.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(NewMonitoringProbeBudgetRepository(integrationDB)))
	runner := service.NewScheduledTestRunnerService(plans, service.NewScheduledTestService(plans, NewScheduledTestResultRepository(integrationDB)), tester, nil, cfg)
	defer runner.Stop()
	require.True(t, runner.RunQuotaScheduledPlanForTesting(ctx, cachePlan))
	// Real socket measurements use the host clock, while stored evidence is
	// evaluated on PostgreSQL's clock. Wait for the actual observation rather
	// than rewriting its timestamps or weakening future-evidence rejection.
	var databaseNow, physicalFinished time.Time
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp(),max(finished_at) FROM scheduled_test_results WHERE plan_id=$1`, cachePlan.ID).Scan(&databaseNow, &physicalFinished))
	t.Logf("cache observation database lag=%s", physicalFinished.Sub(databaseNow))
	require.Eventually(t, func() bool {
		var now time.Time
		return integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now) == nil && !now.Before(physicalFinished)
	}, 10*time.Second, 50*time.Millisecond, "test database clock must reach the real socket measurement's finish time")
	return cachePlan
}

// DeclareProcurementFunctionQuoteForTest gives both capabilities the same price
// so a missing quote cannot mask borrowed evidence. Clean up after the subtest.
func DeclareProcurementFunctionQuoteForTest(t *testing.T, db *sql.DB, accountID int64) {
	t.Helper()
	var original []byte
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT extra#>'{upstream_billing_probe,data,rate_applicability}' FROM accounts WHERE id=$1`, accountID).Scan(&original))
	var rates map[string]any
	require.NoError(t, json.Unmarshal(original, &rates))
	entries := assertions.Type[[]any](t, rates["entries"])
	require.Len(t, entries, 1)
	text := assertions.Type[map[string]any](t, entries[0])
	function := maps.Clone(text)
	text["capability"], function["capability"] = "text", "client_function"
	rates["schema_version"], rates["entries"] = 4, []any{text, function}
	raw, err := json.Marshal(rates)
	require.NoError(t, err)
	const update = `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe,data,rate_applicability}',$2::jsonb) WHERE id=$1`
	_, err = db.ExecContext(t.Context(), update, accountID, string(raw))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), update, accountID, string(original))
		require.NoError(t, err)
	})
}

func TestProcurementClientFunctionCannotBorrowTextQualification(t *testing.T) {
	db, _, command, channels, sends, _ := ProcurementQualificationTestFixture(t)
	ctx := t.Context()
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(db))
	request := &command.Requests[0]
	text := request.Scope
	DeclareProcurementFunctionQuoteForTest(t, db, request.AccountID)
	// The base fixture's fingerprint uses a public alias. Add history for the
	// exact public name, so both previews must actually read the same result.
	_, fingerprint := addProcurementTextFingerprint(t, request.AccountID, request.PublicModel, &text, procurementFixtureRoute(t, request.AccountID))
	read := func() service.ProcurementScopeClassification {
		t.Helper()
		before := sends.Load()
		preview, err := repo.PreviewProcurementClassification(ctx, command, channels.ProcurementComponentPrice)
		require.NoError(t, err)
		require.Equal(t, before, sends.Load(), "preview must not probe the supplier")
		require.Len(t, preview.Results, 1)
		row := preview.Results[0]
		require.NotNil(t, row.SourceObservation)
		require.Equal(t, "matching", row.SourceObservation.State, "%+v", row.SourceObservation)
		require.NotNil(t, row.Product)
		require.NotNil(t, row.Product.ComponentPrice)
		require.Equal(t, "pass", row.Product.ComponentPrice.State, "%+v", row.Product.ComponentPrice)
		require.NotNil(t, row.ModelTrace)
		require.NotNil(t, row.ModelTrace.Validity)
		require.Equal(t, fingerprint.ID, row.ModelTrace.ResultID)
		require.Equal(t, "consistent", row.ModelTrace.Validity.State)
		require.NotNil(t, row.QualificationEvidence)
		require.NotNil(t, row.CacheProbe)
		require.NotNil(t, row.Quality)
		require.NotNil(t, row.Quality.ModelBehavior)
		require.Equal(t, "unknown", row.QualificationEvidence.ModelIdentity)
		require.False(t, row.QualificationEvidence.Dispatchable)
		return row
	}
	before := read()
	require.Equal(t, "qualified", before.Qualification, "%+v", before.QualificationEvidence)
	require.Equal(t, "matching", before.ModelTrace.ScopeStatus)
	require.Equal(t, "pass", before.Quality.ModelBehavior.Status)
	require.Equal(t, fingerprint.ID, before.Quality.ModelBehavior.FingerprintResultID)
	request.Scope.Version, request.Scope.Capability = 5, "client_function"
	withoutCache := read()
	require.Equal(t, "pending", withoutCache.Qualification)
	require.Equal(t, "not_observed", withoutCache.CacheProbe.Status)
	require.Contains(t, withoutCache.QualificationEvidence.UnmetGates, "cache")
	functionPlan := runQualificationCacheProbe(t, NewScheduledTestPlanRepository(db), request.AccountID, fingerprint.FinishedAt.Add(-time.Minute), service.UpstreamCacheProbeInput{
		Version: 3, Capability: "client_function", Model: request.PublicModel, PrefixBlocks: 16, IntervalsMS: []int{0, 0}, TimeoutSeconds: 10})
	require.EqualValues(t, 6, sends.Load())
	row := read()
	require.Equal(t, "matching", row.CacheProbe.ScopeStatus)
	require.Equal(t, functionPlan.ID, row.CacheProbe.PlanID)
	require.Equal(t, "pass", row.Product.Cache.State, "%+v", row.Product.Cache)
	require.NotNil(t, row.Product.Cache.Evidence)
	require.Equal(t, request.Scope, row.Product.Cache.Evidence.Scope)
	require.Equal(t, "different", row.ModelTrace.ScopeStatus)
	behavior := row.Quality.ModelBehavior
	require.Equal(t, "unknown", behavior.Status)
	require.Equal(t, "unknown", behavior.FingerprintState)
	require.Zero(t, behavior.FingerprintPlanID)
	require.Zero(t, behavior.FingerprintResultID)
	require.Equal(t, "unknown", behavior.AnswerState)
	require.Nil(t, behavior.ValidUntil)
	require.Zero(t, row.Quality.ConfirmedRules)
	require.NotNil(t, row.Availability)
	require.Equal(t, "availability_scope_unconfirmed", row.Availability.Reason)
	require.Zero(t, row.Availability.ConfirmedRules)
	require.Equal(t, "pending", row.Qualification, "%+v", row.QualificationEvidence)
	require.ElementsMatch(t, []string{"answer_quality", "availability", "model_behavior"}, row.QualificationEvidence.UnmetGates)
	require.Nil(t, row.QualificationEvidence.ValidUntil)
	request.Scope = text
	restored := read()
	require.Equal(t, "qualified", restored.Qualification)
	require.Equal(t, "matching", restored.ModelTrace.ScopeStatus)
	require.Equal(t, fingerprint.ID, restored.Quality.ModelBehavior.FingerprintResultID)
	require.Positive(t, restored.CacheProbe.ResultID)
	require.Equal(t, before.CacheProbe.ResultID, restored.CacheProbe.ResultID)
	var billed int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE account_id=$1`, request.AccountID).Scan(&billed))
	require.Zero(t, billed)
}

// All three fixtures have separate sockets and account IDs, but use the same
// synthetic upstream key. Reading impact must neither probe nor change members.
func TestSupplyAccountImpactSharedKeyAndSite(t *testing.T) {
	db, _, command, channels, sends, _ := ProcurementQualificationTestFixture(t)
	ctx := t.Context()
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(db))
	source, err := repo.GetProcurementSourceMapping(ctx, command.SourceMapping.ID)
	require.NoError(t, err)
	enableProcurementSourceDiscoveryFixture(t, repo, channels, command)
	_, _, second, _, sends2, _ := ProcurementQualificationTestFixture(t, source.LocalGroupID)
	_, _, third, _, sends3, _ := ProcurementQualificationTestFixture(t, source.LocalGroupID)
	require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
	model := []string{command.Requests[0].PublicModel}
	ids := []int64{command.Requests[0].AccountID, second.Requests[0].AccountID, third.Requests[0].AccountID}
	for n := 1; n <= len(ids); n++ {
		impact, err := channels.SupplyAccountImpact(ctx, ids[:n])
		require.NoError(t, err)
		require.Len(t, impact.Products, 1)
		p := impact.Products[0]
		require.Equal(t, 3, p.Enabled)
		require.Equal(t, 3-n, p.IfClosed)
		require.NotNil(t, p.Models)
		require.False(t, p.Models.Partial)
		switch n {
		case 1:
			require.Equal(t, model, p.Models.SharedKey)
			require.Empty(t, p.Models.SingleSite)
		case 2:
			require.Equal(t, model, p.Models.SingleSite)
			require.Empty(t, p.Models.SharedKey)
		case 3:
			require.Equal(t, model, p.Models.Last)
			require.Empty(t, p.Models.Reduced)
			require.Empty(t, p.Models.SingleSite)
			require.Empty(t, p.Models.SharedKey)
		}
		body, err := json.Marshal(p)
		require.NoError(t, err)
		for _, private := range []string{"qualification-source", "site_id", "pool", "mapping_id", "fingerprint", "private-route-fixture"} {
			require.NotContains(t, string(body), private)
		}
	}
	for _, total := range []*atomic.Int64{sends, sends2, sends3} {
		require.EqualValues(t, 3, total.Load())
	}
}

func TestProcurementApprovedSourceDiscoveryLifecycle(t *testing.T) {
	db, _, command, channels, sends, _ := ProcurementQualificationTestFixture(t)
	ctx, id := t.Context(), *command.ProductGroupID
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(db))
	source, err := repo.GetProcurementSourceMapping(ctx, command.SourceMapping.ID)
	require.NoError(t, err)
	state := enableProcurementSourceDiscoveryFixture(t, repo, channels, command)
	require.Equal(t, 4, state.Version)
	require.Equal(t, []int64{source.LocalGroupID}, state.ApprovedSourceGroupIDs)
	// A later registration updates registry revisions. Dynamic authority follows
	// the current registration, but exact-account v3 authority would not expand.
	_, _, second, _, secondSends, secondFingerprint := ProcurementQualificationTestFixture(t, source.LocalGroupID)
	secondID := second.Requests[0].AccountID
	exec := func(sql string, args ...any) {
		t.Helper()
		_, e := db.ExecContext(ctx, sql, args...)
		require.NoError(t, e)
	}
	tick := func() *service.ProcurementManagementState {
		t.Helper()
		require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
		s, e := repo.ReadProcurementManagement(ctx, id)
		require.NoError(t, e)
		return s
	}
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	require.Equal(t, 1, state.LastRun.Added)
	t.Run("switch preview compares the whole batch against the same saved uses", func(t *testing.T) {
		firstID := command.Requests[0].AccountID
		single, err := channels.SupplyAccountImpact(ctx, []int64{firstID})
		require.NoError(t, err)
		require.Len(t, single.Products, 1)
		require.NotNil(t, single.Products[0].Models)
		require.Equal(t, []string{command.Requests[0].PublicModel}, single.Products[0].Models.Reduced)
		require.Empty(t, single.Products[0].Models.Last)
		require.Equal(t, single.Products[0].Models.Reduced, single.Products[0].Models.SingleSite)
		both, err := channels.SupplyAccountImpact(ctx, []int64{secondID, firstID})
		require.NoError(t, err)
		require.Len(t, both.Products, 1)
		require.NotNil(t, both.Products[0].Models)
		require.Equal(t, []string{command.Requests[0].PublicModel}, both.Products[0].Models.Last)
		require.Empty(t, both.Products[0].Models.Reduced)
		require.False(t, both.Products[0].Models.Partial)
		groups := newGroupRepositoryWithSQL(integrationEntClient, db)
		stalled := false
		limited, err := groups.ReadSupplyAccountImpact(ctx, []int64{firstID}, func(budget context.Context, in service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
			stalled = true
			<-budget.Done()
			return channels.ProcurementComponentPrice(budget, in)
		})
		require.True(t, stalled)
		require.NoError(t, err)
		require.Equal(t, single.Switches, limited.Switches)
		require.Equal(t, single.Timers, limited.Timers)
		require.Len(t, limited.Products, 1)
		require.Nil(t, limited.Products[0].Models)
		require.Equal(t, 1, limited.Products[0].IfClosed)
	})
	// The same approved supply may serve two products, each with its own
	// price boundaries and ownership. One product's rejection cannot steal
	// or suspend the other product's links.
	enableProcurementSourceDiscoveryFixture(t, repo, channels, second)
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	sibling, err := repo.ReadProcurementManagement(ctx, *second.ProductGroupID)
	require.NoError(t, err)
	require.Equal(t, 2, sibling.CurrentOwned)
	exec(`UPDATE groups SET procurement_policy=jsonb_set(procurement_policy,'{max_rate}','"0.01"') WHERE id=$1`, *second.ProductGroupID)
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	sibling, err = repo.ReadProcurementManagement(ctx, *second.ProductGroupID)
	require.NoError(t, err)
	require.Zero(t, sibling.CurrentOwned)
	exec(`UPDATE groups SET procurement_policy=jsonb_set(procurement_policy,'{max_rate}','null') WHERE id=$1`, *second.ProductGroupID)
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	sibling, err = repo.ReadProcurementManagement(ctx, *second.ProductGroupID)
	require.NoError(t, err)
	require.Equal(t, 2, sibling.CurrentOwned)
	exec(`UPDATE groups SET procurement_policy=jsonb_set(procurement_policy,'{max_rate}','"0.01"') WHERE id=$1`, id)
	exec(`CREATE FUNCTION discovery_outbox_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture notification failure'; END $$`)
	exec(`CREATE TRIGGER discovery_outbox_failure BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION discovery_outbox_failure()`)
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS discovery_outbox_failure ON scheduler_outbox;DROP FUNCTION IF EXISTS discovery_outbox_failure()`)
	})
	require.Error(t, channels.ReconcileProcurementMemberships(ctx))
	failed, err := repo.ReadProcurementManagement(ctx, id)
	require.NoError(t, err)
	require.Equal(t, 2, failed.CurrentOwned)
	require.Equal(t, "failed", failed.LastRun.State)
	exec(`DROP TRIGGER discovery_outbox_failure ON scheduler_outbox;DROP FUNCTION discovery_outbox_failure()`)
	state = tick()
	require.Zero(t, state.CurrentOwned)
	require.Equal(t, 2, state.LastRun.Removed, "a new ratio must remove every owned account that no longer fits")
	exec(`UPDATE groups SET procurement_policy=jsonb_set(procurement_policy,'{max_rate}','null') WHERE id=$1`, id)
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	require.Equal(t, 2, state.LastRun.Added)
	require.Equal(t, 1, len(state.Scopes), "discovery does not mutate the saved model templates into an eligibility cache")
	var models string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT allowed_models::text FROM account_groups WHERE account_id=$1 AND group_id=$2`, secondID, id).Scan(&models))
	require.JSONEq(t, `["gpt-6-astra"]`, models)
	exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, secondID, source.LocalGroupID)
	state = tick()
	require.Equal(t, 1, state.CurrentOwned)
	require.Equal(t, 1, state.LastRun.Removed)
	exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, secondID, source.LocalGroupID)
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	require.Equal(t, 1, state.LastRun.Added)
	exec(`UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, secondFingerprint)
	state = tick()
	require.Equal(t, 1, state.CurrentOwned)
	require.Equal(t, 1, state.LastRun.Removed)
	exec(`UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, secondFingerprint)
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, secondID, id)
	exec(`UPDATE accounts SET schedulable=false WHERE id=$1`, secondID)
	state = tick()
	require.Equal(t, 1, state.CurrentOwned)
	require.Positive(t, state.LastRun.Protected)
	exec(`UPDATE accounts SET schedulable=true WHERE id=$1`, secondID)
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	exec(`UPDATE procurement_supplier_group_accounts SET enabled=false WHERE id=$1`, second.SourceMapping.ID)
	state = tick()
	require.Equal(t, 1, state.CurrentOwned)
	require.Equal(t, 1, state.LastRun.Removed)
	exec(`UPDATE procurement_supplier_group_accounts SET enabled=true WHERE id=$1`, second.SourceMapping.ID)
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	// Overflow is an explicit incomplete pass, never a truncated successful
	// inventory that silently drops or admits accounts.
	rows, err := db.QueryContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,status,schedulable)
	 SELECT 'bounded discovery '||n,'openai','apikey','{}','active',true FROM generate_series(1,100) n RETURNING id`)
	require.NoError(t, err)
	overflow := []int64{}
	for rows.Next() {
		var candidate int64
		require.NoError(t, rows.Scan(&candidate))
		overflow = append(overflow, candidate)
	}
	require.NoError(t, errors.Join(rows.Err(), rows.Close()))
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=ANY($1)`, pq.Array(overflow))
	})
	exec(`INSERT INTO account_groups(account_id,group_id) SELECT unnest($1::bigint[]),$2`, pq.Array(overflow), source.LocalGroupID)
	require.Error(t, channels.ReconcileProcurementMemberships(ctx))
	state, err = repo.ReadProcurementManagement(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "failed", state.LastRun.State)
	require.Equal(t, 2, state.CurrentOwned)
	exec(`DELETE FROM accounts WHERE id=ANY($1)`, pq.Array(overflow))
	state = tick()
	require.Equal(t, 2, state.CurrentOwned)
	// A newly approved group is not silently included in the frozen authority.
	var other int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('not frozen','openai') RETURNING id`).Scan(&other))
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), `DELETE FROM groups WHERE id=$1`, other) })
	exec(`UPDATE groups SET procurement_policy=jsonb_set(procurement_policy,'{source_group_ids}',jsonb_build_array($2::bigint,$3::bigint)) WHERE id=$1`, id, source.LocalGroupID, other)
	exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, secondID, source.LocalGroupID)
	exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, secondID, other)
	state = tick()
	require.Equal(t, 1, state.CurrentOwned)
	require.Equal(t, []int64{source.LocalGroupID}, state.ApprovedSourceGroupIDs)
	require.EqualValues(t, 3, sends.Load())
	require.EqualValues(t, 3, secondSends.Load())
	_, err = repo.SaveProcurementManagement(ctx, id, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: state.Revision})
	require.NoError(t, err)
	require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
	state, err = repo.ReadProcurementManagement(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "manual", state.Mode)
}

func TestProcurementApprovedSourceDiscoveryQuoteTransition(t *testing.T) {
	db, client, low, channels, sends, fingerprintPlan := ProcurementQualificationTestFixture(t)
	ctx := t.Context()
	accountID, lowID := low.Requests[0].AccountID, *low.ProductGroupID
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(db))
	cache := NewSchedulerCache(Issue594TestRedis())
	accounts := assertions.Type[*accountRepository](t, NewAccountRepository(client, db, cache))
	groups := NewGroupRepository(client, db)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}

	current, err := repo.ReadProcurementCatalog(ctx)
	require.NoError(t, err)
	bound := func(s string) *string { return &s }
	_, err = repo.SaveProcurementCatalog(ctx, &domain.ProcurementCatalog{Version: 1, Revision: current.Revision, Buckets: []domain.ProcurementBucket{
		{Code: "b1", Name: "B1", MinRate: bound("0.02"), MaxRate: bound("0.03")},
		{Code: "b2", Name: "B2", MinRate: bound("0.03"), MaxRate: bound("0.05")},
	}})
	require.NoError(t, err)
	t.Cleanup(func() {
		const key = service.ProcurementCatalogSettingKey
		if current.Revision == 0 {
			_, err := db.ExecContext(context.Background(), "DELETE FROM settings WHERE key=$1", key)
			require.NoError(t, err)
			return
		}
		before, err := json.Marshal(current)
		require.NoError(t, err)
		_, err = db.ExecContext(context.Background(), "UPDATE settings SET value=$2 WHERE key=$1", key, string(before))
		require.NoError(t, err)
	})

	exec("UPDATE groups SET procurement_policy=jsonb_set(procurement_policy,'{buckets}', '{\"codes\":[\"b1\"]}') WHERE id=$1", lowID)
	lowProduct, err := groups.GetByID(ctx, lowID)
	require.NoError(t, err)
	highPolicy := lowProduct.ProcurementPolicy.Clone()
	highPolicy.Buckets = &domain.ProcurementBuckets{Codes: []string{"b2"}}
	highProduct := &service.Group{Name: "qualification next bracket", Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 0.5, ProfitControlEnabled: true, ProcurementPolicy: highPolicy}
	require.NoError(t, groups.Create(ctx, highProduct))
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), "DELETE FROM groups WHERE id=$1", highProduct.ID)
		require.NoError(t, err)
	})
	high := *low
	high.ProductGroupID = &highProduct.ID

	load := func() *service.Account {
		t.Helper()
		account, err := accounts.GetByID(ctx, accountID)
		require.NoError(t, err)
		return account
	}
	baseline := service.BuildUpstreamBillingRateSnapshotItems([]service.Account{*load()})[0].Snapshot
	require.NotNil(t, baseline)
	snapshot := func(rate float64, scoped bool) *service.UpstreamBillingProbeSnapshot {
		t.Helper()
		var at time.Time
		require.NoError(t, db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&at))
		fresh := at.Add(time.Hour)
		// Use the original exact-model declaration and change only the quote
		// and its observation clock. A quote without that declaration is valid
		// billing evidence, but not permission to serve the model.
		quote := *baseline
		quote.Data = maps.Clone(baseline.Data)
		quote.Status, quote.LastAttemptAt = service.UpstreamBillingProbeStatusOK, at
		quote.ReceivedAt, quote.FreshUntil, quote.SyncedRateMultiplier = &at, &fresh, &rate
		quote.Data["resolved_rate_multiplier"], quote.Data["observed_at"] = rate, at.Format(time.RFC3339Nano)
		if scoped {
			declaration := maps.Clone(assertions.Type[map[string]any](t, baseline.Data["rate_applicability"]))
			declaration["observed_at"], declaration["expires_at"] = at, fresh
			quote.Data["rate_applicability"] = declaration
		} else {
			delete(quote.Data, "rate_applicability")
		}
		return &quote
	}
	write := func(account *service.Account, quote *service.UpstreamBillingProbeSnapshot) {
		t.Helper()
		require.NoError(t, accounts.UpdateUpstreamBillingProbeSnapshot(ctx, account, quote, quote.SyncedRateMultiplier, service.BillingGroupInfo{}))
	}
	check := func(cmd *service.ProcurementPreviewCommand, bucket string, qualification string) service.ProcurementScopeClassification {
		t.Helper()
		result, err := repo.PreviewProcurementClassification(ctx, cmd, channels.ProcurementComponentPrice)
		require.NoError(t, err)
		require.Len(t, result.Results, 1)
		row := result.Results[0]
		if bucket != "" {
			require.NotNil(t, row.Bucket)
			require.Equal(t, bucket, row.Bucket.Code)
		}
		require.Equal(t, qualification, row.Qualification, "classification=%s/%s, evidence=%+v", row.State, row.Reason, row.QualificationEvidence)
		return row
	}
	tick := func(owned, added, removed int) {
		t.Helper()
		require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
		state, err := repo.ReadProcurementManagement(ctx, lowID)
		require.NoError(t, err)
		require.Equal(t, owned, state.CurrentOwned)
		require.NotNil(t, state.LastRun)
		require.Equal(t, added, state.LastRun.Added)
		require.Equal(t, removed, state.LastRun.Removed)
		var members int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM account_groups WHERE account_id=$1 AND group_id=$2", accountID, lowID).Scan(&members))
		require.Equal(t, owned, members)
	}

	start := load()
	lowQuote := snapshot(.025, true)
	write(start, lowQuote)
	check(low, "b1", "qualified")
	check(&high, "b1", "blocked")
	require.Equal(t, 1, enableProcurementSourceDiscoveryFixture(t, repo, channels, low).CurrentOwned)

	lateProbe := load()
	lateQuote := snapshot(.025, true)
	write(load(), snapshot(.042, true))
	check(low, "b2", "blocked") // The price gate closes before the maintenance pass.
	require.ErrorIs(t, accounts.UpdateUpstreamBillingProbeSnapshot(ctx, lateProbe, lateQuote, lateQuote.SyncedRateMultiplier, service.BillingGroupInfo{}), service.ErrUpstreamBillingProbeIdentityChanged)
	cached, err := cache.GetAccount(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, cached)
	require.Equal(t, .042, cached.BillingRateMultiplier())
	require.Equal(t, .042, load().BillingRateMultiplier())
	tick(0, 0, 1)
	t.Log("0.025 -> 0.042: B1 blocked before maintenance and removed; late 0.025 rejected in PostgreSQL and Redis")

	exec("UPDATE scheduled_test_plans SET enabled=false WHERE id=$1", fingerprintPlan)
	require.Contains(t, check(&high, "b2", "pending").QualificationEvidence.UnmetGates, "model_behavior")
	exec("UPDATE scheduled_test_plans SET enabled=true WHERE id=$1", fingerprintPlan)
	check(&high, "b2", "qualified")

	write(load(), snapshot(.025, false))
	noScope, err := repo.PreviewProcurementClassification(ctx, low, channels.ProcurementComponentPrice)
	require.NoError(t, err)
	require.Len(t, noScope.Results, 1)
	require.NotEqual(t, "qualified", noScope.Results[0].Qualification)
	tick(0, 0, 0)
	write(load(), snapshot(.025, true))
	check(low, "b1", "qualified")
	tick(1, 1, 0)
	require.EqualValues(t, 3, sends.Load(), "price-only changes must reuse the independent cache observation")
	t.Log("0.042 -> 0.025: no readmission without the exact-model declaration; verified quote restored one B1 member")
}

func enableProcurementSourceDiscoveryFixture(t *testing.T, repo *channelRepository, channels *service.ChannelService, command *service.ProcurementPreviewCommand, discovery ...bool) *service.ProcurementManagementState {
	t.Helper()
	ctx, id, account := t.Context(), *command.ProductGroupID, command.Requests[0].AccountID
	source, err := repo.GetProcurementSourceMapping(ctx, command.SourceMapping.ID)
	require.NoError(t, err)
	selection := service.ProcurementMembershipScopeSelection{SourceMapping: service.ProcurementSourceObservationSelection{ID: source.ID, Revision: source.Revision, GroupRevision: source.SourceGroupRevision, SiteRevision: source.SiteRevision}, Request: command.Requests[0]}
	_, err = repo.db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, account, id)
	require.NoError(t, err)
	p, err := repo.PreviewProcurementManagement(ctx, id, []int64{account}, service.ProcurementManagementEvidence{Scopes: []service.ProcurementMembershipScopeSelection{selection}, Pricing: channels.ProcurementComponentPrice})
	require.NoError(t, err)
	_, err = repo.SaveProcurementManagement(ctx, id, &service.ProcurementManagementCommand{Version: 2, Mode: "review", ExpectedRevision: p.State.Revision, AccountIDs: []int64{account}, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint, Scopes: p.Scopes}, channels.ProcurementComponentPrice)
	require.NoError(t, err)
	discover := len(discovery) == 0 || discovery[0]
	expanded := discover && len(discovery) == 2 && discovery[1]
	p, err = repo.PreviewProcurementManagement(ctx, id, nil, service.ProcurementManagementEvidence{ExpandedSources: expanded, PrepareAuto: true, DiscoverSources: discover, Pricing: channels.ProcurementComponentPrice})
	require.NoError(t, err)
	version, preview := 4, 5
	if discover {
		version, preview = 5, 6
		if expanded {
			version, preview = 6, 7
		}
	}
	require.Equal(t, preview, p.Version)
	state, err := repo.SaveProcurementManagement(ctx, id, &service.ProcurementManagementCommand{Version: version, Mode: "auto", DiscoverSources: discover, ExpectedRevision: p.State.Revision, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint}, channels.ProcurementComponentPrice)
	require.NoError(t, err)
	return state
}

func TestProcurementExpandedSourceDiscovery(t *testing.T) {
	db, _, command, channels, sends, _ := ProcurementQualificationTestFixture(t)
	ctx, product := t.Context(), *command.ProductGroupID
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(db))
	source, err := repo.GetProcurementSourceMapping(ctx, command.SourceMapping.ID)
	require.NoError(t, err)
	var added []int64
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=ANY($1)`, pq.Array(added))
	})
	add := func(n int) {
		t.Helper()
		rows, e := db.QueryContext(ctx, `WITH added AS (
 INSERT INTO accounts(name,platform,type,credentials,status,schedulable)
 SELECT 'expanded pending '||n,'openai','apikey','{}','active',true FROM generate_series(1,$1::int) n RETURNING id
 ), bindings AS (INSERT INTO account_groups(account_id,group_id) SELECT id,$2 FROM added)
 INSERT INTO procurement_supplier_group_accounts(source_group_id,site_id,platform,account_id,route_fingerprint)
 SELECT $3,$4,'openai',id,decode(repeat('00',32),'hex') FROM added RETURNING account_id`, n, source.LocalGroupID, source.SourceGroupID, source.SourceSiteID)
		require.NoError(t, e)
		for rows.Next() {
			var id int64
			require.NoError(t, rows.Scan(&id))
			added = append(added, id)
		}
		require.NoError(t, errors.Join(rows.Err(), rows.Close()))
	}
	add(99)
	_, _, last, _, lastSends, _ := ProcurementQualificationTestFixture(t, source.LocalGroupID)
	state := enableProcurementSourceDiscoveryFixture(t, repo, channels, command, true, true)
	require.Equal(t, 5, state.Version)
	secondState := enableProcurementSourceDiscoveryFixture(t, repo, channels, last, true, true)
	require.Equal(t, 5, secondState.Version)
	tick := func(pending int) *service.ProcurementManagementState {
		t.Helper()
		start := time.Now()
		require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
		result, e := repo.ReadProcurementManagement(ctx, product)
		require.NoError(t, e)
		require.NotNil(t, result.LastRun)
		require.Equal(t, "applied", result.LastRun.State)
		require.Equal(t, pending, result.LastRun.Pending)
		require.Equal(t, 2, result.CurrentOwned)
		t.Logf("expanded accounts=%d elapsed=%s", pending+2, time.Since(start))
		return result
	}
	tick(99)
	secondState, err = repo.ReadProcurementManagement(ctx, *last.ProductGroupID)
	require.NoError(t, err)
	require.Equal(t, 2, secondState.CurrentOwned, "one approved source can independently supply both expanded products")
	require.Equal(t, 99, secondState.LastRun.Pending)
	_, err = repo.SaveProcurementManagement(ctx, *last.ProductGroupID, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: secondState.Revision})
	require.NoError(t, err)
	const memberSnapshot = `SELECT jsonb_agg(jsonb_build_array(account_id,ctid::text,xmin::text,ownership,allowed_models,priority) ORDER BY account_id)::text FROM account_groups WHERE group_id=$1`
	var otherBefore string
	require.NoError(t, db.QueryRowContext(ctx, memberSnapshot, *last.ProductGroupID).Scan(&otherBefore))
	var admitted int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups WHERE group_id=$1 AND account_id=$2`, product, last.Requests[0].AccountID).Scan(&admitted))
	require.Equal(t, 1, admitted, "the qualified account after the old 100-account boundary is not truncated")
	_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE group_id=$1 AND account_id=$2`, product, last.Requests[0].AccountID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE FUNCTION expanded_source_outbox_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'expanded source outbox failure'; END $$;
 CREATE TRIGGER expanded_source_outbox_fail BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION expanded_source_outbox_fail()`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS expanded_source_outbox_fail ON scheduler_outbox; DROP FUNCTION IF EXISTS expanded_source_outbox_fail()`)
	})
	require.Error(t, channels.ReconcileProcurementMemberships(ctx))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups WHERE group_id=$1 AND account_id=$2`, product, last.Requests[0].AccountID).Scan(&admitted))
	require.Zero(t, admitted, "the membership insert rolls back with its notification")
	_, err = db.ExecContext(ctx, `DROP TRIGGER expanded_source_outbox_fail ON scheduler_outbox; DROP FUNCTION expanded_source_outbox_fail()`)
	require.NoError(t, err)
	tick(99)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, command.Requests[0].AccountID)
	require.NoError(t, err)
	require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
	state, err = repo.ReadProcurementManagement(ctx, product)
	require.NoError(t, err)
	require.Equal(t, 2, state.CurrentOwned, "manual protection preserves the binding without overriding the administrator")
	require.Equal(t, 1, state.LastRun.Protected)
	var schedulable bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT schedulable FROM accounts WHERE id=$1`, command.Requests[0].AccountID).Scan(&schedulable))
	require.False(t, schedulable, "automatic maintenance never re-enables a manually paused account")
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, command.Requests[0].AccountID)
	require.NoError(t, err)
	tick(99)
	add(899)
	state = tick(998)
	if path := os.Getenv("SUB2API_TEST_EXPANDED_SOURCE_PREVIEW"); path != "" {
		view, e := repo.PreviewProcurementManagement(ctx, product, nil, service.ProcurementManagementEvidence{ReviewSaved: true, Pricing: channels.ProcurementComponentPrice})
		require.NoError(t, e)
		require.Len(t, view.Memberships, 1000)
		require.Len(t, view.Scopes, 1000)
		raw, e := json.Marshal(view)
		require.NoError(t, e)
		for _, secret := range []string{"cache-probe-private", "_quality_observed_route", "measurement_hash"} {
			require.NotContains(t, string(raw), secret)
		}
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
	var before string
	const members = memberSnapshot
	require.NoError(t, db.QueryRowContext(ctx, members, product).Scan(&before))
	var authority string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT procurement_management::text FROM groups WHERE id=$1`, product).Scan(&authority))
	second := state.Scopes[0]
	second.Request.PublicModel, second.Request.Scope.Model = "another-text-model", "another-text-model"
	extra, err := json.Marshal(second)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE groups SET procurement_management=jsonb_set(procurement_management,'{scopes}',(procurement_management->'scopes')||jsonb_build_array($2::jsonb)) WHERE id=$1`, product, string(extra))
	require.NoError(t, err)
	require.Error(t, channels.ReconcileProcurementMemberships(ctx), "the account-by-template product has its own bound")
	var after string
	require.NoError(t, db.QueryRowContext(ctx, members, product).Scan(&after))
	require.Equal(t, before, after)
	_, err = db.ExecContext(ctx, `UPDATE groups SET procurement_management=$2::jsonb WHERE id=$1`, product, authority)
	require.NoError(t, err)
	add(1)
	require.Error(t, channels.ReconcileProcurementMemberships(ctx), "1001 accounts must not cause a partial commit")
	require.NoError(t, db.QueryRowContext(ctx, members, product).Scan(&after))
	require.Equal(t, before, after)
	state, err = repo.ReadProcurementManagement(ctx, product)
	require.NoError(t, err)
	require.Equal(t, "failed", state.LastRun.State)
	require.Equal(t, 2, state.CurrentOwned)
	var otherAfter string
	require.NoError(t, db.QueryRowContext(ctx, memberSnapshot, *last.ProductGroupID).Scan(&otherAfter))
	require.Equal(t, otherBefore, otherAfter, "capacity failures and recovery never rewrite another product's retained bindings")
	require.EqualValues(t, 3, sends.Load())
	require.EqualValues(t, 3, lastSends.Load(), "membership maintenance sends no new probes")
	_, err = repo.SaveProcurementManagement(ctx, product, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: state.Revision})
	require.NoError(t, err)
	require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
}

func TestProcurementApprovedSourcesDoNotExpandSavedAccounts(t *testing.T) {
	db, _, command, channels, _, _ := ProcurementQualificationTestFixture(t)
	ctx := t.Context()
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(db))
	source, err := repo.GetProcurementSourceMapping(ctx, command.SourceMapping.ID)
	require.NoError(t, err)
	state := enableProcurementSourceDiscoveryFixture(t, repo, channels, command, false)
	require.Equal(t, 3, state.Version)
	require.Nil(t, state.ApprovedSourceGroupIDs)
	_, _, second, _, _, _ := ProcurementQualificationTestFixture(t, source.LocalGroupID)
	require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
	var found int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups WHERE account_id=$1 AND group_id=$2`, second.Requests[0].AccountID, *command.ProductGroupID).Scan(&found))
	require.Zero(t, found, "legacy saved-account authorization must not discover a newly approved account")
	state, err = repo.ReadProcurementManagement(ctx, *command.ProductGroupID)
	require.NoError(t, err)
	require.Equal(t, 3, state.Version)
	require.Nil(t, state.ApprovedSourceGroupIDs)
	require.Len(t, state.Scopes, 1)
}

func TestProcurementAutomaticMembershipModelLocalRetention(t *testing.T) {
	for _, mode := range []string{"saved_accounts", "approved_sources"} {
		for _, scenario := range []string{"one_model_unknown", "one_model_denied", "same_model_scope_unknown", "all_unknown", "missing_link", "manual_link", "other_revision", "manual_stop"} {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				db, _, command, channels, sends, _ := ProcurementQualificationTestFixture(t)
				ctx, id, account := t.Context(), *command.ProductGroupID, command.Requests[0].AccountID
				repo := assertions.Type[*channelRepository](t, NewChannelRepository(db))
				state := enableProcurementSourceDiscoveryFixture(t, repo, channels, command, mode == "approved_sources")
				// Persist a previously authorized second model whose current
				// evidence is now absent. Registration is not qualification.
				second := state.Scopes[0]
				second.Request.PublicModel = "gpt-6-sol"
				second.Request.Scope.Model = "gpt-6-sol"
				if scenario == "same_model_scope_unknown" {
					second = state.Scopes[0]
					second.Request.Scope.ReasoningEffort = "high"
				}
				scopes := append(state.Scopes, second)
				if scenario == "all_unknown" {
					scopes[0].Request.Scope.ReasoningEffort = "high"
				}
				raw, err := json.Marshal(scopes)
				require.NoError(t, err)
				exec := func(sql string, args ...any) {
					t.Helper()
					_, e := db.ExecContext(ctx, sql, args...)
					require.NoError(t, e)
				}
				exec(`UPDATE groups SET procurement_management=jsonb_set(procurement_management,'{scopes}',$2::jsonb) WHERE id=$1`, id, string(raw))
				exec(`UPDATE account_groups SET allowed_models='["gpt-6-astra","gpt-6-sol"]',priority=23 WHERE account_id=$1 AND group_id=$2`, account, id)
				if scenario == "one_model_denied" {
					exec(`UPDATE groups SET model_allowlist='{"enabled":true,"models":["gpt-6-astra"]}' WHERE id=$1`, id)
				}
				if scenario == "missing_link" {
					exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, account, id)
				}
				if scenario == "manual_link" {
					exec(`UPDATE account_groups SET ownership=NULL WHERE account_id=$1 AND group_id=$2`, account, id)
				}
				if scenario == "other_revision" {
					exec(`UPDATE account_groups SET ownership='{"version":1,"kind":"procurement","revision":1}' WHERE account_id=$1 AND group_id=$2`, account, id)
				}
				if scenario == "manual_stop" {
					exec(`UPDATE accounts SET schedulable=false WHERE id=$1`, account)
				}
				var before string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(ag),ctid::text,xmin::text))::text,'[]') FROM account_groups ag WHERE account_id=$1 AND group_id=$2`, account, id).Scan(&before))
				var cache *schedulerCache
				if scenario == "one_model_unknown" || scenario == "one_model_denied" {
					cache = assertions.Type[*schedulerCache](t, NewSchedulerCache(Issue594TestRedis()))
					cfg := &config.Config{RunMode: config.RunModeStandard}
					cfg.Gateway.Scheduling.OutboxPollIntervalSeconds = 1
					cfg.Gateway.Scheduling.FullRebuildIntervalSeconds = 0
					snapshot := service.NewSchedulerSnapshotService(cache, NewSchedulerOutboxRepository(db), NewAccountRepository(integrationEntClient, db, nil), NewGroupRepository(integrationEntClient, db), cfg)
					snapshot.Start()
					t.Cleanup(snapshot.Stop)
					require.Eventually(t, func() bool {
						current, e := cache.GetAccount(ctx, account)
						return e == nil && current != nil && current.IsModelAllowedInGroup(&id, "gpt-6-astra") && current.IsModelAllowedInGroup(&id, "gpt-6-sol")
					}, 5*time.Second, 50*time.Millisecond, "the real Redis scheduler snapshot must contain the existing multi-model member")
				}
				preview, err := repo.PreviewProcurementManagement(ctx, id, nil, service.ProcurementManagementEvidence{ReviewSaved: true, Pricing: channels.ProcurementComponentPrice})
				require.NoError(t, err)
				change := preview.Reconciliation.Changes[0]
				switch scenario {
				case "one_model_unknown", "one_model_denied":
					require.Equal(t, "retain", change.Operation, "a bad model must not remove another qualified model's existing link")
					require.Equal(t, "partial", change.GateState)
					require.Equal(t, "model_partial_qualified", change.Reason)
					require.Empty(t, change.RestoreAllowedModels)
				case "same_model_scope_unknown", "all_unknown":
					require.Equal(t, "withdraw", change.Operation)
				case "missing_link":
					require.Equal(t, "unconfirmed", change.Operation)
				default:
					require.Equal(t, "protected", change.Operation)
				}
				require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
				state, err = repo.ReadProcurementManagement(ctx, id)
				require.NoError(t, err)
				require.NotNil(t, state.LastRun)
				if scenario == "one_model_unknown" || scenario == "one_model_denied" {
					require.Equal(t, 1, state.CurrentOwned)
					require.Equal(t, 1, state.LastRun.Pending)
					require.Zero(t, state.LastRun.Added+state.LastRun.Removed+state.LastRun.Narrowed)
					current, err := cache.GetAccount(ctx, account)
					require.NoError(t, err)
					require.NotNil(t, current)
					require.True(t, current.IsModelAllowedInGroup(&id, "gpt-6-astra"), "partial maintenance must not evict the healthy model from the scheduler cache")
					good := *command
					good.Requests = []service.ProfitPreviewRequestScope{scopes[0].Request}
					goodView, err := repo.PreviewProcurementClassification(ctx, &good, channels.ProcurementComponentPrice)
					require.NoError(t, err)
					require.Equal(t, "qualified", goodView.Results[0].Qualification)
					bad := *command
					bad.Requests = []service.ProfitPreviewRequestScope{second.Request}
					badView, err := repo.PreviewProcurementClassification(ctx, &bad, channels.ProcurementComponentPrice)
					require.NoError(t, err)
					require.NotEqual(t, "qualified", badView.Results[0].Qualification)
				}
				if scenario == "same_model_scope_unknown" || scenario == "all_unknown" {
					require.Zero(t, state.CurrentOwned)
					require.Equal(t, 1, state.LastRun.Removed)
				} else {
					var after string
					require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(ag),ctid::text,xmin::text))::text,'[]') FROM account_groups ag WHERE account_id=$1 AND group_id=$2`, account, id).Scan(&after))
					require.Equal(t, before, after, "partial retention must not rewrite model limits, priority, ownership or edge identity")
				}
				require.EqualValues(t, 3, sends.Load())
				if path := os.Getenv("SUB2API_TEST_MODEL_LOCAL_PREVIEW"); path != "" && scenario == "one_model_unknown" && mode == "saved_accounts" {
					raw, err = json.Marshal(map[string]any{"preview": preview, "state": state})
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(path, raw, 0600))
				}
			})
		}
	}
}

func TestProcurementAutomaticPreviewStableAuthority(t *testing.T) {
	db, _, command, channels, sends, _ := ProcurementQualificationTestFixture(t)
	ctx, id, account := t.Context(), *command.ProductGroupID, command.Requests[0].AccountID
	_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, id)
	require.NoError(t, err)
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(db))
	input := service.ProcurementManagementEvidence{Scopes: []service.ProcurementMembershipScopeSelection{{SourceMapping: *command.SourceMapping, Request: command.Requests[0]}}, Pricing: channels.ProcurementComponentPrice}
	p, err := repo.PreviewProcurementManagement(ctx, id, []int64{account}, input)
	require.NoError(t, err)
	_, err = repo.SaveProcurementManagement(ctx, id, &service.ProcurementManagementCommand{Version: 2, Mode: "review", ExpectedRevision: p.State.Revision, AccountIDs: []int64{account}, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint, Scopes: p.Scopes}, channels.ProcurementComponentPrice)
	require.NoError(t, err)
	approval, err := repo.PreviewProcurementManagement(ctx, id, nil, service.ProcurementManagementEvidence{PrepareAuto: true, Pricing: channels.ProcurementComponentPrice})
	require.NoError(t, err)
	for i := 0; i < 25; i++ {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		require.NoError(t, err)
		next, readErr := buildProcurementManagementPreview(ctx, tx, id, nil, approval.ObservedAt, service.ProcurementManagementEvidence{PrepareAuto: true, Pricing: channels.ProcurementComponentPrice})
		require.NoError(t, tx.Rollback())
		require.NoError(t, readErr)
		require.Equal(t, approval.Fingerprint, next.Fingerprint, "unchanged saved evidence must not acquire a different confirmation fingerprint on read %d", i)
	}
	// A read may finish after the evidence deadline even though it began in
	// time. Keep this a valid expired preview, not a malformed confirmation.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	require.NoError(t, err)
	expired, readErr := buildProcurementManagementPreview(ctx, tx, id, nil, approval.ObservedAt.Add(-time.Minute), service.ProcurementManagementEvidence{PrepareAuto: true, Pricing: channels.ProcurementComponentPrice})
	require.NoError(t, tx.Rollback())
	require.NoError(t, readErr)
	require.Equal(t, 5, expired.Version)
	require.False(t, expired.CanConfirm)
	require.Empty(t, expired.Fingerprint, "expired activation previews must not retain a confirmation fingerprint")
	require.EqualValues(t, 3, sends.Load())
}
