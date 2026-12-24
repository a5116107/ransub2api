//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestMonitoringProbeBudgetSharedFIFOIndependentProcessesHTTP(t *testing.T) {
	for _, nativeReview := range []bool{false, true} {
		t.Run(fmt.Sprint(nativeReview), func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.Concurrency = 1
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			seed, err := repo.Acquire(t.Context(), service.MonitoringProbeBudgetRequest{SiteHash: "seed-site", KeyHashes: []string{"seed-key"}})
			require.NoError(t, err)
			entered, release := make(chan string, 2), make(chan struct{})
			firstPath, lastPath := "/v1/responses", "/quota"
			if nativeReview {
				firstPath, lastPath = lastPath, firstPath
			}
			unblock := sync.OnceFunc(func() { close(release) })
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				entered <- r.URL.Path
				if r.URL.Path == firstPath {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"status":"completed","usage":{"input_tokens":4,"output_tokens":3,"total_tokens":7}}`)
			}))
			t.Cleanup(server.Close)
			t.Cleanup(unblock)
			command := monitoringBudgetNodeCommand{DSN: monitoringBudgetNodeDSN(t, db), Site: server.URL,
				Path: "/v1/responses", Method: http.MethodPost, Header: http.Header{"Authorization": {"Bearer shared-fair-fixture"}}, Requests: 1, TimeoutMillis: 5000}
			if nativeReview {
				command.Order.DueAt = time.Now().Add(-time.Hour)
			}
			replies := make(chan monitoringBudgetNodeReply, 2)
			older := startMonitoringBudgetNode(t, command, replies)
			require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, time.Second, 5*time.Millisecond)
			command.Path, command.Method = "/quota", http.MethodGet
			if nativeReview {
				command.Order = service.MonitoringProbeBudgetOrder{DueAt: time.Now().Add(-time.Minute), ReviewAt: time.Now().Add(-time.Hour)}
			}
			newer := startMonitoringBudgetNode(t, command, replies)
			require.NotEqual(t, older.pid, newer.pid)
			require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 2 }, time.Second, 5*time.Millisecond)
			require.NoError(t, repo.Release(t.Context(), seed, service.MonitoringProbeTokenUsage{}))
			select {
			case path := <-entered:
				require.Equal(t, firstPath, path, "native review priority is preserved; unknown requests retain their original FIFO")
			case <-time.After(time.Second):
				t.Fatal("first independent physical caller did not receive the released slot")
			}
			select {
			case path := <-entered:
				t.Fatalf("only one physical request may enter while its predecessor is still active: %s", path)
			default:
			}
			unblock()
			select {
			case path := <-entered:
				require.Equal(t, lastPath, path)
			case <-time.After(time.Second):
				t.Fatal("second independent caller did not recover")
			}
			older.wait()
			newer.wait()
			for range 2 {
				reply := receiveMonitoringBudgetReply(t, replies)
				require.Equal(t, http.StatusOK, reply.Status)
				require.Empty(t, reply.Reason)
			}
			require.Zero(t, monitoringFairWaiters(t, db))
			summary, err := repo.Summary(t.Context())
			require.NoError(t, err)
			require.EqualValues(t, 3, summary.DayUsed)
			require.EqualValues(t, 7, summary.DayTokens)
			require.EqualValues(t, 1, summary.UsageReported)
			require.Zero(t, summary.UsagePending)
			require.Zero(t, summary.ActiveRequests)
			var downstream int
			require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM usage_logs`).Scan(&downstream))
			require.Zero(t, downstream)
		})
	}
}

func TestMonitoringProbeBudgetSharedWaitDoesNotInterceptBusiness(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.Concurrency = 1
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	held, err := repo.Acquire(t.Context(), service.MonitoringProbeBudgetRequest{SiteHash: "held-site", KeyHashes: []string{"held-key"}})
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	t.Cleanup(server.Close)
	// Outbound requests without the internal monitoring context never reach
	// this repository, even if headers try to supply a budget/fairness policy.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer business-fixture")
	req.Header.Set("X-Monitoring-Probe", "true")
	req.Header.Set("X-Monitoring-Fairness", "fifo")
	budgeted, finish, err := service.BeginMonitoringProbeRequest(req)
	require.NoError(t, err)
	require.Nil(t, finish)
	require.Same(t, req, budgeted)
	response, err := server.Client().Do(budgeted)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusNoContent, response.StatusCode)
	require.Zero(t, monitoringFairWaiters(t, db))
	require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{}))
	summary, err := repo.Summary(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, summary.DayUsed)
	// A changed/unknown credential is still rejected before registering any
	// ticket; FIFO never substitutes an inferred key for final credentials.
	bad := req.Clone(service.NewMonitoringProbeBudgetService(repo).Context(t.Context(), server.URL, false))
	bad.Header.Set("Authorization", "Custom opaque")
	_, finish, err = service.BeginMonitoringProbeRequest(bad)
	require.ErrorIs(t, err, service.ErrMonitoringProbeBudgetUnavailable)
	require.Nil(t, finish)
	require.Zero(t, monitoringFairWaiters(t, db))
}

type monitoringFairAdmission struct {
	id  string
	err error
}

func monitoringFairWaiters(t *testing.T, db *sql.DB) int {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM monitoring_probe_budget_waiters`).Scan(&count))
	return count
}

func monitoringFairStart(t *testing.T, repo service.MonitoringProbeBudgetRepository, ctx context.Context, request service.MonitoringProbeBudgetRequest) <-chan monitoringFairAdmission {
	t.Helper()
	done := make(chan monitoringFairAdmission, 1)
	go func() { id, err := repo.Acquire(ctx, request); done <- monitoringFairAdmission{id, err} }()
	return done
}

func receiveMonitoringFairAdmission(t *testing.T, done <-chan monitoringFairAdmission) monitoringFairAdmission {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("bounded physical admission did not return")
		return monitoringFairAdmission{}
	}
}

// Only this test's private database/connection shadows the SQL clock. The
// production repository still executes its real statements and transactions.
func installMonitoringBudgetWindowClock(t *testing.T, db *sql.DB, day, moving bool) (time.Time, time.Time) {
	t.Helper()
	before := time.Date(2026, 12, 5, 10, 17, 59, 900000000, time.UTC)
	if day {
		before = time.Date(2026, 12, 5, 23, 59, 59, 900000000, time.UTC)
	}
	after := before.Add(200 * time.Millisecond)
	db.SetMaxOpenConns(1)
	_, err := db.ExecContext(t.Context(), `CREATE SEQUENCE fixture_budget_window_calls;
 CREATE TABLE fixture_budget_window_clock(before_at timestamptz,after_at timestamptz,moving boolean)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO fixture_budget_window_clock VALUES($1,$2,$3)`, before, after, moving)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `CREATE FUNCTION public.clock_timestamp() RETURNS timestamptz VOLATILE LANGUAGE SQL AS $$
 SELECT CASE WHEN moving THEN before_at+nextval('fixture_budget_window_calls')*interval '1 minute'
 WHEN nextval('fixture_budget_window_calls')=1 THEN before_at ELSE after_at END FROM fixture_budget_window_clock $$;
 SET search_path=public,pg_catalog`)
	require.NoError(t, err)
	var active bool
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT 'clock_timestamp()'::regprocedure::oid='public.clock_timestamp()'::regprocedure::oid`).Scan(&active))
	require.True(t, active, "the private SQL clock must intercept the real repository queries")
	return before, after
}

