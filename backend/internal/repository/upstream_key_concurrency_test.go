package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func upstreamKeyTestConfig(revision int64, limit int) *config.Config {
	cfg := &config.Config{}
	cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: revision, Limits: map[string]int{config.UpstreamKeyFingerprint("supplier-fixture"): limit}}
	return cfg
}

func TestUpstreamKeyFinalHTTPAdmissionGuard(t *testing.T) {
	for _, path := range []string{"native", "tls", "regional", "astra"} {
		t.Run(path, func(t *testing.T) {
			redisServer := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
			t.Cleanup(func() { require.NoError(t, client.Close()) })
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sends.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)
			cfg := upstreamKeyTestConfig(1, 1)
			target := server.URL + "/v1/responses"
			if path == "regional" {
				regional := regionalHTTPConfig(t, server.URL, "fixture.vendor.test")
				cfg.Gateway.UpstreamRouting = regional.Gateway.UpstreamRouting
				target = "http://fixture.vendor.test/v1/responses"
			}
			cfg.Gateway.CodexGatewayPin.Enabled = path == "astra"
			upstream := newHTTPUpstream(cfg, nil, client, nil)
			var core *httpUpstreamService
			if routed, ok := upstream.(*astraRoutingUpstream); ok {
				core, ok = routed.delegate.(*httpUpstreamService)
				require.True(t, ok)
			} else {
				var ok bool
				core, ok = upstream.(*httpUpstreamService)
				require.True(t, ok)
			}
			marker := errors.New("local final admission fixture")
			refuse, checks := true, 0
			ctx := service.WithHTTPUpstreamSendGuard(t.Context(), func(context.Context) error {
				checks++
				require.EqualValues(t, 1, client.ZCard(t.Context(), upstreamKeySlotKeyPrefix+config.UpstreamKeyFingerprint("supplier-fixture")).Val(), "final admission must follow exact Key acquisition")
				core.mu.RLock()
				clients := len(core.clients)
				core.mu.RUnlock()
				require.Positive(t, clients, "final admission must follow client preparation")
				if refuse {
					return marker
				}
				return nil
			})
			request := func(url string) *http.Request {
				r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("{}"))
				require.NoError(t, err)
				r.Header.Set("Authorization", "Bearer supplier-fixture")
				return r
			}
			var response *http.Response
			var err error
			if path == "tls" {
				// Any TLS handshake would be incorrect here. The fixture serves
				// plain HTTP; rejection must precede even its first network send.
				response, err = upstream.DoWithTLS(request(strings.Replace(target, "http:", "https:", 1)), "", 11, 1, &tlsfingerprint.Profile{Name: "test"})
			} else {
				response, err = upstream.Do(request(target), "", 11, 1)
			}
			require.ErrorIs(t, err, marker)
			require.Nil(t, response)
			require.Equal(t, 1, checks)
			require.Zero(t, sends.Load())
			require.Zero(t, client.ZCard(t.Context(), upstreamKeySlotKeyPrefix+config.UpstreamKeyFingerprint("supplier-fixture")).Val(), "a refused first send must return its exact shared member")
			for _, entry := range core.clients {
				require.Zero(t, atomic.LoadInt64(&entry.inFlight), "local refusal must release the prepared client")
			}
			require.NoError(t, ctx.Err(), "releasing transport admission must not cancel its parent")
			refuse = false
			response, err = upstream.Do(request(target), "", 11, 1)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			require.Equal(t, 2, checks)
			require.EqualValues(t, 1, sends.Load())
			require.Zero(t, client.ZCard(t.Context(), upstreamKeySlotKeyPrefix+config.UpstreamKeyFingerprint("supplier-fixture")).Val())
		})
	}
}

