//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestUpstreamOperationsHalfOpenPagingGroupsAndPathIsolation(t *testing.T) {
	f := newChannelOperationsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	from := now.Add(-24 * time.Hour)
	for _, a := range []struct {
		id   int64
		base string
	}{{f.account, "https://same.example:8443/A/v1/"}, {f.outsider, "https://same.example:8443/B/v1/"}} {
		_, err := integrationDB.Exec(`UPDATE accounts SET type='apikey',credentials=jsonb_build_object('base_url',$2::text),extra='{"cost_multiplier":0}' WHERE id=$1`, a.id, a.base)
		require.NoError(t, err)
		for i, at := range []time.Time{from, now, from.Add(-time.Microsecond)} {
			_, err = integrationDB.Exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,total_cost,actual_cost,group_id,created_at) VALUES($1,$2,$3,$4,'per-request',2,1,$5,$6)`, f.user, f.key, a.id, fmt.Sprintf("range-%d-%d", a.id, i), f.group, at)
			require.NoError(t, err)
		}
	}
	q := service.UpstreamOperationsFilter{From: from, Until: now, GroupID: f.group, Dimension: "upstream", ModelScope: "public", Sort: "name", Direction: "asc", Page: 1, PageSize: 1}
	read := func() map[string]any {
		out, err := f.repo.ReadUpstreamOperations(context.Background(), q)
		require.NoError(t, err)
		var data map[string]any
		require.NoError(t, json.Unmarshal(out.Usage, &data))
		require.Equal(t, "ready", out.Errors.Status)
		if q.Model != "" && q.ModelScope != "upstream" {
			require.Equal(t, "unsupported_scope", out.Quality.Status)
		} else {
			require.Equal(t, "ready", out.Quality.Status)
		}
		return data
	}
	first := read()
	require.Equal(t, 2.0, first["total"])
	require.Equal(t, 2.0, assertions.Type[map[string]any](t, first["summary"])["requests"])
	require.Len(t, first["rows"], 1)
	require.Equal(t, "https://same.example:8443/A/v1", assertions.Type[map[string]any](t, assertions.Type[[]any](t, first["rows"])[0])["key"])
	q.Page = 2
	second := read()
	require.Equal(t, first["summary"], second["summary"])
	require.Equal(t, "https://same.example:8443/B/v1", assertions.Type[map[string]any](t, assertions.Type[[]any](t, second["rows"])[0])["key"])
	q.Model = "nonexistent"
	empty := read()
	require.Equal(t, 0.0, assertions.Type[map[string]any](t, empty["summary"])["requests"])
}

func TestUpstreamOperationsSourceUsageSkipsUnmatchedTraces(t *testing.T) {
	f := newProfitChargeFixture(t)
	at := f.now()
	f.usage(f.account, "no-provider-charge", at)
	tx, err := f.db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`SET LOCAL jit=off`)
	require.NoError(t, err)
	// A join filter alone can run the correlated trace lookup for every
	// unbilled row. Check actual access, independent of index selection.
	var raw []byte
	err = tx.QueryRowContext(t.Context(), `EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF, FORMAT JSON) `+upstreamOperationsSourceUsage,
		at.Add(-time.Minute), at.Add(time.Minute), "[]", "", f.account, 0, "", "public", 20, 0).Scan(&raw)
	require.NoError(t, err)
	type node struct {
		Relation string  `json:"Relation Name"`
		Loops    int     `json:"Actual Loops"`
		Rows     float64 `json:"Actual Rows"`
		Plans    []node
	}
	var plan []struct{ Plan node }
	require.NoError(t, json.Unmarshal(raw, &plan))
	require.Len(t, plan, 1)
	var usageRows float64
	var traceScans int
	var visit func(node)
	visit = func(n node) {
		switch n.Relation {
		case "usage_logs":
			usageRows += n.Rows * float64(n.Loops)
		case "request_timing_details":
			traceScans += n.Loops
		}
		for _, child := range n.Plans {
			visit(child)
		}
	}
	visit(plan[0].Plan)
	require.Equal(t, 1.0, usageRows)
	require.Zero(t, traceScans, "usage without a supplier charge must skip trace reads")
}

func TestUpstreamOperationsSourceUsageSeparatesLocalAndSupplierGroups(t *testing.T) {
	f := newProfitChargeFixture(t)
	at := f.now()
	const supplierGroupID int64 = 9007199254740993
	localSalesGroupID := f.id(`INSERT INTO groups(name) VALUES($1) RETURNING id`, "source-usage-local-"+uuid.NewString())
	f.exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, f.account, localSalesGroupID)
	verifiedID := f.usage(f.account, "verified-request", at)
	pendingID := f.usage(f.account, "pending-request", at.Add(time.Second))
	for _, id := range []int64{verifiedID, pendingID} {
		_, err := f.db.Exec(`UPDATE usage_logs SET requested_model='public-model',upstream_model='wire-model',service_tier='priority',input_tokens=7,output_tokens=3,group_id=$2 WHERE id=$1`, id, localSalesGroupID)
		require.NoError(t, err)
	}

	origin := providerProfitDigest(profitChargeBase)
	keyHash := config.UpstreamKeyFingerprint("fixture-only")
	receipt := requesttiming.ProviderUsageReceipt{
		AccountID: f.account, SentAtUS: at.Add(-time.Millisecond).UnixMicro(), OriginHash: origin,
		RequestHash: providerProfitDigest("verified-request"), CredentialFingerprint: keyHash, ModelHash: providerProfitDigest("wire-model"),
	}
	receiptJSON, err := json.Marshal(receipt)
	require.NoError(t, err)
	_, err = f.db.Exec(`INSERT INTO request_timing_details(usage_log_id,trace_id,detail,provider_usage_receipt)
		VALUES($1,$2,'{}',$3::jsonb)`, verifiedID, uuid.NewString(), string(receiptJSON))
	require.NoError(t, err)

	window := service.ProviderProfitWindow{From: at.Add(-time.Minute), Until: at.Add(30 * time.Second)}
	bill := profitRemote(1, 11, "verified-request", at)
	bill.ReportedGroupID = supplierGroupID
	bill.RequestedModel = "wire-model"
	synced, err := f.sync(window, bill)
	require.NoError(t, err)
	require.Equal(t, service.ProviderProfitSyncResult{Matched: 1, Unmatched: 1}, synced)

	filter := service.UpstreamOperationsFilter{
		From: window.From, Until: window.Until, AccountID: f.account, Dimension: "account", ModelScope: "public",
		Sort: "requests", Direction: "desc", Page: 1, PageSize: 20,
	}
	out, err := f.r.ReadUpstreamOperations(context.Background(), filter)
	require.NoError(t, err)
	require.Equal(t, "ready", out.SourceUsage.Status)
	var data struct {
		SupplierMappingScope string `json:"supplier_mapping_scope"`
		Rows                 []struct {
			RequestedModel      string  `json:"requested_model"`
			SupplierGroupStatus string  `json:"supplier_group_status"`
			SupplierGroupID     *string `json:"supplier_group_id"`
			Requests            int     `json:"requests"`
		}
	}
	require.NoError(t, json.Unmarshal(out.SourceUsage.Data, &data))
	require.Equal(t, "reconciled_sub2api_usage_receipts_only", data.SupplierMappingScope)
	require.Len(t, data.Rows, 2)
	var verified, pending *struct {
		RequestedModel      string  `json:"requested_model"`
		SupplierGroupStatus string  `json:"supplier_group_status"`
		SupplierGroupID     *string `json:"supplier_group_id"`
		Requests            int     `json:"requests"`
	}
	for i := range data.Rows {
		row := &data.Rows[i]
		switch row.SupplierGroupStatus {
		case "verified":
			verified = row
		case "pending":
			pending = row
		}
	}
	require.NotNil(t, verified)
	require.Equal(t, "public-model", verified.RequestedModel)
	require.Equal(t, 1, verified.Requests)
	require.NotNil(t, verified.SupplierGroupID)
	require.Equal(t, fmt.Sprint(supplierGroupID), *verified.SupplierGroupID, "large supplier IDs must remain exact strings")
	require.NotEqual(t, fmt.Sprint(localSalesGroupID), *verified.SupplierGroupID)
	require.NotNil(t, pending)
	require.Equal(t, "public-model", pending.RequestedModel)
	require.Equal(t, 1, pending.Requests)
	require.Nil(t, pending.SupplierGroupID, "a local sales group or missing supplier receipt must not fill the actual supplier group")
}

func TestUpstreamOperationsSourceUsageGroupsRequestTimeModelAndTier(t *testing.T) {
	f := newChannelOperationsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	for i, row := range []struct {
		recorded, requested, upstream string
		tier                          any
		input, output                 int
	}{
		{recorded: "public-model", requested: "public-model", upstream: "provider-model", tier: "priority", input: 7, output: 3},
		{recorded: "public-model", requested: "public-model", upstream: "provider-model", tier: "priority", input: 5, output: 2},
		{recorded: "public-model", requested: "public-model", upstream: "provider-model", tier: nil, input: 4, output: 1},
		{recorded: "legacy-model", upstream: "", tier: "", input: 2, output: 1},
	} {
		_, err := integrationDB.Exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,requested_model,upstream_model,service_tier,input_tokens,output_tokens,group_id,created_at)
			 VALUES($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$10,$11,$12)`, f.user, f.key, f.account, fmt.Sprintf("source-usage-%d-%d", f.account, i), row.recorded, row.requested, row.upstream, row.tier, row.input, row.output, f.group, now.Add(time.Duration(i)*time.Second))
		require.NoError(t, err)
	}
	_, err := integrationDB.Exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,requested_model,upstream_model,service_tier,group_id,created_at)
	 VALUES($1,$2,$3,$4,'outside-model','outside-model','outside-upstream','standard',$5,$6)`, f.user, f.key, f.outsider,
		fmt.Sprintf("source-usage-outside-%d", f.account), f.group, now)
	require.NoError(t, err)
	q := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now.Add(time.Minute), AccountID: f.account, GroupID: f.group,
		Dimension: "account", ModelScope: "public", Sort: "requests", Direction: "desc", Page: 1, PageSize: 1}
	out, err := f.repo.ReadUpstreamOperations(context.Background(), q)
	require.NoError(t, err)
	require.Equal(t, "ready", out.SourceUsage.Status)
	var data struct {
		Version              int
		Source               string
		SupplierMappingScope string `json:"supplier_mapping_scope"`
		RequestScope         string `json:"request_scope"`
		Total                int
		Rows                 []struct {
			AccountID                     int64   `json:"account_id"`
			RequestedModel                *string `json:"requested_model"`
			UpstreamModel                 *string `json:"upstream_model"`
			ServiceTier                   *string `json:"service_tier"`
			Requests                      int     `json:"requests"`
			InputTokens                   int     `json:"input_tokens"`
			OutputTokens                  int     `json:"output_tokens"`
			UnknownRequestedModelRequests int     `json:"unknown_requested_model_requests"`
			UnknownUpstreamModelRequests  int     `json:"unknown_upstream_model_requests"`
			UnknownServiceTierRequests    int     `json:"unknown_service_tier_requests"`
		}
	}
	require.NoError(t, json.Unmarshal(out.SourceUsage.Data, &data))
	require.Equal(t, 2, data.Version)
	require.Equal(t, 3, data.Total, "total counts all account/model/tier buckets")
	require.Equal(t, "reconciled_sub2api_usage_receipts_only", data.SupplierMappingScope)
	require.Equal(t, "usage_log_records_not_successful_delivery_count", data.RequestScope)
	require.Len(t, data.Rows, 1)
	require.Equal(t, f.account, data.Rows[0].AccountID)
	require.NotNil(t, data.Rows[0].RequestedModel)
	require.Equal(t, "public-model", *data.Rows[0].RequestedModel)
	require.Equal(t, "provider-model", *data.Rows[0].UpstreamModel)
	require.Equal(t, "priority", *data.Rows[0].ServiceTier)
	require.Equal(t, 2, data.Rows[0].Requests)
	require.Equal(t, 12, data.Rows[0].InputTokens)
	require.Equal(t, 5, data.Rows[0].OutputTokens)
	q.Page = 2
	out, err = f.repo.ReadUpstreamOperations(context.Background(), q)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(out.SourceUsage.Data, &data))
	require.Len(t, data.Rows, 1, "page offset must select the next bucket")
	require.Equal(t, "public-model", *data.Rows[0].RequestedModel)
	require.Nil(t, data.Rows[0].ServiceTier, "an absent service tier remains unknown")
	q.PageSize, q.Page = 10, 1
	out, err = f.repo.ReadUpstreamOperations(context.Background(), q)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(out.SourceUsage.Data, &data))
	require.Equal(t, 3, data.Total)
	require.Len(t, data.Rows, 3)
	unknownRequestedModel := false
	for i := range data.Rows {
		row := data.Rows[i]
		if row.RequestedModel == nil {
			unknownRequestedModel = true
			require.Nil(t, row.UpstreamModel)
			require.Nil(t, row.ServiceTier)
			require.Equal(t, 1, row.UnknownRequestedModelRequests)
			require.Equal(t, 1, row.UnknownUpstreamModelRequests)
			require.Equal(t, 1, row.UnknownServiceTierRequests)
		}
	}
	require.True(t, unknownRequestedModel, "missing request model must not be reconstructed from billing model")
	require.NotContains(t, string(out.SourceUsage.Data), "api_key_id")
	require.NotContains(t, string(out.SourceUsage.Data), "user_id")
}

func TestUpstreamOperationsQualityRetainsCompleteFrozenRoundBoundary(t *testing.T) {
	f := newChannelOperationsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	_, err := integrationDB.Exec(`UPDATE accounts SET type='apikey',credentials='{"base_url":"https://quality.example/v1"}' WHERE id=$1`, f.account)
	require.NoError(t, err)
	var plan int64
	require.NoError(t, integrationDB.QueryRow(`INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config) VALUES($1,'current-model','*/30 * * * *',false,'{"quality":{}}') RETURNING id`, f.account).Scan(&plan))
	_, err = integrationDB.Exec(`INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at,created_at,pelican_config,quality_round_id,quality_action,quality_judgment,error_message) VALUES($1,'success',$2,$2,$2,'{"quality":{},"model_id":"a","model_ids":["a","b"],"parallel_count":1}','frozen-peer','passed','{"verdict":"correct"}','')`, plan, now.Add(-time.Minute))
	require.NoError(t, err)
	q := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now, Upstream: "https://quality.example/v1", AccountID: f.account, Model: "a", ModelScope: "upstream", Dimension: "model", Sort: "requests", Direction: "desc", Page: 1, PageSize: 20}
	out, err := f.repo.ReadUpstreamOperations(context.Background(), q)
	require.NoError(t, err)
	require.Equal(t, "ready", out.Quality.Status)
	var quality struct {
		Summary struct{ Passed, Inconclusive int }
		Rows    []struct {
			Complete bool `json:"round_complete"`
			Outcome  string
		}
	}
	require.NoError(t, json.Unmarshal(out.Quality.Data, &quality))
	require.Zero(t, quality.Summary.Passed, "missing peer still cannot pass after changing upstream cohort")
	require.Equal(t, 1, quality.Summary.Inconclusive)
	require.Len(t, quality.Rows, 1)
	require.False(t, quality.Rows[0].Complete)
}

func TestUpstreamOperationsIdleAccountsDiscoveredWithoutAnyModelChannel(t *testing.T) {
	var id int64
	require.NoError(t, integrationDB.QueryRow(`INSERT INTO accounts(name,platform,type,credentials) VALUES('idle upstream discovery','openai','apikey','{"base_url":"https://idle.example:8443/A/v1/"}') RETURNING id`).Scan(&id))
	t.Cleanup(func() { _, _ = integrationDB.Exec(`DELETE FROM accounts WHERE id=$1`, id) })
	now := time.Now().UTC()
	q := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now, AccountID: id, Dimension: "upstream", ModelScope: "public", Sort: "requests", Direction: "desc", Page: 1, PageSize: 20}
	out, err := (&channelRepository{db: integrationDB}).ReadUpstreamOperations(context.Background(), q)
	require.NoError(t, err)
	var data struct {
		Summary struct{ Requests int }
		Catalog []struct {
			Key      string
			Accounts int
		}
		Members []struct {
			ID  int64
			Key string
		}
		MemberTotal int `json:"member_total"`
	}
	require.NoError(t, json.Unmarshal(out.Usage, &data))
	require.Zero(t, data.Summary.Requests)
	require.Len(t, data.Catalog, 1)
	require.Equal(t, "https://idle.example:8443/A/v1", data.Catalog[0].Key)
	require.Equal(t, 1, data.Catalog[0].Accounts)
	require.Len(t, data.Members, 1)
	require.Equal(t, id, data.Members[0].ID)
	require.Equal(t, 1, data.MemberTotal)
}

func TestUpstreamOperationsSlowSectionPreservesSnapshot(t *testing.T) {
	tx, err := integrationDB.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`SET LOCAL statement_timeout='10s'`)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
	defer cancel()
	slow := readUpstreamSection(ctx, tx, `SELECT '{}'::jsonb FROM pg_sleep(3)`)
	require.Equal(t, "query_failed", slow.Status)
	require.JSONEq(t, "null", string(slow.Data))
	require.NoError(t, ctx.Err(), "diagnostics must leave time for the next section")
	next := readUpstreamSection(ctx, tx, `SELECT '{"records":2}'::jsonb`)
	require.Equal(t, "ready", next.Status)
	require.JSONEq(t, `{"records":2}`, string(next.Data))
	var timeout string
	require.NoError(t, tx.QueryRow(`SHOW statement_timeout`).Scan(&timeout))
	require.Equal(t, "10s", timeout)
	_, err = tx.Exec(`SET LOCAL statement_timeout='50ms'`)
	require.NoError(t, err)
	strict := readUpstreamSection(t.Context(), tx, `SELECT '{}'::jsonb FROM pg_sleep(0.3)`)
	require.Equal(t, "query_failed", strict.Status, "preserve stricter database limits")
	require.NoError(t, tx.Commit())
}

func TestUpstreamOperationsBlockedAttemptsPreserveProbeEvidence(t *testing.T) {
	f := newChannelOperationsFixture(t)
	blocker, err := integrationDB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	_, err = blocker.Exec(`LOCK TABLE request_connection_traces IN ACCESS EXCLUSIVE MODE NOWAIT`)
	require.NoError(t, err)
	now := time.Now().UTC()
	q := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now, AccountID: f.account,
		Dimension: "account", ModelScope: "public", Sort: "requests", Direction: "desc", Page: 1, PageSize: 20}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	out, err := f.repo.ReadUpstreamOperations(ctx, q)
	require.NoError(t, err)
	require.Equal(t, "query_failed", out.Attempts.Status)
	require.JSONEq(t, "null", string(out.Attempts.Data))
	for _, section := range []service.ChannelOperationsSection{out.SourceUsage, out.Errors, out.ModelTests, out.Quality, out.RawCache, out.Availability} {
		require.Equal(t, "ready", section.Status, section.Error)
	}
	require.False(t, out.Quality.QueriedAt.After(out.Attempts.QueriedAt))
	require.False(t, out.ModelTests.QueriedAt.After(out.RawCache.QueriedAt))
	require.NoError(t, blocker.Rollback())
	out, err = f.repo.ReadUpstreamOperations(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, "ready", out.Attempts.Status)
}

func TestUpstreamOperationsJITSettingStaysInsideSnapshot(t *testing.T) {
	db, err := sql.Open("postgres", integrationDSN)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(t.Context(), "SET jit=on")
	require.NoError(t, err)
	now := time.Now().UTC()
	q := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now,
		Dimension: "upstream", ModelScope: "public", Sort: "requests", Direction: "desc", Page: 1, PageSize: 20}
	out, err := (&channelRepository{db: db}).ReadUpstreamOperations(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, "ready", out.Attempts.Status)
	var jit string
	require.NoError(t, db.QueryRowContext(t.Context(), "SHOW jit").Scan(&jit))
	require.Equal(t, "on", jit, "snapshot settings must not leak into the next pooled business query")
}

func TestUpstreamOperationsDiagnosticRecordRetainsTypesAndPresence(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"numeric", `{"version":1,"attempts":[],"truncated":false}`, `{"version":1,"attempts":[],"truncated":false,"has_truncated":true}`},
		{"wrong_types", `{"version":"1","attempts":{},"truncated":null}`, `{"version":"1","attempts":{},"truncated":null,"has_truncated":true}`},
		{"absent", `{}`, `{"version":null,"attempts":null,"truncated":null,"has_truncated":false}`},
		{"null", `null`, `{"version":null,"attempts":null,"truncated":null,"has_truncated":false}`},
		{"array", `["truncated"]`, `{"version":null,"attempts":null,"truncated":null,"has_truncated":true}`},
		{"scalar", `42`, `{"version":null,"attempts":null,"truncated":null,"has_truncated":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw []byte
			err := integrationDB.QueryRowContext(t.Context(), `SELECT jsonb_build_object(
 'version',j.version,'attempts',j.attempts,'truncated',j.truncated,'has_truncated',src.detail ? 'truncated')
 FROM (SELECT $1::jsonb AS detail) src CROSS JOIN LATERAL `+upstreamTimingDetailRecord("src.detail"), tc.input).Scan(&raw)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(raw))
		})
	}
}

