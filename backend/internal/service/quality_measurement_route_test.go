//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestQualityMeasurementRoutePhysicalHTTP(t *testing.T) {
	for _, scenario := range []string{"http", "tls-adapter", "managed", "changed-during-send", "wrong-key", "duplicate-auth", "extra-identity", "other-address", "wrong-proxy", "parent", "oauth", "opaque-response", "redirect", "rewritten-body", "synthetic-response", "truncated", "later-opaque-attempt", "later-unwritten-http", "group", "rewritten-group", "removed-group", "added-group", "duplicate-group", "template-group", "messages", "messages-wrong-key", "messages-extra-identity", "messages-rewrite", "messages-public-json", "gemini", "gemini-wrong-key", "gemini-extra-identity", "gemini-rewrite", "gemini-public-json"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				calls.Add(1)
				if scenario == "redirect" && request.URL.Path == "/v1/responses" {
					http.Redirect(w, request, "/redirected", http.StatusTemporaryRedirect)
					return
				}
				if request.Body != nil {
					_, _ = io.Copy(io.Discard, request.Body)
				}
				_, _ = w.Write([]byte(`{"output_text":"41"}`))
			}))
			t.Cleanup(server.Close)
			account := &Account{ID: 901, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "route-fixture-secret", "base_url": server.URL}}
			if scenario == "managed" {
				account.Extra = map[string]any{"openai_connections_managed": true}
				parent := AccountRouteFingerprint(account)
				account.AuthConnectionID, account.AuthConnectionRevision, account.AuthConnectionParentRoute = "private-grant", 7, &parent
			}
			if scenario == "parent" {
				parent := int64(2)
				account.ParentAccountID = &parent
			}
			if scenario == "oauth" {
				account.Type = AccountTypeOAuth
			}
			originalRoute, _ := AvailabilityPreparedRouteFingerprint(account)
			started := time.Now()
			observation := &availabilityProbeObservation{}
			collector := requesttiming.New(started, 0)
			collector.WhenFinished(func(snapshot requesttiming.Snapshot) { observation.snapshot = &snapshot })
			ctx := context.WithValue(requesttiming.With(t.Context(), collector), availabilityProbeSnapshotKey{}, observation)
			payload := []byte(`{"model":"wire-model","input":"sample"}`)
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", bytes.NewReader(payload))
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer route-fixture-secret")
			if strings.HasPrefix(scenario, "messages") {
				account.Platform = PlatformAnthropic
				originalRoute, _ = AvailabilityPreparedRouteFingerprint(account)
				payload = []byte(`{"model":"wire-model","stream":true,"messages":[{"role":"user","content":"fixture"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}`)
				request, err = http.NewRequestWithContext(ctx, http.MethodPost, buildAnthropicMessagesURL(server.URL), bytes.NewReader(payload))
				require.NoError(t, err)
				setAnthropicAPIKeyAuthHeader(request.Header, account, "route-fixture-secret", server.URL)
				request.Header.Set("Anthropic-Version", "2023-06-01")
				if scenario == "messages-wrong-key" {
					request.Header.Set("X-Api-Key", "different-fixture")
				}
				if scenario == "messages-extra-identity" {
					request.Header.Set("X-Goog-Api-Key", "different-fixture")
				}
			}
			if strings.HasPrefix(scenario, "gemini") {
				account.Platform = PlatformGemini
				originalRoute, _ = AvailabilityPreparedRouteFingerprint(account)
				payload = []byte(`{"contents":[{"role":"user","parts":[{"text":"fixture"}]}]}`)
				request, err = http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1beta/models/wire-model:streamGenerateContent?alt=sse", bytes.NewReader(payload))
				require.NoError(t, err)
				request.Header.Set("X-Goog-Api-Key", "route-fixture-secret")
				if scenario == "gemini-wrong-key" {
					request.Header.Set("X-Goog-Api-Key", "different-fixture")
				}
				if scenario == "gemini-extra-identity" {
					request.Header.Set("Authorization", "Bearer different-fixture")
				}
			}
			if scenario == "group" || scenario == "rewritten-group" || scenario == "removed-group" || scenario == "duplicate-group" {
				account.Credentials["header_override_enabled"] = true
				account.Credentials["header_overrides"] = map[string]any{APIKeyGroupHeader: "2"}
				originalRoute, _ = AvailabilityPreparedRouteFingerprint(account)
				request.Header.Set(APIKeyGroupHeader, "2")
			}
			if scenario == "wrong-key" {
				request.Header.Set("Authorization", "Bearer another-fixture")
			}
			if scenario == "template-group" {
				account.Credentials["header_override_enabled"] = true
				account.Credentials["header_overrides"] = map[string]any{APIKeyGroupHeader: "{{user_id}}"}
				originalRoute, _ = AvailabilityPreparedRouteFingerprint(account)
			}
			if scenario == "duplicate-auth" {
				request.Header["authorization"] = []string{"Bearer route-fixture-secret"}
			}
			if scenario == "extra-identity" {
				request.Header.Set("OpenAI-Project", "unverified-project")
			}
			if scenario == "other-address" {
				account.Credentials["base_url"] = "https://different.invalid"
			}
			proxy := ""
			if scenario == "wrong-proxy" {
				proxy = "http://different.invalid:8080"
			}
			upstream := timedAccountTestUpstream(&bpsTestUpstream{send: func(req *http.Request, _ string) (*http.Response, error) {
				if scenario == "synthetic-response" {
					return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
				}
				response, sendErr := server.Client().Do(req)
				if response == nil {
					return nil, sendErr
				}
				switch scenario {
				case "rewritten-group", "removed-group", "added-group", "duplicate-group":
					response.Request = response.Request.Clone(ctx)
					switch scenario {
					case "rewritten-group":
						response.Request.Header.Set(APIKeyGroupHeader, "3")
					case "removed-group":
						response.Request.Header.Del(APIKeyGroupHeader)
					case "added-group":
						response.Request.Header.Set(APIKeyGroupHeader, "2")
					case "duplicate-group":
						response.Request.Header[strings.ToLower(APIKeyGroupHeader)] = []string{"2"}
					}
				case "changed-during-send":
					account.Credentials["api_key"] = "new-fixture-secret"
				case "opaque-response":
					response.Request = nil
				case "later-unwritten-http":
					_, trace := requesttiming.StartTransport(req)
					trace.Response(&http.Response{StatusCode: 200}, nil)
				case "rewritten-body", "messages-rewrite", "gemini-rewrite":
					response.Request = req.Clone(ctx)
					response.Request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(`{"model":"other-model"}`)), nil }
				}
				return response, sendErr
			}}, account)
			var response *http.Response
			if scenario == "tls-adapter" {
				upstream = timedAccountTestUpstream(availabilityWSHTTPUpstream{client: server.Client()}, account)
				response, err = upstream.DoWithTLS(request, proxy, account.ID, 1, nil)
			} else {
				response, err = upstream.Do(request, proxy, account.ID, 1)
			}
			require.NoError(t, err)
			require.NotNil(t, response)
			_, err = io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			if scenario == "later-opaque-attempt" {
				_, trace := requesttiming.StartAttempt(request, account.ID, 0)
				trace.Response(&http.Response{StatusCode: 200}, nil)
			}
			requesttiming.Outcome(ctx, "success", false)
			collector.Finish(200, false)
			if scenario == "truncated" {
				observation.snapshot.Truncated = true
			}
			finished := time.Now()
			probe := availabilityProbeResult(started, finished, observation, true, false, nil)
			if scenario == "messages-public-json" || scenario == "gemini-public-json" {
				raw, encodeErr := json.Marshal(probe)
				require.NoError(t, encodeErr)
				var public AvailabilityProbeResult
				require.NoError(t, json.Unmarshal(raw, &public))
				probe = &public
			}
			cfg := &PelicanTestConfig{QuestionKind: "candy", ModelID: "wire-model", AvailabilityResult: probe,
				Quality: &QualityPolicy{Action: QualityActionObserveOnly, ExpectedAnswer: "42"}}
			result := &ScheduledTestResult{Status: "failed", ErrorMessage: "answer_mismatch", StartedAt: started, FinishedAt: finished, PelicanConfig: cfg}
			recordQualityMeasurement(&ScheduledTestPlan{AccountID: account.ID, PelicanConfig: cfg}, result)
			if scenario == "http" || scenario == "tls-adapter" || scenario == "managed" || scenario == "changed-during-send" || scenario == "group" || scenario == "messages" || scenario == "gemini" {
				require.NotNil(t, result.QualityRouteEvidence)
				require.Equal(t, QualityRouteEvidenceVersion, result.QualityRouteEvidence.Version)
				require.True(t, result.QualityRouteEvidence.MatchesResult(result))
				require.Equal(t, QualityRouteEvidenceVersion, probe.RouteEvidenceVersionFor(account.ID, originalRoute))
				for _, version := range []int{0, 1, QualityRouteEvidenceVersion, QualityRouteEvidenceVersion + 1} {
					evidence := *result.QualityRouteEvidence
					evidence.Version = version
					require.Equal(t, version == 1 || version == QualityRouteEvidenceVersion, evidence.MatchesResult(result), "proof version %d", version)
				}
				decoded, decodeErr := hex.DecodeString(result.QualityRouteEvidence.Fingerprint)
				require.NoError(t, decodeErr)
				require.Equal(t, originalRoute[:], decoded, "freeze the send configuration, never re-read it after the call")
			} else {
				require.Nil(t, result.QualityRouteEvidence)
				require.Zero(t, probe.RouteEvidenceVersionFor(account.ID, originalRoute))
			}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			for _, private := range []string{"route-fixture-secret", "private-grant", "fingerprint", "connection_revision", "_quality_observed_route"} {
				require.NotContains(t, string(raw), private)
			}
			switch scenario {
			case "synthetic-response":
				require.Zero(t, calls.Load())
			case "redirect":
				require.EqualValues(t, 2, calls.Load())
			default:
				require.EqualValues(t, 1, calls.Load())
			}
		})
	}
}

