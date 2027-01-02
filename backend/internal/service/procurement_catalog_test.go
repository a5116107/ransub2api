package service

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

const catalogCommandFixture = `{"version":1,"revision":0,"buckets":[{"code":"b1","name":"First","min_rate":"0.2","max_rate":"0.5"},{"code":"b2","name":"Second","min_rate":"0.5","max_rate":"0.6"}]}`

func TestProcurementProfitDraftCommand(t *testing.T) {
	raw := `{"requests":[{"account_id":7,"public_model":"fixture","scope":{"version":2,"protocol":"responses_http","model":"fixture","stream":false,"service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text"}}],"product_group_id":42,"evaluate_candidate":true,"policy_draft":{"version":1,"revision":3,"min_rate":null,"max_rate":null},"profit_draft":{"version":1,"platform":"openai","rate_multiplier":0.15,"profit_control_enabled":true,"profit_min_margin":0.1,"profit_safety_buffer":0.05}}`
	_, err := ParseProcurementPreviewCommand([]byte(raw))
	require.NoError(t, err, "a complete unsaved profit configuration must use the original preview")
	for _, invalid := range []string{
		strings.Replace(raw, `"profit_draft":{`, `"profit_draft":null,"extra":{`, 1),
		strings.Replace(raw, `"profit_draft":{`, `"profit_draft":{"version":1,`, 1),
		strings.Replace(raw, `"profit_draft":{"version":1`, `"profit_draft":{"version":2`, 1),
		strings.Replace(raw, `"platform":"openai"`, `"platform":"unknown"`, 1),
		strings.Replace(raw, `"rate_multiplier":0.15`, `"rate_multiplier":null`, 1),
		strings.Replace(raw, `"rate_multiplier":0.15`, `"rate_multiplier":0`, 1),
		strings.Replace(raw, `"profit_control_enabled":true`, `"profit_control_enabled":"true"`, 1),
		strings.Replace(raw, `,"profit_safety_buffer":0.05`, ``, 1),
		strings.Replace(raw, `"profit_min_margin":0.1`, `"profit_min_margin":0.99`, 1),
		strings.Replace(raw, `,"policy_draft":{"version":1,"revision":3,"min_rate":null,"max_rate":null}`, ``, 1),
		strings.Replace(raw, `"evaluate_candidate":true`, `"evaluate_candidate":false`, 1),
	} {
		_, err := ParseProcurementPreviewCommand([]byte(invalid))
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid)
	}
}

func TestProcurementProfitDraftNativeNormalization(t *testing.T) {
	for _, rate := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		require.Error(t, ValidateGroupRateMultiplier(rate))
		_, err := (&ProcurementProfitDraft{Version: 1, Platform: "openai", RateMultiplier: rate}).Prepared()
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid)
	}
	for _, platform := range []string{"openai", "anthropic", "gemini", "grok", "antigravity"} {
		draft := &ProcurementProfitDraft{Version: 1, Platform: platform, RateMultiplier: .15, ProfitMinMargin: -1, ProfitSafetyBuffer: 2}
		prepared, err := draft.Prepared()
		require.NoError(t, err)
		require.Zero(t, prepared.ProfitMinMargin)
		require.Zero(t, prepared.ProfitSafetyBuffer)
		require.EqualValues(t, -1, draft.ProfitMinMargin)
		draft.ProfitControlEnabled = true
		_, err = draft.Prepared()
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid)
	}
}

func TestProcurementPolicyDraftCommand(t *testing.T) {
	raw := `{"requests":[{"account_id":7,"public_model":"fixture","scope":{"version":2,"protocol":"responses_http","model":"fixture","stream":false,"service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text"}}],"product_group_id":42,"evaluate_candidate":true,"policy_draft":{"version":7,"revision":3,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"current_answer","availability":"current_state","source_group_ids":[11],"evidence_template":{"version":1,"code":"answer_availability"}}}`
	command, err := ParseProcurementPreviewCommand([]byte(raw))
	require.NoError(t, err, "an explicit complete policy draft must be previewed before it is saved")
	require.NotNil(t, command.PolicyDraft)
	require.EqualValues(t, 3, command.PolicyDraft.Revision)
	for _, malformed := range []string{
		strings.Replace(raw, `,"product_group_id":42`, ``, 1),
		strings.Replace(raw, `"evaluate_candidate":true`, `"evaluate_candidate":false`, 1),
		strings.Replace(raw, `"policy_draft":{`, `"policy_draft":null,"extra":{`, 1),
		strings.Replace(raw, `"version":7`, `"version":8`, 1),
		strings.Replace(raw, `"quality":"current_answer"`, `"quality":"not_required"`, 1),
		strings.Replace(raw, `"revision":3`, `"revision":null`, 1),
		strings.Replace(raw, `"policy_draft":{`, `"policy_draft":{"version":7,`, 1),
		strings.Replace(raw, `"policy_draft":{`, `"policy_draft":{},"policy_draft":{`, 1),
		strings.Replace(raw, `"policy_draft":{`, `"policy_draft":{`+strings.Repeat(" ", 32768), 1),
	} {
		_, err := ParseProcurementPreviewCommand([]byte(malformed))
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid)
	}
	current := command.PolicyDraft.Clone()
	current.Version, current.EvidenceTemplate, current.Quality, current.Availability = 6, nil, "not_required", "not_required"
	draft, err := json.Marshal(command.PolicyDraft)
	require.NoError(t, err)
	prepared, expected, err := PrepareProcurementPolicyUpdate(draft, current)
	require.NoError(t, err)
	require.EqualValues(t, 3, *expected)
	require.EqualValues(t, 4, prepared.Revision)
	require.EqualValues(t, 3, command.PolicyDraft.Revision)
	require.Equal(t, "not_required", current.Quality)
	_, _, err = PrepareProcurementPolicyUpdate(draft, current.WithRevision(4))
	require.ErrorIs(t, err, ErrProcurementPolicyConflict)
}

