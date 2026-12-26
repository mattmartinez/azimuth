package azimuth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var validRunIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// SuiteMeta describes a recognized benchmark suite in Azimuth's built-in registry.
type SuiteMeta struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Category      string `json:"category"` // "speed" | "fidelity" | "capability" | "long_context" | "custom"
	PrimaryMetric string `json:"primary_metric"`
	Direction     string `json:"direction"` // "higher" | "lower"
	Description   string `json:"description"`
	URL           string `json:"url,omitempty"`
}

// DefaultSuites returns the built-in catalog of respected local-LLM benchmark suites.
func DefaultSuites() []SuiteMeta {
	return []SuiteMeta{
		{
			ID:            "llama-bench",
			Label:         "llama-bench",
			Category:      "speed",
			PrimaryMetric: "tg_tok_s",
			Direction:     "higher",
			Description:   "Prompt processing (pp) and token generation (tg) throughput sweeps across context depths.",
			URL:           "https://github.com/ggml-org/llama.cpp/tree/master/tools/llama-bench",
		},
		{
			ID:            "inference-opt",
			Label:         "Inference Optimisation",
			Category:      "speed",
			PrimaryMetric: "c1_decode",
			Direction:     "higher",
			Description:   "Hill-climb serving benchmark (c1/cN decode, cold prefill, TTFT, startup, peak memory, long-context retrieval).",
			URL:           "https://github.com/sybil-solutions/inference-optimisation-skill",
		},
		{
			ID:            "kld",
			Label:         "KL Divergence (KLD)",
			Category:      "fidelity",
			PrimaryMetric: "mean_kld",
			Direction:     "lower",
			Description:   "Token-by-token logit divergence against a higher-precision reference (catches quant and KV cache damage).",
			URL:           "https://github.com/ggml-org/llama.cpp/tree/master/tools/perplexity",
		},
		{
			ID:            "ifeval",
			Label:         "IFEval",
			Category:      "capability",
			PrimaryMetric: "final_acc",
			Direction:     "higher",
			Description:   "Verifiable instruction-following accuracy (rule-scored, no LLM judge).",
			URL:           "https://ukgovernmentbeis.github.io/inspect_evals/evals/reasoning/ifeval/",
		},
		{
			ID:            "bfcl",
			Label:         "BFCL",
			Category:      "capability",
			PrimaryMetric: "accuracy",
			Direction:     "higher",
			Description:   "Berkeley Function Calling Leaderboard: tool-call JSON and argument accuracy.",
			URL:           "https://ukgovernmentbeis.github.io/inspect_evals/evals/assistants/bfcl/",
		},
		{
			ID:            "livecodebench",
			Label:         "LiveCodeBench",
			Category:      "capability",
			PrimaryMetric: "accuracy",
			Direction:     "higher",
			Description:   "Contamination-resistant competitive coding tasks scored via test execution.",
			URL:           "https://github.com/LiveCodeBench/LiveCodeBench",
		},
		{
			ID:            "ruler",
			Label:         "RULER",
			Category:      "long_context",
			PrimaryMetric: "accuracy",
			Direction:     "higher",
			Description:   "Synthetic long-context multi-hop retrieval and aggregation across fixed context lengths.",
			URL:           "https://github.com/NVIDIA/RULER",
		},
		{
			ID:            "swe26",
			Label:         "swe26",
			Category:      "capability",
			PrimaryMetric: "solve_rate",
			Direction:     "higher",
			Description:   "Held-out multi-turn software engineering benchmark scored by test execution.",
		},
		{
			ID:            "sregym",
			Label:         "SREGym",
			Category:      "capability",
			PrimaryMetric: "mitigation_rate",
			Direction:     "higher",
			Description:   "Kubernetes incident mitigation benchmark scored by live fault recovery.",
		},
		{
			ID:            "custom",
			Label:         "Custom Benchmark",
			Category:      "custom",
			PrimaryMetric: "score",
			Direction:     "higher",
			Description:   "User-defined or private workload run imported via canonical JSON or workbench JSONL.",
		},
	}
}

func LookupSuite(id string) SuiteMeta {
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, s := range DefaultSuites() {
		if s.ID == norm {
			return s
		}
	}
	return SuiteMeta{
		ID:            norm,
		Label:         id,
		Category:      "custom",
		PrimaryMetric: "score",
		Direction:     "higher",
		Description:   "Imported benchmark suite.",
	}
}