func TestQualityMeasurementRouteManagedSocket(t *testing.T) {
	for _, scenario := range []string{"bound", "revision-changed", "unprepared"} {
		t.Run(scenario, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				conn, err := coderws.Accept(w, request, nil)
				if err != nil {
					return
				}
				defer func() { _ = conn.CloseNow() }()
				ctx, cancel := context.WithTimeout(request.Context(), 5*time.Second)
				defer cancel()
				if _, _, err = conn.Read(ctx); err == nil {
					_ = conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.completed"}`))
				}
			}))
			t.Cleanup(server.Close)
			account := &Account{ID: 901, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "socket-fixture-secret", "base_url": server.URL},
				Extra:       map[string]any{"openai_connections_managed": true}, AuthConnectionID: "private-socket-grant", AuthConnectionRevision: 7}
			parent := AccountRouteFingerprint(account)
			if scenario != "unprepared" {
				account.AuthConnectionParentRoute = &parent
			}
			target := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/responses"
			headers := http.Header{"Authorization": {"Bearer socket-fixture-secret"}}
			gateway := &OpenAIGatewayService{}
			binding := gateway.bindOpenAIWSHandshake(account, "wire-model", headers, target)
			wire, _, _, err := newDefaultOpenAIWSClientDialer().Dial(t.Context(), target, headers, "")
			require.NoError(t, err)
			t.Cleanup(func() { _ = assertions.Type[openAIWSForceCloser](t, wire).CloseNow() })
			if scenario == "revision-changed" {
				account.AuthConnectionRevision++
			}
			started := time.Now()
			collector := requesttiming.New(started, 0)
			observation := &availabilityProbeObservation{}
			collector.WhenFinished(func(snapshot requesttiming.Snapshot) { observation.snapshot = &snapshot })
			ctx := context.WithValue(requesttiming.With(t.Context(), collector), availabilityProbeSnapshotKey{}, observation)
			ctx, written, finish := beginAvailabilityWSProbe(ctx, account, target)
			payload := json.RawMessage(`{"type":"response.create","model":"wire-model","input":"sample"}`)
			require.NoError(t, wire.WriteJSON(ctx, payload))
			written(&openAIWSConn{ws: wire, turnBinding: binding}, payload)
			_, err = wire.ReadMessage(ctx)
			require.NoError(t, err)
			finish(nil)
			requesttiming.Outcome(ctx, "success", false)
			collector.Finish(200, false)
			finished := time.Now()
			cfg := &PelicanTestConfig{QuestionKind: "candy", ModelID: "wire-model", Quality: &QualityPolicy{Action: QualityActionObserveOnly},
				AvailabilityResult: availabilityProbeResult(started, finished, observation, true, false, nil)}
			result := &ScheduledTestResult{StartedAt: started, FinishedAt: finished, PelicanConfig: cfg}
			recordQualityMeasurement(&ScheduledTestPlan{AccountID: account.ID, PelicanConfig: cfg}, result)
			if scenario == "bound" {
				require.NotNil(t, result.QualityRouteEvidence)
				require.Equal(t, QualityRouteEvidenceVersion, result.QualityRouteEvidence.Version)
				require.Equal(t, "private-socket-grant", result.QualityRouteEvidence.ConnectionID)
				require.EqualValues(t, 7, result.QualityRouteEvidence.ConnectionRevision)
				require.True(t, result.QualityRouteEvidence.MatchesResult(result))
				require.Equal(t, QualityRouteEvidenceVersion, cfg.AvailabilityResult.RouteEvidenceVersionFor(account.ID, parent))
			} else {
				require.Nil(t, result.QualityRouteEvidence, "a live physical socket cannot repair missing or changed grant ownership")
			}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "private-socket-grant")
			require.NotContains(t, string(raw), "socket-fixture-secret")
		})
	}
}