func TestProcurementEvaluatedGatesExplainsAllBlockers(t *testing.T) {
	at := time.Date(2031, 1, 6, 12, 0, 0, 0, time.UTC)
	priceUntil, qualityUntil, availabilityUntil := at.Add(2*time.Second), at.Add(time.Minute), at.Add(2*time.Minute)
	policy := &ProcurementPolicy{Quality: "current_answer", Availability: "current_state"}
	quality := &QualityScopeEvidence{Version: 1, Status: "unknown", Reason: "evidence_missing", EvaluatedAt: at}
	availability := &AvailabilityScopeEvidence{Version: 1, Status: "fail", Reason: "availability_not_confirmed", EvaluatedAt: at, ValidUntil: &availabilityUntil, RuleCount: 1}
	p := &ProcurementProductPreview{State: "blocked", PriceClass: ProfitPreviewClassRejectedThreshold, PriceValidUntil: &priceUntil,
		AccountControls: procurementAccountControlsAt(&Account{ID: 1, Status: StatusActive, Schedulable: false}, 1, at)}
	p.AssessEvidence(policy, quality, availability, nil, at)
	raw, err := json.Marshal(p.EvaluatedGates)
	require.NoError(t, err)
	var contract struct {
		Version int `json:"version"`
		Gates   []struct {
			Key        string     `json:"key"`
			State      string     `json:"state"`
			Reason     string     `json:"reason"`
			ValidUntil *time.Time `json:"valid_until"`
		} `json:"gates"`
	}
	require.NoError(t, json.Unmarshal(raw, &contract))
	require.Len(t, contract.Gates, 4, "every configured blocker must be explained, not just the first failure")
	require.Equal(t, 4, contract.Version)
	for i, expected := range []struct {
		key, state, reason string
		until              *time.Time
	}{
		{"price", "fail", "price_constraints_failed", &priceUntil},
		{"account_controls", "fail", "account_controls_failed", p.AccountControls.ValidUntil},
		{"answer_quality", "unknown", "answer_quality_unavailable", nil},
		{"availability", "fail", "availability_failed", &availabilityUntil},
	} {
		require.Equal(t, expected.key, contract.Gates[i].Key)
		require.Equal(t, expected.state, contract.Gates[i].State)
		require.Equal(t, expected.reason, contract.Gates[i].Reason)
		require.Equal(t, expected.until, contract.Gates[i].ValidUntil)
	}
	require.Equal(t, "fail", p.EvaluatedGates.State)
	require.Equal(t, "price_constraints_failed", p.EvaluatedGates.Reason)
	require.Zero(t, p.EvaluatedGates.PassedGates)
	require.Equal(t, 4, p.EvaluatedGates.RequiredGates)
	require.Equal(t, priceUntil, *p.EvaluatedGates.ValidUntil)
	*p.EvaluatedGates.ValidUntil = at.Add(time.Hour)
	require.Equal(t, at.Add(2*time.Second), priceUntil, "summary must not mutate the original price deadline")
	*contract.Gates[3].ValidUntil = at.Add(time.Hour)
	require.Equal(t, at.Add(2*time.Minute), *availability.ValidUntil)

	// A new read replaces the whole decision, including every previous blocker.
	p.State, p.PriceClass = "constraints_passed", ProfitPreviewClassAdmitted
	p.AccountControls = procurementAccountControlsAt(&Account{ID: 1, Status: StatusActive, Schedulable: true}, 1, at)
	quality.Status, quality.Reason, quality.ValidUntil = "pass", "all_rules_passed", &qualityUntil
	quality.RuleCount, quality.ConfirmedRules, quality.Samples, quality.ValidSamples = 1, 1, 1, 1
	availability.Status, availability.Reason, availability.ConfirmedRules = "pass", "all_rules_passed", 1
	p.AssessEvidence(policy, quality, availability, nil, at)
	require.Equal(t, "pass", p.EvaluatedGates.State)
	require.Equal(t, 4, p.EvaluatedGates.PassedGates)
}

