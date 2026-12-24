package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Shared by standalone group quarantine and composed model isolation. Callers
// hold the plan/account locks and commit ownership plus outbox in one transaction.
func removeQualityGroups(ctx context.Context, tx *sql.Tx, accountID int64, targets []int64, state *qualityState) error {
	raw, err := qualityGroups(ctx, tx, accountID)
	if err != nil {
		return err
	}
	var groups []qualityGroup
	if err = json.Unmarshal(raw, &groups); err != nil {
		return err
	}
	selected := map[int64]bool{}
	for _, id := range targets {
		selected[id] = true
	}
	for _, group := range groups {
		if !selected[group.GroupID] {
			continue
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, accountID, group.GroupID); err != nil {
			return err
		}
		state.Removed = append(state.Removed, group)
	}
	if len(state.Removed) > 0 {
		_, err = tx.ExecContext(ctx, `UPDATE accounts SET updated_at=clock_timestamp() WHERE id=$1`, accountID)
	}
	return err
}

func restoreQualityGroups(ctx context.Context, tx *sql.Tx, accountID int64, state *qualityState) (bool, error) {
	// Validate the entire restore before inserting anything. A manual membership
	// replacement must never be silently claimed as a successful rule restore.
	diagnostic := qualityRestoreConflict("membership_already_present")
	proposed := make([]int64, 0, len(state.Removed))
	for _, group := range state.Removed {
		proposed = append(proposed, group.GroupID)
	}
	if _, err := lockAndValidateAccountGroupBindings(ctx, tx, accountID, proposed); err != nil {
		return false, err
	}
	conflict, allPresent := false, len(state.Removed) > 0
	for _, group := range state.Removed {
		var exists, replaced bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM groups WHERE id=$1 AND deleted_at IS NULL),EXISTS(SELECT 1 FROM account_groups WHERE account_id=$2 AND group_id=$1)`, group.GroupID, accountID).Scan(&exists, &replaced); err != nil {
			return false, err
		}
		diagnostic.Groups = append(diagnostic.Groups, service.QualityRestoreGroupEvidence{GroupID: group.GroupID, GroupExists: exists, MembershipPresent: replaced})
		allPresent = allPresent && exists && replaced
		if !exists {
			diagnostic.Reason = "group_missing"
		}
		conflict = conflict || !exists || replaced
	}
	if conflict {
		// Presence only: priority, model limits and the creator belong to the
		// external writer. Do not claim its membership or clear our snapshot.
		if allPresent {
			diagnostic.Disposition = "external_membership_present"
		}
		state.RestoreDiagnostic = diagnostic
		return true, nil
	}
	for _, group := range state.Removed {
		var allowed any
		if len(group.AllowedModels) > 0 && string(group.AllowedModels) != "null" {
			allowed = string(group.AllowedModels)
		}
		ownership, err := group.ownershipValue()
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority,created_at,allowed_models,ownership) VALUES($1,$2,$3,$4,$5,$6)`, accountID, group.GroupID, group.Priority, group.CreatedAt, allowed, ownership); err != nil {
			return false, err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE accounts SET updated_at=clock_timestamp() WHERE id=$1`, accountID)
	return false, err
}

func (g qualityGroup) ownershipValue() (any, error) {
	if g.Ownership == nil {
		return nil, nil
	}
	raw, err := json.Marshal(g.Ownership)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

func qualityGroupsChanged(ctx context.Context, tx *sql.Tx, accountID int64, before []byte, removed []qualityGroup) error {
	var groups []qualityGroup
	if err := json.Unmarshal(before, &groups); err != nil {
		return err
	}
	ids := make([]int64, 0, len(groups)+len(removed))
	for _, group := range groups {
		ids = append(ids, group.GroupID)
	}
	for _, group := range removed {
		ids = append(ids, group.GroupID)
	}
	payload, err := json.Marshal(map[string]any{"group_ids": ids})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO scheduler_outbox(event_type,account_id,payload) VALUES('account_groups_changed',$1,$2)`, accountID, string(payload))
	return err
}

