//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

type collaborationHTTP struct {
	settings *service.SettingService
	audit    *service.AuditLogService
	server   *httptest.Server
	request  func(actor, method, path, body string, want int) string
}

func newCollaborationHTTP(t *testing.T, f teamHTTPFixture) collaborationHTTP {
	t.Helper()
	return collaborationWithDNS(t, f, func(context.Context, string) ([]string, error) { return nil, nil })
}

func collaborationWithDNS(t *testing.T, f teamHTTPFixture, lookup func(context.Context, string) ([]string, error)) collaborationHTTP {
	t.Helper()
	ctx := t.Context()
	repo := repository.NewSettingRepository(f.Client)
	settings := service.NewSettingService(repo, &config.Config{})
	userRepo := repository.NewUserRepository(f.Client, f.DB)
	users := service.NewUserService(userRepo, repo, nil, nil)
	keys := repository.NewAPIKeyRepository(f.Client, f.DB)
	adminUsers := service.NewAdminService(nil, userRepo, nil, nil, nil, keys, nil, nil, nil, nil, nil, nil, nil, f.Client, settings, nil, nil, nil, nil, nil, nil, nil, nil)
	audit := service.NewAuditLogService(repository.NewAuditLogRepository(f.DB), nil)
	audit.StartWriter()
	t.Cleanup(audit.Stop)
	router := gin.New()
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	aff := service.NewAffiliateService(repository.NewAffiliateRepository(f.Client, f.DB), settings, nil, nil)
	h := &handler.Handlers{User: handler.NewUserHandler(users, f.auth, nil, nil, aff, nil), MySites: handler.NewSubsiteHandler(sites, "https://main.example.org", lookup), Admin: &handler.AdminHandlers{
		Affiliate: admin.NewAffiliateHandler(aff, nil),
		Setting:   admin.NewSettingHandler(settings, nil, nil, nil, nil, nil, nil),
		Subsite:   admin.NewSubsiteHandler(sites),
		User:      admin.NewUserHandler(adminUsers, nil, nil, nil, nil, users, settings),
	}}
	h.Admin.Setting.SetStepUpDeps(f.factors, users)
	routes.RegisterAdminRoutes(router.Group("/api/v1"), h, middleware.NewAdminAuthMiddleware(f.auth, users, settings, audit),
		middleware.NewAuditLogMiddleware(audit), middleware.NewStepUpAuthMiddleware(f.factors, users, settings), settings, nil)
	routes.RegisterUserRoutes(router.Group("/api/v1"), h, middleware.NewJWTAuthMiddleware(f.auth, users, settings, audit),
		middleware.NewOptionalJWTAuthMiddleware(f.auth, users, settings, audit), middleware.NewAuditLogMiddleware(audit), settings, nil)
	router.GET("/api/v1/settings/public", handler.NewSettingHandler(settings, "test").GetPublicSettings)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	request := func(actor, method, path, body string, want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		if actor != "" {
			req.Header.Set("Authorization", "Bearer "+actor)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := server.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		data, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, want, res.StatusCode, string(data))
		if (want == 200 || want == 201) && ((strings.HasPrefix(path, "/api/v1/admin/") && !strings.HasPrefix(path, "/api/v1/admin/users/")) || strings.HasPrefix(path, "/api/v1/my-sites") || req.URL.Path == "/api/v1/user/aff" || strings.HasPrefix(path, "/api/v1/user/aff/")) {
			require.Equal(t, "private, no-store", res.Header.Get("Cache-Control"))
		}
		return string(data)
	}
	return collaborationHTTP{settings: settings, audit: audit, server: server, request: request}
}

func TestAdminCollaborationSettingsHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	repo := repository.NewSettingRepository(f.Client)
	api := newCollaborationHTTP(t, f)
	const path = "/api/v1/admin/collaboration/settings"
	call := func(actor, method, body string, want int) string {
		t.Helper()
		return api.request(actor, method, path, body, want)
	}
	const closed = `{"teams_enabled":false,"subsites_enabled":false}`
	const teams = `{"teams_enabled":true,"subsites_enabled":false}`
	const sites = `{"teams_enabled":false,"subsites_enabled":true}`
	id := f.newUser("collaboration-admin@test.invalid")
	observer := f.newUser("collaboration-observer@test.invalid")
	password := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	f.exec(`UPDATE users SET role='admin',password_hash=$1 WHERE id=$2`, string(hash), id)
	f.exec(`UPDATE users SET role=$1 WHERE id=$2`, service.RoleObserver, observer)
	f.exec(`DELETE FROM settings WHERE key IN ('teams_enabled','subsites_enabled')`)
	require.NoError(t, repo.Set(ctx, "agent_reseller_enabled", "true"))
	operator, owner, reader := f.token(id), f.token(f.UserID), f.token(observer)
	for _, method := range []string{"GET", "PUT"} {
		call("", method, teams, 401)
		call(owner, method, teams, 403)
		call(reader, method, teams, 403)
		call(operator, method, teams, 423)
	}
	_, err = api.settings.AcceptAdminCompliance(ctx, service.AdminComplianceAcceptInput{AdminUserID: id, Language: "en", Phrase: service.AdminComplianceAckPhraseEN})
	require.NoError(t, err)
	read := func(want string) {
		t.Helper()
		var expectedSwitches map[string]any
		require.NoError(t, json.Unmarshal([]byte(want), &expectedSwitches))
		settings := siteResponse[map[string]any](t, call(operator, "GET", "", 200))
		require.Len(t, settings, 5)
		for key, value := range expectedSwitches {
			require.Equal(t, value, settings[key])
		}
		require.Equal(t, []any{}, settings[service.SettingKeySubsitePlatformDomainSuffixes])
		require.Contains(t, settings[service.SettingKeySubsitePlatformReservedPrefixes], "admin")
		require.Equal(t, float64(5), settings[service.SettingKeySubsitePlatformPrefixMinLength])
		var public struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(api.request("", "GET", "/api/v1/settings/public", "", 200)), &public))
		payload, err := api.settings.GetPublicSettingsForInjection(ctx)
		require.NoError(t, err)
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		var injected, expected map[string]any
		require.NoError(t, json.Unmarshal(raw, &injected))
		require.NoError(t, json.Unmarshal([]byte(want), &expected))
		for _, key := range []string{service.SettingKeySubsitePlatformDomainSuffixes, service.SettingKeySubsitePlatformReservedPrefixes, service.SettingKeySubsitePlatformPrefixMinLength} {
			require.NotContains(t, public.Data, key)
			require.NotContains(t, injected, key)
		}
		expected[service.SettingKeyAgentResellerEnabled] = true
		for key, value := range expected {
			require.Equal(t, value, public.Data[key], key)
			require.Equal(t, value, injected[key], key)
		}
	}
	const systemPath = "/api/v1/admin/settings"
	const disableAgent = `{"agent_reseller_enabled":false}`
	checkSales := func(want bool) {
		t.Helper()
		for _, endpoint := range []struct{ actor, path string }{{operator, systemPath}, {"", "/api/v1/settings/public"}} {
			var result struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(api.request(endpoint.actor, "GET", endpoint.path, "", 200)), &result))
			require.Equal(t, want, result.Data[service.SettingKeyAgentResellerEnabled], endpoint.path)
			require.Equal(t, false, result.Data[service.SettingKeyAffiliateEnabled], endpoint.path)
		}
	}
	read(closed)
	checkSales(true)
	values, err := repo.GetMultiple(ctx, []string{"teams_enabled", "subsites_enabled"})
	require.NoError(t, err)
	require.Empty(t, values)
	require.NoError(t, repo.Set(ctx, service.SettingKeyStepUpEnabled, "true"))
	require.Contains(t, call(operator, "PUT", teams, 403), "STEP_UP_TOTP_NOT_ENABLED")
	code := f.enableTOTP(t, id, password)
	operator = f.token(id)
	require.Contains(t, call(operator, "PUT", teams, 403), "STEP_UP_REQUIRED")
	require.Contains(t, api.request(operator, "PUT", systemPath, disableAgent, 403), "STEP_UP_REQUIRED")
	checkSales(true)
	claims, err := f.auth.ValidateToken(operator)
	require.NoError(t, err)
	require.NotEmpty(t, claims.SessionID)
	_, err = f.factors.VerifyStepUp(ctx, id, claims.SessionID, code())
	require.NoError(t, err)
	api.request(f.token(id), "PUT", systemPath, disableAgent, 403)
	api.request(operator, "PUT", systemPath, disableAgent, 200)
	checkSales(false)
	api.request(operator, "PUT", systemPath, `{"agent_reseller_enabled":true}`, 200)
	checkSales(true)
	call(f.token(id), "PUT", teams, 403)
	call(operator, "PUT", `{"teams_enabled":true,"subsites_enabled":false,"extra":"omission-canary"}`, 400)
	read(closed)
	call(operator, "PUT", teams, 200)
	read(teams)
	f.call(owner, "GET", "", "", 200)
	// The second flag's failure must leave the first unchanged as well.
	f.exec(`ALTER TABLE settings ADD CONSTRAINT reject_sites_fixture CHECK (key <> 'subsites_enabled' OR value <> 'true')`)
	call(operator, "PUT", sites, 503)
	read(teams)
	f.exec(`ALTER TABLE settings DROP CONSTRAINT reject_sites_fixture`)
	call(operator, "PUT", sites, 200)
	read(sites)
	f.call(owner, "GET", "", "", 403)
	call(operator, "PUT", teams, 200)
	f.call(owner, "GET", "", "", 200)
	agent, err := repo.GetValue(ctx, "agent_reseller_enabled")
	require.NoError(t, err)
	require.Equal(t, "true", agent)
	api.audit.Stop()
	var reads, writes, denials, leaks int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT
        count(*) FILTER (WHERE action='admin.collaboration.settings.read' AND status_code=200),
        count(*) FILTER (WHERE action='admin.collaboration.settings.update' AND status_code=200),
        count(*) FILTER (WHERE action='admin.collaboration.settings.update' AND status_code=403),
        count(*) FILTER (WHERE request_body LIKE '%omission-canary%' OR request_body LIKE '%teams_enabled%')
        FROM audit_logs WHERE actor_user_id=$1 AND path=$2`, id, path).Scan(&reads, &writes, &denials, &leaks))
	require.Equal(t, []int{5, 3, 3, 0}, []int{reads, writes, denials, leaks})
}

func TestAdminCollaborationPlatformDomainsHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	id := f.newUser("platform-admin@test.invalid")
	f.exec(`UPDATE users SET role='admin' WHERE id=$1`, id)
	_, err := api.settings.AcceptAdminCompliance(t.Context(), service.AdminComplianceAcceptInput{AdminUserID: id, Language: "en", Phrase: service.AdminComplianceAckPhraseEN})
	require.NoError(t, err)
	operator := f.token(id)
	const path = "/api/v1/admin/collaboration/settings"
	const input = `{"teams_enabled":false,"subsites_enabled":true,"subsite_platform_domain_suffixes":["Hosted.Example.org.","hosted.example.org"],"subsite_platform_reserved_prefixes":[" Proxy "],"subsite_platform_prefix_min_length":3}`
	api.request(f.token(f.UserID), "PUT", path, input, 403)
	check := func(raw string) {
		got := siteResponse[service.CollaborationSettings](t, raw)
		require.Equal(t, []string{"hosted.example.org"}, got.PlatformDomainSuffixes)
		require.Equal(t, []string{"proxy"}, got.PlatformReservedPrefixes)
		require.NotNil(t, got.PlatformPrefixMinLength)
		require.Equal(t, 3, *got.PlatformPrefixMinLength)
	}
	check(api.request(operator, "PUT", path, input, 200))
	check(api.request(operator, "PUT", path, `{"teams_enabled":true,"subsites_enabled":true}`, 200))
	api.request(operator, "PUT", path, `{"teams_enabled":false,"subsites_enabled":false,"subsite_platform_domain_suffixes":["*.example.org"],"subsite_platform_prefix_min_length":1}`, 400)
	got := api.request(operator, "GET", path, "", 200)
	check(got)
	require.True(t, siteResponse[service.CollaborationSettings](t, got).TeamsEnabled)
	f.exec(`UPDATE settings SET value='null' WHERE key='subsite_platform_domain_suffixes'`)
	require.Nil(t, siteResponse[service.CollaborationSettings](t, api.request(operator, "GET", path, "", 200)).PlatformDomainSuffixes)
	repaired := siteResponse[service.CollaborationSettings](t, api.request(operator, "PUT", path, `{"teams_enabled":true,"subsites_enabled":true,"subsite_platform_domain_suffixes":[],"subsite_platform_reserved_prefixes":[]}`, 200))
	require.NotNil(t, repaired.PlatformDomainSuffixes)
	require.Empty(t, repaired.PlatformDomainSuffixes)
	require.Contains(t, repaired.PlatformReservedPrefixes, "admin")
}

func TestAdminSubsitePricingHTTP(t *testing.T) {
	ctx := t.Context()
	sale := newSaleHTTPFixture(t, service.PlatformAnthropic, teamFundingMessagesJSON, nil)
	f := teamHTTPFixtureFor(t, sale.TeamFundingHTTPFixture)
	api := newCollaborationHTTP(t, f)
	const root = "/api/v1/admin/subsites"
	adminID := f.newUser("site-admin@test.invalid")
	f.exec(`UPDATE users SET role='admin' WHERE id=$1`, adminID)
	operator := f.token(adminID)
	_, err := api.settings.AcceptAdminCompliance(ctx, service.AdminComplianceAcceptInput{AdminUserID: adminID, Language: "en", Phrase: service.AdminComplianceAckPhraseEN})
	require.NoError(t, err)
	call := func(method, path, body string, want int) string {
		t.Helper()
		return api.request(operator, method, root+path, body, want)
	}
	require.JSONEq(t, `{"code":0,"message":"success","data":[]}`, call("GET", "", "", 200))
	owner := f.newUser("site-owner@test.invalid")
	var id int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name) VALUES ($1,'fixture') RETURNING id`, owner).Scan(&id))
	f.exec(`INSERT INTO subsite_domains(subsite_id,domain,status,verification_token) VALUES
       ($1,$2,'verified','fixture-only'),($1,'unverified.test.invalid','pending','fixture-only'),($1,'revoked.test.invalid','revoked','fixture-only')`, id, saleSiteHost)
	f.exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, id, f.UserID)
	other := sale.site(sale.agentID, "other-site.test.invalid")
	list := call("GET", "", "", 200)
	require.NotContains(t, list, "fixture-only")
	var sites struct {
		Data []service.Subsite `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(list), &sites))
	require.Len(t, sites.Data, 2)
	require.Equal(t, other, sites.Data[0].ID)
	require.Equal(t, owner, sites.Data[1].OwnerUserID)
	require.Equal(t, "pending", sites.Data[1].Status)
	status := fmt.Sprintf("/%d/status", id)
	groups := fmt.Sprintf("/%d/groups", id)
	const active = `{"status":"active"}`
	price := func(buy, sell string, enabled bool) string {
		return fmt.Sprintf(`{"group_id":%d,"enabled":%t,"display_name":"<b>site</b>","purchase_multiplier":%s,"sell_multiplier":%s}`, sale.group.ID, enabled, buy, sell)
	}
	valid := price("0.612345", "2.75", true)
	member := f.token(owner)
	api.request(member, "GET", root, "", 403)
	api.request(member, "GET", root+groups, "", 403)
	sale.setting(service.SettingKeyStepUpEnabled, "true")
	for path, body := range map[string]string{status: active, groups: valid} {
		api.request(member, "PUT", root+path, body, 403)
		require.Contains(t, call("PUT", path, body, 403), "STEP_UP_TOTP_NOT_ENABLED")
	}
	sale.setting(service.SettingKeyStepUpEnabled, "false")
	call("PUT", "/0/status", active, 400)
	call("PUT", status, `{"status":"pending"}`, 400)
	call("PUT", status, `{"status":"closed","status":"active"}`, 400)
	f.exec(`ALTER TABLE subsite_domains ADD CONSTRAINT reject_activation_fixture CHECK (status<>'active' OR domain<>'sale.test.invalid')`)
	call("PUT", status, active, 503)
	require.Contains(t, call("GET", "", "", 200), `"status":"pending"`)
	f.exec(`ALTER TABLE subsite_domains DROP CONSTRAINT reject_activation_fixture`)
	call("PUT", status, active, 200)
	var states string
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT string_agg(status,',' ORDER BY id) FROM subsite_domains WHERE subsite_id=$1`, id).Scan(&states))
	require.Equal(t, "active,pending,revoked", states)
	for _, bad := range []string{price("3", "2", true), price("-1", "2", true), price("1", "101", true), price("0.0000001", "1", true), price("1", "1.00000000000000001", true), price(`"1"`, "2", true), price("null", "1", true), `{"group_id":1}`} {
		call("PUT", groups, bad, 400)
	}
	require.JSONEq(t, `{"code":0,"message":"success","data":[]}`, call("GET", groups, "", 200))
	f.exec(`UPDATE groups SET subscription_type='subscription' WHERE id=$1`, sale.group.ID)
	call("PUT", groups, valid, 403)
	f.exec(`UPDATE groups SET subscription_type='standard' WHERE id=$1`, sale.group.ID)
	call("PUT", groups, valid, 200)
	require.JSONEq(t, fmt.Sprintf(`{"code":0,"message":"success","data":[{"group_id":%d,"group_name":"sale-text","enabled":true,"display_name":"site","purchase_multiplier":0.612345,"sell_multiplier":2.75}]}`, sale.group.ID), call("GET", groups, "", 200))
	var siblingRate float64
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT sell_multiplier FROM subsite_groups WHERE subsite_id=$1 AND group_id=$2`, other, sale.group.ID).Scan(&siblingRate))
	require.Equal(t, 3.0, siblingRate)
	post := func(want int) string {
		t.Helper()
		w := sale.send(ctx, "POST", saleSiteHost, "/v1/messages", saleMessagesBody, sale.key.Key, nil)
		require.Equal(t, want, w.Code, w.Body.String())
		return w.Header().Get(service.ProviderUsageIDHeader)
	}
	post(403)
	api.request(operator, "PUT", "/api/v1/admin/collaboration/settings", `{"teams_enabled":false,"subsites_enabled":true}`, 200)
	my := func(method, path, body string, want int) string {
		return api.request(member, method, "/api/v1/my-sites"+path, body, want)
	}
	require.JSONEq(t, call("GET", groups, "", 200), my("GET", groups, "", 200))
	my("PUT", groups, price("0.5", "3", true), 409)
	my("PUT", groups, price("0.612345", "0.61", true), 400)
	my("PUT", groups, strings.Replace(valid, `"enabled"`, `"group_name":"ignored","enabled"`, 1), 200)
	event := post(200)
	call("PUT", status, `{"status":"suspended"}`, 200)
	my("PUT", groups, valid, 403)
	my("GET", groups, "", 200)
	post(403)
	call("PUT", status, active, 200)
	call("PUT", groups, price("0.5", "2", false), 200)
	post(403)
	my("PUT", groups, valid, 409)
	my("PUT", groups, price("0.5", "2", true), 200)
	sale.checkCharge(post(200), sale.group.ID, owner, id, .006, .012, .003)
	call("PUT", status, `{"status":"closed"}`, 200)
	post(403)
	call("PUT", status, active, 403)
	call("PUT", groups, valid, 403)
	sale.checkCharge(event, sale.group.ID, owner, id, .006, .0165, service.QuantizeUsageBillingAmount(.006*.612345))
	require.Equal(t, int32(2), sale.calls.Load())

	my("PUT", groups, price("0.5", "2", true), 403)
	ledger := func() service.SubsiteLedger {
		t.Helper()
		var got struct {
			Data service.SubsiteLedger `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(my("GET", fmt.Sprintf("/%d/ledger", id), "", 200)), &got))
		require.Len(t, got.Data.Entries, 2)
		require.Equal(t, "0.02182593", got.Data.Totals.Commission.String())
		require.Equal(t, event, got.Data.Entries[1].RequestID)
		require.Equal(t, "0.612345", got.Data.Entries[1].PurchaseMultiplier.String())
		require.Equal(t, "2.750000", got.Data.Entries[1].SellMultiplier.String())
		return got.Data
	}
	pending := ledger()
	require.Equal(t, pending.Totals.Commission, pending.Totals.Pending)
	require.Nil(t, pending.Entries[0].SettledAt)
	// A closed site's outstanding earnings remain payable at the recorded rates.
	settle := fmt.Sprintf("/%d/settle", id)
	const op = `{"operation_id":"site-batch-01","start":"2026-01-01T00:00:00Z","end":"2026-02-01T00:00:00Z"}`
	api.request(member, "POST", root+settle, op, 403)
	sale.setting(service.SettingKeyStepUpEnabled, "true")
	require.Contains(t, call("POST", settle, op, 403), "STEP_UP_TOTP_NOT_ENABLED")
	sale.setting(service.SettingKeyStepUpEnabled, "false")
	for _, bad := range []string{
		strings.Replace(op, "site-batch-01", "short", 1), strings.Replace(op, "site-batch-01", strings.Repeat("x", 129), 1),
		strings.Replace(op, "2026-02", "2026-01", 1), strings.Replace(op, "2026-02", "2027-02", 1),
		strings.Replace(op, "2026-01", "invalid", 1), strings.Replace(op, `"start"`, `"start":null,"start"`, 1),
	} {
		call("POST", settle, bad, 400)
	}
	f.exec(`UPDATE agent_usage_settlements SET created_at=CASE WHEN request_id=$1 THEN '2026-01-01T00:00:00Z'::timestamptz ELSE '2026-01-31T23:59:59.999999Z'::timestamptz END WHERE subsite_id=$2`, event, id)
	f.exec(`ALTER TABLE agent_usage_settlements ADD CONSTRAINT reject_batch_fixture CHECK (settlement_status<>'settled')`)
	call("POST", settle, op, 503)
	var count int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_settlement_batches WHERE subsite_id=$1`, id).Scan(&count))
	require.Zero(t, count)
	f.exec(`ALTER TABLE agent_usage_settlements DROP CONSTRAINT reject_batch_fixture`)
	var result struct {
		Data service.AgentSettlementBatch `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(call("POST", settle, op, 200)), &result))
	paid := ledger()
	require.Equal(t, paid.Totals.Commission, paid.Totals.Settled)
	require.Equal(t, "settled", paid.Entries[0].Status)
	require.NotNil(t, paid.Entries[0].SettledAt)
	batch := result.Data
	require.Positive(t, batch.ID)
	require.Equal(t, owner, batch.AgentUserID)
	require.Equal(t, "0.02182593", batch.Amount.String())
	require.Equal(t, 2, batch.EntryCount)
	require.False(t, batch.Replayed)
	require.NoError(t, json.Unmarshal([]byte(call("POST", settle, op, 200)), &result))
	batch.Replayed = true
	require.Equal(t, batch, result.Data)
	call("POST", settle, strings.Replace(op, "2026-02-01", "2026-02-02", 1), 409)
	call("POST", fmt.Sprintf("/%d/settle", other), op, 409)
	require.Contains(t, call("POST", settle, strings.Replace(op, "batch-01", "batch-02", 1), 400), "AGENT_NO_PENDING_ENTRIES")
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_usage_settlements s JOIN agent_settlement_batches b ON b.id=s.settlement_batch_id
	    WHERE s.subsite_id=$1 AND s.settlement_status='settled' AND s.settled_at IS NOT NULL AND b.id=$2 AND b.actor_user_id=$3`, id, batch.ID, adminID).Scan(&count))
	require.Equal(t, 2, count)
	api.audit.Stop()
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_logs WHERE actor_user_id=$1 AND action='admin.subsites.settle' AND status_code=200 AND COALESCE(request_body,'') NOT LIKE '%site-batch-01%'`, adminID).Scan(&count))
	require.Equal(t, 2, count)
}

