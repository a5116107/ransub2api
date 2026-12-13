package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
)

// Coverage is an optimistic lower bound for configured successful checks, not
// a reservation, token estimate, or proof of an achievable end-to-end SLA.
type MonitoringProbeCoverage struct {
	ObservedAt                 time.Time `json:"observed_at"`
	BudgetRevision             int64     `json:"budget_revision"`
	BillingEnabled             bool      `json:"billing_enabled"`
	IntervalMinutes            int       `json:"interval_minutes"`
	Accounts                   int64     `json:"accounts"`
	NewAPIAccounts             int64     `json:"new_api_accounts"`
	UnresolvedAccounts         int64     `json:"unresolved_accounts"`
	InventoryComplete          bool      `json:"inventory_complete"`
	MinimumRequestsPerSweep    int64     `json:"minimum_requests_per_sweep"`
	MinimumRequestsPerDay      int64     `json:"minimum_requests_per_day"`
	MinimumSweepBatches        int64     `json:"minimum_sweep_batches"`
	RunnerAccountsPerMinute    int64     `json:"runner_accounts_per_minute"`
	RegularMinuteCapacity      int64     `json:"regular_minute_capacity"`
	RegularDayCapacity         int64     `json:"regular_day_capacity"`
	Enforced                   bool      `json:"enforced"`
	CanSave                    bool      `json:"can_save"`
	BlockingReasons            []string  `json:"blocking_reasons"`
	Warnings                   []string  `json:"warnings"`
	ScheduleWindowStart        time.Time `json:"schedule_window_start"`
	ScheduleWindowEnd          time.Time `json:"schedule_window_end"`
	AccountPlans               int64     `json:"account_plans"`
	GroupPlans                 int64     `json:"group_plans"`
	UnresolvedPlans            int64     `json:"unresolved_plans"`
	PlanInventoryComplete      bool      `json:"plan_inventory_complete"`
	ScheduledRuns              int64     `json:"scheduled_runs"`
	ScheduledSamples           int64     `json:"scheduled_samples"`
	MinimumJudgeRequests       int64     `json:"minimum_judge_requests"`
	MinimumScheduledRequests   int64     `json:"minimum_scheduled_requests"`
	CandyProbes                int64     `json:"candy_probes"`
	UnresolvedCandyProbes      int64     `json:"unresolved_candy_probes"`
	CandyInventoryComplete     bool      `json:"candy_inventory_complete"`
	MinimumCandyRequests       int64     `json:"minimum_candy_requests"`
	ActiveMonitors             int64     `json:"active_monitors"`
	ActiveQuotaMonitors        int64     `json:"active_quota_monitors"`
	UnresolvedActiveMonitors   int64     `json:"unresolved_active_monitors"`
	ActiveInventoryComplete    bool      `json:"active_inventory_complete"`
	ActiveMonitorRuns          int64     `json:"active_monitor_runs"`
	MinimumActiveRequests      int64     `json:"minimum_active_requests"`
	MinimumTotalRequestsPerDay int64     `json:"minimum_total_requests_per_day"`
	UnestimatedDemandSources   []string  `json:"unestimated_demand_sources"`

	PlanChange          *MonitoringProbePlanChange                  `json:"plan_change,omitempty"`
	BillingScopes       *MonitoringProbeCoverageBillingScopes       `json:"billing_scopes,omitempty"`
	PeriodicSites       *MonitoringProbeCoveragePeriodicSites       `json:"periodic_sites,omitempty"`
	PeriodicCredentials *MonitoringProbeCoveragePeriodicCredentials `json:"periodic_credentials,omitempty"`
	CandidateCapacity   *MonitoringProbeCandidateCapacity           `json:"candidate_capacity,omitempty"`
	CNQuotaCycle        *CNMonitoringRuntime                        `json:"cn_quota_cycle,omitempty"`
	OllamaUsage         *OllamaMonitoringRuntime                    `json:"ollama_usage,omitempty"`
	OpenCodeUsage       *UsageMonitoringRuntime                     `json:"opencode_usage,omitempty"`
	ResponsesCapability *ResponsesCapabilityMonitoringRuntime       `json:"responses_capability,omitempty"`
	GroupProbeQueues    *MonitoringProbeGroupQueues                 `json:"group_probe_queues,omitempty"`
}

// Known periodic demand only. Site minute counters are scaled to a full UTC
// day, not a new daily allowance or a claim about phase/peak feasibility.
type MonitoringProbeCoveragePeriodicSites struct {
	Version                    int    `json:"version"`
	Scope                      string `json:"scope"`
	Sites                      int64  `json:"sites"`
	BillingRequestsPerDay      int64  `json:"billing_requests_per_day"`
	ActiveModelRequestsPerDay  int64  `json:"active_model_requests_per_day"`
	OriginPingRequestsPerDay   int64  `json:"origin_ping_requests_per_day"`
	ScheduledRequestsPerDay    int64  `json:"scheduled_requests_per_day"`
	MaxRequestsPerDay          int64  `json:"max_requests_per_day"`
	SiteDayCapacity            int64  `json:"site_day_capacity"`
	OverLimitSites             int64  `json:"over_limit_sites"`
	UnresolvedBillingTargets   int64  `json:"unresolved_billing_targets"`
	UnresolvedActiveTargets    int64  `json:"unresolved_active_targets"`
	UnresolvedScheduledTargets int64  `json:"unresolved_scheduled_targets"`
}

// Attributions are per credential, not extra physical requests or a unique-key
// census. Management authorization IDs remain separate confirmed lower bounds.
type MonitoringProbeCoveragePeriodicCredentials struct {
	Version                       int    `json:"version"`
	Scope                         string `json:"scope"`
	CredentialGroups              int64  `json:"credential_groups"`
	NewAPIAuthorizationGroups     int64  `json:"new_api_authorization_groups"`
	BillingAttributionsPerDay     int64  `json:"billing_attributions_per_day"`
	ActiveModelAttributionsPerDay int64  `json:"active_model_attributions_per_day"`
	OriginPingAttributionsPerDay  int64  `json:"origin_ping_attributions_per_day"`
	ScheduledAttributionsPerDay   int64  `json:"scheduled_attributions_per_day"`
	MaxAttributionsPerDay         int64  `json:"max_attributions_per_day"`
	KeyDayCapacity                int64  `json:"key_day_capacity"`
	OverLimitCredentialGroups     int64  `json:"over_limit_credential_groups"`
	UnresolvedBillingTargets      int64  `json:"unresolved_billing_targets"`
	UnresolvedActiveTargets       int64  `json:"unresolved_active_targets"`
	UnresolvedScheduledTargets    int64  `json:"unresolved_scheduled_targets"`
}

