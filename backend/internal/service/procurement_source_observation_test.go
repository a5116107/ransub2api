package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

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

func TestProcurementSourceObservationMatchesOnlyCurrentDeclaredScope(t *testing.T) {
	row, selection, request, at := sourceObservationFixture(t)
	for _, stream := range []bool{true, false} {
		request.Scope.Stream = stream
		out := AssessProcurementSourceObservation(row, selection, request, at)
		require.Equal(t, "matching", out.State)
		require.False(t, out.Dispatchable)
		require.Equal(t, "supplier_declared", out.Selection)
		require.NotNil(t, out.ValidUntil)
	}
	request.Scope.ServiceTier = "priority" // excluded price is still independently observable quality
	require.Equal(t, "matching", AssessProcurementSourceObservation(row, selection, request, at).State)
	request.Scope.Model = "different-model"
	require.Equal(t, "scope_unconfirmed", AssessProcurementSourceObservation(row, selection, request, at).State)
	request.Scope.Model = "gpt-fixture"
	request.AccountID++
	require.Equal(t, "scope_unconfirmed", AssessProcurementSourceObservation(row, selection, request, at).State)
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
