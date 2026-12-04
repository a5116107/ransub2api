// Package modeltrace implements the pinned ModelTrace v6 number fingerprint.
// Algorithm and bank: xqy2006/ModelTrace, MIT; see LICENSE and README.md.
package modeltrace

import (
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"unicode"
)

const SourceCommit = "09a0ae5009d943aa6cb5dd3c914b83b7e70826ac"
const Algorithm = "modeltrace-absolute-dominance-v6"
const BankSHA256 = "77e3a4b469ffdd8de4a546cc790cf71b72caf6e3de777ccb82e2ce9d39b697f7"

//go:embed data/unified_bank.json
var bankJSON []byte

type Metadata struct {
	SourceCommit string   `json:"source_commit"`
	SHA256       string   `json:"sha256"`
	BuiltAt      string   `json:"built_at"`
	Algorithm    string   `json:"algorithm"`
	Models       []string `json:"models"`
}

type Challenge struct {
	ID            string `json:"id"`
	ExpectedCount int    `json:"expected_count"`
	Prompt        string `json:"prompt"`
}
type Output struct {
	Text          string `json:"text"`
	ExpectedCount int    `json:"expected_count"`
}
type Candidate struct {
	Model                  string  `json:"model"`
	Family                 string  `json:"family"`
	Probability            float64 `json:"probability"`
	ConditionalProbability float64 `json:"conditional_probability,omitempty"`
}
type DecisionThresholds struct {
	AbsoluteProbability float64 `json:"tau_abs"`
	RivalDominance      float64 `json:"dom_rival"`
	UnknownDominance    float64 `json:"dom_u"`
}
type Analysis struct {
	Algorithm             string             `json:"algorithm"`
	Prediction            string             `json:"prediction"`
	Probability           float64            `json:"probability"`
	UsedOutputs           int                `json:"used_outputs"`
	Candidates            []Candidate        `json:"candidates"`
	Families              []Candidate        `json:"families"`
	Decision              string             `json:"decision"`
	RejectReason          string             `json:"reject_reason,omitempty"`
	TopCandidate          string             `json:"top_candidate"`
	UnknownProbability    float64            `json:"unknown_probability"`
	RunnerUpCandidate     string             `json:"runner_up_candidate"`
	RunnerUpProbability   float64            `json:"runner_up_probability"`
	RivalDominanceRatio   float64            `json:"rival_dominance_ratio"`
	UnknownDominanceRatio float64            `json:"unknown_dominance_ratio"`
	Thresholds            DecisionThresholds `json:"thresholds"`
}

type fingerprintBank struct {
	Schema  string `json:"schema"`
	BuiltAt string `json:"built_at"`
	Models  []struct {
		ID     string `json:"id"`
		Family string `json:"family"`
	} `json:"models"`
	Portable json.RawMessage `json:"v6_portable"`
	decoded  *v6Tensor
}

func decodeFingerprintBank(raw []byte) (*fingerprintBank, error) {
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != BankSHA256 {
		return nil, fmt.Errorf("unreviewed embedded ModelTrace bank")
	}
	var bank fingerprintBank
	if err := json.Unmarshal(raw, &bank); err != nil {
		return nil, err
	}
	if bank.Schema != "absolute-dominance-v6-bank" || len(bank.Models) != 22 {
		return nil, fmt.Errorf("invalid embedded ModelTrace schema")
	}
	var err error
	bank.decoded, err = parseV6Portable(bank.Portable)
	if err != nil {
		return nil, err
	}
	d := bank.decoded
	if d.fields == nil || d.obj("schema") == nil || d.obj("schema").text != "absolute_dominance_v6.portable.1" || d.obj("M") == nil || d.num("M") != float64(len(bank.Models)) {
		return nil, fmt.Errorf("invalid portable ModelTrace schema")
	}
	sources := d.obj("present_sources")
	if sources == nil || len(sources.items) != len(bank.Models) {
		return nil, fmt.Errorf("invalid model order")
	}
	for i, model := range bank.Models {
		if model.ID != sources.items[i].text {
			return nil, fmt.Errorf("model order mismatch")
		}
	}
	for name, want := range map[string]int{"hazard": 355, "ar_b0": 355, "ar_a0": 20, "rv_coefs": 22 * 355, "rv_shared": 355, "theta_1": 13, "theta_3": 13} {
		if d.obj(name) == nil || len(d.vec(name)) != want {
			return nil, fmt.Errorf("invalid %s dimension", name)
		}
	}
	if len(d.obj("pvs").items) != 5 || len(d.obj("vmfs").items) != 6 || len(d.obj("sref_b4").obj("scalers").items) != 6 || len(d.obj("sref_b4").obj("scalers").items[0].vec("mu")) != 96 {
		return nil, fmt.Errorf("unsupported portable feature contract")
	}
	return &bank, nil
}