// Each bucket is a confirmed sharing lower bound, not a unique-key census.
// Management authorization IDs may refer to the same secret as another ID or
// inference key. Without decrypting them, that overlap remains unknown.
type MonitoringProbeCoverageBillingScopes struct {
	Version                        int   `json:"version"`
	Sites                          int64 `json:"sites"`
	CredentialGroups               int64 `json:"credential_groups"`
	NewAPIAuthorizationGroups      int64 `json:"new_api_authorization_groups"`
	MaxSiteRequestsPerSweep        int64 `json:"max_site_requests_per_sweep"`
	MaxCredentialRequestsPerSweep  int64 `json:"max_credential_requests_per_sweep"`
	SiteSweepCapacity              int64 `json:"site_sweep_capacity"`
	CredentialSweepCapacity        int64 `json:"credential_sweep_capacity"`
	OverLimitSites                 int64 `json:"over_limit_sites"`
	OverLimitCredentialGroups      int64 `json:"over_limit_credential_groups"`
	UnresolvedSites                int64 `json:"unresolved_sites"`
	UnresolvedCredentials          int64 `json:"unresolved_credentials"`
	UnresolvedNewAPIAuthorizations int64 `json:"unresolved_new_api_authorizations"`
}

// Inventory inputs stay internal. No credentials, site names, authorization
// IDs or binding/credential fingerprints enter the administrator response.
type MonitoringProbeCoverageAccount struct {
	Account                   Account
	NewAPIBindingIdentity     string
	NewAPIAuthorizationID     int64
	NewAPIAuthorizationSite   string
	NewAPIAuthorizationUserID int64
}

type MonitoringProbeCoveragePlan struct {
	Plan        ScheduledTestPlan
	Group       bool
	Account     *Account                     `json:"-"`
	JudgeGroup  *MonitoringProbeCoveragePool `json:"-"`
	AnswerGroup *MonitoringProbeCoveragePool `json:"-"`
	JevConfig   *ContentModerationConfig     `json:"-"`
}

// A complete, unfiltered candidate superset in the same database snapshot.
// Live availability must not turn a temporarily absent route into a guarantee.
type MonitoringProbeCoveragePool struct {
	Group    *Group
	ID       int64
	Complete bool
	Accounts []Account
}