func TestAsyncVideoKeyGuardAtFinalHTTPAdmission(t *testing.T) {
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	var sends, redirected atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/destination", http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == "/destination" {
			redirected.Add(1)
		}
		_, _ = io.WriteString(w, `{"id":"queued"}`)
	}))
	t.Cleanup(server.Close)

	for _, astra := range []bool{false, true} {
		t.Run(fmt.Sprintf("astra=%v", astra), func(t *testing.T) {
			cfg := upstreamKeyTestConfig(1, 1)
			cfg.Gateway.CodexGatewayPin.Enabled = astra
			transport := newHTTPUpstream(cfg, nil, client, nil)
			guard, ok := transport.(service.AsyncVideoKeyGuard)
			require.True(t, ok)
			require.True(t, guard.SupportsAsyncVideoKeyGuard())
			request := func(path, authorization string) *http.Request {
				req, err := http.NewRequestWithContext(service.WithAsyncVideoKeyGuard(t.Context(), true), http.MethodPost, server.URL+path, strings.NewReader("{}"))
				require.NoError(t, err)
				if authorization != "" {
					req.Header.Set("Authorization", authorization)
				}
				return req
			}
			before := sends.Load()
			for _, auth := range []string{"Bearer supplier-fixture", "Custom unknown", ""} {
				resp, err := transport.Do(request("/create", auth), "", 1, 1)
				require.Nil(t, resp)
				require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
			}
			multi := request("/create", "Bearer other-fixture")
			multi.Header.Set("X-Api-Key", "supplier-fixture")
			resp, err := transport.Do(multi, "", 1, 1)
			require.Nil(t, resp)
			require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
			unverified := request("/create", "Bearer other-fixture")
			unverified.Header.Add("Authorization", "AgentAssertion invalid-fixture")
			resp, err = transport.Do(unverified, "", 1, 1)
			require.Nil(t, resp)
			require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
			require.Equal(t, before, sends.Load(), "restricted and unknown credentials must not send")
			require.Zero(t, client.ZCard(t.Context(), upstreamKeySlotKeyPrefix+config.UpstreamKeyFingerprint("supplier-fixture")).Val(), "a refusal must release its provisional slot")

			resp, err = transport.Do(request("/redirect", "Bearer other-fixture"), "", 1, 1)
			require.NoError(t, err)
			require.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
			require.NoError(t, resp.Body.Close())
			require.Zero(t, redirected.Load(), "a redirect must not bypass final credential admission")
			ordinary, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/create", strings.NewReader("{}"))
			require.NoError(t, err)
			ordinary.Header.Set("Authorization", "Bearer supplier-fixture")
			resp, err = transport.Do(ordinary, "", 1, 1)
			require.NoError(t, err, "ordinary HTTP can use the released slot")
			require.NoError(t, resp.Body.Close())
		})
	}
	withoutLimiter := &httpUpstreamService{}
	required := httptest.NewRequest(http.MethodPost, "/create", nil)
	required = required.WithContext(service.WithAsyncVideoKeyGuard(required.Context(), true))
	_, _, err := withoutLimiter.BeginUpstreamKeyRequest(required)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
	optional := httptest.NewRequest(http.MethodPost, "/create", nil)
	optional = optional.WithContext(service.WithAsyncVideoKeyGuard(optional.Context(), false))
	_, finish, err := withoutLimiter.BeginUpstreamKeyRequest(optional)
	require.NoError(t, err)
	finish(nil, nil)
	missingDelegate := &astraRoutingUpstream{}
	require.False(t, missingDelegate.SupportsAsyncVideoKeyGuard())
}

func TestAsyncVideoKeyGuardCapabilityRequiresDurableAuthority(t *testing.T) {
	for _, tc := range []struct {
		name          string
		limiter       *upstreamKeyLimiter
		wantSupported bool
	}{
		{name: "unconfigured legacy transport", wantSupported: true},
		{name: "regional authority missing", limiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{}}, wantSupported: false},
		{name: "regional primary", limiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{primary: &slots.Primary{DB: &sql.DB{}}}}, wantSupported: true},
		{name: "regional follower", limiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{local: &slots.Local{DB: &sql.DB{}, Region: "us"}}}, wantSupported: true},
		{name: "regional database missing", limiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{local: &slots.Local{Region: "us"}}}, wantSupported: false},
		{name: "regional identity missing", limiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{local: &slots.Local{DB: &sql.DB{}}}}, wantSupported: false},
		{name: "regional identity padded", limiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{local: &slots.Local{DB: &sql.DB{}, Region: " us "}}}, wantSupported: false},
		{name: "regional dual authority", limiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{primary: &slots.Primary{DB: &sql.DB{}}, local: &slots.Local{DB: &sql.DB{}, Region: "us"}}}, wantSupported: false},
		{name: "regional runtime failed", limiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{}}, wantSupported: false},
		{name: "invalid policy", limiter: &upstreamKeyLimiter{err: service.ErrUpstreamKeyPolicy}, wantSupported: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "regional runtime failed" {
				tc.limiter.regional.runtimeFailed.Store(true)
			}
			upstream := &httpUpstreamService{upstreamKeyLimiter: tc.limiter}
			require.Equal(t, tc.wantSupported, upstream.SupportsAsyncVideoKeyGuard())
		})
	}
}

