package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/upstreamstats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type responseMonitoringBudgetRepo struct {
	service.MonitoringProbeBudgetRepository
	err error
}

func (r responseMonitoringBudgetRepo) Acquire(context.Context, service.MonitoringProbeBudgetRequest) (string, error) {
	return "", r.err
}

func TestAccountHTTPResponseMonitoringBudgetStopsPhysicalSend(t *testing.T) {
	denial := &service.MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_minute", RetryAt: time.Now().Add(time.Minute)}
	budget := service.NewMonitoringProbeBudgetService(responseMonitoringBudgetRepo{err: denial})
	var sent int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	transport := &accountResponseTransport{base: server.Client().Transport}
	req, err := http.NewRequestWithContext(budget.Context(t.Context(), server.URL, false), http.MethodGet, server.URL+"/api/status", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer fixture-budget-key")
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.True(t, errors.Is(err, denial), "budget denial must reach the scheduling caller: %v", err)
	require.Zero(t, sent, "an exhausted probe budget must stop the physical request")
}

func TestAccountHTTPResponseCapturesPhysicalRequestScope(t *testing.T) {
	for _, tlsMode := range []bool{false, true} {
		t.Run(fmt.Sprint(tlsMode), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.Contains(t, string(body), "private-fixture-prompt")
				w.WriteHeader(502)
			}))
			defer server.Close()
			_, send := lifecycleClient(t, server, tlsMode)
			collector := requesttiming.New(time.Now(), 0)
			for _, model := range []string{"first-wire-model", "second-wire-model"} {
				req, err := http.NewRequestWithContext(requesttiming.With(t.Context(), collector), "POST", server.URL+"/v1/responses", strings.NewReader(`{"model":"`+model+`","stream":true,"service_tier":"priority","reasoning":{"effort":"high"},"input":"private-fixture-prompt"}`))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer private-fixture-credential")
				req, _ = requesttiming.StartAttempt(req, 1, 0)
				requesttiming.RecordAccountRoute(req.Context(), [32]byte{1})
				resp, err := send(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
			}
			collector.Finish(502, false)
			collector.WhenFinished(func(s requesttiming.Snapshot) {
				physical := requesttiming.DerivePhysicalUpstream(s)
				raw, err := json.Marshal(physical)
				require.NoError(t, err)
				require.NotContains(t, string(raw), "private-fixture")
				var out struct {
					Attempts []struct {
						UpstreamRequest requesttiming.UpstreamRequestObservation `json:"upstream_request"`
					}
				}
				require.NoError(t, json.Unmarshal(raw, &out))
				require.Len(t, out.Attempts, 2)
				for i, model := range []string{"first-wire-model", "second-wire-model"} {
					require.Equal(t, "observed", out.Attempts[i].UpstreamRequest.Status)
					require.Equal(t, model, out.Attempts[i].UpstreamRequest.Model)
					require.Equal(t, "priority", out.Attempts[i].UpstreamRequest.ServiceTier)
					require.Equal(t, "high", out.Attempts[i].UpstreamRequest.ReasoningEffort)
					require.True(t, out.Attempts[i].UpstreamRequest.Stream)
				}
			})
		})
	}
}

func TestAccountHTTPResponseProviderUsageReceiptFollowsFinalSend(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.Header.Get("Authorization") {
		case "Bearer first-fixture-key":
			w.Header().Set(service.ProviderUsageIDHeader, "first-receipt")
		case "Bearer final-fixture-key":
			w.Header().Set(service.ProviderUsageIDHeader, "final-receipt")
		default:
			t.Error("unexpected fixture authorization")
		}
		if r.URL.Path == "/v1/responses/compact" {
			w.Header().Add(service.ProviderUsageIDHeader, "duplicate")
		}
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(server.Close)
	local, err := url.Parse(server.URL)
	require.NoError(t, err)
	transport, ok := server.Client().Transport.(*http.Transport)
	require.True(t, ok)
	base := transport.Clone()
	base.TLSClientConfig.ServerName = local.Hostname()
	base.Proxy = nil
	base.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, local.Host)
	}
	t.Cleanup(base.CloseIdleConnections)
	client := &http.Client{Transport: &accountResponseTransport{base: base}}
	const site = "https://fixture.invalid"
	for _, tc := range []struct {
		name, suffix string
		verified     bool
	}{
		{"final Responses only", "/v1/responses", true},
		{"final Chat only", "/v1/chat/completions", true},
		{"final Messages only", "/v1/messages", true},
		{"tenant path", "/tenant/v1/responses", false},
		{"query", "/v1/responses?tenant=b", false},
		{"ambiguous header", "/v1/responses/compact", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			c := requesttiming.New(start, 0)
			ctx := requesttiming.With(t.Context(), c)
			send := func(id int64, key, model, path string) {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://FIXTURE.invalid:443"+path, strings.NewReader(`{"model":"`+model+`"}`))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+key)
				req, _ = requesttiming.StartAttempt(req, id, 0)
				req, trace := requesttiming.StartTransport(req)
				resp, err := client.Do(req)
				require.NoError(t, err)
				trace.Response(resp, nil)
				_, err = io.Copy(io.Discard, resp.Body)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
			}
			send(11, "first-fixture-key", "first-model", "/v1/responses")
			send(12, "final-fixture-key", "final-model", tc.suffix)
			c.Finish(http.StatusOK, false)
			c.WhenFinished(func(s requesttiming.Snapshot) {
				got := requesttiming.DeriveProviderUsageReceipt(s)
				if !tc.verified {
					require.Nil(t, got, "an earlier attempt cannot supply the receipt")
					return
				}
				require.NotNil(t, got, "the final physical response must supply the receipt")
				require.EqualValues(t, 12, got.AccountID)
				require.Equal(t, providerProfitDigest(site), got.OriginHash)
				require.Equal(t, config.UpstreamKeyFingerprint("final-fixture-key"), got.CredentialFingerprint)
				require.Equal(t, providerProfitDigest("final-receipt"), got.RequestHash)
				require.Equal(t, providerProfitDigest("final-model"), got.ModelHash)
				require.GreaterOrEqual(t, got.SentAtUS, start.UnixMicro())
				require.LessOrEqual(t, got.SentAtUS, time.Now().UnixMicro())
			})
		})
	}
}

