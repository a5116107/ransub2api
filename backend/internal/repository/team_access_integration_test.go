//go:build integration

package repository_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestTeamAccessHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	uid, aid, peer := f.newUser("applicant@example.invalid"), f.newUser("reviewer@example.invalid"), f.newUser("peer@example.invalid")
	pwd := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(pwd), bcrypt.MinCost)
	require.NoError(t, err)
	f.exec(`UPDATE users SET password_hash=$1 WHERE id IN ($2,$3)`, string(hash), uid, aid)
	f.exec(`UPDATE teams SET allow_member_key_creation=false WHERE id=$1`, f.TeamID)
	f.exec(`INSERT INTO team_members(team_id,user_id,role,quota_period,quota_limit,quota_used,quota_month_start) VALUES
 ($1,$2,'member','monthly',10,8,team_current_month()),($1,$3,'admin','monthly',12,0,team_current_month()),($1,$4,'member','lifetime',0,0,DEFAULT)`, f.TeamID, uid, aid, peer)
	group := &service.Group{Name: "access", Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, repository.NewGroupRepository(f.Client, f.DB).Create(ctx, group))
	owner, admin, member, other := f.token(f.UserID), f.token(aid), f.token(uid), f.token(peer)
	team := fmt.Sprintf("/%d", f.TeamID)
	path := team + "/requests"
	list := func(who string) service.TeamAccessPage {
		t.Helper()
		var res struct {
			Data service.TeamAccessPage `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(f.call(who, "GET", path, "", 200)), &res))
		return res.Data
	}
	create := func(who, body string) int64 {
		t.Helper()
		var res struct {
			Data struct {
				ID int64 `json:"id"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(f.call(who, "POST", path, body, 201)), &res))
		require.Positive(t, res.Data.ID)
		return res.Data.ID
	}
	decide := func(who string, id int64, action, note string, status int) {
		t.Helper()
		f.call(who, "POST", fmt.Sprintf("%s/%d/decision", path, id), fmt.Sprintf(`{"action":%q,"note":%q}`, action, note), status)
	}
	key := fmt.Sprintf(`{"kind":"key","key_name":"fixed","group_id":%d,"reason":"restricted reason"}`, group.ID)
	const quota = `{"kind":"quota","requested_quota":"999999999.00000001","reason":"capacity"}`
	f.call("", "GET", path, "", 401)
	f.call(member, "GET", path, "", 403)
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	f.call(owner, "POST", path, quota, 403)
	f.call(other, "POST", path, quota, 400)
	f.call(admin, "POST", path, key, 403)
	for _, v := range []string{"10", "10.000000001", "1000000001", "1e-9"} {
		f.call(member, "POST", path, strings.Replace(quota, "999999999.00000001", v, 1), 400)
	}
	for _, suffix := range []string{"activity", "attention"} {
		f.call(member, "GET", team+"/"+suffix, "", 403)
	}
	require.Contains(t, f.call(admin, "GET", team+"/attention", "", 200), fmt.Sprintf(`"user_id":%d`, uid))
	first := create(member, quota)
	f.call(member, "POST", path, quota, 409)
	second := create(admin, quota)
	require.EqualValues(t, 2, list(owner).PendingReview)
	require.EqualValues(t, 1, list(admin).PendingReview)
	require.EqualValues(t, 1, list(admin).MyPending)
	require.Zero(t, list(other).Total)
	decide(admin, second, "approve", "", 403)
	decide(member, first, "approve", "", 403)
	decide(admin, first, "cancel", "", 403)
	decide(owner, second, "reject", " ", 400)
	decide(owner, second, "reject", "declined", 200)
	require.Equal(t, first, list(admin).Items[0].ID)
	require.Equal(t, "declined", list(admin).Items[1].ReviewNote)
	f.exec(`ALTER TABLE team_activity ADD CONSTRAINT fail_activity CHECK(action <> 'request_approved')`)
	decide(admin, first, "approve", "", 500)
	require.EqualValues(t, 1, list(member).MyPending)
	f.exec(`ALTER TABLE team_activity DROP CONSTRAINT fail_activity`)
	decide(admin, first, "approve", "internal note", 200)
	decide(owner, first, "approve", "", 409)
	var ok bool
	require.NoError(t, f.DB.QueryRow(`SELECT quota_period='monthly' AND quota_limit=999999999.00000001 AND quota_used=8 FROM team_members WHERE team_id=$1 AND user_id=$2`, f.TeamID, uid).Scan(&ok))
	require.True(t, ok)
	require.Equal(t, "999999999.00000001", list(member).Items[0].RequestedQuota.String())
	f.exec(`UPDATE team_members SET quota_used=900000000.00000001 WHERE user_id=$1`, uid)
	attention := f.call(admin, "GET", team+"/attention", "", 200)
	require.Contains(t, attention, `"used":"900000000.00000001"`)
	require.Contains(t, attention, `"limit":"999999999.00000001"`)
	f.exec(`UPDATE team_members SET quota_used=8 WHERE user_id=$1`, uid)
	ref := create(member, strings.Replace(quota, "999999999.00000001", "1000000000", 1))
	f.exec(`UPDATE team_members SET quota_limit=10 WHERE user_id=$1`, uid)
	decide(owner, ref, "approve", "", 409)
	require.Equal(t, "cancelled", list(member).Items[0].Status)
	ref = create(member, key)
	f.exec(`UPDATE team_access_requests SET expires_at=now()-interval '1 minute' WHERE id=$1`, ref)
	require.Equal(t, "expired", list(member).Items[0].Status)
	decide(owner, ref, "approve", "", 409)
	ref = create(member, key)
	decide(admin, ref, "approve", "", 200)
	require.EqualValues(t, 1, list(member).ReadyToClaim)
	proof := fmt.Sprintf(`{"password":%q}`, pwd)
	claim := fmt.Sprintf("%s/%d/claim", path, ref)
	f.call(member, "POST", claim, `{}`, 401)
	f.call(admin, "POST", claim, proof, 409)
	f.call(member, "POST", claim, fmt.Sprintf(`{"password":%q,"name":"changed"}`, pwd), 400)
	f.call(member, "POST", team+"/api-keys", fmt.Sprintf(`{"password":%q,"group_id":%d,"name":"direct"}`, pwd, group.ID), 403)
	f.exec(`UPDATE teams SET max_api_keys=1 WHERE id=$1`, f.TeamID)
	f.call(member, "POST", claim, proof, 403)
	f.exec(`UPDATE teams SET max_api_keys=50 WHERE id=$1`, f.TeamID)
	f.exec(`UPDATE users SET restrict_public_groups=true WHERE id=$1`, uid)
	f.call(member, "POST", claim, proof, 403)
	f.exec(`UPDATE users SET restrict_public_groups=false WHERE id=$1`, uid)
	f.exec(`ALTER TABLE team_activity ADD CONSTRAINT fail_claim CHECK(action <> 'key_claimed')`)
	f.call(member, "POST", claim, proof, 500)
	f.exec(`ALTER TABLE team_activity DROP CONSTRAINT fail_claim`)
	require.EqualValues(t, 1, list(member).ReadyToClaim)
	var res struct {
		Data struct {
			ID        int64
			Name, Key string
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(f.call(member, "POST", claim, proof, 201)), &res))
	require.Equal(t, "fixed", res.Data.Name)
	require.True(t, strings.HasPrefix(res.Data.Key, "tk_"))
	f.call(member, "POST", claim, proof, 409)
	require.NoError(t, f.DB.QueryRow(`SELECT count(*)=1 AND bool_and(k.id=$3 AND k.group_id=$4 AND k.key<>$5 AND r.status='claimed') FROM api_keys k LEFT JOIN team_access_requests r ON k.id=r.key_id WHERE k.team_id=$1 AND k.user_id=$2`, f.TeamID, uid, res.Data.ID, group.ID, res.Data.Key).Scan(&ok))
	require.True(t, ok)
	activity := f.call(owner, "GET", team+"/activity", "", 200)
	require.Contains(t, activity, `"action":"key_claimed"`)
	require.Contains(t, activity, "999999999.00000001")
	for _, secret := range []string{pwd, res.Data.Key, "restricted reason", "internal note", "fixed"} {
		require.False(t, strings.Contains(activity, secret))
	}
	// The team lock serializes two claims, and also a claim against cancellation.
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, uid)
	require.NoError(t, err)
	for _, cancel := range []bool{false, true} {
		id := create(member, key)
		decide(owner, id, "approve", "", 200)
		done := make(chan error, 2)
		for i := 0; i < 2; i++ {
			go func() {
				if cancel && i == 1 {
					done <- f.teams.DecideAccess(ctx, uid, f.TeamID, id, "cancel", "")
					return
				}
				_, err := f.teams.ClaimTeamKey(ctx, actor, f.TeamID, id)
				done <- err
			}()
		}
		a, b := <-done, <-done
		if a != nil {
			a, b = b, a
		}
		require.NoError(t, a)
		require.ErrorIs(t, b, service.ErrTeamAccessUnavailable)
		require.NoError(t, f.DB.QueryRow(`SELECT (status='claimed' AND key_id IS NOT NULL) OR ($2 AND status='cancelled' AND key_id IS NULL) FROM team_access_requests WHERE id=$1`, id, cancel).Scan(&ok))
		require.True(t, ok)
	}
	ref = create(member, key)
	decide(owner, ref, "approve", "", 200)
	f.exec(`UPDATE team_members SET allowed_group_ids=ARRAY[$1::bigint] WHERE user_id=$2`, group.ID+1, uid)
	require.Equal(t, "cancelled", list(member).Items[0].Status)
	f.call(member, "POST", path, key, 403)
	f.exec(`UPDATE team_members SET allowed_group_ids='{}' WHERE user_id=$1`, uid)
	ref = create(member, key)
	decide(owner, ref, "approve", "", 200)
	f.call(member, "POST", team+"/leave", "", 200)
	f.exec(`INSERT INTO team_members(team_id,user_id,role) VALUES($1,$2,'member')`, f.TeamID, uid)
	require.Zero(t, list(member).Total)
	f.call(member, "POST", fmt.Sprintf("%s/%d/claim", path, ref), proof, 409)
}