func TestUpstreamKeyHTTPAdmissionSharedLifetime(t *testing.T) {
	server := miniredis.RunT(t)
	first := redis.NewClient(&redis.Options{Addr: server.Addr()})
	second := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, first.Close()); require.NoError(t, second.Close()) })
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	a := newHTTPUpstream(upstreamKeyTestConfig(1, 1), nil, first, nil)
	b := newHTTPUpstream(upstreamKeyTestConfig(1, 1), nil, second, nil)
	request := func(credential string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upstream.URL+"/v1/responses", strings.NewReader("{}"))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+credential)
		return req
	}
	response, err := a.Do(request("supplier-fixture"), "", 10, 8)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, response.Body.Close()) })
	blocked, err := b.Do(request("supplier-fixture"), "", 20, 100)
	require.Nil(t, blocked)
	require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity)
	require.EqualValues(t, 1, requests.Load(), "full Key must not send a second upstream request")
	other, err := b.Do(request("different-fixture"), "", 30, 8)
	require.NoError(t, err, "unconfigured credential remains independent")
	require.NoError(t, other.Body.Close())
	require.NoError(t, response.Body.Close())
	next, err := b.Do(request("supplier-fixture"), "", 20, 100)
	require.NoError(t, err)
	require.NoError(t, next.Body.Close())
	require.Zero(t, first.ZCard(t.Context(), "concurrency:upstream_key:slots:"+config.UpstreamKeyFingerprint("supplier-fixture")).Val())
}

func TestBedrockSignedHTTPSharesKeyCapacity(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	testBedrockSignedHTTPSharesKeyCapacity(t, client)
}

func testBedrockSignedHTTPSharesKeyCapacity(t *testing.T, client *redis.Client) {
	t.Helper()
	const id = "AKIDEXAMPLE12345"
	var sends atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		sends.Add(1)
		_, _ = io.WriteString(w, "started")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		<-req.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	cfg := &config.Config{}
	cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{config.UpstreamAWSAccessKeyFingerprint(id): 1}}
	transport := newHTTPUpstream(cfg, nil, client, nil)
	signed := func(keyID, region string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upstream.URL+"/bedrock", strings.NewReader(`{}`))
		require.NoError(t, err)
		err = service.NewBedrockSigner(keyID, "fixture-secret-not-a-real-key", "fixture-session", region).SignRequest(t.Context(), req, []byte(`{}`))
		require.NoError(t, err)
		return req
	}
	first, err := transport.Do(signed(id, "us-east-1"), "", 1, 10)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, first.Body.Close()) })
	blocked, err := transport.Do(signed(id, "eu-west-1"), "", 2, 10)
	if blocked != nil {
		require.NoError(t, blocked.Body.Close())
	}
	require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity, "re-signed requests with the same access-key ID must share capacity")
	require.EqualValues(t, 1, sends.Load())
	other, err := transport.Do(signed("AKIDOTHEREXAMPLE", "us-east-1"), "", 3, 10)
	require.NoError(t, err, "another AWS key remains independent")
	require.NoError(t, other.Body.Close())
	bearer, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upstream.URL+"/bearer", strings.NewReader(`{}`))
	require.NoError(t, err)
	bearer.Header.Set("Authorization", "Bearer "+id)
	other, err = transport.Do(bearer, "", 4, 10)
	require.NoError(t, err, "an identical-looking Bearer token is a separate credential type")
	require.NoError(t, other.Body.Close())
	require.NoError(t, first.Body.Close())
	next, err := transport.Do(signed(id, "eu-west-1"), "", 2, 10)
	require.NoError(t, err)
	require.NoError(t, next.Body.Close())
	require.EqualValues(t, 4, sends.Load())
}

func TestUpstreamKeyAtomicCompetitionAndPolicyRevision(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	testUpstreamKeyCompetition(t, client)
}

func TestUpstreamKeySharedAuthorityDeduplicatesCredentials(t *testing.T) {
	for _, limit := range []int{1, 2} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			server := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: server.Addr()})
			t.Cleanup(func() { require.NoError(t, client.Close()) })
			s := &httpUpstreamService{upstreamKeyLimiter: newUpstreamKeyLimiter(upstreamKeyTestConfig(1, limit), client, nil)}
			fingerprint := config.UpstreamKeyFingerprint("supplier-fixture")
			fingerprints := []string{fingerprint, fingerprint, fingerprint}
			ctx, release, err := s.AcquireUpstreamKeySlots(t.Context(), fingerprints)
			require.NoError(t, err, "one active generation must not compete against its own duplicate credential")
			require.NotNil(t, release)
			defer release()
			require.NoError(t, ctx.Err())
			require.Equal(t, []string{fingerprint, fingerprint, fingerprint}, fingerprints, "the caller owns its handshake evidence")
			key := "concurrency:upstream_key:slots:" + fingerprint
			require.EqualValues(t, 1, client.ZCard(t.Context(), key).Val())
			release()
			release()
			require.Zero(t, client.ZCard(t.Context(), key).Val())
		})
	}
}

