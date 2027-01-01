//go:build integration

package repository

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/regional"
	"github.com/Wei-Shaw/sub2api/internal/regional/control"
	"github.com/Wei-Shaw/sub2api/internal/regional/ledger"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/mtls"
	"github.com/stretchr/testify/require"
)

func regionalSettlementClient(t *testing.T, quota *ledger.Primary, verify ledger.VerifyEvent, lease regional.Lease, key, account int64) *control.Client {
	t.Helper()
	ctx := t.Context()
	roots, serverCert, clientCert, otherClient := regionalControlTLS(t)
	scope := control.Scope{Region: lease.RegionID, CertificateSHA256: regionalControlPin(clientCert), UserIDs: []int64{lease.UserID}, APIKeyIDs: []int64{key}, AccountIDs: []int64{account}, MaximumGrant: lease.Granted, MaximumSlots: 2, MaximumLifetime: time.Hour}
	handler, err := control.NewHandler(scope, quota, NewRegionalSlotAuthority(quota.DB), verify)
	require.NoError(t, err)
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, Certificates: []tls.Certificate{serverCert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	client, err := control.NewClient(server.URL, roots, clientCert, regionalControlPin(serverCert))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	// A CA-trusted peer with an unassigned leaf pin is still unauthorized.
	wrong, err := control.NewClient(server.URL, roots, otherClient, regionalControlPin(serverCert))
	require.NoError(t, err)
	defer wrong.Close()
	require.Error(t, wrong.IssueQuota(ctx, lease))
	badServer, err := control.NewClient(server.URL, roots, clientCert, regionalControlPin(otherClient))
	require.NoError(t, err)
	defer badServer.Close()
	require.Error(t, badServer.IssueQuota(ctx, lease))
	return client
}

func TestRegionalControlMTLSScopeAndDurableOutbox(t *testing.T) {
	ctx := context.Background()
	user := regionalLedgerUser(t)
	quota := &ledger.Primary{DB: integrationDB}
	local := &ledger.Local{DB: integrationDB, Region: "us"}
	lease := regionalLedgerLease(t, fmt.Sprintf("control-%d", user), user, 1_000_000_000)
	verified := 0
	client := regionalSettlementClient(t, quota, func(context.Context, *sql.Tx, ledger.Event) error { verified++; return nil }, lease, 1, 2)
	require.NoError(t, client.IssueQuota(ctx, lease))
	require.NoError(t, client.IssueQuota(ctx, lease))
	require.NoError(t, local.Install(ctx, lease))
	foreign := lease
	foreign.LeaseID += "-foreign"
	foreign.RegionID = "eu"
	require.Error(t, client.IssueQuota(ctx, foreign))
	oversized := lease
	oversized.LeaseID += "-oversized"
	oversized.Granted += 10
	require.Error(t, client.IssueQuota(ctx, oversized))
	oversized = lease
	oversized.LeaseID += "-account-oversized"
	oversized.AccountGranted = lease.Granted + 10
	require.Error(t, client.IssueQuota(ctx, oversized), "mTLS scope caps independent account funds as well as sale funds")
	r := regionalLedgerReservation(t, lease, fmt.Sprintf("control-req-%d", user), 1_000_000_000)
	fresh, err := local.Reserve(ctx, r)
	require.NoError(t, err)
	require.True(t, fresh)
	require.NoError(t, local.Start(ctx, r.RequestID))
	event := regionalLedgerEvent(r, 500_000_000)
	require.NoError(t, local.Complete(ctx, event))
	count, err := local.Flush(ctx, client, 100)
	require.NoError(t, err)
	require.GreaterOrEqual(t, count, 1)
	require.Equal(t, 1, verified)
	require.NoError(t, client.Settle(ctx, event))
	require.Equal(t, 1, verified)
	require.NoError(t, local.Drain(ctx, lease.LeaseID))
	receipt, err := local.Close(ctx, lease.LeaseID)
	require.NoError(t, err)
	require.NoError(t, client.CloseQuota(ctx, receipt))
	var balance string
	require.NoError(t, integrationDB.QueryRow(`SELECT balance::text FROM users WHERE id=$1`, user).Scan(&balance))
	require.Equal(t, "9.50000000", balance)
}

func TestRegionalControlAccountReceiptWaitsForMedia(t *testing.T) {
	ctx := t.Context()
	if os.Getenv("SUB2API_REGIONAL_TEST_DSN") == "" {
		t.Setenv("SUB2API_REGIONAL_TEST_DSN", integrationPostgresDSN)
	}
	// A separate database/schema: the primary cannot see local handoffs.
	local := &slots.Local{DB: regionalKeyTestDB(t), Region: "us"}
	local.DB.SetMaxOpenConns(1)
	user, account := regionalLedgerUser(t), newUserLiveLoadAccount(t, 1)
	lease := regionalLedgerLease(t, fmt.Sprintf("drain-%d", user), user, 1_000_000_000)
	client := regionalSettlementClient(t, &ledger.Primary{DB: integrationDB}, func(context.Context, *sql.Tx, ledger.Event) error { return nil }, lease, 1, account)
	now := slotGrantTime(t)
	g := slots.Grant{LeaseID: fmt.Sprintf("media-%d", account), Region: local.Region, Resource: slots.Resource{Kind: "account", ID: account}, Slots: 1, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
	require.NoError(t, client.IssueSlots(ctx, g))
	require.NoError(t, local.Install(ctx, g))
	cache, err := NewRegionalConcurrencyCache(NewConcurrencyCache(testRedis(t), 15, 30), nil, local)
	require.NoError(t, err)
	c := cache.(*regionalConcurrencyCache)
	call := &service.LiveCallRecord{MediaAuthority: c.LiveMediaAuthority(), AccountID: account, UserID: user, APIKeyID: 1, LeaseID: g.LeaseID + "-call"}
	ok, err := c.AcquireLiveLease(ctx, account, 1, user, 0, 1, 0, call.LeaseID, false)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, client.DrainSlots(ctx, g.LeaseID))
	require.NoError(t, local.Drain(ctx, g.LeaseID))
	require.NoError(t, c.FinishLiveMedia(ctx, call, false))
	used, err := local.Count(ctx, g.Resource)
	require.NoError(t, err)
	require.Zero(t, used)
	pending, err := local.Close(ctx, g.LeaseID)
	require.ErrorIs(t, err, slots.ErrUnavailable, "no local seat does not mean media ended")
	require.Empty(t, pending)
	authority := NewRegionalSlotAuthority(integrationDB)
	used, err = authority.Count(ctx, g.Resource)
	require.NoError(t, err)
	require.Equal(t, 1, used)
	require.NoError(t, c.FinishLiveMedia(ctx, call, true))
	_, err = local.DB.ExecContext(ctx, `INSERT INTO regional_live_handoffs(region_id,lease_id,identity,state)
 VALUES ('other',$1,jsonb_build_object('AccountID',$2::bigint),'active'),('us','another',jsonb_build_object('AccountID',$2::bigint+1),'active')`, call.LeaseID, account)
	require.NoError(t, err)
	for range 2 {
		receipt, err := local.Close(ctx, g.LeaseID)
		require.NoError(t, err)
		require.Equal(t, g.Revision, receipt.Revision)
		require.NoError(t, client.CloseSlots(ctx, receipt))
	}
	used, err = authority.Count(ctx, g.Resource)
	require.NoError(t, err)
	require.Zero(t, used)
}

func prepareSlotControl(t *testing.T, authority *slots.Primary, peer [2]mtls.Identity, accounts []int64) *regionalConcurrencyCache {
	t.Helper()
	primary := &regionalConcurrencyCache{primary: authority, runtimeConfig: &RegionalConcurrencyRuntimeConfig{Mode: "primary", Listen: "127.0.0.1:0", CAFile: peer[0].CAFile, CertFile: peer[0].CertFile, KeyFile: peer[0].KeyFile,
		Scope: control.Scope{Region: "us", CertificateSHA256: peer[1].Pin, AccountIDs: accounts, MaximumSlots: 10, MaximumGrant: 1_000_000_000, MaximumLifetime: time.Hour}}}
	require.NoError(t, primary.prepareControl())
	return primary
}

func startSlotControl(t *testing.T, authority *slots.Primary, peer [2]mtls.Identity, accounts []int64, wrap func(http.Handler) http.Handler) string {
	t.Helper()
	primary := prepareSlotControl(t, authority, peer, accounts)
	if wrap != nil {
		primary.controlServer.Handler = wrap(primary.controlServer.Handler)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = primary.controlServer.Serve(tls.NewListener(primary.controlListener, primary.controlServer.TLSConfig))
	}()
	t.Cleanup(func() { require.NoError(t, primary.controlServer.Close()); <-done })
	return "https://" + primary.controlListener.Addr().String()
}

func slotSubscriberStreams(endpoint string, peer [2]mtls.Identity) (service.RegionalSchedulerRuntimeConfig, service.RegionalSchedulerRuntimeConfig) {
	stream := service.RegionalSchedulerRuntimeConfig{Mode: "subscriber", Policy: regional.Config{RegionID: "us", MaxSnapshotAgeSeconds: 60}, Keys: map[string][]byte{"fixture": make([]byte, 32)}, KeyID: "fixture",
		Listen: "127.0.0.1:0", Endpoint: endpoint, CAFile: peer[1].CAFile, CertFile: peer[1].CertFile, KeyFile: peer[1].KeyFile, TrustedServerCertSHA256: peer[0].Pin, TrustedClientCertSHA256: []string{peer[0].Pin}, IntervalSeconds: 1, LifetimeSeconds: 30}
	auth := stream
	auth.Kind, auth.AuthLookupKey, auth.StateFile = regional.SnapshotAuth, make([]byte, 32), "auth.snapshot"
	stream.StateFile = "scheduler.snapshot"
	return stream, auth
}

func startSlotSubscriber(t *testing.T, localDB *sql.DB, schedule, auth service.RegionalSchedulerRuntimeConfig, targets []RegionalSlotTarget, drains ...string) (*regionalConcurrencyCache, error) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, value any) string {
		file := filepath.Join(dir, name)
		data, err := json.Marshal(value)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(file, data, 0600))
		return file
	}
	rc := RegionalConcurrencyRuntimeConfig{Mode: "regional", Region: "us", Instance: "subscriber", Epoch: "fixture", Endpoint: schedule.Endpoint, CAFile: schedule.CAFile, CertFile: schedule.CertFile, KeyFile: schedule.KeyFile, ServerPin: schedule.TrustedServerCertSHA256, LifetimeSeconds: 60, Targets: targets, DrainAccountOperations: drains}
	cfg := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway, RegionalSchedulerFile: write("scheduler.json", schedule), RegionalAuthFile: write("auth.json", auth), RegionalConcurrencyFile: write("capacity.json", rc)}}
	value, err := ProvideConcurrencyCache(testRedis(t), cfg, localDB)
	if err != nil {
		return nil, err
	}
	c := value.(*regionalConcurrencyCache)
	t.Cleanup(c.brokerClient.Close)
	return c, nil
}

