package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

func procurementManagementAccess(ctx context.Context, id int64) error {
	if id < 1 || id > domain.MaxProcurementPolicyRevision {
		return service.ErrProcurementManagementInvalid
	}
	if _, scoped := service.ObserverGroupIDs(ctx); scoped || adminaccess.RestrictedFromContext(ctx) != nil {
		return service.ErrObserverScope
	}
	return nil
}

// Independent of price catalogs, source inventory and eligibility decoding, so
// operators can read authorization or return to manual during a config fault.
func readProcurementManagement(ctx context.Context, db sqlQueryer, id int64) (*service.ProcurementManagementState, error) {
	var raw []byte
	err := scanSingleRow(ctx, db, `SELECT procurement_management FROM groups WHERE id=$1 AND deleted_at IS NULL`, []any{id}, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrGroupNotFound
	}
	if err != nil {
		return nil, err
	}
	out := &service.ProcurementManagementState{Version: 1, GroupID: id, Mode: "manual"}
	if len(raw) > 0 {
		saved, err := domain.DecodeProcurementManagementAuthority(raw)
		if err != nil {
			return nil, service.ErrProcurementManagementUnavailable
		}
		out.Version, out.Revision, out.Mode = saved.Version, saved.Revision, saved.Mode
		if saved.Version >= 2 {
			selected, err := service.ParseProcurementManagementAuthorization(saved.Scopes)
			out.ScopeState = "invalid"
			if err == nil {
				out.ScopeState, out.Scopes = "saved", selected.Scopes
			}
		}
		var strict domain.ProcurementManagement
		if json.Unmarshal(raw, &strict) == nil {
			out.LastRun = strict.LastRun
			out.ApprovedSourceGroupIDs = strict.ApprovedSourceGroupIDs
		} else if saved.Version >= 2 {
			out.ScopeState, out.Scopes = "invalid", nil
		}
	}
	err = scanSingleRow(ctx, db, `SELECT
 count(*) FILTER (WHERE ownership IS NOT NULL AND $3 IN ('review','auto') AND ownership->>'revision'=$2),
 count(*) FILTER (WHERE ownership IS NOT NULL AND NOT ($3 IN ('review','auto') AND ownership->>'revision'=$2)),
 count(*) FILTER (WHERE ownership IS NULL) FROM account_groups WHERE group_id=$1`,
		[]any{id, strconv.FormatInt(out.Revision, 10), out.Mode}, &out.CurrentOwned, &out.RetainedOwned, &out.ManualMemberships)
	return out, err
}