func TestUpstreamKeySharedAuthorityPartialFailurePreservesPeer(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	first, second := config.UpstreamKeyFingerprint("first-fixture"), config.UpstreamKeyFingerprint("second-fixture")
	cfg := upstreamKeyTestConfig(1, 1)
	cfg.Gateway.UpstreamKeyConcurrency.Limits = map[string]int{first: 1, second: 1}
	s := &httpUpstreamService{upstreamKeyLimiter: newUpstreamKeyLimiter(cfg, client, nil)}
	_, peerRelease, err := s.AcquireUpstreamKeySlots(t.Context(), []string{second})
	require.NoError(t, err)
	require.NotNil(t, peerRelease)
	defer peerRelease()
	key := "concurrency:upstream_key:slots:" + second
	peerMembers, err := client.ZRange(t.Context(), key, 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, peerMembers, 1)
	_, release, err := s.AcquireUpstreamKeySlots(t.Context(), []string{first, first, second, second})
	require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity)
	require.Nil(t, release)
	require.Zero(t, client.ZCard(t.Context(), "concurrency:upstream_key:slots:"+first).Val(), "a later refusal must roll back this attempt's earlier acquisition")
	members, err := client.ZRange(t.Context(), key, 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, peerMembers, members, "rollback must preserve the exact peer lease")
	peerRelease()
	_, release, err = s.AcquireUpstreamKeySlots(t.Context(), []string{second, first, second, first})
	require.NoError(t, err, "both credentials must be usable after recovery")
	require.NotNil(t, release)
	release()
	require.Zero(t, client.ZCard(t.Context(), key).Val())
	require.Zero(t, client.ZCard(t.Context(), "concurrency:upstream_key:slots:"+first).Val())
}

func TestUpstreamKeyUnverifiedAgentFailsClosedWithoutLeakingOtherSlots(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	var sends atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(upstream.Close)
	request := func(path string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upstream.URL+path, strings.NewReader("{}"))
		require.NoError(t, err)
		req.Header.Add("Authorization", "Bearer supplier-fixture")
		req.Header.Add("Authorization", "AgentAssertion invalid-fixture")
		return req
	}
	limited := newHTTPUpstream(upstreamKeyTestConfig(1, 1), nil, client, nil)
	response, err := limited.Do(request("/v1/responses"), "", 1, 1)
	require.Nil(t, response)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
	require.Zero(t, sends.Load())
	require.Zero(t, client.ZCard(t.Context(), upstreamKeySlotKeyPrefix+config.UpstreamKeyFingerprint("supplier-fixture")).Val())
	ordinary, ok := limited.(service.UpstreamKeyConcurrency)
	require.True(t, ok)
	_, release, err := ordinary.AcquireUpstreamKeySlots(t.Context(), []string{config.UpstreamKeyFingerprint("supplier-fixture"), config.UnverifiedUpstreamCredential})
	require.Nil(t, release)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
	require.Zero(t, client.ZCard(t.Context(), upstreamKeySlotKeyPrefix+config.UpstreamKeyFingerprint("supplier-fixture")).Val())
	persistent, ok := limited.(service.PersistentUpstreamKeyConcurrency)
	require.True(t, ok)
	lease, err := persistent.AcquirePersistentUpstreamKeySlots(t.Context(), request("/v1/realtime/calls"))
	require.Nil(t, lease)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
	legacy := newHTTPUpstream(&config.Config{}, nil, nil, nil)
	response, err = legacy.Do(request("/v1/responses"), "", 1, 1)
	require.NoError(t, err, "disabled policy retains the existing unknown-auth transport behavior")
	require.NoError(t, response.Body.Close())
	require.EqualValues(t, 1, sends.Load())
}

func TestUpstreamKeyUnknownAuthorizationFailsClosed(t *testing.T) {
	var sends atomic.Int32
	legacyHeaders := make(chan []string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		if r.URL.Path == "/legacy" {
			legacyHeaders <- append([]string(nil), r.Header.Values("Authorization")...)
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(upstream.Close)
	request := func(path string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upstream.URL+path, strings.NewReader("{}"))
		require.NoError(t, err)
		req.Header.Add("Authorization", "Bearer supplier-fixture")
		req.Header.Add("Authorization", "Custom opaque-fixture")
		return req
	}
	for _, policy := range []string{"limited", "versioned_empty"} {
		t.Run(policy, func(t *testing.T) {
			server := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: server.Addr()})
			t.Cleanup(func() { require.NoError(t, client.Close()) })
			cfg := upstreamKeyTestConfig(1, 1)
			if policy == "versioned_empty" {
				cfg.Gateway.UpstreamKeyConcurrency.Limits = nil
			}
			transport := newHTTPUpstream(cfg, nil, client, nil)
			before := sends.Load()
			response, err := transport.Do(request("/v1/responses"), "", 1, 1)
			if response != nil {
				_ = response.Body.Close()
			}
			require.Nil(t, response)
			require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
			require.Equal(t, before, sends.Load(), "unverifiable auth must be rejected before network access")
			require.Zero(t, client.ZCard(t.Context(), upstreamKeySlotKeyPrefix+config.UpstreamKeyFingerprint("supplier-fixture")).Val())
			persistent, ok := transport.(service.PersistentUpstreamKeyConcurrency)
			require.True(t, ok)
			lease, err := persistent.AcquirePersistentUpstreamKeySlots(t.Context(), request("/v1/realtime/calls"))
			require.Nil(t, lease)
			require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
		})
	}
	legacy := newHTTPUpstream(&config.Config{}, nil, nil, nil)
	before := sends.Load()
	response, err := legacy.Do(request("/legacy"), "", 1, 1)
	require.NoError(t, err, "without shared policy the original transport remains compatible")
	require.NoError(t, response.Body.Close())
	require.EqualValues(t, before+1, sends.Load())
	require.ElementsMatch(t, []string{"Bearer supplier-fixture", "Custom opaque-fixture"}, <-legacyHeaders)
}