func TestMonitoringProbeBudgetAdmissionUTCWindow(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		day, full, disabled, moving bool
	}{
		{"minute", false, false, false, false},
		{"day", true, false, false, false},
		{"minute backward", false, false, false, false},
		{"day backward", true, false, false, false},
		{"new minute exhausted", false, true, false, false},
		{"new day exhausted", true, true, false, false},
		{"old minute exhausted", false, true, false, false},
		{"old day exhausted", true, true, false, false},
		{"observe only", false, false, true, false},
		{"unstable clock", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.Enabled, policy.RecoveryReservePercent = !tc.disabled, 0
			if tc.full {
				if tc.day {
					policy.RequestsPerDay = 1
				} else {
					policy.RequestsPerMinute = 1
				}
			}
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			before, after := installMonitoringBudgetWindowClock(t, db, tc.day, tc.moving)
			oldFull := tc.name == "old minute exhausted" || tc.name == "old day exhausted"
			if tc.name == "minute backward" || tc.name == "day backward" {
				before, after = after, before
				_, err = db.ExecContext(t.Context(), `UPDATE fixture_budget_window_clock SET before_at=$1,after_at=$2`, before, after)
				require.NoError(t, err)
			}
			if tc.full {
				dimension, bucket := "global_minute", after.Truncate(time.Minute)
				if tc.day {
					dimension, bucket = "global_day", after.Truncate(24*time.Hour)
				}
				if oldFull {
					unit := time.Minute
					if tc.day {
						unit = 24 * time.Hour
					}
					bucket = before.Truncate(unit)
				}
				_, err = db.ExecContext(t.Context(), `INSERT INTO monitoring_probe_budget_counters(dimension,scope_hash,bucket_start,used,regular_used) VALUES($1,'',$2,1,1)`, dimension, bucket)
				require.NoError(t, err)
			}
			request := service.MonitoringProbeBudgetRequest{SiteHash: "window-site", KeyHashes: []string{"window-key-1", "window-key-2"}}
			id, err := repo.Acquire(t.Context(), request)
			if tc.full && !oldFull || tc.moving {
				require.Empty(t, id, "a stale window must not issue physical execution authority")
				if tc.full {
					var denial *service.MonitoringProbeBudgetDenial
					require.ErrorAs(t, err, &denial)
					require.Equal(t, "request_limit", denial.Reason)
				} else {
					require.ErrorIs(t, err, service.ErrMonitoringProbeBudgetUnavailable)
				}
				var leases, used int64
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM monitoring_probe_budget_leases`).Scan(&leases))
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters`).Scan(&used))
				require.Zero(t, leases)
				if tc.full {
					require.EqualValues(t, 1, used, "only the pre-existing exhausted counter remains")
				} else {
					require.Zero(t, used, "all unstable attempts roll back together")
					var calls int
					require.NoError(t, db.QueryRowContext(t.Context(), `SELECT last_value FROM fixture_budget_window_calls`).Scan(&calls))
					require.LessOrEqual(t, calls, 9, "clock changes must not create an unbounded retry loop")
				}
			} else {
				require.NoError(t, err)
				require.NotEmpty(t, id)
				for _, scope := range []struct{ dimension, hash string }{{"global_minute", ""}, {"site_minute", request.SiteHash}, {"key_minute", request.KeyHashes[0]}, {"key_minute", request.KeyHashes[1]}} {
					var old, current int64
					require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COALESCE(sum(used) FILTER(WHERE bucket_start=$3),0),COALESCE(sum(used) FILTER(WHERE bucket_start=$4),0)
 FROM monitoring_probe_budget_counters WHERE dimension=$1 AND scope_hash=$2`, scope.dimension, scope.hash, before.Truncate(time.Minute), after.Truncate(time.Minute)).Scan(&old, &current))
					wantOld := int64(0)
					if oldFull && !tc.day && scope.dimension == "global_minute" {
						wantOld = 1
					}
					require.Equal(t, wantOld, old, "only pre-existing old-window usage may remain")
					require.EqualValues(t, 1, current)
				}
				require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{}))
			}
			require.Zero(t, monitoringFairWaiters(t, db))
		})
	}
}

func TestMonitoringProbeBudgetSettlementUTCWindow(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		day, partial, recovery, moving bool
	}{
		{"minute", false, false, false, false}, {"day", true, false, false, false},
		{"partial usage", false, true, false, false}, {"recovery", false, false, true, false},
		{"unstable clock and recovery", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			request := service.MonitoringProbeBudgetRequest{SiteHash: "settlement-site", KeyHashes: []string{"settlement-key-1", "settlement-key-2"}, MeterTokens: true, Recovery: tc.recovery}
			id, err := repo.Acquire(t.Context(), request)
			require.NoError(t, err)
			before, after := installMonitoringBudgetWindowClock(t, db, tc.day, tc.moving)
			usage := service.MonitoringProbeTokenUsage{Tokens: 9, Reported: !tc.partial}
			err = repo.Release(t.Context(), id, usage)
			if tc.moving {
				require.ErrorIs(t, err, service.ErrMonitoringProbeBudgetUnavailable)
				var pending, tokens int64
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM monitoring_probe_budget_leases WHERE id=$1 AND released_at IS NULL`, id).Scan(&pending))
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters`).Scan(&tokens))
				require.EqualValues(t, 1, pending)
				require.Zero(t, tokens)
				var calls int
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT last_value FROM fixture_budget_window_calls`).Scan(&calls))
				require.Equal(t, 6, calls, "three rolled-back settlement attempts use two SQL clock observations each")
				_, err = db.ExecContext(t.Context(), `UPDATE fixture_budget_window_clock SET before_at=after_at,moving=false`)
				require.NoError(t, err)
				require.NoError(t, repo.Release(t.Context(), id, usage))
			} else {
				require.NoError(t, err)
			}
			require.NoError(t, repo.Release(t.Context(), id, usage), "a repeated settlement stays idempotent across the rollover")
			for _, scope := range []struct {
				dimension, hash string
				unit            time.Duration
			}{
				{"global_minute", "", time.Minute}, {"global_day", "", 24 * time.Hour}, {"site_minute", request.SiteHash, time.Minute},
				{"key_minute", request.KeyHashes[0], time.Minute}, {"key_minute", request.KeyHashes[1], time.Minute},
			} {
				var tokens, regular, reported, unknown int64
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT tokens_used,tokens_regular,usage_reported,usage_unknown
 FROM monitoring_probe_budget_counters WHERE dimension=$1 AND scope_hash=$2 AND bucket_start=$3`, scope.dimension, scope.hash, after.Truncate(scope.unit)).Scan(&tokens, &regular, &reported, &unknown))
				require.EqualValues(t, 9, tokens)
				wantRegular := int64(9)
				if tc.recovery {
					wantRegular = 0
				}
				require.Equal(t, wantRegular, regular)
				require.Equal(t, int64(1), reported+unknown)
				require.Equal(t, tc.partial, unknown == 1)
				if !before.Truncate(scope.unit).Equal(after.Truncate(scope.unit)) {
					var old int64
					require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters
 WHERE dimension=$1 AND scope_hash=$2 AND bucket_start=$3`, scope.dimension, scope.hash, before.Truncate(scope.unit)).Scan(&old))
					require.Zero(t, old)
				}
			}
		})
	}
}

func TestMonitoringProbeBudgetUTCWindowPreservesFIFO(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := &monitoringProbeBudgetRepository{db: db}
	policy := monitoringBudgetPolicy()
	policy.Concurrency = 1
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	_, after := installMonitoringBudgetWindowClock(t, db, false, false)
	requests := []service.MonitoringProbeBudgetRequest{
		{SiteHash: "old-window-site", KeyHashes: []string{"old-window-key"}},
		{SiteHash: "later-window-site", KeyHashes: []string{"later-window-key"}},
	}
	waiters := make([]*monitoringBudgetWaiter, 2)
	positions := make([]int64, 2)
	for i, request := range requests {
		waiters[i] = &monitoringBudgetWaiter{id: uuid.NewString(), queued: true, deadline: time.Now().Add(time.Second)}
		require.NoError(t, db.QueryRowContext(t.Context(), `INSERT INTO monitoring_probe_budget_waiters(id,site_hash,key_hashes,recovery,meter_tokens,expires_at)
 VALUES($1,$2,$3,false,false,$4) RETURNING position`, waiters[i].id, request.SiteHash, pq.Array(request.KeyHashes), after.Add(time.Second)).Scan(&positions[i]))
	}
	id, err := repo.acquire(t.Context(), requests[0], waiters[0])
	require.Empty(t, id)
	require.ErrorIs(t, err, errMonitoringBudgetWindowChanged)
	for i, waiter := range waiters {
		var position int64
		require.NoError(t, db.QueryRowContext(t.Context(), `SELECT position FROM monitoring_probe_budget_waiters WHERE id=$1`, waiter.id).Scan(&position))
		require.Equal(t, positions[i], position, "rollback restores the original ticket, not a later FIFO generation")
	}
	var used int64
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters`).Scan(&used))
	require.Zero(t, used)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = repo.acquire(canceled, requests[0], waiters[0])
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 2, monitoringFairWaiters(t, db))
	first, err := repo.acquire(t.Context(), requests[0], waiters[0])
	require.NoError(t, err)
	require.Equal(t, waiters[0].id, first)
	id, err = repo.acquire(t.Context(), requests[1], waiters[1])
	require.Empty(t, id)
	var denial *service.MonitoringProbeBudgetDenial
	require.ErrorAs(t, err, &denial)
	require.Equal(t, "concurrency_limit", denial.Reason)
	require.NoError(t, repo.Release(t.Context(), first, service.MonitoringProbeTokenUsage{}))
	last, err := repo.acquire(t.Context(), requests[1], waiters[1])
	require.NoError(t, err)
	require.Equal(t, waiters[1].id, last)
	require.NoError(t, repo.Release(t.Context(), last, service.MonitoringProbeTokenUsage{}))
	require.Zero(t, monitoringFairWaiters(t, db))
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT used FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND scope_hash='' AND bucket_start=$1`, after.Truncate(time.Minute)).Scan(&used))
	require.EqualValues(t, 2, used, "only successful physical ownerships count, not rolled-back or blocked attempts")
}

