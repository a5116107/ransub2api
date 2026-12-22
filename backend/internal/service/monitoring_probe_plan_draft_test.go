package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMonitoringProbeEvidenceCadence(t *testing.T) {
	at := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, cron, status string
		ttl                int
		gap                int64
	}{
		{"gap", "*/30 * * * *", "gap", 60, 1800},
		{"equal", "*/30 * * * *", "no_headroom", 1800, 1800},
		{"headroom", "*/30 * * * *", "within_window", 1801, 1800},
		{"uneven", "0,5,20 * * * *", "gap", 1800, 2400},
		{"minute", "* * * * *", "within_window", 120, 60},
		{"sparse", "0 0 1 * *", "gap", 604800, 2678400},
		{"leap day", "0 0 29 2 *", "gap", 604800, 126230400},
		{"undeclared", "*/30 * * * *", "not_declared", 0, 0},
		{"invalid", "bad", "unknown", 120, 0},
		{"invalid lifetime", "* * * * *", "unknown", 59, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &ScheduledTestPlan{Enabled: true, CronExpression: tc.cron, PelicanConfig: &PelicanTestConfig{QuestionKind: "tool_call", ToolCallEvidenceValidForSeconds: tc.ttl}}
			before, err := json.Marshal(p)
			require.NoError(t, err)
			v := AssessMonitoringProbeEvidenceCadence(p, at)
			require.Equal(t, tc.status, v.Status)
			require.Equal(t, at, v.WindowStart)
			require.Equal(t, at.Add(24*time.Hour), v.WindowEnd)
			if tc.gap == 0 {
				require.Nil(t, v.MaxGapSeconds)
				require.Nil(t, v.NextRunAt)
			} else {
				require.Equal(t, tc.gap, *v.MaxGapSeconds)
				require.True(t, v.NextRunAt.After(at))
			}
			after, err := json.Marshal(p)
			require.NoError(t, err)
			require.JSONEq(t, string(before), string(after), "preview must not normalize or alter a saved plan")
		})
	}
	p := &ScheduledTestPlan{Enabled: true, CronExpression: "*/5 * * * *", PelicanConfig: &PelicanTestConfig{
		QuestionKind: "candy", Quality: &QualityPolicy{EvidenceValidForSeconds: 600}, Availability: &AvailabilityPolicy{ValidForSeconds: 30}}}
	v := AssessMonitoringProbeEvidenceCadence(p, at)
	require.Equal(t, 30, v.ValidForSeconds, "use the shortest declared lifetime, not the last field")
	require.Equal(t, "gap", v.Status)
	p.PelicanConfig.Availability = nil
	v = AssessMonitoringProbeEvidenceCadence(p, at)
	require.Equal(t, 600, v.ValidForSeconds, "quality-only rules retain their declared lifetime")
	require.Equal(t, "within_window", v.Status)
	p.PelicanConfig.Quality = nil
	p.PelicanConfig.Availability = &AvailabilityPolicy{ValidForSeconds: 30}
	require.Equal(t, 30, AssessMonitoringProbeEvidenceCadence(p, at).ValidForSeconds)
	p.Enabled = false
	v = AssessMonitoringProbeEvidenceCadence(p, at)
	require.Equal(t, "disabled", v.Status)
	require.Nil(t, v.NextRunAt)
	require.Nil(t, v.MaxGapSeconds)
	p.PelicanConfig.Quality = &QualityPolicy{}
	for _, tc := range []struct {
		at  time.Time
		gap int64
	}{
		{time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), 25 * 3600},
		{time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC), 23 * 3600},
	} {
		p.Enabled, p.CronExpression = true, "CRON_TZ=America/New_York 0 0 * * *"
		p.PelicanConfig.Availability.ValidForSeconds = 86400
		p.PelicanConfig.Quality.EvidenceValidForSeconds = 604800
		v = AssessMonitoringProbeEvidenceCadence(p, tc.at)
		require.Equal(t, tc.gap, *v.MaxGapSeconds, "honor explicit Cron timezone and DST")
	}
	require.Equal(t, "unknown", AssessMonitoringProbeEvidenceCadence(nil, at).Status)
	require.Equal(t, "unknown", AssessMonitoringProbeEvidenceCadence(p, time.Time{}).Status)
	require.Equal(t, "not_declared", AssessMonitoringProbeEvidenceCadence(&ScheduledTestPlan{Enabled: true}, at).Status)
}

