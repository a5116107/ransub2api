package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
)

func TestMonitoringProbeBudgetNativeOrderValidationAndIsolation(t *testing.T) {
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	due, review := now.Add(-time.Minute), now.Add(5*time.Minute)
	for _, tc := range []struct {
		name string
		in   MonitoringProbeBudgetOrder
		want MonitoringProbeBudgetOrder
	}{
		{"known review", MonitoringProbeBudgetOrder{due, review}, MonitoringProbeBudgetOrder{due, review}},
		{"routine age", MonitoringProbeBudgetOrder{DueAt: due}, MonitoringProbeBudgetOrder{DueAt: due}},
		{"legacy unknown", MonitoringProbeBudgetOrder{}, MonitoringProbeBudgetOrder{}},
		{"missing due", MonitoringProbeBudgetOrder{ReviewAt: due}, MonitoringProbeBudgetOrder{}},
		{"future due", MonitoringProbeBudgetOrder{review, due}, MonitoringProbeBudgetOrder{}},
		{"invalid due", MonitoringProbeBudgetOrder{time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), due}, MonitoringProbeBudgetOrder{}},
		{"invalid review", MonitoringProbeBudgetOrder{due, time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)}, MonitoringProbeBudgetOrder{DueAt: due}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.in.ForQueue(now))
		})
	}
	for _, shared := range []bool{false, true} {
		repo := &monitoringBudgetRepoStub{}
		budget := NewMonitoringProbeBudgetService(repo)
		ctx := WithMonitoringProbeOrder(t.Context(), due, review)
		ctx = budget.qualityContext(ctx)
		if shared {
			ctx = monitoringProbeSharedContext(ctx)
		}
		ctx = withAccountTestMonitoringSite(ctx, "https://fixture.invalid")
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://fixture.invalid/quota", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer order-fixture")
		_, finish, err := BeginMonitoringProbeRequest(req)
		require.NoError(t, err)
		finish()
		require.Equal(t, MonitoringProbeBudgetOrder{due, review}, repo.requests[0].Order, "native adapters and detached flights retain their job's scheduling clocks")
		raw, err := json.Marshal(repo.requests[0])
		require.NoError(t, err)
		require.NotContains(t, string(raw), "DueAt")
		require.NotContains(t, string(raw), "ReviewAt")
	}
	ctx := WithMonitoringProbeOrder(t.Context(), due, review)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://fixture.invalid/quota", nil)
	require.NoError(t, err)
	_, finish, err := BeginMonitoringProbeRequest(req)
	// A scheduling marker alone never opts business traffic into probe budgets.
	require.NoError(t, err)
	require.Nil(t, finish)
	for _, value := range []string{"required", "2000-01-01T00:00:00Z"} {
		req.Header.Set("X-Monitoring-Priority", value)
		req.Header.Set("X-Monitoring-Review-At", value)
		_, finish, err = BeginMonitoringProbeRequest(req)
		require.NoError(t, err)
		require.Nil(t, finish)
	}
}

func TestMonitoringProbeBudgetScheduledOrderUsesOriginalDue(t *testing.T) {
	due := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	last := due.Add(-time.Hour)
	for _, previous := range []*time.Time{nil, &last} {
		ctx := withScheduledMonitoringProbeOrder(t.Context(), &due, previous, due.Add(-24*time.Hour))
		order := assertions.Type[MonitoringProbeBudgetOrder](t, ctx.Value(monitoringProbeOrderKey{}))
		require.Equal(t, due, order.DueAt)
		require.Equal(t, previous != nil, !order.ReviewAt.IsZero())
		cleared := WithMonitoringProbeOrder(ctx, time.Time{}, time.Time{})
		require.Equal(t, MonitoringProbeBudgetOrder{}, cleared.Value(monitoringProbeOrderKey{}), "extra exploratory connections do not borrow the primary review's urgency")
	}
}

