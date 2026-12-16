//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestRegionalAuthExcludesAgentAndSubsitePricedUsers(t *testing.T) {
	ctx := t.Context()
	ledger, ordinary, _, client := durableBillingFixture(t)
	db := ledger.db
	group := mustCreateGroup(t, client, &service.Group{Name: "regional-scoped-sale", Platform: service.PlatformOpenAI})
	_, err := db.ExecContext(ctx, "UPDATE api_keys SET group_id=$1 WHERE id=$2", group.ID, ordinary.APIKeyID)
	require.NoError(t, err)

	seller := mustCreateUser(t, client, &service.User{Email: "regional-seller@example.invalid", PasswordHash: "unused"})
	customer := mustCreateUser(t, client, &service.User{Email: "regional-agent-customer@example.invalid", PasswordHash: "unused"})
	siteOwner := mustCreateUser(t, client, &service.User{Email: "regional-site-owner@example.invalid", PasswordHash: "unused"})
	siteCustomer := mustCreateUser(t, client, &service.User{Email: "regional-site-customer@example.invalid", PasswordHash: "unused"})
	mustCreateApiKey(t, client, &service.APIKey{UserID: customer.ID, GroupID: &group.ID, Key: "sk-regional-agent", Name: "agent", Status: service.StatusActive})
	mustCreateApiKey(t, client, &service.APIKey{UserID: siteCustomer.ID, GroupID: &group.ID, Key: "sk-regional-site", Name: "site", Status: service.StatusActive})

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

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	source := &regionalAuthSource{client: client, sql: tx}
	records, err := source.ListRegionalAuth(ctx, []int64{ordinary.UserID, customer.ID, siteCustomer.ID})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, ordinary.UserID, records[0].APIKey.UserID)
	_, err = tx.ExecContext(ctx, "INSERT INTO personal_transfer_leases(id,user_id) VALUES('unsettled-sale',$1)", ordinary.UserID)
	require.NoError(t, err)
	records, err = source.ListRegionalAuth(ctx, []int64{ordinary.UserID, customer.ID, siteCustomer.ID})
	require.NoError(t, err)
	require.Empty(t, records, "a pending wallet fence must not escape through a regional snapshot")
	_, err = tx.ExecContext(ctx, "UPDATE users SET subsite_id=$1 WHERE id=$2", siteID, seller.ID)
	require.NoError(t, err)
	records, err = source.ListRegionalAuth(ctx, []int64{ordinary.UserID, customer.ID, siteCustomer.ID})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, customer.ID, records[0].APIKey.UserID, "former seller no longer sets the main-site price")
}
