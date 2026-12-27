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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Importers for KILN run.json records, swe26 JSONL, and SREGym JSONL. Each one reads its source into
// examRun values. poolExamRuns then checks that the runs share one setup, groups them into seeds, and
// builds one receipt.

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
	Score *kilnScore `json:"score"`
}

type kilnScore struct {
	Solved int `json:"solved"`
	Done   int `json:"done"`
	Of     int `json:"of"`
}

// examSetup is everything that must match before runs pool into one receipt. An empty field means the
// source didn't record it.
type examSetup struct {
	Suite     string `json:"suite"`
	Engine    string `json:"engine,omitempty"`
	Context   string `json:"context,omitempty"`
	Thinking  string `json:"thinking,omitempty"`
	TimeLimit string `json:"time_limit_s,omitempty"`
	Profile   string `json:"profile,omitempty"`
	Agent     string `json:"agent,omitempty"`
}

var examSetupFields = []struct {
	label string
	field func(*examSetup) *string
}{
	{"suite", func(s *examSetup) *string { return &s.Suite }},
	{"engine", func(s *examSetup) *string { return &s.Engine }},
	{"context", func(s *examSetup) *string { return &s.Context }},
	{"thinking level", func(s *examSetup) *string { return &s.Thinking }},
	{"time limit", func(s *examSetup) *string { return &s.TimeLimit }},
	{"profile", func(s *examSetup) *string { return &s.Profile }},
	{"agent", func(s *examSetup) *string { return &s.Agent }},
}

// taskResult is the last result row for one task in one run. Passed is nil when the run never graded it.
type taskResult struct {
	Task      string  `json:"task"`
	Passed    *bool   `json:"passed"`
	Secs      float64 `json:"secs,omitempty"`
	OutTokens float64 `json:"out_tokens,omitempty"`
	FixSecs   float64 `json:"fix_secs,omitempty"`
}

