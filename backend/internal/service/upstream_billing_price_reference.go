package service

import (
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// An optional read-only annotation on the original applicability declaration.
// It neither changes group-rate applicability nor grants product admission.
type upstreamBillingPriceReference struct {
	Version    int                           `json:"version"`
	Currency   string                        `json:"currency"`
	Unit       string                        `json:"unit"`
	Components map[string]string             `json:"components"`
	Coverage   *upstreamBillingPriceCoverage `json:"coverage,omitempty"`
}

// Version 2 explicitly caps every text context and cache lifetime. It is a
// supplier promise, not proof of a bill or permission for another request scope.
type upstreamBillingPriceCoverage struct {
	Context        string `json:"context"`
	CacheRetention string `json:"cache_retention"`
	ExtraFees      string `json:"extra_fees"`
}

var upstreamPriceDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})(\.[0-9]{1,12})?$`)

func decodeUpstreamBillingPriceReference(value gjson.Result) *upstreamBillingPriceReference {
	// A non-nil invalid marker survives the original JSON snapshot round trip;
	// malformed declarations must not become indistinguishable from absence.
	invalid := &upstreamBillingPriceReference{}
	fields, valid := availabilityJSONObject(value)
	if !valid || fields["version"].Type != gjson.Number || fields["currency"].Type != gjson.String || fields["currency"].String() != "USD" || fields["unit"].Type != gjson.String {
		return invalid
	}
	out := &upstreamBillingPriceReference{Currency: "USD", Unit: fields["unit"].String(), Components: map[string]string{}}
	switch fields["version"].Raw {
	case "1":
		if len(fields) != 4 || out.Unit != "per_1m_tokens_before_group_rate" {
			return invalid
		}
		out.Version = 1
	case "2":
		coverage, ok := availabilityJSONObject(fields["coverage"])
		if len(fields) != 5 || out.Unit != "per_1m_tokens_upper_bound_before_group_rate" || !ok || len(coverage) != 3 ||
			coverage["context"].Type != gjson.String || coverage["context"].String() != "all" ||
			coverage["cache_retention"].Type != gjson.String || coverage["cache_retention"].String() != "all" ||
			coverage["extra_fees"].Type != gjson.String || coverage["extra_fees"].String() != "none" {
			return invalid
		}
		out.Version, out.Coverage = 2, &upstreamBillingPriceCoverage{Context: "all", CacheRetention: "all", ExtraFees: "none"}
	default:
		return invalid
	}
	components, valid := availabilityJSONObject(fields["components"])
	if !valid || len(components) > 4 || out.Version == 2 && len(components) != 4 {
		return invalid
	}
	for code, amount := range components {
		switch code {
		case "input", "output", "cache_read", "cache_write":
		default:
			return invalid
		}
		if amount.Type != gjson.String || !upstreamPriceDecimal.MatchString(amount.String()) {
			return invalid
		}
		text := amount.String()
		if strings.Contains(text, ".") {
			text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
		}
		out.Components[code] = text
	}
	return out
}

func upstreamPriceReferenceCompareDecimal(reference string, catalog float64) (string, int, bool) {
	// Convert the native catalog's decimal spelling before scaling, avoiding
	// a float64 multiplication that can turn 2.5 into 2.4999999999999996.
	spelling := strconv.FormatFloat(catalog, 'f', -1, 64)
	price, ok := new(big.Rat).SetString(spelling)
	if !ok || price.Sign() < 0 {
		return "", 0, false
	}
	price.Mul(price, big.NewRat(1_000_000, 1))
	places := 0
	if dot := strings.IndexByte(spelling, '.'); dot >= 0 {
		places = max(0, len(spelling)-dot-1-6)
	}
	declared, ok := new(big.Rat).SetString(reference)
	if !ok {
		return price.FloatString(places), 0, false
	}
	return price.FloatString(places), price.Cmp(declared), true
}