func TestMonitoringProbeBudgetNativeSlotWaitIsInternalAndDeadlineBound(t *testing.T) {
	for _, mode := range []string{"business", "manual", "untrusted_header", "automatic_no_deadline", "automatic_parent_deadline", "automatic_long_deadline"} {
		t.Run(mode, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			ctx := t.Context()
			var parentDeadline time.Time
			if mode == "automatic_parent_deadline" || mode == "automatic_long_deadline" {
				lifetime := 250 * time.Millisecond
				if mode == "automatic_long_deadline" {
					lifetime = 90 * time.Second
				}
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, lifetime)
				defer cancel()
				parentDeadline, _ = ctx.Deadline()
			}
			if mode != "business" {
				ctx = NewMonitoringProbeBudgetService(repo).Context(ctx, "https://fixture.invalid", false)
			}
			automatic := strings.HasPrefix(mode, "automatic")
			if automatic {
				ctx = withAutomaticMonitoringProbe(ctx)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://fixture.invalid/quota", nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer native-slot-fixture")
			req.Header.Set("X-Monitoring-Wait-For-Slot", "true")
			started := time.Now()
			_, finish, err := BeginMonitoringProbeRequest(req)
			require.NoError(t, err)
			if mode == "business" {
				require.Nil(t, finish)
				require.Empty(t, repo.requests)
				return
			}
			require.NotNil(t, finish)
			finish()
			require.Len(t, repo.requests, 1)
			require.Equal(t, automatic && !parentDeadline.IsZero(), repo.requests[0].WaitForSlot)
			if !parentDeadline.IsZero() {
				require.Equal(t, parentDeadline, repo.deadlines[0], "a native wait must never outlive the original physical request")
			} else {
				require.WithinDuration(t, started.Add(2*time.Second), repo.deadlines[0], 100*time.Millisecond)
			}
			raw, err := json.Marshal(repo.requests[0])
			require.NoError(t, err)
			require.NotContains(t, string(raw), "WaitForSlot")
			var input MonitoringProbeBudgetRequest
			require.NoError(t, json.Unmarshal([]byte(`{"WaitForSlot":true,"wait_for_slot":true}`), &input))
			require.False(t, input.WaitForSlot, "JSON cannot opt into the private automatic lifetime")
		})
	}
}

func TestMonitoringProbeBudgetSharedAutomaticPolicyAndFlightIsolation(t *testing.T) {
	for _, mode := range []string{"business", "marker_only", "manual", "automatic"} {
		t.Run(mode, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			caller, cancel := context.WithCancel(t.Context())
			defer cancel()
			type unrelatedKey struct{}
			caller = context.WithValue(caller, unrelatedKey{}, "must not cross into shared provider work")
			if mode == "manual" || mode == "automatic" {
				caller = NewMonitoringProbeBudgetService(repo).Context(caller, "https://fixture.invalid", false)
			}
			if mode == "automatic" || mode == "marker_only" {
				caller = withAutomaticMonitoringProbe(caller)
			}
			shared := monitoringProbeSharedContext(caller)
			cancel()
			require.NoError(t, shared.Err(), "an individual waiter's cancellation must not cancel the shared provider request")
			require.Nil(t, shared.Value(unrelatedKey{}))
			_, hasDeadline := shared.Deadline()
			require.False(t, hasDeadline, "the provider retains its own original bounded request deadline")
			automatic, _ := shared.Value(automaticMonitoringProbeKey{}).(bool)
			require.Equal(t, mode == "automatic", automatic)
			shared, stop := context.WithTimeout(shared, 45*time.Second)
			defer stop()
			req, err := http.NewRequestWithContext(shared, http.MethodGet, "https://fixture.invalid/quota", nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer shared-native-wait-fixture")
			_, finish, err := BeginMonitoringProbeRequest(req)
			require.NoError(t, err)
			if mode == "business" || mode == "marker_only" {
				require.Nil(t, finish)
				require.Empty(t, repo.requests)
				return
			}
			require.NotNil(t, finish)
			finish()
			require.Len(t, repo.requests, 1)
			require.Equal(t, mode == "automatic", repo.requests[0].WaitForSlot)
			if mode == "automatic" {
				manual := NewMonitoringProbeBudgetService(repo).Context(t.Context(), "https://fixture.invalid", false)
				require.NotEqual(t, monitoringProbeFlightKey(manual, "same-account"), monitoringProbeFlightKey(shared, "same-account"), "manual and automatic flights have different waiting lifetimes")
			}
		})
	}
}

