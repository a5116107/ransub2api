//go:build integration

package repository

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/regional"
	"github.com/Wei-Shaw/sub2api/internal/regional/control"
	"github.com/Wei-Shaw/sub2api/internal/regional/ledger"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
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
