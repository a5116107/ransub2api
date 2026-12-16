//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestTeamManagementHTTP(t *testing.T) {
	f := repository.NewTeamFundingHTTPFixture(t)
	ctx := t.Context()
	users := repository.NewUserRepository(f.Client, f.DB)
	settings := repository.NewSettingRepository(f.Client)
	cfg := &config.Config{}
	cfg.JWT.Secret = uuid.NewString()
	cfg.JWT.ExpireHour = 1
	auth := service.NewAuthService(f.Client, users, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	jwt := middleware.NewJWTAuthMiddleware(auth, service.NewUserService(users, settings, nil, nil), nil, nil)
	r := gin.New()
	teams := repository.NewTeamRepository(f.DB)
	routes.RegisterUserRoutes(r.Group("/api/v1"), &handler.Handlers{Team: handler.NewTeamHandler(teams)}, jwt, func(c *gin.Context) { c.Next() }, nil, nil)
	token := func(id int64) string {
		u, err := users.GetByID(ctx, id)
		require.NoError(t, err)
		v, err := auth.GenerateToken(ctx, u)
		require.NoError(t, err)
		return v
	}
	owner := token(f.UserID)
	call := func(actor, method, path, body string, want int) string {
		req := httptest.NewRequest(method, "/api/v1/teams"+path, strings.NewReader(body))
		if actor != "" {
			req.Header.Set("Authorization", "Bearer "+actor)
		}
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, w.Body.String())
		if want == 200 {
			require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		}
		return w.Body.String()
	}
	call("", "GET", "", "", 401)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	call(owner, "POST", "", `{"name":"closed"}`, 403)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	for _, body := range []string{`{}`, `{"name":"  "}`, `{"name":"n","balance":45}`, `{"name":"n","owner_user_id":10}`, `{"name":"n","daily_limit_usd":0.000000001}`, `{"name":"n","max_members":10001}`, `{"name":"n"}{}`, `{"name":"n","status":"disabled"}`} {
		call(owner, "POST", "", body, 400)
	}
	var created struct {
		Data service.TeamDetail `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(call(owner, "POST", "", `{"name":"<b>研发</b>","daily_limit_usd":0.12345678,"allow_member_key_creation":false}`, 200)), &created))
	d := created.Data
	require.Equal(t, "研发", d.Name)
	require.Equal(t, "owner", d.MyRole)
	require.EqualValues(t, 1, d.MemberCount)
	require.Equal(t, "0.12345678", d.DailyLimitUSD.String())
	require.False(t, d.AllowMemberKeyCreation)
	path := fmt.Sprintf("/%d", d.ID)
	require.Contains(t, call(owner, "GET", "", "", 200), "研发")
	require.Contains(t, call(owner, "GET", path, "", 200), `"balance":0`)
	call(owner, "PATCH", path, `{"daily_limit_usd":1,"clear_daily_limit":true}`, 400)
	call(owner, "PATCH", path, `{"max_api_keys":0}`, 400)
	call(owner, "PATCH", path, `{"description":"ok","monthly_limit_usd":10}`, 200)
	require.Contains(t, call(owner, "GET", path, "", 200), `"daily_limit_usd":0.12345678`)
	exec := func(q string, args ...any) { _, err := f.DB.ExecContext(ctx, q, args...); require.NoError(t, err) }
	// Simulate a failed owner insert. A team without its owner must never commit.
	exec(`ALTER TABLE team_members ADD CONSTRAINT team_owner_failure CHECK (role <> 'owner') NOT VALID`)
	call(owner, "POST", "", `{"name":"rollback"}`, 500)
	exec(`ALTER TABLE team_members DROP CONSTRAINT team_owner_failure`)
	var orphaned int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM teams WHERE owner_user_id=$1 AND name='rollback'`, f.UserID).Scan(&orphaned))
	require.Zero(t, orphaned)
	var otherID int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO users(email,password_hash) VALUES('management@fixture.example','fixture') RETURNING id`).Scan(&otherID))
	other := token(otherID)
	call(other, "GET", path, "", 404)
	invites := path + "/invitations"
	inviteBody := fmt.Sprintf(`{"invite_type":"direct","invitee_user_id":%d}`, otherID)
	invite := func(actor, body string) int64 {
		raw := call(actor, "POST", invites, body, 200)
		require.NotContains(t, raw, "token")
		var result struct {
			Data struct {
				Invitation service.TeamInvitation `json:"invitation"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &result))
		require.Positive(t, result.Data.Invitation.ID)
		return result.Data.Invitation.ID
	}
	action := func(id int64, verb string) string { return fmt.Sprintf("/invitations/%d/%s", id, verb) }
	call(owner, "POST", invites, `{"invite_type":"link"}`, 400)
	call(other, "POST", invites, inviteBody, 400)
	for _, extra := range []string{`"expires_in_hours":0`, `"expires_in_hours":721`, `"max_uses":2`, `"role":"owner"`} {
		call(owner, "POST", invites, fmt.Sprintf(`{"invitee_user_id":%d,%s}`, otherID, extra), 400)
	}
	id := invite(owner, inviteBody)
	call(owner, "POST", invites, inviteBody, 409)
	call(owner, "POST", action(id, "accept"), "", 400)
	call(owner, "POST", action(id, "decline"), "", 400)
	call(other, "DELETE", fmt.Sprintf("%s/%d", invites, id), "", 404)
	require.Contains(t, call(other, "GET", "/invitations/mine", "", 200), "研发")
	call(other, "POST", action(id, "decline"), "", 200)
	call(other, "POST", action(id, "accept"), "", 400)
	id = invite(owner, inviteBody)
	call(owner, "DELETE", fmt.Sprintf("%s/%d", invites, id), "", 200)
	call(other, "POST", action(id, "accept"), "", 400)
	id = invite(owner, inviteBody)
	exec(`UPDATE team_invitations SET expires_at=now()-interval '1 minute' WHERE id=$1`, id)
	call(other, "POST", action(id, "accept"), "", 400)
	require.Contains(t, call(owner, "GET", invites+"?page_size=1", "", 200), `"total":3`)
	require.Contains(t, call(other, "GET", "/invitations/mine", "", 200), `"items":[]`)
	id = invite(owner, inviteBody)
	require.Contains(t, call(other, "POST", action(id, "accept"), "", 200), `"role":"member"`)
	call(other, "POST", action(id, "accept"), "", 400)
	call(other, "GET", invites, "", 403)
	require.Contains(t, call(other, "GET", "/invitations/mine", "", 200), `"items":[]`)
	call(owner, "POST", invites, inviteBody, 409)
	exec(`UPDATE team_members SET quota_limit=7,quota_used=2.75 WHERE team_id=$1 AND user_id=$2`, d.ID, otherID)
	for _, p := range []string{"", path} {
		body := call(other, "GET", p, "", 200)
		require.Contains(t, body, `"my_quota_limit":7`)
		for _, k := range []string{"balance", "daily_limit_usd", "monthly_usage_usd", "subsite_id"} {
			require.NotContains(t, body, k)
		}
	}
	call(other, "PATCH", path, `{"name":"member"}`, 403)
	members := path + "/members"
	peer := members + fmt.Sprintf("/%d", otherID)
	ownerPath := members + fmt.Sprintf("/%d", f.UserID)
	var roster struct {
		Data struct {
			Items []service.TeamMember `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(call(other, "GET", members, "", 200)), &roster))
	require.Len(t, roster.Data.Items, 2)
	for _, m := range roster.Data.Items {
		if m.UserID == f.UserID {
			require.Empty(t, m.Email)
			require.Nil(t, m.QuotaLimit)
			require.Nil(t, m.QuotaUsed)
			require.Nil(t, m.InvitedBy)
		} else {
			require.Equal(t, "management@fixture.example", m.Email)
			require.Equal(t, "7.00000000", m.QuotaLimit.String())
		}
	}
	call(other, "PATCH", peer, `{"quota_limit":8}`, 403)
	call(other, "POST", peer+"/reset-quota", "", 403)
	call(owner, "PATCH", peer, `{"reset_quota":true}`, 400)
	call(owner, "PATCH", peer, `{"quota_used":0}`, 400)
	call(owner, "PATCH", peer, `{"role":"owner","quota_limit":8}`, 400)
	call(owner, "PATCH", peer, `{}`, 400)
	call(owner, "PATCH", ownerPath, `{"role":"member"}`, 403)
	call(owner, "PATCH", ownerPath, `{"status":"suspended"}`, 403)
	call(owner, "PATCH", peer, `{"status":"removed"}`, 400)
	call(owner, "PATCH", peer, `{"quota_limit":1e-9}`, 400)
	require.Contains(t, call(owner, "PATCH", peer, `{"quota_limit":9}`, 200), `"quota_used":2.75000000`)
	require.Contains(t, call(owner, "GET", members, "", 200), `"quota_limit":9.00000000`)

	require.Contains(t, call(owner, "PATCH", peer, `{"role":"admin"}`, 200), `"quota_limit":9.00000000`)
	call(other, "PATCH", path, `{"description":"edited","daily_limit_usd":0.12345678}`, 200)
	call(other, "PATCH", peer, `{"quota_limit":8}`, 403)
	call(other, "PATCH", ownerPath, `{"quota_limit":8}`, 403)
	call(other, "PATCH", path, `{"clear_daily_limit":true}`, 403)
	call(other, "PATCH", path, `{"max_members":12}`, 403)
	call(other, "PATCH", path, `{"status":"disabled"}`, 403)
	newUser := func(email string) int64 {
		var id int64
		require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO users(email,password_hash) VALUES($1,'fixture') RETURNING id`, email).Scan(&id))
		return id
	}
	third := newUser("third@fixture.example")
	fourth := newUser("fourth@fixture.example")
	call(other, "POST", invites, fmt.Sprintf(`{"invitee_user_id":%d,"role":"admin"}`, third), 403)
	thirdToken := token(third)
	thirdBody := fmt.Sprintf(`{"invitee_user_id":%d}`, third)
	old := invite(other, thirdBody)
	call(owner, "PATCH", peer, `{"role":"member","quota_limit":6}`, 200)
	call(other, "GET", invites, "", 403)
	require.Contains(t, call(owner, "PATCH", peer, `{"role":"admin"}`, 200), `"quota_limit":6.00000000`)
	call(thirdToken, "POST", action(old, "accept"), "", 400)
	require.Contains(t, call(thirdToken, "GET", "/invitations/mine", "", 200), `"items":[]`)
	stale := invite(other, thirdBody)
	exec(`INSERT INTO api_keys(key,user_id,name,team_id) VALUES ('fixture-member-team',$1,'member-team',$2), ('fixture-member-personal',$1,'member-personal',NULL)`, otherID, d.ID)
	group := &service.Group{Name: "team-management", Platform: service.PlatformOpenAI, RateMultiplier: 1, Status: "active", SubscriptionType: "standard"}
	require.NoError(t, repository.NewGroupRepository(f.Client, f.DB).Create(ctx, group))
	exec(`UPDATE api_keys SET group_id=$1 WHERE id=$2`, group.ID, f.KeyID)
	store := repository.NewAPIKeyRepository(f.Client, f.DB).(interface {
		ReserveTeamUsageFunding(context.Context, service.TeamUsageFundingScope, float64) (service.UsageKeyLimits, error)
		ReleaseTeamUsageFunding(context.Context, service.TeamUsageFundingScope) error
	})
	exec(`UPDATE teams SET balance=10 WHERE id=$1`, d.ID)
	memberScope := service.TeamUsageFundingScope{TeamID: d.ID, UserID: otherID, GroupID: group.ID, LeaseID: uuid.NewString()}
	require.NoError(t, f.DB.QueryRowContext(ctx, `UPDATE api_keys SET group_id=$1 WHERE team_id=$2 AND user_id=$3 RETURNING id`, group.ID, d.ID, otherID).Scan(&memberScope.APIKeyID))
	_, err := store.ReserveTeamUsageFunding(ctx, memberScope, .01)
	require.NoError(t, err)
	call(other, "POST", ownerPath+"/reset-quota", "", 403)
	call(other, "POST", peer+"/reset-quota", "", 403)
	exec(`UPDATE teams SET daily_usage_usd=.02,monthly_usage_usd=.03 WHERE id=$1`, d.ID)
	reset := call(owner, "POST", peer+"/reset-quota", "", 200)
	require.Contains(t, reset, `"quota_used":0.00000000`)
	require.Contains(t, reset, `"quota_limit":6.00000000`)
	var preserved bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=10 AND daily_usage_usd=.02 AND monthly_usage_usd=.03 FROM teams WHERE id=$1`, d.ID).Scan(&preserved))
	require.True(t, preserved)
	checkDisabled := func() {
		t.Helper()
		next := memberScope
		next.LeaseID = uuid.NewString()
		_, err := store.ReserveTeamUsageFunding(ctx, next, .01)
		require.ErrorIs(t, err, service.ErrTeamFundingForbidden)
	}
	leave := path + "/leave"
	call(owner, "POST", leave, "", 403)
	call(other, "DELETE", ownerPath, "", 403)
	call(other, "DELETE", peer, "", 403)
	call(other, "POST", leave, "", 409)
	call(owner, "DELETE", peer, "", 409)
	// An error disabling keys must roll back the entire suspension.
	exec(`ALTER TABLE api_keys ADD CONSTRAINT team_key_failure CHECK (name<>'member-team' OR status<>'disabled') NOT VALID`)
	call(owner, "PATCH", peer, `{"status":"suspended"}`, 500)
	exec(`ALTER TABLE api_keys DROP CONSTRAINT team_key_failure`)
	call(other, "GET", path, "", 200)
	require.Contains(t, call(thirdToken, "GET", "/invitations/mine", "", 200), "研发")
	call(owner, "PATCH", peer, `{"status":"suspended"}`, 200)
	checkDisabled()
	var leases int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM team_request_leases WHERE id=$1`, memberScope.LeaseID).Scan(&leases))
	require.Equal(t, 1, leases)
	require.NoError(t, store.ReleaseTeamUsageFunding(ctx, memberScope))
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM team_request_leases WHERE id=$1`, memberScope.LeaseID).Scan(&leases))
	require.Zero(t, leases)
	call(other, "GET", path, "", 404)
	require.Contains(t, call(other, "GET", "", "", 200), `"items":[]`)
	call(other, "GET", members, "", 404)
	call(other, "POST", leave, "", 404)
	require.Contains(t, call(thirdToken, "GET", "/invitations/mine", "", 200), `"items":[]`)
	call(thirdToken, "POST", action(stale, "accept"), "", 400)
	call(owner, "DELETE", fmt.Sprintf("%s/%d", invites, stale), "", 400)
	call(owner, "PATCH", path, `{"max_members":2}`, 200)
	left := invite(owner, thirdBody)
	right := invite(owner, fmt.Sprintf(`{"invitee_user_id":%d}`, fourth))
	accepted := make(chan error, 2)
	for uid, i := range map[int64]int64{third: left, fourth: right} {
		go func() { _, err := teams.AcceptInvitation(ctx, uid, i); accepted <- err }()
	}
	first, last := <-accepted, <-accepted
	if first != nil {
		first, last = last, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, last, service.ErrTeamMemberLimitReached)
	require.Contains(t, call(owner, "GET", path, "", 200), `"member_count":2`)
	var pending, recipient int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT id,invitee_user_id FROM team_invitations WHERE id IN ($1,$2) AND status='pending' AND used_count=0`, left, right).Scan(&pending, &recipient))
	waiting := token(recipient)
	call(waiting, "POST", action(pending, "accept"), "", 409)
	call(owner, "PATCH", peer, `{"status":"active","quota_limit":42}`, 409)
	call(owner, "PATCH", path, `{"max_members":3}`, 200)
	call(waiting, "POST", action(pending, "accept"), "", 200)
	require.Contains(t, call(owner, "GET", path, "", 200), `"member_count":3`)
	thirdPath := fmt.Sprintf("%s/%d", members, third)
	fourthPath := fmt.Sprintf("%s/%d", members, fourth)
	call(owner, "PATCH", thirdPath, `{"role":"admin"}`, 200)
	call(thirdToken, "PATCH", fourthPath, `{"role":"admin"}`, 403)
	require.Contains(t, call(thirdToken, "PATCH", fourthPath, `{"quota_limit":2}`, 200), `"quota_limit":2.00000000`)
	call(thirdToken, "PATCH", peer, `{"status":"active"}`, 403)
	exec(`UPDATE team_members SET quota_used=1 WHERE team_id=$1 AND user_id=$2`, d.ID, fourth)
	require.Contains(t, call(thirdToken, "POST", fourthPath+"/reset-quota", "", 200), `"quota_used":0.00000000`)
	call(thirdToken, "PATCH", fourthPath, `{"status":"suspended"}`, 200)
	require.Contains(t, call(owner, "PATCH", peer, `{"status":"active"}`, 200), `"quota_limit":6.00000000`)
	call(thirdToken, "POST", action(stale, "accept"), "", 400)
	var personal, teamKey string
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT max(status) FILTER (WHERE team_id IS NULL),max(status) FILTER (WHERE team_id=$1) FROM api_keys WHERE user_id=$2`, d.ID, otherID).Scan(&personal, &teamKey))
	require.Equal(t, "active", personal)
	require.Equal(t, "disabled", teamKey)
	checkDisabled()
	var siteID int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'management-site') RETURNING id`, f.UserID).Scan(&siteID))
	exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, siteID, otherID)
	call(other, "GET", "", "", 403)
	call(other, "POST", "", `{"name":"tenant"}`, 403)
	require.Contains(t, call(owner, "GET", path, "", 200), `"member_count":2`)
	call(thirdToken, "PATCH", fourthPath, `{"status":"active"}`, 200)
	call(owner, "PATCH", peer, `{"quota_limit":8}`, 403)
	require.NotContains(t, call(owner, "GET", members, "", 200), "management@fixture.example")
	call(owner, "DELETE", peer, "", 403)
	fourthToken := token(fourth)
	call(fourthToken, "DELETE", thirdPath, "", 403)
	call(thirdToken, "DELETE", fourthPath, "", 200)
	call(fourthToken, "GET", path, "", 404)
	fourthBody := fmt.Sprintf(`{"invitee_user_id":%d}`, fourth)
	orphan := invite(thirdToken, fourthBody)
	exec(`INSERT INTO api_keys(key,user_id,name,team_id) VALUES ('fixture-departing-key',$1,'departing',$2)`, third, d.ID)
	exec(`ALTER TABLE api_keys ADD CONSTRAINT team_leave_failure CHECK (name<>'departing' OR status<>'disabled') NOT VALID`)
	call(thirdToken, "POST", leave, "", 500)
	exec(`ALTER TABLE api_keys DROP CONSTRAINT team_leave_failure`)
	call(thirdToken, "GET", path, "", 200)
	call(thirdToken, "POST", leave, "", 200)
	call(thirdToken, "POST", leave, "", 404)
	call(fourthToken, "POST", action(orphan, "accept"), "", 400)
	var keyStatus string
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT status FROM api_keys WHERE team_id=$1 AND user_id=$2`, d.ID, third).Scan(&keyStatus))
	require.Equal(t, "disabled", keyStatus)
	rejoin := invite(owner, fourthBody)
	call(fourthToken, "POST", action(rejoin, "accept"), "", 200)
	var removed, active int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE deleted_at IS NOT NULL AND status='removed' AND quota_limit=2),count(*) FILTER (WHERE deleted_at IS NULL AND status='active') FROM team_members WHERE user_id=$1 AND team_id=$2`, fourth, d.ID).Scan(&removed, &active))
	require.Equal(t, 1, removed)
	require.Equal(t, 1, active)
	scope := service.TeamUsageFundingScope{TeamID: f.TeamID, APIKeyID: f.KeyID, UserID: f.UserID, GroupID: group.ID, LeaseID: uuid.NewString()}
	funded := fmt.Sprintf("/%d", f.TeamID)
	_, err = store.ReserveTeamUsageFunding(ctx, scope, 1)
	require.NoError(t, err)
	call(owner, "PATCH", funded, `{"daily_limit_usd":1}`, 200)
	second := scope
	second.LeaseID = uuid.NewString()
	_, err = store.ReserveTeamUsageFunding(ctx, second, .01)
	require.ErrorIs(t, err, service.ErrTeamFundingBudget)
	call(owner, "PATCH", funded, `{"clear_daily_limit":true}`, 200)
	quotaPath := funded + fmt.Sprintf("/members/%d", f.UserID)
	call(owner, "PATCH", quotaPath, `{"quota_limit":1}`, 200)
	_, err = store.ReserveTeamUsageFunding(ctx, second, .01)
	require.ErrorIs(t, err, service.ErrTeamFundingBudget)
	call(owner, "PATCH", quotaPath, `{"quota_limit":0}`, 200)
	_, err = store.ReserveTeamUsageFunding(ctx, second, .01)
	require.NoError(t, err)
	fundedInvites := funded + "/invitations"
	call(owner, "POST", fundedInvites, inviteBody, 403)
	call(owner, "POST", fundedInvites, thirdBody, 200)
	var disabledInvite int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT id FROM team_invitations WHERE team_id=$1 AND invitee_user_id=$2`, f.TeamID, third).Scan(&disabledInvite))
	call(owner, "PATCH", funded, `{"status":"disabled"}`, 200)
	call(thirdToken, "POST", action(disabledInvite, "accept"), "", 400)
	require.Contains(t, call(thirdToken, "GET", "/invitations/mine", "", 200), `"items":[]`)
	call(owner, "PATCH", funded, `{"status":"active"}`, 403)
	call(owner, "PATCH", quotaPath, `{"quota_limit":5}`, 403)
	var remaining int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM team_request_leases WHERE team_id=$1`, f.TeamID).Scan(&remaining))
	require.Equal(t, 2, remaining)
	require.NoError(t, store.ReleaseTeamUsageFunding(ctx, scope))
	require.NoError(t, store.ReleaseTeamUsageFunding(ctx, second))
	_, err = store.ReserveTeamUsageFunding(ctx, second, .01)
	require.ErrorIs(t, err, service.ErrTeamFundingForbidden)
	// One slot left. Both writers must count after acquiring the user lock.
	exec(`INSERT INTO teams(owner_user_id,name) SELECT $1,'existing' FROM generate_series(1,7)`, f.UserID)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			name := "last"
			_, err := teams.CreateTeam(ctx, f.UserID, service.TeamSettings{Name: &name})
			results <- err
		}()
	}
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	require.ErrorIs(t, b, service.ErrTeamLimitReached)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	call(owner, "GET", "", "", 403)
	call(owner, "PATCH", path, `{"name":"off"}`, 403)
}
