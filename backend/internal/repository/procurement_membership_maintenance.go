package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const procurementMembershipFailureWriteReserve = 2 * time.Second

func procurementMembershipHasBudget(ctx context.Context, timeout time.Duration) bool {
	if ctx == nil || ctx.Err() != nil || timeout <= 0 {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= timeout+procurementMembershipFailureWriteReserve
}

// Expand only the administrator's frozen source groups and exact request
// templates. The live approved inventory and registry are read in this same
// transaction; this is neither a stored qualification nor an account clone.
func discoverProcurementMembershipScopes(ctx context.Context, tx *sql.Tx, group *service.Group, state *service.ProcurementManagementState, review *service.ProcurementManagementReview, groups []int64, limit int) ([]service.ProcurementMembershipScopeSelection, []int64, error) {
	if group.ProcurementPolicy == nil || review.SourceInventory == nil || review.SourceInventory.State != "approved_sources" || !review.InventoryComplete || review.WriterReview == nil || !review.WriterReview.InventoryComplete {
		return nil, nil, service.ErrProcurementManagementUnavailable
	}
	approved := []int64{}
	for _, a := range review.SourceInventory.Accounts {
		if a.InApprovedSources != nil && *a.InApprovedSources {
			approved = append(approved, a.AccountID)
		}
	}
	// Include every currently owned edge, even after its source disappears.
	// Otherwise a removed source would orphan a previously admitted member.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT a.account_id FROM account_groups a
	 WHERE (a.group_id=$1 AND a.ownership->>'revision'=$2 AND a.ownership->>'kind'='procurement')
	 OR (a.account_id=ANY($3) AND a.group_id=ANY($4) AND a.group_id=ANY($5)) ORDER BY a.account_id LIMIT $6`, group.ID, fmt.Sprint(state.Revision), pq.Array(approved), pq.Array(groups), pq.Array(group.ProcurementPolicy.SourceGroupIDs), limit+1)
	if err != nil {
		return nil, nil, err
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return nil, nil, err
	}
	if len(ids) > limit {
		return nil, nil, service.ErrProcurementProductImpactTooLarge
	}
	rows, err = tx.QueryContext(ctx, `SELECT m.account_id,m.id,m.revision,g.revision,s.revision
	 FROM procurement_supplier_group_accounts m JOIN procurement_supplier_groups g ON g.id=m.source_group_id
	 JOIN procurement_supplier_sites s ON s.id=g.site_id JOIN groups lg ON lg.id=g.local_group_id
	 WHERE m.enabled AND g.enabled AND lg.deleted_at IS NULL AND lg.status='active' AND m.platform=$1
	 AND m.account_id=ANY($2) AND m.account_id=ANY($3) AND g.local_group_id=ANY($4) AND g.local_group_id=ANY($5)
	 ORDER BY m.account_id,m.id LIMIT $6`, group.Platform, pq.Array(ids), pq.Array(approved), pq.Array(groups), pq.Array(group.ProcurementPolicy.SourceGroupIDs), limit+1)
	if err != nil {
		return nil, nil, err
	}
	mappings := map[int64][]service.ProcurementSourceObservationSelection{}
	for rows.Next() {
		var id int64
		var source service.ProcurementSourceObservationSelection
		if err = rows.Scan(&id, &source.ID, &source.Revision, &source.GroupRevision, &source.SiteRevision); err != nil {
			break
		}
		mappings[id] = append(mappings[id], source)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return nil, nil, err
	}
	templates := []service.ProfitPreviewRequestScope{}
	seen := map[string]bool{}
	for _, selection := range state.Scopes {
		request := selection.Request
		request.AccountID = 0
		raw, e := json.Marshal(request)
		if e != nil {
			return nil, nil, e
		}
		if !seen[string(raw)] {
			seen[string(raw)] = true
			templates = append(templates, request)
		}
	}
	scopes := []service.ProcurementMembershipScopeSelection{}
	for _, id := range ids {
		if len(mappings[id]) != 1 {
			continue
		}
		for _, template := range templates {
			template.AccountID = id
			scopes = append(scopes, service.ProcurementMembershipScopeSelection{SourceMapping: mappings[id][0], Request: template})
			if len(scopes) > limit {
				return nil, nil, service.ErrProcurementProductImpactTooLarge
			}
		}
	}
	return scopes, ids, nil
}

// Both explicit confirmations and the native runner mutate these same edges.
// Callers hold the product and ordered account locks and own the outbox/commit.
func applyProcurementMembershipChanges(ctx context.Context, tx *sql.Tx, group, revision int64, changes []service.ProcurementMembershipChange) ([]int64, *domain.ProcurementMembershipRun, error) {
	owner, err := json.Marshal(domain.AccountGroupOwnership{Version: 1, Kind: "procurement", Revision: revision})
	if err != nil {
		return nil, nil, err
	}
	changed := []int64{}
	report := &domain.ProcurementMembershipRun{State: "applied"}
	for _, change := range changes {
		var result sql.Result
		switch change.Operation {
		case "withdraw":
			result, err = tx.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2 AND ownership=$3::jsonb`, change.AccountID, group, string(owner))
			report.Removed++
		case "restore":
			if change.RestorePriority == nil || len(change.RestoreAllowedModels) == 0 {
				return nil, nil, service.ErrProcurementManagementConflict
			}
			models, encodeErr := json.Marshal(change.RestoreAllowedModels)
			if encodeErr != nil {
				return nil, nil, encodeErr
			}
			result, err = tx.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority,allowed_models,ownership) VALUES($1,$2,$3,$4::jsonb,$5::jsonb) ON CONFLICT(account_id,group_id) DO NOTHING`, change.AccountID, group, *change.RestorePriority, string(models), string(owner))
			report.Added++
		case "retain":
			if change.GateState == "partial" {
				if change.Reason != "model_partial_qualified" || len(change.RestoreAllowedModels) > 0 || change.RestorePriority != nil {
					return nil, nil, service.ErrProcurementManagementConflict
				}
				report.Pending++
				continue
			}
			if len(change.RestoreAllowedModels) == 0 {
				continue
			}
			// Qualification checked the member's existing model limits. Narrow
			// unrestricted owned edges; never lift manual model restrictions.
			models, encodeErr := json.Marshal(change.RestoreAllowedModels)
			if encodeErr != nil {
				return nil, nil, encodeErr
			}
			result, err = tx.ExecContext(ctx, `UPDATE account_groups SET allowed_models=$4::jsonb WHERE account_id=$1 AND group_id=$2 AND ownership=$3::jsonb AND allowed_models IS DISTINCT FROM $4::jsonb`, change.AccountID, group, string(owner), string(models))
			if err == nil {
				count, e := result.RowsAffected()
				if e != nil {
					return nil, nil, e
				}
				if count == 0 {
					continue
				}
			}
			report.Narrowed++
		case "protected":
			report.Protected++
			continue
		default:
			report.Pending++
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, nil, err
		}
		if count != 1 {
			return nil, nil, service.ErrProcurementManagementConflict
		}
		changed = append(changed, change.AccountID)
	}
	return changed, report, nil
}

// The original minute runner owns this bounded pass; no second worker exists.
// Oldest committed executions go first rather than always serving low IDs.
func (r *channelRepository) ReconcileProcurementMemberships(ctx context.Context, pricing service.ProcurementComponentPriceEvaluator) error {
	if err := procurementManagementAccess(ctx, 1); err != nil {
		return err
	}
	if pricing == nil {
		return service.ErrProcurementManagementUnavailable
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id,procurement_management::text FROM groups WHERE deleted_at IS NULL AND procurement_management->>'version' IN ('3','4','5') AND procurement_management->>'mode'='auto' ORDER BY procurement_management#>>'{last_run,at}' NULLS FIRST,id LIMIT 100`)
	if err != nil {
		return err
	}
	type candidate struct {
		id        int64
		authority string
	}
	products := []candidate{}
	for rows.Next() {
		var item candidate
		if err = rows.Scan(&item.id, &item.authority); err != nil {
			break
		}
		products = append(products, item)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	var failures []error
	for _, product := range products {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		timeout := 5 * time.Second
		var header domain.ProcurementManagement
		if json.Unmarshal([]byte(product.authority), &header) == nil && header.Version == 5 {
			timeout = 45 * time.Second
		}
		// Do not begin work that can consume the runner deadline before a failed
		// attempt can advance last_run. Leave the product untouched for the next
		// fresh oldest-first scan instead of repeatedly canceling the queue head.
		if !procurementMembershipHasBudget(ctx, timeout) {
			break
		}
		if err := r.reconcileProcurementProduct(ctx, product.id, pricing, timeout); err != nil {
			failures = append(failures, err)
			// Retain an explicit failed attempt, not stale success. Advancing
			// failed attempts also lets untouched products reach the next pass.
			failure := &domain.ProcurementMembershipRun{State: "failed", At: time.Now().UTC()}
			if raw, e := json.Marshal(failure); e == nil && ctx.Err() == nil {
				_, e = r.db.ExecContext(ctx, `UPDATE groups SET procurement_management=jsonb_set(procurement_management,'{last_run}',jsonb_set($2::jsonb,'{at}',to_jsonb(clock_timestamp()))) WHERE id=$1 AND deleted_at IS NULL AND procurement_management=$3::jsonb`, product.id, string(raw), product.authority)
				if e != nil {
					failures = append(failures, e)
				}
			}
		}
	}
	return errors.Join(failures...)
}

