//go:build integration

package repository

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestRequestTimingsPostgresKeepsProviderReceiptOutOfLegacyDetail(t *testing.T) {
	f := newChannelOperationsFixture(t)
	repo := newUsageLogRepositoryWithSQL(integrationEntClient, integrationDB)
	log := &service.UsageLog{UserID: f.user, APIKeyID: f.key, AccountID: f.account,
		Model: "wire-model", RequestID: uuid.NewString()}
	_, err := repo.Create(t.Context(), log)
	require.NoError(t, err)

	collector := requesttiming.New(time.Now(), 0)
	req, err := http.NewRequestWithContext(requesttiming.With(t.Context(), collector), http.MethodPost,
		"https://supplier-fixture.invalid/v1/responses", strings.NewReader(`{"model":"wire-model"}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer fixture-credential")
	req, _ = requesttiming.StartAttempt(req, f.account, 0)
	req, trace := requesttiming.StartTransport(req)
	transport := &accountResponseTransport{base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		_, err := io.Copy(io.Discard, r.Body)
		require.NoError(t, err)
		require.NoError(t, r.Body.Close())
		resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}
		resp.Header.Set(service.ProviderUsageIDHeader, "fixture-request")
		return resp, nil
	})}
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)
	trace.Response(resp, nil)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	collector.Finish(http.StatusOK, false)
	var data requesttiming.Snapshot
	collector.WhenFinished(func(s requesttiming.Snapshot) { data = s })
	receipt := requesttiming.DeriveProviderUsageReceipt(data)
	require.NotNil(t, receipt)
	require.Equal(t, providerProfitDigest("https://supplier-fixture.invalid"), receipt.OriginHash)
	require.Equal(t, config.UpstreamKeyFingerprint("fixture-credential"), receipt.CredentialFingerprint)
	require.Equal(t, providerProfitDigest("fixture-request"), receipt.RequestHash)
	require.NoError(t, repo.writeTiming(t.Context(), timingWrite{requestID: log.RequestID, apiKeyID: f.key, data: data}))

	// The old app reads and upserts only detail; its observer must never see
	// these reconciliation fields, and its writer must not erase them.
	var detail string
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT detail::text FROM request_timing_details WHERE usage_log_id=$1`, log.ID).Scan(&detail))
	require.NotContains(t, detail, "provider_usage_receipt")
	require.NotContains(t, detail, receipt.RequestHash)
	_, err = integrationDB.ExecContext(t.Context(), `INSERT INTO request_timing_details(usage_log_id,trace_id,detail)
	 VALUES($1,$2,$3::jsonb) ON CONFLICT (usage_log_id,trace_id) DO UPDATE SET detail=EXCLUDED.detail`, log.ID, data.TraceID, detail)
	require.NoError(t, err)
	var stored []byte
	require.NoError(t, integrationDB.QueryRowContext(t.Context(),
		`SELECT provider_usage_receipt FROM request_timing_details WHERE usage_log_id=$1`, log.ID).Scan(&stored))
	var actual requesttiming.ProviderUsageReceipt
	require.NoError(t, json.Unmarshal(stored, &actual))
	require.Equal(t, *receipt, actual)
	rows, err := repo.RequestTimings(t.Context(), log.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotContains(t, string(rows[0]), "provider_usage_receipt")
}

func TestRequestTimingsPostgresPhysicalWaitProjectionIsReadOnly(t *testing.T) {
	f := newChannelOperationsFixture(t)
	repo := newUsageLogRepositoryWithSQL(integrationEntClient, integrationDB)
	log := &service.UsageLog{UserID: f.user, APIKeyID: f.key, AccountID: f.account,
		Model: "fixture", RequestID: uuid.NewString()}
	_, err := repo.Create(t.Context(), log)
	require.NoError(t, err)
	end := 500.0
	s := requesttiming.Snapshot{Version: 1, TraceID: uuid.NewString(), TotalMS: 600,
		Status: 200, Attempts: []requesttiming.Attempt{{Number: 1, Kind: "http", AccountID: f.account,
			StartMS: 100, EndMS: &end, Status: 200, Events: map[string]float64{
				"headers_written": 120, "request_written": 150, "first_byte": 200,
				"first_sse_event_flush": 250, "first_reasoning": 300, "first_visible_text": 400}}}}
	require.NoError(t, repo.writeTiming(t.Context(), timingWrite{requestID: log.RequestID, apiKeyID: f.key, data: s}))
	for _, state := range []string{"current", "legacy", "future"} {
		t.Run(state, func(t *testing.T) {
			if state == "legacy" {
				_, err = integrationDB.ExecContext(t.Context(), `UPDATE request_timing_details
 SET detail=(detail-'latency') || '{"extension":{"retained":true}}'::jsonb WHERE usage_log_id=$1`, log.ID)
				require.NoError(t, err)
			}
			if state == "future" {
				_, err = integrationDB.ExecContext(t.Context(), `UPDATE request_timing_details
 SET detail=jsonb_set(detail,'{version}','9'::jsonb) WHERE usage_log_id=$1`, log.ID)
				require.NoError(t, err)
			}
			var before, after string
			require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT detail::text FROM request_timing_details WHERE usage_log_id=$1`, log.ID).Scan(&before))
			rows, err := repo.RequestTimings(t.Context(), log.ID)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			if state == "future" {
				require.JSONEq(t, before, string(rows[0]), "unknown versions cannot be interpreted as the current contract")
			} else {
				var projected requesttiming.Snapshot
				require.NoError(t, json.Unmarshal(rows[0], &projected))
				require.NotNil(t, projected.Latency)
				require.Len(t, projected.Latency.Attempts, 1)
				waits := projected.Latency.Attempts[0]
				for i, value := range []requesttiming.Measurement{waits.FirstByteWait, waits.FirstEventWait, waits.FirstReasoningWait, waits.FirstTextWait} {
					require.Equal(t, "measured", value.Status)
					require.NotNil(t, value.MS)
					require.Equal(t, []float64{50, 100, 150, 250}[i], *value.MS)
				}
				if state == "legacy" {
					require.Contains(t, string(rows[0]), `"extension":{"retained":true}`)
				}
			}
			require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT detail::text FROM request_timing_details WHERE usage_log_id=$1`, log.ID).Scan(&after))
			require.Equal(t, before, after, "reading new fields must leave retained diagnostic evidence unchanged")
		})
	}
}