func TestProcurementEvaluatedGatesIntersection(t *testing.T) {
	at := time.Now().UTC()
	qualityUntil, availabilityUntil := at.Add(time.Minute), at.Add(2*time.Minute)
	for _, tc := range []struct {
		name, price, quality, availability, state, reason string
		passed, required                                  int
	}{
		{"all passed", "constraints_passed", "pass", "pass", "pass", "all_evaluated_gates_passed", 3, 3},
		{"price only", "constraints_passed", "not_required", "not_required", "pass", "all_evaluated_gates_passed", 1, 1},
		{"quality unknown", "constraints_passed", "unknown", "pass", "unknown", "answer_quality_unavailable", 2, 3},
		{"quality failed", "constraints_passed", "fail", "pass", "fail", "answer_quality_failed", 2, 3},
		{"availability unknown", "constraints_passed", "pass", "unknown", "unknown", "availability_unavailable", 2, 3},
		{"availability failed", "constraints_passed", "pass", "fail", "fail", "availability_failed", 2, 3},
		{"failure beats unknown", "constraints_passed", "unknown", "fail", "fail", "availability_failed", 1, 3},
		{"price blocked", "blocked", "pass", "pass", "fail", "price_constraints_failed", 2, 3},
		{"price disabled", "disabled", "not_required", "not_required", "unknown", "price_constraints_unavailable", 0, 1},
		{"not associated", "not_associated", "pass", "unknown", "fail", "price_constraints_failed", 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := &ProcurementPolicy{Quality: "current_answer", Availability: "current_state"}
			if tc.quality == "not_required" {
				policy.Quality = "not_required"
			}
			if tc.availability == "not_required" {
				policy.Availability = "not_required"
			}
			quality := &QualityScopeEvidence{Version: 1, Status: tc.quality, Reason: "all_rules_passed", EvaluatedAt: at, ValidUntil: &qualityUntil, RuleCount: 1, ConfirmedRules: 1, Samples: 1, ValidSamples: 1}
			availability := &AvailabilityScopeEvidence{Version: 1, Status: tc.availability, Reason: "all_rules_passed", EvaluatedAt: at, ValidUntil: &availabilityUntil, RuleCount: 1, ConfirmedRules: 1}
			projection := &ProcurementProductPreview{State: tc.price, PriceClass: ProfitPreviewClassRejectedThreshold, PriceValidUntil: probeTimePtr(at.Add(ProcurementPreviewTTL)),
				AccountControls: procurementAccountControlsAt(&Account{ID: 1, Status: StatusActive, Schedulable: true}, 1, at)}
			projection.AssessEvidence(policy, quality, availability, nil, at)
			require.Equal(t, 4, projection.EvaluatedGates.Version)
			require.Len(t, projection.EvaluatedGates.Gates, tc.required+1)
			require.Equal(t, "price", projection.EvaluatedGates.Gates[0].Key)
			require.Equal(t, "account_controls", projection.EvaluatedGates.Gates[1].Key)
			if policy.Quality == "current_answer" {
				require.Equal(t, "answer_quality", projection.EvaluatedGates.Gates[2].Key)
			}
			if policy.Availability == "current_state" {
				require.Equal(t, "availability", projection.EvaluatedGates.Gates[len(projection.EvaluatedGates.Gates)-1].Key)
			}
			require.Equal(t, tc.state, projection.EvaluatedGates.State)
			require.Equal(t, tc.reason, projection.EvaluatedGates.Reason)
			require.Equal(t, tc.passed+1, projection.EvaluatedGates.PassedGates)
			require.Equal(t, tc.required+1, projection.EvaluatedGates.RequiredGates)
			require.Equal(t, at, projection.EvaluatedGates.EvaluatedAt)
			require.Equal(t, at.Add(ProcurementPreviewTTL), *projection.EvaluatedGates.ValidUntil)
		})
	}
}

func TestProcurementEvaluatedGatesExpiryAndNoCertification(t *testing.T) {
	at := time.Now().UTC()
	until := at.Add(time.Second)
	policy := &ProcurementPolicy{Quality: "current_answer"}
	quality := &QualityScopeEvidence{Version: 1, Status: "pass", Reason: "all_rules_passed", EvaluatedAt: at, ValidUntil: &until, RuleCount: 1, ConfirmedRules: 1, Samples: 1, ValidSamples: 1}
	p := &ProcurementProductPreview{State: "constraints_passed", PriceValidUntil: probeTimePtr(at.Add(ProcurementPreviewTTL))}
	p.AccountControls = procurementAccountControlsAt(&Account{ID: 1, Status: StatusActive, Schedulable: true}, 1, at)
	p.AssessEvidence(policy, quality, nil, nil, at)
	require.Equal(t, "pass", p.EvaluatedGates.State)
	*p.EvaluatedGates.ValidUntil = until.Add(time.Hour)
	require.Equal(t, at.Add(time.Second), *quality.ValidUntil, "projection must not extend source evidence")
	require.Equal(t, at.Add(time.Second), *p.EvaluatedGates.Gates[2].ValidUntil, "aggregate cannot mutate a gate deadline")
	*p.EvaluatedGates.Gates[2].ValidUntil = until.Add(2 * time.Hour)
	require.Equal(t, at.Add(time.Second), *quality.ValidUntil, "gate explanation cannot mutate source evidence")
	p.AccountControls = procurementAccountControlsAt(&Account{ID: 1, Status: StatusActive, Schedulable: true}, 1, until)
	p.PriceValidUntil = probeTimePtr(until.Add(ProcurementPreviewTTL))
	p.AssessEvidence(policy, quality, nil, nil, until)
	require.Equal(t, "unknown", p.EvaluatedGates.State)
	require.Equal(t, "answer_quality_unavailable", p.EvaluatedGates.Reason)
	require.Nil(t, p.EvaluatedGates.Gates[2].ValidUntil, "expired evidence must not give an unknown gate a new deadline")
	require.Equal(t, until.Add(ProcurementPreviewTTL), *p.EvaluatedGates.ValidUntil)
	p.AccountControls = procurementAccountControlsAt(&Account{ID: 1, Status: StatusActive, Schedulable: true}, 1, at)
	p.PriceValidUntil = probeTimePtr(at.Add(ProcurementPreviewTTL))
	p.AssessEvidence(policy, nil, nil, nil, at)
	require.Equal(t, "unknown", p.EvaluatedGates.State)
	for _, priceClass := range []string{ProfitPreviewClassUnknownCatalog, ProfitPreviewClassUnknownProcurement, ProfitPreviewClassRejectedUpstreamRate, ProfitPreviewClassRejectedInvalidRate, "future_class"} {
		p.State, p.PriceClass = "blocked", priceClass
		p.AssessEvidence(nil, nil, nil, nil, at)
		require.Equal(t, "unknown", p.EvaluatedGates.State, priceClass)
		require.Equal(t, "price_constraints_unavailable", p.EvaluatedGates.Reason)
	}
	var absent *ProcurementProductPreview
	absent.AssessEvidence(policy, quality, nil, nil, at)
}