func TestUpstreamOperationsLineCardsPriceAndFrozenPelicanModels(t *testing.T) {
	f := newChannelOperationsFixture(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err := integrationDB.Exec(`UPDATE accounts SET type='apikey',rate_multiplier=0.2,credentials='{"api_key":"fixture-must-not-leak","base_url":"https://line.example/v1"}',extra='{"cost_multiplier":0.08,"upstream_billing_probe":{"status":"unsupported","data":{"provider":"new_api","object":"new_api.group_billing","billing_scope":"group","group_rate_source":"unconfirmed","public_group_rate_multiplier":0.1,"api_key":"must-not-leak","raw_body":"must-not-leak"}}}' WHERE id=$1`, f.account)
	require.NoError(t, err)
	repo := NewPelicanGroupTestRepository(integrationDB)
	plan, err := repo.CreatePlan(t.Context(), newPelicanGroupTestPlan(f.group, true, now.Add(time.Hour)))
	require.NoError(t, err)
	cfg := &service.PelicanTestConfig{ModelID: "frozen-model", ReasoningEffort: "low"}
	old, err := repo.CreateResult(t.Context(), &service.PelicanGroupTestResult{PlanID: plan.ID, AccountID: f.account, Status: "success", ResponseText: "<svg>fixture-body-do-not-return</svg>", PelicanConfig: cfg, StartedAt: now.Add(-20 * time.Minute), FinishedAt: now.Add(-19 * time.Minute)})
	require.NoError(t, err)
	latest, err := repo.CreateResult(t.Context(), &service.PelicanGroupTestResult{PlanID: plan.ID, AccountID: f.account, Status: "failed", ErrorMessage: "fixture-error-do-not-return", Attempts: []service.PelicanGroupTestAttempt{{AccountID: f.outsider, Error: "fixture-attempt-do-not-return"}}, PelicanConfig: cfg, StartedAt: now.Add(-10 * time.Minute), FinishedAt: now.Add(-9 * time.Minute)})
	require.NoError(t, err)
	_, err = repo.CreateResult(t.Context(), &service.PelicanGroupTestResult{PlanID: plan.ID, AccountID: f.outsider, Status: "success", ResponseText: "<svg>outsider</svg>", PelicanConfig: cfg, StartedAt: now.Add(-5 * time.Minute), FinishedAt: now.Add(-4 * time.Minute)})
	require.NoError(t, err)
	_, err = repo.CreateResult(t.Context(), &service.PelicanGroupTestResult{PlanID: plan.ID, AccountID: f.account, Status: "success", ResponseText: "<svg>legacy</svg>", StartedAt: now.Add(-3 * time.Minute), FinishedAt: now.Add(-2 * time.Minute)})
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE pelican_group_test_plans SET model_id='changed-plan-model' WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	q := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now, AccountID: f.account, GroupID: f.group, Model: "frozen-model", ModelScope: "public", Dimension: "account", Sort: "name", Direction: "asc", Page: 1, PageSize: 20}
	out, err := f.repo.ReadUpstreamOperations(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, "ready", out.ModelTests.Status, string(out.ModelTests.Data))
	var tests struct {
		Rows []struct {
			ID, AccountID int64
			Model         string
			Status        string
			Artwork       struct{ ID int64 } `json:"artwork"`
		} `json:"rows"`
	}
	require.NoError(t, json.Unmarshal(out.ModelTests.Data, &tests))
	require.Len(t, tests.Rows, 1)
	require.Equal(t, latest.ID, tests.Rows[0].ID)
	require.Equal(t, "failed", tests.Rows[0].Status)
	require.Equal(t, "frozen-model", tests.Rows[0].Model)
	require.Equal(t, old.ID, tests.Rows[0].Artwork.ID)
	for _, secret := range []string{"fixture-body-do-not-return", "fixture-error-do-not-return", "fixture-attempt-do-not-return", "changed-plan-model"} {
		require.NotContains(t, string(out.ModelTests.Data), secret)
	}
	require.NotContains(t, string(out.Usage), "must-not-leak")
	var usage struct {
		Members []struct {
			Rate    float64 `json:"rate_multiplier"`
			Cost    float64 `json:"cost_multiplier"`
			Metrics struct {
				Requests int64 `json:"requests"`
			}
			Billing json.RawMessage `json:"billing_probe"`
		} `json:"members"`
	}
	require.NoError(t, json.Unmarshal(out.Usage, &usage))
	require.Len(t, usage.Members, 1)
	require.Equal(t, 0.2, usage.Members[0].Rate)
	require.Equal(t, 0.08, usage.Members[0].Cost)
	require.Contains(t, string(usage.Members[0].Billing), "public_group_rate_multiplier")
	q.ModelScope = "upstream"
	out, err = f.repo.ReadUpstreamOperations(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, "unsupported_scope", out.ModelTests.Status)
	q.ModelScope = "public"
	q.Model = "changed-plan-model"
	out, err = f.repo.ReadUpstreamOperations(t.Context(), q)
	require.NoError(t, err)
	require.Contains(t, string(out.ModelTests.Data), `"total": 0`)
}