func CompileMonitoringProbeCoverage(policy MonitoringProbeBudgetSettings, billing UpstreamBillingProbeSettings,
	accounts []MonitoringProbeCoverageAccount, complete bool, plans []MonitoringProbeCoveragePlan, plansComplete bool,
	candy []ChannelMonitorV2CandyProbe, candyComplete bool, active []ChannelMonitor, activeComplete bool, now time.Time) *MonitoringProbeCoverage {
	result := &MonitoringProbeCoverage{
		ObservedAt: now.UTC(), BudgetRevision: policy.Revision, BillingEnabled: billing.Enabled,
		IntervalMinutes: billing.IntervalMinutes, InventoryComplete: complete,
		RunnerAccountsPerMinute: upstreamBillingProbeMaxPerCycle,
		RegularMinuteCapacity:   policy.RequestsPerMinute * int64(100-policy.RecoveryReservePercent) / 100,
		RegularDayCapacity:      policy.RequestsPerDay * int64(100-policy.RecoveryReservePercent) / 100,
		Enforced:                policy.Enabled, CanSave: true, BlockingReasons: []string{}, Warnings: []string{},
		PlanInventoryComplete: plansComplete, CandyInventoryComplete: candyComplete,
		ActiveInventoryComplete: activeComplete,
		// These are source-level omissions, not observed enabled inventory.
		// Node configuration, future events and traffic-dependent V3 idle
		// probes cannot be inferred from the compiled periodic inventory.
		UnestimatedDemandSources: []string{"account_quota_cycle", "ollama_usage", "opencode_usage", "responses_capability", "event_diagnostics", "v3_idle_probes"},
		ScheduleWindowStart:      now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour),
	}
	result.ScheduleWindowEnd = result.ScheduleWindowStart.Add(24 * time.Hour)
	if result.RegularMinuteCapacity < 1 {
		result.RegularMinuteCapacity = 1
	}
	if result.RegularDayCapacity < 1 {
		result.RegularDayCapacity = 1
	}
	scopes := monitoringProbeCoverageBillingDemand{
		view:  &MonitoringProbeCoverageBillingScopes{Version: 1},
		sites: make(map[string]int64), credentials: make(map[string]int64),
		management: make(map[int64]struct{}),
	}
	for _, target := range accounts {
		account := &target.Account
		if !isUpstreamBillingProbeAccount(account) || !account.IsActive() || !upstreamBillingProbeEnabled(account) {
			continue
		}
		result.Accounts++
		if target.NewAPIBindingIdentity != "" && target.NewAPIBindingIdentity == NewAPIAccountFingerprint(account) {
			// Status, wallet, pricing, authenticated user groups and at least one inventory page; raw-key
			// verification and any additional pages can only increase this.
			result.NewAPIAccounts++
			result.MinimumRequestsPerSweep += 5
			scopes.addNewAPI(target)
			continue
		}
		base := upstreamBillingProbeBaseURL(account)
		if account.Platform == PlatformOpenAI && base == "" {
			base = "https://api.openai.com"
		}
		if account.GetCredential("api_key") == "" || (account.Platform != PlatformOpenAI && upstreamBillingProbeTargetIsOfficialAPI(base)) {
			result.UnresolvedAccounts++
			if account.GetCredential("api_key") == "" {
				scopes.view.UnresolvedCredentials++
				if _, err := CanonicalNewAPISite(base); err != nil {
					scopes.view.UnresolvedSites++
				}
			}
			continue
		}
		site, err := CanonicalNewAPISite(base)
		if err != nil {
			result.UnresolvedAccounts++
			scopes.view.UnresolvedSites++
			continue
		}
		requests := int64(1)
		if !upstreamBillingProbeTargetIsOfficialAPI(base) {
			// A completed relay declaration read is followed by the balance read.
			requests++
		}
		result.MinimumRequestsPerSweep += requests
		scopes.sites[site] += requests
		scopes.bucketedTargets++
		headers := make(http.Header)
		applyUpstreamBillingProbeHeaders(headers, account, account.GetCredential("api_key"))
		if scopes.addCredentials(headers, requests, false) {
			scopes.credentialTargets++
		}
	}
	scopes.finish(result, policy, billing)
	result.MinimumSweepBatches = (result.Accounts + upstreamBillingProbeMaxPerCycle - 1) / upstreamBillingProbeMaxPerCycle
	if billing.IntervalMinutes < upstreamBillingProbeMinIntervalMinutes || billing.IntervalMinutes > upstreamBillingProbeMaxIntervalMinutes {
		result.BlockingReasons = append(result.BlockingReasons, "invalid_interval")
	} else if billing.Enabled {
		interval := int64(billing.IntervalMinutes)
		result.MinimumRequestsPerDay = result.MinimumRequestsPerSweep * (1440 / interval)
		if result.Accounts > interval*upstreamBillingProbeMaxPerCycle {
			result.BlockingReasons = append(result.BlockingReasons, "runner_capacity")
		} else if result.Accounts > 0 && result.Accounts == interval*upstreamBillingProbeMaxPerCycle {
			result.Warnings = append(result.Warnings, "runner_no_headroom")
		}
		// These are steady-state full-sweep targets. Requests already delayed
		// by faults/backoff are not treated as completed fresh coverage.
		if policy.Enabled {
			if result.MinimumRequestsPerSweep > result.RegularMinuteCapacity*interval {
				result.BlockingReasons = append(result.BlockingReasons, "minute_capacity")
			}
		}
	}
	periodicSites := make(map[string]int64)
	periodicKeys := make(map[string]int64)
	result.PeriodicSites = &MonitoringProbeCoveragePeriodicSites{
		Version: 2, Scope: "billing_v1_and_scheduled", SiteDayCapacity: policy.SiteRequestsPerMinute * 1440,
	}
	result.PeriodicCredentials = &MonitoringProbeCoveragePeriodicCredentials{
		Version: 2, Scope: "billing_v1_and_scheduled", KeyDayCapacity: policy.KeyRequestsPerMinute * 1440,
	}
	if billing.Enabled {
		result.PeriodicSites.UnresolvedBillingTargets = result.Accounts
		result.PeriodicCredentials.UnresolvedBillingTargets = result.Accounts
		if billing.IntervalMinutes >= upstreamBillingProbeMinIntervalMinutes && billing.IntervalMinutes <= upstreamBillingProbeMaxIntervalMinutes {
			sweeps := int64(1440 / billing.IntervalMinutes)
			for site, requests := range scopes.sites {
				periodicSites[site] = requests * sweeps
				result.PeriodicSites.BillingRequestsPerDay += requests * sweeps
			}
			result.PeriodicSites.UnresolvedBillingTargets -= scopes.bucketedTargets
			result.PeriodicCredentials.UnresolvedBillingTargets -= scopes.credentialTargets
			result.PeriodicCredentials.NewAPIAuthorizationGroups = int64(len(scopes.management))
			for key, requests := range scopes.credentials {
				periodicKeys[key] = requests * sweeps
				result.PeriodicCredentials.BillingAttributionsPerDay += requests * sweeps
			}
		}
	}
	var candidates monitoringCandidateDemand
	result.compileSchedules(plans, periodicSites, periodicKeys, &candidates)
	result.compileCandy(candy)
	result.compileActive(active, periodicSites, periodicKeys)
	candidates.finish(result, policy, periodicSites, periodicKeys)
	result.PeriodicSites.Sites = int64(len(periodicSites))
	for _, requests := range periodicSites {
		if requests > result.PeriodicSites.MaxRequestsPerDay {
			result.PeriodicSites.MaxRequestsPerDay = requests
		}
		if requests > result.PeriodicSites.SiteDayCapacity {
			result.PeriodicSites.OverLimitSites++
		}
	}
	if policy.Enabled && result.PeriodicSites.OverLimitSites > 0 {
		result.BlockingReasons = append(result.BlockingReasons, "periodic_site_capacity")
	}
	if result.PeriodicSites.UnresolvedBillingTargets+result.PeriodicSites.UnresolvedActiveTargets+result.PeriodicSites.UnresolvedScheduledTargets > 0 {
		result.Warnings = append(result.Warnings, "periodic_site_unresolved")
	}
	result.PeriodicCredentials.CredentialGroups = int64(len(periodicKeys))
	for _, requests := range periodicKeys {
		if requests > result.PeriodicCredentials.MaxAttributionsPerDay {
			result.PeriodicCredentials.MaxAttributionsPerDay = requests
		}
		if requests > result.PeriodicCredentials.KeyDayCapacity {
			result.PeriodicCredentials.OverLimitCredentialGroups++
		}
	}
	if policy.Enabled && result.PeriodicCredentials.OverLimitCredentialGroups > 0 {
		result.BlockingReasons = append(result.BlockingReasons, "periodic_key_capacity")
	}
	if result.PeriodicCredentials.UnresolvedBillingTargets+result.PeriodicCredentials.UnresolvedActiveTargets+result.PeriodicCredentials.UnresolvedScheduledTargets > 0 {
		result.Warnings = append(result.Warnings, "periodic_key_unresolved")
	}
	result.MinimumScheduledRequests += result.ScheduledSamples + result.MinimumJudgeRequests
	result.MinimumTotalRequestsPerDay = result.MinimumRequestsPerDay + result.MinimumScheduledRequests + result.MinimumCandyRequests + result.MinimumActiveRequests
	// These families share the same ordinary global minute counters. Spare
	// daily quota cannot fit demand exceeding every minute's combined capacity.
	// This is still only a whole-day lower bound, not phase/peak or runtime SLA.
	if policy.Enabled && result.MinimumTotalRequestsPerDay > result.RegularMinuteCapacity*1440 {
		result.BlockingReasons = append(result.BlockingReasons, "periodic_minute_capacity")
	}
	if policy.Enabled && result.MinimumTotalRequestsPerDay > result.RegularDayCapacity {
		result.BlockingReasons = append(result.BlockingReasons, "day_capacity")
	}
	result.CanSave = !policy.Enabled || len(result.BlockingReasons) == 0
	return result
}

type monitoringProbeCoverageBillingDemand struct {
	view               *MonitoringProbeCoverageBillingScopes
	sites, credentials map[string]int64
	management         map[int64]struct{}
	bucketedTargets    int64
	credentialTargets  int64
}

