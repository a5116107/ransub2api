//go:build integration

package repository

import (
	"encoding/json"

	"context"

	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestAccountPerformancePostgresSchedulingScopeRequiresCurrentRouteEvidence(t *testing.T) {
	ctx := t.Context()
	tx := testEntTx(t)
	client := tx.Client()
	id := uuid.NewString()
	user := mustCreateUser(t, client, &service.User{Email: id + "@test.invalid"})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: id, Name: "scope"})
	account := mustCreateAccount(t, client, &service.Account{Name: id, Platform: service.PlatformOpenAI})
	group := mustCreateGroup(t, client, &service.Group{Name: id, Platform: service.PlatformOpenAI})
	usage := newUsageLogRepositoryWithSQL(client, tx)
	now := time.Now().UTC().Truncate(time.Second)
	effort := "high"
	for _, kind := range []string{"match", "wrong-model", "wrong-group", "wrong-endpoint", "wrong-effort"} {
		duration, ttft := 2000, 500
		model, endpoint, observedEffort := "scope-model", "/v1/responses", effort
		groupID := &group.ID
		switch kind {
		case "wrong-model":
			model = "other-model"
		case "wrong-group":
			groupID = nil
		case "wrong-endpoint":
			endpoint = "/v1/chat/completions"
		case "wrong-effort":
			observedEffort = "low"
		}
		if kind != "match" {
			ttft = 1900
		}
		row := &service.UsageLog{UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID,
			RequestID: id + kind, Model: model, GroupID: groupID, InboundEndpoint: &endpoint, ReasoningEffort: &observedEffort,
			InputTokens: 10, CacheReadTokens: 90, OutputTokens: 100, DurationMs: &duration, FirstTokenMs: &ttft, Stream: true, CreatedAt: now.Add(-time.Second)}
		inserted, err := usage.Create(ctx, row)
		require.NoError(t, err)
		require.True(t, inserted)
		detail, err := json.Marshal(map[string]any{
			"version": 1, "started_at": now.Add(-time.Second).Format(time.RFC3339Nano),
			"outcome": "success", "status": 200, "body_complete": true, "canceled": false,
			"truncated": false, "client_disconnect": false, "downstream_error": false, "terminal": "completed",
			"attempts": []any{map[string]any{"kind": "http", "account_id": account.ID, "route_fingerprint": strings.Repeat("b", 64)}},
		})
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO request_timing_details(usage_log_id,trace_id,detail) VALUES($1,$2,$3::jsonb)`, row.ID, uuid.NewString(), string(detail))
		require.NoError(t, err)
	}
	global, err := readAccountPerformance(ctx, tx, []int64{account.ID}, now, nil)
	require.NoError(t, err)
	require.Equal(t, 5, global[account.ID].TTFTSamples, "shared metrics use completed physical evidence")
	require.InDelta(t, 1620, *global[account.ID].AvgTTFTMs, 0.001)
	query := service.PrioritySchedulingQuery{AccountIDs: []int64{account.ID}, Model: "scope-model", GroupID: &group.ID,
		InboundEndpoint: "/v1/responses", ObservationEffort: &effort, UsageUntil: now, UsageSince: now.Add(-time.Hour)}
	for _, routes := range []map[int64]string{{account.ID: strings.Repeat("a", 64)}, {}, {account.ID: ""}, {account.ID: strings.Repeat("0", 64)}} {
		query.AccountRouteFingerprints = routes
		got, err := usage.ReadPrioritySchedulingSignals(ctx, query)
		require.NoError(t, err, "route-specific reads must not borrow a different physical route")
		metrics := got[account.ID].Performance
		require.NotNil(t, metrics)
		require.Nil(t, metrics.AvgTTFTMs)
		require.Zero(t, metrics.TTFTSamples)
		require.Nil(t, metrics.AvgTPS)
		require.Zero(t, metrics.TPSSamples)
		require.Nil(t, metrics.AvgCachePercent)
		require.Zero(t, metrics.CacheSamples)
		require.Nil(t, metrics.UpstreamError.Percent)
		require.Nil(t, metrics.DegradationPercent)
	}
	query.AccountRouteFingerprints = nil
	scoped, err := usage.ReadPrioritySchedulingSignals(ctx, query)
	require.NoError(t, err)
	require.Equal(t, 1, scoped[account.ID].Performance.TTFTSamples, "explicit unscoped-route reads still isolate model/group/endpoint/effort")
	require.Equal(t, 500.0, *scoped[account.ID].Performance.AvgTTFTMs)
}

// Uses only the harness's migrated disposable PostgreSQL container. testEntTx
// rolls back accounts, usage and probes together, even on assertion failure.
func TestAccountPerformanceHasNoVerifiedTimingSamples(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	suffix := uuid.NewString()
	user := mustCreateUser(t, client, &service.User{Email: "performance-" + suffix + "@test.invalid"})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "performance-" + suffix, Name: "synthetic"})
	account := mustCreateAccount(t, client, &service.Account{Name: "performance-" + suffix, Platform: service.PlatformOpenAI})
	empty := mustCreateAccount(t, client, &service.Account{Name: "performance-empty-" + suffix, Platform: service.PlatformOpenAI})
	usage := newUsageLogRepositoryWithSQL(client, tx)
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-60 * time.Minute)

	type sample struct {
		name        string
		event       time.Time
		recorded    time.Time
		input       int
		read        int
		write       int
		output      int
		duration    int
		ttft        int
		traces      int
		mutateTrace func(map[string]any)
	}
	add := func(s sample) {
		t.Helper()
		billingMode := "token"
		row := &service.UsageLog{
			UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID,
			RequestID: suffix + "-" + s.name, Model: "synthetic-performance",
			InputTokens: s.input, CacheReadTokens: s.read, CacheCreationTokens: s.write,
			OutputTokens: s.output, DurationMs: &s.duration, FirstTokenMs: &s.ttft,
			Stream: true, RateMultiplier: 1, BillingMode: &billingMode, CreatedAt: s.recorded,
		}
		inserted, err := usage.Create(ctx, row)
		require.NoError(t, err)
		require.True(t, inserted)
		trace := map[string]any{
			"version": 1, "started_at": s.event.Format(time.RFC3339Nano),
			"outcome": "success", "status": 200, "body_complete": true,
			"canceled": false, "truncated": false, "client_disconnect": false,
			"downstream_error": false, "terminal": "completed",
		}
		if s.mutateTrace != nil {
			s.mutateTrace(trace)
		}
		raw, err := json.Marshal(trace)
		require.NoError(t, err)
		for i := 0; i < s.traces; i++ {
			_, err := tx.ExecContext(ctx, `INSERT INTO request_timing_details(usage_log_id,trace_id,created_at,detail) VALUES($1,$2::uuid,$3,$4::jsonb)`, row.ID, uuid.NewString(), s.recorded, string(raw))
			require.NoError(t, err)
		}
	}
	// Lower boundary is inclusive; completion/insert happens after event start.
	add(sample{name: "inclusive-start-z", input: 25, read: 50, write: 25, event: since, recorded: since.Add(2 * time.Second), output: 100, duration: 2000, ttft: 500, traces: 1})
	// RFC3339Nano and explicit timezone offset must work on PostgreSQL 14-18.
	add(sample{name: "nanoseconds-offset", input: 100, read: 900, event: now.Add(-5 * time.Minute).Add(123456789 * time.Nanosecond).In(time.FixedZone("fixture", 9*3600)), recorded: now.Add(-4 * time.Minute), output: 400, duration: 4000, ttft: 1500, traces: 1})

	for _, s := range []sample{
		// Delayed insertion cannot pull an older event into the window.
		{name: "before-window", event: since.Add(-time.Microsecond), traces: 1},
		{name: "after-window", event: now.Add(time.Second), traces: 1},
		{name: "failed", traces: 1, mutateTrace: func(d map[string]any) { d["outcome"] = "failed" }},
		{name: "incomplete", traces: 1, mutateTrace: func(d map[string]any) { d["terminal"] = "incomplete" }},
		{name: "body-incomplete", traces: 1, mutateTrace: func(d map[string]any) { d["body_complete"] = false }},
		{name: "canceled", traces: 1, mutateTrace: func(d map[string]any) { d["canceled"] = true }},
		{name: "ambiguous-traces", traces: 2},
		{name: "missing-trace", traces: 0},
		{name: "missing-time", traces: 1, mutateTrace: func(d map[string]any) { delete(d, "started_at") }},
		{name: "invalid-time", traces: 1, mutateTrace: func(d map[string]any) { d["started_at"] = "unobserved" }},
	} {
		if s.event.IsZero() {
			s.event = now.Add(-time.Minute)
		}
		s.recorded = now.Add(-time.Second)
		if s.event.After(now) {
			s.recorded = s.event.Add(time.Second)
		}
		s.input, s.read = 1, 999
		s.output, s.duration, s.ttft = 9000, 1000, 900
		add(s)
	}

	// Cache samples have their own validity: no prompt or negative buckets are unknown.
	// Zero output keeps these records out of the TPS/TTFT samples above.
	for _, s := range []sample{
		{name: "zero-prompt"},
		{name: "negative-input", input: -1, read: 10},
		{name: "negative-read", input: 10, read: -1},
		{name: "negative-write", input: 10, read: 10, write: -1},
	} {
		s.event, s.recorded, s.traces = now.Add(-time.Minute), now, 1
		add(s)
	}

	metrics, err := readAccountPerformance(ctx, tx, []int64{account.ID, empty.ID}, now, nil)
	require.NoError(t, err, "execute production metrics SQL against migrated PostgreSQL")
	got := metrics[account.ID]
	require.Equal(t, 2, got.CacheSamples)
	require.NotNil(t, got.AvgCachePercent)
	require.InDelta(t, 70, *got.AvgCachePercent, 0.00001, "request average of 50%% and 90%%, not token-weighted; includes cache writes")
	require.Equal(t, 2, got.TPSSamples)
	require.Equal(t, 2, got.TTFTSamples)
	require.NotNil(t, got.AvgTPS)
	require.NotNil(t, got.AvgTTFTMs)
	require.InDelta(t, 75, *got.AvgTPS, 0.00001, "arithmetic mean of 100/2 and 400/4, not pooled tokens/duration")
	require.InDelta(t, 1000, *got.AvgTTFTMs, 0.00001)
	require.Nil(t, got.DegradationPercent, "no quality probes is unknown, never 0%%")
	require.Zero(t, got.QualitySamples)
	require.Equal(t, since, got.WindowStart)
	require.Equal(t, now, got.WindowEnd)
	require.Nil(t, metrics[empty.ID].AvgCachePercent)
	require.Zero(t, metrics[empty.ID].CacheSamples)
	require.Nil(t, metrics[empty.ID].AvgTPS)
	require.Nil(t, metrics[empty.ID].AvgTTFTMs)
	require.Nil(t, metrics[empty.ID].DegradationPercent)

	// Priority scheduling must consume exactly the existing account metrics,
	// independent of its public model and financial window.
	for _, model := range []string{"synthetic-performance", "other-public-model"} {
		signals, readErr := usage.ReadPrioritySchedulingSignals(ctx, service.PrioritySchedulingQuery{AccountIDs: []int64{account.ID, empty.ID}, Model: model, UsageSince: now.Add(-15 * time.Minute), UsageUntil: now})
		require.NoError(t, readErr)
		for id, expected := range metrics {
			require.NotNil(t, signals[id].Performance)
			require.Equal(t, expected, *signals[id].Performance)
		}
	}

	// A saved global window immediately changes both latency sample sets.
	_, err = tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'15') ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value`, service.SettingKeyAccountPerformanceWindowMinutes)
	require.NoError(t, err)
	metrics, err = readAccountPerformance(ctx, tx, []int64{account.ID}, now, nil)
	require.NoError(t, err)
	got = metrics[account.ID]
	require.Equal(t, now.Add(-15*time.Minute), got.WindowStart)
	require.Equal(t, 1, got.TPSSamples)
	require.Equal(t, 1, got.TTFTSamples)
	require.InDelta(t, 100, *got.AvgTPS, 0.00001)
	require.InDelta(t, 1500, *got.AvgTTFTMs, 0.00001)
	require.Equal(t, 1, got.CacheSamples)
	require.InDelta(t, 90, *got.AvgCachePercent, 0.00001)

	// Measured zero is included even without TPS output; all-cache is valid 100%.
	add(sample{name: "measured-zero", input: 100, event: now, recorded: now, traces: 1})
	add(sample{name: "all-cache", read: 200, event: now, recorded: now, traces: 1})
	metrics, err = readAccountPerformance(ctx, tx, []int64{account.ID}, now, nil)
	require.NoError(t, err)
	require.Equal(t, 3, metrics[account.ID].CacheSamples)
	require.InDelta(t, (90.0+0+100)/3, *metrics[account.ID].AvgCachePercent, 0.00001)
}