func TestAccountHTTPResponseNativeAndTLSFilters(t *testing.T) {
	original := upstreamstats.Default
	upstreamstats.Default = upstreamstats.NewStore(100, time.Now())
	defer func() { upstreamstats.Default = original }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer server.Close()
	client := NewHTTPUpstream(nil)
	since := time.Now()
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		for _, path := range []string{"/v1/messages", "/v1/models", "/v1/responses", "/v1/chat/completions", "/v1beta/models/synthetic:streamGenerateContent"} {
			req, err := http.NewRequest(method, server.URL+path, nil)
			require.NoError(t, err)
			resp, err := client.DoWithTLS(req, "", 90001, 1, &tlsfingerprint.Profile{Name: "http-fixture"})
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
		}
	}
	got := upstreamstats.Default.Snapshot([]int64{90001, 90002}, since, time.Now())
	require.Equal(t, int64(4), got[90001].Total, "only inference POSTs; upstream HTTP auth failures count because they reached upstream")
	require.Equal(t, int64(4), got[90001].Failures)
	require.Nil(t, got[90002].Percent)
}

func TestAccountHTTPResponseExcludesLocalAndNetworkFailures(t *testing.T) {
	original := upstreamstats.Default
	upstreamstats.Default = upstreamstats.NewStore(100, time.Now())
	defer func() { upstreamstats.Default = original }()
	client := NewHTTPUpstream(nil)
	since := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("local host rejection must not send")
		w.WriteHeader(500)
	}))
	defer server.Close()
	ctx := service.WithHTTPUpstreamPublicHostsOnly(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/messages", nil)
	require.NoError(t, err)
	_, err = client.Do(req, "", 90003, 1)
	require.Error(t, err)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	req, err = http.NewRequestWithContext(canceled, http.MethodPost, server.URL+"/v1/messages", nil)
	require.NoError(t, err)
	_, err = client.Do(req, "", 90003, 1)
	require.Error(t, err)
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	req, err = http.NewRequest(http.MethodPost, closed.URL+"/v1/responses", nil)
	require.NoError(t, err)
	_, err = client.Do(req, "", 90003, 1)
	require.Error(t, err)
	got := upstreamstats.Default.Snapshot([]int64{90003}, since, time.Now())[90003]
	require.Zero(t, got.Total)
	require.Nil(t, got.Percent)
}

func TestAccountHTTPResponseFingerprintedTLS(t *testing.T) {
	original := upstreamstats.Default
	upstreamstats.Default = upstreamstats.NewStore(100, time.Now())
	defer func() { upstreamstats.Default = original }()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer server.Close()
	_, send := lifecycleClient(t, server, true)
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/messages", nil)
	require.NoError(t, err)
	since := time.Now()
	resp, err := send(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	got := upstreamstats.Default.Snapshot([]int64{1}, since, time.Now())[1]
	require.Equal(t, int64(1), got.Total)
	require.NotNil(t, got.Percent)
	require.Zero(t, *got.Percent)
}

func TestAccountHTTPResponseCancellationHeaderBoundary(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		sendHeaders bool
		status      int
	}{
		{name: "before_headers", status: http.StatusServiceUnavailable},
		{name: "after_success_headers", sendHeaders: true, status: http.StatusOK},
		{name: "after_error_headers", sendHeaders: true, status: http.StatusServiceUnavailable},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			original := upstreamstats.Default
			upstreamstats.Default = upstreamstats.NewStore(100, time.Now())
			defer func() { upstreamstats.Default = original }()
			entered := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				if scenario.sendHeaders {
					// Keep the body incomplete so cancellation causes a real read
					// failure after RoundTrip has returned the response headers.
					w.Header().Set("Content-Length", "32")
					w.WriteHeader(scenario.status)
					_ = http.NewResponseController(w).Flush()
				}
				<-r.Context().Done()
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/messages", nil)
			require.NoError(t, err)
			client := NewHTTPUpstream(nil)
			since := time.Now()
			type response struct {
				resp *http.Response
				err  error
			}
			done := make(chan response, 1)
			go func() {
				resp, err := client.Do(req, "", 90004, 1)
				done <- response{resp, err}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("loopback request did not reach the server before cancellation")
			}
			if !scenario.sendHeaders {
				cancel()
			}
			result := <-done
			if scenario.sendHeaders {
				require.NoError(t, result.err)
				require.Equal(t, scenario.status, result.resp.StatusCode)
				before := upstreamstats.Default.Snapshot([]int64{90004}, since, time.Now())[90004]
				require.Equal(t, int64(1), before.Total)
				cancel()
				_, readErr := io.ReadAll(result.resp.Body)
				require.ErrorIs(t, readErr, context.Canceled)
				require.NoError(t, result.resp.Body.Close())
				after := upstreamstats.Default.Snapshot([]int64{90004}, since, time.Now())[90004]
				require.Equal(t, before, after, "cancellation/body failure must not retract an observed HTTP status")
				if scenario.status >= 400 {
					require.Equal(t, int64(1), after.Failures)
				} else {
					require.Zero(t, after.Failures)
				}
			} else {
				require.ErrorIs(t, result.err, context.Canceled)
				require.Nil(t, result.resp)
				got := upstreamstats.Default.Snapshot([]int64{90004}, since, time.Now())[90004]
				require.Zero(t, got.Total)
				require.Nil(t, got.Percent)
			}
		})
	}
}

