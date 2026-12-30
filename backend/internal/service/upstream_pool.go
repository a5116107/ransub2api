package service

import (
	"context"
	"encoding/json"
	"net/url"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
)

// UpstreamPool and its nested types are the official persisted pool shape.
// Only explicitly declared fields may leave the read path.
type UpstreamPool struct {
	Scheduling   *PoolScheduling `json:"scheduling,omitempty"`
	InUse        *int            `json:"in_use"`
	ID           int64           `json:"id"`
	Revision     int64           `json:"revision"`
	Name         string          `json:"name"`
	Kind         string          `json:"kind"`
	BaseURL      string          `json:"base_url"`
	ProviderID   int64           `json:"provider_id,omitempty"`
	Concurrency  int             `json:"concurrency"`
	CostFirst    bool            `json:"cost_first"`
	UseGroupRate bool            `json:"use_group_rate"`
	AutoSync     bool            `json:"auto_sync"`
	LastSync     *time.Time      `json:"last_sync,omitempty"`
	Lines        []UpstreamLine  `json:"lines"`
}
type PoolObservedGroup struct {
	ID       int64   `json:"id"`
	Name     string  `json:"name"`
	Status   string  `json:"status"`
	Platform string  `json:"platform"`
	Rate     float64 `json:"rate"`
}
type UpstreamLine struct {
	ModelRoutes       []PoolModelRoute    `json:"model_routes,omitempty"`
	InitialModels     []string            `json:"-"`
	ObservedGroups    []PoolObservedGroup `json:"observed_groups,omitempty"`
	CanProbe          bool                `json:"can_probe"`
	CanTrace          bool                `json:"can_trace"`
	AccountID         int64               `json:"account_id"`
	Name              string              `json:"name"`
	Platform          string              `json:"platform"`
	GroupIDs          []int64             `json:"group_ids"`
	RemoteGroup       string              `json:"remote_group"`
	RemoteID          string              `json:"remote_id,omitempty"`
	RemoteDescription string              `json:"remote_description,omitempty"`
	ProviderKeyID     string              `json:"provider_key_id,omitempty"`
	Concurrency       int                 `json:"concurrency"`
	InUse             *int                `json:"in_use"`
	ModelCosts        map[string]float64  `json:"model_costs"`
	RateSource        string              `json:"rate_source,omitempty"`
	RateAt            *time.Time          `json:"rate_at,omitempty"`
	DefaultGroup      bool                `json:"default_group,omitempty"`
	ObservedRate      *float64            `json:"observed_rate,omitempty"`
	ObservedModels    []string            `json:"observed_models,omitempty"`
	SyncStatus        string              `json:"sync_status,omitempty"`
	SyncHistory       []PoolEvent         `json:"sync_history,omitempty"`
	Rule              *PoolQualityRule    `json:"rule,omitempty"`
	Health            PoolHealth          `json:"health"`
	// Never serialize import credentials, including idempotent responses.
	Secret     string         `json:"-"`
	Provenance map[string]any `json:"-"`
}
type PoolQualityRule struct {
	Enabled       bool    `json:"enabled"`
	GroupIDs      []int64 `json:"group_ids"`
	Model         string  `json:"model"`
	ControlEffort string  `json:"control_effort,omitempty"`
	TargetEffort  string  `json:"target_effort,omitempty"`
	Mode          string  `json:"mode"`
	Interval      int     `json:"interval_minutes"`
	Rest          int     `json:"rest_minutes"`
	Failures      int     `json:"failures"`
	Passes        int     `json:"passes"`
	DailyLimit    int     `json:"daily_limit"`
	TraceEnabled  bool    `json:"trace_enabled"`
	TraceModel    string  `json:"trace_model"`
	TraceInterval int     `json:"trace_interval_minutes"`
}
type PoolEvent struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
	Detail string    `json:"detail"`
}
type PoolHealth struct {
	Status        string      `json:"status"`
	Detail        string      `json:"detail"`
	Isolated      bool        `json:"isolated"`
	Failures      int         `json:"failures"`
	Passes        int         `json:"passes"`
	CheckedAt     *time.Time  `json:"checked_at,omitempty"`
	NextAt        *time.Time  `json:"next_at,omitempty"`
	RestUntil     *time.Time  `json:"rest_until,omitempty"`
	NextTrace     *time.Time  `json:"next_trace,omitempty"`
	Trace         string      `json:"trace,omitempty"`
	Day           string      `json:"day,omitempty"`
	RequestsToday int         `json:"requests_today"`
	History       []PoolEvent `json:"history,omitempty"`
}
type PoolScheduling struct {
	WindowMinutes        int     `json:"window_minutes"`
	MinSamples           int     `json:"min_samples"`
	MinSuccessPercent    float64 `json:"min_success_percent"`
	MaxTTFTMs            int     `json:"max_ttft_ms"`
	ExpectedOutputTokens int     `json:"expected_output_tokens"`
	QuoteTTLMinutes      int     `json:"quote_ttl_minutes"`
}