func TestSubsiteSettlementConcurrency(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	owner := f.newUser("settlement-owner@test.invalid")
	var id, other int64
	addSite := func(status string, dst *int64) {
		t.Helper()
		require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name,status) VALUES ($1,'fixture',$2) RETURNING id`, owner, status).Scan(dst))
	}
	addSite("closed", &other)
	addSite("active", &id)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := service.SettlementPeriod{OperationID: "settlement-1", Start: start, End: start.Add(time.Hour)}
	// Keep same-owner agent, other-site, wrong-owner and end-boundary charges separate.
	insert := func(name string, site any, agent int64, at time.Time) {
		t.Helper()
		f.exec(`INSERT INTO agent_usage_settlements(request_id,api_key_id,user_id,agent_user_id,group_id,actual_cost,purchase_multiplier,sell_multiplier,base_cost,purchase_amount,commission_amount,subsite_id,created_at)
 VALUES($1,$2,$3,$4,1,.00000002,1,2,.00000001,.00000001,.00000001,$5,$6)`, name, f.KeyID, f.UserID, agent, site, at)
	}
	balances := func() string {
		t.Helper()
		var amounts string
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT string_agg(balance::text,',' ORDER BY id) FROM users WHERE id IN ($1,$2)`, owner, f.UserID).Scan(&amounts))
		return amounts
	}
	before := balances()
	insert("ordinary", nil, owner, start)
	insert("other", other, owner, start)
	insert("different-owner", id, f.UserID, start)
	insert("end", id, owner, p.End)
	insert("start", id, owner, start)
	tx, err := f.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM agent_usage_settlements WHERE request_id='start' FOR UPDATE`).Scan(&pid))
	type result struct {
		b   *service.AgentSettlementBatch
		err error
	}
	replies := make(chan result, 2)
	for range 2 {
		go func() { b, err := sites.Settle(ctx, id, f.UserID, p); replies <- result{b, err} }()
	}
	// Wait for the real transaction snapshot, then add an earlier-dated entry.
	waitForCollaborationBlocker(t, f, pid)
	insert("late", id, owner, start)
	require.NoError(t, tx.Commit())
	var first int64
	var replay int
	for range 2 {
		r := <-replies
		require.NoError(t, r.err)
		if first == 0 {
			first = r.b.ID
		}
		require.Equal(t, first, r.b.ID)
		require.Equal(t, 1, r.b.EntryCount)
		require.Equal(t, "0.00000001", r.b.Amount.String())
		if r.b.Replayed {
			replay++
		}
	}
	require.Equal(t, 1, replay)
	_, err = sites.Settle(ctx, other, f.UserID, p)
	require.ErrorIs(t, err, service.ErrAgentSettlementConflict)
	p.OperationID = "settlement-2"
	b, err := sites.Settle(ctx, id, f.UserID, p)
	require.NoError(t, err)
	require.NotEqual(t, first, b.ID)
	require.Equal(t, 1, b.EntryCount)
	var pending string
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT string_agg(request_id,',' ORDER BY request_id) FROM agent_usage_settlements WHERE settlement_status='pending'`).Scan(&pending))
	require.Equal(t, "different-owner,end,ordinary,other", pending)
	require.Equal(t, before, balances())
}

