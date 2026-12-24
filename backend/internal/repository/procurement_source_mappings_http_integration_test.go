//go:build integration

package repository_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestProcurementSourceMappingHTTPPersistCASPrivacyAndRecovery(t *testing.T) {
	db, _ := repository.UpstreamChannelsTestDatabase(t)
	repo := repository.NewChannelRepository(db)
	// The administrator consumes the real local catalog loader, not a second
	// calculator in a mock response or the browser.
	dir := t.TempDir()
	catalog := filepath.Join(dir, "model_pricing.json")
	require.NoError(t, os.WriteFile(catalog, []byte(`{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025,"input_cost_per_token_priority":0.000004,"output_cost_per_token_priority":0.00002,"cache_read_input_token_cost_priority":0,"cache_creation_input_token_cost_priority":0.000005}}`), 0600))
	pricing := service.NewPricingService(&config.Config{Pricing: config.PricingConfig{DataDir: dir, UpdateIntervalHours: 24}}, nil)
	require.NoError(t, pricing.Initialize())
	defer pricing.Stop()
	h := admin.NewChannelHandler(service.NewChannelService(repo, nil, nil, pricing, nil), nil, nil)
	router := gin.New()
	router.GET("/maps", h.ProcurementSourceMappings)
	router.GET("/maps/:id", h.ProcurementSourceMappings)
	noCatalog := admin.NewChannelHandler(service.NewChannelService(repo, nil, nil, nil, nil), nil, nil)
	router.GET("/maps-no-catalog/:id", noCatalog.ProcurementSourceMappings)
	router.POST("/maps", h.ProcurementSourceMappings)
	router.PUT("/maps/:id", h.ProcurementSourceMappings)
	router.DELETE("/maps/:id", h.ProcurementSourceMappings)
	router.PUT("/groups/:id", h.ProcurementSourceGroup)
	router.DELETE("/groups/:id", h.DeleteProcurementSourceGroup)
	router.PUT("/sites/:id", h.ProcurementSourceSite)
	router.DELETE("/sites/:id", h.ProcurementSourceSite)
	router.POST("/preview", h.ProcurementClassificationPreview)
	run := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, request)
		return w
	}
	var group, account int64
	require.NoError(t, db.QueryRow(`INSERT INTO groups(name,platform) VALUES('Source HTTP group','openai') RETURNING id`).Scan(&group))
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,credentials) VALUES('Source HTTP account','openai','apikey','{"api_key":"do-not-disclose-key","base_url":"https://private-source.example/v1","header_override_enabled":true,"header_overrides":{"X-Sub2API-Group-ID":"9007199254740993"}}') RETURNING id`).Scan(&account))
	_, err := db.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, group)
	require.NoError(t, err)
	var beforeOutbox int64
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM scheduler_outbox`).Scan(&beforeOutbox))
	body := fmt.Sprintf(`{"version":1,"site_code":"http-site","site_name":"HTTP Supplier","platform":"openai","external_group_id":"9007199254740993","external_group_name":"Fixed group","local_group_id":%d,"account_id":%d,"confirm":true}`, group, account)
	created := run("POST", "/maps", body)
	require.Equal(t, 200, created.Code, created.Body.String())
	var receipt struct {
		Data service.ProcurementSourceMapping `json:"data"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &receipt))
	item := receipt.Data
	require.Positive(t, item.ID)
	require.False(t, item.Dispatchable)
	require.Equal(t, 200, run("GET", fmt.Sprintf("/maps/%d", item.ID), "").Code)
	require.Equal(t, "9007199254740993", item.ExternalGroupID)
	require.Equal(t, "no-store", created.Header().Get("Cache-Control"))
	read := run("GET", "/maps?search=HTTP&platform=openai", "")
	require.Equal(t, 200, read.Code, read.Body.String())
	for _, private := range []string{"do-not-disclose-key", "private-source.example", "route_fingerprint", "credentials", "api_key"} {
		require.NotContains(t, read.Body.String(), private)
	}
	require.Contains(t, read.Body.String(), `"version":1`)
	require.Contains(t, read.Body.String(), `"conclusion":"pending_verification"`)
	require.Contains(t, read.Body.String(), `"external_group_id":"9007199254740993"`)
	require.NotContains(t, read.Body.String(), `"page_size":20,"local_group_id"`)
	for _, localGroupID := range []int64{group, group + 1} {
		scoped := run("GET", fmt.Sprintf("/maps?search=HTTP&platform=openai&local_group_id=%d", localGroupID), "")
		require.Equal(t, http.StatusOK, scoped.Code, scoped.Body.String())
		var page struct {
			Data service.ProcurementSourceMappingPage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(scoped.Body.Bytes(), &page))
		require.Equal(t, localGroupID, page.Data.LocalGroupID)
		if localGroupID == group {
			require.EqualValues(t, 1, page.Data.Total)
			require.Len(t, page.Data.Items, 1)
			require.Equal(t, item.ID, page.Data.Items[0].ID)
		} else {
			require.Zero(t, page.Data.Total)
			require.Empty(t, page.Data.Items)
		}
	}
	for _, query := range []string{"local_group_id=", "local_group_id=0", "local_group_id=-1", "local_group_id=abc", "local_group_id=1&local_group_id=2"} {
		require.Equal(t, http.StatusBadRequest, run("GET", "/maps?"+query, "").Code, query)
	}
	require.Equal(t, "not_observed", item.Evidence.Selection.Status)
	// The same exact external ID is confirmed by a call-key billing receipt,
	// not by the unrelated local source Group's numeric ID or a visible list.
	at := time.Now().UTC().Add(-time.Minute)
	fresh := at.Add(time.Hour)
	snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &fresh,
		Data: map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": item.ExternalGroupID, "resolved_rate_multiplier": 0, "peak_rate_enabled": false,
			"observed_at": at.Format(time.RFC3339Nano), "rate_applicability": map[string]any{"schema_version": 1, "source_version": "http-v1", "observed_at": at, "expires_at": fresh,
				"source": "private-discarded-source", "entries": []any{map[string]any{"model": "gpt-fixture", "protocol": "responses_http", "service_tier": "priority", "reasoning_effort": "high", "context": "all", "group_rate_applies": false, "conclusion": "covered", "private": "do-not-disclose-model-extra"}}}}}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(COALESCE(extra,'{}'::jsonb),'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
	require.NoError(t, err)
	var beforeRead, afterRead string
	require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&beforeRead))
	read = run("GET", fmt.Sprintf("/maps/%d", item.ID), "")
	require.Equal(t, 200, read.Code)
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &receipt))
	require.Equal(t, "receipt_confirmed", receipt.Data.Evidence.Selection.Status)
	require.Equal(t, item.ExternalGroupID, receipt.Data.Evidence.Selection.GroupID)
	require.Equal(t, "declared", receipt.Data.Evidence.Models.Status)
	require.Equal(t, "excluded", receipt.Data.Evidence.Models.Entries[0].Conclusion, "conclusions are recomputed, never copied from the supplier")
	require.Equal(t, "scope_not_covered", receipt.Data.Evidence.Models.Entries[0].UnitQuote.Status)
	require.False(t, receipt.Data.Dispatchable)
	require.Equal(t, "unverified", receipt.Data.FixedGroupSelection)
	for _, private := range []string{"do-not-disclose-key", "private-source.example", "route_fingerprint", "private-discarded-source", "do-not-disclose-model-extra"} {
		require.NotContains(t, read.Body.String(), private)
	}
	require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&afterRead))
	require.Equal(t, beforeRead, afterRead, "reading declarations must not persist rewritten conclusions or renew evidence")
	assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data["rate_applicability"])["entries"])[0])["group_rate_applies"] = true
	snapshot.Data["resolved_rate_multiplier"] = 0.5
	raw, err = json.Marshal(snapshot)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&beforeRead))
	read = run("GET", fmt.Sprintf("/maps/%d", item.ID), "")
	require.Equal(t, 200, read.Code)
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &receipt))
	quote := receipt.Data.Evidence.Models.Entries[0].UnitQuote
	require.Equal(t, "estimated", quote.Status)
	require.InDelta(t, 2.0, *quote.Components[0].Amount, 1e-12)
	require.InDelta(t, 10.0, *quote.Components[1].Amount, 1e-12)
	require.Zero(t, *quote.Components[2].Amount)
	require.Len(t, quote.BaselineHash, 64)
	require.Contains(t, quote.Pending, "supplier_components_unverified")
	require.False(t, receipt.Data.Dispatchable)
	require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&afterRead))
	require.Equal(t, beforeRead, afterRead)
	t.Run("supplier component references are exact current read only annotations", func(t *testing.T) {
		entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data["rate_applicability"])["entries"])[0])
		for _, tc := range []struct{ state, raw string }{
			{"matched", `{"version":1,"currency":"USD","unit":"per_1m_tokens_before_group_rate","components":{"input":"4.000","output":"20","cache_read":"0","cache_write":"5"}}`},
			{"different", `{"version":1,"currency":"USD","unit":"per_1m_tokens_before_group_rate","components":{"input":"4.000000000001","output":"20","cache_read":"0","cache_write":"5"}}`},
			{"partial", `{"version":1,"currency":"USD","unit":"per_1m_tokens_before_group_rate","components":{"input":"4","output":"20"}}`},
			{"invalid", `{"version":1,"currency":"USD","unit":"per_1m_tokens_before_group_rate","components":{"input":"4","api_key":"do-not-disclose-price-extra"}}`},
			{"within_ceiling", `{"version":2,"currency":"USD","unit":"per_1m_tokens_upper_bound_before_group_rate","coverage":{"context":"all","cache_retention":"all","extra_fees":"none"},"components":{"input":"5","output":"20","cache_read":"0","cache_write":"5"}}`},
			{"exceeds_ceiling", `{"version":2,"currency":"USD","unit":"per_1m_tokens_upper_bound_before_group_rate","coverage":{"context":"all","cache_retention":"all","extra_fees":"none"},"components":{"input":"3.999999999999","output":"20","cache_read":"0","cache_write":"5"}}`},
			{"invalid", `{"version":2,"currency":"USD","unit":"per_1m_tokens_upper_bound_before_group_rate","coverage":{"context":"all","cache_retention":"5m","extra_fees":"none"},"components":{"input":"4","output":"20","cache_read":"0","cache_write":"5"}}`},
		} {
			entry["price_reference"] = json.RawMessage(tc.raw)
			raw, err := json.Marshal(snapshot)
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
			require.NoError(t, err)
			require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&beforeRead))
			result := run("GET", fmt.Sprintf("/maps/%d", item.ID), "")
			require.Equal(t, 200, result.Code, result.Body.String())
			var actual struct {
				Data service.ProcurementSourceMapping `json:"data"`
			}
			require.NoError(t, json.Unmarshal(result.Body.Bytes(), &actual))
			quote := actual.Data.Evidence.Models.Entries[0].UnitQuote
			require.NotNil(t, quote.ReferenceComparison)
			require.Equal(t, tc.state, quote.ReferenceComparison.State)
			if tc.state == "within_ceiling" || tc.state == "exceeds_ceiling" {
				require.Equal(t, 2, quote.ReferenceComparison.Version)
				encoded, err := json.Marshal(quote.ReferenceComparison)
				require.NoError(t, err)
				require.Contains(t, string(encoded), `"cache_retention":"all"`)
				require.Len(t, quote.ReferenceComparison.Components, 4)
			}
			require.False(t, actual.Data.Dispatchable)
			require.Equal(t, "estimated", quote.Status, "supplier annotations never rewrite native local estimates")
			require.Contains(t, quote.Pending, "supplier_components_unverified")
			if tc.state == "matched" {
				require.Equal(t, "0", *quote.ReferenceComparison.Components[2].SupplierPrice)
				require.Equal(t, "0", *quote.ReferenceComparison.Components[2].CatalogPrice)
			}
			require.NotContains(t, result.Body.String(), "do-not-disclose-price-extra")
			unpriced := run("GET", fmt.Sprintf("/maps-no-catalog/%d", item.ID), "")
			require.Equal(t, 200, unpriced.Code, unpriced.Body.String())
			var withoutCatalog struct {
				Data service.ProcurementSourceMapping `json:"data"`
			}
			require.NoError(t, json.Unmarshal(unpriced.Body.Bytes(), &withoutCatalog))
			unpricedQuote := withoutCatalog.Data.Evidence.Models.Entries[0].UnitQuote
			require.Equal(t, "catalog_unavailable", unpricedQuote.Status)
			require.Empty(t, unpricedQuote.Components)
			require.NotNil(t, unpricedQuote.ReferenceComparison)
			want := "not_compared"
			if tc.state == "invalid" {
				want = "invalid"
			}
			require.Equal(t, want, unpricedQuote.ReferenceComparison.State)
			for _, component := range unpricedQuote.ReferenceComparison.Components {
				require.Nil(t, component.CatalogPrice, "a declaration alone is never a local sale or comparison price")
			}
			require.False(t, withoutCatalog.Data.Dispatchable)
			require.Equal(t, quote.ExpiresAt, unpricedQuote.ExpiresAt, "missing catalog does not renew source evidence")
			require.NotContains(t, unpriced.Body.String(), "do-not-disclose-price-extra")
			if tc.state == "within_ceiling" {
				if destination := os.Getenv("SUB2API_SOURCE_FEE_FIXTURE"); destination != "" {
					require.NoError(t, os.WriteFile(destination, unpriced.Body.Bytes(), 0600))
				}
			}
			if tc.state == "within_ceiling" {
				if destination := os.Getenv("SUB2API_SOURCE_PRICE_FIXTURE"); destination != "" {
					require.NoError(t, os.WriteFile(destination, result.Body.Bytes(), 0600))
				}
			}
			require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&afterRead))
			require.Equal(t, beforeRead, afterRead)
		}
		delete(entry, "price_reference")
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
		require.NoError(t, err)
	})
	t.Run("peak quote expires before its saved declaration", func(t *testing.T) {
		snapshot.Data["peak_rate_enabled"], snapshot.Data["peak_start"], snapshot.Data["peak_end"] = true, "08:00", "09:00"
		snapshot.Data["timezone"], snapshot.Data["peak_rate_multiplier"] = "Asia/Kathmandu", 2.0
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
		require.NoError(t, err)
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&beforeRead))
		var page struct {
			Data service.ProcurementSourceMappingPage `json:"data"`
		}
		result := run("GET", "/maps?search=HTTP&platform=openai", "")
		require.Equal(t, 200, result.Code, result.Body.String())
		require.NoError(t, json.Unmarshal(result.Body.Bytes(), &page))
		require.Len(t, page.Data.Items, 1)
		evidence := page.Data.Items[0].Evidence
		require.NotNil(t, evidence)
		deadline := page.Data.ObservedAt.Truncate(time.Minute).Add(time.Minute)
		require.True(t, evidence.Selection.ExpiresAt.Equal(deadline))
		require.True(t, evidence.Models.ExpiresAt.After(deadline), "the read's current rate deadline does not rewrite the saved model declaration")
		quote := evidence.Models.Entries[0].UnitQuote
		if quote.Status == "evidence_expired" {
			var finished time.Time
			require.NoError(t, db.QueryRow(`SELECT clock_timestamp()`).Scan(&finished))
			require.False(t, finished.Before(deadline), "only a read crossing the boundary may withdraw the quote")
			require.Empty(t, quote.Components)
		} else {
			require.Equal(t, "estimated", quote.Status)
			require.True(t, quote.ExpiresAt.Equal(deadline))
		}
		require.False(t, page.Data.Items[0].Dispatchable)
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&afterRead))
		require.Equal(t, beforeRead, afterRead, "reading a peak deadline does not persist a shorter source TTL")
		snapshot.Data["peak_rate_enabled"] = false
		raw, err = json.Marshal(snapshot)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
		require.NoError(t, err)
	})
	t.Run("saved source product intersection HTTP contract", func(t *testing.T) {
		var originalExtra string
		var originalRate, originalSale *float64
		require.NoError(t, db.QueryRow(`SELECT extra::text FROM accounts WHERE id=$1`, account).Scan(&originalExtra))
		require.NoError(t, db.QueryRow(`SELECT rate_multiplier,group_rate_multiplier FROM accounts WHERE id=$1`, account).Scan(&originalRate, &originalSale))
		entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data["rate_applicability"])["entries"])[0])
		entry["price_reference"] = map[string]any{"version": 2, "currency": "USD", "unit": "per_1m_tokens_upper_bound_before_group_rate", "coverage": map[string]string{"context": "all", "cache_retention": "all", "extra_fees": "none"}, "components": map[string]string{"input": "4", "output": "20", "cache_read": "0", "cache_write": "5"}}
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET rate_multiplier=0.5,group_rate_multiplier=1,extra=jsonb_set(extra,'{upstream_billing_probe}',$2)||'{"upstream_billing_probe_enabled":true,"upstream_billing_rate_sync_enabled":true}'::jsonb WHERE id=$1`, account, string(raw))
		require.NoError(t, err)
		defer func() {
			delete(entry, "price_reference")
			_, err = db.Exec(`UPDATE accounts SET extra=$2,rate_multiplier=$3,group_rate_multiplier=$4 WHERE id=$1`, account, originalExtra, originalRate, originalSale)
			require.NoError(t, err)
		}()
		var productID int64
		require.NoError(t, db.QueryRow(`INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled,profit_min_margin) VALUES('source product HTTP','openai',2,true,0.1) RETURNING id`).Scan(&productID))
		policy := domain.ProcurementPolicy{Version: 8, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, SourceGroupIDs: []int64{group}, Quality: "not_required", Availability: "not_required", EvidenceTemplate: &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"}, TextCost: "required"}
		raw, err = json.Marshal(policy)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE groups SET procurement_policy=$2 WHERE id=$1`, productID, string(raw))
		require.NoError(t, err)
		command := service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{{AccountID: account, PublicModel: "gpt-fixture", Scope: service.AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "gpt-fixture", ServiceTier: "priority", ReasoningEffort: "high", Capability: "text", Stream: true}}},
			SourceMapping: &service.ProcurementSourceObservationSelection{ID: item.ID, Revision: item.Revision, GroupRevision: item.SourceGroupRevision, SiteRevision: item.SiteRevision}, ProductGroupID: &productID, EvaluateCandidate: true}
		read := func() (*httptest.ResponseRecorder, service.ProcurementScopeClassification) {
			t.Helper()
			raw, err := json.Marshal(command)
			require.NoError(t, err)
			w := run("POST", "/preview", string(raw))
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			var envelope struct {
				Data service.ProcurementClassificationPreview `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
			require.Len(t, envelope.Data.Results, 1)
			result := envelope.Data.Results[0]
			require.Equal(t, 3, result.Product.Version)
			require.Equal(t, 6, result.Product.EvaluatedGates.Version)
			require.Equal(t, "not_evaluated", result.Qualification)
			require.False(t, result.SourceObservation.Dispatchable)
			require.Equal(t, result.SourceObservation, result.Product.SourceObservation)
			for _, private := range []string{"do-not-disclose-key", "private-source.example", "credentials", "route_fingerprint", "do-not-disclose-model-extra"} {
				require.NotContains(t, w.Body.String(), private)
			}
			return w, result
		}
		_, result := read()
		require.Equal(t, "fail", result.Product.ComponentPrice.State, "Priority procurement must cover even the native cheaper settlement tier")
		_, err = db.Exec(`UPDATE groups SET rate_multiplier=4 WHERE id=$1`, productID)
		require.NoError(t, err)
		w, result := read()
		require.Equal(t, "pass", result.Product.EvaluatedGates.State, w.Body.String())
		require.Equal(t, "pass", result.Product.ComponentPrice.State)
		require.Equal(t, "0", *result.Product.ComponentPrice.Components[2].Purchase)
		if destination := os.Getenv("SUB2API_SOURCE_PRODUCT_EVIDENCE"); destination != "" {
			bundle, err := json.Marshal(map[string]json.RawMessage{"preview": w.Body.Bytes(), "source": run("GET", fmt.Sprintf("/maps/%d", item.ID), "").Body.Bytes()})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(destination, bundle, 0600))
		}
		_, err = db.Exec(`UPDATE accounts SET group_rate_multiplier=0 WHERE id=$1`, account)
		require.NoError(t, err)
		_, result = read()
		require.Equal(t, "fail", result.Product.EvaluatedGates.State, "an explicit zero sale override must still veto the otherwise healthy source")
		_, err = db.Exec(`UPDATE accounts SET group_rate_multiplier=1 WHERE id=$1`, account)
		require.NoError(t, err)
		command.Requests[0].Scope.Capability, command.Requests[0].Scope.Version = "client_function", 5
		_, result = read()
		require.Equal(t, "scope_unconfirmed", result.SourceObservation.State)
		require.NotEqual(t, "pass", result.Product.EvaluatedGates.State)
		declaration := assertions.Type[map[string]any](t, snapshot.Data["rate_applicability"])
		originalSchema, originalEntries := declaration["schema_version"], declaration["entries"]
		defer func() {
			delete(entry, "capability")
			declaration["schema_version"], declaration["entries"] = originalSchema, originalEntries
		}()
		functionEntry := make(map[string]any, len(entry)+1)
		for key, value := range entry {
			functionEntry[key] = value
		}
		functionEntry["capability"] = "client_function"
		entry["capability"] = "text"
		declaration["schema_version"], declaration["entries"] = 4, []any{entry, functionEntry}
		raw, err = json.Marshal(snapshot)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2) WHERE id=$1`, account, string(raw))
		require.NoError(t, err)
		_, result = read()
		require.Equal(t, "matching", result.SourceObservation.State, "%+v", result.SourceObservation)
		require.Equal(t, "pass", result.Product.EvaluatedGates.State, "an independently declared client-function scope can pass the same native product gates")
		declaration["schema_version"], declaration["entries"] = 1, []any{entry}
		delete(entry, "capability")
		raw, err = json.Marshal(snapshot)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2) WHERE id=$1`, account, string(raw))
		require.NoError(t, err)
		command.Requests[0].Scope.Capability, command.Requests[0].Scope.Version = "text", 2
		command.SourceMapping.Revision++
		_, result = read()
		require.Equal(t, "mapping_changed", result.SourceObservation.State)
		require.NotEqual(t, "pass", result.Product.EvaluatedGates.State)
		command.SourceMapping.Revision--
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&beforeRead))
		read()
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&afterRead))
		require.Equal(t, beforeRead, afterRead)
	})
	t.Run("saved source monitoring is exact read only and recovers", func(t *testing.T) {
		request := service.ProfitPreviewRequestScope{AccountID: account, PublicModel: "gpt-fixture", Scope: service.AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "gpt-fixture", ServiceTier: "priority", ReasoningEffort: "high", Capability: "text", Stream: true}}
		selection := &service.ProcurementSourceObservationSelection{ID: item.ID, Revision: item.Revision, GroupRevision: item.SourceGroupRevision, SiteRevision: item.SiteRevision}
		command := service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{request}, SourceMapping: selection}
		readMonitoring := func(state, reason string) {
			t.Helper()
			raw, err := json.Marshal(command)
			require.NoError(t, err)
			out := run("POST", "/preview", string(raw))
			require.Equal(t, 200, out.Code, out.Body.String())
			var envelope struct {
				Data service.ProcurementClassificationPreview `json:"data"`
			}
			require.NoError(t, json.Unmarshal(out.Body.Bytes(), &envelope))
			require.Len(t, envelope.Data.Results, 1)
			result := envelope.Data.Results[0]
			require.Equal(t, state, result.SourceObservation.State)
			require.Equal(t, reason, result.SourceObservation.Reason)
			require.False(t, result.SourceObservation.Dispatchable)
			require.Equal(t, "not_evaluated", result.Qualification)
			require.Nil(t, result.Product)
			if state == "matching" {
				require.Equal(t, "not_configured", result.Quality.Status)
				require.Equal(t, "not_configured", result.Availability.Status)
				require.NotNil(t, result.Traffic)
				require.Equal(t, "no_samples", result.Traffic.Status)
				require.Nil(t, result.Traffic.Stats)
			} else {
				require.Nil(t, result.Quality)
				require.Nil(t, result.Availability)
				require.Nil(t, result.Traffic)
			}
			for _, secret := range []string{"do-not-disclose-key", "private-source.example", "credentials", "route_fingerprint", "do-not-disclose-model-extra"} {
				require.NotContains(t, out.Body.String(), secret)
			}
		}
		for _, stream := range []bool{true, false} {
			command.Requests[0].Scope.Stream = stream
			readMonitoring("matching", "source_scope_matching")
		}
		command.Requests[0].Scope.ReasoningEffort = "low"
		readMonitoring("scope_unconfirmed", "model_scope_not_declared")
		command.Requests[0] = request
		selection.Revision++
		readMonitoring("mapping_changed", "registration_changed")
		selection.Revision--
		_, err = db.Exec(`UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"rotated-fixture-key"') WHERE id=$1`, account)
		require.NoError(t, err)
		readMonitoring("source_unavailable", "route_changed")
		_, err = db.Exec(`UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"do-not-disclose-key"') WHERE id=$1`, account)
		require.NoError(t, err)
		readMonitoring("matching", "source_scope_matching")
		_, err = db.Exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, account, group)
		require.NoError(t, err)
		readMonitoring("source_unavailable", "source_membership_missing")
		_, err = db.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, group)
		require.NoError(t, err)
		readMonitoring("matching", "source_scope_matching")
		for _, variant := range []string{"failed", "expired", "wrong_group"} {
			changed := snapshot
			changed.Data = make(map[string]any, len(snapshot.Data))
			for key, value := range snapshot.Data {
				changed.Data[key] = value
			}
			reason := "quote_failed"
			switch variant {
			case "failed":
				changed.Status = "failed"
			case "expired":
				expires := time.Now().UTC().Add(-time.Second)
				changed.FreshUntil = &expires
				reason = "quote_expired"
			case "wrong_group":
				changed.Data["selected_group_id"] = "42"
				reason = "source_group_mismatch"
			}
			raw, err := json.Marshal(changed)
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
			require.NoError(t, err)
			readMonitoring("source_unavailable", reason)
		}
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
		require.NoError(t, err)
		readMonitoring("matching", "source_scope_matching")
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&beforeRead))
		readMonitoring("matching", "source_scope_matching")
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&afterRead))
		require.Equal(t, beforeRead, afterRead)
		selection.ID = 9007199254740991
		raw, err = json.Marshal(command)
		require.NoError(t, err)
		missing := run("POST", "/preview", string(raw))
		require.Equal(t, 409, missing.Code, missing.Body.String())
		require.Contains(t, missing.Body.String(), "PROCUREMENT_SOURCE_MAPPING_CONFLICT")
	})

	for _, bad := range []string{
		strings.Replace(body, `"confirm":true`, `"confirm":true,"confirmed":true`, 1),
		strings.Replace(body, `"external_group_id":"9007199254740993"`, `"external_group_id":9007199254740993`, 1),
		strings.Replace(body, `"confirm":true`, `"confirm":true,"confirm":true`, 1),
		strings.Replace(body, `"confirm":true`, `"confirm":true,"expected_revision":1`, 1),
	} {
		require.Equal(t, 400, run("POST", "/maps", bad).Code)
	}
	require.Equal(t, 409, run("POST", "/maps", body).Code)
	require.Equal(t, 409, run("DELETE", fmt.Sprintf("/groups/%d", item.SourceGroupID), fmt.Sprintf(`{"version":1,"expected_revision":%d,"confirm":true}`, item.SourceGroupRevision)).Code)
	require.Equal(t, 400, run("PUT", fmt.Sprintf("/maps/%d", item.ID), `{"version":1,"expected_revision":1,"enabled":null,"confirm":true}`).Code)

	// Two administrators editing the same revision get one success, one
	// conflict. The rejected edit never changes the committed state.
	path := fmt.Sprintf("/maps/%d", item.ID)
	command := fmt.Sprintf(`{"version":1,"expected_revision":%d,"enabled":false,"confirm":true}`, item.Revision)
	results := make(chan int, 2)
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() { defer wait.Done(); results <- run("PUT", path, command).Code }()
	}
	wait.Wait()
	close(results)
	counts := map[int]int{}
	for status := range results {
		counts[status]++
	}
	require.Equal(t, map[int]int{200: 1, 409: 1}, counts)
	read = run("GET", "/maps", "")
	var page struct {
		Data service.ProcurementSourceMappingPage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &page))
	require.Len(t, page.Data.Items, 1)
	item = page.Data.Items[0]
	require.EqualValues(t, 2, item.Revision)
	require.Equal(t, service.ProcurementSourceConclusionPaused, item.Conclusion)

	// A read failure is not an empty inventory or a successful write receipt.
	_, err = db.Exec(`ALTER TABLE procurement_supplier_sites RENAME TO hidden_supplier_sites`)
	require.NoError(t, err)
	failed := run("GET", "/maps", "")
	require.Equal(t, 503, failed.Code)
	require.NotContains(t, failed.Body.String(), "pq:")
	_, err = db.Exec(`ALTER TABLE hidden_supplier_sites RENAME TO procurement_supplier_sites`)
	require.NoError(t, err)
	require.Equal(t, 200, run("GET", "/maps", "").Code)

	renamed := run("PUT", fmt.Sprintf("/sites/%d", item.SourceSiteID), fmt.Sprintf(`{"version":1,"expected_revision":%d,"name":"Renamed supplier","confirm":true}`, item.SiteRevision))
	require.Equal(t, 200, renamed.Code, renamed.Body.String())
	read = run("GET", "/maps?search=Renamed", "")
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &page))
	require.Equal(t, "Renamed supplier", page.Data.Items[0].SiteName)
	require.Equal(t, 409, run("DELETE", fmt.Sprintf("/sites/%d", item.SourceSiteID), fmt.Sprintf(`{"version":1,"expected_revision":%d,"confirm":true}`, item.SiteRevision)).Code)

	require.Equal(t, 200, run("DELETE", path, `{"version":1,"expected_revision":2,"confirm":true}`).Code)
	require.Equal(t, 404, run("DELETE", path, `{"version":1,"expected_revision":2,"confirm":true}`).Code)
	read = run("GET", "/maps", "")
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &page))
	require.Len(t, page.Data.Items, 1)
	emptyGroup := page.Data.Items[0]
	require.Zero(t, emptyGroup.AccountID)
	require.Equal(t, service.ProcurementSourceConclusionBlocked, emptyGroup.Conclusion)
	require.Equal(t, 200, run("DELETE", fmt.Sprintf("/groups/%d", item.SourceGroupID), fmt.Sprintf(`{"version":1,"expected_revision":%d,"confirm":true}`, emptyGroup.SourceGroupRevision)).Code)
	// The remaining explicit site is removed only after every group is gone.
	require.Equal(t, 200, run("DELETE", fmt.Sprintf("/sites/%d", item.SourceSiteID), fmt.Sprintf(`{"version":1,"expected_revision":%d,"confirm":true}`, emptyGroup.SiteRevision+1)).Code)
	var afterOutbox int64
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM scheduler_outbox`).Scan(&afterOutbox))
	require.Equal(t, beforeOutbox, afterOutbox, "registry changes must not publish routing updates")
	var member bool
	require.NoError(t, db.QueryRow(`SELECT EXISTS(SELECT 1 FROM account_groups WHERE account_id=$1 AND group_id=$2)`, account, group).Scan(&member))
	require.True(t, member)
	// Scoped observers receive no private inventory even through the repository.
	_, err = assertions.Type[service.ProcurementSourceMappingRepository](t, repo).ListProcurementSourceMappings(service.WithObserverScope(t.Context(), []int64{group}), "", "", 1, 20, 0)
	require.ErrorIs(t, err, service.ErrObserverScope)
}

func TestProcurementSourceMappingHTTPSitePages(t *testing.T) {
	db, _ := repository.UpstreamChannelsTestDatabase(t)
	repo := repository.NewChannelRepository(db)
	h := admin.NewChannelHandler(service.NewChannelService(repo, nil, nil, nil, nil), nil, nil)
	router := gin.New()
	router.GET("/maps", h.ProcurementSourceMappings)
	read := func(query string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/maps?"+query, nil))
		require.Equal(t, status, w.Code, query+": "+w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		for _, private := range []string{"fixture-private", "example.invalid", "route_fingerprint", "credentials", "api_key"} {
			require.NotContains(t, w.Body.String(), private)
		}
		return w
	}
	var local int64
	require.NoError(t, db.QueryRow(`INSERT INTO groups(name,platform) VALUES('Site pages local','openai') RETURNING id`).Scan(&local))
	var first, last, changed, paused int64
	for i := range 42 {
		var id int64
		require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,credentials) VALUES($1,'openai','apikey','{"api_key":"fixture-private","base_url":"https://example.invalid/v1"}') RETURNING id`, fmt.Sprintf("Page account %02d", i)).Scan(&id))
		_, err := db.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, id, local)
		require.NoError(t, err)
		item, err := assertions.Type[service.ProcurementSourceMappingRepository](t, repo).CreateProcurementSourceMapping(t.Context(), domain.ProcurementSourceMappingCommand{
			Version: 1, SiteCode: fmt.Sprintf("site-pages-%02d", max(0, i-20)), SiteName: "Shared name", Platform: "openai", ExternalGroupID: fmt.Sprintf("g-%02d", min(20, i)), LocalGroupID: local, AccountID: id, Confirm: true,
		})
		require.NoError(t, err)
		switch i {
		case 0:
			first = item.SourceSiteID
			paused = item.ID
		case 20:
			changed = id
		case 41:
			last = item.SourceSiteID
		}
	}
	_, err := db.Exec(`UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"fixture-rotated"') WHERE id=$1`, changed)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE procurement_supplier_group_accounts SET enabled=false WHERE id=$1`, paused)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO procurement_supplier_groups(site_id,platform,external_group_id,local_group_id) VALUES($1,'openai','empty',$2)`, last, local)
	require.NoError(t, err)
	base := "search=site-pages&platform=openai&page_size=20&view="
	list := read(base+"sites", 200).Body.String()
	require.Contains(t, list, `"site_count":22`)
	require.Contains(t, list, `"rows":43`)
	require.Contains(t, list, `"problem_sites":2`)
	require.Contains(t, list, `"problems":2`)
	require.Contains(t, list, `"paused":1`)
	require.Contains(t, list, `"pending":19`)
	require.Contains(t, list, `"groups":21`)
	require.Contains(t, list, `"items":[]`)
	require.NotContains(t, list, "Page account")
	require.NotContains(t, list, "site-pages-21")
	read(base+fmt.Sprintf("sites&site_id=%d&site_page=1", last), 409)
	lastPage := read(base+"sites&page=2", 200).Body.String()
	require.Contains(t, lastPage, "site-pages-21")
	require.Contains(t, lastPage, `"problem_sites":2`)
	inside := read(base+fmt.Sprintf("sites&site_id=%d&site_page=2", first), 200).Body.String()
	require.Contains(t, inside, `"conclusion":"review_required"`)
	require.Contains(t, inside, "Page account 20")
	require.NotContains(t, inside, "Page account 19")
	filtered := read(base+fmt.Sprintf("problems&site_id=%d&site_page=1", last), 200).Body.String()
	require.Contains(t, filtered, `"total":2,`)
	require.Contains(t, filtered, `"site_count":22`)
	require.Contains(t, filtered, `"source_account_not_mapped"`)
	require.NotContains(t, filtered, "Page account")
	require.NotContains(t, filtered, "site-pages-01")
	require.Contains(t, read("view=problems&search=account+12", 200).Body.String(), `"total":0,`)
	for _, query := range []string{"view=any", "view=sites&view=sites", "site_id=1", "view=sites&site_id=1", "view=sites&site_page=1", "view=sites&site_id=0&site_page=1", "view=sites&site_id=1&site_page=0", "view=sites&site_id=1&site_id=2&site_page=1", "view=problems&local_group_id=1", "view=sites&platform=openai&platform=gemini", "view=sites&search=foo&search=bar"} {
		read(query, 400)
	}
}

