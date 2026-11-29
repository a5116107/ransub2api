package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const priceReferenceFixture = `{"version":1,"currency":"USD","unit":"per_1m_tokens_before_group_rate","components":{"input":"2.000","output":"10","cache_read":"0","cache_write":"2.5"}}`

func TestBillingPriceReferenceCanonicalExactAndInvalid(t *testing.T) {
	valid := decodeUpstreamBillingPriceReference(gjson.Parse(priceReferenceFixture))
	require.Equal(t, 1, valid.Version)
	require.Equal(t, "2", valid.Components["input"])
	require.Equal(t, "0", valid.Components["cache_read"])
	for _, raw := range []string{
		`null`, `[]`, `{}`, strings.Replace(priceReferenceFixture, `"version":1`, `"version":2`, 1),
		strings.Replace(priceReferenceFixture, `"USD"`, `"EUR"`, 1),
		strings.Replace(priceReferenceFixture, `per_1m_tokens_before_group_rate`, `per_token`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":2`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":null`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":"-1"`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":"2e0"`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":"01"`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":" 2"`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":"1000000000"`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":"0.0000000000001"`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"input":"2","input":"3"`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"Input":"2"`, 1),
		strings.Replace(priceReferenceFixture, `"input":"2.000"`, `"api_key":"private"`, 1),
		strings.Replace(priceReferenceFixture, `"currency":"USD"`, `"currency":"USD","currency":"EUR"`, 1),
		strings.Replace(priceReferenceFixture, `"version":1`, `"version":1,"matched":true`, 1),
	} {
		t.Run(raw, func(t *testing.T) {
			ref := decodeUpstreamBillingPriceReference(gjson.Parse(raw))
			require.NotNil(t, ref)
			require.Zero(t, ref.Version)
			encoded, err := json.Marshal(ref)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "private")
			require.Zero(t, decodeUpstreamBillingPriceReference(gjson.ParseBytes(encoded)).Version, "invalid is not converted into absence or valid on persistence")
		})
	}
	for _, tc := range []struct {
		declared string
		catalog  float64
		equal    bool
	}{
		{"2", .000002, true}, {"2.5", .0000025, true}, {"0", 0, true}, {"2.000000000001", .000002, false}, {"0", .000000000000000000000001, false},
	} {
		price, equal := upstreamPriceReferenceMatchesDecimal(tc.declared, tc.catalog)
		require.NotEmpty(t, price)
		require.Equal(t, tc.equal, equal, "%s against %s", tc.declared, price)
		if tc.catalog > 0 {
			require.NotEqual(t, "0", price)
		}
	}
}

func TestBillingPriceReferenceSharesScopeReplayAndNeverChangesApplicability(t *testing.T) {
	at := time.Now().UTC().Add(-time.Minute)
	entry := billingApplicabilityEntry("responses_http", "priority", true)
	entry["price_reference"] = json.RawMessage(priceReferenceFixture)
	declaration := billingApplicabilityFixture(at, entry)
	data := map[string]any{"observed_at": at.Format(time.RFC3339Nano), upstreamBillingApplicabilityKey: declaration}
	parsed, present := upstreamBillingApplicabilityFromData(data)
	require.True(t, present)
	require.NotNil(t, parsed)
	require.Equal(t, "2", parsed.Entries[0].PriceReference.Components["input"])
	response, err := parseUpstreamBillingProbeResponse(billingApplicabilityBody(t, at, declaration))
	require.NoError(t, err)
	collected, _ := upstreamBillingApplicabilityFromData(response)
	require.NotNil(t, collected)
	require.Equal(t, "2", collected.Entries[0].PriceReference.Components["input"], "the real Sub2API response parser retains only the normalized reference")
	scope := &AvailabilityRequestScope{Model: "gpt-fixture", Protocol: "responses_http", ServiceTier: "priority", ReasoningEffort: "unspecified", Capability: "text"}
	require.Equal(t, "covered", parsed.verdict(scope, at.Add(time.Second)))
	changed := billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "priority", true))
	changed["entries"].([]map[string]any)[0]["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"2.000"`, `"3"`, 1))
	require.True(t, upstreamBillingApplicabilityReplay(data, map[string]any{"observed_at": at.Format(time.RFC3339Nano), upstreamBillingApplicabilityKey: changed}))
	delete(changed["entries"].([]map[string]any)[0], "price_reference")
	require.True(t, upstreamBillingApplicabilityReplay(data, map[string]any{"observed_at": at.Format(time.RFC3339Nano), upstreamBillingApplicabilityKey: changed}), "same-time annotation withdrawal cannot erase evidence")
	entry["price_reference"] = nil
	parsed, _ = upstreamBillingApplicabilityFromData(data)
	require.NotNil(t, parsed)
	require.Zero(t, parsed.Entries[0].PriceReference.Version)
	require.Equal(t, "covered", parsed.verdict(scope, at.Add(time.Second)), "a malformed read-only price annotation does not rewrite the original scope contract")
}