func (d *monitoringProbeCoverageBillingDemand) addNewAPI(target MonitoringProbeCoverageAccount) {
	site, err := NewAPIAccountSite(&target.Account)
	if err != nil || site != target.NewAPIAuthorizationSite || target.NewAPIAuthorizationID <= 0 || target.NewAPIAuthorizationUserID <= 0 {
		d.view.UnresolvedNewAPIAuthorizations++
		d.view.UnresolvedCredentials++
		if err != nil || site != target.NewAPIAuthorizationSite {
			d.view.UnresolvedSites++
		}
		return
	}
	d.sites[site] += 5
	d.bucketedTargets++
	d.credentials[fmt.Sprintf("new_api_authorization:%d", target.NewAPIAuthorizationID)] += 5
	d.management[target.NewAPIAuthorizationID] = struct{}{}
	// The management secret is deliberately never loaded/decrypted. Reuse the
	// real builder to retain additional final credentials, excluding the known
	// management Authorization header which is represented by the ID group.
	headers := make(http.Header)
	applyNewAPIManagementHeaders(context.Background(), headers, &target.Account, target.NewAPIAuthorizationUserID, "")
	headers.Del("Authorization")
	if d.addCredentials(headers, 5, true) {
		d.credentialTargets++
	}
}

func (d *monitoringProbeCoverageBillingDemand) addCredentials(headers http.Header, requests int64, primaryKnown bool) bool {
	keys := config.UpstreamCredentialFingerprints(&http.Request{Header: headers})
	unresolved := len(keys) == 0 && !primaryKnown
	for _, key := range keys {
		if key == config.UnverifiedUpstreamCredential {
			unresolved = true
			continue
		}
		d.credentials[key] += requests
	}
	if unresolved {
		d.view.UnresolvedCredentials++
	}
	return !unresolved
}

func (d *monitoringProbeCoverageBillingDemand) finish(c *MonitoringProbeCoverage, policy MonitoringProbeBudgetSettings, billing UpstreamBillingProbeSettings) {
	v := d.view
	v.Sites, v.CredentialGroups, v.NewAPIAuthorizationGroups = int64(len(d.sites)), int64(len(d.credentials)), int64(len(d.management))
	validInterval := billing.IntervalMinutes >= upstreamBillingProbeMinIntervalMinutes && billing.IntervalMinutes <= upstreamBillingProbeMaxIntervalMinutes
	if validInterval {
		// Unlike the global regular allowance, per-site and per-key counters do
		// not subtract recovery reserve at physical admission.
		v.SiteSweepCapacity = policy.SiteRequestsPerMinute * int64(billing.IntervalMinutes)
		v.CredentialSweepCapacity = policy.KeyRequestsPerMinute * int64(billing.IntervalMinutes)
	}
	for _, calls := range d.sites {
		if calls > v.MaxSiteRequestsPerSweep {
			v.MaxSiteRequestsPerSweep = calls
		}
		if validInterval && calls > v.SiteSweepCapacity {
			v.OverLimitSites++
		}
	}
	for _, calls := range d.credentials {
		if calls > v.MaxCredentialRequestsPerSweep {
			v.MaxCredentialRequestsPerSweep = calls
		}
		if validInterval && calls > v.CredentialSweepCapacity {
			v.OverLimitCredentialGroups++
		}
	}
	if policy.Enabled && billing.Enabled {
		if v.OverLimitSites > 0 {
			c.BlockingReasons = append(c.BlockingReasons, "site_capacity")
		}
		if v.OverLimitCredentialGroups > 0 {
			c.BlockingReasons = append(c.BlockingReasons, "key_capacity")
		}
	}
	if v.UnresolvedSites+v.UnresolvedCredentials+v.UnresolvedNewAPIAuthorizations > 0 {
		c.Warnings = append(c.Warnings, "billing_scope_unresolved")
	}
	c.BillingScopes = v
}

func (c *MonitoringProbeCoverage) compileActive(monitors []ChannelMonitor, sites, credentials map[string]int64) {
	for _, monitor := range monitors {
		if !monitor.Enabled {
			continue
		}
		c.ActiveMonitors++
		mode := defaultCheckMode(monitor.CheckMode)
		if monitorCheckModeUsesQuota(mode) {
			// Cached/coalesced/passive usage queries have no fixed physical
			// call count. Never forecast them as free or predict their tokens.
			c.ActiveQuotaMonitors++
		}
		if validateProvider(monitor.Provider) != nil || validateCheckMode(monitor.Provider, mode) != nil ||
			validateInterval(monitor.IntervalSeconds) != nil || validateJitter(monitor.JitterSeconds, monitor.IntervalSeconds) != nil {
			c.UnresolvedActiveMonitors++
			c.PeriodicSites.UnresolvedActiveTargets++
			c.PeriodicCredentials.UnresolvedActiveTargets++
			continue
		}
		if mode == MonitorCheckModeQuota {
			continue
		}
		valid := strings.TrimSpace(monitor.PrimaryModel) != ""
		for _, model := range monitor.ExtraModels {
			valid = valid && strings.TrimSpace(model) != ""
		}
		if !valid {
			c.UnresolvedActiveMonitors++
			c.PeriodicSites.UnresolvedActiveTargets++
			c.PeriodicCredentials.UnresolvedActiveTargets++
			continue
		}
		// The runner has unknown phase and ± jitter. A successful-check
		// target uses the longest timer interval as an optimistic lower
		// bound, without startup, retries, overlap skips or worker headroom.
		runs := int64(86400 / (monitor.IntervalSeconds + monitor.JitterSeconds))
		c.ActiveMonitorRuns += runs
		c.MinimumActiveRequests += runs * int64(2+len(monitor.ExtraModels)) // primary + extras + one HEAD
		// Match physical admission: model calls use the configured tenant;
		// the unauthenticated HEAD uses extractOrigin, not that tenant path.
		unresolved := false
		var modelRequests, headRequests int64
		if site, err := CanonicalNewAPISite(monitor.Endpoint); err == nil {
			modelRequests = runs * int64(1+len(monitor.ExtraModels))
			sites[site] += modelRequests
			c.PeriodicSites.ActiveModelRequestsPerDay += modelRequests
		} else {
			unresolved = true
		}
		origin, err := extractOrigin(monitor.Endpoint)
		if site, siteErr := CanonicalNewAPISite(origin); err == nil && siteErr == nil {
			sites[site] += runs
			headRequests = runs
			c.PeriodicSites.OriginPingRequestsPerDay += runs
		} else {
			unresolved = true
		}
		if unresolved {
			c.PeriodicSites.UnresolvedActiveTargets++
		}
		keys := ValidatedChannelMonitorBudgetCredentials(&monitor)
		if len(keys) == 0 || unresolved {
			c.PeriodicCredentials.UnresolvedActiveTargets++
		}
		for _, key := range keys {
			credentials[key] += modelRequests + headRequests
			c.PeriodicCredentials.ActiveModelAttributionsPerDay += modelRequests
			c.PeriodicCredentials.OriginPingAttributionsPerDay += headRequests
		}
	}
	if c.ActiveQuotaMonitors > 0 {
		c.Warnings = append(c.Warnings, "active_quota_unestimated")
	}
	if c.UnresolvedActiveMonitors > 0 {
		c.Warnings = append(c.Warnings, "active_unresolved")
	}
	if !c.ActiveInventoryComplete {
		c.Warnings = append(c.Warnings, "active_inventory_truncated")
	}
}