var _ service.HTTPUpstream = (*httpUpstreamService)(nil)

func TestHTTPUpstreamTimingCapturesFinalCredential(t *testing.T) {
	for _, withTLS := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "fingerprinted_tls"}[withTLS], func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "Bearer timing-wire-fixture", r.Header.Get("Authorization"))
				_, _ = w.Write([]byte("ok"))
			}))
			defer server.Close()
			_, send := lifecycleClient(t, server, withTLS)
			c := requesttiming.New(time.Now(), 0)
			req, err := http.NewRequestWithContext(requesttiming.With(t.Context(), c), http.MethodPost, server.URL+"/v1/responses", nil)
			require.NoError(t, err)
			req, outer := requesttiming.StartAttempt(req, 1, 0)
			req.Header.Set("Authorization", "Bearer timing-wire-fixture")
			resp, err := send(req)
			outer.Response(resp, err)
			require.NoError(t, err)
			_, err = io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			c.Finish(200, false)
			c.WhenFinished(func(s requesttiming.Snapshot) {
				require.Len(t, s.Attempts, 2)
				raw, marshalErr := json.Marshal(s.Attempts[1])
				require.NoError(t, marshalErr)
				var attempt map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(raw, &attempt))
				require.Contains(t, attempt, "upstream_credential")
				require.JSONEq(t, `{"status":"observed","source":"http_transport_handoff","fingerprint":"`+config.UpstreamKeyFingerprint("timing-wire-fixture")+`"}`, string(attempt["upstream_credential"]))
				require.NotContains(t, string(raw), "timing-wire-fixture")
			})
		})
	}
}

func TestHTTPUpstreamTimingCredentialSources(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer server.Close()
	client := NewHTTPUpstream(nil)
	for _, tc := range []struct {
		name        string
		headers     http.Header
		query       string
		status      string
		fingerprint string
	}{
		{"bearer", http.Header{"Authorization": {"Bearer shared-timing-fixture"}}, "", "observed", config.UpstreamKeyFingerprint("shared-timing-fixture")},
		{"wire_casing", http.Header{"x-api-key": {"shared-timing-fixture"}}, "", "observed", config.UpstreamKeyFingerprint("shared-timing-fixture")},
		{"query", nil, "?api_key=shared-timing-fixture", "observed", config.UpstreamKeyFingerprint("shared-timing-fixture")},
		{"duplicate", http.Header{"Authorization": {"Bearer shared-timing-fixture"}, "X-Api-Key": {"shared-timing-fixture"}}, "", "observed", config.UpstreamKeyFingerprint("shared-timing-fixture")},
		{"different", http.Header{"Authorization": {"Bearer shared-timing-fixture"}, "X-Api-Key": {"different-fixture"}}, "", "ambiguous", ""},
		{"unverified", http.Header{"Authorization": {"AgentAssertion invalid-fixture"}}, "", "unverified", ""},
		{"missing", nil, "", "no_credential", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := requesttiming.New(time.Now(), 0)
			req, err := http.NewRequestWithContext(requesttiming.With(t.Context(), c), http.MethodPost, server.URL+"/v1/responses"+tc.query, nil)
			require.NoError(t, err)
			req, outer := requesttiming.StartAttempt(req, 7, 0)
			if tc.headers != nil {
				req.Header = tc.headers
			}
			resp, err := client.Do(req, "", 7, 1)
			outer.Response(resp, err)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			c.Finish(200, false)
			c.WhenFinished(func(s requesttiming.Snapshot) {
				require.Equal(t, &requesttiming.UpstreamCredentialObservation{Status: tc.status, Source: "http_transport_handoff", Fingerprint: tc.fingerprint}, s.Attempts[1].UpstreamCredential)
			})
		})
	}
}
