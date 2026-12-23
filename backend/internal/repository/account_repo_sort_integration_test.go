//go:build integration

package repository

import (
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (s *AccountRepoSuite) TestList_DefaultSortByNameAsc() {
	mustCreateAccount(s.T(), s.client, &service.Account{Name: "z-account"})
	mustCreateAccount(s.T(), s.client, &service.Account{Name: "a-account"})

	accounts, _, err := s.repo.List(s.ctx, pagination.PaginationParams{Page: 1, PageSize: 10})
	s.Require().NoError(err)
	s.Require().Len(accounts, 2)
	s.Require().Equal("a-account", accounts[0].Name)
	s.Require().Equal("z-account", accounts[1].Name)
}

func (s *AccountRepoSuite) TestListWithFilters_SortByPriorityDesc() {
	mustCreateAccount(s.T(), s.client, &service.Account{Name: "low-priority", Priority: 10})
	mustCreateAccount(s.T(), s.client, &service.Account{Name: "high-priority", Priority: 90})

	accounts, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
		Page:      1,
		PageSize:  10,
		SortBy:    "priority",
		SortOrder: "desc",
	}, "", "", "", "", 0, "")
	s.Require().NoError(err)
	s.Require().Len(accounts, 2)
	s.Require().Equal("high-priority", accounts[0].Name)
	s.Require().Equal("low-priority", accounts[1].Name)
}

func (s *AccountRepoSuite) TestListWithFilters_SortByUpstreamBillingRateWithMissingLast() {
	makeAccount := func(name, status string, rate any) {
		extra := map[string]any{}
		if rate != nil {
			extra[service.UpstreamBillingProbeExtraKey] = map[string]any{
				"status": status,
				"data":   map[string]any{"effective_rate_multiplier": rate},
			}
		}
		mustCreateAccount(s.T(), s.client, &service.Account{Name: name, Extra: extra})
	}
	makeAccount("high-rate", service.UpstreamBillingProbeStatusOK, 0.8)
	makeAccount("low-rate", service.UpstreamBillingProbeStatusOK, 0.03)
	makeAccount("missing-rate", "", nil)
	makeAccount("unsupported-with-retained-rate", service.UpstreamBillingProbeStatusUnsupported, 0.01)

	for _, tc := range []struct {
		order string
		want  []string
	}{
		{order: "asc", want: []string{"low-rate", "high-rate", "missing-rate", "unsupported-with-retained-rate"}},
		{order: "desc", want: []string{"high-rate", "low-rate", "unsupported-with-retained-rate", "missing-rate"}},
	} {
		accounts, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
			Page: 1, PageSize: 10, SortBy: "upstream_billing_rate", SortOrder: tc.order,
		}, "", "", "", "", 0, "")
		s.Require().NoError(err)
		s.Require().Len(accounts, 4)
		for i, name := range tc.want {
			s.Require().Equal(name, accounts[i].Name)
		}
	}
}

func (s *AccountRepoSuite) TestListWithFilters_UnconfirmedUpstreamBillingRateAlwaysLast() {
	for _, item := range []struct {
		name, status, reason, block string
		rate                        float64
	}{
		{"wrong-group", "failed", "group_selection_unconfirmed", "", 0.01},
		{"conflict", "failed", "applicability_declaration_replayed", "", 10},
		{"current", "ok", "", "", 0.2},
		{"retained", "failed", "http_error", "", 0.1},
		{"retry", "failed", "http_error", "group_selection_unconfirmed", 0.001},
		{"legacy", "failed", "", "", 0.3},
	} {
		probe := map[string]any{"status": item.status, "data": map[string]any{
			"billing_scope": "token", "resolved_rate_multiplier": item.rate, "peak_rate_enabled": false,
		}}
		if item.reason != "" {
			probe["last_error"] = item.reason
		}
		if item.block != "" {
			probe["quote_block"] = item.block
		}
		mustCreateAccount(s.T(), s.client, &service.Account{Name: item.name, Extra: map[string]any{
			service.UpstreamBillingProbeExtraKey: probe,
		}})
	}
	for _, tc := range []struct {
		order string
		want  []string
	}{
		{"asc", []string{"retained", "current", "legacy", "wrong-group", "conflict", "retry"}},
		{"desc", []string{"legacy", "current", "retained", "retry", "conflict", "wrong-group"}},
	} {
		var names []string
		for page := 1; page <= 3; page++ {
			accounts, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
				Page: page, PageSize: 2, SortBy: "upstream_billing_rate", SortOrder: tc.order,
			}, "", "", "", "", 0, "")
			s.Require().NoError(err)
			for _, account := range accounts {
				names = append(names, account.Name)
			}
		}
		s.Equal(tc.want, names, tc.order)
	}
}

