package azimuth

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ImportOptions configures `azimuth import`.
type ImportOptions struct {
	InputPath  string
	InputPaths []string
	ConfigDir  string
	Format     string // "auto" | "llama-bench" | "kld" | "inspect" | "inference-ledger" | "kiln-run" | "swe26" | "sregym" | "canonical"
	RunName    string // optional run selector for ledgers, KILN runs, and swe26 or sregym JSONL (exact, comma-separated, or glob)
	RunID      string // optional explicit run_id override
	Rig        string
	Model      string // selects rows by model for swe26 and sregym JSONL, names the model for every other format
	Label      string // names the receipt's model, needed when pooled seeds use different model names
	Engine     string // names the receipt's engine, needed when pooled seeds use different engine builds
	Thinking   string // thinking level, when the source didn't record it
	TimeLimit  int    // seconds per task, when the source didn't record it
	Dataset    string
	Reference  string
	Context    *int
	Command    string
	Force      bool
}

// ImportResult reports what `azimuth import` parsed and wrote.
type ImportResult struct {
	Record        RunRecord `json:"record"`
	OutputPath    string    `json:"output_path"`
	Duplicate     bool      `json:"duplicate"`
	Updated       bool      `json:"updated"`
	AvailableRuns []string  `json:"available_runs,omitempty"`
	Notes         []string  `json:"notes,omitempty"` // why a receipt is partial
}

// ImportArtifact parses one or more supported benchmark output files and writes an immutable RunRecord under `<config-dir>/runs/`.
func ImportArtifact(opts ImportOptions) (*ImportResult, error) {
	paths := make([]string, 0, 1+len(opts.InputPaths))
	if len(opts.InputPaths) > 0 {
		paths = append(paths, opts.InputPaths...)
	} else if strings.TrimSpace(opts.InputPath) != "" {
		paths = append(paths, opts.InputPath)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("at least one input file path is required")
	}

	raw, err := os.ReadFile(paths[0])
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", paths[0], err)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("input file %s is empty", paths[0])
	}

	sum := sha256.Sum256(raw)
	shaHex := hex.EncodeToString(sum[:])
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" || format == "auto" {
		format = detectArtifactFormat(paths[0], raw)
	}
	if format == "kiln" {
		format = "kiln-run"
	}
	multiSupported := format == "kiln-run" || format == "swe26" || format == "sregym"
	if len(paths) > 1 && !multiSupported {
		return nil, fmt.Errorf("format %q expects 1 input file, got %d", format, len(paths))
	}

	var rec *RunRecord
	var availableRuns, notes []string
	switch format {
	case "llama-bench":
		rec, err = parseLlamaBenchJSON(raw)
	case "kld":
		rec, err = parseLlamaPerplexityKLD(raw)
	case "inspect":
		rec, err = parseInspectLog(raw)
	case "inference-ledger", "ledger":
		format = "inference-ledger"
		var rowSHA string
		rec, rowSHA, availableRuns, err = parseInferenceLedger(raw, opts.RunName)
		if rowSHA != "" {
			shaHex = rowSHA
		}
	case "kiln-run", "swe26", "sregym":
		var runs []examRun
		harness := format
		if format == "kiln-run" {
			harness = "kiln"
			runs, availableRuns, err = readKilnRuns(paths, opts.RunName)
		} else {
			runs, availableRuns, err = readRowRuns(paths, format, opts.RunName, opts.Model)
		}
		if err == nil {
			rec, shaHex, notes, err = poolExamRuns(harness, runs, opts)
		}
	case "canonical":
		rec, err = parseCanonicalRunJSON(raw)
	default:
		return nil, fmt.Errorf("unrecognized benchmark format %q (supported: llama-bench, kld, inspect, inference-ledger, kiln-run, swe26, sregym, canonical)", format)
	}
	if err != nil {
		return nil, fmt.Errorf("importing %s as %s: %w", filepath.Base(paths[0]), format, err)
	}

	if opts.Rig != "" {
		rec.Rig = opts.Rig
	}
	if opts.Model != "" && format != "swe26" && format != "sregym" {
		rec.Subject.Model = opts.Model
	}
	if opts.Label != "" {
		rec.Subject.Model = opts.Label
	}
	if opts.Engine != "" {
		rec.Subject.Engine = opts.Engine
	}
	if opts.Thinking != "" || opts.TimeLimit > 0 {
		if rec.Conditions.Extra == nil {
			rec.Conditions.Extra = map[string]string{}
		}
		if opts.Thinking != "" {
			rec.Conditions.Extra["thinking"] = opts.Thinking
		}
		if opts.TimeLimit > 0 {
			rec.Conditions.Extra["time_limit_s"] = strconv.Itoa(opts.TimeLimit)
		}
	}
	if opts.Dataset != "" {
		rec.Conditions.Dataset = opts.Dataset
	}
	if opts.Reference != "" {
		rec.Conditions.Reference = opts.Reference
	}
	if opts.Context != nil && *opts.Context > 0 {
		rec.Conditions.ContextLen = opts.Context
	}
	if opts.Command != "" {
		rec.Artifact.Command = opts.Command
	}
	if strings.TrimSpace(opts.RunID) != "" {
		rec.RunID = strings.TrimSpace(opts.RunID)
	}

	if rec.RunID == "" {
		rec.RunID = "run-" + shaHex[:12]
	}
	if format == "canonical" {
		// Canonical JSON is always operator/custom-supplied and cannot claim the harness IMPORTED badge.
		rec.Source = "custom"
	} else {
		rec.Source = "imported"
	}
	if rec.SuiteLabel == "" {
		rec.SuiteLabel = LookupSuite(rec.Suite).Label
	}
	rec.ImportedAt = isoNow()
	rec.Artifact.Format = format
	if len(paths) == 1 {
		rec.Artifact.Filename = filepath.Base(paths[0])
	} else {
		rec.Artifact.Filename = fmt.Sprintf("%s (+%d more)", filepath.Base(paths[0]), len(paths)-1)
	}
	rec.Artifact.SHA256 = shaHex
	rec.ComparisonKey = ComputeComparisonKey(rec)

	if err := ValidateRunRecord(rec); err != nil {
		return nil, err
	}

	runsDir := filepath.Join(opts.ConfigDir, "runs")
	outPath := filepath.Join(runsDir, rec.RunID+".json")

	updated := false
	if existingBytes, rerr := os.ReadFile(outPath); rerr == nil {
		var existing RunRecord
		if json.Unmarshal(existingBytes, &existing) == nil && recordsEqualIgnoringImportedAt(existing, *rec) {
			return &ImportResult{
				Record:        existing,
				OutputPath:    outPath,
				Duplicate:     true,
				Updated:       false,
				AvailableRuns: availableRuns,
				Notes:         notes,
			}, nil
		}
		if !opts.Force {
			return nil, fmt.Errorf("run %s already exists at %s with different metadata or content (use --force to update)", rec.RunID, outPath)
		}
		updated = true
	}

	if err := AtomicWriteJSON(outPath, rec); err != nil {
		return nil, fmt.Errorf("writing run record %s: %w", outPath, err)
	}
	return &ImportResult{
		Record:        *rec,
		OutputPath:    outPath,
		Duplicate:     false,
		Updated:       updated,
		AvailableRuns: availableRuns,
		Notes:         notes,
	}, nil
}

