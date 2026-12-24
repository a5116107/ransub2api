//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/stretchr/testify/require"
)

type supplyOverviewGroups struct {
	GroupRepository
	products []SupplyOverviewProduct
	clock    time.Time
	clockErr error
}

func (r supplyOverviewGroups) SupplyObservationTime(context.Context) (time.Time, error) {
	if !r.clock.IsZero() || r.clockErr != nil {
		return r.clock, r.clockErr
	}
	return time.Now(), nil
}

func (r supplyOverviewGroups) ListSupplyProducts(context.Context) ([]SupplyOverviewProduct, error) {
	return r.products, nil
}

type supplyOverviewRepository struct {
	ChannelRepository
	ProcurementManagementRepository
	calls     []int64
	fail      bool
	timeoutID int64
}

func (r *supplyOverviewRepository) PreviewProcurementManagement(ctx context.Context, id int64, ids []int64, options ...ProcurementManagementEvidence) (*ProcurementManagementPreview, error) {
	r.calls = append(r.calls, id)
	if len(ids) != 0 || len(options) != 1 || !options[0].ReviewSaved || options[0].ReconcileSaved || options[0].PrepareAuto || options[0].ObserveKeyCapacity == nil {
		panic("supply overview attempted a mutation or new authorization")
	}
	if id == r.timeoutID {
		return nil, context.DeadlineExceeded
	}
	if r.fail {
		return nil, errors.New("private SQL configuration")
	}
	return &ProcurementManagementPreview{State: &ProcurementManagementState{GroupID: id, Mode: "review", Revision: 2}}, nil
}

