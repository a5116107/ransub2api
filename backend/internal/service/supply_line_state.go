package service

import "time"

// SupplyState is the operator-facing conclusion derived from existing
// evaluated gates. It is a read-only view, never a separate state machine.
type SupplyState string

const (
	SupplyStatePending   SupplyState = "pending"
	SupplyStateVerifying SupplyState = "verifying"
	SupplyStateSellable  SupplyState = "sellable"
	SupplyStateObserving SupplyState = "observing"
	SupplyStateDisabled  SupplyState = "disabled"
)

// ProcurementEvaluatedGatesVersion is the gate summary version a product
// policy requires; membership review and the supply overview share it.
func ProcurementEvaluatedGatesVersion(policy *ProcurementPolicy) int {
	version := 6
	if policy != nil && policy.ModelBehavior == "answer_fingerprint" {
		version = 8
	}
	if policy != nil && policy.Cache != nil && policy.Cache.Mode == "current_probe" {
		version += 4
	}
	return version
}

// DeriveSupplyState maps AssessEvidence output to one of five states.
// Any failed gate disables; evidence evaluated under another gate version is
// still verifying; all-passed evidence expiring within window is observed;
// otherwise partial evidence is verifying and none is pending.
func DeriveSupplyState(gates *ProcurementEvaluatedGatesPreview, wantVersion int, at time.Time, window time.Duration) SupplyState {
	if gates == nil || gates.RequiredGates == 0 && len(gates.Gates) == 0 {
		return SupplyStatePending
	}
	if gates.Version != wantVersion || gates.RequiredGates != len(gates.Gates) || gates.RequiredGates <= 0 {
		return SupplyStateVerifying
	}
	passed := 0
	seen := make(map[string]bool, len(gates.Gates))
	for _, gate := range gates.Gates {
		if gate.Key == "" || seen[gate.Key] {
			return SupplyStateVerifying
		}
		seen[gate.Key] = true
		switch gate.State {
		case "fail":
			if gates.ValidUntil == nil || !gates.ValidUntil.After(at) {
				return SupplyStateVerifying
			}
			return SupplyStateDisabled
		case "pass":
			passed++
		}
	}
	switch {
	case passed == 0:
		return SupplyStatePending
	case passed < len(gates.Gates), gates.PassedGates != passed, gates.State != "pass":
		return SupplyStateVerifying
	case gates.ValidUntil == nil || !gates.ValidUntil.After(at):
		return SupplyStateVerifying
	case window > 0 && !gates.ValidUntil.After(at.Add(window)):
		return SupplyStateObserving
	default:
		return SupplyStateSellable
	}
}
