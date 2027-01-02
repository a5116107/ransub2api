//go:build integration

package repository_test

import (
	"context"
	"database/sql"
	"encoding/json"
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
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestProcurementComponentPricePostgresHTTPReadOnly(t *testing.T) {
	db, _ := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model_pricing.json"), []byte(`{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025,"input_cost_per_token_priority":0.000004,"INPUT_COST_PER_TOKEN_PRIORITY":0.000008,"output_cost_per_token_priority":0.00002},"gpt-interval":{"litellm_provider":"openai","mode":"chat","output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025}}`), 0600))
	pricing := service.NewPricingService(&config.Config{Pricing: config.PricingConfig{DataDir: dir, UpdateIntervalHours: 24}}, nil)
	require.NoError(t, pricing.Initialize())
	t.Cleanup(pricing.Stop)
	repo := repository.NewChannelRepository(db)
	svc := service.NewChannelService(repo, nil, nil, pricing, nil)
	router := gin.New()
	router.POST("/preview", admin.NewChannelHandler(svc, nil, nil).ProcurementClassificationPreview)
	var group, account int64
	require.NoError(t, db.QueryRow(`INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled,profit_min_margin,profit_safety_buffer) VALUES('Component product','openai',0.5,true,0.1,0.1) RETURNING id`).Scan(&group))
	at := time.Now().UTC().Add(-time.Minute)
	fresh := at.Add(time.Hour)
	entry := map[string]any{"model": "gpt-fixture", "protocol": "responses_http", "service_tier": "unspecified", "reasoning_effort": "unspecified", "context": "all", "group_rate_applies": true,
		"price_reference": map[string]any{"version": 1, "currency": "USD", "unit": "per_1m_tokens_before_group_rate", "components": map[string]string{"input": "2", "output": "10", "cache_read": "0", "cache_write": "2.5"}}}
	priorityEntry, intervalEntry := make(map[string]any), make(map[string]any)
	for key, value := range entry {
		priorityEntry[key], intervalEntry[key] = value, value
	}
	priorityEntry["service_tier"], intervalEntry["model"] = "priority", "gpt-interval"
	snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &fresh, Data: map[string]any{
		"schema_version": 1, "object": "sub2api.key_billing", "billing_scope": "token", "selected_group_id": "42", "resolved_rate_multiplier": .25, "peak_rate_enabled": false, "observed_at": at.Format(time.RFC3339Nano),
		"rate_applicability": map[string]any{"schema_version": 1, "source_version": "component-fixture", "observed_at": at, "expires_at": fresh, "entries": []any{entry, priorityEntry, intervalEntry}}}}
	extra, err := json.Marshal(map[string]any{service.UpstreamBillingProbeExtraKey: snapshot, service.UpstreamBillingRateSyncEnabledExtraKey: true, service.UpstreamBillingProbeEnabledExtraKey: true})
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,rate_multiplier,credentials,extra) VALUES('Component source','openai','apikey',0.25,'{"api_key":"component-private-key","base_url":"https://component-private.example/v1","header_override_enabled":true,"header_overrides":{"X-Sub2API-Group-ID":"42"}}',$1::jsonb) RETURNING id`, string(extra)).Scan(&account))
	_, err = db.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, group)
	require.NoError(t, err)
	command := service.ProcurementPreviewCommand{ProductGroupID: &group, Requests: []service.ProfitPreviewRequestScope{{AccountID: account, PublicModel: "gpt-fixture", Scope: service.AvailabilityRequestScope{Version: 2, Model: "gpt-fixture", Protocol: "responses_http", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}}}
	read := func() *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(command)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/preview", strings.NewReader(string(raw))))
		return w
	}
	check := func(w *httptest.ResponseRecorder, sale, state string) {
		t.Helper()
		require.Equal(t, 200, w.Code, w.Body.String())
		var response struct {
			Data service.ProcurementClassificationPreview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.Len(t, response.Data.Results, 1)
		result := response.Data.Results[0]
		require.Equal(t, "not_evaluated", result.Qualification)
		require.NotNil(t, result.Product.ComponentPrice)
		require.Equal(t, state, result.Product.ComponentPrice.State, w.Body.String())
		require.Equal(t, 5, result.Product.EvaluatedGates.Version)
		require.Equal(t, state, result.Product.EvaluatedGates.State, "component rejection must be reflected by the same summary")
		if sale == "" {
			require.Nil(t, result.Product.ComponentPrice.Components[0].Sale)
			require.Nil(t, result.Product.ComponentPrice.Components[0].Limit)
		} else {
			require.Equal(t, sale, *result.Product.ComponentPrice.Components[0].Sale)
		}
		require.Equal(t, "0.5", *result.Product.ComponentPrice.Components[0].Purchase)
		for _, secret := range []string{"component-private-key", "component-private.example", "credentials", "route_fingerprint"} {
			require.NotContains(t, w.Body.String(), secret)
		}
		if destination := os.Getenv("SUB2API_COMPONENT_PRICE_FIXTURE"); destination != "" {
			// Opt-in browser evidence: the original handler's sanitized receipt,
			// never the account or private snapshot used to construct the fixture.
			require.NoError(t, os.WriteFile(destination, w.Body.Bytes(), 0600))
		}
	}
	var before, after string
	require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&before))
	check(read(), "1", "pass")
	price := 4e-6
	channel := &service.Channel{Name: "Component channel", Status: "active", BillingModelSource: service.BillingModelSourceUpstream, GroupIDs: []int64{group}, ModelPricing: []service.ChannelModelPricing{{Platform: "openai", Models: []string{"gpt-fixture"}, InputPrice: &price}}}
	require.NoError(t, repo.Create(ctx, channel))
	check(read(), "2", "pass")
	price = 1e-6
	groupPrices, err := json.Marshal([]service.ChannelModelPricing{{Models: []string{"gpt-fixture"}, Platform: "openai", InputPrice: &price}})
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE groups SET model_pricing=$1::jsonb WHERE id=$2`, string(groupPrices), group)
	require.NoError(t, err)
	check(read(), "0.5", "fail")
	require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&after))
	require.Equal(t, before, after)
	_, err = db.Exec(`ALTER TABLE channel_model_pricing RENAME TO hidden_component_pricing`)
	require.NoError(t, err)
	require.Equal(t, 503, read().Code)
	_, err = db.Exec(`ALTER TABLE hidden_component_pricing RENAME TO channel_model_pricing`)
	require.NoError(t, err)
	check(read(), "0.5", "fail")
	previewRepo := assertions.Type[service.ProcurementCatalogRepository](t, repo)
	preview, err := previewRepo.PreviewProcurementClassification(ctx, &command, func(ctx context.Context, input service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
		// The outer transaction already loaded all billing inputs. A concurrent
		// administrative price change must not leak into half of this result.
		_, writeErr := db.Exec(`UPDATE groups SET model_pricing='[]'::jsonb WHERE id=$1`, group)
		require.NoError(t, writeErr)
		return svc.ProcurementComponentPrice(ctx, input)
	})
	require.NoError(t, err)
	require.Equal(t, "0.5", *preview.Results[0].Product.ComponentPrice.Components[0].Sale)
	check(read(), "2", "pass")
	_, err = db.Exec(`UPDATE groups SET model_pricing=$1::jsonb WHERE id=$2`, string(groupPrices), group)
	require.NoError(t, err)
	check(read(), "0.5", "fail")
	scoped, err := previewRepo.PreviewProcurementClassification(service.WithObserverScope(ctx, []int64{group}), &command, svc.ProcurementComponentPrice)
	require.NoError(t, err)
	require.Nil(t, scoped.Results[0].Product.ComponentPrice, "scoped observers retain the old preview without procurement price disclosure")
	command.EvaluateCandidate = true
	_, err = previewRepo.PreviewProcurementClassification(service.WithObserverScope(ctx, []int64{group}), &command, svc.ProcurementComponentPrice)
	require.ErrorIs(t, err, service.ErrObserverScope)
	command.EvaluateCandidate = false
	t.Run("selected tier provenance and native override recovery", func(t *testing.T) {
		_, err := db.Exec(`UPDATE groups SET model_pricing='[]'::jsonb WHERE id=$1`, group)
		require.NoError(t, err)
		command.Requests[0].Scope.ServiceTier = "priority"
		check(read(), "", "unknown")
		price, fast := 4e-6, 2.0
		card := service.ChannelModelPricing{Platform: "openai", Models: []string{"gpt-fixture"}, InputPrice: &price, FastMultiplier: &fast}
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, []service.ChannelModelPricing{card}))
		check(read(), "4", "pass")
		card.FastMultiplier = nil
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, []service.ChannelModelPricing{card}))
		check(read(), "", "unknown")
		command.Requests[0].Scope.ServiceTier = "unspecified"
		check(read(), "2", "pass")
	})
	t.Run("only the native matching interval supplies the missing base price", func(t *testing.T) {
		command.Requests[0].PublicModel, command.Requests[0].Scope.Model = "gpt-interval", "gpt-interval"
		price, end := 4e-6, 128
		card := service.ChannelModelPricing{Platform: "openai", Models: []string{"gpt-interval"}, Intervals: []service.PricingInterval{{MinTokens: 0, MaxTokens: &end, InputPrice: &price}}}
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, []service.ChannelModelPricing{card}))
		check(read(), "2", "pass")
		card.Intervals[0].MinTokens = 2
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, []service.ChannelModelPricing{card}))
		check(read(), "", "unknown")
	})
	require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&after))
	require.Equal(t, before, after, "all extended tier/interval previews retain the account and evidence untouched")
	t.Run("Free Fast product uses Standard sale but keeps Priority procurement", func(t *testing.T) {
		command.Requests[0].PublicModel, command.Requests[0].Scope.Model, command.Requests[0].Scope.ServiceTier = "gpt-fixture", "gpt-fixture", "priority"
		price, fast := 1e-6, 3.0
		card := service.ChannelModelPricing{Platform: "openai", Models: []string{"gpt-fixture"}, InputPrice: &price, FastMultiplier: &fast}
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, []service.ChannelModelPricing{card}))
		check(read(), "1.5", "pass")
		_, err := db.Exec(`UPDATE groups SET free_openai_fast=true WHERE id=$1`, group)
		require.NoError(t, err)
		check(read(), "0.5", "fail")
		_, err = db.Exec(`UPDATE groups SET free_openai_fast=false WHERE id=$1`, group)
		require.NoError(t, err)
		check(read(), "1.5", "pass")
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&after))
		require.Equal(t, before, after)
	})
	t.Run("supplier ceiling uses native full-text sale coverage", func(t *testing.T) {
		command.Requests[0].PublicModel, command.Requests[0].Scope.Model = "gpt-fixture", "gpt-fixture"
		command.Requests[0].Scope.ServiceTier = "unspecified"
		entry["price_reference"] = map[string]any{"version": 2, "currency": "USD", "unit": "per_1m_tokens_upper_bound_before_group_rate",
			"coverage": map[string]string{"context": "all", "cache_retention": "all", "extra_fees": "none"}, "components": map[string]string{"input": "2", "output": "10", "cache_read": "0", "cache_write": "2.5"}}
		extra, err := json.Marshal(map[string]any{service.UpstreamBillingProbeExtraKey: snapshot, service.UpstreamBillingRateSyncEnabledExtraKey: true, service.UpstreamBillingProbeEnabledExtraKey: true})
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET extra=$1::jsonb WHERE id=$2`, string(extra), account)
		require.NoError(t, err)
		beforeRead := ""
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&beforeRead))
		w := read()
		require.Equal(t, 200, w.Code)
		check(w, "0.5", "fail")
		require.Contains(t, w.Body.String(), `"basis":"group_default_text_charge_envelope"`)
		require.Contains(t, w.Body.String(), `"cache_modes":["aggregate","5m","1h","30m","12h"]`)
		require.Contains(t, w.Body.String(), `"witness":{"context_tokens":1,"cache_mode":"none"}`)
		require.Contains(t, w.Body.String(), `"qualification":"not_evaluated"`)
		// Restore the native Standard card, then prove a narrow discount and a
		// retention-specific discount both veto the otherwise profitable card.
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, nil))
		check(read(), "1", "pass")
		t.Run("required_saved_policy_uses_the_native_response_tier_floor_without_read_side_writes", func(t *testing.T) {
			var policy domain.ProcurementPolicy
			require.NoError(t, json.Unmarshal([]byte(`{"version":8,"revision":0,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":null,"evidence_template":{"version":1,"code":"custom"},"text_cost":"required"}`), &policy))
			policy.Revision = 1
			raw, err := json.Marshal(policy)
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE groups SET procurement_policy=$1::jsonb WHERE id=$2`, string(raw), group)
			require.NoError(t, err)
			defer func() {
				_, err := db.Exec(`UPDATE groups SET procurement_policy=NULL WHERE id=$1`, group)
				require.NoError(t, err)
			}()
			var beforeGroup, afterGroup string
			require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||COALESCE(procurement_policy::text,'null') FROM groups WHERE id=$1`, group).Scan(&beforeGroup))
			check(read(), "0.5", "fail")
			require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||COALESCE(procurement_policy::text,'null') FROM groups WHERE id=$1`, group).Scan(&afterGroup))
			require.Equal(t, beforeGroup, afterGroup, "response-tier coverage must not rewrite the saved policy")
			_, err = db.Exec(`UPDATE groups SET procurement_policy=NULL WHERE id=$1`, group)
			require.NoError(t, err)
			check(read(), "1", "pass")
		})
		_, err = db.Exec(`UPDATE groups SET long_context_pricing_enabled=true WHERE id=$1`, group)
		require.NoError(t, err)
		price, end := .5e-6, 10
		card := service.ChannelModelPricing{Platform: "openai", Models: []string{"gpt-fixture"}, Intervals: []service.PricingInterval{{MinTokens: 9, MaxTokens: &end, InputPrice: &price}}}
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, []service.ChannelModelPricing{card}))
		check(read(), "0.24999999999999998", "fail") // native float charge, never rounded up for protection
		card.Intervals, card.CacheWrite12hPrice = nil, &price
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, []service.ChannelModelPricing{card}))
		check(read(), "1", "fail")
		require.Contains(t, read().Body.String(), `"cache_mode":"12h"`)
		require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, nil))
		check(read(), "1", "pass")
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&after))
		require.Equal(t, beforeRead, after)
	})
	t.Run("client functions require their own persisted ceiling", func(t *testing.T) {
		original, err := json.Marshal(map[string]any{service.UpstreamBillingProbeExtraKey: snapshot, service.UpstreamBillingRateSyncEnabledExtraKey: true, service.UpstreamBillingProbeEnabledExtraKey: true})
		require.NoError(t, err)
		scope := command.Requests[0].Scope
		defer func() {
			command.Requests[0].Scope = scope
			delete(entry, "capability")
			delete(priorityEntry, "capability")
			delete(intervalEntry, "capability")
			assertions.Type[map[string]any](t, snapshot.Data["rate_applicability"])["schema_version"] = 1
			_, restoreErr := db.Exec(`UPDATE accounts SET extra=$1::jsonb WHERE id=$2`, string(original), account)
			require.NoError(t, restoreErr)
		}()
		command.Requests[0].Scope.Capability, command.Requests[0].Scope.Version = "client_function", 5
		w := read()
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), `"reason":"profit_upstream_scope_unknown"`)
		assertions.Type[map[string]any](t, snapshot.Data["rate_applicability"])["schema_version"] = 4
		entry["capability"], priorityEntry["capability"], intervalEntry["capability"] = "client_function", "text", "text"
		write := func() {
			t.Helper()
			raw, err := json.Marshal(map[string]any{service.UpstreamBillingProbeExtraKey: snapshot, service.UpstreamBillingRateSyncEnabledExtraKey: true, service.UpstreamBillingProbeEnabledExtraKey: true})
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE accounts SET extra=$1::jsonb WHERE id=$2`, string(raw), account)
			require.NoError(t, err)
		}
		write()
		var before, after string
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&before))
		check(read(), "1", "pass")
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&after))
		require.Equal(t, before, after, "function cost checks must leave the supplier record untouched")
		command.Requests[0].Scope = scope
		w = read()
		require.Contains(t, w.Body.String(), `"reason":"profit_upstream_scope_unknown"`, "text must not borrow a function ceiling")
		command.Requests[0].Scope.Capability, command.Requests[0].Scope.Version = "client_function", 5
		ceiling := entry["price_reference"]
		delete(entry, "price_reference")
		write()
		w = read()
		require.Contains(t, w.Body.String(), `"reason":"supplier_reference_missing"`)
		entry["price_reference"] = ceiling
		write()
		check(read(), "1", "pass")
	})
	t.Run("customer sale override uses the same read-only SQL snapshot", func(t *testing.T) {
		var productBefore, productAfter, accountBefore, accountAfter string
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||rate_multiplier::text||model_pricing::text FROM groups WHERE id=$1`, group).Scan(&productBefore))
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&accountBefore))
		var user int64
		require.NoError(t, db.QueryRow(`INSERT INTO users(email,password_hash,status) VALUES('component-customer@example.com','fixture-hash','active') RETURNING id`).Scan(&user))
		command.SaleUserID = &user
		defer func() { command.SaleUserID = nil }()
		var otherProduct int64
		require.NoError(t, db.QueryRow(`INSERT INTO groups(name,platform,rate_multiplier) VALUES('different user price','openai',0.9) RETURNING id`).Scan(&otherProduct))
		_, otherErr := db.Exec(`INSERT INTO user_group_rate_multipliers(user_id,group_id,rate_multiplier) VALUES($1,$2,0.01)`, user, otherProduct)
		require.NoError(t, otherErr)
		check(read(), "1", "pass") // no override uses this product's default
		_, err := db.Exec(`INSERT INTO user_group_rate_multipliers(user_id,group_id,rate_multiplier) VALUES($1,$2,0.35)`, user, group)
		require.NoError(t, err)
		check(read(), "0.7", "pass")
		command.EvaluateCandidate = true
		command.PolicyDraft = &domain.ProcurementPolicy{Version: 1, Revision: 0}
		command.ProfitDraft = &service.ProcurementProfitDraft{Version: 1, Platform: "openai", RateMultiplier: 0.9, ProfitControlEnabled: true, ProfitMinMargin: 0.1, ProfitSafetyBuffer: 0.1}
		draftResponse := read()
		require.Equal(t, 200, draftResponse.Code)
		require.Contains(t, draftResponse.Body.String(), `"default_d":0.35`)
		require.Contains(t, draftResponse.Body.String(), `"price_basis":"user_group"`)
		command.EvaluateCandidate = false
		command.PolicyDraft = nil
		command.ProfitDraft = nil
		w := read()
		require.Contains(t, w.Body.String(), `"price_basis":"user_group"`)
		require.Contains(t, w.Body.String(), `"basis":"user_group_text_charge_envelope"`)
		for _, secret := range []string{"component-customer@example.com", "fixture-hash"} {
			require.NotContains(t, w.Body.String(), secret)
		}
		var beforeRate, afterRate string
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||rate_multiplier::text FROM user_group_rate_multipliers WHERE user_id=$1 AND group_id=$2`, user, group).Scan(&beforeRate))
		check(read(), "0.7", "pass")
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||rate_multiplier::text FROM user_group_rate_multipliers WHERE user_id=$1 AND group_id=$2`, user, group).Scan(&afterRate))
		require.Equal(t, beforeRate, afterRate)
		_, err = assertions.Type[service.ProcurementCatalogRepository](t, repo).PreviewProcurementClassification(service.WithObserverScope(ctx, []int64{group}), &command, svc.ProcurementComponentPrice)
		require.ErrorIs(t, err, service.ErrObserverScope)
		preview, err := assertions.Type[service.ProcurementCatalogRepository](t, repo).PreviewProcurementClassification(ctx, &command, func(ctx context.Context, in service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
			_, writeErr := db.Exec(`UPDATE user_group_rate_multipliers SET rate_multiplier=0.1 WHERE user_id=$1 AND group_id=$2`, user, group)
			require.NoError(t, writeErr)
			return svc.ProcurementComponentPrice(ctx, in)
		})
		require.NoError(t, err)
		require.Equal(t, "0.7", *preview.Results[0].Product.ComponentPrice.Components[0].Sale)
		w = read()
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), `"default_d":0.1`)
		require.Contains(t, w.Body.String(), `"price_class":"rejected_threshold"`)
		_, err = db.Exec(`UPDATE user_group_rate_multipliers SET rate_multiplier=0 WHERE user_id=$1 AND group_id=$2`, user, group)
		require.NoError(t, err)
		w = read()
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), `"default_d":0`)
		require.Contains(t, w.Body.String(), `"threshold":0`)
		_, err = db.Exec(`UPDATE user_group_rate_multipliers SET rate_multiplier=0.35 WHERE user_id=$1 AND group_id=$2`, user, group)
		require.NoError(t, err)
		_, err = db.Exec(`ALTER TABLE user_group_rate_multipliers RENAME TO hidden_component_user_rates`)
		require.NoError(t, err)
		require.Equal(t, 503, read().Code)
		_, err = db.Exec(`ALTER TABLE hidden_component_user_rates RENAME TO user_group_rate_multipliers`)
		require.NoError(t, err)
		check(read(), "0.7", "pass")
		_, err = db.Exec(`UPDATE users SET status='disabled' WHERE id=$1`, user)
		require.NoError(t, err)
		require.Equal(t, 400, read().Code)
		_, err = db.Exec(`UPDATE users SET status='active' WHERE id=$1`, user)
		require.NoError(t, err)
		check(read(), "0.7", "pass")
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||rate_multiplier::text||model_pricing::text FROM groups WHERE id=$1`, group).Scan(&productAfter))
		require.Equal(t, productBefore, productAfter)
		require.NoError(t, db.QueryRow(`SELECT ctid::text||xmin::text||extra::text FROM accounts WHERE id=$1`, account).Scan(&accountAfter))
		require.Equal(t, accountBefore, accountAfter)

	})

}