func TestProcurementCatalogStrictCommand(t *testing.T) {
	c, err := ParseProcurementCatalogCommand([]byte(catalogCommandFixture))
	require.NoError(t, err)
	require.Len(t, c.Buckets, 2)
	for _, raw := range []string{
		`null`, `{}`, `[]`, strings.Replace(catalogCommandFixture, `"revision":0`, `"revision":null`, 1),
		strings.Replace(catalogCommandFixture, `"revision":0`, `"Revision":0`, 1),
		strings.Replace(catalogCommandFixture, `"revision":0`, `"revision":0,"revision":1`, 1),
		strings.Replace(catalogCommandFixture, `"revision":0`, `"revision":0,"revision":0`, 1),
		strings.Replace(catalogCommandFixture, `"code":"b1"`, `"code":"b1","code":"b2"`, 1),
		strings.Replace(catalogCommandFixture, `"code":"b1"`, `"code":"b1","code":"b1"`, 1),
		strings.Replace(catalogCommandFixture, `"min_rate":"0.2",`, ``, 1),
		strings.Replace(catalogCommandFixture, `"max_rate":"0.5"`, `"max_rate":"0.5","credential":"private"`, 1),
		`{"version":1,"revision":0,"buckets":null}`,
		catalogCommandFixture + ` {}`,
	} {
		_, err := ParseProcurementCatalogCommand([]byte(raw))
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid, raw)
	}
}

func TestProcurementCatalogPreviewScopeAndPriceAuthority(t *testing.T) {
	at := time.Now().UTC().Add(-time.Minute)
	catalog, err := ParseProcurementCatalogCommand([]byte(catalogCommandFixture))
	require.NoError(t, err)
	catalog = catalog.WithRevision(1)
	request := ProfitPreviewRequestScope{AccountID: 1, PublicModel: "gpt-fixture", Scope: AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "gpt-fixture", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}
	for _, tc := range []struct {
		name        string
		mutate      func(*Account, *ProfitPreviewRequestScope)
		state, code string
	}{
		{"covered", func(*Account, *ProfitPreviewRequestScope) {}, "classified", "b1"},
		{"price rise", func(a *Account, _ *ProfitPreviewRequestScope) { v := .5; a.RateMultiplier = &v }, "classified", "b2"},
		{"gap", func(a *Account, _ *ProfitPreviewRequestScope) { v := .6; a.RateMultiplier = &v }, "unclassified", ""},
		{"wrong model", func(_ *Account, r *ProfitPreviewRequestScope) { r.Scope.Model = "other" }, "scope_unconfirmed", ""},
		{"unsupported public", func(_ *Account, r *ProfitPreviewRequestScope) { r.PublicModel = "other" }, "scope_unconfirmed", ""},
		{"priority", func(_ *Account, r *ProfitPreviewRequestScope) { r.Scope.ServiceTier = "priority" }, "scope_unconfirmed", ""},
		{"unknown scope", func(_ *Account, r *ProfitPreviewRequestScope) { r.Scope.Version = 99 }, "scope_unconfirmed", ""},
		{"manual no declaration", func(a *Account, _ *ProfitPreviewRequestScope) { a.Extra = map[string]any{} }, "scope_unconfirmed", ""},
		{"missing price", func(a *Account, _ *ProfitPreviewRequestScope) { a.RateMultiplier = nil }, "rate_unavailable", ""},
		{"stale", func(a *Account, _ *ProfitPreviewRequestScope) {
			s := decodeUpstreamBillingProbeSnapshot(a.Extra)
			until := at
			s.FreshUntil = &until
			a.Extra[UpstreamBillingProbeExtraKey] = s
		}, "rate_unavailable", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := billingApplicabilityAccount(t, at, billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
			a.ID = 1
			a.Credentials["model_mapping"] = map[string]any{"gpt-fixture": "gpt-fixture"}
			r := request
			tc.mutate(a, &r)
			result := ClassifyProcurementScope(catalog, a, r, at.Add(time.Second), nil, false)
			require.Equal(t, tc.state, result.State)
			require.Equal(t, "not_evaluated", result.Qualification)
			if tc.code == "" {
				require.Nil(t, result.Bucket)
			} else {
				require.Equal(t, tc.code, result.Bucket.Code)
				require.NotNil(t, result.EffectiveRate)
			}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "credentials")
			require.NotContains(t, string(raw), "test-api-key")
		})
	}
	result := ClassifyProcurementScope(catalog, nil, request, at, nil, false)
	require.Equal(t, "account_unavailable", result.State)
	result = ClassifyProcurementScope(&domain.ProcurementCatalog{Version: 1, Buckets: []domain.ProcurementBucket{}}, nil, request, at, nil, false)
	require.Equal(t, "not_configured", result.State)
}

func TestProcurementPreviewStrictInputAndResponsesVerbosity(t *testing.T) {
	raw := `{"requests":[{"account_id":1,"public_model":"gpt-fixture","scope":{"version":4,"protocol":"responses_http","stream":false,"model":"gpt-fixture","service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text","text_verbosity":"medium"}}]}`
	r, err := ParseProcurementPreviewCommand([]byte(raw))
	require.NoError(t, err)
	require.Equal(t, "medium", r.Requests[0].Scope.TextVerbosity)
	require.Nil(t, r.ProductGroupID)
	withProduct := strings.Replace(raw, `{"requests":`, `{"product_group_id":42,"requests":`, 1)
	r, err = ParseProcurementPreviewCommand([]byte(withProduct))
	require.NoError(t, err)
	require.EqualValues(t, 42, *r.ProductGroupID)
	for _, value := range []string{`null`, `0`, `-1`, `1.1`, `"42"`, `9007199254740992`, `true`} {
		_, err = ParseProcurementPreviewCommand([]byte(strings.Replace(withProduct, `"product_group_id":42`, `"product_group_id":`+value, 1)))
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid, value)
	}
	_, err = ParseProcurementPreviewCommand([]byte(strings.Replace(withProduct, `"product_group_id":42`, `"product_group_id":42,"product_group_id":42`, 1)))
	require.ErrorIs(t, err, ErrProcurementCatalogInvalid)
	for _, invalid := range []string{`{}`, `{"requests":null}`, `{"requests":[]}`, strings.Replace(raw, `"account_id":1`, `"account_id":0`, 1), strings.Replace(raw, `"public_model":"gpt-fixture"`, `"public_model":null`, 1), strings.Replace(raw, `"text_verbosity":"medium"`, `"text_verbosity":"future"`, 1), strings.Replace(raw, `"requests":`, `"confirm":true,"requests":`, 1), strings.Replace(raw, `"model":"gpt-fixture"`, `"model":"gpt-fixture","model":"other"`, 1), strings.Replace(raw, `"account_id":1`, `"account_id":1,"rate":0.02`, 1),
		strings.Replace(raw, `"account_id":1`, `"account_id":1,"account_id":1`, 1),
		strings.Replace(raw, `"model":"gpt-fixture"`, `"model":"gpt-fixture","model":"gpt-fixture"`, 1), strings.Replace(raw, `"requests":[`, `"requests":[],"requests":[`, 1)} {
		_, err := ParseProcurementPreviewCommand([]byte(invalid))
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid, invalid)
	}
}

