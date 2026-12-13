package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/stretchr/testify/require"
)

func coverageAccounts(count int) []MonitoringProbeCoverageAccount {
	items := make([]MonitoringProbeCoverageAccount, count)
	for i := range items {
		items[i].Account = Account{ID: int64(i + 1), Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
			Credentials: map[string]any{"api_key": "private-coverage-fixture", "base_url": "https://relay.invalid/v1"},
			Extra:       map[string]any{UpstreamBillingProbeEnabledExtraKey: true}}
	}
	return items
}

func TestMonitoringProbeCoverageLowerBound(t *testing.T) {
	p := DefaultMonitoringProbeBudgetSettings()
	p.Enabled = true
	b := UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}
	items := coverageAccounts(100)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.FixedZone("fixture", 8*3600))
	c := CompileMonitoringProbeCoverage(p, b, items, true, nil, true, nil, true, nil, true, now)
	require.True(t, c.CanSave)
	require.EqualValues(t, 200, c.MinimumRequestsPerSweep)
	require.EqualValues(t, 57600, c.MinimumRequestsPerDay)
	require.EqualValues(t, 5, c.MinimumSweepBatches)
	require.EqualValues(t, 480, c.RegularMinuteCapacity)
	require.EqualValues(t, 80000, c.RegularDayCapacity)
	require.Equal(t, now.UTC(), c.ObservedAt)
	require.Equal(t, []string{"runner_no_headroom"}, c.Warnings)
	c = CompileMonitoringProbeCoverage(p, b, coverageAccounts(101), true, nil, true, nil, true, nil, true, now)
	require.False(t, c.CanSave)
	require.Contains(t, c.BlockingReasons, "runner_capacity")
	require.Error(t, c.ValidateSave())
	p.Enabled = false
	require.True(t, CompileMonitoringProbeCoverage(p, b, coverageAccounts(101), true, nil, true, nil, true, nil, true, now).CanSave, "enforcement can always be disabled")
	b.Enabled = false
	c = CompileMonitoringProbeCoverage(p, b, items, true, nil, true, nil, true, nil, true, now)
	require.Zero(t, c.MinimumRequestsPerDay)
	require.True(t, c.CanSave)
}

func TestMonitoringProbeCoveragePhysicalAndUnknown(t *testing.T) {
	items := coverageAccounts(9)
	items[0].NewAPIBindingIdentity = NewAPIAccountFingerprint(&items[0].Account)
	items[1].NewAPIBindingIdentity = "stale-binding"
	items[2].Account.Credentials["base_url"] = "https://api.openai.com/v1"
	items[3].Account.Credentials["api_key"] = ""
	items[4].Account.Credentials["base_url"] = "not-a-site"
	items[5].Account.Platform = PlatformAnthropic
	items[5].Account.Credentials["base_url"] = "https://api.anthropic.com"
	items[6].Account.Status = "inactive"
	items[7].Account.Type = AccountTypeOAuth
	items[8].Account.Extra[UpstreamBillingProbeEnabledExtraKey] = false
	c := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}, items, false, nil, true, nil, true, nil, true, time.Now())
	require.EqualValues(t, 6, c.Accounts)
	require.EqualValues(t, 1, c.NewAPIAccounts)
	require.EqualValues(t, 3, c.UnresolvedAccounts)
	require.EqualValues(t, 8, c.MinimumRequestsPerSweep)
	require.False(t, c.InventoryComplete)
}

func TestMonitoringProbeCoverageReserveAndLimits(t *testing.T) {
	p := DefaultMonitoringProbeBudgetSettings()
	p.Enabled, p.RequestsPerMinute, p.RequestsPerDay = true, 1, 1
	p.RecoveryReservePercent = 80
	c := CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}, coverageAccounts(3), true, nil, true, nil, true, nil, true, time.Now())
	require.EqualValues(t, 1, c.RegularMinuteCapacity)
	require.EqualValues(t, 1, c.RegularDayCapacity)
	require.ElementsMatch(t, []string{"minute_capacity", "periodic_minute_capacity", "day_capacity"}, c.BlockingReasons)
	for _, interval := range []int{0, -1, 1441} {
		c = CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: interval}, nil, true, nil, true, nil, true, nil, true, time.Now())
		require.Contains(t, c.BlockingReasons, "invalid_interval")
	}
	// Actual-usage token budgets are deliberately not forecast or reserved.
	p = DefaultMonitoringProbeBudgetSettings()
	p.Enabled, p.TokensPerMinute, p.TokensPerDay = true, 1, 1
	c = CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}, coverageAccounts(1), true, nil, true, nil, true, nil, true, time.Now())
	require.True(t, c.CanSave)
}

func TestMonitoringProbeCoveragePeriodicMinuteCombined(t *testing.T) {
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 2, 100000, 0
	billing := UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}
	monitors := []ChannelMonitor{{Enabled: true, Provider: MonitorProviderOpenAI,
		Endpoint: "https://other.invalid/v1", PrimaryModel: "model-a", IntervalSeconds: 60}}
	compile := func(accounts []MonitoringProbeCoverageAccount, active []ChannelMonitor) *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(policy, billing, accounts, true, nil, true, nil, true, active, true, time.Now())
	}
	require.True(t, compile(coverageAccounts(1), nil).CanSave, "billing alone fits the global minute and day limits")
	require.True(t, compile(nil, monitors).CanSave, "one V1 monitor exactly fits two physical requests per minute")
	combined := compile(coverageAccounts(1), monitors)
	require.EqualValues(t, 2976, combined.MinimumTotalRequestsPerDay)
	require.EqualValues(t, 100000, combined.RegularDayCapacity)
	require.False(t, combined.CanSave, "spare daily quota cannot repair insufficient total minute capacity")
	require.Equal(t, []string{"periodic_minute_capacity"}, combined.BlockingReasons)
	require.ErrorContains(t, combined.ValidateSave(), "periodic_minute_capacity")
	policy.RequestsPerMinute = 3
	require.True(t, compile(coverageAccounts(1), monitors).CanSave)
	policy.RequestsPerMinute, policy.Enabled = 2, false
	require.True(t, compile(coverageAccounts(1), monitors).CanSave, "observation and explicit enforcement disable remain repair paths")
}

func TestMonitoringProbeCoveragePeriodicMinuteScheduled(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	next := now.Add(time.Minute)
	for _, tc := range []struct {
		name  string
		cfg   *PelicanTestConfig
		group bool
		calls int64
	}{
		{"connectivity", nil, false, 1440},
		{"parallel answers", &PelicanTestConfig{ParallelCount: 2}, false, 2880},
		{"multiple models", &PelicanTestConfig{ParallelCount: 1, ModelIDs: []string{"model-a", "model-b"}}, false, 2880},
		{"llm judge", &PelicanTestConfig{ParallelCount: 1, Quality: &QualityPolicy{Judge: &QualityJudgeConfig{Kind: "llm"}}}, false, 2880},
		{"jev judge", &PelicanTestConfig{ParallelCount: 1, Quality: &QualityPolicy{Judge: &QualityJudgeConfig{Kind: "jev"}}}, false, 2880},
		{"state two turns", &PelicanTestConfig{QuestionKind: OpenAICodexStateProbeQuestionKind, ParallelCount: 1}, false, 2880},
		{"tool two turns", &PelicanTestConfig{QuestionKind: "tool_call", ParallelCount: 1}, false, 2880},
		{"cache cold and warm rounds", &PelicanTestConfig{QuestionKind: UpstreamCacheQuestionKind, ParallelCount: 1,
			CacheProbe: &UpstreamCacheProbeInput{Model: "model-a", IntervalsMS: []int{0, 1}, PrefixBlocks: 16, TimeoutSeconds: 10}}, false, 4320},
		{"group samples", &PelicanTestConfig{ParallelCount: 2}, true, 2880},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 1, 100000, 0
			plan := MonitoringProbeCoveragePlan{Group: tc.group, Plan: ScheduledTestPlan{Enabled: true, ModelID: "model-a", CronExpression: "* * * * *", NextRunAt: &next, PelicanConfig: tc.cfg}}
			compile := func() *MonitoringProbeCoverage {
				return CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			}
			view := compile()
			require.Equal(t, tc.calls, view.MinimumTotalRequestsPerDay)
			require.Equal(t, tc.calls <= 1440, view.CanSave)
			if tc.calls > 1440 {
				require.Equal(t, []string{"periodic_minute_capacity"}, view.BlockingReasons)
			}
			policy.RequestsPerMinute = tc.calls / 1440
			require.True(t, compile().CanSave, "exact aggregate minute capacity must remain valid")
			policy.RecoveryReservePercent = 50
			require.Equal(t, tc.calls <= 1440, compile().CanSave, "ordinary demand cannot spend the recovery reserve")
			policy.Enabled = false
			require.True(t, compile().CanSave)
			policy.Enabled, plan.Plan.Enabled = true, false
			require.True(t, compile().CanSave, "pausing a plan can repair an impossible cadence")
			plan.Plan.Enabled = true
			future := view.ScheduleWindowEnd
			plan.Plan.NextRunAt = &future
			require.Zero(t, compile().MinimumTotalRequestsPerDay)
			require.True(t, compile().CanSave, "do not invent work before a future next_run_at")
		})
	}
}

func TestMonitoringProbeCoveragePeriodicMinuteCandy(t *testing.T) {
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 1, 100000, 0
	probes := []ChannelMonitorV2CandyProbe{{Enabled: true, GroupID: 1, Model: "model-a", IntervalMinutes: 1}, {Enabled: true, GroupID: 2, Model: "model-b", IntervalMinutes: 1}}
	compile := func() *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, nil, true, probes, true, nil, true, time.Now())
	}
	view := compile()
	require.EqualValues(t, 2880, view.MinimumCandyRequests)
	require.False(t, view.CanSave)
	require.Equal(t, []string{"periodic_minute_capacity"}, view.BlockingReasons)
	probes[1].Enabled = false
	require.True(t, compile().CanSave, "one one-minute probe exactly fits one minute request")
	probes[1].Enabled, probes[1].IntervalMinutes = true, 2
	require.False(t, compile().CanSave, "a slower second source still consumes the same global minute allowance")
	policy.RequestsPerMinute = 2
	require.True(t, compile().CanSave)
}

func TestMonitoringProbeCoverageBillingSharedScopeLimits(t *testing.T) {
	for _, scope := range []string{"site", "key"} {
		t.Run(scope, func(t *testing.T) {
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled = true
			if scope == "site" {
				policy.SiteRequestsPerMinute = 1
			} else {
				policy.KeyRequestsPerMinute = 1
			}
			items := coverageAccounts(3)
			if scope == "site" {
				for i := range items {
					items[i].Account.Credentials["api_key"] = fmt.Sprintf("independent-key-%d", i)
				}
			} else {
				for i := range items {
					items[i].Account.Credentials["base_url"] = fmt.Sprintf("https://relay-%d.invalid/v1", i)
				}
			}
			coverage := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}, items, true, nil, true, nil, true, nil, true, time.Now())
			require.False(t, coverage.CanSave, "six calls sharing a five-call scope must be rejected even with spare global capacity")
			require.Contains(t, coverage.BlockingReasons, scope+"_capacity")
			require.Error(t, coverage.ValidateSave())
		})
	}
}

func TestMonitoringProbeCoveragePeriodicSitesCombinedShortfall(t *testing.T) {
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent, policy.SiteRequestsPerMinute = true, 0, 2
	billing := UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}
	monitors := []ChannelMonitor{{Enabled: true, Provider: MonitorProviderOpenAI,
		Endpoint: "https://relay.invalid/v1", PrimaryModel: "model-a", IntervalSeconds: 60}}
	compile := func(accounts []MonitoringProbeCoverageAccount, active []ChannelMonitor) *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(policy, billing, accounts, true, nil, true, nil, true, active, true, time.Now())
	}
	require.True(t, compile(coverageAccounts(1), nil).CanSave)
	require.True(t, compile(nil, monitors).CanSave, "2880 V1 calls exactly fit the 2/minute site's full-day capacity")
	combined := compile(coverageAccounts(1), monitors)
	require.EqualValues(t, 2976, combined.MinimumTotalRequestsPerDay)
	require.False(t, combined.CanSave, "independently valid families must not hide a combined same-site shortfall")
	require.Contains(t, combined.BlockingReasons, "periodic_site_capacity")
	require.EqualValues(t, 96, combined.PeriodicSites.BillingRequestsPerDay)
	require.EqualValues(t, 1440, combined.PeriodicSites.ActiveModelRequestsPerDay)
	require.EqualValues(t, 1440, combined.PeriodicSites.OriginPingRequestsPerDay)
	require.EqualValues(t, 2976, combined.PeriodicSites.MaxRequestsPerDay)
	require.EqualValues(t, 2880, combined.PeriodicSites.SiteDayCapacity)
	require.EqualValues(t, 1, combined.PeriodicSites.OverLimitSites)
}

