//go:build unit

package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestProcurementManagementContracts(t *testing.T) {
	for _, raw := range []string{
		`null`, `{}`, `{"version":1,"revision":0,"mode":"manual"}`, `{"version":1,"revision":1,"mode":"automatic"}`,
		`{"version":1,"revision":1,"mode":"review","future":true}`, `{"version":1,"revision":1,"mode":"review","mode":"review"}`,
		`{"version":1,"revision":9007199254740992,"mode":"review"}`, `{"version":1,"revision":1.1,"mode":"manual"}`,
	} {
		var saved domain.ProcurementManagement
		require.Error(t, json.Unmarshal([]byte(raw), &saved), raw)
	}
	for _, raw := range []string{`{"version":1,"revision":1,"mode":"manual"}`, `{"version":1,"revision":9007199254740991,"mode":"review"}`} {
		var saved domain.ProcurementManagement
		require.NoError(t, json.Unmarshal([]byte(raw), &saved))
	}
	manual := `{"version":1,"mode":"manual","expected_revision":0}`
	_, err := ParseProcurementManagementCommand([]byte(manual))
	require.NoError(t, err)
	for _, raw := range []string{strings.Replace(manual, `"manual"`, `"automatic"`, 1), strings.Replace(manual, `"expected_revision":0`, `"expected_revision":null`, 1), strings.Replace(manual, `"expected_revision":0`, `"expected_revision":0,"expected_revision":0`, 1), strings.TrimSuffix(manual, "}") + `,"account_ids":[]}`, strings.Replace(manual, `"expected_revision":0`, `"expected_revision":9007199254740991`, 1)} {
		_, err := ParseProcurementManagementCommand([]byte(raw))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, raw)
	}
	for _, raw := range []string{`{}`, `{"account_ids":null}`, `{"account_ids":[]}`, `{"account_ids":[1,1]}`, `{"account_ids":[0]}`, `{"account_ids":[9007199254740992]}`, `{"account_ids":[1],"account_ids":[1]}`, `{"account_ids":[1],"future":true}`} {
		_, err := ParseProcurementManagementPreview([]byte(raw))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, raw)
	}
	ids, err := ParseProcurementManagementPreview([]byte(`{"account_ids":[3,1]}`))
	require.NoError(t, err)
	require.Equal(t, []int64{1, 3}, ids.AccountIDs)
	good := `{"version":1,"mode":"review","expected_revision":0,"account_ids":[3,1],"observed_at":"2026-11-20T01:02:03Z","fingerprint":"` + strings.Repeat("a", 64) + `"}`
	_, err = ParseProcurementManagementCommand([]byte(good))
	require.NoError(t, err)
	for _, raw := range []string{strings.Replace(good, `[3,1]`, `[1,1]`, 1), strings.Replace(good, strings.Repeat("a", 64), strings.Repeat("g", 64), 1), strings.Replace(good, `"observed_at":"2026-11-20T01:02:03Z"`, `"observed_at":null`, 1), strings.TrimSuffix(good, "}") + `,"future":true}`} {
		_, err := ParseProcurementManagementCommand([]byte(raw))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, raw)
	}
}

