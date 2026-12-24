//go:build integration

package repository_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestTeamKeyHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	users := repository.NewUserRepository(f.Client, f.DB)
	keys := repository.NewAPIKeyRepository(f.Client, f.DB)
	groups := repository.NewGroupRepository(f.Client, f.DB)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.APIKeyAuth.L2TTLSeconds = 30
	cache := repository.NewAPIKeyCache(f.Redis)
	auth := service.NewAPIKeyService(keys, users, groups, nil, nil, cache, cfg)
	billing := service.NewBillingCacheService(repository.NewBillingCache(f.Redis), users, nil, keys, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	g := &service.Group{Name: "team-key", Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, groups.Create(ctx, g))
	memberID := f.newUser("team-key-member@fixture.example")
	adminID := f.newUser("team-key-admin@fixture.example")
	pwd := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(pwd), bcrypt.MinCost)
	require.NoError(t, err)
	f.exec(`UPDATE users SET password_hash=$1 WHERE id IN ($2,$3,$4)`, string(hash), f.UserID, memberID, adminID)
	f.exec(`UPDATE teams SET allow_member_key_creation=true WHERE id=$1`, f.TeamID)
	f.exec(`INSERT INTO team_members(team_id,user_id,role) VALUES($1,$2,'member'),($1,$3,'admin')`, f.TeamID, memberID, adminID)
	owner, member, admin := f.token(f.UserID), f.token(memberID), f.token(adminID)
	path := fmt.Sprintf("/%d/api-keys", f.TeamID)
	f.call("", "GET", path, "", 401)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	f.call(owner, "GET", path, "", 403)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	f.call(f.token(f.newUser("team-key-outsider@fixture.example")), "GET", path, "", 404)
	require.Contains(t, f.call(member, "GET", path, "", 200), `"items":[]`)
	f.call(member, "POST", path, `{"name":"check"}`, 401)
	create := func(extra string, want int) string {
		t.Helper()
		return f.call(member, "POST", path, fmt.Sprintf(`{"name":"member-key","group_id":%d,"verification":{"password":%q}%s}`, g.ID, pwd, extra), want)
	}
	for _, extra := range []string{`,"team_id":1`, `,"custom_key":"x"`, `,"group_ids":[123,456]`, `,"expires_in_days":-1`, `,"ip_blacklist":["bad"]`, `,"quota":1e-500`, `,"rate_limit_1d":0.000000001`, `,"rate_limit_5h":-1`, `,"rate_limit_7d":999999999.00000001`} {
		create(extra, 400)
	}
	f.exec(`UPDATE groups SET subscription_type='subscription' WHERE id=$1`, g.ID)
	create("", 403)
	f.exec(`UPDATE groups SET subscription_type='standard',is_exclusive=true WHERE id=$1`, g.ID)
	create("", 403)
	f.exec(`UPDATE groups SET is_exclusive=false WHERE id=$1`, g.ID)
	restricted := &service.Group{Name: "policy-only", Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, groups.Create(ctx, restricted))
	policy := func(id int64) {
		t.Helper()
		f.call(owner, "PATCH", fmt.Sprintf("/%d/members/%d", f.TeamID, memberID), fmt.Sprintf(`{"allowed_group_ids":[%d]}`, id), 200)
	}
	policy(restricted.ID)
	create("", 403)
	policy(g.ID)
	seller := f.newUser("team-key-seller@fixture.example")
	f.exec(`INSERT INTO user_affiliates(user_id,aff_code,is_agent,inviter_id) VALUES($1,'TSELLER',true,NULL),($2,'TBUYER',false,$1)`, seller, memberID)
	f.exec(`INSERT INTO agent_group_rates(agent_user_id,group_id,purchase_multiplier,sell_multiplier) VALUES($1,$2,.5,2)`, seller, g.ID)
	require.NoError(t, settings.Set(ctx, "agent_reseller_enabled", "true"))
	create("", 403)
	f.exec(`WITH site AS (INSERT INTO subsites(owner_user_id,site_name,status) VALUES($1,'team-key-site','active') RETURNING id)
        UPDATE users SET subsite_id=site.id FROM site WHERE users.id=$2`, adminID, seller)
	decode := func(body string) dto.APIKey {
		t.Helper()
		var v struct {
			Data dto.APIKey `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &v))
		return v.Data
	}
	// Match the workspace request: a top-level password and exact decimal strings.
	item := decode(f.call(member, "POST", path, fmt.Sprintf(`{"name":"R&D","group_id":%d,"password":%q,"quota":"3.00000001","rate_limit_5h":"1","rate_limit_1d":"2","rate_limit_7d":"3","concurrency_limit":2,"expires_in_days":1,"ip_whitelist":["127.0.0.1"]}`, g.ID, pwd), 201))
	require.Equal(t, "R&amp;D", item.Name)
	require.Equal(t, 2, item.ConcurrencyLimit)
	require.Equal(t, &f.TeamID, item.TeamID)
	require.Equal(t, memberID, item.UserID)
	require.Equal(t, 3.00000001, item.Quota)
	require.Equal(t, float64(1), item.RateLimit5h)
	require.NotNil(t, item.ExpiresAt)
	require.True(t, len(item.Key) == 67 && strings.HasPrefix(item.Key, "tk_"))
	target := fmt.Sprintf("%s/%d", path, item.ID)
	var digest string
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT key FROM api_keys WHERE id=$1`, item.ID).Scan(&digest))
	require.True(t, digest == fmt.Sprintf("tkh_%x", sha256.Sum256([]byte("sub2api:team:v1:"+item.Key))))
	for _, who := range []string{owner, admin, member} {
		body := f.call(who, "GET", path, "", 200)
		require.False(t, strings.Contains(body, item.Key) || strings.Contains(body, digest) || strings.Contains(body, "sk-fixture") || strings.Contains(body, "fixture.example"))
		var v struct {
			Data struct {
				Items []dto.APIKey
				Total int
				Page  int
				Size  int `json:"page_size"`
				Pages int
			}
		}
		require.NoError(t, json.Unmarshal([]byte(body), &v))
		count := 2
		if who == member {
			count = 1
		}
		require.Equal(t, count, v.Data.Total)
		require.Equal(t, count, v.Data.Size)
		require.Equal(t, 1, v.Data.Page)
		require.Equal(t, 1, v.Data.Pages)
		require.Equal(t, item.ID, v.Data.Items[0].ID)
		require.Nil(t, v.Data.Items[0].User)
		require.Nil(t, v.Data.Items[0].LastUsedIP)
	}
	other := fmt.Sprintf("%s/%d", path, f.KeyID)
	f.call(member, "PUT", other, `{"name":"other"}`, 404)
	f.call(member, "DELETE", other, "", 404)
	var personal, foreign int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO api_keys(user_id,key,name) VALUES($1,'personal-only-key-fixture','personal') RETURNING id`, memberID).Scan(&personal))
	require.NoError(t, f.DB.QueryRowContext(ctx, `WITH other AS (INSERT INTO teams(name,owner_user_id) VALUES('other',$1) RETURNING id)
        INSERT INTO api_keys(user_id,key,name,team_id) SELECT $1,'foreign-team-fixture','other',id FROM other RETURNING id`, memberID).Scan(&foreign))
	for _, otherID := range []int64{personal, foreign} {
		ref := fmt.Sprintf("%s/%d", path, otherID)
		f.call(owner, "PUT", ref, `{"status":"disabled"}`, 404)
		f.call(admin, "DELETE", ref, "", 404)
	}
	// A personal group migration leaves the team sale group untouched.
	replacement := &service.Group{Name: "replacement", Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, groups.Create(ctx, replacement))
	f.exec(`UPDATE api_keys SET group_id=$1 WHERE id=$2`, g.ID, personal)
	moved, err := keys.UpdateGroupIDByUserAndGroup(ctx, memberID, g.ID, replacement.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), moved)
	teamKey, err := keys.GetByID(ctx, item.ID)
	require.NoError(t, err)
	require.Equal(t, &g.ID, teamKey.GroupID)
	require.True(t, teamKey.Key == "")
	// Publish the same account with personal and team keys together.
	authority := repository.NewRegionalAuthAuthority(f.DB)
	region := uuid.NewString()
	_, err = authority.Restore(ctx, region, true)
	require.NoError(t, err)
	_, err = authority.Publish(ctx, region, func(ctx context.Context, _ uint64, source service.RegionalAuthSource) ([]byte, error) {
		rows, err := source.ListRegionalAuth(ctx, []int64{memberID})
		if err != nil {
			return nil, err
		}
		require.Len(t, rows, 1)
		require.Equal(t, personal, rows[0].APIKey.ID)
		require.Equal(t, &replacement.ID, rows[0].APIKey.GroupID)
		return service.ExportRegionalAuth(ctx, source, []int64{memberID}, make([]byte, 32))
	})
	require.NoError(t, err)
	found, err := auth.SearchAPIKeys(ctx, memberID, "", 20)
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.Equal(t, personal, found[0].ID)
	owned, err := auth.VerifyOwnership(ctx, memberID, []int64{item.ID, personal, foreign})
	require.NoError(t, err)
	require.Equal(t, []int64{personal}, owned)
	require.ErrorIs(t, auth.Delete(ctx, item.ID, memberID), service.ErrInsufficientPerms)
	_, err = auth.Update(ctx, item.ID, memberID, service.UpdateAPIKeyRequest{})
	require.ErrorIs(t, err, service.ErrInsufficientPerms)
	require.Error(t, auth.ValidateCustomKey(item.Key))
	require.Error(t, auth.ValidateCustomKey(digest))
	require.NoError(t, auth.ValidateCustomKey("tk_personal-custom-fixture"))
	oldKey, err := auth.GetByKey(ctx, item.Key)
	require.NoError(t, err)
	require.Equal(t, item.ID, oldKey.ID)
	require.Equal(t, []string{"127.0.0.1"}, oldKey.IPWhitelist)
	_, err = cache.GetAuthCache(ctx, fmt.Sprintf("%x", sha256.Sum256([]byte(item.Key))))
	require.ErrorIs(t, err, redis.Nil)
	rejected := func(raw string) {
		t.Helper()
		_, err := auth.GetByKey(ctx, raw)
		require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
		_, err = auth.GetByKeyUncached(ctx, raw)
		require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	}
	rejected(digest)
	f.exec(`UPDATE teams SET allow_member_key_creation=false WHERE id=$1`, f.TeamID)
	f.call(member, "GET", path, "", 200)
	create("", 403)
	f.call(member, "PUT", target, `{"status":"disabled"}`, 403)
	f.call(member, "DELETE", target, "", 403)
	for _, body := range []string{`{}`, `{"quota":1e-500}`, `{"rate_limit_7d":0.000000001}`, `{"group_ids":[]}`, `{"group_id":-2}`, `{"user_id":1}`, `{"status":"fake"}`} {
		f.call(admin, "PUT", target, body, 400)
	}
	f.exec(`UPDATE api_keys SET quota_used=0.5,usage_5h=.25,window_5h_start=now() WHERE id=$1`, item.ID)
	updated := decode(f.call(admin, "PUT", target, `{"status":"disabled","quota":5,"rate_limit_1d":"4.00000000","ip_whitelist":[]}`, 200))
	require.Empty(t, updated.IPWhitelist)
	require.Equal(t, &g.ID, updated.GroupID)
	require.True(t, updated.Key == "")
	require.Equal(t, .5, updated.QuotaUsed)
	require.Equal(t, .25, updated.Usage5h)
	require.Equal(t, 4.0, updated.RateLimit1d)
	require.Equal(t, 3.0, updated.RateLimit7d)
	rejected(item.Key)
	f.exec(`UPDATE team_members SET status='suspended' WHERE user_id=$1`, memberID)
	f.call(member, "GET", path, "", 404)
	f.call(admin, "PUT", target, `{"status":"active"}`, 403)
	f.exec(`UPDATE team_members SET status='active' WHERE user_id=$1`, memberID)
	policy(restricted.ID)
	f.call(admin, "PUT", target, `{"status":"active"}`, 403)
	policy(g.ID)
	updated = decode(f.call(admin, "PUT", target, `{"status":"active","reset_quota":true,"reset_rate_limit_usage":true}`, 200))
	require.Zero(t, updated.QuotaUsed)
	require.Zero(t, updated.Usage5h)
	f.call(owner, "PUT", target, `{"regenerate_key":true}`, 401)
	rotate := fmt.Sprintf(`{"name":"rotated","regenerate_key":true,"verification":{"password":%q}}`, pwd)
	policy(restricted.ID)
	f.call(owner, "PUT", target, rotate, 403)
	policy(g.ID)
	f.exec(`CREATE FUNCTION reject_rotation() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture'; END; $$;
        CREATE TRIGGER reject_rotation BEFORE UPDATE OF key ON api_keys FOR EACH ROW EXECUTE FUNCTION reject_rotation()`)
	f.call(owner, "PUT", target, rotate, 500)
	f.exec(`DROP TRIGGER reject_rotation ON api_keys; DROP FUNCTION reject_rotation()`)
	oldKey, err = auth.GetByKeyUncached(ctx, item.Key)
	require.NoError(t, err)
	require.Equal(t, item.Name, oldKey.Name)
	price, err := billing.WithTeamUsagePricing(ctx, oldKey)
	require.NoError(t, err)
	_, release, err := billing.ReserveTeamUsageFunds(price, oldKey, .01)
	require.NoError(t, err)
	rotated := decode(f.call(owner, "PUT", target, rotate, 200))
	require.True(t, len(rotated.Key) == 67 && rotated.Key != item.Key)
	rejected(item.Key)
	_, _, err = billing.ReserveTeamUsageFunds(price, oldKey, .01)
	require.ErrorIs(t, err, service.ErrTeamFundingForbidden)
	f.call(owner, "DELETE", target, "", 409)
	release()
	fresh, err := auth.GetByKey(ctx, rotated.Key)
	require.NoError(t, err)
	require.Equal(t, item.ID, fresh.ID)
	require.Equal(t, "rotated", fresh.Name)
	_, release, err = billing.ReserveTeamUsageFunds(price, fresh, .01)
	require.NoError(t, err)
	release()
	f.exec(`UPDATE teams SET status='disabled' WHERE id=$1`, f.TeamID)
	f.call(owner, "GET", path, "", 403)
	rejected(rotated.Key)
	f.exec(`UPDATE teams SET status='active' WHERE id=$1`, f.TeamID)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	rejected(rotated.Key)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	require.Contains(t, f.call(admin, "DELETE", target, "", 200), `"deleted":true`)
	f.call(owner, "DELETE", target, "", 404)
	rejected(rotated.Key)
	require.Contains(t, f.call(member, "GET", path, "", 200), `"items":[]`)
	_, err = auth.GetByKey(ctx, "personal-only-key-fixture")
	require.NoError(t, err)
}

func TestTeamKeyCapacity(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	g := &service.Group{Name: "capacity", Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, repository.NewGroupRepository(f.Client, f.DB).Create(ctx, g))
	f.exec(`UPDATE teams SET max_api_keys=2 WHERE id=$1`, f.TeamID)
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, f.UserID)
	require.NoError(t, err)
	req := service.CreateAPIKeyRequest{Name: "last-slot", GroupIDs: []int64{g.ID}}
	stale := *actor
	stale.PasswordHash = "changed"
	_, err = f.teams.CreateTeamKey(ctx, &stale, f.TeamID, req)
	require.ErrorIs(t, err, service.ErrTeamForbidden)
	results := make(chan error, 6)
	start := make(chan struct{})
	for range cap(results) {
		go func() { <-start; _, err := f.teams.CreateTeamKey(ctx, actor, f.TeamID, req); results <- err }()
	}
	close(start)
	wins := 0
	for range cap(results) {
		err := <-results
		if err == nil {
			wins++
		} else if !errors.Is(err, service.ErrAPIKeyCountExceeded) {
			t.Errorf("unexpected capacity result: %v", err)
		}
	}
	require.Equal(t, 1, wins)
	rows, err := f.teams.ListTeamKeys(ctx, actor.ID, f.TeamID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	_, err = f.teams.DeleteTeamKey(ctx, actor.ID, f.TeamID, rows[0].ID)
	require.NoError(t, err)
	_, err = f.teams.CreateTeamKey(ctx, actor, f.TeamID, req)
	require.NoError(t, err)
}

func TestPersonalKeyHTTPExcludesAppAndTeamBindings(t *testing.T) {
	f := newTeamHTTPFixture(t)
	token := f.token(f.UserID)
	create := func(name, key string, team any) string {
		t.Helper()
		var id int64
		require.NoError(t, f.DB.QueryRowContext(t.Context(), `INSERT INTO api_keys(user_id,key,name,team_id,status) VALUES($1,$2,$3,$4,'active') RETURNING id`, f.UserID, key, name, team).Scan(&id))
		return fmt.Sprintf("/%d", id)
	}
	ordinary := create("personal-visible", "app-personal", nil)
	managed := create("managed-hidden", "app:owned", nil)
	team := create("team-hidden", "tkh_"+strings.Repeat("a", 64), f.TeamID)
	list := f.keyCall(token, "GET", "", "", 200)
	require.Contains(t, list, "personal-visible")
	require.NotContains(t, list, "managed-hidden")
	require.NotContains(t, list, "team-hidden")
	for _, path := range []string{managed, team} {
		f.keyCall(token, "GET", path, "", 404)
		f.keyCall(token, "PUT", path, `{"name":"changed"}`, 403)
		f.keyCall(token, "DELETE", path, "", 403)
	}
	f.keyCall(token, "PUT", ordinary, `{"name":"personal-updated"}`, 200)
	require.Contains(t, f.keyCall(token, "GET", ordinary, "", 200), "personal-updated")
	var count int
	require.NoError(t, f.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM api_keys WHERE user_id=$1 AND name IN ('managed-hidden','team-hidden') AND deleted_at IS NULL`, f.UserID).Scan(&count))
	require.Equal(t, 2, count)
}
