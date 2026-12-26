package azimuth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// KILN run.json, swe26 JSONL, and SREGym JSONL importers with pooled multi-seed statistics.

type kilnRunJSON struct {
	V        int            `json:"v"`
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	Name     string         `json:"name"`
	Model    string         `json:"model"`
	Exam     string         `json:"exam"`
	Tasks    []string       `json:"tasks"`
	Status   string         `json:"status"`
	Started  string         `json:"started"`
	Ended    string         `json:"ended"`
	Command  string         `json:"command"`
	Results  []string       `json:"results"`
	Settings map[string]any `json:"settings"`
	Engine   struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Build   string `json:"build"`
	} `json:"engine"`
	Score *struct {
		Solved   int `json:"solved"`
		Done     int `json:"done"`
		Of       int `json:"of"`
		Timeouts int `json:"timeouts"`
	} `json:"score"`
}

type swe26Row struct {
	Suite     string   `json:"suite"`
	Run       string   `json:"run"`
	KilnRun   string   `json:"kiln_run"`
	Model     string   `json:"model"`
	Task      string   `json:"task"`
	Passed    *bool    `json:"passed"`
	TimedOut  bool     `json:"timed_out"`
	Secs      *float64 `json:"secs"`
	OutTokens *float64 `json:"out_tokens"`
	Turns     *int     `json:"turns"`
	TS        string   `json:"ts"`
}

type sregymRow struct {
	Suite            string   `json:"suite"`
	TS               string   `json:"ts"`
	Model            string   `json:"model"`
	Run              string   `json:"run"`
	KilnRun          string   `json:"kiln_run"`
	Agent            string   `json:"agent"`
	Profile          string   `json:"profile"`
	Problem          string   `json:"problem"`
	MitigationPassed *bool    `json:"mitigation_passed"`
	TTMSecs          *float64 `json:"ttm_s"`
	Secs             *float64 `json:"secs"`
	OutTokens        *float64 `json:"out_tokens"`
	RunStatus        string   `json:"run_status"`
}

func isKilnRunObject(obj map[string]any) bool {
	if obj == nil {
		return false
	}
	v, ok := asFloat(obj["v"])
	if !ok || int(v) != 1 {
		return false
	}
	kind := strings.TrimSpace(asString(obj["kind"]))
	started := strings.TrimSpace(asString(obj["started"]))
	if kind == "" || started == "" {
		return false
	}
	_, hasExam := obj["exam"]
	_, hasResults := obj["results"]
	_, hasScore := obj["score"]
	return hasExam || hasResults || hasScore
}

func detectJSONLRowFormat(obj map[string]any) string {
	if obj == nil {
		return ""
	}
	suite := strings.ToLower(strings.TrimSpace(asString(obj["suite"])))
	if suite == "swe26" || strings.HasPrefix(suite, "swe26") {
		return "swe26"
	}
	if suite == "sregym" {
		return "sregym"
	}
	if _, hasProb := obj["problem"]; hasProb {
		if _, hasMit := obj["mitigation_passed"]; hasMit {
			return "sregym"
		}
	}
	if _, hasTask := obj["task"]; hasTask {
		if _, hasPassed := obj["passed"]; hasPassed {
			if _, hasRun := obj["run"]; hasRun {
				return "swe26"
			}
		}
	}
	return ""
}

func formatKilnEngine(name, version, build string) string {
	name = strings.TrimSpace(name)
	version = strings.TrimSpace(version)
	build = strings.TrimSpace(build)
	if name == "" && version == "" && build == "" {
		return ""
	}
	parts := []string{}
	if name != "" {
		parts = append(parts, name)
	}
	if version != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(version)) {
		parts = append(parts, version)
	}
	out := strings.Join(parts, " ")
	if build != "" && !strings.Contains(strings.ToLower(out), strings.ToLower(build)) {
		if out != "" {
			out += " (" + build + ")"
		} else {
			out = build
		}
	}
	return out
}

