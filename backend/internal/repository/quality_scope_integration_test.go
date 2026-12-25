//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/modeltrace"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func procurementModelBehaviorFixture(t *testing.T, native ...bool) (*service.ScheduledTestPlan, *service.ScheduledTestResult, *service.ScheduledTestPlan, *service.ScheduledTestResult) {
	return procurementModelBehaviorFixtureAt(t, len(native) > 0 && native[0], nil)
}

func TestProcurementGeminiBehaviorEvidenceReadContract(t *testing.T) {
	plan, sample := procurementQualityFixture(t)
	ctx := t.Context()
	_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET platform='gemini',credentials=credentials||'{"model_mapping":{"fixture-model":"gemini-3-pro-preview"}}'::jsonb WHERE id=$1`, plan.AccountID)
	require.NoError(t, err)
	scope := sample.PelicanConfig.QualityMeasurement.Scope
	scope.Version, scope.Protocol, scope.Model, scope.Stream = 2, "gemini_http", "gemini-3-pro-preview", true
	scope.ProtocolOptions = fmt.Sprintf("%x", sha256.Sum256([]byte(`{"path":"/v1beta/models/","query":"alt=sse"}`)))
	sample.PelicanConfig.AvailabilityResult.Scope = scope
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	route, routeErr := accountRouteFingerprint(ctx, tx, plan.AccountID, false)
	require.NoError(t, tx.Rollback())
	require.NoError(t, routeErr)
	sample.QualityRouteEvidence.Version, sample.QualityRouteEvidence.Fingerprint = service.QualityRouteEvidenceVersion, hex.EncodeToString(route[:])
	saveProcurementQualityRound(t, plan, sample)
	accounts := NewAccountRepository(integrationEntClient, integrationDB, nil)
	account, err := accounts.GetByID(ctx, plan.AccountID)
	require.NoError(t, err)
	reader := assertions.Type[*groupRepository](t, NewGroupRepository(integrationEntClient, integrationDB))
	read := func() *service.QualityScopeEvidence {
		t.Helper()
		out, e := reader.ReadModelBehaviorScopeEvidence(ctx, account, *scope)
		require.NoError(t, e)
		require.Equal(t, "unknown", out.ModelIdentity)
		require.NotNil(t, out.ModelBehavior)
		require.Equal(t, "unknown", out.ModelBehavior.Status, "a graded answer without a Gemini reference is not complete behavioral eligibility")
		require.Nil(t, out.ModelBehavior.ValidUntil)
		return out
	}
	legacy, err := reader.ReadQualityScopeEvidence(ctx, account, *scope)
	require.NoError(t, err)
	require.Equal(t, "scope_unconfirmed", legacy.Reason, "legacy products retain the old protocol boundary")
	current := read()
	require.Equal(t, "pass", current.Status, "the opted-in reader consumes the native answer independently")
	require.Equal(t, "fingerprint_not_confirmed", current.ModelBehavior.Reason)
	for _, name := range []string{"stream", "options", "model", "thinking"} {
		t.Run(name, func(t *testing.T) {
			other := *scope
			switch name {
			case "stream":
				other.Stream = false
			case "options":
				other.ProtocolOptions = strings.Repeat("b", 64)
			case "model":
				other.Model = "gemini-3-flash-preview"
			case "thinking":
				other.ThinkingMode, other.ReasoningEffort = "level", "high"
			}
			out, e := reader.ReadModelBehaviorScopeEvidence(ctx, account, other)
			require.NoError(t, e)
			require.NotEqual(t, "pass", out.Status)
			require.Equal(t, "unknown", out.ModelBehavior.Status)
		})
	}
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	require.Equal(t, "unknown", read().Status)
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	require.Equal(t, "pass", read().Status)
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"changed-native-key"') WHERE id=$1`, account.ID)
	require.NoError(t, err)
	account, err = accounts.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "unknown", read().Status, "a new key cannot inherit the earlier route's answer")
}

func procurementModelBehaviorFixtureAt(t *testing.T, native bool, prepare func(int64), speeds ...string) (*service.ScheduledTestPlan, *service.ScheduledTestResult, *service.ScheduledTestPlan, *service.ScheduledTestResult) {
	t.Helper()
	answerPlan, answer := procurementQualityFixture(t)
	wire := "gpt-6-astra"
	if native {
		wire = "claude-sonnet-4-6"
		_, err := integrationDB.ExecContext(t.Context(), `UPDATE accounts SET platform='anthropic' WHERE id=$1`, answerPlan.AccountID)
		require.NoError(t, err)
	}
	mapping, err := json.Marshal(map[string]any{"model_mapping": map[string]string{"fixture-model": wire, "alias-two": wire}})
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE accounts SET credentials=credentials||$2::jsonb WHERE id=$1`, answerPlan.AccountID, string(mapping))
	require.NoError(t, err)
	if prepare != nil {
		prepare(answerPlan.AccountID)
	}
	scope := answer.PelicanConfig.QualityMeasurement.Scope
	scope.Model, scope.Stream = wire, true
	if native {
		scope.Protocol, scope.ThinkingMode, scope.ReasoningEffort = "messages_http", "adaptive", "high"
		scope.ProtocolOptions = fmt.Sprintf("%x", sha256.Sum256([]byte("beta=true\x002023-06-01\x00")))
		if len(speeds) > 0 && speeds[0] != "" {
			scope.Speed, scope.Version = speeds[0], 6
			answerPlan.PelicanConfig.MessagesSpeed, answer.PelicanConfig.MessagesSpeed = speeds[0], speeds[0]
			values := []any{1, answer.PelicanConfig.Quality, answer.PelicanConfig.ModelIDs, answer.PelicanConfig.ParallelCount, speeds[0]}
			raw, e := json.Marshal(values)
			require.NoError(t, e)
			answer.PelicanConfig.QualityMeasurement.PolicyHash = fmt.Sprintf("%x", sha256.Sum256(raw))
			_, e = integrationDB.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{messages_speed}',to_jsonb($2::text)) WHERE id=$1`, answerPlan.ID, speeds[0])
			require.NoError(t, e)
		}
	}
	answer.QualityRouteEvidence.Fingerprint = procurementFixtureRoute(t, answerPlan.AccountID)
	answer.QualityRouteEvidence.Version = service.QualityRouteEvidenceVersion
	saveProcurementQualityRound(t, answerPlan, answer)
	plan, result := addProcurementTextFingerprint(t, answerPlan.AccountID, answerPlan.ModelID, scope, answer.QualityRouteEvidence.Fingerprint)
	return answerPlan, answer, plan, result
}

func procurementFixtureRoute(t *testing.T, accountID int64) string {
	t.Helper()
	tx, err := integrationDB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	route, err := accountRouteFingerprint(t.Context(), tx, accountID, false)
	require.NoError(t, tx.Rollback())
	require.NoError(t, err)
	return hex.EncodeToString(route[:])
}

