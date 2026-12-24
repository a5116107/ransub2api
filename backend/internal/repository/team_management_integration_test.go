//go:build integration

package repository_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

type teamHTTPFixture struct {
	repository.TeamFundingHTTPFixture
	teams   service.TeamRepository
	auth    *service.AuthService
	factors *service.TotpService
	token   func(int64) string
	call    func(string, string, string, string, int) string
	keyCall func(string, string, string, string, int) string
	newUser func(string) int64
	exec    func(string, ...any)
}

func newTeamHTTPFixture(t *testing.T) teamHTTPFixture {
	t.Helper()
	return teamHTTPFixtureFor(t, repository.NewTeamFundingHTTPFixture(t))
}

func teamHTTPFixtureFor(t *testing.T, f repository.TeamFundingHTTPFixture) teamHTTPFixture {
	t.Helper()
	ctx := t.Context()
	users := repository.NewUserRepository(f.Client, f.DB)
	settings := repository.NewSettingRepository(f.Client)
	cfg := &config.Config{}
	cfg.JWT.Secret = uuid.NewString()
	cfg.JWT.ExpireHour = 1
	auth := service.NewAuthService(f.Client, users, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	keys := service.NewAPIKeyService(repository.NewAPIKeyRepository(f.Client, f.DB), users, nil, nil, nil, repository.NewAPIKeyCache(f.Redis), cfg)
	userService := service.NewUserService(users, settings, keys, nil)
	cfg.Totp.EncryptionKey = fmt.Sprintf("%x", sha256.Sum256([]byte(uuid.NewString())))
	encryptor, err := repository.NewAESEncryptor(cfg)
	require.NoError(t, err)
	cache := repository.NewTotpCache(f.Redis)
	siteSettings := service.NewSettingService(settings, cfg)
	factors := service.NewTotpService(users, encryptor, cache, siteSettings, nil, nil)
	jwt := middleware.NewJWTAuthMiddleware(auth, userService, nil, nil)
	optionalJWT := middleware.NewOptionalJWTAuthMiddleware(auth, userService, nil, nil)
	r := gin.New()
	teams := repository.NewTeamRepository(f.DB, f.Redis)
	queue := service.NewEmailQueueService(service.NewEmailService(settings, nil), 1)
	t.Cleanup(queue.Stop)
	routes.RegisterUserRoutes(r.Group("/api/v1"), &handler.Handlers{Team: handler.NewTeamHandler(teams, userService, factors, keys, queue, siteSettings), APIKey: handler.NewAPIKeyHandler(keys)}, jwt, optionalJWT, func(c *gin.Context) { c.Next() }, nil, nil)
	token := func(id int64) string {
		u, err := users.GetByID(ctx, id)
		require.NoError(t, err)
		v, err := auth.GenerateToken(ctx, u)
		require.NoError(t, err)
		return v
	}
	request := func(base string) func(string, string, string, string, int) string {
		return func(actor, method, path, body string, want int) string {
			t.Helper()
			req := httptest.NewRequest(method, "/api/v1/"+base+path, strings.NewReader(body))
			if actor != "" {
				req.Header.Set("Authorization", "Bearer "+actor)
			}
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if base == "keys" || strings.Contains(path, "/api-keys") || strings.HasSuffix(path, "/claim") {
				require.Equal(t, want, w.Code, "%s %s", method, path)
			} else {
				require.Equal(t, want, w.Code, w.Body.String())
			}
			if base == "teams" && (want == 200 || want == 201) {
				require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
			}
			return w.Body.String()
		}
	}
	newUser := func(email string) int64 {
		var id int64
		require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO users(email,password_hash) VALUES($1,'fixture') RETURNING id`, email).Scan(&id))
		return id
	}
	exec := func(q string, args ...any) { _, err := f.DB.ExecContext(ctx, q, args...); require.NoError(t, err) }
	return teamHTTPFixture{TeamFundingHTTPFixture: f, teams: teams, auth: auth, factors: factors,
		token: token, call: request("teams"), keyCall: request("keys"), newUser: newUser, exec: exec}
}

type teamFundingStore interface {
	ReserveTeamUsageFunding(context.Context, service.TeamUsageFundingScope, float64) (service.UsageKeyLimits, error)
	ReleaseTeamUsageFunding(context.Context, service.TeamUsageFundingScope) error
}

func TestTeamManagementHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	call, token, teams, newUser, exec := f.call, f.token, f.teams, f.newUser, f.exec
	owner := token(f.UserID)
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
	// TeamWorkspaceView sends budget amounts as decimal strings, keeping all eight decimal places.
	require.Contains(t, call(owner, "PATCH", path, `{"monthly_limit_usd":"999999999.99999999"}`, 200), `"monthly_limit_usd":999999999.99999999`)
	require.Contains(t, call(owner, "GET", path, "", 200), `"monthly_limit_usd":999999999.99999999`)
	require.NotContains(t, call(owner, "PATCH", path, `{"clear_monthly_limit":true}`, 200), `"monthly_limit_usd"`)
	call(owner, "PATCH", path, `{"description":"ok","monthly_limit_usd":10}`, 200)
	require.Contains(t, call(owner, "GET", path, "", 200), `"daily_limit_usd":0.12345678`)

	// Simulate a failed owner insert. A team without its owner must never commit.
	exec(`ALTER TABLE team_members ADD CONSTRAINT team_owner_failure CHECK (role <> 'owner') NOT VALID`)
	call(owner, "POST", "", `{"name":"rollback"}`, 500)
	exec(`ALTER TABLE team_members DROP CONSTRAINT team_owner_failure`)
	var orphaned int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM teams WHERE owner_user_id=$1 AND name='rollback'`, f.UserID).Scan(&orphaned))
	require.Zero(t, orphaned)
	otherID := newUser("management@fixture.example")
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
	call(owner, "POST", invites, `{"invite_type":"link","max_uses":0}`, 400)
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
	store := repository.RequireFixtureType[teamFundingStore](t, repository.NewAPIKeyRepository(f.Client, f.DB))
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
		go func() {
			_, err := teams.AcceptInvitation(ctx, uid, service.TeamInvitationClaim{ID: i})
			accepted <- err
		}()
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
	call(owner, "PATCH", funded, `{"status":"active","max_members":5}`, 403)
	call(owner, "PATCH", quotaPath, `{"quota_limit":5}`, 403)
	var remaining int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM team_request_leases WHERE team_id=$1`, f.TeamID).Scan(&remaining))
	require.Equal(t, 2, remaining)
	require.NoError(t, store.ReleaseTeamUsageFunding(ctx, scope))
	require.NoError(t, store.ReleaseTeamUsageFunding(ctx, second))
	_, err = store.ReserveTeamUsageFunding(ctx, second, .01)
	require.ErrorIs(t, err, service.ErrTeamFundingForbidden)
	require.Contains(t, call(owner, "PATCH", funded, `{"status":"active"}`, 200), `"paused_by_owner":false`)
	second.LeaseID = uuid.NewString()
	_, err = store.ReserveTeamUsageFunding(ctx, second, .01)
	require.NoError(t, err)
	require.NoError(t, store.ReleaseTeamUsageFunding(ctx, second))
	// One slot left. Both writers must count after acquiring the ownership lock.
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

func TestTeamOwnerPauseHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(t.Context(), "teams_enabled", "true"))
	owner := f.token(f.UserID)
	adminID := f.newUser("pause-admin@example.invalid")
	f.exec(`INSERT INTO team_members(team_id,user_id,role) VALUES($1,$2,'admin')`, f.TeamID, adminID)
	admin := f.token(adminID)
	path := fmt.Sprintf("/%d", f.TeamID)
	const pause, resume = `{"status":"disabled"}`, `{"status":"active"}`
	f.call(admin, "PATCH", path, pause, 403)
	f.call(owner, "PATCH", path, `{"paused_by_owner":true}`, 400)
	require.Contains(t, f.call(owner, "PATCH", path, pause, 200), `"paused_by_owner":true`)
	require.Contains(t, f.call(admin, "GET", "", "", 200), `"paused_by_owner":true`)
	f.call(admin, "PATCH", path, resume, 403)
	f.call(owner, "PATCH", path, `{"name":"hidden"}`, 403)
	f.call(owner, "PATCH", path, `{"status":"active","clear_monthly_limit":true}`, 403)
	require.Contains(t, f.call(owner, "PATCH", path, resume, 200), `"paused_by_owner":false`)
	// A platform lock supersedes the owner's earlier snapshot. Repeating a
	// pause or posting a forged flag must not turn it into a reversible one.
	f.call(owner, "PATCH", path, pause, 200)
	f.exec(`UPDATE teams SET status='disabled',paused_by_owner=false WHERE id=$1`, f.TeamID)
	f.call(owner, "PATCH", path, resume, 403)
	f.call(owner, "PATCH", path, pause, 403)
	f.call(owner, "PATCH", path, `{"status":"active","paused_by_owner":true}`, 400)
	locked := f.call(owner, "GET", path, "", 200)
	require.Contains(t, locked, `"status":"disabled"`)
	require.Contains(t, locked, `"paused_by_owner":false`)
}

func TestTeamMemberPolicyHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	owner := f.token(f.UserID)
	uid := f.newUser("policy@fixture.example")
	member := f.token(uid)
	team := fmt.Sprintf("/%d", f.TeamID)
	peer := fmt.Sprintf("%s/members/%d", team, uid)
	group := &service.Group{Name: "team-policy", Platform: service.PlatformOpenAI, Status: "active", SubscriptionType: "standard", RateMultiplier: 1}
	require.NoError(t, repository.NewGroupRepository(f.Client, f.DB).Create(ctx, group))
	groups := fmt.Sprintf(`"allowed_group_ids":[%d]`, group.ID)
	policy := `"quota_limit":2.00000001,"quota_period":"monthly",` + groups
	invite := fmt.Sprintf(`{"invitee_user_id":%d,%s}`, uid, policy)
	raw := f.call(owner, "POST", team+"/invitations", invite, 200)
	var result struct {
		Data service.TeamInvitationCreated `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &result))
	require.NotNil(t, result.Data.Invitation)
	for _, field := range []string{`"quota_limit":2.00000001`, `"quota_period":"monthly"`, groups} {
		require.Contains(t, raw, field)
	}
	accept := fmt.Sprintf("/invitations/%d/accept", result.Data.Invitation.ID)
	f.exec(`UPDATE groups SET status='inactive' WHERE id=$1`, group.ID)
	f.call(member, "POST", accept, "", 400)
	f.exec(`UPDATE groups SET status='active' WHERE id=$1`, group.ID)
	raw = f.call(member, "POST", accept, "", 200)
	for _, field := range []string{`"quota_limit":2.00000001`, `"quota_period":"monthly"`, groups} {
		require.Contains(t, raw, field)
	}
	for _, bad := range []string{`"quota_limit":"0.000000001"`, `"quota_period":"weekly"`, `"allowed_group_ids":[-1]`, `"allowed_group_ids":[99999999999]`, fmt.Sprintf(`"allowed_group_ids":[%d,%d]`, group.ID, group.ID)} {
		f.call(owner, "PATCH", peer, "{"+bad+"}", 400)
		f.call(owner, "POST", team+"/invitations", "{"+bad+"}", 400)
	}
	f.call(member, "PATCH", peer, `{"allowed_group_ids":[]}`, 403)
	f.exec(`UPDATE team_members SET quota_month_start=team_current_month()-interval '1 month',quota_used=2.00000001 WHERE team_id=$1 AND user_id=$2`, f.TeamID, uid)
	for _, path := range []string{"", team} {
		detail := f.call(member, "GET", path, "", 200)
		for _, field := range []string{`"my_quota_used":0`, `"my_quota_period":"monthly"`, `"my_` + groups[1:]} {
			require.Contains(t, detail, field)
		}
	}
	roster := f.call(member, "GET", team+"/members", "", 200)
	for _, field := range []string{`"quota_period"`, `"allowed_group_ids"`, `"quota_used"`} {
		require.Equal(t, 1, strings.Count(roster, field), roster)
	}
	require.Contains(t, roster, `"quota_used":0`)
	updated := f.call(owner, "PATCH", peer, `{"quota_period":"lifetime"}`, 200)
	require.Contains(t, updated, `"quota_used":0.00000000`)
	require.Contains(t, updated, groups)
	f.exec(`UPDATE team_members SET quota_month_start=team_current_month()-interval '1 month',quota_used=1.00000001 WHERE team_id=$1 AND user_id=$2`, f.TeamID, uid)
	updated = f.call(owner, "PATCH", peer, `{"allowed_group_ids":[],"quota_period":"monthly"}`, 200)
	require.Contains(t, updated, `"allowed_group_ids":[]`)
	require.Contains(t, updated, `"quota_used":1.00000001`)
	updated = f.call(owner, "POST", peer+"/reset-quota", "", 200)
	require.Contains(t, updated, `"quota_limit":2.00000001`)
	require.Contains(t, updated, `"quota_period":"monthly"`)
	require.Contains(t, updated, `"quota_used":0.00000000`)
}

func TestTeamInvitationDeliveryHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	owner := f.token(f.UserID)
	createTeam := func(name string) int64 {
		var team struct {
			Data service.TeamDetail `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(f.call(owner, "POST", "", fmt.Sprintf(`{"name":%q}`, name), 200)), &team))
		return team.Data.ID
	}
	ids := []int64{createTeam("First"), createTeam("Second")}
	first, second := fmt.Sprintf("/%d/invitations", ids[0]), fmt.Sprintf("/%d/invitations", ids[1])
	const body = `{"invitee_email":"invite@example.invalid","send_email":true}`
	raw := f.call(owner, "POST", first, body, 200)
	require.Contains(t, raw, `"delivery_status":"unavailable"`)
	require.Contains(t, raw, `"token":"tinv_`)
	require.NotContains(t, f.call(owner, "GET", first, "", 200), "tinv_")
	require.Contains(t, f.call(owner, "POST", second, strings.Replace(body, "invite@", "INVITE@", 1), 200), `"delivery_status":"limited"`)
	require.Contains(t, f.call(owner, "POST", second, `{"invitee_email":"manual@example.invalid"}`, 200), `"delivery_status":"not_requested"`)
	require.Contains(t, f.call(owner, "POST", second, `{"invite_type":"link","send_email":true}`, 200), `"delivery_status":"not_requested"`)
	// Distinct teams share one inviter quota even when they submit at once.
	results := make(chan string, 2)
	start := make(chan struct{})
	for _, id := range ids {
		go func() {
			<-start
			item, err := f.teams.CreateInvitation(ctx, f.UserID, id, service.CreateTeamInvitationRequest{InviteeEmail: "parallel@example.invalid", SendEmail: true})
			if err != nil {
				results <- "error"
				return
			}
			results <- item.Invitation.DeliveryStatus
		}()
	}
	close(start)
	require.ElementsMatch(t, []string{"queued", "limited"}, []string{<-results, <-results})
	recipient := f.newUser("numeric@example.invalid")
	require.Contains(t, f.call(owner, "POST", second, fmt.Sprintf(`{"invitee_user_id":%d,"send_email":true}`, recipient), 200), `"delivery_status":"not_requested"`)
}

func TestTeamInvitationSMTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{"teams_enabled": "true", service.SettingKeyFrontendURL: "https://portal.example.invalid/base/"}))
	smtp := repository.NewSMTPFixture(t, settings)
	owner := f.token(f.UserID)
	var team struct {
		Data service.TeamDetail `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(f.call(owner, "POST", "", `{"name":"Private team title"}`, 200)), &team))
	path := fmt.Sprintf("/%d/invitations", team.Data.ID)
	send := func(address, want string) service.TeamInvitationCreated {
		t.Helper()
		var result struct {
			Data service.TeamInvitationCreated `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(f.call(owner, "POST", path, fmt.Sprintf(`{"invitee_email":%q,"send_email":true}`, address), 200)), &result))
		require.Equal(t, "queued", result.Data.Invitation.DeliveryStatus)
		require.Eventually(t, func() bool {
			var status string
			err := f.DB.QueryRowContext(ctx, `SELECT delivery_status FROM team_invitations WHERE id=$1`, result.Data.Invitation.ID).Scan(&status)
			return err == nil && status == want
		}, 5*time.Second, 20*time.Millisecond)
		return result.Data
	}
	sent := send("recipient@example.invalid", "submitted")
	require.Contains(t, f.call(owner, "GET", path, "", 200), `"delivery_status":"submitted"`)
	require.Error(t, f.teams.FinishInvitationDelivery(ctx, sent.Invitation.ID, "failed"))
	smtp.FailNext()
	send("failed@example.invalid", "failed")
	require.NoError(t, settings.Set(ctx, service.SettingKeyFrontendURL, "http://wrong.example.invalid"))
	send("unconfigured@example.invalid", "unavailable")
	messages, recipients := smtp.Received()
	require.Equal(t, []string{"<recipient@example.invalid>"}, recipients)
	require.Len(t, messages, 1)
	msg, err := mail.ReadMessage(strings.NewReader(messages[0]))
	require.NoError(t, err)
	kind, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	require.NoError(t, err)
	require.Equal(t, "multipart/alternative", kind)
	parts := multipart.NewReader(msg.Body, params["boundary"])
	for _, expected := range []string{"text/plain", "text/html"} {
		part, err := parts.NextPart()
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(part.Header.Get("Content-Type"), expected))
		body, err := io.ReadAll(part)
		require.NoError(t, err)
		require.True(t, strings.Contains(string(body), "https://portal.example.invalid/base/teams/invite/"+sent.Token))
		require.False(t, strings.Contains(string(body), "Private team title"))
	}
	_, err = parts.NextPart()
	require.ErrorIs(t, err, io.EOF)
	// Simulate a queued job lost at shutdown. No raw link is persisted for replay.
	create := func(address string) *service.TeamInvitationCreated {
		req := service.CreateTeamInvitationRequest{InviteeEmail: address, SendEmail: true}
		item, err := f.teams.CreateInvitation(ctx, f.UserID, team.Data.ID, req)
		require.NoError(t, err)
		return item
	}
	queued := create("queued@example.invalid")
	id := queued.Invitation.ID
	check := func() error {
		return f.teams.CheckInvitationDelivery(ctx, id, queued.Invitation.InviteeEmail, service.TeamInvitationDigest(queued.Token))
	}
	require.NoError(t, check())
	require.Error(t, f.teams.CheckInvitationDelivery(ctx, id, "other@example.invalid", service.TeamInvitationDigest(queued.Token)))
	require.Error(t, f.teams.CheckInvitationDelivery(ctx, id, queued.Invitation.InviteeEmail, "wrong"))
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	require.Error(t, check())
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	require.NoError(t, check())
	f.exec(`UPDATE team_invitations SET created_at=now()-interval '6 minutes' WHERE id=$1`, id)
	require.Error(t, check())
	require.Contains(t, f.call(owner, "GET", path, "", 200), `"delivery_status":"unknown"`)
	queued = create("revoke@example.invalid")
	id = queued.Invitation.ID
	require.NoError(t, check())
	require.NoError(t, f.teams.CloseInvitation(ctx, f.UserID, team.Data.ID, id))
	require.Error(t, check())
	for n := 5; n < 20; n++ {
		require.Equal(t, "queued", create(fmt.Sprintf("person%d@example.invalid", n)).Invitation.DeliveryStatus)
	}
	require.Equal(t, "limited", create("next@example.invalid").Invitation.DeliveryStatus)
}

func TestTeamInvitationHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	owner := f.token(f.UserID)
	var team struct {
		Data service.TeamDetail `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(f.call(owner, "POST", "", `{"name":"Invite team","description":"Project","max_members":2}`, 200)), &team))
	path := fmt.Sprintf("/%d", team.Data.ID)
	invites := path + "/invitations"
	create := func(actor, body string) service.TeamInvitationCreated {
		t.Helper()
		var result struct {
			Data service.TeamInvitationCreated `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(f.call(actor, "POST", invites, body, 200)), &result))
		v := result.Data
		require.NotNil(t, v.Invitation)
		require.Nil(t, v.Invitation.InviteeUserID)
		require.True(t, strings.HasPrefix(v.Token, "tinv_") && len(v.Token) == 53)
		var stored bool
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT token_hash=$2 AND token_prefix=$3 FROM team_invitations WHERE id=$1`, v.Invitation.ID, fmt.Sprintf("%x", sha256.Sum256([]byte(v.Token))), v.Token[:12]).Scan(&stored))
		require.True(t, stored)
		return v
	}
	preview := func(actor string, v service.TeamInvitationCreated, reason string) service.TeamInvitationPreview {
		t.Helper()
		raw := f.call(actor, "GET", "/invitations/preview?token="+v.Token, "", 200)
		for _, field := range []string{"token", "invitee", "balance", "@fixture.example", "inviter_user_id", "quota_", "allowed_group_ids"} {
			require.NotContains(t, raw, field)
		}
		var res struct {
			Data service.TeamInvitationPreview `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &res))
		require.Equal(t, reason, res.Data.InvalidReason)
		require.Equal(t, reason == "", res.Data.Valid)
		return res.Data
	}
	claim := func(actor string, v service.TeamInvitationCreated, want int) string {
		t.Helper()
		return f.call(actor, "POST", "/invitations/accept", fmt.Sprintf(`{"token":%q}`, v.Token), want)
	}
	revoke := func(actor string, v service.TeamInvitationCreated, want int) {
		t.Helper()
		f.call(actor, "DELETE", fmt.Sprintf("%s/%d", invites, v.Invitation.ID), "", want)
	}
	for _, body := range []string{`null`, `{"invite_type":"direct"}`, `{"invite_type":"link","invitee_user_id":1}`, `{"invite_type":"link","invitee_email":"a@b.test"}`, `{"invite_type":"unknown"}`, `{"invitee_user_id":0}`, `{"invitee_user_id":2,"invitee_email":"x@test.org"}`, `{"max_uses":1001}`, `{"invitee_email":"a@b.test","max_uses":2}`, `{"invitee_email":"foo@local"}`, `{"invitee_email":"Name <foo@example.org>"}`, `{"invitee_email":"a@x.org\r\n"}`, `{"invitee_email":"  "}`} {
		f.call(owner, "POST", invites, body, 400)
	}
	f.call(owner, "POST", "/invitations/accept", `{"id":1}`, 400)
	f.call(owner, "GET", "/invitations/preview?token=bad", "", 400)
	// The email invitation can predate the account. Possessing either the
	// numeric ID or the credential alone never grants the invited role.
	email := create(owner, `{"invitee_email":"  Join@Fixture.example  ","role":"admin"}`)
	require.Equal(t, "Join@Fixture.example", email.Invitation.InviteeEmail)
	f.call(owner, "POST", invites, `{"invitee_email":"join@fixture.example"}`, 409)
	require.Equal(t, "Project", preview("", email, "").TeamDescription)
	preview(owner, email, "TEAM_INVITATION_WRONG_TARGET")
	claim(owner, email, 400)
	claim("", email, 401)
	adminID := f.newUser("join@fixture.example")
	admin := f.token(adminID)
	mine := f.call(admin, "GET", "/invitations/mine", "", 200)
	require.Contains(t, mine, "Invite team")
	require.NotContains(t, mine, "token")
	f.call(admin, "POST", fmt.Sprintf("/invitations/%d/accept", email.Invitation.ID), "", 400)
	f.call(owner, "POST", fmt.Sprintf("/invitations/%d/decline", email.Invitation.ID), "", 400)
	preview(admin, email, "")
	require.Contains(t, claim(admin, email, 200), `"role":"admin"`)
	claim(admin, email, 400)
	preview(admin, email, "INVITATION_ACCEPTED")
	f.call(owner, "POST", invites, `{"invitee_email":"join@fixture.example"}`, 409)
	f.call(admin, "POST", invites, `{"invite_type":"link","role":"admin"}`, 403)
	shared := create(owner, `{"invite_type":"link","max_uses":2,"quota_period":"monthly","quota_limit":"1.00000001"}`)
	uid := f.newUser("member@fixture.example")
	member := f.token(uid)
	require.Contains(t, f.call(member, "GET", "/invitations/mine", "", 200), `"items":[]`)
	for _, action := range []string{"accept", "decline"} {
		f.call(member, "POST", fmt.Sprintf("/invitations/%d/%s", shared.Invitation.ID, action), "", 400)
	}
	f.call("invalid", "GET", "/invitations/preview?token="+shared.Token, "", 401)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	f.call("", "GET", "/invitations/preview?token="+shared.Token, "", 403)
	claim(member, shared, 403)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	preview("", shared, "TEAM_MEMBER_LIMIT_REACHED")
	claim(member, shared, 409)
	f.call(owner, "PATCH", path, `{"max_members":10}`, 200)
	require.True(t, preview(owner, shared, "").AlreadyMember)
	require.False(t, preview(member, shared, "").AlreadyMember)
	page := f.call(admin, "GET", invites+"?page_size=1", "", 200)
	for _, field := range []string{`"total":2`, `"invite_type":"link"`, `"used_count":0`} {
		require.Contains(t, page, field)
	}
	require.NotContains(t, page, "token")
	direct := create(owner, `{"invitee_email":"member@fixture.example"}`)
	f.exec(`ALTER TABLE team_invitations ADD CONSTRAINT team_invitation_failure CHECK (used_count=0) NOT VALID`)
	claim(member, shared, 500)
	f.exec(`ALTER TABLE team_invitations DROP CONSTRAINT team_invitation_failure`)
	f.call(member, "GET", path, "", 404)
	preview(member, direct, "")
	require.Contains(t, claim(member, shared, 200), `"quota_limit":1.00000001`)
	preview(member, direct, "INVITATION_REVOKED")
	claim(member, shared, 409)
	f.call(member, "POST", path+"/leave", "", 200)
	preview(member, shared, "INVITATION_REVOKED")
	claim(member, shared, 400)
	// A migrated acceptance may have no historical membership to check.
	legacy := f.newUser("legacy-claim@fixture.example")
	f.exec(`INSERT INTO team_invitation_acceptances(invitation_id,user_id) VALUES($1,$2)`, shared.Invitation.ID, legacy)
	preview(f.token(legacy), shared, "INVITATION_REVOKED")
	claim(f.token(legacy), shared, 400)
	f.call(f.token(legacy), "GET", path, "", 404)
	replacement := create(owner, `{"invitee_email":"member@fixture.example"}`)
	revoke(owner, replacement, 200)
	require.Contains(t, f.call(owner, "GET", invites+"?page_size=3", "", 200), `"used_count":1`)
	// Two users compete for one use, with enough team seats for both.
	first, second := f.newUser("first@fixture.example"), f.newUser("second@fixture.example")
	results := make(chan error, 2)
	for _, id := range []int64{first, second} {
		go func() {
			_, err := f.teams.AcceptInvitation(ctx, id, service.TeamInvitationClaim{Token: shared.Token})
			results <- err
		}()
	}
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	require.ErrorIs(t, b, service.ErrTeamInvitationInvalid)
	preview("", shared, "INVITATION_ACCEPTED")
	var inherited bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*)=2 AND bool_and(m.user_id=a.user_id AND m.team_id=$2 AND m.quota_limit=1.00000001 AND m.quota_period='monthly')
 FROM team_invitation_acceptances a JOIN team_members m ON m.id=a.member_id WHERE a.invitation_id=$1`, shared.Invitation.ID, team.Data.ID).Scan(&inherited))
	require.True(t, inherited)
	require.Contains(t, f.call(owner, "GET", invites+"?page_size=3", "", 200), `"used_count":2`)
	require.Contains(t, f.call(owner, "GET", path, "", 200), `"member_count":3`)
	fresh := create(admin, `{"max_uses":1000}`)
	claim(member, fresh, 200)
	revoke(admin, fresh, 200)
	preview("", fresh, "INVITATION_REVOKED")
	claim(owner, fresh, 400)
	expired := create(owner, `{}`)
	f.exec(`UPDATE team_invitations SET expires_at=now()-interval '1 minute' WHERE id=$1`, expired.Invitation.ID)
	preview("", expired, "INVITATION_EXPIRED")
	claim(member, expired, 400)
	stale := create(admin, `{}`)
	peer := fmt.Sprintf("%s/members/%d", path, adminID)
	f.call(owner, "PATCH", peer, `{"role":"member"}`, 200)
	f.call(owner, "PATCH", peer, `{"role":"admin"}`, 200)
	preview("", stale, "INVITATION_REVOKED")
	claim(member, stale, 400)
	targetID := f.newUser("decline@fixture.example")
	target := f.token(targetID)
	decline := create(owner, `{"invitee_email":"Decline@fixture.example"}`)
	f.call(target, "POST", fmt.Sprintf("/invitations/%d/decline", decline.Invitation.ID), "", 200)
	claim(target, decline, 400)
	elevated := create(owner, `{"role":"admin"}`)
	revoke(admin, elevated, 400)
	f.exec(`WITH site AS (INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'invite-site') RETURNING id) UPDATE users SET subsite_id=site.id FROM site WHERE users.id=$2`, f.UserID, targetID)
	f.call(target, "GET", "/invitations/preview?token="+elevated.Token, "", 403)
	claim(target, elevated, 403)
	revoke(owner, elevated, 200)
}

func (f teamHTTPFixture) enableTOTP(t *testing.T, userID int64, password string) func() string {
	t.Helper()
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTotpEnabled, "true"))
	require.NoError(t, settings.Set(ctx, service.SettingKeyEmailVerifyEnabled, "false"))
	setup, err := f.factors.InitiateSetup(ctx, userID, "", password)
	require.NoError(t, err)
	generateCode := func() string {
		t.Helper()
		code, err := totp.GenerateCode(setup.Secret, time.Now())
		require.NoError(t, err)
		return code
	}
	require.NoError(t, f.factors.CompleteSetup(ctx, userID, generateCode(), setup.SetupToken))
	return generateCode
}

func TestTeamOwnershipHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	target := f.newUser("recipient@fixture.example")
	outsider := f.newUser("outsider@fixture.example")
	password := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	f.exec(`UPDATE users SET password_hash=$1 WHERE id IN ($2,$3)`, string(hash), f.UserID, target)
	owner, member := f.token(f.UserID), f.token(target)
	teamPath := fmt.Sprintf("/%d", f.TeamID)
	path := teamPath + "/transfer-ownership"
	body := func(id int64) string { return fmt.Sprintf(`{"target_user_id":%d,"password":%q}`, id, password) }
	transfer := func(want int) string { t.Helper(); return f.call(owner, "POST", path, body(target), want) }
	f.call("", "POST", path, body(target), 401)
	f.call(owner, "POST", path, body(f.UserID), 400)
	f.call(owner, "POST", path, fmt.Sprintf(`{"target_user_id":%d,"password":"wrong"}`, target), 401)
	transfer(403)
	f.exec(`INSERT INTO team_members(team_id,user_id,quota_used,quota_limit) VALUES($1,$2,1,5)`, f.TeamID, target)
	f.call(member, "POST", path, body(f.UserID), 403)
	f.exec(`UPDATE team_members SET status='suspended' WHERE user_id=$1`, target)
	transfer(403)
	f.exec(`UPDATE team_members SET status='active' WHERE user_id=$1`, target)
	f.exec(`WITH site AS (INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'transfer-site') RETURNING id) UPDATE users SET subsite_id=site.id FROM site WHERE users.id=$2`, f.UserID, target)
	transfer(403)
	f.exec(`UPDATE users SET subsite_id=NULL WHERE id=$1`, target)
	busy := func() { t.Helper(); require.Contains(t, transfer(409), "TEAM_TRANSFER_BUSY") }
	busy()
	f.exec(`UPDATE teams SET balance=0,frozen_balance=1 WHERE id=$1`, f.TeamID)
	busy()
	f.exec(`UPDATE teams SET frozen_balance=0 WHERE id=$1`, f.TeamID)
	f.exec(`INSERT INTO team_request_leases(id,team_id,user_id,api_key_id) VALUES('transfer',$1,$2,$3)`, f.TeamID, f.UserID, f.KeyID)
	busy()
	f.exec(`DELETE FROM team_request_leases WHERE id='transfer'`)
	f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at) VALUES('transfer',$1,'test',2,'{}',now())`, f.KeyID)
	for _, state := range []string{"pending", "applied", "blocked"} {
		f.exec(`UPDATE usage_billing_events SET state=$1 WHERE request_id='transfer'`, state)
		busy()
	}
	f.exec(`UPDATE usage_billing_events SET state='complete' WHERE request_id='transfer'`)
	// Local accounting rows only. Neither a keyless job nor a legacy key-only
	// hold may be overlooked when ownership changes.
	f.exec(`INSERT INTO batch_image_jobs(batch_id,user_id,team_id,provider,model,item_count) VALUES('transfer',$1,$2,'fixture','fixture',1)`, f.UserID, f.TeamID)
	busy()
	f.exec(`UPDATE batch_image_jobs SET status='cancelled' WHERE batch_id='transfer'`)
	f.exec(`INSERT INTO batch_image_money_holds(batch_id,user_id,api_key_id,hold_amount,state) VALUES('transfer',$1,$2,1,'held')`, f.UserID, f.KeyID)
	busy()
	f.exec(`UPDATE batch_image_money_holds SET state='released' WHERE batch_id='transfer'`)
	f.exec(`INSERT INTO teams(owner_user_id,name) SELECT $1,'full' FROM generate_series(1,10)`, target)
	require.Contains(t, transfer(403), "TEAM_LIMIT_REACHED")
	f.exec(`UPDATE teams SET deleted_at=now() WHERE owner_user_id=$1`, target)
	invites := teamPath + "/invitations"
	f.call(owner, "POST", invites, fmt.Sprintf(`{"role":"admin","invitee_user_id":%d}`, outsider), 200)
	invited := f.newUser("next-member@fixture.example")
	f.call(owner, "POST", invites, fmt.Sprintf(`{"invitee_user_id":%d}`, invited), 200)
	check := func(wantOwner int64, oldRole, newRole, invite string) {
		t.Helper()
		var matches bool
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT t.owner_user_id=$2 AND a.role=$3 AND b.role=$4 AND i.status=$5 AND
 b.quota_used=1 AND b.quota_limit=5 AND t.balance=0 AND t.frozen_balance=0 AND k.status='active' AND k.team_id=t.id AND k.user_id=a.user_id
 FROM teams t JOIN team_members a ON a.team_id=t.id AND a.user_id=$6 JOIN team_members b ON b.team_id=t.id AND b.user_id=$7
 JOIN team_invitations i ON i.team_id=t.id AND i.role='admin' JOIN api_keys k ON k.id=$8 WHERE t.id=$1`, f.TeamID, wantOwner, oldRole, newRole, invite, f.UserID, target, f.KeyID).Scan(&matches))
		require.True(t, matches)
	}
	f.exec(`ALTER TABLE teams ADD CONSTRAINT team_transfer_failure CHECK (name <> 'billing-team') NOT VALID`)
	transfer(500)
	f.exec(`ALTER TABLE teams DROP CONSTRAINT team_transfer_failure`)
	check(f.UserID, "owner", "member", "pending")
	users := repository.NewUserRepository(f.Client, f.DB)
	actor, err := users.GetByID(ctx, f.UserID)
	require.NoError(t, err)
	generateCode := f.enableTOTP(t, f.UserID, password)
	_, err = f.teams.TransferOwnership(ctx, actor, f.TeamID, target)
	require.ErrorIs(t, err, service.ErrTeamForbidden)
	transfer(403)
	verified := func(code string) string {
		return fmt.Sprintf(`{"target_user_id":%d,"verification":{"method":"totp","password":%q,"code":%q}}`, target, password, code)
	}
	require.Contains(t, f.call(owner, "POST", path, verified("invalid"), 400), "TOTP_INVALID_CODE")
	claims, err := f.auth.ValidateToken(owner)
	require.NoError(t, err)
	require.NotEmpty(t, claims.SessionID)
	_, err = f.factors.VerifyStepUp(ctx, f.UserID, claims.SessionID, generateCode())
	require.NoError(t, err)
	other := f.token(f.UserID)
	f.call(other, "POST", path, body(target), 403)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	require.Contains(t, transfer(403), "TEAMS_DISABLED")
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	require.Contains(t, transfer(200), `"my_role":"admin"`)
	check(target, "admin", "owner", "revoked")
	f.call(owner, "PATCH", teamPath, `{"max_members":25}`, 403)
	require.Contains(t, f.call(member, "PATCH", teamPath, `{"max_members":25}`, 200), `"my_role":"owner"`)
	var inviteID int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT id FROM team_invitations WHERE team_id=$1 AND invitee_user_id=$2`, f.TeamID, invited).Scan(&inviteID))
	f.call(f.token(invited), "POST", fmt.Sprintf("/invitations/%d/accept", inviteID), "", 200)
	// The former owner can receive the team back as an administrator. A
	// second session with no grant must supply its own valid second factor.
	f.call(member, "POST", path, body(f.UserID), 200)
	f.call(other, "POST", path, verified(generateCode()), 200)
	check(target, "admin", "owner", "revoked")
}