func TestProcurementCatalogPostgresHTTPAndSnapshot(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	repo := assertions.Type[service.ProcurementCatalogRepository](t, repository.NewChannelRepository(db))
	h := admin.NewChannelHandler(service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil), nil, nil)
	router := gin.New()
	router.GET("/catalog", h.ProcurementCatalog)
	router.PUT("/catalog", h.ProcurementCatalog)
	router.POST("/preview", h.ProcurementClassificationPreview)
	run := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, request)
		return w
	}
	bound := func(v string) *string { return &v }
	catalog := &domain.ProcurementCatalog{Version: 1, Buckets: []domain.ProcurementBucket{
		{Code: "low", Name: "Low", MinRate: bound("0.02"), MaxRate: bound("0.03")},
		{Code: "next", Name: "Next", MinRate: bound("0.03"), MaxRate: bound("0.05")},
	}}
	encode := func(value any) string {
		t.Helper()
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		return string(raw)
	}

	t.Run("default and first concurrent creation", func(t *testing.T) {
		out := run(http.MethodGet, "/catalog", "")
		require.Equal(t, 200, out.Code, out.Body.String())
		require.Contains(t, out.Body.String(), `"revision":0`)
		require.Contains(t, out.Body.String(), `"buckets":[]`)
		start := make(chan struct{})
		outcomes := make(chan error, 2)
		var wait sync.WaitGroup
		for range 2 {
			wait.Add(1)
			go func() {
				defer wait.Done()
				<-start
				_, err := repo.SaveProcurementCatalog(ctx, catalog)
				outcomes <- err
			}()
		}
		close(start)
		wait.Wait()
		close(outcomes)
		successes := 0
		for err := range outcomes {
			if err == nil {
				successes++
			} else {
				require.ErrorIs(t, err, service.ErrProcurementCatalogConflict)
			}
		}
		require.Equal(t, 1, successes)
	})

	t.Run("HTTP invalid and stale commands preserve saved state", func(t *testing.T) {
		for _, body := range []string{`{}`, `null`, `{"version":1,"revision":1,"buckets":null}`, `{"version":2,"revision":1,"buckets":[]}`, strings.Replace(encode(catalog), `"revision":0`, `"revision":1,"revision":1`, 1), strings.Repeat("x", 65537)} {
			out := run(http.MethodPut, "/catalog", body)
			require.Equal(t, 400, out.Code, out.Body.String())
		}
		out := run(http.MethodPut, "/catalog", encode(catalog))
		require.Equal(t, 409, out.Code)
		require.Contains(t, out.Body.String(), "PROCUREMENT_CATALOG_CONFLICT")
		loaded, err := repo.ReadProcurementCatalog(ctx)
		require.NoError(t, err)
		require.EqualValues(t, 1, loaded.Revision)
		require.Equal(t, "0.03", *loaded.Buckets[0].MaxRate)
		loaded.Buckets[0].Name = "Reviewed low"
		out = run(http.MethodPut, "/catalog", encode(loaded))
		require.Equal(t, 200, out.Code, out.Body.String())
		loaded, err = repo.ReadProcurementCatalog(ctx)
		require.NoError(t, err)
		require.EqualValues(t, 2, loaded.Revision)
		require.Equal(t, "Reviewed low", loaded.Buckets[0].Name)
	})

	var accountID, groupID int64
	creds := `{"base_url":"https://relay.invalid","api_key":"catalog-fixture-secret","model_mapping":{"public-model":"wire-model"}}`
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra,rate_multiplier,group_rate_multiplier,status,schedulable) VALUES('catalog account','openai','apikey',$1::jsonb,'{"cost_multiplier":0.99}',0.025,1,'active',false) RETURNING id`, creds).Scan(&accountID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier) VALUES('manual sales product','openai',0.15) RETURNING id`).Scan(&groupID))
	_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority) VALUES($1,$2,7)`, accountID, groupID)
	require.NoError(t, err)
	management := service.NewAdminService(&config.Config{}, nil, repository.NewAdminGroupRepository(client, db), repository.NewAdminAccountRepository(client, db, nil), nil, nil, nil, nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	attest := func(validFor time.Duration) {
		t.Helper()
		current, err := repository.NewAccountRepository(client, db, nil).GetByID(ctx, accountID)
		require.NoError(t, err)
		revision := ""
		if stored, ok := current.Extra[service.UpstreamBillingManualApplicabilityExtraKey].(map[string]any); ok {
			revision, _ = stored["revision"].(string)
		}
		command := map[string]any{"source_version": "reviewed-fixture-v1", "reason": "local contract fixture", "expires_at": time.Now().UTC().Add(validFor), "confirm_current_binding": true, "expected_revision": revision, "entries": []any{map[string]any{"model": "wire-model", "protocol": "responses_http", "service_tier": "unspecified", "reasoning_effort": "unspecified", "context": "all", "group_rate_applies": true}}}
		_, err = management.UpdateAccount(ctx, accountID, &service.UpdateAccountInput{ManualRateApplicability: json.RawMessage(encode(command))})
		require.NoError(t, err)
		// Preserve the real admin validation/binding path, then put this
		// synthetic repository fixture's timestamps on its SQL read clock.
		// No lifetime is extended: it still lasts exactly validFor.
		_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(jsonb_set(extra,
 ARRAY[$2,'observed_at'],to_jsonb(t.at)),ARRAY[$2,'expires_at'],to_jsonb(t.at+$3::bigint*interval '1 microsecond'))
 FROM (SELECT clock_timestamp() AS at) t WHERE id=$1`, accountID, service.UpstreamBillingManualApplicabilityExtraKey, validFor.Microseconds())
		require.NoError(t, err)
	}
	request := service.ProfitPreviewRequestScope{AccountID: accountID, PublicModel: "public-model", Scope: service.AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "wire-model", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}
	preview := func(scopes ...service.ProfitPreviewRequestScope) *service.ProcurementClassificationPreview {
		t.Helper()
		out := run(http.MethodPost, "/preview", encode(map[string]any{"requests": scopes}))
		require.Equal(t, 200, out.Code, out.Body.String())
		require.NotContains(t, out.Body.String(), "catalog-fixture-secret")
		require.NotContains(t, out.Body.String(), "relay.invalid")
		require.NotContains(t, out.Body.String(), "credentials")
		var response struct {
			Data service.ProcurementClassificationPreview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(out.Body.Bytes(), &response))
		return &response.Data
	}

	t.Run("scope without declaration is not classified", func(t *testing.T) {
		out := preview(request)
		require.Equal(t, "scope_unconfirmed", out.Results[0].State)
		require.Nil(t, out.Results[0].Bucket)
		require.Equal(t, "not_evaluated", out.Results[0].Qualification)
	})
	attest(time.Hour)
	t.Run("authenticated preview keeps protected accounts read-only", func(t *testing.T) {
		users := repository.NewUserRepository(client, db)
		auth := service.NewAuthService(client, users, nil, nil, &config.Config{JWT: config.JWTConfig{Secret: "controls-local-fixture", ExpireHour: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
		protected := router.Group("/api/v1/admin")
		protected.Use(gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, service.NewUserService(users, nil, nil, nil), nil, nil)))
		protected.Use((&admin.AccountHandler{}).AuthorizeObserver)
		protected.POST("/upstream-procurement/preview", h.ProcurementClassificationPreview)
		for role, code := range map[string]int{"": 401, "user": 403, "observer": 403, "admin": 200} {
			var token string
			if role != "" {
				var id int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,'fixture',$2) RETURNING id`, "controls-"+role+"@test.invalid", role).Scan(&id))
				user, err := users.GetByID(ctx, id)
				require.NoError(t, err)
				token, err = auth.GenerateToken(ctx, user)
				require.NoError(t, err)
			}
			for _, evaluateCandidate := range []bool{false, true} {
				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/upstream-procurement/preview", strings.NewReader(encode(map[string]any{"product_group_id": groupID, "requests": []service.ProfitPreviewRequestScope{request}, "evaluate_candidate": evaluateCandidate})))
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				router.ServeHTTP(w, req)
				require.Equal(t, code, w.Code, w.Body.String())
				for _, private := range []string{"catalog-fixture-secret", "relay.invalid", "credentials", "password_hash"} {
					require.NotContains(t, w.Body.String(), private)
				}
				if role == "admin" {
					require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
					require.Contains(t, w.Body.String(), `"scheduling_disabled"`)
				}
			}
			for _, joint := range []bool{false, true} {
				command := map[string]any{"requests": []service.ProfitPreviewRequestScope{request}, "source_mapping": service.ProcurementSourceObservationSelection{ID: 9007199254740991, Revision: 1, GroupRevision: 1, SiteRevision: 1}}
				if joint {
					command["product_group_id"], command["evaluate_candidate"] = groupID, true
				}
				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/upstream-procurement/preview", strings.NewReader(encode(command)))
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				router.ServeHTTP(w, req)
				if role == "admin" {
					require.Equal(t, 409, w.Code, w.Body.String())
					require.Contains(t, w.Body.String(), "PROCUREMENT_SOURCE_MAPPING_CONFLICT")
				} else {
					require.Equal(t, code, w.Code, w.Body.String())
				}
				require.NotContains(t, w.Body.String(), "source_observation")
			}
		}
	})
	t.Run("approved source candidate uses one read-only authority", func(t *testing.T) {
		var sourceID int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('candidate supply source','openai') RETURNING id`).Scan(&sourceID))
		policy := &domain.ProcurementPolicy{Version: 6, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", SourceGroupIDs: []int64{sourceID}}
		save := func() {
			t.Helper()
			_, err := db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=true,procurement_policy=$2::jsonb WHERE id=$1`, groupID, encode(policy))
			require.NoError(t, err)
		}
		_, err := db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, accountID, groupID)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, accountID)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, sourceID)
		require.NoError(t, err)
		save()
		attest(time.Hour)
		t.Cleanup(func() {
			_, err := db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=false,procurement_policy=NULL WHERE id=$1`, groupID)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, accountID)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority) VALUES($1,$2,7) ON CONFLICT DO NOTHING`, accountID, groupID)
			require.NoError(t, err)
		})
		footprint := func() map[string]string {
			t.Helper()
			out := map[string]string{}
			for _, table := range []string{"accounts", "account_groups", "groups", "quality_rule_presets", "scheduled_test_plans", "scheduled_test_results", "usage_logs", "settings", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "scheduler_outbox"} {
				var digest string
				err := db.QueryRowContext(ctx, `SELECT md5(COALESCE(string_agg(r::text,'|' ORDER BY r::text),'')) FROM (SELECT row_to_json(t) r FROM `+table+` t) s`).Scan(&digest)
				require.NoError(t, err)
				out[table] = digest
			}
			return out
		}
		read := func(candidate bool) *service.ProcurementClassificationPreview {
			t.Helper()
			before := footprint()
			response := run(http.MethodPost, "/preview", encode(map[string]any{"requests": []service.ProfitPreviewRequestScope{request}, "product_group_id": groupID, "evaluate_candidate": candidate}))
			require.Equal(t, 200, response.Code, response.Body.String())
			require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
			require.NotContains(t, response.Body.String(), "catalog-fixture-secret")
			require.NotContains(t, response.Body.String(), "relay.invalid")
			var out struct {
				Data service.ProcurementClassificationPreview `json:"data"`
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &out))
			require.Equal(t, before, footprint(), "candidate reads cannot modify membership, plans, counters or outbox")
			return &out.Data
		}
		original := read(false)
		require.Equal(t, "not_associated", original.Results[0].Product.State)
		require.Nil(t, original.Results[0].Product.Candidate)
		candidate := read(true)
		row := candidate.Results[0]
		require.Equal(t, "constraints_passed", row.Product.State, "classification=%s reason=%s applicability=%s; product=%+v", row.State, row.Reason, row.Applicability, row.Product)
		require.Equal(t, "unknown", row.Product.EvaluatedGates.State)
		require.Equal(t, "component_price_unavailable", row.Product.EvaluatedGates.Reason)
		require.Equal(t, "pass", row.Product.EvaluatedGates.Gates[0].State)
		require.Equal(t, "pass", row.Product.EvaluatedGates.Gates[1].State)
		require.Equal(t, 2, row.Product.Version)
		require.False(t, row.Product.Candidate.InProduct)
		require.Equal(t, "pass", row.Product.Candidate.SourceState)
		require.Equal(t, "not_evaluated", row.Qualification)
		command := &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{request}, ProductGroupID: &groupID, EvaluateCandidate: true}
		for _, scoped := range []context.Context{service.WithObserverScope(ctx, []int64{}), service.WithObserverScope(ctx, []int64{sourceID, groupID})} {
			out, err := repo.PreviewProcurementClassification(scoped, command)
			require.ErrorIs(t, err, service.ErrObserverScope)
			require.Nil(t, out)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		out, e := repo.PreviewProcurementClassification(cancelled, command)
		require.Error(t, e)
		require.Nil(t, out)
		// The live read is held after its snapshot starts; a concurrent removal
		// must affect the next read, never be mixed with the old product authority.
		lock, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = lock.Rollback() }()
		_, err = lock.ExecContext(ctx, `LOCK TABLE accounts IN ACCESS EXCLUSIVE MODE`)
		require.NoError(t, err)
		type pendingResult struct {
			out *service.ProcurementClassificationPreview
			err error
		}
		pending := make(chan pendingResult, 1)
		readCtx, cancelRead := context.WithTimeout(ctx, 10*time.Second)
		defer cancelRead()
		go func() {
			out, err := repo.PreviewProcurementClassification(readCtx, command)
			pending <- pendingResult{out, err}
		}()
		require.Eventually(t, func() bool {
			var n int
			err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%accounts%'`).Scan(&n)
			return err == nil && n > 0
		}, 5*time.Second, 20*time.Millisecond)
		_, err = lock.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, accountID, sourceID)
		require.NoError(t, err)
		require.NoError(t, lock.Commit())
		prior := <-pending
		require.NoError(t, prior.err)
		require.Equal(t, "pass", prior.out.Results[0].Product.Candidate.SourceState)
		fresh := read(true)
		require.Equal(t, "fail", fresh.Results[0].Product.Candidate.SourceState)
		require.Equal(t, "fail", fresh.Results[0].Product.EvaluatedGates.State)
		_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, sourceID)
		require.NoError(t, err)
		require.Equal(t, "pass", read(true).Results[0].Product.Candidate.SourceState)
		policy.SourceGroupIDs = nil
		policy.Revision++
		save()
		unknown := read(true)
		require.Equal(t, "unknown", unknown.Results[0].Product.Candidate.SourceState)
		require.Equal(t, "unknown", unknown.Results[0].Product.EvaluatedGates.State)
		policy.SourceGroupIDs = []int64{}
		policy.Revision++
		save()
		require.Equal(t, "fail", read(true).Results[0].Product.Candidate.SourceState)
		policy.SourceGroupIDs = []int64{sourceID}
		policy.Revision++
		save()
		_, err = db.ExecContext(ctx, `UPDATE groups SET status='inactive' WHERE id=$1`, sourceID)
		require.NoError(t, err)
		require.Equal(t, "unknown", read(true).Results[0].Product.Candidate.SourceState)
		_, err = db.ExecContext(ctx, `UPDATE groups SET status='active' WHERE id=$1`, sourceID)
		require.NoError(t, err)
		policy.Quality = "current_answer"
		policy.Availability = "current_state"
		policy.Revision++
		save()
		unknown = read(true)
		require.Equal(t, "unknown", unknown.Results[0].Product.EvaluatedGates.State)
	})

	t.Run("product policy is evaluated in the original scope preview", func(t *testing.T) {
		t.Cleanup(func() {
			_, err := db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=false,procurement_policy=null WHERE id=$1`, groupID)
			require.NoError(t, err)
		})
		policy := &domain.ProcurementPolicy{Version: 2, Revision: 1, Sources: &domain.ProcurementSources{AccountIDs: []int64{}}}
		savePolicy := func(enabled bool) {
			t.Helper()
			_, err := db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=$2,procurement_policy=$3::jsonb WHERE id=$1`, groupID, enabled, encode(policy))
			require.NoError(t, err)
		}
		readProduct := func(id int64) *service.ProcurementClassificationPreview {
			t.Helper()
			out := run(http.MethodPost, "/preview", encode(map[string]any{"product_group_id": id, "requests": []service.ProfitPreviewRequestScope{request}}))
			require.Equal(t, 200, out.Code, out.Body.String())
			require.NotContains(t, out.Body.String(), "catalog-fixture-secret")
			require.NotContains(t, out.Body.String(), "relay.invalid")
			var response struct {
				Data service.ProcurementClassificationPreview `json:"data"`
			}
			require.NoError(t, json.Unmarshal(out.Body.Bytes(), &response))
			return &response.Data
		}
		savePolicy(true)
		out := readProduct(groupID)
		require.Equal(t, "classified", out.Results[0].State, "reason=%s applicability=%s", out.Results[0].Reason, out.Results[0].Applicability)
		require.Equal(t, "blocked", out.Results[0].Product.State)
		require.Equal(t, service.ProfitPreviewClassRejectedSource, out.Results[0].Product.PriceClass)
		require.Equal(t, "fail", out.Results[0].Product.EvaluatedGates.State)
		policy.Sources.AccountIDs = []int64{accountID}
		policy.Revision++
		savePolicy(true)
		out = readProduct(groupID)
		require.Equal(t, "constraints_passed", out.Results[0].Product.State)
		require.Equal(t, .15, out.Results[0].Product.DefaultD)
		require.EqualValues(t, 2, out.Results[0].Product.PolicyRevision)
		require.Equal(t, "group_default", out.Results[0].Product.PriceBasis)
		require.Equal(t, "fail", out.Results[0].Product.EvaluatedGates.State)
		require.Equal(t, "account_controls_failed", out.Results[0].Product.EvaluatedGates.Reason)
		require.Equal(t, "scheduling_disabled", out.Results[0].Product.AccountControls.Reason)
		require.Equal(t, 3, out.Results[0].Product.EvaluatedGates.RequiredGates)
		require.Equal(t, 1, out.Results[0].Product.EvaluatedGates.PassedGates)
		require.Equal(t, out.ObservedAt, out.Results[0].Product.EvaluatedGates.EvaluatedAt)
		require.Equal(t, out.ObservedAt.Add(service.ProcurementPreviewTTL), *out.Results[0].Product.EvaluatedGates.ValidUntil)
		require.Equal(t, "not_evaluated", out.Results[0].Qualification, "manual schedulable=false is not silently upgraded to full eligibility")
		_, err := db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, accountID)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, accountID)
			require.NoError(t, err)
		})
		out = readProduct(groupID)
		require.Equal(t, "unknown", out.Results[0].Product.EvaluatedGates.State)
		require.Equal(t, "component_price_unavailable", out.Results[0].Product.EvaluatedGates.Reason)
		require.Equal(t, 2, out.Results[0].Product.EvaluatedGates.PassedGates)
		require.Equal(t, 5, out.Results[0].Product.EvaluatedGates.Version)
		require.Len(t, out.Results[0].Product.EvaluatedGates.Gates, 3)
		require.Equal(t, "price", out.Results[0].Product.EvaluatedGates.Gates[0].Key)
		require.Equal(t, "account_controls", out.Results[0].Product.EvaluatedGates.Gates[1].Key)
		for _, tc := range []struct{ name, apply, undo, reason string }{
			{"manual", `UPDATE accounts SET schedulable=false WHERE id=$1`, `UPDATE accounts SET schedulable=true WHERE id=$1`, "scheduling_disabled"},
			{"inactive", `UPDATE accounts SET status='disabled' WHERE id=$1`, `UPDATE accounts SET status='active' WHERE id=$1`, "account_inactive"},
			{"performance", `INSERT INTO account_performance_monitors(account_id,paused) VALUES($1,true)`, `DELETE FROM account_performance_monitors WHERE account_id=$1`, "performance_paused"},
			{"AI ops", `INSERT INTO ai_ops_controls(account_id,ai_paused) VALUES($1,true)`, `DELETE FROM ai_ops_controls WHERE account_id=$1`, "performance_paused"},
			{"expiry", `UPDATE accounts SET auto_pause_on_expired=true,expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, `UPDATE accounts SET auto_pause_on_expired=false,expires_at=null WHERE id=$1`, "account_expired"},
			{"overload", `UPDATE accounts SET overload_until=clock_timestamp()+interval '5 seconds' WHERE id=$1`, `UPDATE accounts SET overload_until=clock_timestamp()-interval '1 second' WHERE id=$1`, "account_overloaded"},
			{"rate limit", `UPDATE accounts SET rate_limit_reset_at=clock_timestamp()+interval '5 seconds' WHERE id=$1`, `UPDATE accounts SET rate_limit_reset_at=clock_timestamp()-interval '1 second' WHERE id=$1`, "account_rate_limited"},
			{"cooldown", `UPDATE accounts SET temp_unschedulable_until=clock_timestamp()+interval '5 seconds' WHERE id=$1`, `UPDATE accounts SET temp_unschedulable_until=clock_timestamp()-interval '1 second' WHERE id=$1`, "account_cooldown"},
			{"quota", `UPDATE accounts SET extra=extra || '{"quota_limit":1,"quota_used":1}'::jsonb WHERE id=$1`, `UPDATE accounts SET extra=extra-'quota_limit'-'quota_used' WHERE id=$1`, "account_quota_exceeded"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := db.ExecContext(ctx, tc.apply, accountID)
				require.NoError(t, err)
				defer func() { _, err := db.ExecContext(ctx, tc.undo, accountID); require.NoError(t, err) }()
				var before, after string
				fingerprint := func(dst *string) {
					t.Helper()
					require.NoError(t, db.QueryRowContext(ctx, `SELECT md5(row_to_json(a)::text) FROM accounts a WHERE id=$1`, accountID).Scan(dst))
				}
				fingerprint(&before)
				out := readProduct(groupID)
				controls := out.Results[0].Product.AccountControls
				require.Equal(t, tc.reason, controls.Reason)
				require.Equal(t, "fail", controls.State)
				require.Equal(t, out.ObservedAt, controls.EvaluatedAt)
				require.Equal(t, "account_controls_failed", out.Results[0].Product.EvaluatedGates.Reason)
				require.Equal(t, "constraints_passed", out.Results[0].Product.State)
				require.True(t, controls.ValidUntil.After(out.ObservedAt))
				require.False(t, controls.ValidUntil.After(out.ObservedAt.Add(service.ProcurementPreviewTTL)))
				fingerprint(&after)
				require.Equal(t, before, after, "preview must preserve saved protection")
				var effects int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM scheduled_test_plans)+(SELECT count(*) FROM scheduled_test_results)+(SELECT count(*) FROM usage_logs)+(SELECT count(*) FROM monitoring_probe_budget_counters)+(SELECT count(*) FROM monitoring_probe_budget_leases)`).Scan(&effects))
				require.Zero(t, effects, "preview must not create a plan, result, bill, probe usage or lease")
			})
			require.Equal(t, "pass", readProduct(groupID).Results[0].Product.AccountControls.State, "protection recovery is read again")
		}
		t.Run("all blockers are explained in the same read without running probes", func(t *testing.T) {
			strict := &domain.ProcurementPolicy{Version: 5, Revision: policy.Revision + 1, Sources: &domain.ProcurementSources{AccountIDs: []int64{accountID}}, Buckets: &domain.ProcurementBuckets{}, Quality: "current_answer", Availability: "current_state"}
			_, err := db.ExecContext(ctx, `UPDATE groups SET procurement_policy=$2::jsonb WHERE id=$1`, groupID, encode(strict))
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, accountID)
			require.NoError(t, err)
			defer func() {
				savePolicy(true)
				_, err := db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, accountID)
				require.NoError(t, err)
			}()
			out := readProduct(groupID)
			gates := out.Results[0].Product.EvaluatedGates
			require.Equal(t, "fail", gates.State)
			require.Equal(t, "account_controls_failed", gates.Reason, "a later unknown cannot conceal the native pause")
			require.Len(t, gates.Gates, 5)
			for i, expected := range []struct{ key, state, reason string }{
				{"price", "pass", "price_constraints_passed"}, {"account_controls", "fail", "account_controls_failed"},
				{"answer_quality", "unknown", "answer_quality_unavailable"}, {"availability", "unknown", "availability_unavailable"},
				{"component_price", "unknown", "component_price_unavailable"},
			} {
				require.Equal(t, expected.key, gates.Gates[i].Key)
				require.Equal(t, expected.state, gates.Gates[i].State)
				require.Equal(t, expected.reason, gates.Gates[i].Reason)
			}
			require.Equal(t, 1, gates.PassedGates)
			require.Equal(t, 5, gates.RequiredGates)
			require.Nil(t, gates.Gates[2].ValidUntil)
			require.Nil(t, gates.Gates[3].ValidUntil)
			require.Equal(t, "not_evaluated", out.Results[0].Qualification)
			var writes int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM scheduled_test_plans)+(SELECT count(*) FROM scheduled_test_results)+(SELECT count(*) FROM usage_logs)+(SELECT count(*) FROM monitoring_probe_budget_counters)+(SELECT count(*) FROM monitoring_probe_budget_leases)`).Scan(&writes))
			require.Zero(t, writes)
		})
		t.Run("price deadline expires and refreshes independently of account controls", func(t *testing.T) {
			attest(3 * time.Second)
			var expiry string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT extra->'upstream_billing_manual_applicability'->>'expires_at' FROM accounts WHERE id=$1`, accountID).Scan(&expiry))
			expected, err := time.Parse(time.RFC3339Nano, expiry)
			require.NoError(t, err)
			out := readProduct(groupID)
			product := out.Results[0].Product
			require.Equal(t, "unknown", product.EvaluatedGates.State)
			require.Equal(t, "pass", product.EvaluatedGates.Gates[0].State)
			require.Equal(t, "component_price_unavailable", product.EvaluatedGates.Reason)
			require.NotNil(t, product.PriceValidUntil)
			require.True(t, expected.Equal(*product.PriceValidUntil), "use the original declaration's exact deadline, not a new 30-second lease")
			require.True(t, product.PriceValidUntil.Before(*product.AccountControls.ValidUntil))
			require.True(t, expected.Equal(*product.EvaluatedGates.ValidUntil))
			// Observe expiry on the same authority used by the preview. A host
			// timer alone does not prove the Docker database reached this instant.
			require.Eventually(t, func() bool {
				var expired bool
				err := db.QueryRowContext(ctx, `SELECT clock_timestamp()>=$1`, expected).Scan(&expired)
				return err == nil && expired
			}, 15*time.Second, 50*time.Millisecond, "database must reach the original evidence deadline")
			out = readProduct(groupID)
			require.Equal(t, "unknown", out.Results[0].Product.EvaluatedGates.State)
			require.Nil(t, out.Results[0].Product.PriceValidUntil)
			require.Equal(t, "pass", out.Results[0].Product.AccountControls.State, "a fresh account snapshot cannot renew expired price evidence")
			attest(time.Hour)
			require.Equal(t, "unknown", readProduct(groupID).Results[0].Product.EvaluatedGates.State)
			require.Equal(t, "pass", readProduct(groupID).Results[0].Product.EvaluatedGates.Gates[0].State)
			var effects int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM scheduled_test_plans)+(SELECT count(*) FROM scheduled_test_results)+(SELECT count(*) FROM usage_logs)+(SELECT count(*) FROM monitoring_probe_budget_counters)+(SELECT count(*) FROM monitoring_probe_budget_leases)`).Scan(&effects))
			require.Zero(t, effects)
		})

		policy.Version = 3
		policy.Buckets = &domain.ProcurementBuckets{Codes: []string{"next"}}
		policy.Revision++
		savePolicy(true)
		out = readProduct(groupID)
		require.Equal(t, "low", out.Results[0].Bucket.Code)
		require.Equal(t, "blocked", out.Results[0].Product.State)
		require.Equal(t, service.ProfitPreviewClassRejectedBucket, out.Results[0].Product.PriceClass)
		require.Equal(t, out.Catalog.Revision, *out.Results[0].Product.CatalogRevision)
		policy.Buckets.Codes = []string{"low"}
		policy.Revision++
		savePolicy(true)
		require.Equal(t, "constraints_passed", readProduct(groupID).Results[0].Product.State)
		policy.Buckets.Codes = []string{"low", "removed"}
		policy.Revision++
		savePolicy(true)
		out = readProduct(groupID)
		require.Equal(t, service.ProfitPreviewClassUnknownCatalog, out.Results[0].Product.PriceClass)
		require.Equal(t, "unknown", out.Results[0].Product.EvaluatedGates.State)
		policy.Buckets.Codes = nil
		policy.Revision++
		savePolicy(true)
		require.Equal(t, "constraints_passed", readProduct(groupID).Results[0].Product.State)
		policy.Version, policy.Quality, policy.Availability = 5, "current_answer", "current_state"
		policy.Revision++
		savePolicy(true)
		out = readProduct(groupID)
		require.Equal(t, "constraints_passed", out.Results[0].Product.State)
		require.Equal(t, "unknown", out.Results[0].Product.EvaluatedGates.State)
		require.Equal(t, "answer_quality_unavailable", out.Results[0].Product.EvaluatedGates.Reason)
		require.Equal(t, 5, out.Results[0].Product.EvaluatedGates.RequiredGates)
		require.Equal(t, 2, out.Results[0].Product.EvaluatedGates.PassedGates)
		require.Equal(t, "not_evaluated", out.Results[0].Qualification)
		policy.Quality, policy.Availability = "not_required", "not_required"
		policy.MinRate, policy.MaxRate = bound("0.03"), bound("0.05")
		policy.Revision++
		savePolicy(true)
		out = readProduct(groupID)
		require.Equal(t, service.ProfitPreviewClassRejectedProcurement, out.Results[0].Product.PriceClass)
		savePolicy(false)
		require.Equal(t, "disabled", readProduct(groupID).Results[0].Product.State)
		savePolicy(true)
		_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, accountID, groupID)
		require.NoError(t, err)
		require.Equal(t, "not_associated", readProduct(groupID).Results[0].Product.State)
		_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority) VALUES($1,$2,7)`, accountID, groupID)
		require.NoError(t, err)
		missing := run(http.MethodPost, "/preview", encode(map[string]any{"product_group_id": 99999999, "requests": []service.ProfitPreviewRequestScope{request}}))
		require.Equal(t, 503, missing.Code)
		require.Contains(t, missing.Body.String(), "PROCUREMENT_CATALOG_UNAVAILABLE")
		require.NotContains(t, missing.Body.String(), "SELECT")
		for _, table := range []string{"usage_logs", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases"} {
			var count int
			require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
			require.Zero(t, count)
		}
	})
	t.Run("current authority precise scope and unchanged manual relations", func(t *testing.T) {
		other := request
		other.Scope.ServiceTier = "priority"
		missing := request
		missing.AccountID = 99999999
		out := preview(request, other, missing)
		require.Len(t, out.Results, 3)
		require.Equal(t, "low", out.Results[0].Bucket.Code)
		require.Equal(t, "0.025", *out.Results[0].EffectiveRate)
		require.Equal(t, "manual", out.Results[0].RateSource)
		require.Equal(t, "scope_unconfirmed", out.Results[1].State)
		require.Nil(t, out.Results[1].Bucket)
		require.Equal(t, "account_unavailable", out.Results[2].State)
		var schedulable bool
		var rate, sale float64
		var priority int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT a.schedulable,a.rate_multiplier,g.rate_multiplier,ag.priority FROM accounts a JOIN account_groups ag ON ag.account_id=a.id JOIN groups g ON g.id=ag.group_id WHERE a.id=$1 AND g.id=$2`, accountID, groupID).Scan(&schedulable, &rate, &sale, &priority))
		require.False(t, schedulable, "classification grants no scheduling access")
		require.Equal(t, .025, rate)
		require.Equal(t, .15, sale)
		require.Equal(t, 7, priority)
	})
	t.Run("price change invalidates the previous scope before new classification", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `UPDATE accounts SET rate_multiplier=0.03 WHERE id=$1`, accountID)
		require.NoError(t, err)
		out := preview(request)
		require.Equal(t, "scope_unconfirmed", out.Results[0].State)
		require.Nil(t, out.Results[0].Bucket)
		attest(time.Hour)
		out = preview(request)
		require.Equal(t, "next", out.Results[0].Bucket.Code, "exclusive boundary belongs to the next bucket")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET rate_multiplier=0.025 WHERE id=$1`, accountID)
		require.NoError(t, err)
		attest(time.Hour)
	})
	t.Run("bounded 100 scope preview and malformed input", func(t *testing.T) {
		batch := make([]service.ProfitPreviewRequestScope, 100)
		for i := range batch {
			batch[i] = request
		}
		out := preview(batch...)
		require.Len(t, out.Results, 100)
		for _, body := range []string{`{"requests":[]}`, `{"requests":null}`, encode(map[string]any{"requests": append(batch, request)}), encode(map[string]any{"requests": batch, "rate": .001})} {
			response := run(http.MethodPost, "/preview", body)
			require.Equal(t, 400, response.Code, response.Body.String())
		}
	})
	t.Run("catalog and account are read from one snapshot", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=true,procurement_policy=$2::jsonb WHERE id=$1`, groupID, encode(&domain.ProcurementPolicy{Version: 2, Revision: 7, Sources: &domain.ProcurementSources{AccountIDs: []int64{accountID}}}))
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=false,procurement_policy=null WHERE id=$1`, groupID)
			require.NoError(t, err)
		})
		before, err := repo.ReadProcurementCatalog(ctx)
		require.NoError(t, err)
		lock, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = lock.Rollback() }()
		_, err = lock.ExecContext(ctx, `LOCK TABLE accounts IN ACCESS EXCLUSIVE MODE`)
		require.NoError(t, err)
		type outcome struct {
			out *service.ProcurementClassificationPreview
			err error
		}
		pending := make(chan outcome, 1)
		readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		go func() {
			out, err := repo.PreviewProcurementClassification(readCtx, &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{request}, ProductGroupID: &groupID})
			pending <- outcome{out, err}
		}()
		require.Eventually(t, func() bool {
			var count int
			err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%accounts%'`).Scan(&count)
			return err == nil && count > 0
		}, 5*time.Second, 20*time.Millisecond, "preview should wait on the live account read")
		next := before.WithRevision(before.Revision)
		next.Buckets = next.Buckets[1:]
		_, err = repo.SaveProcurementCatalog(ctx, next)
		require.NoError(t, err)
		_, err = lock.ExecContext(ctx, `UPDATE groups SET procurement_policy=$2::jsonb WHERE id=$1`, groupID, encode(&domain.ProcurementPolicy{Version: 2, Revision: 8, Sources: &domain.ProcurementSources{AccountIDs: []int64{}}}))
		require.NoError(t, err)
		_, err = lock.ExecContext(ctx, `UPDATE accounts SET rate_multiplier=0.04,schedulable=true WHERE id=$1`, accountID)
		require.NoError(t, err)
		require.NoError(t, lock.Commit())
		result := <-pending
		require.NoError(t, result.err)
		require.Equal(t, before.Revision, result.out.Catalog.Revision)
		require.Equal(t, "0.025", *result.out.Results[0].EffectiveRate)
		require.Equal(t, "low", result.out.Results[0].Bucket.Code)
		require.EqualValues(t, 7, result.out.Results[0].Product.PolicyRevision)
		require.Equal(t, "constraints_passed", result.out.Results[0].Product.State)
		require.Equal(t, "scheduling_disabled", result.out.Results[0].Product.AccountControls.Reason, "same snapshot retains the old account control")
		fresh, err := repo.PreviewProcurementClassification(ctx, &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{request}, ProductGroupID: &groupID})
		require.NoError(t, err)
		require.EqualValues(t, 8, fresh.Results[0].Product.PolicyRevision)
		require.Equal(t, "blocked", fresh.Results[0].Product.State)
		require.Equal(t, "pass", fresh.Results[0].Product.AccountControls.State, "fresh snapshot reads the released account control")
		latest := preview(request)
		require.Greater(t, latest.Catalog.Revision, before.Revision)
		require.Equal(t, "scope_unconfirmed", latest.Results[0].State, "new price must not reuse the old attestation")
	})
	t.Run("corrupt authority and canceled reads fail closed then recover", func(t *testing.T) {
		current, err := repo.ReadProcurementCatalog(ctx)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE settings SET value='{"version":99,"revision":88,"buckets":[]}' WHERE key=$1`, service.ProcurementCatalogSettingKey)
		require.NoError(t, err)
		for _, route := range []struct{ method, path, body string }{{"GET", "/catalog", ""}, {"PUT", "/catalog", encode(current)}, {"POST", "/preview", encode(map[string]any{"requests": []service.ProfitPreviewRequestScope{request}})}} {
			out := run(route.method, route.path, route.body)
			require.Equal(t, 503, out.Code, out.Body.String())
			require.NotContains(t, out.Body.String(), "SELECT")
		}
		_, err = db.ExecContext(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, service.ProcurementCatalogSettingKey, encode(current))
		require.NoError(t, err)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err = repo.ReadProcurementCatalog(canceled)
		require.Error(t, err)
		out := run("GET", "/catalog", "")
		require.Equal(t, 200, out.Code, out.Body.String())
		empty := &domain.ProcurementCatalog{Version: 1, Revision: current.Revision, Buckets: []domain.ProcurementBucket{}}
		out = run("PUT", "/catalog", encode(empty))
		require.Equal(t, 200, out.Code, out.Body.String())
		require.Contains(t, out.Body.String(), `"buckets":[]`)
		result := preview(request)
		require.Equal(t, "not_configured", result.Results[0].State)
	})
	t.Logf("isolated PostgreSQL catalog/HTTP/100 scopes/CAS/expiry binding/snapshot/failure recovery verified for account %d", accountID)
}

func TestProcurementQualityEvidenceHTTPReadOnlyAndRecovery(t *testing.T) {
	db, plan, sample := repository.ProcurementQualityTestRound(t)
	handler := admin.NewChannelHandler(service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil), nil, nil)
	router := gin.New()
	router.POST("/preview", handler.ProcurementClassificationPreview)
	command := &service.ProcurementPreviewCommand{Requests: []service.ProfitPreviewRequestScope{{AccountID: plan.AccountID, PublicModel: plan.ModelID, Scope: *sample.PelicanConfig.QualityMeasurement.Scope}}}
	before, err := db.Query(`SELECT count(*) FROM scheduled_test_results WHERE plan_id=$1`, plan.ID)
	require.NoError(t, err)
	require.True(t, before.Next())
	var samples int
	require.NoError(t, before.Scan(&samples))
	require.NoError(t, before.Close())
	preview := func() *service.ProcurementClassificationPreview {
		t.Helper()
		raw, err := json.Marshal(command)
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost, "/preview", strings.NewReader(string(raw)))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		var envelope struct {
			Data *service.ProcurementClassificationPreview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &envelope))
		require.NotNil(t, envelope.Data)
		for _, secret := range []string{"private-route-fixture", "measurement_hash", "response_text", "_quality_", "route.invalid", sample.QualityRouteEvidence.Fingerprint} {
			require.NotContains(t, recorder.Body.String(), secret)
		}
		return envelope.Data
	}
	require.Equal(t, "pass", preview().Results[0].Quality.Status)
	_, err = db.Exec(`UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	require.Equal(t, "unknown", preview().Results[0].Quality.Status)
	_, err = db.Exec(`UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	require.Equal(t, "pass", preview().Results[0].Quality.Status)
	var after int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM scheduled_test_results WHERE plan_id=$1`, plan.ID).Scan(&after))
	require.Equal(t, samples, after, "preview must never start a probe or save a generated sample")
}