func TestProcurementAutomaticAuthorityContracts(t *testing.T) {
	_, err := ParseProcurementManagementPreview([]byte(`{"prepare_auto":true}`))
	require.NoError(t, err)
	good := `{"version":4,"mode":"auto","expected_revision":1,"observed_at":"2026-12-06T01:02:03Z","fingerprint":"` + strings.Repeat("a", 64) + `"}`
	_, err = ParseProcurementManagementCommand([]byte(good))
	require.NoError(t, err)
	for _, raw := range []string{strings.Replace(good, `"version":4`, `"version":3`, 1), strings.Replace(good, `"expected_revision":1`, `"expected_revision":0`, 1), strings.TrimSuffix(good, "}") + `,"account_ids":[1]}`, strings.TrimSuffix(good, "}") + `,"scopes":[]}`, `{"prepare_auto":false}`, `{"prepare_auto":true,"review_saved":true}`} {
		if strings.Contains(raw, "prepare_auto") {
			_, err = ParseProcurementManagementPreview([]byte(raw))
		} else {
			_, err = ParseProcurementManagementCommand([]byte(raw))
		}
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, raw)
	}
	scopes := json.RawMessage(`[{"source_mapping":{"id":1,"revision":1,"group_revision":1,"site_revision":1},"request":{"account_id":1,"public_model":"sol","scope":{"version":2,"protocol":"responses_http","stream":true,"model":"sol","service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text"}}}]`)
	saved := domain.ProcurementManagement{Version: 3, Revision: 2, Mode: "auto", Scopes: scopes}
	raw, err := json.Marshal(saved)
	require.NoError(t, err)
	var decoded domain.ProcurementManagement
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, saved, decoded)
	for _, report := range []string{`null`, `{"state":"applied"}`, `{"state":"applied","at":"2026-12-06T00:00:00Z","added":0,"removed":0,"narrowed":0,"pending":0,"protected":0,"unknown":true}`, `{"state":3}`} {
		bad := strings.TrimSuffix(string(raw), "}") + `,"last_run":` + report + `}`
		require.Error(t, json.Unmarshal([]byte(bad), &decoded))
		recovered, err := domain.DecodeProcurementManagementAuthority([]byte(bad))
		require.NoError(t, err)
		require.Equal(t, "auto", recovered.Mode)
		require.Equal(t, int64(2), recovered.Revision)
	}
	for _, mutate := range []func(*domain.ProcurementManagement){func(m *domain.ProcurementManagement) { m.Version = 2 }, func(m *domain.ProcurementManagement) { m.Mode = "review" }, func(m *domain.ProcurementManagement) {
		m.LastRun = &domain.ProcurementMembershipRun{State: "applied", At: time.Now(), Added: 101}
	}, func(m *domain.ProcurementManagement) {
		m.LastRun = &domain.ProcurementMembershipRun{State: "failed", At: time.Now(), Added: 1}
	}} {
		other := saved
		mutate(&other)
		require.Error(t, other.Validate())
	}
}

func TestProcurementApprovedSourceAuthorityContracts(t *testing.T) {
	preview, err := ParseProcurementManagementPreview([]byte(`{"prepare_auto":true,"discover_sources":true}`))
	require.NoError(t, err)
	raw, err := json.Marshal(preview)
	require.NoError(t, err)
	require.JSONEq(t, `{"prepare_auto":true,"discover_sources":true}`, string(raw))
	good := `{"version":5,"mode":"auto","discover_sources":true,"expected_revision":1,"observed_at":"2026-12-06T01:02:03Z","fingerprint":"` + strings.Repeat("b", 64) + `"}`
	command, err := ParseProcurementManagementCommand([]byte(good))
	require.NoError(t, err)
	raw, err = json.Marshal(command)
	require.NoError(t, err)
	require.JSONEq(t, good, string(raw))
	for _, value := range []string{`{"discover_sources":true}`, `{"prepare_auto":true,"discover_sources":false}`, `{"prepare_auto":true,"discover_sources":true,"account_ids":[1]}`, `{"prepare_auto":true,"discover_sources":true,"discover_sources":true}`} {
		_, err := ParseProcurementManagementPreview([]byte(value))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid)
	}
	for _, value := range []string{strings.Replace(good, `"version":5`, `"version":4`, 1), strings.Replace(good, `"discover_sources":true,`, "", 1), strings.Replace(good, `true`, `false`, 1), strings.TrimSuffix(good, "}") + `,"approved_source_group_ids":[2]}`} {
		_, err := ParseProcurementManagementCommand([]byte(value))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid)
	}
	saved := domain.ProcurementManagement{Version: 4, Revision: 2, Mode: "auto", Scopes: json.RawMessage(`[{}]`)}
	// The stored dynamic contract must never become valid without frozen groups.
	require.Error(t, saved.Validate())
	saved.ApprovedSourceGroupIDs = []int64{2, 7}
	raw, err = json.Marshal(saved)
	require.NoError(t, err)
	var decoded domain.ProcurementManagement
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, saved, decoded)
	for _, groups := range []string{`null`, `[]`, `[2,2]`, `[7,2]`, `[0]`, `["2"]`, `[9007199254740992]`} {
		broken := strings.Replace(string(raw), `[2,7]`, groups, 1)
		require.Error(t, json.Unmarshal([]byte(broken), &decoded))
		header, err := domain.DecodeProcurementManagementAuthority([]byte(broken))
		require.NoError(t, err)
		require.Equal(t, int64(2), header.Revision, "corrupt source content still permits explicit manual recovery")
	}
}