func TestMonitoringProbeBudgetUTCWindowRollsBackNewTicket(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := &monitoringProbeBudgetRepository{db: db}
	policy := monitoringBudgetPolicy()
	policy.TokensPerDay = 1
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	_, after := installMonitoringBudgetWindowClock(t, db, false, false)
	_, err = db.ExecContext(t.Context(), `INSERT INTO monitoring_probe_budget_counters(dimension,scope_hash,bucket_start,tokens_used,tokens_regular)
 VALUES('global_day','',$1,1,1)`, after.Truncate(24*time.Hour))
	require.NoError(t, err)
	// An older generation cannot consume more tokens, but management requests
	// still have independent capacity and may pass this ineligible head.
	_, err = db.ExecContext(t.Context(), `INSERT INTO monitoring_probe_budget_waiters(id,site_hash,key_hashes,recovery,meter_tokens,expires_at)
 VALUES($1,'blocked-generation',ARRAY['blocked-key'],false,true,$2)`, uuid.NewString(), after.Add(time.Second))
	require.NoError(t, err)
	waiter := &monitoringBudgetWaiter{id: uuid.NewString(), deadline: time.Now().Add(time.Second)}
	request := service.MonitoringProbeBudgetRequest{SiteHash: "eligible-management", KeyHashes: []string{"management-key"}}
	id, err := repo.acquire(t.Context(), request, waiter)
	require.Empty(t, id)
	require.ErrorIs(t, err, errMonitoringBudgetWindowChanged)
	require.False(t, waiter.queued, "a rolled-back newly inserted ticket must not remain queued in memory")
	require.Equal(t, 1, monitoringFairWaiters(t, db), "only the older independent caller remains")
	id, err = repo.acquire(t.Context(), request, waiter)
	require.NoError(t, err, "the next attempt must register its own ticket rather than wait for a nonexistent one")
	require.Equal(t, waiter.id, id)
	require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{}))
	require.Equal(t, 1, monitoringFairWaiters(t, db), "do not delete the ineligible peer's pending ticket")
}

func TestMonitoringProbeBudgetUTCWindowPhysicalHTTP(t *testing.T) {
	for _, state := range []string{"available", "new window exhausted", "unstable clock"} {
		t.Run(state, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerMinute = 1
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			_, after := installMonitoringBudgetWindowClock(t, db, false, state == "unstable clock")
			if state == "new window exhausted" {
				_, err = db.ExecContext(t.Context(), `INSERT INTO monitoring_probe_budget_counters(dimension,scope_hash,bucket_start,used,regular_used)
 VALUES('global_minute','',$1,1,1)`, after.Truncate(time.Minute))
				require.NoError(t, err)
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)
			ctx := service.NewMonitoringProbeBudgetService(repo).Context(t.Context(), server.URL, false)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/quota", nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer rollover-physical-fixture")
			response, err := service.MonitoringProbeHTTPClient(ctx, server.Client()).Do(req)
			if state == "available" {
				require.NoError(t, err)
				require.Equal(t, http.StatusNoContent, response.StatusCode)
				require.NoError(t, response.Body.Close())
				require.EqualValues(t, 1, calls.Load(), "SQL retries must not duplicate the upstream request")
			} else {
				require.Error(t, err)
				require.Nil(t, response)
				require.Zero(t, calls.Load(), "a rolled-back old-window permit must never reach transport")
			}
			var leases, downstream int64
			require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM monitoring_probe_budget_leases`).Scan(&leases))
			require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM usage_logs`).Scan(&downstream))
			require.Zero(t, leases)
			require.Zero(t, downstream)
			require.Zero(t, monitoringFairWaiters(t, db))
		})
	}
}

func insertMonitoringFairWaiter(t *testing.T, db *sql.DB, request service.MonitoringProbeBudgetRequest, expires time.Duration) string {
	t.Helper()
	id := uuid.NewString()
	_, err := db.ExecContext(t.Context(), `INSERT INTO monitoring_probe_budget_waiters(id,site_hash,key_hashes,recovery,meter_tokens,expires_at)
 VALUES($1,$2,$3,$4,$5,clock_timestamp()+$6*interval '1 second')`, id, request.SiteHash, pq.Array(request.KeyHashes), request.Recovery, request.MeterTokens, expires.Seconds())
	require.NoError(t, err)
	return id
}

func TestMonitoringProbeBudgetSharedFIFOAcrossRepositories(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.Concurrency = 1
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	request := service.MonitoringProbeBudgetRequest{SiteHash: "busy-site", KeyHashes: []string{"shared-key"}}
	first, err := repo.Acquire(t.Context(), request)
	require.NoError(t, err)
	older := monitoringFairStart(t, NewMonitoringProbeBudgetRepository(db), t.Context(), request)
	require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, time.Second, 5*time.Millisecond)
	newerRequest := service.MonitoringProbeBudgetRequest{SiteHash: "new-site", KeyHashes: []string{"new-key"}, MeterTokens: true}
	newer := monitoringFairStart(t, NewMonitoringProbeBudgetRepository(db), t.Context(), newerRequest)
	require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 2 }, time.Second, 5*time.Millisecond)
	require.NoError(t, repo.Release(t.Context(), first, service.MonitoringProbeTokenUsage{}))
	oldResult := receiveMonitoringFairAdmission(t, older)
	require.NoError(t, oldResult.err)
	require.NotEmpty(t, oldResult.id)
	select {
	case result := <-newer:
		t.Fatalf("a later generation may not pass the earlier eligible management call: %+v", result)
	default:
	}
	require.NoError(t, repo.Release(t.Context(), oldResult.id, service.MonitoringProbeTokenUsage{}))
	newResult := receiveMonitoringFairAdmission(t, newer)
	require.NoError(t, newResult.err)
	require.NoError(t, repo.Release(t.Context(), newResult.id, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
	require.Zero(t, monitoringFairWaiters(t, db))
	summary, err := repo.Summary(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 3, summary.DayUsed)
	require.EqualValues(t, 7, summary.DayTokens)
	require.EqualValues(t, 1, summary.UsageReported)
	require.Zero(t, summary.ActiveRequests)
}

func TestMonitoringProbeBudgetSharedNativeReviewOrder(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := &monitoringProbeBudgetRepository{db: db}
	policy := monitoringBudgetPolicy()
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	requests := []service.MonitoringProbeBudgetRequest{
		{SiteHash: "exploration", KeyHashes: []string{"explore-key"}, Order: service.MonitoringProbeBudgetOrder{DueAt: now.Add(-time.Hour)}},
		{SiteHash: "routine-review", KeyHashes: []string{"review-key"}, Order: service.MonitoringProbeBudgetOrder{DueAt: now.Add(-time.Minute), ReviewAt: now.Add(-time.Minute)}},
		{SiteHash: "urgent-review", KeyHashes: []string{"urgent-key"}, MeterTokens: true, Order: service.MonitoringProbeBudgetOrder{DueAt: now.Add(-time.Second), ReviewAt: now.Add(-time.Hour)}},
	}
	waiters := make([]*monitoringBudgetWaiter, len(requests))
	for i, request := range requests {
		waiter := &monitoringBudgetWaiter{id: uuid.NewString(), deadline: time.Now().Add(time.Second)}
		tx, err := db.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		allowed, err := monitoringBudgetFairTurn(t.Context(), tx, now, request, policy, waiter, true)
		require.NoError(t, err)
		require.False(t, allowed)
		require.NoError(t, tx.Commit())
		waiters[i] = waiter
	}
	// The original SQL FIFO chooses index 0. No amount of per-runner sorting
	// can fix that lost priority once two independent channels meet here.
	for _, i := range []int{0, 1} {
		id, err := repo.acquire(t.Context(), requests[i], waiters[i])
		require.Empty(t, id, "routine work must not consume the released physical slot before the urgent review")
		var denial *service.MonitoringProbeBudgetDenial
		require.ErrorAs(t, err, &denial)
	}
	for _, i := range []int{2, 1, 0} {
		id, err := repo.acquire(t.Context(), requests[i], waiters[i])
		require.NoError(t, err)
		require.Equal(t, waiters[i].id, id)
		require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
	}
	require.Zero(t, monitoringFairWaiters(t, db))
	summary, err := repo.Summary(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 3, summary.DayUsed)
	require.EqualValues(t, 7, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
}

func TestMonitoringProbeBudgetSharedOrderAgeAndUnknown(t *testing.T) {
	for _, kind := range []string{"due age", "same age FIFO", "unknown FIFO", "future due", "invalid review"} {
		t.Run(kind, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := &monitoringProbeBudgetRepository{db: db}
			policy := monitoringBudgetPolicy()
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			now := time.Now().UTC().Truncate(time.Microsecond)
			orders := []service.MonitoringProbeBudgetOrder{{DueAt: now.Add(-time.Minute)}, {DueAt: now.Add(-time.Hour)}}
			first := 1
			switch kind {
			case "same age FIFO":
				orders[1] = orders[0]
				first = 0
			case "unknown FIFO":
				orders[0], orders[1] = service.MonitoringProbeBudgetOrder{}, service.MonitoringProbeBudgetOrder{}
				first = 0
			case "future due":
				orders[0] = service.MonitoringProbeBudgetOrder{DueAt: now.Add(time.Hour), ReviewAt: now.Add(-time.Hour)}
			case "invalid review":
				orders[0].ReviewAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			waiters := make([]*monitoringBudgetWaiter, 2)
			requests := make([]service.MonitoringProbeBudgetRequest, 2)
			for i, order := range orders {
				requests[i] = service.MonitoringProbeBudgetRequest{SiteHash: fmt.Sprintf("age-%d", i), KeyHashes: []string{fmt.Sprintf("age-key-%d", i)}, Order: order}
				waiters[i] = &monitoringBudgetWaiter{id: uuid.NewString(), deadline: time.Now().Add(time.Second)}
				tx, err := db.BeginTx(t.Context(), nil)
				require.NoError(t, err)
				_, err = monitoringBudgetFairTurn(t.Context(), tx, now, requests[i], policy, waiters[i], true)
				require.NoError(t, err)
				require.NoError(t, tx.Commit())
			}
			for _, i := range []int{first, 1 - first} {
				id, err := repo.acquire(t.Context(), requests[i], waiters[i])
				require.NoError(t, err)
				require.Equal(t, waiters[i].id, id)
				require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{}))
			}
			require.Zero(t, monitoringFairWaiters(t, db))
		})
	}
}

