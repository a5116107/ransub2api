//go:build integration

package repository_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/accounttimer"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type automaticMembershipFixture struct {
	db                              *sql.DB
	client                          *dbent.Client
	command                         *service.ProcurementPreviewCommand
	channels                        *service.ChannelService
	sends                           *atomic.Int64
	repo                            service.ProcurementManagementRepository
	group, account, fingerprintPlan int64
	approval                        *service.ProcurementManagementPreview
}

func newAutomaticMembershipFixture(t *testing.T) automaticMembershipFixture {
	t.Helper()
	db, client, command, channels, sends, fingerprintPlan := repository.ProcurementQualificationTestFixture(t)
	repo, err := channels.ProcurementManagementRepository()
	require.NoError(t, err)
	f := automaticMembershipFixture{db: db, client: client, command: command, channels: channels, sends: sends, fingerprintPlan: fingerprintPlan, repo: repo, group: *command.ProductGroupID, account: command.Requests[0].AccountID}
	f.approval = f.activate(t)
	return f
}

func (f automaticMembershipFixture) activate(t *testing.T) *service.ProcurementManagementPreview {
	t.Helper()
	db, command, channels := f.db, f.command, f.channels
	_, err := db.ExecContext(t.Context(), `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, f.account, f.group)
	require.NoError(t, err)
	input := service.ProcurementManagementEvidence{Scopes: []service.ProcurementMembershipScopeSelection{{SourceMapping: *command.SourceMapping, Request: command.Requests[0]}}, Pricing: channels.ProcurementComponentPrice}
	p, err := f.repo.PreviewProcurementManagement(t.Context(), f.group, []int64{f.account}, input)
	require.NoError(t, err)
	diagnostic, _ := json.Marshal(p)
	require.True(t, p.CanConfirm, string(diagnostic))
	state, err := f.repo.SaveProcurementManagement(t.Context(), f.group, &service.ProcurementManagementCommand{Version: 2, Mode: "review", ExpectedRevision: p.State.Revision, AccountIDs: []int64{f.account}, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint, Scopes: p.Scopes}, channels.ProcurementComponentPrice)
	require.NoError(t, err)
	p, err = f.repo.PreviewProcurementManagement(t.Context(), f.group, nil, service.ProcurementManagementEvidence{PrepareAuto: true, Pricing: channels.ProcurementComponentPrice})
	require.NoError(t, err)
	_, err = f.repo.SaveProcurementManagement(t.Context(), f.group, &service.ProcurementManagementCommand{Version: 4, Mode: "auto", ExpectedRevision: state.Revision, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint}, channels.ProcurementComponentPrice)
	require.NoError(t, err)
	return p
}

func newSharedSupplyProducts(t *testing.T) (automaticMembershipFixture, *service.Group, *service.Group) {
	t.Helper()
	f := newAutomaticMembershipFixture(t)
	groups := repository.NewGroupRepository(f.client, f.db)
	first, err := groups.GetByID(t.Context(), f.group)
	require.NoError(t, err)
	second := &service.Group{Name: "Shared supply product", Platform: first.Platform, Status: service.StatusActive, RateMultiplier: first.RateMultiplier,
		ProfitControlEnabled: true, ProcurementPolicy: first.ProcurementPolicy}
	require.NoError(t, groups.Create(t.Context(), second))
	t.Cleanup(func() {
		_, err := f.db.ExecContext(context.Background(), `DELETE FROM groups WHERE id=$1`, second.ID)
		require.NoError(t, err)
	})
	sibling := f
	sibling.group = second.ID
	sibling.activate(t)
	return f, first, second
}

func (f automaticMembershipFixture) state(t *testing.T) *service.ProcurementManagementState {
	t.Helper()
	s, err := f.repo.ReadProcurementManagement(t.Context(), f.group)
	require.NoError(t, err)
	return s
}

func (f automaticMembershipFixture) concurrentTicks(t *testing.T, price service.ProcurementComponentPriceEvaluator) {
	t.Helper()
	errs := make(chan error, 2)
	for range 2 {
		worker := assertions.Type[service.ProcurementMembershipMaintainer](t, repository.NewChannelRepository(f.db))
		go func() { errs <- worker.ReconcileProcurementMemberships(t.Context(), price) }()
	}
	a, b := <-errs, <-errs
	require.NoError(t, a)
	require.NoError(t, b)
}

func TestProcurementAutomaticMembershipConcurrentProducts(t *testing.T) {
	f, first, second := newSharedSupplyProducts(t)
	ctx := t.Context()
	_, err := f.db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id IN ($2,$3)`, f.account, first.ID, second.ID)
	require.NoError(t, err)
	var before int64
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT COALESCE(max(id),0) FROM scheduler_outbox`).Scan(&before))
	// Each worker has locked a different product before pricing the shared
	// account. Neither may publish a partial update or miss its restoration.
	ready := make(chan struct{})
	var calls atomic.Int32
	price := func(ctx context.Context, in service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
		if calls.Add(1) == 2 {
			close(ready)
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return nil
		}
		return f.channels.ProcurementComponentPrice(ctx, in)
	}
	f.concurrentTicks(t, price)
	require.GreaterOrEqual(t, calls.Load(), int32(2))
	for _, id := range []int64{first.ID, second.ID} {
		state, err := f.repo.ReadProcurementManagement(ctx, id)
		require.NoError(t, err)
		require.Equal(t, 1, state.CurrentOwned)
		require.NotNil(t, state.LastRun)
		require.Equal(t, "applied", state.LastRun.State)
		var notices int
		require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox WHERE id>$1 AND payload->'group_ids'=jsonb_build_array($2::bigint) AND payload->'account_ids'=jsonb_build_array($3::bigint)`, before, id, f.account).Scan(&notices))
		require.Equal(t, 1, notices)
	}
	require.EqualValues(t, 3, f.sends.Load(), "maintenance must not start a new probe")
}

