package repository

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Rank only after matching the frozen target, physical route and wire options.
// Fetch the bounded result snapshots for the original judges, never the answer.
const procurementPerformanceSQL = `WITH bounds AS (
 SELECT GREATEST($1::timestamptz,m.updated_at,g.updated_at,s.updated_at) AS since
 FROM procurement_supplier_group_accounts m JOIN procurement_supplier_groups g ON g.id=m.source_group_id
 JOIN procurement_supplier_sites s ON s.id=g.site_id WHERE m.id=$3 AND m.account_id=$4
), history AS (
 SELECT r.id,r.started_at,
   CASE WHEN COALESCE(cfg->>'question_kind','') IN ('','pelican','candy') AND btrim(cfg->>'prompt', E' \t\r\n')=$8 THEN 'candy'
        WHEN COALESCE(cfg->>'question_kind','') IN ('','pelican') AND NOT (cfg ? 'quality')
          AND NULLIF(btrim(cfg->>'prompt'),'') IS NOT NULL AND cfg->>'actual_prompt'=(cfg->>'prompt') || E'\n\n' || $9 THEN 'pelican'
        WHEN cfg->>'question_kind'='modeltrace' THEN 'modeltrace' END kind,
   CASE WHEN cfg->>'question_kind'='modeltrace' THEN cfg#>'{modeltrace_result,scope}' ELSE cfg#>'{availability_result,scope}' END actual,
   CASE WHEN cfg->>'question_kind'='modeltrace' OR cfg ? 'quality' THEN cfg->'_quality_observed_route' ELSE cfg->'_performance_route' END proof
 FROM scheduled_test_plans p JOIN scheduled_test_results r ON r.plan_id=p.id CROSS JOIN bounds
 CROSS JOIN LATERAL (SELECT r.pelican_config AS cfg) snapshot
 WHERE p.account_id=$4 AND r.started_at>=bounds.since AND r.finished_at BETWEEN r.started_at AND $2
   AND cfg->>'model_id'=$5 AND COALESCE(cfg->>'test_channel','') IN ('','account')
   AND (cfg#>'{quality_measurement,scope}' IS NULL OR cfg#>'{quality_measurement,scope}'=cfg#>'{availability_result,scope}')
), filtered AS (
 SELECT *, (actual IS NULL OR actual='null'::jsonb OR proof IS NULL OR proof='null'::jsonb) AS unscoped
 FROM history WHERE kind IS NOT NULL AND (actual IS NULL OR actual='null'::jsonb OR actual=$7::jsonb)
 AND (proof IS NULL OR proof='null'::jsonb OR (proof->>'fingerprint'=$6 AND proof->>'account_id'=$4::bigint::text
   AND proof->>'version'=$10::int::text AND NOT (proof ?| ARRAY['connection_id','connection_revision'])))
), ranked AS (
 SELECT *, row_number() OVER (PARTITION BY kind ORDER BY started_at DESC,id DESC) n FROM filtered WHERE NOT unscoped
) SELECT jsonb_build_object('window_from',(SELECT since FROM bounds), 'unscoped',(SELECT count(*) FROM filtered WHERE unscoped),
 'points',COALESCE((SELECT jsonb_agg(jsonb_build_object('kind',k.kind,'proof',k.proof,'has_output',COALESCE(r.response_text<>'',false),
 'status',r.status,'started_at',r.started_at,'finished_at',r.finished_at,'pelican_config',r.pelican_config,
 'error_message',r.error_message,'quality_judgment',r.quality_judgment,'budget_deferral',r.budget_deferral) ORDER BY k.started_at,k.id)
 FROM ranked k JOIN scheduled_test_results r ON r.id=k.id WHERE k.n<=100),'[]'::jsonb))`

func readProcurementPerformance(ctx context.Context, tx *sql.Tx, source *service.ProcurementSourceMapping, account *service.Account, request service.ProfitPreviewRequestScope, at time.Time) *service.ProcurementPerformanceObservation {
	out := &service.ProcurementPerformanceObservation{Version: 1, Status: "scope_not_covered", WindowFrom: at.Add(-24 * time.Hour), WindowUntil: at, Points: []service.ProcurementPerformancePoint{}}
	fingerprint, known := service.AvailabilityPreparedRouteFingerprint(account)
	if !known || source == nil || account.Type != service.AccountTypeAPIKey || account.ParentAccountID != nil || account.AuthConnectionID != "" ||
		source.AccountID != request.AccountID || account.ID != request.AccountID || request.Scope.Capability != "text" || request.PublicModel != request.Scope.Model {
		return out
	}
	actual := request.Scope
	actual.Model = service.AvailabilityModelForAccount(account, request.PublicModel)
	raw, err := json.Marshal(actual)
	if err != nil {
		return out
	}
	section := readUpstreamSection(ctx, tx, procurementPerformanceSQL, out.WindowFrom, at, source.ID, account.ID,
		request.PublicModel, hex.EncodeToString(fingerprint[:]), string(raw), service.CandyPrompt, service.PelicanDeliveryContract, service.QualityRouteEvidenceVersion)
	var data struct {
		From     time.Time `json:"window_from"`
		Unscoped int       `json:"unscoped"`
		Points   []struct {
			service.ScheduledTestResult
			Kind      string                        `json:"kind"`
			Proof     *service.QualityRouteEvidence `json:"proof"`
			HasOutput bool                          `json:"has_output"`
		} `json:"points"`
	}
	if section.Status != "ready" || json.Unmarshal(section.Data, &data) != nil || data.From.Before(out.WindowFrom) || data.From.After(at) || data.Points == nil {
		out.Status = "query_failed"
		return out
	}
	out.WindowFrom, out.Unscoped, out.Status = data.From, data.Unscoped, "ready"
	for i := range data.Points {
		row := &data.Points[i]
		out.Points = append(out.Points, service.ProcurementPerformancePoint{Kind: row.Kind, StartedAt: row.StartedAt,
			State: row.ProcurementPerformanceState(row.Proof, row.HasOutput)})
	}
	return out
}
