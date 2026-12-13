package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type openCodeRuntimeRepo struct {
	*openCodeGoUsageTestRepo
	list func(context.Context, int) ([]Account, error)
}

func (r *openCodeRuntimeRepo) ListDueOpenCodeGoUsageAccounts(ctx context.Context, _ time.Time, _, _ time.Duration, limit int) ([]Account, error) {
	return r.list(ctx, limit)
}

func TestOpenCodeMonitoringRuntimeProjection(t *testing.T) {
	var missing *OpenCodeGoUsageService
	require.Equal(t, "unavailable", missing.MonitoringRuntime().State)
	require.Nil(t, missing.MonitoringRuntime().LastScan)
	repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{}}
	svc := newOpenCodeGoUsageTestService(t, repo, &openCodeGoUsageHTTPStub{}, &upstreamBillingProbeSettingRepo{})
	view := svc.MonitoringRuntime()
	require.Equal(t, "not_started", view.State)
	require.Equal(t, "not_started", view.PeriodicState)
	require.Equal(t, "responding_process", view.Scope)
	require.NotEmpty(t, view.InstanceID)
	require.EqualValues(t, 60, view.ScanIntervalSeconds)
	require.EqualValues(t, 20, view.ScanLimit)
	require.Nil(t, view.LastScan)
	other := newOpenCodeGoUsageTestService(t, repo, &openCodeGoUsageHTTPStub{}, &upstreamBillingProbeSettingRepo{})
	require.NotEqual(t, view.InstanceID, other.MonitoringRuntime().InstanceID)

	policy := DefaultMonitoringProbeBudgetSettings()
	compiled := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, nil, true, nil, true, nil, true, time.Now())
	budget := NewMonitoringProbeBudgetService(&monitoringRuntimeBudgetRepo{coverage: compiled})
	budget.SetOpenCodeUsage(svc)
	preview, err := budget.PreviewCoverage(t.Context(), policy)
	require.NoError(t, err)
	summary, err := budget.Summary(t.Context())
	require.NoError(t, err)
	require.Equal(t, view.InstanceID, preview.OpenCodeUsage.InstanceID)
	require.Equal(t, preview.OpenCodeUsage.InstanceID, summary.Coverage.OpenCodeUsage.InstanceID)
	require.Nil(t, compiled.OpenCodeUsage, "projection must not mutate the repository snapshot")
	require.Zero(t, preview.MinimumTotalRequestsPerDay)
	require.Contains(t, preview.UnestimatedDemandSources, "opencode_usage")
	require.True(t, preview.CanSave, "runtime observation is not a new capacity gate")
	svc.background = false
	require.Equal(t, "role_disabled", svc.MonitoringRuntime().PeriodicState)
	svc.Stop()
	require.Equal(t, "stopped", svc.MonitoringRuntime().State)
}

