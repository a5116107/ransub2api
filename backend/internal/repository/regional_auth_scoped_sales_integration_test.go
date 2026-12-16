//go:build integration

package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/regional"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestRegionalAuthExcludesAgentAndSubsitePricedUsers(t *testing.T) {
	ctx := t.Context()
	db, client := newBillingAuditDatabase(t)
	group := mustCreateGroup(t, client, &service.Group{Name: "regional-scoped-sale", Platform: service.PlatformOpenAI})
	owner := mustCreateUser(t, client, &service.User{Email: "regional-owner@example.invalid", PasswordHash: "unused"})
	personal := mustCreateApiKey(t, client, &service.APIKey{UserID: owner.ID, GroupID: &group.ID, Name: "personal"})

	// Same owner and selling group, different funding source. A team key must
	// never replace a disabled personal key in a regional snapshot.
	const teamKey = "sk-regional-team"
	_, err := db.ExecContext(ctx, `WITH team AS (
		INSERT INTO teams(name,owner_user_id) VALUES('regional-team',$1) RETURNING id
	) INSERT INTO api_keys(user_id,group_id,team_id,key,name,status)
		SELECT $1,$2,id,$3,'team','active' FROM team`, owner.ID, group.ID, teamKey)
	require.NoError(t, err)

	seller := mustCreateUser(t, client, &service.User{Email: "regional-seller@example.invalid", PasswordHash: "unused"})
	customer := mustCreateUser(t, client, &service.User{Email: "regional-agent-customer@example.invalid", PasswordHash: "unused"})
	siteOwner := mustCreateUser(t, client, &service.User{Email: "regional-site-owner@example.invalid", PasswordHash: "unused"})
	siteCustomer := mustCreateUser(t, client, &service.User{Email: "regional-site-customer@example.invalid", PasswordHash: "unused"})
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

	allowed := []int64{owner.ID, customer.ID, siteCustomer.ID}
	policy := regional.Config{RegionID: "sales", MaxSnapshotAgeSeconds: 60}
	authority := NewRegionalAuthAuthority(db)
	_, err = authority.Restore(ctx, policy.RegionID, true)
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
		for _, key := range []string{personal.Key, teamKey, agentKey.Key, siteKey.Key} {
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
	_, err = db.ExecContext(ctx, "INSERT INTO personal_transfer_leases(id,user_id) VALUES('unsettled-sale',$1)", owner.ID)
	require.NoError(t, err)
	publish(nil)
	target, reader = open(false)
	check(nil)

	// Moving the seller to a subsite stops main-site pricing for this customer.
	_, err = db.ExecContext(ctx, "UPDATE users SET subsite_id=$1 WHERE id=$2", siteID, seller.ID)
	require.NoError(t, err)
	publish(agentKey)
}