type PoolModelRoute struct {
	Model            string   `json:"model"`
	Protocol         string   `json:"protocol"`
	Pricing          string   `json:"pricing"`
	Currency         string   `json:"currency,omitempty"`
	PerRequest       *float64 `json:"per_request,omitempty"`
	InputPerMillion  *float64 `json:"input_per_million,omitempty"`
	OutputPerMillion *float64 `json:"output_per_million,omitempty"`
}

func (s *UpstreamBillingProbeService) Pools(ctx context.Context, id int64) ([]UpstreamPool, error) {
	if s == nil || s.db == nil {
		return nil, infraerrors.ServiceUnavailable("UPSTREAM_POOL_UNAVAILABLE", "Upstream pool storage unavailable")
	}
	query := "SELECT id,revision,config FROM upstream_pools WHERE ($1::bigint=0 OR id=$1) ORDER BY id"
	rows, err := s.db.QueryContext(ctx, query, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []UpstreamPool{}
	for rows.Next() {
		var raw []byte
		var p UpstreamPool
		var pid, rev int64
		if err = rows.Scan(&pid, &rev, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		p.ID, p.Revision = pid, rev
		// Legacy rows may predate the official configuration validator. Do not
		// echo invalid URLs or user info, query or fragment back to the panel.
		u, err := url.Parse(p.BaseURL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
			p.BaseURL = ""
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

// PopulatePools replaces saved usage with live observations. A pool can still
// hold draining seats after its last line is removed.
func (s *UpstreamBillingProbeService) PopulatePools(ctx context.Context, pools []UpstreamPool, slots *ConcurrencyService) error {
	ids := make([]int64, 0, len(pools))
	for i := range pools {
		pools[i].InUse = nil
		ids = append(ids, pools[i].ID)
	}
	if slots != nil && len(ids) != 0 {
		// Only the primary admission authority can supply this optional read.
		if reader, ok := slots.cache.(interface {
			CountUpstreamPools(context.Context, []int64) (map[int64]int, error)
		}); ok {
			readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			counts, err := reader.CountUpstreamPools(readCtx, ids)
			cancel()
			if err == nil {
				for i := range pools {
					if n, found := counts[pools[i].ID]; found && n >= 0 {
						pools[i].InUse = &n
					}
				}
			}
		}
	}
	for i := range pools {
		if err := s.populatePoolLines(ctx, &pools[i], slots); err != nil {
			return err
		}
	}
	return nil
}

// populatePoolLines replaces saved account labels and load with current local data.
func (s *UpstreamBillingProbeService) populatePoolLines(ctx context.Context, p *UpstreamPool, slots *ConcurrencyService) error {
	ids := make([]int64, 0, len(p.Lines))
	for i := range p.Lines {
		p.Lines[i].InUse = nil
		p.Lines[i].CanProbe = false
		p.Lines[i].CanTrace = false
		ids = append(ids, p.Lines[i].AccountID)
	}
	if len(ids) == 0 {
		return nil
	}
	if s.accountRepo == nil {
		return infraerrors.ServiceUnavailable("UPSTREAM_POOL_UNAVAILABLE", "Upstream pool accounts unavailable")
	}
	accounts, err := s.accountRepo.GetByIDs(ctx, ids)
	if err != nil {
		return err
	}
	current := make(map[int64]*Account, len(accounts))
	for _, a := range accounts {
		if a != nil {
			current[a.ID] = a
		}
	}
	ids = ids[:0]
	for id := range current {
		ids = append(ids, id)
	}
	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	loads, _ := slots.GetAccountConcurrencySnapshot(readCtx, ids)
	for i := range p.Lines {
		l := &p.Lines[i]
		if a := current[l.AccountID]; a != nil {
			l.describe(a)
			if used, ok := loads[l.AccountID]; ok {
				l.InUse = &used
			}
		}
	}
	return nil
}

func (l *UpstreamLine) describe(a *Account) {
	l.Name, l.Platform, l.Concurrency = a.Name, a.Platform, a.Concurrency
	l.GroupIDs = append([]int64{}, a.GroupIDs...)
	r := l.Rule
	if r == nil {
		r = &PoolQualityRule{Model: "gpt-6.3-astra", Mode: "observe", Interval: 30, Rest: 15, Failures: 2, Passes: 2, DailyLimit: 100, TraceModel: "gpt-6-luna", TraceInterval: 1440}
	}
	// Report capabilities of the active account protocol, not unarmed pool rules.
	l.CanProbe = a.Platform == PlatformOpenAI && a.Type == AccountTypeAPIKey && openai_compat.ShouldUseResponsesAPI(a.Extra) && a.IsModelSupported(r.Model)
	_, err := modelTraceEnvironmentForAccount(a, r.TraceModel)
	l.CanTrace = err == nil && a.IsModelSupported(r.TraceModel)
}