func TestProcurementAccountControlsRejectProtectedAccounts(t *testing.T) {
	at := time.Now().UTC()
	for _, tc := range []struct {
		name    string
		protect func(*Account)
	}{
		{"manual pause", func(a *Account) { a.Schedulable = false }},
		{"performance pause", func(a *Account) { a.PerformancePaused = true }},
		{"pool requires shared capacity", func(a *Account) { a.Extra["upstream_pool_id"] = 7 }},
		{"inactive", func(a *Account) { a.Status = StatusDisabled }},
		{"expired", func(a *Account) { a.AutoPauseOnExpired = true; a.ExpiresAt = &at }},
		{"overloaded", func(a *Account) { until := at.Add(time.Minute); a.OverloadUntil = &until }},
		{"rate limited", func(a *Account) { until := at.Add(time.Minute); a.RateLimitResetAt = &until }},
		{"temporary cooldown", func(a *Account) { until := at.Add(time.Minute); a.TempUnschedulableUntil = &until }},
		{"quota exhausted", func(a *Account) { a.Extra["quota_limit"] = 10.; a.Extra["quota_used"] = 10. }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := billingApplicabilityAccount(t, at, billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
			a.ID, a.Status, a.Schedulable, a.GroupIDs = 901, StatusActive, true, []int64{42}
			a.Credentials["model_mapping"] = map[string]any{"gpt-fixture": "gpt-fixture"}
			tc.protect(a)
			require.False(t, a.IsSchedulable())
			request := ProfitPreviewRequestScope{AccountID: a.ID, PublicModel: "gpt-fixture", Scope: AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "gpt-fixture", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}
			group := &Group{ID: 42, Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1, ProfitControlEnabled: true}
			result := ClassifyProcurementScope(&domain.ProcurementCatalog{Version: 1, Buckets: []domain.ProcurementBucket{}}, a, request, at, group, false)
			require.Equal(t, "constraints_passed", result.Product.State, "price must remain independent of account protection")
			require.Equal(t, "fail", result.Product.EvaluatedGates.State, "protected accounts must not receive an aggregate pass")
			require.Equal(t, "not_evaluated", result.Qualification)
			// The preview may remove only the independent-capacity veto.
			before := result.Product.AccountControls.Reason
			a.Extra["upstream_pool_id"] = 7
			a.Extra["upstream_pool_concurrency"] = 2
			controls := procurementAccountControlsAt(a, a.ID, at)
			controls.ReviewPoolMember(a, 7)
			if before == "shared_capacity_unavailable" {
				require.Equal(t, "pass", controls.State)
			} else {
				require.Equal(t, "fail", controls.State)
				require.Equal(t, before, controls.Reason)
			}
			require.False(t, a.IsSchedulable())
		})
	}
}

func TestProcurementAccountControlsDeadlinesAndUnknown(t *testing.T) {
	at := time.Date(2031, 1, 6, 0, 0, 0, 0, time.UTC)
	a := &Account{ID: 7, Status: StatusActive, Type: AccountTypeAPIKey, Schedulable: true}
	check := procurementAccountControlsAt(a, a.ID, at)
	require.Equal(t, "pass", check.State)
	require.Equal(t, "account_controls_passed", check.Reason)
	require.Equal(t, at.Add(30*time.Second), *check.ValidUntil)
	soon := at.Add(time.Second)
	a.AutoPauseOnExpired, a.ExpiresAt = true, &soon
	check = procurementAccountControlsAt(a, a.ID, at)
	require.Equal(t, soon, *check.ValidUntil)
	*check.ValidUntil = at.Add(time.Hour)
	require.Equal(t, at.Add(time.Second), *a.ExpiresAt, "projection must never mutate source deadlines")
	require.Equal(t, "account_expired", procurementAccountControlsAt(a, a.ID, soon).Reason)
	a.AutoPauseOnExpired, a.TempUnschedulableUntil = false, &soon
	check = procurementAccountControlsAt(a, a.ID, at)
	require.Equal(t, "account_cooldown", check.Reason)
	require.Equal(t, soon, *check.ValidUntil)
	require.Equal(t, "pass", procurementAccountControlsAt(a, a.ID, soon).State, "recovery requires a new evaluation")
	a.TempUnschedulableUntil = nil
	a.Extra = map[string]any{"quota_daily_limit": 1, "quota_daily_used": 1, "quota_daily_start": at.Add(-24*time.Hour + time.Second).Format(time.RFC3339Nano)}
	check = procurementAccountControlsAt(a, a.ID, at)
	require.Equal(t, "account_quota_exceeded", check.Reason)
	require.Equal(t, soon, *check.ValidUntil)
	a.Extra = map[string]any{"quota_daily_limit": 1, "quota_daily_used": 1, "quota_daily_start": at.Add(-9 * time.Hour).Format(time.RFC3339Nano), "quota_daily_reset_mode": "fixed", "quota_reset_timezone": "Asia/Hong_Kong"}
	check = procurementAccountControlsAt(a, a.ID, at.Add(-8*time.Hour-time.Second))
	require.True(t, at.Add(-8*time.Hour).Equal(*check.ValidUntil))
	for _, tc := range []struct {
		account *Account
		id      int64
	}{{nil, 7}, {a, 8}, {&Account{ID: 7, Status: "future-state"}, 7}} {
		unknown := procurementAccountControlsAt(tc.account, tc.id, at)
		require.Equal(t, "unknown", unknown.State)
		require.Nil(t, unknown.ValidUntil)
	}
	p := &ProcurementProductPreview{State: "constraints_passed", PriceValidUntil: probeTimePtr(at.Add(ProcurementPreviewTTL))}
	p.AssessEvidence(nil, nil, nil, nil, at)
	require.Equal(t, "unknown", p.EvaluatedGates.State)
	require.Equal(t, "account_controls_unavailable", p.EvaluatedGates.Reason)
	p.AccountControls = procurementAccountControlsAt(a, a.ID, at)
	p.AssessEvidence(nil, nil, nil, nil, at.Add(time.Nanosecond))
	require.Equal(t, "unknown", p.EvaluatedGates.State, "evidence from a different authority instant must not be reused")
}

