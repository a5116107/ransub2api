package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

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
	row.Revision, row.SourceGroupRevision, row.SiteRevision = 2, 3, 4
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
