//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
)

type supplyOverviewGroups struct {
	GroupRepository
	groups []Group
}

func (r supplyOverviewGroups) ListActive(context.Context) ([]Group, error) {
	return r.groups, nil
}

type supplyOverviewRepository struct {
	ChannelRepository
	ProcurementManagementRepository
	calls []int64
	fail  bool
}

func (r *supplyOverviewRepository) PreviewProcurementManagement(ctx context.Context, id int64, ids []int64, options ...ProcurementManagementEvidence) (*ProcurementManagementPreview, error) {
	r.calls = append(r.calls, id)
	if len(ids) != 0 || len(options) != 1 || !options[0].ReviewSaved || options[0].ReconcileSaved || options[0].PrepareAuto || options[0].ObserveKeyCapacity == nil {
		panic("supply overview attempted a mutation or new authorization")
	}
	if r.fail {
		return nil, errors.New("private SQL configuration")
	}
	return &ProcurementManagementPreview{}, nil
}

func TestSupplyOverviewServiceReadOnlyProductScope(t *testing.T) {
	repo := &supplyOverviewRepository{}
	s := &ChannelService{repo: repo, groupRepo: supplyOverviewGroups{groups: []Group{
		{ID: 99, Platform: PlatformOpenAI},
		supplyLineTestGroup(1, PlatformOpenAI, strp("0.05"), strp("0.1"), 11),
	}}}
	out, err := s.SupplyOverview(context.Background(), nil)
	if err != nil || len(repo.calls) != 1 || repo.calls[0] != 1 || len(out.Lines) != 1 || out.Dispatchable {
		t.Fatalf("product scope: out=%+v calls=%v err=%v", out, repo.calls, err)
	}
	repo.fail = true
	out, err = s.SupplyOverview(context.Background(), nil)
	if err != nil || len(out.Failed) != 1 || out.Failed[0] != 1 {
		t.Fatalf("failed product was hidden: out=%+v err=%v", out, err)
	}
	repo.calls = nil
	_, err = s.SupplyOverview(WithObserverScope(context.Background(), []int64{1}), nil)
	if !errors.Is(err, ErrObserverScope) || len(repo.calls) != 0 {
		t.Fatalf("observer accessed all products: err=%v calls=%v", err, repo.calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = s.SupplyOverview(ctx, nil); err == nil || len(repo.calls) != 0 {
		t.Fatalf("cancelled read succeeded: err=%v calls=%v", err, repo.calls)
	}
	_, err = s.SupplyOverview(adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{}), nil)
	if !errors.Is(err, ErrObserverScope) || len(repo.calls) != 0 {
		t.Fatalf("restricted key accessed all products: err=%v calls=%v", err, repo.calls)
	}
	repo.fail = false
	_, err = s.SupplyOverview(adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{FullAccess: true}}), nil)
	if err != nil || len(repo.calls) != 1 {
		t.Fatalf("full admin key rejected: err=%v calls=%v", err, repo.calls)
	}
}

func supplyOverviewScope(account int64, gates *ProcurementEvaluatedGatesPreview) ProcurementScopeClassification {
	out := ProcurementScopeClassification{ProfitPreviewRequestScope: ProfitPreviewRequestScope{AccountID: account, PublicModel: "m"}}
	if gates != nil {
		out.Product = &ProcurementProductPreview{EvaluatedGates: gates}
	}
	return out
}