func addProcurementTextFingerprint(t *testing.T, accountID int64, model string, scope *service.AvailabilityRequestScope, route string) (*service.ScheduledTestPlan, *service.ScheduledTestResult) {
	t.Helper()
	protocol := strings.TrimSuffix(scope.Protocol, "_http")
	cfg := &service.PelicanTestConfig{QuestionKind: service.ModelTraceQuestionKind, ModelID: model, ParallelCount: 1, ReasoningEffort: "unspecified", ModelTrace: &service.ModelTraceProbeSettings{Version: 1, EvidenceValidForSeconds: 3600}}
	if protocol == "messages" {
		cfg.ReasoningEffort = scope.ReasoningEffort
		cfg.MessagesSpeed = scope.Speed
	}
	plan, err := NewScheduledTestPlanRepository(integrationDB).Create(t.Context(), &service.ScheduledTestPlan{AccountID: accountID, ModelID: cfg.ModelID, Enabled: true, CronExpression: "0 * * * *", MaxResults: 20, PelicanConfig: cfg})
	require.NoError(t, err)
	bank, err := modeltrace.BankMetadata()
	require.NoError(t, err)
	challenges, err := modeltrace.Challenges()
	require.NoError(t, err)
	var observed time.Time
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT clock_timestamp()`).Scan(&observed))
	finished := observed
	run := &service.ModelTraceResult{RequestedModel: cfg.ModelID, ReasoningEffort: cfg.ReasoningEffort, Bank: bank, Scope: scope, Status: "complete", CreatedAt: observed, ObservedAt: &observed, FinishedAt: &finished, RuleVersion: &plan.UpdatedAt, ValidForSeconds: 3600,
		Analysis:   &modeltrace.Analysis{Algorithm: modeltrace.Algorithm, Decision: "accept", Prediction: scope.Model, UsedOutputs: 3},
		Assessment: &service.ModelTraceAssessment{Version: 1, State: "unconfirmed", Reason: "fingerprint_reference_only", MappedModel: scope.Model, CandidateAlignment: "matching", LibraryCoverage: "covered", RouteContinuity: "configuration_consistent", Identity: "unknown"}}
	for _, challenge := range challenges {
		challenge.Prompt = ""
		sample := service.ModelTraceSample{Challenge: challenge, Scope: scope, MappedModel: scope.Model, Accepted: true, ParsedNumbers: challenge.ExpectedCount, MinimumNumbers: modeltrace.MinimumNumbers(challenge.ExpectedCount), StartedAt: observed}
		// The environment type is deliberately private to the native sampler.
		// Deserialize the same stored projection for this isolated SQL fixture.
		env, encodeErr := json.Marshal(map[string]any{"environment": map[string]any{"protocol": protocol, "system_prompt": "none"}})
		require.NoError(t, encodeErr)
		require.NoError(t, json.Unmarshal(env, &sample))
		run.Samples = append(run.Samples, sample)
	}
	copy := *cfg
	copy.ModelTraceResult = run
	result := &service.ScheduledTestResult{PlanID: plan.ID, Status: "success", StartedAt: observed, FinishedAt: finished, PelicanConfig: &copy,
		QualityRouteEvidence: &service.QualityRouteEvidence{Version: service.QualityRouteEvidenceVersion, AccountID: plan.AccountID, Fingerprint: route, ObservedAt: observed}}
	saveModelBehaviorFingerprint(t, result)
	return plan, result
}

func saveModelBehaviorFingerprint(t *testing.T, sample *service.ScheduledTestResult) {
	t.Helper()
	if sample.QualityRouteEvidence != nil {
		values := []any{"modeltrace-v6-route-v1", sample.PelicanConfig.ModelID, sample.PelicanConfig.ModelTrace, sample.PelicanConfig.ModelTraceResult, sample.StartedAt.UTC(), sample.FinishedAt.UTC()}
		if sample.PelicanConfig.MessagesSpeed != "" {
			values = append(values, sample.PelicanConfig.MessagesSpeed)
		}
		raw, err := json.Marshal(values)
		require.NoError(t, err)
		sample.QualityRouteEvidence.MeasurementHash = fmt.Sprintf("%x", sha256.Sum256(raw))
		require.True(t, sample.QualityRouteEvidence.MatchesResult(sample))
	}
	created, err := NewScheduledTestResultRepository(integrationDB).Create(t.Context(), sample)
	require.NoError(t, err)
	sample.ID = created.ID
}

func TestProcurementMessagesSpeedBehaviorIsolation(t *testing.T) {
	for _, speed := range []string{"", "standard", "fast"} {
		t.Run(speed, func(t *testing.T) {
			answerPlan, answer, fingerprintPlan, fingerprint := procurementModelBehaviorFixtureAt(t, true, nil, speed)
			ctx := t.Context()
			account, err := NewAccountRepository(integrationEntClient, integrationDB, nil).GetByID(ctx, answerPlan.AccountID)
			require.NoError(t, err)
			reader := assertions.Type[service.ModelBehaviorScopeEvidenceReader](t, NewGroupRepository(integrationEntClient, integrationDB))
			scope := *answer.PelicanConfig.QualityMeasurement.Scope
			read := func() *service.QualityScopeEvidence {
				t.Helper()
				out, e := reader.ReadModelBehaviorScopeEvidence(ctx, account, scope)
				require.NoError(t, e)
				return out
			}
			first := read()
			require.Equal(t, "pass", first.ModelBehavior.Status, "answer=%+v rules=%+v behavior=%+v", first, first.Rules, first.ModelBehavior)
			readSource := func() *service.ScheduledTestResult {
				t.Helper()
				tx, e := integrationDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
				require.NoError(t, e)
				defer func() { _ = tx.Rollback() }()
				request := service.ProfitPreviewRequestScope{AccountID: account.ID, PublicModel: fingerprint.PelicanConfig.ModelID, Scope: scope}
				sample, e := readProcurementLatestScheduled(ctx, tx, request, service.ModelTraceQuestionKind)
				require.NoError(t, e)
				require.NotNil(t, sample)
				var at time.Time
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at))
				return sample.assess(at)
			}
			require.Equal(t, fingerprint.ID, readSource().ID)
			require.Equal(t, "consistent", readSource().ModelTraceValidity.State)
			for _, otherSpeed := range []string{"", "standard", "fast"} {
				if otherSpeed == speed {
					continue
				}
				other := scope
				other.Speed = otherSpeed
				if otherSpeed == "" {
					other.Version = 2
				}
				out, e := reader.ReadModelBehaviorScopeEvidence(ctx, account, other)
				require.NoError(t, e)
				require.NotEqual(t, "pass", out.ModelBehavior.Status)
			}
			// A newer other-speed rule and its in-flight round must not revoke
			// the qualified scope. This is the same account and physical model.
			otherSpeed := "standard"
			if speed == otherSpeed {
				otherSpeed = "fast"
			}
			otherConfig := *fingerprintPlan.PelicanConfig
			otherConfig.MessagesSpeed = otherSpeed
			other, e := NewScheduledTestPlanRepository(integrationDB).Create(ctx, &service.ScheduledTestPlan{AccountID: account.ID, ModelID: fingerprintPlan.ModelID, CronExpression: "0 * * * *", Enabled: true, MaxResults: 10, PelicanConfig: &otherConfig})
			require.NoError(t, e)
			_, e = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=clock_timestamp()+interval '1 minute' WHERE id=$1`, other.ID)
			require.NoError(t, e)
			require.Equal(t, "pass", read().ModelBehavior.Status)
			_, e = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=NULL WHERE id=$1`, other.ID)
			require.NoError(t, e)
			copy := *fingerprint
			cfg := *fingerprint.PelicanConfig
			cfg.MessagesSpeed = otherSpeed
			raw, e := json.Marshal(cfg.ModelTraceResult)
			require.NoError(t, e)
			var run service.ModelTraceResult
			require.NoError(t, json.Unmarshal(raw, &run))
			run.Scope.Speed, run.Scope.Version = otherSpeed, 6
			for i := range run.Samples {
				s := *run.Samples[i].Scope
				s.Speed, s.Version = otherSpeed, 6
				run.Samples[i].Scope = &s
			}
			run.RuleVersion = &other.UpdatedAt
			cfg.ModelTraceResult = &run
			copy.ID, copy.PlanID, copy.PelicanConfig = 0, other.ID, &cfg
			proof := *fingerprint.QualityRouteEvidence
			copy.QualityRouteEvidence = &proof
			saveModelBehaviorFingerprint(t, &copy)
			require.Equal(t, "pass", read().ModelBehavior.Status, "a newer other-speed sample does not supersede this evidence")
			require.Equal(t, fingerprint.ID, readSource().ID, "source history selects the same speed as the product gate")
			// An early failure has no frozen speed. Its explicit plan still
			// targets the other scope, not the legacy unspecified-speed scope.
			var earlyFailure int64
			require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at,pelican_config)
 VALUES($1,'failed',clock_timestamp(),clock_timestamp(),jsonb_build_object('question_kind',$2::text,'model_id',$3::text)) RETURNING id`, other.ID, service.ModelTraceQuestionKind, fingerprint.PelicanConfig.ModelID).Scan(&earlyFailure))
			require.Equal(t, "pass", read().ModelBehavior.Status)
			require.Equal(t, fingerprint.ID, readSource().ID, "an early other-speed failure is classified by its owning plan")
			_, e = integrationDB.ExecContext(ctx, `DELETE FROM scheduled_test_results WHERE id=$1`, earlyFailure)
			require.NoError(t, e)
			_, e = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{messages_speed}',to_jsonb($2::text)),running_until=clock_timestamp()+interval '1 minute' WHERE id=$1`, other.ID, speed)
			require.NoError(t, e)
			require.NotEqual(t, "pass", read().ModelBehavior.Status, "a same-speed in-flight attempt still retracts the old conclusion")
			require.Equal(t, "unknown", readSource().ModelTraceValidity.State)
			_, e = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{messages_speed}',to_jsonb($2::text)),running_until=NULL WHERE id=$1`, other.ID, otherSpeed)
			require.NoError(t, e)
			require.Equal(t, "pass", read().ModelBehavior.Status)
			_, e = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, fingerprintPlan.ID)
			require.NoError(t, e)
			require.NotEqual(t, "pass", read().ModelBehavior.Status)
			_, e = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, fingerprintPlan.ID)
			require.NoError(t, e)
			require.Equal(t, "pass", read().ModelBehavior.Status)
			require.Equal(t, "consistent", readSource().ModelTraceValidity.State)
			_, e = integrationDB.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"speed-key-changed"') WHERE id=$1`, account.ID)
			require.NoError(t, e)
			account, e = NewAccountRepository(integrationEntClient, integrationDB, nil).GetByID(ctx, account.ID)
			require.NoError(t, e)
			require.NotEqual(t, "pass", read().ModelBehavior.Status)
			require.Equal(t, "unknown", readSource().ModelTraceValidity.State)
		})
	}
}