func (s *AccountRepoSuite) TestListWithFilters_OnlyCurrentUpstreamBillingWindowsSortAsPrices() {
	now := time.Now().UTC()
	past, future := now.Add(-time.Minute).Format(time.RFC3339Nano), now.Add(time.Minute).Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name, status, received, until, next string
		rate                                float64
	}{
		{"expired", "failed", past, now.Add(-time.Second).Format(time.RFC3339Nano), future, 0.01},
		{"invalid", "ok", past, "2026-02-30T00:00:00Z", future, 9},
		{"missing", "failed", "", "", future, 0.02},
		{"future", "ok", now.Add(time.Hour).Format(time.RFC3339Nano), now.Add(2 * time.Hour).Format(time.RFC3339Nano), "", 8},
		{"current", "failed", past, future, "", 0.2},
		{"derived", "ok", past, "", future, 0.1},
	} {
		probe := map[string]any{"status": tc.status, "data": map[string]any{
			"billing_scope": "token", "resolved_rate_multiplier": tc.rate, "peak_rate_enabled": false,
		}}
		for key, value := range map[string]string{"received_at": tc.received, "fresh_until": tc.until, "next_probe_at": tc.next} {
			if value != "" {
				probe[key] = value
			}
		}
		mustCreateAccount(s.T(), s.client, &service.Account{Name: tc.name, Extra: map[string]any{service.UpstreamBillingProbeExtraKey: probe}})
	}
	for order, want := range map[string][]string{
		"asc":  {"derived", "current", "expired", "invalid", "missing", "future"},
		"desc": {"current", "derived", "future", "missing", "invalid", "expired"},
	} {
		accounts, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
			Page: 1, PageSize: 10, SortBy: "upstream_billing_rate", SortOrder: order,
		}, "", "", "", "", 0, "")
		s.Require().NoError(err)
		var names []string
		for _, account := range accounts {
			names = append(names, account.Name)
		}
		s.Equal(want, names, order)
	}
}

func (s *AccountRepoSuite) TestListWithFilters_SortByCurrentUpstreamBillingRateDuringPeak() {
	now := time.Now()
	locations := []string{"UTC", "Asia/Shanghai", "America/New_York", "Europe/London"}
	var timezone string
	var minute int
	for _, name := range locations {
		location, err := time.LoadLocation(name)
		s.Require().NoError(err)
		local := now.In(location)
		candidate := local.Hour()*60 + local.Minute()
		if candidate >= 2 && candidate <= 1436 {
			timezone = name
			minute = candidate
			break
		}
	}
	s.Require().NotEmpty(timezone)

	peakStart := fmt.Sprintf("%02d:%02d", (minute-2)/60, (minute-2)%60)
	peakEnd := fmt.Sprintf("%02d:%02d", (minute+3)/60, (minute+3)%60)
	mustCreateAccount(s.T(), s.client, &service.Account{
		Name: "current-peak-rate",
		Extra: map[string]any{
			service.UpstreamBillingProbeExtraKey: map[string]any{
				"status": service.UpstreamBillingProbeStatusOK,
				"data": map[string]any{
					"billing_scope":             "token",
					"resolved_rate_multiplier":  1.0,
					"effective_rate_multiplier": 1.0,
					"peak_rate_enabled":         true,
					"peak_start":                peakStart,
					"peak_end":                  peakEnd,
					"peak_rate_multiplier":      10.0,
					"timezone":                  timezone,
				},
			},
		},
	})
	mustCreateAccount(s.T(), s.client, &service.Account{
		Name: "current-off-peak-rate",
		Extra: map[string]any{
			service.UpstreamBillingProbeExtraKey: map[string]any{
				"status": service.UpstreamBillingProbeStatusOK,
				"data": map[string]any{
					"effective_rate_multiplier": 5.0,
				},
			},
		},
	})

	for _, tc := range []struct {
		order string
		want  []string
	}{
		{order: "asc", want: []string{"current-off-peak-rate", "current-peak-rate"}},
		{order: "desc", want: []string{"current-peak-rate", "current-off-peak-rate"}},
	} {
		accounts, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
			Page: 1, PageSize: 10, SortBy: "upstream_billing_rate", SortOrder: tc.order,
		}, "", "", "", "", 0, "")
		s.Require().NoError(err)
		s.Require().Len(accounts, 2)
		for i, name := range tc.want {
			s.Require().Equal(name, accounts[i].Name)
		}
	}
}