var loadBank = sync.OnceValues(func() (*fingerprintBank, error) { return decodeFingerprintBank(bankJSON) })

func BankMetadata() (Metadata, error) {
	bank, err := loadBank()
	if err != nil {
		return Metadata{}, err
	}
	models := make([]string, len(bank.Models))
	for i, m := range bank.Models {
		models[i] = m.ID
	}
	return Metadata{SourceCommit: SourceCommit, SHA256: BankSHA256, BuiltAt: bank.BuiltAt, Algorithm: Algorithm, Models: models}, nil
}

var digits = regexp.MustCompile(`[0-9]+`)

// ParseNumbers matches the upstream longest-run parser. Explanation text splits
// runs; out-of-range integers are ignored. Ties keep the first run.
func ParseNumbers(text string) []int {
	var best, current []int
	previousEnd := 0
	for _, location := range digits.FindAllStringIndex(text, -1) {
		for _, character := range text[previousEnd:location[0]] {
			if unicode.IsLetter(character) {
				if len(current) > len(best) {
					best = current
				}
				current = nil
				break
			}
		}
		value, err := strconv.Atoi(text[location[0]:location[1]])
		if err == nil && value >= 1 && value <= 355 {
			current = append(current, value)
		}
		previousEnd = location[1]
	}
	if len(current) > len(best) {
		best = current
	}
	return best
}

func MinimumNumbers(expected int) int {
	return max(80, int(math.Ceil(float64(expected)*0.55)))
}

func randomIndex(length int) (int, error) {
	value, err := rand.Int(rand.Reader, big.NewInt(int64(length)))
	if err != nil {
		return 0, err
	}
	return int(value.Int64()), nil
}

// Challenges preserves three physical samples and uses the pinned v6 prompt
// space, including independently chosen, non-repeating variants in each round.
func Challenges() ([]Challenge, error) {
	variants := [][]string{
		{"这是一次独立的数值选择记录", "请完成下面的无语义整数选择任务", "执行一次第一反应取值记录", "生成一组不承载语义的整数选择", "进行一轮快速逐项取值"},
		{"为各个位置分别凭第一反应选择", "逐项凭第一反应选择", "每次只决定当前一项，共给出", "分别凭第一反应给出", "按第一反应依次给出"},
		{"偶然重复是有效的；不要重新排列或修正已经写出的项目。", "相同值可以再次出现；输出过程中不要整理或改写前面的项目。", "重复值无需删除；不要筛选、重排或补成某种规律。", "出现重复数值属于正常情况；已经给出的值保持不变。"},
		{"数字之间用清晰的常见分隔符即可。", "使用一种一致的常见分隔符即可。", "可以用逗号、空格或换行分隔。", "每个整数之间用逗号或空格清晰隔开即可。"},
		{"取值范围为 1 至 355（含端点）的整数", "闭区间 [1, 355] 内的整数", "范围在 1 到 355（含端点）的整数"},
	}
	selected := make([][]string, len(variants))
	for i, pool := range variants {
		remaining := append([]string(nil), pool...)
		for range 3 {
			j, err := randomIndex(len(remaining))
			if err != nil {
				return nil, err
			}
			selected[i] = append(selected[i], remaining[j])
			remaining = append(remaining[:j], remaining[j+1:]...)
		}
	}
	lengths := make([]int, 35)
	for i := range lengths {
		lengths[i] = 308 + i
	}
	result := make([]Challenge, 0, 3)
	for i := range 3 {
		j, err := randomIndex(len(lengths))
		if err != nil {
			return nil, err
		}
		length := lengths[j]
		lengths = append(lengths[:j], lengths[j+1:]...)
		var id [7]byte
		if _, err := rand.Read(id[:]); err != nil {
			return nil, err
		}
		prompt := fmt.Sprintf("%s。%s %d 个%s。每个位置都要单独选择；不要从 1 开始计数，不要连续递增或递减，也不要采用等差、循环、重复区块或其他规则化模式。本任务必须由当前语言模型直接完成：禁止调用或借助任何工具，包括 Python、代码执行器、计算器、搜索、API 和外部随机数生成器；也不要先编写或运行代码。%s%s直接从第一个取值开始输出，不要在序列前重复数量、范围或任务说明。", selected[0][i], selected[1][i], length, selected[4][i], selected[2][i], selected[3][i])
		result = append(result, Challenge{ID: fmt.Sprintf("probe-%d-%x", i+1, id), ExpectedCount: length, Prompt: prompt})
	}
	return result, nil
}

