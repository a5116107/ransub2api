//go:build integration

package repository

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/regional"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type userLiveLoadSDPSnapshot struct {
	service.SchedulerCache
	accounts []*service.Account
}

func (s *userLiveLoadSDPSnapshot) GetSnapshot(context.Context, service.SchedulerBucket) ([]*service.Account, bool, error) {
	return s.accounts, true, nil
}

func (s *userLiveLoadSDPSnapshot) GetAccount(_ context.Context, id int64) (*service.Account, error) {
	for _, account := range s.accounts {
		if account.ID == id {
			return account, nil
		}
	}
	return nil, service.ErrAccountNotFound
}

func (s *userLiveLoadSDPSnapshot) UpdateLastUsed(context.Context, map[int64]time.Time) error {
	return nil
}

type userLiveLoadSDPFailure struct {
	mode     string
	calls    int
	cancel   context.CancelFunc
	snapshot *userLiveLoadSDPSnapshot
}

func (s *userLiveLoadSDPFailure) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.calls++
	if s.mode == "cancel" {
		s.cancel()
		return nil, req.Context().Err()
	}
	if s.mode == "selection-exhausted" {
		s.snapshot.accounts = nil
	}
	status := http.StatusServiceUnavailable
	body := `{"error":{"message":"offline refusal","type":"invalid_request_error"}}`
	switch s.mode {
	case "timeout":
		status = http.StatusRequestTimeout
	case "overloaded":
		body = `{"error":{"type":"server_error"}}`
	case "malformed":
		body = `{"error":{"type":"invalid_request_error"}`
	case "nonretryable":
		status = http.StatusBadRequest
	case "bad-gateway":
		status = http.StatusBadGateway
	case "gateway-timeout":
		status = http.StatusGatewayTimeout
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (s *userLiveLoadSDPFailure) DoWithTLS(req *http.Request, proxy string, account int64, max int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxy, account, max)
}

func TestUserLiveLoadRegionalCreateSDPTerminalFailureClosesJoint(t *testing.T) {
	for _, local := range []bool{false, true} {
		for _, userMax := range []int{0, 1} {
			for _, mode := range []string{"nonretryable", "retry-exhausted", "selection-exhausted", "cancel", "bad-gateway", "gateway-timeout", "timeout", "overloaded", "malformed"} {
				t.Run(fmt.Sprintf("local=%t/userMax=%d/%s", local, userMax, mode), func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					c := userLiveLoadRegionalCache(t, local)
					id := time.Now().UnixNano()
					concurrency := service.NewConcurrencyService(c)
					if userMax > 0 {
						acquireUserLiveLoadResource(t, c, "user", id, "setup-user")
						require.NoError(t, c.ReleaseUserSlot(ctx, id, "setup-user"))
					}
					user, err := concurrency.AcquireUserSlot(ctx, id, userMax)
					require.NoError(t, err)
					require.True(t, user.Acquired)
					snapshot := &userLiveLoadSDPSnapshot{}
					for i := 1; i <= 6; i++ {
						aid := newUserLiveLoadAccount(t, 1)
						acquireUserLiveLoadResource(t, c, "account", aid, "setup-account")
						require.NoError(t, c.ReleaseAccountSlot(ctx, aid, "setup-account"))
						snapshot.accounts = append(snapshot.accounts, &service.Account{
							ID: aid, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
							Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: i,
							Credentials: map[string]any{"access_token": "offline-token", "chatgpt_account_id": "offline-account"},
						})
					}
					acquireUserLiveLoadResource(t, c, "api_key", id, "key-source")
					upstream := &userLiveLoadSDPFailure{mode: mode, cancel: cancel, snapshot: snapshot}
					base, ok := c.ConcurrencyCache.(*concurrencyCache)
					require.True(t, ok)
					gateway := service.NewUserLiveLoadGatewayForTest(NewGatewayCache(base.rdb), concurrency,
						service.NewSchedulerSnapshotService(snapshot, nil, nil, nil, nil), upstream)
					created, err := gateway.CreateLiveCall(ctx, &service.LiveCallRequest{SDP: "v=0\r\n", Session: json.RawMessage(`{"model":"gpt-live"}`)},
						service.LiveCallIdentity{UserID: id, APIKeyID: id, UserRequestID: user.RequestID, APIKeyConcurrencyLimit: 1,
							KeyReservation: service.UserLiveLoadKeyReservationForTest(id, "key-source")}, userMax)
					require.Error(t, err)
					require.Nil(t, created)
					expectedCalls := 1
					if mode == "retry-exhausted" {
						expectedCalls = 4
					}
					require.Equal(t, expectedCalls, upstream.calls, "must reach the actual SDP failure branch")
					user.ReleaseFunc()
					var leaseID, state string
					var owner int64
					require.NoError(t, c.database().QueryRow(`SELECT lease_id,state,(identity->>'AccountID')::bigint
FROM regional_live_handoffs WHERE region_id=$1 AND (identity->>'UserID')::bigint=$2`, c.region(), id).Scan(&leaseID, &state, &owner))
					require.Equal(t, "closed", state)
					var pending bool
					require.NoError(t, c.database().QueryRow(`SELECT identity ? '_media_unconfirmed' FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2`, c.region(), leaseID).Scan(&pending))
					unknown := mode == "cancel" || mode == "bad-gateway" || mode == "gateway-timeout" || mode == "timeout" || mode == "overloaded" || mode == "malformed"
					require.Equal(t, unknown, pending, "a missing or ambiguous creation reply needs upstream confirmation")
					if unknown && !local {
						for _, want := range []bool{true, false} {
							tx, err := integrationDB.BeginTx(t.Context(), nil)
							require.NoError(t, err)
							defer func() { _ = tx.Rollback() }()
							require.NoError(t, slots.LockAccountCapacity(t.Context(), tx, owner))
							draining, err := slots.AccountPoolDraining(t.Context(), tx, owner, 1)
							require.NoError(t, err)
							require.NoError(t, tx.Rollback())
							require.Equal(t, want, draining)
							if want {
								require.NoError(t, c.FinishLiveMedia(t.Context(), &service.LiveCallRecord{MediaAuthority: c.LiveMediaAuthority(), AccountID: owner, UserID: id, APIKeyID: id, LeaseID: leaseID}, true))
							}
						}
					}
					assertUserLiveLoad(t, c, id, 0)
					n, err := c.count(context.Background(), "api_key", id)
					require.NoError(t, err)
					require.Zero(t, n)
					require.NoError(t, c.ReleaseLiveLease(context.Background(), owner, id, id, leaseID))
					require.ErrorIs(t, c.ReleaseLiveLease(context.Background(), 0, id, id, leaseID), slots.ErrConflict)
					require.ErrorIs(t, c.ReleaseLiveLease(context.Background(), owner+100, id, id, leaseID), slots.ErrConflict)
				})
			}
		}
	}
}

