package azimuth

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// InitOptions configures zero-YAML project scaffolding in `azimuth init --write`.
type InitOptions struct {
	OutDir        string
	Env           EnvironmentInfo
	Force         bool
	FromLlamaSwap string // optional path to llama-swap config.yaml
	FromLedger    string // optional path to inference-optimisation-skill ledger.jsonl
	FamilyID      string // optional target family id when attaching --from-ledger
}

// InitResult reports what `azimuth init --write` created and imported.
type InitResult struct {
	Environment  EnvironmentInfo `json:"environment"`
	Written      []string        `json:"written"`
	Families     []string        `json:"families"`
	ImportedRuns int             `json:"imported_runs,omitempty"`
	KeptSteps    int             `json:"kept_steps,omitempty"`
	PrunedCount  int             `json:"pruned_count,omitempty"`
	RouterConfig string          `json:"router_config,omitempty"`
}

var (
	slugRe       = regexp.MustCompile(`[^a-z0-9]+`)
	quantTokenRe = regexp.MustCompile(`(?i)\b((?:UD-)?(?:IQ[1-4]_[A-Z0-9]+|Q[2-8]_[A-Z0-9_]+|BF16|FP16|F16|MXFP4|NVFP4|FP8|EXL3[-_]?[0-9.]+bpw|EXL2[-_]?[0-9.]+bpw|[0-9.]+bpw))\b`)
	hfRepoSlugRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

func slugifyID(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = slugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return fallback
	}
	if len(s) > 48 {
		s = strings.TrimRight(s[:48], "-")
	}
	return s
}

func formatIntWithCommas(n int) string {
	sign := ""
	if n < 0 {
		sign = "-"
		n = -n
	}
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return sign + s
	}
	var out []byte
	rem := len(s) % 3
	if rem > 0 {
		out = append(out, s[:rem]...)
	}
	for i := rem; i < len(s); i += 3 {
		if len(out) > 0 {
			out = append(out, ',')
		}
		out = append(out, s[i:i+3]...)
	}
	return sign + string(out)
}

func inferModelMetadataFromFlags(entry LlamaSwapModelEntry) (baseName, quant, format, hfRepo string) {
	modelFlag := strings.TrimSpace(entry.Flags["model"])
	hfFlag := strings.TrimSpace(entry.Flags["hf-repo"])

	if hfFlag != "" {
		repoPart := hfFlag
		tagPart := ""
		if idx := strings.IndexByte(hfFlag, ':'); idx > 0 {
			repoPart = strings.TrimSpace(hfFlag[:idx])
			tagPart = strings.TrimSpace(hfFlag[idx+1:])
		}
		if hfRepoSlugRe.MatchString(repoPart) {
			hfRepo = repoPart
		}
		if tagPart != "" {
			quant = tagPart
		}
		if slash := strings.LastIndexByte(repoPart, '/'); slash >= 0 && slash+1 < len(repoPart) {
			baseName = repoPart[slash+1:]
		} else {
			baseName = repoPart
		}
	}

	if modelFlag != "" {
		b := filepath.Base(modelFlag)
		lower := strings.ToLower(b)
		if strings.HasSuffix(lower, ".gguf") {
			format = "GGUF"
			b = b[:len(b)-5]
		}
		if baseName == "" {
			baseName = b
		}
		if quant == "" {
			if m := quantTokenRe.FindStringSubmatch(b); len(m) == 2 {
				quant = m[1]
			}
		}
	}

	if quant == "" {
		if m := quantTokenRe.FindStringSubmatch(entry.ID); len(m) == 2 {
			quant = m[1]
		}
	}
	if baseName == "" {
		baseName = entry.ID
	}
	if format == "" {
		switch strings.ToLower(entry.Binary) {
		case "llama-server", "llama-cli":
			format = "GGUF"
		case "ninfer-serve":
			format = "ninfer"
		default:
			format = "configured"
		}
	}
	if quant == "" {
		quant = "configured"
	}
	return baseName, quant, format, hfRepo
}