func TestProcurementAutomaticMembershipRollbackAndConcurrency(t *testing.T) {
	for _, scenario := range []string{"outbox_failure", "concurrent_ticks", "cancel", "deadline", "conflict_twice", "conflict_price_lost", "other_revision", "source_withdrawn", "invalid_report_recovery"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAutomaticMembershipFixture(t)
			ctx := t.Context()
			maintainer := assertions.Type[service.ProcurementMembershipMaintainer](t, repository.NewChannelRepository(f.db))
			require.NoError(t, maintainer.ReconcileProcurementMemberships(ctx, f.channels.ProcurementComponentPrice))
			var events int
			require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox`).Scan(&events))
			exec := func(sql string, args ...any) {
				t.Helper()
				_, err := f.db.ExecContext(ctx, sql, args...)
				require.NoError(t, err)
			}
			switch scenario {
			case "invalid_report_recovery":
				exec(`UPDATE groups SET procurement_management=jsonb_set(procurement_management,'{last_run}','{"state":3}'::jsonb) WHERE id=$1`, f.group)
				s := f.state(t)
				require.Equal(t, "invalid", s.ScopeState)
				require.Nil(t, s.Scopes)
				require.Nil(t, s.LastRun)
				_, err := f.repo.SaveProcurementManagement(ctx, f.group, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: s.Revision})
				require.NoError(t, err)
				require.Equal(t, "manual", f.state(t).Mode)
			case "cancel":
				before := f.state(t).LastRun
				c, cancel := context.WithCancel(ctx)
				cancel()
				require.Error(t, maintainer.ReconcileProcurementMemberships(c, f.channels.ProcurementComponentPrice))
				require.Equal(t, before, f.state(t).LastRun)
			case "other_revision":
				exec(`UPDATE account_groups SET ownership='{"version":1,"kind":"procurement","revision":1}' WHERE account_id=$1 AND group_id=$2`, f.account, f.group)
				exec(`UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, f.fingerprintPlan)
				require.NoError(t, maintainer.ReconcileProcurementMemberships(ctx, f.channels.ProcurementComponentPrice))
				s := f.state(t)
				require.Equal(t, 1, s.RetainedOwned)
				require.Equal(t, 1, s.LastRun.Protected)
			case "source_withdrawn":
				exec(`UPDATE groups SET procurement_policy=jsonb_set(procurement_policy,'{source_group_ids}',jsonb_build_array($2::bigint)) WHERE id=$1`, f.group, f.group)
				require.NoError(t, maintainer.ReconcileProcurementMemberships(ctx, f.channels.ProcurementComponentPrice))
				s := f.state(t)
				require.Zero(t, s.CurrentOwned)
				require.Equal(t, 1, s.LastRun.Removed)
			case "concurrent_ticks":
				exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.account, f.group)
				f.concurrentTicks(t, f.channels.ProcurementComponentPrice)
				state := f.state(t)
				require.Equal(t, 1, state.CurrentOwned, "last run: %+v", state.LastRun)
				var after int
				require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox`).Scan(&after))
				require.Equal(t, events+1, after)
			case "outbox_failure", "deadline", "conflict_twice", "conflict_price_lost":
				exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.account, f.group)
				statement := `RAISE EXCEPTION 'fixture outbox failure';`
				if scenario == "deadline" {
					statement = `PERFORM pg_sleep(0.4); RETURN NEW;`
				} else if strings.HasPrefix(scenario, "conflict_") {
					statement = `RAISE serialization_failure;`
				}
				exec(`CREATE FUNCTION membership_outbox_fault() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN ` + statement + ` END $$`)
				exec(`CREATE TRIGGER membership_outbox_fault BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION membership_outbox_fault()`)
				t.Cleanup(func() {
					_, _ = f.db.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS membership_outbox_fault ON scheduler_outbox; DROP FUNCTION IF EXISTS membership_outbox_fault()`)
				})
				var calls int
				var deadline time.Time
				price := func(ctx context.Context, in service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
					calls++
					if calls == 1 {
						deadline, _ = ctx.Deadline()
					} else {
						next, ok := ctx.Deadline()
						require.True(t, ok)
						require.False(t, next.After(deadline))
						if scenario == "conflict_price_lost" {
							in.Product = nil
						}
					}
					out := f.channels.ProcurementComponentPrice(ctx, in)
					if scenario == "deadline" {
						until := in.EvaluatedAt.Add(200 * time.Millisecond)
						out.ValidUntil = &until
					}
					return out
				}
				err := maintainer.ReconcileProcurementMemberships(ctx, price)
				s := f.state(t)
				if scenario == "conflict_price_lost" {
					require.NoError(t, err)
					require.Equal(t, "applied", s.LastRun.State)
					require.Equal(t, 1, s.LastRun.Pending)
				} else {
					require.Error(t, err)
					require.Equal(t, "failed", s.LastRun.State)
				}
				if strings.HasPrefix(scenario, "conflict_") {
					require.Equal(t, 2, calls)
				} else {
					require.Equal(t, 1, calls)
				}
				require.Zero(t, s.CurrentOwned)
				require.Zero(t, s.LastRun.Added)
				var after int
				require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox`).Scan(&after))
				require.Equal(t, events, after)
				exec(`DROP TRIGGER membership_outbox_fault ON scheduler_outbox; DROP FUNCTION membership_outbox_fault()`)
				require.NoError(t, maintainer.ReconcileProcurementMemberships(ctx, f.channels.ProcurementComponentPrice))
				require.Equal(t, 1, f.state(t).CurrentOwned)
			}
			require.EqualValues(t, 3, f.sends.Load())
		})
	}
}

func TestProcurementAutomaticMembershipLifecycle(t *testing.T) {
	ctx := t.Context()
	f := newAutomaticMembershipFixture(t)
	db, client, command, channels, sends, fingerprintPlan := f.db, f.client, f.command, f.channels, f.sends, f.fingerprintPlan
	id, account, repo := f.group, f.account, f.repo
	state := f.state(t)
	var err error
	require.Equal(t, "auto", state.Mode)
	require.Nil(t, state.LastRun)
	require.Equal(t, 1, state.CurrentOwned)
	cache := repository.NewSchedulerCache(repository.Issue594TestRedis())
	outbox := repository.NewSchedulerOutboxRepository(db)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Gateway.Scheduling.OutboxPollIntervalSeconds = 1
	cfg.Gateway.Scheduling.FullRebuildIntervalSeconds = 0
	cfg.Gateway.Scheduling.DbFallbackEnabled = false
	scheduler := service.NewSchedulerSnapshotService(cache, outbox, repository.NewAccountRepository(client, db, nil), repository.NewGroupRepository(client, db), cfg)
	scheduler.Start()
	t.Cleanup(scheduler.Stop)
	cacheMembership := func(present bool) {
		t.Helper()
		event, err := outbox.MaxID(ctx)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			watermark, err := cache.GetOutboxWatermark(ctx)
			if err != nil || watermark < event {
				return false
			}
			loaded, err := cache.GetAccount(ctx, account)
			if err != nil || loaded == nil {
				return false
			}
			for _, edge := range loaded.AccountGroups {
				if edge.GroupID == id {
					return present && len(edge.AllowedModels) == 1 && edge.AllowedModels[0] == command.Requests[0].PublicModel
				}
			}
			return !present
		}, 10*time.Second, 50*time.Millisecond, "actual account snapshots must consume the committed automatic-member outbox")
		// Ownership is transaction authority, not a scheduler-cache field.
		// Verify it independently rather than widening the cached API model.
		var owned int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups WHERE account_id=$1 AND group_id=$2 AND ownership=jsonb_build_object('version',1,'kind','procurement','revision',$3::bigint)`, account, id, state.Revision).Scan(&owned))
		if present {
			require.Equal(t, 1, owned)
		} else {
			require.Zero(t, owned)
		}
	}
	plans := repository.NewScheduledTestPlanRepository(db)
	runner := service.NewScheduledTestRunnerService(plans, service.NewScheduledTestService(plans, repository.NewScheduledTestResultRepository(db)), &service.AccountTestService{}, nil, nil)
	t.Cleanup(runner.Stop)
	tick := func() *service.ProcurementManagementState {
		t.Helper()
		runner.RunMembershipMaintenanceForTesting(ctx, channels)
		s, err := repo.ReadProcurementManagement(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, s.LastRun)
		require.Equal(t, "applied", s.LastRun.State)
		require.EqualValues(t, 3, sends.Load())
		return s
	}
	state = tick()
	require.Equal(t, 1, state.LastRun.Narrowed)
	cacheMembership(true)
	if path := os.Getenv("SUB2API_TEST_AUTOMATIC_PREVIEW"); path != "" {
		catalog := assertions.Type[service.ProcurementCatalogRepository](t, repository.NewChannelRepository(db))
		view, readErr := catalog.PreviewProcurementClassification(ctx, command, channels.ProcurementComponentPrice)
		require.NoError(t, readErr)
		sources := assertions.Type[service.ProcurementSourceMappingRepository](t, repository.NewChannelRepository(db))
		source, readErr := sources.GetProcurementSourceMapping(ctx, command.SourceMapping.ID)
		require.NoError(t, readErr)
		autoReview, readErr := repo.PreviewProcurementManagement(ctx, id, nil, service.ProcurementManagementEvidence{ReviewSaved: true, Pricing: channels.ProcurementComponentPrice})
		require.NoError(t, readErr)
		bundle := map[string]any{"preview": f.approval, "automatic_state": state, "source": source, "monitoring": view, "automatic_review": autoReview}
		raw, encodeErr := json.Marshal(bundle)
		require.NoError(t, encodeErr)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
	var models string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT allowed_models::text FROM account_groups WHERE account_id=$1 AND group_id=$2`, account, id).Scan(&models))
	require.JSONEq(t, `["gpt-6-astra"]`, models)
	state = tick()
	require.Zero(t, state.LastRun.Added+state.LastRun.Removed+state.LastRun.Narrowed)
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, fingerprintPlan)
	require.NoError(t, err)
	state = tick()
	require.Equal(t, 1, state.LastRun.Removed)
	require.Zero(t, state.CurrentOwned)
	cacheMembership(false)
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, fingerprintPlan)
	require.NoError(t, err)
	state = tick()
	require.Equal(t, 1, state.LastRun.Added)
	require.Equal(t, 1, state.CurrentOwned)
	cacheMembership(true)
	accounts := repository.NewAccountRepository(client, db, nil)
	_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, account, id)
	require.NoError(t, err)
	state = tick()
	require.Equal(t, 1, state.LastRun.Added, "ordinary removal is not a permanent exclusion")
	_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2;`, account, id)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, account)
	require.NoError(t, err)
	state = tick()
	require.Zero(t, state.LastRun.Added)
	require.Positive(t, state.LastRun.Protected)
	require.Zero(t, state.CurrentOwned)
	current, err := accounts.GetByID(ctx, account)
	require.NoError(t, err)
	require.False(t, current.Schedulable)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, account)
	require.NoError(t, err)
	state = tick()
	require.Equal(t, 1, state.LastRun.Added)
	_, err = db.ExecContext(ctx, `UPDATE account_groups SET ownership=NULL WHERE account_id=$1 AND group_id=$2`, account, id)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, fingerprintPlan)
	require.NoError(t, err)
	state = tick()
	require.Positive(t, state.LastRun.Protected)
	require.Equal(t, 1, state.ManualMemberships)
	state, err = repo.SaveProcurementManagement(ctx, id, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: state.Revision})
	require.NoError(t, err)
	require.Equal(t, "manual", state.Mode)
	runner.RunMembershipMaintenanceForTesting(ctx, channels)
	state, err = repo.ReadProcurementManagement(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "manual", state.Mode)
	require.Equal(t, 1, state.ManualMemberships)
	require.Nil(t, state.LastRun)
}