func TestMonitoringProbeCoveragePeriodicSitesTenantAndOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, billingSite, monitorSite string
		sites, maximum, excess         int64
	}{
		{"same_tenant", "https://RELAY.invalid:443/tenant/v1/", "https://relay.invalid/tenant/v1", 2, 1536, 1},
		{"different_tenant", "https://relay.invalid/tenant-a/v1", "https://relay.invalid/tenant-b/v1", 3, 1440, 0},
		{"head_shares_origin", "https://relay.invalid/v1", "https://relay.invalid/tenant/v1", 2, 1536, 1},
		{"different_port", "https://relay.invalid:8443/tenant/v1", "https://relay.invalid/tenant/v1", 3, 1440, 0},
		{"different_origin", "https://other.invalid/tenant/v1", "https://relay.invalid/tenant/v1", 3, 1440, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.SiteRequestsPerMinute, policy.RecoveryReservePercent = true, 1, 80
			accounts := coverageAccounts(1)
			accounts[0].Account.Credentials["base_url"] = tc.billingSite
			active := []ChannelMonitor{{Enabled: true, Provider: MonitorProviderOpenAI, Endpoint: tc.monitorSite, PrimaryModel: "model-a", IntervalSeconds: 60}}
			c := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}, accounts, true, nil, true, nil, true, active, true, time.Now())
			require.EqualValues(t, tc.sites, c.PeriodicSites.Sites)
			require.EqualValues(t, tc.maximum, c.PeriodicSites.MaxRequestsPerDay)
			require.EqualValues(t, tc.excess, c.PeriodicSites.OverLimitSites)
			require.EqualValues(t, 1440, c.PeriodicSites.SiteDayCapacity, "global reserve is not subtracted from site counters")
			require.EqualValues(t, 2976, c.MinimumTotalRequestsPerDay, "per-site contributions must not double global demand")
			require.Equal(t, tc.excess == 0, c.CanSave)
			encoded, err := json.Marshal(c)
			require.NoError(t, err)
			for _, private := range []string{"relay.invalid", "other.invalid", "tenant-a", "tenant-b", accounts[0].Account.GetCredential("api_key")} {
				require.NotContains(t, string(encoded), private)
			}
		})
	}
}

func TestMonitoringProbeCoveragePeriodicSitesUnknownAndDisable(t *testing.T) {
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.SiteRequestsPerMinute, policy.RecoveryReservePercent = true, 1, 0
	billing := UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}
	accounts := coverageAccounts(3)
	accounts[0].Account.Credentials["base_url"] = "invalid"
	accounts[1].Account.Credentials["api_key"] = ""
	accounts[2].NewAPIBindingIdentity = NewAPIAccountFingerprint(&accounts[2].Account)
	active := []ChannelMonitor{
		{Enabled: true, Provider: MonitorProviderOpenAI, Endpoint: "invalid", PrimaryModel: "model-a", IntervalSeconds: 60},
		{Enabled: true, Provider: MonitorProviderOpenAI, Endpoint: "https://private.invalid/v1", PrimaryModel: "", IntervalSeconds: 60},
		{Enabled: true, Provider: MonitorProviderAntigravity, CheckMode: MonitorCheckModeQuota, IntervalSeconds: 60},
		{Enabled: false, Provider: MonitorProviderOpenAI, Endpoint: "https://private.invalid/v1", PrimaryModel: "model-a", IntervalSeconds: 60},
	}
	compile := func() *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(policy, billing, accounts, false, nil, true, nil, true, active, false, time.Now())
	}
	c := compile()
	require.True(t, c.CanSave, "unknown targets alone do not prove a shortfall")
	require.EqualValues(t, 3, c.PeriodicSites.UnresolvedBillingTargets)
	require.EqualValues(t, 2, c.PeriodicSites.UnresolvedActiveTargets)
	require.Zero(t, c.PeriodicSites.Sites)
	require.Zero(t, c.PeriodicSites.BillingRequestsPerDay)
	require.Contains(t, c.Warnings, "periodic_site_unresolved")
	billing.Enabled = false
	require.Zero(t, compile().PeriodicSites.UnresolvedBillingTargets)
	active = []ChannelMonitor{{Enabled: true, Provider: MonitorProviderOpenAI, Endpoint: "https://relay.invalid/v1", PrimaryModel: "model-a", ExtraModels: []string{"model-b"}, IntervalSeconds: 60, JitterSeconds: 30}}
	c = compile()
	require.EqualValues(t, 2880, c.PeriodicSites.MaxRequestsPerDay, "longest interval supplies the optimistic lower bound")
	require.False(t, c.CanSave, "V1-only shortfalls must be rejected even with billing off")
	require.Equal(t, []string{"periodic_site_capacity"}, c.BlockingReasons)
	policy.Enabled = false
	c = compile()
	require.True(t, c.CanSave, "disabling enforcement remains a repair path")
	require.EqualValues(t, 1, c.PeriodicSites.OverLimitSites, "observation does not hide the shortfall")
}

func TestMonitoringProbeCoveragePeriodicSitesManagementAndInvalidCadence(t *testing.T) {
	accounts := coverageAccounts(1)
	a := &accounts[0]
	a.NewAPIBindingIdentity, a.NewAPIAuthorizationID, a.NewAPIAuthorizationUserID = NewAPIAccountFingerprint(&a.Account), 1, 2
	a.NewAPIAuthorizationSite = "https://relay.invalid"
	billing := UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}
	compile := func() *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), billing, accounts, true, nil, true, nil, true, nil, true, time.Now())
	}
	c := compile()
	require.EqualValues(t, 240, c.PeriodicSites.BillingRequestsPerDay)
	require.Zero(t, c.PeriodicSites.UnresolvedBillingTargets)
	billing.IntervalMinutes = 0
	c = compile()
	require.Zero(t, c.PeriodicSites.BillingRequestsPerDay)
	require.EqualValues(t, 1, c.PeriodicSites.UnresolvedBillingTargets)
	require.Contains(t, c.BlockingReasons, "invalid_interval")
}

func TestMonitoringProbeCoverageBillingFinalWireScopes(t *testing.T) {
	for _, scenario := range []string{"blocked_auth_override", "additional", "duplicate", "disabled_override", "unknown", "adaptive", "canonical"} {
		t.Run(scenario, func(t *testing.T) {
			items := coverageAccounts(3)
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.KeyRequestsPerMinute = true, 1
			groups, maximum, unknown := int64(4), int64(6), int64(0)
			for i := range items {
				a := &items[i].Account
				a.Credentials["api_key"] = fmt.Sprintf("stored-%d", i)
				a.Credentials[credKeyHeaderOverrideEnabled] = true
				headers := map[string]any{"api-key": "final-shared-fixture"}
				switch scenario {
				case "blocked_auth_override":
					headers = map[string]any{"authorization": "Bearer final-shared-fixture", "x-api-key": "final-shared-fixture"}
					groups, maximum = 3, 2
				case "additional":
					headers["x-custom"] = "unmetered-header"
				case "duplicate":
					a.Credentials["api_key"] = "final-shared-fixture"
					groups = 1
				case "disabled_override":
					a.Credentials[credKeyHeaderOverrideEnabled] = false
					groups, maximum = 3, 2
				case "unknown":
					a.Credentials["api_key"] = "ambiguous credential with spaces"
					groups = 1
					unknown = 3
				case "adaptive":
					a.Platform = PlatformKimi
					a.Credentials["api_protocol"] = APIProtocolAdaptive
					a.Credentials["base_url"] = fmt.Sprintf("https://unused-%d.invalid/v1", i)
					a.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: "https://relay.invalid/v1"}
				case "canonical":
					a.Credentials["base_url"] = []string{"https://RELAY.invalid:443/tenant/v1/", "https://relay.invalid/tenant", "https://relay.invalid:8443/tenant/v1"}[i]
				}
				a.Credentials[credKeyHeaderOverrides] = headers
			}
			c := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}, items, true, nil, true, nil, true, nil, true, time.Now())
			s := c.BillingScopes
			require.NotNil(t, s)
			require.Equal(t, groups, s.CredentialGroups)
			require.Equal(t, maximum, s.MaxCredentialRequestsPerSweep)
			require.Equal(t, unknown, s.UnresolvedCredentials)
			require.Equal(t, maximum <= 5, c.CanSave)
			require.EqualValues(t, 6, c.MinimumRequestsPerSweep, "multiple credential buckets must not multiply physical calls")
			if scenario == "canonical" {
				require.EqualValues(t, 2, s.Sites, "tenant path and non-default port remain distinct")
				require.EqualValues(t, 4, s.MaxSiteRequestsPerSweep)
			} else {
				require.EqualValues(t, 1, s.Sites)
			}
			raw, err := json.Marshal(c)
			require.NoError(t, err)
			for _, private := range []string{"final-shared-fixture", "stored-", "relay.invalid", "unused-"} {
				require.NotContains(t, string(raw), private)
			}
		})
	}
}

func TestMonitoringProbeCoverageBillingManagementScopes(t *testing.T) {
	for _, scenario := range []string{"shared_authorization", "separate_authorizations", "extra_shared_credential", "missing_profile", "changed_site", "stale_binding"} {
		t.Run(scenario, func(t *testing.T) {
			items := coverageAccounts(3)
			for i := 0; i < 2; i++ {
				a := &items[i].Account
				a.Credentials[credKeyHeaderOverrideEnabled] = true
				headers := map[string]any{"authorization": "Bearer ignored-management-override", "cookie": "ignored-cookie"}
				if scenario == "extra_shared_credential" {
					headers["api-key"] = "private-coverage-fixture"
				}
				a.Credentials[credKeyHeaderOverrides] = headers
				items[i].NewAPIBindingIdentity = NewAPIAccountFingerprint(a)
				items[i].NewAPIAuthorizationID, items[i].NewAPIAuthorizationUserID = 7, 42
				items[i].NewAPIAuthorizationSite = "https://relay.invalid"
				if scenario == "separate_authorizations" {
					items[i].NewAPIAuthorizationID += int64(i)
				}
				if scenario == "missing_profile" {
					items[i].NewAPIAuthorizationID = 0
				}
				if scenario == "changed_site" {
					items[i].NewAPIAuthorizationSite = "https://old.invalid"
				}
				if scenario == "stale_binding" {
					items[i].NewAPIBindingIdentity = "stale"
				}
			}
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.KeyRequestsPerMinute = true, 1
			c := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}, items, true, nil, true, nil, true, nil, true, time.Now())
			s := c.BillingScopes
			switch scenario {
			case "shared_authorization":
				require.EqualValues(t, 10, s.MaxCredentialRequestsPerSweep)
				require.EqualValues(t, 2, s.CredentialGroups, "management traffic must not use the inference-key bucket")
				require.EqualValues(t, 1, s.NewAPIAuthorizationGroups)
				require.False(t, c.CanSave)
			case "separate_authorizations":
				require.EqualValues(t, 5, s.MaxCredentialRequestsPerSweep)
				require.EqualValues(t, 3, s.CredentialGroups, "separate opaque authorizations are not proven identical")
				require.True(t, c.CanSave)
			case "extra_shared_credential":
				require.EqualValues(t, 12, s.MaxCredentialRequestsPerSweep, "additional final auth headers still share the relay's credential bucket")
				require.EqualValues(t, 2, s.CredentialGroups)
				require.False(t, c.CanSave)
			case "missing_profile", "changed_site":
				require.EqualValues(t, 2, s.UnresolvedNewAPIAuthorizations)
				require.EqualValues(t, 2, s.UnresolvedCredentials)
				require.EqualValues(t, 2, s.MaxCredentialRequestsPerSweep)
				require.Contains(t, c.Warnings, "billing_scope_unresolved")
				require.True(t, c.CanSave, "unknowns alone do not prove a shortfall")
			case "stale_binding":
				require.Zero(t, c.NewAPIAccounts)
				require.Zero(t, s.NewAPIAuthorizationGroups)
				require.EqualValues(t, 6, s.MaxCredentialRequestsPerSweep, "blocked auth overrides do not change the fallback relay credential")
				require.EqualValues(t, 6, c.MinimumRequestsPerSweep)
				require.False(t, c.CanSave)
			}
			raw, err := json.Marshal(c)
			require.NoError(t, err)
			for _, private := range []string{"authorization:7", "ignored-management", "ignored-cookie", "relay.invalid", "old.invalid", "private-coverage-fixture", items[0].NewAPIBindingIdentity} {
				if private != "stale" {
					require.NotContains(t, string(raw), private)
				}
			}
		})
	}
}

func TestMonitoringProbeCoverageBillingScopeBoundaryAndDisable(t *testing.T) {
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.KeyRequestsPerMinute, policy.SiteRequestsPerMinute = true, 1, 1
	policy.RecoveryReservePercent = 80
	items := coverageAccounts(3)
	items[0].Account.Credentials["base_url"] = "https://api.openai.com/v1" // one official call + two relay pairs = five shared-key calls
	billing := UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}
	c := CompileMonitoringProbeCoverage(policy, billing, items, true, nil, true, nil, true, nil, true, time.Now())
	require.True(t, c.CanSave, "scope limits do not subtract global recovery reserve")
	require.EqualValues(t, 5, c.BillingScopes.CredentialSweepCapacity)
	require.EqualValues(t, 5, c.BillingScopes.MaxCredentialRequestsPerSweep)
	items[0].Account.Credentials["base_url"] = "https://relay.invalid/v1"
	c = CompileMonitoringProbeCoverage(policy, billing, items, false, nil, true, nil, true, nil, true, time.Now())
	require.ElementsMatch(t, []string{"site_capacity", "key_capacity", "periodic_site_capacity", "periodic_key_capacity"}, c.BlockingReasons)
	require.False(t, c.CanSave, "incomplete inventory cannot hide a proven lower-bound shortfall")
	policy.Enabled = false
	require.True(t, CompileMonitoringProbeCoverage(policy, billing, items, true, nil, true, nil, true, nil, true, time.Now()).CanSave)
	policy.Enabled, billing.Enabled = true, false
	require.True(t, CompileMonitoringProbeCoverage(policy, billing, items, true, nil, true, nil, true, nil, true, time.Now()).CanSave)
}