func TestMonitoringProbeBudgetSharedOrderMigrationAndRecovery(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := NewMonitoringProbeBudgetRepository(db)
	_, err := repo.SaveSettings(t.Context(), monitoringBudgetPolicy())
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `ALTER TABLE monitoring_probe_budget_waiters DROP CONSTRAINT monitoring_probe_waiter_order_finite,
 DROP COLUMN review_due_at,DROP COLUMN due_at`)
	require.NoError(t, err)
	request := service.MonitoringProbeBudgetRequest{SiteHash: "migration-order", KeyHashes: []string{"migration-key"}}
	id, err := repo.Acquire(t.Context(), request)
	require.Empty(t, id)
	require.Error(t, err, "missing coordination schema must not silently fall back")
	var used int64
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters`).Scan(&used))
	require.Zero(t, used)
	first := insertMonitoringFairWaiter(t, db, request, 5*time.Second)
	second := insertMonitoringFairWaiter(t, db, request, 5*time.Second)
	ddl, err := os.ReadFile("../../migrations/404_monitoring_probe_waiter_order.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = db.ExecContext(t.Context(), string(ddl))
		require.NoError(t, err)
	}
	var a, b time.Time
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT due_at FROM monitoring_probe_budget_waiters WHERE id=$1`, first).Scan(&a))
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT due_at FROM monitoring_probe_budget_waiters WHERE id=$1`, second).Scan(&b))
	require.Equal(t, a, b, "migration keeps old unknown tickets in their original position order")
	_, err = db.ExecContext(t.Context(), `UPDATE monitoring_probe_budget_waiters SET review_due_at='infinity' WHERE id=$1`, first)
	require.Error(t, err, "non-finite review clocks must be rejected by the persisted queue")
	_, err = db.ExecContext(t.Context(), `UPDATE monitoring_probe_budget_waiters SET due_at='-infinity' WHERE id=$1`, first)
	require.Error(t, err, "non-finite waiting age must not manufacture an unbeatable priority")
	require.Equal(t, 2, monitoringFairWaiters(t, db))
	_, err = db.ExecContext(t.Context(), `DELETE FROM monitoring_probe_budget_waiters WHERE id IN ($1,$2)`, first, second)
	require.NoError(t, err)
	id, err = repo.Acquire(t.Context(), request)
	require.NoError(t, err)
	require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{}))
	require.Zero(t, monitoringFairWaiters(t, db))
}

func TestMonitoringProbeBudgetSharedWaitLifecycle(t *testing.T) {
	for _, action := range []string{"cancel", "deadline", "wait_exhausted", "policy_off", "rate_changed", "tokens_changed"} {
		t.Run(action, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.Concurrency = 1
			policy, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			request := service.MonitoringProbeBudgetRequest{SiteHash: "waiting-site", KeyHashes: []string{"waiting-key"}, MeterTokens: true}
			first, err := repo.Acquire(t.Context(), request)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			if action == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), 150*time.Millisecond)
			}
			defer cancel()
			started := time.Now()
			done := monitoringFairStart(t, NewMonitoringProbeBudgetRepository(db), ctx, request)
			require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, time.Second, 5*time.Millisecond)
			switch action {
			case "cancel":
				cancel()
			case "policy_off":
				policy.Enabled = false
				_, err := repo.SaveSettings(t.Context(), policy)
				require.NoError(t, err)
			case "rate_changed":
				policy.RequestsPerDay = 1
				_, err := repo.SaveSettings(t.Context(), policy)
				require.NoError(t, err)
			case "tokens_changed":
				policy.TokensPerDay = 1
				_, err := repo.SaveSettings(t.Context(), policy)
				require.NoError(t, err)
				require.NoError(t, repo.Release(t.Context(), first, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
			}
			result := receiveMonitoringFairAdmission(t, done)
			if action == "policy_off" {
				require.NoError(t, result.err)
				require.NotEmpty(t, result.id)
				require.NoError(t, repo.Release(t.Context(), result.id, service.MonitoringProbeTokenUsage{Tokens: 3, Reported: true}))
			} else {
				require.Empty(t, result.id)
				switch action {
				case "cancel":
					require.ErrorIs(t, result.err, context.Canceled)
				case "deadline":
					require.ErrorIs(t, result.err, context.DeadlineExceeded)
				default:
					var denial *service.MonitoringProbeBudgetDenial
					require.ErrorAs(t, result.err, &denial)
					want := map[string]string{"wait_exhausted": "concurrency_limit", "rate_changed": "request_limit", "tokens_changed": "token_limit"}
					require.Equal(t, want[action], denial.Reason)
				}
			}
			require.Less(t, time.Since(started), 2*time.Second)
			require.Zero(t, monitoringFairWaiters(t, db), "one call cleans only its own pending state on every exit")
			require.NoError(t, repo.Release(t.Context(), first, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
			summary, err := repo.Summary(t.Context())
			require.NoError(t, err)
			expected := int64(1)
			if action == "policy_off" {
				expected = 2
			}
			require.Equal(t, expected, summary.DayUsed)
			require.Zero(t, summary.ActiveRequests)
		})
	}
}

func TestMonitoringProbeBudgetSharedLocalConcurrencyWaitAndRecovery(t *testing.T) {
	for _, scope := range []string{"site", "key"} {
		for _, action := range []string{"release", "cancel", "wait_exhausted", "native_release", "native_cancel", "native_deadline"} {
			t.Run(scope+"/"+action, func(t *testing.T) {
				db, _ := newBillingAuditDatabase(t)
				repo := NewMonitoringProbeBudgetRepository(db)
				policy := monitoringBudgetPolicy()
				if scope == "site" {
					policy.SiteConcurrency = 1
				} else {
					policy.KeyConcurrency = 1
				}
				_, err := repo.SaveSettings(t.Context(), policy)
				require.NoError(t, err)
				first := service.MonitoringProbeBudgetRequest{SiteHash: "local-held-site", KeyHashes: []string{"local-held-key"}}
				request := first
				if scope == "site" {
					request.KeyHashes = []string{"local-independent-key"}
				} else {
					request.SiteHash = "local-independent-site"
				}
				held, err := repo.Acquire(t.Context(), first)
				require.NoError(t, err)
				ctx, cancel := context.WithCancel(t.Context())
				if strings.HasPrefix(action, "native_") {
					cancel()
					ctx, cancel = context.WithTimeout(t.Context(), 4*time.Second)
					request.WaitForSlot = true
					if action == "native_deadline" {
						cancel()
						ctx, cancel = context.WithTimeout(t.Context(), 150*time.Millisecond)
					}
				}
				defer cancel()
				started := time.Now()
				done := monitoringFairStart(t, NewMonitoringProbeBudgetRepository(db), ctx, request)
				var early *monitoringFairAdmission
				require.Eventually(t, func() bool {
					select {
					case result := <-done:
						early = &result
						return true
					default:
						return monitoringFairWaiters(t, db) == 1
					}
				}, time.Second, 5*time.Millisecond)
				require.Nil(t, early, "a transient %s slot must use the original bounded queue, not consume an entire native nominal round", scope)
				var ticketID string
				var position int64
				if strings.HasPrefix(action, "native_") {
					var lifetime float64
					require.NoError(t, db.QueryRowContext(t.Context(), `SELECT id::text,position,EXTRACT(EPOCH FROM expires_at-clock_timestamp())
 FROM monitoring_probe_budget_waiters`).Scan(&ticketID, &position, &lifetime))
					require.LessOrEqual(t, lifetime, monitoringBudgetAutomaticTicketTTL.Seconds(), "an automatic request's live ticket is short-lived, not its total wait")
				}
				// A locally blocked older ticket must not occupy the free global
				// slots of another independent site/Key.
				independent, err := repo.Acquire(t.Context(), service.MonitoringProbeBudgetRequest{SiteHash: "other-site", KeyHashes: []string{"other-key"}})
				require.NoError(t, err)
				require.NotEmpty(t, independent)
				require.NoError(t, repo.Release(t.Context(), independent, service.MonitoringProbeTokenUsage{}))
				switch action {
				case "release", "native_release":
					if action == "native_release" {
						waitMonitoringBudgetTime(t, started.Add(1250*time.Millisecond))
						select {
						case <-done:
							t.Fatal("an automatic probe must retain its turn beyond the manual one-second allowance")
						default:
						}
						var retainedID string
						var retainedPosition int64
						var live bool
						require.NoError(t, db.QueryRowContext(t.Context(), `SELECT id::text,position,expires_at>clock_timestamp()
 FROM monitoring_probe_budget_waiters`).Scan(&retainedID, &retainedPosition, &live))
						require.Equal(t, ticketID, retainedID)
						require.Equal(t, position, retainedPosition, "renewal must preserve its native due age and original position")
						require.True(t, live)
					}
					require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{}))
				case "cancel", "native_cancel":
					cancel()
				}
				result := receiveMonitoringFairAdmission(t, done)
				if action == "release" || action == "native_release" {
					require.NoError(t, result.err)
					require.NotEmpty(t, result.id)
					require.NoError(t, repo.Release(t.Context(), result.id, service.MonitoringProbeTokenUsage{}))
				} else {
					require.Empty(t, result.id)
					switch action {
					case "cancel", "native_cancel":
						require.ErrorIs(t, result.err, context.Canceled)
					case "native_deadline":
						require.ErrorIs(t, result.err, context.DeadlineExceeded)
					default:
						var denial *service.MonitoringProbeBudgetDenial
						require.ErrorAs(t, result.err, &denial)
						require.Equal(t, "concurrency_limit", denial.Reason)
						require.Equal(t, scope, denial.Scope)
					}
				}
				require.Less(t, time.Since(started), 2*time.Second, "this fixture releases automatic work within two seconds; manual waits retain their original one-second bound")
				require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{}))
				require.Zero(t, monitoringFairWaiters(t, db))
				summary, err := repo.Summary(t.Context())
				require.NoError(t, err)
				expected := int64(2)
				if action == "release" || action == "native_release" {
					expected++
				}
				require.Equal(t, expected, summary.DayUsed)
				require.Zero(t, summary.ActiveRequests)
			})
		}
	}
}

func TestMonitoringProbeBudgetNativeTicketLossDoesNotResurrect(t *testing.T) {
	for _, loss := range []string{"deleted", "expired"} {
		t.Run(loss, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.SiteConcurrency = 1
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			request := service.MonitoringProbeBudgetRequest{SiteHash: "native-lost-site", KeyHashes: []string{"native-lost-key"}}
			held, err := repo.Acquire(t.Context(), request)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			request.WaitForSlot = true
			done := monitoringFairStart(t, NewMonitoringProbeBudgetRepository(db), ctx, request)
			require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, time.Second, 5*time.Millisecond)
			if loss == "deleted" {
				_, err = db.ExecContext(t.Context(), `DELETE FROM monitoring_probe_budget_waiters`)
			} else {
				_, err = db.ExecContext(t.Context(), `UPDATE monitoring_probe_budget_waiters SET expires_at=clock_timestamp()-interval '1 microsecond'`)
			}
			require.NoError(t, err)
			result := receiveMonitoringFairAdmission(t, done)
			require.Empty(t, result.id)
			require.ErrorIs(t, result.err, service.ErrMonitoringProbeBudgetUnavailable)
			require.Zero(t, monitoringFairWaiters(t, db), "lost live ownership must not manufacture a replacement ticket")
			require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{}))
			// A new original request is distinct from resurrecting the old owner.
			fresh, err := repo.Acquire(t.Context(), request)
			require.NoError(t, err)
			require.NotEmpty(t, fresh)
			require.NoError(t, repo.Release(t.Context(), fresh, service.MonitoringProbeTokenUsage{}))
			summary, err := repo.Summary(t.Context())
			require.NoError(t, err)
			require.EqualValues(t, 2, summary.DayUsed)
			require.Zero(t, summary.ActiveRequests)
		})
	}
}

func TestMonitoringProbeBudgetSharedWaitSkipsIneligibleHead(t *testing.T) {
	for _, blocked := range []string{"site_concurrency", "key_concurrency", "site_requests", "key_requests", "site_tokens", "key_tokens", "global_tokens", "recovery_reserve", "minute_request_reserve", "day_request_reserve", "minute_token_reserve", "day_token_reserve", "expired"} {
		t.Run(blocked, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.Concurrency = 3
			switch blocked {
			case "site_concurrency":
				policy.SiteConcurrency = 1
			case "key_concurrency":
				policy.KeyConcurrency = 1
			case "site_requests":
				policy.SiteRequestsPerMinute = 1
			case "key_requests":
				policy.KeyRequestsPerMinute = 1
			case "site_tokens":
				policy.SiteTokensPerMinute = 7
			case "key_tokens":
				policy.KeyTokensPerMinute = 7
			case "global_tokens":
				policy.TokensPerDay = 7
			case "minute_request_reserve":
				policy.RecoveryReservePercent, policy.RequestsPerMinute = 50, 2
			case "day_request_reserve":
				policy.RecoveryReservePercent, policy.RequestsPerDay = 50, 2
			case "minute_token_reserve":
				policy.RecoveryReservePercent, policy.TokensPerMinute = 50, 10
			case "day_token_reserve":
				policy.RecoveryReservePercent, policy.TokensPerDay = 50, 10
			}
			if blocked == "recovery_reserve" {
				policy.RecoveryReservePercent = 50
				policy.Concurrency = 2
			}
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			// The seed can block the head only while both use the same UTC bucket.
			_, nextMinute := installMonitoringBudgetWindowClock(t, db, false, false)
			_, err = db.ExecContext(t.Context(), `UPDATE fixture_budget_window_clock SET after_at=before_at`)
			require.NoError(t, err)
			head := service.MonitoringProbeBudgetRequest{SiteHash: "blocked-site", KeyHashes: []string{"blocked-key"}}
			candidate := service.MonitoringProbeBudgetRequest{SiteHash: "independent-site", KeyHashes: []string{"independent-key"}}
			var active string
			if blocked != "expired" {
				seed := head
				seed.MeterTokens = true
				if blocked == "key_concurrency" || blocked == "key_requests" || blocked == "key_tokens" {
					seed.SiteHash = "other-blocked-site"
				}
				active, err = repo.Acquire(t.Context(), seed)
				require.NoError(t, err)
				if blocked != "site_concurrency" && blocked != "key_concurrency" && blocked != "recovery_reserve" {
					require.NoError(t, repo.Release(t.Context(), active, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
				}
			}
			if blocked == "site_tokens" || blocked == "key_tokens" || blocked == "global_tokens" {
				head.MeterTokens = true
			}
			if blocked == "minute_token_reserve" || blocked == "day_token_reserve" {
				head.MeterTokens = true
				candidate.MeterTokens = true
			}
			if blocked == "recovery_reserve" || blocked == "minute_request_reserve" || blocked == "day_request_reserve" || blocked == "minute_token_reserve" || blocked == "day_token_reserve" {
				candidate.Recovery = true
			}
			expiry := 5 * time.Second
			if blocked == "expired" {
				expiry = -time.Second
			}
			oldID := insertMonitoringFairWaiter(t, db, head, expiry)
			_, err = db.ExecContext(t.Context(), `UPDATE monitoring_probe_budget_waiters SET review_due_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, oldID)
			require.NoError(t, err)
			id, err := repo.Acquire(t.Context(), candidate)
			require.NoError(t, err, "an ineligible/expired head must not block a different eligible source")
			require.NotEmpty(t, id)
			require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{}))
			if active != "" {
				require.NoError(t, repo.Release(t.Context(), active, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
			}
			var count int
			require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM monitoring_probe_budget_waiters WHERE id=$1`, oldID).Scan(&count))
			if blocked == "expired" {
				require.Zero(t, count)
			} else {
				require.Equal(t, 1, count, "do not retire another call's still-live ticket")
			}
			if blocked != "key_tokens" {
				return
			}

			// After rollover the original review is eligible again. Later work
			// must wait for it, without consuming any of the new minute's budget.
			_, err = db.ExecContext(t.Context(), `UPDATE fixture_budget_window_clock SET after_at=$1`, nextMinute)
			require.NoError(t, err)
			later := &monitoringBudgetWaiter{id: uuid.NewString(), deadline: time.Now().Add(time.Second)}
			first := &monitoringBudgetWaiter{id: oldID, queued: true, deadline: later.deadline}
			r := RequireFixtureType[*monitoringProbeBudgetRepository](t, repo)
			id, err = r.acquire(t.Context(), candidate, later)
			require.Empty(t, id)
			var denial *service.MonitoringProbeBudgetDenial
			require.ErrorAs(t, err, &denial)
			require.Equal(t, "concurrency_limit", denial.Reason)
			require.Equal(t, 2, monitoringFairWaiters(t, db))
			checkUsage := func(wantUsed, wantTokens int64) {
				t.Helper()
				var used, tokens int64
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COALESCE(sum(used) FILTER (WHERE bucket_start=$1),0),sum(tokens_used)
 FROM monitoring_probe_budget_counters WHERE dimension='global_minute'`, nextMinute.Truncate(time.Minute)).Scan(&used, &tokens))
				require.Equal(t, wantUsed, used)
				require.Equal(t, wantTokens, tokens)
			}
			checkUsage(0, 7)
			id, err = r.acquire(t.Context(), head, first)
			require.NoError(t, err)
			require.Equal(t, oldID, id)
			require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
			id, err = r.acquire(t.Context(), candidate, later)
			require.NoError(t, err)
			require.Equal(t, later.id, id)
			require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{}))
			require.Zero(t, monitoringFairWaiters(t, db))
			checkUsage(2, 14)
		})
	}
}