func TestAccountPerformancePostgresCompletedQualityProbeRounds(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	suffix := uuid.NewString()
	account := mustCreateAccount(t, tx.Client(), &service.Account{Name: "performance-quality-" + suffix, Platform: service.PlatformOpenAI})
	now := time.Now().UTC().Truncate(time.Second)
	const config = `{"quality":{},"parallel_count":2,"model_ids":["probe-a","probe-b"]}`
	rows, err := tx.QueryContext(ctx, `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config,updated_at) VALUES($1,'probe-a','*/30 * * * *',true,$2::jsonb,$3) RETURNING id`, account.ID, config, now.Add(-2*time.Hour))
	require.NoError(t, err)
	require.True(t, rows.Next())
	var plan int64
	require.NoError(t, rows.Scan(&plan))
	require.NoError(t, rows.Close())

	probe := func(round, status, verdict, message, action string, at time.Time, cfg string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at,created_at,pelican_config,quality_round_id,quality_action,quality_judgment,error_message) VALUES($1,$2,$3,$4,$5,$6::jsonb,$7,$8,jsonb_build_object('verdict',$9::text),$10)`, plan, status, at, at.Add(time.Second), now.Add(-time.Second), cfg, round, action, verdict, message)
		require.NoError(t, err)
	}
	// Two models × two samples. Partial saves must never count as full rounds.
	for _, round := range []string{"passed", "failed", "transport", "partial", "past15", "old", "future", "stale", "malformed"} {
		count := 4
		if round == "partial" {
			count = 3
		}
		for i := 0; i < count; i++ {
			status, verdict, message, action := "success", "correct", "", "passed"
			at, cfg := now.Add(-time.Minute), config
			if (round == "failed" || round == "partial") && i == 0 {
				status, verdict, message, action = "failed", "incorrect", "state_degraded", "failure_counted:1/2"
			}
			if round == "transport" && i == 0 {
				status, verdict, message, action = "failed", "unknown", "timeout", "inconclusive"
			}
			if round == "past15" {
				at = now.Add(-16 * time.Minute)
			}
			if round == "old" {
				at = now.Add(-61 * time.Minute)
			}
			if round == "future" {
				at = now.Add(time.Second)
			}
			if round == "stale" && i == 0 {
				action = "stale_run"
			}
			if round == "malformed" {
				cfg = `{"parallel_count":"invalid","model_ids":{}}`
			}
			probe(fmt.Sprintf("%s-%s", suffix, round), status, verdict, message, action, at, cfg)
		}
	}
	metrics, err := readAccountPerformance(ctx, tx, []int64{account.ID}, now, nil)
	require.NoError(t, err)
	got := metrics[account.ID]
	require.Equal(t, 3, got.QualitySamples, "60-minute default includes the complete conclusive round older than 15 minutes")
	require.NotNil(t, got.DegradationPercent)
	require.InDelta(t, 100.0/3, *got.DegradationPercent, 0.00001)
	require.Nil(t, got.AvgTPS)
	require.Nil(t, got.AvgTTFTMs)
	_, err = tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'15') ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value`, service.SettingKeyAccountPerformanceWindowMinutes)
	require.NoError(t, err)
	metrics, err = readAccountPerformance(ctx, tx, []int64{account.ID}, now, nil)
	require.NoError(t, err)
	require.Equal(t, 2, metrics[account.ID].QualitySamples)
	require.InDelta(t, 50, *metrics[account.ID].DegradationPercent, 0.00001)
	_, err = tx.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan)
	require.NoError(t, err)
	metrics, err = readAccountPerformance(ctx, tx, []int64{account.ID}, now, nil)
	require.NoError(t, err)
	require.Nil(t, metrics[account.ID].DegradationPercent)
	require.Zero(t, metrics[account.ID].QualitySamples)
}