func (r *channelRepository) ReadProcurementManagement(ctx context.Context, id int64) (*service.ProcurementManagementState, error) {
	if err := procurementManagementAccess(ctx, id); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := readProcurementManagement(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

func (r *channelRepository) PreviewProcurementManagement(ctx context.Context, id int64, ids []int64, evidence ...service.ProcurementManagementEvidence) (*service.ProcurementManagementPreview, error) {
	if err := procurementManagementAccess(ctx, id); err != nil {
		return nil, err
	}
	if len(evidence) > 1 || len(evidence) == 1 && (evidence[0].ReviewSaved && evidence[0].ReconcileSaved || evidence[0].PrepareAuto && (evidence[0].ReviewSaved || evidence[0].ReconcileSaved) || evidence[0].DiscoverSources && !evidence[0].PrepareAuto) {
		return nil, service.ErrProcurementManagementInvalid
	}
	reviewSaved := len(evidence) == 1 && (evidence[0].ReviewSaved || evidence[0].ReconcileSaved || evidence[0].PrepareAuto)
	if reviewSaved && (len(ids) != 0 || evidence[0].Scopes != nil) || !reviewSaved && !service.ValidProcurementManagementIDs(ids) {
		return nil, service.ErrProcurementManagementInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := buildProcurementManagementPreview(ctx, tx, id, ids, time.Time{}, evidence...)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

func buildProcurementManagementPreview(ctx context.Context, tx *sql.Tx, id int64, selected []int64, observed time.Time, evidence ...service.ProcurementManagementEvidence) (out *service.ProcurementManagementPreview, resultErr error) {
	state, err := readProcurementManagement(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	reviewSaved := len(evidence) == 1 && (evidence[0].ReviewSaved || evidence[0].ReconcileSaved || evidence[0].PrepareAuto)
	prepareAuto := len(evidence) == 1 && evidence[0].PrepareAuto
	automatic := state.Mode == "auto" || prepareAuto
	discoverSources := state.Version >= 4 || len(evidence) == 1 && evidence[0].DiscoverSources
	expandedSources := state.Version == 5 || len(evidence) == 1 && evidence[0].ExpandedSources
	reconcileSaved := len(evidence) == 1 && evidence[0].ReconcileSaved
	var observeKeyCapacity func(context.Context, []service.Account) map[int64]service.UpstreamKeyCapacity
	var observeMembers bool
	if len(evidence) == 1 && evidence[0].ReviewSaved {
		observeKeyCapacity = evidence[0].ObserveKeyCapacity
		observeMembers = evidence[0].ObserveMembers || observeKeyCapacity != nil
	}
	if state.Mode == "auto" && !reviewSaved {
		return nil, service.ErrProcurementManagementConflict
	}
	if reviewSaved {
		if state.Version < 2 || state.Mode != "review" && state.Mode != "auto" || state.ScopeState != "saved" ||
			prepareAuto && state.Mode != "review" || reconcileSaved && state.Mode == "auto" {
			return nil, service.ErrProcurementManagementConflict
		}
		for _, scope := range state.Scopes {
			selected = append(selected, scope.Request.AccountID)
		}
		slices.Sort(selected)
		selected = slices.Compact(selected)
	}
	// Omission reuses saved authorization, never silently downgrades it to
	// an unscoped review. Explicit scopes are a new administrator selection.
	if state.Version >= 2 && (len(evidence) == 0 || evidence[0].Scopes == nil) {
		if state.ScopeState != "saved" {
			return nil, service.ErrProcurementManagementUnavailable
		}
		input := service.ProcurementManagementEvidence{Scopes: []service.ProcurementMembershipScopeSelection{}}
		if len(evidence) == 1 {
			input.Pricing = evidence[0].Pricing
			input.PrepareAuto = prepareAuto
		}
		for _, scope := range state.Scopes {
			if slices.Contains(selected, scope.Request.AccountID) {
				input.Scopes = append(input.Scopes, scope)
			}
		}
		for _, id := range selected {
			covered := false
			for _, scope := range input.Scopes {
				covered = covered || scope.Request.AccountID == id
			}
			if !covered {
				return nil, service.ErrProcurementManagementConflict
			}
		}
		evidence = []service.ProcurementManagementEvidence{input}
	}
	group, accounts, review, err := loadProcurementProductReview(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if prepareAuto && (!group.ProfitControlEnabled || !service.ProcurementQualificationConfigured(group.ProcurementPolicy) || group.Status != service.StatusActive) {
		return nil, service.ErrProcurementManagementConflict
	}
	// Only the explicit administrator read joins Key occupancy. Confirmation
	// digests and the automatic membership writer never consume volatile load.
	if observeMembers {
		defer func() {
			if resultErr != nil || out == nil {
				return
			}
			var capacity map[int64]service.UpstreamKeyCapacity
			if observeKeyCapacity != nil {
				capacity = observeKeyCapacity(ctx, accounts)
			}
			var completed time.Time
			if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&completed); err != nil {
				out, resultErr = nil, err
				return
			}
			out.ReadCompletedAt = completed
			if out.Reconciliation != nil && (completed.Before(out.ObservedAt) || !completed.Before(out.ExpiresAt)) {
				expireProcurementMembershipReconciliation(out)
			}
			out.ObserveCurrentSupply(group, accounts, capacity)
		}()
	}
	out = &service.ProcurementManagementPreview{Version: 1, State: state, Review: review, CanConfirm: true, Memberships: []service.ProcurementMembershipReview{}}
	if discoverSources {
		out.ApprovedSourceGroupIDs = state.ApprovedSourceGroupIDs
		if prepareAuto {
			out.ApprovedSourceGroupIDs = slices.Sorted(slices.Values(group.ProcurementPolicy.SourceGroupIDs))
		}
		if len(out.ApprovedSourceGroupIDs) == 0 || len(out.ApprovedSourceGroupIDs) > 100 {
			return nil, service.ErrProcurementManagementConflict
		}
		version := state.Version
		if expandedSources {
			version = 5
		}
		out.Scopes, selected, err = discoverProcurementMembershipScopes(ctx, tx, group, state, review, out.ApprovedSourceGroupIDs, domain.ProcurementMembershipLimit(version))
		if err != nil {
			return nil, err
		}
	}
	byID := map[int64]service.ProcurementSourceAccount{}
	for _, a := range review.SourceInventory.Accounts {
		byID[a.AccountID] = a
	}
	ids := slices.Sorted(slices.Values(selected))
	for _, accountID := range ids {
		row := service.ProcurementMembershipReview{AccountID: accountID, Claimable: true, Reasons: []string{}, Protections: []string{}}
		block := func(reason string) {
			if !slices.Contains(row.Reasons, reason) {
				row.Reasons = append(row.Reasons, reason)
			}
			row.Claimable = false
		}
		a, ok := byID[accountID]
		row.AccountName = a.Name
		if !ok || !a.InProduct {
			block("membership_missing")
		}
		if a.InApprovedSources == nil || !*a.InApprovedSources {
			block("source_not_approved")
		}
		if !review.InventoryComplete || review.WriterReview == nil || !review.WriterReview.InventoryComplete {
			block("inventory_incomplete")
		}
		for _, rule := range review.Rules {
			if rule.AccountID != accountID {
				continue
			}
			if rule.Risk == "membership_conflict" || rule.Risk == "unknown" {
				block("quality_" + rule.Risk)
			}
			if rule.Risk == "account_protection" {
				row.Protections = append(row.Protections, "quality_protection")
			}
			if rule.JudgeDependsOnProduct {
				row.Protections = append(row.Protections, "judge_dependency")
			}
		}
		if review.WriterReview != nil {
			for _, writer := range review.WriterReview.Writers {
				if writer.AccountID != nil && *writer.AccountID != accountID {
					continue
				}
				if writer.Risk == "membership_conflict" || writer.Risk == "unknown" {
					block("native_" + writer.Risk)
				}
				if writer.Risk == "account_protection" {
					row.Protections = append(row.Protections, "native_protection")
				}
			}
		}
		if group.Status != service.StatusActive || a.Status != service.StatusActive || !a.Schedulable {
			row.Protections = append(row.Protections, "manual_restriction")
		}
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT ownership FROM account_groups WHERE account_id=$1 AND group_id=$2`, accountID, id).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if len(raw) > 0 {
			var owner domain.AccountGroupOwnership
			if json.Unmarshal(raw, &owner) != nil {
				block("ownership_unknown")
			} else {
				row.Ownership = &owner
			}
		}
		slices.Sort(row.Protections)
		row.Protections = slices.Compact(row.Protections)
		out.Memberships = append(out.Memberships, row)
		out.CanConfirm = out.CanConfirm && row.Claimable
	}
	if observed.IsZero() {
		if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&observed); err != nil {
			return nil, err
		}
	}
	out.ObservedAt, out.ExpiresAt = observed, observed.Add(service.ProcurementManagementPreviewTTL)
	var scopeAuthority json.RawMessage
	if reviewSaved {
		scopeAuthority, err = reviewSavedProcurementMemberships(ctx, tx, group, accounts, out, evidence[0].Pricing, reconcileSaved, automatic)
		if err != nil {
			return nil, err
		}
		if prepareAuto {
			out.Version, out.CanConfirm = 5, true
			if discoverSources {
				out.Version = 6
				if expandedSources {
					out.Version = 7
				}
			}
		} else if !reconcileSaved || !out.CanConfirm {
			return out, nil
		}
	} else {
		scopeAuthority, err = reviewProcurementManagementScopes(ctx, tx, group, accounts, out, evidence...)
	}
	if err != nil {
		return nil, err
	}

	// The digest is an optimistic concurrency token, not an authorization token.
	// Bind expiry, selection and raw saved content, including same-revision edits.
	// Credentials are only hashed here and never returned to the administrator.
	accountIDs, ruleIDs := make([]int64, 0, len(accounts)), make([]int64, 0, len(review.Rules))
	for _, a := range review.SourceInventory.Accounts {
		accountIDs = append(accountIDs, a.AccountID)
	}
	for _, rule := range review.Rules {
		ruleIDs = append(ruleIDs, rule.PlanID)
	}
	for _, writer := range review.WriterReview.Writers {
		if writer.AccountID != nil {
			accountIDs = append(accountIDs, *writer.AccountID)
		}
	}
	var content []byte
	err = tx.QueryRowContext(ctx, `SELECT jsonb_build_object(
 'product',(SELECT to_jsonb(g) FROM groups g WHERE id=$1),
 'settings',COALESCE((SELECT jsonb_agg(jsonb_build_array(key,value) ORDER BY key) FROM settings WHERE key=ANY($4)), '[]'::jsonb),
 'memberships',COALESCE((SELECT jsonb_agg(to_jsonb(ag) ORDER BY account_id,group_id) FROM account_groups ag WHERE group_id=$1 OR account_id=ANY($2)), '[]'::jsonb),
 'accounts',COALESCE((SELECT jsonb_agg(jsonb_build_object('id',id,'name',name,'revision',ai_ops_revision,
   'credentials',credentials,'extra',ai_ops_configuration_extra(extra)) ORDER BY id) FROM accounts a WHERE id=ANY($2)), '[]'::jsonb),
 'plans',COALESCE((SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM scheduled_test_plans p WHERE id=ANY($3)), '[]'::jsonb),
 'quality',COALESCE((SELECT jsonb_agg(to_jsonb(s) ORDER BY plan_id) FROM account_quality_states s WHERE plan_id=ANY($3)), '[]'::jsonb),
 'astra',COALESCE((SELECT jsonb_agg(to_jsonb(s) ORDER BY account_id) FROM astra_scheduling_states s WHERE account_id=ANY($2)), '[]'::jsonb))`, id, pq.Array(accountIDs), pq.Array(ruleIDs), pq.Array([]string{
		service.ProcurementCatalogSettingKey, service.MonitoringProbeBudgetSettingKey, service.SettingKeyUpstreamBillingProbeSettings,
		service.SettingKeyChannelMonitorEnabled, service.SettingKeyChannelMonitorMode, service.SettingKeyOAuthAutoConfig, "astra_routing_experiment_v1",
	})).Scan(&content)
	if err != nil {
		return nil, err
	}
	if out.Version >= 2 {
		var now time.Time
		if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return nil, err
		}
		if now.Before(out.ObservedAt) || !now.Before(out.ExpiresAt) {
			out.CanConfirm = false
			if out.Reconciliation != nil {
				out.ReadCompletedAt = now
				expireProcurementMembershipReconciliation(out)
			}
			for i := range out.Memberships {
				out.Memberships[i].Claimable = false
				out.Memberships[i].Reasons = append(out.Memberships[i].Reasons, "scope_review_expired")
			}
		}
	}
	if (reconcileSaved || prepareAuto) && !out.CanConfirm {
		return out, nil
	}
	// Runtime assessment times are not concurrency versions. Bind selected
	// scopes, raw persisted evidence and native price/gate outcomes instead.
	fingerprintPreview := *out
	fingerprintPreview.ScopeReviews = nil
	fingerprintPreview.ReadCompletedAt = time.Time{}
	if out.Reconciliation != nil {
		reconciliation := *out.Reconciliation
		reconciliation.Changes = slices.Clone(out.Reconciliation.Changes)
		for i := range reconciliation.Changes {
			reconciliation.Changes[i].Checks = slices.Clone(reconciliation.Changes[i].Checks)
			for j := range reconciliation.Changes[i].Checks {
				reconciliation.Changes[i].Checks[j].Review = nil
			}
		}
		fingerprintPreview.Reconciliation = &reconciliation
	}
	raw, err := json.Marshal(struct {
		Content        json.RawMessage
		Preview        *service.ProcurementManagementPreview
		ScopeAuthority json.RawMessage `json:",omitempty"`
	}{content, &fingerprintPreview, scopeAuthority})
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(raw)
	out.Fingerprint = hex.EncodeToString(hash[:])
	return out, nil
}

func (r *channelRepository) SaveProcurementManagement(ctx context.Context, id int64, command *service.ProcurementManagementCommand, pricing ...service.ProcurementComponentPriceEvaluator) (out *service.ProcurementManagementState, err error) {
	if err := procurementManagementAccess(ctx, id); err != nil {
		return nil, err
	}
	if command == nil || command.Validate() != nil || len(pricing) > 1 || len(pricing) == 1 && pricing[0] == nil {
		return nil, service.ErrProcurementManagementInvalid
	}
	defer func() {
		var pg *pq.Error
		if errors.As(err, &pg) && (pg.Code == "40001" || pg.Code == "40P01" || pg.Code == "55P03") {
			err = service.ErrProcurementManagementConflict
		}
	}()
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='5s'`); err != nil {
		return nil, err
	}
	var found int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM groups WHERE id=$1 AND deleted_at IS NULL FOR NO KEY UPDATE`, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrGroupNotFound
	}
	if err != nil {
		return nil, err
	}
	current, err := readProcurementManagement(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if current.Revision != command.ExpectedRevision || current.Revision == domain.MaxProcurementPolicyRevision {
		return nil, service.ErrProcurementManagementConflict
	}
	if current.Mode == "auto" && command.Mode != "manual" {
		return nil, service.ErrProcurementManagementConflict
	}
	var confirmationDeadline time.Time
	outboxType, outboxGroupID := service.SchedulerOutboxEventGroupChanged, &id
	var outboxPayload any
	if command.Mode == "auto" {
		if len(pricing) != 1 {
			return nil, service.ErrProcurementManagementUnavailable
		}
		ids := []int64{}
		for _, selection := range current.Scopes {
			ids = append(ids, selection.Request.AccountID)
		}
		slices.Sort(ids)
		ids = slices.Compact(ids)
		for _, accountID := range ids {
			if err = lockLiveAccountForGroupBindings(ctx, tx, accountID); err != nil && !errors.Is(err, service.ErrAccountNotFound) {
				return nil, err
			}
		}
		preview, err := buildProcurementManagementPreview(ctx, tx, id, nil, command.ObservedAt, service.ProcurementManagementEvidence{ExpandedSources: command.Version == 6, PrepareAuto: true, DiscoverSources: command.DiscoverSources, Pricing: pricing[0]})
		if err != nil {
			return nil, err
		}
		if !preview.CanConfirm || preview.Fingerprint != command.Fingerprint {
			return nil, service.ErrProcurementManagementConflict
		}
		confirmationDeadline = preview.ExpiresAt
		owner, _ := json.Marshal(domain.AccountGroupOwnership{Version: 1, Kind: "procurement", Revision: current.Revision + 1})
		previous, _ := json.Marshal(domain.AccountGroupOwnership{Version: 1, Kind: "procurement", Revision: current.Revision})
		if _, err = tx.ExecContext(ctx, `UPDATE account_groups SET ownership=$3::jsonb WHERE group_id=$1 AND ownership=$2::jsonb AND account_id=ANY($4)`, id, string(previous), string(owner), pq.Array(ids)); err != nil {
			return nil, err
		}
		rawScopes, err := json.Marshal(current.Scopes)
		if err != nil {
			return nil, err
		}
		authority := domain.ProcurementManagement{Version: 3, Revision: current.Revision + 1, Mode: "auto", Scopes: rawScopes}
		if command.DiscoverSources {
			authority.Version = 4
			if command.Version == 6 {
				authority.Version = 5
			}
			authority.ApprovedSourceGroupIDs = preview.ApprovedSourceGroupIDs
		}
		saved, err := json.Marshal(authority)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=$2::jsonb,updated_at=clock_timestamp() WHERE id=$1`, id, string(saved)); err != nil {
			return nil, err
		}
		outboxType, outboxGroupID = service.SchedulerOutboxEventAccountBulkChanged, nil
		outboxPayload = map[string]any{"account_ids": ids, "group_ids": []int64{id}}
	} else if command.Mode == "reconcile" {
		if current.Version != 2 || current.Mode != "review" || current.ScopeState != "saved" {
			return nil, service.ErrProcurementManagementConflict
		}
		ids := make([]int64, 0, len(current.Scopes))
		for _, scope := range current.Scopes {
			ids = append(ids, scope.Request.AccountID)
		}
		slices.Sort(ids)
		for _, accountID := range slices.Compact(ids) {
			if err = lockLiveAccountForGroupBindings(ctx, tx, accountID); err != nil && !errors.Is(err, service.ErrAccountNotFound) {
				return nil, err
			}
		}
		input := service.ProcurementManagementEvidence{ReconcileSaved: true}
		if len(pricing) == 1 {
			input.Pricing = pricing[0]
		}
		preview, err := buildProcurementManagementPreview(ctx, tx, id, nil, command.ObservedAt, input)
		if err != nil {
			return nil, err
		}
		var now time.Time
		if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return nil, err
		}
		if !preview.CanConfirm || preview.Fingerprint != command.Fingerprint || now.Before(preview.ObservedAt) || !now.Before(preview.ExpiresAt) {
			return nil, service.ErrProcurementManagementConflict
		}
		changed, _, err := applyProcurementMembershipChanges(ctx, tx, id, current.Revision, preview.Reconciliation.Changes)
		if err != nil {
			return nil, err
		}
		confirmationDeadline = preview.ExpiresAt
		// A group-only event does not evict the removed account's cached binding.
		// Reuse the native bulk event so both account snapshots and old group
		// buckets are refreshed in one durable notification after commit.
		outboxType, outboxGroupID = service.SchedulerOutboxEventAccountBulkChanged, nil
		outboxPayload = map[string]any{"account_ids": changed, "group_ids": []int64{id}}
	} else {
		if current.Version == 2 && command.Mode == "review" && command.Version != 2 {
			return nil, service.ErrProcurementManagementConflict
		}

		if command.Mode == "review" {
			for _, accountID := range slices.Sorted(slices.Values(command.AccountIDs)) {
				if err = lockLiveAccountForGroupBindings(ctx, tx, accountID); err != nil {
					if errors.Is(err, service.ErrAccountNotFound) {
						return nil, service.ErrProcurementManagementConflict
					}
					return nil, err
				}
			}
			var evidence []service.ProcurementManagementEvidence
			if command.Version == 2 {
				input := service.ProcurementManagementEvidence{Scopes: command.Scopes}
				if len(pricing) == 1 {
					input.Pricing = pricing[0]
				}
				evidence = append(evidence, input)
			}
			preview, err := buildProcurementManagementPreview(ctx, tx, id, command.AccountIDs, command.ObservedAt, evidence...)
			if err != nil {
				return nil, err
			}
			var now time.Time
			if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
				return nil, err
			}
			if !preview.CanConfirm || preview.Fingerprint != command.Fingerprint || now.Before(preview.ObservedAt) || !now.Before(preview.ExpiresAt) {
				return nil, service.ErrProcurementManagementConflict
			}
			confirmationDeadline = preview.ExpiresAt
			owner, _ := json.Marshal(domain.AccountGroupOwnership{Version: 1, Kind: "procurement", Revision: current.Revision + 1})
			result, err := tx.ExecContext(ctx, `UPDATE account_groups SET ownership=$3::jsonb WHERE group_id=$1 AND account_id=ANY($2)`, id, pq.Array(command.AccountIDs), string(owner))
			if err != nil {
				return nil, err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return nil, err
			}
			if count != int64(len(command.AccountIDs)) {
				return nil, service.ErrProcurementManagementConflict
			}
		}
		saved := domain.ProcurementManagement{Version: 1, Revision: current.Revision + 1, Mode: command.Mode}
		if command.Version == 2 {
			raw, marshalErr := json.Marshal(command.Scopes)
			if marshalErr != nil {
				return nil, marshalErr
			}
			selected, parseErr := service.ParseProcurementManagementAuthorization(raw)
			if parseErr != nil {
				return nil, parseErr
			}
			saved.Scopes, err = json.Marshal(selected.Scopes)
			if err != nil {
				return nil, err
			}
			saved.Version = 2
		}
		raw, err := json.Marshal(saved)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=$2::jsonb,updated_at=clock_timestamp() WHERE id=$1`, id, string(raw)); err != nil {
			return nil, err
		}
	}
	if err = enqueueSchedulerOutbox(ctx, tx, outboxType, nil, outboxGroupID, outboxPayload); err != nil {
		return nil, err
	}
	out, err = readProcurementManagement(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if command.Version >= 2 {
		var now time.Time
		if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return nil, err
		}
		if now.Before(command.ObservedAt) || !now.Before(confirmationDeadline) {
			return nil, service.ErrProcurementManagementConflict
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// Source-bound review still claims existing relationships only. It does not
// certify model identity/cache, create memberships or authorize scheduling.
func reviewProcurementManagementScopes(ctx context.Context, tx *sql.Tx, group *service.Group, accounts []service.Account, out *service.ProcurementManagementPreview, evidence ...service.ProcurementManagementEvidence) (json.RawMessage, error) {
	if len(evidence) > 1 {
		return nil, service.ErrProcurementManagementInvalid
	}
	if len(evidence) == 0 || evidence[0].Scopes == nil {
		return nil, nil
	}
	if len(evidence[0].Scopes) == 0 {
		return nil, service.ErrProcurementManagementInvalid
	}
	ids := make([]int64, 0, len(out.Memberships))
	for _, row := range out.Memberships {
		ids = append(ids, row.AccountID)
	}
	raw, err := json.Marshal(service.ProcurementManagementPreviewCommand{AccountIDs: ids, Scopes: evidence[0].Scopes})
	if err != nil {
		return nil, err
	}
	prepared, err := service.ParseProcurementManagementPreview(raw)
	if err != nil {
		return nil, err
	}
	out.Version, out.Scopes = 2, prepared.Scopes
	out.ExpiresAt = out.ObservedAt.Add(service.ProcurementPreviewTTL)
	var pricing []service.ProcurementComponentPriceEvaluator
	if evidence[0].Pricing != nil {
		pricing = append(pricing, evidence[0].Pricing)
	}
	reviews := make([]*service.ProcurementScopeClassification, 0, len(out.Scopes))
	for _, selection := range out.Scopes {
		row, err := previewProcurementManagementScope(ctx, tx, group, selection, pricing...)
		if err != nil {
			if errors.Is(err, service.ErrProcurementSourceMappingConflict) {
				return nil, service.ErrProcurementManagementConflict
			}
			return nil, err
		}
		out.ScopeReviews = append(out.ScopeReviews, row)
		reviews = append(reviews, &row)
		passed, restriction := procurementManagementScopePassed(group, accounts, selection, row)
		if row.Product != nil {
			if gates := row.Product.EvaluatedGates; gates != nil {
				if gates.ValidUntil != nil && gates.ValidUntil.Before(out.ExpiresAt) {
					out.ExpiresAt = *gates.ValidUntil
				}
			}
		}
		if !passed {
			out.CanConfirm = false
			for i := range out.Memberships {
				if out.Memberships[i].AccountID == selection.Request.AccountID {
					out.Memberships[i].Claimable = false
					reason := restriction
					if reason == "" {
						reason = "scope_constraints_unconfirmed"
					}
					if !slices.Contains(out.Memberships[i].Reasons, reason) {
						out.Memberships[i].Reasons = append(out.Memberships[i].Reasons, reason)
					}
				}
			}
		}
	}
	return procurementManagementScopeAuthority(ctx, tx, out.Scopes, reviews)
}

func procurementManagementScopeAuthority(ctx context.Context, tx *sql.Tx, scopes []service.ProcurementMembershipScopeSelection, reviews []*service.ProcurementScopeClassification) (json.RawMessage, error) {
	type decision struct {
		Gates      []service.ProcurementEvaluatedGatePreview
		Components *service.ProcurementComponentPricePreview
	}
	decisions := make([]decision, 0, len(scopes))
	mappingIDs, ids := make([]int64, 0, len(scopes)), make([]int64, 0, len(scopes))
	for i, selection := range scopes {
		mappingIDs = append(mappingIDs, selection.SourceMapping.ID)
		ids = append(ids, selection.Request.AccountID)
		d := decision{}
		if row := reviews[i]; row != nil && row.Product != nil {
			if gates := row.Product.EvaluatedGates; gates != nil {
				for _, gate := range gates.Gates {
					gate.ValidUntil = nil
					d.Gates = append(d.Gates, gate)
				}
			}
			if row.Product.ComponentPrice != nil {
				value := *row.Product.ComponentPrice
				value.EvaluatedAt, value.ValidUntil = time.Time{}, nil
				d.Components = &value
			}
		}
		decisions = append(decisions, d)
	}
	// Hash original evidence, not a derived green label or an unbounded response
	// body. Exclude bookkeeping timestamps, not policy/evidence mutations.
	// The digest remains private and includes same-revision evidence changes.
	var authority json.RawMessage
	err := tx.QueryRowContext(ctx, `SELECT jsonb_build_object(
 'sources',COALESCE((SELECT jsonb_agg(jsonb_build_array(to_jsonb(m),to_jsonb(g),to_jsonb(s),to_jsonb(lg)) ORDER BY m.id)
  FROM procurement_supplier_group_accounts m JOIN procurement_supplier_groups g ON g.id=m.source_group_id
  JOIN procurement_supplier_sites s ON s.id=g.site_id JOIN groups lg ON lg.id=g.local_group_id WHERE m.id=ANY($1)),'[]'::jsonb),
 'accounts',COALESCE((SELECT jsonb_agg(jsonb_build_array(a.id,md5((to_jsonb(a)-'last_used_at'-'updated_at')::text),to_jsonb(p),to_jsonb(nb),to_jsonb(np)) ORDER BY a.id)
  FROM accounts a LEFT JOIN proxies p ON p.id=a.proxy_id LEFT JOIN new_api_account_bindings nb ON nb.account_id=a.id
  LEFT JOIN new_api_site_authorizations np ON np.id=nb.authorization_id WHERE a.id=ANY($2)),'[]'::jsonb),
 'plans',COALESCE((SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM scheduled_test_plans p WHERE account_id=ANY($2)),'[]'::jsonb),
 'samples',COALESCE((SELECT jsonb_agg(jsonb_build_array(r.id,r.revision) ORDER BY r.id) FROM
  (SELECT r.id,r.xmin::text AS revision FROM scheduled_test_results r JOIN scheduled_test_plans p ON p.id=r.plan_id
   WHERE p.account_id=ANY($2) ORDER BY r.id DESC LIMIT $3) r),'[]'::jsonb),
 'availability',COALESCE((SELECT jsonb_agg(to_jsonb(s) ORDER BY s.plan_id,s.model_id) FROM account_availability_states s
  JOIN scheduled_test_plans p ON p.id=s.plan_id WHERE p.account_id=ANY($2)),'[]'::jsonb))`, pq.Array(mappingIDs), pq.Array(ids), qualityScopeMaxHistory+1).Scan(&authority)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Authority json.RawMessage
		Decisions []decision
	}{authority, decisions})
}

// Both confirmation and saved-authority review use the original classification
// consumer in the caller's SQL snapshot. Neither reads a cached green label.
func previewProcurementManagementScope(ctx context.Context, tx *sql.Tx, group *service.Group, selection service.ProcurementMembershipScopeSelection, pricing ...service.ProcurementComponentPriceEvaluator) (service.ProcurementScopeClassification, error) {
	command := &service.ProcurementPreviewCommand{EvaluateCandidate: true, ProductGroupID: &group.ID, SourceMapping: &selection.SourceMapping, Requests: []service.ProfitPreviewRequestScope{selection.Request}}
	result, err := previewProcurementClassificationInTx(ctx, tx, command, time.Now(), false, group, pricing...)
	if err != nil {
		return service.ProcurementScopeClassification{}, err
	}
	if len(result.Results) != 1 {
		return service.ProcurementScopeClassification{}, service.ErrProcurementManagementUnavailable
	}
	return result.Results[0], nil
}

func procurementManagementScopePassed(group *service.Group, accounts []service.Account, selection service.ProcurementMembershipScopeSelection, row service.ProcurementScopeClassification) (bool, string) {
	version := service.ProcurementEvaluatedGatesVersion(group.ProcurementPolicy)
	cacheRequired := group.ProcurementPolicy != nil && group.ProcurementPolicy.Cache != nil && group.ProcurementPolicy.Cache.Mode == "current_probe"
	passed := row.Product != nil && row.Product.EvaluatedGates != nil && row.Product.EvaluatedGates.Version == version && row.Product.EvaluatedGates.State == "pass" && row.Product.EvaluatedGates.ValidUntil != nil
	if cacheRequired && (row.Product == nil || row.Product.Cache == nil || row.Product.Cache.State != "pass") {
		passed = false
	}
	if group.ProcurementPolicy != nil && group.ProcurementPolicy.TextCost == "required" && (row.Product == nil || row.Product.ComponentPrice == nil || row.Product.ComponentPrice.Version != 2) {
		passed = false
	}
	restriction := ""
	if !group.ModelAllowlist.Allows(selection.Request.PublicModel) {
		restriction = "scope_model_not_allowed"
	}
	for i := range accounts {
		if accounts[i].ID == selection.Request.AccountID && !accounts[i].IsModelAllowedInGroup(&group.ID, selection.Request.PublicModel) {
			restriction = "scope_model_not_allowed"
		}
	}
	return passed && restriction == "", restriction
}

func reviewSavedProcurementMemberships(ctx context.Context, tx *sql.Tx, group *service.Group, accounts []service.Account, out *service.ProcurementManagementPreview, evaluator service.ProcurementComponentPriceEvaluator, reconcile, automatic bool) (json.RawMessage, error) {
	out.Version, out.CanConfirm = 3, false
	if reconcile {
		out.Version = 4
	}
	if out.ApprovedSourceGroupIDs == nil {
		out.Scopes = out.State.Scopes
	}
	out.ExpiresAt = out.ObservedAt.Add(service.ProcurementPreviewTTL)
	out.Reconciliation = &service.ProcurementMembershipReconciliation{Version: 1, Scope: "saved_review_authority", Qualification: "not_evaluated", Changes: []service.ProcurementMembershipChange{}}
	if automatic {
		out.Reconciliation.Scope = "saved_auto_authority"
	}
	if out.ApprovedSourceGroupIDs != nil {
		out.Reconciliation.Scope = "approved_source_authority"
	}
	var pricing []service.ProcurementComponentPriceEvaluator
	if evaluator != nil {
		pricing = append(pricing, evaluator)
	}
	reviews := make([]*service.ProcurementScopeClassification, len(out.Scopes))
	for _, member := range out.Memberships {
		change := service.ProcurementMembershipChange{AccountID: member.AccountID, Operation: "unconfirmed", Reason: "constraints_unconfirmed", GateState: "pass", MembershipState: "missing", Checks: []service.ProcurementMembershipScopeCheck{}}
		modelPassed := map[string]bool{}
		for index, selection := range out.Scopes {
			if selection.Request.AccountID != member.AccountID {
				continue
			}
			check := service.ProcurementMembershipScopeCheck{ScopeIndex: index, State: "unknown", Reason: "constraints_unconfirmed"}
			row, err := previewProcurementManagementScope(ctx, tx, group, selection, pricing...)
			if err != nil {
				if !errors.Is(err, service.ErrProcurementSourceMappingConflict) {
					return nil, err
				}
				check.Reason = "source_changed"
			} else {
				check.Review = &row
				reviews[index] = &row
				passed, restriction := procurementManagementScopePassed(group, accounts, selection, row)
				if automatic {
					passed = row.Qualification == "qualified"
				}
				switch {
				case restriction != "":
					check.State, check.Reason = "fail", restriction
				case passed:
					check.State, check.Reason = "pass", "constraints_passed"
				case automatic && row.Qualification == "blocked", !automatic && row.Product != nil && row.Product.EvaluatedGates != nil && row.Product.EvaluatedGates.State == "fail":
					check.State, check.Reason = "fail", "constraints_failed"
				}
				if row.Product != nil && row.Product.EvaluatedGates != nil {
					until := row.Product.EvaluatedGates.ValidUntil
					if until != nil && until.Before(out.ExpiresAt) && (!automatic || until.After(out.ObservedAt)) {
						out.ExpiresAt = *until
					}
				}
			}
			if check.State == "fail" || check.State == "unknown" && change.GateState == "pass" {
				change.GateState = check.State
			}
			change.Checks = append(change.Checks, check)
			model := selection.Request.PublicModel
			passed, seen := modelPassed[model]
			modelPassed[model] = (!seen || passed) && check.State == "pass" && !strings.Contains(model, "*")
		}
		qualifiedModel := false
		for _, passed := range modelPassed {
			qualifiedModel = qualifiedModel || passed
		}
		if len(change.Checks) == 0 {
			change.GateState = "unknown"
		}
		missing := slices.Contains(member.Reasons, "membership_missing")
		switch {
		case slices.Contains(member.Reasons, "ownership_unknown"):
			change.MembershipState = "unknown"
		case !missing && member.Ownership == nil:
			change.MembershipState = "manual"
		case member.Ownership != nil && member.Ownership.Revision == out.State.Revision:
			change.MembershipState = "current_revision"
		case member.Ownership != nil:
			change.MembershipState = "other_revision"
		}
		switch {
		case change.MembershipState == "unknown":
			change.Reason = "ownership_unknown"
		case len(member.Protections) > 0:
			change.Operation, change.Reason = "protected", "native_protection"
		case change.MembershipState == "manual":
			change.Operation, change.Reason = "protected", "manual_membership"
		case change.MembershipState == "other_revision":
			change.Operation, change.Reason = "protected", "other_revision"
		case slices.Contains(member.Reasons, "quality_membership_conflict") || slices.Contains(member.Reasons, "native_membership_conflict"):
			change.Operation, change.Reason = "protected", "other_writer"
		case slices.Contains(member.Reasons, "inventory_incomplete") || slices.Contains(member.Reasons, "quality_unknown") || slices.Contains(member.Reasons, "native_unknown"):
			change.Reason = "inventory_unconfirmed"
		case automatic && change.MembershipState == "current_revision" && change.GateState != "pass" && qualifiedModel:
			// Preserve the existing edge for fully qualified models. Other
			// models remain blocked by their original final-send scope gates.
			// No model limit, priority or ownership is expanded or rewritten.
			change.Operation, change.Reason, change.GateState = "retain", "model_partial_qualified", "partial"
			out.Reconciliation.Version = 2
		case change.GateState == "fail" && change.MembershipState == "current_revision":
			change.Operation, change.Reason = "withdraw", "constraints_failed"
		case automatic && change.GateState == "unknown" && change.MembershipState == "current_revision":
			change.Operation, change.Reason = "withdraw", "qualification_pending"
		case change.GateState == "pass" && change.MembershipState == "current_revision":
			change.Operation, change.Reason = "retain", "constraints_passed"
		case change.GateState == "pass" && change.MembershipState == "missing":
			change.Operation, change.Reason = "restore", "constraints_passed"
		}
		if len(change.Checks) == 0 && (change.Operation == "withdraw" || change.Operation == "unconfirmed") {
			change.Reason = "source_unavailable"
		}
		if (reconcile || automatic) && (change.Operation == "restore" || automatic && change.Operation == "retain" && change.GateState != "partial") {
			priority := 50
			if change.Operation == "restore" {
				change.RestorePriority = &priority
			}
			for _, scope := range out.Scopes {
				if scope.Request.AccountID == member.AccountID {
					if strings.HasSuffix(scope.Request.PublicModel, "*") {
						change.Operation, change.Reason = "unconfirmed", "scope_model_not_exact"
						break
					}
					change.RestoreAllowedModels = append(change.RestoreAllowedModels, scope.Request.PublicModel)
				}
			}
			slices.Sort(change.RestoreAllowedModels)
			change.RestoreAllowedModels = slices.Compact(change.RestoreAllowedModels)
			if change.Operation != "restore" && (!automatic || change.Operation != "retain") {
				change.RestorePriority, change.RestoreAllowedModels = nil, nil
			}
		}
		out.Reconciliation.Changes = append(out.Reconciliation.Changes, change)
	}
	// Recheck at the end, so slow reads cannot return a new retain/restore label
	// after the oldest evidence or the bounded snapshot has already expired.
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, err
	}
	out.ReadCompletedAt = now
	if now.Before(out.ObservedAt) || !now.Before(out.ExpiresAt) {
		expireProcurementMembershipReconciliation(out)
	}
	if automatic && !now.Before(out.ObservedAt) && now.Before(out.ExpiresAt) {
		return procurementManagementScopeAuthority(ctx, tx, out.Scopes, reviews)
	}
	if reconcile && !now.Before(out.ObservedAt) && now.Before(out.ExpiresAt) {
		for _, change := range out.Reconciliation.Changes {
			out.CanConfirm = out.CanConfirm || change.Operation == "withdraw" || change.Operation == "restore"
		}
		out.Reconciliation.CanApply = out.CanConfirm
		if out.CanConfirm {
			return procurementManagementScopeAuthority(ctx, tx, out.Scopes, reviews)
		}
	}
	return nil, nil
}

func expireProcurementMembershipReconciliation(out *service.ProcurementManagementPreview) {
	out.CanConfirm, out.Reconciliation.CanApply = false, false
	out.Reconciliation.Version = 1
	for i := range out.Reconciliation.Changes {
		change := &out.Reconciliation.Changes[i]
		change.GateState = "unknown"
		change.RestorePriority, change.RestoreAllowedModels = nil, nil
		if change.Operation != "protected" {
			change.Operation, change.Reason = "unconfirmed", "scope_review_expired"
		}
		for j := range change.Checks {
			change.Checks[j].State, change.Checks[j].Reason = "unknown", "scope_review_expired"
		}
	}
}
