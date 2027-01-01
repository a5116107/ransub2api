//go:build integration

package repository

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestRegionalControlTargetRestart(t *testing.T) {
	ctx := t.Context()
	primaryDB, localDB := regionalKeyTestDB(t), regionalKeyTestDB(t)
	localDB.SetMaxOpenConns(1)
	const oldID, currentID, unlimitedID int64 = 1 << 53, 1<<53 + 1, 1<<53 + 2
	peer := mtls.Pair(t)
	primary := &regionalConcurrencyCache{primary: &slots.Primary{DB: primaryDB,
		GrantGuard: func(context.Context, *sql.Tx) error { return nil },
		Limit:      func(context.Context, *sql.Tx, slots.Resource) (int, error) { return 10, nil },
	}, runtimeConfig: &RegionalConcurrencyRuntimeConfig{Mode: "primary", Listen: "127.0.0.1:0", CAFile: peer[0].CAFile, CertFile: peer[0].CertFile, KeyFile: peer[0].KeyFile,
		Scope: control.Scope{Region: "us", CertificateSHA256: peer[1].Pin, AccountIDs: []int64{oldID, currentID}, MaximumSlots: 10, MaximumGrant: 1_000_000_000, MaximumLifetime: time.Hour}}}
	require.NoError(t, primary.prepareControl())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = primary.controlServer.Serve(tls.NewListener(primary.controlListener, primary.controlServer.TLSConfig))
	}()
	t.Cleanup(func() { require.NoError(t, primary.controlServer.Close()); <-done })
	endpoint := "https://" + primary.controlListener.Addr().String()
	stream := service.RegionalSchedulerRuntimeConfig{Mode: "subscriber", Policy: regional.Config{RegionID: "us", MaxSnapshotAgeSeconds: 60}, Keys: map[string][]byte{"fixture": make([]byte, 32)}, KeyID: "fixture",
		Listen: "127.0.0.1:0", Endpoint: endpoint, CAFile: peer[1].CAFile, CertFile: peer[1].CertFile, KeyFile: peer[1].KeyFile, TrustedServerCertSHA256: peer[0].Pin, TrustedClientCertSHA256: []string{peer[0].Pin}, IntervalSeconds: 1, LifetimeSeconds: 30}
	auth := stream
	auth.Kind, auth.AuthLookupKey, auth.StateFile = regional.SnapshotAuth, make([]byte, 32), "auth.snapshot"
	stream.StateFile = "scheduler.snapshot"
	old, current := slots.Resource{Kind: "account", ID: oldID}, slots.Resource{Kind: "account", ID: currentID}
	retired := RegionalSlotTarget{Resource: old, Capacity: 3}
	active := RegionalSlotTarget{Resource: current, Capacity: 1}
	rdb := testRedis(t)
	start := func(t *testing.T, schedule, auth service.RegionalSchedulerRuntimeConfig, targets ...RegionalSlotTarget) (*regionalConcurrencyCache, error) {
		dir := t.TempDir()
		write := func(name string, value any) string {
			file := filepath.Join(dir, name)
			data, err := json.Marshal(value)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(file, data, 0600))
			return file
		}
		rc := RegionalConcurrencyRuntimeConfig{Mode: "regional", Region: "us", Instance: "subscriber", Epoch: "fixture", Endpoint: endpoint, CAFile: peer[1].CAFile, CertFile: peer[1].CertFile, KeyFile: peer[1].KeyFile, ServerPin: peer[0].Pin, LifetimeSeconds: 60, Targets: targets}
		cfg := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway, RegionalSchedulerFile: write("scheduler.json", schedule), RegionalAuthFile: write("auth.json", auth), RegionalConcurrencyFile: write("capacity.json", rc)}}
		value, err := ProvideConcurrencyCache(rdb, cfg, localDB)
		if err != nil {
			return nil, err
		}
		c := value.(*regionalConcurrencyCache)
		t.Cleanup(c.brokerClient.Close)
		return c, nil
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
			ok, err := after.AllowUnlimitedAccount(ctx, id)
			require.NoError(t, err)
			require.False(t, ok)
			ok, err = after.AcquireLiveLease(ctx, id, 0, 1, 0, 2, 0, "stale-unlimited", false)
			require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
			require.False(t, ok)
		}
		ok, err := after.AllowUnlimitedAccount(ctx, unlimitedID)
		require.NoError(t, err)
		require.True(t, ok)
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
		n, err := primary.primary.Count(ctx, old)
		require.NoError(t, err)
		require.Equal(t, 6, n)
		for _, id := range []string{g.LeaseID, lost.LeaseID} {
			require.NoError(t, after.brokerClient.DrainSlots(ctx, id))
			require.NoError(t, after.local.Drain(ctx, id))
			receipt, err := after.local.Close(ctx, id)
			require.NoError(t, err)
			require.NoError(t, after.brokerClient.CloseSlots(ctx, receipt))
		}
		n, err = primary.primary.Count(ctx, old)
		require.NoError(t, err)
		require.Zero(t, n)
	})
}
