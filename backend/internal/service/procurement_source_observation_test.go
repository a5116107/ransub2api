package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestProcurementCacheSourceMessagesSpeedScope(t *testing.T) {
	for _, speed := range []string{"", "standard", "fast"} {
		t.Run(speed, func(t *testing.T) {
			account := &Account{ID: 7, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public": "claude-sonnet-4-6"}}}
			scope := AvailabilityRequestScope{Version: availabilityRequestScopeVersion, Protocol: "messages_http", Model: "claude-sonnet-4-6", Stream: true, Capability: "text", ServiceTier: "standard_only", ReasoningEffort: "unspecified", ThinkingMode: "disabled", ProtocolOptions: strings.Repeat("a", 64), Speed: speed}
			if speed != "" {
				scope.Version = availabilityMessagesSpeedScopeVersion
			}
			run := &UpstreamCacheProbeRun{AccountID: 7, Settings: UpstreamCacheProbeInput{Model: "public", Speed: speed}, Rounds: []UpstreamCacheProbeRound{{Scope: &scope}}}
			request := ProfitPreviewRequestScope{AccountID: 7, PublicModel: "public", Scope: scope}
			request.Scope.Model = "public"
			require.Equal(t, "matching", ProcurementCacheProbeScopeStatus(run, account, request))
			for _, otherSpeed := range []string{"", "standard", "fast"} {
				if otherSpeed == speed {
					continue
				}
				other := request
				other.Scope.Speed = otherSpeed
				other.Scope.Version = availabilityRequestScopeVersion
				if otherSpeed != "" {
					other.Scope.Version = availabilityMessagesSpeedScopeVersion
				}
				require.Equal(t, "different", ProcurementCacheProbeScopeStatus(run, account, other))
			}
			for _, variant := range []string{"version-speed", "unknown-speed", "protocol", "options", "thinking", "capability"} {
				t.Run(variant, func(t *testing.T) {
					bad := scope
					switch variant {
					case "version-speed":
						bad.Version = availabilityMessagesSpeedScopeVersion
						if speed != "" {
							bad.Version = availabilityRequestScopeVersion
						}
					case "unknown-speed":
						bad.Speed = "unknown"
					case "protocol":
						bad.Protocol = "responses_http"
					case "options":
						bad.ProtocolOptions = ""
					case "thinking":
						bad.ThinkingBudget = 2048
					case "capability":
						bad.Capability = "client_function"
					}
					// Matching malformed metadata is still not a known scope.
					badRequest := request
					badRequest.Scope = bad
					badRequest.Scope.Model = request.PublicModel
					badRun := *run
					badRun.Rounds = []UpstreamCacheProbeRound{{Scope: &bad}}
					require.Equal(t, "unknown", ProcurementCacheProbeScopeStatus(&badRun, account, badRequest))
				})
			}
			scope.Version = 7
			require.Equal(t, "unknown", ProcurementCacheProbeScopeStatus(run, account, request))
		})
	}
}

func TestProcurementSourceTrafficUsesNativeRequestMetadata(t *testing.T) {
	a := &Account{ID: 9, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key", "model_mapping": map[string]any{"public-model": "wire-model"}}}
	scope := AvailabilityRequestScope{Version: 4, Model: "public-model", Protocol: "responses_http", Capability: "text", Stream: true,
		ServiceTier: "priority", ReasoningEffort: "high", ReasoningSummary: "auto", IncludeEncryptedContent: true, TextVerbosity: "low"}
	before, err := json.Marshal(scope)
	require.NoError(t, err)
	got := ProcurementSourceTrafficRequest(a, scope)
	require.NotNil(t, got)
	require.Equal(t, "wire-model", got.Model)
	require.Equal(t, "http_transport_body", got.Source)
	require.Equal(t, "responses", got.Protocol)
	require.Equal(t, 3, got.Version)
	require.Equal(t, "requested", got.EncryptedContent)
	require.Equal(t, "auto", got.ReasoningSummary)
	require.Equal(t, "low", got.TextVerbosity)
	after, err := json.Marshal(scope)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after))
	scope.Protocol = "responses_ws_v2"
	require.Equal(t, "websocket_generation_payload", ProcurementSourceTrafficRequest(a, scope).Source)
	scope.Protocol, scope.ReasoningSummary, scope.IncludeEncryptedContent, scope.TextVerbosity, scope.Version = "chat_http", "", false, "", 2
	require.Equal(t, "chat_completions", ProcurementSourceTrafficRequest(a, scope).Protocol)
	scope.Protocol, scope.Capability, scope.Version = "responses_http", "client_function", 5
	functions := ProcurementSourceTrafficRequest(a, scope)
	require.NotNil(t, functions)
	require.Equal(t, "client_function", functions.Capability)
	require.Equal(t, 3, functions.Version)
	scope.Protocol, scope.Capability, scope.Version = "chat_http", "text", 2
	for _, mode := range []string{"parent", "connection", "missing-key", "other-platform", "unknown-scope", "missing-proxy"} {
		copy := *a
		copy.Credentials = map[string]any{"api_key": "fixture-key"}
		bad := scope
		switch mode {
		case "parent":
			parent := int64(1)
			copy.ParentAccountID = &parent
		case "connection":
			copy.AuthConnectionID = "managed"
		case "missing-key":
			delete(copy.Credentials, "api_key")
		case "other-platform":
			copy.Platform = PlatformGemini
		case "unknown-scope":
			bad.Protocol = "future"
		case "missing-proxy":
			id := int64(1)
			copy.ProxyID = &id
		}
		require.Nil(t, ProcurementSourceTrafficRequest(&copy, bad), mode)
	}
}