func buildBaseConfigFromLlamaSwap(entry LlamaSwapModelEntry, gpuKnob string, isMac bool) (map[string]any, string) {
	baseName, quant, format, hfRepo := inferModelMetadataFromFlags(entry)
	engine := strings.TrimSpace(entry.Binary)
	if engine == "" {
		engine = "llama-server"
	}

	ctxVal := "32,768"
	if rawCtx := strings.TrimSpace(entry.Flags["ctx-size"]); rawCtx != "" {
		if n, err := strconv.Atoi(rawCtx); err == nil && n > 0 {
			ctxVal = formatIntWithCommas(n)
		} else {
			ctxVal = rawCtx
		}
	}

	kvVal := "f16"
	if k := strings.TrimSpace(entry.Flags["kv-dtype"]); k != "" {
		kvVal = k
	} else {
		ck := strings.TrimSpace(entry.Flags["cache-type-k"])
		cv := strings.TrimSpace(entry.Flags["cache-type-v"])
		if ck != "" && cv != "" {
			if strings.EqualFold(ck, cv) {
				kvVal = ck
			} else {
				kvVal = ck + "/" + cv
			}
		} else if ck != "" {
			kvVal = ck
		} else if cv != "" {
			kvVal = cv
		}
	}

	visionVal := "off"
	if strings.EqualFold(entry.Flags["no-mmproj"], "true") {
		visionVal = "off"
	} else if strings.TrimSpace(entry.Flags["mmproj"]) != "" || strings.EqualFold(entry.Flags["vision"], "true") {
		visionVal = "on"
	} else if v := strings.TrimSpace(entry.Flags["vision"]); v != "" {
		visionVal = v
	}

	tokensVal := "0"
	draftVal := "none"
	if t := strings.TrimSpace(entry.Flags["draft-max"]); t != "" {
		tokensVal = t
		if n, err := strconv.Atoi(t); err == nil && n > 0 {
			draftVal = "speculative"
		}
	}

	tempVal := "0.8"
	if v := strings.TrimSpace(entry.Flags["temp"]); v != "" {
		tempVal = v
	}
	topkVal := "40"
	if v := strings.TrimSpace(entry.Flags["top-k"]); v != "" {
		topkVal = v
	}
	toppVal := "0.95"
	if v := strings.TrimSpace(entry.Flags["top-p"]); v != "" {
		toppVal = v
	}
	minpVal := "0.05"
	if v := strings.TrimSpace(entry.Flags["min-p"]); v != "" {
		minpVal = v
	}
	reasonVal := "on"
	if v := strings.TrimSpace(entry.Flags["reasoning"]); v != "" {
		reasonVal = v
	}

	cfg := map[string]any{
		"base":    baseName,
		"quant":   quant,
		"format":  format,
		"build":   engine,
		"gpu":     gpuKnob,
		"lora":    "none",
		"vector":  "none",
		"adapter": "none",
		"passes":  "1",
		"omega":   "off",
		"context": ctxVal,
		"kv":      kvVal,
		"hostkv":  "0 MiB",
		"vision":  visionVal,
		"draft":   draftVal,
		"tokens":  tokensVal,
		"temp":    tempVal,
		"topk":    topkVal,
		"topp":    toppVal,
		"minp":    minpVal,
		"reason":  reasonVal,
	}
	if !isMac {
		residency := "vram"
		if v := strings.TrimSpace(entry.Flags["expert-residency"]); v != "" {
			residency = v
		}
		cache := "auto"
		if v := strings.TrimSpace(entry.Flags["expert-cache-mib"]); v != "" {
			cache = v + " MiB"
		}
		adaptive := "off"
		if strings.EqualFold(entry.Flags["expert-cache-adaptive"], "true") {
			adaptive = "on"
		}
		cfg["residency"] = residency
		cfg["cache"] = cache
		cfg["adaptive"] = adaptive
		cfg["ngram"] = "none"
	}
	return cfg, hfRepo
}

func primaryMetricFromRun(rec RunRecord) (float64, string, string, bool) {
	for _, m := range rec.Metrics {
		if m.Key == "c1_decode" {
			return m.Value, m.Label, m.Unit, true
		}
	}
	if len(rec.Metrics) > 0 {
		m := rec.Metrics[0]
		return m.Value, m.Label, m.Unit, true
	}
	return 0, "", "", false
}