func TestMonitoringProbeBudgetSharedWaitFailureAtomicity(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.Concurrency = 1
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	request := service.MonitoringProbeBudgetRequest{SiteHash: "failure-site", KeyHashes: []string{"failure-key"}, MeterTokens: true}
	first, err := repo.Acquire(t.Context(), request)
	require.NoError(t, err)
	done := monitoringFairStart(t, repo, t.Context(), request)
	require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, time.Second, 5*time.Millisecond)
	_, err = db.ExecContext(t.Context(), `CREATE FUNCTION fixture_reject_fair_lease() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'fixture admission rollback'; END $$;
 CREATE TRIGGER fixture_reject_fair_lease BEFORE INSERT ON monitoring_probe_budget_leases
 FOR EACH ROW EXECUTE FUNCTION fixture_reject_fair_lease()`)
	require.NoError(t, err)
	require.NoError(t, repo.Release(t.Context(), first, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
	got := receiveMonitoringFairAdmission(t, done)
	require.Error(t, got.err)
	require.Empty(t, got.id)
	require.Zero(t, monitoringFairWaiters(t, db), "rolling back the admission must still retire only its own failed ticket")
	summary, err := repo.Summary(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, summary.DayUsed)
	require.EqualValues(t, 7, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
	_, err = db.ExecContext(t.Context(), `DROP TRIGGER fixture_reject_fair_lease ON monitoring_probe_budget_leases; DROP FUNCTION fixture_reject_fair_lease()`)
	require.NoError(t, err)
	id, err := repo.Acquire(t.Context(), request)
	require.NoError(t, err)
	require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{Reported: true}))
}

