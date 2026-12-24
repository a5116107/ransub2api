//go:build integration

package repository

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestProcurementSourceObservationPostgresNativeEvidenceAndZeroOutbound(t *testing.T) {
	ctx := t.Context()
	plan, sample := procurementQualityFixture(t)
	var sends atomic.Int64
	var replyOK atomic.Bool
	var cacheTesting, animationTesting atomic.Bool
	var cacheCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if !replyOK.Load() {
			w.WriteHeader(500)
			return
		}
		if animationTesting.Load() {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"<svg></svg>"}

data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":20,"output_tokens":8,"total_tokens":28}}}

`)
			return
		}
		if cacheTesting.Load() {
			read := 0
			if cacheCalls.Add(1) > 1 {
				read = 1600
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\n")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":%d},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n", read)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"fixture response"}]}],"usage":{"input_tokens":1000,"output_tokens":32,"input_tokens_details":{"cached_tokens":750},"output_tokens_details":{"reasoning_tokens":0}}}}`)
	}))
	t.Cleanup(upstream.Close)
	credentials, err := json.Marshal(map[string]any{"api_key": "private-source-observation", "base_url": upstream.URL, "header_override_enabled": true, "header_overrides": map[string]string{"X-Sub2API-Group-ID": "42"}})
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET credentials=$2 WHERE id=$1`, plan.AccountID, string(credentials))
	require.NoError(t, err)
	// Freeze the fixture after selecting its actual route, as the native
	// quality runner does. This is saved evidence, not a live supplier probe.
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	fingerprint, err := accountRouteFingerprint(ctx, tx, plan.AccountID, false)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	sample.QualityRouteEvidence.Fingerprint = hex.EncodeToString(fingerprint[:])
	// This fixture represents a new capture after selecting the fixed group.
	// Legacy v1 evidence deliberately remains unknown for that selector.
	sample.QualityRouteEvidence.Version = service.QualityRouteEvidenceVersion
	saveProcurementQualityRound(t, plan, sample)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('observation source','openai') RETURNING id`).Scan(&groupID))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM groups WHERE id=$1`, groupID)
	})
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, plan.AccountID, groupID)
	require.NoError(t, err)
	var at time.Time
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()-interval '1 second'`).Scan(&at))
	fresh := at.Add(time.Hour)
	declaration := map[string]any{"schema_version": 1, "source_version": "saved-observation-v1", "observed_at": at, "expires_at": fresh, "entries": []any{map[string]any{"model": plan.ModelID, "protocol": "responses_http", "service_tier": "unspecified", "reasoning_effort": "unspecified", "context": "all", "group_rate_applies": true}}}
	snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &fresh, Data: map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": "42", "resolved_rate_multiplier": 0.5, "peak_rate_enabled": false, "observed_at": at.Format(time.RFC3339Nano), "rate_applicability": declaration}}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(COALESCE(extra,'{}'),'{upstream_billing_probe}',$2) WHERE id=$1`, plan.AccountID, string(raw))
	require.NoError(t, err)
	repo := assertions.Type[*channelRepository](t, NewChannelRepository(integrationDB))
	mapping, err := repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "observation-source", SiteName: "Observation source", Platform: "openai", ExternalGroupID: "42", LocalGroupID: groupID, AccountID: plan.AccountID, Confirm: true})
	require.NoError(t, err)
	require.Equal(t, "receipt_confirmed", mapping.Evidence.Selection.Status)
	require.Equal(t, "declared", mapping.Evidence.Models.Status)
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM procurement_supplier_sites WHERE id=$1`, mapping.SourceSiteID)
	})
	command := &service.ProcurementPreviewCommand{SourceMapping: &service.ProcurementSourceObservationSelection{ID: mapping.ID, Revision: mapping.Revision, GroupRevision: mapping.SourceGroupRevision, SiteRevision: mapping.SiteRevision}, Requests: []service.ProfitPreviewRequestScope{{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: *sample.PelicanConfig.QualityMeasurement.Scope}}}
	read := func() service.ProcurementScopeClassification {
		t.Helper()
		out, err := repo.PreviewProcurementClassification(ctx, command)
		require.NoError(t, err)
		require.Len(t, out.Results, 1)
		require.Equal(t, "not_evaluated", out.Results[0].Qualification)
		require.False(t, out.Results[0].SourceObservation.Dispatchable)
		if out.Results[0].SourceObservation.State == "matching" {
			require.NotNil(t, out.Results[0].Traffic)
		}
		return out.Results[0]
	}
	require.Equal(t, "matching", read().SourceObservation.State)
	require.Equal(t, "source_scope_matching", read().SourceObservation.Reason)
	t.Run("model performance", func(t *testing.T) {
		baseline := sends.Load()
		require.Equal(t, "ready", read().Performance.Status)
		plans := NewScheduledTestPlanRepository(integrationDB)
		history, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: plan.AccountID, ModelID: "edited-model", Enabled: false, CronExpression: "*/30 * * * *", MaxResults: 200,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", ModelID: "edited-model", Prompt: "animation", ParallelCount: 1}})
		require.NoError(t, err)
		t.Cleanup(func() {
			_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM scheduled_test_plans WHERE id=$1`, history.ID)
		})
		var now time.Time
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now))
		// Use the ordinary result store, including the private quality envelope.
		frozen, err := json.Marshal(sample)
		require.NoError(t, err)
		for _, variant := range []string{"pass", "mismatch", "ungraded", "error", "legacy", "other model", "other tier", "other route", "before registration", "custom question", "other channel"} {
			var r service.ScheduledTestResult
			require.NoError(t, json.Unmarshal(frozen, &r))
			c := r.PelicanConfig
			c.Prompt = service.CandyPrompt
			r.PlanID, r.QualityRoundID, r.ResponseText = history.ID, "", "21"
			proof := *sample.QualityRouteEvidence
			r.QualityRouteEvidence = &proof
			when := now
			switch variant {
			case "mismatch":
				r.Status, r.ErrorMessage, r.QualityJudgment.Verdict, r.ResponseText = "failed", "answer_mismatch", "incorrect", "29"
				zero := 0.0
				c.QualityMeasurement.Dimensions["answer_correctness"] = service.QualityDimensionMeasurement{Status: "fail", Reason: "graded_incorrect", SampleCount: 1, Score: &zero}
			case "ungraded":
				r.Status, r.ErrorMessage, r.QualityJudgment.Verdict = "failed", "judge_unavailable", "unknown"
			case "error":
				r.Status, r.ErrorMessage, c.AvailabilityResult.Status, r.ResponseText = "failed", "timeout", "fail", ""
			case "legacy":
				r.QualityRouteEvidence = nil
			case "other model":
				c.ModelID = "sibling"
			case "other tier":
				c.AvailabilityResult.Scope.ServiceTier, c.QualityMeasurement.Scope.ServiceTier = "priority", "priority"
			case "other route":
				proof.Fingerprint = strings.Repeat("d", 64)
			case "before registration":
				when = mapping.UpdatedAt.Add(-time.Second)
			case "custom question":
				c.Prompt = "not candy"
			case "other channel":
				c.TestChannel = "bps"
			}
			r.StartedAt, r.FinishedAt, proof.ObservedAt = when, when, when
			c.AvailabilityResult.StartedAt, c.AvailabilityResult.FinishedAt = when, when
			c.QualityMeasurement.ObservedAt, c.QualityMeasurement.CompletedAt = when, when
			_, err = NewScheduledTestResultRepository(integrationDB).Create(ctx, &r)
			require.NoError(t, err)
		}
		stats := read().Performance
		require.Equal(t, "ready", stats.Status)
		require.Equal(t, 1, stats.Unscoped)
		require.Len(t, stats.Points, 4)
		for i, state := range []string{"pass", "mismatch", "unknown", "error"} {
			require.Equal(t, "candy", stats.Points[i].Kind)
			require.Equal(t, state, stats.Points[i].State)
		}
		raw, err := json.Marshal(stats)
		require.NoError(t, err)
		for _, secret := range []string{"answer_mismatch", "timeout", "prompt", "_route", "fingerprint", service.CandyPrompt} {
			require.NotContains(t, string(raw), secret)
		}
		_, err = integrationDB.ExecContext(ctx, `INSERT INTO scheduled_test_results(plan_id,status,response_text,error_message,latency_ms,started_at,finished_at,pelican_config,quality_judgment)
        SELECT plan_id,status,response_text,error_message,latency_ms,started_at,finished_at,pelican_config,quality_judgment FROM
        (SELECT * FROM scheduled_test_results WHERE plan_id=$1 ORDER BY id LIMIT 1) r CROSS JOIN generate_series(1,101)`, history.ID)
		require.NoError(t, err)
		stats = read().Performance
		require.Len(t, stats.Points, 100)
		for _, point := range stats.Points {
			require.Equal(t, "pass", point.State)
		}
		require.Equal(t, baseline, sends.Load())
	})
	t.Run("physical animation history", func(t *testing.T) {
		cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowPrivateHosts: true, AllowInsecureHTTP: true}}}
		accounts := NewAccountRepository(integrationEntClient, integrationDB, nil)
		account, err := accounts.GetByID(ctx, plan.AccountID)
		require.NoError(t, err)
		tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, NewHTTPUpstream(cfg), cfg, nil)
		tester.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(NewMonitoringProbeBudgetRepository(integrationDB)))
		c, err := service.NewPelicanQuestion()
		require.NoError(t, err)
		c.ParallelCount, c.ReasoningEffort = 1, "low"
		plans := NewScheduledTestPlanRepository(integrationDB)
		history, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: plan.AccountID, ModelID: plan.ModelID, Enabled: false, CronExpression: "*/30 * * * *", MaxResults: 100, PelicanConfig: c})
		require.NoError(t, err)
		t.Cleanup(func() {
			_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM scheduled_test_plans WHERE id=$1`, history.ID)
		})
		old := replyOK.Swap(true)
		animationTesting.Store(true)
		t.Cleanup(func() { replyOK.Store(old); animationTesting.Store(false) })
		r, err := tester.RunPelicanBackground(ctx, plan.AccountID, plan.ModelID, c)
		require.NoError(t, err)
		require.Equal(t, "success", r.Status, r.ErrorMessage)
		require.NotNil(t, r.PerformanceRoute())
		require.Nil(t, r.QualityRouteEvidence)
		r.PlanID = history.ID
		saved, err := NewScheduledTestResultRepository(integrationDB).Create(ctx, r)
		require.NoError(t, err)
		require.Nil(t, saved.PerformanceRoute(), "public history cannot mint private evidence")
		baseline := sends.Load()
		tx, err := integrationDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		req := command.Requests[0]
		req.Scope = *r.PelicanConfig.AvailabilityResult.Scope
		at := r.FinishedAt.Add(time.Second)
		stats := readProcurementPerformance(ctx, tx, mapping, account, req, at)
		require.Equal(t, "ready", stats.Status)
		require.Len(t, stats.Points, 1, "missing physical result; unscoped=%d", stats.Unscoped)
		require.Equal(t, "pelican", stats.Points[0].Kind)
		require.Equal(t, "pass", stats.Points[0].State)
		req.Scope.Stream = !req.Scope.Stream
		require.Empty(t, readProcurementPerformance(ctx, tx, mapping, account, req, at).Points)
		req.Scope.Capability = "client_function"
		require.Equal(t, "scope_not_covered", readProcurementPerformance(ctx, tx, mapping, account, req, at).Status)
		require.Equal(t, baseline, sends.Load())
	})
	t.Run("traffic", func(t *testing.T) {
		f := newChannelOperationsFixture(t)
		traceFixture := *f
		traceFixture.account = plan.AccountID
		account, err := NewAccountRepository(integrationEntClient, integrationDB, nil).GetByID(ctx, plan.AccountID)
		require.NoError(t, err)
		expected := service.ProcurementSourceTrafficRequest(account, command.Requests[0].Scope)
		require.NotNil(t, expected)
		require.Equal(t, "no_samples", read().Traffic.Status, "empty or old data is not a query failure or a zero cache rate")
		var started time.Time
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&started))
		collector := requesttiming.New(time.Now(), 2)
		captureCtx := requesttiming.With(requesttiming.WithTrafficSource(ctx, requesttiming.TrafficGateway), collector)
		transport := NewHTTPUpstream(&config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}})
		for _, succeed := range []bool{false, true} {
			replyOK.Store(succeed)
			body := fmt.Sprintf(`{"model":%q,"stream":%t,"input":"fixture"}`, expected.Model, expected.Stream)
			req, err := http.NewRequestWithContext(captureCtx, http.MethodPost, upstream.URL+"/v1/responses", strings.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer private-source-observation")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Sub2API-Group-ID", "42")
			req, logical := requesttiming.StartAttempt(req, account.ID, 0)
			requesttiming.RecordAccountRoute(req.Context(), fingerprint)
			response, err := transport.Do(req, "", account.ID, 1)
			require.NoError(t, err)
			payload, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			if succeed {
				responseCtx := requesttiming.ResponseContext(req.Context(), response)
				require.True(t, requesttiming.Content(responseCtx, payload))
				requesttiming.Output(responseCtx, true, true, "completed")
				requesttiming.Outcome(captureCtx, "success", false)
			}
			require.NoError(t, response.Body.Close())
			logical.Response(response, nil)
		}
		replyOK.Store(false)
		collector.Finish(http.StatusOK, false)
		var captured requesttiming.Snapshot
		collector.WhenFinished(func(s requesttiming.Snapshot) { captured = s })
		require.NotEmpty(t, captured.TraceID)
		writeUpstreamAttemptWaits(t, &traceFixture, started, captured)
		baseline := sends.Load()
		stat := read().Traffic
		require.Equal(t, "observed", stat.Status, "the original decoder, persisted trace and source reader must agree")
		require.EqualValues(t, 2, gjson.GetBytes(stat.Stats, "attempts").Int())
		require.EqualValues(t, 1, gjson.GetBytes(stat.Stats, "logical_requests").Int())
		require.EqualValues(t, 1, gjson.GetBytes(stat.Stats, "failed").Int(), "recovered unbilled failure remains visible")
		require.EqualValues(t, 1, gjson.GetBytes(stat.Stats, "succeeded").Int())
		require.EqualValues(t, 750, gjson.GetBytes(stat.Stats, "raw_cache.read_tokens").Int())
		require.InDelta(t, 0.75, gjson.GetBytes(stat.Stats, "raw_cache.token_read_rate").Float(), 1e-9)
		require.False(t, stat.WindowFrom.Before(mapping.UpdatedAt))
		frozen, err := json.Marshal(captured)
		require.NoError(t, err)
		for _, variant := range []string{"credential", "route", "model", "tier", "effort", "stream", "encrypted", "summary", "verbosity", "legacy", "detection", "unknown_entry", "before_registration"} {
			var altered requesttiming.Snapshot
			require.NoError(t, json.Unmarshal(frozen, &altered))
			for i := range altered.Attempts {
				a := &altered.Attempts[i]
				if a.Kind != "http" {
					continue
				}
				switch variant {
				case "credential":
					a.UpstreamCredential.Fingerprint = strings.Repeat("c", 64)
				case "route":
					a.RouteFingerprint = strings.Repeat("d", 64)
				case "model":
					a.UpstreamRequest.Model = "different-model"
				case "tier":
					a.UpstreamRequest.ServiceTier = "priority"
				case "effort":
					a.UpstreamRequest.ReasoningEffort = "high"
				case "stream":
					a.UpstreamRequest.Stream = !a.UpstreamRequest.Stream
				case "encrypted":
					a.UpstreamRequest.EncryptedContent = "requested"
				case "summary":
					a.UpstreamRequest.ReasoningSummary = "auto"
				case "verbosity":
					a.UpstreamRequest.TextVerbosity = "low"
				case "legacy":
					a.UpstreamRequest.Version, a.UpstreamRequest.ReasoningSummary, a.UpstreamRequest.EncryptedContent, a.UpstreamRequest.TextVerbosity = 1, "", "", ""
				}
			}
			if variant == "detection" {
				altered.TrafficSource.Source, altered.TrafficSource.Kind = requesttiming.TrafficAccountTest, "synthetic"
			}
			if variant == "unknown_entry" {
				altered.TrafficSource = nil
			}
			at := started
			if variant == "before_registration" {
				at = mapping.UpdatedAt.Add(-time.Second)
			}
			writeUpstreamAttemptWaits(t, &traceFixture, at, altered)
		}
		// A second copy with colliding IDs must not inflate procurement evidence,
		// even when the colliding entries have an unsupported transport.
		ambiguous := writeUpstreamAttemptWaits(t, &traceFixture, started, captured)
		_, err = integrationDB.ExecContext(ctx, `UPDATE request_connection_traces SET detail=jsonb_set(detail,'{physical_upstream,attempts}',
   (detail#>'{physical_upstream,attempts}') || (SELECT jsonb_agg(item || '{"transport":"invalid"}'::jsonb)
    FROM jsonb_array_elements(detail#>'{physical_upstream,attempts}') item)) WHERE trace_id=$1`, ambiguous)
		require.NoError(t, err)
		stat = read().Traffic
		require.EqualValues(t, 2, gjson.GetBytes(stat.Stats, "attempts").Int(), "different key, options, entry point and registration epoch must not mix")
		var originalUpdated time.Time
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT updated_at FROM procurement_supplier_groups WHERE id=$1`, mapping.SourceGroupID).Scan(&originalUpdated))
		_, err = integrationDB.ExecContext(ctx, `UPDATE procurement_supplier_groups SET revision=revision+1,updated_at=clock_timestamp() WHERE id=$1`, mapping.SourceGroupID)
		require.NoError(t, err)
		command.SourceMapping.GroupRevision++
		changed := read().Traffic
		require.Equal(t, "no_samples", changed.Status, "source revisions do not inherit previously attributed traffic")
		require.True(t, changed.WindowFrom.After(started))
		_, err = integrationDB.ExecContext(ctx, `UPDATE procurement_supplier_groups SET revision=$2,updated_at=$3 WHERE id=$1`, mapping.SourceGroupID, mapping.SourceGroupRevision, originalUpdated)
		require.NoError(t, err)
		command.SourceMapping.GroupRevision--
		require.Equal(t, "observed", read().Traffic.Status)
		raw, err := json.Marshal(stat)
		require.NoError(t, err)
		for _, secret := range []string{"private-source-observation", upstream.URL, "credential_fingerprint", "route_fingerprint", "request_scope"} {
			require.NotContains(t, string(raw), secret)
		}
		renamed := false
		t.Cleanup(func() {
			if renamed {
				_, _ = integrationDB.ExecContext(context.Background(), `ALTER TABLE source_traffic_trace_fault RENAME TO request_connection_traces`)
			}
		})
		_, err = integrationDB.ExecContext(ctx, `ALTER TABLE request_connection_traces RENAME TO source_traffic_trace_fault`)
		require.NoError(t, err)
		renamed = true
		partial := read()
		require.Equal(t, "query_failed", partial.Traffic.Status)
		require.Nil(t, partial.Traffic.Stats)
		require.Equal(t, "pass", partial.Quality.Status, "a new observation fault must not discard other readable tests")
		_, err = integrationDB.ExecContext(ctx, `ALTER TABLE source_traffic_trace_fault RENAME TO request_connection_traces`)
		require.NoError(t, err)
		renamed = false
		require.Equal(t, "observed", read().Traffic.Status)
		require.Equal(t, baseline, sends.Load(), "all observation reads are zero-outbound")
	})
	t.Run("cache history uses latest attempt and current route without sending", func(t *testing.T) {
		wasOK := replyOK.Load()
		wasStream := command.Requests[0].Scope.Stream
		command.Requests[0].Scope.Stream = true
		replyOK.Store(true)
		t.Cleanup(func() { replyOK.Store(wasOK); cacheTesting.Store(false); command.Requests[0].Scope.Stream = wasStream })
		initial := read().CacheProbe
		require.NotNil(t, initial)
		require.Equal(t, "not_observed", initial.Status)
		plans := NewScheduledTestPlanRepository(integrationDB)
		cachePlan, createErr := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: plan.AccountID, ModelID: plan.ModelID, Enabled: false, CronExpression: "*/30 * * * *", MaxResults: 10,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ModelID: plan.ModelID, ParallelCount: 1,
				CacheProbeEvidenceValidForSeconds: 7200, CacheProbe: &service.UpstreamCacheProbeInput{Model: plan.ModelID, PrefixBlocks: 16, IntervalsMS: []int{0, 0}, TimeoutSeconds: 10}}})
		require.NoError(t, createErr)
		t.Cleanup(func() {
			_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM scheduled_test_plans WHERE id=$1`, cachePlan.ID)
		})
		// The ordinary observer and this cache plan share the original account
		// lease without sharing configurations or generating a second send.
		holder, createErr := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: plan.AccountID, ModelID: plan.ModelID, Enabled: true, CronExpression: "*/5 * * * *", MaxResults: 10,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", ModelID: plan.ModelID, Prompt: "42", ParallelCount: 1}})
		require.NoError(t, createErr)
		t.Cleanup(func() {
			_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM scheduled_test_plans WHERE id=$1`, holder.ID)
		})
		claimTime := time.Now().UTC().Truncate(time.Microsecond)
		until, next := claimTime.Add(time.Minute), claimTime.Add(time.Hour)
		_, createErr = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true,next_run_at=$2 WHERE id IN ($1,$3)`, cachePlan.ID, claimTime.Add(-time.Minute), holder.ID)
		require.NoError(t, createErr)
		holder, createErr = plans.GetByID(ctx, holder.ID)
		require.NoError(t, createErr)
		cachePlan, createErr = plans.GetByID(ctx, cachePlan.ID)
		require.NoError(t, createErr)
		beforeClaims := sends.Load()
		claimed, claimErr := plans.ClaimPelican(ctx, holder, claimTime, until, next)
		require.NoError(t, claimErr)
		require.True(t, claimed)
		peer := NewScheduledTestPlanRepository(integrationDB)
		claimed, claimErr = peer.ClaimPelican(ctx, cachePlan, claimTime, until, next)
		require.NoError(t, claimErr)
		require.False(t, claimed, "cache probes cannot bypass another native monitor's account lease")
		require.NoError(t, plans.FinishPelican(ctx, holder.ID, until, claimTime))
		claimed, claimErr = peer.ClaimPelican(ctx, cachePlan, claimTime, until, next)
		require.NoError(t, claimErr)
		require.True(t, claimed, "cache probes become claimable after the other native monitor releases")
		_, claimErr = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=$2 WHERE id=$1`, holder.ID, claimTime.Add(-time.Minute))
		require.NoError(t, claimErr)
		holder, claimErr = plans.GetByID(ctx, holder.ID)
		require.NoError(t, claimErr)
		claimed, claimErr = plans.ClaimPelican(ctx, holder, claimTime, until, next)
		require.NoError(t, claimErr)
		require.False(t, claimed, "the ordinary monitor also respects the cache probe's active lease")
		require.NoError(t, peer.FinishPelican(ctx, cachePlan.ID, until, claimTime))
		claimed, claimErr = plans.ClaimPelican(ctx, holder, claimTime, until, next)
		require.NoError(t, claimErr)
		require.True(t, claimed)
		require.NoError(t, plans.FinishPelican(ctx, holder.ID, until, claimTime))
		require.Equal(t, beforeClaims, sends.Load(), "claim/release checks are zero-outbound")
		cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowPrivateHosts: true, AllowInsecureHTTP: true}}}
		budget := NewMonitoringProbeBudgetRepository(integrationDB)
		tester := service.NewAccountTestService(NewAccountRepository(integrationEntClient, integrationDB, nil), nil, nil, nil, nil, NewHTTPUpstream(cfg), cfg, nil)
		tester.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
		cacheTesting.Store(true)
		measurement, probeErr := tester.RunPelicanBackground(ctx, plan.AccountID, plan.ModelID, cachePlan.PelicanConfig)
		cacheTesting.Store(false)
		require.NoError(t, probeErr)
		require.Equal(t, "success", measurement.Status, "%+v", measurement.PelicanConfig.CacheProbeResult)
		require.NotNil(t, measurement.QualityRouteEvidence)
		measurement.PlanID = cachePlan.ID
		_, saveErr := NewScheduledTestResultRepository(integrationDB).Create(ctx, measurement)
		require.NoError(t, saveErr)
		require.Equal(t, "unknown", read().CacheProbe.Validity.State, "a manually saved measurement cannot invent the runner's rule binding")
		_, saveErr = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, cachePlan.ID)
		require.NoError(t, saveErr)
		cachePlan, saveErr = plans.GetByID(ctx, cachePlan.ID)
		require.NoError(t, saveErr)
		cacheTesting.Store(true)
		runner := service.NewScheduledTestRunnerService(plans, service.NewScheduledTestService(plans, NewScheduledTestResultRepository(integrationDB)), tester, nil, cfg)
		require.True(t, runner.RunQuotaScheduledPlanForTesting(ctx, cachePlan))
		runner.Stop()
		cacheTesting.Store(false)
		history, saveErr := NewScheduledTestResultRepository(integrationDB).ListByPlanID(ctx, cachePlan.ID, 10)
		require.NoError(t, saveErr)
		require.Len(t, history, 2)
		saved := history[0]
		require.Equal(t, "success", saved.Status)
		require.Eventually(t, func() bool {
			var reached bool
			err := integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()>=$1::timestamptz`, saved.FinishedAt).Scan(&reached)
			return err == nil && reached
		}, 2*time.Second, 10*time.Millisecond)
		baseline := sends.Load()
		matched := read().CacheProbe
		require.Equal(t, "historical", matched.Status)
		require.Equal(t, "matching", matched.ScopeStatus)
		require.Equal(t, "matching", matched.Validity.Route.Status)
		require.Equal(t, "current", matched.Validity.State, "%+v", matched.Validity)
		require.Equal(t, 2, matched.Validity.Version)
		require.Equal(t, saved.ID, matched.ResultID)
		require.NotNil(t, matched.Run.Reuse)
		command.Requests[0].Scope.Stream = false
		require.Equal(t, "different", read().CacheProbe.ScopeStatus)
		command.Requests[0].Scope.Stream = true
		latest := &service.ScheduledTestResult{PlanID: cachePlan.ID, Status: "skipped", StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC()}
		raw, encodeErr := json.Marshal(saved.PelicanConfig)
		require.NoError(t, encodeErr)
		require.NoError(t, json.Unmarshal(raw, &latest.PelicanConfig))
		run := latest.PelicanConfig.CacheProbeResult
		run.StartedAt, run.FinishedAt = latest.StartedAt, &latest.FinishedAt
		run.Status, run.Verdict, run.Reason = "deferred", "insufficient", "budget_deferred"
		run.ColdBaseline, run.RouteContinuity = "not_observed", "not_observed"
		run.Rounds, run.Reuse, run.RequestHitRate, run.TokenHitRate, run.ObservedWarmRounds = []service.UpstreamCacheProbeRound{}, nil, nil, nil, 0
		latest, saveErr = NewScheduledTestResultRepository(integrationDB).Create(ctx, latest)
		require.NoError(t, saveErr)
		deferred := read().CacheProbe
		require.Equal(t, latest.ID, deferred.ResultID, "do not fall back to the prior green sample")
		require.Equal(t, "deferred", deferred.Run.Status)
		require.Equal(t, "unknown", deferred.Validity.Route.Status)
		require.Equal(t, "unknown", deferred.Validity.State)
		require.Equal(t, "unknown", deferred.ScopeStatus)
		_, saveErr = integrationDB.ExecContext(ctx, `DELETE FROM scheduled_test_results WHERE id=$1`, latest.ID)
		require.NoError(t, saveErr)
		require.Equal(t, saved.ID, read().CacheProbe.ResultID)
		command.SourceMapping.GroupRevision++
		require.Nil(t, read().CacheProbe, "unconfirmed sources retain no linked conclusions")
		command.SourceMapping.GroupRevision--
		for range 2 {
			require.Equal(t, "matching", read().CacheProbe.Validity.Route.Status)
		}
		require.Equal(t, baseline, sends.Load(), "source history reads never probe the supplier")
		if path := os.Getenv("SUB2API_TEST_CACHE_SOURCE_FIXTURE"); path != "" {
			preview, readErr := repo.PreviewProcurementClassification(ctx, command)
			require.NoError(t, readErr)
			encoded, encodeErr := json.Marshal(map[string]any{"preview": preview, "mapping": mapping, "command": command})
			require.NoError(t, encodeErr)
			require.NoError(t, os.WriteFile(path, encoded, 0600))
		}
		public, encodeErr := json.Marshal(matched)
		require.NoError(t, encodeErr)
		for _, secret := range []string{"private-source", "fingerprint", "_quality_observed_route", upstream.URL} {
			require.NotContains(t, string(public), secret)
		}
	})
	outboundBaseline := sends.Load()
	require.NotNil(t, read().Traffic)
	require.Equal(t, "no_samples", read().Traffic.Status)
	require.Empty(t, read().Traffic.Stats, "absence of retained gateway attempts is not a zero cache or success rate")
	quality := read().Quality
	require.Equal(t, "pass", quality.Status, "native quality evidence: %+v", quality)
	require.Equal(t, "not_configured", read().Availability.Status)
	plans := NewScheduledTestPlanRepository(integrationDB)
	due := time.Now().UTC().Add(-time.Minute)
	availabilityPlan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: plan.AccountID, ModelID: plan.ModelID, Enabled: true, CronExpression: "*/5 * * * *", MaxResults: 20, NextRunAt: &due,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", ModelID: plan.ModelID, Prompt: "42", ParallelCount: 1, Availability: &service.AvailabilityPolicy{ValidForSeconds: 60}}})
	require.NoError(t, err)
	publishAvailability := func(status string) {
		t.Helper()
		current, err := plans.GetByID(ctx, availabilityPlan.ID)
		require.NoError(t, err)
		now := time.Now().UTC().Truncate(time.Microsecond)
		until := now.Add(time.Minute)
		current.TriggerSource = "upstream_5xx"
		claimed, err := plans.ClaimPelican(ctx, current, now, until, now.Add(time.Hour))
		require.NoError(t, err)
		require.True(t, claimed)
		var finished time.Time
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()-interval '1 millisecond'`).Scan(&finished))
		action, err := plans.ApplyAvailabilityOutcomes(ctx, current, until, []service.AvailabilityModelOutcome{{ModelID: plan.ModelID, Probe: &service.AvailabilityProbeResult{Version: 1, Status: status, Reason: "completed_response", StartedAt: finished, FinishedAt: finished, AttemptCount: 1, Scope: &command.Requests[0].Scope}}})
		require.NoError(t, err)
		require.Equal(t, "observed", action)
		// Apply-only fixtures do not carry a host-captured private selector proof.
		// Mark this synthetic decision explicitly as v2, as the native HTTP
		// runner does; missing versions remain unknown in read regressions.
		_, err = integrationDB.ExecContext(ctx, `UPDATE account_availability_states SET state=jsonb_set(state,'{decision_route_version}',to_jsonb($2::int)) WHERE plan_id=$1`, current.ID, service.QualityRouteEvidenceVersion)
		require.NoError(t, err)
		require.NoError(t, plans.FinishPelican(ctx, current.ID, until, time.Now()))
	}
	for _, status := range []string{"pass", "fail", "pass"} {
		publishAvailability(status)
		require.Equal(t, status, read().Availability.Status)
		require.Equal(t, "pass", read().Quality.Status, "availability failure does not invent an answer-quality failure")
	}
	t.Run("registered source and saved product share one authority snapshot", func(t *testing.T) {
		var originalExtra string
		var originalRate, originalSale *float64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT extra::text FROM accounts WHERE id=$1`, plan.AccountID).Scan(&originalExtra))
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT rate_multiplier,group_rate_multiplier FROM accounts WHERE id=$1`, plan.AccountID).Scan(&originalRate, &originalSale))
		_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET rate_multiplier=0.5,group_rate_multiplier=1,extra=extra||'{"upstream_billing_probe_enabled":true,"upstream_billing_rate_sync_enabled":true}'::jsonb WHERE id=$1`, plan.AccountID)
		require.NoError(t, err)
		var productID, otherGroup int64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled,profit_min_margin) VALUES('source product','openai',2,true,0.1) RETURNING id`).Scan(&productID))
		require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('another source','openai') RETURNING id`).Scan(&otherGroup))
		defer func() {
			command.ProductGroupID, command.EvaluateCandidate = nil, false
			_, _ = integrationDB.ExecContext(context.Background(), `UPDATE accounts SET extra=$2,rate_multiplier=$3,group_rate_multiplier=$4 WHERE id=$1`, plan.AccountID, originalExtra, originalRate, originalSale)
			_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM groups WHERE id IN ($1,$2)`, productID, otherGroup)
		}()
		_, err = integrationDB.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, plan.AccountID, otherGroup)
		require.NoError(t, err)
		policy := &domain.ProcurementPolicy{Version: 6, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "current_answer", Availability: "current_state", SourceGroupIDs: []int64{groupID}}
		save := func(sourceID int64) {
			t.Helper()
			policy.SourceGroupIDs = []int64{sourceID}
			raw, err := json.Marshal(policy)
			require.NoError(t, err)
			_, err = integrationDB.ExecContext(ctx, `UPDATE groups SET procurement_policy=$2 WHERE id=$1`, productID, string(raw))
			require.NoError(t, err)
		}
		save(groupID)
		command.ProductGroupID, command.EvaluateCandidate = &productID, true
		current := read()
		require.Equal(t, 3, current.Product.Version)
		require.Equal(t, 6, current.Product.EvaluatedGates.Version)
		require.Equal(t, "pass", current.Product.EvaluatedGates.State, "%+v", current.Product.EvaluatedGates)
		require.False(t, current.Product.Candidate.InProduct)
		require.Equal(t, groupID, current.Product.SourceApproval.LocalGroupID)
		require.Same(t, current.SourceObservation, current.Product.SourceObservation)
		save(otherGroup)
		other := read()
		require.Equal(t, "pass", other.Product.Candidate.SourceState, "the same account is in another approved group")
		require.Equal(t, "fail", other.Product.SourceApproval.State, "that does not approve the selected registered group")
		require.Equal(t, "source_group_failed", other.Product.EvaluatedGates.Reason)
		save(groupID)
		require.Equal(t, "pass", read().Product.EvaluatedGates.State)
		publishAvailability("fail")
		require.Equal(t, "availability_failed", read().Product.EvaluatedGates.Reason)
		publishAvailability("pass")
		require.Equal(t, "pass", read().Product.EvaluatedGates.State)
		command.SourceMapping.Revision++
		stale := read()
		require.Equal(t, "mapping_changed", stale.SourceObservation.State)
		require.NotEqual(t, "pass", stale.Product.EvaluatedGates.State)
		command.SourceMapping.Revision--
		// A concurrent save during the evaluator is visible only to the next
		// preview. Product, registry and evidence remain one repeatable read.
		out, err := repo.PreviewProcurementClassification(ctx, command, func(_ context.Context, _ service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
			save(otherGroup)
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, "pass", out.Results[0].Product.SourceApproval.State)
		require.Equal(t, "fail", read().Product.SourceApproval.State)
		save(groupID)
		var before, after string
		const snapshot = `SELECT jsonb_build_array(a.ctid::text,a.xmin::text,a.extra,a.credentials,g.ctid::text,g.xmin::text,g.procurement_policy,(SELECT jsonb_agg(to_jsonb(ag)) FROM account_groups ag WHERE ag.account_id=a.id),(SELECT count(*) FROM scheduler_outbox),(SELECT count(*) FROM usage_logs))::text FROM accounts a CROSS JOIN groups g WHERE a.id=$1 AND g.id=$2`
		require.NoError(t, integrationDB.QueryRowContext(ctx, snapshot, plan.AccountID, productID).Scan(&before))
		for range 3 {
			require.Equal(t, "pass", read().Product.EvaluatedGates.State)
		}
		require.NoError(t, integrationDB.QueryRowContext(ctx, snapshot, plan.AccountID, productID).Scan(&after))
		require.Equal(t, before, after, "joint reads never renew evidence, add membership, publish or bill")
		t.Run("membership review consumes native quality and availability", func(t *testing.T) {
			_, err := integrationDB.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, plan.AccountID, productID)
			require.NoError(t, err)
			input := service.ProcurementManagementEvidence{Scopes: []service.ProcurementMembershipScopeSelection{{SourceMapping: *command.SourceMapping, Request: command.Requests[0]}}}
			preview := func() *service.ProcurementManagementPreview {
				t.Helper()
				out, err := repo.PreviewProcurementManagement(ctx, productID, []int64{plan.AccountID}, input)
				require.NoError(t, err)
				return out
			}
			good := preview()
			details, _ := json.Marshal(good)
			require.True(t, good.CanConfirm, "%s", details)
			publishAvailability("fail")
			_, err = repo.SaveProcurementManagement(ctx, productID, scopeManagementCommand(good))
			require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
			blocked := preview()
			require.False(t, blocked.CanConfirm)
			require.Equal(t, "availability_failed", blocked.ScopeReviews[0].Product.EvaluatedGates.Reason)
			publishAvailability("pass")
			_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
			require.NoError(t, err)
			require.False(t, preview().CanConfirm, "paused answer-quality evidence cannot be claimed")
			_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, plan.ID)
			require.NoError(t, err)
			good = preview()
			require.True(t, good.CanConfirm)
			require.Equal(t, "unknown", good.ScopeReviews[0].Quality.ModelIdentity)
			saved, err := repo.SaveProcurementManagement(ctx, productID, scopeManagementCommand(good))
			require.NoError(t, err)
			require.Equal(t, 1, saved.CurrentOwned)
			require.Equal(t, outboundBaseline, sends.Load(), "review reads persisted evidence without additional supplier calls")
		})
		_, err = repo.PreviewProcurementClassification(service.WithObserverScope(ctx, []int64{groupID, productID}), command)
		require.ErrorIs(t, err, service.ErrObserverScope)
		require.Equal(t, outboundBaseline, sends.Load())
	})
	command.Requests[0].Scope.Stream = !command.Requests[0].Scope.Stream
	require.Equal(t, "matching", read().SourceObservation.State)
	require.Equal(t, "unknown", read().Quality.Status, "same account and model do not cover the other stream mode")
	require.Equal(t, "unknown", read().Availability.Status)
	command.Requests[0].Scope.Stream = !command.Requests[0].Scope.Stream
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	require.Equal(t, "unknown", read().Quality.Status)
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	require.Equal(t, "pass", read().Quality.Status)
	command.SourceMapping.GroupRevision++
	changed := read()
	require.Equal(t, "mapping_changed", changed.SourceObservation.State)
	require.Equal(t, "registration_changed", changed.SourceObservation.Reason)
	require.Nil(t, changed.Quality)
	require.Nil(t, changed.Availability)
	command.SourceMapping.GroupRevision--
	// A failed authority read returns no cached success; restoring the actual
	// table permits the next read without restarting or publishing evidence.
	_, err = integrationDB.ExecContext(ctx, `ALTER TABLE procurement_supplier_sites RENAME TO observation_sites_unavailable`)
	require.NoError(t, err)
	_, readErr := repo.PreviewProcurementClassification(ctx, command)
	_, restoreErr := integrationDB.ExecContext(ctx, `ALTER TABLE observation_sites_unavailable RENAME TO procurement_supplier_sites`)
	require.NoError(t, restoreErr)
	require.Error(t, readErr)
	require.Equal(t, "pass", read().Quality.Status)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = repo.PreviewProcurementClassification(canceled, command)
	require.Error(t, err)
	var before, after string
	const saved = `SELECT jsonb_build_array(a.ctid::text,a.xmin::text,a.extra,a.credentials,(SELECT count(*) FROM scheduled_test_results WHERE plan_id=$2),(SELECT count(*) FROM scheduler_outbox))::text FROM accounts a WHERE a.id=$1`
	require.NoError(t, integrationDB.QueryRowContext(ctx, saved, plan.AccountID, plan.ID).Scan(&before))
	for range 3 {
		require.Equal(t, "pass", read().Quality.Status)
	}
	require.NoError(t, integrationDB.QueryRowContext(ctx, saved, plan.AccountID, plan.ID).Scan(&after))
	require.Equal(t, before, after, "reads do not renew evidence, trigger scheduling or create samples")
	require.Equal(t, outboundBaseline, sends.Load(), "reading saved source monitoring never contacts the supplier")
	_, err = repo.PreviewProcurementClassification(service.WithObserverScope(ctx, []int64{groupID}), command)
	require.ErrorIs(t, err, service.ErrObserverScope)
	t.Run("changes to actual registrations withdraw previous evidence", func(t *testing.T) {
		old := *command.SourceMapping
		recheck := func(reason string) {
			t.Helper()
			stale := read()
			require.Equal(t, "mapping_changed", stale.SourceObservation.State)
			require.Nil(t, stale.Quality)
			require.Nil(t, stale.Availability)
			require.Nil(t, stale.Traffic)
			require.Nil(t, stale.CacheProbe)
			require.Nil(t, stale.ToolCall)
			require.Nil(t, stale.ModelTrace)
			current, err := repo.GetProcurementSourceMapping(ctx, mapping.ID)
			require.NoError(t, err)
			*command.SourceMapping = service.ProcurementSourceObservationSelection{ID: current.ID, Revision: current.Revision, GroupRevision: current.SourceGroupRevision, SiteRevision: current.SiteRevision}
			fresh := read()
			require.Equal(t, reason, fresh.SourceObservation.Reason)
			if reason == "source_scope_matching" {
				require.Equal(t, "pass", fresh.Quality.Status)
			} else {
				require.Nil(t, fresh.Quality)
				require.Empty(t, current.Evidence.Models.Entries)
			}
		}
		var peer int64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('observation peer','openai','apikey') RETURNING id`).Scan(&peer))
		t.Cleanup(func() {
			_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, peer)
		})
		_, err := integrationDB.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, peer, groupID)
		require.NoError(t, err)
		entry := domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: mapping.SiteCode, SiteName: mapping.SiteName, Platform: mapping.Platform, ExternalGroupID: mapping.ExternalGroupID, LocalGroupID: groupID, AccountID: peer, Confirm: true}
		added, err := repo.CreateProcurementSourceMapping(ctx, entry)
		require.NoError(t, err)
		require.Equal(t, mapping.SourceGroupID, added.SourceGroupID)
		recheck("source_scope_matching")
		require.NoError(t, repo.DeleteProcurementSourceMapping(ctx, added.ID, added.Revision, true))
		recheck("source_scope_matching")
		entry.ExternalGroupID = "neighbor"
		_, err = repo.CreateProcurementSourceMapping(ctx, entry)
		require.NoError(t, err)
		prior := *command.SourceMapping
		recheck("source_scope_matching")
		require.Equal(t, prior.GroupRevision, command.SourceMapping.GroupRevision)
		require.Greater(t, command.SourceMapping.SiteRevision, prior.SiteRevision)
		entry.SiteName = "Renamed supplier"
		_, err = repo.RenameProcurementSourceSite(ctx, mapping.SourceSiteID, domain.ProcurementSupplierSiteRenameCommand{Version: 1, ExpectedRevision: command.SourceMapping.SiteRevision, Name: entry.SiteName, Confirm: true})
		require.NoError(t, err)
		recheck("source_scope_matching")
		for _, enabled := range []bool{false, true} {
			_, err = repo.SetProcurementSourceGroupEnabled(ctx, mapping.SourceGroupID, command.SourceMapping.GroupRevision, enabled, true)
			require.NoError(t, err)
			if enabled {
				recheck("source_scope_matching")
			} else {
				recheck("source_group_paused")
			}
		}
		*command.SourceMapping = old
		require.Equal(t, "mapping_changed", read().SourceObservation.State)
		const member = `SELECT to_jsonb(ag)::text FROM account_groups ag WHERE account_id=$1 AND group_id=$2`
		var original, retained string
		require.NoError(t, integrationDB.QueryRowContext(ctx, member, plan.AccountID, groupID).Scan(&original))
		require.NoError(t, repo.DeleteProcurementSourceMapping(ctx, mapping.ID, mapping.Revision, true))
		entry.AccountID, entry.ExternalGroupID = plan.AccountID, mapping.ExternalGroupID
		replacement, err := repo.CreateProcurementSourceMapping(ctx, entry)
		require.NoError(t, err)
		require.NotEqual(t, mapping.ID, replacement.ID)
		_, err = repo.PreviewProcurementClassification(ctx, command)
		require.ErrorIs(t, err, service.ErrProcurementSourceMappingConflict)
		require.NoError(t, integrationDB.QueryRowContext(ctx, member, plan.AccountID, groupID).Scan(&retained))
		require.Equal(t, original, retained)
		require.Equal(t, outboundBaseline, sends.Load())
	})
}
