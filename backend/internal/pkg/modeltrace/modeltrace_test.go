package modeltrace

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestPinnedBankMetadata(t *testing.T) {
	metadata, err := BankMetadata()
	if err != nil {
		t.Fatal(err)
	}
	if metadata.SHA256 != BankSHA256 || metadata.SourceCommit != SourceCommit || len(metadata.Models) != 22 {
		t.Fatal("embedded bank differs from the reviewed snapshot")
	}
}

func TestV6AnalysisDoesNotMutateSharedBank(t *testing.T) {
	input := []Output{{Text: strings.Repeat("17,", 300), ExpectedCount: 300}}
	want, err := Analyze(input)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			got, err := Analyze(input)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("shared scorer changed: %v", err)
			}
		})
	}
	wg.Wait()
	if want.Decision != "reject" || want.Prediction != "" {
		t.Fatal("constant numbers must not acquire a model identity")
	}
	metadata, err := BankMetadata()
	if err != nil || metadata.SHA256 != BankSHA256 {
		t.Fatal("shared bank metadata changed")
	}
}

func TestV6PinnedBankRejectsCorruptedBytes(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte(`{}`), append(append([]byte(nil), bankJSON...), '\n')} {
		if _, err := decodeFingerprintBank(raw); err == nil {
			t.Fatal("unreviewed bank accepted")
		}
	}
}

func TestLongestNumberRunAndAcceptanceBoundary(t *testing.T) {
	for _, test := range []struct {
		text string
		want []int
	}{
		{"requested 300 numbers: 1, 2, 355, 356, 0, 17 explanation 9, 8", []int{1, 2, 355, 17}},
		{"甲 1 2 乙 3 4", []int{1, 2}},
		{"999999999999999999999999999999999 355 0 356", []int{355}},
		{"refused", nil},
	} {
		if got := ParseNumbers(test.text); !reflect.DeepEqual(got, test.want) {
			t.Fatalf("ParseNumbers(%q)=%v, want %v", test.text, got, test.want)
		}
	}
	if MinimumNumbers(300) != 165 || MinimumNumbers(0) != 80 || MinimumNumbers(301) != 166 {
		t.Fatal("incorrect validity threshold")
	}
	if _, err := Analyze([]Output{{Text: strings.Repeat("17,", 164), ExpectedCount: 300}}); err == nil {
		t.Fatal("164 numbers must not pass a 165-number minimum")
	}
	if _, err := Analyze([]Output{{Text: strings.Repeat("17,", 165), ExpectedCount: 300}}); err != nil {
		t.Fatal(err)
	}
}

func TestThreeIndependentChallenges(t *testing.T) {
	challenges, err := Challenges()
	if err != nil {
		t.Fatal(err)
	}
	if len(challenges) != 3 {
		t.Fatal("expected three challenges")
	}
	lengths, ids := map[int]bool{}, map[string]bool{}
	for _, challenge := range challenges {
		if challenge.ExpectedCount < 308 || challenge.ExpectedCount > 342 || lengths[challenge.ExpectedCount] || ids[challenge.ID] {
			t.Fatal("duplicate or out-of-range challenge")
		}
		if !strings.Contains(challenge.Prompt, "禁止调用") || strings.Contains(challenge.Prompt, "HTML") {
			t.Fatal("invalid challenge contract")
		}
		lengths[challenge.ExpectedCount], ids[challenge.ID] = true, true
	}
}

func TestPinnedReferenceAndSampleCountCalibration(t *testing.T) {
	// These public reference answers belong to the bank's training corpus. This
	// verifies the port, not independent accuracy or real-provider behavior.
	data, err := os.ReadFile("testdata/astra-reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		SourceCommit  string   `json:"source_commit"`
		ExpectedModel string   `json:"expected_model"`
		Outputs       []Output `json:"outputs"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.SourceCommit != "6cd4a8ff0f3f4e49d6d6969dd2fbadfa1569fde2" {
		t.Fatal("fixture/bank revision mismatch")
	}
	result, err := Analyze(fixture.Outputs)
	if err != nil {
		t.Fatal(err)
	}
	if result.Prediction != fixture.ExpectedModel || result.UsedOutputs != 3 {
		t.Fatalf("unexpected reference attribution: %+v", result)
	}
	var total, familyTotal float64
	for _, candidate := range result.Candidates {
		if math.IsNaN(candidate.Probability) || candidate.Probability < 0 || candidate.Probability > 1 {
			t.Fatal("invalid probability")
		}
		total += candidate.Probability
	}
	for _, family := range result.Families {
		familyTotal += family.Probability
	}
	if math.Abs(total+result.UnknownProbability-1) > 1e-12 || math.Abs(familyTotal+result.UnknownProbability-1) > 1e-12 {
		t.Fatal("joint known and Unknown probabilities must sum to one")
	}
	// K-adaptive v6 may abstain on one sample. Copies do not establish
	// independence; invalid answers must not affect the packet or calibration.
	one, err := Analyze(fixture.Outputs[:1])
	if err != nil {
		t.Fatal(err)
	}
	three, err := Analyze([]Output{fixture.Outputs[0], fixture.Outputs[0], fixture.Outputs[0]})
	if err != nil {
		t.Fatal(err)
	}
	withRefusal, err := Analyze(append(append([]Output(nil), fixture.Outputs...), Output{Text: "refused", ExpectedCount: 300}))
	if err != nil {
		t.Fatal(err)
	}
	if one.UsedOutputs != 1 || three.UsedOutputs != 3 || one.Algorithm != Algorithm || three.Algorithm != Algorithm {
		t.Fatal("incorrect actual sample-count calibration")
	}
	if !reflect.DeepEqual(result, withRefusal) {
		t.Fatal("invalid answers must not affect attribution")
	}
}