func TestProcurementModelBehaviorSnapshotAndCancellation(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprintf("messages=%v", native), func(t *testing.T) {
			for _, scenario := range []string{"revision", "route", "cancel"} {
				t.Run(scenario, func(t *testing.T) {
					answerPlan, answer, plan, _ := procurementModelBehaviorFixture(t, native)
					selected, err := NewAccountRepository(integrationEntClient, integrationDB, nil).GetByID(t.Context(), answerPlan.AccountID)
					require.NoError(t, err)
					db, err := sql.Open("postgres", integrationPostgresDSN)
					require.NoError(t, err)
					defer func() { require.NoError(t, db.Close()) }()
					db.SetMaxOpenConns(1)
					var pid int
					require.NoError(t, db.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid))
					writer, err := integrationDB.BeginTx(t.Context(), nil)
					require.NoError(t, err)
					defer func() { _ = writer.Rollback() }()
					_, err = writer.ExecContext(t.Context(), `LOCK TABLE scheduled_test_plans IN ACCESS EXCLUSIVE MODE`)
					require.NoError(t, err)
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					defer cancel()
					scope := *answer.PelicanConfig.QualityMeasurement.Scope
					reader := assertions.Type[service.ModelBehaviorScopeEvidenceReader](t, NewGroupRepository(integrationEntClient, db))
					type outcome struct {
						q   *service.QualityScopeEvidence
						err error
					}
					finished := make(chan outcome, 1)
					go func() { q, e := reader.ReadModelBehaviorScopeEvidence(ctx, selected, scope); finished <- outcome{q, e} }()
					require.Eventually(t, func() bool {
						var waiting bool
						err := integrationDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pid=$1 AND wait_event_type='Lock' AND query LIKE '%FROM scheduled_test_plans%')`, pid).Scan(&waiting)
						return err == nil && waiting
					}, 5*time.Second, 10*time.Millisecond)
					if scenario == "cancel" {
						cancel()
					} else {
						query, id := `UPDATE scheduled_test_plans SET updated_at=updated_at+interval '1 second' WHERE id=$1`, plan.ID
						if scenario == "route" {
							query, id = `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"changed-during-joint-read"') WHERE id=$1`, selected.ID
						}
						_, err = writer.ExecContext(ctx, query, id)
						require.NoError(t, err)
						require.NoError(t, writer.Commit())
					}
					var result outcome
					select {
					case result = <-finished:
					case <-time.After(5 * time.Second):
						t.Fatal("joint read did not return after release or cancel")
					}
					if scenario == "cancel" {
						require.Error(t, result.err)
						require.Nil(t, result.q)
						require.NoError(t, writer.Rollback())
					} else {
						require.NoError(t, result.err)
						require.Equal(t, "pass", result.q.Status)
						require.Equal(t, "pass", result.q.ModelBehavior.Status, "answer and fingerprint must use the same pre-change snapshot")
					}
					selected, err = NewAccountRepository(integrationEntClient, integrationDB, nil).GetByID(t.Context(), selected.ID)
					q, readErr := reader.ReadModelBehaviorScopeEvidence(t.Context(), selected, scope)
					require.NoError(t, err)
					require.NoError(t, readErr)
					want := "unknown"
					if scenario == "cancel" {
						want = "pass"
					}
					require.Equal(t, want, q.ModelBehavior.Status, "the next snapshot must see the change, and canceled pools must recover")
				})
			}

		})
	}
}