// Pause delivery at a real SSE frame boundary, not a sleep or a mocked billing
// callback. The first delta and the terminal may arrive in the same write.
type membershipStream struct {
	http.ResponseWriter
	onText func()
}

func (w *membershipStream) Flush() { w.ResponseWriter.(http.Flusher).Flush() }

func (w *membershipStream) Write(p []byte) (int, error) {
	i := bytes.Index(p, []byte("CACHE_OK"))
	if w.onText == nil || i < 0 {
		return w.ResponseWriter.Write(p)
	}
	_, tail, ok := bytes.Cut(p[i:], []byte("\n\n"))
	if !ok {
		return w.ResponseWriter.Write(p)
	}
	n, err := w.ResponseWriter.Write(p[:len(p)-len(tail)])
	if err != nil {
		return n, err
	}
	w.Flush()
	w.onText()
	w.onText = nil
	if len(tail) == 0 {
		return n, nil
	}
	m, err := w.ResponseWriter.Write(tail)
	return n + m, err
}

func TestProcurementAutomaticMembershipInFlightSettlement(t *testing.T) {
	f := newAutomaticMembershipFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	g := newProfitGatewayFixture(t, f.db, f.client, f.channels, "")
	product, err := g.groups.GetByID(ctx, f.group)
	require.NoError(t, err)
	// Admission and billing must see the same card, distinct from both the
	// probe catalog and the gateway fallback. Only new sales use the new rate.
	in, out, read, write := 8e-6, 30e-6, .5e-6, 10e-6
	product.ModelPricing = []service.ChannelModelPricing{{Platform: product.Platform, Models: []string{"gpt-6-astra"},
		BillingMode: service.BillingModeToken, InputPrice: &in, OutputPrice: &out, CacheReadPrice: &read, CacheWritePrice: &write}}
	require.NoError(t, g.groups.Update(ctx, product))
	require.NoError(t, f.channels.ReconcileProcurementMemberships(ctx))
	require.Equal(t, 1, f.state(t).CurrentOwned)
	user, err := f.client.User.Create().SetEmail(uuid.NewString() + "@test.invalid").SetPasswordHash("fixture").SetRole(service.RoleUser).SetStatus(service.StatusActive).SetBalance(1).SetConcurrency(8).Save(ctx)
	require.NoError(t, err)
	key := &service.APIKey{UserID: user.ID, GroupID: &f.group, Key: uuid.NewString(), Name: "auto settlement", Status: service.StatusActive, Quota: 1, AllowLongContext: true}
	t.Cleanup(func() {
		for _, table := range []string{"usage_billing_quotes", "usage_billing_dedup", "usage_logs"} {
			_, err := f.db.Exec(`DELETE FROM `+table+` WHERE api_key_id=$1`, key.ID)
			require.NoError(t, err)
		}
		_, err := f.db.Exec(`DELETE FROM users WHERE id=$1`, user.ID)
		require.NoError(t, err)
	})
	require.NoError(t, g.keys.Create(ctx, key))
	const body = `{"model":"gpt-6-astra","stream":true,"input":"synthetic"}`
	send := func(w http.ResponseWriter) {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key.Key)
		req.Header.Set("Content-Type", "application/json")
		g.router.ServeHTTP(w, req)
	}
	probes := f.sends.Load()
	checkBlocked := func() {
		t.Helper()
		blocked := httptest.NewRecorder()
		send(blocked)
		require.Equal(t, http.StatusServiceUnavailable, blocked.Code, blocked.Body.String())
		require.Equal(t, probes+1, f.sends.Load(), "a new request must not reach an unqualified account")
		checkProfitSettlement(t, ctx, f.db, key.ID, 0, 0)
	}
	setPlan := func(enabled bool) *service.ProcurementManagementState {
		t.Helper()
		_, err := f.db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=$2 WHERE id=$1`, f.fingerprintPlan, enabled)
		require.NoError(t, err)
		if !enabled {
			checkBlocked() // The stale membership must not confer admission.
		}
		require.NoError(t, f.channels.ReconcileProcurementMemberships(ctx))
		return f.state(t)
	}
	first := httptest.NewRecorder()
	stream := &membershipStream{ResponseWriter: first, onText: func() {
		require.Contains(t, first.Body.String(), "CACHE_OK")
		require.NotContains(t, first.Body.String(), "response.completed")
		require.Equal(t, probes+1, f.sends.Load())
		state := setPlan(false)
		require.Equal(t, 1, state.LastRun.Removed)
		require.Zero(t, state.CurrentOwned)
		product.RateMultiplier = .75
		require.NoError(t, g.groups.Update(ctx, product))
		checkBlocked()
	}}
	send(stream)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	require.Nil(t, stream.onText, first.Body.String())
	require.Equal(t, 1, strings.Count(first.Body.String(), `"response.completed"`))
	require.Equal(t, probes+1, f.sends.Load())
	// 400 uncached + 1,600 cached input, 2 output, original product 0.5x.
	standard := 400*in + 1600*read + 2*out
	debit := checkProfitSettlement(t, ctx, f.db, key.ID, 1, standard*.5)
	var usageID int64
	var requestID string
	var purchase float64
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT l.id,l.request_id,p.procurement_amount FROM usage_logs l
        JOIN account_profit_events p USING(account_id,group_id,created_at)
        WHERE l.api_key_id=$1 AND l.account_id=$2 AND l.group_id=$3 AND l.account_rate_multiplier=0.02
          AND l.input_tokens=400 AND l.cache_read_tokens=1600 AND l.output_tokens=2`, key.ID, f.account, f.group).Scan(&usageID, &requestID, &purchase))
	require.InDelta(t, standard*.02, purchase, 1e-10)
	receipt := []service.UsageSettledDebit{{UsageID: usageID, APIKeyID: key.ID, UserID: user.ID, RequestID: requestID, Amount: debit, Currency: "USD"}}
	require.Equal(t, receipt, g.receipts(t, ctx, user.ID, usageID))
	state := setPlan(true)
	require.Equal(t, 1, state.LastRun.Added)
	require.Equal(t, 1, state.CurrentOwned)
	restored := httptest.NewRecorder()
	send(restored)
	require.Equal(t, http.StatusOK, restored.Code, restored.Body.String())
	require.Equal(t, 1, strings.Count(restored.Body.String(), `"response.completed"`))
	require.Equal(t, probes+2, f.sends.Load())
	total := checkProfitSettlement(t, ctx, f.db, key.ID, 2, standard*(.5+.75))
	require.Equal(t, receipt, g.receipts(t, ctx, user.ID, usageID))
	used, err := g.slots.GetAccountConcurrency(ctx, f.account)
	require.NoError(t, err)
	require.Zero(t, used)
	t.Logf("removed while streaming: sends=%d blocked=503/503 first_debit=%s estimated=%.8f total=%s; restored receipt unchanged", f.sends.Load()-probes, debit, purchase, total)
}