func TestRequestTimingsPostgresWSTurnWaitProjectionIsReadOnly(t *testing.T) {
	f := newChannelOperationsFixture(t)
	repo := newUsageLogRepositoryWithSQL(integrationEntClient, integrationDB)
	for _, state := range []string{"current", "legacy_latency", "legacy_events", "future_latency", "future_trace"} {
		t.Run(state, func(t *testing.T) {
			log := &service.UsageLog{UserID: f.user, APIKeyID: f.key, AccountID: f.account,
				Model: "ws-fixture", RequestID: uuid.NewString()}
			_, err := repo.Create(t.Context(), log)
			require.NoError(t, err)
			end := 50.0
			s := requesttiming.Snapshot{Version: 1, TraceID: uuid.NewString(), TotalMS: 60, TTFTMode: "ws_turn",
				Attempts: []requesttiming.Attempt{{Number: 1, Kind: "ws_turn", AccountID: f.account, EndMS: &end,
					Events: map[string]float64{"first_upstream_event": 0, "first_reasoning": 20, "first_visible_text": 30,
						"first_byte": 1, "first_sse_event_flush": 2}}}}
			require.NoError(t, repo.writeTiming(t.Context(), timingWrite{requestID: log.RequestID, apiKeyID: f.key, data: s}))
			mutation := "detail"
			switch state {
			case "legacy_latency":
				mutation = "detail-'latency'"
			case "legacy_events":
				mutation = "(detail-'latency') #- '{attempts,0,events,first_upstream_event}'"
			case "future_latency":
				mutation = "jsonb_set(detail,'{latency,version}','9')"
			case "future_trace":
				mutation = "jsonb_set(detail,'{version}','9')"
			}
			_, err = integrationDB.ExecContext(t.Context(), `UPDATE request_timing_details SET detail=(`+mutation+`) || '{"extension":{"retained":true}}'::jsonb WHERE usage_log_id=$1`, log.ID)
			require.NoError(t, err)
			var before, after string
			require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT detail::text FROM request_timing_details WHERE usage_log_id=$1`, log.ID).Scan(&before))
			rows, err := repo.RequestTimings(t.Context(), log.ID)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			if state == "future_latency" || state == "future_trace" {
				require.JSONEq(t, before, string(rows[0]))
			} else {
				var projected requesttiming.Snapshot
				require.NoError(t, json.Unmarshal(rows[0], &projected))
				require.NotNil(t, projected.Latency)
				require.Empty(t, projected.Latency.Attempts)
				require.NotNil(t, projected.Latency.WSTurn)
				waits := projected.Latency.WSTurn
				require.Equal(t, "physical_ws_turn_generation_start", waits.Source)
				if state == "legacy_events" {
					require.Equal(t, "not_collected", waits.FirstEvent.Status)
					require.Nil(t, waits.FirstEvent.MS, "never borrow a handshake byte or downstream SSE event")
				} else {
					require.Equal(t, "measured", waits.FirstEvent.Status)
					require.Zero(t, *waits.FirstEvent.MS)
				}
				require.Equal(t, 20.0, *waits.FirstReasoning.MS)
				require.Equal(t, 30.0, *waits.FirstText.MS)
				require.Contains(t, string(rows[0]), `"extension":{"retained":true}`)
			}
			require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT detail::text FROM request_timing_details WHERE usage_log_id=$1`, log.ID).Scan(&after))
			require.Equal(t, before, after)
		})
	}
}

