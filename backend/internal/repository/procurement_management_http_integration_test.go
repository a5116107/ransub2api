//go:build integration

package repository_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestProcurementManagementAdminHTTP(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var product, source, account int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('Review HTTP product','openai') RETURNING id`).Scan(&product))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('Review HTTP source','openai') RETURNING id`).Scan(&source))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra,status,schedulable) VALUES('Review HTTP account','openai','apikey','{"api_key":"private-http-management-key"}','{}','active',true) RETURNING id`).Scan(&account))
	_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2),($1,$3)`, account, product, source)
	require.NoError(t, err)
	policy := fmt.Sprintf(`{"version":6,"revision":1,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":[%d]}`, source)
	_, err = db.ExecContext(ctx, `UPDATE groups SET procurement_policy=$2::jsonb WHERE id=$1`, product, policy)
	require.NoError(t, err)
	users := repository.NewUserRepository(client, db)
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "management-local-fixture", ExpireHour: 1}}
	auth := service.NewAuthService(client, users, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	tokens := map[string]string{}
	for _, role := range []string{"admin", "user", "observer"} {
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,'private-management-password-hash',$2) RETURNING id`, "management-"+role+"@test.invalid", role).Scan(&id))
		user, err := users.GetByID(ctx, id)
		require.NoError(t, err)
		tokens[role], err = auth.GenerateToken(ctx, user)
		require.NoError(t, err)
	}
	pricingDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(pricingDir, "model_pricing.json"), []byte(`{"sol":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025,"input_cost_per_token_priority":0.000004,"output_cost_per_token_priority":0.00002,"cache_read_input_token_cost_priority":0,"cache_creation_input_token_cost_priority":0.000005}}`), 0600))
	pricing := service.NewPricingService(&config.Config{Pricing: config.PricingConfig{DataDir: pricingDir, UpdateIntervalHours: 24}}, nil)
	require.NoError(t, pricing.Initialize())
	t.Cleanup(pricing.Stop)
	h := admin.NewChannelHandler(service.NewChannelService(repository.NewChannelRepository(db), nil, nil, pricing, nil), nil, nil)
	router := gin.New()
	protected := router.Group("/api/v1/admin")
	protected.Use(gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, service.NewUserService(users, nil, nil, nil), nil, nil)))
	protected.Use((&admin.AccountHandler{}).AuthorizeObserver)
	base := "/upstream-procurement/products/:id/management"
	protected.GET(base, h.ProcurementManagement)
	protected.POST(base+"/preview", h.ProcurementManagement)
	protected.PUT(base, h.ProcurementManagement)
	run := func(method, suffix, role, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, fmt.Sprintf("/api/v1/admin/upstream-procurement/products/%d/management%s", product, suffix), strings.NewReader(body))
		if tokens[role] != "" {
			req.Header.Set("Authorization", "Bearer "+tokens[role])
		}
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		for _, private := range []string{"private-http-management-key", "private-management-password-hash", "credentials", "password_hash", "pq:"} {
			require.NotContains(t, w.Body.String(), private)
		}
		return w
	}
	ids := fmt.Sprintf(`{"account_ids":[%d]}`, account)
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
		suffix, body := "", ""
		if method == http.MethodPost {
			suffix = "/preview"
			body = ids
		}
		if method == http.MethodPut {
			body = `{"version":1,"mode":"manual","expected_revision":0}`
		}
		require.Equal(t, 401, run(method, suffix, "", body).Code)
		require.Equal(t, 403, run(method, suffix, "user", body).Code)
		require.Equal(t, 403, run(method, suffix, "observer", body).Code)
	}
	w := run(http.MethodGet, "", "admin", "")
	require.Equal(t, 200, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	for _, body := range []string{`{}`, `{"account_ids":[1,1]}`, `{"account_ids":[0]}`, `{"account_ids":[1],"future":1}`, strings.Repeat("x", 65537)} {
		require.Equal(t, 400, run(http.MethodPost, "/preview", "admin", body).Code)
	}
	w = run(http.MethodPost, "/preview", "admin", ids)
	require.Equal(t, 200, w.Code, w.Body.String())
	var preview struct {
		Data service.ProcurementManagementPreview `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &preview))
	require.True(t, preview.Data.CanConfirm)
	command := service.ProcurementManagementCommand{Version: 1, Mode: "review", ExpectedRevision: 0, AccountIDs: []int64{account}, ObservedAt: preview.Data.ObservedAt, Fingerprint: preview.Data.Fingerprint}
	raw, err := json.Marshal(command)
	require.NoError(t, err)
	w = run(http.MethodPut, "", "admin", string(raw))
	require.Equal(t, 200, w.Code, w.Body.String())
	var saved struct {
		Data service.ProcurementManagementState `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
	require.Equal(t, int64(1), saved.Data.Revision)
	require.Equal(t, 1, saved.Data.CurrentOwned)
	w = run(http.MethodGet, "", "admin", "")
	require.Equal(t, 200, w.Code)
	var read struct {
		Data service.ProcurementManagementState `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &read))
	require.Equal(t, saved.Data, read.Data)
	require.Equal(t, 409, run(http.MethodPut, "", "admin", string(raw)).Code)
	require.Equal(t, 400, run(http.MethodPut, "", "admin", `{"version":1,"mode":"automatic","expected_revision":1}`).Code)
	_, err = db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'broken') ON CONFLICT(key) DO UPDATE SET value='broken'`, service.ProcurementCatalogSettingKey)
	require.NoError(t, err)
	w = run(http.MethodPost, "/preview", "admin", ids)
	require.Equal(t, 503, w.Code, w.Body.String())
	w = run(http.MethodGet, "", "admin", "")
	require.Equal(t, 200, w.Code)
	w = run(http.MethodPut, "", "admin", `{"version":1,"mode":"manual","expected_revision":1}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
	require.Equal(t, "manual", saved.Data.Mode)
	require.Zero(t, saved.Data.CurrentOwned)
	require.Equal(t, 1, saved.Data.RetainedOwned)
	t.Run("source-bound current evidence and atomic review", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `DELETE FROM settings WHERE key=$1`, service.ProcurementCatalogSettingKey)
		require.NoError(t, err)
		var outbound atomic.Int64
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { outbound.Add(1); w.WriteHeader(500) }))
		t.Cleanup(upstream.Close)
		credentials, err := json.Marshal(map[string]any{"api_key": "private-http-management-key", "base_url": upstream.URL})
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=$2 WHERE id=$1`, account, string(credentials))
		require.NoError(t, err)
		input := repository.ProcurementManagementSourceScopeTestInput(t, db, product, source, account)
		draft, err := json.Marshal(service.ProcurementManagementPreviewCommand{AccountIDs: []int64{account}, Scopes: input.Scopes})
		require.NoError(t, err)
		for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
			require.Equal(t, code, run(http.MethodPost, "/preview", role, string(draft)).Code)
		}
		preview := func() service.ProcurementManagementPreview {
			t.Helper()
			w := run(http.MethodPost, "/preview", "admin", string(draft))
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			var response struct {
				Data service.ProcurementManagementPreview `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			require.Equal(t, 2, response.Data.Version)
			return response.Data
		}
		p := preview()
		details, _ := json.Marshal(p)
		require.True(t, p.CanConfirm, "%s", details)
		require.Equal(t, "pass", p.ScopeReviews[0].Product.EvaluatedGates.State)
		require.Equal(t, "not_evaluated", p.ScopeReviews[0].Qualification)
		require.False(t, p.ScopeReviews[0].SourceObservation.Dispatchable)
		body := func(p service.ProcurementManagementPreview) string {
			t.Helper()
			raw, err := json.Marshal(service.ProcurementManagementCommand{Version: 2, Mode: "review", ExpectedRevision: p.State.Revision, AccountIDs: []int64{account}, Scopes: p.Scopes, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint})
			require.NoError(t, err)
			return string(raw)
		}
		for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
			require.Equal(t, code, run(http.MethodPut, "", role, body(p)).Code)
		}
		_, err = db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, product)
		require.NoError(t, err)
		require.Equal(t, 409, run(http.MethodPut, "", "admin", body(p)).Code)
		require.False(t, preview().CanConfirm)
		_, err = db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, product)
		require.NoError(t, err)
		p = preview()
		require.True(t, p.CanConfirm)
		w := run(http.MethodPut, "", "admin", body(p))
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, 409, run(http.MethodPut, "", "admin", body(p)).Code)
		for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
			require.Equal(t, code, run(http.MethodGet, "", role, "").Code)
		}
		readResponse := run(http.MethodGet, "", "admin", "")
		require.Equal(t, 200, readResponse.Code)
		require.Equal(t, "no-store", readResponse.Header().Get("Cache-Control"))
		var current struct {
			Data service.ProcurementManagementState `json:"data"`
		}
		require.NoError(t, json.Unmarshal(readResponse.Body.Bytes(), &current))
		require.Equal(t, 2, current.Data.Version)
		require.Equal(t, "saved", current.Data.ScopeState)
		require.Equal(t, p.Scopes, current.Data.Scopes)
		for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
			require.Equal(t, code, run(http.MethodPost, "/preview", role, `{"review_saved":true}`).Code)
		}
		reviewFixtures := map[string]json.RawMessage{}
		reviewSaved := func(name, operation string) {
			t.Helper()
			before := snapshotManagementHTTP(t, db, product)
			response := run(http.MethodPost, "/preview", "admin", `{"review_saved":true}`)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
			var result struct {
				Data service.ProcurementManagementPreview `json:"data"`
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
			require.Equal(t, 3, result.Data.Version)
			require.False(t, result.Data.CanConfirm)
			require.Empty(t, result.Data.Fingerprint)
			require.NotNil(t, result.Data.Reconciliation)
			require.Len(t, result.Data.Reconciliation.Changes, 1)
			require.Equal(t, operation, result.Data.Reconciliation.Changes[0].Operation)
			require.Equal(t, "not_evaluated", result.Data.Reconciliation.Qualification)
			require.False(t, result.Data.Reconciliation.CanApply)
			require.False(t, result.Data.Reconciliation.Dispatchable)
			require.Equal(t, before, snapshotManagementHTTP(t, db, product))
			require.Equal(t, 400, run(http.MethodPut, "", "admin", response.Body.String()).Code)
			reviewFixtures[name] = append(json.RawMessage(nil), response.Body.Bytes()...)
		}
		reviewSaved("retained", "retain")
		_, err = db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, product)
		require.NoError(t, err)
		reviewSaved("withdrawn", "withdraw")
		_, err = db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, product)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, account, product)
		require.NoError(t, err)
		reviewSaved("restored", "restore")
		_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, product)
		require.NoError(t, err)
		reviewSaved("protected", "protected")
		t.Run("manual saved delta confirmation", func(t *testing.T) {
			for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
				require.Equal(t, code, run(http.MethodPost, "/preview", role, `{"reconcile_saved":true}`).Code)
			}
			reconcile := func() service.ProcurementManagementPreview {
				t.Helper()
				before := snapshotManagementHTTP(t, db, product)
				response := run(http.MethodPost, "/preview", "admin", `{"reconcile_saved":true}`)
				require.Equal(t, 200, response.Code, response.Body.String())
				require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
				var result struct {
					Data service.ProcurementManagementPreview `json:"data"`
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
				require.Equal(t, 4, result.Data.Version)
				require.Equal(t, "not_evaluated", result.Data.Reconciliation.Qualification)
				require.False(t, result.Data.Reconciliation.Dispatchable)
				require.Equal(t, before, snapshotManagementHTTP(t, db, product))
				require.NotContains(t, response.Body.String(), "private-http-management-key")
				reviewFixtures["manual-"+result.Data.Reconciliation.Changes[0].Operation] = append(json.RawMessage(nil), response.Body.Bytes()...)
				return result.Data
			}
			require.False(t, reconcile().CanConfirm, "an existing manual membership must stay protected")
			_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, account, product)
			require.NoError(t, err)
			p := reconcile()
			require.True(t, p.CanConfirm)
			require.Equal(t, "restore", p.Reconciliation.Changes[0].Operation)
			confirm := func(p service.ProcurementManagementPreview) string {
				t.Helper()
				raw, err := json.Marshal(service.ProcurementManagementCommand{Version: 3, Mode: "reconcile", ExpectedRevision: p.State.Revision, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint})
				require.NoError(t, err)
				return string(raw)
			}
			for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
				require.Equal(t, code, run(http.MethodPut, "", role, confirm(p)).Code)
			}
			require.Equal(t, 400, run(http.MethodPut, "", "admin", strings.TrimSuffix(confirm(p), "}")+`,"account_ids":[]}`).Code)
			applied := run(http.MethodPut, "", "admin", confirm(p))
			require.Equal(t, 200, applied.Code, applied.Body.String())
			require.Equal(t, "no-store", applied.Header().Get("Cache-Control"))
			require.Equal(t, 409, run(http.MethodPut, "", "admin", confirm(p)).Code)
			read := run(http.MethodGet, "", "admin", "")
			require.Equal(t, 200, read.Code)
			reviewFixtures["manual-saved"] = append(json.RawMessage(nil), read.Body.Bytes()...)
			var saved struct {
				Data service.ProcurementManagementState `json:"data"`
			}
			require.NoError(t, json.Unmarshal(read.Body.Bytes(), &saved))
			require.Equal(t, p.State.Revision, saved.Data.Revision)
			require.Equal(t, p.State.Scopes, saved.Data.Scopes)
			require.Equal(t, 1, saved.Data.CurrentOwned)
			_, err = db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, product)
			require.NoError(t, err)
			p = reconcile()
			require.True(t, p.CanConfirm)
			require.Equal(t, "withdraw", p.Reconciliation.Changes[0].Operation)
			applied = run(http.MethodPut, "", "admin", confirm(p))
			require.Equal(t, 200, applied.Code, applied.Body.String())
			var count int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups WHERE account_id=$1 AND group_id=$2`, account, product).Scan(&count))
			require.Zero(t, count)
			require.Zero(t, outbound.Load(), "manual member confirmation only re-reads evidence, never calls the supplier")
			_, err = db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, product)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, product)
			require.NoError(t, err)
		})
		if fixturePath := os.Getenv("SUB2API_TEST_MEMBER_REVIEW_FIXTURE"); fixturePath != "" {
			encoded, err := json.Marshal(reviewFixtures)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(fixturePath, encoded, 0600))
		}
		implicit := run(http.MethodPost, "/preview", "admin", ids)
		require.Equal(t, 200, implicit.Code, implicit.Body.String())
		var inherited struct {
			Data service.ProcurementManagementPreview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(implicit.Body.Bytes(), &inherited))
		require.Equal(t, p.Scopes, inherited.Data.Scopes)
		require.True(t, inherited.Data.CanConfirm)
		legacy, err := json.Marshal(service.ProcurementManagementCommand{Version: 1, Mode: "review", ExpectedRevision: current.Data.Revision, AccountIDs: []int64{account}, ObservedAt: inherited.Data.ObservedAt, Fingerprint: inherited.Data.Fingerprint})
		require.NoError(t, err)
		require.Equal(t, 409, run(http.MethodPut, "", "admin", string(legacy)).Code)
		_, err = db.ExecContext(ctx, `UPDATE groups SET procurement_management=jsonb_set(procurement_management,'{scopes}','[{"credentials":"private-http-management-key"}]') WHERE id=$1`, product)
		require.NoError(t, err)
		invalid := run(http.MethodGet, "", "admin", "")
		require.Equal(t, 200, invalid.Code, invalid.Body.String())
		current.Data = service.ProcurementManagementState{}
		require.NoError(t, json.Unmarshal(invalid.Body.Bytes(), &current))
		require.Equal(t, "invalid", current.Data.ScopeState)
		require.Empty(t, current.Data.Scopes)
		require.Equal(t, 503, run(http.MethodPost, "/preview", "admin", ids).Code)
		manual, err := json.Marshal(service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: current.Data.Revision})
		require.NoError(t, err)
		cleared := run(http.MethodPut, "", "admin", string(manual))
		require.Equal(t, 200, cleared.Code, cleared.Body.String())
		require.Zero(t, outbound.Load(), "membership evidence review must never call the supplier")
	})
	_, err = db.ExecContext(ctx, `ALTER TABLE groups DROP CONSTRAINT groups_procurement_management_contract`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE groups SET procurement_management='{"version":2,"mode":"automatic","revision":3}' WHERE id=$1`, product)
	require.NoError(t, err)
	require.Equal(t, 503, run(http.MethodGet, "", "admin", "").Code)
	require.Equal(t, 503, run(http.MethodPut, "", "admin", `{"version":1,"mode":"manual","expected_revision":3}`).Code)
}