func (c *MonitoringProbeCoverage) compileCandy(probes []ChannelMonitorV2CandyProbe) {
	for _, probe := range probes {
		if !probe.Enabled {
			continue
		}
		c.CandyProbes++
		if strings.TrimSpace(probe.Model) == "" || probe.IntervalMinutes < 1 || probe.IntervalMinutes > 1440 {
			c.UnresolvedCandyProbes++
			continue
		}
		interval := time.Duration(probe.IntervalMinutes) * time.Minute
		first := c.ScheduleWindowStart.Truncate(interval)
		if first.Before(c.ScheduleWindowStart) {
			first = first.Add(interval)
		}
		// Match runOne's absolute UTC slots, not a midnight-reset cadence. The
		// partial slot carried in from the previous day may already be claimed.
		if first.Before(c.ScheduleWindowEnd) {
			c.MinimumCandyRequests += 1 + int64(c.ScheduleWindowEnd.Add(-time.Nanosecond).Sub(first)/interval)
		}
	}
	if c.UnresolvedCandyProbes > 0 {
		c.Warnings = append(c.Warnings, "candy_unresolved")
	}
	if !c.CandyInventoryComplete {
		c.Warnings = append(c.Warnings, "candy_inventory_truncated")
	}
}

func (c *MonitoringProbeCoverage) compileSchedules(plans []MonitoringProbeCoveragePlan, sites, credentials map[string]int64, candidates *monitoringCandidateDemand) {
	// Reuse each cron expansion across accounts/models. Even 10,000 identical
	// plans expand only once, with at most 1,440 minute slots in this UTC day.
	type cadence struct {
		expression string
		notBefore  time.Time
	}
	runs := make(map[cadence]int64)
	poolScopes := make(map[monitoringCoveragePoolScopeKey]*monitoringCoveragePoolScopeSummary)
	type jevScope struct {
		scope  monitoringCoverageNativeScope
		choice *monitoringCoverageChoice
	}
	jevScopes := make(map[*ContentModerationConfig]jevScope)
	for _, target := range plans {
		plan, cfg := &target.Plan, target.Plan.PelicanConfig
		if !plan.Enabled {
			continue
		}
		if target.Group {
			c.GroupPlans++
		} else {
			c.AccountPlans++
		}
		// Remove a target from these counts only after every known call has a
		// confirmed attribution. Missing or dynamic scope is never zero demand.
		c.PeriodicSites.UnresolvedScheduledTargets++
		c.PeriodicCredentials.UnresolvedScheduledTargets++
		if strings.TrimSpace(plan.ModelID) == "" || plan.NextRunAt == nil || plan.NextRunAt.IsZero() ||
			(cfg != nil && cfg.Quality != nil && cfg.Quality.Action == QualityActionOpenAITwoFAAdmission) {
			c.UnresolvedPlans++
			continue
		}
		samples, judge := int64(1), int64(0)
		unresolved := false
		if cfg != nil {
			if isOpenAICodexStateProbePlan(cfg) && (target.Group || cfg.ParallelCount != 1 || len(cfg.ModelIDs) > 1) {
				c.UnresolvedPlans++
				continue
			}
			if target.Group && (isUpstreamCachePlan(cfg) || isModelTracePlan(cfg)) {
				c.UnresolvedPlans++
				continue
			}
			copy := *cfg
			prepared := *plan
			prepared.PelicanConfig = &copy
			if err := validateUpstreamCachePlan(&prepared); err != nil {
				c.UnresolvedPlans++
				continue
			}
			if err := validateModelTracePlan(&prepared); err != nil {
				c.UnresolvedPlans++
				continue
			}
			parallel := cfg.ParallelCount
			if target.Group && parallel < 1 {
				parallel = 1
			}
			models := 1
			if !target.Group && len(cfg.ModelIDs) > 0 {
				models = len(cfg.ModelIDs)
				for _, model := range cfg.ModelIDs {
					if strings.TrimSpace(model) == "" {
						models = 0
						break
					}
				}
			}
			if parallel < 1 || parallel > 8 || models < 1 || models > 50 || models*parallel > 100 {
				unresolved = true
			} else {
				samples = int64(models * parallel)
				if !target.Group && cfg.Quality != nil && cfg.Quality.Judge != nil && !isOpenAICodexStateProbePlan(cfg) {
					switch cfg.Quality.Judge.Kind {
					case "", "llm", "jev":
						judge = samples
					default:
						unresolved = true
					}
				}
			}
		} else if target.Group {
			unresolved = true
		}
		if unresolved {
			c.UnresolvedPlans++
			continue
		}
		notBefore := c.ScheduleWindowStart
		if plan.NextRunAt.After(notBefore) {
			notBefore = *plan.NextRunAt
		}
		key := cadence{plan.CronExpression, notBefore.UTC()}
		count, found := runs[key]
		if !found {
			schedule, err := scheduledTestCronParser.Parse(plan.CronExpression)
			if err != nil {
				c.UnresolvedPlans++
				continue
			}
			for next := schedule.Next(notBefore.Add(-time.Nanosecond).In(time.Local)); !next.IsZero() && next.Before(c.ScheduleWindowEnd); next = schedule.Next(next) {
				count++
			}
			runs[key] = count
		}
		c.ScheduledRuns += count
		c.ScheduledSamples += count * samples
		c.MinimumJudgeRequests += count * judge
		calls := count * samples
		if isModelTracePlan(cfg) {
			c.MinimumScheduledRequests += 2 * count * samples
			calls += 2 * count * samples
		}
		if isToolCallPlan(cfg) || isOpenAICodexStateProbePlan(cfg) {
			// Tools need a result continuation; state probes mint then continue.
			// Both are one sample with two physical calls, not an extra judge.
			// Actual admission can defer either turn without creating usage.
			c.MinimumScheduledRequests += count * samples
			calls += count * samples
		}
		if isUpstreamCachePlan(cfg) {
			c.MinimumScheduledRequests += count * samples * int64(len(cfg.CacheProbe.IntervalsMS))
			calls += count * samples * int64(len(cfg.CacheProbe.IntervalsMS))
		}
		answerScopes := monitoringCoverageAdaptiveScopes(target)
		var answerChoice *monitoringCoverageChoice
		if len(answerScopes) == 0 {
			site, keys, known := monitoringCoverageScheduledScope(target)
			if target.Group {
				site, keys, known, answerChoice = monitoringCoverageGroupScope(target, poolScopes)
			}
			answerScopes = []monitoringCoverageNativeScope{{site, keys, known}}
		} else {
			additional := count * samples * int64(len(answerScopes)-1)
			c.MinimumScheduledRequests += additional
			calls += additional
		}
		// Adaptive answers contribute once per physical protocol. Dedicated
		// tool/cache runners retain their original repeated single-route count.
		scopeCalls := calls / int64(len(answerScopes))
		siteKnown, keyKnown := true, true
		for _, scope := range answerScopes {
			if scope.site != "" {
				if scopeCalls > 0 {
					sites[scope.site] += scopeCalls
				}
				c.PeriodicSites.ScheduledRequestsPerDay += scopeCalls
			}
			for _, key := range scope.keys {
				if scopeCalls > 0 {
					credentials[key] += scopeCalls
				}
				c.PeriodicCredentials.ScheduledAttributionsPerDay += scopeCalls
			}
			siteKnown = siteKnown && scope.site != ""
			keyKnown = keyKnown && scope.known
			if target.Group {
				candidates.add(answerChoice, scopeCalls, scope.site, scope.keys, scope.known)
			}
		}
		if judge > 0 {
			judgeSite, judgeKeys, judgeKeysKnown, judgeChoice := monitoringCoverageJudgeScope(target, poolScopes)
			if cfg.Quality.Judge.Kind == "jev" && cfg.Quality.Judge.GroupID == 0 && cfg.Quality.Judge.ModelID == "" {
				scope, found := jevScopes[target.JevConfig]
				if !found {
					scope.scope, scope.choice = monitoringCoverageJevScope(target.JevConfig)
					jevScopes[target.JevConfig] = scope
				}
				judgeSite, judgeKeys, judgeKeysKnown, judgeChoice = scope.scope.site, scope.scope.keys, scope.scope.known, scope.choice
			}
			candidates.add(judgeChoice, count*judge, judgeSite, judgeKeys, judgeKeysKnown)
			if judgeSite != "" {
				if count > 0 {
					sites[judgeSite] += count * judge
				}
				c.PeriodicSites.ScheduledRequestsPerDay += count * judge
			}
			for _, key := range judgeKeys {
				if count > 0 {
					credentials[key] += count * judge
				}
				c.PeriodicCredentials.ScheduledAttributionsPerDay += count * judge
			}
			siteKnown = siteKnown && judgeSite != ""
			keyKnown = keyKnown && judgeKeysKnown
		}
		if siteKnown {
			c.PeriodicSites.UnresolvedScheduledTargets--
		}
		if keyKnown {
			c.PeriodicCredentials.UnresolvedScheduledTargets--
		}
	}
	if c.UnresolvedPlans > 0 {
		c.Warnings = append(c.Warnings, "scheduled_unresolved")
	}
	if !c.PlanInventoryComplete {
		c.Warnings = append(c.Warnings, "scheduled_inventory_truncated")
	}
}