// examRun is one KILN run, or the JSONL rows that share a run name, a model, and a setup.
type examRun struct {
	ID      string       `json:"id,omitempty"`
	Name    string       `json:"name"`
	Model   string       `json:"model,omitempty"`
	Setup   examSetup    `json:"setup"`
	Planned []string     `json:"planned,omitempty"`
	Tasks   []taskResult `json:"tasks"`
	Score   *kilnScore   `json:"score,omitempty"` // only when KILN kept the score but the result rows are gone
	Done    bool         `json:"done"`
	Started string       `json:"started,omitempty"`
	Ended   string       `json:"ended,omitempty"`
	command string       // shown in the receipt, but not evidence, so it stays out of the hash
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
	if strings.HasPrefix(suite, "swe26") {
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

func parseJSONLObjects(raw []byte) []map[string]any {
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

func trimmed(v any) string {
	return strings.TrimSpace(asString(v))
}

func positive(v any) float64 {
	if f, ok := asFloat(v); ok && f > 0 {
		return f
	}
	return 0
}

func positiveInt(v any) string {
	if f := positive(v); f >= 1 {
		return strconv.Itoa(int(f))
	}
	return ""
}

func rowTask(row map[string]any) string {
	if t := trimmed(row["task"]); t != "" {
		return t
	}
	return trimmed(row["problem"])
}

func rowSetup(row map[string]any) examSetup {
	return examSetup{
		Suite:     strings.ToLower(trimmed(row["suite"])),
		Context:   positiveInt(row["context"]),
		Thinking:  trimmed(row["thinking"]),
		TimeLimit: positiveInt(row["time_limit_s"]),
		Profile:   trimmed(row["profile"]),
		Agent:     trimmed(row["agent"]),
	}
}

func rowResult(row map[string]any) taskResult {
	grade, graded := row["passed"].(bool)
	if raw, incident := row["mitigation_passed"]; incident {
		// SREGym models grade their own diagnosis. Only the mitigation check is independent.
		grade, graded = raw.(bool)
	}
	res := taskResult{Task: rowTask(row), Secs: positive(row["secs"]), OutTokens: positive(row["out_tokens"])}
	if graded {
		res.Passed = &grade
		if grade {
			res.FixSecs = positive(row["ttm_s"])
		}
	}
	return res
}

// lastPerTask keeps the last row of each task, sorted by task name. KILN scores a run the same way.
func lastPerTask(rows []map[string]any) []taskResult {
	byTask := map[string]taskResult{}
	for _, row := range rows {
		if res := rowResult(row); res.Task != "" {
			byTask[res.Task] = res
		}
	}
	out := make([]taskResult, 0, len(byTask))
	for _, res := range byTask {
		out = append(out, res)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Task < out[j].Task })
	return out
}

// kilnRows returns the result rows that belong to one KILN run. It follows read_rows in KILN's runs.py,
// so a run that crashed before its first result never picks up the rows of another run.
func kilnRows(kr *kilnRunJSON) []map[string]any {
	files := expandResultPatterns(kr.Results)
	var mine, unclaimed []map[string]any
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, row := range parseJSONLObjects(raw) {
			if rowTask(row) == "" {
				continue
			}
			switch owner := trimmed(row["kiln_run"]); {
			case owner == "":
				unclaimed = append(unclaimed, row)
			case owner == kr.ID:
				mine = append(mine, row)
			}
		}
	}
	if len(mine) > 0 {
		return mine
	}
	names := map[string]bool{}
	for _, row := range unclaimed {
		run, model := trimmed(row["run"]), trimmed(row["model"])
		names[run+"\x00"+model] = true
		if run == kr.Name && (kr.Model == "" || model == kr.Model) {
			mine = append(mine, row)
		}
	}
	if len(mine) > 0 || len(names) != 1 {
		return mine
	}
	// One run, under a name of its own. It is this run only if this run wrote the file.
	started, err := time.Parse(time.RFC3339, kr.Started)
	for _, f := range files {
		if info, serr := os.Stat(f); err == nil && serr == nil && info.ModTime().Before(started) {
			return nil
		}
	}
	return unclaimed
}

func readKilnRuns(paths []string, runFilter string) ([]examRun, []string, error) {
	runs := []examRun{}
	names := []string{}
	seenID := map[string]bool{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", p, err)
		}
		var kr kilnRunJSON
		if err := json.Unmarshal(raw, &kr); err != nil {
			return nil, nil, fmt.Errorf("parsing %s: %w", p, err)
		}
		if kr.ID == "" && kr.Name == "" {
			return nil, nil, fmt.Errorf("%s is not a KILN run record", p)
		}
		if kr.ID != "" && seenID[kr.ID] {
			continue // the same run given twice counts once
		}
		seenID[kr.ID] = true
		name := strings.TrimSpace(kr.Name)
		if name == "" {
			name = kr.ID
		}
		names = append(names, name)
		if !matchRunSelector(name, runFilter) {
			continue
		}

		run := examRun{
			ID:      kr.ID,
			Name:    name,
			Model:   trimmed(kr.Settings["model_id"]),
			Planned: kr.Tasks,
			Done:    kr.Status == "" || kr.Status == "done",
			Started: kr.Started,
			Ended:   kr.Ended,
			command: kr.Command,
		}
		if run.Model == "" {
			run.Model = strings.TrimSpace(kr.Model)
		}
		rows := kilnRows(&kr)
		run.Tasks = lastPerTask(rows)
		if len(rows) > 0 {
			run.Setup = rowSetup(rows[len(rows)-1])
		} else if kr.Score != nil && kr.Score.Done > 0 {
			run.Score = kr.Score
		}
		run.Setup.Suite = strings.ToLower(strings.TrimSpace(kr.Exam))
		if run.Setup.Suite == "" {
			run.Setup.Suite = "custom"
		}
		run.Setup.Engine = formatKilnEngine(kr.Engine.Name, kr.Engine.Version, kr.Engine.Build)
		for _, set := range []struct {
			field *string
			value string
		}{
			{&run.Setup.Context, positiveInt(kr.Settings["context"])},
			{&run.Setup.Thinking, trimmed(kr.Settings["thinking"])},
			{&run.Setup.TimeLimit, positiveInt(kr.Settings["time_limit_s"])},
		} {
			if set.value != "" {
				*set.field = set.value
			}
		}
		runs = append(runs, run)
	}
	if len(runs) == 0 {
		return nil, names, fmt.Errorf("no KILN run matches --run %q (found: %s)", runFilter, strings.Join(names, ", "))
	}
	sort.SliceStable(runs, func(i, j int) bool {
		if runs[i].Started != runs[j].Started {
			return runs[i].Started < runs[j].Started
		}
		return runs[i].ID < runs[j].ID
	})
	return runs, names, nil
}

