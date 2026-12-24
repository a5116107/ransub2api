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

func TestQuality429ModelIsolationAndRuleChanges(t *testing.T) {
	ctx := t.Context()
	db := repository.ChannelOperationsTestDatabase()
	var account int64
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,credentials) VALUES('HTTP quality fixture','openai','apikey','{"base_url":"https://quality.example/v1"}') RETURNING id`).Scan(&account))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM accounts WHERE id=$1`, account) })
	plans := repository.NewScheduledTestPlanRepository(db)
	store := assertions.Type[service.Quality429Repository](t, plans)
	due := time.Now().Add(-time.Minute)
	plan, err := plans.Create(ctx, &service.ScheduledTestPlan{
		AccountID: account, ModelID: "a", CronExpression: "*/5 * * * *", NextRunAt: &due, Enabled: true, MaxResults: 30,
		PelicanConfig: &service.PelicanTestConfig{ModelIDs: []string{"a", "b"}, QuestionKind: "candy", Prompt: service.CandyPrompt,
			ParallelCount: 1, Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly}},
	})
	require.NoError(t, err)
	claim := func() (*service.ScheduledTestPlan, time.Time) {
		t.Helper()
		current, err := plans.GetByID(ctx, plan.ID)
		require.NoError(t, err)
		now := time.Now().UTC().Truncate(time.Microsecond)
		until := now.Add(15 * time.Minute)
		claimed, err := plans.ClaimPelican(ctx, current, now, until, now)
		require.NoError(t, err)
		require.True(t, claimed)
		return current, until
	}
	run := func(bPass bool, wantA, wantB int) {
		t.Helper()
		current, until := claim()
		var samples []*service.ScheduledTestResult
		for _, model := range current.PelicanConfig.ModelIDs {
			cfg := *current.PelicanConfig
			cfg.ModelID = model
			sample := &service.ScheduledTestResult{Status: "failed", StartedAt: time.Now(), FinishedAt: time.Now(), PelicanConfig: &cfg}
			if model == "b" && bPass {
				sample.Status = "success"
				sample.QualityJudgment = &service.QualityJudgment{Verdict: "correct"}
			} else {
				cfg.QualityHTTPStatus = 429
			}
			samples = append(samples, sample)
		}
		action, err := store.SaveQuality429Round(ctx, current, until, samples, "inconclusive")
		require.NoError(t, err)
		require.Equal(t, "observed", action)
		require.Equal(t, wantA, samples[0].PelicanConfig.Quality429Streak)
		require.Equal(t, wantB, samples[1].PelicanConfig.Quality429Streak)
		require.NoError(t, plans.FinishPelican(ctx, plan.ID, until, time.Now()))
	}
	run(false, 1, 1)
	run(true, 2, 0)
	run(false, 3, 1)
	// All three admin handlers must return the same frozen model and reason.
	h := admin.NewChannelHandler(service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil), nil, nil)
	router := gin.New()
	router.GET("/channels/operations/snapshot", h.OperationsSnapshot)
	router.GET("/upstream-operations/snapshot", h.UpstreamOperations)
	router.GET("/profit-operations/snapshot", h.ProfitOperations)
	now := time.Now().UTC()
	for _, endpoint := range []string{"channels/operations", "upstream-operations", "profit-operations"} {
		for _, model := range []string{"a", "b"} {
			t.Run(endpoint+"/"+model, func(t *testing.T) {
				path := fmt.Sprintf("/%s/snapshot?account_id=%d&from=%s&until=%s&model_scope=upstream&model=%s", endpoint, account, now.Add(-time.Hour).Format(time.RFC3339), now.Format(time.RFC3339Nano), model)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
				require.Equal(t, 200, w.Code, w.Body.String())
				var body struct {
					Data struct {
						Quality service.ChannelOperationsSection
					}
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
				quality := body.Data.Quality
				require.Equal(t, "ready", quality.Status)
				var data struct {
					Rows []struct {
						Model   string `json:"measured_model"`
						Streak  int    `json:"quality_429_streak"`
						Outcome string `json:"outcome"`
					}
				}
				require.NoError(t, json.Unmarshal(quality.Data, &data))
				require.Len(t, data.Rows, 3)
				for i, row := range data.Rows {
					require.Equal(t, model, row.Model)
					if model == "a" {
						require.Equal(t, "degraded", row.Outcome)
						require.Equal(t, 3, row.Streak)
					} else {
						require.Equal(t, []string{"inconclusive", "passed", "inconclusive"}[i], row.Outcome)
						require.Equal(t, []int{1, 0, 1}[i], row.Streak)
					}
				}
			})
		}
	}
	// A skipped claim breaks both streaks even though no sample was written.
	_, until := claim()
	require.NoError(t, plans.FinishPelican(ctx, plan.ID, until, time.Now()))
	run(false, 1, 1)
	run(false, 2, 2)
	// A different rule must be detected even when a writer leaves the state intact.
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{reasoning_effort}','"high"') WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	run(false, 1, 1)
}