func recordsEqualIgnoringImportedAt(a, b RunRecord) bool {
	a.ImportedAt = ""
	b.ImportedAt = ""
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ab, bb)
}

func detectArtifactFormat(path string, raw []byte) string {
	if len(raw) >= 4 && raw[0] == 'P' && raw[1] == 'K' && raw[2] == 0x03 && raw[3] == 0x04 {
		return "inspect"
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var arr []map[string]any
		if json.Unmarshal(trimmed, &arr) == nil && len(arr) > 0 {
			if _, hasAvg := arr[0]["avg_ts"]; hasAvg {
				return "llama-bench"
			}
		}
	}
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var obj map[string]any
		if json.Unmarshal(trimmed, &obj) == nil {
			if _, hasEval := obj["eval"]; hasEval {
				if _, hasRes := obj["results"]; hasRes {
					return "inspect"
				}
			}
			if isKilnRunObject(obj) {
				return "kiln-run"
			}
			// Canonical JSON can name any suite, so check it before the row formats.
			if _, hasSuite := obj["suite"]; hasSuite {
				if _, hasMetrics := obj["metrics"]; hasMetrics {
					return "canonical"
				}
			}
			if suite := detectJSONLRowFormat(obj); suite != "" {
				return suite
			}
			if isInferenceLedgerObject(obj) {
				return "inference-ledger"
			}
		} else {
			// Check newline-delimited JSONL (swe26, sregym, or inference-optimisation ledger.jsonl).
			for _, line := range bytes.Split(trimmed, []byte("\n")) {
				line = bytes.TrimSpace(line)
				if len(line) == 0 || line[0] != '{' {
					continue
				}
				var row map[string]any
				if json.Unmarshal(line, &row) == nil {
					if suite := detectJSONLRowFormat(row); suite != "" {
						return suite
					}
					if isInferenceLedgerObject(row) {
						return "inference-ledger"
					}
				}
				break
			}
		}
	}
	text := string(raw)
	if kldMeanRe.MatchString(text) || pplFinalRe.MatchString(text) || kldSameTopRe.MatchString(text) {
		return "kld"
	}
	if strings.HasSuffix(strings.ToLower(path), ".eval") {
		return "inspect"
	}
	return "unknown"
}

// --- 1. llama-bench JSON importer ---

type llamaBenchRow struct {
	BuildCommit   string    `json:"build_commit"`
	BuildNumber   int       `json:"build_number"`
	Backends      string    `json:"backends"`
	GPUInfo       string    `json:"gpu_info"`
	ModelFilename string    `json:"model_filename"`
	ModelType     string    `json:"model_type"`
	ModelSize     int64     `json:"model_size"`
	NGPULayers    int       `json:"n_gpu_layers"`
	NThreads      int       `json:"n_threads"`
	TypeK         string    `json:"type_k"`
	TypeV         string    `json:"type_v"`
	FlashAttn     any       `json:"flash_attn"`
	NPrompt       int       `json:"n_prompt"`
	NGen          int       `json:"n_gen"`
	NDepth        int       `json:"n_depth"`
	AvgTS         float64   `json:"avg_ts"`
	StddevTS      float64   `json:"stddev_ts"`
	SamplesTS     []float64 `json:"samples_ts"`
	TestTime      string    `json:"test_time"`
}

