package service

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

const upstreamKeyCapacityReadTimeout = 150 * time.Millisecond

type upstreamKeyCapacityEntry struct {
	fingerprint string
	capacity    UpstreamKeyCapacity
}
type upstreamKeyCapacityContextKey struct{}

// Predict only a native fixed credential. Managed grants, alternate protocols
// and unknown candidate metadata must never inherit another key's capacity.
func upstreamKeyCapacityFingerprint(a *Account) string {
	if a == nil || !a.IsOpenAIApiKey() || a.IsShadow() || a.AuthConnectionID != "" || a.HasManagedOpenAIConnections() ||
		a.IsCopilotSDKEnabled() || a.IsSyntheticUITest() || a.gatewayProtocolSource != nil {
		return ""
	}
	key := strings.TrimSpace(a.GetCredential("api_key"))
	if key == "" {
		return ""
	}
	// Reuse the final-wire parser: an ambiguous Bearer is not a confirmed key.
	identities := config.UpstreamCredentialFingerprints(&http.Request{Header: http.Header{"Authorization": {"Bearer " + key}}})
	if len(identities) != 1 || identities[0] == config.UnverifiedUpstreamCredential {
		return ""
	}
	return identities[0]
}

func validUpstreamKeyCapacity(e UpstreamKeyCapacity) bool {
	if e.Version != 1 {
		return false
	}
	if e.State == "unknown" {
		return e.Limit == nil && e.InUse == nil && e.Remaining == nil &&
			(e.Source == "redis" && e.Revision > 0 && e.Reason == "policy_unconfirmed" ||
				e.Source == "regional" && e.Revision >= 0 && e.Reason == "read_unavailable")
	}
	if e.State == "not_limited" {
		return e.Limit == nil && e.InUse == nil && e.Remaining == nil &&
			(e.Source == "configuration" && e.Revision == 0 && e.Reason == "not_configured" ||
				e.Source == "redis" && e.Revision > 0 && e.ObservedAt != nil && !e.ObservedAt.IsZero() && e.Reason == "no_shared_limit")
	}
	if e.Source != "redis" || e.Revision <= 0 || e.ObservedAt == nil || e.ObservedAt.IsZero() || e.Limit == nil || e.InUse == nil || e.Remaining == nil ||
		*e.Limit < 1 || *e.Limit > 1000000 || *e.InUse < 0 {
		return false
	}
	remaining := *e.Limit - *e.InUse
	if remaining < 0 {
		remaining = 0
	}
	if *e.Remaining != remaining {
		return false
	}
	return e.State == "full" && e.Reason == "capacity_full" && *e.Remaining == 0 ||
		e.State == "available" && e.Reason == "capacity_observed" && *e.Remaining > 0
}

func cloneUpstreamKeyCapacity(e UpstreamKeyCapacity) UpstreamKeyCapacity {
	if e.ObservedAt != nil {
		at := *e.ObservedAt
		e.ObservedAt = &at
	}
	if e.Limit != nil {
		value := *e.Limit
		e.Limit = &value
	}
	if e.InUse != nil {
		value := *e.InUse
		e.InUse = &value
	}
	if e.Remaining != nil {
		value := *e.Remaining
		e.Remaining = &value
	}
	return e
}

// Both routing and read-only analysis use this observation. An optional read
// failure stays unknown; the mandatory final transport admission never changes.
func (s *OpenAIGatewayService) readUpstreamKeyCapacity(ctx context.Context, accounts []Account) map[int64]upstreamKeyCapacityEntry {
	if s == nil {
		return nil
	}
	reader, _ := s.httpUpstream.(UpstreamKeyCapacityReader)
	return readAccountUpstreamKeyCapacity(ctx, reader, accounts)
}