func TestProcurementPolicyDraftPostgresHTTPAndSnapshot(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	repo := assertions.Type[service.ProcurementCatalogRepository](t, repository.NewChannelRepository(db))
	var productID, sourceID, accountID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled) VALUES('draft product','openai',.15,true) RETURNING id`).Scan(&productID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('draft approved source','openai') RETURNING id`).Scan(&sourceID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,schedulable,rate_multiplier,group_rate_multiplier,credentials) VALUES('draft supply','openai','apikey','active',true,.025,1,'{"base_url":"https://draft.invalid","api_key":"draft-local-secret","model_mapping":{"public-model":"wire-model"}}') RETURNING id`).Scan(&accountID))
	_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, sourceID)
	require.NoError(t, err)
	encode := func(v any) string { t.Helper(); b, err := json.Marshal(v); require.NoError(t, err); return string(b) }
	saved := &domain.ProcurementPolicy{Version: 6, Revision: 3, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", SourceGroupIDs: []int64{sourceID}}
	_, err = db.ExecContext(ctx, `UPDATE groups SET procurement_policy=$2 WHERE id=$1`, productID, encode(saved))
	require.NoError(t, err)
	_, err = repo.SaveProcurementCatalog(ctx, &domain.ProcurementCatalog{Version: 1, Buckets: []domain.ProcurementBucket{}})
	require.NoError(t, err)
	management := service.NewAdminService(&config.Config{}, nil, repository.NewAdminGroupRepository(client, db), repository.NewAdminAccountRepository(client, db, nil), nil, nil, nil, nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	_, err = management.UpdateAccount(ctx, accountID, &service.UpdateAccountInput{ManualRateApplicability: json.RawMessage(encode(map[string]any{
		"source_version": "draft-fixture-v1", "reason": "local contract", "expires_at": time.Now().UTC().Add(time.Hour), "confirm_current_binding": true, "expected_revision": "",
		"entries": []any{map[string]any{"model": "wire-model", "protocol": "responses_http", "service_tier": "unspecified", "reasoning_effort": "unspecified", "context": "all", "group_rate_applies": true}},
	}))})
	require.NoError(t, err)
	h := admin.NewChannelHandler(service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil), nil, nil)
	router := gin.New()
	users := repository.NewUserRepository(client, db)
	auth := service.NewAuthService(client, users, nil, nil, &config.Config{JWT: config.JWTConfig{Secret: "draft-policy-local-fixture", ExpireHour: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
	protected := router.Group("/api/v1/admin")
	protected.Use(gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, service.NewUserService(users, nil, nil, nil), nil, nil)))
	protected.Use((&admin.AccountHandler{}).AuthorizeObserver)
	protected.POST("/preview", h.ProcurementClassificationPreview)
	tokens := map[string]string{}
	for _, role := range []string{"admin", "user", "observer"} {
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,'fixture',$2) RETURNING id`, "draft-"+role+"@test.invalid", role).Scan(&id))
		user, err := users.GetByID(ctx, id)
		require.NoError(t, err)
		tokens[role], err = auth.GenerateToken(ctx, user)
		require.NoError(t, err)
	}
	footprint := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, table := range []string{"accounts", "account_groups", "groups", "quality_rule_presets", "scheduled_test_plans", "scheduled_test_results", "usage_logs", "settings", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "scheduler_outbox"} {
			var value string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT md5(COALESCE(string_agg(r::text,'|' ORDER BY r::text),'')) FROM (SELECT row_to_json(t) r FROM `+table+` t) s`).Scan(&value))
			out[table] = value
		}
		return out
	}
	draft := saved.Clone()
	draft.Version = 7
	draft.Quality = "current_answer"
	draft.Availability = "current_state"
	draft.EvidenceTemplate = &domain.ProcurementEvidenceTemplate{Version: 1, Code: "answer_availability"}
	command := &service.ProcurementPreviewCommand{ProductGroupID: &productID, EvaluateCandidate: true, PolicyDraft: draft, Requests: []service.ProfitPreviewRequestScope{{AccountID: accountID, PublicModel: "public-model", Scope: service.AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "wire-model", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}}}
	call := func(role string, input any, code int) *service.ProcurementClassificationPreview {
		t.Helper()
		before := footprint()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/admin/preview", strings.NewReader(encode(input)))
		req.Header.Set("Content-Type", "application/json")
		if token := tokens[role]; token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		router.ServeHTTP(w, req)
		require.Equal(t, code, w.Code, w.Body.String())
		require.Equal(t, before, footprint(), "every draft preview, conflict and denial is read-only")
		for _, private := range []string{"draft-local-secret", "draft.invalid", "password_hash", "credentials"} {
			require.NotContains(t, w.Body.String(), private)
		}
		if code != 200 {
			return nil
		}
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		var out struct {
			Data service.ProcurementClassificationPreview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return &out.Data
	}
	t.Run("saved green never stands in for a stricter unsaved draft", func(t *testing.T) {
		original := *command
		original.PolicyDraft = nil
		actual := call("admin", &original, 200)
		require.Nil(t, actual.PolicyDraft)
		require.Equal(t, "unknown", actual.Results[0].Product.EvaluatedGates.State)
		require.Equal(t, "component_price_unavailable", actual.Results[0].Product.EvaluatedGates.Reason)
		require.Equal(t, "pass", actual.Results[0].Product.EvaluatedGates.Gates[0].State)
		out := call("admin", command, 200)
		require.NotNil(t, out.PolicyDraft)
		require.EqualValues(t, 3, out.PolicyDraft.BasedOnRevision)
		require.EqualValues(t, 4, out.PolicyDraft.Policy.Revision)
		require.Equal(t, "saved_product", out.PolicyDraft.OtherSettings)
		require.True(t, out.PolicyDraft.ProfitControlEnabled)
		require.EqualValues(t, 4, out.Results[0].Product.PolicyRevision)
		require.Equal(t, "unknown", out.Results[0].Product.EvaluatedGates.State)
		require.Equal(t, 5, out.Results[0].Product.EvaluatedGates.RequiredGates)
		require.Equal(t, "not_evaluated", out.Results[0].Qualification)
		require.EqualValues(t, 3, command.PolicyDraft.Revision)
		require.Equal(t, "not_required", saved.Quality)
	})
	t.Run("strict permissions, validation, CAS and recovery", func(t *testing.T) {
		for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
			call(role, command, code)
		}
		for _, scope := range []context.Context{service.WithObserverScope(ctx, []int64{}), service.WithObserverScope(ctx, []int64{productID, sourceID})} {
			_, err := repo.PreviewProcurementClassification(scope, command)
			require.ErrorIs(t, err, service.ErrObserverScope)
		}
		stale := *command
		stale.PolicyDraft = draft.WithRevision(2)
		call("admin", &stale, 409)
		invalid := *command
		invalid.PolicyDraft = draft.Clone()
		invalid.PolicyDraft.Quality = "not_required"
		call("admin", &invalid, 400)
		invalid = *command
		invalid.EvaluateCandidate = false
		call("admin", &invalid, 400)
		unknown := *command
		unknown.PolicyDraft = draft.Clone()
		unknown.PolicyDraft.SourceGroupIDs = []int64{sourceID + 100000}
		out := call("admin", &unknown, 200)
		require.Equal(t, "unknown", out.Results[0].Product.Candidate.SourceState)
		require.NotEqual(t, "pass", out.Results[0].Product.EvaluatedGates.State)
		call("admin", command, 200)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err := repo.PreviewProcurementClassification(canceled, command)
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("profit draft matches native save without changing the saved product", func(t *testing.T) {
		combined := *command
		combined.PolicyDraft = saved.Clone()
		combined.ProfitDraft = &service.ProcurementProfitDraft{Version: 1, Platform: "openai", RateMultiplier: .02, ProfitControlEnabled: true, ProfitMinMargin: .1, ProfitSafetyBuffer: .05}
		out := call("admin", &combined, 200)
		require.Equal(t, 2, out.PolicyDraft.Version)
		require.Equal(t, "saved_except_profit", out.PolicyDraft.OtherSettings)
		require.Equal(t, combined.ProfitDraft, out.PolicyDraft.ProfitDraft)
		require.InDelta(t, .02, out.Results[0].Product.DefaultD, 1e-12)
		require.Equal(t, "blocked", out.Results[0].Product.State)
		require.Equal(t, "fail", out.Results[0].Product.EvaluatedGates.State)
		original := combined
		original.ProfitDraft = nil
		require.Equal(t, "constraints_passed", call("admin", &original, 200).Results[0].Product.State)
		for role, code := range map[string]int{"": 401, "user": 403, "observer": 403} {
			call(role, &combined, code)
		}
		for _, mutate := range []func(*service.ProcurementPreviewCommand){
			func(c *service.ProcurementPreviewCommand) { c.PolicyDraft = saved.WithRevision(2) },
			func(c *service.ProcurementPreviewCommand) { c.ProfitDraft.Platform = "gemini" },
			func(c *service.ProcurementPreviewCommand) { c.ProfitDraft.RateMultiplier = 0 },
		} {
			bad := combined
			profit := *combined.ProfitDraft
			bad.ProfitDraft = &profit
			mutate(&bad)
			code := 400
			if bad.PolicyDraft.Revision != saved.Revision {
				code = 409
			}
			call("admin", &bad, code)
		}
		// A separate native product proves persistence parity without touching
		// the original preview fixture's revision or account relations.
		var nativeID int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled,procurement_policy) VALUES('native profit parity','openai',.15,true,$1) RETURNING id`, encode(saved)).Scan(&nativeID))
		rate, enabled, margin, buffer := .02, true, .1, .05
		_, err := management.UpdateGroup(ctx, nativeID, &service.UpdateGroupInput{RateMultiplier: &rate, ProfitControlEnabled: &enabled, ProfitMinMargin: &margin, ProfitSafetyBuffer: &buffer, ProcurementPolicy: json.RawMessage(encode(saved))})
		require.NoError(t, err)
		native := combined
		native.ProductGroupID = &nativeID
		native.PolicyDraft, native.ProfitDraft = nil, nil
		persisted := call("admin", &native, 200)
		require.Equal(t, out.Results[0].Product.DefaultD, persisted.Results[0].Product.DefaultD)
		require.Equal(t, out.Results[0].Product.Threshold, persisted.Results[0].Product.Threshold)
		require.Equal(t, out.Results[0].Product.State, persisted.Results[0].Product.State)
		require.Equal(t, out.Results[0].Product.EvaluatedGates.State, persisted.Results[0].Product.EvaluatedGates.State)
	})
	t.Run("draft switch is explicit and unsupported saved platform is never simulated", func(t *testing.T) {
		combined := *command
		combined.ProfitDraft = &service.ProcurementProfitDraft{Version: 1, Platform: "openai", RateMultiplier: .15, ProfitControlEnabled: false, ProfitMinMargin: -1, ProfitSafetyBuffer: 2}
		out := call("admin", &combined, 200)
		require.False(t, out.PolicyDraft.ProfitControlEnabled)
		require.Zero(t, out.PolicyDraft.ProfitDraft.ProfitMinMargin)
		require.Zero(t, out.PolicyDraft.ProfitDraft.ProfitSafetyBuffer)
		require.Equal(t, "disabled", out.Results[0].Product.State)
		require.False(t, combined.ProfitDraft.ProfitControlEnabled)
		require.EqualValues(t, -1, combined.ProfitDraft.ProfitMinMargin, "native normalization must not mutate the command")
	})
	t.Run("saved switch and request scope remain authoritative", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=false WHERE id=$1`, productID)
		require.NoError(t, err)
		out := call("admin", command, 200)
		require.False(t, out.PolicyDraft.ProfitControlEnabled)
		require.Equal(t, "disabled", out.Results[0].Product.State)
		_, err = db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=true WHERE id=$1`, productID)
		require.NoError(t, err)
		other := *command
		other.Requests = append([]service.ProfitPreviewRequestScope{}, command.Requests...)
		other.Requests[0].Scope.Model = "different-model"
		out = call("admin", &other, 200)
		require.NotEqual(t, "pass", out.Results[0].Product.EvaluatedGates.State)
	})
	t.Run("one snapshot retains its base and the next read rejects a changed revision", func(t *testing.T) {
		combined := *command
		combined.ProfitDraft = &service.ProcurementProfitDraft{Version: 1, Platform: "openai", RateMultiplier: .1, ProfitControlEnabled: true}
		lock, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = lock.Rollback() }()
		_, err = lock.ExecContext(ctx, `LOCK TABLE scheduled_test_plans IN ACCESS EXCLUSIVE MODE`)
		require.NoError(t, err)
		type result struct {
			out *service.ProcurementClassificationPreview
			err error
		}
		done := make(chan result, 1)
		previewCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		go func() {
			out, err := repo.PreviewProcurementClassification(previewCtx, &combined)
			done <- result{out, err}
		}()
		deadline := time.Now().Add(3 * time.Second)
		blocked := false
		for time.Now().Before(deadline) {
			var n int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE pid<>pg_backend_pid() AND datname=current_database() AND wait_event_type='Lock' AND query ILIKE '%scheduled_test_plans%'`).Scan(&n))
			if n > 0 {
				blocked = true
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		require.True(t, blocked, "the preview must reach its post-product evidence read")
		_, err = db.ExecContext(ctx, `UPDATE groups SET procurement_policy=$2, rate_multiplier=.01 WHERE id=$1`, productID, encode(saved.WithRevision(4)))
		require.NoError(t, err)
		require.NoError(t, lock.Rollback())
		read := <-done
		require.NoError(t, read.err)
		require.EqualValues(t, 3, read.out.PolicyDraft.BasedOnRevision)
		require.Equal(t, 2, read.out.PolicyDraft.Version)
		require.InDelta(t, .1, read.out.Results[0].Product.DefaultD, 1e-12)
		call("admin", command, 409)
		fresh := *command
		fresh.PolicyDraft = draft.WithRevision(4)
		out := call("admin", &fresh, 200)
		require.EqualValues(t, 5, out.PolicyDraft.Policy.Revision)
	})
}

func TestProcurementQualificationPostgresHTTPReadOnly(t *testing.T) {
	ctx := t.Context()
	var err error
	db, client, command, channelService, sends, fingerprintPlanID := repository.ProcurementQualificationTestFixture(t)
	stamp := func() string {
		t.Helper()
		var value string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT concat_ws('|',
 (SELECT ctid::text||xmin::text FROM accounts WHERE id=$1),
 (SELECT ctid::text||xmin::text FROM groups WHERE id=$2),
 (SELECT count(*) FROM account_groups WHERE account_id=$1),
 (SELECT string_agg(id::text||ctid::text||xmin::text,',' ORDER BY id) FROM scheduled_test_plans WHERE account_id=$1),
 (SELECT count(*) FROM scheduled_test_results WHERE plan_id IN (SELECT id FROM scheduled_test_plans WHERE account_id=$1)),
 (SELECT count(*) FROM usage_logs WHERE account_id=$1))`, command.Requests[0].AccountID, *command.ProductGroupID).Scan(&value))
		return value
	}
	router := gin.New()
	users := repository.NewUserRepository(client, db)
	auth := service.NewAuthService(client, users, nil, nil, &config.Config{JWT: config.JWTConfig{Secret: "qualification-local-fixture", ExpireHour: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
	router.Use(gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, service.NewUserService(users, nil, nil, nil), nil, nil)))
	router.Use((&admin.AccountHandler{}).AuthorizeObserver)
	router.POST("/preview", admin.NewChannelHandler(channelService, nil, nil).ProcurementClassificationPreview)
	var adminToken string
	for role, code := range map[string]int{"": 401, "user": 403, "observer": 403, "admin": 400} {
		var token string
		if role != "" {
			var id int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,'fixture',$2) RETURNING id`, "qualification-"+role+"@test.invalid", role).Scan(&id))
			t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
			user, err := users.GetByID(ctx, id)
			require.NoError(t, err)
			token, err = auth.GenerateToken(ctx, user)
			require.NoError(t, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/preview", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, code, w.Code)
		if role == "admin" {
			adminToken = token
		}
	}
	read := func(want string) service.ProcurementScopeClassification {
		t.Helper()
		before := stamp()
		raw, err := json.Marshal(command)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/preview", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		var out struct {
			Data service.ProcurementClassificationPreview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Len(t, out.Data.Results, 1)
		row := out.Data.Results[0]
		require.Equal(t, want, row.Qualification, w.Body.String())
		if want == "not_evaluated" {
			require.Nil(t, row.QualificationEvidence)
		} else {
			require.NotNil(t, row.QualificationEvidence)
			require.False(t, row.QualificationEvidence.Dispatchable)
			require.Equal(t, "unknown", row.QualificationEvidence.ModelIdentity)
		}
		require.EqualValues(t, 3, sends.Load(), "reading eligibility must never invoke the supplier")
		require.Equal(t, before, stamp(), "reading qualification must leave configuration, members, monitoring and billing unchanged")
		return row
	}
	row := read("qualified")
	require.Equal(t, row.Product.EvaluatedGates.ValidUntil, row.QualificationEvidence.ValidUntil)
	if path := os.Getenv("SUB2API_TEST_QUALIFICATION_PREVIEW"); path != "" {
		raw, err := json.Marshal(row)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, command.Requests[0].AccountID)
	require.NoError(t, err)
	read("blocked")
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, command.Requests[0].AccountID)
	require.NoError(t, err)
	read("qualified")
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, fingerprintPlanID)
	require.NoError(t, err)
	read("pending")
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, fingerprintPlanID)
	require.NoError(t, err)
	read("qualified")
	command.SourceMapping.Revision++
	read("pending")
	command.SourceMapping.Revision--
	read("qualified")
	command.Requests[0].PublicModel = "fixture-model"
	read("pending")
	command.Requests[0].PublicModel = command.Requests[0].Scope.Model
	read("qualified")
	// Verified pool evidence is per model, not a seat.
	{
		id := command.Requests[0].AccountID
		poolID := bindQualificationPool(t, db, id)
		pooled := read("qualified")
		require.Equal(t, poolID, pooled.QualificationEvidence.ReviewedPoolID)
		require.Equal(t, 9, pooled.Product.EvaluatedGates.PassedGates)
		require.Equal(t, pooled.Product.EvaluatedGates.ValidUntil, pooled.QualificationEvidence.ValidUntil)
		original := command.Requests[0]
		command.Requests[0].Scope.Model, command.Requests[0].PublicModel = "gpt-6-sol", "gpt-6-sol"
		require.Equal(t, "model_scope_not_declared", read("blocked").SourceObservation.Reason)
		// Declare a second model on the same supplier group, but do not give it
		// the first model's fingerprint, availability, price coverage or cache.
		_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe,data,rate_applicability,entries,1}',
 (extra#>'{upstream_billing_probe,data,rate_applicability,entries,0}')||'{"model":"gpt-6-sol"}'::jsonb) WHERE id=$1`, id)
		require.NoError(t, err)
		other := read("pending")
		require.Equal(t, poolID, other.QualificationEvidence.ReviewedPoolID)
		require.Contains(t, other.QualificationEvidence.UnmetGates, "model_behavior")
		require.Contains(t, other.QualificationEvidence.UnmetGates, "cache")
		command.Requests[0] = original
		read("qualified")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET rate_limit_reset_at=now()+interval '5 minutes' WHERE id=$1`, id)
		require.NoError(t, err)
		require.Equal(t, "account_rate_limited", read("blocked").Product.AccountControls.Reason)
		_, err = db.ExecContext(ctx, `UPDATE accounts SET rate_limit_reset_at=NULL WHERE id=$1`, id)
		require.NoError(t, err)
		read("qualified")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_pool_concurrency}','2.0') WHERE id=$1`, id)
		require.NoError(t, err)
		require.Zero(t, read("blocked").QualificationEvidence.ReviewedPoolID)
		_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_pool_concurrency}','2') WHERE id=$1`, id)
		require.NoError(t, err)
		read("qualified")
		_, err = db.ExecContext(ctx, `UPDATE upstream_pools SET config=jsonb_set(config,'{lines}',(config->'lines')||(config->'lines')) WHERE id=$1`, poolID)
		require.NoError(t, err)
		require.Equal(t, "shared_capacity_unavailable", read("blocked").Product.AccountControls.Reason)
		var used int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT primary_used FROM regional_slot_budgets WHERE kind='upstream_pool' AND resource_id=$1`, poolID).Scan(&used))
		require.Equal(t, 2, used)
		_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=(extra-'upstream_pool_id'-'upstream_pool_concurrency')#-'{upstream_billing_probe,data,rate_applicability,entries,1}' WHERE id=$1`, id)
		require.NoError(t, err)
	}
	// A writer during price loading affects only the next read, never the
	// already frozen evidence/product authority of this projection.
	repo := assertions.Type[service.ProcurementCatalogRepository](t, repository.NewChannelRepository(db))
	frozen, readErr := repo.PreviewProcurementClassification(ctx, command, func(ctx context.Context, in service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
		_, err := db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, in.Account.ID)
		require.NoError(t, err)
		return channelService.ProcurementComponentPrice(ctx, in)
	})
	require.NoError(t, readErr)
	require.Equal(t, "qualified", frozen.Results[0].Qualification)
	read("blocked")
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, command.Requests[0].AccountID)
	require.NoError(t, err)
	read("qualified")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, readErr = repo.PreviewProcurementClassification(canceled, command, channelService.ProcurementComponentPrice)
	require.Error(t, readErr)
	read("qualified")
	_, err = db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=false WHERE id=$1`, *command.ProductGroupID)
	require.NoError(t, err)
	read("not_evaluated")
	_, err = db.ExecContext(ctx, `UPDATE groups SET profit_control_enabled=true WHERE id=$1`, *command.ProductGroupID)
	require.NoError(t, err)
	read("qualified")
	var members int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups WHERE group_id=$1`, *command.ProductGroupID).Scan(&members))
	require.Zero(t, members, "qualification does not create product members")
}