func parseLlamaBenchJSON(raw []byte) (*RunRecord, error) {
	var rows []llamaBenchRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("llama-bench JSON array is empty")
	}

	// Refuse mixed multi-model files so metrics are never silently misattributed to row 0's model.
	modelsSeen := map[string]bool{}
	var validRows []llamaBenchRow
	varyNGL, varyThreads, varyKV := false, false, false
	first := rows[0]
	for _, r := range rows {
		if r.NPrompt <= 0 && r.NGen <= 0 {
			continue
		}
		key := strings.TrimSpace(r.ModelFilename + "|" + r.ModelType)
		if key != "|" {
			modelsSeen[key] = true
		}
		if r.NGPULayers != first.NGPULayers {
			varyNGL = true
		}
		if r.NThreads != first.NThreads {
			varyThreads = true
		}
		if r.TypeK != first.TypeK || r.TypeV != first.TypeV {
			varyKV = true
		}
		validRows = append(validRows, r)
	}
	if len(validRows) == 0 {
		return nil, fmt.Errorf("llama-bench JSON contains no rows with n_prompt > 0 or n_gen > 0")
	}
	if len(modelsSeen) > 1 {
		return nil, fmt.Errorf("llama-bench JSON contains %d distinct models; split per model before importing", len(modelsSeen))
	}

	first = validRows[0]
	model := first.ModelType
	if first.ModelFilename != "" {
		base := filepath.Base(first.ModelFilename)
		if model != "" && !strings.Contains(strings.ToLower(base), strings.ToLower(model)) {
			model = base + " (" + model + ")"
		} else {
			model = base
		}
	}
	engine := "llama.cpp"
	if first.BuildCommit != "" {
		commit := first.BuildCommit
		if len(commit) > 10 {
			commit = commit[:10]
		}
		engine = fmt.Sprintf("llama.cpp (%s)", commit)
	} else if first.BuildNumber > 0 {
		engine = fmt.Sprintf("llama.cpp b%d", first.BuildNumber)
	}

	var flagParts []string
	if first.TypeK != "" && !varyKV {
		flagParts = append(flagParts, "kv_k="+first.TypeK)
	}
	if first.TypeV != "" && !varyKV {
		flagParts = append(flagParts, "kv_v="+first.TypeV)
	}
	if first.NGPULayers != 0 && !varyNGL {
		flagParts = append(flagParts, fmt.Sprintf("ngl=%d", first.NGPULayers))
	}
	if first.FlashAttn != nil && asBool(first.FlashAttn) {
		flagParts = append(flagParts, "fa=1")
	}

	metrics := make([]RunMetric, 0, len(validRows))
	var taskParts []string
	var maxDepth, firstPP, firstTG int
	totalReps := 0
	for _, r := range validRows {
		var key, label, tag string
		dims := map[string]string{"depth": strconv.Itoa(r.NDepth)}
		switch {
		case r.NPrompt > 0 && r.NGen > 0:
			key = "pg_tok_s"
			label = fmt.Sprintf("Combined pp%d+tg%d", r.NPrompt, r.NGen)
			tag = fmt.Sprintf("pg%d+%d", r.NPrompt, r.NGen)
			dims["phase"] = "pg"
			dims["np"] = strconv.Itoa(r.NPrompt)
			dims["ng"] = strconv.Itoa(r.NGen)
		case r.NGen > 0:
			key = "tg_tok_s"
			label = fmt.Sprintf("Decode tg%d", r.NGen)
			tag = fmt.Sprintf("tg%d", r.NGen)
			dims["phase"] = "tg"
			dims["n"] = strconv.Itoa(r.NGen)
			if firstTG == 0 {
				firstTG = r.NGen
			}
		default:
			key = "pp_tok_s"
			label = fmt.Sprintf("Prefill pp%d", r.NPrompt)
			tag = fmt.Sprintf("pp%d", r.NPrompt)
			dims["phase"] = "pp"
			dims["n"] = strconv.Itoa(r.NPrompt)
			if firstPP == 0 {
				firstPP = r.NPrompt
			}
		}
		if r.NDepth > 0 {
			label += fmt.Sprintf(" @ %d ctx", r.NDepth)
			tag += fmt.Sprintf("@d%d", r.NDepth)
			if r.NDepth > maxDepth {
				maxDepth = r.NDepth
			}
		}
		if varyNGL {
			dims["ngl"] = strconv.Itoa(r.NGPULayers)
			label += fmt.Sprintf(" (ngl=%d)", r.NGPULayers)
		}
		if varyThreads {
			dims["threads"] = strconv.Itoa(r.NThreads)
			label += fmt.Sprintf(" (t=%d)", r.NThreads)
		}
		if varyKV {
			dims["kv"] = r.TypeK + "/" + r.TypeV
			label += fmt.Sprintf(" (%s/%s)", r.TypeK, r.TypeV)
		}
		taskParts = append(taskParts, tag)

		// Convert sample standard deviation into standard error of the mean (stddev / sqrt(n))
		var se *float64
		var reps *int
		nReps := len(r.SamplesTS)
		if nReps > 0 {
			reps = intPtr(nReps)
			if totalReps == 0 {
				totalReps = nReps
			}
		}
		if r.StddevTS > 0 {
			seVal := r.StddevTS
			if nReps > 1 {
				seVal = r.StddevTS / math.Sqrt(float64(nReps))
			}
			v := math.RoundToEven(seVal*100) / 100
			se = &v
		}

		metrics = append(metrics, RunMetric{
			Key:         key,
			Label:       label,
			Value:       math.RoundToEven(r.AvgTS*100) / 100,
			Stderr:      se,
			Unit:        "tok/s",
			Direction:   "higher",
			SampleCount: reps,
			Dimensions:  dims,
		})
	}

	sort.Strings(taskParts)
	cond := RunConditions{}
	if firstPP > 0 {
		cond.PromptTokens = intPtr(firstPP)
	}
	if firstTG > 0 {
		cond.GenTokens = intPtr(firstTG)
	}
	if maxDepth > 0 {
		cond.Depth = intPtr(maxDepth)
	}
	if totalReps > 0 {
		cond.SampleCount = intPtr(totalReps)
	}

	return &RunRecord{
		SchemaVersion: SchemaVersion,
		Source:        "imported",
		Status:        "completed",
		Suite:         "llama-bench",
		SuiteLabel:    "llama-bench",
		Task:          strings.Join(taskParts, "+"),
		Harness:       RunHarness{Name: "llama-bench", Version: first.BuildCommit},
		Rig:           first.GPUInfo,
		ExecutedAt:    first.TestTime,
		Subject: RunSubject{
			Model:   model,
			Engine:  engine,
			Backend: first.Backends,
			Flags:   strings.Join(flagParts, " "),
		},
		Conditions: cond,
		Metrics:    metrics,
	}, nil
}

