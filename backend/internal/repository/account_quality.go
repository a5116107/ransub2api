package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/accounttimer"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

func (r *scheduledTestPlanRepository) ListQualityPlans(ctx context.Context) ([]*service.ScheduledTestPlan, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT p.id, p.account_id, p.model_id, p.cron_expression, p.enabled, p.max_results, p.auto_recover, p.last_run_at, p.next_run_at, p.created_at, p.updated_at, p.pelican_config, p.running_until, a.name
 FROM scheduled_test_plans p JOIN accounts a ON a.id=p.account_id
 WHERE p.pelican_config->'quality' IS NOT NULL AND a.deleted_at IS NULL ORDER BY p.id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanPlans(rows, true)
}

// Manual requests advance updated_at for claim fencing and OAuth 401 cleanup,
// but do not edit the rule used for the performance window. Only carry the
// original cutoff across an exact manual version; edits invalidate the marker.
// Compare numeric epochs so different database session time zones agree.
const qualityRuleEpochSQL = `CASE WHEN
 p.pelican_config#>'{_quality_latest_round,metrics,version}'=to_jsonb(extract(epoch FROM p.updated_at))
 AND p.pelican_config#>'{_quality_latest_round,metrics,since}' BETWEEN to_jsonb(extract(epoch FROM p.created_at)) AND to_jsonb(extract(epoch FROM p.updated_at))
 THEN (p.pelican_config#>>'{_quality_latest_round,metrics,since}')::numeric
 ELSE extract(epoch FROM p.updated_at) END`

func (r *scheduledTestPlanRepository) TriggerQuality(ctx context.Context, id int64) error {
	result, err := r.db.ExecContext(ctx, `UPDATE scheduled_test_plans p SET next_run_at=NOW(), updated_at=NOW(),
 pelican_config=pelican_config || jsonb_build_object('_manual_quality_run',true,'_manual_quality_run_id',gen_random_uuid()::text,
 '_quality_latest_round',COALESCE(pelican_config->'_quality_latest_round','{}'::jsonb) ||
 jsonb_build_object('metrics',jsonb_build_object('version',extract(epoch FROM NOW()),'since',`+qualityRuleEpochSQL+`)))
 WHERE id=$1 AND enabled AND pelican_config->'quality' IS NOT NULL AND (running_until IS NULL OR running_until<NOW())
 AND NOT EXISTS (SELECT 1 FROM account_quality_states rest WHERE rest.plan_id=p.id
 AND COALESCE((pelican_config->'quality'->>'retest_rest_minutes')::int,0)>0
 AND (rest.state->>'retest_after')::timestamptz>NOW())`, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("plan must be enabled, idle and outside its quality retest rest period")
	}
	return nil
}

type qualityGroup struct {
	AccountID     int64                         `json:"account_id"`
	GroupID       int64                         `json:"group_id"`
	Priority      int                           `json:"priority"`
	CreatedAt     time.Time                     `json:"created_at"`
	AllowedModels json.RawMessage               `json:"allowed_models"`
	Ownership     *domain.AccountGroupOwnership `json:"ownership,omitempty"`
}
type qualityState struct {
	RetestAfter *time.Time `json:"retest_after,omitempty"`
	// Transaction-local evidence, copied to the result even when restore rolls
	// back. Never persist diagnostics as ownership or use them as a restore guard.
	RestoreDiagnostic *service.QualityRestoreDiagnostic `json:"-"`
	// Composite policies compose the same model/group transitions used by the
	// standalone actions. Persistent entries never share native cooldown storage.
	PersistentModels  bool            `json:"persistent_models,omitempty"`
	Models            *qualityState   `json:"models,omitempty"`
	Groups            *qualityState   `json:"groups,omitempty"`
	IsolationModels   []string        `json:"isolation_models,omitempty"`
	IsolationGroupIDs []int64         `json:"isolation_group_ids,omitempty"`
	Quality5xxEpisode int64           `json:"quality_5xx_episode,omitempty"`
	Action            string          `json:"action"`
	AccountVersion    time.Time       `json:"account_version"`
	SwitchEventID     int64           `json:"switch_event_id,omitempty"`
	Removed           []qualityGroup  `json:"removed"`
	Remaining         json.RawMessage `json:"remaining"`
	// 以下只用于「降智开 BPS」：连续降智轮数、开启后连续满血轮数，以及开启前 / 开启时 BPS 相关 Extra 的快照。
	FailureStreak int                        `json:"failure_streak,omitempty"`
	PassStreak    int                        `json:"pass_streak,omitempty"`
	BPSPrevious   map[string]json.RawMessage `json:"bps_previous,omitempty"`
	BPSApplied    map[string]json.RawMessage `json:"bps_applied,omitempty"`
	// ModelRateLimits stores the pre-existing native cooldown entry for each
	// model key so a quality rule can restore it without clearing unrelated
	// cooldowns.
	ModelRateLimits     map[string]json.RawMessage `json:"model_rate_limits,omitempty"`
	ModelApplied        map[string]json.RawMessage `json:"model_applied,omitempty"`
	PreviousConcurrency *int                       `json:"previous_concurrency,omitempty"`
	AppliedConcurrency  *int                       `json:"applied_concurrency,omitempty"`
	RecoveryConcurrency int                        `json:"recovery_concurrency,omitempty"`
	RecoveryTarget      *int                       `json:"recovery_target,omitempty"`
	NativeRecovery      bool                       `json:"native_recovery,omitempty"`
}