func TestProcurementSourceMappingHTTPAtomicRegistration(t *testing.T) {
	db, _ := repository.UpstreamChannelsTestDatabase(t)
	repo := repository.NewChannelRepository(db)
	h := admin.NewChannelHandler(service.NewChannelService(repo, nil, nil, nil, nil), nil, nil)
	router := gin.New()
	router.GET("/maps", h.ProcurementSourceMappings)
	router.GET("/maps/:id", h.ProcurementSourceMappings)
	router.POST("/maps", h.ProcurementSourceMappings)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	run := func(method, path, body string, status int) map[string]any {
		t.Helper()
		w := request(method, path, body)
		require.Equal(t, status, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		for _, private := range []string{"registration-private", "route_fingerprint", "credentials", "api_key"} {
			require.NotContains(t, w.Body.String(), private)
		}
		if status != 200 {
			return nil
		}
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		return envelope.Data
	}
	insert := func(q string, args ...any) int64 {
		t.Helper()
		var id int64
		require.NoError(t, db.QueryRow(q, args...).Scan(&id))
		return id
	}
	exec := func(q string, args ...any) { t.Helper(); _, err := db.Exec(q, args...); require.NoError(t, err) }
	target := insert(`INSERT INTO groups(name,platform) VALUES('Target','openai') RETURNING id`)
	kept := insert(`INSERT INTO groups(name,platform) VALUES('Kept','openai') RETURNING id`)
	account := insert(`INSERT INTO accounts(name,platform,type,credentials) VALUES('Candidate','openai','apikey','{"api_key":"registration-private"}') RETURNING id`)
	exec(`INSERT INTO account_groups(account_id,group_id,priority,allowed_models) VALUES($1,$2,73,'["kept-model"]')`, account, kept)
	var original string
	require.NoError(t, db.QueryRow(`SELECT row_to_json(ag)::text FROM account_groups ag WHERE account_id=$1 AND group_id=$2`, account, kept).Scan(&original))
	query := fmt.Sprintf("/maps?view=registration&platform=openai&account_id=%d&local_group_id=%d", account, target)
	read := func(path, action string) map[string]any {
		t.Helper()
		data := run("GET", path, "", 200)
		require.Equal(t, action, data["action"])
		return data
	}
	command := func(site, platform string, accountID, groupID int64, review map[string]any, join, mixed bool) string {
		payload := map[string]any{"version": 1, "site_code": site, "site_name": site, "platform": platform, "external_group_id": "00042", "local_group_id": groupID, "account_id": accountID, "confirm": true, "expected_registration": review["version_key"], "join_local_group": join, "confirm_mixed_channel_risk": mixed}
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		return string(body)
	}
	state := func(members, notes, sites, mappings int) {
		t.Helper()
		var a, b, c, d int
		var current string
		require.NoError(t, db.QueryRow(`SELECT (SELECT count(*) FROM account_groups WHERE account_id=$1 AND group_id=$2),(SELECT count(*) FROM scheduler_outbox WHERE account_id=$1),(SELECT count(*) FROM procurement_supplier_sites),(SELECT count(*) FROM procurement_supplier_group_accounts),(SELECT row_to_json(ag)::text FROM account_groups ag WHERE account_id=$1 AND group_id=$3)`, account, target, kept).Scan(&a, &b, &c, &d, &current))
		require.Equal(t, []int{members, notes, sites, mappings}, []int{a, b, c, d})
		require.Equal(t, original, current)
	}
	preview := read(query, "join")
	// The original declaration format can still describe an existing member,
	// but must never grant a new membership, even with partial new fields.
	legacy := fmt.Sprintf(`{"version":1,"site_code":"older","site_name":"Older","platform":"openai","external_group_id":"7","local_group_id":%d,"account_id":%d,"confirm":true}`, target, account)
	run("POST", "/maps", legacy, 400)
	for _, extra := range []string{`"join_local_group":true`, `"join_local_group":false`, `"expected_registration":""`, `"confirm_mixed_channel_risk":true`} {
		run("POST", "/maps", strings.TrimSuffix(legacy, "}")+","+extra+"}", 400)
	}
	// A rename without timestamp maintenance must still invalidate consent.
	exec(`UPDATE groups SET name='Different name' WHERE id=$1`, target)
	run("POST", "/maps", command("older", "openai", account, target, preview, true, false), 409)
	exec(`UPDATE groups SET name='Target' WHERE id=$1`, target)
	state(0, 0, 0, 0)
	preview = read(query, "join")
	require.Len(t, preview["version_key"], 64)
	require.Equal(t, false, preview["mixed"])
	for _, suffix := range []string{"&account_id=1", "&view=registration", "&local_group_id=1", "&page=2", "&platform=openai"} {
		run("GET", query+suffix, "", 400)
	}
	run("GET", strings.Replace(query, "openai", "anthropic", 1), "", 400)
	run("POST", "/maps", command("alpha", "openai", account, target, preview, false, false), 409)
	run("POST", "/maps", command("alpha", "openai", account, target, preview, true, true), 409)
	stale := command("alpha", "openai", account, target, preview, true, false)
	exec(`UPDATE accounts SET credentials='{}' WHERE id=$1`, account)
	run("POST", "/maps", stale, 409)
	preview = read(query, "join")
	exec(`UPDATE groups SET profit_control_enabled=true WHERE id=$1`, target)
	read(query, "sales")
	run("POST", "/maps", command("alpha", "openai", account, target, preview, true, false), 409)
	exec(`UPDATE groups SET profit_control_enabled=false,require_oauth_only=true WHERE id=$1`, target)
	read(query, "restricted")
	exec(`UPDATE groups SET require_oauth_only=false WHERE id=$1`, target)
	exec(`UPDATE groups SET procurement_policy=jsonb_build_object('source_group_ids',jsonb_build_array($1::bigint)) WHERE id=$2`, target, kept)
	read(query, "sales")
	exec(`UPDATE groups SET procurement_policy=NULL WHERE id=$1`, kept)
	exec(`UPDATE groups SET fallback_group_id=$1 WHERE id=$2`, target, kept)
	read(query, "sales")
	exec(`UPDATE groups SET fallback_group_id=NULL WHERE id=$1`, kept)
	user := insert(`INSERT INTO users(email,password_hash) VALUES('source-test@example.invalid','fixture') RETURNING id`)
	key := insert(`INSERT INTO api_keys(user_id,group_id,key,name) VALUES($1,$2,'registration-local','fixture') RETURNING id`, user, target)
	read(query, "sales")
	exec(`UPDATE api_keys SET group_id=$1 WHERE id=$2`, kept, key)
	exec(`INSERT INTO api_key_groups(api_key_id,group_id) VALUES($1,$2)`, key, target)
	read(query, "sales")
	exec(`UPDATE api_keys SET deleted_at=now() WHERE id=$1`, key)
	plan := insert(`INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,max_results,auto_recover) VALUES($1,'test','0 * * * *',false,10,false) RETURNING id`, account)
	exec(`INSERT INTO account_quality_states(plan_id,state) VALUES($1,jsonb_build_object('action','remove_groups','removed',jsonb_build_array(jsonb_build_object('group_id',$2::bigint))))`, plan, target)
	read(query, "quality")
	run("POST", "/maps", command("alpha", "openai", account, target, preview, true, false), 409)
	exec(`UPDATE account_quality_states SET state=jsonb_build_object('action','isolate_models','groups',state) WHERE plan_id=$1`, plan)
	read(query, "quality")
	exec(`UPDATE account_quality_states SET state='{"future_field":true}' WHERE plan_id=$1`, plan)
	read(query, "quality")
	exec(`UPDATE account_quality_states SET state='{}' WHERE plan_id=$1`, plan)
	_, err := assertions.Type[service.ProcurementSourceMappingRepository](t, repo).ReviewProcurementRegistration(service.WithObserverScope(t.Context(), []int64{target}), "openai", account, target)
	require.ErrorIs(t, err, service.ErrObserverScope)
	state(0, 0, 0, 0)
	preview = read(query, "join")
	body := command("alpha", "openai", account, target, preview, true, false)
	for _, table := range []string{"scheduler_outbox", "procurement_supplier_group_accounts"} {
		exec(`CREATE OR REPLACE FUNCTION fail_registration() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture failed'; END $$; CREATE TRIGGER fail_registration BEFORE INSERT ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION fail_registration()`)
		run("POST", "/maps", body, 503)
		state(0, 0, 0, 0)
		exec(`DROP TRIGGER fail_registration ON ` + table)
	}
	// Two administrators saw the same account before either submitted. Only one site wins.
	replies := make(chan *httptest.ResponseRecorder, 2)
	for _, site := range []string{"alpha", "beta"} {
		raw := command(site, "openai", account, target, preview, true, false)
		go func() { replies <- request("POST", "/maps", raw) }()
	}
	codes := []int{(<-replies).Code, (<-replies).Code}
	require.ElementsMatch(t, []int{200, 409}, codes)
	state(1, 1, 1, 1)
	run("POST", "/maps", body, 409)
	existing := read(query, "registered")
	id := repository.RequireFixtureType[float64](t, existing["mapping_id"])
	saved := run("GET", fmt.Sprintf("/maps/%.0f", id), "", 200)
	require.Equal(t, true, saved["in_local_group"])
	require.Equal(t, false, saved["dispatchable"])
	require.Equal(t, "00042", saved["external_group_id"])
	state(1, 1, 1, 1)
	// A cross-page selection is an exact, ordered list, not another account search.
	unclaimed := insert(`INSERT INTO accounts(name,platform,type) VALUES('Candidate','openai','apikey') RETURNING id`)
	deleted := insert(`INSERT INTO accounts(name,platform,type,deleted_at) VALUES('Deleted','openai','oauth',now()) RETURNING id`)
	claimPath := fmt.Sprintf("/maps?view=claims&ids=%d,%d,%d&timezone=UTC", unclaimed, deleted, account)
	claims := run("GET", claimPath, "", 200)
	require.EqualValues(t, 1, claims["version"])
	rows := repository.RequireFixtureType[[]any](t, claims["items"])
	require.Len(t, rows, 3)
	require.Equal(t, map[string]any{"account_id": float64(unclaimed), "name": "Candidate", "platform": "openai", "catalog_supported": true}, rows[0])
	require.Equal(t, map[string]any{"account_id": float64(deleted)}, rows[1])
	claim := repository.RequireFixtureType[map[string]any](t, rows[2])
	require.EqualValues(t, account, claim["account_id"])
	require.Equal(t, saved["site_name"], claim["site_name"])
	require.Equal(t, saved["site_code"], claim["site_code"])
	require.Equal(t, id, claim["mapping_id"])
	require.Equal(t, "00042", claim["external_group_id"])
	for _, suffix := range []string{"", "1,1", "1,,2", "1&platform=openai", "1&ids=2", "1&view=registration", "1&search=foo", "01", "0", "9007199254740992", strings.Repeat("1,", 100) + "2"} {
		run("GET", "/maps?view=claims&ids="+suffix, "", 400)
	}
	run("GET", "/maps?ids=1", "", 400)
	// One stale account in a batch must not alter confirmed members or gain a binding.
	third := insert(`INSERT INTO accounts(name,platform,type) VALUES('Third','openai','apikey') RETURNING id`)
	check := func(id int64) map[string]any {
		return read(fmt.Sprintf("/maps?view=registration&platform=openai&account_id=%d&local_group_id=%d", id, target), "join")
	}
	one, two := check(unclaimed), check(third)
	require.Equal(t, "Candidate", one["account_name"])
	require.Equal(t, "Target", one["local_group_name"])
	exec(`UPDATE accounts SET name='New name',updated_at=now() WHERE id=$1`, third)
	site := repository.RequireFixtureType[string](t, saved["site_code"])
	created := run("POST", "/maps", command(site, "openai", unclaimed, target, one, true, false), 200)
	run("GET", fmt.Sprintf("/maps/%.0f", created["id"]), "", 200)
	run("POST", "/maps", command(site, "openai", third, target, two, true, false), 409)
	require.Zero(t, insert(`SELECT count(*) FROM account_groups WHERE account_id=$1`, third))
	require.Zero(t, insert(`SELECT count(*) FROM scheduler_outbox WHERE account_id=$1`, third))
	state(1, 1, 1, 2)
	// A pre-existing relation is not rewritten, even on a sales product.
	second := insert(`INSERT INTO accounts(name,platform,type) VALUES('Manual','openai','apikey') RETURNING id`)
	exec(`INSERT INTO account_groups(account_id,group_id,priority) VALUES($1,$2,52)`, second, kept)
	exec(`UPDATE groups SET profit_control_enabled=true WHERE id=$1`, kept)
	manual := read(fmt.Sprintf("/maps?view=registration&platform=openai&account_id=%d&local_group_id=%d", second, kept), "declare")
	run("POST", "/maps", command("manual", "openai", second, kept, manual, false, false), 200)
	require.EqualValues(t, 52, insert(`SELECT priority FROM account_groups WHERE account_id=$1 AND group_id=$2`, second, kept))
	require.Zero(t, insert(`SELECT count(*) FROM scheduler_outbox WHERE account_id=$1`, second))
	mixedGroup := insert(`INSERT INTO groups(name,platform) VALUES('Mix','anthropic') RETURNING id`)
	candidate := insert(`INSERT INTO accounts(name,platform,type) VALUES('Anthropic','anthropic','apikey') RETURNING id`)
	other := insert(`INSERT INTO accounts(name,platform,type) VALUES('Other','antigravity','oauth') RETURNING id`)
	path := fmt.Sprintf("/maps?view=registration&platform=anthropic&account_id=%d&local_group_id=%d", candidate, mixedGroup)
	before := read(path, "join")
	exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, other, mixedGroup)
	risk := read(path, "join")
	require.Equal(t, true, risk["mixed"])
	run("POST", "/maps", command("mix", "anthropic", candidate, mixedGroup, before, true, false), 409)
	run("POST", "/maps", command("mix", "anthropic", candidate, mixedGroup, risk, true, false), 409)
	run("POST", "/maps", command("mix", "anthropic", candidate, mixedGroup, risk, true, true), 200)
}
