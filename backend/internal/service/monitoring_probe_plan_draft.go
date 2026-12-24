package service

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
)

var ErrMonitoringProbePlanDraft = infraerrors.BadRequest("INVALID_MONITORING_PROBE_PLAN_DRAFT", "invalid account monitoring plan draft")

// A read-only addition or replacement of one native account plan. It is never
// persisted, reserved, or treated as a product's complete detection recipe.
type MonitoringProbePlanDraft struct {
	PlanID         int64              `json:"plan_id"`
	AccountID      int64              `json:"account_id"`
	ModelID        string             `json:"model_id"`
	CronExpression string             `json:"cron_expression"`
	Enabled        bool               `json:"enabled"`
	AutoRecover    bool               `json:"auto_recover"`
	MaxResults     int                `json:"max_results"`
	PelicanConfig  *PelicanTestConfig `json:"pelican_config,omitempty"`
}

type MonitoringProbePlanChange struct {
	// A static obstacle only. Absence does not establish judge availability.
	JudgeWarning string `json:"judge_warning,omitempty"`
	// Positive matches in the loaded inventory only, never permission to
	// merge jobs or deduct any calls from the requested budget.
	MatchingSchedules             int                             `json:"matching_schedules,omitempty"`
	EvidenceCadence               *MonitoringProbeEvidenceCadence `json:"evidence_cadence,omitempty"`
	Version                       int                             `json:"version"`
	PlanID                        int64                           `json:"plan_id"`
	AccountID                     int64                           `json:"account_id"`
	Enabled                       bool                            `json:"enabled"`
	CurrentMinimumRequestsPerDay  int64                           `json:"current_minimum_requests_per_day"`
	DeltaMinimumRequestsPerDay    int64                           `json:"delta_minimum_requests_per_day"`
	ProposedMinimumRequestsPerDay int64                           `json:"proposed_minimum_requests_per_day"`
}

// DraftJudgeWarning uses the membership superset already loaded for pricing.
// Even a paused member might recover. Only an empty pool after self-exclusion
// proves that the current group cannot supply a different account.
func (target *MonitoringProbeCoveragePlan) DraftJudgeWarning() string {
	cfg, pool := target.Plan.PelicanConfig, target.JudgeGroup
	if target.Group || !target.Plan.Enabled || cfg == nil || cfg.Quality == nil || cfg.Quality.Judge == nil || isOpenAICodexStateProbePlan(cfg) {
		return ""
	}
	judge := cfg.Quality.Judge
	if judge.Kind != "" && judge.Kind != "llm" {
		return ""
	}
	if pool == nil || pool.ID != judge.GroupID || pool.Group != nil && pool.Group.ID != judge.GroupID {
		return "incomplete"
	}
	if issue := qualityJudgeGroupIssue(pool.Group, judge.ModelID); issue != "" {
		return issue
	}
	if !pool.Complete {
		return "incomplete"
	}
	for i := range pool.Accounts {
		if pool.Accounts[i].ID > 0 && pool.Accounts[i].ID != target.Plan.AccountID {
			return ""
		}
	}
	return "no_other_account"
}

// This compares nominal starts only. Queueing, execution, failures and extra
// samples remain unestimated; affordable calls are not continuous evidence.
type MonitoringProbeEvidenceCadence struct {
	Version         int        `json:"version"`
	Basis           string     `json:"basis"`
	CronExpression  string     `json:"cron_expression"`
	Status          string     `json:"status"`
	WindowStart     time.Time  `json:"window_start"`
	WindowEnd       time.Time  `json:"window_end"`
	ValidForSeconds int        `json:"valid_for_seconds"`
	MaxGapSeconds   *int64     `json:"max_gap_seconds"`
	NextRunAt       *time.Time `json:"next_run_at"`
}

func AssessMonitoringProbeEvidenceCadence(plan *ScheduledTestPlan, at time.Time) *MonitoringProbeEvidenceCadence {
	out := &MonitoringProbeEvidenceCadence{Version: 1, Basis: "scheduled_starts", Status: "unknown",
		WindowStart: at.UTC(), WindowEnd: at.UTC().Add(24 * time.Hour)}
	if plan == nil || at.IsZero() {
		return out
	}
	out.CronExpression = plan.CronExpression
	if cfg := plan.PelicanConfig; cfg != nil {
		lifetimes := []int{cfg.ToolCallEvidenceValidForSeconds}
		if isUpstreamCachePlan(cfg) {
			lifetimes = append(lifetimes, cfg.CacheProbeEvidenceValidForSeconds)
		}
		if isModelTracePlan(cfg) && cfg.ModelTrace != nil {
			lifetimes = append(lifetimes, cfg.ModelTrace.EvidenceValidForSeconds)
		}
		if cfg.Quality != nil {
			lifetimes = append(lifetimes, cfg.Quality.EvidenceValidForSeconds)
		}
		for _, seconds := range lifetimes {
			if seconds == 0 {
				continue
			}
			if !validMeasurementEvidenceLifetime(seconds) {
				return out
			}
			if out.ValidForSeconds == 0 || seconds < out.ValidForSeconds {
				out.ValidForSeconds = seconds
			}
		}
		if cfg.Availability != nil {
			seconds := cfg.Availability.ValidForSeconds
			if seconds < 30 || seconds > 86400 {
				return out
			}
			if out.ValidForSeconds == 0 || seconds < out.ValidForSeconds {
				out.ValidForSeconds = seconds
			}
		}
	}
	if !plan.Enabled {
		out.Status = "disabled"
		return out
	}
	if out.ValidForSeconds == 0 {
		out.Status = "not_declared"
		return out
	}
	schedule, err := scheduledTestCronParser.Parse(plan.CronExpression)
	if err != nil {
		return out
	}
	// Match the original daily coverage calendar; explicit CRON_TZ overrides
	// it in the native parser. Include the following start across the boundary,
	// even for a sparse expression with no start inside the next 24 hours.
	next := schedule.Next(at.In(time.Local))
	if next.IsZero() {
		return out
	}
	first, maximum := next.UTC(), int64(0)
	for steps := 0; steps < 1442; steps++ {
		after := schedule.Next(next)
		if !after.After(next) {
			return out
		}
		if gap := int64(after.Sub(next) / time.Second); gap > maximum {
			maximum = gap
		}
		if !after.Before(out.WindowEnd) {
			out.NextRunAt, out.MaxGapSeconds = &first, &maximum
			switch {
			case maximum > int64(out.ValidForSeconds):
				out.Status = "gap"
			case maximum == int64(out.ValidForSeconds):
				out.Status = "no_headroom"
			default:
				out.Status = "within_window"
			}
			return out
		}
		next = after
	}
	return out
}