func TestMonitoringProbeBudgetSharedWaitCannotResumeAfterLockExpiry(t *testing.T) {
	for _, reason := range []string{"concurrency_limit", "recovery_reserve"} {
		t.Run(reason, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.Concurrency = 1
			if reason == "recovery_reserve" {
				policy.Concurrency = 2
				policy.RecoveryReservePercent = 50
			}
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			request := service.MonitoringProbeBudgetRequest{SiteHash: "expiry-site", KeyHashes: []string{"expiry-key"}}
			held, err := repo.Acquire(t.Context(), request)
			require.NoError(t, err)
			done := monitoringFairStart(t, repo, t.Context(), request)
			require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, time.Second, 5*time.Millisecond)
			lock, err := db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer func() { _ = lock.Rollback() }()
			_, err = lock.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock($1)`, monitoringProbeBudgetLockID)
			require.NoError(t, err)
			_, err = lock.ExecContext(t.Context(), `UPDATE monitoring_probe_budget_leases SET released_at=clock_timestamp() WHERE id=$1`, held)
			require.NoError(t, err)
			time.Sleep(monitoringBudgetWaitDuration + 100*time.Millisecond)
			require.NoError(t, lock.Commit())
			got := receiveMonitoringFairAdmission(t, done)
			require.Empty(t, got.id, "a slot freed after the waiting window cannot retroactively admit the expired ticket")
			var denial *service.MonitoringProbeBudgetDenial
			require.ErrorAs(t, got.err, &denial)
			require.Equal(t, reason, denial.Reason)
			require.Zero(t, monitoringFairWaiters(t, db))
			summary, err := repo.Summary(t.Context())
			require.NoError(t, err)
			require.EqualValues(t, 1, summary.DayUsed)
			require.Zero(t, summary.ActiveRequests)
		})
	}
}

func TestMonitoringProbeBudgetSharedWaitRollsBackLateAdmission(t *testing.T) {
	for _, reason := range []string{"concurrency_limit", "recovery_reserve"} {
		for _, meter := range []bool{false, true} {
			t.Run(reason+"/meter="+fmt.Sprint(meter), func(t *testing.T) {
				db, _ := newBillingAuditDatabase(t)
				repo := NewMonitoringProbeBudgetRepository(db)
				policy := monitoringBudgetPolicy()
				policy.Concurrency = 1
				if reason == "recovery_reserve" {
					policy.Concurrency, policy.RecoveryReservePercent = 2, 50
				}
				_, err := repo.SaveSettings(t.Context(), policy)
				require.NoError(t, err)
				request := service.MonitoringProbeBudgetRequest{SiteHash: "late-fair-site", KeyHashes: []string{"late-fair-key"}, MeterTokens: meter}
				held, err := repo.Acquire(t.Context(), request)
				require.NoError(t, err)
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				done := monitoringFairStart(t, repo, ctx, request)
				require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, time.Second, 5*time.Millisecond)
				peer := insertMonitoringFairWaiter(t, db, service.MonitoringProbeBudgetRequest{SiteHash: "peer-site", KeyHashes: []string{"peer-key"}}, 10*time.Second)
				var beforePeer string
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT to_jsonb(w)::text FROM monitoring_probe_budget_waiters w WHERE id=$1`, peer).Scan(&beforePeer))
				_, err = db.ExecContext(t.Context(), `CREATE SEQUENCE late_fair_write;
 CREATE FUNCTION late_fair_write() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 PERFORM nextval('late_fair_write');
 PERFORM pg_sleep(1.1);
 RETURN NEW;
 END $$;
 CREATE TRIGGER late_fair_write AFTER INSERT ON monitoring_probe_budget_leases
 FOR EACH ROW EXECUTE FUNCTION late_fair_write()`)
				require.NoError(t, err)
				require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
				got := receiveMonitoringFairAdmission(t, done)
				require.Empty(t, got.id, "a queued caller must not receive ownership after SQL writes outlive its waiting deadline")
				var denial *service.MonitoringProbeBudgetDenial
				require.ErrorAs(t, got.err, &denial)
				require.Equal(t, reason, denial.Reason)
				require.Equal(t, "global", denial.Scope)
				var waited bool
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT is_called FROM late_fair_write`).Scan(&waited))
				require.True(t, waited, "prove expiry happened inside a real lease write, not before a candidate reached admission")
				var afterPeer string
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT to_jsonb(w)::text FROM monitoring_probe_budget_waiters w WHERE id=$1`, peer).Scan(&afterPeer))
				require.Equal(t, beforePeer, afterPeer, "a timed-out admission retires only its own ticket")
				require.Equal(t, 1, monitoringFairWaiters(t, db))
				summary, err := repo.Summary(t.Context())
				require.NoError(t, err)
				require.EqualValues(t, 1, summary.DayUsed, "late claim counters roll back atomically")
				require.EqualValues(t, 1, summary.DayRegular)
				require.Zero(t, summary.ActiveRequests)
				require.Zero(t, summary.UsagePending)
				if meter {
					require.EqualValues(t, 7, summary.DayTokens)
					require.EqualValues(t, 1, summary.UsageReported)
				} else {
					require.Zero(t, summary.DayTokens)
					require.Zero(t, summary.UsageReported)
				}
				require.Zero(t, summary.UsageUnknown)
				_, err = db.ExecContext(t.Context(), `DROP TRIGGER late_fair_write ON monitoring_probe_budget_leases; DROP FUNCTION late_fair_write(); DROP SEQUENCE late_fair_write`)
				require.NoError(t, err)
				_, err = db.ExecContext(t.Context(), `DELETE FROM monitoring_probe_budget_waiters WHERE id=$1`, peer)
				require.NoError(t, err)
				id, err := repo.Acquire(t.Context(), request)
				require.NoError(t, err)
				require.NotEmpty(t, id, "the same source can recover after database latency is removed")
				require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{Tokens: 3, Reported: true}))
			})
		}
	}
}

