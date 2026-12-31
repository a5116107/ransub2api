package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/regional"
)

// RegionalSchedulerDocument is a complete replacement, not a patch. Account
// catalog access is checked against a separately provisioned regional allowlist.
// An allowlist does not allocate global concurrency for the shared pool.
// Full Account JSON is sensitive and must only travel in encrypted snapshots.
type RegionalSchedulerDocument struct {
	Version            int                                 `json:"version"`
	Buckets            []RegionalSchedulerBucket           `json:"buckets"`
	Groups             []*Group                            `json:"groups,omitempty"`
	Availability       []RegionalAccountAvailability       `json:"availability"`
	ProcurementCatalog *domain.ProcurementCatalog          `json:"procurement_catalog,omitempty"`
	ProcurementSources []*domain.ProcurementSourceSnapshot `json:"procurement_sources,omitempty"`
}

// Reports contain no credentials or private managed-connection identities.
// A present empty Reports array explicitly attests that no rule is configured.
type RegionalAccountAvailability struct {
	AccountID int64                 `json:"account_id"`
	Reports   []*AvailabilityReport `json:"reports"`
}
type RegionalSchedulerBucket struct {
	Bucket   SchedulerBucket `json:"bucket"`
	Accounts []*Account      `json:"accounts"`
}

// RegionalSchedulerValidator freezes the receiver's assignment policy. Empty
// assignments allow only empty views. Shared account concurrency requires the
// separate slot lease authority and local admission; the allowlist alone cannot
// authorize serving model requests.
func RegionalSchedulerValidator(allowedIDs []int64) regional.PayloadValidator {
	allowed := make(map[int64]bool, len(allowedIDs))
	for _, id := range allowedIDs {
		if id > 0 {
			allowed[id] = true
		}
	}
	return func(payload []byte) error {
		doc, err := decodeRegionalScheduler(payload)
		if err != nil {
			return err
		}
		for _, entry := range doc.Buckets {
			for _, account := range entry.Accounts {
				if !allowed[account.ID] {
					return errors.New("account outside regional assignment")
				}
			}
		}
		return nil
	}
}
func decodeRegionalScheduler(payload []byte) (RegionalSchedulerDocument, error) {
	var doc RegionalSchedulerDocument
	if len(payload) > regional.MaxSyncBytes/2 {
		return doc, errors.New("regional scheduler payload too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return doc, errors.New("invalid regional scheduler document")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return doc, errors.New("trailing regional scheduler data")
	}
	if (doc.Version < 1 || doc.Version > 4) || doc.Buckets == nil || len(doc.Buckets) > 4096 {
		return doc, errors.New("invalid regional scheduler version or buckets")
	}
	if doc.Version >= 3 && doc.ProcurementCatalog.Validate() != nil || doc.Version < 3 && doc.ProcurementCatalog != nil {
		return doc, errors.New("invalid regional procurement catalog")
	}
	if doc.Version < 4 && doc.ProcurementSources != nil {
		return doc, errors.New("unsupported regional source authority")
	}
	sourceViews := make(map[int64]*domain.ProcurementSourceSnapshot, len(doc.ProcurementSources))
	for _, source := range doc.ProcurementSources {
		if source == nil || sourceViews[source.ProductGroupID] != nil {
			return doc, errors.New("duplicate or missing regional source authority")
		}
		sourceViews[source.ProductGroupID] = source
	}
	groups := make(map[int64]*Group, len(doc.Groups))
	for _, g := range doc.Groups {
		if g == nil || g.ID <= 0 || groups[g.ID] != nil {
			return doc, errors.New("invalid regional group")
		}
		groups[g.ID] = g
		if g.ProcurementPolicy != nil {
			if g.ProcurementPolicy.Validate() != nil || g.ProcurementPolicy.Version >= 3 && doc.Version < 3 {
				return doc, errors.New("invalid regional procurement policy")
			}
			if g.ProcurementPolicy.Version >= 6 {
				if doc.Version < 4 {
					return doc, errors.New("regional source policy requires version 4")
				}
				if g.ProcurementPolicy.SourceGroupIDs != nil {
					source := sourceViews[g.ID]
					if source.ValidateFor(g.ID, g.ProcurementPolicy) != nil {
						return doc, errors.New("invalid regional source authority")
					}
					g.ProcurementSources = source.Clone()
					delete(sourceViews, g.ID)
				}
			}
			if g.ProcurementPolicy.Version >= 3 {
				g.ProcurementCatalog = doc.ProcurementCatalog.Clone()
			}
		}
	}
	if len(sourceViews) != 0 {
		return doc, errors.New("regional source authority without its product policy")
	}
	// A repeated account must have identical credentials and policy in every
	// bucket; otherwise hydration would depend on bucket iteration order.
	accountViews := make(map[int64][]byte)
	seen := make(map[SchedulerBucket]bool, len(doc.Buckets))
	for _, entry := range doc.Buckets {
		b := entry.Bucket
		if b.GroupID < 0 || b.Platform == "" || (b.Mode != SchedulerModeSingle && b.Mode != SchedulerModeForced && b.Mode != SchedulerModeMixed) || seen[b] || entry.Accounts == nil {
			return doc, errors.New("invalid regional scheduler bucket")
		}
		if b.Mode == SchedulerModeMixed && b.Platform != PlatformAnthropic && b.Platform != PlatformGemini {
			return doc, errors.New("unsupported mixed scheduler bucket")
		}
		seen[b] = true
		if b.GroupID > 0 && len(entry.Accounts) > 0 && groups[b.GroupID] == nil {
			return doc, errors.New("regional bucket missing group policy")
		}
		ids := make(map[int64]bool, len(entry.Accounts))
		for _, a := range entry.Accounts {
			if a == nil || a.ID <= 0 || ids[a.ID] || a.ParentAccountID != nil {
				return doc, errors.New("invalid or unsupported regional account")
			}
			ids[a.ID] = true
			encoded, err := json.Marshal(a)
			if err != nil {
				return doc, errors.New("invalid regional account encoding")
			}
			if previous, ok := accountViews[a.ID]; ok && !bytes.Equal(previous, encoded) {
				return doc, errors.New("conflicting regional account views")
			}
			accountViews[a.ID] = encoded
			if a.IsGateway() || a.Platform == PlatformGateway {
				g := groups[b.GroupID]
				if g == nil || !g.IsActive() || ValidateGatewayAccountGroup(a, g) != nil || !domain.IsConcretePlatform(b.Platform) ||
					(g.Platform != PlatformComposite && g.Platform != b.Platform) {
					return doc, errors.New("regional gateway assignment mismatch")
				}
			} else if a.Platform != b.Platform && (b.Mode != SchedulerModeMixed || a.Platform != PlatformAntigravity || !a.IsMixedSchedulingEnabled()) {
				return doc, errors.New("regional account platform mismatch")
			}
			if b.GroupID > 0 {
				member := false
				for _, id := range a.GroupIDs {
					if id == b.GroupID {
						member = true
					}
				}
				if !member {
					return doc, errors.New("regional account group mismatch")
				}
			}
		}
	}
	if doc.Version == 1 && len(doc.Availability) != 0 {
		return doc, errors.New("availability requires regional scheduler version 2")
	}
	if doc.Version >= 2 {
		if doc.Availability == nil {
			return doc, errors.New("regional availability coverage missing")
		}
		seenAccounts, seenPlans := make(map[int64]bool), make(map[int64]bool)
		for _, entry := range doc.Availability {
			if _, exists := accountViews[entry.AccountID]; !exists || seenAccounts[entry.AccountID] || entry.Reports == nil {
				return doc, errors.New("invalid regional availability account")
			}
			seenAccounts[entry.AccountID] = true
			for _, report := range entry.Reports {
				if report == nil || report.AccountID != entry.AccountID || report.PlanID <= 0 || seenPlans[report.PlanID] || report.EvaluatedAt.IsZero() || report.Models == nil {
					return doc, errors.New("invalid regional availability report")
				}
				seenPlans[report.PlanID] = true
				models := make(map[string]bool)
				for _, state := range report.Models {
					if state.ModelID == "" || models[state.ModelID] {
						return doc, errors.New("invalid regional availability model")
					}
					models[state.ModelID] = true
				}
			}
		}
		if len(seenAccounts) != len(accountViews) {
			return doc, errors.New("regional availability coverage missing")
		}
	}
	return doc, nil
}

// RegionalSchedulerReader reads one atomic full-stream view per request. It
// never makes network/DB calls. Replica.Current also gates failed persistence,
// missing state and expiry, so no separately cached view can outlive revocation.
type RegionalSchedulerReader struct{ replica *regional.Replica }

func NewRegionalSchedulerReader(replica *regional.Replica) (*RegionalSchedulerReader, error) {
	if replica == nil {
		return nil, errors.New("regional replica required")
	}
	return &RegionalSchedulerReader{replica: replica}, nil
}
func (r *RegionalSchedulerReader) GetLocalSnapshot(ctx context.Context, bucket SchedulerBucket) ([]*Account, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	snapshot, err := r.replica.Current()
	if err != nil {
		return nil, false, err
	}
	if snapshot.Kind != regional.SnapshotScheduler {
		return nil, false, ErrLocalSchedulerSnapshotUnavailable
	}
	doc, err := decodeRegionalScheduler(snapshot.Payload)
	if err != nil {
		return nil, false, err
	}
	out := make([]*Account, 0)
	for _, entry := range doc.Buckets {
		if entry.Bucket != bucket {
			continue
		}
		for _, a := range entry.Accounts {
			if a.IsSchedulable() {
				out = append(out, a)
			}
		}
		break
	}
	// Missing bucket is an authoritative empty result: removal must never fall
	// through to old Redis/DB membership. Payload version is a complete view.
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if !time.Now().Before(snapshot.ExpiresAt) {
		return nil, false, ErrLocalSchedulerSnapshotExpired
	}
	return out, true, nil
}

// ExportRegionalScheduler loads the supplied buckets directly from the existing
// authoritative repository query path, never the local reader or Redis cache.
// Caller supplies the region assignment and executes this on a consistent DB
// read scope when atomic multi-bucket capture is required. No revision is issued
// here; failed/partial exports must not be published.
func (s *SchedulerSnapshotService) ExportRegionalScheduler(ctx context.Context, buckets []SchedulerBucket, allowedIDs []int64) ([]byte, error) {
	if s == nil || !s.writesSnapshots() || len(buckets) > 4096 {
		return nil, errors.New("invalid regional export")
	}
	allowed := make(map[int64]bool, len(allowedIDs))
	for _, id := range allowedIDs {
		if id > 0 {
			allowed[id] = true
		}
	}
	doc := RegionalSchedulerDocument{Version: 2, Buckets: make([]RegionalSchedulerBucket, 0, len(buckets)), Availability: []RegionalAccountAvailability{}}
	seenGroups := make(map[int64]bool)
	groupViews := make(map[int64][]byte)
	seenAvailability := make(map[int64]bool)
	for _, bucket := range buckets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry := RegionalSchedulerBucket{Bucket: bucket, Accounts: make([]*Account, 0)}
		if bucket.GroupID > 0 {
			if s.groupRepo == nil {
				return nil, errors.New("regional export requires group authority")
			}
			group, err := s.groupRepo.GetByIDLite(ctx, bucket.GroupID)
			if err != nil {
				return nil, err
			}
			if group != nil && group.ProcurementPolicy != nil && group.ProcurementPolicy.Version >= 3 {
				if group.ProcurementCatalog.Validate() != nil {
					return nil, errors.New("regional export requires procurement catalog authority")
				}
				catalog := group.ProcurementCatalog.WithRevision(group.ProcurementCatalog.Revision)
				if doc.ProcurementCatalog != nil {
					previous, _ := json.Marshal(doc.ProcurementCatalog)
					current, _ := json.Marshal(catalog)
					if !bytes.Equal(previous, current) {
						return nil, errors.New("conflicting regional procurement catalogs")
					}
				}
				if doc.Version < 3 {
					doc.Version = 3
				}
				doc.ProcurementCatalog = catalog
			}
			if group != nil && group.ProcurementPolicy != nil && group.ProcurementPolicy.Version >= 6 {
				doc.Version = 4
				if group.ProcurementPolicy.SourceGroupIDs != nil {
					if group.ProcurementSources.ValidateFor(group.ID, group.ProcurementPolicy) != nil {
						return nil, errors.New("regional export requires procurement source authority")
					}
					encoded, _ := json.Marshal(group.ProcurementSources)
					for _, old := range doc.ProcurementSources {
						if old.ProductGroupID == group.ID {
							previous, _ := json.Marshal(old)
							if !bytes.Equal(previous, encoded) {
								return nil, errors.New("conflicting regional procurement sources")
							}
						}
					}
					if !seenGroups[group.ID] {
						doc.ProcurementSources = append(doc.ProcurementSources, group.ProcurementSources.Clone())
					}
				}
			}
			if group != nil {
				encoded, err := json.Marshal(group)
				if err != nil {
					return nil, errors.New("invalid regional group encoding")
				}
				if previous, ok := groupViews[group.ID]; ok && !bytes.Equal(previous, encoded) {
					return nil, errors.New("conflicting regional group views")
				}
				groupViews[group.ID] = encoded
			}
			if group != nil && !seenGroups[group.ID] {
				doc.Groups = append(doc.Groups, group)
				seenGroups[group.ID] = true
			}
			if group == nil || !group.IsActive() {
				doc.Buckets = append(doc.Buckets, entry)
				continue
			}
		}
		accounts, err := s.loadAccountsFromDB(ctx, bucket, bucket.Mode == SchedulerModeMixed)
		if err != nil {
			return nil, err
		}
		// Use the same authoritative read scope as the account catalog. A
		// failed pause lookup must not renew an old regional permission view.
		accounts, err = s.filterPerformanceAccounts(ctx, accounts)
		if err != nil {
			return nil, err
		}
		for i := range accounts {
			a := &accounts[i]
			if allowed[a.ID] && a.IsSchedulable() {
				if !seenAvailability[a.ID] {
					reader, ok := s.accountRepo.(AccountAvailabilityReader)
					if !ok {
						return nil, errors.New("regional export requires availability authority")
					}
					reports, err := reader.ReadAccountAvailability(ctx, a)
					if err != nil {
						return nil, err
					}
					if reports == nil {
						reports = []*AvailabilityReport{}
					}
					doc.Availability = append(doc.Availability, RegionalAccountAvailability{AccountID: a.ID, Reports: reports})
					seenAvailability[a.ID] = true
				}
				entry.Accounts = append(entry.Accounts, a)
			}
		}
		if reader, ok := s.accountRepo.(GatewayRequestCandidateReader); ok && bucket.GroupID > 0 && len(allowed) > 0 {
			candidates, group, err := reader.ListGatewayRequestCandidates(ctx, bucket.GroupID, bucket.Platform)
			if err != nil {
				return nil, err
			}
			for i := range candidates {
				a := &candidates[i]
				if allowed[a.ID] && !a.hasUpstreamPoolBinding() && group != nil && group.ID == bucket.GroupID && group.IsActive() && ValidateGatewayAccountGroup(a, group) == nil {
					entry.Accounts = append(entry.Accounts, a)
				}
			}
		}
		doc.Buckets = append(doc.Buckets, entry)
	}
	payload, err := json.Marshal(doc)
	if err != nil {
		return nil, errors.New("cannot encode regional scheduler export")
	}
	if err = RegionalSchedulerValidator(allowedIDs)(payload); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return payload, nil
}