func TestProcurementExpandedSourceAuthorityContracts(t *testing.T) {
	preview := `{"version":2,"prepare_auto":true,"discover_sources":true}`
	_, err := ParseProcurementManagementPreview([]byte(preview))
	require.NoError(t, err)
	command := `{"version":6,"mode":"auto","discover_sources":true,"expected_revision":1,"observed_at":"2026-12-06T01:02:03Z","fingerprint":"` + strings.Repeat("c", 64) + `"}`
	_, err = ParseProcurementManagementCommand([]byte(command))
	require.NoError(t, err)
	for _, bad := range []string{strings.Replace(preview, `"version":2`, `"version":3`, 1), strings.Replace(preview, `"version":2`, `"version":null`, 1), strings.Replace(preview, `"version":2`, `"version":2,"version":2`, 1), `{"version":2,"prepare_auto":true}`, strings.Replace(command, `"discover_sources":true,`, "", 1)} {
		if strings.Contains(bad, "prepare_auto") {
			_, err = ParseProcurementManagementPreview([]byte(bad))
		} else {
			_, err = ParseProcurementManagementCommand([]byte(bad))
		}
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, bad)
	}
	saved := domain.ProcurementManagement{Version: 5, Revision: 2, Mode: "auto", Scopes: json.RawMessage(`[{}]`), ApprovedSourceGroupIDs: []int64{2}, LastRun: &domain.ProcurementMembershipRun{State: "applied", At: time.Now(), Pending: 1000}}
	raw, err := json.Marshal(saved)
	require.NoError(t, err)
	var decoded domain.ProcurementManagement
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, saved.LastRun.Pending, decoded.LastRun.Pending)
	saved.LastRun.Added = 1
	require.Error(t, saved.Validate(), "the total is bounded, not just each counter")
	saved.LastRun.Added, saved.LastRun.Pending = 0, 101
	saved.Version = 4
	require.Error(t, saved.Validate(), "old source authorities keep their original bound")
}