func monitoringCoverageJevScope(cfg *ContentModerationConfig) (monitoringCoverageNativeScope, *monitoringCoverageChoice) {
	if cfg == nil {
		return monitoringCoverageNativeScope{}, nil
	}
	keys := cfg.apiKeys()
	if len(keys) == 0 {
		return monitoringCoverageNativeScope{}, nil
	}
	summary := &monitoringCoveragePoolScopeSummary{sites: make(map[string]int), keys: make(map[string]int)}
	var site string
	for i, key := range keys {
		endpoint, err := typesafe.SystemOneURL(cfg.keyBaseURL(key))
		if err != nil {
			return monitoringCoverageNativeScope{}, nil
		}
		candidate, err := CanonicalNewAPISite(strings.TrimSuffix(endpoint, typesafe.SystemOnePath))
		if err != nil {
			return monitoringCoverageNativeScope{}, nil
		}
		summary.sites[candidate]++
		request := &http.Request{Header: http.Header{"Authorization": {"Bearer " + key}}}
		fingerprints := config.UpstreamCredentialFingerprints(request)
		if len(fingerprints) != 1 || fingerprints[0] == config.UnverifiedUpstreamCredential {
			summary.unknown++
		} else {
			summary.keys[fingerprints[0]]++
		}
		if i == 0 {
			site = candidate
		} else if candidate != site {
			site = ""
		}
	}
	var common []string
	if len(keys) == 1 {
		request := &http.Request{Header: http.Header{"Authorization": {"Bearer " + keys[0]}}}
		common = config.UpstreamCredentialFingerprints(request)
		if len(common) != 1 || common[0] == config.UnverifiedUpstreamCredential {
			common = nil
		}
	}
	return monitoringCoverageNativeScope{site: site, keys: common, known: len(common) == 1}, &monitoringCoverageChoice{summary: summary}
}

type monitoringCoveragePoolScopeKey struct {
	first *Account
	count int
	model string
}

type monitoringCoverageNativeScope struct {
	site  string
	keys  []string
	known bool
}

type monitoringCoveragePoolScopeSummary struct {
	members           map[int64]monitoringCoverageNativeScope
	sites, keys       map[string]int
	first             [2]int64
	keyCount, unknown int
}