func TestBuildSupplyOverviewDerivesAllStatesPerLine(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	soon, later := at.Add(time.Minute), at.Add(time.Hour)
	groups := []Group{
		supplyLineTestGroup(1, PlatformOpenAI, strp("0.05"), strp("0.1"), 11),
		supplyLineTestGroup(2, PlatformOpenAI, strp("0.1"), strp("0.2"), 12),
		supplyLineTestGroup(3, PlatformOpenAI, strp("0.1"), strp("0.2"), 13),
	}
	previews := map[int64]*ProcurementManagementPreview{
		1: {CurrentSupply: &ProcurementSupplyObservation{Version: 1, State: "observed", GroupID: 1, PolicyRevision: 1, ReadCompletedAt: at, ExpiresAt: later, Scopes: []ProcurementSupplyScope{{AccountID: 103, ScopeIndex: 2, State: "qualified_member"}}}, ScopeReviews: []ProcurementScopeClassification{
			supplyOverviewScope(101, nil),
			supplyOverviewScope(102, supplyStateGates(&later, "pass", "unknown")),
			supplyOverviewScope(103, supplyStateGates(&later, "pass", "pass")),
		}},
		2: {CurrentSupply: &ProcurementSupplyObservation{Version: 1, State: "observed", GroupID: 2, PolicyRevision: 1, ReadCompletedAt: at, ExpiresAt: later, Scopes: []ProcurementSupplyScope{{AccountID: 201, ScopeIndex: 0, State: "qualified_member"}}}, ScopeReviews: []ProcurementScopeClassification{
			supplyOverviewScope(201, supplyStateGates(&soon, "pass")),
			supplyOverviewScope(202, supplyStateGates(&later, "fail")),
		}},
	}
	out := BuildSupplyOverview(groups, previews, at, 10*time.Minute)
	if len(out.Lines) != 2 {
		t.Fatalf("lines = %d, want 2", len(out.Lines))
	}
	for _, s := range []SupplyState{SupplyStatePending, SupplyStateVerifying, SupplyStateSellable, SupplyStateObserving, SupplyStateDisabled} {
		if out.Counts[s] != 1 {
			t.Errorf("count %s = %d, want 1", s, out.Counts[s])
		}
	}
	if len(out.Failed) != 1 || out.Failed[0] != 3 {
		t.Errorf("failed = %v, want [3]", out.Failed)
	}
	for _, line := range out.Lines {
		for _, row := range line.Rows {
			found := false
			for _, id := range line.ProductIDs {
				found = found || id == row.ProductID
			}
			if !found {
				t.Errorf("row of product %d placed in foreign line %v", row.ProductID, line.ProductIDs)
			}
		}
	}
}

func TestBuildSupplyOverviewNeverPromotesUnconfirmedMembership(t *testing.T) {
	at := time.Now()
	later := at.Add(time.Minute)
	groups := []Group{supplyLineTestGroup(1, PlatformOpenAI, strp("0.05"), strp("0.1"), 11)}
	for _, current := range []*ProcurementSupplyObservation{
		nil,
		{Version: 1, State: "observed", GroupID: 1, PolicyRevision: 1, ReadCompletedAt: at, ExpiresAt: later, Scopes: []ProcurementSupplyScope{{AccountID: 101, State: "awaiting_membership"}}},
		{Version: 1, State: "observed", GroupID: 1, PolicyRevision: 2, ReadCompletedAt: at, ExpiresAt: later, Scopes: []ProcurementSupplyScope{{AccountID: 101, State: "qualified_member"}}},
		{Version: 1, State: "observed", GroupID: 1, PolicyRevision: 1, ReadCompletedAt: at, ExpiresAt: at, Scopes: []ProcurementSupplyScope{{AccountID: 101, State: "qualified_member"}}},
	} {
		out := BuildSupplyOverview(groups, map[int64]*ProcurementManagementPreview{1: {CurrentSupply: current, ScopeReviews: []ProcurementScopeClassification{supplyOverviewScope(101, supplyStateGates(&later, "pass"))}}}, at, SupplyObservingWindow)
		if out.Dispatchable || out.Lines[0].Rows[0].State != SupplyStateVerifying {
			t.Fatalf("unconfirmed membership: %+v", out)
		}
	}
}

func TestBuildSupplyOverviewReadsSavedReconciliationScopes(t *testing.T) {
	at := time.Now()
	// Outside the observing window so all-passed evidence stays sellable.
	later := at.Add(2 * SupplyObservingWindow)
	groups := []Group{supplyLineTestGroup(1, PlatformOpenAI, strp("0.05"), strp("0.1"), 11)}
	passed := supplyOverviewScope(101, supplyStateGates(&later, "pass"))
	preview := &ProcurementManagementPreview{Version: 3,
		Scopes:         []ProcurementMembershipScopeSelection{{Request: passed.ProfitPreviewRequestScope}, {Request: ProfitPreviewRequestScope{AccountID: 102, PublicModel: "m"}}},
		Reconciliation: &ProcurementMembershipReconciliation{Changes: []ProcurementMembershipChange{{AccountID: 101, Checks: []ProcurementMembershipScopeCheck{{ScopeIndex: 0, Review: &passed}}}}},
		CurrentSupply:  &ProcurementSupplyObservation{Version: 1, State: "observed", GroupID: 1, PolicyRevision: 1, ReadCompletedAt: at, ExpiresAt: later, Scopes: []ProcurementSupplyScope{{AccountID: 101, State: "qualified_member"}}},
	}
	out := BuildSupplyOverview(groups, map[int64]*ProcurementManagementPreview{1: preview}, at, SupplyObservingWindow)
	if len(out.Lines[0].Rows) != 2 || out.Counts[SupplyStateSellable] != 1 || out.Counts[SupplyStatePending] != 1 || out.Lines[0].Rows[1].AccountID != 102 {
		t.Fatalf("saved scopes lost or misclassified: %+v", out)
	}
}