func sampleMeanAndSE(vals []float64) (mean float64, se *float64, ciLo *float64, ciHi *float64) {
	if len(vals) == 0 {
		return 0, nil, nil, nil
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	mean = sum / float64(len(vals))
	if len(vals) < 2 {
		return mean, nil, nil, nil
	}
	sq := 0.0
	for _, v := range vals {
		d := v - mean
		sq += d * d
	}
	sd := math.Sqrt(sq / float64(len(vals)-1))
	seVal := sd / math.Sqrt(float64(len(vals)))
	t := StudentT95(len(vals) - 1)
	lo := math.Max(0, mean-t*seVal)
	hi := mean + t*seVal
	seR := math.RoundToEven(seVal*100) / 100
	loR := math.RoundToEven(lo*100) / 100
	hiR := math.RoundToEven(hi*100) / 100
	return mean, &seR, &loR, &hiR
}

func matchRunSelector(name, selector string) bool {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return true
	}
	for _, part := range strings.Split(selector, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.EqualFold(name, part) {
			return true
		}
		if matched, err := filepath.Match(strings.ToLower(part), strings.ToLower(name)); err == nil && matched {
			return true
		}
	}
	return false
}

func readJSONLObjects(path string) []map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := []map[string]any{}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(line, &obj) == nil {
			out = append(out, obj)
		}
	}
	return out
}