func TestMonitoringManagementAutomaticAndManualFlightsStayIndependent(t *testing.T) {
	for _, channel := range []string{"billing", "opencode", "ollama"} {
		t.Run(channel, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered, release := make(chan struct{}, 2), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				gate := func() { entered <- struct{}{}; <-release }
				budget := &monitoringBudgetRepoStub{}
				var automatic, manual func(context.Context) error
				switch channel {
				case "billing":
					a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
						Credentials: map[string]any{"api_key": "flight-wait-fixture", "base_url": "https://example.com"},
						Extra:       map[string]any{UpstreamBillingProbeEnabledExtraKey: true}}
					repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{a.ID: a}}
					svc := newUpstreamBillingProbeTestService(repo, monitoringBudgetHTTP{base: &upstreamBillingProbeHTTPStub{beforeResponse: gate}}, nil)
					defer svc.Stop()
					svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
					automatic = func(ctx context.Context) error { _, err := svc.probeScheduledAccount(ctx, a.ID, 5); return err }
					manual = func(ctx context.Context) error { _, err := svc.ProbeAccount(ctx, a.ID); return err }
				case "opencode":
					a := openCodeGoUsageAccount(1)
					a.Extra[OpenCodeGoUsageAutoRefreshExtraKey] = true
					repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{a.ID: a}}
					svc := newOpenCodeGoUsageTestService(t, repo, monitoringBudgetHTTP{base: &openCodeGoUsageHTTPStub{body: []byte(openCodeGoUsageFixture), beforeResponse: func(*http.Request) { gate() }}}, &upstreamBillingProbeSettingRepo{})
					svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
					automatic = func(ctx context.Context) error {
						_, err := svc.refreshAccount(ctx, a.ID, defaultOpenCodeGoUsageSettings(), true)
						return err
					}
					manual = func(ctx context.Context) error { _, err := svc.Refresh(ctx, a.ID); return err }
				case "ollama":
					a := ollamaUsageAccount(1)
					a.Extra[OllamaCloudUsageSessionExtraKey] = "cipher:wos-session=flight-wait-fixture"
					a.Extra[OllamaCloudUsageAutoRefreshExtraKey] = true
					repo := &ollamaUsageTestRepo{upstreamBillingProbeAccountRepo: &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{a.ID: a}}}
					svc := newOllamaUsageTestService(t, repo, monitoringBudgetHTTP{base: &ollamaUsageHTTPStub{body: ollamaUsageFixture(t), beforeResponse: func(*http.Request) { gate() }}}, &upstreamBillingProbeSettingRepo{}, true)
					svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
					automatic = func(ctx context.Context) error {
						_, err := svc.refreshAccount(ctx, a.ID, defaultOllamaCloudUsageSettings(), true)
						return err
					}
					manual = func(ctx context.Context) error { _, err := svc.Refresh(ctx, a.ID); return err }
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				done := make(chan error, 2)
				go func() { done <- automatic(ctx) }()
				<-entered
				go func() { done <- manual(ctx) }()
				synctest.Wait()
				select {
				case <-entered:
				default:
					t.Fatal("the manual request must not join an automatic flight with another waiting lifetime")
				}
				budget.mu.Lock()
				var automaticCalls, manualCalls int
				for _, request := range budget.requests {
					if request.WaitForSlot {
						automaticCalls++
					} else {
						manualCalls++
					}
				}
				budget.mu.Unlock()
				require.Equal(t, 1, automaticCalls)
				require.Equal(t, 1, manualCalls)
				unblock()
				for range 2 {
					require.NoError(t, <-done)
				}
			})
		})
	}
}

type monitoringBudgetRepoStub struct {
	MonitoringProbeBudgetRepository
	mu         sync.Mutex
	requests   []MonitoringProbeBudgetRequest
	deadlines  []time.Time
	denyAt     int
	err        error
	acquire    func(MonitoringProbeBudgetRequest, int) (string, error)
	renew      func(context.Context) (bool, error)
	released   int
	usages     []MonitoringProbeTokenUsage
	releaseErr error
}