func coveragePlan(now time.Time, group bool, cron string, models, parallel int, judge string) MonitoringProbeCoveragePlan {
	cfg := &PelicanTestConfig{QuestionKind: "candy", ParallelCount: parallel}
	for i := 0; i < models; i++ {
		cfg.ModelIDs = append(cfg.ModelIDs, fmt.Sprintf("model-%d", i))
	}
	if judge != "none" {
		cfg.Quality = &QualityPolicy{Action: QualityActionObserveOnly, Judge: &QualityJudgeConfig{Kind: judge}}
	}
	return MonitoringProbeCoveragePlan{Group: group, Plan: ScheduledTestPlan{Enabled: true, ModelID: "model-0", CronExpression: cron, PelicanConfig: cfg, NextRunAt: &now}}
}

func TestMonitoringProbeCoverageScheduledSharedScope(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 1000, 100000, 0
	policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 1, 1
	accounts := coverageAccounts(1)
	plan := coveragePlan(now, false, "* * * * *", 1, 1, "none")
	plan.Account = &accounts[0].Account
	plan.Plan.AccountID = accounts[0].Account.ID
	compile := func(plans []MonitoringProbeCoveragePlan) *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}, accounts, true, plans, true, nil, true, nil, true, now)
	}
	view := compile([]MonitoringProbeCoveragePlan{plan})
	require.False(t, view.CanSave)
	require.Contains(t, view.BlockingReasons, "periodic_site_capacity")
	require.Contains(t, view.BlockingReasons, "periodic_key_capacity")
	require.EqualValues(t, 1536, view.MinimumTotalRequestsPerDay)
	require.EqualValues(t, 1536, view.PeriodicSites.MaxRequestsPerDay)
	require.EqualValues(t, 1536, view.PeriodicCredentials.MaxAttributionsPerDay)
	require.EqualValues(t, 1, view.PeriodicCredentials.CredentialGroups)
	require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
	require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
	policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 2, 2
	require.True(t, compile([]MonitoringProbeCoveragePlan{plan}).CanSave)
	policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.Enabled = 1, 1, false
	view = compile([]MonitoringProbeCoveragePlan{plan})
	require.True(t, view.CanSave)
	require.EqualValues(t, 1, view.PeriodicSites.OverLimitSites)
	plan.Plan.Enabled = false
	require.EqualValues(t, 96, compile([]MonitoringProbeCoveragePlan{plan}).MinimumTotalRequestsPerDay)
}

func TestMonitoringProbeCoverageScheduledNativeScope(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, platform, base string
		cfg                  *PelicanTestConfig
		calls                int64
	}{
		{"openai", PlatformOpenAI, "https://relay.invalid/tenant/v1", nil, 24},
		{"anthropic", PlatformAnthropic, "https://relay.invalid/tenant", nil, 24},
		{"gemini", PlatformGemini, "https://relay.invalid/v1beta", nil, 24},
		{"default openai", PlatformOpenAI, "", nil, 24},
		{"default anthropic", PlatformAnthropic, "", nil, 24},
		{"default gemini", PlatformGemini, "", nil, 24},
		{"tools", PlatformOpenAI, "https://relay.invalid/v1", &PelicanTestConfig{QuestionKind: "tool_call", ParallelCount: 1}, 48},
		{"cache", PlatformOpenAI, "https://relay.invalid/v1", &PelicanTestConfig{QuestionKind: UpstreamCacheQuestionKind, ParallelCount: 1,
			CacheProbe: &UpstreamCacheProbeInput{Model: "model-a", IntervalsMS: []int{0, 1}, PrefixBlocks: 16, TimeoutSeconds: 10}}, 72},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := coverageAccounts(1)[0].Account
			account.Platform, account.Credentials["base_url"] = tc.platform, tc.base
			plan := MonitoringProbeCoveragePlan{Account: &account, Plan: ScheduledTestPlan{Enabled: true, AccountID: account.ID, ModelID: "model-a", CronExpression: "0 * * * *", NextRunAt: &now, PelicanConfig: tc.cfg}}
			view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.Equal(t, tc.calls, view.MinimumTotalRequestsPerDay)
			require.Equal(t, tc.calls, view.PeriodicSites.ScheduledRequestsPerDay)
			require.Equal(t, tc.calls, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
			require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
			raw, err := json.Marshal(view)
			require.NoError(t, err)
			for _, secret := range []string{"relay.invalid", "private-coverage-fixture", config.UpstreamKeyFingerprint("private-coverage-fixture")} {
				require.NotContains(t, string(raw), secret)
			}
		})
	}
}

func TestMonitoringProbeCoverageScheduledPhysicalAttribution(t *testing.T) {
	for _, protocol := range []string{"responses", "chat", "messages", "gemini"} {
		t.Run(protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				switch protocol {
				case "responses":
					_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
				case "chat":
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				case "messages":
					_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_scope\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"model-a\",\"content\":[]}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
					_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				case "gemini":
					_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
				}
			}))
			t.Cleanup(server.Close)
			a := coverageAccounts(1)[0].Account
			a.Credentials["base_url"] = server.URL + "/tenant/v1"
			a.Credentials["header_override_enabled"] = true
			a.Credentials["header_overrides"] = map[string]any{"Authorization": "Bearer blocked-fixture", "api-key": "physical-extra-fixture"}
			a.Extra["openai_responses_mode"] = "force_responses"
			switch protocol {
			case "chat":
				a.Extra["openai_responses_mode"] = "force_chat_completions"
			case "messages":
				a.Platform = PlatformAnthropic
			case "gemini":
				a.Platform = PlatformGemini
			}
			budget := &monitoringBudgetRepoStub{}
			transport := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				return server.Client().Do(req)
			}}
			svc := &AccountTestService{accountRepo: &upstreamCacheProbeRepo{account: &a}, cfg: rawChatCompletionsTestConfig(), httpUpstream: monitoringBudgetHTTP{base: transport}}
			svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
			result, err := svc.RunTestBackground(t.Context(), a.ID, "model-a")
			require.NoError(t, err)
			require.Equal(t, "success", result.Status, result.ErrorMessage)
			site, keys, known := monitoringCoverageScheduledScope(MonitoringProbeCoveragePlan{Account: &a, Plan: ScheduledTestPlan{AccountID: a.ID, ModelID: "model-a"}})
			require.True(t, known)
			require.Len(t, budget.requests, 1)
			require.Equal(t, monitoringProbeHash(site), budget.requests[0].SiteHash)
			require.ElementsMatch(t, keys, budget.requests[0].KeyHashes, "forecast must match actual final native authentication, not the stored default key")
			require.Equal(t, 1, budget.released)
		})
	}
}

func TestMonitoringProbeCoverageScheduledFinalCredentials(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		t.Run(platform, func(t *testing.T) {
			a := coverageAccounts(1)[0].Account
			a.Platform = platform
			a.Credentials["header_override_enabled"] = true
			a.Credentials["header_overrides"] = map[string]any{"Authorization": "Bearer blocked-fixture", "api-key": "additional-fixture"}
			headers := make(http.Header)
			switch platform {
			case PlatformOpenAI:
				headers.Set("Authorization", "Bearer "+a.GetOpenAIProtocolAPIKey())
				a.ApplyHeaderOverrides(headers)
			case PlatformAnthropic:
				setAnthropicAPIKeyAuthHeader(headers, &a, a.GetCredential("api_key"), a.GetBaseURL())
				a.ApplyHeaderOverrides(headers)
			case PlatformGemini:
				headers.Set("x-goog-api-key", a.GetCredential("api_key"))
			}
			_, got, known := monitoringCoverageScheduledScope(MonitoringProbeCoveragePlan{Account: &a, Plan: ScheduledTestPlan{AccountID: a.ID, ModelID: "model-a"}})
			require.True(t, known)
			require.ElementsMatch(t, config.UpstreamCredentialFingerprints(&http.Request{Header: headers}), got)
			if platform == PlatformGemini {
				require.Equal(t, []string{config.UpstreamKeyFingerprint("private-coverage-fixture")}, got, "Gemini native tests do not apply account header overrides")
			} else {
				require.Len(t, got, 2, "both confirmed native and additional final credentials are independently attributed")
			}
		})
	}
}