func TestProcurementProductPreviewUsesOriginalGateWithoutAwardingQualification(t *testing.T) {
	at := time.Now()
	a := profitControlTestAccountWithRate(upstreamCostTestOAuthAccount(901), .025)
	a.GroupIDs = []int64{42}
	request := ProfitPreviewRequestScope{AccountID: a.ID, PublicModel: "fixture", Scope: AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "fixture", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}
	catalog := &domain.ProcurementCatalog{Version: 1, Buckets: []domain.ProcurementBucket{}}
	group := &Group{ID: 42, Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: .15, ProfitControlEnabled: true, ProfitMinMargin: .2, ProcurementPolicy: &ProcurementPolicy{Version: 2, Revision: 3, Sources: &domain.ProcurementSources{AccountIDs: []int64{}}}}
	result := ClassifyProcurementScope(catalog, a, request, at, group, false)
	require.Equal(t, "not_configured", result.State)
	require.Equal(t, "blocked", result.Product.State)
	require.Equal(t, ProfitPreviewClassRejectedSource, result.Product.PriceClass)
	require.InDelta(t, .12, result.Product.Threshold, 1e-12)
	require.Equal(t, .15, result.Product.DefaultD)
	require.EqualValues(t, 3, result.Product.PolicyRevision)
	require.Equal(t, "group_default", result.Product.PriceBasis)
	require.Equal(t, "not_evaluated", result.Qualification)
	group.ProcurementPolicy.Sources.AccountIDs = []int64{901}
	group.ProfitControlEnabled = false
	result = ClassifyProcurementScope(catalog, a, request, at, group, false)
	require.Equal(t, "disabled", result.Product.State)
	group.ProfitControlEnabled = true
	group.Status = StatusDisabled
	result = ClassifyProcurementScope(catalog, a, request, at, group, false)
	require.Equal(t, "product_inactive", result.Product.State)
	group.Status = StatusActive
	a.GroupIDs = nil
	result = ClassifyProcurementScope(catalog, a, request, at, group, false)
	require.Equal(t, "not_associated", result.Product.State)
	result = ClassifyProcurementScope(catalog, nil, request, at, group, false)
	require.Equal(t, "not_evaluated", result.Product.State)
	require.Equal(t, "account_unavailable", result.Product.Reason)
	result = ClassifyProcurementScope(catalog, a, request, at, nil, false)
	require.Nil(t, result.Product, "old inventory-only commands retain their response")
}