// Lease/version checks, account mutation, ownership and scheduler invalidation
// commit together. A paused, edited, deleted or expired run cannot change accounts.
func (r *scheduledTestPlanRepository) ApplyQualityOutcome(ctx context.Context, plan *service.ScheduledTestPlan, until time.Time, outcome string) (string, error) {
	plan.QualityRestoreDiagnostic = nil
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	commit := false
	action, err := applyQualityOutcomeTx(ctx, tx, plan, until, outcome, &commit)
	if err != nil || !commit {
		return action, err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return action, nil
}

func qualityActionRollsBack(action string) bool {
	switch action {
	case "action_conflict", "restore_conflict", "stale_run", "account_deleted":
		return true
	}
	return false
}

// The plan lock fences replacement, but waiting for the account or group
// locks can outlive the lease. Check the deadline on the database clock,
// even for a successful action that deletes its own plan.
func qualityLeaseLiveTx(ctx context.Context, tx *sql.Tx, until time.Time) (bool, error) {
	var live bool
	err := tx.QueryRowContext(ctx, `SELECT clock_timestamp() < $1::timestamptz`, until).Scan(&live)
	return live, err
}

// Caller commits only complete actions; rejected partial transitions roll back.
func applyQualityOutcomeTx(ctx context.Context, tx *sql.Tx, plan *service.ScheduledTestPlan, until time.Time, outcome string, commit *bool) (string, error) {
	action, err := applyQualityOutcomeWithoutRestTx(ctx, tx, plan, until, outcome, commit)
	if err != nil || !*commit {
		return action, err
	}
	if !qualityActionRollsBack(action) {
		if err = applyQualityRetestRestTx(ctx, tx, plan, outcome); err != nil {
			*commit = false
			return action, err
		}
	}
	live, err := qualityLeaseLiveTx(ctx, tx, until)
	if err != nil || !live {
		*commit = false
		return "stale_run", err
	}
	return action, nil
}

func applyQualityRetestRestTx(ctx context.Context, tx *sql.Tx, plan *service.ScheduledTestPlan, outcome string) error {
	q := plan.PelicanConfig.Quality
	if plan.PelicanConfig.QuestionKind == service.QualityRandomQuestionKind && !plan.QualityBatchEvaluated {
		return nil
	}
	failed := outcome == "failed"
	if q.UsesModelResults() && len(plan.QualityModelOutcomes) > 0 {
		failed = false
		for _, modelOutcome := range plan.QualityModelOutcomes {
			failed = failed || modelOutcome == "failed"
		}
	}
	if !failed || !q.UsesRetestRest() || q.RetestRestMinutes <= 0 {
		return nil
	}
	// The plan lock acquired by the action also fences claims on other nodes.
	// Only an actual owned quarantine starts the rest period. Unknown verdicts,
	// transport failures and protection applied before a 5xx probe do not.
	_, err := tx.ExecContext(ctx, `WITH resting AS (
 UPDATE account_quality_states SET state=jsonb_set(state,'{retest_after}',
 to_jsonb(clock_timestamp()+make_interval(mins => $2::int)))
 WHERE plan_id=$1 AND state->>'action' IN ('remove_groups','disable_scheduling','remove_models','isolate_models')
 RETURNING (state->>'retest_after')::timestamptz AS deadline
 ) UPDATE scheduled_test_plans SET next_run_at=GREATEST(next_run_at,resting.deadline)
 FROM resting WHERE id=$1`, plan.ID, q.RetestRestMinutes)
	return err
}

func applyQualityOutcomeWithoutRestTx(ctx context.Context, tx *sql.Tx, plan *service.ScheduledTestPlan, until time.Time, outcome string, commit *bool) (string, error) {
	plan.QualityRestoreDiagnostic = nil
	var valid bool
	check := `SELECT enabled AND updated_at=$2 AND running_until IS NOT NULL AND running_until=$3 AND running_until>clock_timestamp()`
	args := []any{plan.ID, plan.UpdatedAt, until}
	if version := plan.TriggerFaultVersion(); version != nil {
		check += ` AND availability_fault_version=$4`
		args = append(args, *version)
	}
	err := tx.QueryRowContext(ctx, check+` FROM scheduled_test_plans WHERE id=$1 FOR UPDATE`, args...).Scan(&valid)
	if err == sql.ErrNoRows || (err == nil && !valid) {
		return "stale_run", nil
	}
	if err != nil {
		return "", err
	}
	// A stale run needs only its lease/version, not an execution config. Keep
	// that guard before reading optional snapshots or touching account state.
	if plan.PelicanConfig == nil || plan.PelicanConfig.Quality == nil {
		return "inconclusive", nil
	}
	if plan.PelicanConfig.QuestionKind == service.QualityRandomQuestionKind && !plan.QualityBatchEvaluated && outcome != "pending" {
		outcome = "inconclusive"
		plan.QualityModelOutcomes = nil
	}

	if plan.PelicanConfig.Quality.Action == service.QualityActionOpenAITwoFAAdmission {
		action, applyErr := applyOpenAITwoFAAdmissionOutcome(ctx, tx, plan, until, outcome)
		if applyErr != nil {
			return "", applyErr
		}
		*commit = true
		return action, nil
	}

	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT state FROM account_quality_states WHERE plan_id=$1`, plan.ID).Scan(&raw)
	if err != nil && err != sql.ErrNoRows {
		return "", err
	}
	var state qualityState
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &state); err != nil {
			return "", err
		}
	}

	if err = checkQualityIsolationScope(plan, &state); err != nil {
		return "action_conflict", nil
	}

	if plan.PelicanConfig.Quality.Action == service.QualityActionObserveOnly && state.Action != service.QualityActionIsolateModels {
		// Relinquish any former action without restoring or changing account
		// settings; observation leaves BPS lifecycle to independent policies.
		if _, err = tx.ExecContext(ctx, `DELETE FROM account_quality_states WHERE plan_id=$1`, plan.ID); err != nil {
			return "", err
		}
		*commit = true
		return "observed", nil
	}
	var version time.Time
	var schedulable bool
	var status string
	err = tx.QueryRowContext(ctx, `SELECT updated_at, schedulable, status FROM accounts WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, plan.AccountID).Scan(&version, &schedulable, &status)
	if err == sql.ErrNoRows {
		return "account_deleted", nil
	}
	if err != nil {
		return "", err
	}
	// Checked under the same account/plan locks as restoration. A 5xx that
	// arrives during a probe invalidates that probe even across replicas.
	if state.Quality5xxEpisode != plan.Quality5xxEpisode {
		return "stale_run", nil
	}
	if plan.PelicanConfig.Quality.UsesModelResults() {
		if plan.QualityAccountFingerprint == nil {
			return "stale_run", nil
		}
		fingerprint, err := accountRouteFingerprint(ctx, tx, plan.AccountID, true)
		if err == sql.ErrNoRows {
			return "stale_run", nil
		}
		if err != nil {
			return "", err
		}
		if fingerprint != *plan.QualityAccountFingerprint {
			return "stale_run", nil
		}
	}
	if plan.QualityBatchEvaluated && len(plan.QualityBatchModels) > 0 {
		var mapping []byte
		account := &service.Account{}
		if err = tx.QueryRowContext(ctx, `SELECT platform,COALESCE(credentials->'model_mapping','{}'::jsonb) FROM accounts WHERE id=$1`, plan.AccountID).Scan(&account.Platform, &mapping); err != nil {
			return "", err
		}
		var models map[string]any
		if err = json.Unmarshal(mapping, &models); err != nil {
			return "", err
		}
		account.Credentials = map[string]any{"model_mapping": models}
		for model, mapped := range plan.QualityBatchModels {
			if mapped == "" || account.GetMappedModel(model) != mapped {
				return "stale_run", nil
			}
		}
	}
	defer func() {
		diagnostic := plan.QualityRestoreDiagnostic
		if diagnostic == nil {
			diagnostic = state.RestoreDiagnostic
		}
		if diagnostic == nil {
			return
		}
		diagnostic.Scope = state.Action
		diagnostic.AccountStatus = status
		diagnostic.Schedulable = &schedulable
		diagnostic.AccountVersion = &version
		if !state.AccountVersion.IsZero() {
			diagnostic.OwnedAccountVersion = &state.AccountVersion
		}
		plan.QualityRestoreDiagnostic = diagnostic
	}()
	q := plan.PelicanConfig.Quality
	// Changing a rule's action does not discard its previous ownership. While
	// holding the account lock, keep another rule from taking over that scope
	// until the previous owner's snapshot has been restored.
	if state.Action == "" {
		var owned bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM account_quality_states s JOIN scheduled_test_plans p ON p.id=s.plan_id
 WHERE p.account_id=$1 AND p.id<>$2 AND COALESCE(s.state->>'action','')<>''
 AND (s.state->>'action'='enable_bps')=$3)`, plan.AccountID, plan.ID, q.Action == service.QualityActionEnableBPS).Scan(&owned)
		if err != nil {
			return "", err
		}
		if owned {
			return "action_conflict", nil
		}
	}
	if state.Action == service.QualityActionIsolateModels || (state.Action == "" && plan.PelicanConfig.Quality.Action == service.QualityActionIsolateModels) {
		action, applyErr := applyQualityIsolation(ctx, tx, plan, status, &state)
		if applyErr != nil {
			return "", applyErr
		}
		if action == "action_conflict" || action == "restore_conflict" {
			return action, nil
		}
		*commit = true
		return action, nil
	}
	// 已被本规则开过 BPS 的账号即便规则后来改了动作，也由 BPS 分支负责恢复。
	if state.Action == service.QualityActionRemoveModel || (state.Action == "" && q.Action == service.QualityActionRemoveModel) {
		if state.RecoveryConcurrency <= 0 {
			state.RecoveryConcurrency = q.RecoveryConcurrency
		}
		state.NativeRecovery = q.TriggerOnUpstream5xx
		action, err := applyQualityModelOutcome(ctx, tx, plan, outcome, status, state)
		if err != nil {
			return "", err
		}
		*commit = true
		return action, nil
	}
	if state.Action == service.QualityActionEnableBPS || (state.Action == "" && q.Action == service.QualityActionEnableBPS) {
		action, err := applyQualityBPSOutcome(ctx, tx, plan, outcome, status, state, len(raw) > 0)
		if err != nil {
			return "", err
		}
		*commit = true
		return action, nil
	}
	if state.Action == "" && state.FailureStreak > 0 {
		// 规则已不再是「降智开 BPS」：丢掉残留的连续次数，改回来时重新计数。
		if _, err = tx.ExecContext(ctx, `DELETE FROM account_quality_states WHERE plan_id=$1`, plan.ID); err != nil {
			return "", err
		}
		state = qualityState{}
	}
	groups, err := qualityGroups(ctx, tx, plan.AccountID)
	if err != nil {
		return "", err
	}
	action := "no_change"
	changed := false
	switch {
	case outcome == "inconclusive":
		action = "inconclusive"
	case outcome == "failed" && state.Action != "":
		action = "already_quarantined"
	case outcome == "failed":
		state.Action = q.Action
		switch q.Action {
		case "disable_scheduling":
			if schedulable {
				state.SwitchEventID, err = accounttimer.LastSwitchEvent(ctx, tx, plan.AccountID)
				if err != nil {
					return "", err
				}
				_, err = tx.ExecContext(ctx, `UPDATE accounts SET schedulable=false, updated_at=clock_timestamp() WHERE id=$1`, plan.AccountID)
				changed = true
				action = "scheduling_disabled"
			}
		case "remove_groups":
			err = removeQualityGroups(ctx, tx, plan.AccountID, q.RemoveGroupIDs, &state)
			changed = len(state.Removed) > 0
			if changed {
				action = "groups_removed"
			}
		}
		if err != nil {
			return "", err
		}
		if changed {
			if err = tx.QueryRowContext(ctx, `SELECT updated_at FROM accounts WHERE id=$1`, plan.AccountID).Scan(&state.AccountVersion); err != nil {
				return "", err
			}
			state.Remaining, err = qualityGroups(ctx, tx, plan.AccountID)
			if err != nil {
				return "", err
			}
			if err = qualityUpsertState(ctx, tx, plan.ID, state); err != nil {
				return "", err
			}
		}
	case outcome == "passed" && state.Action != "" && q.AutoRestore:
		// Restore only the mutation owned by this quality rule. Other account or
		// membership edits must not turn an enabled auto-restore rule into a
		// manual cleanup task. A non-active account is not safe to reactivate.
		if status != "active" {
			state.RestoreDiagnostic = qualityRestoreConflict("account_not_active")
			return "restore_conflict", nil
		}
		switch state.Action {
		case "disable_scheduling":
			var reason string
			reason, err = restoreQualityScheduling(ctx, tx, plan.AccountID, state.SwitchEventID)
			if reason != "" {
				state.RestoreDiagnostic = qualityRestoreConflict(reason)
				return "restore_conflict", nil
			}
		case "remove_groups":
			var conflict bool
			conflict, err = restoreQualityGroups(ctx, tx, plan.AccountID, &state)
			if conflict {
				return "restore_conflict", nil
			}
		}
		if err != nil {
			return "", err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM account_quality_states WHERE plan_id=$1`, plan.ID); err != nil {
			return "", err
		}
		changed = true
		action = "restored"
	case outcome == "passed":
		action = "passed"
	}
	if changed {
		if err = qualityGroupsChanged(ctx, tx, plan.AccountID, groups, state.Removed); err != nil {
			return "", err
		}
	}

	*commit = true
	return action, nil
}