func TestMonitoringProbeCoverageScheduledUnknownScope(t *testing.T) {
	now := time.Now()
	for _, change := range []string{"group", "missing account", "oauth", "managed", "shadow", "gateway", "unsupported platform", "invalid base", "missing key", "judge", "state", "mismatched account", "opaque auth"} {
		t.Run(change, func(t *testing.T) {
			a := coverageAccounts(1)[0].Account
			plan := coveragePlan(now, false, "0 * * * *", 1, 1, "none")
			plan.Account = &a
			plan.Plan.AccountID = a.ID
			siteUnknown, keyUnknown := int64(1), int64(1)
			switch change {
			case "group":
				plan.Group = true
			case "missing account":
				plan.Account = nil
			case "oauth":
				a.Type = AccountTypeOAuth
			case "managed":
				a.Extra["openai_connections_managed"] = true
			case "shadow":
				a.ParentAccountID = &a.ID
			case "gateway":
				a.Platform = PlatformGateway
			case "unsupported platform":
				a.Platform = PlatformGrok
			case "invalid base":
				a.Credentials["base_url"] = "https://invalid.test?api_key=PRIVATE"
			case "missing key":
				delete(a.Credentials, "api_key")
			case "judge":
				plan.Plan.PelicanConfig.Quality = &QualityPolicy{Judge: &QualityJudgeConfig{Kind: "llm"}}
			case "mismatched account":
				plan.Plan.AccountID++
			case "opaque auth":
				siteUnknown = 0
				a.Credentials["api_key"] = "malformed fixture"
			case "state":
				plan.Plan.PelicanConfig = &PelicanTestConfig{QuestionKind: OpenAICodexStateProbeQuestionKind, ParallelCount: 1}
			}
			view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.Equal(t, siteUnknown, view.PeriodicSites.UnresolvedScheduledTargets)
			require.Equal(t, keyUnknown, view.PeriodicCredentials.UnresolvedScheduledTargets)
			if change == "judge" {
				require.EqualValues(t, 24, view.PeriodicSites.ScheduledRequestsPerDay)
				require.EqualValues(t, 48, view.MinimumTotalRequestsPerDay, "independent judge calls cannot be attributed to the tested key")
			} else if change != "opaque auth" {
				require.Zero(t, view.PeriodicSites.ScheduledRequestsPerDay)
				require.Zero(t, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			}
		})
	}
	plan := coveragePlan(now, false, "* * * * *", 1, 1, "none")
	a := coverageAccounts(1)[0].Account
	plan.Account = &a
	plan.Plan.AccountID = a.ID
	future := now.Add(4 * 24 * time.Hour)
	plan.Plan.NextRunAt = &future
	view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
	require.Zero(t, view.MinimumTotalRequestsPerDay)
	require.Zero(t, view.PeriodicSites.Sites, "zero in-window calls must not create empty demand buckets")
	require.Zero(t, view.PeriodicCredentials.CredentialGroups)
}

func TestMonitoringProbeCoverageJevScope(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, scenario := range []string{"shared_site", "single_key", "duplicate_key", "default_site", "per_key_site", "mixed_site", "malformed_url", "unknown_auth", "disabled", "risk_off", "off", "missing", "malformed_config", "wrong_model", "wrong_contract", "future"} {
		t.Run(scenario, func(t *testing.T) {
			stored := ContentModerationConfig{Enabled: true, Mode: ContentModerationModeObserve,
				TypeSafe: &ContentModerationEngineConfig{BaseURL: "https://jev.invalid/tenant/v1", APIKeys: []string{"jev-private-first", "jev-private-second"}}}
			risk := true
			wantSite, wantKeys := int64(144), int64(0)
			switch scenario {
			case "single_key":
				stored.TypeSafe.APIKeys = []string{"jev-private-first"}
				wantKeys = 144
			case "duplicate_key":
				stored.TypeSafe.APIKeys = []string{"jev-private-first", " jev-private-first "}
				wantKeys = 144
			case "default_site":
				stored.TypeSafe.BaseURL = ""
			case "per_key_site":
				stored.TypeSafe.APIKeyBaseURLs = map[string]string{scopedModerationKeyHash("jev-private-second", ContentModerationEngineTypeSafe): "https://JEV.invalid:443/tenant/v1/systemone"}
			case "mixed_site":
				stored.TypeSafe.APIKeyBaseURLs = map[string]string{scopedModerationKeyHash("jev-private-second", ContentModerationEngineTypeSafe): "https://different.invalid/v1"}
				wantSite = 0
			case "malformed_url":
				stored.TypeSafe.BaseURL = "https://jev.invalid?api_key=PRIVATE"
				wantSite = 0
			case "unknown_auth":
				stored.TypeSafe.APIKeys = []string{"malformed key"}
			case "disabled":
				stored.Enabled, wantSite = false, 0
			case "risk_off":
				risk, wantSite = false, 0
			case "off":
				stored.Mode, wantSite = ContentModerationModeOff, 0
			case "missing":
				stored.TypeSafe, wantSite = nil, 0
			case "malformed_config", "wrong_contract":
				wantSite = 0
			case "wrong_model":
				stored.TypeSafe.Model, wantSite = "ordinary-model", 0
			case "future":
				wantSite = 0
			}
			raw, err := json.Marshal(stored)
			require.NoError(t, err)
			if scenario == "malformed_config" {
				raw = []byte("{")
			}
			jev, _ := ParseQualityJevConfig(string(raw), risk)
			plan := coveragePlan(now, false, "0 * * * *", 2, 3, "jev")
			plan.Plan.AccountID, plan.JevConfig = 1, jev
			if scenario == "wrong_contract" {
				plan.Plan.PelicanConfig.Quality.Judge.GroupID = 99
			}
			if scenario == "future" {
				future := now.Add(4 * 24 * time.Hour)
				plan.Plan.NextRunAt = &future
			}
			view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.Equal(t, wantSite, view.PeriodicSites.ScheduledRequestsPerDay)
			require.Equal(t, wantKeys, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			require.EqualValues(t, 1, view.PeriodicSites.UnresolvedScheduledTargets, "the tested account route is still unknown even when the independent JEV scope is confirmed")
			if scenario == "future" {
				require.Zero(t, view.MinimumTotalRequestsPerDay)
				require.Zero(t, view.PeriodicSites.Sites)
			} else {
				require.EqualValues(t, 288, view.MinimumTotalRequestsPerDay)
			}
			if scenario == "default_site" {
				scope, _ := monitoringCoverageJevScope(jev)
				endpoint, err := typesafe.SystemOneURL("")
				require.NoError(t, err)
				site, err := CanonicalNewAPISite(strings.TrimSuffix(endpoint, typesafe.SystemOnePath))
				require.NoError(t, err)
				require.Equal(t, site, scope.site)
			}
			encoded, err := json.Marshal(view)
			require.NoError(t, err)
			for _, secret := range []string{"jev-private", "jev.invalid", config.UpstreamKeyFingerprint("jev-private-first"), "typesafe"} {
				require.NotContains(t, string(encoded), secret)
			}
		})
	}
}

func TestMonitoringProbeCoverageJudgeCommonScope(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, scenario := range []string{"identical", "site only", "key only", "partial key intersection", "unknown candidate", "self exclusion", "self only", "incomplete", "missing group", "wrong group", "jev", "different model", "zero runs"} {
		t.Run(scenario, func(t *testing.T) {
			plan := coveragePlan(now, false, "0 * * * *", 2, 3, "llm")
			tested := coverageAccounts(1)[0].Account
			tested.Credentials["base_url"], tested.Credentials["api_key"] = "https://answer.invalid/v1", "answer-private-key"
			plan.Account, plan.Plan.AccountID = &tested, tested.ID
			plan.Plan.PelicanConfig.Quality.Judge.GroupID, plan.Plan.PelicanConfig.Quality.Judge.ModelID = 8, "judge-model"
			group := &MonitoringProbeCoveragePool{ID: 8, Complete: true, Accounts: []Account{coverageAccounts(1)[0].Account, coverageAccounts(1)[0].Account}}
			for i := range group.Accounts {
				group.Accounts[i].ID = int64(i + 2)
				group.Accounts[i].Credentials["base_url"] = "https://judge.invalid/v1"
			}
			plan.JudgeGroup = group
			wantSites, wantKeys, unresolvedSites, unresolvedKeys := int64(144), int64(144), int64(0), int64(0)
			switch scenario {
			case "site only":
				group.Accounts[1].Credentials["api_key"] = "other-private-key"
				wantKeys, unresolvedKeys = 0, 1
			case "key only":
				group.Accounts[1].Credentials["base_url"] = "https://other-judge.invalid/v1"
				wantSites, unresolvedSites = 0, 1
			case "partial key intersection":
				group.Accounts[1].Credentials["header_override_enabled"] = true
				group.Accounts[1].Credentials["header_overrides"] = map[string]any{"api-key": "additional-private-key"}
				unresolvedKeys = 1
			case "unknown candidate":
				group.Accounts[1].Type = AccountTypeOAuth
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "self exclusion":
				group.Accounts = append(group.Accounts, tested)
			case "self only":
				group.Accounts = []Account{tested}
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "incomplete":
				group.Complete = false
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "missing group":
				plan.JudgeGroup = nil
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "wrong group":
				group.ID++
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "jev":
				plan.Plan.PelicanConfig.Quality.Judge.Kind = "jev"
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "different model":
				plan.Plan.PelicanConfig.ModelIDs = []string{"gpt-image-1"}
				wantSites, wantKeys = 72, 72 // The grader model stays independent.
				unresolvedSites, unresolvedKeys = 1, 1
			case "zero runs":
				future := now.Add(4 * 24 * time.Hour)
				plan.Plan.NextRunAt = &future
				wantSites, wantKeys = 0, 0
			}
			view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			answerCalls := view.ScheduledSamples
			if scenario == "different model" {
				answerCalls = 0
			}
			require.Equal(t, answerCalls+wantSites, view.PeriodicSites.ScheduledRequestsPerDay)
			require.Equal(t, answerCalls+wantKeys, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			require.Equal(t, unresolvedSites, view.PeriodicSites.UnresolvedScheduledTargets)
			require.Equal(t, unresolvedKeys, view.PeriodicCredentials.UnresolvedScheduledTargets)
			require.Equal(t, view.ScheduledSamples+view.MinimumJudgeRequests, view.MinimumTotalRequestsPerDay, "scope attribution does not add physical calls")
			raw, err := json.Marshal(view)
			require.NoError(t, err)
			for _, secret := range []string{"judge.invalid", "answer.invalid", "private-key", config.UpstreamKeyFingerprint("private-coverage-fixture")} {
				require.NotContains(t, string(raw), secret)
			}
		})
	}
}

func TestMonitoringProbeCoverageGroupNativeCommonScope(t *testing.T) {
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	for _, scenario := range []string{"identical", "site only", "key only", "outside group key", "outside group site", "opaque", "empty", "truncated", "missing", "wrong group", "composite", "cli fallback", "oauth only", "quality config", "tool config", "bps", "extra models", "inactive", "zero runs"} {
		t.Run(scenario, func(t *testing.T) {
			plan := coveragePlan(now, true, "0 * * * *", 0, 2, "none")
			plan.Plan.PelicanConfig.QuestionKind = "pelican"
			pool := &MonitoringProbeCoveragePool{ID: 8, Group: &Group{ID: 8, Platform: PlatformOpenAI, Status: StatusActive}, Complete: true}
			for i := range 2 {
				a := coverageAccounts(1)[0].Account
				a.ID = int64(i + 1)
				a.Credentials["base_url"] = "https://group-common.invalid/v1"
				a.Credentials["api_key"] = "shared-group-private-key"
				pool.Accounts = append(pool.Accounts, a)
			}
			plan.AnswerGroup = pool
			wantSites, wantKeys, unresolvedSites, unresolvedKeys := int64(48), int64(48), int64(0), int64(0)
			switch scenario {
			case "site only", "outside group key":
				pool.Accounts[1].Credentials["api_key"] = "other-group-private-key"
				wantKeys, unresolvedKeys = 0, 1
			case "key only", "outside group site":
				pool.Accounts[1].Credentials["base_url"] = "https://other-group.invalid/v1"
				wantSites, unresolvedSites = 0, 1
			case "opaque":
				pool.Accounts[1].Type = AccountTypeOAuth
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "empty":
				pool.Accounts = nil
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "truncated":
				pool.Complete = false
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "missing":
				plan.AnswerGroup = nil
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "wrong group":
				pool.Group.ID++
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "composite":
				pool.Group.Platform = PlatformComposite
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "cli fallback":
				pool.Group.ClaudeCodeOnly = true
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "oauth only":
				pool.Group.RequireOAuthOnly = true
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "quality config":
				plan.Plan.PelicanConfig.Quality = &QualityPolicy{}
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "tool config":
				plan.Plan.PelicanConfig.QuestionKind = "tool_call"
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "bps":
				plan.Plan.PelicanConfig.TestChannel = "bps"
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "extra models":
				plan.Plan.PelicanConfig.ModelIDs = []string{"other-model"}
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "inactive":
				pool.Group.Status = StatusDisabled
				wantSites, wantKeys, unresolvedSites, unresolvedKeys = 0, 0, 1, 1
			case "zero runs":
				future := now.Add(4 * 24 * time.Hour)
				plan.Plan.NextRunAt = &future
				wantSites, wantKeys = 0, 0
			}
			view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.Equal(t, wantSites, view.PeriodicSites.ScheduledRequestsPerDay)
			require.Equal(t, wantKeys, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			require.Equal(t, unresolvedSites, view.PeriodicSites.UnresolvedScheduledTargets)
			require.Equal(t, unresolvedKeys, view.PeriodicCredentials.UnresolvedScheduledTargets)
			require.Equal(t, view.MinimumScheduledRequests, view.MinimumTotalRequestsPerDay, "scope proof must not add group calls or a grader")
			require.Zero(t, view.MinimumJudgeRequests)
			encoded, err := json.Marshal(view)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "group-common.invalid")
			require.NotContains(t, string(encoded), "private-key")
		})
	}
}

func TestMonitoringProbeCoverageCandidateJointCapacity(t *testing.T) {
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	for _, scenario := range []string{"shortfall", "fits", "shared credential", "fixed demand", "opaque member", "truncated", "zero runs", "enforcement disabled"} {
		t.Run(scenario, func(t *testing.T) {
			plan := coveragePlan(now, true, "* * * * *", 0, 3, "none")
			plan.Plan.PelicanConfig.QuestionKind = "pelican"
			pool := &MonitoringProbeCoveragePool{ID: 8, Group: &Group{ID: 8, Platform: PlatformOpenAI, Status: StatusActive}, Complete: true}
			for i := range 2 {
				a := coverageAccounts(1)[0].Account
				a.ID = int64(i + 1)
				a.Credentials["base_url"], a.Credentials["api_key"] = fmt.Sprintf("https://candidate-%d.invalid/tenant/v1", i), fmt.Sprintf("candidate-key-%d", i)
				pool.Accounts = append(pool.Accounts, a)
			}
			plan.AnswerGroup = pool
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = true, 100000, 100, 1, 1, 0
			plans := []MonitoringProbeCoveragePlan{plan}
			wantSave := false
			switch scenario {
			case "fits":
				plan.Plan.PelicanConfig.ParallelCount, wantSave = 2, true
			case "shared credential":
				pool.Accounts[1].Credentials["api_key"] = pool.Accounts[0].Credentials["api_key"]
			case "fixed demand":
				plan.Plan.PelicanConfig.ParallelCount = 2
				fixed := coveragePlan(now, false, "* * * * *", 0, 1, "none")
				fixed.Account, fixed.Plan.AccountID = &pool.Accounts[0], pool.Accounts[0].ID
				plans = append(plans, fixed)
			case "opaque member":
				pool.Accounts[1].Type, wantSave = AccountTypeOAuth, true
			case "truncated":
				pool.Complete, wantSave = false, true
			case "zero runs":
				future := now.Add(4 * 24 * time.Hour)
				plan.Plan.NextRunAt, wantSave = &future, true
			case "enforcement disabled":
				policy.Enabled, wantSave = false, true
			}
			plans[0] = plan
			view := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, plans, true, nil, true, nil, true, now)
			require.Equal(t, wantSave, view.CanSave, "candidate choices cannot manufacture extra site/key capacity")
			if scenario == "shortfall" || scenario == "fixed demand" {
				require.Contains(t, view.BlockingReasons, "candidate_site_capacity")
				require.Contains(t, view.BlockingReasons, "candidate_key_capacity")
				require.Zero(t, view.PeriodicSites.OverLimitSites, "the missing proof concerns an entire candidate subset, not one mandatory site")
				require.Zero(t, view.PeriodicCredentials.OverLimitCredentialGroups)
			}
			data, err := json.Marshal(view)
			require.NoError(t, err)
			require.NotContains(t, string(data), "candidate-0.invalid")
			require.NotContains(t, string(data), "candidate-key-")
			var raw map[string]any
			require.NoError(t, json.Unmarshal(data, &raw))
			require.Contains(t, raw, "candidate_capacity")
		})
	}
}

func TestMonitoringProbeCoverageGroupSharesImmutableInventoryCache(t *testing.T) {
	base := coverageAccounts(1)[0].Account
	base.ID = 1
	base.Credentials["base_url"] = "https://shared-pool.invalid/v1"
	accounts := []Account{base}
	cache := make(map[monitoringCoveragePoolScopeKey]*monitoringCoveragePoolScopeSummary)
	now := time.Now()
	plan := coveragePlan(now, true, "0 * * * *", 0, 1, "none")
	plan.Plan.PelicanConfig.QuestionKind = "pelican"
	for id := int64(1); id <= 100; id++ {
		plan.AnswerGroup = &MonitoringProbeCoveragePool{ID: id, Group: &Group{ID: id, Platform: PlatformOpenAI, Status: StatusActive}, Complete: true, Accounts: accounts}
		site, keys, known, _ := monitoringCoverageGroupScope(plan, cache)
		require.Equal(t, "https://shared-pool.invalid", site)
		require.Len(t, keys, 1)
		require.True(t, known)
	}
	require.Len(t, cache, 1, "sales group count must not multiply scans of the same all-mode platform inventory")
	pool := plan.AnswerGroup
	judge := coveragePlan(now, false, "0 * * * *", 1, 1, "llm")
	judge.Plan.AccountID = 1
	judge.Plan.PelicanConfig.Quality.Judge.GroupID = pool.ID
	judge.Plan.PelicanConfig.Quality.Judge.ModelID = plan.Plan.ModelID
	judge.JudgeGroup = pool
	_, _, known, _ := monitoringCoverageJudgeScope(judge, cache)
	require.False(t, known, "a grader still excludes the tested account even when it shares a cached group inventory")
	_, _, known, _ = monitoringCoverageGroupScope(plan, cache)
	require.True(t, known, "grader self exclusion must not mutate the shared group summary")
	pool.Complete = false
	_, _, known, _ = monitoringCoverageGroupScope(plan, cache)
	require.False(t, known, "a cached complete summary must not revive truncated inventory")
	pool.Complete = true
	accounts[0].Credentials["api_key"] = "new-private-key"
	fresh := make(map[monitoringCoveragePoolScopeKey]*monitoringCoveragePoolScopeSummary)
	_, keys, known, _ := monitoringCoverageGroupScope(plan, fresh)
	require.True(t, known)
	require.Equal(t, []string{config.UpstreamKeyFingerprint("new-private-key")}, keys, "a new SQL snapshot compiles the new final credential")
}

func TestMonitoringProbeCoverageJudgeCacheExclusionAndInvalidation(t *testing.T) {
	now := time.Now()
	group := &MonitoringProbeCoveragePool{ID: 8, Complete: true}
	plans := make([]MonitoringProbeCoveragePlan, 2)
	for i := range plans {
		a := coverageAccounts(1)[0].Account
		a.ID, a.Credentials["api_key"], a.Credentials["base_url"] = int64(i+1), fmt.Sprintf("private-%d", i), fmt.Sprintf("https://route-%d.invalid/v1", i)
		group.Accounts = append(group.Accounts, a)
	}
	for i := range plans {
		plans[i] = coveragePlan(now, false, "0 * * * *", 1, 1, "llm")
		plans[i].Account, plans[i].Plan.AccountID, plans[i].JudgeGroup = &group.Accounts[i], group.Accounts[i].ID, group
		plans[i].Plan.PelicanConfig.Quality.Judge.GroupID, plans[i].Plan.PelicanConfig.Quality.Judge.ModelID = group.ID, "judge-model"
	}
	compile := func() *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, plans, true, nil, true, nil, true, now)
	}
	view := compile()
	require.EqualValues(t, 96, view.MinimumTotalRequestsPerDay)
	require.EqualValues(t, 48, view.PeriodicSites.MaxRequestsPerDay)
	require.EqualValues(t, 48, view.PeriodicCredentials.MaxAttributionsPerDay)
	require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets, "each plan excludes itself, not the first plan's tested account")
	group.Accounts[1].Type = AccountTypeOAuth
	view = compile()
	require.EqualValues(t, 2, view.PeriodicSites.UnresolvedScheduledTargets, "a later compile must not reuse a now-stale native scope")
	group.Accounts = append(group.Accounts, group.Accounts[0])
	_, keys, known, _ := monitoringCoverageJudgeScope(plans[0], nil)
	require.Empty(t, keys, "duplicate/ambiguous candidate identity is not proof")
	require.False(t, known)
}

