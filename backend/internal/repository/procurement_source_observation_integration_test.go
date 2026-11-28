//go:build integration

package repository

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestProcurementSourceObservationPostgresNativeEvidenceAndZeroOutbound(t *testing.T) {
	ctx := t.Context()
	plan, sample := procurementQualityFixture(t)
	var sends atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { sends.Add(1); w.WriteHeader(500) }))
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
	repo := NewChannelRepository(integrationDB).(*channelRepository)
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
		return out.Results[0]
	}
	require.Equal(t, "matching", read().SourceObservation.State)
	require.Equal(t, "source_scope_matching", read().SourceObservation.Reason)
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
		require.NoError(t, plans.FinishPelican(ctx, current.ID, until, time.Now()))
	}
	for _, status := range []string{"pass", "fail", "pass"} {
		publishAvailability(status)
		require.Equal(t, status, read().Availability.Status)
		require.Equal(t, "pass", read().Quality.Status, "availability failure does not invent an answer-quality failure")
	}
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
	require.Zero(t, sends.Load(), "reading saved source monitoring never contacts the supplier")
	_, err = repo.PreviewProcurementClassification(service.WithObserverScope(ctx, []int64{groupID}), command)
	require.ErrorIs(t, err, service.ErrObserverScope)
}
