package service

import (
	"slices"
	"strings"
)

// SupplyLine is a read-only projection: products of one vendor (platform)
// sharing one procurement rate interval [MinRate, MaxRate). It is derived from
// existing group procurement policies and owns no storage or identifier.
type SupplyLine struct {
	Platform       string
	MinRate        *string
	MaxRate        *string
	Unbounded      bool    // no policy, or neither bound set
	Invalid        bool    // policy failed validation; never admits a rate
	ProductIDs     []int64 // sorted
	SourceGroupIDs []int64 // sorted, deduplicated union of approved sources
	NoSources      bool
	policy         *ProcurementPolicy
}

// ContainsRate reuses the authoritative half-open interval check.
func (l *SupplyLine) ContainsRate(rate float64) (bool, error) {
	if l == nil || l.Invalid {
		return false, ErrProcurementPolicyInvalid
	}
	if l.Unbounded {
		return (*ProcurementPolicy)(nil).ContainsRate(rate)
	}
	return l.policy.ContainsRate(rate)
}

// DeriveSupplyLines groups products by platform and canonical rate interval.
// It is pure: no reads, no writes, inputs are not mutated.
func DeriveSupplyLines(groups []Group) []SupplyLine {
	index := map[string]int{}
	var lines []SupplyLine
	for i := range groups {
		g := &groups[i]
		line := SupplyLine{Platform: g.Platform}
		var sources []int64
		if p := g.ProcurementPolicy; p != nil {
			if p.Validate() != nil {
				line.Invalid = true
			} else {
				canonical := p.WithRevision(p.Revision)
				line.MinRate, line.MaxRate = canonical.MinRate, canonical.MaxRate
				line.policy = &ProcurementPolicy{Version: 1, Revision: 1, MinRate: canonical.MinRate, MaxRate: canonical.MaxRate}
				sources = canonical.SourceGroupIDs
			}
		}
		line.Unbounded = !line.Invalid && line.MinRate == nil && line.MaxRate == nil
		key := supplyLineKey(&line)
		pos, ok := index[key]
		if !ok {
			pos = len(lines)
			index[key] = pos
			lines = append(lines, line)
		}
		lines[pos].ProductIDs = append(lines[pos].ProductIDs, g.ID)
		lines[pos].SourceGroupIDs = append(lines[pos].SourceGroupIDs, sources...)
	}
	for i := range lines {
		slices.Sort(lines[i].ProductIDs)
		slices.Sort(lines[i].SourceGroupIDs)
		lines[i].SourceGroupIDs = slices.Compact(lines[i].SourceGroupIDs)
		lines[i].NoSources = len(lines[i].SourceGroupIDs) == 0
	}
	return lines
}

func supplyLineKey(l *SupplyLine) string {
	bound := func(v *string) string {
		if v == nil {
			return "-"
		}
		return *v
	}
	state := "bounded"
	if l.Invalid {
		state = "invalid"
	} else if l.Unbounded {
		state = "unbounded"
	}
	return strings.Join([]string{l.Platform, state, bound(l.MinRate), bound(l.MaxRate)}, "|")
}