func TestUpstreamKeyRealRedisAtomicCompetition(t *testing.T) {
	client := isolatedUpstreamKeyRedis(t)
	address := client.Options().Addr
	testUpstreamKeyCompetition(t, client)
	rawClient := redis.NewClient(&redis.Options{Addr: address, DB: 3})
	t.Cleanup(func() { require.NoError(t, rawClient.Close()) })
	testUpstreamKeyRawAuthorizationIsSharedAcrossHTTPRequests(t, rawClient)
	astraClient := redis.NewClient(&redis.Options{Addr: address, DB: 4})
	t.Cleanup(func() { require.NoError(t, astraClient.Close()) })
	testAstraSharedUpstreamKeyAuthority(t, astraClient)
	liveClient := redis.NewClient(&redis.Options{Addr: address, DB: 1})
	t.Cleanup(func() { require.NoError(t, liveClient.Close()) })
	testUpstreamKeyLivePersistence(t, liveClient, func() {})
	batchClient := redis.NewClient(&redis.Options{Addr: address, DB: 2})
	t.Cleanup(func() { require.NoError(t, batchClient.Close()) })
	testUpstreamKeyBatchPersistence(t, batchClient, func() {})
	astraBatchClient := redis.NewClient(&redis.Options{Addr: address, DB: 5})
	t.Cleanup(func() { require.NoError(t, astraBatchClient.Close()) })
	testUpstreamKeyBatchPersistence(t, astraBatchClient, func() {}, true)
	bedrockClient := redis.NewClient(&redis.Options{Addr: address, DB: 6})
	t.Cleanup(func() { require.NoError(t, bedrockClient.Close()) })
	testBedrockSignedHTTPSharesKeyCapacity(t, bedrockClient)
	searchClient := redis.NewClient(&redis.Options{Addr: address, DB: 7})
	t.Cleanup(func() { require.NoError(t, searchClient.Close()) })
	testWebSearchSharesKeyCapacity(t, searchClient)
}