func BenchmarkMonitoringProbeCoverageJudgeSharedInventory(b *testing.B) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	group := &MonitoringProbeCoveragePool{ID: 8, Complete: true, Accounts: make([]Account, 10000)}
	plans := make([]MonitoringProbeCoveragePlan, len(group.Accounts))
	for i := range group.Accounts {
		a := coverageAccounts(1)[0].Account
		a.ID = int64(i + 1)
		group.Accounts[i] = a
		plans[i] = coveragePlan(now, false, "0 * * * *", 1, 1, "llm")
		plans[i].Account, plans[i].Plan.AccountID, plans[i].JudgeGroup = &group.Accounts[i], a.ID, group
		plans[i].Plan.PelicanConfig.Quality.Judge.GroupID, plans[i].Plan.PelicanConfig.Quality.Judge.ModelID = group.ID, "judge-model"
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, plans, true, nil, true, nil, true, now)
		if view.PeriodicSites.ScheduledRequestsPerDay != 480000 || view.PeriodicSites.UnresolvedScheduledTargets != 0 {
			b.Fatal("shared membership compilation lost scheduled or grading demand")
		}
	}
}

func TestMonitoringProbeCoverageJudgePhysicalFailover(t *testing.T) {
	for _, scope := range []string{"site", "key", "additional key"} {
		t.Run(scope, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"{\\\"verdict\\\":\\\"correct\\\",\\\"reason\\\":\\\"equal\\\"}\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
			}))
			t.Cleanup(server.Close)
			judge, cfg, accounts, slots := judgeFixture()
			for i := 1; i < 3; i++ {
				a := coverageAccounts(1)[0].Account
				a.ID, a.Schedulable, a.Concurrency = int64(i+1), true, 1
				a.Credentials["base_url"] = server.URL
				a.Extra["openai_responses_mode"] = "force_responses"
				switch scope {
				case "site":
					a.Credentials["api_key"] = fmt.Sprintf("physical-judge-key-%d", i)
				case "key":
					a.Credentials["base_url"] = fmt.Sprintf("%s/tenant-%d/v1", server.URL, i)
				case "additional key":
					a.Credentials["api_key"] = fmt.Sprintf("physical-judge-key-%d", i)
					a.Credentials["header_override_enabled"] = true
					a.Credentials["header_overrides"] = map[string]any{"api-key": "shared-additional-key"}
				}
				accounts.accounts[i] = a
			}
			budget := &monitoringBudgetRepoStub{}
			repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{2: &accounts.accounts[1], 3: &accounts.accounts[2]}}
			transport := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				return server.Client().Do(req)
			}}
			tests := &AccountTestService{accountRepo: repo, cfg: rawChatCompletionsTestConfig(), httpUpstream: monitoringBudgetHTTP{base: transport}}
			tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
			judge.monitoringBudget, judge.request = NewMonitoringProbeBudgetService(budget), tests.runQualityJudgeRequest
			result := judge.Judge(t.Context(), 1, cfg, "21")
			require.Equal(t, "correct", result.Verdict, result.Reason)
			require.Equal(t, []int64{2, 3}, slots.acquired)
			require.Equal(t, slots.acquired, slots.released)
			require.Len(t, budget.requests, 2)
			plan := MonitoringProbeCoveragePlan{Plan: ScheduledTestPlan{AccountID: 1, PelicanConfig: cfg}, JudgeGroup: &MonitoringProbeCoveragePool{ID: cfg.Quality.Judge.GroupID, Complete: true, Accounts: accounts.accounts}}
			site, keys, _, _ := monitoringCoverageJudgeScope(plan, nil)
			for _, attempt := range budget.requests {
				if site != "" {
					require.Equal(t, monitoringProbeHash(site), attempt.SiteHash)
				}
				for _, key := range keys {
					require.Contains(t, attempt.KeyHashes, key)
				}
			}
			if scope == "site" {
				require.NotEmpty(t, site)
				require.Empty(t, keys)
			} else {
				require.Len(t, keys, 1)
			}
			require.Equal(t, 2, budget.released)
		})
	}
}

func TestMonitoringProbeCoverageAdaptivePhysicalDemand(t *testing.T) {
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	for _, provider := range []struct {
		platform, mode, protocol string
		shots                    int64
	}{
		{PlatformKimi, AccountModePayG, APIProtocolAdaptive, 3},
		{PlatformKimi, AccountModeCoding, APIProtocolAdaptive, 3},
		{PlatformZhipu, AccountModePayG, APIProtocolAdaptive, 2},
		{PlatformZhipu, AccountModeCoding, APIProtocolAdaptive, 2},
		{PlatformDeepseek, AccountModePayG, APIProtocolAdaptive, 3},
		{PlatformMiniMax, AccountModePayG, APIProtocolAdaptive, 3},
		{PlatformMiniMax, AccountModeCoding, APIProtocolAdaptive, 3},
		{PlatformQwen, AccountModePayG, APIProtocolAdaptive, 1},
		{PlatformDeepseek, AccountModePayG, APIProtocolChatCompletions, 1},
		{PlatformDeepseek, AccountModePayG, APIProtocolResponses, 1},
		{PlatformDeepseek, AccountModePayG, APIProtocolAnthropic, 1},
		{PlatformOpenCodeGo, AccountModeGo, APIProtocolAdaptive, 1},
	} {
		for _, shape := range []string{"connectivity", "answer", "models and judge"} {
			t.Run(provider.platform+"/"+provider.mode+"/"+provider.protocol+"/"+shape, func(t *testing.T) {
				a := coverageAccounts(1)[0].Account
				a.Platform = provider.platform
				a.Credentials["api_protocol"], a.Credentials["account_mode"] = provider.protocol, provider.mode
				plan := coveragePlan(now, false, "* * * * *", 0, 1, "none")
				plan.Account, plan.Plan.AccountID = &a, a.ID
				samples, judges := int64(1), int64(0)
				switch shape {
				case "connectivity":
					plan.Plan.PelicanConfig = nil
				case "models and judge":
					plan.Plan.PelicanConfig.ModelIDs = []string{"model-a", "model-b"}
					plan.Plan.PelicanConfig.ParallelCount = 2
					plan.Plan.PelicanConfig.Quality = &QualityPolicy{Judge: &QualityJudgeConfig{Kind: "llm"}}
					samples, judges = 4, 4
				}
				policy := DefaultMonitoringProbeBudgetSettings()
				perMinute := samples*provider.shots + judges
				policy.Enabled, policy.RequestsPerDay, policy.RequestsPerMinute, policy.RecoveryReservePercent = true, 100000, perMinute, 0
				compile := func() *MonitoringProbeCoverage {
					return CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
				}
				view := compile()
				require.Equal(t, int64(1440)*samples, view.ScheduledSamples)
				require.Equal(t, int64(1440)*judges, view.MinimumJudgeRequests, "the independent grader is not an adaptive endpoint sample")
				require.Equal(t, int64(1440)*perMinute, view.MinimumScheduledRequests)
				require.Equal(t, view.MinimumScheduledRequests, view.MinimumTotalRequestsPerDay)
				require.True(t, view.CanSave)
				if perMinute > 1 {
					policy.RequestsPerMinute--
					require.Contains(t, compile().BlockingReasons, "periodic_minute_capacity")
				}
				policy.RequestsPerMinute = perMinute
				policy.RequestsPerDay = perMinute*1440 - 1
				require.Contains(t, compile().BlockingReasons, "day_capacity")
				policy.Enabled = false
				require.True(t, compile().CanSave, "explicit budget disable remains a repair path")
				future := now.Add(4 * 24 * time.Hour)
				plan.Plan.NextRunAt = &future
				require.Zero(t, compile().MinimumScheduledRequests)
			})
		}
	}
}