// RunRegionalSchedulerSync polls immediately, then periodically with bounded
// exponential backoff on failure. It runs outside model request handling and
// exits on cancellation. Callers must authenticate the HTTPS source via transport.
func RunRegionalSchedulerSync(ctx context.Context, replica *regional.Replica, endpoint string, transport http.RoundTripper, interval, maxBackoff time.Duration) error {
	if replica == nil || interval < time.Second || maxBackoff < interval || maxBackoff > time.Hour {
		return errors.New("invalid regional sync worker configuration")
	}
	delay := interval
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := replica.Pull(ctx, endpoint, transport)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			delay = interval
		} else {
			delay = min(delay*2, maxBackoff)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// PublishRegionalScheduler exports a complete view before assigning a durable
// version. An export failure preserves the old view and never refreshes its TTL.
func (s *SchedulerSnapshotService) PublishRegionalScheduler(ctx context.Context, replica *regional.Replica, keyID string, lifetime time.Duration, buckets []SchedulerBucket, allowedIDs []int64) error {
	if s == nil || replica == nil {
		return errors.New("regional publisher required")
	}
	s.regionalExportMu.Lock()
	defer s.regionalExportMu.Unlock()
	payload, err := s.ExportRegionalScheduler(ctx, buckets, allowedIDs)
	if err != nil {
		return err
	}
	return replica.PublishNext(ctx, keyID, lifetime, payload)
}

// detailView is decoded afresh on every call. Both account and group details
// share the replica's expiry, revocation and persistence failure boundary.
func (r *RegionalSchedulerReader) detailView(ctx context.Context) (RegionalSchedulerDocument, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return RegionalSchedulerDocument{}, time.Time{}, err
	}
	snapshot, err := r.replica.Current()
	if err != nil {
		return RegionalSchedulerDocument{}, time.Time{}, err
	}
	if snapshot.Kind != regional.SnapshotScheduler {
		return RegionalSchedulerDocument{}, time.Time{}, ErrLocalSchedulerSnapshotUnavailable
	}
	doc, err := decodeRegionalScheduler(snapshot.Payload)
	return doc, snapshot.ExpiresAt, err
}
func regionalReadFinished(ctx context.Context, expiry time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(expiry) {
		return ErrLocalSchedulerSnapshotExpired
	}
	return nil
}
func (r *RegionalSchedulerReader) GetLocalAccounts(ctx context.Context, ids []int64) (map[int64]*Account, error) {
	doc, expiry, err := r.detailView(ctx)
	if err != nil {
		return nil, err
	}
	wanted := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 {
			wanted[id] = true
		}
	}
	out := make(map[int64]*Account)
	for _, bucket := range doc.Buckets {
		for _, a := range bucket.Accounts {
			if wanted[a.ID] && a.IsSchedulable() {
				out[a.ID] = a
			}
		}
	}
	if err := regionalReadFinished(ctx, expiry); err != nil {
		return nil, err
	}
	return out, nil
}
func (r *RegionalSchedulerReader) GetLocalGroup(ctx context.Context, id int64) (*Group, error) {
	doc, expiry, err := r.detailView(ctx)
	if err != nil {
		return nil, err
	}
	var out *Group
	for _, g := range doc.Groups {
		if g.ID == id && g.IsActive() {
			out = g
			break
		}
	}
	if err := regionalReadFinished(ctx, expiry); err != nil {
		return nil, err
	}
	// Missing groups are authoritative denial, including older documents that
	// predate group projection. Callers must not reconstruct incomplete policy.
	if out == nil {
		return nil, ErrLocalSchedulerSnapshotUnavailable
	}
	return out, nil
}