// Ordinary graders use their complete group membership and exclude only the
// tested account. Group answers separately supply the wider all-mode pool.
func monitoringCoverageJudgeScope(target MonitoringProbeCoveragePlan, cache map[monitoringCoveragePoolScopeKey]*monitoringCoveragePoolScopeSummary) (string, []string, bool, *monitoringCoverageChoice) {
	cfg, group := target.Plan.PelicanConfig, target.JudgeGroup
	if target.Group || target.Plan.AccountID <= 0 || cfg == nil || cfg.Quality == nil || cfg.Quality.Judge == nil || group == nil || !group.Complete {
		return "", nil, false, nil
	}
	judge := cfg.Quality.Judge
	if (judge.Kind != "" && judge.Kind != "llm") || judge.GroupID <= 0 || judge.GroupID != group.ID || strings.TrimSpace(judge.ModelID) == "" {
		return "", nil, false, nil
	}
	return monitoringCoveragePoolScope(group, judge.ModelID, target.Plan.AccountID, cache)
}

func monitoringCoverageGroupScope(target MonitoringProbeCoveragePlan, cache map[monitoringCoveragePoolScopeKey]*monitoringCoveragePoolScopeSummary) (string, []string, bool, *monitoringCoverageChoice) {
	pool, cfg := target.AnswerGroup, target.Plan.PelicanConfig
	if !target.Group || pool == nil || pool.Group == nil || pool.ID <= 0 || pool.Group.ID != pool.ID || !pool.Group.IsActive() ||
		pool.Group.ClaudeCodeOnly || pool.Group.RequireOAuthOnly || pool.Group.FallbackGroupID != nil ||
		cfg == nil || (cfg.TestChannel != "" && cfg.TestChannel != "native") || cfg.Quality != nil || len(cfg.ModelIDs) != 0 ||
		(cfg.QuestionKind != "" && cfg.QuestionKind != "pelican") || strings.TrimSpace(target.Plan.ModelID) == "" {
		return "", nil, false, nil
	}
	switch pool.Group.Platform {
	case PlatformOpenAI, PlatformAnthropic, PlatformGemini:
	default:
		return "", nil, false, nil
	}
	return monitoringCoveragePoolScope(pool, target.Plan.ModelID, 0, cache)
}

// A candidate array may be shared by many groups in the same snapshot. Its
// immutable slice identity avoids O(groups*accounts) rescans; self exclusion
// remains local to the ordinary grader, never the group answer's pool.
func monitoringCoveragePoolScope(group *MonitoringProbeCoveragePool, model string, excludedID int64, cache map[monitoringCoveragePoolScopeKey]*monitoringCoveragePoolScopeSummary) (string, []string, bool, *monitoringCoverageChoice) {
	if group == nil || !group.Complete || len(group.Accounts) == 0 {
		return "", nil, false, nil
	}
	key := monitoringCoveragePoolScopeKey{first: &group.Accounts[0], count: len(group.Accounts), model: model}
	summary := cache[key]
	if summary == nil {
		summary = &monitoringCoveragePoolScopeSummary{members: make(map[int64]monitoringCoverageNativeScope), sites: make(map[string]int), keys: make(map[string]int)}
		for _, account := range group.Accounts {
			if account.ID <= 0 {
				return "", nil, false, nil
			}
			if _, duplicate := summary.members[account.ID]; duplicate {
				return "", nil, false, nil
			}
			if len(summary.members) < len(summary.first) {
				summary.first[len(summary.members)] = account.ID
			}
			native := MonitoringProbeCoveragePlan{Account: &account, Plan: ScheduledTestPlan{AccountID: account.ID, ModelID: model}}
			site, keys, known := monitoringCoverageScheduledScope(native)
			summary.members[account.ID] = monitoringCoverageNativeScope{site, keys, known}
			summary.sites[site]++
			for _, credential := range keys {
				summary.keys[credential]++
			}
			summary.keyCount += len(keys)
			if !known {
				summary.unknown++
			}
		}
		if cache != nil {
			cache[key] = summary
		}
	}
	remaining, keyCount, unknown := len(summary.members), summary.keyCount, summary.unknown
	excluded, found := summary.members[excludedID]
	if found {
		remaining--
		keyCount -= len(excluded.keys)
		if !excluded.known {
			unknown--
		}
	}
	if remaining == 0 {
		return "", nil, false, nil
	}
	seedID := summary.first[0]
	if seedID == excludedID {
		seedID = summary.first[1]
	}
	seed := summary.members[seedID]
	siteCount := summary.sites[seed.site]
	if found && excluded.site == seed.site {
		siteCount--
	}
	site := seed.site
	if siteCount != remaining {
		site = ""
	}
	common := make([]string, 0, len(seed.keys))
	for _, credential := range seed.keys {
		count := summary.keys[credential]
		if found {
			for _, selfKey := range excluded.keys {
				if selfKey == credential {
					count--
					break
				}
			}
		}
		if count == remaining {
			common = append(common, credential)
		}
	}
	return site, common, unknown == 0 && len(common) > 0 && keyCount == remaining*len(common), &monitoringCoverageChoice{summary, excludedID}
}

// Both ordinary footprint compilers use the same route/credential boundary.
func monitoringCoverageScheduledAccount(target MonitoringProbeCoveragePlan) *Account {
	a, cfg := target.Account, target.Plan.PelicanConfig
	if target.Group || a == nil || a.ID <= 0 || target.Plan.AccountID != a.ID || a.Type != AccountTypeAPIKey || a.IsCredentialShadow() || a.HasManagedOpenAIConnections() ||
		a.IsSyntheticUITest() || a.gatewayProtocolsPending() || a.AuthConnectionID != "" ||
		(cfg != nil && (cfg.TestChannel == "bps" || isOpenAICodexStateProbePlan(cfg))) {
		return nil
	}
	models := []string{target.Plan.ModelID}
	if cfg != nil && len(cfg.ModelIDs) > 0 {
		models = cfg.ModelIDs
	}
	for _, model := range models {
		if a.IsExcelBPSEnabledForModel(model) || a.IsPrismBrowserEnabledForModel(model) || isOpenAIImageModel(a.GetMappedModel(model)) {
			return nil
		}
	}
	return a
}

