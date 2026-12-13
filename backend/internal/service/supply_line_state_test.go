//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

func supplyStateGates(until *time.Time, states ...string) *ProcurementEvaluatedGatesPreview {
	out := &ProcurementEvaluatedGatesPreview{Version: 6, State: "pass", RequiredGates: len(states), ValidUntil: until}
	for i, state := range states {
		out.Gates = append(out.Gates, ProcurementEvaluatedGatePreview{Key: string(rune('a' + i)), State: state})
		if state == "pass" {
			out.PassedGates++
		} else {
			out.State = state
		}
	}
	return out
}

func TestDeriveSupplyStateFiveStates(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	window := 10 * time.Minute
	soon, edge, later := at.Add(5*time.Minute), at.Add(window), at.Add(time.Hour)
	stale := supplyStateGates(&later, "pass", "pass")
	stale.Version = 8
	cases := []struct {
		name  string
		gates *ProcurementEvaluatedGatesPreview
		want  SupplyState
	}{
		{"nil", nil, SupplyStatePending},
		{"no gates", supplyStateGates(nil), SupplyStatePending},
		{"all unknown", supplyStateGates(nil, "unknown", "unknown"), SupplyStatePending},
		{"partial", supplyStateGates(&later, "pass", "unknown"), SupplyStateVerifying},
		{"version mismatch", stale, SupplyStateVerifying},
		{"fail wins over pass", supplyStateGates(&later, "pass", "fail"), SupplyStateDisabled},
		{"fail wins over unknown", supplyStateGates(&later, "unknown", "fail"), SupplyStateDisabled},
		{"expiring soon", supplyStateGates(&soon, "pass", "pass"), SupplyStateObserving},
		{"window edge", supplyStateGates(&edge, "pass"), SupplyStateObserving},
		{"sellable", supplyStateGates(&later, "pass", "pass"), SupplyStateSellable},
		{"no deadline is unconfirmed", supplyStateGates(nil, "pass"), SupplyStateVerifying},
		{"expired pass", supplyStateGates(&at, "pass"), SupplyStateVerifying},
		{"expired failure", supplyStateGates(&at, "fail"), SupplyStateVerifying},
	}
	for _, tc := range cases {
		if got := DeriveSupplyState(tc.gates, 6, at, window); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestDeriveSupplyStateRejectsIncompleteSummary(t *testing.T) {
	at := time.Now()
	later := at.Add(time.Minute)
	for _, corrupt := range []func(*ProcurementEvaluatedGatesPreview){
		func(g *ProcurementEvaluatedGatesPreview) { g.RequiredGates++ },
		func(g *ProcurementEvaluatedGatesPreview) { g.PassedGates-- },
		func(g *ProcurementEvaluatedGatesPreview) { g.State = "unknown" },
		func(g *ProcurementEvaluatedGatesPreview) { g.Gates[1].Key = g.Gates[0].Key },
	} {
		g := supplyStateGates(&later, "pass", "pass")
		corrupt(g)
		if got := DeriveSupplyState(g, 6, at, SupplyObservingWindow); got != SupplyStateVerifying {
			t.Errorf("incomplete summary became %s", got)
		}
	}
}

func TestProcurementEvaluatedGatesVersion(t *testing.T) {
	cases := []struct {
		name   string
		policy *ProcurementPolicy
		want   int
	}{
		{"nil", nil, 6},
		{"default", &ProcurementPolicy{}, 6},
		{"fingerprint", &ProcurementPolicy{ModelBehavior: "answer_fingerprint"}, 8},
		{"cache", &ProcurementPolicy{Cache: &domain.ProcurementCacheRequirement{Mode: "current_probe"}}, 10},
		{"both", &ProcurementPolicy{ModelBehavior: "answer_fingerprint", Cache: &domain.ProcurementCacheRequirement{Mode: "current_probe"}}, 12},
	}
	for _, tc := range cases {
		if got := ProcurementEvaluatedGatesVersion(tc.policy); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}