// --- 2. llama-perplexity KLD text importer ---
// Matches real llama.cpp tools/perplexity/perplexity.cpp output (aligned spacing + ± or +/-):
//   Mean    KLD:   0.012686 ±   0.000122
//   Median  KLD:   0.008100
//   99.0%   KLD:   0.145000
//   Same top p:  91.901 ± 0.073 %
//   Final estimate: PPL = 6.4123 +/- 0.0412
//   perplexity: computing over 64 chunks, n_ctx=512

var (
	pplFinalRe     = regexp.MustCompile(`Final estimate:\s*PPL\s*=\s*([0-9]+(?:\.[0-9]+)?)\s*(?:\+/-|±)\s*([0-9]+(?:\.[0-9]+)?)`)
	kldMeanRe      = regexp.MustCompile(`Mean\s+KLD:\s*([0-9]+(?:\.[0-9]+)?)(?:\s*(?:\+/-|±)\s*([0-9]+(?:\.[0-9]+)?))?`)
	kldMedianRe    = regexp.MustCompile(`Median\s+KLD:\s*([0-9]+(?:\.[0-9]+)?)`)
	kldP99Re       = regexp.MustCompile(`(?:99\.0%|p99)\s+KLD:\s*([0-9]+(?:\.[0-9]+)?)`)
	kldSameTopRe   = regexp.MustCompile(`Same top(?:\s+p|-1):\s*([0-9]+(?:\.[0-9]+)?)(?:\s*(?:\+/-|±)\s*([0-9]+(?:\.[0-9]+)?))?\s*%`)
	kldComputingRe = regexp.MustCompile(`(?i)(?:perplexity:\s*)?(?:computing|calculating)[^\n]*?\b(\d+)\s+chunks?\b[^\n]*?(?:\bn_ctx\s*=\s*(\d+)|\b(\d+)\s+tokens?)?`)
	kldLineCtxRe   = regexp.MustCompile(`(?i)\bn_ctx\s*=\s*(\d+)`)
)

func parseLlamaPerplexityKLD(raw []byte) (*RunRecord, error) {
	text := string(raw)
	var metrics []RunMetric

	if m := kldMeanRe.FindStringSubmatch(text); len(m) >= 2 {
		val, _ := strconv.ParseFloat(m[1], 64)
		var se *float64
		if len(m) >= 3 && m[2] != "" {
			if f, err := strconv.ParseFloat(m[2], 64); err == nil {
				v := math.RoundToEven(f*1000000) / 1000000
				se = &v
			}
		}
		metrics = append(metrics, RunMetric{
			Key:       "mean_kld",
			Label:     "Mean KLD",
			Value:     math.RoundToEven(val*1000000) / 1000000,
			Stderr:    se,
			Unit:      "nats",
			Direction: "lower",
		})
	}
	if m := kldMedianRe.FindStringSubmatch(text); len(m) >= 2 {
		val, _ := strconv.ParseFloat(m[1], 64)
		metrics = append(metrics, RunMetric{
			Key:       "median_kld",
			Label:     "Median KLD",
			Value:     math.RoundToEven(val*1000000) / 1000000,
			Unit:      "nats",
			Direction: "lower",
		})
	}
	if m := kldP99Re.FindStringSubmatch(text); len(m) >= 2 {
		val, _ := strconv.ParseFloat(m[1], 64)
		metrics = append(metrics, RunMetric{
			Key:       "p99_kld",
			Label:     "p99 KLD",
			Value:     math.RoundToEven(val*1000000) / 1000000,
			Unit:      "nats",
			Direction: "lower",
		})
	}
	if m := kldSameTopRe.FindStringSubmatch(text); len(m) >= 2 {
		val, _ := strconv.ParseFloat(m[1], 64)
		var se *float64
		if len(m) >= 3 && m[2] != "" {
			if f, err := strconv.ParseFloat(m[2], 64); err == nil {
				v := math.RoundToEven(f*1000) / 1000
				se = &v
			}
		}
		metrics = append(metrics, RunMetric{
			Key:       "same_top1_pct",
			Label:     "Same top-1",
			Value:     math.RoundToEven(val*1000) / 1000,
			Stderr:    se,
			Unit:      "%",
			Direction: "higher",
		})
	}
	if m := pplFinalRe.FindStringSubmatch(text); len(m) >= 3 {
		val, _ := strconv.ParseFloat(m[1], 64)
		seVal, _ := strconv.ParseFloat(m[2], 64)
		se := math.RoundToEven(seVal*10000) / 10000
		metrics = append(metrics, RunMetric{
			Key:       "ppl",
			Label:     "Perplexity",
			Value:     math.RoundToEven(val*10000) / 10000,
			Stderr:    &se,
			Unit:      "ppl",
			Direction: "lower",
		})
	}

	if len(metrics) == 0 {
		return nil, fmt.Errorf("no KLD or PPL metrics found in llama-perplexity output")
	}

	cond := RunConditions{}
	if m := kldComputingRe.FindStringSubmatch(text); len(m) >= 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			cond.SampleCount = intPtr(n)
		}
		ctxStr := ""
		if len(m) >= 3 && m[2] != "" {
			ctxStr = m[2]
		} else if len(m) >= 4 && m[3] != "" {
			ctxStr = m[3]
		}
		if ctxStr != "" {
			if ctx, err := strconv.Atoi(ctxStr); err == nil && ctx > 0 {
				cond.ContextLen = intPtr(ctx)
			}
		}
	}
	// Only fall back to standalone n_ctx= lines that are NOT llama_context banner lines
	if cond.ContextLen == nil {
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "llama_context:") {
				continue
			}
			if m := kldLineCtxRe.FindStringSubmatch(line); len(m) >= 2 {
				if ctx, err := strconv.Atoi(m[1]); err == nil && ctx > 0 {
					cond.ContextLen = intPtr(ctx)
					break
				}
			}
		}
	}

	return &RunRecord{
		SchemaVersion: SchemaVersion,
		Source:        "imported",
		Status:        "completed",
		Suite:         "kld",
		SuiteLabel:    "KL Divergence (KLD)",
		Task:          "kl-divergence",
		Harness:       RunHarness{Name: "llama-perplexity"},
		Conditions:    cond,
		Metrics:       metrics,
	}, nil
}