func TestProcurementModelBehaviorNativePreviewAndRedisContract(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprintf("messages=%v", native), func(t *testing.T) {
			answerPlan, answer, _, _ := procurementModelBehaviorFixture(t, native)
			policy := &domain.ProcurementPolicy{Version: 9, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "current_answer", Availability: "not_required", EvidenceTemplate: &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"}, TextCost: "not_required", ModelBehavior: "answer_fingerprint"}
			product := &service.Group{Name: "behavior product", Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: .15, ProfitControlEnabled: true, ProcurementPolicy: policy}
			if native {
				product.Platform = service.PlatformAnthropic
			}
			_, err := integrationDB.ExecContext(t.Context(), `UPDATE accounts SET rate_multiplier=0.02 WHERE id=$1`, answerPlan.AccountID)
			require.NoError(t, err)
			groups := NewGroupRepository(integrationEntClient, integrationDB)
			require.NoError(t, groups.Create(t.Context(), product))
			t.Cleanup(func() {
				_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM groups WHERE id=$1`, product.ID)
			})
			_, err = integrationDB.ExecContext(t.Context(), `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, answerPlan.AccountID, product.ID)
			require.NoError(t, err)
			public := *answer.PelicanConfig.QualityMeasurement.Scope
			public.Model = answerPlan.ModelID
			command := &service.ProcurementPreviewCommand{ProductGroupID: &product.ID, Requests: []service.ProfitPreviewRequestScope{{AccountID: answerPlan.AccountID, PublicModel: answerPlan.ModelID, Scope: public}}}
			reader := assertions.Type[service.ProcurementCatalogRepository](t, NewChannelRepository(integrationDB))
			view, err := reader.PreviewProcurementClassification(t.Context(), command)
			require.NoError(t, err)
			row := view.Results[0]
			require.Equal(t, "not_evaluated", row.Qualification)
			if native {
				require.NotEqual(t, "pass", row.Product.EvaluatedGates.State, "behavior alone cannot supply a missing native price attestation")
			}
			require.Equal(t, "pass", row.Quality.Status)
			require.Equal(t, "pass", row.Quality.ModelBehavior.Status)
			require.Equal(t, 7, row.Product.EvaluatedGates.Version)
			require.Equal(t, "pass", row.Product.ModelBehavior.State)
			require.Equal(t, answer.PelicanConfig.QualityMeasurement.Scope, row.Quality.ModelBehavior.Scope, "preview resolves the same actual model as the send boundary")
			// Redis stores native account/group IDs, not a second product-policy cache.
			// Reuse that selected account, then read v9 from its existing SQL authority.
			account, err := NewAccountRepository(integrationEntClient, integrationDB, nil).GetByID(t.Context(), answerPlan.AccountID)
			require.NoError(t, err)
			cache := NewSchedulerCache(testRedis(t))
			require.NoError(t, cache.SetAccount(t.Context(), account))
			cached, err := cache.GetAccount(t.Context(), account.ID)
			require.NoError(t, err)
			require.Contains(t, cached.GroupIDs, product.ID)
			authority, err := groups.GetByIDLite(t.Context(), product.ID)
			require.NoError(t, err)
			require.Equal(t, "answer_fingerprint", authority.ProcurementPolicy.ModelBehavior)
			require.Equal(t, 9, authority.ProcurementPolicy.Version)
			joint := assertions.Type[service.ModelBehaviorScopeEvidenceReader](t, groups)
			q, err := joint.ReadModelBehaviorScopeEvidence(t.Context(), cached, *answer.PelicanConfig.QualityMeasurement.Scope)
			require.NoError(t, err)
			require.Equal(t, "pass", service.ProcurementModelBehavior(authority.ProcurementPolicy, q, q.EvaluatedAt).State)
			if native {
				accounts := assertions.Type[service.AdminAccountRepository](t, NewAccountRepository(integrationEntClient, integrationDB, nil))
				admin := service.NewAdminService(nil, nil, nil, accounts, nil, nil, nil, nil, nil, nil, nil, nil, nil, integrationEntClient, nil, nil, nil, nil, nil, nil, nil, nil, nil)
				scope := *answer.PelicanConfig.QualityMeasurement.Scope
				entry := map[string]any{"model": scope.Model, "protocol": scope.Protocol, "service_tier": scope.ServiceTier, "reasoning_effort": scope.ReasoningEffort,
					"thinking_mode": scope.ThinkingMode, "protocol_options": scope.ProtocolOptions, "capability": "text", "context": "all", "group_rate_applies": true}
				raw, encodeErr := json.Marshal(map[string]any{"expected_revision": "", "confirm_current_binding": true, "source_version": "native-sql-review", "reason": "native supplier terms reviewed",
					"expires_at": time.Now().Add(time.Hour), "entries": []any{entry}})
				require.NoError(t, encodeErr)
				updated, saveErr := admin.UpdateAccount(t.Context(), account.ID, &service.UpdateAccountInput{ManualRateApplicability: raw})
				require.NoError(t, saveErr)
				// Price declarations cover the mapped wire model, not the public
				// alias that the behavior reader resolves independently above.
				command.Requests[0].Scope = scope
				priced, previewErr := reader.PreviewProcurementClassification(t.Context(), command)
				require.NoError(t, previewErr)
				require.Equal(t, "not_configured", priced.Results[0].State, "this behavior fixture intentionally has no classification buckets")
				require.Equal(t, service.ProfitPreviewClassAdmitted, priced.Results[0].Product.PriceClass)
				require.Equal(t, "constraints_passed", priced.Results[0].Product.State, "the saved product consumes the exact price attestation independently of bucket classification")
				require.Equal(t, "pass", priced.Results[0].Product.EvaluatedGates.State)
				require.Equal(t, "pass", priced.Results[0].Quality.ModelBehavior.Status)
				require.Equal(t, "not_evaluated", priced.Results[0].Qualification, "price plus behavior does not certify cache or full eligibility")
				for _, dimension := range []string{"thinking", "options"} {
					other := *command
					other.Requests = append([]service.ProfitPreviewRequestScope(nil), command.Requests...)
					if dimension == "thinking" {
						other.Requests[0].Scope.ThinkingMode = "disabled"
					} else {
						other.Requests[0].Scope.ProtocolOptions = strings.Repeat("a", 64)
					}
					mismatch, mismatchErr := reader.PreviewProcurementClassification(t.Context(), &other)
					require.NoError(t, mismatchErr)
					require.Equal(t, "unknown", mismatch.Results[0].Applicability)
					require.Equal(t, "profit_upstream_scope_unknown", mismatch.Results[0].Product.Reason)
					require.NotEqual(t, "pass", mismatch.Results[0].Product.EvaluatedGates.State)
				}
				revision := service.UpstreamBillingManualApplicabilityView(updated, time.Now())["revision"]
				revoke, encodeErr := json.Marshal(map[string]any{"revoke": true, "expected_revision": revision})
				require.NoError(t, encodeErr)
				_, saveErr = admin.UpdateAccount(t.Context(), account.ID, &service.UpdateAccountInput{ManualRateApplicability: revoke})
				require.NoError(t, saveErr)
				unpriced, previewErr := reader.PreviewProcurementClassification(t.Context(), command)
				require.NoError(t, previewErr)
				require.Equal(t, "profit_upstream_scope_not_declared", unpriced.Results[0].Product.Reason)
				require.Equal(t, "pass", unpriced.Results[0].Quality.ModelBehavior.Status, "revoking a price attestation does not overwrite behavior evidence")
				require.NotEqual(t, "pass", unpriced.Results[0].Product.EvaluatedGates.State)
				view = priced
			}
			if path := os.Getenv("SUB2API_TEST_MODEL_BEHAVIOR_PREVIEW"); path != "" {
				raw, encodeErr := json.Marshal(view)
				require.NoError(t, encodeErr)
				require.NoError(t, os.WriteFile(path, raw, 0600))
			}

		})
	}
}