func requireQualityPerformanceDecision(t *testing.T, id int64, now time.Time, want int) {
	t.Helper()
	ctx := t.Context()
	repo := &accountPerformanceRepository{db: integrationDB}
	threshold := 50.0
	require.NoError(t, repo.Save(ctx, id, service.PerformanceConfig{Enabled: true, Degradation: service.PerformanceBounds{Max: &threshold}}, 0, 0))
	require.NoError(t, repo.Evaluate(ctx, id, now))
	metrics, err := repo.Read(ctx, []int64{id}, now)
	require.NoError(t, err)
	m := metrics[id]
	events, err := repo.Events(ctx, id)
	require.NoError(t, err)
	require.Equal(t, want, m.QualitySamples, "paused=%v, events=%d", m.Paused, len(events))
	require.Equal(t, want > 0, m.Paused)
	if want == 0 {
		require.Nil(t, m.DegradationPercent)
		require.Len(t, events, 1, "configuration change only")
	} else {
		require.NotNil(t, m.DegradationPercent)
		require.Equal(t, 100.0, *m.DegradationPercent)
		require.Len(t, events, 2)
		require.Equal(t, "pause", events[0].Action)
	}
}

func TestAccountPerformancePostgresQualityFrozenModels(t *testing.T) {
	for _, tc := range []struct {
		name     string
		models   []string
		parallel int
		want     int
	}{
		{"duplicate", []string{"a", "a"}, 1, 0}, {"uneven", []string{"a", "a", "a", "b"}, 2, 0},
		{"missing id", []string{"a", ""}, 1, 0}, {"foreign", []string{"a", "c"}, 1, 0},
		{"different targets", []string{"a", "b"}, 1, 0}, {"different parallel", []string{"a", "a", "b", "b"}, 2, 0},
		{"stale peer", []string{"a", "b"}, 1, 0}, {"pending peer", []string{"a", "b"}, 1, 0},
		{"complete", []string{"a", "b"}, 1, 1}, {"complete parallel", []string{"a", "b", "a", "b"}, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			id := performanceCommittedAccount(t)
			now := time.Now().UTC().Truncate(time.Microsecond)
			var plan int64
			require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config,updated_at) VALUES($1,'a','*/30 * * * *',true,'{"quality":{}}',$2) RETURNING id`, id, now.Add(-time.Minute)).Scan(&plan))
			for i, model := range tc.models {
				cfg := service.PelicanTestConfig{ModelID: model, ModelIDs: []string{"a", "b"}, ParallelCount: tc.parallel, Quality: &service.QualityPolicy{}}
				action := "observed"
				if i == 1 {
					switch tc.name {
					case "different targets":
						cfg.ModelIDs = []string{"b", "c"}
					case "different parallel":
						cfg.ParallelCount = 1
					case "stale peer":
						action = "stale_run"
					case "pending peer":
						action = "comparison_pending"
					}
				}
				_, err := integrationDB.ExecContext(ctx, `INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at,pelican_config,quality_round_id,quality_action,quality_judgment,error_message) VALUES($1,'failed',$2,$2,$3,'frozen',$4,'{"verdict":"incorrect"}','answer_mismatch')`, plan, now, marshalPelicanConfig(&cfg), action)
				require.NoError(t, err)
			}
			requireQualityPerformanceDecision(t, id, now, tc.want)
		})
	}
}

func TestAccountPerformancePostgresLegacySingleProbeDefaultsToOne(t *testing.T) {
	id := performanceCommittedAccount(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err := integrationDB.Exec(`WITH p AS (INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config,updated_at) VALUES($1,'a','*/30 * * * *',true,'{"quality":{}}',$2::timestamptz-interval '1 minute') RETURNING id)
 INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at,pelican_config,quality_round_id,quality_action,quality_judgment,error_message)
 SELECT id,'failed',$2,$2,cfg,round,'observed','{"verdict":"incorrect"}','answer_mismatch' FROM p CROSS JOIN (VALUES
 ('anonymous','{"quality":{}}'::jsonb),('single','{"quality":{},"model_id":"a","model_ids":["a"]}'::jsonb),
 ('missing peer','{"quality":{},"model_id":"a","model_ids":["a","b"]}'::jsonb),('explicit invalid','{"quality":{},"parallel_count":null}'::jsonb)) v(round,cfg)`, id, now)
	require.NoError(t, err)
	requireQualityPerformanceDecision(t, id, now, 2)
}