func TestUpstreamOperationsLineCardsOnlyReportKnownQuoteBlocks(t *testing.T) {
	f := newChannelOperationsFixture(t)
	now := time.Now().UTC()
	filter := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now, AccountID: f.account, GroupID: f.group,
		ModelScope: "public", Dimension: "account", Sort: "name", Direction: "asc", Page: 1, PageSize: 20}
	for _, tc := range []struct{ status, reason, block, want string }{
		{"failed", "group_selection_unconfirmed", "", "group_selection_unconfirmed"},
		{"failed", "applicability_declaration_replayed", "", "applicability_declaration_replayed"},
		{"failed", "group_selection_unconfirmed:private-error", "private-error", ""},
		{"failed", "private-error", "group_selection_unconfirmed", "group_selection_unconfirmed"},
		{"unsupported", "unsupported", "applicability_declaration_replayed", "applicability_declaration_replayed"},
		{"ok", "group_selection_unconfirmed", "applicability_declaration_replayed", ""},
	} {
		_, err := integrationDB.Exec(`UPDATE accounts SET type='apikey',extra=jsonb_build_object('upstream_billing_probe',
			jsonb_build_object('status',$2::text,'last_error',$3::text,'quote_block',$4::text,'data',jsonb_build_object('effective_rate_multiplier',0.1,'raw_body','private-error'))) WHERE id=$1`, f.account, tc.status, tc.reason, tc.block)
		require.NoError(t, err)
		out, err := f.repo.ReadUpstreamOperations(t.Context(), filter)
		require.NoError(t, err)
		require.NotContains(t, string(out.Usage), "private-error")
		var usage struct {
			Members []struct {
				Billing service.UpstreamBillingProbeSnapshot `json:"billing_probe"`
			} `json:"members"`
		}
		require.NoError(t, json.Unmarshal(out.Usage, &usage))
		require.Len(t, usage.Members, 1)
		require.Equal(t, tc.status, usage.Members[0].Billing.Status)
		require.Empty(t, usage.Members[0].Billing.LastError)
		require.Equal(t, tc.want, usage.Members[0].Billing.QuoteBlock)
		require.Equal(t, 0.1, usage.Members[0].Billing.Data["effective_rate_multiplier"])
	}
}