func readRowRuns(paths []string, format, runFilter, modelFilter string) ([]examRun, []string, error) {
	type bucket struct {
		run  examRun
		rows []map[string]any
	}
	buckets := map[string]*bucket{}
	order := []string{}
	seen := map[string]bool{}
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	for _, p := range sorted {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", p, err)
		}
		for _, row := range parseJSONLObjects(raw) {
			if rowTask(row) == "" {
				continue
			}
			name := trimmed(row["run"])
			if name == "" {
				name = filepath.Base(p)
			}
			seen[name] = true
			model := trimmed(row["model"])
			if !matchRunSelector(name, runFilter) || !matchRunSelector(model, modelFilter) {
				continue
			}
			setup := rowSetup(row)
			if setup.Suite == "" {
				setup.Suite = format
			}
			id := trimmed(row["kiln_run"])
			key := fmt.Sprintf("%q %q %q %q", id, name, model, setup)
			b := buckets[key]
			if b == nil {
				b = &bucket{run: examRun{ID: id, Name: name, Model: model, Setup: setup, Done: true}}
				buckets[key] = b
				order = append(order, key)
			}
			b.rows = append(b.rows, row)
			if ts := trimmed(row["ts"]); ts > b.run.Ended {
				b.run.Ended = ts
			}
		}
	}

	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(order) == 0 {
		return nil, names, fmt.Errorf("no matching %s rows found (available runs: %s)", format, strings.Join(names, ", "))
	}
	runs := make([]examRun, 0, len(order))
	for _, key := range order {
		b := buckets[key]
		b.run.Tasks = lastPerTask(b.rows)
		runs = append(runs, b.run)
	}
	return runs, names, nil
}

// examSeed is one full pass over the exam. KILN can record each task as a run of its own, so a seed
// can hold several runs.
type examSeed struct {
	name, model, engine string
	covered             map[string]bool
	graded              map[string]bool
	passed, total       int
	secs, outTokens     float64
	noSecs, noTokens    bool
	countsOnly          bool
	fixSecs             map[string]float64 // only the tasks it fixed
}

// covers lists the tasks a run has results for.
func (r *examRun) covers() []string {
	if r.Score != nil {
		return r.Planned
	}
	out := []string{}
	for _, t := range r.Tasks {
		if t.Passed != nil {
			out = append(out, t.Task)
		}
	}
	return out
}

func (s *examSeed) add(r *examRun) {
	if r.Score == nil && len(r.covers()) == 0 {
		return // crashed before its first result
	}
	for _, t := range r.covers() {
		s.covered[t] = true
	}
	if r.Score != nil {
		s.countsOnly = true
		s.passed += r.Score.Solved
		s.total += r.Score.Done
		s.noTokens = true
		if m := wallSecs(r.Started, r.Ended); m > 0 {
			s.secs += m
		} else {
			s.noSecs = true
		}
		return
	}
	rowSecs, missingSecs := 0.0, false
	for _, t := range r.Tasks {
		if t.Passed == nil {
			continue
		}
		s.graded[t.Task] = *t.Passed
		s.total++
		if *t.Passed {
			s.passed++
		}
		rowSecs += t.Secs
		missingSecs = missingSecs || t.Secs == 0
		s.outTokens += t.OutTokens
		s.noTokens = s.noTokens || t.OutTokens == 0
		if t.FixSecs > 0 {
			s.fixSecs[t.Task] = t.FixSecs
		}
	}
	if rowSecs == 0 {
		// The rows have no times at all, so use the time KILN measured around the run.
		rowSecs = wallSecs(r.Started, r.Ended)
		missingSecs = rowSecs == 0
	}
	s.secs += rowSecs
	s.noSecs = s.noSecs || missingSecs
}

func wallSecs(started, ended string) float64 {
	t0, err0 := time.Parse(time.RFC3339, started)
	t1, err1 := time.Parse(time.RFC3339, ended)
	if err0 != nil || err1 != nil || !t1.After(t0) {
		return 0
	}
	return t1.Sub(t0).Seconds()
}