// ReadAccountAvailability uses the same encrypted complete view as regional
// account/group hydration. It never opens a primary connection or extends an
// observation's absolute expiry when the snapshot is read or republished.
func (r *RegionalSchedulerReader) ReadAccountAvailability(ctx context.Context, account *Account) ([]*AvailabilityReport, error) {
	doc, expiry, err := r.detailView(ctx)
	if err != nil {
		return nil, err
	}
	if doc.Version < 2 || account == nil || account.ID <= 0 {
		return nil, ErrLocalSchedulerSnapshotUnavailable
	}
	var current *Account
	for _, bucket := range doc.Buckets {
		for _, candidate := range bucket.Accounts {
			if candidate.ID == account.ID {
				current = candidate
				break
			}
		}
	}
	prepared, valid := AvailabilityPreparedRouteFingerprint(account)
	if !AccountEligibleForRequestStreamMode(current, RequestStreamModeFromContext(ctx)) ||
		!current.IsSchedulable() || !valid || prepared != AccountRouteFingerprint(current) ||
		current.HasManagedOpenAIConnections() != (account.AuthConnectionID != "") {
		return nil, ErrAvailabilityRouteChanged
	}
	for _, entry := range doc.Availability {
		if entry.AccountID != account.ID {
			continue
		}
		now := time.Now()
		for _, report := range entry.Reports {
			// An immutable primary evaluation is not a frozen "now". Charge
			// delivery and storage time before the shared pre-send guard runs.
			// Keep a later authoritative clock rather than moving it backwards.
			if now.After(report.EvaluatedAt) {
				report.EvaluatedAt = now
			}
			for i := range report.Models {
				state := &report.Models[i]
				if state.Status == "pass" && state.StatusAt(report.EvaluatedAt) != "pass" {
					state.Status, state.Reason = state.StatusAt(report.EvaluatedAt), "expired"
				}
			}
		}
		if err := regionalReadFinished(ctx, expiry); err != nil {
			return nil, err
		}
		return entry.Reports, nil
	}
	return nil, ErrLocalSchedulerSnapshotUnavailable
}