func TestMonitoringProbeBudgetSharedFirstTicketLateWrite(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.Concurrency, policy.KeyConcurrency = 2, 1
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	blocked := service.MonitoringProbeBudgetRequest{SiteHash: "blocked-site", KeyHashes: []string{"blocked-key"}}
	held, err := repo.Acquire(t.Context(), blocked)
	require.NoError(t, err)
	peer := insertMonitoringFairWaiter(t, db, blocked, 10*time.Second)
	_, err = db.ExecContext(t.Context(), `CREATE FUNCTION first_ticket_delay() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN PERFORM pg_sleep(1.1); RETURN NEW; END $$;
 CREATE TRIGGER first_ticket_delay AFTER INSERT ON monitoring_probe_budget_leases
 FOR EACH ROW EXECUTE FUNCTION first_ticket_delay()`)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	request := service.MonitoringProbeBudgetRequest{SiteHash: "independent-site", KeyHashes: []string{"independent-key"}}
	id, err := repo.Acquire(ctx, request)
	require.Empty(t, id, "the first transaction can queue and become eligible without a prior denial")
	var denial *service.MonitoringProbeBudgetDenial
	require.ErrorAs(t, err, &denial)
	require.Equal(t, "concurrency_limit", denial.Reason)
	require.Equal(t, "global", denial.Scope)
	var remaining string
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT id::text FROM monitoring_probe_budget_waiters`).Scan(&remaining))
	require.Equal(t, peer, remaining)
	summary, err := repo.Summary(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, summary.DayUsed)
	require.EqualValues(t, 1, summary.ActiveRequests, "the unrelated blocked source retains its original lease")
	_, err = db.ExecContext(t.Context(), `DROP TRIGGER first_ticket_delay ON monitoring_probe_budget_leases; DROP FUNCTION first_ticket_delay()`)
	require.NoError(t, err)
	id, err = repo.Acquire(t.Context(), request)
	require.NoError(t, err)
	require.NotEmpty(t, id, "a locally blocked older source still does not reserve global capacity")
	require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{}))
	require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{}))
}

func TestMonitoringProbeBudgetSharedLateWritePhysicalHTTP(t *testing.T) {
	for _, path := range []string{"/quota", "/v1/responses"} {
		t.Run(path, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.Concurrency = 1
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			held, err := repo.Acquire(t.Context(), service.MonitoringProbeBudgetRequest{SiteHash: "seed-site", KeyHashes: []string{"seed-key"}})
			require.NoError(t, err)
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sends.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"status":"completed","usage":{"input_tokens":4,"output_tokens":3,"total_tokens":7}}`)
			}))
			t.Cleanup(server.Close)
			budget := service.NewMonitoringProbeBudgetService(repo)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx = budget.Context(ctx, server.URL, false)
			method := http.MethodGet
			if path == "/v1/responses" {
				method = http.MethodPost
			}
			req, err := http.NewRequestWithContext(ctx, method, server.URL+path, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer late-fair-http-fixture")
			client := service.MonitoringProbeHTTPClient(ctx, server.Client())
			done := make(chan error, 1)
			go func() {
				response, err := client.Do(req)
				if response != nil {
					_, _ = io.Copy(io.Discard, response.Body)
					_ = response.Body.Close()
				}
				done <- err
			}()
			require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, time.Second, 5*time.Millisecond)
			_, err = db.ExecContext(t.Context(), `CREATE FUNCTION physical_fair_delay() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN PERFORM pg_sleep(1.1); RETURN NEW; END $$;
 CREATE TRIGGER physical_fair_delay AFTER INSERT ON monitoring_probe_budget_leases
 FOR EACH ROW EXECUTE FUNCTION physical_fair_delay()`)
			require.NoError(t, err)
			require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{}))
			select {
			case err := <-done:
				var denial *service.MonitoringProbeBudgetDenial
				require.ErrorAs(t, err, &denial)
				require.Equal(t, "concurrency_limit", denial.Reason)
			case <-ctx.Done():
				t.Fatal("physical request did not observe the bounded budget rejection")
			}
			require.Zero(t, sends.Load(), "a rolled-back late claim grants no physical request")
			require.Zero(t, monitoringFairWaiters(t, db))
			summary, err := repo.Summary(t.Context())
			require.NoError(t, err)
			require.EqualValues(t, 1, summary.DayUsed)
			require.Zero(t, summary.DayTokens)
			require.Zero(t, summary.UsagePending)
			require.Zero(t, summary.UsageUnknown)
			require.Zero(t, summary.ActiveRequests)
			_, err = db.ExecContext(t.Context(), `DROP TRIGGER physical_fair_delay ON monitoring_probe_budget_leases; DROP FUNCTION physical_fair_delay()`)
			require.NoError(t, err)
			ctx = budget.Context(t.Context(), server.URL, false)
			response, err := client.Do(req.Clone(ctx))
			require.NoError(t, err)
			_, err = io.Copy(io.Discard, response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			require.EqualValues(t, 1, sends.Load(), "the original caller recovers after the SQL delay is removed")
			summary, err = repo.Summary(t.Context())
			require.NoError(t, err)
			require.EqualValues(t, 2, summary.DayUsed, "the failed admission was not charged or replayed")
			require.Zero(t, summary.ActiveRequests)
			require.Zero(t, summary.UsagePending)
			require.Zero(t, summary.UsageUnknown)
			if path == "/v1/responses" {
				require.EqualValues(t, 7, summary.DayTokens)
				require.EqualValues(t, 1, summary.UsageReported)
			} else {
				require.Zero(t, summary.DayTokens, "management requests do not invent generation usage")
				require.Zero(t, summary.UsageReported)
			}
		})
	}
}