// groupSeeds puts runs with the same name and model into one seed while they cover different tasks.
// A task that repeats starts another seed.
func groupSeeds(runs []examRun) []*examSeed {
	seeds := []*examSeed{}
	for i := range runs {
		r := &runs[i]
		var home *examSeed
		for _, s := range seeds {
			if s.name != r.Name || s.model != r.Model {
				continue
			}
			repeats := false
			for _, t := range r.covers() {
				repeats = repeats || s.covered[t]
			}
			if !repeats {
				home = s
				break
			}
		}
		if home == nil {
			home = &examSeed{name: r.Name, model: r.Model, engine: r.Setup.Engine, covered: map[string]bool{}, graded: map[string]bool{}, fixSecs: map[string]float64{}}
			seeds = append(seeds, home)
		}
		home.add(r)
	}
	return seeds
}

// fillSetup applies --ctx, --thinking, and --time-limit. They fill in what the source didn't record.
// They never replace a recorded setting, because that would hide a mixed setup.
func fillSetup(runs []examRun, opts ImportOptions) error {
	context, limit := "", ""
	if opts.Context != nil && *opts.Context > 0 {
		context = strconv.Itoa(*opts.Context)
	}
	if opts.TimeLimit > 0 {
		limit = strconv.Itoa(opts.TimeLimit)
	}
	for i := range runs {
		setup := &runs[i].Setup
		for _, f := range []struct {
			flag, value string
			field       *string
		}{
			{"--ctx", context, &setup.Context},
			{"--thinking", strings.TrimSpace(opts.Thinking), &setup.Thinking},
			{"--time-limit", limit, &setup.TimeLimit},
		} {
			if f.value == "" {
				continue
			}
			if *f.field == "" {
				*f.field = f.value
			} else if !strings.EqualFold(*f.field, f.value) {
				return fmt.Errorf("%s %s contradicts %s, which recorded %s", f.flag, f.value, runs[i].Name, *f.field)
			}
		}
	}
	return nil
}

var versionPrefixRe = regexp.MustCompile(`\bv(\d)`)