// Both a passing test and a change to model isolation can release a quality
// pause. Recheck after locking the account, never against the pre-lock state.
// A legacy owner has no cursor; any recorded switch then requires review.
func restoreQualityScheduling(ctx context.Context, tx *sql.Tx, id, event int64) (string, error) {
	current, err := accounttimer.LastSwitchEvent(ctx, tx, id)
	if err != nil {
		return "", err
	}
	if current != event {
		return "scheduling_changed", nil
	}
	var enabled bool
	err = tx.QueryRowContext(ctx, `UPDATE accounts SET schedulable=true,updated_at=clock_timestamp()
 WHERE id=$1 AND (expires_at IS NULL OR expires_at>clock_timestamp()) RETURNING schedulable`, id).Scan(&enabled)
	if err == sql.ErrNoRows || err == nil && !enabled {
		return "account_expired", nil
	}
	return "", err
}

func qualityGroups(ctx context.Context, tx *sql.Tx, accountID int64) ([]byte, error) {
	var raw []byte
	// Keep legacy NULL ownership absent, just as before this column existed.
	// Otherwise every saved manual Remaining snapshot would falsely conflict.
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(CASE WHEN g.ownership IS NULL THEN to_jsonb(g)-'ownership' ELSE to_jsonb(g) END ORDER BY g.group_id),'[]'::jsonb) FROM account_groups g WHERE account_id=$1`, accountID).Scan(&raw)
	return raw, err
}

// Repair display types only for quality history, never the stored evidence or
// the inputs used by the shared round classifier. Other decoding errors remain errors.
const qualityHistoryConfig = `CASE WHEN jsonb_typeof(pelican_config->'quality')='object' THEN
 pelican_config-ARRAY(SELECT field FROM (VALUES
  ('parallel_count',jsonb_typeof(pelican_config->'parallel_count')='number' AND (pelican_config->>'parallel_count') ~ '^[1-8]$'),
  ('model_id',jsonb_typeof(pelican_config->'model_id')='string'),
  ('model_ids',CASE WHEN jsonb_typeof(pelican_config->'model_ids')='array' THEN NOT EXISTS (
   SELECT 1 FROM jsonb_array_elements(pelican_config->'model_ids') m(value) WHERE jsonb_typeof(value)<>'string'
  ) ELSE false END)
 ) display_fields(field,valid) WHERE NOT COALESCE(valid,false))
 ELSE pelican_config END`

// Global operation history is cursor-paginated independently of account/rule selection.
// Response bodies are loaded through the existing per-result detail endpoint.

func (r *scheduledTestResultRepository) ListQualityHistory(ctx context.Context, beforeID int64, limit int) ([]*service.QualityHistoryResult, error) {
	rows, err := r.db.QueryContext(ctx, `WITH selected_rounds AS (
 SELECT r.plan_id,COALESCE(NULLIF(r.quality_round_id,''),'legacy-'||r.id::text) AS round_key
 FROM scheduled_test_results r JOIN scheduled_test_plans p ON p.id=r.plan_id JOIN accounts a ON a.id=p.account_id
 WHERE jsonb_typeof(r.pelican_config->'quality')='object' AND a.deleted_at IS NULL
 GROUP BY r.plan_id,COALESCE(NULLIF(r.quality_round_id,''),'legacy-'||r.id::text)
 HAVING ($1::bigint=0 OR max(r.id)<$1) ORDER BY max(r.id) DESC LIMIT $2
), scoped AS (
 SELECT p.account_id,a.name AS account_name,r.id,r.plan_id,r.status,r.created_at,r.started_at,r.finished_at,r.latency_ms,
 r.pelican_config,r.quality_round_id,r.quality_action,r.quality_judgment,r.error_message,`+qualityMeasuredModel+` AS measured_model
 FROM scheduled_test_results r JOIN scheduled_test_plans p ON p.id=r.plan_id JOIN accounts a ON a.id=p.account_id
 JOIN selected_rounds s ON s.plan_id=r.plan_id AND s.round_key=COALESCE(NULLIF(r.quality_round_id,''),'legacy-'||r.id::text)
 WHERE jsonb_typeof(r.pelican_config->'quality')='object' AND a.deleted_at IS NULL
`+qualityRoundClassification+`, verdicts AS (
 SELECT account_id,plan_id,round_key,bool_and(round_complete) AS round_complete,
 bool_and(outcome='passed' OR probes=skipped_probes) AS all_passed,max(round_expected) AS expected_count
 FROM quality_classified GROUP BY account_id,plan_id,round_key
), history_rows AS (
 SELECT r.*,v.round_complete,v.all_passed,v.expected_count,
 row_number() OVER round_window AS row_in_round,
 max(CASE r.pelican_config->>'quality_429_streak' WHEN '3' THEN 3 WHEN '2' THEN 2 WHEN '1' THEN 1 ELSE 0 END) OVER round_window AS rate_limit_streak,
 count(*) FILTER (WHERE r.status='success') OVER round_window AS passed_count,
 count(*) FILTER (WHERE r.status='skipped') OVER round_window AS skipped_count,
 GREATEST(count(*) OVER round_window,COALESCE(v.expected_count,0)) AS total_count,
 array_agg(r.id) OVER round_window AS result_ids,
 min(r.started_at) OVER round_window AS round_started_at,
 max(r.finished_at) OVER round_window AS round_finished_at,
 bool_or(r.error_message='answer_mismatch') OVER round_window AS any_wrong
 FROM model_sets r JOIN verdicts v ON v.account_id=r.account_id AND v.plan_id=r.plan_id
 AND v.round_key=COALESCE(NULLIF(r.quality_round_id,''),'legacy-'||r.id::text)
 WINDOW round_window AS (PARTITION BY r.plan_id,COALESCE(NULLIF(r.quality_round_id,''),r.id::text) ORDER BY r.id DESC ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
 ) SELECT id,plan_id,CASE WHEN total_count=skipped_count THEN 'skipped' WHEN round_complete AND all_passed THEN 'success' ELSE 'failed' END,
 CASE WHEN any_wrong THEN 'answer_mismatch' ELSE error_message END,
 latency_ms,round_started_at,round_finished_at,created_at,
 `+qualityHistoryConfig+`,
 quality_action,quality_judgment,account_id,account_name,passed_count,total_count-skipped_count,skipped_count,result_ids,round_complete,expected_count,rate_limit_streak
 FROM history_rows WHERE row_in_round=1 ORDER BY id DESC`, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]*service.QualityHistoryResult, 0)
	for rows.Next() {
		item := &service.QualityHistoryResult{}
		var cfg, judgment []byte
		if err := rows.Scan(&item.ID, &item.PlanID, &item.Status, &item.ErrorMessage, &item.LatencyMs, &item.StartedAt, &item.FinishedAt, &item.CreatedAt, &cfg, &item.QualityAction, &judgment, &item.AccountID, &item.AccountName, &item.PassedCount, &item.TotalCount, &item.SkippedCount, pq.Array(&item.ResultIDs), &item.RoundComplete, &item.ExpectedCount, &item.Quality429Streak); err != nil {
			return nil, err
		}
		if len(cfg) > 0 {
			if err := json.Unmarshal(cfg, &item.PelicanConfig); err != nil {
				return nil, err
			}
		}
		if len(judgment) > 0 {
			if err := json.Unmarshal(judgment, &item.QualityJudgment); err != nil {
				return nil, err
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