func expandResultPatterns(patterns []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, pat := range patterns {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		if _, err := os.Stat(pat); err == nil {
			if !seen[pat] {
				seen[pat] = true
				out = append(out, pat)
			}
			continue
		}
		matches, _ := filepath.Glob(pat)
		sort.Strings(matches)
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

func kilnReadRows(kr *kilnRunJSON) []map[string]any {
	files := expandResultPatterns(kr.Results)
	var found []map[string]any
	for _, f := range files {
		for _, obj := range readJSONLObjects(f) {
			if strings.TrimSpace(asString(obj["task"])) != "" || strings.TrimSpace(asString(obj["problem"])) != "" {
				found = append(found, obj)
			}
		}
	}
	var mine []map[string]any
	if kr.ID != "" {
		for _, r := range found {
			if asString(r["kiln_run"]) == kr.ID {
				mine = append(mine, r)
			}
		}
	}
	if len(mine) == 0 {
		for _, r := range found {
			if asString(r["kiln_run"]) != "" {
				continue
			}
			if kr.Name != "" && asString(r["run"]) == kr.Name && (kr.Model == "" || asString(r["model"]) == "" || asString(r["model"]) == kr.Model) {
				mine = append(mine, r)
			}
		}
	}
	if len(mine) == 0 && len(found) > 0 {
		pairs := map[string]bool{}
		for _, r := range found {
			pairs[asString(r["run"])+"|"+asString(r["model"])] = true
		}
		if len(pairs) == 1 {
			mine = found
		}
	}
	// Last row per task/problem wins, matching KILN's runs.py.
	order := []string{}
	byKey := map[string]map[string]any{}
	for _, r := range mine {
		k := strings.TrimSpace(asString(r["task"]))
		if k == "" {
			k = strings.TrimSpace(asString(r["problem"]))
		}
		if k == "" {
			continue
		}
		if _, exists := byKey[k]; !exists {
			order = append(order, k)
		}
		byKey[k] = r
	}
	res := make([]map[string]any, 0, len(order))
	for _, k := range order {
		res = append(res, byKey[k])
	}
	return res
}

type seedSummary struct {
	name       string
	passed     int
	total      int
	elapsedMin *float64
	outTokens  *float64
	ttmVals    []float64
	taskPass   map[string]bool
	incomplete bool
}

func buildPooledTaskRunRecord(
	suite string,
	harnessName string,
	model string,
	engine string,
	executedAt string,
	command string,
	ctxLen *int,
	extra map[string]string,
	seeds []seedSummary,
	rateKey string,
	rateLabel string,
	timeKey string,
	timeLabel string,
	timeUnit string,
) (*RunRecord, error) {
	if len(seeds) == 0 {
		return nil, fmt.Errorf("no graded runs found for %s", suite)
	}

	taskStats := map[string]*TaskOutcome{}
	totalPassed, totalGraded := 0, 0
	seedScores := make([]float64, 0, len(seeds))
	seedOf := 0
	var elapsedMins []float64
	var outToks []float64
	var allTTM []float64
	anyPartial := false

	for _, s := range seeds {
		if s.total <= 0 {
			continue
		}
		if seedOf == 0 {
			seedOf = s.total
		} else if s.total != seedOf {
			seedOf = -1 // varying denominator across seeds
		}
		totalPassed += s.passed
		totalGraded += s.total
		seedScores = append(seedScores, float64(s.passed))
		if s.incomplete {
			anyPartial = true
		}
		if s.elapsedMin != nil && *s.elapsedMin > 0 {
			elapsedMins = append(elapsedMins, *s.elapsedMin)
		}
		if s.outTokens != nil && *s.outTokens > 0 {
			outToks = append(outToks, *s.outTokens)
		}
		allTTM = append(allTTM, s.ttmVals...)
		for t, ok := range s.taskPass {
			st := taskStats[t]
			if st == nil {
				st = &TaskOutcome{Task: t}
				taskStats[t] = st
			}
			st.Total++
			if ok {
				st.Passed++
			}
		}
	}
	if totalGraded == 0 {
		return nil, fmt.Errorf("no graded task outcomes found for %s", suite)
	}

	perTask := make([]TaskOutcome, 0, len(taskStats))
	taskNames := make([]string, 0, len(taskStats))
	for _, st := range taskStats {
		perTask = append(perTask, *st)
		taskNames = append(taskNames, st.Task)
	}
	sort.Slice(perTask, func(i, j int) bool { return perTask[i].Task < perTask[j].Task })
	sort.Strings(taskNames)
	if len(taskNames) > 0 && seedOf > 0 && seedOf < len(taskNames) {
		anyPartial = true
	}

	ratePct := math.RoundToEven((float64(totalPassed)*100.0/float64(totalGraded))*10) / 10
	ciLo, ciHi := WilsonCI95(totalPassed, totalGraded)
	se := BinomialStderr(ratePct, totalGraded, true)
	nSeeds := len(seedScores)
	passCopy, totCopy := totalPassed, totalGraded

	primaryMetric := RunMetric{
		Key:         rateKey,
		Label:       rateLabel,
		Value:       ratePct,
		Stderr:      se,
		CILow:       &ciLo,
		CIHigh:      &ciHi,
		Passed:      &passCopy,
		Total:       &totCopy,
		Seeds:       seedScores,
		SeedCount:   &nSeeds,
		Unit:        "%",
		Direction:   "higher",
		SampleCount: &totCopy,
	}
	if seedOf > 0 {
		so := seedOf
		primaryMetric.SeedOf = &so
	}

	metrics := []RunMetric{primaryMetric}
	if len(allTTM) > 0 && timeKey == "mean_ttm_s" {
		m, mse, mlo, mhi := sampleMeanAndSE(allTTM)
		n := len(allTTM)
		metrics = append(metrics, RunMetric{
			Key:         timeKey,
			Label:       timeLabel,
			Value:       math.RoundToEven(m*10) / 10,
			Stderr:      mse,
			CILow:       mlo,
			CIHigh:      mhi,
			SeedCount:   &n,
			Unit:        timeUnit,
			Direction:   "lower",
			SampleCount: &n,
		})
	} else if len(elapsedMins) > 0 {
		m, mse, mlo, mhi := sampleMeanAndSE(elapsedMins)
		n := len(elapsedMins)
		roundedSeeds := make([]float64, len(elapsedMins))
		for i, v := range elapsedMins {
			roundedSeeds[i] = math.RoundToEven(v*10) / 10
		}
		metrics = append(metrics, RunMetric{
			Key:         timeKey,
			Label:       timeLabel,
			Value:       math.RoundToEven(m*10) / 10,
			Stderr:      mse,
			CILow:       mlo,
			CIHigh:      mhi,
			Seeds:       roundedSeeds,
			SeedCount:   &n,
			Unit:        timeUnit,
			Direction:   "lower",
			SampleCount: &n,
		})
	}
	if len(outToks) > 0 {
		ktoks := make([]float64, len(outToks))
		for i, v := range outToks {
			ktoks[i] = math.RoundToEven((v/1000.0)*10) / 10
		}
		m, mse, mlo, mhi := sampleMeanAndSE(ktoks)
		n := len(ktoks)
		metrics = append(metrics, RunMetric{
			Key:         "out_ktok",
			Label:       "Output tokens per run",
			Value:       math.RoundToEven(m*10) / 10,
			Stderr:      mse,
			CILow:       mlo,
			CIHigh:      mhi,
			Seeds:       ktoks,
			SeedCount:   &n,
			Unit:        "ktok",
			Direction:   "lower",
			SampleCount: &n,
		})
	}

	taskDesc := fmt.Sprintf("%s (%d tasks)", suite, len(taskNames))
	if len(taskNames) == 0 && seedOf > 0 {
		taskDesc = fmt.Sprintf("%s (%d tasks)", suite, seedOf)
	}
	taskSet := strings.Join(taskNames, ",")

	status := "completed"
	if anyPartial {
		status = "partial"
	}
	cond := RunConditions{
		ContextLen:  ctxLen,
		SampleCount: &totCopy,
		TaskSet:     taskSet,
	}
	if len(extra) > 0 {
		cond.Extra = extra
	}

	meta := LookupSuite(suite)
	return &RunRecord{
		SchemaVersion: SchemaVersion,
		Source:        "imported",
		Status:        status,
		Suite:         suite,
		SuiteLabel:    meta.Label,
		Task:          taskDesc,
		Harness:       RunHarness{Name: harnessName},
		ExecutedAt:    executedAt,
		Subject: RunSubject{
			Model:  model,
			Engine: engine,
		},
		Conditions: cond,
		Artifact: RunArtifact{
			Command: command,
		},
		Metrics: metrics,
		PerTask: perTask,
	}, nil
}

func parseKilnRunFiles(paths []string) (*RunRecord, string, error) {
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	h := sha256.New()

	var suite, model, engine, executedAt, command string
	var ctxLen *int
	extra := map[string]string{}
	var seeds []seedSummary

	for _, p := range sorted {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, "", fmt.Errorf("reading %s: %w", p, err)
		}
		h.Write(raw)
		h.Write([]byte{'\n'})

		var kr kilnRunJSON
		if err := json.Unmarshal(raw, &kr); err != nil {
			return nil, "", fmt.Errorf("parsing %s: %w", p, err)
		}
		exam := strings.ToLower(strings.TrimSpace(kr.Exam))
		if exam == "" {
			exam = "custom"
		}
		if suite == "" {
			suite = exam
		} else if suite != exam {
			return nil, "", fmt.Errorf("cannot pool mixed KILN exams (%s and %s)", suite, exam)
		}
		if model == "" {
			if mid := strings.TrimSpace(asString(kr.Settings["model_id"])); mid != "" {
				model = mid
			} else {
				model = strings.TrimSpace(kr.Model)
			}
		}
		if eng := formatKilnEngine(kr.Engine.Name, kr.Engine.Version, kr.Engine.Build); eng != "" {
			engine = eng
		}
		if kr.Ended != "" && (executedAt == "" || kr.Ended > executedAt) {
			executedAt = kr.Ended
		} else if executedAt == "" && kr.Started != "" {
			executedAt = kr.Started
		}
		if command == "" && kr.Command != "" {
			command = kr.Command
		}
		if ctxLen == nil {
			if c, ok := asFloat(kr.Settings["context"]); ok && c > 0 {
				v := int(c)
				ctxLen = &v
			}
		}
		if th := strings.TrimSpace(asString(kr.Settings["thinking"])); th != "" && extra["thinking"] == "" {
			extra["thinking"] = th
		}
		if tl, ok := asFloat(kr.Settings["time_limit_s"]); ok && tl > 0 && extra["time_limit_s"] == "" {
			extra["time_limit_s"] = strconv.Itoa(int(tl))
		}

		rows := kilnReadRows(&kr)
		ss := seedSummary{
			name:     kr.Name,
			taskPass: map[string]bool{},
		}
		if kr.Status != "done" && kr.Status != "" {
			ss.incomplete = true
		}

		if suite == "sregym" {
			var secsSum, outSum float64
			hasSecs, hasOut := false, false
			for _, r := range rows {
				prob := strings.TrimSpace(asString(r["problem"]))
				if prob == "" {
					prob = strings.TrimSpace(asString(r["task"]))
				}
				if prof := strings.TrimSpace(asString(r["profile"])); prof != "" && extra["profile"] == "" {
					extra["profile"] = prof
				}
				if ag := strings.TrimSpace(asString(r["agent"])); ag != "" && extra["agent"] == "" {
					extra["agent"] = ag
				}
				if mp, ok := r["mitigation_passed"].(bool); ok {
					ss.total++
					if mp {
						ss.passed++
					}
					if prob != "" {
						ss.taskPass[prob] = mp
					}
				}
				if ttm, ok := asFloat(r["ttm_s"]); ok && ttm > 0 {
					ss.ttmVals = append(ss.ttmVals, ttm)
				}
				if s, ok := asFloat(r["secs"]); ok && s > 0 {
					secsSum += s
					hasSecs = true
				}
				if ot, ok := asFloat(r["out_tokens"]); ok && ot > 0 {
					outSum += ot
					hasOut = true
				}
			}
			if hasSecs {
				m := secsSum / 60.0
				ss.elapsedMin = &m
			}
			if hasOut {
				ss.outTokens = &outSum
			}
		} else if len(rows) > 0 {
			var secsSum, outSum float64
			hasSecs, hasOut := false, false
			for _, r := range rows {
				task := strings.TrimSpace(asString(r["task"]))
				if passed, ok := r["passed"].(bool); ok {
					ss.total++
					if passed {
						ss.passed++
					}
					if task != "" {
						ss.taskPass[task] = passed
					}
				}
				if s, ok := asFloat(r["secs"]); ok && s > 0 {
					secsSum += s
					hasSecs = true
				}
				if ot, ok := asFloat(r["out_tokens"]); ok && ot > 0 {
					outSum += ot
					hasOut = true
				}
			}
			if hasSecs {
				m := secsSum / 60.0
				ss.elapsedMin = &m
			}
			if hasOut {
				ss.outTokens = &outSum
			}
		} else if kr.Score != nil && kr.Score.Of > 0 {
			ss.passed = kr.Score.Solved
			ss.total = kr.Score.Of
			if kr.Score.Done < kr.Score.Of {
				ss.incomplete = true
			}
		}

		// Fallback to started->ended wall time if row secs were unavailable.
		if ss.elapsedMin == nil && kr.Started != "" && kr.Ended != "" {
			if t0, err1 := time.Parse(time.RFC3339, kr.Started); err1 == nil {
				if t1, err2 := time.Parse(time.RFC3339, kr.Ended); err2 == nil && t1.After(t0) {
					m := t1.Sub(t0).Minutes()
					ss.elapsedMin = &m
				}
			}
		}
		if ss.total > 0 {
			seeds = append(seeds, ss)
		}
	}

	rateKey, rateLabel := "solve_rate", "Solve rate"
	timeKey, timeLabel, timeUnit := "run_time_min", "Elapsed per run", "min"
	if suite == "sregym" {
		rateKey, rateLabel = "mitigation_rate", "Mitigation pass rate"
		timeKey, timeLabel, timeUnit = "mean_ttm_s", "Mean time to mitigate", "s"
	}

	rec, err := buildPooledTaskRunRecord(
		suite, "kiln", model, engine, executedAt, command, ctxLen, extra, seeds,
		rateKey, rateLabel, timeKey, timeLabel, timeUnit,
	)
	if err != nil {
		return nil, "", err
	}
	return rec, hex.EncodeToString(h.Sum(nil)), nil
}

func parseSwe26Files(paths []string, runFilter, modelFilter string) (*RunRecord, string, []string, error) {
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	h := sha256.New()
	h.Write([]byte("swe26|" + runFilter + "|" + modelFilter + "\n"))

	type runBucket struct {
		name   string
		model  string
		byTask map[string]swe26Row
		order  []string
		ts     string
	}
	buckets := map[string]*runBucket{}
	bucketOrder := []string{}
	allRunNames := map[string]bool{}
	modelsSeen := map[string]bool{}

	for _, p := range sorted {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, "", nil, fmt.Errorf("reading %s: %w", p, err)
		}
		h.Write(raw)
		h.Write([]byte{'\n'})
		for _, line := range bytes.Split(raw, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var r swe26Row
			if json.Unmarshal(line, &r) != nil || strings.TrimSpace(r.Task) == "" || r.Passed == nil {
				continue
			}
			runName := strings.TrimSpace(r.Run)
			if runName == "" {
				runName = filepath.Base(p)
			}
			allRunNames[runName] = true
			if runFilter != "" && !matchRunSelector(runName, runFilter) {
				continue
			}
			if modelFilter != "" && !strings.EqualFold(strings.TrimSpace(r.Model), strings.TrimSpace(modelFilter)) {
				continue
			}
			key := runName + "|" + strings.TrimSpace(r.Model)
			b := buckets[key]
			if b == nil {
				b = &runBucket{name: runName, model: strings.TrimSpace(r.Model), byTask: map[string]swe26Row{}}
				buckets[key] = b
				bucketOrder = append(bucketOrder, key)
			}
			if _, exists := b.byTask[r.Task]; !exists {
				b.order = append(b.order, r.Task)
			}
			b.byTask[r.Task] = r
			if r.TS != "" && r.TS > b.ts {
				b.ts = r.TS
			}
			if b.model != "" {
				modelsSeen[b.model] = true
			}
		}
	}

	avail := make([]string, 0, len(allRunNames))
	for k := range allRunNames {
		avail = append(avail, k)
	}
	sort.Strings(avail)

	if len(bucketOrder) == 0 {
		return nil, "", avail, fmt.Errorf("no matching swe26 rows found (available runs: %s)", strings.Join(avail, ", "))
	}
	if len(modelsSeen) > 1 && runFilter == "" && modelFilter == "" {
		models := make([]string, 0, len(modelsSeen))
		for m := range modelsSeen {
			models = append(models, m)
		}
		sort.Strings(models)
		return nil, "", avail, fmt.Errorf("swe26 file contains %d models (%s); pass --run or --model to select one setup", len(models), strings.Join(models, ", "))
	}

	var model, executedAt string
	seeds := make([]seedSummary, 0, len(bucketOrder))
	for _, key := range bucketOrder {
		b := buckets[key]
		if model == "" {
			model = b.model
		}
		if b.ts > executedAt {
			executedAt = b.ts
		}
		ss := seedSummary{name: b.name, taskPass: map[string]bool{}}
		var secsSum, outSum float64
		hasSecs, hasOut := false, false
		for _, task := range b.order {
			r := b.byTask[task]
			if r.Passed == nil {
				continue
			}
			ss.total++
			if *r.Passed {
				ss.passed++
			}
			ss.taskPass[task] = *r.Passed
			if r.Secs != nil && *r.Secs > 0 {
				secsSum += *r.Secs
				hasSecs = true
			}
			if r.OutTokens != nil && *r.OutTokens > 0 {
				outSum += *r.OutTokens
				hasOut = true
			}
		}
		if hasSecs {
			m := secsSum / 60.0
			ss.elapsedMin = &m
		}
		if hasOut {
			ss.outTokens = &outSum
		}
		if ss.total > 0 {
			seeds = append(seeds, ss)
		}
	}

	rec, err := buildPooledTaskRunRecord(
		"swe26", "swe26", model, "", executedAt, "", nil, nil, seeds,
		"solve_rate", "Solve rate", "run_time_min", "Elapsed per run", "min",
	)
	if err != nil {
		return nil, "", avail, err
	}
	return rec, hex.EncodeToString(h.Sum(nil)), avail, nil
}

