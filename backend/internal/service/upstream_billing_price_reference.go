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
	Version    int               `json:"version"`
	Currency   string            `json:"currency"`
	Unit       string            `json:"unit"`
	Components map[string]string `json:"components"`
}

var upstreamPriceDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})(\.[0-9]{1,12})?$`)

func decodeUpstreamBillingPriceReference(value gjson.Result) *upstreamBillingPriceReference {
	// A non-nil invalid marker survives the original JSON snapshot round trip;
	// malformed declarations must not become indistinguishable from absence.
	invalid := &upstreamBillingPriceReference{}
	fields, valid := availabilityJSONObject(value)
	if !valid || len(fields) != 4 || fields["version"].Type != gjson.Number || fields["version"].Raw != "1" ||
		fields["currency"].Type != gjson.String || fields["currency"].String() != "USD" ||
		fields["unit"].Type != gjson.String || fields["unit"].String() != "per_1m_tokens_before_group_rate" {
		return invalid
	}
	components, valid := availabilityJSONObject(fields["components"])
	if !valid || len(components) > 4 {
		return invalid
	}
	out := &upstreamBillingPriceReference{Version: 1, Currency: "USD", Unit: "per_1m_tokens_before_group_rate", Components: map[string]string{}}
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

func upstreamPriceReferenceMatchesDecimal(reference string, catalog float64) (string, bool) {
	// Convert the native catalog's decimal spelling before scaling, avoiding
	// a float64 multiplication that can turn 2.5 into 2.4999999999999996.
	spelling := strconv.FormatFloat(catalog, 'f', -1, 64)
	price, ok := new(big.Rat).SetString(spelling)
	if !ok || price.Sign() < 0 {
		return "", false
	}
	price.Mul(price, big.NewRat(1_000_000, 1))
	places := 0
	if dot := strings.IndexByte(spelling, '.'); dot >= 0 {
		places = max(0, len(spelling)-dot-1-6)
	}
	declared, ok := new(big.Rat).SetString(reference)
	return price.FloatString(places), ok && price.Cmp(declared) == 0
}