func sourceObservationFixture(t *testing.T) (*ProcurementSourceMapping, ProcurementSourceObservationSelection, ProfitPreviewRequestScope, time.Time) {
	t.Helper()
	row, account, binding, at := procurementEvidenceFixture(t)
	row.Revision, row.SourceGroupRevision, row.SiteRevision, row.LocalGroupID = 2, 3, 4, 43
	row.Evidence = BuildProcurementSourceEvidence(&row, account, binding, at)
	selection := ProcurementSourceObservationSelection{ID: row.ID, Revision: row.Revision, GroupRevision: row.SourceGroupRevision, SiteRevision: row.SiteRevision}
	request := ProfitPreviewRequestScope{AccountID: row.AccountID, PublicModel: "gpt-fixture", Scope: AvailabilityRequestScope{Version: 2, Model: "gpt-fixture", Protocol: "responses_http", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text", Stream: true}}
	return &row, selection, request, at
}

func TestProcurementSourceObservationCommandRejectsAmbiguousOrMixedSelection(t *testing.T) {
	row, selection, request, _ := sourceObservationFixture(t)
	raw, err := json.Marshal(map[string]any{"requests": []ProfitPreviewRequestScope{request}, "source_mapping": selection})
	require.NoError(t, err)
	parsed, err := ParseProcurementPreviewCommand(raw)
	require.NoError(t, err)
	require.Equal(t, selection, *parsed.SourceMapping)
	for _, bad := range []string{
		strings.Replace(string(raw), `"revision":2`, `"revision":null`, 1),
		strings.Replace(string(raw), `"revision":2`, `"revision":2,"revision":2`, 1),
		strings.Replace(string(raw), `"revision":2`, `"Revision":2`, 1),
		strings.Replace(string(raw), `"revision":2`, `"revision":0`, 1),
		strings.Replace(string(raw), `"revision":2`, `"revision":9007199254740992`, 1),
		strings.Replace(string(raw), `"group_revision":3`, `"group_revision":3.1`, 1),
		strings.Replace(string(raw), `"site_revision":4`, `"site_revision":"4"`, 1),
		strings.Replace(string(raw), `"source_mapping":{`, `"source_mapping":{"extra":1,`, 1),
		strings.Replace(string(raw), `"source_mapping":{`, `"source_mapping":null,"ignored":{`, 1),
		strings.TrimSuffix(string(raw), "}") + `,"product_group_id":7}`,
		strings.TrimSuffix(string(raw), "}") + `,"evaluate_candidate":true}`,
	} {
		_, err := ParseProcurementPreviewCommand([]byte(bad))
		require.Error(t, err, bad)
	}
	_, err = ParseProcurementPreviewCommand(mustJSONForEvidence(t, map[string]any{"requests": []ProfitPreviewRequestScope{request, request}, "source_mapping": selection}))
	require.Error(t, err)
	require.EqualValues(t, row.ID, selection.ID)
}

func TestProcurementSourceProductSelection(t *testing.T) {
	_, selection, request, _ := sourceObservationFixture(t)
	command := map[string]any{"requests": []ProfitPreviewRequestScope{request}, "source_mapping": selection, "product_group_id": 42, "evaluate_candidate": true}
	parsed, err := ParseProcurementPreviewCommand(mustJSONForEvidence(t, command))
	require.NoError(t, err, "the same source and product must be checked in the original snapshot")
	require.EqualValues(t, 42, *parsed.ProductGroupID)
	require.Equal(t, selection, *parsed.SourceMapping)
	for _, change := range []func(map[string]any){
		func(c map[string]any) { c["evaluate_candidate"] = false },
		func(c map[string]any) { delete(c, "evaluate_candidate") },
		func(c map[string]any) { delete(c, "product_group_id") },
		func(c map[string]any) { c["sale_user_id"] = 17 },
		func(c map[string]any) {
			c["policy_draft"] = map[string]any{"version": 1, "revision": 0, "min_rate": nil, "max_rate": nil}
		},
		func(c map[string]any) {
			c["profit_draft"] = map[string]any{"version": 1, "platform": "openai", "rate_multiplier": 1, "profit_control_enabled": true, "profit_min_margin": 0.1, "profit_safety_buffer": 0}
		},
		func(c map[string]any) { c["requests"] = []ProfitPreviewRequestScope{request, request} },
	} {
		other := map[string]any{}
		for k, v := range command {
			other[k] = v
		}
		change(other)
		_, err := ParseProcurementPreviewCommand(mustJSONForEvidence(t, other))
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid)
	}
}

func TestProcurementRegisteredSourceProductGates(t *testing.T) {
	for _, name := range []string{"current", "other approved group", "empty approved groups", "no explicit groups", "missing inventory", "wrong product", "old policy", "missing account", "other platform", "mapping changed", "paused", "expired", "model mismatch", "price failed", "account paused", "missing registration", "missing approval", "expired summary", "old product"} {
		t.Run(name, func(t *testing.T) {
			row, selection, request, at := sourceObservationFixture(t)
			group := &Group{ID: 42, Platform: row.Platform,
				ProcurementPolicy:  &ProcurementPolicy{Version: 6, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", SourceGroupIDs: []int64{row.LocalGroupID}},
				ProcurementSources: &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: 42, PolicyRevision: 1, GroupIDs: []int64{row.LocalGroupID}, AccountIDs: []int64{row.AccountID}}}
			until := at.Add(ProcurementPreviewTTL)
			product := &ProcurementProductPreview{Version: 3, State: "constraints_passed", PriceClass: ProfitPreviewClassAdmitted, PriceValidUntil: &until,
				AccountControls: procurementAccountControlsAt(&Account{ID: row.AccountID, Status: StatusActive, Schedulable: true}, row.AccountID, at)}
			want, approval := "pass", "pass"
			switch name {
			case "other approved group":
				group.ProcurementPolicy.SourceGroupIDs, group.ProcurementSources.GroupIDs = []int64{row.LocalGroupID + 1}, []int64{row.LocalGroupID + 1}
				want, approval = "fail", "fail"
			case "empty approved groups":
				group.ProcurementPolicy.SourceGroupIDs, group.ProcurementSources.GroupIDs = []int64{}, []int64{}
				want, approval = "fail", "fail"
			case "no explicit groups":
				group.ProcurementPolicy.SourceGroupIDs = nil
				want, approval = "unknown", "unknown"
			case "missing inventory":
				group.ProcurementSources = nil
				want, approval = "unknown", "unknown"
			case "wrong product":
				group.ProcurementSources.ProductGroupID++
				want, approval = "unknown", "unknown"
			case "old policy":
				group.ProcurementSources.PolicyRevision++
				want, approval = "unknown", "unknown"
			case "missing account":
				group.ProcurementSources.AccountIDs = []int64{}
				want, approval = "fail", "fail"
			case "other platform":
				group.Platform = PlatformGemini
				want, approval = "fail", "fail"
			case "mapping changed":
				selection.Revision++
				want = "unknown"
			case "paused":
				row.Enabled = false
				want = "fail"
			case "expired":
				row.Evidence.Selection.ExpiresAt = &at
				want = "unknown"
			case "model mismatch":
				request.Scope.Capability, request.Scope.Version = "client_function", 5
				want = "unknown"
			case "price failed":
				product.State, product.PriceClass, want = "blocked", ProfitPreviewClassRejectedThreshold, "fail"
			case "account paused":
				product.AccountControls = procurementAccountControlsAt(&Account{ID: row.AccountID, Status: StatusActive}, row.AccountID, at)
				want = "fail"
			case "missing registration", "missing approval", "expired summary":
				want = "unknown"
			case "old product":
				product.Version = 2
			}
			product.SourceObservation = AssessProcurementSourceObservation(row, selection, request, at)
			product.SourceApproval = AssessProcurementSourceGroupApproval(group, row)
			require.Equal(t, approval, product.SourceApproval.State)
			if name == "missing registration" {
				product.SourceObservation = nil
			}
			if name == "missing approval" {
				product.SourceApproval = nil
			}
			if name == "expired summary" {
				at = until
			}
			product.AssessEvidence(group.ProcurementPolicy, nil, nil, nil, at)
			out := product.EvaluatedGates
			require.Equal(t, want, out.State)
			if name == "old product" {
				require.Equal(t, 4, out.Version)
				require.Len(t, out.Gates, 2)
				return
			}
			require.Equal(t, 6, out.Version)
			require.Len(t, out.Gates, 4)
			require.Equal(t, "source_registration", out.Gates[2].Key)
			require.Equal(t, "source_group", out.Gates[3].Key)
			if name == "current" {
				require.Equal(t, 4, out.PassedGates)
				require.Equal(t, until, *out.ValidUntil)
			}
		})
	}
}

func TestProcurementSourceObservationKeepsCapabilitiesSeparate(t *testing.T) {
	for _, declared := range []string{"", "text", "client_function"} {
		for _, capability := range []string{"text", "client_function"} {
			t.Run(declared+"/"+capability, func(t *testing.T) {
				row, selection, request, at := sourceObservationFixture(t)
				for i := range row.Evidence.Models.Entries {
					row.Evidence.Models.Entries[i].Capability = declared
				}
				request.Scope.Capability = capability
				if capability == "client_function" {
					request.Scope.Version = 5
				}
				want := "matching"
				if declared != capability && (declared != "" || capability != "text") {
					want = "scope_unconfirmed"
				}
				out := AssessProcurementSourceObservation(row, selection, request, at)
				require.Equal(t, want, out.State, "a declaration never certifies another capability")
				require.False(t, out.Dispatchable)
			})
		}
	}
}

func TestProcurementSourceToolScopeNeverBorrowsTextOrOtherTierSamples(t *testing.T) {
	scope := AvailabilityRequestScope{Version: 3, Model: "public-model", Protocol: "responses_http", Stream: true, ServiceTier: "unspecified", ReasoningEffort: "low", IncludeEncryptedContent: true, Capability: "text"}
	require.True(t, ProcurementToolCallScopeCovered(scope))
	for _, scenario := range []string{"model", "protocol", "tier", "effort", "stream", "encrypted", "summary", "verbosity", "thinking", "options", "capability", "client-functions", "future"} {
		t.Run(scenario, func(t *testing.T) {
			other := scope
			switch scenario {
			case "model":
				other.Model = ""
			case "protocol":
				other.Protocol = "responses_ws_v2"
			case "tier":
				other.ServiceTier = "priority"
			case "effort":
				other.ReasoningEffort = "high"
			case "stream":
				other.Stream = false
			case "encrypted":
				other.IncludeEncryptedContent = false
			case "summary":
				other.ReasoningSummary = "auto"
			case "verbosity":
				other.TextVerbosity = "low"
			case "thinking":
				other.ThinkingBudget = 1
			case "options":
				other.ProtocolOptions = "extra"
			case "capability":
				other.Capability = "tools"
			case "client-functions":
				other.Capability, other.Version = "client_function", 5
			case "future":
				other.Version = 99
			}
			require.False(t, ProcurementToolCallScopeCovered(other))
		})
	}
}

func TestProcurementSourceObservationMatchesOnlyCurrentDeclaredScope(t *testing.T) {
	row, selection, request, at := sourceObservationFixture(t)
	for _, stream := range []bool{true, false} {
		request.Scope.Stream = stream
		out := AssessProcurementSourceObservation(row, selection, request, at)
		require.Equal(t, "matching", out.State)
		require.False(t, out.Dispatchable)
		require.Equal(t, "supplier_declared", out.Selection)
		require.NotNil(t, out.ValidUntil)
		raw, err := json.Marshal(out)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"reason":"source_scope_matching"`)
	}
	request.Scope.ServiceTier = "priority" // excluded price is still independently observable quality
	require.Equal(t, "matching", AssessProcurementSourceObservation(row, selection, request, at).State)
	request.Scope.Model = "different-model"
	require.Equal(t, "scope_unconfirmed", AssessProcurementSourceObservation(row, selection, request, at).State)
	request.Scope.Model = "gpt-fixture"
	request.AccountID++
	require.Equal(t, "scope_unconfirmed", AssessProcurementSourceObservation(row, selection, request, at).State)
}

func TestProcurementSourceObservationNativeDimensionsStaySeparate(t *testing.T) {
	row, selection, request, at := sourceObservationFixture(t)
	request.Scope.Protocol, request.Scope.ThinkingMode, request.Scope.ThinkingBudget = "messages_http", "enabled", 2048
	request.Scope.ProtocolOptions = strings.Repeat("a", 64)
	entry := &row.Evidence.Models.Entries[0]
	entry.Protocol, entry.ThinkingMode, entry.ThinkingBudget, entry.ProtocolOptions = request.Scope.Protocol, request.Scope.ThinkingMode, request.Scope.ThinkingBudget, request.Scope.ProtocolOptions
	row.Evidence.Models.Entries = row.Evidence.Models.Entries[:1]
	for _, stream := range []bool{false, true} {
		request.Scope.Stream = stream
		require.Equal(t, "matching", AssessProcurementSourceObservation(row, selection, request, at).State)
	}
	for _, field := range []string{"thinking", "budget", "options", "protocol"} {
		t.Run(field, func(t *testing.T) {
			other := request
			switch field {
			case "thinking":
				other.Scope.ThinkingMode, other.Scope.ThinkingBudget = "adaptive", 0
			case "budget":
				other.Scope.ThinkingBudget++
			case "options":
				other.Scope.ProtocolOptions = strings.Repeat("b", 64)
			case "protocol":
				other.Scope.Protocol = "responses_http"
			}
			require.Equal(t, "scope_unconfirmed", AssessProcurementSourceObservation(row, selection, other, at).State)
		})
	}
}

func TestProcurementSourceObservationExplainsEachBlockingBoundary(t *testing.T) {
	t.Run("mapping missing", func(t *testing.T) {
		_, selected, request, at := sourceObservationFixture(t)
		out := AssessProcurementSourceObservation(nil, selected, request, at)
		require.Equal(t, "source_unavailable", out.State)
		require.Equal(t, "mapping_unavailable", out.Reason)
	})
	for _, test := range []struct {
		name, reason string
		change       func(*ProcurementSourceMapping, *ProfitPreviewRequestScope)
	}{
		{"registration", "registration_changed", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.Revision++ }},
		{"paused mapping", "mapping_paused", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.Enabled = false }},
		{"paused group", "source_group_paused", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.SourceGroupEnabled = false }},
		{"deleted account", "account_deleted", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.AccountDeleted = true }},
		{"deleted group", "local_group_deleted", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.LocalGroupDeleted = true }},
		{"inactive account", "account_inactive", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.AccountStatus = "error" }},
		{"inactive group", "local_group_inactive", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.LocalGroupStatus = "disabled" }},
		{"wrong platform", "platform_mismatch", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.AccountPlatform = "gemini" }},
		{"left group", "source_membership_missing", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.InLocalGroup = false }},
		{"changed route", "route_changed", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.RouteIdentity = "changed" }},
		{"unknown route", "route_unconfirmed", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.RouteIdentity = "unknown" }},
		{"no evidence", "evidence_unavailable", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.Evidence = nil }},
		{"future evidence", "evidence_invalid", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.AssessedAt = r.Evidence.AssessedAt.Add(time.Hour)
		}},
		{"no quote", "quote_not_observed", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.Selection.Status = "not_observed"
		}},
		{"failed quote", "quote_failed", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.Selection.Status = "failed"
		}},
		{"invalid quote", "evidence_invalid", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.Selection.Status = "invalid"
		}},
		{"expired quote", "quote_expired", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.Selection.ExpiresAt = probeTimePtr(r.Evidence.AssessedAt)
		}},
		{"group mismatch", "source_group_mismatch", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.Selection.GroupID = "different"
		}},
		{"unverified group", "source_group_unconfirmed", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.Selection.Status = "unverified"
		}},
		{"models absent", "models_unavailable", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.Models.Status = "not_declared"
		}},
		{"models invalid", "evidence_invalid", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) { r.Evidence.Models.Status = "invalid" }},
		{"models expired", "models_expired", func(r *ProcurementSourceMapping, _ *ProfitPreviewRequestScope) {
			r.Evidence.Models.ExpiresAt = probeTimePtr(r.Evidence.AssessedAt)
		}},
		{"account scope", "account_scope_mismatch", func(_ *ProcurementSourceMapping, q *ProfitPreviewRequestScope) { q.AccountID++ }},
		{"model alias", "request_scope_unconfirmed", func(_ *ProcurementSourceMapping, q *ProfitPreviewRequestScope) { q.PublicModel = "other" }},
		{"request scope", "request_scope_unconfirmed", func(_ *ProcurementSourceMapping, q *ProfitPreviewRequestScope) { q.Scope.Capability = "tools" }},
		{"model changed", "model_scope_not_declared", func(_ *ProcurementSourceMapping, q *ProfitPreviewRequestScope) {
			q.Scope.Model, q.PublicModel = "other", "other"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			row, selected, request, at := sourceObservationFixture(t)
			test.change(row, &request)
			out := AssessProcurementSourceObservation(row, selected, request, at)
			raw, err := json.Marshal(out)
			require.NoError(t, err)
			var body map[string]any
			require.NoError(t, json.Unmarshal(raw, &body))
			require.Equal(t, test.reason, body["reason"])
			require.NotEqual(t, "matching", out.State)
			require.Nil(t, out.ValidUntil)
			require.False(t, out.Dispatchable)
		})
	}
}

func TestProcurementSourceObservationNeverReusesChangedExpiredOrPausedEvidence(t *testing.T) {
	for _, test := range []struct {
		name, state string
		change      func(*ProcurementSourceMapping)
	}{
		{"mapping revision", "mapping_changed", func(r *ProcurementSourceMapping) { r.Revision++ }},
		{"group revision", "mapping_changed", func(r *ProcurementSourceMapping) { r.SourceGroupRevision++ }},
		{"site revision", "mapping_changed", func(r *ProcurementSourceMapping) { r.SiteRevision++ }},
		{"route changed", "source_unavailable", func(r *ProcurementSourceMapping) { r.RouteIdentity = "changed" }},
		{"paused", "source_unavailable", func(r *ProcurementSourceMapping) { r.Enabled = false }},
		{"source group paused", "source_unavailable", func(r *ProcurementSourceMapping) { r.SourceGroupEnabled = false }},
		{"account inactive", "source_unavailable", func(r *ProcurementSourceMapping) { r.AccountStatus = "inactive" }},
		{"platform changed", "source_unavailable", func(r *ProcurementSourceMapping) { r.AccountPlatform = "gemini" }},
		{"source platform changed", "source_unavailable", func(r *ProcurementSourceMapping) { r.LocalGroupPlatform = "anthropic" }},
		{"account deleted", "source_unavailable", func(r *ProcurementSourceMapping) { r.AccountDeleted = true }},
		{"group deleted", "source_unavailable", func(r *ProcurementSourceMapping) { r.LocalGroupDeleted = true }},
		{"left source group", "source_unavailable", func(r *ProcurementSourceMapping) { r.InLocalGroup = false }},
		{"wrong group", "source_unavailable", func(r *ProcurementSourceMapping) { r.Evidence.Selection.GroupID = "other-group" }},
		{"failed quote", "source_unavailable", func(r *ProcurementSourceMapping) { r.Evidence.Selection.Status = "failed" }},
		{"future assessment", "source_unavailable", func(r *ProcurementSourceMapping) { r.Evidence.AssessedAt = r.Evidence.AssessedAt.Add(time.Hour) }},
		{"missing evidence", "source_unavailable", func(r *ProcurementSourceMapping) { r.Evidence = nil }},
		{"expired model", "source_unavailable", func(r *ProcurementSourceMapping) {
			r.Evidence.Models.ExpiresAt = probeTimePtr(r.Evidence.AssessedAt)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			row, selection, request, at := sourceObservationFixture(t)
			test.change(row)
			out := AssessProcurementSourceObservation(row, selection, request, at)
			require.Equal(t, test.state, out.State)
			require.Nil(t, out.ValidUntil)
			require.False(t, out.Dispatchable)
		})
	}
}

func TestProcurementCacheProbeScopeIsHistoricalAndExact(t *testing.T) {
	for _, scenario := range []string{"same", "mapped-model", "wrong-model", "wrong-account", "wrong-public", "wrong-request-model", "no-account", "no-run", "no-scope", "old-scope", "protocol", "non-stream", "fast", "effort", "capability", "summary", "encrypted", "verbosity", "partial-missing-scope"} {
		t.Run(scenario, func(t *testing.T) {
			account := &Account{ID: 7, Credentials: map[string]any{"model_mapping": map[string]any{"public": "wire"}}}
			scope := AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "wire", Stream: true, ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}
			request := ProfitPreviewRequestScope{AccountID: 7, PublicModel: "public", Scope: scope}
			request.Scope.Model = "public"
			run := &UpstreamCacheProbeRun{AccountID: 7, Settings: UpstreamCacheProbeInput{Model: "public"}, Rounds: []UpstreamCacheProbeRound{{Scope: &scope}}}
			want := "different"
			switch scenario {
			case "same", "mapped-model":
				want = "matching"
			case "wrong-model":
				scope.Model = "other"
			case "wrong-account":
				request.AccountID++
				want = "unknown"
			case "wrong-public":
				request.PublicModel = "other"
				want = "unknown"
			case "wrong-request-model":
				request.Scope.Model = "other"
				want = "unknown"
			case "no-account":
				account = nil
				want = "unknown"
			case "no-run":
				run = nil
				want = "unknown"
			case "no-scope":
				run.Rounds = nil
				want = "unknown"
			case "old-scope":
				scope.Version = 1
				want = "unknown"
			case "protocol":
				request.Scope.Protocol = "responses_ws_v2"
			case "non-stream":
				request.Scope.Stream = false
			case "fast":
				request.Scope.ServiceTier = "priority"
			case "effort":
				request.Scope.ReasoningEffort = "high"
			case "capability":
				request.Scope.Capability = "client_function"
			case "summary":
				request.Scope.ReasoningSummary = "auto"
			case "encrypted":
				request.Scope.IncludeEncryptedContent = true
			case "verbosity":
				request.Scope.TextVerbosity = "high"
			case "partial-missing-scope":
				run.Rounds = append(run.Rounds, UpstreamCacheProbeRound{})
				want = "matching"
			}
			require.Equal(t, want, ProcurementCacheProbeScopeStatus(run, account, request))
		})
	}
}

func TestProcurementPerformancePlainRoundBinding(t *testing.T) {
	at := time.Now().UTC()
	for _, tc := range []struct{ kind, prompt, message, want string }{
		{"candy", CandyPrompt, "", "pass"}, {"candy", CandyPrompt, pelicanErrCandyMismatch, "mismatch"},
		{"pelican", "animate", "", "pass"}, {"pelican", "animate", pelicanErrFormatMismatch, "mismatch"},
		{"candy", CandyPrompt, "timeout", "error"},
	} {
		cfg := &PelicanTestConfig{ModelID: "a", QuestionKind: tc.kind, Prompt: tc.prompt,
			AvailabilityResult: &AvailabilityProbeResult{Version: 1, Status: "pass", StartedAt: at, FinishedAt: at, Scope: &AvailabilityRequestScope{Model: "a", Capability: "text"},
				identityRoute: &QualityRouteEvidence{AccountID: 1, Version: QualityRouteEvidenceVersion, Fingerprint: strings.Repeat("f", 64)}}}
		cfg.ActualPrompt = intelligenceTestPrompt(cfg)
		r := &ScheduledTestResult{PelicanConfig: cfg, StartedAt: at, FinishedAt: at, Status: "success", ErrorMessage: tc.message}
		if tc.message != "" {
			r.Status = "failed"
		}
		proof := r.PerformanceRoute()
		require.NotNil(t, proof)
		require.False(t, proof.MatchesResult(r), "does not grant quality authority")
		raw, err := json.Marshal(r)
		require.NoError(t, err)
		require.NotContains(t, string(raw), proof.Fingerprint)
		var loaded ScheduledTestResult
		require.NoError(t, json.Unmarshal(raw, &loaded))
		require.Nil(t, loaded.PerformanceRoute())
		require.Equal(t, tc.want, loaded.ProcurementPerformanceState(proof, true))
		if tc.message == "timeout" {
			loaded.ErrorMessage = pelicanErrCandyMismatch
			require.Equal(t, "unknown", loaded.ProcurementPerformanceState(proof, true), "a changed error must not become an answer verdict")
			loaded.ErrorMessage = tc.message
		}
		loaded.PelicanConfig.AvailabilityResult.Scope.Model = "b"
		require.Equal(t, "unknown", loaded.ProcurementPerformanceState(proof, true))
		r.BudgetDeferral = &MonitoringProbeBudgetDenial{}
		require.Equal(t, "unknown", r.ProcurementPerformanceState(proof, true))
	}
}
