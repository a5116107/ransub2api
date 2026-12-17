//go:build integration

package repository

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/regional"
	"github.com/Wei-Shaw/sub2api/internal/regional/ledger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type regionalSaleFixture struct {
	db                          *sql.DB
	personal, team, agent, site *service.APIKey
	sellerID, siteID, accountID int64
}

func newRegionalSaleFixture(t *testing.T) regionalSaleFixture {
	t.Helper()
	ctx := t.Context()
	db, client := newBillingAuditDatabase(t)
	group := mustCreateGroup(t, client, &service.Group{Name: "regional-scoped-sale", Platform: service.PlatformOpenAI, RateMultiplier: 1})
	owner := mustCreateUser(t, client, &service.User{Balance: 10, Email: "regional-owner@example.invalid", PasswordHash: "unused"})
	personal := mustCreateApiKey(t, client, &service.APIKey{UserID: owner.ID, GroupID: &group.ID, Name: "personal"})

	// Same owner and selling group, different funding source. A team key must
	// never replace a disabled personal key in a regional snapshot.
	teamKey := &service.APIKey{UserID: owner.ID, GroupID: &group.ID, Key: "sk-regional-team"}
	err := db.QueryRowContext(ctx, `WITH team AS (
		INSERT INTO teams(name,owner_user_id) VALUES('regional-team',$1) RETURNING id
	) INSERT INTO api_keys(user_id,group_id,team_id,key,name,status)
		SELECT $1,$2,id,$3,'team','active' FROM team RETURNING id`, owner.ID, group.ID, teamKey.Key).Scan(&teamKey.ID)
	require.NoError(t, err)

	seller := mustCreateUser(t, client, &service.User{Email: "regional-seller@example.invalid", PasswordHash: "unused"})
	customer := mustCreateUser(t, client, &service.User{Balance: 10, Email: "regional-agent-customer@example.invalid", PasswordHash: "unused"})
	siteOwner := mustCreateUser(t, client, &service.User{Email: "regional-site-owner@example.invalid", PasswordHash: "unused"})
	siteCustomer := mustCreateUser(t, client, &service.User{Balance: 10, Email: "regional-site-customer@example.invalid", PasswordHash: "unused"})
	agentKey := mustCreateApiKey(t, client, &service.APIKey{UserID: customer.ID, GroupID: &group.ID, Key: "sk-regional-agent", Name: "agent", Status: service.StatusActive})
	siteKey := mustCreateApiKey(t, client, &service.APIKey{UserID: siteCustomer.ID, GroupID: &group.ID, Key: "sk-regional-site", Name: "site", Status: service.StatusActive})

	_, err = db.ExecContext(ctx, `INSERT INTO user_affiliates(user_id,aff_code,is_agent) VALUES($1,'regional-S',true)`, seller.ID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO user_affiliates(user_id,aff_code,is_agent,inviter_id) VALUES($1,'regional-C',false,$2)`, customer.ID, seller.ID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO agent_group_rates(agent_user_id,group_id,purchase_multiplier,sell_multiplier) VALUES($1,$2,.5,1)`, seller.ID, group.ID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES('agent_reseller_enabled','true') ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value")
	require.NoError(t, err)
	var siteID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name,status)
		VALUES($1,'regional-site','active') RETURNING id`, siteOwner.ID).Scan(&siteID))
	_, err = db.ExecContext(ctx, "UPDATE users SET subsite_id=$1 WHERE id=$2", siteID, siteCustomer.ID)
	require.NoError(t, err)

	account := mustCreateAccount(t, client, &service.Account{Name: "regional-sale", Type: service.AccountTypeAPIKey, Platform: service.PlatformOpenAI})
	_, err = db.ExecContext(ctx, "INSERT INTO account_groups(account_id,group_id) VALUES ($1,$2)", account.ID, group.ID)
	require.NoError(t, err)
	return regionalSaleFixture{db: db, personal: personal, team: teamKey, agent: agentKey, site: siteKey, sellerID: seller.ID, siteID: siteID, accountID: account.ID}
}

func TestRegionalAuthExcludesAgentAndSubsitePricedUsers(t *testing.T) {
	ctx := t.Context()
	f := newRegionalSaleFixture(t)
	db, personal, agentKey := f.db, f.personal, f.agent
	allowed := []int64{personal.UserID, agentKey.UserID, f.site.UserID}
	policy := regional.Config{RegionID: "sales", MaxSnapshotAgeSeconds: 60}
	authority := NewRegionalAuthAuthority(db)
	_, err := authority.Restore(ctx, policy.RegionID, true)
	require.NoError(t, err)
	lookup := bytes.Repeat([]byte{1}, 32)
	codec, err := regional.NewCodec(map[string][]byte{"test": bytes.Repeat([]byte{2}, 32)})
	require.NoError(t, err)
	validator := service.RegionalAuthValidator(allowed)
	origin, err := regional.OpenReplica(filepath.Join(t.TempDir(), "origin"), policy, regional.SnapshotAuth, codec, validator, true)
	require.NoError(t, err)
	server := httptest.NewTLSServer(origin.Handler())
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "replica")
	open := func(bootstrap bool) (*regional.Replica, *service.RegionalAuthReader) {
		t.Helper()
		target, err := regional.OpenReplica(path, policy, regional.SnapshotAuth, codec, validator, bootstrap)
		require.NoError(t, err)
		reader, err := service.NewRegionalAuthReader(target, lookup)
		require.NoError(t, err)
		return target, reader
	}
	target, reader := open(true)

	// Each change is committed before the next repeatable-read publication.
	// Check the same reader across replacements, including an empty assignment.
	check := func(want *service.APIKey) {
		t.Helper()
		snapshot, err := target.Current()
		require.NoError(t, err)
		var doc service.RegionalAuthDocument
		require.NoError(t, json.Unmarshal(snapshot.Payload, &doc))
		if want == nil {
			require.Empty(t, doc.Entries)
		} else {
			require.Len(t, doc.Entries, 1)
			require.Equal(t, want.ID, doc.Entries[0].Snapshot.APIKeyID)
		}
		for _, key := range []string{personal.Key, f.team.Key, agentKey.Key, f.site.Key} {
			got, err := reader.GetByKey(ctx, key)
			if want == nil || key != want.Key {
				require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
				continue
			}
			require.NoError(t, err)
			require.Equal(t, want.ID, got.ID)
			require.Equal(t, want.UserID, got.UserID)
			require.Equal(t, want.GroupID, got.GroupID)
			require.Nil(t, got.TeamID)
		}
	}
	publish := func(want *service.APIKey) {
		t.Helper()
		wire, err := authority.Publish(ctx, policy.RegionID, func(ctx context.Context, revision uint64, source service.RegionalAuthSource) ([]byte, error) {
			payload, err := service.ExportRegionalAuth(ctx, source, allowed, lookup)
			if err != nil {
				return nil, err
			}
			now := time.Now()
			return codec.Seal("test", regional.NewSnapshot(policy.RegionID, regional.SnapshotAuth, revision, now, now.Add(time.Minute), payload))
		})
		require.NoError(t, err)
		require.NoError(t, origin.Accept(ctx, wire))
		require.NoError(t, target.Pull(ctx, server.URL, server.Client().Transport))
		check(want)
	}
	publish(personal)
	_, err = db.ExecContext(ctx, "UPDATE api_keys SET status='disabled' WHERE id=$1", personal.ID)
	require.NoError(t, err)
	publish(nil)
	_, err = db.ExecContext(ctx, "UPDATE api_keys SET status='active' WHERE id=$1", personal.ID)
	require.NoError(t, err)
	publish(personal)
	_, err = db.ExecContext(ctx, "INSERT INTO personal_transfer_leases(id,user_id) VALUES('unsettled-sale',$1)", personal.UserID)
	require.NoError(t, err)
	publish(nil)
	target, reader = open(false)
	check(nil)

	// Moving the seller to a subsite stops main-site pricing for this customer.
	_, err = db.ExecContext(ctx, "UPDATE users SET subsite_id=$1 WHERE id=$2", f.siteID, f.sellerID)
	require.NoError(t, err)
	publish(agentKey)
}

func TestRegionalFundsPersonalScope(t *testing.T) {
	ctx := t.Context()
	f := newRegionalSaleFixture(t)
	primary, holds, verify := NewRegionalFundsAuthorities(f.db, func(context.Context, *sql.Tx) error { return nil })
	price := ledger.Price{Model: "regional-personal", Input: 1_000_000_000, Output: 2_000_000_000, MaxInput: 100, MaxOutput: 100}
	require.NoError(t, ledger.InstallPrice(ctx, f.db, price))
	makeRequest := func(key *service.APIKey, id string) (regional.Lease, ledger.Reservation) {
		l := regionalLedgerLease(t, "grant-"+id, key.UserID, 1_000_000_000)
		l.APIKeyID, l.AccountID, l.GroupID = key.ID, f.accountID, *key.GroupID
		r := regionalLedgerReservation(t, l, "req-"+id, l.Granted)
		r.LeaseID, r.RegionID = "", ""
		r.APIKeyID, r.AccountID, r.Model, r.PricingVersion = key.ID, f.accountID, price.Model, price.Version()
		return l, r
	}
	denied := func(name string, key *service.APIKey, want error) {
		t.Run(name, func(t *testing.T) {
			l, r := makeRequest(key, name)
			require.ErrorIs(t, primary.Issue(ctx, l), want)
			fresh, err := holds.Reserve(ctx, r)
			require.ErrorIs(t, err, want)
			require.False(t, fresh)
			var allocated bool
			require.NoError(t, f.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM regional_budget_allocations
                WHERE allocation_id IN ('grant:'||$1,'request:'||$2)) OR EXISTS(SELECT 1 FROM regional_quota_leases WHERE lease_id=$1)
                OR EXISTS(SELECT 1 FROM regional_primary_requests WHERE request_id=$2)`, l.LeaseID, r.RequestID).Scan(&allocated))
			require.False(t, allocated)
		})
	}
	denied("team", f.team, ledger.ErrConflict)
	denied("agent", f.agent, ledger.ErrConflict)
	denied("site", f.site, ledger.ErrConflict)
	_, err := f.db.ExecContext(ctx, `INSERT INTO billing_balance_pending(user_id,stripe,amount_usd,event_count)
        VALUES($1,0,9,1),($1,127,0.00000001,1)`, f.personal.UserID)
	require.NoError(t, err)
	denied("pending", f.personal, ledger.ErrExhausted)
	var total string
	require.NoError(t, f.db.QueryRowContext(ctx, "SELECT sum(balance)::text FROM users WHERE id IN ($1,$2,$3)", f.personal.UserID, f.agent.UserID, f.site.UserID).Scan(&total))
	require.Equal(t, "30.00000000", total)

	// Exactly the remaining 0.99999999 can be reserved. Its cancellation
	// refunds the request while the pending settlement remains unchanged.
	_, exact := makeRequest(f.personal, "exact")
	exact.Maximum -= 10
	fresh, err := holds.Reserve(ctx, exact)
	require.NoError(t, err)
	require.True(t, fresh)
	require.NoError(t, holds.CancelBeforeStart(ctx, exact.RequestID))
	var wallet, owed string
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT balance::text,(SELECT sum(amount_usd)::text FROM billing_balance_pending WHERE user_id=$1)
        FROM users WHERE id=$1`, f.personal.UserID).Scan(&wallet, &owed))
	require.Equal(t, "10.00000000", wallet)
	require.Equal(t, "9.00000001", owed)

	// After the seller leaves the main site the same customer pays personal prices.
	edge := newRegionalSaleFixture(t)
	require.Equal(t, []int64{f.agent.ID, f.agent.UserID, f.accountID, *f.agent.GroupID}, []int64{edge.agent.ID, edge.agent.UserID, edge.accountID, *edge.agent.GroupID})
	for _, db := range []*sql.DB{f.db, edge.db} {
		_, err = db.ExecContext(ctx, "UPDATE users SET subsite_id=$1 WHERE id=$2", f.siteID, f.sellerID)
		require.NoError(t, err)
	}
	require.NoError(t, ledger.InstallPrice(ctx, edge.db, price))
	l, r := makeRequest(f.agent, "accepted")
	client := regionalSettlementClient(t, primary, verify, l, l.APIKeyID, l.AccountID)
	require.NoError(t, client.IssueQuota(ctx, l))
	local := &ledger.Local{DB: edge.db, Region: l.RegionID, ValidateAdmission: VerifyRegionalSalePolicy}
	require.NoError(t, local.Install(ctx, l))
	r.RegionID, r.LeaseID = l.RegionID, l.LeaseID
	r.Maximum = l.Granted / 2
	fresh, err = local.Reserve(ctx, r)
	require.NoError(t, err)
	require.True(t, fresh)
	require.NoError(t, local.Start(ctx, r.RequestID))
	waiting := r
	waiting.RequestID = "req-waiting"
	fresh, err = local.Reserve(ctx, waiting)
	require.NoError(t, err)
	require.True(t, fresh)
	for _, db := range []*sql.DB{f.db, edge.db} {
		_, err = db.ExecContext(ctx, "INSERT INTO personal_transfer_leases(id,user_id) VALUES('unsettled',$1)", f.agent.UserID)
		require.NoError(t, err)
	}
	denied("unsettled", f.agent, ledger.ErrConflict)
	require.ErrorIs(t, local.Start(ctx, waiting.RequestID), ledger.ErrStartRejected)
	require.NoError(t, local.CancelBeforeStart(ctx, waiting.RequestID))
	waiting.RequestID = "req-late"
	_, err = local.Reserve(ctx, waiting)
	require.ErrorIs(t, err, ledger.ErrConflict)

	// A changed admission policy must not strand a dispatched request or
	// invalidate a retry of the original grant after acknowledgement loss.
	require.NoError(t, client.IssueQuota(ctx, l))
	charge, err := price.Charge(10, 5, 0, 0)
	require.NoError(t, err)
	require.NoError(t, local.Complete(ctx, regionalLedgerEvent(r, charge)))
	pending, err := local.Pending(ctx, 10)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	// Commit remotely, lose the local acknowledgement, then let the real
	// outbox worker deliver the persisted event again over mutual TLS.
	require.NoError(t, client.Settle(ctx, pending[0]))
	workerCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- local.RunOutbox(workerCtx, client, time.Second) }()
	drained := assert.Eventually(t, func() bool {
		left, err := local.Pending(workerCtx, 10)
		return err == nil && len(left) == 0
	}, 5*time.Second, 25*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-stopped, context.Canceled)
	require.True(t, drained)
	require.NoError(t, local.Drain(ctx, l.LeaseID))
	receipt, err := local.Close(ctx, l.LeaseID)
	require.NoError(t, err)
	require.Equal(t, charge, receipt.Spent)
	require.NoError(t, client.CloseQuota(ctx, receipt))
	require.NoError(t, client.CloseQuota(ctx, receipt))
	var balance string
	var count int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT balance::text,(SELECT count(*) FROM usage_logs
        WHERE request_id=$2 AND api_key_id=$3 AND account_id=$4 AND group_id=$5) FROM users WHERE id=$1`, l.UserID, r.RequestID, l.APIKeyID, l.AccountID, l.GroupID).Scan(&balance, &count))
	require.Equal(t, "9.99998000", balance)
	require.Equal(t, 1, count)
	t.Logf("two databases, mTLS outbox replay drained, balance=%s canonical=%d spent_nano=%d", balance, count, receipt.Spent)
}