// Validate new input strictly without changing the legacy settings-only JSON
// contract. In particular, explicit null and duplicate/unknown draft fields
// must not silently turn an incremental preview into an unchanged baseline.
func ParseMonitoringProbePlanDraft(raw []byte) (*MonitoringProbePlanDraft, error) {
	if !gjson.ValidBytes(raw) || !gjson.ParseBytes(raw).IsObject() {
		return nil, ErrMonitoringProbePlanDraft
	}
	var value gjson.Result
	count := 0
	gjson.ParseBytes(raw).ForEach(func(key, v gjson.Result) bool {
		if key.Str == "plan_draft" {
			value, count = v, count+1
		}
		return true
	})
	if count == 0 {
		return nil, nil
	}
	if count != 1 || !value.IsObject() {
		return nil, ErrMonitoringProbePlanDraft
	}
	fields := []string{"plan_id", "account_id", "model_id", "cron_expression", "enabled", "auto_recover", "max_results"}
	if value.Get("pelican_config").Exists() {
		fields = append(fields, "pelican_config")
		if !value.Get("pelican_config").IsObject() {
			return nil, ErrMonitoringProbePlanDraft
		}
	}
	seen := map[string]bool{}
	valid := true
	value.ForEach(func(key, v gjson.Result) bool {
		if seen[key.Str] {
			valid = false
		}
		seen[key.Str] = true
		return true
	})
	for _, field := range fields {
		valid = valid && seen[field]
	}
	if !valid || len(seen) != len(fields) || value.Get("plan_id").Type != gjson.Number || value.Get("account_id").Type != gjson.Number ||
		value.Get("max_results").Type != gjson.Number || value.Get("model_id").Type != gjson.String || value.Get("cron_expression").Type != gjson.String ||
		(value.Get("enabled").Type != gjson.True && value.Get("enabled").Type != gjson.False) ||
		(value.Get("auto_recover").Type != gjson.True && value.Get("auto_recover").Type != gjson.False) {
		return nil, ErrMonitoringProbePlanDraft
	}
	decoder := json.NewDecoder(bytes.NewBufferString(value.Raw))
	decoder.DisallowUnknownFields()
	var draft MonitoringProbePlanDraft
	if decoder.Decode(&draft) != nil {
		return nil, ErrMonitoringProbePlanDraft
	}
	if _, err := draft.Plan(time.Now()); err != nil {
		return nil, err
	}
	return &draft, nil
}

func (d *MonitoringProbePlanDraft) Plan(at time.Time) (*ScheduledTestPlan, error) {
	if d == nil || d.PlanID < 0 || d.PlanID > 9007199254740991 || d.AccountID < 1 || d.AccountID > 9007199254740991 ||
		strings.TrimSpace(d.ModelID) == "" || len(d.ModelID) > 100 || len(d.CronExpression) > 256 || d.MaxResults < 1 || d.MaxResults > 2147483647 {
		return nil, ErrMonitoringProbePlanDraft
	}
	p := &ScheduledTestPlan{ID: d.PlanID, AccountID: d.AccountID, ModelID: d.ModelID, CronExpression: d.CronExpression,
		Enabled: d.Enabled, AutoRecover: d.AutoRecover, MaxResults: d.MaxResults}
	if d.PelicanConfig != nil {
		// Native validation normalizes fields; never mutate the caller's draft.
		raw, err := json.Marshal(d.PelicanConfig)
		if err != nil || json.Unmarshal(raw, &p.PelicanConfig) != nil {
			return nil, ErrMonitoringProbePlanDraft
		}
		if p.PelicanConfig.Quality != nil && p.PelicanConfig.Quality.Action == QualityActionOpenAITwoFAAdmission {
			return nil, ErrMonitoringProbePlanDraft
		}
	}
	next, err := nextPlanRun(p, at)
	if err != nil || next.IsZero() {
		return nil, ErrMonitoringProbePlanDraft
	}
	p.NextRunAt = &next
	return p, nil
}