func (r *monitoringBudgetRepoStub) Acquire(ctx context.Context, request MonitoringProbeBudgetRequest) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, request)
	deadline, _ := ctx.Deadline()
	r.deadlines = append(r.deadlines, deadline)
	if r.acquire != nil {
		id, err := r.acquire(request, len(r.requests))
		if err == nil && id != "" && request.LeaseStartedAt != nil {
			*request.LeaseStartedAt = time.Now()
		}
		return id, err
	}
	if r.denyAt > 0 && len(r.requests) >= r.denyAt {
		return "", r.err
	}
	if request.LeaseStartedAt != nil {
		*request.LeaseStartedAt = time.Now()
	}
	return "fixture-lease", nil
}
func (r *monitoringBudgetRepoStub) Renew(ctx context.Context, _ string) (bool, error) {
	if r.renew != nil {
		return r.renew(ctx)
	}
	return true, nil
}
func (r *monitoringBudgetRepoStub) Release(_ context.Context, _ string, usage MonitoringProbeTokenUsage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released++
	r.usages = append(r.usages, usage)
	return r.releaseErr
}

func monitoringBudgetRequest(t *testing.T, repo *monitoringBudgetRepoStub) *http.Request {
	t.Helper()
	svc := NewMonitoringProbeBudgetService(repo)
	req, err := http.NewRequestWithContext(svc.Context(t.Context(), "https://example.com/tenant/v1", true), http.MethodGet, "https://example.com/tenant/api/status", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer private-budget-fixture")
	return req
}

func TestMonitoringProbeBudgetTransportLifecycle(t *testing.T) {
	for _, outcome := range []string{"body", "transport_error", "empty_response"} {
		t.Run(outcome, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			original := monitoringBudgetRequest(t, repo)
			require.False(t, monitoringProbeWasAdmitted(original.Context()))
			req, finish, err := BeginMonitoringProbeRequest(original)
			require.NoError(t, err)
			require.True(t, monitoringProbeWasAdmitted(req.Context()))
			require.Len(t, repo.requests, 1)
			require.Equal(t, config.UpstreamCredentialFingerprints(original), repo.requests[0].KeyHashes)
			require.Equal(t, monitoringProbeHash("https://example.com/tenant"), repo.requests[0].SiteHash)
			require.True(t, repo.requests[0].Recovery)
			require.NotContains(t, repo.requests[0].SiteHash, "example.com")
			var response *http.Response
			var transportErr error
			if outcome == "body" {
				response = &http.Response{Body: io.NopCloser(strings.NewReader("fixture"))}
			}
			if outcome == "transport_error" {
				transportErr = errors.New("fixture transport error")
			}
			require.ErrorIs(t, FinishMonitoringProbeResponse(req.Context(), response, transportErr, finish), transportErr)
			if response != nil {
				require.Zero(t, repo.released)
				data, readErr := io.ReadAll(response.Body)
				require.NoError(t, readErr)
				require.Equal(t, "fixture", string(data))
				require.NoError(t, response.Body.Close())
				require.NoError(t, response.Body.Close())
			}
			finish()
			require.Equal(t, 1, repo.released)
			require.True(t, monitoringProbeWasAdmitted(req.Context()), "settlement does not erase the physical admission")
		})
	}
}

func TestMonitoringProbeBudgetRejectsChangedSiteAndUnverifiedCredentials(t *testing.T) {
	for _, change := range []string{"host", "scheme", "tenant", "no_credentials", "unknown_credentials", "cancelled"} {
		t.Run(change, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			req := monitoringBudgetRequest(t, repo)
			switch change {
			case "host":
				req.URL.Host = "other.example"
			case "scheme":
				req.URL.Scheme = "http"
			case "tenant":
				req.URL.Path = "/tenant-other/api/status"
			case "no_credentials":
				req.Header.Del("Authorization")
			case "unknown_credentials":
				req.Header.Set("Authorization", "Custom opaque")
			case "cancelled":
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			_, finish, err := BeginMonitoringProbeRequest(req)
			require.Error(t, err)
			require.Nil(t, finish)
			require.Empty(t, repo.requests)
		})
	}
	req, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
	require.NoError(t, err)
	got, finish, err := BeginMonitoringProbeRequest(req)
	require.NoError(t, err)
	require.Same(t, req, got)
	require.Nil(t, finish)
}