func readAccountUpstreamKeyCapacity(ctx context.Context, reader UpstreamKeyCapacityReader, accounts []Account) map[int64]upstreamKeyCapacityEntry {
	out := make(map[int64]upstreamKeyCapacityEntry, len(accounts))
	if len(accounts) > 1000 {
		return out
	}
	fingerprints := make([]string, 0, len(accounts))
	for i := range accounts {
		a := &accounts[i]
		if a.ID <= 0 {
			continue
		}
		if _, duplicate := out[a.ID]; duplicate {
			return map[int64]upstreamKeyCapacityEntry{}
		}
		fp := upstreamKeyCapacityFingerprint(a)
		out[a.ID] = upstreamKeyCapacityEntry{fingerprint: fp, capacity: UpstreamKeyCapacity{Version: 1, State: "unknown", Reason: "credential_unconfirmed", Source: "unknown"}}
		if fp != "" {
			fingerprints = append(fingerprints, fp)
		}
	}
	if len(fingerprints) == 0 {
		return out
	}
	slices.Sort(fingerprints)
	fingerprints = slices.Compact(fingerprints)
	pools := make(map[string]int, len(fingerprints))
	for i, fp := range fingerprints {
		pools[fp] = i + 1
	}
	var rows map[string]UpstreamKeyCapacity
	readCtx, cancel := context.WithTimeout(ctx, upstreamKeyCapacityReadTimeout)
	defer cancel()
	if reader != nil && readCtx.Err() == nil {
		values, err := reader.ReadUpstreamKeyCapacity(readCtx, fingerprints)
		if err == nil && readCtx.Err() == nil {
			rows = values
		}
	}
	for id, entry := range out {
		if entry.fingerprint == "" {
			continue
		}
		entry.capacity.Reason = "read_unavailable"
		if row, exists := rows[entry.fingerprint]; exists && validUpstreamKeyCapacity(row) {
			entry.capacity = cloneUpstreamKeyCapacity(row)
		}
		entry.capacity.Pool = pools[entry.fingerprint]
		out[id] = entry
	}
	return out
}

func (s *OpenAIGatewayService) priorityUpstreamKeyCapacity(ctx context.Context, accounts []Account) map[int64]UpstreamKeyCapacity {
	var reader UpstreamKeyCapacityReader
	if s != nil {
		reader, _ = s.httpUpstream.(UpstreamKeyCapacityReader)
	}
	return ObserveAccountUpstreamKeyCapacity(ctx, reader, accounts)
}

// ObserveAccountUpstreamKeyCapacity shares the native read-only observation
// with product administration. It neither hydrates accounts nor changes gates.
func ObserveAccountUpstreamKeyCapacity(ctx context.Context, reader UpstreamKeyCapacityReader, accounts []Account) map[int64]UpstreamKeyCapacity {
	rows := readAccountUpstreamKeyCapacity(ctx, reader, accounts)
	out := make(map[int64]UpstreamKeyCapacity, len(rows))
	for id, row := range rows {
		out[id] = row.capacity
	}
	return out
}

func (s *OpenAIGatewayService) withUpstreamKeyCapacity(ctx context.Context, accounts []Account, req OpenAIAccountScheduleRequest) (context.Context, []Account) {
	if s == nil || !upstreamKeyAdmissionRequired(s.cfg) || req.Platform != PlatformOpenAI || !req.UseUpstreamTokenCost || req.RequiredImageCapability != "" || len(accounts) > 1000 {
		return ctx, accounts
	}
	readCtx, cancel := context.WithTimeout(ctx, upstreamKeyCapacityReadTimeout)
	defer cancel()
	owned := slices.Clone(accounts)
	// Candidate lists may omit credentials. Reuse the existing bounded bulk
	// hydration; missing/failed detail reads never mean a different key is full.
	if s.schedulerSnapshot != nil {
		ids := []int64{}
		for i := range owned {
			a := &owned[i]
			if a.IsOpenAIApiKey() && strings.TrimSpace(a.GetCredential("api_key")) == "" {
				ids = append(ids, a.ID)
			}
		}
		if len(ids) > 0 {
			if details, err := s.schedulerSnapshot.GetAccounts(readCtx, ids); err == nil {
				for i := range owned {
					if !owned[i].IsOpenAIApiKey() || strings.TrimSpace(owned[i].GetCredential("api_key")) != "" {
						continue
					}
					if a := details[owned[i].ID]; a != nil && a.ID == owned[i].ID && s.openAIAccountMatchesRequestGroup(ctx, a, req.GroupID) {
						owned[i] = *a
					}
				}
			}
		}
	}
	rows := s.readUpstreamKeyCapacity(readCtx, owned)
	return context.WithValue(ctx, upstreamKeyCapacityContextKey{}, rows), owned
}

func upstreamKeyCapacityVetoReason(ctx context.Context, a *Account) string {
	rows, _ := ctx.Value(upstreamKeyCapacityContextKey{}).(map[int64]upstreamKeyCapacityEntry)
	if a == nil {
		return ""
	}
	row, exists := rows[a.ID]
	if exists && row.capacity.State == "full" && row.fingerprint != "" && row.fingerprint == upstreamKeyCapacityFingerprint(a) {
		return "upstream_key_capacity"
	}
	return ""
}