func TestQualityMeasurementFaultFenceUsesOnlyMatchingClaim(t *testing.T) {
	for _, scenario := range []string{"claimed", "legacy", "different-round", "negative", "undeclared", "transport-forgery"} {
		t.Run(scenario, func(t *testing.T) {
			plan, result := qualityMeasurementFixture()
			plan.AccountID = 901
			plan.PelicanConfig.Quality.EvidenceValidForSeconds = 60
			version, forged := int64(2), int64(99)
			round := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
			plan.QualityFaultVersion, plan.QualityFaultRound, result.QualityRoundID = &version, round, round
			result.PelicanConfig.AvailabilityResult.route = &QualityRouteEvidence{Version: 1, AccountID: 901, Fingerprint: strings.Repeat("a", 64), FaultVersion: &forged, FaultRound: "transport-forged-round"}
			switch scenario {
			case "legacy", "transport-forgery":
				plan.QualityFaultVersion = nil
			case "different-round":
				result.QualityRoundID = "other-round"
			case "negative":
				version = -1
			case "undeclared":
				plan.PelicanConfig.Quality.EvidenceValidForSeconds = 0
			}
			recordQualityMeasurement(plan, result)
			require.NotNil(t, result.QualityRouteEvidence)
			if scenario == "claimed" {
				require.EqualValues(t, 2, *result.QualityRouteEvidence.FaultVersion)
				require.Equal(t, round, result.QualityRouteEvidence.FaultRound)
				version++
				require.EqualValues(t, 2, *result.QualityRouteEvidence.FaultVersion, "freeze the value instead of aliasing a reusable plan pointer")
			} else {
				require.Nil(t, result.QualityRouteEvidence.FaultVersion)
				require.Empty(t, result.QualityRouteEvidence.FaultRound)
			}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "fault_version")
			require.NotContains(t, string(raw), "fault_round")
		})
	}
}
