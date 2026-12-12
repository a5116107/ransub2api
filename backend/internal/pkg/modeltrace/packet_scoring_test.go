package modeltrace

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
)

func TestV6OfficialPacketConformance(t *testing.T) {
	b, err := os.ReadFile("testdata/v6-reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Source string `json:"source_commit"`
		Bank   string `json:"bank_sha256"`
		Cases  []struct {
			Name      string  `json:"case"`
			Sequences [][]int `json:"sequences"`
			Expected  struct {
				Known       []float64 `json:"known_probabilities"`
				Conditional []float64 `json:"conditional_probabilities"`
				Raw         []float64 `json:"raw_scores"`
				Unknown     float64   `json:"unknown_probability"`
				Decision    string    `json:"decision"`
				Prediction  *string   `json:"predicted_source"`
				Reason      *string   `json:"reject_reason"`
				Top         string    `json:"top_candidate"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err = json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Source != SourceCommit || fixture.Bank != BankSHA256 {
		t.Fatal("fixture/bank version mismatch")
	}
	bank, err := loadBank()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			packet := scoreV6(c.Sequences, bank.decoded)
			equalV6Vector(t, "known", packet.known, c.Expected.Known)
			equalV6Vector(t, "conditional", packet.conditional, c.Expected.Conditional)
			equalV6Vector(t, "raw", packet.raw, c.Expected.Raw)
			if math.Abs(packet.unknown-c.Expected.Unknown) > 1e-9 {
				t.Fatalf("unknown %.17g != %.17g", packet.unknown, c.Expected.Unknown)
			}
			var outputs []Output
			for _, seq := range c.Sequences {
				var text strings.Builder
				for _, v := range seq {
					fmt.Fprintf(&text, "%d,", v)
				}
				outputs = append(outputs, Output{Text: text.String()})
			}
			analysis, err := Analyze(outputs)
			if err != nil {
				t.Fatal(err)
			}
			if analysis.Thresholds != (DecisionThresholds{.46, 1.65, 1.40}) || analysis.Algorithm != Algorithm || analysis.UsedOutputs != len(c.Sequences) {
				t.Fatal("version, actual sample count or selective thresholds changed")
			}
			if analysis.Decision != c.Expected.Decision || analysis.TopCandidate != c.Expected.Top {
				t.Fatalf("selective conclusion %s/%s != %s/%s", analysis.Decision, analysis.TopCandidate, c.Expected.Decision, c.Expected.Top)
			}
			want := ""
			if c.Expected.Prediction != nil {
				want = *c.Expected.Prediction
			}
			if analysis.Prediction != want {
				t.Fatalf("predicted %q != %q", analysis.Prediction, want)
			}
			want = ""
			if c.Expected.Reason != nil {
				want = *c.Expected.Reason
			}
			if analysis.RejectReason != want {
				t.Fatalf("rejection %q != %q", analysis.RejectReason, want)
			}
		})
	}
}
