package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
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

// UpstreamPoolManagedKeys lists the fields owned by the pool transaction.
// Ordinary account edits and cache feedback must preserve the committed values.
func UpstreamPoolManagedKeys() []string {
	return []string{
		"upstream_pool_id", "upstream_pool_concurrency", "upstream_cost_first", "upstream_model_costs",
		"upstream_capability_hold", "upstream_pool_quote", "upstream_model_routes", "upstream_pool_scheduling",
	}
}

// PoolSettings carries only the operator-editable settings of an existing pool.
type PoolSettings struct {
	Name        string `json:"name"`
	Concurrency int    `json:"concurrency"`
	Revision    int64  `json:"revision"`
}

var (
	ErrUpstreamPoolUnavailable  = infraerrors.ServiceUnavailable("UPSTREAM_POOL_UNAVAILABLE", "Upstream pool storage or capacity authority unavailable")
	ErrUpstreamPoolNotFound     = infraerrors.NotFound("UPSTREAM_POOL_NOT_FOUND", "Upstream pool not found")
	ErrUpstreamPoolConflict     = infraerrors.Conflict("UPSTREAM_POOL_CONFLICT", "Pool settings or account bindings changed; reload the pool")
	ErrUpstreamPoolNameExists   = infraerrors.Conflict("UPSTREAM_POOL_NAME_EXISTS", "Another pool already uses this name")
	ErrUpstreamPoolAccountBound = infraerrors.Conflict("UPSTREAM_POOL_ACCOUNT_BOUND", "Remove the account or its linked Spark account from the upstream pool before deleting it")
	ErrUpstreamPoolBusy         = infraerrors.Conflict("UPSTREAM_POOL_BUSY", "Wait until the current requests finish before lowering the limit")
)

type poolSettingsWriter interface {
	UpdateUpstreamPoolSettings(context.Context, *sql.DB, int64, PoolSettings) (PoolSettings, error)
}

// This is a runtime capability, not a guarantee that a particular edit will pass.
func (s *UpstreamBillingProbeService) poolWriter(slots *ConcurrencyService) poolSettingsWriter {
	if s == nil || s.db == nil || slots == nil {
		return nil
	}
	authority, ok := slots.cache.(interface{ OwnsUpstreamPoolCapacity(*sql.DB) bool })
	if !ok || !authority.OwnsUpstreamPoolCapacity(s.db) {
		return nil
	}
	writer, _ := s.accountRepo.(poolSettingsWriter)
	return writer
}

func (s *UpstreamBillingProbeService) CanEditPoolSettings(slots *ConcurrencyService) bool {
	return s.poolWriter(slots) != nil
}

func (s *UpstreamBillingProbeService) UpdatePoolSettings(ctx context.Context, slots *ConcurrencyService, id int64, in PoolSettings) (PoolSettings, error) {
	in.Name = strings.TrimSpace(in.Name)
	if id <= 0 || in.Revision <= 0 || in.Name == "" || len(in.Name) > 200 || strings.ContainsRune(in.Name, 0) || in.Concurrency < 1 || in.Concurrency > 1_000_000 {
		return PoolSettings{}, infraerrors.BadRequest("UPSTREAM_POOL_INVALID", "Check the pool name, concurrency limit and revision")
	}
	repo := s.poolWriter(slots)
	if repo == nil {
		return PoolSettings{}, ErrUpstreamPoolUnavailable
	}
	return repo.UpdateUpstreamPoolSettings(ctx, s.db, id, in)
}

func (s *UpstreamBillingProbeService) Pools(ctx context.Context, id int64) ([]UpstreamPool, error) {
	if s == nil || s.db == nil {
		return nil, infraerrors.ServiceUnavailable("UPSTREAM_POOL_UNAVAILABLE", "Upstream pool storage unavailable")
	}
	query := "SELECT id,revision,name,config FROM upstream_pools WHERE ($1::bigint=0 OR id=$1) ORDER BY id"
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
		var name string
		if err = rows.Scan(&pid, &rev, &name, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		p.ID, p.Revision, p.Name = pid, rev, name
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

// PopulatePools replaces saved display fields with live observations and
// returns the same distinct account IDs for the channel directory. Empty
// pools may still have draining seats; deleted accounts retain their IDs.
func (s *UpstreamBillingProbeService) PopulatePools(ctx context.Context, pools []UpstreamPool, slots *ConcurrencyService) ([]int64, error) {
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

	ids = ids[:0]
	lines := make(map[int64][]*UpstreamLine)
	for i := range pools {
		for j := range pools[i].Lines {
			l := &pools[i].Lines[j]
			l.Name, l.Platform, l.GroupIDs, l.Concurrency = "", "", nil, 0
			l.InUse, l.CanProbe, l.CanTrace = nil, false, false
			if l.AccountID <= 0 {
				continue
			}
			if len(lines[l.AccountID]) == 0 {
				ids = append(ids, l.AccountID)
			}
			lines[l.AccountID] = append(lines[l.AccountID], l)
		}
	}
	if len(ids) > 0 && s.accountRepo == nil {
		return nil, infraerrors.ServiceUnavailable("UPSTREAM_POOL_UNAVAILABLE", "Upstream pool accounts unavailable")
	}
	// Bound the number of credential-bearing accounts retained at once.
	// Per-line rules can differ even when the underlying account is shared.
	for batch := range slices.Chunk(ids, 100) {
		accounts, err := s.accountRepo.GetByIDs(ctx, batch)
		if err != nil {
			return nil, err
		}
		current := make([]int64, 0, len(accounts))
		for _, a := range accounts {
			if a != nil {
				current = append(current, a.ID)
				for _, l := range lines[a.ID] {
					l.describe(a)
				}
			}
		}
		readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		loads, _ := slots.GetAccountConcurrencySnapshot(readCtx, current)
		cancel()
		for id, used := range loads {
			for _, l := range lines[id] {
				l.InUse = &used
			}
		}
	}
	return ids, nil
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
