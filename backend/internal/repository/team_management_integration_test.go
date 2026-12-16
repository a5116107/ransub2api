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
	exec(`INSERT INTO team_members(team_id,user_id,quota_limit,quota_used) VALUES($1,$2,7,2.75)`, d.ID, otherID)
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
	call(owner, "PATCH", peer, `{"role":"admin","quota_limit":8}`, 400)
	call(owner, "PATCH", peer, `{"quota_limit":1e-9}`, 400)
	require.Contains(t, call(owner, "PATCH", peer, `{"quota_limit":9}`, 200), `"quota_used":2.75000000`)
	require.Contains(t, call(owner, "GET", members, "", 200), `"quota_limit":9.00000000`)

	exec(`UPDATE team_members SET role='admin' WHERE team_id=$1 AND user_id=$2`, d.ID, otherID)
	call(other, "PATCH", path, `{"description":"edited","daily_limit_usd":0.12345678}`, 200)
	call(other, "PATCH", peer, `{"quota_limit":8}`, 403)
	call(other, "PATCH", ownerPath, `{"quota_limit":8}`, 403)
	call(other, "PATCH", path, `{"clear_daily_limit":true}`, 403)
	call(other, "PATCH", path, `{"max_members":12}`, 403)
	call(other, "PATCH", path, `{"status":"disabled"}`, 403)
	exec(`UPDATE team_members SET status='suspended' WHERE team_id=$1 AND user_id=$2`, d.ID, otherID)
	call(other, "GET", path, "", 404)
	require.Contains(t, call(other, "GET", "", "", 200), `"items":[]`)
	call(other, "GET", members, "", 404)
	var siteID int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'management-site') RETURNING id`, f.UserID).Scan(&siteID))
	exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, siteID, otherID)
	call(other, "GET", "", "", 403)
	call(other, "POST", "", `{"name":"tenant"}`, 403)
	call(owner, "PATCH", peer, `{"quota_limit":8}`, 403)
	require.NotContains(t, call(owner, "GET", members, "", 200), "management@fixture.example")
	group := &service.Group{Name: "team-management", Platform: service.PlatformOpenAI, RateMultiplier: 1, Status: "active", SubscriptionType: "standard"}
	require.NoError(t, repository.NewGroupRepository(f.Client, f.DB).Create(ctx, group))
	exec(`UPDATE api_keys SET group_id=$1 WHERE id=$2`, group.ID, f.KeyID)
	store := repository.NewAPIKeyRepository(f.Client, f.DB).(interface {
		ReserveTeamUsageFunding(context.Context, service.TeamUsageFundingScope, float64) (service.UsageKeyLimits, error)
		ReleaseTeamUsageFunding(context.Context, service.TeamUsageFundingScope) error
	})
	scope := service.TeamUsageFundingScope{TeamID: f.TeamID, APIKeyID: f.KeyID, UserID: f.UserID, GroupID: group.ID, LeaseID: uuid.NewString()}
	funded := fmt.Sprintf("/%d", f.TeamID)
	_, err := store.ReserveTeamUsageFunding(ctx, scope, 1)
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
	call(owner, "PATCH", funded, `{"status":"disabled"}`, 200)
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