// One disposable server per test; no shared development or production keys.
func isolatedUpstreamKeyRedis(t *testing.T) *redis.Client {
	t.Helper()
	binary, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("redis-server is required for this isolated adapter check")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	_, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	cmd := exec.Command(binary, "--bind", "127.0.0.1", "--port", port, "--dir", t.TempDir(), "--save", "", "--appendonly", "yes", "--appendfsync", "always", "--no-appendfsync-on-rewrite", "no", "--maxmemory-policy", "noeviction")
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	client := redis.NewClient(&redis.Options{Addr: address, MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.Eventually(t, func() bool { return client.Ping(t.Context()).Err() == nil }, 3*time.Second, 10*time.Millisecond)
	return client
}

func testWebSearchSharesKeyCapacity(t *testing.T, client *redis.Client) {
	t.Helper()
	cfg := upstreamKeyTestConfig(1, 1)
	testWebSearchCompetitionWithAuthority(t, cfg, newHTTPUpstream(cfg, nil, client, nil))
}

func testWebSearchCompetitionWithAuthority(t *testing.T, cfg *config.Config, upstream service.HTTPUpstream) {
	t.Helper()
	var sends atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	authority, ok := upstream.(service.UpstreamKeyConcurrency)
	require.True(t, ok)
	gateway := service.ProvideOpenAIGatewayService(service.OpenAIGatewayDependencies{Config: cfg, Upstream: upstream})
	t.Cleanup(gateway.StopAsyncVideoKeyReleaseRecovery)
	t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
	m := websearch.NewManager([]websearch.ProviderConfig{{Type: websearch.ProviderTypeBrave, APIKey: "supplier-fixture", ProxyURL: proxy.URL}}, nil)
	gateway.ConfigureWebSearchKeyAdmission(m, cfg)
	fingerprint := config.UpstreamKeyFingerprint("supplier-fixture")
	httpRequest, err := http.NewRequestWithContext(t.Context(), http.MethodPost, proxy.URL, strings.NewReader("{}"))
	require.NoError(t, err)
	httpRequest.Header.Set("Authorization", "Bearer supplier-fixture")
	admission, ok := upstream.(service.UpstreamKeyRequestAdmission)
	require.True(t, ok)
	_, finish, err := admission.BeginUpstreamKeyRequest(httpRequest)
	require.NoError(t, err)
	require.NotNil(t, finish)
	_, _, err = m.SearchWithBestProvider(t.Context(), websearch.SearchRequest{Query: "fixture"})
	require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity)
	require.Zero(t, sends.Load(), "the normal HTTP key lease must also block independent search")
	finish(nil, errors.New("fixture HTTP request ended"))
	_, _, err = m.SearchWithBestProvider(t.Context(), websearch.SearchRequest{Query: "fixture"})
	require.Error(t, err, "the mock proxy rejects the now-admitted request")
	require.EqualValues(t, 1, sends.Load())
	_, release, err := authority.AcquireUpstreamKeySlots(t.Context(), []string{fingerprint})
	require.NoError(t, err, "search failure must release its exact shared member")
	require.NotNil(t, release)
	release()
}

func testUpstreamKeyCompetition(t *testing.T, client *redis.Client) {
	t.Helper()
	fingerprint := config.UpstreamKeyFingerprint("supplier-fixture")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	const limit = 4
	limiter := newUpstreamKeyLimiter(upstreamKeyTestConfig(1, limit), client, nil)
	var group sync.WaitGroup
	results := make(chan *upstreamKeyLease, 32)
	errors := make(chan error, 32)
	for range 32 {
		group.Go(func() { lease, err := limiter.acquire(ctx, fingerprint, cancel); results <- lease; errors <- err })
	}
	group.Wait()
	close(results)
	close(errors)
	var leases []*upstreamKeyLease
	for lease := range results {
		if lease != nil {
			leases = append(leases, lease)
		}
	}
	defer func() {
		for _, lease := range leases {
			lease.release()
		}
	}()
	require.Len(t, leases, limit)
	for err := range errors {
		if err != nil {
			require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity)
		}
	}
	conflict := newUpstreamKeyLimiter(upstreamKeyTestConfig(1, 8), client, nil)
	_, err := conflict.acquire(ctx, fingerprint, cancel)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
	shrink := newUpstreamKeyLimiter(upstreamKeyTestConfig(2, 1), client, nil)
	_, err = shrink.acquire(ctx, fingerprint, cancel)
	require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity, "lowering policy retains existing occupancy")
	_, err = limiter.acquire(ctx, fingerprint, cancel)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy, "old process must not restore its higher limit")
	for _, lease := range leases {
		lease.release()
		lease.release()
	}
	next, err := shrink.acquire(ctx, fingerprint, cancel)
	require.NoError(t, err)
	require.NotNil(t, next)
	next.release()
}

func TestUpstreamKeyLeaseLossCancelsRequest(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	limiter := newUpstreamKeyLimiter(upstreamKeyTestConfig(1, 1), client, nil)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	lease, err := limiter.acquire(ctx, config.UpstreamKeyFingerprint("supplier-fixture"), cancel)
	require.NoError(t, err)
	defer lease.release()
	require.NoError(t, client.Del(t.Context(), lease.key).Err())
	select {
	case <-ctx.Done():
		require.ErrorIs(t, context.Cause(ctx), service.ErrUpstreamKeyLease)
	case <-time.After(7 * time.Second):
		t.Fatal("lost ownership did not cancel request")
	}
	require.Zero(t, client.ZCard(t.Context(), lease.key).Val(), "renewal must never recreate a deleted lease")
}

func TestUpstreamKeyCredentialsAndFailureBoundaries(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://fixture/v1/responses?key=query-fixture", nil)
	req.Header.Set("Authorization", "Bearer supplier-fixture")
	req.Header.Set("X-Api-Key", "supplier-fixture")
	req.Header.Set("X-Goog-Api-Key", "google-fixture")
	require.ElementsMatch(t, []string{config.UpstreamKeyFingerprint("supplier-fixture"), config.UpstreamKeyFingerprint("query-fixture"), config.UpstreamKeyFingerprint("google-fixture")}, config.UpstreamCredentialFingerprints(req))
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	s := &httpUpstreamService{upstreamKeyLimiter: newUpstreamKeyLimiter(upstreamKeyTestConfig(1, 1), client, nil)}
	_, finish, err := s.BeginUpstreamKeyRequest(req)
	require.NoError(t, err)
	finish(nil, io.ErrUnexpectedEOF)
	require.Zero(t, client.ZCard(t.Context(), "concurrency:upstream_key:slots:"+config.UpstreamKeyFingerprint("supplier-fixture")).Val())
	req.URL.Path = "/v1/realtime/calls"
	_, _, err = s.BeginUpstreamKeyRequest(req)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
	req.URL.Path = "/v1/responses"
	s.upstreamKeyLimiter = newUpstreamKeyLimiter(upstreamKeyTestConfig(1, 1), nil, nil)
	_, _, err = s.BeginUpstreamKeyRequest(req)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy, "missing shared authority must fail closed")
}