func waitForCollaborationBlocker(t *testing.T, f teamHTTPFixture, pid int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waiting bool
		err := f.DB.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting)
		return err == nil && waiting
	}, 5*time.Second, 20*time.Millisecond)
}

func TestSubsitePriceWaitsForClosure(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	g := &service.Group{Name: "site-price", Platform: service.PlatformAnthropic, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, repository.NewGroupRepository(f.Client, f.DB).Create(ctx, g))
	var id int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name,status) VALUES ($1,'fixture','active') RETURNING id`, f.UserID).Scan(&id))
	rate := service.SubsiteGroup{GroupID: g.ID, Enabled: true, PurchaseMultiplier: "0", SellMultiplier: "100"}
	require.NoError(t, sites.SetGroup(ctx, id, rate))
	tx, err := f.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `UPDATE subsites SET status='closed' WHERE id=$1 RETURNING pg_backend_pid()`, id).Scan(&pid))
	rate.SellMultiplier = "1"
	done := make(chan error, 1)
	go func() { done <- sites.SetGroup(ctx, id, rate) }()
	waitForCollaborationBlocker(t, f, pid)
	require.NoError(t, tx.Commit())
	require.ErrorIs(t, <-done, service.ErrSubsiteForbidden)
	prices, err := sites.Groups(ctx, id)
	require.NoError(t, err)
	require.Len(t, prices, 1)
	require.Equal(t, "100.000000", prices[0].SellMultiplier.String())
}

func TestSubsiteSettlementLimit(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	var id int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name) VALUES ($1,'fixture') RETURNING id`, f.UserID).Scan(&id))
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := service.SettlementPeriod{OperationID: "settle-limit", Start: start, End: start.Add(2 * time.Hour)}
	f.exec(`INSERT INTO agent_usage_settlements(request_id,api_key_id,user_id,agent_user_id,group_id,actual_cost,purchase_multiplier,sell_multiplier,base_cost,purchase_amount,commission_amount,subsite_id,created_at)
    SELECT i::text,$1,$2,$2,1,.00000002,1,2,.00000001,.00000001,.00000001,$3,$4::timestamptz+CASE WHEN i>50000 THEN interval '1 hour' ELSE interval '0' END FROM generate_series(1,50001) i`, f.KeyID, f.UserID, id, start)
	_, err := sites.Settle(ctx, id, f.UserID, p)
	require.ErrorIs(t, err, service.ErrAgentTooLarge)
	p.End = start.Add(time.Hour)
	b, err := sites.Settle(ctx, id, f.UserID, p)
	require.NoError(t, err)
	require.Equal(t, 50000, b.EntryCount)
	require.Equal(t, "0.00050000", b.Amount.String())
	var pending int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_usage_settlements WHERE settlement_status='pending'`).Scan(&pending))
	require.Equal(t, 1, pending)
}
