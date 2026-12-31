//go:build integration

package repository_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func appString(t *testing.T, data map[string]any, field string) string {
	t.Helper()
	value, ok := data[field].(string)
	require.True(t, ok, "expected string field %s", field)
	require.NotEmpty(t, value, "empty field %s", field)
	return value
}

// Use only a disposable local database, never the service configuration.
func TestAppOAuthPostgres(t *testing.T) {
	f := repository.NewTeamFundingHTTPFixture(t)
	conn, client := f.DB, f.Client
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	conn.SetMaxOpenConns(1)
	cfg := &config.Config{}
	keys := service.NewAPIKeyService(repository.NewAPIKeyRepository(client, conn), repository.NewUserRepository(client, conn), repository.NewGroupRepository(client, conn), repository.NewUserSubscriptionRepository(client), nil, nil, cfg)
	s := service.NewAppOAuthService(conn, keys)
	keys.AppOAuth = s
	var uid, group int64
	require.NoError(t, conn.QueryRow(`INSERT INTO users(email,password_hash) VALUES('fixture@example.invalid','unused') RETURNING id`).Scan(&uid))
	require.NoError(t, conn.QueryRow(`INSERT INTO groups(name,platform) VALUES('app-fixture','openai') RETURNING id`).Scan(&group))
	scopes := "profile models:read inference:invoke usage:read balance:read offline_access"
	a := service.OAuthApp{ClientID: "first", Name: "Test", Launch: "https://app.example/start", Redirects: []string{"https://app.example/callback"}, Allowed: strings.Fields(scopes), Status: "active", Consent: "auto", GroupID: group, Model: "test", Models: []string{"test"}, AutoKey: true}
	secret, err := s.Save(ctx, "", "create", a)
	require.NoError(t, err)
	a.ClientID = "second"
	second, err := s.Save(ctx, "", "create", a)
	require.NoError(t, err)
	verifier := strings.Repeat("a", 43)
	digest := sha256.Sum256([]byte(verifier))
	r := service.AppRequest{ClientID: "first", Response: "code", Redirect: a.Redirects[0], State: "opaque", Scope: scopes, Challenge: base64.RawURLEncoding.EncodeToString(digest[:]), Method: "S256"}
	issue := func(approve, confirm bool) url.Values {
		t.Helper()
		preview, e := s.Preview(ctx, uid, r)
		require.NoError(t, e)
		require.Equal(t, confirm, preview["needs_confirmation"])
		req := appString(t, preview, "request_id")
		_, e = s.Decision(ctx, uid+1, req, true)
		require.Error(t, e)
		cb, e := s.Decision(ctx, uid, req, approve)
		require.NoError(t, e)
		u, e := url.Parse(cb)
		require.NoError(t, e)
		require.Equal(t, r.State, u.Query().Get("state"))
		if !approve {
			require.Equal(t, "access_denied", u.Query().Get("error"))
		}
		return url.Values{"grant_type": {"authorization_code"}, "code": {u.Query().Get("code")}, "redirect_uri": {r.Redirect}, "code_verifier": {verifier}}
	}
	count := func(n int) {
		t.Helper()
		var actual int
		require.NoError(t, conn.QueryRow(`SELECT count(*) FROM api_keys WHERE key LIKE 'app:%'`).Scan(&actual))
		require.Equal(t, n, actual)
	}
	bad := r
	bad.Redirect += "/"
	_, err = s.Preview(ctx, uid, bad)
	require.Error(t, err)
	issue(false, false)
	count(0)
	expired := issue(true, false)
	_, err = conn.Exec(`UPDATE oauth_app_codes SET expires_at=now()-interval '1 second'`)
	require.NoError(t, err)
	_, err = s.Token(ctx, "first", secret, expired, false)
	require.Error(t, err)
	count(0)
	form := issue(true, false)
	_, err = s.Token(ctx, "second", second, form, false)
	require.Error(t, err)
	form.Set("code_verifier", strings.Repeat("b", 43))
	_, err = s.Token(ctx, "first", secret, form, false)
	require.Error(t, err)
	count(0)
	form.Set("code_verifier", verifier)
	form.Set("scope", "profile")
	_, err = s.Token(ctx, "first", secret, form, false)
	require.EqualError(t, err, "invalid_scope")
	form.Del("scope")
	count(0)
	forms := []url.Values{form, issue(true, false), issue(true, false)}
	conn.SetMaxOpenConns(6)
	results := make([]map[string]any, len(forms))
	errs := make([]error, len(forms))
	var wg sync.WaitGroup
	for i := range forms {
		wg.Go(func() { results[i], errs[i] = s.Token(ctx, "first", secret, forms[i], false) })
	}
	wg.Wait()
	for _, e := range errs {
		require.NoError(t, e)
	}
	count(1)
	singleWinner := func(f url.Values) map[string]any {
		t.Helper()
		var results [3]map[string]any
		var errs [3]error
		for i := range results {
			wg.Go(func() { results[i], errs[i] = s.Token(ctx, "first", secret, f, false) })
		}
		wg.Wait()
		var winner map[string]any
		for i, e := range errs {
			if e == nil {
				require.Nil(t, winner)
				winner = results[i]
			} else {
				require.EqualError(t, e, "invalid_grant")
			}
		}
		require.NotNil(t, winner)
		return winner
	}
	winner := singleWinner(issue(true, false))
	winner = singleWinner(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {appString(t, winner, "refresh_token")}})
	// Token exchange and refresh must also progress with one pool connection.
	conn.SetMaxOpenConns(1)
	_, err = s.Token(ctx, "first", secret, issue(true, false), false)
	require.NoError(t, err)
	_, err = s.Token(ctx, "first", secret, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {appString(t, winner, "refresh_token")}}, false)
	require.NoError(t, err)
	conn.SetMaxOpenConns(6)
	count(1)
	_, err = s.Token(ctx, "first", secret, form, false)
	require.Error(t, err)
	access := appString(t, results[0], "access_token")
	t.Run("browser gateway grants rotate with their session", func(t *testing.T) {
		const origin = "https://app.example"
		t.Setenv("SUB2API_BROWSER_ORIGIN", origin)
		t.Setenv("SUB2API_BROWSER_CLIENT_ID", "first")
		code := issue(true, false)
		code.Set("browser_origin", origin)
		t.Setenv("SUB2API_BROWSER_CLIENT_ID", "second")
		_, e := s.Token(ctx, "first", secret, code, false)
		require.EqualError(t, e, "invalid_client")
		t.Setenv("SUB2API_BROWSER_CLIENT_ID", "first")
		pair, e := s.Token(ctx, "first", secret, code, false)
		require.NoError(t, e)
		browser := appString(t, pair, "browser_token")
		_, e = s.AuthenticateGateway(ctx, browser, origin)
		require.NoError(t, e)
		_, e = s.Authenticate(ctx, browser)
		require.Error(t, e)
		_, e = s.AuthenticateGateway(ctx, browser, "https://other.example")
		require.Error(t, e)
		refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {appString(t, pair, "refresh_token")}, "browser_origin": {origin}}
		next, e := s.Token(ctx, "first", secret, refresh, false)
		require.NoError(t, e)
		_, e = s.AuthenticateGateway(ctx, browser, origin)
		require.Error(t, e)
		_, e = s.AuthenticateGateway(ctx, appString(t, next, "browser_token"), origin)
		require.NoError(t, e)
		_, e = s.Token(ctx, "first", secret, url.Values{"token": {appString(t, next, "access_token")}}, true)
		require.NoError(t, e)
		_, e = s.AuthenticateGateway(ctx, appString(t, next, "browser_token"), origin)
		require.Error(t, e)
	})
	t.Run("icon changes preserve consent and pending exchanges", func(t *testing.T) {
		before, e := s.Authenticate(ctx, access)
		require.NoError(t, e)
		code := issue(true, false)
		edit := a
		edit.ClientID = "first"
		edit.Icon = "builtin:chat:#2563eb"
		edit.Parents = []string{}
		_, e = s.Save(ctx, "first", "update", edit)
		require.NoError(t, e)
		edit.Icon = "https://cdn.example/icon.png"
		edit.Quota = 100
		_, e = s.Save(ctx, "first", "icon", edit)
		require.NoError(t, e)
		after, e := s.Authenticate(ctx, access)
		require.NoError(t, e)
		require.Equal(t, before.Key.ID, after.Key.ID)
		grants, e := s.Grants(ctx, uid, "")
		require.NoError(t, e)
		require.Len(t, grants, 1)
		require.Equal(t, edit.Icon, grants[0]["icon"])
		preview, e := s.Preview(ctx, uid, r)
		require.NoError(t, e)
		require.Equal(t, edit.Icon, preview["icon"])
		require.Equal(t, a.Quota, preview["quota"])
		require.Equal(t, false, preview["needs_confirmation"])
		exchanged, e := s.Token(ctx, "first", secret, code, false)
		require.NoError(t, e)
		_, e = s.Token(ctx, "first", secret, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {appString(t, exchanged, "refresh_token")}}, false)
		require.NoError(t, e)
		count(1)
	})
	t.Run("HTTP", func(t *testing.T) {
		cache := f.Redis
		router := gin.New()
		cfg.Server.FrontendURL = "https://site.example"
		settingsRepo := repository.NewSettingRepository(client)
		require.NoError(t, settingsRepo.Set(ctx, fmt.Sprintf("admin_compliance_acknowledgement:%d", uid), fmt.Sprintf(`{"version":%q}`, service.AdminComplianceVersion)))
		settings := service.NewSettingService(settingsRepo, cfg)
		next := func(c *gin.Context) { c.Next() }
		h := &handler.Handlers{Admin: &handler.AdminHandlers{Account: &admin.AccountHandler{}}}
		browser := func(c *gin.Context) {
			if c.GetHeader("Authorization") != "Bearer browser" {
				c.AbortWithStatus(401)
				return
			}
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: uid})
			c.Next()
		}
		routes.RegisterAppOAuth(router.Group("/api/v1"), s, h, browser, browser, next, next, settings, nil, cache)
		clientID := "first"
		call := func(method, path, auth, body string, status int) *httptest.ResponseRecorder {
			t.Helper()
			w := httptest.NewRecorder()
			req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
			if path == "app-oauth/token" {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.SetBasicAuth(clientID, auth)
			} else {
				req.Header.Set("Authorization", "Bearer "+auth)
				req.Header.Set("Content-Type", "application/json")
			}
			router.ServeHTTP(w, req)
			require.Equal(t, status, w.Code, path)
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			return w
		}
		call("POST", "app-oauth/preview", access, "{}", 401)
		call("GET", "app-oauth/me", "browser", "", 401)
		call("GET", "app-oauth/me?user_id=7", access, "", 400)
		call("GET", "app-oauth/apps/first", "browser", "", 200)
		call("GET", "user/app-grants", "browser", "", 200)
		call("PUT", "admin/oauth-apps/first/icon", access, `{"icon":""}`, 401)
		for _, body := range []string{`{}`, `{"icon":null}`, `{"icon":"","quota":3}`, `{"icon":"http://example.com"}`} {
			call("PUT", "admin/oauth-apps/first/icon", "browser", body, 400)
		}
		call("PUT", "admin/oauth-apps/first/icon", "browser", `{"icon":""}`, 200)
		call("POST", "app-oauth/token", secret, "code=a&code=b", 400)
		httpCode := issue(true, false)
		call("POST", "app-oauth/token", "wrong", httpCode.Encode(), 401)
		w := call("POST", "app-oauth/token", secret, httpCode.Encode(), 200)
		var tokens struct {
			Access string `json:"access_token"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tokens))
		require.NotEmpty(t, tokens.Access)
		me := call("GET", "app-oauth/me", tokens.Access, "", 200)
		require.Contains(t, me.Body.String(), `"client_id":"first"`)
		require.NotContains(t, me.Body.String(), "app:")
		require.NotContains(t, me.Body.String(), secret)

		t.Run("browser exchange", func(t *testing.T) {
			const origin = "https://app.example"
			code := issue(true, false)
			code.Set("browser_origin", origin)
			t.Setenv("SUB2API_BROWSER_ORIGIN", "")
			t.Setenv("SUB2API_BROWSER_CLIENT_ID", "first")
			call("POST", "app-oauth/token", secret, code.Encode(), 401)
			t.Setenv("SUB2API_BROWSER_ORIGIN", origin)
			response := call("POST", "app-oauth/token", secret, code.Encode(), 200)
			var pair map[string]any
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &pair))
			browser := appString(t, pair, "browser_token")
			call("GET", "app-oauth/me", browser, "", 401)
			refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {appString(t, pair, "refresh_token")}}
			response = call("POST", "app-oauth/token", secret, refresh.Encode(), 200)
			require.NotContains(t, response.Body.String(), "browser_token")
			_, e := s.AuthenticateGateway(ctx, browser, origin)
			require.EqualError(t, e, "invalid_token")
		})

		// Drive a separate, profile-only grant entirely through the HTTP handlers.
		clientID = "http-profile"
		post := func(path string, payload any) map[string]any {
			t.Helper()
			body, err := json.Marshal(payload)
			require.NoError(t, err)
			w := call("POST", path, "browser", string(body), 200)
			var reply struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
			return reply.Data
		}
		created := post("admin/oauth-apps", service.OAuthApp{ClientID: clientID, Name: "Profile", Launch: a.Launch, Redirects: a.Redirects, Allowed: []string{"profile"}, Status: "active", Consent: "confirm"})
		profileSecret := appString(t, created, "client_secret")
		request := r
		request.ClientID, request.Scope = clientID, "profile"
		preview := post("app-oauth/preview", request)
		require.Equal(t, true, preview["needs_confirmation"])
		decision := post("app-oauth/decision", gin.H{"request_id": appString(t, preview, "request_id"), "approved": true})
		callback, err := url.Parse(appString(t, decision, "callback_url"))
		require.NoError(t, err)
		require.Equal(t, request.State, callback.Query().Get("state"))
		require.NotEmpty(t, callback.Query().Get("code"))
		form := url.Values{"grant_type": {"authorization_code"}, "code": {callback.Query().Get("code")}, "redirect_uri": {request.Redirect}, "code_verifier": {verifier}}
		exchange := call("POST", "app-oauth/token", profileSecret, form.Encode(), 200)
		var profileTokens map[string]any
		require.NoError(t, json.Unmarshal(exchange.Body.Bytes(), &profileTokens))
		require.NotContains(t, profileTokens, "refresh_token")
		profileAccess := appString(t, profileTokens, "access_token")
		profile := call("GET", "app-oauth/me", profileAccess, "", 200)
		require.Contains(t, profile.Body.String(), `"client_id":"http-profile"`)
		require.NotContains(t, profile.Body.String(), `"email"`)
		var grants struct {
			Data []struct {
				ID       int64  `json:"id"`
				ClientID string `json:"client_id"`
			} `json:"data"`
		}
		list := call("GET", "user/app-grants", "browser", "", 200)
		require.NoError(t, json.Unmarshal(list.Body.Bytes(), &grants))
		var grantID int64
		for _, grant := range grants.Data {
			if grant.ClientID == clientID {
				grantID = grant.ID
			}
		}
		require.Positive(t, grantID)
		call("DELETE", fmt.Sprintf("user/app-grants/%d", grantID), "browser", "", 200)
		call("GET", "app-oauth/me", profileAccess, "", 401)
		list = call("GET", "user/app-grants", "browser", "", 200)
		require.NotContains(t, list.Body.String(), clientID)
		require.Contains(t, list.Body.String(), `"client_id":"first"`)
		call("DELETE", "admin/oauth-apps/"+clientID, "browser", "", 200)
		count(1)
	})
	p, err := s.Authenticate(ctx, access)
	require.NoError(t, err)
	profile, err := s.Resource(ctx, p, "https://site.example", false, nil, nil)
	require.NoError(t, err)
	require.NotContains(t, profile, "email")
	require.Equal(t, fmt.Sprintf("u_%d", uid), profile["sub"])
	_, err = keys.Update(ctx, p.Key.ID, uid, service.UpdateAPIKeyRequest{})
	require.Error(t, err)
	require.Error(t, keys.Delete(ctx, p.Key.ID, uid))
	_, err = keys.GetByKey(ctx, p.Key.Key)
	require.Error(t, err)
	require.True(t, p.Allows("test"))
	require.False(t, p.Allows("other"))
	run := func(method, path, model string) int {
		router := gin.New()
		router.Handle(method, path, gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)), func(c *gin.Context) { c.Status(204) })
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(`{"model":"`+model+`"}`))
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		return w.Code
	}
	require.Equal(t, 204, run("GET", "/v1/models", ""))
	require.Equal(t, 403, run("POST", "/v1/messages", "other"))
	require.Equal(t, 403, run("POST", "/v1/chat/completions", "test"))
	require.Equal(t, 403, run("POST", "/v1/responses", "test"))
	_, err = conn.Exec(`UPDATE users SET balance=12.34 WHERE id=$1`, uid)
	require.NoError(t, err)
	require.Equal(t, 204, run("POST", "/v1/responses", "test"))
	require.Equal(t, 204, run("POST", "/v1/messages", "test"))
	personal := "aat_personal_key_fixture"
	require.NoError(t, keys.ValidateCustomKey(personal))
	require.Error(t, keys.ValidateCustomKey(access))
	_, err = conn.Exec(`INSERT INTO api_keys(user_id,key,name,group_id) VALUES($1,$2,'Personal',$3)`, uid, personal, group)
	require.NoError(t, err)
	var account int64
	require.NoError(t, conn.QueryRow(`INSERT INTO accounts(name,platform,type) VALUES('fixture','openai','apikey') RETURNING id`).Scan(&account))
	t.Run("model catalog only returns granted models", func(t *testing.T) {
		_, err := conn.Exec(`UPDATE accounts SET credentials='{"model_mapping":{"test":"test","other":"other"}}' WHERE id=$1`, account)
		require.NoError(t, err)
		_, err = conn.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, group)
		require.NoError(t, err)
		accounts := repository.NewAccountRepository(client, conn, nil)
		gateway := service.NewGatewayService(accounts, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		all, err := gateway.GetGroupModelCatalog(ctx, group, service.PlatformOpenAI)
		require.NoError(t, err)
		require.Contains(t, all, "other")
		h := handler.NewGatewayHandler(gateway, nil, nil, nil, nil, nil, nil, nil, keys, nil, nil, nil, nil, cfg, nil)
		router := gin.New()
		router.GET("/v1/models", gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)), h.Models)
		req := httptest.NewRequest("GET", "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+access)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code)
		var catalog struct {
			Data []struct{ ID, Protocol string } `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &catalog))
		require.Len(t, catalog.Data, 1)
		require.Equal(t, "test", catalog.Data[0].ID)
		require.Equal(t, "openai_responses", catalog.Data[0].Protocol)
	})
	start := time.Now().UTC().Truncate(time.Second)
	end := start.Add(time.Minute)
	billing, ok := repository.NewUsageBillingRepository(client, conn).(service.UsageSettlementRepository)
	require.True(t, ok, "billing repository must support usage settlement")
	command := &service.UsageBillingCommand{UserID: uid, APIKeyID: p.Key.ID, AccountID: account, RequestID: "stream-test", BalanceCost: 0.125, APIKeyQuotaCost: 0.125}
	log := &service.UsageLog{UserID: uid, APIKeyID: p.Key.ID, AccountID: account, GroupID: &group, RequestID: command.RequestID, Model: "test", Stream: true, ActualCost: 0.125, TotalCost: 0.125, RateMultiplier: 1, CreatedAt: start}
	for _, applied := range []bool{true, false} {
		result, e := billing.ApplyUsage(ctx, command, log)
		require.NoError(t, e)
		require.Equal(t, applied, result.Result.Applied)
	}
	usage, err := s.Resource(ctx, p, "", true, &start, &end)
	require.NoError(t, err)
	require.Equal(t, int64(1), usage["requests"])
	require.Equal(t, "0.1250000000", usage["app_actual_cost"])
	require.Equal(t, "12.21500000", usage["balance"])
	usage, err = s.Resource(ctx, p, "", true, nil, &start)
	require.NoError(t, err)
	require.Equal(t, int64(0), usage["requests"])
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {appString(t, results[1], "refresh_token")}}
	rotated, err := s.Token(ctx, "first", secret, refresh, false)
	require.NoError(t, err)
	_, err = s.Token(ctx, "first", secret, refresh, false)
	require.Error(t, err)
	_, err = s.Token(ctx, "first", secret, url.Values{"token": {appString(t, rotated, "access_token")}}, true)
	require.NoError(t, err)
	_, err = s.Authenticate(ctx, appString(t, rotated, "access_token"))
	require.Error(t, err)
	_, err = s.Authenticate(ctx, access)
	require.NoError(t, err)
	grants, err := s.Grants(ctx, uid, "")
	require.NoError(t, err)
	require.Len(t, grants, 1)
	grantID, ok := grants[0]["id"].(int64)
	require.True(t, ok)
	require.EqualError(t, s.Revoke(ctx, uid+1, "", grantID), "invalid_grant")
	require.EqualError(t, s.Revoke(ctx, 0, "second", grantID), "invalid_grant")
	pending := issue(true, false)
	t.Run("browser gateway rechecks queue ownership", func(t *testing.T) {
		const origin = "https://app.example"
		t.Setenv("SUB2API_BROWSER_ORIGIN", origin)
		t.Setenv("SUB2API_BROWSER_CLIENT_ID", "first")
		code := issue(true, false)
		code.Set("browser_origin", origin)
		pair, e := s.Token(ctx, "first", secret, code, false)
		require.NoError(t, e)
		browser := appString(t, pair, "browser_token")
		_, e = conn.Exec(`UPDATE api_keys SET concurrency_limit=1 WHERE id=$1`, p.Key.ID)
		require.NoError(t, e)
		router := gin.New()
		router.Use(middleware.CORS(config.CORSConfig{}), gin.HandlerFunc(middleware.ProvideVideoAwareKeyAuth(keys, nil, cfg, repository.NewVideoPrechargeRepository(conn))))
		router.GET("/v1/models", func(c *gin.Context) {
			groups, err := middleware.RefreshModelListingGroups(c)
			require.NoError(t, err)
			require.Len(t, groups, 1)
			require.Equal(t, p.Key.ID, groups[0].ID)
			c.Status(204)
		})
		videoHandler := func(c *gin.Context) {
			key, ok := middleware.GetAPIKeyFromContext(c)
			require.True(t, ok)
			require.Equal(t, service.PlatformQwen, key.Group.Platform)
			_, listing := middleware.GetModelListingGroups(c)
			require.False(t, listing, "video reads still require normal billing and task ownership")
			c.Status(204)
		}
		router.GET("/v1/videos/:request_id", videoHandler)
		router.GET("/v1/videos/:request_id/content", videoHandler)
		router.POST("/v1/chat/completions", func(c *gin.Context) {
			queue := service.NewConcurrencyService(nil)
			defer queue.StopAPIKeyQueue()
			limit, ok, err := queue.RevalidateAPIKeyQueueTurn(c.Request.Context())
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, 1, limit)
			_, err = s.Token(ctx, "first", secret, url.Values{"token": {appString(t, pair, "access_token")}}, true)
			require.NoError(t, err)
			_, ok, err = queue.RevalidateAPIKeyQueueTurn(c.Request.Context())
			require.True(t, ok)
			require.Error(t, err)
			c.Status(204)
		})
		call := func(t *testing.T, method, path, from, model string, status int) {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(`{"model":"`+model+`"}`))
			req.Header.Set("Authorization", "Bearer "+browser)
			req.Header.Set("Origin", from)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, status, w.Code, path)
			if status == 204 {
				require.Equal(t, origin, w.Header().Get("Access-Control-Allow-Origin"))
				require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
			}
		}
		call(t, "GET", "/v1/models", "", "", 401)
		call(t, "GET", "/v1/models", "https://other.example", "", 401)
		call(t, "GET", "/v1/models", origin, "", 204)
		call(t, "GET", "/v1/videos/panel", origin, "", 403)
		const task = "/v1/videos/video_proxy_40c2e3ad-221b-403d-a201-9ad631466efd"
		call(t, "GET", task, origin, "", 404)
		t.Run("Qwen uses the media owner lookup", func(t *testing.T) {
			_, err := conn.Exec(`UPDATE groups SET platform=$1 WHERE id=$2`, service.PlatformQwen, group)
			require.NoError(t, err)
			t.Cleanup(func() {
				_, err := conn.Exec(`UPDATE groups SET platform=$1 WHERE id=$2`, service.PlatformOpenAI, group)
				require.NoError(t, err)
			})
			call(t, "GET", task, origin, "", 204)
			call(t, "GET", task+"/content", origin, "", 204)
		})
		call(t, "POST", "/v1/chat/completions", origin, "other", 403)
		call(t, "POST", "/v1/chat/completions", origin, "test", 204)
		call(t, "GET", "/v1/models", origin, "", 401)
	})
	t.Run("queued request checks revocation", func(t *testing.T) {
		_, e := conn.Exec(`UPDATE api_keys SET concurrency_limit=1 WHERE id=$1`, p.Key.ID)
		require.NoError(t, e)
		router := gin.New()
		listingAccess := appString(t, results[2], "access_token")
		router.GET("/v1/models", gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)), func(c *gin.Context) {
			groups, err := middleware.RefreshModelListingGroups(c)
			require.NoError(t, err)
			require.Len(t, groups, 1)
			require.Equal(t, p.Key.ID, groups[0].ID)
			_, err = s.Token(ctx, "first", secret, url.Values{"token": {listingAccess}}, true)
			require.NoError(t, err)
			_, err = middleware.RefreshModelListingGroups(c)
			require.Error(t, err)
			c.Status(204)
		})
		listing := httptest.NewRequest("GET", "/v1/models", nil)
		listing.Header.Set("Authorization", "Bearer "+listingAccess)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, listing)
		require.Equal(t, 204, response.Code)
		router.POST("/v1/responses", gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)), func(c *gin.Context) {
			queue := service.NewConcurrencyService(nil)
			limit, ok, e := queue.RevalidateAPIKeyQueueTurn(c.Request.Context())
			require.NoError(t, e)
			require.True(t, ok)
			require.Equal(t, 1, limit)
			require.NoError(t, s.Revoke(ctx, uid, "", grantID))
			_, ok, e = queue.RevalidateAPIKeyQueueTurn(c.Request.Context())
			require.True(t, ok)
			require.Error(t, e)
			c.Status(204)
		})
		req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"test"}`))
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, 204, w.Code)
	})
	_, err = s.Token(ctx, "first", secret, pending, false)
	require.EqualError(t, err, "invalid_grant")
	_, err = s.Authenticate(ctx, access)
	require.Error(t, err)
	require.Equal(t, 401, run("GET", "/v1/models", ""))
	appToken := access
	access = personal
	require.Equal(t, 204, run("POST", "/v1/responses", "test"))
	access = appToken
	refresh.Set("refresh_token", appString(t, results[0], "refresh_token"))
	_, err = s.Token(ctx, "first", secret, refresh, false)
	require.Error(t, err)
	back, err := s.Token(ctx, "first", secret, issue(true, true), false)
	require.NoError(t, err)
	count(1)
	_, err = conn.Exec(`UPDATE api_keys SET status='disabled' WHERE id=$1`, p.Key.ID)
	require.NoError(t, err)
	_, err = s.Authenticate(ctx, appString(t, back, "access_token"))
	require.EqualError(t, err, "binding_disabled")
	status, _ := service.AppFailure(err)
	require.Equal(t, 409, status)
	issue(false, true)
	count(1)
	r.ClientID = "second"
	r.Scope = "models:read"
	t.Run("models-only grant has no billing key", func(t *testing.T) {
		tokens, e := s.Token(ctx, "second", second, issue(true, false), false)
		require.NoError(t, e)
		old := access
		defer func() { access = old }()
		access = appString(t, tokens, "access_token")
		require.Equal(t, 204, run("GET", "/v1/models", ""))
		require.Equal(t, 403, run("POST", "/v1/responses", "test"))
		count(1)
	})
	r.Scope = "profile"
	read, err := s.Token(ctx, "second", second, issue(true, true), false)
	require.NoError(t, err)
	require.NotContains(t, read, "refresh_token")
	count(1)
	ro, err := s.Authenticate(ctx, appString(t, read, "access_token"))
	require.NoError(t, err)
	_, err = s.Resource(ctx, ro, "", true, nil, nil)
	require.Error(t, err)
	r.Scope = scopes
	cfg.APIKeyCreate.MaxActivePerUser = 1
	_, err = s.Token(ctx, "second", second, issue(true, true), false)
	require.EqualError(t, err, "key_limit_reached")
	count(1)
	cfg.APIKeyCreate.MaxActivePerUser = 0
	another, err := s.Token(ctx, "second", second, issue(true, true), false)
	require.NoError(t, err)
	count(2)
	other, err := s.Authenticate(ctx, appString(t, another, "access_token"))
	require.NoError(t, err)
	usage, err = s.Resource(ctx, other, "", true, nil, nil)
	require.NoError(t, err)
	require.Equal(t, int64(0), usage["requests"])
	apps, err := s.Apps(ctx)
	require.NoError(t, err)
	require.Len(t, apps, 2)
	require.NoError(t, conn.QueryRow(`INSERT INTO users(email,password_hash) VALUES('other@example.invalid','unused') RETURNING id`).Scan(&uid))
	token, err := s.Token(ctx, "second", second, issue(true, false), false)
	require.NoError(t, err)
	count(3)
	owner, err := s.Authenticate(ctx, appString(t, token, "access_token"))
	require.NoError(t, err)
	require.Equal(t, uid, owner.Key.UserID)
	require.NotEqual(t, owner.Key.ID, other.Key.ID)
	_, err = conn.Exec(`UPDATE groups SET subscription_type='subscription' WHERE id=$1`, group)
	require.NoError(t, err)
	_, err = s.Preview(ctx, uid, r)
	require.EqualError(t, err, "group_unavailable")
	var subID int64
	require.NoError(t, conn.QueryRow(`INSERT INTO user_subscriptions(user_id,group_id,starts_at,expires_at) VALUES($1,$2,now(),now()+interval '1 day') RETURNING id`, uid, group).Scan(&subID))
	owner, err = s.Authenticate(ctx, appString(t, token, "access_token"))
	require.NoError(t, err)
	usage, err = s.Resource(ctx, owner, "", true, nil, nil)
	require.NoError(t, err)
	require.Nil(t, usage["balance"])
	require.Contains(t, usage, "subscription")
	r.Scope = "balance:read usage:read"
	readOnly, err := s.Token(ctx, "second", second, issue(true, false), false)
	require.NoError(t, err)
	reader, err := s.Authenticate(ctx, appString(t, readOnly, "access_token"))
	require.NoError(t, err)
	require.False(t, reader.Allows("test"))
	profile, err = s.Resource(ctx, reader, "https://site.example", false, nil, nil)
	require.NoError(t, err)
	require.NotContains(t, profile, "default_model")
	require.NotContains(t, profile, "binding")
	usage, err = s.Resource(ctx, reader, "", true, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "subscription", usage["billing_mode"])
	require.Nil(t, usage["balance"])
	r.Scope = scopes
	replacement, err := s.Save(ctx, "second", "rotate", a)
	require.NoError(t, err)
	code := issue(true, false)
	_, err = s.Token(ctx, "second", second, code, false)
	require.EqualError(t, err, "invalid_client")
	_, err = s.Token(ctx, "second", replacement, code, false)
	require.NoError(t, err)
	a.Status = "disabled"
	a.Icon = "builtin:brain:#0f766e"
	_, err = s.Save(ctx, "second", "update", a)
	require.NoError(t, err)
	_, err = s.Authenticate(ctx, appString(t, token, "access_token"))
	require.EqualError(t, err, "app_disabled")
	a.Status = "active"
	_, err = s.Save(ctx, "second", "update", a)
	require.NoError(t, err)
	_, err = s.Authenticate(ctx, appString(t, token, "access_token"))
	require.Error(t, err)
	issue(false, true)
	var newGroup int64
	require.NoError(t, conn.QueryRow(`INSERT INTO groups(name,platform) VALUES('app-new','openai') RETURNING id`).Scan(&newGroup))
	a.GroupID = newGroup
	a.Quota = 0.125
	_, err = s.Save(ctx, "second", "update", a)
	require.NoError(t, err)
	cfg.APIKeyCreate.MaxActivePerUser = 1
	moved, err := s.Token(ctx, "second", replacement, issue(true, true), false)
	require.NoError(t, err)
	movedOwner, err := s.Authenticate(ctx, appString(t, moved, "access_token"))
	require.NoError(t, err)
	require.Equal(t, newGroup, *movedOwner.Key.GroupID)
	require.NotEqual(t, owner.Key.ID, movedOwner.Key.ID)
	// An admitted stream settles after its key was retired and replaced.
	command.UserID, command.APIKeyID, command.RequestID = uid, owner.Key.ID, "late-stream"
	command.SubscriptionID, command.SubscriptionCost, command.BalanceCost = &subID, command.BalanceCost, 0
	log.UserID, log.APIKeyID, log.RequestID = uid, owner.Key.ID, command.RequestID
	log.SubscriptionID, log.BillingType = &subID, service.BillingTypeSubscription
	for _, applied := range []bool{true, false} {
		result, e := billing.ApplyUsage(ctx, command, log)
		require.NoError(t, e)
		require.Equal(t, applied, result.Result.Applied)
	}
	movedOwner, err = s.Authenticate(ctx, appString(t, moved, "access_token"))
	require.NoError(t, err)
	require.True(t, movedOwner.Key.IsQuotaExhausted())
	usage, err = s.Resource(ctx, movedOwner, "", true, nil, nil)
	require.NoError(t, err)
	require.Equal(t, int64(1), usage["requests"])
	require.Equal(t, "0.1250000000", usage["app_actual_cost"])
	require.Equal(t, "0.00000000", usage["balance"])
	var daily, weekly, monthly float64
	require.NoError(t, conn.QueryRow(`SELECT daily_usage_usd,weekly_usage_usd,monthly_usage_usd FROM user_subscriptions WHERE id=$1`, subID).Scan(&daily, &weekly, &monthly))
	require.Equal(t, []float64{0.125, 0.125, 0.125}, []float64{daily, weekly, monthly})
	_, err = conn.Exec(`UPDATE users SET status='disabled' WHERE id=$1`, uid)
	require.NoError(t, err)
	_, err = conn.Exec(`UPDATE users SET status='active' WHERE id=$1`, uid)
	require.NoError(t, err)
	_, err = s.Authenticate(ctx, appString(t, moved, "access_token"))
	require.Error(t, err)
	_, err = s.Save(ctx, "second", "delete", a)
	require.NoError(t, err)
	_, err = s.Save(ctx, "", "create", a)
	require.EqualError(t, err, "client_exists")
}

func TestAppOAuthSiteIsolation(t *testing.T) {
	f := repository.NewTeamFundingHTTPFixture(t)
	ctx := t.Context()
	db := f.DB
	keys := service.NewAPIKeyService(repository.NewAPIKeyRepository(f.Client, db), repository.NewUserRepository(f.Client, db), repository.NewGroupRepository(f.Client, db), nil, nil, nil, &config.Config{})
	s := service.NewAppOAuthService(db, keys)
	keys.AppOAuth = s
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	var site, group, user int64
	require.NoError(t, db.QueryRow(`INSERT INTO subsites(owner_user_id,site_name,status) VALUES($1,'grant-site','active') RETURNING id`, f.UserID).Scan(&site))
	exec(`INSERT INTO subsite_domains(subsite_id,domain,verification_token,status) VALUES($1,'sale.example','unused','active')`, site)
	require.NoError(t, db.QueryRow(`INSERT INTO users(email,password_hash,subsite_id,balance) VALUES('customer@example.invalid','unused',$1,5) RETURNING id`, site).Scan(&user))
	require.NoError(t, db.QueryRow(`INSERT INTO groups(name,platform) VALUES('site-app','openai') RETURNING id`).Scan(&group))
	set := repository.NewSettingRepository(f.Client)
	require.NoError(t, set.Set(ctx, "subsites_enabled", "true"))
	sub, err := s.WithRequestSite(ctx, "SaLe.Example:443")
	require.NoError(t, err)
	main, err := s.WithRequestSite(ctx, "main.example")
	require.NoError(t, err)
	a := service.OAuthApp{ClientID: "shared", Name: "test", Launch: "https://app.example/", Redirects: []string{"https://app.example/cb"}, Status: "active", GroupID: group, Model: "test", AutoKey: true, Allowed: []string{"profile", "inference:invoke"}}
	_, err = s.Save(sub, "", "create", a)
	require.EqualError(t, err, "group_unavailable")
	exec(`INSERT INTO subsite_groups(subsite_id,group_id,purchase_multiplier,sell_multiplier) VALUES($1,$2,.6,3)`, site, group)
	secret, err := s.Save(sub, "", "create", a)
	require.NoError(t, err)
	_, err = s.Save(main, "", "create", a)
	require.NoError(t, err)
	t.Run("iframe policy follows site, parent and live configuration", func(t *testing.T) {
		frame := service.OAuthApp{ClientID: "embedded", Name: "Embedded", Display: "iframe", Status: "active", Launch: "https://widget.example/app", Parents: []string{"https://sale.example", "https://main.example"}, Redirects: []string{"https://widget.example/callback"}, Allowed: []string{"profile"}}
		_, err := s.Save(sub, "", "create", frame)
		require.NoError(t, err)
		origins, err := s.FrameOrigins(ctx, "SALE.example:443")
		require.NoError(t, err)
		require.Equal(t, []string{"https://widget.example"}, origins)
		for _, host := range []string{"main.example", "sale.example:8443"} {
			origins, err = s.FrameOrigins(ctx, host)
			require.NoError(t, err)
			require.Empty(t, origins)
		}
		frame.Status = "disabled"
		_, err = s.Save(sub, frame.ClientID, "update", frame)
		require.NoError(t, err)
		origins, err = s.FrameOrigins(ctx, "sale.example")
		require.NoError(t, err)
		require.Empty(t, origins)
	})
	verifier := strings.Repeat("x", 43)
	sum := sha256.Sum256([]byte(verifier))
	req := service.AppRequest{ClientID: a.ClientID, Response: "code", Redirect: a.Redirects[0], Scope: "profile inference:invoke", State: "state", Challenge: base64.RawURLEncoding.EncodeToString(sum[:]), Method: "S256"}
	_, err = s.Preview(main, user, req)
	require.EqualError(t, err, "invalid_grant")
	_, err = s.Preview(sub, f.UserID, req)
	require.EqualError(t, err, "invalid_grant")
	preview, err := s.Preview(sub, user, req)
	require.NoError(t, err)
	id := appString(t, preview, "request_id")
	_, err = s.Decision(main, user, id, true)
	require.EqualError(t, err, "invalid_grant")
	cb, err := s.Decision(sub, user, id, true)
	require.NoError(t, err)
	parsed, err := url.Parse(cb)
	require.NoError(t, err)
	form := url.Values{"grant_type": {"authorization_code"}, "code": {parsed.Query().Get("code")}, "redirect_uri": {req.Redirect}, "code_verifier": {verifier}}
	_, err = s.Token(main, a.ClientID, secret, form, false)
	require.EqualError(t, err, "invalid_client")
	t.Run("browser requires both model scopes", func(t *testing.T) {
		t.Setenv("SUB2API_BROWSER_CLIENT_ID", a.ClientID)
		t.Setenv("SUB2API_BROWSER_ORIGIN", "https://app.example")
		form.Set("browser_origin", "https://app.example")
		defer form.Del("browser_origin")
		_, e := s.Token(sub, a.ClientID, secret, form, false)
		require.EqualError(t, e, "invalid_scope")
	})
	tokens, err := s.Token(sub, a.ClientID, secret, form, false)
	require.NoError(t, err)
	token := appString(t, tokens, "access_token")
	_, err = s.Authenticate(main, token)
	require.EqualError(t, err, "invalid_token")
	principal, err := s.Authenticate(sub, token)
	require.NoError(t, err)
	data, err := s.Resource(sub, principal, "https://main.example", false, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "https://sale.example", data["issuer"])
	router := gin.New()
	router.POST("/v1/responses", gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, &config.Config{})), func(c *gin.Context) {
		k, ok := middleware.GetAPIKeyFromContext(c)
		require.True(t, ok)
		require.True(t, k.HasAdmittedGatewaySale())
		require.Equal(t, site, *k.AgentPricing.SubsiteID)
		c.Status(204)
	})
	invoke := func(host string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "https://"+host+"/v1/responses", strings.NewReader(`{"model":"test"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Forwarded-Host", "sale.example")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		require.Equal(t, want, w.Code, w.Body.String())
	}
	invoke("main.example", 401)
	invoke("sale.example", 204)
	t.Run("browser directory stays on the original sale", func(t *testing.T) {
		const origin = "https://app.example"
		app := a
		app.ClientID = "canvas"
		app.Allowed = []string{"models:read", "inference:invoke"}
		t.Setenv("SUB2API_BROWSER_CLIENT_ID", app.ClientID)
		t.Setenv("SUB2API_BROWSER_ORIGIN", origin)
		secret, err := s.Save(sub, "", "create", app)
		require.NoError(t, err)
		request := req
		request.ClientID, request.Scope = app.ClientID, strings.Join(app.Allowed, " ")
		preview, err := s.Preview(sub, user, request)
		require.NoError(t, err)
		cb, err := s.Decision(sub, user, appString(t, preview, "request_id"), true)
		require.NoError(t, err)
		u, err := url.Parse(cb)
		require.NoError(t, err)
		code := url.Values{"grant_type": {"authorization_code"}, "code": {u.Query().Get("code")}, "redirect_uri": {request.Redirect}, "code_verifier": {verifier}, "browser_origin": {origin}}
		pair, err := s.Token(sub, app.ClientID, secret, code, false)
		require.NoError(t, err)
		browser := appString(t, pair, "browser_token")
		principal, err := s.AuthenticateGateway(sub, browser, origin)
		require.NoError(t, err)
		exec(`UPDATE api_keys SET concurrency_limit=1 WHERE id=$1`, principal.Key.ID)
		router.GET("/v1/models", gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, &config.Config{})), func(c *gin.Context) {
			groups, err := middleware.RefreshModelListingGroups(c)
			require.NoError(t, err)
			require.Len(t, groups, 1)
			require.True(t, groups[0].HasAdmittedGatewaySale())
			require.Equal(t, site, *groups[0].AgentPricing.SubsiteID)
			c.Status(204)
		})
		listing := func(host string, want int) {
			t.Helper()
			r := httptest.NewRequest("GET", "https://"+host+"/v1/models", nil)
			r.Header.Set("Authorization", "Bearer "+browser)
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			require.Equal(t, want, w.Code)
		}
		router.POST("/v1/videos", gin.HandlerFunc(middleware.ProvideVideoAwareKeyAuth(keys, nil, &config.Config{}, repository.NewVideoPrechargeRepository(db))), func(c *gin.Context) {
			t.Fatal("subsite media must not reach forwarding")
		})
		video := httptest.NewRequest("POST", "https://sale.example/v1/videos", strings.NewReader(`{"model":"test"}`))
		video.Header.Set("Authorization", "Bearer "+browser)
		video.Header.Set("Origin", origin)
		video.Header.Set("Content-Type", "application/json")
		rejected := httptest.NewRecorder()
		router.ServeHTTP(rejected, video)
		require.Equal(t, 503, rejected.Code, rejected.Body.String())
		require.Contains(t, rejected.Body.String(), "SCOPED_BILLING_UNAVAILABLE")
		var balance, used float64
		var rows int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT u.balance,k.quota_used,
            (SELECT count(*) FROM usage_logs WHERE api_key_id=k.id)
            FROM users u JOIN api_keys k ON k.user_id=u.id WHERE k.id=$1 AND u.id=$2`, principal.Key.ID, user).Scan(&balance, &used, &rows))
		require.Equal(t, 5.0, balance)
		require.Zero(t, used)
		require.Zero(t, rows)
		listing("main.example", 401)
		listing("sale.example", 204)
		exec(`UPDATE subsite_groups SET enabled=false WHERE subsite_id=$1`, site)
		t.Cleanup(func() { exec(`UPDATE subsite_groups SET enabled=true WHERE subsite_id=$1`, site) })
		listing("sale.example", 403)
	})
	exec(`UPDATE subsite_groups SET enabled=false WHERE subsite_id=$1`, site)
	invoke("sale.example", 403)
	require.NoError(t, set.Set(ctx, "subsites_enabled", "false"))
	_, err = s.WithRequestSite(ctx, "sale.example")
	require.EqualError(t, err, "app_disabled")
}