// Read neutral accounts only from the configured bucket for this request. The
// ordinary local snapshot and unscoped detail interfaces keep them invisible.
func (r *RegionalSchedulerReader) ListGatewayRequestCandidates(ctx context.Context, groupID int64, target string) ([]Account, *Group, error) {
	doc, expiry, err := r.detailView(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, ok := requestGatewaySelection(ctx, &groupID, target); !ok {
		return nil, nil, ErrGatewayAccountGroup
	}
	var group *Group
	for _, g := range doc.Groups {
		if g.ID == groupID {
			group = g
			break
		}
	}
	if group == nil || !group.IsActive() || group.RequireOAuthOnly || (group.Platform != target && group.Platform != PlatformComposite) {
		return nil, nil, ErrGatewayAccountGroup
	}
	forced, _ := ctx.Value(ctxkey.ForcePlatform).(string)
	bucket := SchedulerBucket{GroupID: groupID, Platform: target, Mode: (&SchedulerSnapshotService{}).resolveMode(target, forced != "")}
	var accounts []Account
	for _, entry := range doc.Buckets {
		if entry.Bucket == bucket {
			for _, account := range entry.Accounts {
				if account.IsGateway() {
					accounts = append(accounts, *account)
				}
			}
			break
		}
	}
	if err := regionalReadFinished(ctx, expiry); err != nil {
		return nil, nil, err
	}
	return accounts, group, nil
}

func (r *RegionalSchedulerReader) GatewayRequestAccount(ctx context.Context, accountID, groupID int64) (*Account, *Group, error) {
	scope, _ := ctx.Value(gatewaySelectionKey{}).(gatewaySelection)
	accounts, group, err := r.ListGatewayRequestCandidates(ctx, groupID, scope.target)
	if err != nil {
		return nil, nil, err
	}
	for i := range accounts {
		if accounts[i].ID == accountID {
			return &accounts[i], group, nil
		}
	}
	return nil, group, ErrGatewayAccountGroup
}