func TestTeamOwnershipConcurrency(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, f.UserID)
	require.NoError(t, err)
	first, second := f.newUser("first@fixture.example"), f.newUser("second@fixture.example")
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	f.exec(`INSERT INTO team_members(team_id,user_id) VALUES($1,$2),($1,$3)`, f.TeamID, first, second)
	results := make(chan error, 2)
	for _, id := range []int64{first, second} {
		go func() { _, err := f.teams.TransferOwnership(ctx, actor, f.TeamID, id); results <- err }()
	}
	expectOne := func(other error) {
		t.Helper()
		a, b := <-results, <-results
		if a != nil {
			a, b = b, a
		}
		require.NoError(t, a)
		require.ErrorIs(t, b, other)
	}
	expectOne(service.ErrTeamForbidden)
	// A transfer and creation compete for the same last slot.
	name := "next"
	team, err := f.teams.CreateTeam(ctx, f.UserID, service.TeamSettings{Name: &name})
	require.NoError(t, err)
	recipient := f.newUser("last-slot@fixture.example")
	f.exec(`INSERT INTO team_members(team_id,user_id) VALUES($1,$2)`, team.ID, recipient)
	f.exec(`INSERT INTO teams(owner_user_id,name) SELECT $1,'existing' FROM generate_series(1,9)`, recipient)
	go func() { _, err := f.teams.TransferOwnership(ctx, actor, team.ID, recipient); results <- err }()
	go func() {
		_, err := f.teams.CreateTeam(ctx, recipient, service.TeamSettings{Name: &name})
		results <- err
	}()
	expectOne(service.ErrTeamLimitReached)
	var count int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM teams WHERE owner_user_id=$1`, recipient).Scan(&count))
	require.Equal(t, 10, count)
}

func TestTeamWalletLedgerHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	owner := f.token(f.UserID)
	adminID := f.newUser("manager@fixture.example")
	admin := f.token(adminID)
	formerID := f.newUser("former@fixture.example")
	outsider := f.token(formerID)
	f.exec(`INSERT INTO team_members(team_id,user_id) VALUES($1,$2)`, f.TeamID, adminID)
	team := fmt.Sprintf("/%d", f.TeamID)
	path := team + "/wallet/ledger"
	memberPath := fmt.Sprintf("%s/members/%d", team, adminID)
	f.call("", "GET", path, "", 401)
	f.call(outsider, "GET", path, "", 404)
	f.call(admin, "GET", path, "", 403)
	require.Contains(t, f.call(owner, "GET", path, "", 200), `"items":[]`)
	f.call(owner, "PATCH", memberPath, `{"role":"admin"}`, 200)
	f.exec(`INSERT INTO team_wallet_ledger(team_id,actor_user_id,action,amount,team_balance_after,user_balance_after,ref_id,note,created_at) VALUES
 ($1,$4,'deposit',1,1,123,'former','',now()-interval '1 hour'),
 ($1,$2,'deposit',18.12345678,19.12345678,999999999999.12345678,'owner','credit',now()),
 ($1,$3,'withdraw',-0.12345678,19,72.00000001,'manager','debit',now()),
 ($1,$3,'admin_adjust',1,20,777,'platform','adjust',now())`, f.TeamID, f.UserID, adminID, formerID)
	f.exec(`WITH site AS (INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'wallet-site') RETURNING id) UPDATE users SET subsite_id=site.id FROM site WHERE users.id=$2`, f.UserID, formerID)
	f.exec(`WITH other AS (INSERT INTO teams(owner_user_id,name) VALUES($1,'other') RETURNING id)
 INSERT INTO team_wallet_ledger(team_id,actor_user_id,action,amount,team_balance_after,ref_id) SELECT id,$1,'deposit',4,4,'outside' FROM other`, f.UserID)
	page := func(token string, n int) []service.TeamWalletLedgerEntry {
		t.Helper()
		raw := f.call(token, "GET", fmt.Sprintf("%s?page=%d&page_size=2", path, n), "", 200)
		var response struct {
			Data struct {
				Items []service.TeamWalletLedgerEntry `json:"items"`
				Total int                             `json:"total"`
				Pages int                             `json:"pages"`
				Page  int                             `json:"page"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &response))
		require.NotContains(t, raw, "outside")
		require.NotContains(t, raw, "former@fixture.example")
		require.Equal(t, 4, response.Data.Total)
		require.Equal(t, 2, response.Data.Pages)
		require.Equal(t, n, response.Data.Page)
		require.NotNil(t, response.Data.Items)
		return response.Data.Items
	}
	first := page(owner, 1)
	require.Len(t, first, 2)
	require.Equal(t, "platform", first[0].RefID)
	require.Equal(t, "admin", first[0].ActorUsername)
	require.Empty(t, first[0].ActorEmail)
	require.Nil(t, first[0].UserBalanceAfter)
	require.Equal(t, "manager", first[1].RefID)
	require.Equal(t, "manager@fixture.example", first[1].ActorEmail)
	require.Equal(t, "-0.12345678", first[1].Amount.String())
	require.Nil(t, first[1].UserBalanceAfter)
	second := page(owner, 2)
	require.Len(t, second, 2)
	require.Equal(t, "owner", second[0].RefID)
	require.Equal(t, "19.12345678", second[0].TeamBalanceAfter.String())
	require.NotNil(t, second[0].UserBalanceAfter)
	require.Equal(t, "999999999999.12345678", second[0].UserBalanceAfter.String())
	require.Empty(t, second[1].ActorEmail)
	require.Empty(t, second[1].ActorUsername)
	require.Empty(t, page(owner, 3))
	managed := page(admin, 1)
	require.Len(t, managed, 2)
	require.Nil(t, managed[0].UserBalanceAfter)
	require.NotNil(t, managed[1].UserBalanceAfter)
	require.Equal(t, "72.00000001", managed[1].UserBalanceAfter.String())
	require.Nil(t, page(admin, 2)[0].UserBalanceAfter)
	f.call(owner, "PATCH", memberPath, `{"role":"member"}`, 200)
	f.call(admin, "GET", path, "", 403)
	require.Contains(t, f.call(owner, "GET", team, "", 200), `"balance":20`)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	require.Contains(t, f.call(owner, "GET", path, "", 403), "TEAMS_DISABLED")
}

func TestTeamUsageHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	owner := f.token(f.UserID)
	memberID := f.newUser("usage-member@fixture.example")
	thirdID := f.newUser("usage-former@fixture.example")
	otherID := f.newUser("usage-other@fixture.example")
	member, third, other := f.token(memberID), f.token(thirdID), f.token(otherID)
	f.exec(`INSERT INTO team_members(team_id,user_id) VALUES($1,$2),($1,$3)`, f.TeamID, memberID, thirdID)
	path := fmt.Sprintf("/%d/usage/", f.TeamID)
	read := func(token, route, query string, want int) string {
		t.Helper()
		return f.call(token, "GET", path+route+query, "", want)
	}
	summary := func(token, query string) service.TeamUsageSummary {
		t.Helper()
		var result struct {
			Data service.TeamUsageSummary `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(read(token, "summary", query, 200)), &result))
		return result.Data
	}
	read("", "members", "", 401)
	read(other, "summary", "", 404)
	for _, bad := range []string{"?start_date=2026-02-29", "?end_date=foo", "?start_date=2026-03-02&end_date=2026-03-01", "?start_date=2024-01-01&end_date=2025-01-01", "?end_date=0001-01-01"} {
		read(owner, "members", bad, 400)
	}
	empty := summary(owner, "?end_date=2024-03-01")
	require.Equal(t, "2024-02-01", empty.StartDate)
	require.Equal(t, "2024-03-01", empty.EndDate)
	require.NotNil(t, empty.Members)
	require.Empty(t, empty.Members)
	require.Equal(t, "0", empty.ActualCost.String())
	require.Contains(t, read(owner, "members", "?start_date=2024-01-01&end_date=2024-12-31", 200), `"items":[]`)
	f.exec(`INSERT INTO team_usage_daily(team_id,user_id,bucket_date,requests,input_tokens,output_tokens,cache_tokens,total_cost,actual_cost) VALUES
 ($1,$2,'2026-01-31',90,0,0,0,90,90), ($1,$2,'2026-02-01',2,3,4,5,1,0.00000001),
 ($1,$3,'2026-02-01',3,4,5,6,2,1.12345678), ($1,$3,'2026-02-02',4,5,6,7,3,0.2),
 ($1,$4,'2026-02-02',5,6,7,8,4,1.32345678), ($1,$3,'2026-02-03',90,0,0,0,90,90)`, f.TeamID, f.UserID, memberID, thirdID)
	f.exec(`WITH other AS (INSERT INTO teams(owner_user_id,name) VALUES($1,'unrelated') RETURNING id)
 INSERT INTO team_usage_daily(team_id,user_id,bucket_date,requests,actual_cost) SELECT id,$2,'2026-02-01',100,100 FROM other`, otherID, memberID)
	const window = "?start_date=2026-02-01&end_date=2026-02-02"
	mine := summary(member, window)
	require.Len(t, mine.Members, 1)
	require.Equal(t, memberID, mine.Members[0].UserID)
	require.EqualValues(t, 7, mine.Requests)
	require.Equal(t, "1.32345678", mine.ActualCost.String())
	require.Equal(t, mine.TeamUsageTotals, mine.Members[0].TeamUsageTotals)
	require.NotContains(t, read(member, "members", window, 200), "usage-former")
	f.call(owner, "DELETE", fmt.Sprintf("/%d/members/%d", f.TeamID, thirdID), "", 200)
	read(third, "members", window, 404)
	all := summary(owner, window)
	require.Equal(t, f.TeamID, all.TeamID)
	require.Len(t, all.Members, 3)
	require.Equal(t, []int64{14, 18, 22, 26}, []int64{all.Requests, all.InputTokens, all.OutputTokens, all.CacheTokens})
	require.Equal(t, "10.00000000", all.TotalCost.String())
	require.Equal(t, "2.64691357", all.ActualCost.String())
	require.Equal(t, memberID, all.Members[0].UserID)
	require.Equal(t, "usage-member@fixture.example", all.Members[0].Email)
	require.Equal(t, thirdID, all.Members[1].UserID)
	require.Empty(t, all.Members[1].Email)
	require.Equal(t, "removed", all.Members[1].Status)
	f.call(owner, "PATCH", fmt.Sprintf("/%d/members/%d", f.TeamID, memberID), `{"role":"admin"}`, 200)
	var breakdown struct {
		Data struct {
			Items []service.TeamMemberUsageItem `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(read(member, "members", window, 200)), &breakdown))
	require.Equal(t, summary(owner, window).Members, breakdown.Data.Items)
	f.exec(`UPDATE team_members SET status='suspended' WHERE user_id=$1`, memberID)
	read(member, "summary", window, 404)
	f.exec(`WITH site AS (INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'usage-site') RETURNING id) UPDATE users SET subsite_id=site.id FROM site WHERE users.id=$2`, f.UserID, memberID)
	masked := summary(owner, window)
	require.Equal(t, all.TeamUsageTotals, masked.TeamUsageTotals)
	require.Empty(t, masked.Members[0].Email)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	read(owner, "summary", window, 403)
}