func TestMonitoringProbeBudgetQualitySiteBoundaries(t *testing.T) {
	for _, mode := range []string{"configured", "overlapping_tenants", "default_origin", "changed_host", "changed_tenant", "changed_scheme", "unbound"} {
		t.Run(mode, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			ctx := NewMonitoringProbeBudgetService(repo).qualityContext(t.Context())
			probe := assertions.Type[monitoringProbeBudgetContext](t, ctx.Value(monitoringProbeBudgetKey{}))
			probe.sites = []string{"https://example.com/tenant/v1"}
			target, expectedSite := "https://example.com/tenant/v1/responses", "https://example.com/tenant"
			switch mode {
			case "overlapping_tenants":
				probe.sites = []string{"https://example.com", "https://example.com/tenant/v1"}
			case "default_origin":
				probe.sites = []string{""}
				target, expectedSite = "https://chatgpt.com/backend-api/codex/responses", "https://chatgpt.com"
			case "changed_host":
				target = "https://other.example/tenant/v1/responses"
			case "changed_tenant":
				target = "https://example.com/tenant-other/v1/responses"
			case "changed_scheme":
				target = "http://example.com/tenant/v1/responses"
			case "unbound":
				probe.sites = nil
			}
			ctx = context.WithValue(ctx, monitoringProbeBudgetKey{}, probe)
			require.True(t, HTTPUpstreamRedirectsDisabled(ctx))
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer final-budget-fixture")
			_, finish, err := BeginMonitoringProbeRequest(req)
			switch mode {
			case "changed_host", "changed_tenant", "changed_scheme", "unbound":
				require.ErrorIs(t, err, ErrMonitoringProbeBudgetUnavailable)
				require.Empty(t, repo.requests)
				require.Nil(t, finish)
			default:
				require.NoError(t, err)
				require.Len(t, repo.requests, 1)
				require.Equal(t, monitoringProbeHash(expectedSite), repo.requests[0].SiteHash)
				finish()
				require.Equal(t, 1, repo.released)
			}
		})
	}
}

func TestMonitoringProbeBudgetWSBoundaries(t *testing.T) {
	for _, mode := range []string{"wss", "ws", "changed_host", "changed_tenant", "changed_scheme", "invalid_url", "http_url", "missing_keys", "unverified_keys", "unfenced_socket", "unmarked"} {
		t.Run(mode, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			ctx := NewMonitoringProbeBudgetService(repo).Context(t.Context(), "https://example.com/tenant", false)
			target := "wss://example.com/tenant/v1/responses"
			keys := []string{"key-b", "key-a", "key-a"}
			switch mode {
			case "ws":
				ctx = NewMonitoringProbeBudgetService(repo).Context(t.Context(), "http://example.com/tenant", false)
				target = "ws://example.com/tenant/v1/responses"
			case "changed_host":
				target = "wss://other.example/tenant/v1/responses"
			case "changed_tenant":
				target = "wss://example.com/other/v1/responses"
			case "changed_scheme":
				target = "ws://example.com/tenant/v1/responses"
			case "invalid_url":
				target = "wss://example.com/%zz"
			case "http_url":
				target = "https://example.com/tenant/v1/responses"
			case "missing_keys":
				keys = nil
			case "unverified_keys":
				keys = []string{config.UnverifiedUpstreamCredential}
			case "unmarked":
				ctx = t.Context()
			}
			original := append([]string(nil), keys...)
			var turnCtx context.Context
			var finish func()
			var err error
			if mode == "unfenced_socket" {
				lease := &openAIWSConnLease{conn: &openAIWSConn{upstreamKeyFingerprints: keys, billingHandshake: &openAIWSBillingHandshake{target: target}}}
				turnCtx, finish, err = lease.beginMonitoringProbeRequest(ctx)
			} else {
				turnCtx, finish, err = beginMonitoringProbeWSRequest(ctx, target, keys, true)
			}
			switch mode {
			case "wss", "ws":
				require.NoError(t, err)
				require.Len(t, repo.requests, 1)
				require.Equal(t, []string{"key-a", "key-b"}, repo.requests[0].KeyHashes)
				require.Equal(t, original, keys, "admission must not sort shared pooled-connection fingerprints in place")
				require.NoError(t, finishMonitoringProbeWSRequest(turnCtx, finish))
				require.NoError(t, finishMonitoringProbeWSRequest(turnCtx, finish))
				require.Equal(t, 1, repo.released)
				require.NoError(t, ctx.Err())
			case "unmarked":
				require.NoError(t, err)
				require.Nil(t, finish)
				require.Empty(t, repo.requests)
			default:
				require.ErrorIs(t, err, ErrMonitoringProbeBudgetUnavailable)
				require.ErrorIs(t, monitoringProbeLocalError(ctx), ErrMonitoringProbeBudgetUnavailable)
				require.Empty(t, repo.requests)
				require.Nil(t, finish)
			}
		})
	}
}

