//go:build unit

package service

import (
	"encoding/json"
	"strings"
	"testing"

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