// Observe a real held Key renewal without waiting ten seconds between ticks.
type liveSnapshotWaitCache struct {
	*regionalConcurrencyCache
	refreshed chan string
}

func (c *liveSnapshotWaitCache) APIKeySlotRefreshInterval() time.Duration {
	return 40 * time.Millisecond
}

func (c *liveSnapshotWaitCache) RefreshAPIKeySlot(ctx context.Context, id int64, request string) (bool, error) {
	held, err := c.regionalConcurrencyCache.RefreshAPIKeySlot(ctx, id, request)
	if held && err == nil {
		select {
		case c.refreshed <- request:
		default:
		}
	}
	return held, err
}

// Observe the real transfer error so timeouts and other SQL errors cannot
// masquerade as rejection by the signed snapshot or regional grant.
type liveSnapshotWaitTransferCache struct {
	*regionalConcurrencyCache
	results    map[int64]error
	afterPause func()
}

func (c *liveSnapshotWaitTransferCache) AcquireLiveLeaseTransferring(ctx context.Context, r service.LiveLeaseTransferRequest, beforeMove func()) (bool, error) {
	if c.afterPause != nil {
		pause := beforeMove
		beforeMove = func() {
			pause()
			c.afterPause()
		}
	}
	moved, err := c.regionalConcurrencyCache.AcquireLiveLeaseTransferring(ctx, r, beforeMove)
	c.results[r.AccountID] = err
	return moved, err
}

func (c *liveSnapshotWaitTransferCache) MigrateLiveLeaseAccount(ctx context.Context, r service.LiveLeaseTransferRequest) (bool, error) {
	moved, err := c.regionalConcurrencyCache.MigrateLiveLeaseAccount(ctx, r)
	c.results[r.AccountID] = err
	return moved, err
}