func TestMonitoringProbeBudgetLeaseLossCancelsTransportAndReleases(t *testing.T) {
	for _, mode := range []string{"error", "lost", "blocked", "late_ack"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				repo := &monitoringBudgetRepoStub{renew: func(ctx context.Context) (bool, error) {
					switch mode {
					case "error":
						return false, errors.New("fixture database unavailable")
					case "lost":
						return false, nil
					case "blocked":
						<-ctx.Done()
						return false, ctx.Err()
					default:
						time.Sleep(50 * time.Second)
						return true, nil
					}
				}}
				req, finish, err := BeginMonitoringProbeRequest(monitoringBudgetRequest(t, repo))
				require.NoError(t, err)
				response := &http.Response{Body: io.NopCloser(strings.NewReader("fixture"))}
				require.NoError(t, FinishMonitoringProbeResponse(req.Context(), response, nil, finish))
				time.Sleep(81 * time.Second)
				synctest.Wait()
				require.ErrorIs(t, context.Cause(req.Context()), ErrMonitoringProbeBudgetLeaseLost)
				_, err = io.ReadAll(response.Body)
				require.ErrorIs(t, err, ErrMonitoringProbeBudgetLeaseLost)
				require.NoError(t, response.Body.Close())
				require.Equal(t, 1, repo.released)
			})
		})
	}
}

func TestMonitoringProbeBudgetLongQueueDoesNotAgeNewLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &monitoringBudgetRepoStub{acquire: func(_ MonitoringProbeBudgetRequest, _ int) (string, error) {
			time.Sleep(100 * time.Second)
			return "newly-admitted-after-queue", nil
		}}
		ctx, cancel := context.WithTimeout(withAutomaticMonitoringProbe(t.Context()), 5*time.Minute)
		defer cancel()
		ctx = NewMonitoringProbeBudgetService(repo).Context(ctx, "https://fixture.invalid", false)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://fixture.invalid/v1/responses", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer long-queue-fixture")
		admitted, finish, err := BeginMonitoringProbeRequest(req)
		require.NoError(t, err)
		require.NotNil(t, finish)
		defer finish()
		synctest.Wait()
		require.NoError(t, context.Cause(admitted.Context()), "time spent without a lease must not expire the newly acquired physical lease")
	})
}

type monitoringBudgetHTTP struct {
	base HTTPUpstream
}

func (h monitoringBudgetHTTP) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	req, finish, err := BeginMonitoringProbeRequest(req)
	if err != nil {
		if req != nil && req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	response, err := h.base.Do(req, proxy, id, concurrency)
	err = FinishMonitoringProbeResponse(req.Context(), response, err, finish)
	return response, err
}