func TestMonitoringProbeBudgetSharedInvalidLeaseBeforeCommit(t *testing.T) {
	for _, state := range []string{"expired", "released"} {
		t.Run(state, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			_, err := repo.SaveSettings(t.Context(), monitoringBudgetPolicy())
			require.NoError(t, err)
			_, err = db.ExecContext(t.Context(), fmt.Sprintf(`CREATE FUNCTION invalidate_fair_lease() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 IF TG_ARGV[0]='expired' THEN
 UPDATE monitoring_probe_budget_leases SET expires_at=clock_timestamp()-interval '1 microsecond' WHERE id=NEW.id;
 ELSE
 UPDATE monitoring_probe_budget_leases SET released_at=clock_timestamp() WHERE id=NEW.id;
 END IF;
 RETURN NEW;
 END $$;
 CREATE TRIGGER invalidate_fair_lease AFTER INSERT ON monitoring_probe_budget_leases
 FOR EACH ROW EXECUTE FUNCTION invalidate_fair_lease('%s')`, state))
			require.NoError(t, err)
			request := service.MonitoringProbeBudgetRequest{SiteHash: "invalid-lease-site", KeyHashes: []string{"invalid-lease-key"}, MeterTokens: true}
			id, err := repo.Acquire(t.Context(), request)
			require.ErrorIs(t, err, service.ErrMonitoringProbeBudgetLeaseLost)
			require.Empty(t, id)
			var counters, leases, waiters int
			require.NoError(t, db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM monitoring_probe_budget_counters),
 (SELECT count(*) FROM monitoring_probe_budget_leases),(SELECT count(*) FROM monitoring_probe_budget_waiters)`).Scan(&counters, &leases, &waiters))
			require.Zero(t, counters, "no request or token allowance is consumed by an invalid grant")
			require.Zero(t, leases, "the invalid row is rolled back, not retained as fake pending usage")
			require.Zero(t, waiters)
			_, err = db.ExecContext(t.Context(), `DROP TRIGGER invalidate_fair_lease ON monitoring_probe_budget_leases; DROP FUNCTION invalidate_fair_lease()`)
			require.NoError(t, err)
			id, err = repo.Acquire(t.Context(), request)
			require.NoError(t, err)
			require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
			summary, err := repo.Summary(t.Context())
			require.NoError(t, err)
			require.EqualValues(t, 1, summary.DayUsed)
			require.EqualValues(t, 7, summary.DayTokens)
			require.EqualValues(t, 1, summary.UsageReported)
			require.Zero(t, summary.UsagePending)
			require.Zero(t, summary.ActiveRequests)
		})
	}
}

func TestMonitoringProbeBudgetSharedWaitMigrationAndBound(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	_, err := repo.SaveSettings(ctx, policy)
	require.NoError(t, err)
	seed, err := repo.Acquire(ctx, service.MonitoringProbeBudgetRequest{SiteHash: "recorded-site", KeyHashes: []string{"recorded-key"}, MeterTokens: true})
	require.NoError(t, err)
	require.NoError(t, repo.Release(ctx, seed, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
	accounting := func() string {
		t.Helper()
		var value string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT json_build_array(
 (SELECT json_agg(c ORDER BY dimension,scope_hash,bucket_start) FROM monitoring_probe_budget_counters c),
 (SELECT json_agg(l ORDER BY id) FROM monitoring_probe_budget_leases l))::text`).Scan(&value))
		return value
	}
	before := accounting()
	request := service.MonitoringProbeBudgetRequest{SiteHash: "private-site", KeyHashes: []string{"private-key"}}
	oldID := insertMonitoringFairWaiter(t, db, request, 5*time.Second)
	ddl, err := os.ReadFile("../../migrations/353_monitoring_probe_budget_waiters.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(ddl))
	require.NoError(t, err)
	require.Equal(t, 1, monitoringFairWaiters(t, db), "migration replay cannot clear active waiters")
	_, err = db.ExecContext(ctx, `INSERT INTO monitoring_probe_budget_waiters(id,site_hash,key_hashes,recovery,meter_tokens,expires_at)
 SELECT gen_random_uuid(),'capacity-site',ARRAY['capacity-key'],false,false,clock_timestamp()+interval '5 seconds'
 FROM generate_series(1,$1)`, monitoringBudgetMaxWaiters-1)
	require.NoError(t, err)
	started := time.Now()
	id, err := repo.Acquire(ctx, request)
	var denial *service.MonitoringProbeBudgetDenial
	require.ErrorAs(t, err, &denial)
	require.Equal(t, "global", denial.Scope)
	require.Empty(t, id)
	require.Less(t, time.Since(started), monitoringBudgetWaitDuration, "full queue must not retain an unregistered request")
	require.Equal(t, monitoringBudgetMaxWaiters, monitoringFairWaiters(t, db))
	_, err = db.ExecContext(ctx, `DELETE FROM monitoring_probe_budget_waiters WHERE id<>$1`, oldID)
	require.NoError(t, err)
	var counters, leases int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM monitoring_probe_budget_counters`).Scan(&counters))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM monitoring_probe_budget_leases`).Scan(&leases))
	require.Positive(t, counters)
	require.Equal(t, 1, leases)
	require.Equal(t, before, accounting(), "waiting and migration replay cannot change previously recorded actual usage")
	_, err = db.ExecContext(ctx, `DROP TABLE monitoring_probe_budget_waiters`)
	require.NoError(t, err, "rollback is confined to the disposable private database")
	_, err = repo.Acquire(ctx, request)
	require.Error(t, err, "enabled admission fails closed when shared scheduling state is unavailable")
	require.Equal(t, before, accounting(), "dropping the private queue must preserve the original nonempty ledger")
	_, err = db.ExecContext(ctx, string(ddl))
	require.NoError(t, err)
	orderDDL, err := os.ReadFile("../../migrations/404_monitoring_probe_waiter_order.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(orderDDL))
	require.NoError(t, err)
	id, err = repo.Acquire(ctx, request)
	require.NoError(t, err)
	require.NoError(t, repo.Release(ctx, id, service.MonitoringProbeTokenUsage{}))
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
	t.Logf("waiter bound=%d; replay/rollback preserve accounting and recovery", monitoringBudgetMaxWaiters)
}

func TestMonitoringProbeBudgetSharedFullQueueDoesNotBlockIndependentSource(t *testing.T) {
	for _, blocked := range []string{"site_concurrency", "key_concurrency", "site_requests", "key_requests", "site_tokens", "key_tokens", "global_tokens", "recovery_reserve"} {
		t.Run(blocked, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.Concurrency, policy.SiteConcurrency, policy.KeyConcurrency = 3, 3, 3
			switch blocked {
			case "site_concurrency":
				policy.SiteConcurrency = 1
			case "key_concurrency":
				policy.KeyConcurrency = 1
			case "site_requests":
				policy.SiteRequestsPerMinute = 1
			case "key_requests":
				policy.KeyRequestsPerMinute = 1
			case "site_tokens":
				policy.SiteTokensPerMinute = 7
			case "key_tokens":
				policy.KeyTokensPerMinute = 7
			case "global_tokens":
				policy.TokensPerDay = 7
			case "recovery_reserve":
				policy.Concurrency, policy.RecoveryReservePercent = 2, 50
			}
			policy, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			busy := service.MonitoringProbeBudgetRequest{SiteHash: "full-blocked-site", KeyHashes: []string{"full-blocked-key"}, MeterTokens: true}
			held, err := repo.Acquire(t.Context(), busy)
			require.NoError(t, err)
			tokens := int64(0)
			if blocked == "site_tokens" || blocked == "key_tokens" || blocked == "global_tokens" {
				tokens = 7
				require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{Tokens: tokens, Reported: true}))
			}
			_, err = db.ExecContext(t.Context(), `INSERT INTO monitoring_probe_budget_waiters(id,site_hash,key_hashes,recovery,meter_tokens,expires_at)
 SELECT gen_random_uuid(),$1,ARRAY[$2]::text[],false,true,clock_timestamp()+interval '5 seconds'
 FROM generate_series(1,$3)`, busy.SiteHash, busy.KeyHashes[0], monitoringBudgetMaxWaiters)
			require.NoError(t, err)
			independent := service.MonitoringProbeBudgetRequest{SiteHash: "full-independent-site", KeyHashes: []string{"full-independent-key"},
				MeterTokens: blocked != "global_tokens", Recovery: blocked == "recovery_reserve"}
			id, err := repo.Acquire(t.Context(), independent)
			require.NoError(t, err, "a queue full of locally blocked waiters must not deny another source's free physical slot")
			require.NotEmpty(t, id)
			require.Equal(t, monitoringBudgetMaxWaiters, monitoringFairWaiters(t, db), "direct independent admission must not exceed the waiting bound or erase peers")
			if independent.MeterTokens {
				require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{Tokens: 7, Reported: true}))
				tokens += 7
			} else {
				require.NoError(t, repo.Release(t.Context(), id, service.MonitoringProbeTokenUsage{}))
			}
			require.NoError(t, repo.Release(t.Context(), held, service.MonitoringProbeTokenUsage{}))
			// Restore each old candidate's specific constraint through the original
			// settings contract. Its older ticket must then protect the next free slot.
			policy.Concurrency, policy.SiteConcurrency, policy.KeyConcurrency, policy.RecoveryReservePercent = 3, 3, 3, 0
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 100, 100
			policy.SiteTokensPerMinute, policy.KeyTokensPerMinute, policy.TokensPerDay = 0, 0, 0
			_, err = repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			_, err = repo.Acquire(t.Context(), independent)
			var denial *service.MonitoringProbeBudgetDenial
			require.ErrorAs(t, err, &denial, "once older peers are eligible again the full queue must protect their turn")
			require.Equal(t, "global", denial.Scope)
			summary, err := repo.Summary(t.Context())
			require.NoError(t, err)
			require.EqualValues(t, 2, summary.DayUsed)
			require.EqualValues(t, tokens, summary.DayTokens)
			require.Zero(t, summary.ActiveRequests)
			var downstream int
			require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM usage_logs`).Scan(&downstream))
			require.Zero(t, downstream)
		})
	}
}

func TestMonitoringProbeBudgetSharedSlotWaitAndRecovery(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	db.SetMaxOpenConns(1) // Waiting must leave the sole connection available for Release.
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.Concurrency = 1
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	request := service.MonitoringProbeBudgetRequest{SiteHash: "fairness-site", KeyHashes: []string{"fairness-key"}}
	first, err := repo.Acquire(t.Context(), request)
	require.NoError(t, err)
	finished := make(chan monitoringFairAdmission, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	go func() {
		id, err := NewMonitoringProbeBudgetRepository(db).Acquire(ctx, request)
		finished <- monitoringFairAdmission{id, err}
	}()
	select {
	case got := <-finished:
		t.Fatalf("shared concurrency contention must wait briefly instead of immediately losing a scheduler turn: id=%q error=%v", got.id, got.err)
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, repo.Release(t.Context(), first, service.MonitoringProbeTokenUsage{}))
	select {
	case got := <-finished:
		require.NoError(t, got.err)
		require.NotEmpty(t, got.id)
		require.NoError(t, repo.Release(t.Context(), got.id, service.MonitoringProbeTokenUsage{}))
	case <-time.After(time.Second):
		t.Fatal("the waiting physical request did not acquire the released shared slot")
	}
	summary, err := repo.Summary(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 2, summary.DayUsed, "only physical admissions consume requests, never their waiting attempts")
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, summary.DayTokens)
}