func TestUpstreamOperationsAvailabilityUsesCurrentAuthority(t *testing.T) {
	f := newChannelOperationsFixture(t)
	_, err := integrationDB.Exec(`UPDATE accounts SET type='apikey' WHERE id=$1`, f.account)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	var plan int64
	require.NoError(t, integrationDB.QueryRow(`INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config) VALUES($1,'target','*/30 * * * *',true,'{"availability":{"valid_for_seconds":60}}') RETURNING id`, f.account).Scan(&plan))
	filter := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now, AccountID: f.account, Model: "target", ModelScope: "public", Dimension: "account", Sort: "name", Direction: "asc", Page: 1, PageSize: 20}
	read := func() service.ChannelOperationsSection {
		t.Helper()
		out, err := f.repo.ReadUpstreamOperations(t.Context(), filter)
		require.NoError(t, err)
		raw, err := json.Marshal(out)
		require.NoError(t, err)
		var projection struct {
			Availability service.ChannelOperationsSection `json:"availability"`
		}
		require.NoError(t, json.Unmarshal(raw, &projection))
		return projection.Availability
	}
	first := read()
	require.Equal(t, "ready", first.Status)
	require.Contains(t, string(first.Data), `"model_id":"target"`)
	require.Contains(t, string(first.Data), `"status":"unknown"`)
	require.Contains(t, string(first.Data), `"reason":"not_observed"`)
	writeState := func(status string, age time.Duration) {
		t.Helper()
		tx, err := integrationDB.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		fp, err := accountRouteFingerprintWithBinding(t.Context(), tx, f.account, false, nil)
		require.NoError(t, err)
		var observed time.Time
		require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT clock_timestamp()-interval '1 second'`).Scan(&observed))
		observed = observed.Add(-age)
		until := observed.Add(time.Minute)
		probe := &service.AvailabilityProbeResult{Version: 1, Status: status, Reason: "completed_response", StartedAt: observed.Add(-time.Second), FinishedAt: observed, AttemptCount: 1, Scope: &service.AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "wire-target", Capability: "text", ServiceTier: "default", ReasoningEffort: "low"}}
		fault := int64(0)
		state, err := json.Marshal(availabilityStoredState{AvailabilityState: service.AvailabilityState{Decision: probe, Observation: &service.AvailabilityProbeResult{Version: 1, Status: "inconclusive", StartedAt: observed, FinishedAt: observed}, ValidUntil: &until}, FaultVersion: &fault})
		require.NoError(t, err)
		_, err = tx.ExecContext(t.Context(), `INSERT INTO account_availability_states(plan_id,model_id,plan_version,route_fingerprint,round_lease,state) SELECT id,'target',updated_at,$2,clock_timestamp(),$3 FROM scheduled_test_plans WHERE id=$1 ON CONFLICT(plan_id,model_id) DO UPDATE SET plan_version=EXCLUDED.plan_version,route_fingerprint=EXCLUDED.route_fingerprint,state=EXCLUDED.state`, plan, fp[:], state)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	}
	for _, status := range []string{"pass", "fail", "pass"} {
		writeState(status, 0)
		var before, after string
		require.NoError(t, integrationDB.QueryRow(`SELECT state::text FROM account_availability_states WHERE plan_id=$1`, plan).Scan(&before))
		section := read()
		require.Contains(t, string(section.Data), `"status":"`+status+`"`)
		require.Contains(t, string(section.Data), `"status":"inconclusive"`)
		require.Contains(t, string(section.Data), `"model":"wire-target"`)
		require.NotContains(t, string(section.Data), "route_fingerprint")
		require.NotContains(t, string(section.Data), "fault_version")
		require.NotContains(t, string(section.Data), "synthetic-fixture-only")
		require.NoError(t, integrationDB.QueryRow(`SELECT state::text FROM account_availability_states WHERE plan_id=$1`, plan).Scan(&after))
		require.Equal(t, before, after, "snapshot reads must not change availability state")
	}
	writeState("pass", 2*time.Minute)
	require.Contains(t, string(read().Data), `"reason":"expired"`)
	writeState("pass", 0)
	_, err = integrationDB.Exec(`UPDATE scheduled_test_plans SET availability_fault_version=availability_fault_version+1 WHERE id=$1`, plan)
	require.NoError(t, err)
	require.Contains(t, string(read().Data), `"reason":"new_fault_event"`)
	_, err = integrationDB.Exec(`UPDATE scheduled_test_plans SET availability_fault_version=0 WHERE id=$1`, plan)
	require.NoError(t, err)
	require.Contains(t, string(read().Data), `"reason":"latest_decision"`)
	filter.ModelScope = "upstream"
	require.Equal(t, "unsupported_scope", read().Status)
	filter.ModelScope = "public"
	filter.Model = "other-model"
	require.NotContains(t, string(read().Data), `"model_id":"target"`)
	filter.Model = "target"
	_, err = integrationDB.Exec(`UPDATE accounts SET credentials='{"api_key":"rotated-fixture-only"}' WHERE id=$1`, f.account)
	require.NoError(t, err)
	require.Contains(t, string(read().Data), `"reason":"route_changed"`)
	writeState("pass", 0)
	_, err = integrationDB.Exec(`UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan)
	require.NoError(t, err)
	require.Contains(t, string(read().Data), `"reason":"rule_paused"`)
}