func TestMonitoringProbeCoverageAdaptiveProtocolScopes(t *testing.T) {
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	for _, scenario := range []string{"same site", "split tenants", "split origins", "two sites", "extra credential", "duplicate credential", "one invalid site", "missing key", "opaque key", "independent judge", "models and samples", "bps", "tool", "cache"} {
		t.Run(scenario, func(t *testing.T) {
			a := coverageAccounts(1)[0].Account
			a.Platform, a.Credentials["api_protocol"] = PlatformKimi, APIProtocolAdaptive
			a.Credentials["api_key"] = "adaptive-scope-private"
			a.Credentials["base_url"] = "https://adaptive-scope.invalid/tenant/v1"
			bases := map[string]any{APIProtocolChatCompletions: a.Credentials["base_url"], APIProtocolAnthropic: a.Credentials["base_url"], APIProtocolResponses: a.Credentials["base_url"]}
			a.Credentials["api_base_urls"] = bases
			plan := coveragePlan(now, false, "* * * * *", 0, 1, "none")
			plan.Account, plan.Plan.AccountID = &a, a.ID
			sites, maximum, siteCalls, keyCalls, keys, unresolvedSite, unresolvedKey, global := int64(1), int64(4320), int64(4320), int64(4320), int64(1), int64(0), int64(0), int64(4320)
			switch scenario {
			case "split tenants", "models and samples":
				bases[APIProtocolAnthropic], bases[APIProtocolResponses] = "https://adaptive-scope.invalid/messages/v1", "https://adaptive-scope.invalid/responses/v1"
				sites, maximum = 3, 1440
				if scenario == "models and samples" {
					plan.Plan.PelicanConfig.ModelIDs, plan.Plan.PelicanConfig.ParallelCount = []string{"model-a", "model-b"}, 2
					maximum, siteCalls, keyCalls, global = 5760, 17280, 17280, 17280
				}
			case "split origins":
				bases[APIProtocolAnthropic], bases[APIProtocolResponses] = "https://adaptive-messages.invalid/tenant/v1", "https://adaptive-responses.invalid/tenant/v1"
				sites, maximum = 3, 1440
			case "two sites":
				bases[APIProtocolResponses] = "https://adaptive-scope.invalid/responses/v1"
				sites, maximum = 2, 2880
			case "extra credential", "duplicate credential":
				a.Credentials["header_override_enabled"] = true
				a.Credentials["header_overrides"] = map[string]any{"api-key": "adaptive-extra-private", "Authorization": "Bearer blocked-fixture"}
				keyCalls, keys = 8640, 2
				if scenario == "duplicate credential" {
					a.Credentials["header_overrides"] = map[string]any{"api-key": "adaptive-scope-private"}
					keyCalls, keys = 4320, 1
				}
			case "one invalid site":
				bases[APIProtocolResponses] = "https://invalid.test?api_key=PRIVATE"
				siteCalls, keyCalls, maximum, unresolvedSite, unresolvedKey = 2880, 2880, 2880, 1, 1
			case "missing key":
				delete(a.Credentials, "api_key")
				sites, maximum, siteCalls, keyCalls, keys, unresolvedSite, unresolvedKey = 0, 0, 0, 0, 0, 1, 1
			case "opaque key":
				a.Credentials["api_key"] = "malformed fixture"
				keyCalls, keys, unresolvedKey = 1440, 1, 1 // Opaque x-api-key remains confirmed; malformed Bearer calls do not.
			case "independent judge":
				plan.Plan.PelicanConfig.Quality = &QualityPolicy{Judge: &QualityJudgeConfig{Kind: "llm"}}
				unresolvedSite, unresolvedKey, global = 1, 1, 5760
			case "bps", "tool", "cache":
				sites, maximum, siteCalls, keyCalls, keys, unresolvedSite, unresolvedKey, global = 0, 0, 0, 0, 0, 1, 1, 1440
				switch scenario {
				case "bps":
					plan.Plan.PelicanConfig.TestChannel = "bps"
				case "tool":
					plan.Plan.PelicanConfig.QuestionKind, global = ToolCallQuestionKind, 2880
				case "cache":
					plan.Plan.PelicanConfig.QuestionKind, global = UpstreamCacheQuestionKind, 4320
					plan.Plan.PelicanConfig.CacheProbe = &UpstreamCacheProbeInput{Model: "model-0", IntervalsMS: []int{0, 1}, PrefixBlocks: 16, TimeoutSeconds: 10}
				}
			}
			view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.Equal(t, global, view.MinimumTotalRequestsPerDay)
			require.Equal(t, sites, view.PeriodicSites.Sites)
			require.Equal(t, maximum, view.PeriodicSites.MaxRequestsPerDay)
			require.Equal(t, siteCalls, view.PeriodicSites.ScheduledRequestsPerDay)
			require.Equal(t, keys, view.PeriodicCredentials.CredentialGroups)
			require.Equal(t, keyCalls, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			require.Equal(t, unresolvedSite, view.PeriodicSites.UnresolvedScheduledTargets)
			require.Equal(t, unresolvedKey, view.PeriodicCredentials.UnresolvedScheduledTargets)
			site, keySet, known := monitoringCoverageScheduledScope(plan)
			require.Empty(t, site)
			require.Empty(t, keySet)
			require.False(t, known, "a multi-endpoint account test does not prove an ordinary grader's chosen route")
			data, err := json.Marshal(view)
			require.NoError(t, err)
			require.NotContains(t, string(data), "adaptive-scope")
			require.NotContains(t, string(data), "private")
		})
	}
}

func TestMonitoringProbeCoverageFixedProviderScopes(t *testing.T) {
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMiniMax, PlatformQwen, PlatformMistral, PlatformCline} {
		for _, mode := range []string{AccountModePayG, AccountModeCoding} {
			for _, protocol := range []string{APIProtocolChatCompletions, APIProtocolResponses, APIProtocolAnthropic, "", "invalid"} {
				t.Run(platform+"/"+mode+"/"+protocol, func(t *testing.T) {
					a := coverageAccounts(1)[0].Account
					a.Platform = platform
					a.Credentials["api_protocol"], a.Credentials["account_mode"] = protocol, mode
					a.Credentials["base_url"] = "https://fixed-native.invalid/tenant/v1"
					a.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: "https://ignored-chat.invalid/v1", APIProtocolAnthropic: "https://ignored-messages.invalid/v1", APIProtocolResponses: "https://ignored-responses.invalid/v1"}
					plan := coveragePlan(now, false, "* * * * *", 2, 2, "none")
					plan.Account, plan.Plan.AccountID = &a, a.ID
					view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
					require.EqualValues(t, 5760, view.MinimumTotalRequestsPerDay)
					require.EqualValues(t, 5760, view.PeriodicSites.ScheduledRequestsPerDay)
					require.EqualValues(t, 5760, view.PeriodicCredentials.ScheduledAttributionsPerDay)
					require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
					require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
					site, keys, known := monitoringCoverageScheduledScope(plan)
					require.Equal(t, "https://fixed-native.invalid/tenant", site, "fixed protocols do not consume adaptive api_base_urls")
					require.Equal(t, []string{config.UpstreamKeyFingerprint("private-coverage-fixture")}, keys)
					require.True(t, known)
					future := now.Add(4 * 24 * time.Hour)
					plan.Plan.NextRunAt = &future
					view = CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
					require.Zero(t, view.MinimumScheduledRequests)
					require.Zero(t, view.PeriodicSites.Sites)
					require.Zero(t, view.PeriodicCredentials.CredentialGroups)
				})
			}
		}
	}
}

func TestMonitoringProbeCoverageFixedProviderBoundaries(t *testing.T) {
	now := time.Now()
	for _, scenario := range []string{"default chat", "default messages", "default responses", "extra key", "missing key", "invalid base", "shadow", "oauth", "model routed", "adaptive", "unknown channel", "bps", "tool", "cache"} {
		t.Run(scenario, func(t *testing.T) {
			a := coverageAccounts(1)[0].Account
			a.Platform, a.Credentials["api_protocol"] = PlatformKimi, APIProtocolAnthropic
			plan := coveragePlan(now, false, "0 * * * *", 0, 1, "none")
			plan.Account, plan.Plan.AccountID = &a, a.ID
			wantBase, known, keyCount := "https://relay.invalid", true, 1
			switch scenario {
			case "default chat", "default messages", "default responses":
				delete(a.Credentials, "base_url")
				wantBase = strings.TrimSuffix(DefaultKimiPayGBaseURL, "/v1")
				a.Credentials["api_protocol"] = APIProtocolChatCompletions
				switch scenario {
				case "default messages":
					a.Credentials["api_protocol"], wantBase = APIProtocolAnthropic, strings.TrimSuffix(DefaultKimiPayGAnthropicBaseURL, "/v1")
				case "default responses":
					a.Credentials["api_protocol"] = APIProtocolResponses
				}
			case "extra key":
				a.Credentials["header_override_enabled"] = true
				a.Credentials["header_overrides"] = map[string]any{"api-key": "fixed-extra-private", "Authorization": "Bearer blocked-fixture"}
				keyCount = 2
			case "missing key":
				delete(a.Credentials, "api_key")
				known = false
			case "invalid base":
				a.Credentials["base_url"], known = "https://invalid.test?api_key=PRIVATE", false
			case "shadow":
				a.ParentAccountID, known = &a.ID, false
			case "oauth":
				a.Type, known = AccountTypeOAuth, false
			case "model routed":
				a.Platform, known = PlatformOpenCodeGo, false
			case "adaptive":
				a.Credentials["api_protocol"], known = APIProtocolAdaptive, false
			case "unknown channel", "bps":
				plan.Plan.PelicanConfig.TestChannel, known = scenario, false
			case "tool":
				plan.Plan.PelicanConfig.QuestionKind, known = ToolCallQuestionKind, false
			case "cache":
				plan.Plan.PelicanConfig.QuestionKind, known = UpstreamCacheQuestionKind, false
			}
			site, keys, gotKnown := monitoringCoverageScheduledScope(plan)
			require.Equal(t, known, gotKnown)
			if known {
				require.Equal(t, wantBase, site)
				require.Len(t, keys, keyCount)
			} else {
				require.Empty(t, site)
				require.Empty(t, keys)
			}
		})
	}
}

func TestMonitoringProbeCoverageFixedJudgeCommonScope(t *testing.T) {
	now := time.Now()
	for _, scenario := range []string{"fixed common", "adaptive member", "model routed member", "different key", "self only"} {
		t.Run(scenario, func(t *testing.T) {
			plan := coveragePlan(now, false, "0 * * * *", 0, 1, "llm")
			answer := coverageAccounts(1)[0].Account
			plan.Account, plan.Plan.AccountID = &answer, answer.ID
			plan.Plan.PelicanConfig.Quality.Judge.GroupID, plan.Plan.PelicanConfig.Quality.Judge.ModelID = 8, "model-0"
			pool := &MonitoringProbeCoveragePool{ID: 8, Complete: true, Accounts: []Account{answer}}
			for i, platform := range []string{PlatformKimi, PlatformDeepseek} {
				a := coverageAccounts(1)[0].Account
				a.ID, a.Platform = int64(i+2), platform
				a.Credentials["api_protocol"], a.Credentials["base_url"], a.Credentials["api_key"] = APIProtocolAnthropic, "https://fixed-judge.invalid/tenant/v1", "fixed-judge-private"
				pool.Accounts = append(pool.Accounts, a)
			}
			plan.JudgeGroup = pool
			switch scenario {
			case "adaptive member":
				pool.Accounts[2].Credentials["api_protocol"] = APIProtocolAdaptive
			case "model routed member":
				pool.Accounts[2].Platform = PlatformOpenCodeGo
			case "different key":
				pool.Accounts[2].Credentials["api_key"] = "fixed-judge-other-private"
			case "self only":
				pool.Accounts = pool.Accounts[:1]
			}
			site, keys, known, _ := monitoringCoverageJudgeScope(plan, nil)
			if scenario == "fixed common" {
				require.Equal(t, "https://fixed-judge.invalid/tenant", site)
				require.Equal(t, []string{config.UpstreamKeyFingerprint("fixed-judge-private")}, keys)
				require.True(t, known)
			} else {
				require.False(t, known)
			}
			view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.EqualValues(t, 48, view.MinimumTotalRequestsPerDay, "a fixed grader remains one independent physical call per sample")
			if scenario == "fixed common" {
				require.EqualValues(t, 48, view.PeriodicSites.ScheduledRequestsPerDay)
				require.EqualValues(t, 48, view.PeriodicCredentials.ScheduledAttributionsPerDay)
				require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
				require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
			}
		})
	}
}

func TestMonitoringProbeCoverageAdaptiveDedicatedExecutors(t *testing.T) {
	now := time.Now()
	for _, scenario := range []string{"tool", "cache", "state", "bps", "missing", "wrong account", "shadow", "oauth", "group"} {
		t.Run(scenario, func(t *testing.T) {
			a := coverageAccounts(1)[0].Account
			a.Platform, a.Credentials["api_protocol"] = PlatformKimi, APIProtocolAdaptive
			plan := coveragePlan(now, false, "0 * * * *", 0, 1, "none")
			plan.Account, plan.Plan.AccountID = &a, a.ID
			want := int64(24)
			switch scenario {
			case "tool":
				plan.Plan.PelicanConfig.QuestionKind, want = ToolCallQuestionKind, 48
			case "cache":
				plan.Plan.PelicanConfig.QuestionKind, want = UpstreamCacheQuestionKind, 72
				plan.Plan.PelicanConfig.CacheProbe = &UpstreamCacheProbeInput{Model: "model-0", IntervalsMS: []int{0, 1}, PrefixBlocks: 16, TimeoutSeconds: 10}
			case "state":
				plan.Plan.PelicanConfig.QuestionKind, want = OpenAICodexStateProbeQuestionKind, 48
			case "bps":
				plan.Plan.PelicanConfig.TestChannel = "bps"
			case "missing":
				plan.Account = nil
			case "wrong account":
				plan.Plan.AccountID++
			case "shadow":
				parent := int64(99)
				a.ParentAccountID = &parent
			case "oauth":
				a.Type = AccountTypeOAuth
			case "group":
				plan.Group = true
			}
			view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.Equal(t, want, view.MinimumScheduledRequests)
		})
	}
}