func shortDateFromTimestamp(ts, fallback string) string {
	ts = strings.TrimSpace(ts)
	if len(ts) >= 10 && ts[4] == '-' && ts[7] == '-' {
		return ts[:10]
	}
	return fallback
}

func rigLabelFromEnv(env EnvironmentInfo) string {
	if env.PrimaryGPU != nil && strings.TrimSpace(env.PrimaryGPU.Name) != "" {
		return strings.TrimSpace(env.PrimaryGPU.Name)
	}
	if env.AppleSilicon != nil && strings.TrimSpace(env.AppleSilicon.Chip) != "" {
		return strings.TrimSpace(env.AppleSilicon.Chip)
	}
	if strings.TrimSpace(env.Hostname) != "" {
		return strings.TrimSpace(env.Hostname)
	}
	return "local-rig"
}

// WriteProjectFromOptions scaffolds a ready-to-run Azimuth project directory, optionally pre-populated
// from an existing llama-swap config.yaml and/or an inference-optimisation-skill ledger.jsonl hill-climb.
func WriteProjectFromOptions(opts InitOptions) (*InitResult, error) {
	if strings.TrimSpace(opts.OutDir) == "" {
		return nil, fmt.Errorf("output directory is required")
	}

	targetPaths := []string{
		filepath.Join(opts.OutDir, "tuneables.yaml"),
		filepath.Join(opts.OutDir, "lineage.yaml"),
		filepath.Join(opts.OutDir, "AZIMUTH.md"),
	}
	if !opts.Force {
		var existing []string
		for _, p := range targetPaths {
			if _, err := os.Stat(p); err == nil {
				existing = append(existing, p)
			}
		}
		if len(existing) > 0 {
			return nil, fmt.Errorf("refusing to overwrite existing files without --force: %s", strings.Join(existing, ", "))
		}
	}

	// Parse external inputs BEFORE creating directories or writing files.
	var swapModels []LlamaSwapModelEntry
	var absSwapPath string
	if strings.TrimSpace(opts.FromLlamaSwap) != "" {
		models, err := ParseLlamaSwapModels(opts.FromLlamaSwap)
		if err != nil {
			return nil, fmt.Errorf("--from-llama-swap: %w", err)
		}
		swapModels = models
		abs, err := filepath.Abs(opts.FromLlamaSwap)
		if err != nil {
			abs = opts.FromLlamaSwap
		}
		absSwapPath = abs
	}

	var ledgerRows []LedgerRowSummary
	if strings.TrimSpace(opts.FromLedger) != "" {
		rows, err := ListInferenceLedgerRows(opts.FromLedger)
		if err != nil {
			return nil, fmt.Errorf("--from-ledger: %w", err)
		}
		ledgerRows = rows
	}

	// Plain starter path when neither bridge flag is set.
	if len(swapModels) == 0 && len(ledgerRows) == 0 {
		written, err := WriteStarterDir(opts.OutDir, opts.Env, opts.Force)
		if err != nil {
			return nil, err
		}
		return &InitResult{
			Environment: opts.Env,
			Written:     written,
			Families:    []string{"primary"},
			KeptSteps:   1,
		}, nil
	}

	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
	}

	today := time.Now().UTC().Format("2006-01-02")
	tuneables, lineage, brief := BuildStarterConfigs(opts.Env)

	isMac := opts.Env.AppleSilicon != nil && opts.Env.PrimaryGPU == nil
	hostRole := "workstation"
	if isMac {
		hostRole = "laptop"
	}
	gpuKnob := "CPU"
	if opts.Env.PrimaryGPU != nil && opts.Env.PrimaryGPU.CUDAArch != "" {
		gpuKnob = strings.ToUpper(opts.Env.PrimaryGPU.CUDAArch)
	} else if opts.Env.AppleSilicon != nil && opts.Env.AppleSilicon.Chip != "" {
		gpuKnob = opts.Env.AppleSilicon.Chip
	}

	var families []map[string]any
	if len(swapModels) > 0 {
		// Wire router_config on the active rig role so 2-second drift detection works immediately.
		if rigMap, ok := tuneables["rig"].(map[string]any); ok {
			if roleMap, ok := rigMap[hostRole].(map[string]any); ok {
				roleMap["router_config"] = absSwapPath
			}
		}

		usedIDs := map[string]bool{}
		for idx, entry := range swapModels {
			fid := slugifyID(entry.ID, fmt.Sprintf("model-%d", idx+1))
			baseFID := fid
			for suffix := 2; usedIDs[fid]; suffix++ {
				fid = fmt.Sprintf("%s-%d", baseFID, suffix)
			}
			usedIDs[fid] = true

			tier := "active"
			if idx >= 3 {
				tier = "standby"
			}
			baseCfg, hfRepo := buildBaseConfigFromLlamaSwap(entry, gpuKnob, isMac)
			shortName := entry.ID
			if len(shortName) > 22 {
				shortName = shortName[:22]
			}
			fam := map[string]any{
				"id":            fid,
				"model_id":      entry.ID,
				"name":          entry.ID,
				"short_name":    shortName,
				"host_role":     hostRole,
				"tier":          tier,
				"desc":          fmt.Sprintf("Imported from llama-swap (%s)", entry.ID),
				"summary":       fmt.Sprintf("%s · %s ctx · %s kv", asString(baseCfg["build"]), asString(baseCfg["context"]), asString(baseCfg["kv"])),
				"overview_keys": []any{"base", "quant", "build", "context", "kv", "temp"},
				"hero":          "-",
				"unit":          "tok/s",
				"delta":         "Imported from llama-swap config.yaml",
				"base_config":   baseCfg,
				"steps": []any{
					map[string]any{
						"id":    "s1",
						"title": "Imported from llama-swap",
						"state": "live",
						"date":  today,
						"why":   fmt.Sprintf("Auto-imported from llama-swap config.yaml (model_id: %s). Edit config.yaml to see live drift detection.", entry.ID),
					},
				},
				"branches": []any{},
			}
			if hfRepo != "" {
				fam["hf_repo"] = hfRepo
			}
			if isMac {
				fam["na"] = []any{"residency", "cache", "adaptive", "ngram", "gdn"}
			}
			families = append(families, fam)
		}
	} else {
		// Ledger-only bootstrap: build one clean family from the starter template.
		rawFams, _ := lineage["families"].([]any)
		if len(rawFams) > 0 {
			if first, ok := rawFams[0].(map[string]any); ok {
				fid := slugifyID(opts.FamilyID, "")
				if fid == "" {
					parentBase := filepath.Base(filepath.Dir(opts.FromLedger))
					if parentBase != "" && parentBase != "." && parentBase != string(filepath.Separator) {
						fid = slugifyID(parentBase, "hill-climb")
					} else {
						fid = "hill-climb"
					}
				}
				dispName := strings.TrimSpace(opts.FamilyID)
				if dispName == "" {
					dispName = fid
				}
				first["id"] = fid
				first["name"] = dispName
				first["short_name"] = dispName
				first["desc"] = fmt.Sprintf("Hill-climb imported from %s", filepath.Base(opts.FromLedger))
				first["unit"] = "tok/s"
				if bc, ok := first["base_config"].(map[string]any); ok {
					bc["base"] = dispName
				}
				families = append(families, first)
			}
		}
	}

	importedCount := 0
	keptStepsCount := 0
	prunedCount := 0

	if len(ledgerRows) > 0 && len(families) > 0 {
		targetIdx := 0
		if want := strings.TrimSpace(opts.FamilyID); want != "" {
			matched := false
			for i, fam := range families {
				if strings.EqualFold(asString(fam["id"]), want) || strings.EqualFold(asString(fam["model_id"]), want) || strings.EqualFold(asString(fam["name"]), want) {
					targetIdx = i
					matched = true
					break
				}
			}
			if !matched && len(swapModels) > 0 {
				var avail []string
				for _, fam := range families {
					avail = append(avail, asString(fam["id"]))
				}
				return nil, fmt.Errorf("--family %q not found in llama-swap models (available: %s)", want, strings.Join(avail, ", "))
			}
		}

		rigLabel := rigLabelFromEnv(opts.Env)
		type importedRow struct {
			summary LedgerRowSummary
			rec     RunRecord
		}
		var imported []importedRow
		for _, row := range ledgerRows {
			res, err := ImportArtifact(ImportOptions{
				InputPath: opts.FromLedger,
				ConfigDir: opts.OutDir,
				RunName:   row.Name,
				Rig:       rigLabel,
			})
			if err != nil {
				return nil, fmt.Errorf("importing ledger row %q: %w", row.Name, err)
			}
			imported = append(imported, importedRow{summary: row, rec: res.Record})
			importedCount++
		}

		var steps []any
		var branches []any
		bestStepID := ""
		bestStepIdx := -1
		baseRunID := ""
		basePrimary := 0.0
		bestPrimary := 0.0
		bestUnit := "tok/s"
		bestLabel := "c1 decode"
		hasBest := false

		usedBranchIDs := map[string]bool{}
		nextBranchID := func(name string) string {
			bid := "b-" + slugifyID(name, "exp")
			base := bid
			for n := 2; usedBranchIDs[bid]; n++ {
				bid = fmt.Sprintf("%s-%d", base, n)
			}
			usedBranchIDs[bid] = true
			return bid
		}

		// Ensure there is always a root step even if the first row(s) failed before an ok baseline.
		firstOKIdx := -1
		for i, item := range imported {
			if item.rec.Status == "completed" {
				firstOKIdx = i
				break
			}
		}
		if firstOKIdx < 0 {
			steps = append(steps, map[string]any{
				"id":    "s1",
				"title": "Baseline (unverified)",
				"state": "planned",
				"date":  today,
				"why":   "No passing runs in imported ledger yet; failed attempts are preserved as rejected branches.",
			})
			bestStepID = "s1"
			bestStepIdx = 0
		}

		for _, item := range imported {
			val, label, unit, hasVal := primaryMetricFromRun(item.rec)
			if label != "" {
				bestLabel = label
			}
			if unit != "" {
				bestUnit = unit
			}
			rowDate := shortDateFromTimestamp(item.rec.ExecutedAt, today)
			isOK := item.rec.Status == "completed"

			if isOK && !hasBest {
				stepID := fmt.Sprintf("s%d", len(steps)+1)
				step := map[string]any{
					"id":    stepID,
					"title": item.summary.Name,
					"state": "live",
					"date":  rowDate,
					"why":   fmt.Sprintf("Baseline run imported from %s.", filepath.Base(opts.FromLedger)),
					"runs":  []any{item.rec.RunID},
				}
				steps = append(steps, step)
				bestStepID = stepID
				bestStepIdx = len(steps) - 1
				baseRunID = item.rec.RunID
				basePrimary = val
				bestPrimary = val
				hasBest = true
				continue
			}

			if isOK && hasVal && val > bestPrimary {
				if bestStepIdx >= 0 {
					if prev, ok := steps[bestStepIdx].(map[string]any); ok {
						prev["state"] = "sup"
					}
				}
				pct := 0.0
				if bestPrimary > 0 {
					pct = ((val - bestPrimary) / bestPrimary) * 100.0
				}
				stepID := fmt.Sprintf("s%d", len(steps)+1)
				step := map[string]any{
					"id":           stepID,
					"parent":       bestStepID,
					"title":        item.summary.Name,
					"state":        "live",
					"date":         rowDate,
					"why":          fmt.Sprintf("Improved %s from %.1f to %.1f %s (+%.1f%%).", bestLabel, bestPrimary, val, bestUnit, pct),
					"runs":         []any{item.rec.RunID},
					"baseline_run": baseRunID,
				}
				steps = append(steps, step)
				bestStepID = stepID
				bestStepIdx = len(steps) - 1
				bestPrimary = val
				continue
			}

			// Failed check or slower/equal candidate -> attach as pruned branch on current best step.
			parentID := bestStepID
			if parentID == "" {
				parentID = "s1"
			}
			why := ""
			if !isOK {
				flagTxt := strings.Join(item.summary.Flags, ", ")
				if flagTxt != "" {
					why = fmt.Sprintf("Rejected: failed ledger checks (%s).", flagTxt)
				} else {
					why = "Rejected: run marked ok=false in ledger."
				}
			} else if hasVal && hasBest {
				why = fmt.Sprintf("Rejected: %.1f %s did not beat current best (%.1f %s).", val, bestUnit, bestPrimary, bestUnit)
			} else {
				why = "Rejected: did not improve on baseline."
			}
			oldLabel := "baseline"
			if bestStepIdx >= 0 {
				if prev, ok := steps[bestStepIdx].(map[string]any); ok {
					oldLabel = asString(prev["title"])
				}
			}
			br := map[string]any{
				"id":     nextBranchID(item.summary.Name),
				"parent": parentID,
				"key":    "build",
				"title":  item.summary.Name,
				"state":  "pruned",
				"date":   rowDate,
				"old":    oldLabel,
				"new":    item.summary.Name,
				"why":    why,
				"runs":   []any{item.rec.RunID},
			}
			if baseRunID != "" {
				br["baseline_run"] = baseRunID
			}
			branches = append(branches, br)
		}

		// If failed rows arrived BEFORE the first passing row, reparent any early branches onto the first step.
		if len(steps) > 0 {
			firstID := asString(steps[0].(map[string]any)["id"])
			for _, rawB := range branches {
				if bm, ok := rawB.(map[string]any); ok && asString(bm["parent"]) == "" {
					bm["parent"] = firstID
				}
			}
		}

		targetFam := families[targetIdx]
		targetFam["steps"] = steps
		targetFam["branches"] = branches
		if hasBest {
			targetFam["hero"] = fmt.Sprintf("%.1f", bestPrimary)
			targetFam["unit"] = bestUnit
			if basePrimary > 0 && bestPrimary > basePrimary {
				pct := ((bestPrimary - basePrimary) / basePrimary) * 100.0
				targetFam["delta"] = fmt.Sprintf("+%.1f%% %s vs baseline (%d kept, %d rejected)", pct, bestLabel, len(steps), len(branches))
			} else {
				targetFam["delta"] = fmt.Sprintf("Imported %d ledger runs (%d kept, %d rejected)", importedCount, len(steps), len(branches))
			}
			targetFam["summary"] = fmt.Sprintf("%.1f %s · %d kept · %d rejected", bestPrimary, bestUnit, len(steps), len(branches))
		}
		keptStepsCount = len(steps)
		prunedCount = len(branches)
	} else {
		keptStepsCount = len(families)
	}

	famSlice := make([]any, 0, len(families))
	famIDs := make([]string, 0, len(families))
	for _, f := range families {
		famSlice = append(famSlice, f)
		famIDs = append(famIDs, asString(f["id"]))
	}
	lineage["families"] = famSlice
	if sc, ok := lineage["scorecard"].(map[string]any); ok {
		sc["shipped_live"] = len(families)
		sc["pruned_after_test"] = prunedCount
	}

	// Self-validate before writing YAML so `azimuth init --from-*` always produces strictly valid configs.
	if _, err := BuildTreeJSON(opts.OutDir, opts.OutDir, tuneables, lineage, nil); err != nil {
		return nil, fmt.Errorf("generated config failed validation: %w", err)
	}

	tBytes, err := yaml.Marshal(tuneables)
	if err != nil {
		return nil, err
	}
	lBytes, err := yaml.Marshal(lineage)
	if err != nil {
		return nil, err
	}

	files := []struct {
		path    string
		content []byte
	}{
		{filepath.Join(opts.OutDir, "tuneables.yaml"), tBytes},
		{filepath.Join(opts.OutDir, "lineage.yaml"), lBytes},
		{filepath.Join(opts.OutDir, "AZIMUTH.md"), []byte(brief)},
	}
	written := make([]string, 0, len(files))
	for _, f := range files {
		if err := os.WriteFile(f.path, f.content, 0o644); err != nil {
			return nil, err
		}
		written = append(written, f.path)
	}

	return &InitResult{
		Environment:  opts.Env,
		Written:      written,
		Families:     famIDs,
		ImportedRuns: importedCount,
		KeptSteps:    keptStepsCount,
		PrunedCount:  prunedCount,
		RouterConfig: absSwapPath,
	}, nil
}