func TestProcurementProductPriceDependenciesExpireBeforeControls(t *testing.T) {
	at := time.Date(2026, 11, 21, 1, 59, 58, 0, time.UTC)
	observed := at.Add(-time.Second)
	for _, name := range []string{"rate snapshot", "supplier applicability", "manual applicability", "peak boundary", "sales peak boundary"} {
		t.Run(name, func(t *testing.T) {
			a := billingApplicabilityAccount(t, observed, billingApplicabilityFixture(observed, billingApplicabilityEntry("responses_http", "unspecified", true)))
			a.ID, a.Status, a.Schedulable, a.GroupIDs = 7, StatusActive, true, []int64{42}
			snapshot := decodeUpstreamBillingProbeSnapshot(a.Extra)
			until := at.Add(2 * time.Second)
			switch name {
			case "rate snapshot":
				snapshot.FreshUntil = &until
			case "supplier applicability":
				declaration, present := upstreamBillingApplicabilityFromData(snapshot.Data)
				require.True(t, present)
				declaration.ExpiresAt = until
				snapshot.Data[upstreamBillingApplicabilityKey] = declaration
			case "manual applicability":
				delete(snapshot.Data, upstreamBillingApplicabilityKey)
				a.Extra[UpstreamBillingProbeExtraKey] = snapshot
				var command map[string]any
				require.NoError(t, json.Unmarshal(billingManualCommand(t, a, observed, billingApplicabilityEntry("responses_http", "unspecified", true)), &command))
				command["expires_at"] = until
				raw, err := json.Marshal(command)
				require.NoError(t, err)
				_, err = prepareUpstreamBillingManualApplicability(t.Context(), a, raw, observed)
				require.NoError(t, err)
			case "peak boundary":
				snapshot.Data["peak_rate_enabled"], snapshot.Data["peak_start"], snapshot.Data["peak_end"] = true, "02:00", "03:00"
				snapshot.Data["timezone"], snapshot.Data["peak_rate_multiplier"] = "UTC", 2.0
			}
			a.Extra[UpstreamBillingProbeExtraKey] = snapshot
			r := ProfitPreviewRequestScope{AccountID: a.ID, PublicModel: "gpt-fixture", Scope: AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "gpt-fixture", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}
			catalog := &domain.ProcurementCatalog{Version: 1, Buckets: []domain.ProcurementBucket{}}
			group := &Group{ID: 42, Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: .6, ProfitControlEnabled: true}
			if name == "sales peak boundary" {
				group.SubscriptionType, group.PeakRateEnabled, group.PeakStart, group.PeakEnd, group.PeakRateMultiplier = "subscription", true, "02:00", "03:00", .5
			}
			before, err := json.Marshal(a.Extra)
			require.NoError(t, err)
			result := ClassifyProcurementScope(catalog, a, r, at, group, false)
			require.Equal(t, "constraints_passed", result.Product.State)
			require.Equal(t, "pass", result.Product.EvaluatedGates.State)
			require.True(t, until.Equal(*result.Product.EvaluatedGates.ValidUntil), "price evidence must expire before the account snapshot: got %s, want %s", result.Product.EvaluatedGates.ValidUntil, until)
			later := ClassifyProcurementScope(catalog, a, r, until, group, false)
			require.NotEqual(t, "pass", later.Product.EvaluatedGates.State, "expiry or a new peak price requires a fresh decision")
			after, err := json.Marshal(a.Extra)
			require.NoError(t, err)
			require.JSONEq(t, string(before), string(after), "a preview must not extend or rewrite supplier evidence")
		})
	}
}

func TestProcurementPriceDeadlinePrecedenceAndNoExtension(t *testing.T) {
	at := time.Date(2026, 11, 21, 1, 59, 58, 123456789, time.UTC)
	observed := at.Add(-time.Second)
	a := billingApplicabilityAccount(t, observed, billingApplicabilityFixture(observed, billingApplicabilityEntry("responses_http", "unspecified", true)))
	manualUntil := at.Add(time.Second)
	var command map[string]any
	require.NoError(t, json.Unmarshal(billingManualCommand(t, a, observed, billingApplicabilityEntry("responses_http", "unspecified", true)), &command))
	command["expires_at"] = manualUntil
	raw, err := json.Marshal(command)
	require.NoError(t, err)
	_, err = prepareUpstreamBillingManualApplicability(t.Context(), a, raw, observed)
	require.NoError(t, err)
	require.True(t, at.Add(ProcurementPreviewTTL).Equal(*procurementPriceDeadlineAt(a, nil, at)), "an unused manual fallback must not expire supplier evidence")
	snapshot := decodeUpstreamBillingProbeSnapshot(a.Extra)
	snapshot.Data[upstreamBillingApplicabilityKey] = nil
	a.Extra[UpstreamBillingProbeExtraKey] = snapshot
	scope := AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "gpt-fixture", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}
	status, _ := upstreamBillingScopeVerdictAt(a, &scope, at)
	require.NotEqual(t, "covered", status, "invalid supplier data never falls back to manual")
	delete(snapshot.Data, upstreamBillingApplicabilityKey)
	a.Extra[UpstreamBillingProbeExtraKey] = snapshot
	until := procurementPriceDeadlineAt(a, nil, at)
	require.True(t, manualUntil.Equal(*until))
	*until = at.Add(time.Hour)
	manual, state := manualBillingApplicabilityAt(a, at)
	require.Equal(t, "active", state)
	require.True(t, manualUntil.Equal(manual.ExpiresAt), "projection changes must not extend source evidence")
	// A local minute boundary is conservative, including fractional seconds
	// and non-hour timezones. It does not predict a price beyond that minute.
	snapshot.Data["peak_rate_enabled"], snapshot.Data["peak_start"], snapshot.Data["peak_end"] = true, "08:00", "09:00"
	snapshot.Data["timezone"], snapshot.Data["peak_rate_multiplier"] = "Asia/Kathmandu", 2.0
	snapshot.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(observed, billingApplicabilityEntry("responses_http", "unspecified", true))
	a.Extra[UpstreamBillingProbeExtraKey] = snapshot
	require.True(t, at.Truncate(time.Minute).Add(time.Minute).Equal(*procurementPriceDeadlineAt(a, nil, at)))
	require.True(t, at.Add(ProcurementPreviewTTL).Equal(*procurementPriceDeadlineAt(nil, nil, at)))
	require.Nil(t, procurementPriceDeadlineAt(a, nil, time.Time{}))
}