func TestProcurementAutomaticMembershipNativeStartExpiry(t *testing.T) {
	f := newAutomaticMembershipFixture(t)
	plans := repository.NewScheduledTestPlanRepository(f.db)
	runner := service.NewScheduledTestRunnerService(plans, service.NewScheduledTestService(plans, repository.NewScheduledTestResultRepository(f.db)), &service.AccountTestService{}, nil, nil)
	t.Cleanup(runner.Stop)
	runner.RunMembershipMaintenanceForTesting(t.Context(), f.channels)
	before := f.state(t)
	require.Equal(t, 1, before.CurrentOwned)
	require.NotNil(t, before.LastRun)
	// Stored scopes remain authorized, but their latest measurement must no
	// longer be treated as current when the real minute callback next runs.
	_, err := f.db.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, f.fingerprintPlan)
	require.NoError(t, err)
	runner.Start()
	require.Eventually(t, func() bool {
		s, err := f.repo.ReadProcurementManagement(t.Context(), f.group)
		return err == nil && s.LastRun != nil && s.LastRun.At.After(before.LastRun.At) && s.CurrentOwned == 0
	}, 80*time.Second, 200*time.Millisecond, "the original cron Start must execute owned-link withdrawal, not just the helper")
	runner.Stop()
	after := f.state(t)
	require.Equal(t, "applied", after.LastRun.State)
	require.Equal(t, 1, after.LastRun.Removed)
	require.EqualValues(t, 3, f.sends.Load())
}