func TestProcurementModelBehaviorCurrentSQLAndAliasIsolation(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprintf("messages=%v", native), func(t *testing.T) {
			answerPlan, answer, plan, fingerprint := procurementModelBehaviorFixture(t, native)
			ctx := t.Context()
			accounts := NewAccountRepository(integrationEntClient, integrationDB, nil)
			selected, err := accounts.GetByID(ctx, plan.AccountID)
			require.NoError(t, err)
			reader := assertions.Type[service.ModelBehaviorScopeEvidenceReader](t, NewGroupRepository(integrationEntClient, integrationDB))
			scope := *answer.PelicanConfig.QualityMeasurement.Scope
			read := func(want string) *service.QualityScopeEvidence {
				t.Helper()
				q, readErr := reader.ReadModelBehaviorScopeEvidence(ctx, selected, scope)
				require.NoError(t, readErr)
				require.NotNil(t, q.ModelBehavior)
				require.Equal(t, want, q.ModelBehavior.Status, "%s / %s", q.Reason, q.ModelBehavior.Reason)
				require.Equal(t, "unknown", q.ModelIdentity)
				require.Equal(t, "unknown", q.ModelBehavior.ModelIdentity)
				return q
			}
			positive := read("pass")
			require.Equal(t, positive.ValidUntil, positive.ModelBehavior.ValidUntil)
			if native {
				legacy := assertions.Type[service.QualityScopeEvidenceReader](t, NewGroupRepository(integrationEntClient, integrationDB))
				q, readErr := legacy.ReadQualityScopeEvidence(ctx, selected, scope)
				require.NoError(t, readErr)
				require.Equal(t, "unknown", q.Status)
				require.Nil(t, q.ModelBehavior)
			}
			for _, column := range []string{"service_tier", "reasoning_effort", "protocol", "stream", "thinking", "protocol_options"} {
				original := scope
				switch column {
				case "service_tier":
					scope.ServiceTier = "priority"
				case "reasoning_effort":
					scope.ReasoningEffort = "high"
					if native {
						scope.ReasoningEffort = "low"
					}
				case "protocol":
					scope.Protocol = "responses_ws_v2"
				case "stream":
					scope.Stream = false
				case "thinking":
					scope.ThinkingMode = "disabled"
				case "protocol_options":
					scope.ProtocolOptions = strings.Repeat("a", 64)
				}
				read("unknown")
				scope = original
			}
			for _, table := range []string{"answer", "fingerprint"} {
				id := plan.ID
				if table == "answer" {
					id = answerPlan.ID
				}
				_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, id)
				require.NoError(t, err)
				read("unknown")
				_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, id)
				require.NoError(t, err)
				read("pass")
			}
			_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET updated_at=updated_at+interval '1 second' WHERE id=$1`, plan.ID)
			require.NoError(t, err)
			read("unknown")
			_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET updated_at=$2 WHERE id=$1`, plan.ID, plan.UpdatedAt)
			require.NoError(t, err)
			read("pass")
			_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"new-key-fixture"') WHERE id=$1`, plan.AccountID)
			require.NoError(t, err)
			_, err = reader.ReadModelBehaviorScopeEvidence(ctx, selected, scope)
			require.Error(t, err, "the prepared route must be rechecked even when both historical records passed")
			current, err := accounts.GetByID(ctx, plan.AccountID)
			require.NoError(t, err)
			q, err := reader.ReadModelBehaviorScopeEvidence(ctx, current, scope)
			require.NoError(t, err)
			require.Equal(t, "unknown", q.ModelBehavior.Status)
			_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"private-route-fixture"') WHERE id=$1`, plan.AccountID)
			require.NoError(t, err)
			read("pass")
			// A newer in-flight alias for the SAME wire model must withdraw the old green.
			aliasCfg := *plan.PelicanConfig
			aliasCfg.ModelID = "alias-two"
			alias, err := NewScheduledTestPlanRepository(integrationDB).Create(ctx, &service.ScheduledTestPlan{AccountID: plan.AccountID, ModelID: "alias-two", Enabled: true, CronExpression: "0 * * * *", MaxResults: 20, PelicanConfig: &aliasCfg})
			require.NoError(t, err)
			_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=clock_timestamp()+interval '1 minute' WHERE id=$1`, alias.ID)
			require.NoError(t, err)
			read("unknown")
			_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=NULL WHERE id=$1`, alias.ID)
			require.NoError(t, err)
			read("pass")
			failedCfg := aliasCfg
			var failedAt time.Time
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&failedAt))
			failure := &service.ScheduledTestResult{PlanID: alias.ID, Status: "failed", ErrorMessage: "local fixture newer failure", StartedAt: failedAt, FinishedAt: failedAt, PelicanConfig: &failedCfg}
			saveModelBehaviorFingerprint(t, failure)
			read("unknown")
			// A new completed observation restores the exact model; no deletion/fallback.
			var restoredAt time.Time
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&restoredAt))
			fingerprint.StartedAt = restoredAt
			fingerprint.FinishedAt = restoredAt
			run := fingerprint.PelicanConfig.ModelTraceResult
			observed, finished := fingerprint.StartedAt, fingerprint.FinishedAt
			run.ObservedAt, run.FinishedAt = &observed, &finished
			fingerprint.QualityRouteEvidence.ObservedAt = observed
			saveModelBehaviorFingerprint(t, fingerprint)
			read("pass")
			_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=jsonb_set(pelican_config,'{_quality_observed_route,measurement_hash}','"invalid"') WHERE id=$1`, fingerprint.ID)
			require.NoError(t, err)
			read("unknown")
			// Admission never creates probes or mutates account health/usage.
			var count, usage int
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM scheduled_test_results WHERE plan_id=ANY($1::bigint[])`, pq.Array([]int64{plan.ID, alias.ID})).Scan(&count))
			require.Equal(t, 3, count)
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE account_id=$1`, plan.AccountID).Scan(&usage))
			require.Zero(t, usage)
			if path := os.Getenv("SUB2API_TEST_MODEL_BEHAVIOR_FIXTURE"); path != "" {
				raw, encodeErr := json.Marshal(positive)
				require.NoError(t, encodeErr)
				require.NoError(t, os.WriteFile(path, raw, 0600))
			}

		})
	}
}

func TestProcurementQualityGroupProofVersionCache(t *testing.T) {
	for _, first := range []int{1, 2} {
		t.Run(fmt.Sprintf("first-v%d", first), func(t *testing.T) {
			plan, sample := procurementQualityFixture(t)
			_, err := integrationDB.ExecContext(t.Context(), `UPDATE accounts SET credentials=credentials||
 '{"header_override_enabled":true,"header_overrides":{"X-Sub2API-Group-ID":"2"}}'::jsonb WHERE id=$1`, plan.AccountID)
			require.NoError(t, err)
			tx, err := integrationDB.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
			require.NoError(t, err)
			fingerprint, err := accountRouteFingerprint(t.Context(), tx, plan.AccountID, false)
			require.NoError(t, err)
			require.NoError(t, tx.Rollback())
			sample.QualityRouteEvidence.Fingerprint = hex.EncodeToString(fingerprint[:])
			ids := map[int64]int{}
			for _, version := range []int{first, 3 - first} {
				sample.QualityRouteEvidence.Version = version
				created, createErr := NewScheduledTestResultRepository(integrationDB).Create(t.Context(), sample)
				require.NoError(t, createErr)
				ids[created.ID] = version
			}
			tx, err = integrationDB.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			read, err := readQualityScopesInTx(t.Context(), tx, []int64{plan.AccountID})
			require.NoError(t, err)
			require.Len(t, read.rules[plan.ID].routes, 2)
			for id, version := range ids {
				want := "matching"
				if version == 1 {
					want = "unknown"
				}
				require.Equal(t, want, read.rules[plan.ID].routes[id].assessment.Status, "evidence versions must not share cached route authority")
			}
			require.NoError(t, tx.Commit())
		})
	}
}

func TestProcurementQualityAdmissionReadsCurrentSQL(t *testing.T) {
	plan, sample := procurementQualityFixture(t)
	saveProcurementQualityRound(t, plan, sample)
	accounts := NewAccountRepository(integrationEntClient, integrationDB, nil)
	selected, err := accounts.GetByID(t.Context(), plan.AccountID)
	require.NoError(t, err)
	reader := assertions.Type[service.QualityScopeEvidenceReader](t, NewGroupRepository(integrationEntClient, integrationDB))
	scope := *sample.PelicanConfig.QualityMeasurement.Scope
	policy := &service.ProcurementPolicy{Version: 4, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "current_answer"}
	assertState := func(want string) {
		t.Helper()
		evidence, err := reader.ReadQualityScopeEvidence(t.Context(), selected, scope)
		require.NoError(t, err)
		out := service.ProcurementAnswerQuality(policy, evidence, evidence.EvaluatedAt)
		require.True(t, out.Required)
		require.Equal(t, want, out.State)
		require.Equal(t, "unknown", evidence.ModelIdentity)
	}
	assertState("pass")
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	assertState("unknown")
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	assertState("pass")
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET availability_fault_version=availability_fault_version+1 WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	assertState("unknown")
	// A previously selected object cannot apply its answer evidence to a new key.
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"changed-local-fixture"') WHERE id=$1`, plan.AccountID)
	require.NoError(t, err)
	evidence, err := reader.ReadQualityScopeEvidence(t.Context(), selected, scope)
	require.Error(t, err)
	require.Nil(t, evidence)
	selected, err = accounts.GetByID(t.Context(), plan.AccountID)
	require.NoError(t, err)
	assertState("unknown")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	evidence, err = reader.ReadQualityScopeEvidence(ctx, selected, scope)
	require.Error(t, err)
	require.Nil(t, evidence)
	assertState("unknown")
	var samples int
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM scheduled_test_results WHERE plan_id=$1`, plan.ID).Scan(&samples))
	require.Equal(t, 1, samples, "admission is read-only and must never send a probe or create a sample")
}

func TestProcurementQualityAdmissionKeepsManagedConnectionIdentity(t *testing.T) {
	plan, sample := procurementQualityFixture(t, true)
	saveProcurementQualityRound(t, plan, sample)
	selected, err := NewAccountRepository(integrationEntClient, integrationDB, nil).GetByID(t.Context(), plan.AccountID)
	require.NoError(t, err)
	reader := assertions.Type[service.QualityScopeEvidenceReader](t, NewGroupRepository(integrationEntClient, integrationDB))
	scope := *sample.PelicanConfig.QualityMeasurement.Scope
	_, err = reader.ReadQualityScopeEvidence(t.Context(), selected, scope)
	require.Error(t, err, "unprepared parent has no confirmed connection")
	parent := service.AccountRouteFingerprint(selected)
	selected.AuthConnectionParentRoute = &parent
	selected.AuthConnectionID = sample.QualityRouteEvidence.ConnectionID
	selected.AuthConnectionRevision = sample.QualityRouteEvidence.ConnectionRevision
	read := func(want string) {
		t.Helper()
		evidence, readErr := reader.ReadQualityScopeEvidence(t.Context(), selected, scope)
		require.NoError(t, readErr)
		require.Equal(t, want, evidence.Status)
	}
	read("pass")
	selected.AuthConnectionID = "another-local-connection"
	read("unknown")
	selected.AuthConnectionID = sample.QualityRouteEvidence.ConnectionID
	selected.AuthConnectionRevision++
	read("unknown")
	selected.AuthConnectionRevision--
	read("pass")
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE openai_auth_connections SET revision=revision+1 WHERE id=$1`, selected.AuthConnectionID)
	require.NoError(t, err)
	read("unknown")
}