func TestRegionalControlShutdownWaitsForHandler(t *testing.T) {
	db, _ := UpstreamChannelsTestDatabase(t)
	authority := NewRegionalSlotAuthority(db)
	authority.GrantGuard = regionalGrantGuard(testRedis(t), RegionalConcurrencyRuntimeConfig{})
	require.NoError(t, authority.PublishUpstreamPolicy(t.Context(), config.UpstreamKeyConcurrencyConfig{Revision: 1}))
	peer := mtls.Pair(t)
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "listener-error"}[failure], func(t *testing.T) {
			primary := prepareSlotControl(t, authority, peer, nil)
			identity, err := tls.LoadX509KeyPair(peer[1].CertFile, peer[1].KeyFile)
			require.NoError(t, err)
			client, err := control.NewClient("https://"+primary.controlListener.Addr().String(), primary.controlServer.TLSConfig.ClientCAs, identity, peer[0].Pin)
			require.NoError(t, err)
			t.Cleanup(client.Close)
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			finished := make(chan error, 1)
			handler := primary.controlServer.Handler
			primary.controlServer.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(w, r)
				entered <- r.Context()
				<-release
				finished <- db.PingContext(t.Context())
			})
			svc := service.ProvideConcurrencyService(primary, nil, &config.Config{}, nil)
			t.Cleanup(svc.StopAPIKeyQueue)
			finish := sync.OnceFunc(func() { close(release) })
			defer finish()
			reply := make(chan error, 1)
			go func() { _, err := client.UpstreamPolicy(t.Context()); reply <- err }()
			var request context.Context
			select {
			case request = <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("control request not received")
			}
			done := make(chan struct{})
			if failure {
				require.NoError(t, primary.controlListener.Close())
			} else {
				go func() { svc.StopAPIKeyQueue(); close(done) }()
			}
			select {
			case <-request.Done():
				require.ErrorIs(t, request.Err(), context.Canceled)
			case <-time.After(2 * time.Second):
				t.Fatal("control request did not observe shutdown")
			}
			if failure {
				require.True(t, primary.runtimeFailed.Load(), "stop admission before waiting for a slow handler")
				allowed, err := primary.AcquireAccountSlot(t.Context(), 1, 1, "after-failure")
				require.ErrorContains(t, err, "regional runtime unavailable")
				require.False(t, allowed)
				go func() { svc.StopAPIKeyQueue(); close(done) }()
			}
			select {
			case <-done:
				t.Fatal("service returned while control handler still owned SQL")
			case <-time.After(30 * time.Millisecond):
			}
			finish()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("control server not joined")
			}
			require.NoError(t, <-finished)
			require.NoError(t, <-reply, "a completed operation must flush within grace")
			require.Equal(t, failure, primary.runtimeFailed.Load())
			_, err = client.UpstreamPolicy(t.Context())
			require.Error(t, err, "the control listener must be closed")
		})
	}
}