func parseSREGymFiles(paths []string, runFilter, modelFilter string) (*RunRecord, string, []string, error) {
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	h := sha256.New()
	h.Write([]byte("sregym|" + runFilter + "|" + modelFilter + "\n"))

	type runBucket struct {
		name    string
		model   string
		profile string
		agent   string
		byProb  map[string]sregymRow
		order   []string
		ts      string
	}
	buckets := map[string]*runBucket{}
	bucketOrder := []string{}
	allRunNames := map[string]bool{}
	modelsSeen := map[string]bool{}

	for _, p := range sorted {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, "", nil, fmt.Errorf("reading %s: %w", p, err)
		}
		h.Write(raw)
		h.Write([]byte{'\n'})
		for _, line := range bytes.Split(raw, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var r sregymRow
			if json.Unmarshal(line, &r) != nil || strings.TrimSpace(r.Problem) == "" {
				continue
			}
			runName := strings.TrimSpace(r.Run)
			if runName == "" {
				runName = filepath.Base(p)
			}
			allRunNames[runName] = true
			if runFilter != "" && !matchRunSelector(runName, runFilter) {
				continue
			}
			if modelFilter != "" && !strings.EqualFold(strings.TrimSpace(r.Model), strings.TrimSpace(modelFilter)) {
				continue
			}
			key := runName + "|" + strings.TrimSpace(r.Model)
			b := buckets[key]
			if b == nil {
				b = &runBucket{
					name:    runName,
					model:   strings.TrimSpace(r.Model),
					profile: strings.TrimSpace(r.Profile),
					agent:   strings.TrimSpace(r.Agent),
					byProb:  map[string]sregymRow{},
				}
				buckets[key] = b
				bucketOrder = append(bucketOrder, key)
			}
			if _, exists := b.byProb[r.Problem]; !exists {
				b.order = append(b.order, r.Problem)
			}
			b.byProb[r.Problem] = r
			if r.TS != "" && r.TS > b.ts {
				b.ts = r.TS
			}
			if b.model != "" {
				modelsSeen[b.model] = true
			}
		}
	}

	avail := make([]string, 0, len(allRunNames))
	for k := range allRunNames {
		avail = append(avail, k)
	}
	sort.Strings(avail)

	if len(bucketOrder) == 0 {
		return nil, "", avail, fmt.Errorf("no matching SREGym rows found (available runs: %s)", strings.Join(avail, ", "))
	}
	if len(modelsSeen) > 1 && runFilter == "" && modelFilter == "" {
		models := make([]string, 0, len(modelsSeen))
		for m := range modelsSeen {
			models = append(models, m)
		}
		sort.Strings(models)
		return nil, "", avail, fmt.Errorf("SREGym file contains %d models (%s); pass --run or --model to select one setup", len(models), strings.Join(models, ", "))
	}

	var model, executedAt string
	extra := map[string]string{}
	seeds := make([]seedSummary, 0, len(bucketOrder))
	for _, key := range bucketOrder {
		b := buckets[key]
		if model == "" {
			model = b.model
		}
		if b.profile != "" && extra["profile"] == "" {
			extra["profile"] = b.profile
		}
		if b.agent != "" && extra["agent"] == "" {
			extra["agent"] = b.agent
		}
		if b.ts > executedAt {
			executedAt = b.ts
		}
		ss := seedSummary{name: b.name, taskPass: map[string]bool{}}
		var outSum float64
		hasOut := false
		for _, prob := range b.order {
			r := b.byProb[prob]
			if r.MitigationPassed == nil {
				continue // compare mitigation only; skip incomplete/ungraded rows
			}
			ss.total++
			if *r.MitigationPassed {
				ss.passed++
			}
			ss.taskPass[prob] = *r.MitigationPassed
			if r.TTMSecs != nil && *r.TTMSecs > 0 {
				ss.ttmVals = append(ss.ttmVals, *r.TTMSecs)
			}
			if r.OutTokens != nil && *r.OutTokens > 0 {
				outSum += *r.OutTokens
				hasOut = true
			}
		}
		if hasOut {
			ss.outTokens = &outSum
		}
		if ss.total > 0 {
			seeds = append(seeds, ss)
		}
	}

	rec, err := buildPooledTaskRunRecord(
		"sregym", "sregym", model, "", executedAt, "", nil, extra, seeds,
		"mitigation_rate", "Mitigation pass rate", "mean_ttm_s", "Mean time to mitigate", "s",
	)
	if err != nil {
		return nil, "", avail, err
	}
	return rec, hex.EncodeToString(h.Sum(nil)), avail, nil
}