// --- 3. Inspect AI (.eval zip or .json log) importer ---

type inspectLogDoc struct {
	Version int    `json:"version"`
	Status  string `json:"status"`
	Eval    struct {
		RunID       string `json:"run_id"`
		Created     string `json:"created"`
		Task        string `json:"task"`
		TaskVersion any    `json:"task_version"`
		Model       string `json:"model"`
		Dataset     struct {
			Name    string `json:"name"`
			Samples int    `json:"samples"`
		} `json:"dataset"`
		Config struct {
			Limit       any      `json:"limit"`
			Epochs      int      `json:"epochs"`
			Temperature *float64 `json:"temperature"`
			Seed        *int     `json:"seed"`
		} `json:"config"`
		Packages map[string]string `json:"packages"`
	} `json:"eval"`
	Results struct {
		TotalSamples     int `json:"total_samples"`
		CompletedSamples int `json:"completed_samples"`
		Scores           []struct {
			Name    string `json:"name"`
			Scorer  string `json:"scorer"`
			Metrics map[string]struct {
				Name  string  `json:"name"`
				Value float64 `json:"value"`
			} `json:"metrics"`
		} `json:"scores"`
	} `json:"results"`
}

func isRateMetricKey(mk string) bool {
	low := strings.ToLower(mk)
	return low == "accuracy" ||
		low == "mean" ||
		strings.HasSuffix(low, "_acc") ||
		strings.HasSuffix(low, "_accuracy") ||
		strings.Contains(low, "pass")
}

func formatInspectMetricLabel(mk string) string {
	switch strings.ToLower(mk) {
	case "accuracy":
		return "Accuracy"
	case "final_acc":
		return "Final accuracy"
	case "prompt_strict_acc":
		return "Prompt strict"
	case "prompt_loose_acc":
		return "Prompt loose"
	case "inst_strict_acc":
		return "Instruction strict"
	case "inst_loose_acc":
		return "Instruction loose"
	default:
		return strings.ReplaceAll(mk, "_", " ")
	}
}