func TestMonitoringProbePlanDraftParsing(t *testing.T) {
	valid := `{"plan_id":0,"account_id":42,"model_id":"model-a","cron_expression":"0 * * * *","enabled":true,"auto_recover":false,"max_results":50}`
	draft, err := ParseMonitoringProbePlanDraft([]byte(`{"plan_draft":` + valid + `}`))
	require.NoError(t, err)
	require.EqualValues(t, 42, draft.AccountID)
	old, err := ParseMonitoringProbePlanDraft([]byte(`{"revision":0,"enabled":false,"legacy":true}`))
	require.NoError(t, err)
	require.Nil(t, old, "settings-only payloads retain their contract")
	for name, raw := range map[string]string{
		"null": `{"plan_draft":null}`, "array": `{"plan_draft":[]}`, "empty": `{"plan_draft":{}}`,
		"duplicate draft": `{"plan_draft":` + valid + `,"plan_draft":` + valid + `}`,
		"duplicate field": `{"plan_draft":` + strings.Replace(valid, `"enabled":true`, `"enabled":true,"enabled":true`, 1) + `}`,
		"unknown field":   `{"plan_draft":` + strings.Replace(valid, `"plan_id":0`, `"plan_id":0,"future":1`, 1) + `}`,
		"null boolean":    `{"plan_draft":` + strings.Replace(valid, `"enabled":true`, `"enabled":null`, 1) + `}`,
		"null ID":         `{"plan_draft":` + strings.Replace(valid, `"plan_id":0`, `"plan_id":null`, 1) + `}`,
		"unsafe ID":       `{"plan_draft":` + strings.Replace(valid, `"plan_id":0`, `"plan_id":9007199254740992`, 1) + `}`,
		"bad cron":        `{"plan_draft":` + strings.Replace(valid, `0 * * * *`, `bad`, 1) + `}`,
		"empty model":     `{"plan_draft":` + strings.Replace(valid, `model-a`, ` `, 1) + `}`,
		"null config":     `{"plan_draft":` + strings.TrimSuffix(valid, "}") + `,"pelican_config":null}}`,
		"multiple values": `{"plan_draft":` + valid + `} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseMonitoringProbePlanDraft([]byte(raw))
			require.ErrorIs(t, err, ErrMonitoringProbePlanDraft)
		})
	}
}

func TestMonitoringProbePlanDraftNativeValidationAndIsolation(t *testing.T) {
	draft := &MonitoringProbePlanDraft{AccountID: 42, ModelID: "model-a", CronExpression: "*/30 * * * *", MaxResults: 100, Enabled: true,
		PelicanConfig: &PelicanTestConfig{QuestionKind: "candy", Prompt: "Answer one", ReasoningEffort: "medium", ParallelCount: 2,
			ModelIDs: []string{"model-a", "model-a", "model-b"}, Quality: &QualityPolicy{Action: QualityActionObserveOnly, ExpectedAnswer: "1"}}}
	before, err := json.Marshal(draft)
	require.NoError(t, err)
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	plan, err := draft.Plan(at)
	require.NoError(t, err)
	require.Equal(t, at.Add(30*time.Minute), *plan.NextRunAt)
	require.Equal(t, []string{"model-a", "model-b"}, plan.PelicanConfig.ModelIDs)
	after, err := json.Marshal(draft)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after), "native normalization must not mutate the draft")
	p := DefaultMonitoringProbeBudgetSettings()
	c := CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{}, nil, true, []MonitoringProbeCoveragePlan{{Plan: *plan}}, true, nil, true, nil, true, at)
	require.EqualValues(t, 192, c.ScheduledSamples)
	require.EqualValues(t, 192, c.MinimumScheduledRequests)
	draft.PelicanConfig.Quality.Judge = &QualityJudgeConfig{Kind: "jev", Prompt: "Compare the answer"}
	plan, err = draft.Plan(at)
	require.NoError(t, err)
	c = CompileMonitoringProbeCoverage(p, UpstreamBillingProbeSettings{}, nil, true, []MonitoringProbeCoveragePlan{{Plan: *plan}}, true, nil, true, nil, true, at)
	require.EqualValues(t, 192, c.MinimumJudgeRequests)
	require.EqualValues(t, 384, c.MinimumScheduledRequests, "external grading is part of the same physical call lower bound")
	draft.PelicanConfig.ParallelCount = 9
	_, err = draft.Plan(at)
	require.ErrorIs(t, err, ErrMonitoringProbePlanDraft)
}

func TestMonitoringProbeDraftJudgeRequiresMatchingInventory(t *testing.T) {
	judge := &QualityJudgeConfig{GroupID: 11, ModelID: "grader"}
	cfg := &PelicanTestConfig{QuestionKind: "candy", Quality: &QualityPolicy{Judge: judge}}
	target := MonitoringProbeCoveragePlan{Plan: ScheduledTestPlan{Enabled: true, AccountID: 1, PelicanConfig: cfg}}
	require.Equal(t, "incomplete", target.DraftJudgeWarning())
	pool := &MonitoringProbeCoveragePool{ID: 11, Group: &Group{ID: 11, Status: StatusActive}, Accounts: []Account{{ID: 1}}}
	target.JudgeGroup = pool
	require.Equal(t, "incomplete", target.DraftJudgeWarning())
	pool.Complete = true
	require.Equal(t, "no_other_account", target.DraftJudgeWarning())
	pool.Group.ID = 12
	require.Equal(t, "incomplete", target.DraftJudgeWarning())
	pool.Group = nil
	require.Equal(t, "judge_group_unavailable", target.DraftJudgeWarning())
	cfg.QuestionKind = OpenAICodexStateProbeQuestionKind
	require.Empty(t, target.DraftJudgeWarning(), "a self-evaluated probe does not call the group")
}