func TestUserLiveLoadRegionalRechecksSignedSnapshotAfterBudgetWait(t *testing.T) {
	for _, tc := range []struct {
		change  string
		migrate bool
	}{
		{"snapshot", false}, {"snapshot", true},
		{"snapshot-after-grant-wait", false}, {"snapshot-after-grant-wait", true},
		{"snapshot-during-old-release", true}, {"expired-during-pause", false},
		{"old-unlimited-snapshot", false}, {"old-unlimited-snapshot", true},
		{"unlimited-revoked", false}, {"unlimited-revoked", true},
		{"unlimited-current", false}, {"unlimited-current", true},
		{"count-revoked", false}, {"count-unlimited", false},
		{"unlimited-ordinary-revoked", false}, {"unlimited-ordinary-finite", false},
		{"drain", false}, {"drain", true},
		{"expired", false}, {"expired", true},
		{"future", false}, {"future", true},
		{"key-drain", false}, {"key-drain", true},
	} {
		migrate := tc.migrate
		t.Run(fmt.Sprintf("%s/migrate=%t", tc.change, migrate), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			c := userLiveLoadRegionalCache(t, true)
			db, err := sql.Open("postgres", integrationPostgresDSN)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			db.SetMaxOpenConns(1)
			var pid int
			require.NoError(t, db.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid))
			wrapped, err := NewRegionalConcurrencyCache(c.ConcurrencyCache, nil, &slots.Local{DB: db, Region: c.region()})
			require.NoError(t, err)
			// Renew on the ordinary subscriber connection so observing the SQL
			// handoff wait doesn't also pause the renewal in the test fixture.
			keyCache := &liveSnapshotWaitCache{c, make(chan string, 1)}
			keySvc := service.NewConcurrencyService(keyCache)
			defer keySvc.StopAPIKeyQueue()
			transfer := &liveSnapshotWaitTransferCache{regionalConcurrencyCache: wrapped.(*regionalConcurrencyCache), results: make(map[int64]error)}
			var pauseErr error
			var paused bool
			if tc.change == "expired-during-pause" {
				transfer.afterPause = func() {
					paused = true
					_, pauseErr = c.database().ExecContext(ctx, `SELECT pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM
 ((grant_payload->>'expires_at')::timestamptz - clock_timestamp())))) FROM regional_local_slot_grants WHERE region_id=$1 AND kind='account'`, c.region())
				}
			}
			id := time.Now().UnixNano()
			acquireUserLiveLoadResource(t, c, "api_key", id, "setup-key")
			require.NoError(t, c.ReleaseAPIKeySlot(ctx, id, "setup-key"))
			keyCtx, closeKey := service.WithAPIKeyAdmissionOwner(ctx)
			defer closeKey()
			key, err := keySvc.ReserveAPIKeySlotWithWait(keyCtx, id, 1)
			require.NoError(t, err)
			require.NotNil(t, key)
			defer key.Release()
			keyID := key.RequestID()
			require.NotEmpty(t, keyID)
			var ids []int64
			accounts := make([]*service.Account, 0, 2)
			count := 1
			if migrate {
				count++
			}
			for i := range count {
				limit := 1
				if (tc.change == "old-unlimited-snapshot" || strings.HasPrefix(tc.change, "unlimited-")) && i == count-1 {
					limit = 0
				}
				aid := newUserLiveLoadAccount(t, limit)
				if limit > 0 {
					acquireUserLiveLoadResource(t, c, "account", aid, "setup-account")
					require.NoError(t, c.ReleaseAccountSlot(ctx, aid, "setup-account"))
				} else {
					// Even an unlimited Live handoff serializes on this row.
					_, err := c.database().ExecContext(ctx, `INSERT INTO regional_slot_budgets(kind,resource_id) VALUES('account',$1)`, aid)
					require.NoError(t, err)
				}
				ids = append(ids, aid)
				accounts = append(accounts, &service.Account{
					ID: aid, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
					Status: service.StatusActive, Schedulable: true, Concurrency: limit, Priority: i + 1,
					Credentials: map[string]any{"access_token": "offline-token", "chatgpt_account_id": "offline-account"},
				})
			}
			codec, err := regional.NewCodec(map[string][]byte{"test": bytes.Repeat([]byte{9}, 32)})
			require.NoError(t, err)
			replica, err := regional.OpenReplica(filepath.Join(t.TempDir(), "scheduler"),
				regional.Config{RegionID: c.region(), MaxSnapshotAgeSeconds: 60}, regional.SnapshotScheduler, codec,
				service.RegionalSchedulerValidator(ids), true)
			require.NoError(t, err)
			publish := func(eligible []*service.Account) {
				t.Helper()
				availability := make([]service.RegionalAccountAvailability, 0, len(eligible))
				for _, a := range eligible {
					availability = append(availability, service.RegionalAccountAvailability{AccountID: a.ID, Reports: []*service.AvailabilityReport{}})
				}
				doc := service.RegionalSchedulerDocument{Version: 2, Availability: availability, Buckets: []service.RegionalSchedulerBucket{{
					Bucket: service.SchedulerBucket{Platform: service.PlatformOpenAI, Mode: service.SchedulerModeSingle}, Accounts: eligible,
				}}}
				body, err := json.Marshal(doc)
				require.NoError(t, err)
				require.NoError(t, replica.PublishNext(ctx, "test", time.Minute, body))
			}
			transfer.subscriberAccounts = make(map[int64]bool, len(ids))
			for _, aid := range ids {
				transfer.subscriberAccounts[aid] = true
			}
			publish(accounts)
			reader, err := service.NewRegionalSchedulerReader(replica)
			require.NoError(t, err)
			snapshot := service.NewSchedulerSnapshotService(nil, nil, nil, nil, nil)
			snapshot.SetLocalSnapshotReader(reader)
			concurrency := service.ProvideConcurrencyService(transfer, nil, &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}, snapshot)
			defer concurrency.StopAPIKeyQueue()
			if strings.HasPrefix(tc.change, "count-") {
				transfer.local.Targets = map[slots.Resource]int{{Kind: "account", ID: ids[0]}: 1}
				upstream := &userLiveLoadSDPFailure{mode: "bad-gateway"}
				gateway := service.NewUserLiveLoadGatewayForTest(nil, concurrency, snapshot, upstream)
				selected := *accounts[0]
				count := func() (bool, error) {
					rec := httptest.NewRecorder()
					gc, _ := gin.CreateTestContext(rec)
					gc.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses/input_tokens", nil)
					err := gateway.ForwardResponsesInputTokens(ctx, gc, &selected, []byte(`{"model":"gpt-5.4","input":"hi"}`))
					if err != nil && rec.Code == http.StatusServiceUnavailable && strings.Contains(rec.Body.String(), "admission_unavailable") {
						return false, nil
					}
					return true, err
				}
				// With a valid signed account the request reaches the synthetic supplier.
				_, err := count()
				require.Error(t, err)
				require.Equal(t, 1, upstream.calls)
				locker, err := c.database().BeginTx(ctx, nil)
				require.NoError(t, err)
				defer func() { _ = locker.Rollback() }()
				_, err = locker.ExecContext(ctx, `SELECT 1 FROM regional_local_slot_grants WHERE region_id=$1 AND kind='account' AND resource_id=$2 FOR UPDATE`, c.region(), ids[0])
				require.NoError(t, err)
				rejectAfterBudgetWait(t, ctx, locker, pid, count, func() {
					if tc.change == "count-unlimited" {
						accounts[0].Concurrency = 0
						publish(accounts)
					} else {
						publish([]*service.Account{})
					}
				})
				require.Equal(t, 1, upstream.calls)
				var held bool
				require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM regional_unlimited_account_requests WHERE account_id=$1)`, ids[0]).Scan(&held))
				require.False(t, held)
				return
			}
			if strings.HasPrefix(tc.change, "unlimited-ordinary-") {
				locker, err := c.database().BeginTx(ctx, nil)
				require.NoError(t, err)
				defer func() { _ = locker.Rollback() }()
				require.NoError(t, slots.LockAccountCapacity(ctx, locker, ids[0]))
				rejectAfterBudgetWait(t, ctx, locker, pid, func() (bool, error) {
					got, err := concurrency.AcquireAccountSlot(ctx, ids[0], 0)
					return got != nil && got.Acquired, err
				}, func() {
					if tc.change == "unlimited-ordinary-finite" {
						accounts[0].Concurrency = 1
						publish(accounts)
					} else {
						publish([]*service.Account{})
					}
				})
				var pending bool
				require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM regional_unlimited_account_requests WHERE account_id=$1)
 OR EXISTS(SELECT FROM regional_slot_cancellations WHERE kind='account' AND resource_id=$1)`, ids[0]).Scan(&pending))
				require.False(t, pending, "a revoked admission must roll back both ownership and identity")
				return
			}
			user, err := concurrency.AcquireUserSlot(ctx, id, 0)
			require.NoError(t, err)
			defer user.ReleaseFunc()
			upstream := &userLiveLoadSDPFailure{}
			base, ok := c.ConcurrencyCache.(*concurrencyCache)
			require.True(t, ok)
			gateway := service.NewUserLiveLoadGatewayForTest(NewGatewayCache(base.rdb), concurrency, snapshot, upstream)
			locker, err := c.database().BeginTx(ctx, nil)
			require.NoError(t, err)
			blocked := make(chan error, 1)
			finished := make(chan error, 1)
			lockTable := "regional_slot_budgets"
			if tc.change == "snapshot-after-grant-wait" || tc.change == "snapshot-during-old-release" {
				lockTable = "regional_local_slot_grants"
			}
			var rejected, original int64
			go func() {
				defer close(finished)
				_, err := gateway.CreateLiveCall(keyCtx, &service.LiveCallRequest{SDP: "v=0\r\n", Session: json.RawMessage(`{"model":"gpt-live"}`)},
					service.LiveCallIdentity{UserID: id, APIKeyID: id, UserRequestID: user.RequestID, APIKeyConcurrencyLimit: 1, KeyReservation: key,
						BeforeGeneration: func(ctx context.Context, selected *service.Account) error {
							if migrate && original == 0 {
								original = selected.ID
								return nil
							}
							rejected = selected.ID
							var locked int64
							var err error
							if tc.change == "snapshot-after-grant-wait" {
								err = locker.QueryRowContext(ctx, `SELECT resource_id FROM regional_local_slot_grants
WHERE kind='api_key' AND resource_id=$1 AND region_id=$2 FOR UPDATE`, id, c.region()).Scan(&locked)
							} else if tc.change == "snapshot-during-old-release" {
								err = locker.QueryRowContext(ctx, `SELECT resource_id FROM regional_local_slot_grants
WHERE kind='account' AND resource_id=$1 AND region_id=$2 FOR UPDATE`, original, c.region()).Scan(&locked)
							} else {
								err = locker.QueryRowContext(ctx, `SELECT resource_id FROM regional_slot_budgets
WHERE kind='account' AND resource_id=$1 FOR UPDATE`, rejected).Scan(&locked)
							}
							blocked <- err
							return err
						}}, 0)
				finished <- err
			}()
			defer func() {
				cancel()
				_ = locker.Rollback()
				for range finished {
				}
			}()
			select {
			case err := <-blocked:
				require.NoError(t, err)
			case err := <-finished:
				t.Fatalf("Live did not reach the lock: %v", err)
			case <-ctx.Done():
				t.Fatal("Live did not reach the lock before the deadline")
			}
			require.Eventually(t, func() bool {
				var waiting bool
				err := c.database().QueryRowContext(ctx, `SELECT wait_event_type='Lock' AND query LIKE $2
FROM pg_stat_activity WHERE pid=$1`, pid, "%"+lockTable+"%").Scan(&waiting)
				return err == nil && waiting
			}, 2*time.Second, 5*time.Millisecond, "handoff must already be waiting after selection")
			wantErr := service.ErrLiveAccountIneligible
			grantID := fmt.Sprintf("load-account-%d", rejected)
			switch tc.change {
			case "snapshot", "snapshot-after-grant-wait", "snapshot-during-old-release", "unlimited-revoked":
				eligible := []*service.Account{}
				for _, a := range accounts {
					if a.ID != rejected {
						eligible = append(eligible, a)
					}
				}
				publish(eligible)
			case "old-unlimited-snapshot":
				// The subscriber still has a valid, signed unlimited account.
				// A shared database already knows about an outstanding pool seat.
				_, err := locker.ExecContext(ctx, `UPDATE regional_slot_budgets SET primary_used=1 WHERE kind='account' AND resource_id=$1`, rejected)
				require.NoError(t, err)
				_, err = locker.ExecContext(ctx, `INSERT INTO regional_primary_slots(kind,resource_id,request_id,upstream_pool_id) VALUES('account',$1,$2,$3)`, rejected, fmt.Sprintf("prior-pool-%d", rejected), id)
				require.NoError(t, err)
				t.Cleanup(func() {
					require.NoError(t, NewRegionalSlotAuthority(integrationDB).Release(context.Background(), slots.Resource{Kind: "account", ID: rejected}, fmt.Sprintf("prior-pool-%d", rejected)))
				})
				_, err = locker.ExecContext(ctx, `INSERT INTO regional_slot_budgets(kind,resource_id,primary_used) VALUES('upstream_pool',$1,1)`, id)
				require.NoError(t, err)
			case "drain":
				require.NoError(t, c.local.Drain(ctx, grantID))
			case "key-drain":
				require.NoError(t, c.local.Drain(ctx, fmt.Sprintf("load-api_key-%d", id)))
				wantErr = service.ErrLiveLeaseSourceLost
			case "expired-during-pause":
				_, err := c.database().ExecContext(ctx, `UPDATE regional_local_slot_grants SET grant_payload=jsonb_set(
 grant_payload,'{expires_at}',to_jsonb(clock_timestamp()+interval '600 milliseconds')) WHERE lease_id=$1`, grantID)
				require.NoError(t, err)
				wantErr = service.ErrLiveLeaseSourceLost
			case "expired", "future":
				// Keep a well-formed grant, changing only its validity window.
				start := slotGrantTime(t).Add(-2 * time.Hour)
				if tc.change == "future" {
					start = start.Add(3 * time.Hour)
				}
				res, err := c.database().ExecContext(ctx, `UPDATE regional_local_slot_grants SET grant_payload=grant_payload ||
jsonb_build_object('issued_at',$2::timestamptz,'expires_at',$3::timestamptz) WHERE lease_id=$1`, grantID, start, start.Add(time.Hour))
				require.NoError(t, err)
				rows, err := res.RowsAffected()
				require.NoError(t, err)
				require.EqualValues(t, 1, rows)
			}
			require.NoError(t, locker.Commit())
			createErr := <-finished
			require.Error(t, createErr)
			var pending int
			require.NoError(t, c.database().QueryRowContext(ctx, `SELECT count(*) FROM regional_unlimited_account_requests WHERE region_id=$1 AND account_id=$2`, c.region(), rejected).Scan(&pending))
			require.Zero(t, pending, "ordinary source must be transferred or returned on refusal")
			if tc.change == "expired-during-pause" {
				require.True(t, paused)
				require.NoError(t, pauseErr)
			}
			if tc.change == "unlimited-current" {
				require.Contains(t, transfer.results, rejected)
				require.NoError(t, transfer.results[rejected])
				want := 1
				if migrate {
					want++
				}
				require.Equal(t, want, upstream.calls, "current signed account reached the offline SDP refusal")
				n, err := c.count(ctx, "api_key", id)
				require.NoError(t, err)
				require.Zero(t, n)
				return
			}
			require.ErrorIs(t, transfer.results[rejected], wantErr)
			wantSDP := 0
			if migrate {
				wantSDP++
			}
			require.Equal(t, wantSDP, upstream.calls, "revoked candidate must never receive SDP: %v", createErr)
			var moved int
			require.NoError(t, c.database().QueryRowContext(ctx, `SELECT count(*) FROM regional_local_slots s
JOIN regional_local_slot_grants g USING(lease_id) WHERE g.region_id=$1 AND s.kind='account' AND s.resource_id=$2 AND s.request_id LIKE 'live:%'`, c.region(), rejected).Scan(&moved))
			require.Zero(t, moved, "no Live member may have been created for the rejected account")
			if migrate {
				var owner int64
				var state string
				require.NoError(t, c.database().QueryRowContext(ctx, `SELECT (identity->>'AccountID')::bigint,state
FROM regional_live_handoffs WHERE region_id=$1 AND (identity->>'UserID')::bigint=$2`, c.region(), id).Scan(&owner, &state))
				require.Equal(t, original, owner)
				require.Equal(t, "closed", state)
			} else if wantErr == service.ErrLiveLeaseSourceLost {
				require.ErrorIs(t, createErr, service.ErrLiveLeaseSourceLost)
				held, err := c.local.Held(ctx, slots.Resource{Kind: "api_key", ID: id}, keyID)
				require.NoError(t, err)
				require.False(t, held, "a terminal refusal must return the ordinary Key")
			} else {
				require.Equal(t, keyID, key.RequestID())
				// Drop any earlier observation; require a new tick after refusal.
				select {
				case <-keyCache.refreshed:
				default:
				}
				select {
				case renewed := <-keyCache.refreshed:
					require.Equal(t, keyID, renewed)
				case <-time.After(time.Second):
					t.Fatal("ordinary Key renewal stopped after refusal")
				}
			}
		})
	}
}