func TestMonitoringProbeCoverageNativePhysicalHTTP(t *testing.T) {
	for _, provider := range []struct {
		platform string
		protocol string
		shots    int
	}{
		{PlatformKimi, APIProtocolAdaptive, 3}, {PlatformDeepseek, APIProtocolAdaptive, 3}, {PlatformMiniMax, APIProtocolAdaptive, 3}, {PlatformZhipu, APIProtocolAdaptive, 2}, {PlatformQwen, APIProtocolAdaptive, 1},
		{PlatformKimi, APIProtocolAnthropic, 1}, {PlatformZhipu, APIProtocolAnthropic, 1}, {PlatformDeepseek, APIProtocolResponses, 1}, {PlatformMiniMax, APIProtocolResponses, 1},
		{PlatformQwen, APIProtocolChatCompletions, 1}, {PlatformMistral, APIProtocolChatCompletions, 1}, {PlatformCline, APIProtocolChatCompletions, 1},
	} {
		for _, outcome := range []string{"success", "last endpoint deferred", "cancelled"} {
			t.Run(provider.platform+"/"+provider.protocol+"/"+outcome, func(t *testing.T) {
				var sent, invalid atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					sent.Add(1)
					if r.Header.Get("Authorization") != "Bearer adaptive-final-fixture" && r.Header.Get("x-api-key") != "adaptive-final-fixture" {
						invalid.Add(1)
						http.Error(w, "fixture authentication mismatch", 400)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					switch {
					case strings.Contains(r.URL.Path, "/chat/tenant/"):
						_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<svg></svg>\"},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":3,\"total_tokens\":7}}\n\ndata: [DONE]\n\n")
					case strings.Contains(r.URL.Path, "/messages/tenant/"):
						_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_adaptive\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"model-0\",\"content\":[],\"usage\":{\"input_tokens\":4,\"output_tokens\":0}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"<svg></svg>\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
					case strings.Contains(r.URL.Path, "/responses/tenant/"):
						_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg></svg>\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
					default:
						invalid.Add(1)
						http.Error(w, "fixture route mismatch", 400)
					}
				}))
				t.Cleanup(server.Close)
				a := coverageAccounts(1)[0].Account
				a.Platform = provider.platform
				a.Credentials["api_key"] = "adaptive-final-fixture"
				a.Credentials["api_protocol"] = provider.protocol
				a.Credentials["base_url"] = server.URL + "/chat/tenant/v1"
				a.Credentials["api_base_urls"] = map[string]any{APIProtocolAnthropic: server.URL + "/messages/tenant", APIProtocolResponses: server.URL + "/responses/tenant/v1"}
				switch provider.protocol {
				case APIProtocolAnthropic:
					a.Credentials["base_url"] = server.URL + "/messages/tenant"
				case APIProtocolResponses:
					a.Credentials["base_url"] = server.URL + "/responses/tenant/v1"
					a.Extra["openai_responses_mode"] = "force_responses"
				}
				a.Credentials["header_override_enabled"] = true
				a.Credentials["header_overrides"] = map[string]any{"Authorization": "Bearer blocked-fixture"}
				budget := &monitoringBudgetRepoStub{}
				if outcome == "last endpoint deferred" {
					budget.denyAt = provider.shots
					budget.err = &MonitoringProbeBudgetDenial{Scope: "global_minute", Reason: "request_limit", RetryAt: time.Now().Add(time.Minute)}
				}
				transport := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
					return server.Client().Do(req)
				}}
				svc := &AccountTestService{accountRepo: &upstreamCacheProbeRepo{account: &a}, cfg: rawChatCompletionsTestConfig(), httpUpstream: monitoringBudgetHTTP{base: transport}}
				svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if outcome == "cancelled" {
					cancel()
				}
				result, err := svc.RunPelicanBackground(ctx, a.ID, "model-0", &PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw", ParallelCount: 1})
				require.NoError(t, err)
				want := provider.shots
				switch outcome {
				case "success":
					require.Equal(t, "success", result.Status, result.ErrorMessage)
				case "last endpoint deferred":
					want--
					require.Equal(t, "failed", result.Status)
					require.Len(t, budget.requests, provider.shots)
				case "cancelled":
					want = 0
					require.Equal(t, "failed", result.Status)
				}
				require.EqualValues(t, want, sent.Load())
				require.Equal(t, want, budget.released)
				require.Zero(t, invalid.Load())
				if outcome == "success" {
					require.Len(t, budget.requests, provider.shots)
					for _, request := range budget.requests {
						require.Equal(t, []string{config.UpstreamKeyFingerprint("adaptive-final-fixture")}, request.KeyHashes)
						require.False(t, request.Recovery)
					}
					plan := coveragePlan(time.Now(), false, "0 * * * *", 0, 1, "none")
					plan.Account, plan.Plan.AccountID = &a, a.ID
					scopes := monitoringCoverageAdaptiveScopes(plan)
					if provider.protocol != APIProtocolAdaptive {
						site, keys, known := monitoringCoverageScheduledScope(plan)
						scopes = []monitoringCoverageNativeScope{{site, keys, known}}
					}
					require.Len(t, scopes, provider.shots)
					for i, scope := range scopes {
						require.Equal(t, budget.requests[i].SiteHash, monitoringProbeHash(scope.site), "compiled protocol footprint must match the actual final HTTP admission")
						require.ElementsMatch(t, budget.requests[i].KeyHashes, scope.keys)
						require.True(t, scope.known)
					}
					view := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, time.Now())
					require.EqualValues(t, 24*sent.Load(), view.MinimumScheduledRequests, "coverage must count the original runner's physical native calls")
					sites, keys := make(map[string]int64), make(map[string]int64)
					for _, request := range budget.requests {
						sites[request.SiteHash] += 24
						for _, key := range request.KeyHashes {
							keys[key] += 24
						}
					}
					require.EqualValues(t, len(sites), view.PeriodicSites.Sites)
					require.EqualValues(t, len(keys), view.PeriodicCredentials.CredentialGroups)
					require.EqualValues(t, 24*provider.shots, view.PeriodicSites.ScheduledRequestsPerDay)
					require.EqualValues(t, 24*provider.shots, view.PeriodicCredentials.MaxAttributionsPerDay)
					require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
					require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
					if provider.protocol != APIProtocolAdaptive {
						output, err := svc.runQualityJudgeRequest(ctx, a.ID, "model-0", "compare fixture")
						require.NoError(t, err)
						require.NotEmpty(t, output)
						require.EqualValues(t, 2*provider.shots, sent.Load(), "the original fixed-protocol grader uses the same physical route")
						require.Equal(t, 2*provider.shots, budget.released)
						require.Equal(t, budget.requests[0].SiteHash, budget.requests[1].SiteHash)
						require.ElementsMatch(t, budget.requests[0].KeyHashes, budget.requests[1].KeyHashes)
					}
				}
				if outcome == "last endpoint deferred" {
					budget.mu.Lock()
					budget.denyAt, budget.err = 0, nil
					budget.mu.Unlock()
					recovered, err := svc.RunPelicanBackground(ctx, a.ID, "model-0", &PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw", ParallelCount: 1})
					require.NoError(t, err)
					require.Equal(t, "success", recovered.Status, recovered.ErrorMessage)
					require.EqualValues(t, want+provider.shots, sent.Load())
					require.Equal(t, want+provider.shots, budget.released)
					require.Zero(t, invalid.Load())
				}
			})
		}
	}
}

func TestMonitoringProbeCoverageScheduledModelsSamplesAndJudges(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	p := DefaultMonitoringProbeBudgetSettings()
	p.Enabled, p.RequestsPerDay, p.RecoveryReservePercent = true, 336, 0
	plans := []MonitoringProbeCoveragePlan{coveragePlan(now, false, "0 * * * *", 2, 3, "jev"), coveragePlan(now, true, "0 * * * *", 1, 2, "none")}
	c := CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{Enabled: false, IntervalMinutes: 30}, nil, true, plans, true, nil, true, nil, true, now)
	require.EqualValues(t, 1, c.AccountPlans)
	require.EqualValues(t, 1, c.GroupPlans)
	require.EqualValues(t, 48, c.ScheduledRuns)
	require.EqualValues(t, 192, c.ScheduledSamples)
	require.EqualValues(t, 144, c.MinimumJudgeRequests)
	require.EqualValues(t, 336, c.MinimumScheduledRequests)
	require.EqualValues(t, 336, c.MinimumTotalRequestsPerDay)
	require.Equal(t, now.Truncate(24*time.Hour).Add(24*time.Hour), c.ScheduleWindowStart)
	require.Equal(t, c.ScheduleWindowStart.Add(24*time.Hour), c.ScheduleWindowEnd)
	require.True(t, c.CanSave)
	p.RequestsPerDay--
	c = CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{Enabled: false, IntervalMinutes: 30}, nil, true, plans, true, nil, true, nil, true, now)
	require.False(t, c.CanSave, "billing being off must not bypass scheduled demand")
	require.Equal(t, []string{"day_capacity"}, c.BlockingReasons)
	for _, kind := range []string{"", "llm", "jev"} {
		c = CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{coveragePlan(now, false, "0 * * * *", 2, 3, kind)}, true, nil, true, nil, true, now)
		require.EqualValues(t, 144, c.MinimumJudgeRequests)
	}
	p.Enabled = false
	require.True(t, CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, plans, true, nil, true, nil, true, now).CanSave)
}

func TestMonitoringProbeCoverageStateProbeRequiresBothShots(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, judge := range []string{"none", "llm", "jev"} {
		t.Run(judge, func(t *testing.T) {
			plan := coveragePlan(now, false, "0 * * * *", 1, 1, judge)
			plan.Plan.PelicanConfig.QuestionKind = OpenAICodexStateProbeQuestionKind
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RecoveryReservePercent, policy.RequestsPerDay = true, 0, 47
			compile := func() *MonitoringProbeCoverage {
				return CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true,
					[]MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			}
			c := compile()
			require.EqualValues(t, 24, c.ScheduledRuns)
			require.EqualValues(t, 24, c.ScheduledSamples, "two requests still form one observation")
			require.Zero(t, c.MinimumJudgeRequests, "the state probe never dispatches an LLM/JEV judge")
			require.EqualValues(t, 48, c.MinimumScheduledRequests, "mint and continuation both require physical calls")
			require.EqualValues(t, 48, c.MinimumTotalRequestsPerDay)
			require.Equal(t, []string{"day_capacity"}, c.BlockingReasons)
			require.ErrorContains(t, c.ValidateSave(), "48 calls/day")
			require.False(t, c.CanSave)
			policy.RequestsPerDay = 48
			require.True(t, compile().CanSave, "the exact declared lower bound is allowed")
			policy.Enabled, policy.RequestsPerDay = false, 1
			require.True(t, compile().CanSave, "disabling enforcement is a repair, not free coverage")
			require.EqualValues(t, 48, compile().MinimumScheduledRequests)
			plan.Plan.Enabled = false
			require.Zero(t, compile().MinimumScheduledRequests)
		})
	}
}

func TestMonitoringProbeCoverageStateProbeRejectsImpossibleSamples(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, scenario := range []string{"parallel", "models", "group"} {
		t.Run(scenario, func(t *testing.T) {
			plan := coveragePlan(now, false, "0 * * * *", 1, 1, "none")
			plan.Plan.PelicanConfig.QuestionKind = OpenAICodexStateProbeQuestionKind
			switch scenario {
			case "parallel":
				plan.Plan.PelicanConfig.ParallelCount = 2
			case "models":
				plan.Plan.PelicanConfig.ModelIDs = []string{"model-a", "model-b"}
			case "group":
				plan.Group = true
			}
			c := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true,
				[]MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.EqualValues(t, 1, c.UnresolvedPlans)
			require.Contains(t, c.Warnings, "scheduled_unresolved")
			require.Zero(t, c.MinimumScheduledRequests, "unsupported inventory is unknown, not executable samples")
		})
	}
}

func TestMonitoringProbeCoverageToolCallNeedsTwoPhysicalRequests(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	draft := &MonitoringProbePlanDraft{AccountID: 42, ModelID: "fixture-model", CronExpression: "*/30 * * * *", Enabled: true, MaxResults: 20,
		PelicanConfig: &PelicanTestConfig{QuestionKind: "tool_call", ReasoningEffort: "low", ParallelCount: 1}}
	plan, err := draft.Plan(now)
	require.NoError(t, err)
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent, policy.RequestsPerDay = true, 0, 60
	coverage := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true,
		[]MonitoringProbeCoveragePlan{{Plan: *plan}}, true, nil, true, nil, true, now)
	require.EqualValues(t, 48, coverage.ScheduledRuns)
	require.EqualValues(t, 48, coverage.ScheduledSamples, "a tool sample is one two-round observation")
	require.Zero(t, coverage.MinimumJudgeRequests, "the local calculator is not an upstream judge")
	require.EqualValues(t, 96, coverage.MinimumScheduledRequests, "a successful tool sample requires both physical rounds")
	require.Contains(t, coverage.BlockingReasons, "day_capacity")
	require.False(t, coverage.CanSave)
	plan.Enabled = false
	coverage = CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true,
		[]MonitoringProbeCoveragePlan{{Plan: *plan}}, true, nil, true, nil, true, now)
	require.Zero(t, coverage.MinimumScheduledRequests)
	require.True(t, coverage.CanSave)
}