func procurementQualityFixture(t *testing.T, managed ...bool) (*service.ScheduledTestPlan, *service.ScheduledTestResult) {
	t.Helper()
	plan, sample := qualityRouteFixture(t, len(managed) > 0 && managed[0])
	plan, sample = claimQualityFaultSample(t, plan, sample)
	scope := sample.PelicanConfig.QualityMeasurement.Scope
	scope.ServiceTier, scope.ReasoningEffort = "unspecified", "unspecified"
	m := sample.PelicanConfig.QualityMeasurement
	// Repository evidence is evaluated against PostgreSQL's clock. Windows
	// and the Docker VM can drift independently; keep synthetic observation
	// times on that authority rather than manufacturing a future sample.
	var observed time.Time
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT clock_timestamp()-interval '1 millisecond'`).Scan(&observed))
	m.ObservedAt, m.CompletedAt = observed, observed
	sample.StartedAt, sample.FinishedAt = observed, observed
	sample.QualityRouteEvidence.ObservedAt = observed
	sample.PelicanConfig.AvailabilityResult.StartedAt = observed
	sample.PelicanConfig.AvailabilityResult.FinishedAt = observed
	m.ValidForSeconds = 60
	until := m.ObservedAt.Add(time.Minute)
	m.ValidUntil = &until
	raw, err := json.Marshal([]any{1, sample.PelicanConfig.Quality, sample.PelicanConfig.ModelIDs, sample.PelicanConfig.ParallelCount})
	require.NoError(t, err)
	m.PolicyHash = fmt.Sprintf("%x", sha256.Sum256(raw))
	one := 1.0
	m.Dimensions = map[string]service.QualityDimensionMeasurement{
		"answer_correctness": {Status: "pass", Reason: "graded_correct", Score: &one, SampleCount: 1},
		"grading":            {Status: "pass", Reason: "grading_completed", Score: &one, SampleCount: 1},
		"transport":          {Status: "pass", Reason: "completed_response", Score: &one, SampleCount: 1},
	}
	sample.Status, sample.ErrorMessage, sample.QualityAction, sample.ResponseText = "success", "", "observed", "42"
	sample.QualityJudgment = &service.QualityJudgment{Verdict: "correct"}
	return plan, sample
}

func saveProcurementQualityRound(t *testing.T, plan *service.ScheduledTestPlan, sample *service.ScheduledTestResult) {
	t.Helper()
	_, err := NewScheduledTestResultRepository(integrationDB).Create(t.Context(), sample)
	require.NoError(t, err)
	lease, err := time.Parse(time.RFC3339Nano, sample.QualityRoundID)
	require.NoError(t, err)
	var finished time.Time
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT clock_timestamp()`).Scan(&finished))
	require.NoError(t, NewScheduledTestPlanRepository(integrationDB).FinishPelican(t.Context(), plan.ID, lease, finished))
}

func TestProcurementQualityEvidenceCurrentRound(t *testing.T) {
	plan, sample := procurementQualityFixture(t)
	saveProcurementQualityRound(t, plan, sample)
	repo := assertions.Type[service.ProcurementCatalogRepository](t, NewChannelRepository(integrationDB))
	preview, err := repo.PreviewProcurementClassification(t.Context(), &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: *sample.PelicanConfig.QualityMeasurement.Scope}}})
	require.NoError(t, err)
	require.Equal(t, "pass", preview.Results[0].Quality.Status)
	require.Equal(t, 1, preview.Results[0].Quality.ConfirmedRules)
	require.Equal(t, "unknown", preview.Results[0].Quality.ModelIdentity)
	require.Equal(t, "not_evaluated", preview.Results[0].Qualification)
	raw, err := json.Marshal(preview)
	require.NoError(t, err)
	for _, private := range []string{"private-route-fixture", "_quality_observed_route", "measurement_hash", "policy_hash", "fingerprint", "response_text", sample.QualityRouteEvidence.Fingerprint} {
		require.NotContains(t, string(raw), private)
	}
	require.NotContains(t, strings.ToLower(string(raw)), "route.invalid")
}

func TestProcurementQualityEvidenceStateMatrix(t *testing.T) {
	for _, scenario := range []string{"pass", "incorrect", "expired", "undeclared", "paused", "rule-changed", "running", "pending-comparison", "missing-sample", "legacy-marker", "future-marker", "new-fault", "changed-key", "legacy-route", "missing-measurement", "wrong-model", "wrong-protocol", "fast", "effort", "stream", "summary", "verbosity", "encrypted", "deleted-account", "timezone-round"} {
		t.Run(scenario, func(t *testing.T) {
			plan, sample := procurementQualityFixture(t)
			request := service.ProfitPreviewRequestScope{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: *sample.PelicanConfig.QualityMeasurement.Scope}
			want, reason := "unknown", ""
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := integrationDB.ExecContext(t.Context(), query, args...)
				require.NoError(t, err)
			}
			switch scenario {
			case "pass", "timezone-round":
				want = "pass"
				if scenario == "timezone-round" {
					lease, err := time.Parse(time.RFC3339Nano, sample.QualityRoundID)
					require.NoError(t, err)
					sample.QualityRoundID = lease.In(time.FixedZone("HKT", 8*3600)).Format(time.RFC3339Nano)
					sample.QualityRouteEvidence.FaultRound = sample.QualityRoundID
				}
			case "incorrect":
				zero := 0.0
				sample.PelicanConfig.QualityMeasurement.Dimensions["answer_correctness"] = service.QualityDimensionMeasurement{Status: "fail", Reason: "graded_incorrect", Score: &zero, SampleCount: 1}
				sample.QualityJudgment.Verdict, sample.Status, sample.ErrorMessage = "incorrect", "failed", "answer_mismatch"
				want, reason = "fail", "answer_incorrect"
			case "expired":
				m, probe, evidence := sample.PelicanConfig.QualityMeasurement, sample.PelicanConfig.AvailabilityResult, sample.QualityRouteEvidence
				past := sample.FinishedAt.Add(-2 * time.Minute)
				m.ObservedAt, m.CompletedAt, probe.StartedAt, probe.FinishedAt, evidence.ObservedAt = past, past, past, past, past
				sample.StartedAt, sample.FinishedAt = past, past
				expires := past.Add(time.Minute)
				m.ValidUntil = &expires
				reason = "expired"
			case "undeclared":
				sample.PelicanConfig.QualityMeasurement.ValidUntil = nil
				sample.PelicanConfig.QualityMeasurement.ValidForSeconds = 0
				reason = "validity_not_declared"
			case "pending-comparison":
				sample.QualityAction = "comparison_pending"
				reason = "comparison_pending"
			case "missing-sample":
				sample.PelicanConfig.ParallelCount = 2
				reason = "invalid_measurement"
			case "legacy-route":
				sample.QualityRouteEvidence = nil
				reason = "route_not_observed"
			case "missing-measurement":
				sample.PelicanConfig.QualityMeasurement = nil
				reason = "evidence_not_observed"
			case "wrong-model":
				request.Scope.Model = "another-model"
			case "wrong-protocol":
				request.Scope.Protocol = "chat_http"
			case "fast":
				request.Scope.ServiceTier = "priority"
			case "effort":
				request.Scope.ReasoningEffort = "high"
			case "stream":
				request.Scope.Stream = true
			case "summary":
				request.Scope.Version, request.Scope.ReasoningSummary = 3, "detailed"
			case "verbosity":
				request.Scope.Version, request.Scope.TextVerbosity = 4, "medium"
			case "encrypted":
				request.Scope.Version, request.Scope.IncludeEncryptedContent = 3, true
			}
			saveProcurementQualityRound(t, plan, sample)
			switch scenario {
			case "paused":
				exec(`UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
				reason = "rule_paused"
			case "rule-changed":
				exec(`UPDATE scheduled_test_plans SET updated_at=updated_at+interval '1 second' WHERE id=$1`, plan.ID)
				reason = "rule_changed"
			case "running":
				_, _ = claimQualityFaultSample(t, plan, sample)
				reason = "evidence_not_observed"
			case "legacy-marker":
				exec(`UPDATE scheduled_test_plans SET pelican_config=pelican_config-'_quality_latest_round' WHERE id=$1`, plan.ID)
				reason = "evidence_not_observed"
			case "future-marker":
				exec(`UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{_quality_latest_round,version}','99') WHERE id=$1`, plan.ID)
				reason = "evidence_not_observed"
			case "new-fault":
				require.NoError(t, (&accountRepository{sql: integrationDB}).ApplyAvailabilityFault(t.Context(), plan.AccountID))
				reason = "business_fault_recorded"
			case "changed-key":
				exec(`UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"new-key"') WHERE id=$1`, plan.AccountID)
				reason = "route_changed"
			case "deleted-account":
				exec(`UPDATE accounts SET deleted_at=clock_timestamp() WHERE id=$1`, plan.AccountID)
			}
			preview, err := assertions.Type[service.ProcurementCatalogRepository](t, NewChannelRepository(integrationDB)).PreviewProcurementClassification(t.Context(), &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{request}})
			require.NoError(t, err)
			q := preview.Results[0].Quality
			require.Equal(t, want, q.Status)
			require.Equal(t, "unknown", q.ModelIdentity)
			require.Equal(t, preview.ObservedAt, q.EvaluatedAt)
			require.Equal(t, "not_evaluated", preview.Results[0].Qualification)
			if reason != "" {
				require.Len(t, q.Rules, 1)
				require.Equal(t, reason, q.Rules[0].Reason)
			}
		})
	}
}