func parseInspectLog(raw []byte) (*RunRecord, error) {
	jsonBytes := raw
	if len(raw) >= 4 && raw[0] == 'P' && raw[1] == 'K' && raw[2] == 0x03 && raw[3] == 0x04 {
		zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			return nil, fmt.Errorf("opening .eval zip archive: %w", err)
		}
		var headerBytes []byte
		for _, f := range zr.File {
			if f.Name == "header.json" {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				headerBytes, err = io.ReadAll(io.LimitReader(rc, 16<<20))
				_ = rc.Close()
				if err != nil {
					return nil, err
				}
				break
			}
		}
		if len(headerBytes) == 0 {
			return nil, fmt.Errorf(".eval archive missing header.json")
		}
		jsonBytes = headerBytes
	}

	var doc inspectLogDoc
	if err := json.Unmarshal(jsonBytes, &doc); err != nil {
		return nil, err
	}
	if strings.TrimSpace(doc.Eval.Task) == "" {
		return nil, fmt.Errorf("inspect log missing eval.task")
	}

	status := "completed"
	switch strings.ToLower(doc.Status) {
	case "success", "completed":
		status = "completed"
	case "cancelled", "started":
		status = "partial"
	case "error", "failed":
		status = "failed"
	}
	samples := doc.Results.CompletedSamples
	if samples == 0 {
		samples = doc.Results.TotalSamples
	}
	if samples == 0 {
		samples = doc.Eval.Dataset.Samples
	}
	if doc.Results.TotalSamples > 0 && doc.Results.CompletedSamples > 0 && doc.Results.CompletedSamples < doc.Results.TotalSamples {
		status = "partial"
	}

	suiteID := classifyInspectSuite(doc.Eval.Task)
	suiteMeta := LookupSuite(suiteID)
	scorerName := ""

	var metrics []RunMetric
	for _, sc := range doc.Results.Scores {
		if scorerName == "" {
			if sc.Scorer != "" {
				scorerName = sc.Scorer
			} else {
				scorerName = sc.Name
			}
		}

		// Collect non-stderr keys deterministically, placing headline accuracy keys first.
		var mkeys []string
		for mk := range sc.Metrics {
			if strings.Contains(strings.ToLower(mk), "stderr") {
				continue
			}
			mkeys = append(mkeys, mk)
		}
		sort.Slice(mkeys, func(i, j int) bool {
			pi := inspectMetricPriority(mkeys[i])
			pj := inspectMetricPriority(mkeys[j])
			if pi != pj {
				return pi < pj
			}
			return mkeys[i] < mkeys[j]
		})

		for _, mk := range mkeys {
			mv := sc.Metrics[mk]
			val := mv.Value
			unit := ""

			// Deterministic exact stderr lookup: "<mk>_stderr" first, else "stderr" ONLY when single metric.
			var recordedSE *float64
			if seObj, ok := sc.Metrics[mk+"_stderr"]; ok {
				v := seObj.Value
				recordedSE = &v
			} else if len(mkeys) == 1 {
				if seObj, ok := sc.Metrics["stderr"]; ok {
					v := seObj.Value
					recordedSE = &v
				}
			}

			var se *float64
			if isRateMetricKey(mk) && val >= 0 && val <= 1.0 {
				val = math.RoundToEven(val*10000) / 100
				unit = "%"
				if recordedSE != nil {
					scaled := math.RoundToEven((*recordedSE)*10000) / 100
					se = &scaled
				} else if samples > 0 {
					se = BinomialStderr(val, samples, true)
				}
			} else {
				val = math.RoundToEven(val*10000) / 10000
				if recordedSE != nil {
					v := math.RoundToEven((*recordedSE)*10000) / 10000
					se = &v
				}
			}

			label := formatInspectMetricLabel(mk)
			mKey := mk
			if len(doc.Results.Scores) > 1 && sc.Name != "" {
				label = sc.Name + " " + label
				mKey = sc.Name + "_" + mk
			}
			var nPtr *int
			if samples > 0 {
				nPtr = intPtr(samples)
			}
			metrics = append(metrics, RunMetric{
				Key:         mKey,
				Label:       label,
				Value:       val,
				Stderr:      se,
				Unit:        unit,
				Direction:   "higher",
				SampleCount: nPtr,
			})
		}
	}

	cond := RunConditions{
		Dataset: doc.Eval.Dataset.Name,
		Temp:    doc.Eval.Config.Temperature,
		Seed:    doc.Eval.Config.Seed,
		Scorer:  scorerName,
	}
	if samples > 0 {
		cond.SampleCount = intPtr(samples)
	}

	harnessVer := doc.Eval.Packages["inspect_ai"]
	taskVer := asString(doc.Eval.TaskVersion)
	if taskVer == "0" {
		taskVer = ""
	}

	return &RunRecord{
		SchemaVersion: SchemaVersion,
		Source:        "imported",
		Status:        status,
		Suite:         suiteID,
		SuiteLabel:    suiteMeta.Label,
		SuiteVersion:  taskVer,
		Task:          doc.Eval.Task,
		Harness:       RunHarness{Name: "inspect-ai", Version: harnessVer},
		ExecutedAt:    doc.Eval.Created,
		Subject:       RunSubject{Model: doc.Eval.Model},
		Conditions:    cond,
		Metrics:       metrics,
	}, nil
}

func inspectMetricPriority(mk string) int {
	switch strings.ToLower(mk) {
	case "final_acc", "accuracy":
		return 0
	case "prompt_strict_acc":
		return 1
	case "inst_strict_acc":
		return 2
	case "prompt_loose_acc":
		return 3
	case "inst_loose_acc":
		return 4
	default:
		return 10
	}
}

func classifyInspectSuite(task string) string {
	low := strings.ToLower(task)
	switch {
	case strings.Contains(low, "ifeval"):
		return "ifeval"
	case strings.Contains(low, "bfcl"):
		return "bfcl"
	case strings.Contains(low, "livecodebench") || strings.Contains(low, "lcb"):
		return "livecodebench"
	case strings.Contains(low, "ruler"):
		return "ruler"
	default:
		return "custom"
	}
}

// --- 4. Canonical Run JSON importer ---

func parseCanonicalRunJSON(raw []byte) (*RunRecord, error) {
	var rec RunRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if rec.SchemaVersion == 0 {
		rec.SchemaVersion = SchemaVersion
	} else if rec.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("unsupported schema_version %d (expected %d)", rec.SchemaVersion, SchemaVersion)
	}
	if rec.RunID != "" && !IsValidRunID(rec.RunID) {
		return nil, fmt.Errorf("invalid run_id %q (must match [A-Za-z0-9][A-Za-z0-9._-]* with no '..')", rec.RunID)
	}
	if rec.Status == "" {
		rec.Status = "completed"
	}
	rec.Source = "custom"
	if rec.Harness.Name == "" {
		rec.Harness.Name = "canonical"
	}
	for i := range rec.Metrics {
		if rec.Metrics[i].Direction == "" {
			rec.Metrics[i].Direction = LookupSuite(rec.Suite).Direction
		}
		if rec.Metrics[i].Label == "" {
			rec.Metrics[i].Label = rec.Metrics[i].Key
		}
		if rec.Metrics[i].Stderr == nil && rec.Metrics[i].Unit == "%" && rec.Metrics[i].SampleCount != nil && *rec.Metrics[i].SampleCount > 0 {
			rec.Metrics[i].Stderr = BinomialStderr(rec.Metrics[i].Value, *rec.Metrics[i].SampleCount, true)
		}
	}
	return &rec, nil
}

// --- 5. inference-optimisation-skill ledger.jsonl importer ---