func snapshotManagementHTTP(t *testing.T, db *sql.DB, product int64) string {
	t.Helper()
	var raw string
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT jsonb_build_object(
 'product',(SELECT to_jsonb(g) FROM groups g WHERE id=$1),
 'accounts',(SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM accounts a),
 'memberships',(SELECT jsonb_agg(to_jsonb(ag) ORDER BY account_id,group_id) FROM account_groups ag),
 'outbox',(SELECT jsonb_agg(to_jsonb(e) ORDER BY id) FROM scheduler_outbox e),
 'usage',(SELECT count(*) FROM usage_logs),
 'leases',(SELECT count(*) FROM monitoring_probe_budget_leases))::text`, product).Scan(&raw))
	return raw
}

func TestProcurementCurrentSupplySavedAuthorityRedisAndAdminHTTP(t *testing.T) {
	db, client, command, channels, sends, _ := repository.ProcurementQualificationTestFixture(t)
	ctx, product, accountID := t.Context(), *command.ProductGroupID, command.Requests[0].AccountID
	repo, err := channels.ProcurementManagementRepository()
	require.NoError(t, err)
	selection := service.ProcurementMembershipScopeSelection{SourceMapping: *command.SourceMapping, Request: command.Requests[0]}
	activate := func(product int64) *service.ProcurementManagementState {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, accountID, product)
		require.NoError(t, err)
		approval, err := repo.PreviewProcurementManagement(ctx, product, []int64{accountID}, service.ProcurementManagementEvidence{Scopes: []service.ProcurementMembershipScopeSelection{selection}, Pricing: channels.ProcurementComponentPrice})
		require.NoError(t, err)
		_, err = repo.SaveProcurementManagement(ctx, product, &service.ProcurementManagementCommand{Version: 2, Mode: "review", ExpectedRevision: approval.State.Revision, AccountIDs: []int64{accountID}, ObservedAt: approval.ObservedAt, Fingerprint: approval.Fingerprint, Scopes: approval.Scopes}, channels.ProcurementComponentPrice)
		require.NoError(t, err)
		approval, err = repo.PreviewProcurementManagement(ctx, product, nil, service.ProcurementManagementEvidence{PrepareAuto: true, Pricing: channels.ProcurementComponentPrice})
		require.NoError(t, err)
		state, err := repo.SaveProcurementManagement(ctx, product, &service.ProcurementManagementCommand{Version: 4, Mode: "auto", ExpectedRevision: approval.State.Revision, ObservedAt: approval.ObservedAt, Fingerprint: approval.Fingerprint}, channels.ProcurementComponentPrice)
		require.NoError(t, err)
		return state
	}
	state := activate(product)
	groups := repository.NewGroupRepository(client, db)
	originalProduct, err := groups.GetByID(ctx, product)
	require.NoError(t, err)
	secondProduct := &service.Group{Name: "Shared supply product", Platform: originalProduct.Platform, Status: service.StatusActive, RateMultiplier: originalProduct.RateMultiplier,
		ProfitControlEnabled: true, ProcurementPolicy: originalProduct.ProcurementPolicy}
	require.NoError(t, groups.Create(ctx, secondProduct))
	secondState := activate(secondProduct.ID)
	integrationRedis := repository.Issue594TestRedis()
	const upstreamKeyPolicyKey, upstreamKeySlotKeyPrefix = "concurrency:upstream_key:policy", "concurrency:upstream_key:slots:"
	const memberSnapshot = `SELECT jsonb_agg(jsonb_build_array(account_id,ctid::text,xmin::text,ownership,allowed_models,priority) ORDER BY account_id)::text FROM account_groups WHERE group_id=$1`
	require.Equal(t, "auto", state.Mode)
	account, err := repository.NewAccountRepository(client, db, nil).GetByID(ctx, accountID)
	require.NoError(t, err)
	fp := config.UpstreamKeyFingerprint(account.GetCredential("api_key"))
	cfg := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}
	cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{fp: 2}}
	transport := repository.ProvideHTTPUpstream(cfg, nil, integrationRedis, nil)
	_, release, err := transport.(service.UpstreamKeyConcurrency).AcquireUpstreamKeySlots(ctx, []string{fp})
	require.NoError(t, err)
	require.NotNil(t, release)
	defer release()
	policyBefore := integrationRedis.HGetAll(ctx, upstreamKeyPolicyKey).Val()
	beforeSlots := integrationRedis.ZRangeWithScores(ctx, upstreamKeySlotKeyPrefix+fp, 0, -1).Val()
	var before string
	require.NoError(t, db.QueryRowContext(ctx, memberSnapshot, product).Scan(&before))
	h := admin.ProvideMatureChannelHandler(channels, nil, nil, nil, cfg, transport)
	router := gin.New()
	router.POST("/management/:id", h.ProcurementManagement)
	read := func(ids ...int64) *service.ProcurementManagementPreview {
		t.Helper()
		id := product
		if len(ids) > 0 {
			id = ids[0]
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/management/%d", id), strings.NewReader(`{"review_saved":true}`)))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		for _, secret := range []string{account.GetCredential("api_key"), fp, "_quality_observed_route", "measurement_hash"} {
			require.NotContains(t, rec.Body.String(), secret)
		}
		var envelope struct {
			Data service.ProcurementManagementPreview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
		view := &envelope.Data
		require.NotNil(t, view.CurrentSupply)
		require.Equal(t, "observed", view.CurrentSupply.State)
		require.Equal(t, "session_affinity_native_allocation", view.CurrentSupply.SelectionPolicy)
		require.False(t, view.CurrentSupply.Dispatchable)
		require.Len(t, view.CurrentSupply.Scopes, 1)
		require.Equal(t, view.ReadCompletedAt, view.CurrentSupply.ReadCompletedAt)
		return view
	}
	router.GET("/impact", h.SupplyAccountImpact)
	impact := func() map[int64]map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/impact?ids=%d", accountID), nil))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		for _, sensitive := range []string{account.GetCredential("api_key"), fp, "scope_index", "source_mapping", "protocol_options", "credentials", "_quality_observed_route"} {
			require.NotContains(t, w.Body.String(), sensitive)
		}
		var response struct {
			Data struct {
				Products []map[string]any `json:"products"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		rows := map[int64]map[string]any{}
		for _, row := range response.Data.Products {
			rows[int64(row["id"].(float64))] = row
		}
		return rows
	}
	assertLast := func(row map[string]any) {
		t.Helper()
		require.Contains(t, row, "models")
		models := row["models"].(map[string]any)
		require.Equal(t, []any{selection.Request.PublicModel}, models["last"])
		require.Equal(t, []any{}, models["reduced"])
		require.NotEmpty(t, models["expires_at"])
	}
	initial := impact()
	assertLast(initial[product])
	assertLast(initial[secondProduct.ID])
	require.False(t, initial[product]["models"].(map[string]any)["partial"].(bool))
	t.Run("another enabled account is not qualified by its switch", func(t *testing.T) {
		var unreviewed int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra,schedulable) VALUES('Unreviewed','openai','apikey','{}','{}',true) RETURNING id`).Scan(&unreviewed))
		t.Cleanup(func() { _, _ = db.ExecContext(ctx, `DELETE FROM accounts WHERE id=$1`, unreviewed) })
		_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, unreviewed, product)
		require.NoError(t, err)
		row := impact()[product]
		require.EqualValues(t, 1, row["if_closed"])
		assertLast(row)
		require.True(t, row["models"].(map[string]any)["partial"].(bool))
	})
	first := read()
	row := first.CurrentSupply.Scopes[0]
	require.NotNil(t, first.CurrentSupply.Issues)
	require.Empty(t, first.CurrentSupply.Issues)
	require.Equal(t, "qualified_member", row.State)
	require.Equal(t, &service.ProcurementSupplyLines{QualifiedMembers: 1, DistinctLines: 1}, first.CurrentSupply.Lines)
	require.Equal(t, "available", row.UpstreamKeyCapacity.State)
	require.EqualValues(t, 1, *row.UpstreamKeyCapacity.InUse)
	require.Equal(t, policyBefore, integrationRedis.HGetAll(ctx, upstreamKeyPolicyKey).Val())
	require.Equal(t, beforeSlots, integrationRedis.ZRangeWithScores(ctx, upstreamKeySlotKeyPrefix+fp, 0, -1).Val())
	_, secondRelease, err := transport.(service.UpstreamKeyConcurrency).AcquireUpstreamKeySlots(ctx, []string{fp})
	require.NoError(t, err)
	defer secondRelease()
	fullPreview := read()
	full := fullPreview.CurrentSupply.Scopes[0]
	require.Equal(t, "qualified_member", full.State)
	require.Equal(t, "full", full.UpstreamKeyCapacity.State)
	require.Equal(t, []service.ProcurementSupplyIssue{{Kind: "key_capacity_full", State: "attention", ScopeIndices: []int{0}}}, fullPreview.CurrentSupply.Issues)
	secondFull := read(secondProduct.ID)
	require.Equal(t, fullPreview.CurrentSupply.Issues, secondFull.CurrentSupply.Issues)
	require.Equal(t, fullPreview.CurrentSupply.Scopes[0].AccountID, secondFull.CurrentSupply.Scopes[0].AccountID)
	require.EqualValues(t, 2, *secondFull.CurrentSupply.Scopes[0].UpstreamKeyCapacity.InUse, "two products observe one shared pool, not two independent capacities")
	secondRelease()
	require.Equal(t, "available", read().CurrentSupply.Scopes[0].UpstreamKeyCapacity.State)
	var after string
	require.NoError(t, db.QueryRowContext(ctx, memberSnapshot, product).Scan(&after))
	require.Equal(t, before, after)
	_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, accountID, product)
	require.NoError(t, err)
	remaining := impact()
	require.NotContains(t, remaining, product)
	assertLast(remaining[secondProduct.ID])
	missingPreview := read()
	missing := missingPreview.CurrentSupply.Scopes[0]
	require.Equal(t, "awaiting_membership", missing.State, "qualified evidence alone never manufactures membership")
	require.Nil(t, missing.UpstreamKeyCapacity)
	require.Equal(t, &service.ProcurementSupplyLines{}, missingPreview.CurrentSupply.Lines, "lines count only current members")
	require.Equal(t, []service.ProcurementSupplyIssue{{Kind: "membership_missing", State: "attention", ScopeIndices: []int{0}}}, missingPreview.CurrentSupply.Issues)
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, product)
	require.NoError(t, err)
	manual := read().CurrentSupply.Scopes[0]
	require.Equal(t, "manual", manual.MembershipState)
	require.Equal(t, "qualified_member", manual.State, "manual ownership protects writes, not a second scheduling veto")
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, accountID)
	require.NoError(t, err)
	require.NotContains(t, impact()[product], "models")
	paused := read()
	require.NotEqual(t, "qualified_member", paused.CurrentSupply.Scopes[0].State)
	require.Contains(t, paused.CurrentSupply.Issues, service.ProcurementSupplyIssue{Kind: "account_controls", State: "failed", ScopeIndices: []int{0}})
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, accountID)
	require.NoError(t, err)
	require.Equal(t, "qualified_member", read().CurrentSupply.Scopes[0].State)
	require.Empty(t, read().CurrentSupply.Issues)
	assertLast(impact()[product])
	view, err := repo.PreviewProcurementManagement(ctx, product, nil, service.ProcurementManagementEvidence{ReviewSaved: true, Pricing: channels.ProcurementComponentPrice})
	require.NoError(t, err)
	require.Nil(t, view.CurrentSupply, "automatic-maintenance reads do not join volatile capacity")
	require.EqualValues(t, 3, sends.Load(), "supply observations send no probes or business requests")
	if path := os.Getenv("SUB2API_TEST_CURRENT_SUPPLY_PREVIEW"); path != "" {
		raw, err := json.Marshal(read())
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
	if path := os.Getenv("SUB2API_TEST_SUPPLY_ISSUES_PREVIEW"); path != "" {
		raw, err := json.Marshal(fullPreview)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
	if path := os.Getenv("SUB2API_TEST_SUPPLY_INBOX_PREVIEW"); path != "" {
		raw, err := json.Marshal(map[string]any{
			"products": []map[string]any{{"id": product, "name": originalProduct.Name, "platform": originalProduct.Platform, "status": originalProduct.Status},
				{"id": secondProduct.ID, "name": secondProduct.Name, "platform": secondProduct.Platform, "status": secondProduct.Status}},
			"states":  map[int64]*service.ProcurementManagementState{product: state, secondProduct.ID: secondState},
			"reviews": map[int64]*service.ProcurementManagementPreview{product: fullPreview, secondProduct.ID: secondFull},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
}