func bindQualificationPool(t *testing.T, db *sql.DB, id int64) int64 {
	t.Helper()
	ctx := t.Context()
	const poolID int64 = 9007199254740993
	_, err := db.ExecContext(ctx, `INSERT INTO upstream_pools(id,name,config) VALUES($1,'qualification pool',
 jsonb_build_object('concurrency',2,'lines',jsonb_build_array(jsonb_build_object('account_id',$2::bigint))))`, poolID, id)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM regional_slot_budgets WHERE kind='upstream_pool' AND resource_id=$1`, poolID)
		_, _ = db.ExecContext(context.Background(), `DELETE FROM upstream_pools WHERE id=$1`, poolID)
	})
	_, err = db.ExecContext(ctx, `INSERT INTO regional_slot_budgets(kind,resource_id,primary_used) VALUES('upstream_pool',$1,2)`, poolID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=extra||jsonb_build_object('upstream_pool_id',$2::bigint,'upstream_pool_concurrency',2) WHERE id=$1`, id, poolID)
	require.NoError(t, err)
	return poolID
}

func TestProcurementPoolPreviewCannotAuthorizeMembership(t *testing.T) {
	f := newAutomaticMembershipFixture(t)
	ctx := t.Context()
	poolID := bindQualificationPool(t, f.db, f.account)
	catalog := assertions.Type[service.ProcurementCatalogRepository](t, repository.NewChannelRepository(f.db))
	// A direct read passes before AND after the existing membership is withdrawn.
	// Neither the saved review nor a later maintenance tick may consume it.
	for _, expected := range []int{1, 0} {
		preview, err := catalog.PreviewProcurementClassification(ctx, f.command, f.channels.ProcurementComponentPrice)
		require.NoError(t, err)
		require.Len(t, preview.Results, 1)
		require.Equal(t, "qualified", preview.Results[0].Qualification)
		require.Equal(t, poolID, preview.Results[0].QualificationEvidence.ReviewedPoolID)
		require.EqualValues(t, expected, f.state(t).CurrentOwned)
		saved, err := f.repo.PreviewProcurementManagement(ctx, f.group, nil, service.ProcurementManagementEvidence{ReviewSaved: true, Pricing: f.channels.ProcurementComponentPrice})
		require.NoError(t, err)
		require.Len(t, saved.Reconciliation.Changes, 1)
		checks := saved.Reconciliation.Changes[0].Checks
		require.Len(t, checks, 1)
		require.Equal(t, "blocked", checks[0].Review.Qualification)
		require.Zero(t, checks[0].Review.QualificationEvidence.ReviewedPoolID)
		require.Equal(t, "shared_capacity_unavailable", checks[0].Review.Product.AccountControls.Reason)
		require.NoError(t, f.channels.ReconcileProcurementMemberships(ctx))
		require.Zero(t, f.state(t).CurrentOwned)
		require.EqualValues(t, 3, f.sends.Load())
	}
}