// An installed stable release already ran migration 400. Restoration must be
// additive and repeatable, and must preserve any diagnostics collected since it.
func TestRequestDiagnosticsRestoreAfterRetiredStableMigration(t *testing.T) {
	tx, err := integrationDB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	schema := "diagnostics_restore_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = tx.ExecContext(t.Context(), fmt.Sprintf("CREATE SCHEMA %s; SET LOCAL search_path TO %s", schema, schema))
	require.NoError(t, err)
	restore, err := migrations.FS.ReadFile("402_restore_request_diagnostics.sql")
	require.NoError(t, err)
	retired, err := migrations.FS.ReadFile("400_drop_request_diagnostics.sql")
	require.NoError(t, err)
	_, err = tx.ExecContext(t.Context(), string(retired))
	require.NoError(t, err)
	_, err = tx.ExecContext(t.Context(), string(restore))
	require.NoError(t, err)
	trace := uuid.NewString()
	_, err = tx.ExecContext(t.Context(), `INSERT INTO request_timing_details(usage_log_id,trace_id,detail) VALUES(9,$1,'{"version":1,"outcome":"success"}');`, trace)
	require.NoError(t, err)
	_, err = tx.ExecContext(t.Context(), `INSERT INTO request_connection_traces(trace_id,started_at,request_id,client_request_id,user_id,api_key_id,path,stream,detail) VALUES($1,NOW(),'fixture','fixture-client',1,2,'/v1/responses',true,'{"version":1}')`, trace)
	require.NoError(t, err)
	var before, after string
	snapshot := `SELECT jsonb_build_object('timings',(SELECT jsonb_agg(to_jsonb(t)) FROM request_timing_details t),'connections',(SELECT jsonb_agg(to_jsonb(c)) FROM request_connection_traces c))::text`
	require.NoError(t, tx.QueryRowContext(t.Context(), snapshot).Scan(&before))
	for range 2 {
		_, err = tx.ExecContext(t.Context(), string(restore))
		require.NoError(t, err)
	}
	require.NoError(t, tx.QueryRowContext(t.Context(), snapshot).Scan(&after))
	require.JSONEq(t, before, after)
	var tables, indexes int
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT count(*) FROM information_schema.tables WHERE table_schema=$1`, schema).Scan(&tables))
	require.Equal(t, 2, tables)
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_indexes WHERE schemaname=$1`, schema).Scan(&indexes))
	require.Equal(t, 9, indexes)
}