// A restored row can preserve an earlier creation date. Compare membership by
// ID, never by timestamp, and never use the old creation date as the removal.
func (state *qualityState) savedRemovalIDs(accountID int64, observed time.Time) (ids []int64, removedAt *time.Time, incomplete bool) {
	if state.Action == service.QualityActionIsolateModels && state.Groups != nil && len(state.Removed) == 0 {
		state = state.Groups
	} else if state.Action == "remove_groups" && state.Groups == nil {
		if !state.AccountVersion.IsZero() && !state.AccountVersion.After(observed) {
			removedAt = &state.AccountVersion
		}
	} else {
		return nil, nil, len(state.Removed) > 0 || state.Groups != nil
	}
	if state.Action != "remove_groups" || len(state.Removed) == 0 || state.Groups != nil {
		return nil, nil, true
	}
	seen := map[int64]bool{}
	for _, g := range state.Removed {
		if g.GroupID <= 0 || (g.AccountID != 0 && g.AccountID != accountID) || seen[g.GroupID] {
			incomplete = true
			continue
		}
		seen[g.GroupID] = true
		ids = append(ids, g.GroupID)
	}
	return ids, removedAt, incomplete
}

func (r *scheduledTestPlanRepository) ReviewQualityGroups(ctx context.Context, id int64) (*service.QualityGroupReview, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out := &service.QualityGroupReview{PlanID: id, Groups: []service.QualityReviewedGroup{}}
	var raw []byte
	var action string
	err = tx.QueryRowContext(ctx, `SELECT p.account_id,now(),COALESCE(p.pelican_config->'quality'->>'action',''),s.state
 FROM scheduled_test_plans p JOIN accounts a ON a.id=p.account_id AND a.deleted_at IS NULL
 LEFT JOIN account_quality_states s ON s.plan_id=p.id WHERE p.id=$1 AND jsonb_typeof(p.pelican_config->'quality')='object'`, id).Scan(&out.AccountID, &out.ObservedAt, &action, &raw)
	if err == sql.ErrNoRows {
		return nil, infraerrors.NotFound("QUALITY_PLAN_NOT_FOUND", "quality rule not found")
	}
	if err != nil {
		return nil, err
	}
	_, state, invalid := decodeProcurementRule(nil, raw)
	conflict := infraerrors.Conflict("QUALITY_GROUP_REVIEW_CHANGED", "standalone removal is unavailable or incomplete; check the current plan")
	if invalid {
		return nil, conflict
	}
	if state != nil && (state.Models != nil || state.Groups != nil || state.PersistentModels || hasQualityCooldownOwnership(state) ||
		len(state.IsolationModels) > 0 || len(state.IsolationGroupIDs) > 0 || len(state.BPSApplied) > 0 || len(state.BPSPrevious) > 0) {
		return nil, conflict
	}
	if state == nil || state.Action == "" && len(state.Removed) == 0 {
		if action != "remove_groups" {
			return nil, conflict
		}
		return out, tx.Commit()
	}
	if state.Action != "remove_groups" {
		return nil, conflict
	}
	ids, removedAt, incomplete := state.savedRemovalIDs(out.AccountID, out.ObservedAt)
	if incomplete || len(ids) == 0 {
		return nil, conflict
	}
	out.RemovedAt = removedAt
	rows, err := tx.QueryContext(ctx, `SELECT target.id,COALESCE(g.name,''),g.id IS NOT NULL,m.created_at
 FROM unnest($1::bigint[]) target(id)
 LEFT JOIN groups g ON g.id=target.id AND g.deleted_at IS NULL
 LEFT JOIN account_groups m ON m.account_id=$2 AND m.group_id=target.id
 ORDER BY CASE WHEN g.id IS NULL THEN 1 WHEN m.group_id IS NOT NULL THEN 0 ELSE 2 END,target.id`, pq.Array(ids), out.AccountID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var row service.QualityReviewedGroup
		if err = rows.Scan(&row.GroupID, &row.GroupName, &row.GroupExists, &row.JoinedAt); err != nil {
			return nil, err
		}
		out.Groups = append(out.Groups, row)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(out.Groups) != len(ids) {
		return nil, conflict
	}
	return out, tx.Commit()
}