func TestUpstreamKeyCancellationReleasesOnlyOwnedLease(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	s := &httpUpstreamService{upstreamKeyLimiter: newUpstreamKeyLimiter(upstreamKeyTestConfig(1, 2), client, nil)}
	fingerprint := config.UpstreamKeyFingerprint("supplier-fixture")
	peerCtx, peerCancel := context.WithCancelCause(t.Context())
	defer peerCancel(nil)
	peer, err := s.upstreamKeyLimiter.acquire(peerCtx, fingerprint, peerCancel)
	require.NoError(t, err)
	defer peer.release()
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, "http://fixture/v1/responses", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer supplier-fixture")
	_, finish, err := s.BeginUpstreamKeyRequest(req)
	require.NoError(t, err)
	response := &http.Response{Body: io.NopCloser(strings.NewReader("done"))}
	finish(response, nil)
	cancel()
	require.Eventually(t, func() bool { return client.ZCard(t.Context(), peer.key).Val() == 1 }, time.Second, time.Millisecond)
	require.NoError(t, client.ZScore(t.Context(), peer.key, peer.member).Err())
	require.NoError(t, response.Body.Close())
	require.NoError(t, response.Body.Close())
}

// The Anthropic request builder intentionally emits raw lowercase authorization.
// Exercise the real HTTP transport, not just the fingerprint helper.
func TestUpstreamKeyRawAuthorizationIsSharedAcrossHTTPRequests(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	testUpstreamKeyRawAuthorizationIsSharedAcrossHTTPRequests(t, client)
}

func testUpstreamKeyRawAuthorizationIsSharedAcrossHTTPRequests(t *testing.T, client *redis.Client) {
	t.Helper()
	var sends atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		_, _ = io.WriteString(w, "started")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	s := newHTTPUpstream(upstreamKeyTestConfig(1, 1), nil, client, nil)
	request := func(raw bool) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upstream.URL, strings.NewReader("{}"))
		require.NoError(t, err)
		if raw {
			req.Header["authorization"] = []string{"Bearer supplier-fixture"}
		} else {
			req.Header.Set("Authorization", "Bearer supplier-fixture")
		}
		return req
	}
	first, err := s.Do(request(true), "", 1, 3)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, first.Body.Close()) })
	blocked, err := s.Do(request(false), "", 2, 3)
	if blocked != nil {
		require.NoError(t, blocked.Body.Close())
	}
	require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity)
	require.EqualValues(t, 1, sends.Load())
	require.NoError(t, first.Body.Close())
	next, err := s.Do(request(false), "", 2, 3)
	require.NoError(t, err)
	require.NoError(t, next.Body.Close())
	require.EqualValues(t, 2, sends.Load())
}

func TestUpstreamKeyCapacityReadOnlyContract(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	transport := newHTTPUpstream(upstreamKeyTestConfig(1, 2), nil, client, nil)
	reader, ok := transport.(interface {
		ReadUpstreamKeyCapacity(context.Context, []string) (map[string]service.UpstreamKeyCapacity, error)
	})
	require.True(t, ok, "the native capacity authority must offer a non-acquiring read")
	fp := config.UpstreamKeyFingerprint("supplier-fixture")
	capacity, err := reader.ReadUpstreamKeyCapacity(t.Context(), []string{fp, fp})
	require.NoError(t, err)
	require.Len(t, capacity, 1)
	require.Equal(t, "unknown", capacity[fp].State)
	require.Empty(t, server.Keys(), "reading cannot publish a missing policy")
}

func TestUpstreamKeyCapacityReadOnlyCountsAndPolicy(t *testing.T) {
	for _, decorated := range []bool{false, true} {
		t.Run(fmt.Sprint(decorated), func(t *testing.T) {
			server := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: server.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			testUpstreamKeyCapacityReadOnlyCountsAndPolicy(t, client, decorated)
		})
	}
}