func TestProcurementCandidateCommand(t *testing.T) {
	request := `{"requests":[{"account_id":7,"public_model":"fixture","scope":{"version":2,"protocol":"responses_http","model":"fixture","stream":false,"service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text"}}],"product_group_id":42`
	cmd, err := ParseProcurementPreviewCommand([]byte(request + `,"evaluate_candidate":true}`))
	require.NoError(t, err)
	raw, err := json.Marshal(cmd)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"evaluate_candidate":true`)
	for _, bad := range []string{`null`, `0`, `"true"`, `{}`, `[]`} {
		_, err := ParseProcurementPreviewCommand([]byte(request + `,"evaluate_candidate":` + bad + `}`))
		require.Error(t, err)
	}
	_, err = ParseProcurementPreviewCommand([]byte(strings.Replace(request+`,"evaluate_candidate":true}`, `,"product_group_id":42`, ``, 1)))
	require.Error(t, err)
	_, err = ParseProcurementPreviewCommand([]byte(request + `,"evaluate_candidate":true,"evaluate_candidate":true}`))
	require.Error(t, err)
	_, err = ParseProcurementPreviewCommand([]byte(request + `,"evaluate_candidate":false}`))
	require.NoError(t, err)
}

func TestProcurementCandidateUsesApprovedInventoryWithoutGrantingSend(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	for _, name := range []string{"unbound", "bound", "outside source", "empty sources", "unknown sources", "missing snapshot", "old snapshot", "wrong product", "old policy", "manual limit", "account protection", "answer required", "availability required", "price failed"} {
		t.Run(name, func(t *testing.T) {
			a := billingApplicabilityAccount(t, at, billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
			a.Status, a.Schedulable, a.GroupIDs = StatusActive, true, nil
			request := ProfitPreviewRequestScope{AccountID: a.ID, PublicModel: "gpt-fixture", Scope: AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "gpt-fixture", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}
			catalog, err := ParseProcurementCatalogCommand([]byte(catalogCommandFixture))
			require.NoError(t, err)
			catalog = catalog.WithRevision(1)
			group := &Group{ID: 42, Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1, ProfitControlEnabled: true, ProfitMinMargin: .2,
				ProcurementPolicy:  &ProcurementPolicy{Version: 6, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", SourceGroupIDs: []int64{43}},
				ProcurementSources: &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: 42, PolicyRevision: 1, GroupIDs: []int64{43}, AccountIDs: []int64{a.ID}}}
			source, aggregate := "pass", "pass"
			switch name {
			case "bound":
				a.GroupIDs = []int64{42}
			case "outside source":
				group.ProcurementSources.AccountIDs = []int64{}
				source, aggregate = "fail", "fail"
			case "empty sources":
				group.ProcurementPolicy.SourceGroupIDs = []int64{}
				group.ProcurementSources.GroupIDs = []int64{}
				source, aggregate = "fail", "fail"
			case "unknown sources":
				group.ProcurementPolicy.SourceGroupIDs = nil
				source, aggregate = "unknown", "unknown"
			case "missing snapshot":
				group.ProcurementSources = nil
				source, aggregate = "unknown", "unknown"
			case "old snapshot":
				group.ProcurementSources.PolicyRevision = 2
				source, aggregate = "unknown", "unknown"
			case "wrong product":
				group.ProcurementSources.ProductGroupID = 44
				source, aggregate = "unknown", "unknown"
			case "old policy":
				group.ProcurementPolicy.Version = 5
				group.ProcurementPolicy.SourceGroupIDs = nil
				source, aggregate = "unknown", "unknown"
			case "manual limit":
				group.ProcurementPolicy.Sources.AccountIDs = []int64{}
				aggregate = "fail"
			case "account protection":
				a.Schedulable = false
				aggregate = "fail"
			case "answer required":
				group.ProcurementPolicy.Quality = "current_answer"
				aggregate = "unknown"
			case "availability required":
				group.ProcurementPolicy.Availability = "current_state"
				aggregate = "unknown"
			case "price failed":
				group.RateMultiplier = .01
				aggregate = "fail"
			}
			before, err := json.Marshal([]any{a, group, catalog})
			require.NoError(t, err)
			current := ClassifyProcurementScope(catalog, a, request, at, group, false)
			require.Equal(t, 1, current.Product.Version)
			require.Nil(t, current.Product.Candidate)
			if name == "unbound" {
				require.Equal(t, "not_associated", current.Product.State)
			}
			result := ClassifyProcurementScope(catalog, a, request, at, group, true)
			require.Equal(t, 2, result.Product.Version)
			require.NotNil(t, result.Product.Candidate)
			require.Equal(t, name == "bound", result.Product.Candidate.InProduct)
			require.Equal(t, source, result.Product.Candidate.SourceState)
			require.Equal(t, aggregate, result.Product.EvaluatedGates.State)
			require.Equal(t, "not_evaluated", result.Qualification)
			if name == "unbound" || name == "bound" {
				require.Equal(t, "constraints_passed", result.Product.State)
			}
			after, err := json.Marshal([]any{a, group, catalog})
			require.NoError(t, err)
			require.Equal(t, string(before), string(after), "candidate projection must not manufacture membership or mutate evidence")
			result.Product.AssessEvidence(group.ProcurementPolicy, nil, nil, nil, at.Add(ProcurementPreviewTTL))
			require.NotEqual(t, "pass", result.Product.EvaluatedGates.State, "old read cannot authorize later admission")
		})
	}
}

func TestProcurementUserSalePreviewCommand(t *testing.T) {
	raw := `{"requests":[{"account_id":7,"public_model":"fixture","scope":{"version":2,"protocol":"responses_http","model":"fixture","stream":false,"service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text"}}],"product_group_id":42,"sale_user_id":55}`
	command, err := ParseProcurementPreviewCommand([]byte(raw))
	require.NoError(t, err)
	require.Equal(t, int64(55), *command.SaleUserID)
	for _, invalid := range []string{"0", "-1", "null", `"55"`, "1.2", "9007199254740992"} {
		_, err = ParseProcurementPreviewCommand([]byte(strings.Replace(raw, `"sale_user_id":55`, `"sale_user_id":`+invalid, 1)))
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid)
	}
	for _, invalid := range []string{strings.Replace(raw, `,"product_group_id":42`, "", 1), strings.Replace(raw, `"sale_user_id":55`, `"sale_user_id":55,"sale_user_id":55`, 1), strings.Replace(raw, `"sale_user_id":55`, `"Sale_User_ID":55`, 1)} {
		_, err = ParseProcurementPreviewCommand([]byte(invalid))
		require.ErrorIs(t, err, ErrProcurementCatalogInvalid)
	}
}