var (
	ledgerCNRe        = regexp.MustCompile(`^c(\d+)_aggregate$`)
	ledgerPrefillRe   = regexp.MustCompile(`^prefill_(\d+)$`)
	ledgerRetrievalRe = regexp.MustCompile(`^(\d+)\s*/\s*(\d+)$`)
)

func isInferenceLedgerObject(obj map[string]any) bool {
	if _, hasName := obj["name"]; !hasName {
		return false
	}
	for k := range obj {
		switch k {
		case "c1_decode", "c1_all", "ttft_short_ms", "startup_s", "mem_peak_gib":
			return true
		default:
			if ledgerCNRe.MatchString(k) || ledgerPrefillRe.MatchString(k) {
				return true
			}
		}
	}
	return false
}

func sampleStdErr(vals []float64) *float64 {
	if len(vals) < 2 {
		return nil
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	mean := sum / float64(len(vals))
	varSq := 0.0
	for _, v := range vals {
		d := v - mean
		varSq += d * d
	}
	sd := math.Sqrt(varSq / float64(len(vals)-1))
	se := math.Round((sd/math.Sqrt(float64(len(vals))))*1000) / 1000
	return &se
}

// LedgerRowSummary describes one valid row in an inference-optimisation-skill ledger.jsonl file.
type LedgerRowSummary struct {
	Name   string
	Time   string
	OK     bool
	Flags  []string
	Decode *float64
}

// ListInferenceLedgerRows reads all valid rows from a ledger.jsonl file in chronological order,
// deduplicating repeated names by keeping the latest occurrence at its position.
func ListInferenceLedgerRows(path string) ([]LedgerRowSummary, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var all []LedgerRowSummary
	for _, line := range bytes.Split(raw, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			continue
		}
		if !isInferenceLedgerObject(obj) {
			continue
		}
		name := strings.TrimSpace(asString(obj["name"]))
		if name == "" {
			continue
		}
		okVal := true
		if b, ok := obj["ok"].(bool); ok {
			okVal = b
		}
		var flags []string
		if rawFlags, ok := obj["flags"].([]any); ok {
			for _, f := range rawFlags {
				if fs := strings.TrimSpace(asString(f)); fs != "" {
					flags = append(flags, fs)
				}
			}
		}
		var decode *float64
		if c1, ok := asFloat(obj["c1_decode"]); ok {
			v := c1
			decode = &v
		}
		all = append(all, LedgerRowSummary{
			Name:   name,
			Time:   strings.TrimSpace(asString(obj["time"])),
			OK:     okVal,
			Flags:  flags,
			Decode: decode,
		})
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no valid inference-optimisation ledger rows found in %s", path)
	}
	// Keep only the last occurrence of any duplicate name so ImportArtifact(RunName) matches 1:1.
	lastIdx := map[string]int{}
	for i, r := range all {
		lastIdx[strings.ToLower(r.Name)] = i
	}
	dedup := make([]LedgerRowSummary, 0, len(lastIdx))
	for i, r := range all {
		if lastIdx[strings.ToLower(r.Name)] == i {
			dedup = append(dedup, r)
		}
	}
	return dedup, nil
}