func TestProcurementQualityEvidenceSnapshotAndRecovery(t *testing.T) {
	for _, scenario := range []string{"fault", "key", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			plan, sample := procurementQualityFixture(t)
			saveProcurementQualityRound(t, plan, sample)
			db, err := sql.Open("postgres", integrationPostgresDSN)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			db.SetMaxOpenConns(1)
			db.SetMaxIdleConns(1)
			var readerPID int
			require.NoError(t, db.QueryRow(`SELECT pg_backend_pid()`).Scan(&readerPID))
			gate, err := integrationDB.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer func() { _ = gate.Rollback() }()
			_, err = gate.Exec(`LOCK TABLE scheduled_test_plans IN ACCESS EXCLUSIVE MODE`)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			command := &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: *sample.PelicanConfig.QualityMeasurement.Scope}}}
			type outcome struct {
				view *service.ProcurementClassificationPreview
				err  error
			}
			finished := make(chan outcome, 1)
			repo := assertions.Type[service.ProcurementCatalogRepository](t, NewChannelRepository(db))
			go func() { view, e := repo.PreviewProcurementClassification(ctx, command); finished <- outcome{view, e} }()
			require.Eventually(t, func() bool {
				var waiting bool
				e := integrationDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pid=$1 AND wait_event_type='Lock' AND query LIKE '%FROM scheduled_test_plans%')`, readerPID).Scan(&waiting)
				return e == nil && waiting
			}, 5*time.Second, 10*time.Millisecond)
			var changedAt time.Time
			if scenario == "cancel" {
				cancel()
			} else {
				query := `UPDATE scheduled_test_plans SET availability_fault_version=availability_fault_version+1 WHERE id=$1 RETURNING clock_timestamp()`
				id := plan.ID
				if scenario == "key" {
					query, id = `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"changed-during-preview"') WHERE id=$1 RETURNING clock_timestamp()`, plan.AccountID
				}
				require.NoError(t, gate.QueryRow(query, id).Scan(&changedAt))
				require.NoError(t, gate.Commit())
			}
			var result outcome
			select {
			case result = <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("preview did not finish after release/cancel")
			}
			if scenario == "cancel" {
				require.Error(t, result.err)
				require.Nil(t, result.view)
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				require.NoError(t, gate.Rollback())
			} else {
				require.NoError(t, result.err)
				require.Equal(t, "pass", result.view.Results[0].Quality.Status, "all reads must share the original snapshot")
				require.False(t, result.view.ObservedAt.Before(changedAt), "database time must follow the blocked read")
			}
			view, err := repo.PreviewProcurementClassification(t.Context(), command)
			require.NoError(t, err, "the same pool must recover after cancellation")
			want := "unknown"
			if scenario == "cancel" {
				want = "pass"
			}
			require.Equal(t, want, view.Results[0].Quality.Status)
		})
	}
}