func (r *channelRepository) reconcileProcurementProduct(parent context.Context, id int64, pricing service.ProcurementComponentPriceEvaluator, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	err := r.reconcileProcurementProductTx(ctx, id, pricing)
	// Different products may share an account. Only a confirmed serialization
	// rollback permits one fresh review, within the original product deadline.
	var pg *pq.Error
	if ctx.Err() == nil && errors.As(err, &pg) && pg.Code == "40001" {
		return r.reconcileProcurementProductTx(ctx, id, pricing)
	}
	return err
}

func (r *channelRepository) reconcileProcurementProductTx(ctx context.Context, id int64, pricing service.ProcurementComponentPriceEvaluator) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='1s'`); err != nil {
		return err
	}
	var found int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM groups WHERE id=$1 AND deleted_at IS NULL FOR NO KEY UPDATE SKIP LOCKED`, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	state, err := readProcurementManagement(ctx, tx, id)
	if err != nil {
		return err
	}
	if state.Version < 3 || state.Mode != "auto" {
		return nil
	}
	if state.ScopeState != "saved" {
		return service.ErrProcurementManagementUnavailable
	}
	preview, err := buildProcurementManagementPreview(ctx, tx, id, nil, time.Time{}, service.ProcurementManagementEvidence{ReviewSaved: true, Pricing: pricing})
	if err != nil {
		return err
	}
	for _, member := range preview.Memberships {
		account := member.AccountID
		if err = lockLiveAccountForGroupBindings(ctx, tx, account); err != nil && !errors.Is(err, service.ErrAccountNotFound) {
			return err
		}
	}
	changed, report, err := applyProcurementMembershipChanges(ctx, tx, id, state.Revision, preview.Reconciliation.Changes)
	if err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&report.At); err != nil {
		return err
	}
	if report.At.Before(preview.ObservedAt) || !report.At.Before(preview.ExpiresAt) {
		return service.ErrProcurementManagementConflict
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=jsonb_set(procurement_management,'{last_run}',$2::jsonb) WHERE id=$1`, id, string(raw)); err != nil {
		return err
	}
	if len(changed) > 0 {
		if err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountBulkChanged, nil, nil, map[string]any{"account_ids": changed, "group_ids": []int64{id}}); err != nil {
			return err
		}
	}
	var ended time.Time
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&ended); err != nil {
		return err
	}
	if ended.Before(preview.ObservedAt) || !ended.Before(preview.ExpiresAt) {
		return service.ErrProcurementManagementConflict
	}
	return tx.Commit()
}