// describeSplit lists which runs recorded which value. It returns "" when all runs agree.
func describeSplit(label string, runs []examRun, value func(*examRun) string) string {
	type group struct {
		text string
		runs []string
	}
	groups := []*group{}
	byKey := map[string]*group{}
	for i := range runs {
		text := value(&runs[i])
		// KILN has written the same build as "Basalt v0.11.0" and as "basalt 0.11.0".
		key := strings.ToLower(text)
		if label == "engine" {
			key = versionPrefixRe.ReplaceAllString(key, "$1")
		}
		g := byKey[key]
		if g == nil {
			if text == "" {
				text = "not recorded"
			}
			g = &group{text: text}
			byKey[key] = g
			groups = append(groups, g)
		}
		known := false
		for _, n := range g.runs {
			known = known || n == runs[i].Name
		}
		if !known {
			g.runs = append(g.runs, runs[i].Name)
		}
	}
	if len(groups) < 2 {
		return ""
	}
	parts := []string{}
	for i, g := range groups {
		if i == 6 {
			parts = append(parts, fmt.Sprintf("and %d more", len(groups)-i))
			break
		}
		names := strings.Join(g.runs, ", ")
		if len(g.runs) > 3 {
			names = fmt.Sprintf("%s, +%d", strings.Join(g.runs[:3], ", "), len(g.runs)-3)
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", g.text, names))
	}
	return label + " " + strings.Join(parts, ", ")
}

// checkOneSetup refuses to pool runs that differ in more than the seed. A receipt describes one setup, so
// different test conditions never pool. Different model or engine names pool only under one given name.
func checkOneSetup(runs []examRun, modelLabel, engineLabel string) error {
	splits := []string{}
	for _, f := range examSetupFields {
		if f.label == "engine" && engineLabel != "" {
			continue
		}
		if split := describeSplit(f.label, runs, func(r *examRun) string { return *f.field(&r.Setup) }); split != "" {
			splits = append(splits, split)
		}
	}
	models := ""
	if modelLabel == "" {
		models = describeSplit("model", runs, func(r *examRun) string { return r.Model })
	}
	if len(splits) == 0 && models == "" {
		return nil
	}
	if len(splits) == 0 {
		return fmt.Errorf("these runs use different model names: %s. Pass --label with one name if they are seeds of one setup, or select one setup with --run or --model", models)
	}
	if models != "" {
		splits = append(splits, models)
	}
	return fmt.Errorf("these runs have different setups: %s. Import each setup on its own", strings.Join(splits, "; "))
}

func hashExamRuns(runs []examRun) string {
	raw, _ := json.Marshal(runs)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// poolExamRuns builds one receipt from the runs of one setup. It returns the receipt, a hash of the
// selected results, and notes that explain a partial receipt.
func poolExamRuns(harness string, runs []examRun, opts ImportOptions) (*RunRecord, string, []string, error) {
	// Hash only the selected results, before any flag fills in a setting. The receipt keeps its ID when
	// other runs land in the same file.
	hash := hashExamRuns(runs)
	if err := fillSetup(runs, opts); err != nil {
		return nil, "", nil, err
	}
	model, engine := strings.TrimSpace(opts.Label), strings.TrimSpace(opts.Engine)
	if model == "" && harness == "kiln" {
		model = strings.TrimSpace(opts.Model)
	}
	if err := checkOneSetup(runs, model, engine); err != nil {
		return nil, "", nil, err
	}
	setup := runs[0].Setup
	if model == "" {
		model = runs[0].Model
	}
	if engine == "" {
		engine = setup.Engine
	}

	// Every seed has to grade every task that any run planned or tried.
	planned := map[string]bool{}
	taskCount := 0
	finished := false
	executedAt, command := "", ""
	for i := range runs {
		r := &runs[i]
		for _, t := range r.Planned {
			planned[t] = true
		}
		for _, t := range r.Tasks {
			planned[t.Task] = true
		}
		if r.Score != nil && r.Score.Of > taskCount {
			taskCount = r.Score.Of
		}
		finished = finished || r.Done
		if at := r.Ended; at != "" && at > executedAt {
			executedAt = at
		}
		if command == "" {
			command = r.command
		}
	}
	if executedAt == "" {
		executedAt = runs[0].Started
	}
	taskNames := make([]string, 0, len(planned))
	for t := range planned {
		taskNames = append(taskNames, t)
	}
	sort.Strings(taskNames)
	if len(taskNames) > taskCount {
		taskCount = len(taskNames)
	}

	seeds := groupSeeds(runs)
	notes := []string{}
	passed, total, perSeed := 0, 0, 0
	sameSize, countsOnly := true, false
	perTask := map[string]*TaskOutcome{}
	sources := []RunSource{}
	fixes := map[string][]float64{}
	var solved, solvedPct, minutes, kiloTokens []float64
	for _, s := range seeds {
		if s.total > taskCount {
			taskCount = s.total
		}
	}
	for _, s := range seeds {
		if s.total < taskCount {
			notes = append(notes, fmt.Sprintf("%s graded %d of %d tasks", s.name, s.total, taskCount))
		}
		if s.total == 0 {
			continue
		}
		passed += s.passed
		total += s.total
		sameSize = sameSize && (perSeed == 0 || perSeed == s.total)
		perSeed = s.total
		countsOnly = countsOnly || s.countsOnly
		solved = append(solved, float64(s.passed))
		solvedPct = append(solvedPct, round1(100*float64(s.passed)/float64(s.total)))
		if s.total == taskCount {
			// A seed that stopped early took less time and fewer tokens than a full run.
			if !s.noSecs {
				minutes = append(minutes, s.secs/60)
			}
			if !s.noTokens {
				kiloTokens = append(kiloTokens, s.outTokens/1000)
			}
		}
		for t, ok := range s.graded {
			if perTask[t] == nil {
				perTask[t] = &TaskOutcome{Task: t}
			}
			perTask[t].Total++
			if ok {
				perTask[t].Passed++
			}
			if secs := s.fixSecs[t]; secs > 0 {
				fixes[t] = append(fixes[t], secs)
			}
		}
		source := RunSource{Name: s.name}
		if s.model != model {
			source.Model = s.model
		}
		if s.engine != engine {
			source.Engine = s.engine
		}
		sources = append(sources, source)
	}
	if total == 0 {
		return nil, "", nil, fmt.Errorf("no graded %s results: the run stopped before its first result, or its result files are gone", setup.Suite)
	}
	if !finished {
		notes = append(notes, "KILN marks none of these runs as done")
	}

	outcomes, fixSecs := []TaskOutcome{}, []float64{}
	if !countsOnly {
		for t, o := range perTask {
			if len(fixes[t]) > 0 {
				mean, _, _, _ := sampleMeanAndSE(fixes[t])
				o.FixSecs = round1(mean)
			}
			outcomes = append(outcomes, *o)
		}
		sort.Slice(outcomes, func(i, j int) bool { return outcomes[i].Task < outcomes[j].Task })
		for _, o := range outcomes {
			if o.FixSecs > 0 {
				fixSecs = append(fixSecs, o.FixSecs)
			}
		}
	}

	rateKey, rateLabel := "solve_rate", "Solve rate"
	if setup.Suite == "sregym" {
		rateKey, rateLabel = "mitigation_rate", "Mitigation pass rate"
	}
	rate := round1(float64(passed) * 100 / float64(total))
	ciLo, ciHi := WilsonCI95(passed, total)
	primary := RunMetric{
		Key:         rateKey,
		Label:       rateLabel,
		Value:       rate,
		Stderr:      BinomialStderr(rate, total, true),
		CILow:       &ciLo,
		CIHigh:      &ciHi,
		Passed:      intPtr(passed),
		Total:       intPtr(total),
		Seeds:       solvedPct,
		SeedCount:   intPtr(len(solved)),
		Unit:        "%",
		Direction:   "higher",
		SampleCount: intPtr(total),
	}
	if sameSize {
		primary.Seeds = solved
		primary.SeedOf = intPtr(perSeed)
	}
	metrics := []RunMetric{primary}
	perRun := func(key, label, unit string, vals []float64) {
		if len(vals) == 0 {
			return
		}
		mean, se, lo, hi := sampleMeanAndSE(vals)
		shown := make([]float64, len(vals))
		for i, v := range vals {
			shown[i] = round1(v)
		}
		metrics = append(metrics, RunMetric{
			Key: key, Label: label, Unit: unit, Direction: "lower",
			Value: round1(mean), Stderr: se, CILow: lo, CIHigh: hi,
			Seeds: shown, SeedCount: intPtr(len(vals)), SampleCount: intPtr(len(vals)),
		})
	}
	if setup.Suite != "sregym" {
		perRun("run_time_min", "Elapsed per run", "min", minutes)
	} else if len(fixSecs) > 0 {
		// An incident the model never fixed has no time to mitigate, only the time until it gave up.
		mean, se, lo, hi := sampleMeanAndSE(fixSecs)
		metrics = append(metrics, RunMetric{
			Key: fixTimeKey, Label: "Mean time to mitigate (fixed only)", Unit: "s", Direction: "lower",
			Value: round1(mean), Stderr: se, CILow: lo, CIHigh: hi,
			SampleCount: intPtr(len(fixSecs)),
		})
	}
	perRun("out_ktok", "Output tokens per run", "ktok", kiloTokens)

	cond := RunConditions{SampleCount: intPtr(total), TaskSet: strings.Join(taskNames, ",")}
	if n, err := strconv.Atoi(setup.Context); err == nil {
		cond.ContextLen = &n
	}
	extra := map[string]string{"thinking": setup.Thinking, "time_limit_s": setup.TimeLimit, "profile": setup.Profile, "agent": setup.Agent}
	for k, v := range extra {
		if v == "" {
			delete(extra, k)
		}
	}
	if len(extra) > 0 {
		cond.Extra = extra
	}
	status := "completed"
	if len(notes) > 0 {
		status = "partial"
	}
	return &RunRecord{
		SchemaVersion: SchemaVersion,
		Source:        "imported",
		Status:        status,
		Suite:         setup.Suite,
		SuiteLabel:    LookupSuite(setup.Suite).Label,
		Task:          fmt.Sprintf("%s (%d tasks)", setup.Suite, taskCount),
		Harness:       RunHarness{Name: harness},
		ExecutedAt:    executedAt,
		Subject:       RunSubject{Model: model, Engine: engine},
		Conditions:    cond,
		Artifact:      RunArtifact{Command: command, Runs: sources},
		Metrics:       metrics,
		PerTask:       outcomes,
	}, hash, notes, nil
}