func TestProcurementQualityEvidenceMultipleRulesAndLateResults(t *testing.T) {
	for _, scenario := range []string{"both-pass", "second-fails", "second-paused", "other-scope", "late-old-pass", "missing-peer-model", "duplicate-sample"} {
		t.Run(scenario, func(t *testing.T) {
			plan, original := procurementQualityFixture(t)
			saveProcurementQualityRound(t, plan, original)
			request := service.ProfitPreviewRequestScope{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: *original.PelicanConfig.QualityMeasurement.Scope}
			want := "unknown"
			if scenario == "missing-peer-model" || scenario == "duplicate-sample" {
				if scenario == "duplicate-sample" {
					_, err := NewScheduledTestResultRepository(integrationDB).Create(t.Context(), original)
					require.NoError(t, err)
				} else {
					_, err := integrationDB.Exec(`UPDATE scheduled_test_results SET pelican_config=jsonb_set(pelican_config,'{model_ids}','["fixture-model","absent-peer"]') WHERE plan_id=$1`, plan.ID)
					require.NoError(t, err)
				}
			} else {
				plans := NewScheduledTestPlanRepository(integrationDB)
				second := plan
				if scenario != "late-old-pass" {
					cfg := *plan.PelicanConfig
					cfg.QualityMeasurement, cfg.AvailabilityResult = nil, nil
					policy := *cfg.Quality
					policy.Action = "disable_scheduling"
					cfg.Quality = &policy
					var err error
					second, err = plans.Create(t.Context(), &service.ScheduledTestPlan{AccountID: plan.AccountID, ModelID: plan.ModelID, Enabled: true, CronExpression: "*/5 * * * *", MaxResults: 20, PelicanConfig: &cfg})
					require.NoError(t, err)
				}
				second, sample := claimQualityFaultSample(t, second, original)
				sample.PlanID = second.ID
				until := sample.PelicanConfig.QualityMeasurement.ObservedAt.Add(time.Minute)
				sample.PelicanConfig.QualityMeasurement.ValidUntil = &until
				raw, err := json.Marshal([]any{1, sample.PelicanConfig.Quality, sample.PelicanConfig.ModelIDs, sample.PelicanConfig.ParallelCount})
				require.NoError(t, err)
				sample.PelicanConfig.QualityMeasurement.PolicyHash = fmt.Sprintf("%x", sha256.Sum256(raw))
				switch scenario {
				case "second-fails", "late-old-pass":
					zero := 0.0
					sample.PelicanConfig.QualityMeasurement.Dimensions["answer_correctness"] = service.QualityDimensionMeasurement{Status: "fail", Reason: "graded_incorrect", Score: &zero, SampleCount: 1}
					sample.QualityJudgment = &service.QualityJudgment{Verdict: "incorrect"}
					sample.Status, sample.ErrorMessage = "failed", "answer_mismatch"
					want = "fail"
				case "both-pass", "other-scope":
					want = "pass"
					if scenario == "other-scope" {
						scope := *sample.PelicanConfig.QualityMeasurement.Scope
						scope.ServiceTier = "priority"
						probe, m := *sample.PelicanConfig.AvailabilityResult, *sample.PelicanConfig.QualityMeasurement
						probe.Scope, m.Scope = &scope, &scope
						sample.PelicanConfig.AvailabilityResult, sample.PelicanConfig.QualityMeasurement = &probe, &m
					}
				}
				saveProcurementQualityRound(t, second, sample)
				if scenario == "second-paused" {
					_, err := integrationDB.Exec(`UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, second.ID)
					require.NoError(t, err)
				}
				if scenario == "late-old-pass" {
					_, err := NewScheduledTestResultRepository(integrationDB).Create(t.Context(), original)
					require.NoError(t, err)
				}
			}
			requests := make([]service.ProfitPreviewRequestScope, 100)
			for i := range requests {
				requests[i] = request
			}
			preview, err := assertions.Type[service.ProcurementCatalogRepository](t, NewChannelRepository(integrationDB)).PreviewProcurementClassification(t.Context(), &service.ProcurementPreviewCommand{Requests: requests})
			require.NoError(t, err)
			require.Len(t, preview.Results, 100)
			for _, result := range preview.Results {
				require.Equal(t, want, result.Quality.Status)
				require.Equal(t, preview.ObservedAt, result.Quality.EvaluatedAt)
			}
		})
	}
}

func TestProcurementQualityEvidenceBoundedRead(t *testing.T) {
	for _, scenario := range []string{"history", "samples", "null-quality-rule"} {
		t.Run(scenario, func(t *testing.T) {
			plan, sample := procurementQualityFixture(t)
			saveProcurementQualityRound(t, plan, sample)
			if scenario == "null-quality-rule" {
				_, err := integrationDB.Exec(`INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config)
 SELECT account_id,model_id,cron_expression,enabled,'{"quality":null}'::jsonb FROM scheduled_test_plans WHERE id=$1`, plan.ID)
				require.NoError(t, err)
			} else {
				count, round := qualityScopeMaxHistory, "old-round"
				if scenario == "samples" {
					count, round = qualityScopeMaxSamples, sample.QualityRoundID
				}
				_, err := integrationDB.Exec(`INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at,quality_round_id,pelican_config)
 SELECT $1,'success',clock_timestamp(),clock_timestamp(),$2,'{}'::jsonb FROM generate_series(1,$3)`, plan.ID, round, count)
				require.NoError(t, err)
			}
			preview, err := assertions.Type[service.ProcurementCatalogRepository](t, NewChannelRepository(integrationDB)).PreviewProcurementClassification(t.Context(), &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: *sample.PelicanConfig.QualityMeasurement.Scope}}})
			require.NoError(t, err)
			q := preview.Results[0].Quality
			if scenario == "null-quality-rule" {
				require.Equal(t, "pass", q.Status, "native quality:null plans are not paused answer rules")
			} else {
				require.Equal(t, "unknown", q.Status)
				require.Equal(t, "coverage_limit", q.Reason)
				require.Empty(t, q.Rules, "truncated evidence must not acquire a passing subset")
			}
		})
	}
}

func TestProcurementQualityEvidenceRejectsPartiallyMatchingModel(t *testing.T) {
	plan, sample := procurementQualityFixture(t)
	request := service.ProfitPreviewRequestScope{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: *sample.PelicanConfig.QualityMeasurement.Scope}
	// A full two-sample round must not become a one-sample green projection
	// when only one physical send used the configured model.
	sample.PelicanConfig.ParallelCount = 2
	raw, err := json.Marshal([]any{1, sample.PelicanConfig.Quality, sample.PelicanConfig.ModelIDs, 2})
	require.NoError(t, err)
	sample.PelicanConfig.QualityMeasurement.PolicyHash = fmt.Sprintf("%x", sha256.Sum256(raw))
	_, err = NewScheduledTestResultRepository(integrationDB).Create(t.Context(), sample)
	require.NoError(t, err)
	scope := *sample.PelicanConfig.QualityMeasurement.Scope
	scope.Model = "different-wire-model"
	measurement, probe := *sample.PelicanConfig.QualityMeasurement, *sample.PelicanConfig.AvailabilityResult
	measurement.Scope, probe.Scope = &scope, &scope
	sample.PelicanConfig.QualityMeasurement, sample.PelicanConfig.AvailabilityResult = &measurement, &probe
	saveProcurementQualityRound(t, plan, sample)
	preview, err := assertions.Type[service.ProcurementCatalogRepository](t, NewChannelRepository(integrationDB)).PreviewProcurementClassification(t.Context(), &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{request}})
	require.NoError(t, err)
	require.Equal(t, "unknown", preview.Results[0].Quality.Status)
	require.Equal(t, 2, preview.Results[0].Quality.Samples)
	require.Equal(t, 1, preview.Results[0].Quality.ValidSamples)
}

func TestProcurementAvailabilityPreviewSQLSameSnapshot(t *testing.T) {
	plan, sample := qualityRouteFixture(t, false)
	plans := NewScheduledTestPlanRepository(integrationDB)
	plan.PelicanConfig.Availability = &service.AvailabilityPolicy{ValidForSeconds: 60}
	next := time.Now().UTC().Add(-time.Second)
	plan.NextRunAt = &next
	var err error
	plan, err = plans.Update(t.Context(), plan)
	require.NoError(t, err)
	scope := *sample.PelicanConfig.QualityMeasurement.Scope
	scope.ServiceTier, scope.ReasoningEffort = "unspecified", "unspecified"
	command := &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: scope}}}
	policy := &service.ProcurementPolicy{Version: 5, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "current_state"}
	product, err := integrationEntClient.Group.Create().SetName("latest-availability-preview").SetPlatform("openai").SetRateMultiplier(.15).SetProfitControlEnabled(true).SetProcurementPolicy(policy).Save(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM groups WHERE id=$1`, product.ID)
	})
	command.ProductGroupID = &product.ID
	repo := assertions.Type[service.ProcurementCatalogRepository](t, NewChannelRepository(integrationDB))
	publish := func(status string) {
		t.Helper()
		plan, err = plans.GetByID(t.Context(), plan.ID)
		require.NoError(t, err)
		require.NotNil(t, plan.NextRunAt)
		now := time.Now().UTC().Truncate(time.Microsecond)
		until := now.Add(time.Minute)
		claimed, claimErr := plans.ClaimPelican(t.Context(), plan, now, until, *plan.NextRunAt)
		require.NoError(t, claimErr)
		require.True(t, claimed)
		var finished time.Time
		require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT clock_timestamp()-interval '1 second'`).Scan(&finished))
		probe := &service.AvailabilityProbeResult{Version: 1, Status: status, StartedAt: finished.Add(-time.Second), FinishedAt: finished, Scope: &scope}
		action, writeErr := plans.ApplyAvailabilityOutcomes(t.Context(), plan, until, []service.AvailabilityModelOutcome{{ModelID: plan.ModelID, Probe: probe}})
		require.NoError(t, writeErr)
		require.Equal(t, "observed", action)
		require.NoError(t, plans.FinishPelican(t.Context(), plan.ID, until, time.Now()))
	}
	assertState := func(want string) {
		t.Helper()
		result, readErr := repo.PreviewProcurementClassification(t.Context(), command)
		require.NoError(t, readErr)
		require.Len(t, result.Results, 1)
		row := result.Results[0]
		require.Equal(t, want, row.Availability.Status)
		require.Equal(t, result.ObservedAt, row.Availability.EvaluatedAt)
		require.Equal(t, want, row.Product.Availability.State)
		require.Equal(t, "not_required", row.Product.AnswerQuality.State)
		require.NotNil(t, row.Product.EvaluatedGates)
		require.Equal(t, result.ObservedAt, row.Product.EvaluatedGates.EvaluatedAt)
		require.Equal(t, 3, row.Product.EvaluatedGates.RequiredGates)
		require.Equal(t, "not_associated", row.Product.State)
		require.Equal(t, "fail", row.Product.EvaluatedGates.State)
		require.Equal(t, "price_constraints_failed", row.Product.EvaluatedGates.Reason)
		require.Equal(t, 1+map[string]int{"pass": 1}[want], row.Product.EvaluatedGates.PassedGates)
		require.Equal(t, "unknown", row.Quality.ModelIdentity)
		require.Equal(t, "not_evaluated", row.Qualification)
		raw, encodeErr := json.Marshal(result)
		require.NoError(t, encodeErr)
		for _, private := range []string{"private-route-fixture", "route.invalid", "connection_id", "fingerprint", "response_text"} {
			require.NotContains(t, string(raw), private)
		}
	}
	assertState("unknown")
	publish("pass")
	assertState("pass")
	publish("fail")
	assertState("fail")
	publish("pass")
	assertState("pass")
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	assertState("unknown")
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	assertState("pass")
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET availability_fault_version=availability_fault_version+1 WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	assertState("unknown")
	publish("pass")
	assertState("pass")
	// Multiple request scopes share one authoritative account read, never a
	// duplicated sample or an automatically issued paid detection.
	original := command.Requests[0]
	for len(command.Requests) < 100 {
		command.Requests = append(command.Requests, original)
	}
	preview, err := repo.PreviewProcurementClassification(t.Context(), command)
	require.NoError(t, err)
	require.Len(t, preview.Results, 100)
	for _, row := range preview.Results {
		require.Equal(t, "pass", row.Availability.Status)
		require.Equal(t, preview.ObservedAt, row.Availability.EvaluatedAt)
	}
	var count int
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM scheduled_test_results WHERE plan_id=$1`, plan.ID).Scan(&count))
	require.Zero(t, count)
}
