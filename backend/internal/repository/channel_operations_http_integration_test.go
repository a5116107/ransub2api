//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Actual HTTP handler -> canonical service -> PostgreSQL; no mocked persistence.
func TestChannelOperationsHTTPPostgresWorkflow(t *testing.T) {
	db := repository.ChannelOperationsTestDatabase()
	repo := repository.NewChannelRepository(db)
	ch := &service.Channel{Name: fmt.Sprintf("HTTP-operations-%d", time.Now().UnixNano()), Status: service.StatusActive, BillingModelSource: service.BillingModelSourceRequested}
	require.NoError(t, repo.Create(context.Background(), ch))
	var groupID, accountID int64
	require.NoError(t, db.QueryRow(`INSERT INTO groups(name,platform) VALUES($1,'openai') RETURNING id`, ch.Name).Scan(&groupID))
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,credentials) VALUES('HTTP account','openai','apikey','{"api_key":"synthetic-fixture-only"}') RETURNING id`).Scan(&accountID))
	_, err := db.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, groupID)
	require.NoError(t, err)
	require.NoError(t, repo.SetGroupIDs(context.Background(), ch.ID, []int64{groupID}))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id=$1`, accountID)
		_, _ = db.Exec(`DELETE FROM channels WHERE id=$1`, ch.ID)
		_, _ = db.Exec(`DELETE FROM groups WHERE id=$1`, groupID)
	})
	h := admin.NewChannelHandler(service.NewChannelService(repo, nil, nil, nil, nil), nil, nil)
	router := gin.New()
	router.POST("/channels", h.Create)
	router.GET("/channels/:id", h.GetByID)
	router.PUT("/channels/:id", h.Update)
	router.DELETE("/channels/:id", h.Delete)
	router.POST("/channels/:id/operations", h.MutateOperations)
	router.GET("/channels/:id/operations", h.OperationsCatalog)
	router.GET("/snapshot", h.OperationsSnapshot)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		return w
	}
	base := fmt.Sprintf("/channels/%d", ch.ID)
	w := request("POST", base+"/operations", `{"action":"create_upstream","revision":0,"name":"HTTP Provider"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	upstream := func() int64 {
		catalog, err := assertions.Type[service.ChannelOperationsRepository](t, repo).ChannelOperationsCatalog(context.Background(), ch.ID, service.ChannelOperationsQuery{Page: 1, PageSize: 20, UpstreamPage: 1, Membership: "all"})
		require.NoError(t, err)
		return catalog.Upstreams[0].ID
	}()
	w = request("POST", base+"/operations", fmt.Sprintf(`{"action":"assign","revision":1,"upstream_id":%d,"account_id":%d}`, upstream, accountID))
	require.Equal(t, 200, w.Code, w.Body.String())
	w = request("GET", base+"/operations?page_size=1&membership=assigned", "")
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"revision":2`)
	require.NotContains(t, w.Body.String(), "synthetic-fixture-only")
	require.NotContains(t, w.Body.String(), "credentials")
	w = request("POST", base+"/operations", fmt.Sprintf(`{"action":"detach","revision":1,"expected_upstream_id":%d,"account_id":%d,"confirm":true}`, upstream, accountID))
	require.Equal(t, 409, w.Code)
	w = request("POST", base+"/operations", fmt.Sprintf(`{"action":"detach","revision":2,"expected_upstream_id":%d,"account_id":%d}`, upstream, accountID))
	require.Equal(t, 400, w.Code)
	w = request("POST", base+"/operations", fmt.Sprintf(`{"action":"detach","revision":2,"expected_upstream_id":%d,"account_id":%d,"confirm":true}`, upstream, accountID))
	require.Equal(t, 200, w.Code)
	w = request("PUT", base, `{"name":"HTTP renamed channel","description":"Basic edit preserves group bindings"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	channel, err := repo.GetByID(context.Background(), ch.ID)
	require.NoError(t, err)
	require.Equal(t, []int64{groupID}, channel.GroupIDs)
	w = request("GET", "/snapshot?channel_id="+fmt.Sprint(ch.ID)+"&from="+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)+"&until="+time.Now().UTC().Format(time.RFC3339), "")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"status":"ready"`)
	w = request("DELETE", base, "")
	require.Equal(t, 200, w.Code, w.Body.String())
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM accounts WHERE id=$1`, accountID).Scan(&n))
	require.Equal(t, 1, n)
	// The canonical create endpoint remains usable with conservative defaults.
	name := fmt.Sprintf("HTTP-created-%d", time.Now().UnixNano())
	w = request("POST", "/channels", fmt.Sprintf(`{"name":%q}`, name))
	require.Equal(t, 200, w.Code, w.Body.String())
	_, err = db.Exec(`DELETE FROM channels WHERE name=$1`, name)
	require.NoError(t, err)
}

func TestMatureProviderKeyProbeHTTPPostgres(t *testing.T) {
	db := repository.ChannelOperationsTestDatabase()
	repo := repository.NewChannelRepository(db)
	h := admin.NewChannelHandler(service.NewChannelService(repo, nil, nil, nil, nil), nil, nil)
	t.Cleanup(h.StopMatureProviderRefresh)
	router := gin.New()
	router.POST("/providers", h.MutateMatureProvider)
	router.POST("/providers/:id/refresh", h.RefreshMatureProvider)
	router.PUT("/providers/:id", h.MutateMatureProvider)
	router.POST("/providers/:id/bills", h.SyncProviderProfitCharges)
	router.GET("/providers/:id", h.GetMatureProvider)
	request := func(method, path, body string, status int) service.MatureProvider {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		require.Equal(t, status, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), "probe_source")
		require.NotContains(t, w.Body.String(), "probe_until")
		var result struct {
			Data service.MatureProvider `json:"data"`
		}
		if status == 200 {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		}
		return result.Data
	}
	const input = `{"name":"Member balance","site_type":"sub2api","base_url":"https://provider.example.com","auth_mode":"key_probe","refresh_interval_seconds":60`
	request("POST", "/providers", input+`,"password":"unused"}`, 400)
	p := request("POST", "/providers", input+`}`, 200)
	require.Positive(t, p.ID)
	require.False(t, p.HasCredential)
	var cid, aid int64
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM upstream_channel_bindings WHERE account_id=$1`, aid)
		_, _ = db.Exec(`DELETE FROM accounts WHERE id=$1`, aid)
		_, _ = db.Exec(`DELETE FROM mature_providers WHERE id=$1`, p.ID)
		_, _ = db.Exec(`DELETE FROM upstream_channels WHERE id=$1`, cid)
	})
	require.NoError(t, db.QueryRow(`SELECT channel_id FROM provider_profit_links WHERE provider_id=$1`, p.ID).Scan(&cid))
	path := fmt.Sprintf("/providers/%d", p.ID)
	payload := fmt.Sprintf(`{"revision":%d}`, p.Revision)
	empty := request("POST", path+"/refresh", payload, 200)
	require.Equal(t, service.KeyProbeBalanceNoSnapshot, empty.LastError)
	require.Nil(t, empty.Metrics.Balance)
	request("POST", path+"/refresh", payload, 409)
	snapshot := fmt.Sprintf(`{"upstream_billing_probe_enabled":true,"upstream_billing_probe":{"balance":{"status":"ok","received_at":%q,"data":{"mode":"unrestricted","is_valid":true,"remaining":20,"wallet_balance":20,"unit":"USD"}}}}`, time.Now().UTC().Format(time.RFC3339Nano))
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,status,extra) VALUES('member','openai','apikey','active',$1::jsonb) RETURNING id`, snapshot).Scan(&aid))
	_, err := db.Exec(`INSERT INTO upstream_channel_bindings(account_id,channel_id,revision) VALUES($1,$2,1)`, aid, cid)
	require.NoError(t, err)
	claimed, err := h.RefreshDueMatureProvider(t.Context())
	require.NoError(t, err)
	require.True(t, claimed)
	actual := request("GET", path, "", 200)
	require.Equal(t, "connected", actual.Status)
	require.NotNil(t, actual.Metrics.Balance)
	require.Equal(t, 20.0, *actual.Metrics.Balance)
	require.Nil(t, actual.Metrics.TodaySpend)
	require.Equal(t, empty.Revision+1, actual.Revision)

	request("POST", path+"/bills", `{"from":"2026-01-01T00:00:00Z","until":"2026-01-02T00:00:00Z"}`, 400)
	claimed, err = h.RefreshDueMatureProvider(t.Context())
	require.NoError(t, err)
	require.False(t, claimed)
	exec := func(q string, id int64) { t.Helper(); _, err := db.Exec(q, id); require.NoError(t, err) }
	unknown := func() {
		t.Helper()
		read := request("GET", path, "", 200)
		require.Equal(t, "unknown", read.Status)
		require.Nil(t, read.Metrics.Balance)
		require.Nil(t, read.ObservedAt)
	}
	exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe_enabled}','false') WHERE id=$1`, aid)
	unknown()
	exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe_enabled}','true') WHERE id=$1`, aid)
	exec(`UPDATE mature_providers SET metrics=jsonb_set(metrics,'{probe_until}','0') WHERE id=$1`, p.ID)
	unknown()
	update := func(mode string, revision int64, threshold int) service.MatureProvider {
		t.Helper()
		body := strings.Replace(input, "key_probe", mode, 1) + fmt.Sprintf(`,"notes":"edited","revision":%d,"low_balance_threshold":%d}`, revision, threshold)
		edited := request("PUT", path, body, 200)
		require.Equal(t, request("GET", path, "", 200), edited)
		return edited
	}
	openAlerts := func(want int) {
		t.Helper()
		var count int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM mature_provider_alerts WHERE provider_id=$1 AND resolved_at IS NULL`, p.ID).Scan(&count))
		require.Equal(t, want, count)
	}
	edited := update("key_probe", actual.Revision, 30)
	require.Nil(t, edited.Metrics.Balance)
	require.Equal(t, service.KeyProbeBalanceNoSnapshot, edited.LastError)
	openAlerts(0) // Expired 20 is not evidence of a low wallet.
	refreshed := request("POST", path+"/refresh", fmt.Sprintf(`{"revision":%d}`, edited.Revision), 200)
	require.NotNil(t, refreshed.Metrics.Balance)
	openAlerts(1)
	exec(`UPDATE upstream_channel_bindings SET channel_id=NULL,revision=revision+1 WHERE account_id=$1`, aid)
	unknown()
	detached := update("key_probe", refreshed.Revision, 10)
	require.Nil(t, detached.Metrics.Balance)
	openAlerts(1) // Detached 20 is not evidence of recovery either.
	swapped := update("token", detached.Revision, 10)
	openAlerts(0)
	require.Nil(t, swapped.Metrics.Balance)
	require.Equal(t, "token", swapped.AuthMode)
	exec(`UPDATE mature_providers SET credential_cipher='fixture-only' WHERE id=$1`, p.ID)
	back := update("key_probe", swapped.Revision, 10)
	require.False(t, back.HasCredential)
	require.Nil(t, back.Metrics.Balance)
}