func TestProcurementAutomaticMembershipAdminHTTP(t *testing.T) {
	testProcurementAutomaticMembershipAdminHTTP(t, false, false)
}

func TestProcurementApprovedSourcesAdminHTTP(t *testing.T) {
	testProcurementAutomaticMembershipAdminHTTP(t, true, false)
}

func TestProcurementExpandedSourcesAdminHTTP(t *testing.T) {
	testProcurementAutomaticMembershipAdminHTTP(t, true, false, true)
}

func TestProcurementModelLocalRetentionAdminHTTP(t *testing.T) {
	testProcurementAutomaticMembershipAdminHTTP(t, false, true)
}

func testProcurementAutomaticMembershipAdminHTTP(t *testing.T, discover, partial bool, expanded ...bool) {
	ctx := t.Context()
	db, client, command, channels, sends, _ := repository.ProcurementQualificationTestFixture(t)
	id, account := *command.ProductGroupID, command.Requests[0].AccountID
	_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, id)
	require.NoError(t, err)
	users := repository.NewUserRepository(client, db)
	auth := service.NewAuthService(client, users, nil, nil, &config.Config{JWT: config.JWTConfig{Secret: "automatic-member-local", ExpireHour: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
	tokens := map[string]string{}
	for _, role := range []string{"admin", "user", "observer"} {
		var uid int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,'fixture',$2) RETURNING id`, "auto-member-"+role+"@test.invalid", role).Scan(&uid))
		t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), `DELETE FROM users WHERE id=$1`, uid) })
		user, err := users.GetByID(ctx, uid)
		require.NoError(t, err)
		tokens[role], err = auth.GenerateToken(ctx, user)
		require.NoError(t, err)
	}
	h := admin.NewChannelHandler(channels, nil, nil)
	router := gin.New()
	router.Use(gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, service.NewUserService(users, nil, nil, nil), nil, nil)))
	router.Use((&admin.AccountHandler{}).AuthorizeObserver)
	router.GET("/products/:id/management", h.ProcurementManagement)
	router.POST("/products/:id/management/preview", h.ProcurementManagement)
	router.PUT("/products/:id/management", h.ProcurementManagement)
	call := func(method, suffix, role string, input any, code int) []byte {
		t.Helper()
		raw, err := json.Marshal(input)
		require.NoError(t, err)
		req := httptest.NewRequest(method, fmt.Sprintf("/products/%d/management%s", id, suffix), strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+tokens[role])
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, code, w.Code, w.Body.String())
		for _, secret := range []string{"credentials", "api_key", "pq:", "private-route-fixture", "measurement_hash"} {
			require.NotContains(t, w.Body.String(), secret)
		}
		if code == 200 {
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		}
		return w.Body.Bytes()
	}
	prepare := map[string]any{"prepare_auto": true}
	writeVersion, previewVersion := 4, 5
	if discover {
		prepare["discover_sources"] = true
		writeVersion, previewVersion = 5, 6
		if len(expanded) == 1 && expanded[0] {
			prepare["version"] = 2
			writeVersion, previewVersion = 6, 7
		}
	}
	for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
		call("POST", "/preview", role, prepare, code)
		call("PUT", "", role, service.ProcurementManagementCommand{Version: writeVersion, Mode: "auto", DiscoverSources: discover, ExpectedRevision: 1, ObservedAt: time.Now(), Fingerprint: strings.Repeat("a", 64)}, code)
	}
	var initial, approval struct {
		Data *service.ProcurementManagementPreview `json:"data"`
	}
	selection := []service.ProcurementMembershipScopeSelection{{SourceMapping: *command.SourceMapping, Request: command.Requests[0]}}
	require.NoError(t, json.Unmarshal(call("POST", "/preview", "admin", map[string]any{"account_ids": []int64{account}, "scopes": selection}, 200), &initial))
	p := initial.Data
	diagnostic, _ := json.Marshal(p)
	require.True(t, p.CanConfirm, string(diagnostic))
	call("PUT", "", "admin", service.ProcurementManagementCommand{Version: 2, Mode: "review", ExpectedRevision: p.State.Revision, AccountIDs: []int64{account}, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint, Scopes: p.Scopes}, 200)
	call("GET", "", "admin", nil, 200)
	require.NoError(t, json.Unmarshal(call("POST", "/preview", "admin", prepare, 200), &approval))
	p = approval.Data
	require.Equal(t, previewVersion, p.Version)
	require.True(t, p.CanConfirm)
	auto := service.ProcurementManagementCommand{Version: writeVersion, Mode: "auto", DiscoverSources: discover, ExpectedRevision: p.State.Revision, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint}
	if writeVersion == 6 {
		legacy := auto
		legacy.Version = 5
		call("PUT", "", "admin", legacy, 409)
	}
	call("PUT", "", "admin", auto, 200)
	call("PUT", "", "admin", auto, 409)
	var state struct {
		Data *service.ProcurementManagementState `json:"data"`
	}
	require.NoError(t, json.Unmarshal(call("GET", "", "admin", nil, 200), &state))
	require.Equal(t, "auto", state.Data.Mode)
	require.Nil(t, state.Data.LastRun)
	if partial {
		second := state.Data.Scopes[0]
		second.Request.PublicModel = "gpt-6-sol"
		second.Request.Scope.Model = "gpt-6-sol"
		scopes, err := json.Marshal(append(state.Data.Scopes, second))
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE groups SET procurement_management=jsonb_set(procurement_management,'{scopes}',$2::jsonb) WHERE id=$1`, id, string(scopes))
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE account_groups SET allowed_models='["gpt-6-astra","gpt-6-sol"]' WHERE account_id=$1 AND group_id=$2`, account, id)
		require.NoError(t, err)
	}
	require.NoError(t, channels.ReconcileProcurementMemberships(ctx))
	require.NoError(t, json.Unmarshal(call("GET", "", "admin", nil, 200), &state))
	require.Equal(t, "applied", state.Data.LastRun.State)
	automaticState := *state.Data
	var review struct {
		Data *service.ProcurementManagementPreview `json:"data"`
	}
	require.NoError(t, json.Unmarshal(call("POST", "/preview", "admin", map[string]bool{"review_saved": true}, 200), &review))
	if discover {
		require.Equal(t, "approved_source_authority", review.Data.Reconciliation.Scope)
	} else {
		require.Equal(t, "saved_auto_authority", review.Data.Reconciliation.Scope)
	}
	require.False(t, review.Data.CanConfirm)
	if partial {
		require.Equal(t, 2, review.Data.Reconciliation.Version)
		require.Equal(t, "partial", review.Data.Reconciliation.Changes[0].GateState)
		require.Equal(t, 1, automaticState.CurrentOwned)
		require.Equal(t, 1, automaticState.LastRun.Pending)
	}
	call("POST", "/preview", "admin", map[string]bool{"reconcile_saved": true}, 409)
	call("PUT", "", "admin", service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: state.Data.Revision}, 200)
	require.NoError(t, json.Unmarshal(call("GET", "", "admin", nil, 200), &state))
	require.Equal(t, "manual", state.Data.Mode)
	require.Equal(t, 1, state.Data.RetainedOwned)
	export := os.Getenv("SUB2API_TEST_AUTOMATIC_PREVIEW")
	if discover {
		export = os.Getenv("SUB2API_TEST_SOURCE_DISCOVERY_PREVIEW")
	}
	if partial {
		export = os.Getenv("SUB2API_TEST_MODEL_LOCAL_HTTP")
	}
	if path := export; path != "" {
		raw, err := os.ReadFile(path)
		if (discover || partial) && os.IsNotExist(err) {
			raw = []byte(`{}`)
			err = nil
		}
		require.NoError(t, err)
		var bundle map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &bundle))
		bundle["http_scope_preview"], err = json.Marshal(initial.Data)
		require.NoError(t, err)
		bundle["http_auto_preview"], err = json.Marshal(approval.Data)
		require.NoError(t, err)
		bundle["preview"], err = json.Marshal(approval.Data)
		require.NoError(t, err)
		bundle["automatic_state"], err = json.Marshal(automaticState)
		require.NoError(t, err)
		bundle["automatic_review"], err = json.Marshal(review.Data)
		require.NoError(t, err)
		source, readErr := assertions.Type[service.ProcurementSourceMappingRepository](t, repository.NewChannelRepository(db)).GetProcurementSourceMapping(ctx, command.SourceMapping.ID)
		require.NoError(t, readErr)
		bundle["source"], err = json.Marshal(source)
		require.NoError(t, err)
		monitoring, readErr := assertions.Type[service.ProcurementCatalogRepository](t, repository.NewChannelRepository(db)).PreviewProcurementClassification(ctx, command, channels.ProcurementComponentPrice)
		require.NoError(t, readErr)
		bundle["monitoring"], err = json.Marshal(monitoring)
		require.NoError(t, err)
		raw, err = json.Marshal(bundle)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
	require.EqualValues(t, 3, sends.Load())
}

func TestProcurementAutomaticMembershipRespectsPerformanceAndManualClose(t *testing.T) {
	f := newAutomaticMembershipFixture(t)
	ctx := t.Context()
	maintenance := assertions.Type[service.ProcurementMembershipMaintainer](t, f.repo)
	performance := repository.NewAccountPerformanceRepository(f.db, nil, &config.Config{})
	accounts := repository.NewAccountRepository(f.client, f.db, nil)
	manual := accounttimer.WithManualIntent(ctx, 9)
	exec := func(q string) { t.Helper(); _, err := f.db.ExecContext(ctx, q, f.account); require.NoError(t, err) }
	t.Cleanup(func() {
		for _, table := range []string{"account_schedulable_timer_audit", "account_schedulable_timers", "account_performance_events", "account_performance_monitors"} {
			_, _ = f.db.Exec(`DELETE FROM `+table+` WHERE account_id=$1`, f.account)
		}
	})
	otherGroups := func() string {
		t.Helper()
		var raw string
		require.NoError(t, f.db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(m) ORDER BY group_id),'[]')::text FROM account_groups m WHERE account_id=$1 AND group_id<>$2`, f.account, f.group).Scan(&raw))
		return raw
	}
	others := otherGroups()
	require.NotEqual(t, "[]", others)
	check := func(on, paused, pending, owned bool) {
		t.Helper()
		require.NoError(t, maintenance.ReconcileProcurementMemberships(ctx, f.channels.ProcurementComponentPrice))
		var current, held, scheduled, member bool
		require.NoError(t, f.db.QueryRowContext(ctx, `SELECT a.schedulable,COALESCE(m.paused,false),
 EXISTS(SELECT FROM account_schedulable_timers WHERE account_id=a.id AND status='pending'),
 EXISTS(SELECT FROM account_groups WHERE account_id=a.id AND group_id=$2)
 FROM accounts a LEFT JOIN account_performance_monitors m ON m.account_id=a.id WHERE a.id=$1`, f.account, f.group).Scan(&current, &held, &scheduled, &member))
		require.Equal(t, []bool{on, paused, pending, owned}, []bool{current, held, scheduled, member}, "switch, performance, timer, membership")
		require.Equal(t, others, otherGroups())
		require.EqualValues(t, 3, f.sends.Load())
	}
	check(true, false, false, true)
	exec(`INSERT INTO account_performance_monitors(account_id,config,revision,paused,pause_generation) VALUES($1,'{"enabled":true}',1,true,1)`)
	check(true, true, false, false)
	require.NoError(t, accounts.SetSchedulable(manual, f.account, false))
	exec(`INSERT INTO account_schedulable_timers(account_id,action,version,execute_at,timezone,requested_by,status,next_attempt_at) VALUES($1,'open',1,now()+interval '1 day','UTC',9,'pending',now()+interval '1 day')`)
	require.NoError(t, performance.Release(ctx, f.account, 1, 1, 9))
	require.ErrorIs(t, performance.Release(ctx, f.account, 1, 1, 9), service.ErrPerformanceConflict)
	check(false, false, true, false)
	exec(`UPDATE account_performance_monitors SET paused=true, config='{"enabled":true}',revision=3,pause_generation=2 WHERE account_id=$1`)
	require.ErrorIs(t, performance.Release(ctx, f.account, 3, 1, 9), service.ErrPerformanceConflict)
	check(false, true, true, false)
	require.NoError(t, accounts.SetSchedulable(manual, f.account, true))
	check(true, true, false, false)
	require.NoError(t, performance.Release(ctx, f.account, 3, 2, 9))
	check(true, false, false, true)
	var scope string
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT allowed_models::text FROM account_groups WHERE account_id=$1 AND group_id=$2 AND ownership->>'kind'='procurement'`, f.account, f.group).Scan(&scope))
	require.JSONEq(t, `["gpt-6-astra"]`, scope)
	events, err := performance.Events(ctx, f.account)
	require.NoError(t, err)
	require.Len(t, events, 2)
}