func TestUpstreamOperationsAvailabilityLimitsPagingAndFailureRecovery(t *testing.T) {
	f := newChannelOperationsFixture(t)
	_, err := integrationDB.Exec(`INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config) SELECT $1,'target','*/30 * * * *',false,'{"availability":{"valid_for_seconds":60}}'::jsonb FROM generate_series(1,101)`, f.account)
	require.NoError(t, err)
	now := time.Now().UTC()
	filter := service.UpstreamOperationsFilter{From: now.Add(-time.Hour), Until: now, AccountID: f.account, Dimension: "upstream", ModelScope: "public", Sort: "name", Direction: "asc", Page: 1, PageSize: 1}
	read := func() *service.UpstreamOperationsSnapshot {
		t.Helper()
		out, readErr := f.repo.ReadUpstreamOperations(t.Context(), filter)
		require.NoError(t, readErr)
		return out
	}
	out := read()
	require.Equal(t, "ready", out.Availability.Status)
	var data operationsAvailability
	require.NoError(t, json.Unmarshal(out.Availability.Data, &data))
	require.Equal(t, 101, data.PlanTotal)
	require.Equal(t, 100, data.ModelsLoaded)
	require.Len(t, data.Reports, 100)
	require.True(t, data.Truncated)
	filter.Page = 2
	out = read()
	require.NoError(t, json.Unmarshal(out.Availability.Data, &data))
	require.Empty(t, data.Reports)
	filter.Page = 1
	_, err = integrationDB.Exec(`UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{availability}','"bad"'::jsonb) WHERE account_id=$1`, f.account)
	require.NoError(t, err)
	out = read()
	require.Equal(t, "query_failed", out.Availability.Status)
	_, err = integrationDB.Exec(`UPDATE scheduled_test_plans SET pelican_config='{"availability":{"valid_for_seconds":"bad"}}' WHERE account_id=$1`, f.account)
	require.NoError(t, err)
	out = read()
	require.Equal(t, "query_failed", out.Availability.Status)
	require.Contains(t, string(out.Usage), "member_total", "a failed availability section must not roll back other reads")
	require.Equal(t, "ready", out.Errors.Status)
	_, err = integrationDB.Exec(`UPDATE scheduled_test_plans SET pelican_config='{"availability":{"valid_for_seconds":60}}' WHERE account_id=$1`, f.account)
	require.NoError(t, err)
	require.Equal(t, "ready", read().Availability.Status)
	tx, err := integrationDB.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	raw, err := operationsAccounts(t.Context(), tx, filter)
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE scheduled_test_plans SET pelican_config=pelican_config-'availability' WHERE account_id=$1`, f.account)
	require.NoError(t, err)
	args := []any{filter.From, filter.Until, string(raw), filter.Upstream, filter.AccountID, filter.GroupID, filter.Model, filter.ModelScope, filter.PageSize, 0}
	sameSnapshot := readUpstreamAvailability(t.Context(), tx, filter, args)
	require.Equal(t, "ready", sameSnapshot.Status)
	require.NoError(t, json.Unmarshal(sameSnapshot.Data, &data))
	require.Equal(t, 101, data.PlanTotal, "the availability projection must not open a second, newer transaction")
	require.NoError(t, tx.Commit())
	require.NoError(t, json.Unmarshal(read().Availability.Data, &data))
	require.Empty(t, data.Reports)
}