func TestRegionalControlTargetRestart(t *testing.T) {
	ctx := t.Context()
	primaryDB, localDB := regionalKeyTestDB(t), regionalKeyTestDB(t)
	localDB.SetMaxOpenConns(1)
	const oldID, currentID, unlimitedID int64 = 1 << 53, 1<<53 + 1, 1<<53 + 2
	peer := mtls.Pair(t)
	primary := &slots.Primary{DB: primaryDB,
		GrantGuard: func(context.Context, *sql.Tx) error { return nil },
		Limit:      func(context.Context, *sql.Tx, slots.Resource) (int, error) { return 10, nil },
	}
	stream, auth := slotSubscriberStreams(startSlotControl(t, primary, peer, []int64{oldID, currentID}, nil), peer)
	old, current := slots.Resource{Kind: "account", ID: oldID}, slots.Resource{Kind: "account", ID: currentID}
	retired := RegionalSlotTarget{Resource: old, Capacity: 3}
	active := RegionalSlotTarget{Resource: current, Capacity: 1}
	start := func(t *testing.T, schedule, auth service.RegionalSchedulerRuntimeConfig, targets ...RegionalSlotTarget) (*regionalConcurrencyCache, error) {
		return startSlotSubscriber(t, localDB, schedule, auth, targets)
	}
	stream.AllowedIDs = []int64{oldID, currentID, unlimitedID}
	t.Run("region-and-stream-mismatch", func(t *testing.T) {
		other := stream
		other.Policy.RegionID = "eu"
		_, err := start(t, other, auth, active)
		require.Error(t, err)
		other = auth
		other.Policy.RegionID = "eu"
		_, err = start(t, stream, other, active)
		require.Error(t, err)
		_, err = start(t, auth, stream, active)
		require.Error(t, err)
		other = stream
		other.AllowedIDs = []int64{currentID}
		_, err = start(t, other, auth, retired)
		require.Error(t, err)
		first := RegionalSlotTarget{Resource: slots.Resource{Kind: "upstream_key", ID: 11, Fingerprint: config.UpstreamKeyFingerprint("one")}, Capacity: 1}
		second := first
		second.Resource.Fingerprint = config.UpstreamKeyFingerprint("two")
		_, err = start(t, stream, auth, first, second)
		require.Error(t, err)
	})
	before, err := start(t, stream, auth, retired, active)
	require.NoError(t, err)
	now := slotGrantTime(t)
	g := slots.Grant{LeaseID: "retired", Region: "us", Resource: old, Slots: 3, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
	require.NoError(t, before.brokerClient.IssueSlots(ctx, g))
	require.NoError(t, before.local.Install(ctx, g))
	ok, err := before.AcquireAccountSlot(ctx, oldID, 3, "existing")
	require.NoError(t, err)
	require.True(t, ok)
	// Simulate a call already held by the previous deployment.
	legacy := &regionalConcurrencyCache{local: before.local}
	ok, err = legacy.AcquireLiveLease(ctx, oldID, 3, 1, 0, 2, 0, "connected", false)
	require.NoError(t, err)
	require.True(t, ok)
	renew := g
	renew.Revision++
	renew.ExpiresAt = now.Add(2 * time.Minute)
	require.NoError(t, before.broker.Queue(ctx, "old-renew", "slots/renew", renew))
	// Lost reply: remote has committed, local installation has not happened.
	lost := g
	lost.LeaseID = "lost"
	require.NoError(t, before.broker.Queue(ctx, "lost", "slots/issue", lost))
	require.NoError(t, before.brokerClient.IssueSlots(ctx, lost))
	before.brokerClient.Close()
	t.Run("capacity-changed", func(t *testing.T) {
		reduced, err := start(t, stream, auth, RegionalSlotTarget{Resource: old, Capacity: 1}, active)
		require.NoError(t, err)
		require.ErrorIs(t, reduced.broker.Replay(ctx, "old-renew"), slots.ErrUnavailable)
		require.ErrorIs(t, reduced.broker.Replay(ctx, "lost"), slots.ErrUnavailable)
		ok, err := reduced.AcquireAccountSlot(ctx, oldID, 3, "over-changed-limit")
		require.ErrorIs(t, err, slots.ErrUnavailable)
		require.False(t, ok)
		// A lost acknowledgement still owns the original operation identity,
		// even if the new configuration requests a smaller grant.
		require.NoError(t, reduced.broker.EnsureSlots(ctx, old, 1, time.Minute))
		require.NoError(t, reduced.broker.RunOnce(ctx))
		var total, original int
		require.NoError(t, localDB.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE state='pending' AND operation_id IN ('old-renew','lost')) FROM regional_broker_operations`).Scan(&total, &original))
		require.Equal(t, 2, total)
		require.Equal(t, 2, original)
	})
	stream.AllowedIDs = []int64{currentID, unlimitedID}
	after, err := start(t, stream, auth, active)
	require.NoError(t, err)
	t.Run("disabled-target-never-replayed", func(t *testing.T) {
		for _, id := range []string{"old-renew", "lost"} {
			require.ErrorIs(t, after.broker.Replay(ctx, id), slots.ErrUnavailable)
		}
		require.ErrorIs(t, after.broker.EnsureSlots(ctx, old, 3, time.Minute), slots.ErrUnavailable)
		require.ErrorIs(t, after.broker.Queue(ctx, "late", "slots/issue", g), slots.ErrUnavailable)
		require.ErrorIs(t, after.local.Install(ctx, lost), slots.ErrUnavailable)
	})
	t.Run("already-installed-not-a-new-admission", func(t *testing.T) {
		ok, err := after.AcquireAccountSlot(ctx, oldID, 3, "new")
		require.ErrorIs(t, err, slots.ErrUnavailable)
		require.False(t, ok)
		ok, err = after.AcquireLiveLeaseTransferring(ctx, service.LiveLeaseTransferRequest{AccountID: oldID, AccountMax: 3, UserID: 1, APIKeyID: 2, LeaseID: "late-transfer", AccountRequestID: "existing"}, nil)
		require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
		require.False(t, ok)
		ok, err = after.RefreshLiveLease(ctx, oldID, 1, 2, "connected")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, after.ReleaseLiveLease(ctx, oldID, 1, 2, "connected"))
		require.NoError(t, after.ReleaseAccountSlot(ctx, oldID, "existing"))
	})
	t.Run("no-grant-does-not-permit-unlimited", func(t *testing.T) {
		for _, id := range []int64{oldID, currentID} {
			ok, err := after.TrackAccountRequest(ctx, id, "stale-unlimited", false, func() (bool, error) { return true, nil })
			require.NoError(t, err)
			require.False(t, ok)
			ok, err = after.AcquireLiveLease(ctx, id, 0, 1, 0, 2, 0, "stale-unlimited", false)
			require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
			require.False(t, ok)
		}
		ok, err := after.TrackAccountRequest(ctx, unlimitedID, "ordinary", false, nil)
		require.NoError(t, err)
		require.False(t, ok)
		ok, err = after.TrackAccountRequest(ctx, unlimitedID, "ordinary", false, func() (bool, error) { return true, nil })
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, after.ReleaseAccountSlot(ctx, unlimitedID, "ordinary"))
		// A provisioned ID alone is not a signed snapshot check.
		ok, err = after.AcquireLiveLease(ctx, unlimitedID, 0, 1, 0, 2, 0, "no-snapshot", false)
		require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
		require.False(t, ok)
	})
	t.Run("pending-filter-precedes-limit", func(t *testing.T) {
		_, err := localDB.ExecContext(ctx, `INSERT INTO regional_broker_operations(operation_id,operation,payload)
  SELECT 'stale-'||i,operation,jsonb_set(payload,'{lease_id}',to_jsonb('stale-'||i)) FROM regional_broker_operations, generate_series(1,101) i WHERE operation_id='lost'`)
		require.NoError(t, err)
		foreign := g
		foreign.Region = "eu"
		foreign.Resource = current
		foreign.Slots = 1
		foreign.LeaseID = "foreign"
		raw, err := json.Marshal(foreign)
		require.NoError(t, err)
		_, err = localDB.ExecContext(ctx, `INSERT INTO regional_broker_operations(operation_id,operation,payload) VALUES('foreign','slots/issue',$1)`, string(raw))
		require.NoError(t, err)
		require.ErrorIs(t, after.broker.Replay(ctx, "foreign"), slots.ErrConflict)
		require.NoError(t, after.broker.EnsureSlots(ctx, current, 1, time.Minute))
		run, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		// Fail the local acknowledgement after the primary accepted the grant.
		// Even a one-connection subscriber must roll back its local installation.
		_, err = localDB.ExecContext(run, `ALTER TABLE regional_broker_operations ADD CONSTRAINT fail_ack CHECK(state <> 'installed')`)
		require.NoError(t, err)
		require.ErrorContains(t, after.broker.RunOnce(run), "fail_ack")
		var n int
		require.NoError(t, localDB.QueryRow(`SELECT count(*) FROM regional_local_slot_grants WHERE resource_id=$1`, currentID).Scan(&n))
		require.Zero(t, n)
		_, err = localDB.ExecContext(run, `ALTER TABLE regional_broker_operations DROP CONSTRAINT fail_ack`)
		require.NoError(t, err)
		require.NoError(t, after.broker.RunOnce(run))
		require.NoError(t, primaryDB.QueryRow(`SELECT count(*) FROM regional_slot_grants WHERE resource_id=$1`, currentID).Scan(&n))
		require.Equal(t, 1, n)
		require.NoError(t, localDB.QueryRow(`SELECT count(*) FROM regional_broker_operations WHERE state='pending'`).Scan(&n))
		require.Equal(t, 104, n)
		require.NoError(t, primaryDB.QueryRow(`SELECT revision FROM regional_slot_grants WHERE lease_id='retired'`).Scan(&n))
		require.Equal(t, 1, n)
		require.NoError(t, primaryDB.QueryRow(`SELECT count(*) FROM regional_slot_grants WHERE resource_id=$1`, oldID).Scan(&n))
		require.Equal(t, 2, n)
		require.NoError(t, localDB.QueryRow(`SELECT count(*) FROM regional_local_slot_grants WHERE resource_id=$1`, oldID).Scan(&n))
		require.Equal(t, 1, n)
		ok, err := after.AcquireAccountSlot(ctx, currentID, 1, "new")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, after.ReleaseAccountSlot(ctx, currentID, "new"))
	})
	t.Run("same-target-reconciles-original-identity", func(t *testing.T) {
		stream.AllowedIDs = []int64{oldID, currentID, unlimitedID}
		restored, err := start(t, stream, auth, retired, active)
		require.NoError(t, err)
		for range 2 {
			require.NoError(t, restored.broker.Replay(ctx, "lost"))
		}
		var localLease string
		require.NoError(t, localDB.QueryRow(`SELECT lease_id FROM regional_local_slot_grants WHERE lease_id='lost'`).Scan(&localLease))
		require.Equal(t, lost.LeaseID, localLease)
		n, err := primary.Count(ctx, old)
		require.NoError(t, err)
		require.Equal(t, 6, n)
		for _, id := range []string{g.LeaseID, lost.LeaseID} {
			require.NoError(t, after.brokerClient.DrainSlots(ctx, id))
			require.NoError(t, after.local.Drain(ctx, id))
			receipt, err := after.local.Close(ctx, id)
			require.NoError(t, err)
			require.NoError(t, after.brokerClient.CloseSlots(ctx, receipt))
		}
		n, err = primary.Count(ctx, old)
		require.NoError(t, err)
		require.Zero(t, n)
	})
}

func TestRegionalControlWithdrawnAccountDrain(t *testing.T) {
	ctx := t.Context()
	db, _ := UpstreamChannelsTestDatabase(t)
	localDB := regionalKeyTestDB(t)
	localDB.SetMaxOpenConns(1)
	primary := NewRegionalSlotAuthority(db)
	primary.GrantGuard = func(context.Context, *sql.Tx) error { return nil }
	require.NoError(t, primary.PublishUpstreamPolicy(ctx, config.UpstreamKeyConcurrencyConfig{Revision: 1}))
	peer := mtls.Pair(t)
	var aid, pool int64
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,concurrency) VALUES('retiring','openai','apikey',4) RETURNING id`).Scan(&aid))
	r := slots.Resource{Kind: "account", ID: aid}
	target := RegionalSlotTarget{Resource: r, Capacity: 1}
	var pending, lost slots.Grant
	t.Run("original-scope", func(t *testing.T) {
		stream, auth := slotSubscriberStreams(startSlotControl(t, primary, peer, []int64{aid}, nil), peer)
		stream.AllowedIDs = []int64{aid}
		before, err := startSlotSubscriber(t, localDB, stream, auth, []RegionalSlotTarget{target})
		require.NoError(t, err)
		now := slotGrantTime(t)
		pending = slots.Grant{LeaseID: "renew-lost", Region: "us", Resource: r, Slots: 1, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
		require.NoError(t, before.broker.Queue(ctx, "original", "slots/issue", pending))
		require.NoError(t, before.broker.Replay(ctx, "original"))
		lost = pending
		lost.LeaseID = "issue-lost"
		require.NoError(t, before.broker.Queue(ctx, "first", "slots/issue", lost))
		require.NoError(t, before.brokerClient.IssueSlots(ctx, lost))
		prior := pending
		pending.Revision++
		pending.ExpiresAt = now.Add(2 * time.Minute)
		require.NoError(t, before.broker.Queue(ctx, "second", "slots/renew", pending))
		// A confirmation which read revision 1 must notice the renewal
		// queued ahead of it at the same authority budget.
		lock, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer lock.Rollback()
		require.NoError(t, slots.LockAccountCapacity(ctx, lock, aid))
		waiters := func(n int) {
			t.Helper()
			require.Eventually(t, func() bool {
				var waiting int
				err := db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%regional_slot_budgets%'`).Scan(&waiting)
				return err == nil && waiting == n
			}, 2*time.Second, 10*time.Millisecond)
		}
		renew, confirm := make(chan error, 1), make(chan error, 1)
		go func() { renew <- before.brokerClient.RenewSlots(ctx, pending) }()
		waiters(1)
		go func() { confirm <- primary.ConfirmAccountDrain(ctx, "us", prior) }()
		waiters(2)
		require.NoError(t, lock.Commit())
		require.NoError(t, <-renew)
		require.ErrorIs(t, <-confirm, slots.ErrConflict)
		require.Error(t, before.brokerClient.ConfirmAccountDrain(ctx, pending), "still in primary scope")
		held := lost
		held.LeaseID = "still-held"
		require.NoError(t, before.broker.Queue(ctx, "third", "slots/issue", held))
		require.NoError(t, before.broker.Replay(ctx, "third"))
		ok, err := before.local.Acquire(ctx, held.LeaseID, "in-flight")
		require.NoError(t, err)
		require.True(t, ok)
		notSent := lost
		notSent.LeaseID = "never-issued"
		require.NoError(t, before.broker.Queue(ctx, "not-sent", "slots/issue", notSent))
	})
	// Restart with the same TLS identities, but remove the account from both
	// assignments. Neither ordinary issue nor renewal may be used to reconcile.
	var loseDrain, loseClose, slowClose atomic.Bool
	var status atomic.Int32
	// Keep the production mTLS handler and lose selected responses only
	// after its SQL transaction committed. Time each RPC independently.
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == control.Prefix+"/slots/close" && slowClose.Load() {
				// Delay before the primary can commit. A lost deadline here
				// leaves the budget reserved, unlike a delayed response.
				select {
				case <-req.Context().Done():
					return
				case <-time.After(1100 * time.Millisecond):
				}
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, req)
			status.Store(int32(rec.Code))
			if rec.Code == http.StatusNoContent {
				drain, closeSlot := req.URL.Path == control.Prefix+"/slots/drain", req.URL.Path == control.Prefix+"/slots/close"
				if (drain && loseDrain.Swap(false)) || (closeSlot && loseClose.Swap(false)) {
					panic(http.ErrAbortHandler)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		})
	}
	stream, auth := slotSubscriberStreams(startSlotControl(t, primary, peer, nil, wrap), peer)
	aux := RegionalSlotTarget{Resource: slots.Resource{Kind: "user", ID: 1}, Capacity: 1}
	after, err := startSlotSubscriber(t, localDB, stream, auth, []RegionalSlotTarget{aux})
	require.NoError(t, err)
	require.Error(t, after.brokerClient.RenewSlots(ctx, pending))
	require.EqualValues(t, http.StatusForbidden, status.Load())
	fresh := pending
	fresh.Revision, fresh.LeaseID = 1, "new"
	require.Error(t, after.brokerClient.IssueSlots(ctx, fresh))
	require.EqualValues(t, http.StatusForbidden, status.Load())
	for _, change := range []func(*slots.Grant){
		func(g *slots.Grant) { g.Region = "eu" },
		func(g *slots.Grant) { g.Resource.ID++ },
		func(g *slots.Grant) { g.Slots++ },
		func(g *slots.Grant) { g.Revision-- },
		func(g *slots.Grant) { g.IssuedAt = g.IssuedAt.Add(-time.Second) },
		func(g *slots.Grant) { g.ExpiresAt = g.ExpiresAt.Add(time.Second) },
	} {
		wrong := pending
		change(&wrong)
		require.Error(t, after.brokerClient.ConfirmAccountDrain(ctx, wrong))
	}
	var state string
	require.NoError(t, db.QueryRow(`SELECT state FROM regional_slot_grants WHERE lease_id=$1`, pending.LeaseID).Scan(&state))
	require.Equal(t, "open", state, "a mismatch cannot even begin draining")
	t.Run("invalid-startup", func(t *testing.T) {
		_, err := startSlotSubscriber(t, localDB, stream, auth, nil)
		require.Error(t, err)
		_, err = startSlotSubscriber(t, localDB, stream, auth, nil, "missing")
		require.Error(t, err)
		stillAssigned := stream
		stillAssigned.AllowedIDs = []int64{aid}
		for _, targets := range [][]RegionalSlotTarget{{target}, {aux}} {
			_, err = startSlotSubscriber(t, localDB, stillAssigned, auth, targets, "second")
			require.Error(t, err, "replay must not run ahead of a conflicting withdrawal")
		}
	})
	require.NoError(t, after.brokerClient.DrainSlots(ctx, pending.LeaseID))
	require.NoError(t, after.local.Drain(ctx, pending.LeaseID))
	stale, err := after.local.Close(ctx, pending.LeaseID)
	require.NoError(t, err)
	require.Equal(t, int64(1), stale.Revision)
	require.Error(t, after.brokerClient.CloseSlots(ctx, stale))
	require.EqualValues(t, http.StatusConflict, status.Load())
	// Exercise actual pool admission, not just a counter. Simulate a binding
	// already on disk; the production editor still disallows this move.
	require.NoError(t, db.QueryRow(`INSERT INTO upstream_pools(name,config) VALUES('retired', jsonb_build_object('concurrency',4,'lines',jsonb_build_array(jsonb_build_object('account_id',$1::bigint)))) RETURNING id`, aid).Scan(&pool))
	_, err = db.Exec(`UPDATE accounts SET extra=jsonb_build_object('upstream_pool_id',$2::bigint,'upstream_pool_concurrency',4) WHERE id=$1`, aid, pool)
	require.NoError(t, err)
	check := func(t *testing.T, request string, want int) {
		t.Helper()
		n, err := primary.Count(ctx, r)
		require.NoError(t, err)
		require.Equal(t, want, n)
		held, err := primary.AcquirePooledAccount(ctx, aid, pool, request, 4)
		require.NoError(t, err)
		require.Equal(t, want == 0, held)
		if held {
			require.NoError(t, primary.Release(ctx, r, request))
		}
	}
	check(t, "stale", 3)
	t.Log("old receipt rejected; original grants still block pool admission")
	t.Run("confirmation-lost", func(t *testing.T) {
		c, err := startSlotSubscriber(t, localDB, stream, auth, nil, "first")
		require.NoError(t, err)
		loseDrain.Store(true)
		require.Error(t, c.reconcileAccountDrain(ctx, "first"))
		require.False(t, loseDrain.Load())
		require.NoError(t, db.QueryRow(`SELECT state FROM regional_slot_grants WHERE lease_id='issue-lost'`).Scan(&state))
		require.Equal(t, "draining", state)
		require.NoError(t, localDB.QueryRow(`SELECT state FROM regional_broker_operations WHERE operation_id='first'`).Scan(&state))
		require.Equal(t, "pending", state)
		check(t, "lost-confirmation", 3)
	})
	t.Run("durable-restart", func(t *testing.T) {
		c, err := startSlotSubscriber(t, localDB, stream, auth, nil, "first", "second", "third", "not-sent")
		require.NoError(t, err)
		require.Error(t, c.reconcileAccountDrain(ctx, "not-sent"))
		// A failed local acknowledgement leaves no row for the lost issue.
		_, err = localDB.Exec(`ALTER TABLE regional_broker_operations ADD CONSTRAINT drain_ack CHECK(operation_id <> 'first' OR state <> 'installed')`)
		require.NoError(t, err)
		require.ErrorContains(t, c.reconcileAccountDrain(ctx, "first"), "drain_ack")
		var n int
		require.NoError(t, localDB.QueryRow(`SELECT count(*) FROM regional_local_slot_grants WHERE lease_id IN ('issue-lost','never-issued')`).Scan(&n))
		require.Zero(t, n)
		_, err = localDB.Exec(`ALTER TABLE regional_broker_operations DROP CONSTRAINT drain_ack`)
		require.NoError(t, err)
		require.ErrorIs(t, c.reconcileAccountDrain(ctx, "third"), slots.ErrUnavailable)
		check(t, "held", 3)
		require.NoError(t, c.local.Release(ctx, "still-held", "in-flight"))
		// Hold the local budget for 1.1s, then delay the yet-uncommitted
		// remote close by a further 1.1s. Each stage has its own deadline.
		localDB.SetMaxOpenConns(2)
		blocker, err := localDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer blocker.Rollback()
		require.NoError(t, slots.LockAccountCapacity(ctx, blocker, aid))
		var pid int
		require.NoError(t, blocker.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))
		slowClose.Store(true)
		returned := make(chan error, 1)
		go func() { returned <- c.reconcileAccountDrain(ctx, "third") }()
		require.Eventually(t, func() bool {
			var waiting bool
			err := integrationDB.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1::int=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting)
			return err == nil && waiting
		}, time.Second, 10*time.Millisecond)
		time.Sleep(1100 * time.Millisecond)
		require.NoError(t, blocker.Commit())
		err = <-returned
		slowClose.Store(false)
		localDB.SetMaxOpenConns(1)
		require.NoError(t, err, "local SQL must not consume the remote return deadline")
		check(t, "released", 2)
		_, err = localDB.Exec(`INSERT INTO regional_live_handoffs(region_id,lease_id,identity,state)
 VALUES('us','orphan-media',jsonb_build_object('AccountID',$1::bigint,'_media_unconfirmed',true),'closed')`, aid)
		require.NoError(t, err)
		for _, id := range []string{"first", "second"} {
			require.ErrorIs(t, c.reconcileAccountDrain(ctx, id), slots.ErrUnavailable)
		}
		require.NoError(t, localDB.QueryRow(`SELECT count(*) FROM regional_local_slot_grants WHERE
 (lease_id='issue-lost' AND state='draining') OR (lease_id='renew-lost' AND state='closed' AND grant_payload->>'revision'='2')`).Scan(&n))
		require.Equal(t, 2, n)
		ok, err := (&slots.Local{DB: localDB, Region: "us"}).Acquire(ctx, lost.LeaseID, "old-process")
		require.ErrorIs(t, err, slots.ErrUnavailable)
		require.False(t, ok)
		check(t, "media", 2)
	})
	_, err = localDB.Exec(`UPDATE regional_live_handoffs SET identity=identity-'_media_unconfirmed' WHERE region_id='us' AND lease_id='orphan-media'`)
	require.NoError(t, err)
	t.Run("return-lost", func(t *testing.T) {
		c, err := startSlotSubscriber(t, localDB, stream, auth, nil, "second")
		require.NoError(t, err)
		loseClose.Store(true)
		require.Error(t, c.reconcileAccountDrain(ctx, "second"))
		require.False(t, loseClose.Load())
		check(t, "one-remaining", 1)
	})
	// The first operation will never match a committed grant. Rotation
	// must still reach the other operations after restarting the worker.
	resumed, err := startSlotSubscriber(t, localDB, stream, auth, nil, "not-sent", "second", "first")
	require.NoError(t, err)
	cfg := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}
	svc := service.ProvideConcurrencyService(resumed, nil, cfg, nil)
	t.Cleanup(svc.StopAPIKeyQueue)
	require.Eventually(t, func() bool { n, err := primary.Count(ctx, r); return err == nil && n == 0 }, 18*time.Second, 25*time.Millisecond)
	svc.StopAPIKeyQueue()
	require.Zero(t, localDB.Stats().InUse)
	check(t, "after-confirmation", 0)
	restarted, err := startSlotSubscriber(t, localDB, stream, auth, nil, "first", "second")
	require.NoError(t, err)
	for _, id := range []string{"first", "second"} {
		require.NoError(t, restarted.reconcileAccountDrain(ctx, id), "a lost remote close reply must be replayable")
	}
	check(t, "duplicate", 0)
	var n int
	require.NoError(t, localDB.QueryRow(`SELECT count(*) FROM regional_broker_operations WHERE state='pending' AND operation_id='not-sent'`).Scan(&n))
	require.Equal(t, 1, n)
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM regional_slot_grants WHERE state='closed' AND resource_id=$1`, aid).Scan(&n))
	require.Equal(t, 3, n)
	for _, source := range []struct {
		db    *sql.DB
		query string
	}{
		{db, `SELECT lease_id,revision FROM regional_slot_grants WHERE state='closed' AND kind='account'`},
		{localDB, `SELECT lease_id,(grant_payload->>'revision')::bigint FROM regional_local_slot_grants WHERE state='closed' AND kind='account'`},
	} {
		rows, err := source.db.Query(source.query)
		require.NoError(t, err)
		got := map[string]int64{}
		for rows.Next() {
			var id string
			var revision int64
			require.NoError(t, rows.Scan(&id, &revision))
			got[id] = revision
		}
		require.NoError(t, rows.Close())
		require.NoError(t, rows.Err())
		require.Equal(t, map[string]int64{"issue-lost": 1, "renew-lost": 2, "still-held": 1}, got)
	}
}