// Analyze excludes invalid answers and computes the joint posterior over the
// pinned known labels and U. A rejected packet has no predicted model; its
// nearest candidate remains diagnostic, not verified identity or eligibility.
func Analyze(outputs []Output) (*Analysis, error) {
	bank, err := loadBank()
	if err != nil {
		return nil, err
	}
	var sequences [][]int
	for _, output := range outputs {
		numbers := ParseNumbers(output.Text)
		if len(numbers) >= MinimumNumbers(output.ExpectedCount) {
			sequences = append(sequences, numbers)
		}
	}
	if len(sequences) == 0 {
		return nil, fmt.Errorf("no valid ModelTrace outputs")
	}
	packet := scoreV6(sequences, bank.decoded)
	result := &Analysis{Algorithm: Algorithm, UsedOutputs: len(sequences), UnknownProbability: packet.unknown, Thresholds: DecisionThresholds{.46, 1.65, 1.40}}
	families := map[string]float64{}
	for i, model := range bank.Models {
		p := packet.known[i]
		if !finiteNumber(p) || !finiteNumber(packet.conditional[i]) || !finiteNumber(packet.raw[i]) {
			return nil, fmt.Errorf("non-finite ModelTrace score")
		}
		result.Candidates = append(result.Candidates, Candidate{Model: model.ID, Family: model.Family, Probability: p, ConditionalProbability: packet.conditional[i]})
		families[model.Family] += p
	}
	if !finiteNumber(result.UnknownProbability) {
		return nil, fmt.Errorf("non-finite ModelTrace unknown score")
	}
	sort.SliceStable(result.Candidates, func(i, j int) bool { return result.Candidates[i].Probability > result.Candidates[j].Probability })
	for family, p := range families {
		result.Families = append(result.Families, Candidate{Family: family, Probability: p})
	}
	sort.Slice(result.Families, func(i, j int) bool {
		if result.Families[i].Probability == result.Families[j].Probability {
			return result.Families[i].Family < result.Families[j].Family
		}
		return result.Families[i].Probability > result.Families[j].Probability
	})
	top, runner := result.Candidates[0], result.Candidates[1]
	result.TopCandidate, result.Probability = top.Model, top.Probability
	result.RunnerUpCandidate, result.RunnerUpProbability = runner.Model, runner.Probability
	result.RivalDominanceRatio = top.Probability / math.Max(runner.Probability, 1e-12)
	result.UnknownDominanceRatio = top.Probability / math.Max(result.UnknownProbability, 1e-12)
	result.Decision = "reject"
	switch {
	case top.Probability >= result.Thresholds.AbsoluteProbability && result.RivalDominanceRatio >= result.Thresholds.RivalDominance && result.UnknownDominanceRatio >= result.Thresholds.UnknownDominance:
		result.Decision, result.Prediction = "accept", top.Model
	case result.UnknownDominanceRatio < result.Thresholds.UnknownDominance:
		result.RejectReason = "outside_library_or_incompatible"
	case result.RivalDominanceRatio < result.Thresholds.RivalDominance:
		result.RejectReason = "insufficient_margin_over_rival"
	default:
		result.RejectReason = "below_absolute_probability_floor"
	}
	return result, nil
}
