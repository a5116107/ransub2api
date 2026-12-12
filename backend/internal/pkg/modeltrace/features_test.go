package modeltrace

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

type v6FeatureCase struct {
	Name     string               `json:"case"`
	Sequence []int                `json:"sequence"`
	Features map[string][]float64 `json:"features"`
}

func v6FeatureCases(t *testing.T) []v6FeatureCase {
	t.Helper()
	b, err := os.ReadFile("testdata/v6-features.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases  []v6FeatureCase `json:"cases"`
		Source string          `json:"source_commit"`
		Bank   string          `json:"bank_sha256"`
	}
	if err = json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if f.Source != "09a0ae5009d943aa6cb5dd3c914b83b7e70826ac" || f.Bank != "77e3a4b469ffdd8de4a546cc790cf71b72caf6e3de777ccb82e2ce9d39b697f7" {
		t.Fatal("unreviewed feature reference")
	}
	return f.Cases
}

func equalV6Vector(t *testing.T, name string, got, want []float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s dimensions %d != %d", name, len(got), len(want))
	}
	for i, x := range got {
		if !finiteNumber(x) || math.Abs(x-want[i]) > 1e-8*max(1, math.Abs(want[i])) {
			t.Fatalf("%s[%d] %.17g != %.17g", name, i, x, want[i])
		}
	}
}

func TestV6OfficialSequenceFeatures(t *testing.T) {
	for _, c := range v6FeatureCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			equalV6Vector(t, "taboo", extractTaboo(c.Sequence), c.Features["taboo"])
			equalV6Vector(t, "grammar", extractGrammar(c.Sequence), c.Features["grammar"])
			h, pl, dyn := extractModelFree(c.Sequence)
			equalV6Vector(t, "h", h, c.Features["h"])
			equalV6Vector(t, "pl", pl, c.Features["pl"])
			equalV6Vector(t, "dyn", dyn, c.Features["dyn"])
			equalV6Vector(t, "frequency", extractFrequency(c.Sequence), c.Features["frequency"])
			equalV6Vector(t, "geometry", extractGeometry(c.Sequence), c.Features["geometry"])
			equalV6Vector(t, "markov", extractMarkov(c.Sequence), c.Features["markov"])
			equalV6Vector(t, "chunk", extractChunks(c.Sequence), c.Features["chunk"])
			s := extractSparseEvents(c.Sequence)
			ix, v := make([]float64, len(s)), make([]float64, len(s))
			for i, x := range s {
				ix[i], v[i] = float64(x.index), x.value
			}
			equalV6Vector(t, "sparse_indices", ix, c.Features["sparse_indices"])
			equalV6Vector(t, "sparse_values", v, c.Features["sparse_values"])
		})
	}
}

func TestV6OfficialChoiceFeatures(t *testing.T) {
	b, err := os.ReadFile("testdata/v6-features.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Parameters map[string][]float64 `json:"parameters"`
	}
	if err = json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range v6FeatureCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			equalV6Vector(t, "marginal", extractMarginal(c.Sequence), c.Features["marginal"])
			cdf, lex, _ := extractWindowedChoice(c.Sequence, f.Parameters["hazard"])
			equalV6Vector(t, "cdf", cdf, c.Features["cdf"])
			equalV6Vector(t, "lex", lex, c.Features["lex"])
			equalV6Vector(t, "ar", extractAR(c.Sequence, f.Parameters["ar_b0"], f.Parameters["ar_a0"]), c.Features["ar"])
		})
	}
}