func testUpstreamKeyCapacityReadOnlyCountsAndPolicy(t *testing.T, client *redis.Client, decorated bool) {
	t.Helper()
	cfg := upstreamKeyTestConfig(4, 2)
	cfg.Gateway.CodexGatewayPin.Enabled = decorated
	transport := newHTTPUpstream(cfg, nil, client, nil)
	reader, ok := transport.(service.UpstreamKeyCapacityReader)
	require.True(t, ok)
	fp := config.UpstreamKeyFingerprint("supplier-fixture")
	other := config.UpstreamKeyFingerprint("independent-fixture")
	slots, ok := transport.(service.UpstreamKeyConcurrency)
	require.True(t, ok)
	_, release, err := slots.AcquireUpstreamKeySlots(t.Context(), []string{fp})
	require.NoError(t, err)
	require.NotNil(t, release)
	defer release()
	key := upstreamKeySlotKeyPrefix + fp
	clock, err := client.Time(t.Context()).Result()
	require.NoError(t, err)
	require.NoError(t, client.ZAdd(t.Context(), key, redis.Z{Score: float64(clock.Add(-upstreamKeyLeaseTTL - time.Second).UnixMilli()), Member: "expired-fixture"}, redis.Z{Score: math.Inf(1), Member: "permanent-fixture"}).Err())
	before, err := client.ZRangeWithScores(t.Context(), key, 0, -1).Result()
	require.NoError(t, err)
	ttl := client.PTTL(t.Context(), key).Val()
	policy := client.HGetAll(t.Context(), upstreamKeyPolicyKey).Val()
	rows, err := reader.ReadUpstreamKeyCapacity(t.Context(), []string{fp, fp, other})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "full", rows[fp].State)
	require.EqualValues(t, 2, *rows[fp].InUse)
	require.EqualValues(t, 0, *rows[fp].Remaining)
	require.EqualValues(t, 4, rows[fp].Revision)
	require.NotNil(t, rows[fp].ObservedAt)
	require.Equal(t, "not_limited", rows[other].State)
	require.Nil(t, rows[other].Remaining)
	after, err := client.ZRangeWithScores(t.Context(), key, 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, before, after, "expired and persistent members must remain byte-for-byte untouched")
	afterTTL := client.PTTL(t.Context(), key).Val()
	require.LessOrEqual(t, afterTTL, ttl, "observations never extend the lease key expiry")
	require.GreaterOrEqual(t, afterTTL, ttl-2*time.Second)
	require.Equal(t, policy, client.HGetAll(t.Context(), upstreamKeyPolicyKey).Val())
	require.NoError(t, client.ZRem(t.Context(), key, "permanent-fixture").Err())
	rows, err = reader.ReadUpstreamKeyCapacity(t.Context(), []string{fp})
	require.NoError(t, err)
	require.Equal(t, "available", rows[fp].State)
	require.EqualValues(t, 1, *rows[fp].Remaining)
	for _, mutation := range []map[string]any{{"revision": "5"}, {"revision": "4", "digest": "conflicting-fixture"}, {"revision": "3"}} {
		require.NoError(t, client.HSet(t.Context(), upstreamKeyPolicyKey, mutation).Err())
		rows, err = reader.ReadUpstreamKeyCapacity(t.Context(), []string{fp})
		require.NoError(t, err)
		require.Equal(t, "unknown", rows[fp].State)
		require.Nil(t, rows[fp].Remaining)
		require.Equal(t, fmt.Sprint(mutation["revision"]), client.HGet(t.Context(), upstreamKeyPolicyKey, "revision").Val())
	}
}

func TestUpstreamKeyCapacityReadFailuresAreNeutral(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	fp := config.UpstreamKeyFingerprint("supplier-fixture")
	transport := newHTTPUpstream(upstreamKeyTestConfig(1, 1), nil, client, nil)
	reader, ok := transport.(service.UpstreamKeyCapacityReader)
	require.True(t, ok)
	for _, ids := range [][]string{{config.UnverifiedUpstreamCredential}, {"UPPER"}, {strings.Repeat("a", 62)}, make([]string, 1001)} {
		rows, err := reader.ReadUpstreamKeyCapacity(t.Context(), ids)
		require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
		require.Nil(t, rows)
		require.Empty(t, server.Keys())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := reader.ReadUpstreamKeyCapacity(ctx, []string{fp})
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
	require.Empty(t, server.Keys())
	require.NoError(t, client.Set(t.Context(), upstreamKeyPolicyKey, "wrongtype-fixture", 0).Err())
	_, err = reader.ReadUpstreamKeyCapacity(t.Context(), []string{fp})
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
	require.Equal(t, "wrongtype-fixture", client.Get(t.Context(), upstreamKeyPolicyKey).Val())
	disabled, ok := newHTTPUpstream(&config.Config{}, nil, nil, nil).(service.UpstreamKeyCapacityReader)
	require.True(t, ok)
	rows, err := disabled.ReadUpstreamKeyCapacity(t.Context(), []string{fp})
	require.NoError(t, err)
	require.Equal(t, "not_limited", rows[fp].State)
	require.Equal(t, "configuration", rows[fp].Source)
	require.Nil(t, rows[fp].Remaining)
	regional := &httpUpstreamService{upstreamKeyLimiter: &upstreamKeyLimiter{regional: &regionalConcurrencyCache{}, policy: upstreamKeyTestConfig(1, 1).Gateway.UpstreamKeyConcurrency}}
	rows, err = regional.ReadUpstreamKeyCapacity(t.Context(), []string{fp})
	require.NoError(t, err)
	require.Equal(t, "unknown", rows[fp].State)
	require.Equal(t, "regional", rows[fp].Source)
	require.Nil(t, rows[fp].Remaining)
}