func TestOpenCodeMonitoringRuntimeScanRecovery(t *testing.T) {
	first, sibling, other := openCodeGoUsageAccount(701), openCodeGoUsageAccount(702), openCodeGoUsageAccount(703)
	for _, account := range []*Account{first, sibling, other} {
		account.Extra[OpenCodeGoUsageAutoRefreshExtraKey] = true
		account.Credentials["api_key"] = "runtime-private-key"
	}
	other.Credentials["api_key"] = "runtime-private-other"
	base := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{first.ID: first, sibling.ID: sibling, other.ID: other}}
	rows := []Account{*first, *sibling, *other}
	var listErr error
	repo := &openCodeRuntimeRepo{openCodeGoUsageTestRepo: base, list: func(_ context.Context, limit int) ([]Account, error) {
		require.Equal(t, 20, limit)
		return rows, listErr
	}}
	settings := &upstreamBillingProbeSettingRepo{values: map[string]string{SettingKeyOpenCodeGoUsageSettings: `{"enabled":true,"interval_minutes":60,"debounce_minutes":1}`}}
	upstream := &openCodeGoUsageHTTPStub{body: []byte(openCodeGoUsageFixture)}
	svc := NewOpenCodeGoUsageService(repo, upstream, NewSettingService(settings, nil))
	t.Cleanup(svc.Stop)
	svc.lockCache = &fakeLeaderLockCache{}
	require.NoError(t, svc.RunDue(t.Context()))
	scan := svc.MonitoringRuntime().LastScan
	require.Equal(t, "observed", scan.State)
	require.Equal(t, 3, *scan.Candidates)
	require.Equal(t, 2, *scan.DueGroups)
	require.False(t, *scan.LimitReached)
	encoded, err := json.Marshal(svc.MonitoringRuntime())
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "runtime-private")
	require.NotContains(t, string(encoded), "opencode.ai")
	require.NotContains(t, string(encoded), "rolling")
	*scan.Enabled, *scan.IntervalMinutes, *scan.DebounceMinutes = false, 999, 999
	*scan.Candidates, *scan.DueGroups, *scan.LimitReached = 999, 999, true
	current := svc.MonitoringRuntime().LastScan
	require.True(t, *current.Enabled)
	require.Equal(t, 60, *current.IntervalMinutes)
	require.Equal(t, 1, *current.DebounceMinutes)
	require.Equal(t, 3, *current.Candidates)
	require.Equal(t, 2, *current.DueGroups)
	require.False(t, *current.LimitReached)
	require.Equal(t, scan.ObservedAt, current.ObservedAt, "reading does not renew a scan")

	listErr = errors.New("fixture inventory unavailable")
	require.Error(t, svc.RunDue(t.Context()))
	require.Equal(t, "inventory_unavailable", svc.MonitoringRuntime().LastScan.State)
	require.Nil(t, svc.MonitoringRuntime().LastScan.Candidates, "failed scan must replace old counts")
	listErr, rows = nil, nil
	require.NoError(t, svc.RunDue(t.Context()))
	scan = svc.MonitoringRuntime().LastScan
	require.Zero(t, *scan.Candidates, "only a completed empty scan proves zero")
	require.Zero(t, *scan.DueGroups)
	rows = make([]Account, 20)
	require.NoError(t, svc.RunDue(t.Context()))
	scan = svc.MonitoringRuntime().LastScan
	require.True(t, *scan.LimitReached, "a bounded scan does not establish complete inventory")
	require.Equal(t, 20, *scan.Candidates)
	require.Zero(t, *scan.DueGroups, "invalid candidates are not due credential groups")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, svc.RunDue(ctx), context.Canceled)
	require.Equal(t, scan.ObservedAt, svc.MonitoringRuntime().LastScan.ObservedAt)
	require.NoError(t, settings.Set(t.Context(), SettingKeyOpenCodeGoUsageSettings, `{"enabled":false,"interval_minutes":60}`))
	require.NoError(t, svc.RunDue(t.Context()))
	require.Equal(t, "disabled", svc.MonitoringRuntime().LastScan.State)
	require.Nil(t, svc.MonitoringRuntime().LastScan.Candidates)
	require.NoError(t, settings.Set(t.Context(), SettingKeyOpenCodeGoUsageSettings, `{"enabled":true,"interval_minutes":60}`))
	cache := &fakeLeaderLockCache{}
	_, acquired := tryAcquireSingletonLeaderLock(t.Context(), cache, nil, opencodeGoUsageLeaderLockKey, "peer", time.Minute)
	require.True(t, acquired)
	svc.lockCache = cache
	require.NoError(t, svc.RunDue(t.Context()))
	require.Equal(t, "not_leader", svc.MonitoringRuntime().LastScan.State)
	require.Nil(t, svc.MonitoringRuntime().LastScan.Candidates)
	svc.lockCache = &fakeLeaderLockCache{acquireErr: errors.New("fixture coordination unavailable")}
	require.Error(t, svc.RunDue(t.Context()))
	require.Equal(t, "coordination_unavailable", svc.MonitoringRuntime().LastScan.State)
	require.NoError(t, settings.Set(t.Context(), SettingKeyOpenCodeGoUsageSettings, `{`))
	require.Error(t, svc.RunDue(t.Context()))
	require.Equal(t, "settings_unavailable", svc.MonitoringRuntime().LastScan.State)
	require.Nil(t, svc.MonitoringRuntime().LastScan.Enabled)
}

func TestOpenCodeMonitoringRuntimeActiveStopAndManualRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := openCodeGoUsageAccount(8101)
		account.Extra[OpenCodeGoUsageAutoRefreshExtraKey] = true
		repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{account.ID: account}}
		settings := &upstreamBillingProbeSettingRepo{values: map[string]string{SettingKeyOpenCodeGoUsageSettings: `{"enabled":true,"interval_minutes":60}`}}
		entered, canceled, drain := make(chan struct{}), make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(drain) })
		defer release()
		upstream := &openCodeGoUsageHTTPStub{body: []byte(openCodeGoUsageFixture), beforeResponse: func(req *http.Request) {
			if req.Context().Err() == nil {
				select {
				case <-drain:
					return
				default:
				}
				close(entered)
				<-req.Context().Done()
				close(canceled)
				<-drain
			}
		}}
		svc := newOpenCodeGoUsageTestService(t, repo, upstream, settings)
		svc.lockCache = &fakeLeaderLockCache{}
		done := make(chan error, 1)
		go func() { done <- svc.RunDue(t.Context()) }()
		<-entered
		require.Equal(t, 1, svc.MonitoringRuntime().ActiveRefreshes)
		var views sync.WaitGroup
		for range 10 {
			views.Go(func() {
				for range 20 {
					_ = svc.MonitoringRuntime()
				}
			})
		}
		views.Wait()
		stopped := make(chan struct{})
		go func() { svc.Stop(); close(stopped) }()
		<-canceled
		require.Equal(t, "stopping", svc.MonitoringRuntime().State)
		require.Equal(t, 1, svc.MonitoringRuntime().ActiveRefreshes)
		select {
		case <-stopped:
			t.Fatal("runtime reported stopped before the original automatic call drained")
		default:
		}
		release()
		require.ErrorIs(t, <-done, context.Canceled)
		<-stopped
		require.Equal(t, "stopped", svc.MonitoringRuntime().State)
		require.Zero(t, svc.MonitoringRuntime().ActiveRefreshes)
		scanAt := svc.MonitoringRuntime().LastScan.ObservedAt
		_, err := svc.Refresh(t.Context(), account.ID)
		require.NoError(t, err, "stopping automatic work does not disable manual refresh")
		require.EqualValues(t, 2, upstream.calls.Load())
		require.Equal(t, scanAt, svc.MonitoringRuntime().LastScan.ObservedAt, "manual refresh is not a new periodic scan")
	})
}