func parseInferenceLedger(raw []byte, runName string) (*RunRecord, string, []string, error) {
	type ledgerRow struct {
		name string
		raw  []byte
		obj  map[string]any
	}
	var rows []ledgerRow
	seenNames := map[string]bool{}
	var available []string

	for _, line := range bytes.Split(raw, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			continue
		}
		if !isInferenceLedgerObject(obj) {
			continue
		}
		name := strings.TrimSpace(asString(obj["name"]))
		if name == "" {
			continue
		}
		rows = append(rows, ledgerRow{name: name, raw: trimmed, obj: obj})
		if !seenNames[name] {
			seenNames[name] = true
			available = append(available, name)
		}
	}
	if len(rows) == 0 {
		return nil, "", nil, fmt.Errorf("no valid inference-optimisation ledger rows found")
	}

	var chosen *ledgerRow
	want := strings.TrimSpace(runName)
	if want != "" {
		for i := len(rows) - 1; i >= 0; i-- {
			if strings.EqualFold(rows[i].name, want) {
				chosen = &rows[i]
				break
			}
		}
		if chosen == nil {
			return nil, "", available, fmt.Errorf("run %q not found in ledger (available: %s)", want, strings.Join(available, ", "))
		}
	} else {
		chosen = &rows[len(rows)-1]
	}

	rowSum := sha256.Sum256(chosen.raw)
	rowSHA := hex.EncodeToString(rowSum[:])

	obj := chosen.obj
	rec := &RunRecord{
		SchemaVersion: SchemaVersion,
		Source:        "imported",
		Status:        "completed",
		Suite:         "inference-opt",
		SuiteLabel:    LookupSuite("inference-opt").Label,
		Task:          "hill-climb",
		Harness:       RunHarness{Name: "inference-optimisation-skill"},
		ExecutedAt:    strings.TrimSpace(asString(obj["time"])),
		Subject: RunSubject{
			Flags: chosen.name,
		},
		Conditions: RunConditions{
			Extra: map[string]string{},
		},
	}

	var metrics []RunMetric

	// 1. c1_decode (primary metric) + optional SEM from c1_all replicates
	var c1Samples []float64
	if rawAll, ok := obj["c1_all"].([]any); ok {
		for _, v := range rawAll {
			if f, ok := asFloat(v); ok {
				c1Samples = append(c1Samples, f)
			}
		}
	}
	if c1, ok := asFloat(obj["c1_decode"]); ok {
		m := RunMetric{
			Key:       "c1_decode",
			Label:     "c1 decode",
			Value:     c1,
			Unit:      "tok/s",
			Direction: "higher",
		}
		if len(c1Samples) > 0 {
			n := len(c1Samples)
			m.SampleCount = &n
			rec.Conditions.SampleCount = &n
			m.Stderr = sampleStdErr(c1Samples)
		}
		metrics = append(metrics, m)
	}

	// 2. Concurrent c<N>_aggregate metrics (sorted by N)
	type numberedKey struct {
		n   int
		key string
	}
	var cnKeys, pfKeys []numberedKey
	for k := range obj {
		if m := ledgerCNRe.FindStringSubmatch(k); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				cnKeys = append(cnKeys, numberedKey{n: n, key: k})
			}
		} else if m := ledgerPrefillRe.FindStringSubmatch(k); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				pfKeys = append(pfKeys, numberedKey{n: n, key: k})
			}
		}
	}
	sort.Slice(cnKeys, func(i, j int) bool { return cnKeys[i].n < cnKeys[j].n })
	sort.Slice(pfKeys, func(i, j int) bool { return pfKeys[i].n < pfKeys[j].n })

	for _, nk := range cnKeys {
		if val, ok := asFloat(obj[nk.key]); ok {
			metrics = append(metrics, RunMetric{
				Key:       nk.key,
				Label:     fmt.Sprintf("c%d aggregate", nk.n),
				Value:     val,
				Unit:      "tok/s",
				Direction: "higher",
			})
		}
	}

	// 3. Cold prefill_<L> metrics (sorted by prompt length)
	for _, nk := range pfKeys {
		if val, ok := asFloat(obj[nk.key]); ok {
			m := RunMetric{
				Key:       nk.key,
				Label:     fmt.Sprintf("prefill %d", nk.n),
				Value:     val,
				Unit:      "tok/s",
				Direction: "higher",
			}
			if tokCnt, tokOK := asFloat(obj[nk.key+"_tokens"]); tokOK && tokCnt > 0 {
				m.Dimensions = map[string]string{"prompt_tokens": strconv.Itoa(int(tokCnt))}
			}
			metrics = append(metrics, m)
		}
	}

	// 4. TTFT, startup, peak memory
	if ttft, ok := asFloat(obj["ttft_short_ms"]); ok {
		metrics = append(metrics, RunMetric{
			Key:       "ttft_short_ms",
			Label:     "TTFT (short)",
			Value:     ttft,
			Unit:      "ms",
			Direction: "lower",
		})
	}
	if startup, ok := asFloat(obj["startup_s"]); ok {
		metrics = append(metrics, RunMetric{
			Key:       "startup_s",
			Label:     "Startup",
			Value:     startup,
			Unit:      "s",
			Direction: "lower",
		})
	}
	if mem, ok := asFloat(obj["mem_peak_gib"]); ok {
		metrics = append(metrics, RunMetric{
			Key:       "mem_peak_gib",
			Label:     "Peak memory",
			Value:     mem,
			Unit:      "GiB",
			Direction: "lower",
		})
	}

	// 5. Optional long-context retrieval check
	if longObj, ok := obj["long"].(map[string]any); ok {
		if lp, ok := asFloat(longObj["prefill"]); ok {
			metrics = append(metrics, RunMetric{
				Key:       "long_prefill",
				Label:     "Long-ctx prefill",
				Value:     lp,
				Unit:      "tok/s",
				Direction: "higher",
			})
		}
		if ld, ok := asFloat(longObj["decode"]); ok {
			metrics = append(metrics, RunMetric{
				Key:       "long_decode",
				Label:     "Long-ctx decode",
				Value:     ld,
				Unit:      "tok/s",
				Direction: "higher",
			})
		}
		if ret := strings.TrimSpace(asString(longObj["retrieval"])); ret != "" {
			if m := ledgerRetrievalRe.FindStringSubmatch(ret); len(m) == 3 {
				hit, _ := strconv.Atoi(m[1])
				tot, _ := strconv.Atoi(m[2])
				if tot > 0 {
					pct := math.Round((float64(hit)*100.0/float64(tot))*100) / 100
					n := tot
					metrics = append(metrics, RunMetric{
						Key:         "long_retrieval",
						Label:       "Long-ctx retrieval",
						Value:       pct,
						Unit:        "%",
						Direction:   "higher",
						SampleCount: &n,
					})
				}
			}
		}
		if ltoks, ok := asFloat(longObj["prompt_tokens"]); ok && ltoks > 0 {
			rec.Conditions.Extra["long_prompt_tokens"] = strconv.Itoa(int(ltoks))
		}
	}

	// Status & flags (LOOP, REQ_FAIL, MEM_CAP, ON_BATTERY)
	var flags []string
	if rawFlags, ok := obj["flags"].([]any); ok {
		for _, f := range rawFlags {
			if s := strings.TrimSpace(asString(f)); s != "" {
				flags = append(flags, s)
			}
		}
	}
	if len(flags) > 0 {
		sort.Strings(flags)
		rec.Conditions.Extra["flags"] = strings.Join(flags, ",")
	}
	okVal := true
	if rawOK, hasOK := obj["ok"].(bool); hasOK {
		okVal = rawOK
	}
	if !okVal {
		rec.Status = "failed"
	} else if len(flags) > 0 {
		rec.Status = "partial"
	}
	if len(rec.Conditions.Extra) == 0 {
		rec.Conditions.Extra = nil
	}

	if len(metrics) == 0 {
		return nil, rowSHA, available, fmt.Errorf("ledger row %q has no measurable metrics", chosen.name)
	}
	rec.Metrics = metrics
	return rec, rowSHA, available, nil
}