func (h monitoringBudgetHTTP) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	req, finish, err := BeginMonitoringProbeRequest(req)
	if err != nil {
		if req != nil && req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	response, err := h.base.DoWithTLS(req, proxy, id, concurrency, profile)
	err = FinishMonitoringProbeResponse(req.Context(), response, err, finish)
	return response, err
}

func TestUpstreamBillingProbeBudgetPreservesEvidenceAndDefers(t *testing.T) {
	for _, at := range []int{1, 2} {
		t.Run(string(rune('0'+at)), func(t *testing.T) {
			now := time.Now().UTC()
			old := &UpstreamBillingProbeSnapshot{Status: "failed", FailureCount: 4, LastAttemptAt: now.Add(-time.Hour), NextProbeAt: now.Add(-time.Minute)}
			account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
				Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://example.com"},
				Extra:       map[string]any{UpstreamBillingProbeEnabledExtraKey: true, UpstreamBillingProbeExtraKey: old}}
			accounts := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{1: account}}
			denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_minute", RetryAt: now.Add(time.Minute)}
			budget := &monitoringBudgetRepoStub{denyAt: at, err: denial}
			svc := newUpstreamBillingProbeTestService(accounts, monitoringBudgetHTTP{base: &upstreamBillingProbeHTTPStub{}}, nil)
			svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
			_, err := svc.ProbeAccount(t.Context(), 1)
			var got *MonitoringProbeBudgetDenial
			require.ErrorAs(t, err, &got)
			require.Equal(t, denial, got)
			require.Same(t, old, account.Extra[UpstreamBillingProbeExtraKey])
			require.Equal(t, 4, old.FailureCount)
			require.Equal(t, denial.RetryAt, upstreamBillingProbeDueAt(account))
			for _, request := range budget.requests {
				require.True(t, request.Recovery)
			}
			before := len(budget.requests)
			_, err = svc.probeScheduledAccount(t.Context(), 1, 5)
			require.NoError(t, err)
			require.Len(t, budget.requests, before)
		})
	}
}

func TestNewAPIMonitoringBudgetPricingDenialStopsInventoryWithoutFailure(t *testing.T) {
	svc, auth, upstream, accounts := newAPIConfigFixture()
	_, err := svc.SaveNewAPIConfig(t.Context(), 1, NewAPIConfigRequest{UserID: 7, AccessToken: "fixture-secret", AccountIDs: []int64{1}})
	require.NoError(t, err)
	old := accounts.accounts[1].Extra[UpstreamBillingProbeExtraKey]
	denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "key_minute", RetryAt: time.Now().Add(time.Minute)}
	budget := &monitoringBudgetRepoStub{denyAt: 3, err: denial}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
	svc.accountTestService.httpUpstream = monitoringBudgetHTTP{base: upstream}
	writes := 0
	auth.writeCheck = func(context.Context) { writes++ }
	_, err = svc.ProbeAccount(t.Context(), 1)
	var got *MonitoringProbeBudgetDenial
	require.ErrorAs(t, err, &got)
	require.Equal(t, denial, got)
	require.Zero(t, writes)
	require.Equal(t, old, accounts.accounts[1].Extra[UpstreamBillingProbeExtraKey])
	require.Len(t, budget.requests, 3)
	for _, req := range budget.requests {
		require.False(t, req.Recovery)
	}
}

func TestNewAPIMonitoringBudgetPreviewStopsOnKeyProofDenial(t *testing.T) {
	svc, auth, upstream, _ := newAPIConfigFixture()
	denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_minute", RetryAt: time.Now().Add(time.Minute)}
	budget := &monitoringBudgetRepoStub{denyAt: 6, err: denial}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
	svc.accountTestService.httpUpstream = monitoringBudgetHTTP{base: upstream}
	_, err := svc.SaveNewAPIConfig(t.Context(), 1, NewAPIConfigRequest{UserID: 7, AccessToken: "fixture-secret", AccountIDs: []int64{1, 2}})
	require.ErrorIs(t, err, denial)
	require.Zero(t, auth.saves, "a deferred proof must not save a partial account binding")
	require.Len(t, budget.requests, 6, "do not continue to another selected account after a deferred proof")
}