func monitoringCoverageAdaptiveScopes(target MonitoringProbeCoveragePlan) []monitoringCoverageNativeScope {
	a, cfg := target.Account, target.Plan.PelicanConfig
	if target.Group || a == nil || a.ID <= 0 || target.Plan.AccountID != a.ID || a.Type != AccountTypeAPIKey ||
		a.IsCredentialShadow() || a.IsSyntheticUITest() || !a.RoutesProtocolByInbound() || !a.IsAdaptiveAPIProtocol() ||
		isToolCallPlan(cfg) || isUpstreamCachePlan(cfg) || isModelTracePlan(cfg) || isOpenAICodexStateProbePlan(cfg) ||
		(cfg != nil && cfg.TestChannel != "" && cfg.TestChannel != "native") {
		return nil
	}
	protocols := []string{APIProtocolChatCompletions}
	for _, protocol := range []string{APIProtocolAnthropic, APIProtocolResponses} {
		if a.providerSupportsProtocol(protocol) {
			protocols = append(protocols, protocol)
		}
	}
	// Preserve the physical-call lower bound even when attribution is opaque.
	scopes := make([]monitoringCoverageNativeScope, len(protocols))
	if monitoringCoverageScheduledAccount(target) == nil {
		return scopes
	}
	for i, protocol := range protocols {
		base := a.GetOpenAIBaseURL()
		if protocol != APIProtocolChatCompletions {
			base = a.GetCNProtocolBaseURL(protocol)
		}
		scopes[i] = monitoringCoverageNativeProtocolScope(a, protocol, base)
	}
	return scopes
}

// The fixed and adaptive native testers share final authentication rules but
// choose their bases differently. Keep the caller's actual endpoint explicit.
func monitoringCoverageNativeProtocolScope(a *Account, protocol, base string) monitoringCoverageNativeScope {
	key := strings.TrimSpace(a.GetOpenAIProtocolAPIKey())
	if key == "" {
		return monitoringCoverageNativeScope{}
	}
	headers := make(http.Header)
	if protocol == APIProtocolAnthropic {
		setAnthropicAPIKeyAuthHeader(headers, a, key, base)
	} else {
		headers.Set("Authorization", "Bearer "+key)
	}
	a.ApplyHeaderOverrides(headers)
	return monitoringCoverageRequestScope(base, headers)
}

// Only the fixed native families used by ordinary graders are compiled here.
// Adaptive account tests have a separate physical protocol inventory above;
// that inventory is not evidence of how an independent grader chooses a route.
func monitoringCoverageScheduledScope(target MonitoringProbeCoveragePlan) (string, []string, bool) {
	a := monitoringCoverageScheduledAccount(target)
	if a == nil {
		return "", nil, false
	}
	base := a.GetCredential("base_url")
	headers := make(http.Header)
	key := a.GetCredential("api_key")
	if strings.TrimSpace(key) == "" {
		return "", nil, false
	}
	switch a.Platform {
	case PlatformOpenAI:
		base = a.GetOpenAIBaseURL()
		headers.Set("Authorization", "Bearer "+a.GetOpenAIProtocolAPIKey())
		a.ApplyHeaderOverrides(headers)
	case PlatformAnthropic:
		base = a.GetBaseURL()
		setAnthropicAPIKeyAuthHeader(headers, a, key, base)
		a.ApplyHeaderOverrides(headers)
	case PlatformGemini:
		// The native Gemini test builder deliberately does not apply account
		// header overrides, unlike Responses, Chat and Messages builders.
		if base == "" {
			base = geminicli.AIStudioBaseURL
		}
		headers.Set("x-goog-api-key", key)
	default:
		cfg := target.Plan.PelicanConfig
		if !a.RoutesProtocolByInbound() || a.IsAdaptiveAPIProtocol() || isToolCallPlan(cfg) || isUpstreamCachePlan(cfg) || isModelTracePlan(cfg) ||
			(cfg != nil && cfg.TestChannel != "" && cfg.TestChannel != "native") {
			return "", nil, false
		}
		protocol := a.GetAPIProtocol()
		base = a.GetOpenAIBaseURL()
		if protocol == APIProtocolAnthropic {
			base = a.GetAnthropicProtocolBaseURL()
		}
		scope := monitoringCoverageNativeProtocolScope(a, protocol, base)
		return scope.site, scope.keys, scope.known
	}
	scope := monitoringCoverageRequestScope(base, headers)
	return scope.site, scope.keys, scope.known
}

func monitoringCoverageRequestScope(base string, headers http.Header) monitoringCoverageNativeScope {
	site, err := CanonicalNewAPISite(base)
	if err != nil {
		return monitoringCoverageNativeScope{}
	}
	keys, known := config.UpstreamCredentialFingerprints(&http.Request{Header: headers}), true
	confirmed := make([]string, 0, len(keys))
	for _, fingerprint := range keys {
		if fingerprint == config.UnverifiedUpstreamCredential {
			known = false
		} else {
			confirmed = append(confirmed, fingerprint)
		}
	}
	return monitoringCoverageNativeScope{site, confirmed, known && len(confirmed) > 0}
}

func (c *MonitoringProbeCoverage) ValidateSave() error {
	if c.CanSave {
		return nil
	}
	return infraerrors.BadRequest("MONITORING_PROBE_COVERAGE_IMPOSSIBLE",
		fmt.Sprintf("configured monitoring coverage exceeds capacity (%v): %d billing accounts, %d minutes, at least %d calls/sweep and %d calls/day including %d scheduled, %d candy and %d V1 model/HEAD calls; quota demand is unestimated; regular day capacity is %d; increase capacity or relax the cadence", c.BlockingReasons, c.Accounts, c.IntervalMinutes, c.MinimumRequestsPerSweep, c.MinimumTotalRequestsPerDay, c.MinimumScheduledRequests, c.MinimumCandyRequests, c.MinimumActiveRequests, c.RegularDayCapacity))
}

func (s *MonitoringProbeBudgetService) PreviewCoverage(ctx context.Context, settings MonitoringProbeBudgetSettings, drafts ...*MonitoringProbePlanDraft) (*MonitoringProbeCoverage, error) {
	if err := settings.Validate(); err != nil {
		return nil, err
	}
	if s == nil || s.repo == nil {
		return nil, ErrMonitoringProbeBudgetUnavailable
	}
	if len(drafts) > 1 || len(drafts) == 1 && drafts[0] == nil {
		return nil, ErrMonitoringProbePlanDraft
	}
	if len(drafts) == 1 {
		if _, err := drafts[0].Plan(time.Now()); err != nil {
			return nil, err
		}
	}
	coverage, err := s.repo.PreviewCoverage(ctx, settings, drafts...)
	if err != nil || coverage == nil {
		return coverage, err
	}
	return s.runtimeCoverage(coverage), nil
}
