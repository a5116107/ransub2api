package service

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Never add account readings: several members may share a wallet.
const (
	KeyProbeBalanceMaxAge      = 2 * time.Hour
	KeyProbeBalanceFreshWindow = time.Hour
	// Divergence is significant when the spread inside the fresh window is
	// both material in absolute terms and large relative to the high reading.
	KeyProbeBalanceDivergenceAbs   = 1.0
	KeyProbeBalanceDivergenceRatio = 0.10
)

// Sanitized last_error tokens for key_probe providers. They are stable
// machine-readable reasons, not upstream text.
const (
	KeyProbeBalanceNoChannel  = "key_probe_no_linked_channel"
	KeyProbeBalanceNoSnapshot = "key_probe_no_fresh_snapshot"
)

// KeyProbeBalanceSample is one member account's usable balance reading.
type KeyProbeBalanceSample struct {
	Source     json.RawMessage // internal membership stamp, never part of public metrics
	Balance    float64
	ReceivedAt time.Time
	FreshUntil *time.Time
	Currency   string
}

// KeyProbeSampleFromSnapshot extracts the usable balance reading from one
// account's stored balance snapshot. Snapshots that failed, are unsupported,
// carry no numeric remaining, or describe an unlimited subscription headroom
// yield no sample: none of them is a wallet balance.
func KeyProbeSampleFromSnapshot(snap *UpstreamBalanceSnapshot) (KeyProbeBalanceSample, bool) {
	if snap == nil || snap.Status != UpstreamBillingProbeStatusOK || snap.ReceivedAt == nil {
		return KeyProbeBalanceSample{}, false
	}
	d := snap.Data
	if d["unlimited"] == true || d["is_valid"] == false || d["source"] == "new_api" || d["mode"] == "quota_limited" {
		return KeyProbeBalanceSample{}, false
	}
	// Modern /usage exposes wallet_balance. A subscription's remaining
	// headroom (even when finite) and a key quota are not wallet funds.
	value, explicit := d["wallet_balance"]
	if !explicit {
		if d["mode"] != nil || d["windows"] != nil || d["quota_limit"] != nil || d["quota_used"] != nil {
			return KeyProbeBalanceSample{}, false
		}
		value = d["remaining"] // legacy balance-only snapshot
	}
	remaining, ok := value.(float64)
	if !ok || math.IsNaN(remaining) || math.IsInf(remaining, 0) {
		return KeyProbeBalanceSample{}, false
	}
	sample := KeyProbeBalanceSample{Balance: remaining, ReceivedAt: *snap.ReceivedAt, FreshUntil: snap.FreshUntil}
	unit, _ := d["unit"].(string)
	currency, ok := upstreamBalanceToken(&unit)
	if !ok || len(currency) > 8 {
		return KeyProbeBalanceSample{}, false
	}
	sample.Currency = strings.ToUpper(currency)
	return sample, true
}

// ValidUntil respects the member's own expiry even when the provider is
// refreshed less frequently than the source account.
func (s KeyProbeBalanceSample) ValidUntil() time.Time {
	until := s.ReceivedAt.Add(KeyProbeBalanceMaxAge)
	if s.FreshUntil != nil && s.FreshUntil.Before(until) {
		return *s.FreshUntil
	}
	return until
}

// DeriveKeyProbeBalance returns one observation, never a sum or a converted
// value. Keep the source with the reading so a rebind invalidates it on read.
func DeriveKeyProbeBalance(samples []KeyProbeBalanceSample, now time.Time) *KeyProbeBalanceSample {
	var latest, low, high *KeyProbeBalanceSample
	for i := range samples {
		s := &samples[i]
		if s.ReceivedAt.After(now) || !now.Before(s.ValidUntil()) {
			continue
		}
		if latest != nil && latest.Currency != s.Currency {
			return nil
		}
		if latest == nil || s.ReceivedAt.After(latest.ReceivedAt) || (s.ReceivedAt.Equal(latest.ReceivedAt) && s.Balance < latest.Balance) {
			latest = s
		}
		if now.Sub(s.ReceivedAt) > KeyProbeBalanceFreshWindow {
			continue
		}
		if low == nil || s.Balance < low.Balance || (s.Balance == low.Balance && s.ReceivedAt.After(low.ReceivedAt)) {
			low = s
		}
		if high == nil || s.Balance > high.Balance {
			high = s
		}
	}
	if low != nil {
		spread := high.Balance - low.Balance
		if spread > KeyProbeBalanceDivergenceAbs && spread > KeyProbeBalanceDivergenceRatio*high.Balance {
			return low
		}
	}
	return latest
}

// KeyProbeBalanceRepository is an optional repository capability, kept off
// MatureProviderRepository so existing implementations and test stubs do not
// grow a method they cannot honor.
type KeyProbeBalanceRepository interface {
	RefreshKeyProbeProviderBalance(context.Context, int64, int64) (*MatureProvider, error)
}

func (s *ChannelService) KeyProbeBalanceRepository() (KeyProbeBalanceRepository, error) {
	if s != nil {
		if r, ok := s.repo.(KeyProbeBalanceRepository); ok {
			return r, nil
		}
	}
	return nil, infraerrors.ServiceUnavailable("PROVIDER_KEY_PROBE_UNAVAILABLE", "Provider key-probe balance unavailable")
}
