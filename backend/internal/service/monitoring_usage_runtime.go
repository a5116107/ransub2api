package service

import (
	"context"
	"time"
)

// Observed bounded work in this runner, not a complete fleet/key inventory or
// a forecast of physical calls. Event work remains independent of auto refresh.
type UsageMonitoringRuntime struct {
	Version             int                  `json:"version"`
	Scope               string               `json:"scope"`
	InstanceID          string               `json:"instance_id"`
	State               string               `json:"state"`
	PeriodicState       string               `json:"periodic_state"`
	ObservedAt          time.Time            `json:"observed_at"`
	ScanIntervalSeconds float64              `json:"scan_interval_seconds"`
	ScanLimit           int                  `json:"scan_limit"`
	ActiveRefreshes     int                  `json:"active_refreshes"`
	LastScan            *UsageMonitoringScan `json:"last_scan"`
}

type OllamaMonitoringRuntime struct {
	UsageMonitoringRuntime
	PendingRateLimitProbes int `json:"pending_rate_limit_probes"`
	ActiveRateLimitProbes  int `json:"active_rate_limit_probes"`
}

type UsageMonitoringScan struct {
	ObservedAt      time.Time `json:"observed_at"`
	State           string    `json:"state"`
	Enabled         *bool     `json:"enabled"`
	IntervalMinutes *int      `json:"interval_minutes"`
	DebounceMinutes *int      `json:"debounce_minutes"`
	Candidates      *int      `json:"candidates"`
	DueGroups       *int      `json:"due_groups"`
	LimitReached    *bool     `json:"limit_reached"`
}

func newUsageMonitoringRuntime(interval time.Duration, limit int) UsageMonitoringRuntime {
	return UsageMonitoringRuntime{Version: 1, Scope: "responding_process", State: "unavailable", PeriodicState: "unknown", ObservedAt: time.Now().UTC(), ScanIntervalSeconds: interval.Seconds(), ScanLimit: limit}
}

func cloneUsageMonitoringScan(scan *UsageMonitoringScan) *UsageMonitoringScan {
	if scan == nil {
		return nil
	}
	view := *scan
	if scan.Enabled != nil {
		v := *scan.Enabled
		view.Enabled = &v
	}
	if scan.IntervalMinutes != nil {
		v := *scan.IntervalMinutes
		view.IntervalMinutes = &v
	}
	if scan.DebounceMinutes != nil {
		v := *scan.DebounceMinutes
		view.DebounceMinutes = &v
	}
	if scan.Candidates != nil {
		v := *scan.Candidates
		view.Candidates = &v
	}
	if scan.DueGroups != nil {
		v := *scan.DueGroups
		view.DueGroups = &v
	}
	if scan.LimitReached != nil {
		v := *scan.LimitReached
		view.LimitReached = &v
	}
	return &view
}

func (view *UsageMonitoringRuntime) lifecycle(started, stopped, drained, background, available bool) {
	switch {
	case stopped && drained:
		view.State = "stopped"
	case stopped:
		view.State = "stopping"
	case !available:
	case started:
		view.State = "running"
	default:
		view.State = "not_started"
	}
	switch {
	case stopped:
		view.PeriodicState = view.State
	case !started:
		view.PeriodicState = "not_started"
	case !background:
		view.PeriodicState = "role_disabled"
	case view.LastScan == nil || view.LastScan.Enabled == nil:
	case *view.LastScan.Enabled:
		view.PeriodicState = "enabled"
	default:
		view.PeriodicState = "disabled"
	}
}

func (s *OllamaCloudUsageService) MonitoringRuntime() *OllamaMonitoringRuntime {
	view := &OllamaMonitoringRuntime{UsageMonitoringRuntime: newUsageMonitoringRuntime(ollamaCloudUsageCycleInterval, ollamaCloudUsageMaxPerCycle)}
	if s == nil {
		return view
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	view.InstanceID = s.instanceID
	view.LastScan = cloneUsageMonitoringScan(s.lastScan)
	view.lifecycle(s.started, s.stopped, s.drained, s.background, s.accountRepo != nil && s.httpUpstream != nil && s.settingService != nil)
	s.probeMu.Lock()
	view.PendingRateLimitProbes = len(s.probeQueue) + s.probeBatchPending
	if s.probeRunning {
		view.ActiveRateLimitProbes = 1
	}
	s.probeMu.Unlock()
	view.ActiveRefreshes = len(s.refreshSlots)
	return view
}

func (s *OllamaCloudUsageService) observeMonitoringScan(ctx context.Context, state string, settings *OllamaCloudUsageSettings, candidates, groups int) {
	if ctx.Err() != nil {
		return
	}
	scan := newUsageMonitoringScan(state, candidates, groups, ollamaCloudUsageMaxPerCycle)
	if settings != nil {
		enabled, interval, debounce := settings.Enabled, settings.IntervalMinutes, settings.DebounceMinutes
		scan.Enabled, scan.IntervalMinutes, scan.DebounceMinutes = &enabled, &interval, &debounce
	}
	s.mu.Lock()
	if ctx.Err() == nil {
		s.lastScan = scan
	}
	s.mu.Unlock()
}

func newUsageMonitoringScan(state string, candidates, groups, limit int) *UsageMonitoringScan {
	scan := &UsageMonitoringScan{ObservedAt: time.Now().UTC(), State: state}
	if state == "observed" {
		limited := candidates >= limit
		scan.Candidates, scan.DueGroups, scan.LimitReached = &candidates, &groups, &limited
	}
	return scan
}

func (s *OpenCodeGoUsageService) MonitoringRuntime() *UsageMonitoringRuntime {
	view := newUsageMonitoringRuntime(opencodeGoUsageCycleInterval, opencodeGoUsageMaxPerCycle)
	if s == nil {
		return &view
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	view.InstanceID = s.instanceID
	view.LastScan = cloneUsageMonitoringScan(s.lastScan)
	_, writer := s.accountRepo.(openCodeGoUsageRepository)
	view.lifecycle(s.started, s.stopped, s.drained, s.background, writer && s.httpUpstream != nil && s.settingService != nil)
	if !s.background && !s.stopped {
		view.PeriodicState = "role_disabled"
	}
	view.ActiveRefreshes = len(s.refreshSlots)
	return &view
}

func (s *OpenCodeGoUsageService) observeMonitoringScan(ctx context.Context, state string, settings *OpenCodeGoUsageSettings, candidates, groups int) {
	if ctx.Err() != nil {
		return
	}
	scan := newUsageMonitoringScan(state, candidates, groups, opencodeGoUsageMaxPerCycle)
	if settings != nil {
		enabled, interval, debounce := settings.Enabled, settings.IntervalMinutes, settings.DebounceMinutes
		scan.Enabled, scan.IntervalMinutes, scan.DebounceMinutes = &enabled, &interval, &debounce
	}
	s.mu.Lock()
	if ctx.Err() == nil {
		s.lastScan = scan
	}
	s.mu.Unlock()
}