func TestSupplyOverviewServiceReadOnlyProductScope(t *testing.T) {
	repo := &supplyOverviewRepository{}
	s := &ChannelService{repo: repo, groupRepo: supplyOverviewGroups{products: []SupplyOverviewProduct{
		{ID: 99, Platform: PlatformOpenAI, Downstream: "key", Management: "manual"},
		{ID: 1, Platform: PlatformOpenAI, Management: "review", ManagementRevision: 2, HasSavedScopes: true,
			Policy: supplyLineTestGroup(1, PlatformOpenAI, strp("0.05"), strp("0.1"), 11).ProcurementPolicy},
	}}}
	out, err := s.SupplyOverview(context.Background(), nil)
	if err != nil || len(repo.calls) != 1 || repo.calls[0] != 1 || len(out.Lines) != 1 || out.Dispatchable || len(out.Failed) != 0 || len(out.Products) != 2 {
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

func TestSupplyOverviewReviewChangedWhileReading(t *testing.T) {
	repo := &supplyOverviewRepository{}
	s := &ChannelService{repo: repo, groupRepo: supplyOverviewGroups{products: []SupplyOverviewProduct{
		{ID: 5, Management: "review", ManagementRevision: 1, HasSavedScopes: true},
		{ID: 6, Management: "review", ManagementRevision: 1},
	}}}
	out, err := s.SupplyOverview(context.Background(), nil)
	if err != nil || len(repo.calls) != 1 || len(out.Failed) != 1 || out.Failed[0] != 5 || len(out.Products) != 2 {
		t.Fatalf("changed authority or unscoped product misreported: %+v, %v", out, err)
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

func TestSupplyOverviewDatabaseClockAndClockFailure(t *testing.T) {
	at := time.Now().Add(time.Hour).UTC()
	groups := supplyOverviewGroups{clock: at, products: []SupplyOverviewProduct{{ID: 1, Platform: PlatformOpenAI, Management: "review", ManagementRevision: 2, HasSavedScopes: true,
		Policy: supplyLineTestGroup(1, PlatformOpenAI, strp("0.05"), strp("0.1"), 11).ProcurementPolicy}}}
	s := &ChannelService{repo: &supplyOverviewRepository{}, groupRepo: groups}
	out, err := s.SupplyOverview(t.Context(), nil)
	if err != nil || !out.ObservedAt.Equal(at) || len(out.Failed) != 0 {
		t.Fatalf("wrong observation clock: %+v err=%v", out, err)
	}
	groups.clockErr = context.DeadlineExceeded
	s.groupRepo = groups
	out, err = s.SupplyOverview(t.Context(), nil)
	if err != nil || len(out.Products) != 1 || len(out.Failed) != 1 || out.Failed[0] != 1 || out.Products[0].Review != nil {
		t.Fatalf("clock failure must preserve roster but revoke reviews: %+v err=%v", out, err)
	}
}

func TestSupplyOverviewContinuesPastTimedOutProduct(t *testing.T) {
	r := &supplyOverviewRepository{timeoutID: 21}
	products := make([]SupplyOverviewProduct, 45)
	for i := range products {
		id := int64(i + 1)
		products[i] = SupplyOverviewProduct{ID: id, Platform: PlatformOpenAI, Management: "review", ManagementRevision: 2, HasSavedScopes: true,
			Policy: supplyLineTestGroup(id, PlatformOpenAI, strp("0.05"), strp("0.1"), 11).ProcurementPolicy}
	}
	s := &ChannelService{repo: r, groupRepo: supplyOverviewGroups{products: products}}
	out, err := s.SupplyOverview(t.Context(), nil)
	if err != nil || len(out.Products) != 45 || len(r.calls) != 45 || r.calls[44] != 45 || len(out.Failed) != 1 || out.Failed[0] != 21 || out.Products[20].Review != nil || out.Dispatchable {
		t.Fatalf("incomplete roster or wrong coverage: %+v, calls=%v err=%v", out, r.calls, err)
	}
}

func TestSupplyOverviewMembershipDeadlineAndRevision(t *testing.T) {
	at := time.Now()
	later, expires := at.Add(time.Hour), at.Add(time.Minute)
	groups := []Group{supplyLineTestGroup(1, PlatformOpenAI, strp("0.05"), strp("0.1"), 11)}
	preview := &ProcurementManagementPreview{
		State:         &ProcurementManagementState{GroupID: 1, Revision: 2},
		CurrentSupply: &ProcurementSupplyObservation{Version: 1, State: "observed", GroupID: 1, ManagementRevision: 1, PolicyRevision: 1, ReadCompletedAt: at, ExpiresAt: expires, Scopes: []ProcurementSupplyScope{{AccountID: 101, State: "qualified_member"}}},
		ScopeReviews:  []ProcurementScopeClassification{supplyOverviewScope(101, supplyStateGates(&later, "pass"))},
	}
	read := func() SupplyOverviewRow {
		return BuildSupplyOverview(groups, map[int64]*ProcurementManagementPreview{1: preview}, at, SupplyObservingWindow).Lines[0].Rows[0]
	}
	if read().State != SupplyStateVerifying {
		t.Fatal("stale membership promoted")
	}
	preview.CurrentSupply.ManagementRevision = 2
	if row := read(); row.ValidUntil == nil || !row.ValidUntil.Equal(expires) {
		t.Fatalf("membership outlived its evidence: %+v", row)
	}
}

func TestSupplyOverviewAnswerCoverageUsesAccountTargets(t *testing.T) {
	g := &Group{ID: 3, Platform: PlatformOpenAI, ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"alpha", "beta"}}}
	in := ProfitPreviewGroupInput{Group: g}
	for _, id := range []int64{7, 6, 5, 4, 3, 2, 1} {
		a := &Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		switch id {
		case 1:
			a.Credentials = map[string]any{"model_mapping": map[string]any{"alpha": "wire", "other": "wire", "beta": "wire-b"}}
		case 2:
			a.AccountGroups = []AccountGroup{{GroupID: g.ID, AccountID: id, AllowedModels: []string{"beta"}}}
		}
		in.Accounts = append(in.Accounts, a)
	}
	plan := func(kind string, enabled bool, models ...string) ScheduledTestPlan {
		return ScheduledTestPlan{Enabled: enabled, ModelID: "beta", PelicanConfig: &PelicanTestConfig{
			QuestionKind: kind, ModelIDs: models, Quality: &QualityPolicy{Action: QualityActionObserveOnly},
		}}
	}
	plans := map[int64][]ScheduledTestPlan{
		1: {plan("candy", true, "other"), plan(QualityRandomQuestionKind, true, "alpha", "other")},
		2: {plan(QualityCialloQuestionKind, true)},
		3: {plan("candy", false, "alpha"), plan("connectivity", true, "alpha")},
		4: {plan("candy", true, "other")}, // same alias, but a different account mapping
	}
	r := SupplyProductRisks{Models: []SupplyModelCoverage{{Model: "alpha"}, {Model: "beta"}, {Model: "retired"}}, UnplannedAccounts: map[string][]int64{}}
	r.Evaluate(in, plans)
	require.Equal(t, []SupplyModelCoverage{
		{Model: "alpha", Supported: 6, Planned: 1}, {Model: "beta", Supported: 7, Planned: 1}, {Model: "retired"},
	}, r.Models)
	require.Equal(t, map[string][]int64{"alpha": {3, 4, 5}, "beta": {1, 3, 4}}, r.UnplannedAccounts)
}

func TestSupplyAccountImpactLossByExactModelUse(t *testing.T) {
	r, group, accounts, capacity := procurementSupplyFixture(t)
	r.ObserveCurrentSupply(group, accounts, capacity)
	c := r.CurrentSupply
	require.Equal(t, "qualified_member", c.Scopes[0].State)
	first, second := accounts[0].ID, accounts[0].ID+1
	model := r.Scopes[0].Request.PublicModel
	p := SupplySwitchProduct{ID: group.ID, Enabled: 2, IfClosed: 1}
	selected := map[int64]bool{first: true}
	read := func() *SupplyModelLoss {
		p.ObserveModelLoss(r, r.State.Revision, group.ProcurementPolicy.Revision, selected, r.ReadCompletedAt)
		return p.Models
	}
	add := func(id int64, name string, tier string, state string) {
		scope := r.Scopes[0]
		scope.Request.AccountID = id
		scope.Request.PublicModel, scope.Request.Scope.Model, scope.Request.Scope.ServiceTier = name, name, tier
		c.Scopes = append(c.Scopes, ProcurementSupplyScope{ScopeIndex: len(r.Scopes), AccountID: id, State: state})
		r.Scopes = append(r.Scopes, scope)
	}
	tier := r.Scopes[0].Request.Scope.ServiceTier
	add(first, model, tier, "qualified_member")
	require.Equal(t, &SupplyModelLoss{Last: []string{model}, Reduced: []string{}, Partial: true, ExpiresAt: c.ExpiresAt}, read(), "same account twice is not an alternative")
	add(second, model, tier, "qualified_member")
	require.Equal(t, &SupplyModelLoss{Last: []string{}, Reduced: []string{model}, ExpiresAt: c.ExpiresAt}, read())
	add(first, model, "other-tier", "qualified_member")
	add(second, model, "other-tier", "awaiting_membership")
	add(second, "other-model", tier, "qualified_member")
	add(first, "other-model", tier, "qualified_member")
	require.Equal(t, &SupplyModelLoss{Last: []string{model}, Reduced: []string{"other-model"}, ExpiresAt: c.ExpiresAt}, read(), "another tier cannot cover a lost use")
	selected[second] = true
	p.IfClosed = 0
	require.ElementsMatch(t, []string{model, "other-model"}, read().Last)
	require.Empty(t, p.Models.Reduced)
	c.Scopes[1].State = "evidence_pending"
	require.True(t, read().Partial)
	c.Scopes[1].State = "qualified_member"
	for _, test := range []struct {
		name   string
		change func(*ProcurementSupplyObservation)
	}{
		{"product", func(c *ProcurementSupplyObservation) { c.GroupID++ }},
		{"revision", func(c *ProcurementSupplyObservation) { c.ManagementRevision++ }},
		{"policy", func(c *ProcurementSupplyObservation) { c.PolicyRevision++ }},
		{"expired", func(c *ProcurementSupplyObservation) { c.ExpiresAt = r.ReadCompletedAt }},
		{"clock", func(c *ProcurementSupplyObservation) { c.ReadCompletedAt = c.ReadCompletedAt.Add(time.Second) }},
		{"missing scope", func(c *ProcurementSupplyObservation) { c.Scopes = c.Scopes[1:] }},
		{"index", func(c *ProcurementSupplyObservation) { c.Scopes[0].ScopeIndex++ }},
		{"account", func(c *ProcurementSupplyObservation) { c.Scopes[0].AccountID++ }},
	} {
		t.Run(test.name, func(t *testing.T) {
			copy := *c
			copy.Scopes = append([]ProcurementSupplyScope(nil), c.Scopes...)
			r.CurrentSupply = &copy
			require.NotNil(t, read())
			test.change(&copy)
			require.Nil(t, read())
		})
	}
}

func TestSupplyAccountImpactSharedDependencies(t *testing.T) {
	for _, scenario := range []string{"same-site", "same-key", "both", "unknown-site", "unknown-key", "invalid-approval", "different", "duplicate", "different-tier", "lost-tier", "batch"} {
		t.Run(scenario, func(t *testing.T) {
			view, group, accounts, _ := procurementSupplyFixture(t)
			first := accounts[0].ID
			model := view.Scopes[0].Request.PublicModel
			selected := map[int64]bool{first: true}
			product := SupplySwitchProduct{ID: group.ID, Enabled: 3, IfClosed: 2}
			var key, site []string
			secondSite, secondKey := int64(92734), "synthetic-other"
			switch scenario {
			case "same-site", "both", "invalid-approval":
				secondSite = 92733
			case "unknown-site":
				secondSite = 0
			case "unknown-key":
				secondKey = ""
			case "batch":
				selected[first+2], product.IfClosed = true, 1
			}
			if scenario == "same-key" || scenario == "both" {
				secondKey = "synthetic-shared"
				key = []string{model}
			}
			if scenario == "same-site" || scenario == "batch" || scenario == "duplicate" || scenario == "different-tier" {
				site = []string{model}
			}
			add := func(id, siteID int64, credential, tier string) {
				index := len(view.Scopes)
				account := accounts[0]
				account.ID, account.Type, account.Platform = id, AccountTypeAPIKey, PlatformOpenAI
				account.Credentials = map[string]any{"api_key": credential}
				if id > first && id == first+int64(len(accounts)) {
					accounts = append(accounts, account)
				}
				selection := view.Scopes[0]
				selection.Request.AccountID = id
				selection.SourceMapping.ID += int64(index)
				selection.Request.Scope.ServiceTier = tier
				view.Scopes = append(view.Scopes, selection)
				review := *view.Reconciliation.Changes[0].Checks[0].Review
				review.AccountID, review.Scope = id, selection.Request.Scope
				evidence := *review.QualificationEvidence
				evidence.AccountID, evidence.Scope, evidence.SourceMapping = id, selection.Request.Scope, &selection.SourceMapping
				review.QualificationEvidence = &evidence
				p := *review.Product
				p.SourceApproval = &ProcurementSourceGroupApprovalPreview{Version: 1, MappingID: selection.SourceMapping.ID, LocalGroupID: 11 + int64(index), State: "pass", registeredSiteID: siteID}
				if scenario == "invalid-approval" && id == first+2 {
					p.SourceApproval.MappingID++
				}
				review.Product = &p
				view.Reconciliation.Changes = append(view.Reconciliation.Changes, ProcurementMembershipChange{AccountID: id, MembershipState: "manual", Checks: []ProcurementMembershipScopeCheck{{ScopeIndex: index, Review: &review}}})
			}
			tier := view.Scopes[0].Request.Scope.ServiceTier
			add(first+1, 92733, "synthetic-shared", tier)
			switch scenario {
			case "duplicate":
				add(first+1, 92733, "synthetic-shared", tier)
				product.Enabled, product.IfClosed = 2, 1
			case "different-tier":
				add(first+2, secondSite, secondKey, "other")
			default:
				add(first+2, secondSite, secondKey, tier)
			}
			if scenario == "lost-tier" {
				add(first, 92733, "", "other")
			}
			view.ObserveCurrentSupply(group, accounts, ObserveAccountUpstreamKeyCapacity(t.Context(), nil, accounts))
			product.ObserveModelLoss(view, view.State.Revision, group.ProcurementPolicy.Revision, selected, view.ReadCompletedAt)
			require.NotNil(t, product.Models)
			require.Equal(t, key, product.Models.SharedKey)
			require.Equal(t, site, product.Models.SingleSite)
			if scenario == "lost-tier" {
				require.Equal(t, []string{model}, product.Models.Last)
				require.Empty(t, product.Models.Reduced)
			} else {
				require.Equal(t, []string{model}, product.Models.Reduced)
				require.Empty(t, product.Models.Last)
			}
			body, err := json.Marshal([]any{view.CurrentSupply, product})
			require.NoError(t, err)
			for _, forbidden := range []string{":92733", ":92734", "synthetic-shared", "synthetic-other", "keyPool", "registeredSite", `"pool"`} {
				require.NotContains(t, string(body), forbidden)
			}
		})
	}
}