func TestMonitoringProbeCoverageCronWindowsUnknownAndBoundedInventory(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	p := DefaultMonitoringProbeBudgetSettings()
	for _, tc := range []struct {
		expression string
		runs       int64
	}{
		{expression: "0 0 * * *", runs: 1},
		{expression: "*/15 * * * *", runs: 96},
	} {
		c := CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{coveragePlan(now, false, tc.expression, 1, 1, "none")}, true, nil, true, nil, true, now)
		require.EqualValues(t, tc.runs, c.ScheduledRuns, tc.expression)
	}
	base := coveragePlan(now, false, "* * * * *", 1, 1, "none")
	for _, scenario := range []string{"invalid_cron", "missing_model", "missing_next", "parallel", "admission"} {
		t.Run(scenario, func(t *testing.T) {
			plan := coveragePlan(now, false, base.Plan.CronExpression, 1, 1, "none")
			switch scenario {
			case "invalid_cron":
				plan.Plan.CronExpression = "not a cron"
			case "missing_model":
				plan.Plan.ModelID = ""
			case "missing_next":
				plan.Plan.NextRunAt = nil
			case "parallel":
				plan.Plan.PelicanConfig.ParallelCount = 100
			case "admission":
				plan.Plan.PelicanConfig.Quality = &QualityPolicy{Action: QualityActionOpenAITwoFAAdmission}
			}
			c := CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, false, nil, true, nil, true, now)
			require.EqualValues(t, 1, c.UnresolvedPlans)
			require.Zero(t, c.MinimumScheduledRequests)
			require.Contains(t, c.Warnings, "scheduled_unresolved")
			require.Contains(t, c.Warnings, "scheduled_inventory_truncated")
		})
	}
	future := now.Add(72 * time.Hour)
	base.Plan.NextRunAt = &future
	c := CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{base}, true, nil, true, nil, true, now)
	require.Zero(t, c.ScheduledRuns)
	base.Plan.NextRunAt = &now
	base.Plan.Enabled = false
	c = CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{base}, true, nil, true, nil, true, now)
	require.Zero(t, c.AccountPlans)
	base.Plan.Enabled = true
	plans := make([]MonitoringProbeCoveragePlan, 10000)
	for i := range plans {
		plans[i] = base
	}
	c = CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, plans, true, nil, true, nil, true, now)
	require.EqualValues(t, 14400000, c.ScheduledSamples)
	first := coveragePlan(now, false, "0 * * * *", 1, 1, "none")
	second := coveragePlan(now, false, first.Plan.CronExpression, 1, 1, "none")
	boundary := now.Truncate(24 * time.Hour).Add(24*time.Hour + time.Nanosecond)
	second.Plan.NextRunAt = &boundary
	c = CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{first, second}, true, nil, true, nil, true, now)
	require.EqualValues(t, 47, c.ScheduledSamples, "cron caching must retain subsecond start boundaries")
}

func TestMonitoringProbeCoverageCountsUnresolvedPlansOnce(t *testing.T) {
	now := time.Now()
	plan := coveragePlan(now, false, "invalid cron", 1, 1, "unknown-judge")
	c := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
	require.EqualValues(t, 1, c.AccountPlans)
	require.EqualValues(t, 1, c.UnresolvedPlans, "count unresolved plans, not the number of invalid fields")
}

func TestMonitoringProbeCoverageCandyUsesAbsoluteSlots(t *testing.T) {
	for _, day := range []int{18, 19, 20} {
		for _, minutes := range []int{1, 7, 13, 59, 1440} {
			t.Run(fmt.Sprintf("%d/%d", day, minutes), func(t *testing.T) {
				now := time.Date(2026, 11, day, 12, 0, 0, 0, time.FixedZone("fixture", -7*3600))
				probe := ChannelMonitorV2CandyProbe{Enabled: true, Model: "model-a", IntervalMinutes: minutes}
				p := DefaultMonitoringProbeBudgetSettings()
				p.Enabled, p.RequestsPerDay, p.RecoveryReservePercent = true, 1, 0
				c := CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, nil, true, []ChannelMonitorV2CandyProbe{probe}, true, nil, true, now)
				previous := c.ScheduleWindowStart.Add(-time.Minute).Truncate(time.Duration(minutes) * time.Minute)
				var want int64
				for tick := c.ScheduleWindowStart; tick.Before(c.ScheduleWindowEnd); tick = tick.Add(time.Minute) {
					slot := tick.Truncate(time.Duration(minutes) * time.Minute)
					if slot != previous {
						want++
						previous = slot
					}
				}
				require.Equal(t, want, c.MinimumCandyRequests)
				require.Equal(t, want, c.MinimumTotalRequestsPerDay)
				require.EqualValues(t, 1, c.CandyProbes)
				require.Zero(t, c.MinimumScheduledRequests)
				require.Equal(t, want <= 1, c.CanSave)
			})
		}
	}
	probes := []ChannelMonitorV2CandyProbe{
		{Enabled: true, Model: "model-a", IntervalMinutes: 0},
		{Enabled: true, Model: " ", IntervalMinutes: 5},
		{Enabled: true, Model: "model-a", IntervalMinutes: 1441},
		{Enabled: false, Model: "model-a", IntervalMinutes: 1},
	}
	c := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, nil, true, probes, false, nil, true, time.Now())
	require.EqualValues(t, 3, c.CandyProbes)
	require.EqualValues(t, 3, c.UnresolvedCandyProbes)
	require.Zero(t, c.MinimumCandyRequests)
	require.ElementsMatch(t, []string{"candy_unresolved", "candy_inventory_truncated"}, c.Warnings)
}

func TestMonitoringProbeCoverageCandySharesRuntimeEligibility(t *testing.T) {
	probe := ChannelMonitorV2CandyProbe{Enabled: true, GroupID: 1, Model: "not-in-display-list"}
	cfg := ChannelMonitorV2Config{Enabled: true, Platforms: []ChannelMonitorV2PlatformConfig{{Platform: PlatformOpenAI, Enabled: true, Models: []string{"display-only"}}}}
	group := &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive}
	require.True(t, cfg.CandyProbeAllowed(probe, group))
	cfg.GroupIDs = []int64{2}
	require.False(t, cfg.CandyProbeAllowed(probe, group))
	cfg.GroupIDs = nil
	group.Platform = PlatformAnthropic
	require.False(t, cfg.CandyProbeAllowed(probe, group))
	group.Platform = PlatformComposite
	require.True(t, cfg.CandyProbeAllowed(probe, group))
	cfg.Platforms[0].Enabled = false
	require.False(t, cfg.CandyProbeAllowed(probe, group))
	cfg.Platforms[0].Enabled = true
	group.Status = "inactive"
	require.False(t, cfg.CandyProbeAllowed(probe, group))
	require.False(t, cfg.CandyProbeAllowed(probe, nil))
	group.Status = StatusActive
	cfg.Enabled = false
	require.False(t, cfg.CandyProbeAllowed(probe, group))
	for _, value := range []string{"false", "0", " off ", "DISABLED"} {
		require.False(t, ParseChannelMonitorRuntime(map[string]string{SettingKeyChannelMonitorMode: " V2 ", SettingKeyChannelMonitorEnabled: value}).V2Active())
	}
	require.True(t, ParseChannelMonitorRuntime(map[string]string{SettingKeyChannelMonitorMode: " V2 "}).V2Active(), "deleting the switch restores its original enabled default")
	for _, value := range []string{"", "v1", "v3", "unknown"} {
		require.False(t, ParseChannelMonitorRuntime(map[string]string{SettingKeyChannelMonitorMode: value}).V2Active())
	}
}

func TestMonitoringProbeCoverageActiveModelsQuotaAndJitter(t *testing.T) {
	p := DefaultMonitoringProbeBudgetSettings()
	p.Enabled, p.RecoveryReservePercent, p.RequestsPerDay = true, 0, 8640
	monitors := []ChannelMonitor{
		{Enabled: true, Provider: MonitorProviderOpenAI, Endpoint: "https://relay.invalid/v1", PrimaryModel: "model-a", ExtraModels: []string{"model-b"}, IntervalSeconds: 60},
		{Enabled: true, Provider: MonitorProviderAnthropic, Endpoint: "https://relay.invalid/v1", CheckMode: MonitorCheckModeQuotaProbe, PrimaryModel: "model-a", IntervalSeconds: 30, JitterSeconds: 10},
		{Enabled: true, Provider: MonitorProviderAntigravity, CheckMode: MonitorCheckModeQuota, IntervalSeconds: 15},
		{Enabled: false, Provider: MonitorProviderOpenAI, PrimaryModel: "model-a", IntervalSeconds: 15},
	}
	compile := func() *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, nil, true, nil, true, monitors, true, time.Now())
	}
	c := compile()
	require.EqualValues(t, 3, c.ActiveMonitors)
	require.EqualValues(t, 2, c.ActiveQuotaMonitors)
	require.Zero(t, c.UnresolvedActiveMonitors)
	require.True(t, c.ActiveInventoryComplete)
	require.EqualValues(t, 3600, c.ActiveMonitorRuns)
	require.EqualValues(t, 8640, c.MinimumActiveRequests, "1440 * (2 models + HEAD) + 2160 * (1 model + HEAD)")
	require.EqualValues(t, 8640, c.MinimumTotalRequestsPerDay)
	require.Equal(t, []string{"active_quota_unestimated", "periodic_key_unresolved"}, c.Warnings)
	require.EqualValues(t, 2, c.PeriodicCredentials.UnresolvedActiveTargets, "missing final credentials are not zero demand")
	require.True(t, c.CanSave)
	p.RequestsPerDay--
	c = compile()
	require.False(t, c.CanSave)
	require.Equal(t, []string{"day_capacity"}, c.BlockingReasons)
	require.ErrorContains(t, c.ValidateSave(), "8640 V1 model/HEAD")
	p.TokensPerDay = 1
	p.RequestsPerDay++
	require.True(t, compile().CanSave, "actual-usage tokens are never forecast")
	p.Enabled, p.RequestsPerDay = false, 1
	require.True(t, compile().CanSave, "disabling enforcement remains a repair")
}

func TestMonitoringProbeCoverageActiveUnknownAndBoundaries(t *testing.T) {
	base := ChannelMonitor{Enabled: true, Provider: MonitorProviderOpenAI, PrimaryModel: "model-a", IntervalSeconds: 60}
	for _, tc := range []struct {
		name   string
		mutate func(*ChannelMonitor)
	}{
		{"interval_zero", func(m *ChannelMonitor) { m.IntervalSeconds = 0 }},
		{"interval_large", func(m *ChannelMonitor) { m.IntervalSeconds = 3601 }},
		{"negative_jitter", func(m *ChannelMonitor) { m.JitterSeconds = -1 }},
		{"excessive_jitter", func(m *ChannelMonitor) { m.JitterSeconds = 46 }},
		{"mode", func(m *ChannelMonitor) { m.CheckMode = "future" }},
		{"provider", func(m *ChannelMonitor) { m.Provider = "future" }},
		{"quota_only_provider", func(m *ChannelMonitor) { m.Provider = MonitorProviderAntigravity }},
		{"primary", func(m *ChannelMonitor) { m.PrimaryModel = " " }},
		{"extra", func(m *ChannelMonitor) { m.ExtraModels = []string{"model-b", " "} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := base
			tc.mutate(&m)
			c := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, nil, true, nil, true, []ChannelMonitor{m}, false, time.Now())
			require.EqualValues(t, 1, c.ActiveMonitors)
			require.EqualValues(t, 1, c.UnresolvedActiveMonitors)
			require.Zero(t, c.MinimumActiveRequests)
			require.ElementsMatch(t, []string{"active_unresolved", "active_inventory_truncated", "periodic_site_unresolved", "periodic_key_unresolved"}, c.Warnings)
			require.EqualValues(t, 1, c.PeriodicCredentials.UnresolvedActiveTargets)
		})
	}
	for _, tc := range []struct{ interval, jitter, runs int }{{15, 0, 5760}, {60, 45, 822}, {3600, 3585, 12}, {59, 0, 1464}} {
		m := base
		m.IntervalSeconds, m.JitterSeconds = tc.interval, tc.jitter
		c := CompileMonitoringProbeCoverage(DefaultMonitoringProbeBudgetSettings(), UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, nil, true, nil, true, []ChannelMonitor{m}, true, time.Now())
		require.EqualValues(t, tc.runs, c.ActiveMonitorRuns)
		require.EqualValues(t, 2*tc.runs, c.MinimumActiveRequests)
	}
}

// A zero compiled minimum is not an inventory of every running monitor. CN
// cadence comes from node config; activity/account/diagnostic triggers are not
// future schedules. Keep these unknown demands separate from known calls.
func TestMonitoringProbeCoverageUnestimatedSources(t *testing.T) {
	for _, enforce := range []bool{false, true} {
		t.Run(fmt.Sprint(enforce), func(t *testing.T) {
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RequestsPerDay = enforce, 1
			coverage := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, nil, true, nil, true, nil, true, time.Now())
			encoded, err := json.Marshal(coverage)
			require.NoError(t, err)
			var view struct {
				Sources []string `json:"unestimated_demand_sources"`
			}
			require.NoError(t, json.Unmarshal(encoded, &view))
			require.ElementsMatch(t, []string{"account_quota_cycle", "ollama_usage", "opencode_usage", "responses_capability", "event_diagnostics", "v3_idle_probes"}, view.Sources)
			require.Zero(t, coverage.MinimumTotalRequestsPerDay, "do not invent future physical calls or token demand")
			require.Empty(t, coverage.BlockingReasons, "unestimated demand is not a proved capacity shortfall")
			require.True(t, coverage.CanSave, "repair and enforcement-disable paths must remain available")
		})
	}
}