func TestProcurementManagementSourceScopeContracts(t *testing.T) {
	scope := `{"version":1,"protocol":"responses_http","stream":true,"model":"sol","service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text"}`
	selection := `{"source_mapping":{"id":7,"revision":1,"group_revision":2,"site_revision":3},"request":{"account_id":1,"public_model":"sol","scope":` + scope + `}}`
	preview := `{"account_ids":[1],"scopes":[` + selection + `]}`
	_, err := ParseProcurementManagementPreview([]byte(preview))
	require.NoError(t, err, "source-bound review must use the original management preview")
	command := `{"version":2,"mode":"review","expected_revision":0,"account_ids":[1],"observed_at":"2026-12-03T01:02:03Z","fingerprint":"` + strings.Repeat("a", 64) + `","scopes":[` + selection + `]}`
	_, err = ParseProcurementManagementCommand([]byte(command))
	require.NoError(t, err)
	for name, raw := range map[string]string{
		"duplicate scope":          strings.Replace(preview, selection, selection+","+selection, 1),
		"foreign account":          strings.Replace(preview, `"account_id":1`, `"account_id":2`, 1),
		"missing account coverage": strings.Replace(preview, `"account_ids":[1]`, `"account_ids":[1,2]`, 1),
		"missing source version":   strings.Replace(preview, `"site_revision":3`, `"site_revision":0`, 1),
		"source duplicate field":   strings.Replace(preview, `"id":7`, `"id":7,"id":7`, 1),
		"scope duplicate field":    strings.Replace(preview, `"stream":true`, `"stream":true,"stream":false`, 1),
		"forged verdict":           strings.Replace(preview, `"request":`, `"state":"pass","request":`, 1),
		"empty scopes":             `{"account_ids":[1],"scopes":[]}`,
		"null scopes":              `{"account_ids":[1],"scopes":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseProcurementManagementPreview([]byte(raw))
			require.ErrorIs(t, err, ErrProcurementManagementInvalid)
		})
	}
	for _, raw := range []string{
		strings.Replace(command, `"version":2`, `"version":1`, 1),
		strings.Replace(command, `"mode":"review"`, `"mode":"manual"`, 1),
		strings.Replace(command, `,"scopes":[`+selection+`]`, "", 1),
	} {
		_, err := ParseProcurementManagementCommand([]byte(raw))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, raw)
	}
}

func TestProcurementManagementSavedAuthorization(t *testing.T) {
	selection := `{"source_mapping":{"id":7,"revision":1,"group_revision":2,"site_revision":3},"request":{"account_id":3,"public_model":"sol","scope":{"version":2,"protocol":"responses_http","stream":true,"model":"sol","service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text"}}}`
	raw := `[` + selection + `]`
	parsed, err := ParseProcurementManagementAuthorization([]byte(raw))
	require.NoError(t, err)
	require.Equal(t, []int64{3}, parsed.AccountIDs)
	require.Equal(t, int64(7), parsed.Scopes[0].SourceMapping.ID)
	saved := `{"version":2,"revision":4,"mode":"review","scopes":` + raw + `}`
	var envelope domain.ProcurementManagement
	require.NoError(t, json.Unmarshal([]byte(saved), &envelope))
	encoded, err := json.Marshal(envelope)
	require.NoError(t, err)
	require.JSONEq(t, saved, string(encoded))
	for _, invalid := range []string{`null`, `[]`, `{}`, `[null]`, `[` + selection + `,` + selection + `]`, strings.Replace(raw, `"id":7`, `"id":7,"id":8`, 1), strings.Replace(raw, `"request":`, `"credentials":"private","request":`, 1)} {
		_, err := ParseProcurementManagementAuthorization([]byte(invalid))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, invalid)
	}
	for _, invalid := range []string{strings.Replace(raw, `"version":2`, `"version":1`, 1), strings.Replace(raw, `"model":"sol"`, `"model":"other"`, 1), strings.Replace(raw, `"capability":"text"`, `"capability":"text","protocol_options":"do-not-disclose"`, 1)} {
		_, err := ParseProcurementManagementAuthorization([]byte(invalid))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid)
	}
	for _, invalid := range []string{strings.Replace(saved, `"version":2`, `"version":1`, 1), strings.Replace(saved, `"review"`, `"manual"`, 1), strings.Replace(saved, raw, `null`, 1), strings.Replace(saved, raw, `[]`, 1), strings.Replace(saved, raw, `{}`, 1), strings.Replace(saved, `"scopes":`, `"scopes":null,"scopes":`, 1), strings.Replace(saved, `"revision":4`, `"revision":0`, 1)} {
		require.Error(t, json.Unmarshal([]byte(invalid), &domain.ProcurementManagement{}), invalid)
	}
}

func TestProcurementManagementManualCommandRoundTrip(t *testing.T) {
	command := ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: 4}
	raw, err := json.Marshal(command)
	require.NoError(t, err)
	require.JSONEq(t, `{"version":1,"mode":"manual","expected_revision":4}`, string(raw))
	decoded, err := ParseProcurementManagementCommand(raw)
	require.NoError(t, err)
	require.Equal(t, command, *decoded)
}

func TestProcurementManagementRecoveryAuthorityIsNotScopeValidation(t *testing.T) {
	for _, field := range []string{`,"scopes":null`, `,"scopes":[]`, `,"scopes":{}`, ``} {
		raw := []byte(`{"version":2,"revision":4,"mode":"review"` + field + `}`)
		authority, err := domain.DecodeProcurementManagementAuthority(raw)
		require.NoError(t, err)
		require.Equal(t, int64(4), authority.Revision)
		require.Error(t, authority.Validate(), "recovery header is not valid review authority")
		require.Error(t, json.Unmarshal(raw, &domain.ProcurementManagement{}), "normal ORM decoding remains strict")
		_, err = ParseProcurementManagementAuthorization(authority.Scopes)
		require.ErrorIs(t, err, ErrProcurementManagementInvalid)
	}
	for _, raw := range []string{`{"version":3,"revision":4,"mode":"review"}`, `{"version":2,"revision":4,"mode":"automatic"}`, `{"version":2,"revision":0,"mode":"review"}`, `{"version":2,"revision":4,"mode":"review","mode":"manual"}`, `{"version":2,"revision":4,"mode":"review","credentials":"private"}`} {
		_, err := domain.DecodeProcurementManagementAuthority([]byte(raw))
		require.Error(t, err)
	}
}

func TestProcurementManagementSavedReviewPreviewContract(t *testing.T) {
	command, err := ParseProcurementManagementPreview([]byte(`{"review_saved":true}`))
	require.NoError(t, err, "saved authorization must be reviewable without selecting current memberships")
	require.True(t, command.ReviewSaved)
	require.Empty(t, command.AccountIDs)
	require.Nil(t, command.Scopes)
	raw, err := json.Marshal(command)
	require.NoError(t, err)
	decoded, err := ParseProcurementManagementPreview(raw)
	require.NoError(t, err, "the saved-review command must round-trip without an account_ids:null field")
	require.Equal(t, command, decoded)
	for _, raw := range []string{
		`{"review_saved":false}`, `{"review_saved":null}`, `{"review_saved":1}`, `{"review_saved":"true"}`,
		`{"review_saved":true,"account_ids":[1]}`, `{"review_saved":true,"scopes":[]}`,
		`{"review_saved":true,"review_saved":true}`, `{"review_saved":true,"future":true}`,
	} {
		_, err := ParseProcurementManagementPreview([]byte(raw))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, raw)
	}
	_, err = ParseProcurementManagementCommand([]byte(`{"version":3,"mode":"review","expected_revision":1,"review_saved":true}`))
	require.ErrorIs(t, err, ErrProcurementManagementInvalid, "a read-only review is not a write command")
}

func TestProcurementManagementSavedReconciliationContract(t *testing.T) {
	preview := []byte(`{"reconcile_saved":true}`)
	command, err := ParseProcurementManagementPreview(preview)
	require.NoError(t, err, "manual delta confirmation must derive its entire selection from saved authority")
	raw, err := json.Marshal(command)
	require.NoError(t, err)
	require.JSONEq(t, string(preview), string(raw))
	good := `{"version":3,"mode":"reconcile","expected_revision":1,"observed_at":"2026-12-05T01:02:03Z","fingerprint":"` + strings.Repeat("a", 64) + `"}`
	parsed, err := ParseProcurementManagementCommand([]byte(good))
	require.NoError(t, err)
	raw, err = json.Marshal(parsed)
	require.NoError(t, err)
	require.JSONEq(t, good, string(raw))
	for _, invalid := range []string{
		`{"reconcile_saved":false}`, `{"reconcile_saved":null}`, `{"reconcile_saved":1}`,
		`{"reconcile_saved":true,"review_saved":true}`, `{"reconcile_saved":true,"account_ids":[1]}`,
		`{"reconcile_saved":true,"scopes":[]}`, `{"reconcile_saved":true,"reconcile_saved":true}`,
		`{"reconcile_saved":true,"can_apply":true}`,
	} {
		_, err := ParseProcurementManagementPreview([]byte(invalid))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, invalid)
	}
	for _, invalid := range []string{
		strings.Replace(good, `"version":3`, `"version":2`, 1),
		strings.Replace(good, `"mode":"reconcile"`, `"mode":"review"`, 1),
		strings.Replace(good, `"mode":"reconcile"`, `"mode":"automatic"`, 1),
		strings.Replace(good, `"expected_revision":1`, `"expected_revision":0`, 1),
		strings.Replace(good, `"expected_revision":1`, `"expected_revision":null`, 1),
		strings.Replace(good, `"expected_revision":1`, `"expected_revision":1,"expected_revision":1`, 1),
		strings.Replace(good, `"observed_at":"2026-12-05T01:02:03Z"`, `"observed_at":null`, 1),
		strings.Replace(good, strings.Repeat("a", 64), strings.Repeat("g", 64), 1),
		strings.TrimSuffix(good, "}") + `,"account_ids":[]}`,
		strings.TrimSuffix(good, "}") + `,"scopes":null}`,
		strings.TrimSuffix(good, "}") + `,"changes":[{"account_id":1,"operation":"restore"}]}`,
	} {
		_, err := ParseProcurementManagementCommand([]byte(invalid))
		require.ErrorIs(t, err, ErrProcurementManagementInvalid, invalid)
	}
}