type RunHarness struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

type RunSubject struct {
	Model   string `json:"model,omitempty"`
	Engine  string `json:"engine,omitempty"`
	Backend string `json:"backend,omitempty"`
	Flags   string `json:"flags,omitempty"`
}

type RunConditions struct {
	Dataset      string            `json:"dataset,omitempty"`
	ContextLen   *int              `json:"context_len,omitempty"`
	PromptTokens *int              `json:"prompt_tokens,omitempty"`
	GenTokens    *int              `json:"gen_tokens,omitempty"`
	Depth        *int              `json:"depth,omitempty"`
	Temp         *float64          `json:"temp,omitempty"`
	Seed         *int              `json:"seed,omitempty"`
	SampleCount  *int              `json:"sample_count,omitempty"`
	TaskSet      string            `json:"task_set,omitempty"`
	Reference    string            `json:"reference,omitempty"`
	Scorer       string            `json:"scorer,omitempty"`
	Extra        map[string]string `json:"extra,omitempty"`
}

type RunArtifact struct {
	Format   string `json:"format"`
	Filename string `json:"filename,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Command  string `json:"command,omitempty"`
}

// TaskOutcome records pooled pass counts for one benchmark task or bug.
type TaskOutcome struct {
	Task   string `json:"task"`
	Passed int    `json:"passed"`
	Total  int    `json:"total"`
}

type RunMetric struct {
	Key         string            `json:"key"`
	Label       string            `json:"label"`
	Value       float64           `json:"value"`
	Stderr      *float64          `json:"stderr,omitempty"`
	CILow       *float64          `json:"ci_low,omitempty"`
	CIHigh      *float64          `json:"ci_high,omitempty"`
	Passed      *int              `json:"passed,omitempty"`
	Total       *int              `json:"total,omitempty"`
	Seeds       []float64         `json:"seeds,omitempty"`
	SeedOf      *int              `json:"seed_of,omitempty"`
	SeedCount   *int              `json:"seed_count,omitempty"`
	Unit        string            `json:"unit,omitempty"`
	Direction   string            `json:"direction"` // "higher" | "lower"
	SampleCount *int              `json:"sample_count,omitempty"`
	Dimensions  map[string]string `json:"dimensions,omitempty"`
}

// RunRecord is an immutable local receipt written by `azimuth import` under `<config-dir>/runs/`.
type RunRecord struct {
	SchemaVersion int           `json:"schema_version"`
	RunID         string        `json:"run_id"`
	Source        string        `json:"source"` // "imported" | "custom"
	Status        string        `json:"status"` // "completed" | "partial" | "failed"
	Suite         string        `json:"suite"`
	SuiteLabel    string        `json:"suite_label"`
	SuiteVersion  string        `json:"suite_version,omitempty"`
	Task          string        `json:"task"`
	ComparisonKey string        `json:"comparison_key"`
	Harness       RunHarness    `json:"harness"`
	Rig           string        `json:"rig,omitempty"`
	ExecutedAt    string        `json:"executed_at,omitempty"`
	ImportedAt    string        `json:"imported_at"`
	Subject       RunSubject    `json:"subject"`
	Conditions    RunConditions `json:"conditions"`
	Artifact      RunArtifact   `json:"artifact"`
	Metrics       []RunMetric   `json:"metrics"`
	PerTask       []TaskOutcome `json:"per_task,omitempty"`
}

// RunMetricDelta holds a verified apples-to-apples before/after comparison for one metric.
type RunMetricDelta struct {
	Key          string   `json:"key"`
	Label        string   `json:"label"`
	Unit         string   `json:"unit,omitempty"`
	Direction    string   `json:"direction"`
	Before       float64  `json:"before"`
	BeforeSE     *float64 `json:"before_stderr,omitempty"`
	BeforeCILow  *float64 `json:"before_ci_low,omitempty"`
	BeforeCIHigh *float64 `json:"before_ci_high,omitempty"`
	BeforePassed *int     `json:"before_passed,omitempty"`
	BeforeTotal  *int     `json:"before_total,omitempty"`
	After        float64  `json:"after"`
	AfterSE      *float64 `json:"after_stderr,omitempty"`
	AfterCILow   *float64 `json:"after_ci_low,omitempty"`
	AfterCIHigh  *float64 `json:"after_ci_high,omitempty"`
	AfterPassed  *int     `json:"after_passed,omitempty"`
	AfterTotal   *int     `json:"after_total,omitempty"`
	Delta        float64  `json:"delta"`
	DeltaPct     *float64 `json:"delta_pct,omitempty"`
	Improved     bool     `json:"improved"`
	WithinNoise  bool     `json:"within_noise"`
}

// CompiledRunResult attaches a run record plus its comparability check against a baseline run.
type CompiledRunResult struct {
	RunID           string           `json:"run_id"`
	Suite           string           `json:"suite"`
	SuiteLabel      string           `json:"suite_label"`
	SuiteVersion    string           `json:"suite_version,omitempty"`
	Task            string           `json:"task"`
	Source          string           `json:"source"` // "imported" | "custom"
	Status          string           `json:"status"`
	ComparisonKey   string           `json:"comparison_key"`
	BaselineRunID   *string          `json:"baseline_run_id,omitempty"`
	Comparable      bool             `json:"comparable"`
	MismatchReasons []string         `json:"mismatch_reasons"`
	Deltas          []RunMetricDelta `json:"deltas"`
	Metrics         []RunMetric      `json:"metrics"`
	PerTask         []TaskOutcome    `json:"per_task,omitempty"`
	BaselinePerTask []TaskOutcome    `json:"baseline_per_task,omitempty"`
}

func equalTrimFold(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// ComputeComparisonKey hashes the protocol fields that must match for two runs to be comparable.
// Experimental variables (model weights, quant, engine build, adapter, drafter) are intentionally excluded.
func ComputeComparisonKey(r *RunRecord) string {
	canon := map[string]any{
		"suite":         strings.ToLower(strings.TrimSpace(r.Suite)),
		"suite_version": strings.ToLower(strings.TrimSpace(r.SuiteVersion)),
		"task":          strings.ToLower(strings.TrimSpace(r.Task)),
		"rig":           strings.ToLower(strings.TrimSpace(r.Rig)),
		"dataset":       strings.ToLower(strings.TrimSpace(r.Conditions.Dataset)),
		"context_len":   r.Conditions.ContextLen,
		"prompt_tokens": r.Conditions.PromptTokens,
		"gen_tokens":    r.Conditions.GenTokens,
		"depth":         r.Conditions.Depth,
		"reference":     strings.ToLower(strings.TrimSpace(r.Conditions.Reference)),
		"scorer":        strings.ToLower(strings.TrimSpace(r.Conditions.Scorer)),
	}
	if ts := strings.TrimSpace(r.Conditions.TaskSet); ts != "" {
		// Fixed task-set suites (swe26, SREGym) compare rates across differing repeat/seed counts.
		canon["task_set"] = strings.ToLower(ts)
		for _, k := range []string{"thinking", "time_limit_s", "profile"} {
			if v := strings.TrimSpace(r.Conditions.Extra[k]); v != "" {
				canon["extra_"+k] = strings.ToLower(v)
			}
		}
	} else {
		canon["sample_count"] = r.Conditions.SampleCount
	}
	raw, _ := json.Marshal(canon)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// WilsonCI95Proportion returns the 95% Wilson score interval [low, high] in [0, 1].
func WilsonCI95Proportion(passed, total int) (float64, float64) {
	if total <= 0 {
		return 0, 0
	}
	if passed < 0 {
		passed = 0
	}
	if passed > total {
		passed = total
	}
	n := float64(total)
	p := float64(passed) / n
	const z = 1.959963984540054
	const z2 = z * z
	denom := 1.0 + z2/n
	center := (p + z2/(2.0*n)) / denom
	half := (z / denom) * math.Sqrt(p*(1.0-p)/n+z2/(4.0*n*n))
	lo := math.Max(0.0, center-half)
	hi := math.Min(1.0, center+half)
	return lo, hi
}

// WilsonCI95 returns the 95% Wilson score interval in percentage points, rounded to 0.1%.
func WilsonCI95(passed, total int) (float64, float64) {
	lo, hi := WilsonCI95Proportion(passed, total)
	return math.RoundToEven(lo*1000) / 10, math.RoundToEven(hi*1000) / 10
}

// StudentT95 returns the two-tailed 95% Student-t critical value for df degrees of freedom.
func StudentT95(df int) float64 {
	table := [...]float64{
		0, 12.706, 4.303, 3.182, 2.776, 2.571, 2.447, 2.365, 2.306, 2.262, 2.228,
		2.201, 2.179, 2.160, 2.145, 2.131, 2.120, 2.110, 2.101, 2.093, 2.086,
		2.080, 2.074, 2.069, 2.064, 2.060, 2.056, 2.052, 2.048, 2.045, 2.042,
	}
	if df <= 0 {
		return 1.959963984540054
	}
	if df < len(table) {
		return table[df]
	}
	return 1.959963984540054
}

// newcombeWilsonWithinNoise reports whether the Newcombe-Wilson 95% CI for p2 - p1 includes zero.
func newcombeWilsonWithinNoise(pass1, tot1, pass2, tot2 int) bool {
	if tot1 <= 0 || tot2 <= 0 {
		return false
	}
	p1 := float64(pass1) / float64(tot1)
	p2 := float64(pass2) / float64(tot2)
	l1, u1 := WilsonCI95Proportion(pass1, tot1)
	l2, u2 := WilsonCI95Proportion(pass2, tot2)
	diff := p2 - p1
	lo := diff - math.Sqrt((p2-l2)*(p2-l2)+(u1-p1)*(u1-p1))
	hi := diff + math.Sqrt((u2-p2)*(u2-p2)+(p1-l1)*(p1-l1))
	return lo <= 0 && hi >= 0
}

// CompareRuns enforces mechanical apples-to-apples checks between a baseline and candidate run.
func CompareRuns(baseline, candidate *RunRecord) (bool, []string, []RunMetricDelta) {
	if baseline == nil || candidate == nil {
		return false, []string{"no baseline run attached"}, []RunMetricDelta{}
	}
	reasons := []string{}
	if baseline.Status != "completed" {
		reasons = append(reasons, fmt.Sprintf("baseline run status is %s", baseline.Status))
	}
	if candidate.Status != "completed" {
		reasons = append(reasons, fmt.Sprintf("candidate run status is %s", candidate.Status))
	}
	if !equalTrimFold(baseline.Suite, candidate.Suite) {
		reasons = append(reasons, fmt.Sprintf("suite %s vs %s", baseline.Suite, candidate.Suite))
	}
	if !equalTrimFold(baseline.SuiteVersion, candidate.SuiteVersion) {
		reasons = append(reasons, fmt.Sprintf("suite version %q vs %q", baseline.SuiteVersion, candidate.SuiteVersion))
	}
	if !equalTrimFold(baseline.Task, candidate.Task) {
		reasons = append(reasons, fmt.Sprintf("task %s vs %s", baseline.Task, candidate.Task))
	}
	if !equalTrimFold(baseline.Rig, candidate.Rig) {
		reasons = append(reasons, fmt.Sprintf("rig %q vs %q", baseline.Rig, candidate.Rig))
	}
	if !equalTrimFold(baseline.Conditions.Dataset, candidate.Conditions.Dataset) {
		reasons = append(reasons, fmt.Sprintf("dataset %q vs %q", baseline.Conditions.Dataset, candidate.Conditions.Dataset))
	}
	if !equalTrimFold(baseline.Conditions.Reference, candidate.Conditions.Reference) {
		reasons = append(reasons, fmt.Sprintf("reference %q vs %q", baseline.Conditions.Reference, candidate.Conditions.Reference))
	}
	if !equalTrimFold(baseline.Conditions.Scorer, candidate.Conditions.Scorer) {
		reasons = append(reasons, fmt.Sprintf("scorer %q vs %q", baseline.Conditions.Scorer, candidate.Conditions.Scorer))
	}
	checkInt := func(name string, a, b *int) {
		if a == nil && b == nil {
			return
		}
		if a == nil || b == nil {
			reasons = append(reasons, fmt.Sprintf("%s missing on one run", name))
			return
		}
		if *a != *b {
			reasons = append(reasons, fmt.Sprintf("%s %d vs %d", name, *a, *b))
		}
	}
	checkInt("ctx", baseline.Conditions.ContextLen, candidate.Conditions.ContextLen)
	checkInt("depth", baseline.Conditions.Depth, candidate.Conditions.Depth)
	checkInt("prompt_tokens", baseline.Conditions.PromptTokens, candidate.Conditions.PromptTokens)
	checkInt("gen_tokens", baseline.Conditions.GenTokens, candidate.Conditions.GenTokens)

	hasTaskSet := strings.TrimSpace(baseline.Conditions.TaskSet) != "" || strings.TrimSpace(candidate.Conditions.TaskSet) != ""
	if hasTaskSet {
		if !equalTrimFold(baseline.Conditions.TaskSet, candidate.Conditions.TaskSet) {
			reasons = append(reasons, "task set differs")
		}
		for _, k := range []string{"thinking", "time_limit_s", "profile"} {
			bv := strings.TrimSpace(baseline.Conditions.Extra[k])
			cv := strings.TrimSpace(candidate.Conditions.Extra[k])
			if (bv != "" || cv != "") && !equalTrimFold(bv, cv) {
				if bv == "" {
					bv = "unset"
				}
				if cv == "" {
					cv = "unset"
				}
				reasons = append(reasons, fmt.Sprintf("%s %s vs %s", k, bv, cv))
			}
		}
	} else {
		checkInt("samples", baseline.Conditions.SampleCount, candidate.Conditions.SampleCount)
	}

	if len(reasons) > 0 {
		return false, reasons, []RunMetricDelta{}
	}

	baseByKey := map[string]RunMetric{}
	for _, m := range baseline.Metrics {
		mk := metricMatchKey(m)
		if _, exists := baseByKey[mk]; !exists {
			baseByKey[mk] = m
		}
	}

	deltas := []RunMetricDelta{}
	seenCand := map[string]bool{}
	for _, cm := range candidate.Metrics {
		mk := metricMatchKey(cm)
		if seenCand[mk] {
			continue
		}
		seenCand[mk] = true
		bm, ok := baseByKey[mk]
		if !ok || bm.Unit != cm.Unit {
			continue
		}
		diff := cm.Value - bm.Value
		var pct *float64
		if math.Abs(bm.Value) > 1e-12 {
			p := math.RoundToEven((diff/math.Abs(bm.Value))*1000) / 10
			pct = &p
		}
		improved := diff > 0
		if cm.Direction == "lower" {
			improved = diff < 0
		}

		withinNoise := false
		if bm.Passed != nil && bm.Total != nil && *bm.Total > 0 && cm.Passed != nil && cm.Total != nil && *cm.Total > 0 {
			withinNoise = newcombeWilsonWithinNoise(*bm.Passed, *bm.Total, *cm.Passed, *cm.Total)
		} else if bm.Stderr != nil && cm.Stderr != nil {
			comb := math.Sqrt((*bm.Stderr)*(*bm.Stderr) + (*cm.Stderr)*(*cm.Stderr))
			crit := 1.959963984540054
			if bm.SeedCount != nil && cm.SeedCount != nil && *bm.SeedCount >= 2 && *cm.SeedCount >= 2 {
				df := *bm.SeedCount + *cm.SeedCount - 2
				crit = StudentT95(df)
			}
			if comb > 0 && math.Abs(diff) <= crit*comb {
				withinNoise = true
			}
		} else if bm.Stderr != nil && bm.SeedCount != nil && *bm.SeedCount >= 2 && (cm.SeedCount == nil || *cm.SeedCount == 1) {
			// Comparing 1 candidate seed against a multi-seed baseline: predict single-seed spread from baseline SD.
			sd := (*bm.Stderr) * math.Sqrt(float64(*bm.SeedCount))
			comb := math.Sqrt((*bm.Stderr)*(*bm.Stderr) + sd*sd)
			if comb > 0 && math.Abs(diff) <= StudentT95(*bm.SeedCount-1)*comb {
				withinNoise = true
			}
		} else if cm.Stderr != nil && cm.SeedCount != nil && *cm.SeedCount >= 2 && (bm.SeedCount == nil || *bm.SeedCount == 1) {
			sd := (*cm.Stderr) * math.Sqrt(float64(*cm.SeedCount))
			comb := math.Sqrt((*cm.Stderr)*(*cm.Stderr) + sd*sd)
			if comb > 0 && math.Abs(diff) <= StudentT95(*cm.SeedCount-1)*comb {
				withinNoise = true
			}
		}

		deltas = append(deltas, RunMetricDelta{
			Key:          cm.Key,
			Label:        cm.Label,
			Unit:         cm.Unit,
			Direction:    cm.Direction,
			Before:       bm.Value,
			BeforeSE:     bm.Stderr,
			BeforeCILow:  bm.CILow,
			BeforeCIHigh: bm.CIHigh,
			BeforePassed: bm.Passed,
			BeforeTotal:  bm.Total,
			After:        cm.Value,
			AfterSE:      cm.Stderr,
			AfterCILow:   cm.CILow,
			AfterCIHigh:  cm.CIHigh,
			AfterPassed:  cm.Passed,
			AfterTotal:   cm.Total,
			Delta:        math.RoundToEven(diff*10000) / 10000,
			DeltaPct:     pct,
			Improved:     improved && !withinNoise && math.Abs(diff) > 1e-12,
			WithinNoise:  withinNoise,
		})
	}
	return true, []string{}, deltas
}

func metricMatchKey(m RunMetric) string {
	if len(m.Dimensions) == 0 {
		return m.Key
	}
	keys := make([]string, 0, len(m.Dimensions))
	for k := range m.Dimensions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(m.Key)
	for _, k := range keys {
		b.WriteByte('|')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(m.Dimensions[k])
	}
	return b.String()
}

// BinomialStderr returns sqrt(p*(1-p)/n) scaled to percentage points if isPct is true.
func BinomialStderr(rate float64, n int, isPct bool) *float64 {
	if n <= 0 {
		return nil
	}
	p := rate
	if isPct {
		p = rate / 100.0
	}
	if p < 0 || p > 1 {
		return nil
	}
	se := math.Sqrt(p * (1.0 - p) / float64(n))
	if isPct {
		se *= 100.0
	}
	rounded := math.RoundToEven(se*100) / 100
	return &rounded
}

// LoadRunsDir loads all JSON run receipts from `<config-dir>/runs/`.
func LoadRunsDir(runsDir string) (map[string]RunRecord, error) {
	out := map[string]RunRecord{}
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		full := filepath.Join(runsDir, e.Name())
		data, err := os.ReadFile(full)
		if err != nil {
			return nil, fmt.Errorf("reading run %s: %w", e.Name(), err)
		}
		var rec RunRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			return nil, fmt.Errorf("parsing run %s: %w", e.Name(), err)
		}
		if err := ValidateRunRecord(&rec); err != nil {
			return nil, fmt.Errorf("invalid run %s: %w", e.Name(), err)
		}
		if _, dup := out[rec.RunID]; dup {
			return nil, fmt.Errorf("duplicate run_id %q in %s", rec.RunID, e.Name())
		}
		if rec.ComparisonKey == "" {
			rec.ComparisonKey = ComputeComparisonKey(&rec)
		}
		out[rec.RunID] = rec
	}
	return out, nil
}

// IsValidRunID enforces a safe single-segment identifier with no path traversal.
func IsValidRunID(id string) bool {
	if !validRunIDRe.MatchString(id) {
		return false
	}
	return !strings.Contains(id, "..")
}

// ValidateRunRecord checks structural and security integrity for a RunRecord.
func ValidateRunRecord(r *RunRecord) error {
	if r.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported run schema_version %d (expected %d)", r.SchemaVersion, SchemaVersion)
	}
	if !IsValidRunID(r.RunID) {
		return fmt.Errorf("invalid run_id %q (must match [A-Za-z0-9][A-Za-z0-9._-]* with no '..')", r.RunID)
	}
	if r.Source != "imported" && r.Source != "custom" {
		return fmt.Errorf("invalid source %q (expected imported|custom)", r.Source)
	}
	if strings.TrimSpace(r.Suite) == "" {
		return fmt.Errorf("missing suite")
	}
	if strings.TrimSpace(r.Task) == "" {
		return fmt.Errorf("missing task")
	}
	switch r.Status {
	case "completed", "partial", "failed":
	default:
		return fmt.Errorf("invalid status %q (expected completed|partial|failed)", r.Status)
	}
	if len(r.Metrics) == 0 && r.Status == "completed" {
		return fmt.Errorf("completed run must contain at least one metric")
	}
	for i, m := range r.Metrics {
		if strings.TrimSpace(m.Key) == "" {
			return fmt.Errorf("metrics[%d] missing key", i)
		}
		if m.Direction != "higher" && m.Direction != "lower" {
			return fmt.Errorf("metrics[%d] (%s) invalid direction %q (expected higher|lower)", i, m.Key, m.Direction)
		}
	}
	return nil
}
