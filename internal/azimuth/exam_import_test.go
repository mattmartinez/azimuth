package azimuth_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mattmartinez/azimuth/internal/azimuth"
)

// examFiles writes result rows and KILN records for the importer tests.
type examFiles struct {
	t   *testing.T
	dir string
	cfg string
	n   int
}

func newExamFiles(t *testing.T) *examFiles {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "rig")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	return &examFiles{t: t, dir: dir, cfg: cfg}
}

func (f *examFiles) write(name, body string) string {
	f.t.Helper()
	p := filepath.Join(f.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// taskRow returns one swe26 row. extra adds raw JSON fields, such as `,"kiln_run":"id"`.
func taskRow(suite, run, model, task string, passed bool, secs int, extra string) string {
	return fmt.Sprintf(`{"suite":%q,"run":%q,"model":%q,"task":%q,"passed":%v,"secs":%d,"out_tokens":1000%s}`+"\n", suite, run, model, task, passed, secs, extra)
}

// sixTasks returns rows for t1 to t6, of which the first `passed` ones pass.
func sixTasks(suite, run, model string, passed, secs int, extra string) string {
	rows := ""
	for i := 1; i <= 6; i++ {
		rows += taskRow(suite, run, model, fmt.Sprintf("t%d", i), i <= passed, secs, extra)
	}
	return rows
}

type kilnRecord struct {
	id, name, model, exam, status, build string
	started                              string
	tasks                                []string
	results                              []string
	settings                             string
	score                                string
}

func (f *examFiles) kiln(r kilnRecord) string {
	f.t.Helper()
	fill := func(v *string, def string) {
		if *v == "" {
			*v = def
		}
	}
	fill(&r.exam, "swe26")
	fill(&r.status, "done")
	fill(&r.build, "75550c55eb")
	fill(&r.started, "2026-12-26T10:00:00Z")
	fill(&r.settings, `{"thinking":"high","context":196608,"time_limit_s":1200}`)
	fill(&r.score, "null")
	if r.tasks == nil {
		r.tasks = []string{"t1", "t2", "t3", "t4", "t5", "t6"}
	}
	tasks, _ := json.Marshal(r.tasks)
	results, _ := json.Marshal(r.results)
	return f.write(r.id+"/run.json", fmt.Sprintf(
		`{"v":1,"id":%q,"kind":"exam","name":%q,"model":%q,"exam":%q,"status":%q,"tasks":%s,"started":%q,"ended":"2026-12-26T11:30:00Z","results":%s,"settings":%s,"engine":{"name":"basalt","version":"0.11.0","build":%q},"score":%s}`,
		r.id, r.name, r.model, r.exam, r.status, tasks, r.started, results, r.settings, r.build, r.score))
}

func (f *examFiles) importRun(o azimuth.ImportOptions) (*azimuth.ImportResult, error) {
	f.n++
	o.ConfigDir = f.cfg
	if o.RunID == "" {
		o.RunID = fmt.Sprintf("r%d", f.n)
	}
	if o.Rig == "" {
		o.Rig = "RTX 5070 Ti"
	}
	return azimuth.ImportArtifact(o)
}

func (f *examFiles) mustImport(o azimuth.ImportOptions) azimuth.RunRecord {
	f.t.Helper()
	res, err := f.importRun(o)
	if err != nil {
		f.t.Fatalf("import failed: %v", err)
	}
	return res.Record
}

func (f *examFiles) wantError(o azimuth.ImportOptions, parts ...string) {
	f.t.Helper()
	res, err := f.importRun(o)
	if err == nil {
		m := res.Record.Metrics[0]
		f.t.Fatalf("expected an error, got a %s receipt with %d/%d", res.Record.Status, *m.Passed, *m.Total)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			f.t.Fatalf("expected %q in the error, got: %v", part, err)
		}
	}
}

func metric(t *testing.T, r azimuth.RunRecord, key string) azimuth.RunMetric {
	t.Helper()
	for _, m := range r.Metrics {
		if m.Key == key {
			return m
		}
	}
	t.Fatalf("no %s metric in %s", key, r.RunID)
	return azimuth.RunMetric{}
}

func hasMetricKey(r azimuth.RunRecord, key string) bool {
	for _, m := range r.Metrics {
		if m.Key == key {
			return true
		}
	}
	return false
}

func wantScore(t *testing.T, r azimuth.RunRecord, status string, passed, total int, seeds ...float64) {
	t.Helper()
	m := r.Metrics[0]
	if r.Status != status || *m.Passed != passed || *m.Total != total {
		t.Fatalf("expected %s %d/%d, got %s %d/%d", status, passed, total, r.Status, *m.Passed, *m.Total)
	}
	if !reflect.DeepEqual(m.Seeds, seeds) {
		t.Fatalf("expected seeds %v, got %v", seeds, m.Seeds)
	}
}

// KILN can record each task as a run of its own. Those runs are one seed, not six.
func TestKilnOneRunPerTaskIsOneSeed(t *testing.T) {
	f := newExamFiles(t)
	one := func(seed string, passed int) []string {
		paths := []string{}
		for i := 1; i <= 6; i++ {
			id, task := fmt.Sprintf("%s-%d", seed, i), fmt.Sprintf("t%d", i)
			rows := f.write(id+".jsonl", taskRow("swe26", seed, "m", task, i <= passed, 600, fmt.Sprintf(`,"kiln_run":%q`, id)))
			paths = append(paths, f.kiln(kilnRecord{id: id, name: seed, model: "m", tasks: []string{task}, results: []string{rows}}))
		}
		return paths
	}
	s1, s2 := one("job-s1", 5), one("job-s2", 4)
	rec := f.mustImport(azimuth.ImportOptions{InputPaths: s1})
	wantScore(t, rec, "completed", 5, 6, 5)
	if m := metric(t, rec, "run_time_min"); m.Value != 60 {
		t.Fatalf("expected the six tasks to add up to one 60 minute run, got %v", m.Value)
	}
	if rec.Task != "swe26 (6 tasks)" || len(rec.Artifact.Runs) != 1 || rec.Artifact.Runs[0].Name != "job-s1" {
		t.Fatalf("expected one named seed of 6 tasks, got task=%q runs=%+v", rec.Task, rec.Artifact.Runs)
	}
	both := f.mustImport(azimuth.ImportOptions{InputPaths: append(append([]string{}, s1...), s2...)})
	wantScore(t, both, "completed", 9, 12, 5, 4)

	// A task that repeats under the same name starts another seed.
	again := f.write("again.jsonl", taskRow("swe26", "job-s1", "m", "t1", false, 600, `,"kiln_run":"again"`))
	paths := append(append([]string{}, s1...), f.kiln(kilnRecord{id: "again", name: "job-s1", model: "m", tasks: []string{"t1"}, started: "2026-12-26T12:00:00Z", results: []string{again}}))
	repeated := f.mustImport(azimuth.ImportOptions{InputPaths: paths})
	wantScore(t, repeated, "partial", 5, 7, 83.3, 0)

	// --run selects KILN runs by name.
	picked := f.mustImport(azimuth.ImportOptions{InputPaths: append(append([]string{}, s1...), s2...), RunName: "*-s2"})
	wantScore(t, picked, "completed", 4, 6, 4)
	f.wantError(azimuth.ImportOptions{InputPaths: s1, RunName: "nope"}, "no KILN run matches", "job-s1")
}

func TestKilnRepeatedRunCountsOnce(t *testing.T) {
	f := newExamFiles(t)
	rows := f.write("rows.jsonl", sixTasks("swe26", "a", "A", 5, 60, `,"kiln_run":"idA"`))
	p := f.kiln(kilnRecord{id: "idA", name: "a", model: "A", results: []string{rows}})
	for _, format := range []string{"", "kiln", "kiln-run"} {
		rec := f.mustImport(azimuth.ImportOptions{InputPaths: []string{p, p}, Format: format})
		wantScore(t, rec, "completed", 5, 6, 5)
	}
}

func TestExamImportRefusesMixedSetups(t *testing.T) {
	f := newExamFiles(t)
	rows := f.write("shared.jsonl", sixTasks("swe26", "a", "M", 5, 60, `,"kiln_run":"idA"`)+sixTasks("swe26", "b", "M", 2, 60, `,"kiln_run":"idB"`))
	run := func(id, name, model, build, settings string) string {
		return f.kiln(kilnRecord{id: id, name: name, model: model, build: build, settings: settings, results: []string{rows}})
	}
	const same = `{"thinking":"high","context":196608,"time_limit_s":1200}`
	a := run("idA", "a", "M", "7c289c3f", same)
	for name, tc := range map[string]struct {
		build, settings string
		want            []string
	}{
		"context":  {"7c289c3f", `{"thinking":"high","context":122880,"time_limit_s":1200}`, []string{"context 196608 (a), 122880 (b)"}},
		"thinking": {"7c289c3f", `{"thinking":"low","context":196608,"time_limit_s":1200}`, []string{"thinking level high (a), low (b)"}},
		"limit":    {"7c289c3f", `{"thinking":"high","context":196608,"time_limit_s":600}`, []string{"time limit 1200 (a), 600 (b)"}},
		"missing":  {"7c289c3f", `{"thinking":"high","context":196608}`, []string{"time limit 1200 (a), not recorded (b)"}},
		"build":    {"75550c55", same, []string{"engine", "7c289c3f", "75550c55"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := run("idB", "b", "M", tc.build, tc.settings)
			f.wantError(azimuth.ImportOptions{InputPaths: []string{a, b}}, append(tc.want, "Import each setup on its own")...)
		})
	}

	// Another build pools only when you name it. The receipt keeps each seed's own build.
	b := run("idB", "b", "M", "75550c55", same)
	rec := f.mustImport(azimuth.ImportOptions{InputPaths: []string{a, b}, Engine: "basalt 0.11.0 (two builds)"})
	wantScore(t, rec, "completed", 7, 12, 5, 2)
	if rec.Subject.Engine != "basalt 0.11.0 (two builds)" || len(rec.Artifact.Runs) != 2 || rec.Artifact.Runs[1].Engine != "basalt 0.11.0 (75550c55)" {
		t.Fatalf("expected the given engine name and both recorded builds, got %q %+v", rec.Subject.Engine, rec.Artifact.Runs)
	}
}

// KILN often names each seed's model separately, so names alone can't tell seeds from setups.
func TestExamImportNeedsOneLabelForSeveralModels(t *testing.T) {
	f := newExamFiles(t)
	rows := f.write("rows.jsonl", sixTasks("swe26", "a", "m-s1", 5, 60, "")+sixTasks("swe26", "b", "m-s2", 4, 60, ""))
	a := f.kiln(kilnRecord{id: "idA", name: "a", model: "m-s1", results: []string{rows}})
	b := f.kiln(kilnRecord{id: "idB", name: "b", model: "m-s2", results: []string{rows}})
	f.wantError(azimuth.ImportOptions{InputPaths: []string{a, b}}, "m-s1 (a), m-s2 (b)", "--label")
	rec := f.mustImport(azimuth.ImportOptions{InputPaths: []string{a, b}, Label: "m"})
	wantScore(t, rec, "completed", 9, 12, 5, 4)
	want := []azimuth.RunSource{{Name: "a", Model: "m-s1"}, {Name: "b", Model: "m-s2"}}
	if rec.Subject.Model != "m" || !reflect.DeepEqual(rec.Artifact.Runs, want) {
		t.Fatalf("expected label m with both model names, got %q %+v", rec.Subject.Model, rec.Artifact.Runs)
	}

	// Two models under one run name never pool by accident. --model selects one.
	mixed := f.write("mixed.jsonl", sixTasks("swe26", "r", "A", 5, 60, "")+sixTasks("swe26", "r", "B", 2, 60, ""))
	f.wantError(azimuth.ImportOptions{InputPath: mixed, RunName: "r"}, "A (r), B (r)", "--model")
	f.wantError(azimuth.ImportOptions{InputPath: mixed}, "A (r), B (r)")
	only := f.mustImport(azimuth.ImportOptions{InputPath: mixed, RunName: "r", Model: "b"})
	wantScore(t, only, "completed", 2, 6, 2)
	if only.Subject.Model != "B" {
		t.Fatalf("expected the selected model name from the rows, got %q", only.Subject.Model)
	}
}

func TestExamImportFillsMissingSettings(t *testing.T) {
	f := newExamFiles(t)
	rows := f.write("rows.jsonl", sixTasks("swe26", "m-s1", "M", 4, 60, "")+sixTasks("swe26", "m-s2", "M", 5, 60, ""))
	ctx := 196608
	rec := f.mustImport(azimuth.ImportOptions{InputPath: rows, Thinking: "high", TimeLimit: 1200, Context: &ctx})
	extra := map[string]string{"thinking": "high", "time_limit_s": "1200"}
	if !reflect.DeepEqual(rec.Conditions.Extra, extra) || rec.Conditions.ContextLen == nil || *rec.Conditions.ContextLen != ctx {
		t.Fatalf("expected the flags in the receipt, got ctx=%v extra=%v", rec.Conditions.ContextLen, rec.Conditions.Extra)
	}

	// Newer rows carry their settings. A flag can't overrule them, because that would hide a mixed setup.
	recorded := f.write("recorded.jsonl", sixTasks("swe26", "n", "M", 4, 60, `,"thinking":"low","context":131072,"time_limit_s":600`))
	own := f.mustImport(azimuth.ImportOptions{InputPath: recorded})
	if own.Conditions.Extra["thinking"] != "low" || own.Conditions.Extra["time_limit_s"] != "600" || *own.Conditions.ContextLen != 131072 {
		t.Fatalf("expected the settings from the rows, got ctx=%v extra=%v", own.Conditions.ContextLen, own.Conditions.Extra)
	}
	f.wantError(azimuth.ImportOptions{InputPath: recorded, Context: &ctx}, "--ctx 196608 contradicts n, which recorded 131072")
	f.wantError(azimuth.ImportOptions{InputPath: recorded, Thinking: "high"}, "--thinking high contradicts n, which recorded low")
}

func TestExamImportMarksShortSeedsPartial(t *testing.T) {
	f := newExamFiles(t)
	short := taskRow("swe26", "m-s2", "M", "t1", true, 60, "") + taskRow("swe26", "m-s2", "M", "t2", true, 60, "")
	rows := f.write("rows.jsonl", sixTasks("swe26", "m-s1", "M", 4, 600, "")+short)
	res, err := f.importRun(azimuth.ImportOptions{InputPath: rows})
	if err != nil {
		t.Fatal(err)
	}
	// Seeds of different length read as percentages, never as counts next to a percent sign.
	wantScore(t, res.Record, "partial", 6, 8, 66.7, 100)
	if res.Record.Metrics[0].SeedOf != nil {
		t.Fatalf("expected no shared seed size, got %d", *res.Record.Metrics[0].SeedOf)
	}
	if want := []string{"m-s2 graded 2 of 6 tasks"}; !reflect.DeepEqual(res.Notes, want) {
		t.Fatalf("expected notes %v, got %v", want, res.Notes)
	}
	if m := metric(t, res.Record, "run_time_min"); m.Value != 60 {
		t.Fatalf("expected only the full seed in the time per run, got %v", m.Value)
	}

	// KILN records the plan, so even a lone short seed is partial.
	kp := f.write("kp.jsonl", strings.ReplaceAll(short, `"m-s2"`, `"d"`))
	lone := f.mustImport(azimuth.ImportOptions{InputPath: f.kiln(kilnRecord{id: "idD", name: "d", model: "M", results: []string{kp}})})
	wantScore(t, lone, "partial", 2, 2, 2)

	// KILN copies the plan from the rows when a run had none, so a stopped run never counts as complete.
	stopped := f.mustImport(azimuth.ImportOptions{InputPath: f.kiln(kilnRecord{id: "idE", name: "d", model: "M", status: "stopped", tasks: []string{"t1", "t2"}, results: []string{kp}})})
	wantScore(t, stopped, "partial", 2, 2, 2)

	// An ungraded row is a task without a result.
	null := f.write("null.jsonl", taskRow("swe26", "u", "M", "t1", true, 60, "")+`{"suite":"swe26","run":"u","model":"M","task":"t2","passed":null,"secs":60}`+"\n")
	wantScore(t, f.mustImport(azimuth.ImportOptions{InputPath: null}), "partial", 1, 1, 1)
}

func TestKilnCrashedRunNeverBorrowsRows(t *testing.T) {
	f := newExamFiles(t)
	rows := f.write("rows.jsonl", sixTasks("swe26", "a", "A", 5, 60, `,"kiln_run":"idA"`))
	crashed := f.kiln(kilnRecord{id: "idC", name: "c", model: "C", status: "failed", results: []string{rows}})
	f.wantError(azimuth.ImportOptions{InputPath: crashed}, "no graded swe26 results")

	// Rows without a run id count only when this run wrote the file.
	old := f.write("old.jsonl", sixTasks("swe26", "someone-else", "X", 5, 60, ""))
	later := f.kiln(kilnRecord{id: "idL", name: "c", model: "C", started: "2999-01-01T00:00:00Z", results: []string{old}})
	f.wantError(azimuth.ImportOptions{InputPath: later}, "no graded swe26 results")
	earlier := f.kiln(kilnRecord{id: "idM", name: "c", model: "C", started: "2000-01-01T00:00:00Z", results: []string{old}})
	wantScore(t, f.mustImport(azimuth.ImportOptions{InputPath: earlier}), "completed", 5, 6, 5)

	// A crashed attempt and its retry under the same name are one seed.
	retryRows := f.write("retry.jsonl", sixTasks("swe26", "r", "R", 4, 600, `,"kiln_run":"idR2"`))
	first := f.kiln(kilnRecord{id: "idR1", name: "r", model: "R", status: "failed", started: "2026-12-26T08:00:00Z", results: []string{retryRows}})
	retry := f.kiln(kilnRecord{id: "idR2", name: "r", model: "R", results: []string{retryRows}})
	rec := f.mustImport(azimuth.ImportOptions{InputPaths: []string{first, retry}})
	wantScore(t, rec, "completed", 4, 6, 4)
	if m := metric(t, rec, "run_time_min"); m.Value != 60 {
		t.Fatalf("expected only the graded attempt in the time, got %v", m.Value)
	}
}

func TestKilnScoreSurvivesMissingRows(t *testing.T) {
	f := newExamFiles(t)
	p := f.kiln(kilnRecord{id: "idG", name: "g", model: "G", results: []string{filepath.Join(f.dir, "gone.jsonl")}, score: `{"solved":4,"done":6,"of":6}`})
	rec := f.mustImport(azimuth.ImportOptions{InputPath: p})
	wantScore(t, rec, "completed", 4, 6, 4)
	if len(rec.PerTask) != 0 {
		t.Fatalf("a bare score has no per-task results, got %+v", rec.PerTask)
	}
	half := f.kiln(kilnRecord{id: "idH", name: "h", model: "G", results: []string{filepath.Join(f.dir, "gone.jsonl")}, score: `{"solved":2,"done":2,"of":6}`})
	wantScore(t, f.mustImport(azimuth.ImportOptions{InputPath: half}), "partial", 2, 2, 2)
}

func TestExamImportKeepsTheSuite(t *testing.T) {
	f := newExamFiles(t)
	train := f.write("train.jsonl", sixTasks("swe26-train", "t", "M", 6, 60, ""))
	rec := f.mustImport(azimuth.ImportOptions{InputPath: train})
	if rec.Suite != "swe26-train" || rec.Task != "swe26-train (6 tasks)" {
		t.Fatalf("expected suite swe26-train, got %q %q", rec.Suite, rec.Task)
	}
	mixed := f.write("mixed.jsonl", sixTasks("swe26", "x", "M", 2, 60, "")+strings.ReplaceAll(sixTasks("swe26-train", "x", "M", 6, 60, ""), `"task":"t`, `"task":"train`))
	f.wantError(azimuth.ImportOptions{InputPath: mixed}, "suite swe26 (x), swe26-train (x)")
	bare := f.write("bare.jsonl", strings.ReplaceAll(sixTasks("swe26", "b", "M", 3, 60, ""), `"suite":"swe26",`, ""))
	if rec := f.mustImport(azimuth.ImportOptions{InputPath: bare}); rec.Suite != "swe26" {
		t.Fatalf("expected rows without a suite to read as swe26, got %q", rec.Suite)
	}
}

// The model grades its own diagnosis, and a failed incident only has the time until it gave up.
func TestSREGymTimesOnlyFixedIncidents(t *testing.T) {
	f := newExamFiles(t)
	incident := func(problem string, fixed bool, ttm string) string {
		return fmt.Sprintf(`{"suite":"sregym","ts":"2026-12-20T04:00:00Z","model":"M","run":"s1","agent":"omp","profile":"svelte","problem":%q,"diagnosis_passed":true,"mitigation_passed":%v,"ttm_s":%s,"secs":900,"out_tokens":1000}`+"\n", problem, fixed, ttm)
	}
	p := f.write("sre.jsonl", incident("p1", true, "200")+incident("p2", true, "300")+incident("p3", false, "1800"))
	rec := f.mustImport(azimuth.ImportOptions{InputPath: p})
	wantScore(t, rec, "completed", 2, 3, 2)
	m := metric(t, rec, "mean_ttm_fixed_s")
	if m.Value != 250 || *m.SampleCount != 2 || !strings.Contains(m.Label, "fixed only") {
		t.Fatalf("expected 250 s over 2 fixed incidents, got %+v", m)
	}
	if rec.Conditions.Extra["agent"] != "omp" || rec.Conditions.Extra["profile"] != "svelte" {
		t.Fatalf("expected agent and profile, got %v", rec.Conditions.Extra)
	}

	// KILN rows without ttm_s: leave the time out. It used to show 90 minutes as 90 seconds.
	kr := strings.ReplaceAll(sixTasks("sregym", "s", "S", 4, 900, `,"kiln_run":"idS"`), `"passed"`, `"mitigation_passed"`)
	k := f.kiln(kilnRecord{id: "idS", name: "s", model: "S", exam: "sregym", results: []string{f.write("k.jsonl", kr)}})
	noTime := f.mustImport(azimuth.ImportOptions{InputPath: k})
	wantScore(t, noTime, "completed", 4, 6, 4)
	if hasMetricKey(noTime, "mean_ttm_fixed_s") || hasMetricKey(noTime, "mean_ttm_s") {
		t.Fatalf("expected no time to mitigate without ttm_s, got %+v", noTime.Metrics)
	}
}

func TestExamReceiptHashCoversOnlyItsRows(t *testing.T) {
	f := newExamFiles(t)
	p := f.write("results.jsonl", sixTasks("swe26", "a", "M", 4, 60, ""))
	imp := func() *azimuth.ImportResult {
		res, err := azimuth.ImportArtifact(azimuth.ImportOptions{InputPath: p, ConfigDir: f.cfg, RunName: "a"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := imp()
	f.write("results.jsonl", sixTasks("swe26", "a", "M", 4, 60, "")+sixTasks("swe26", "b", "M", 2, 60, ""))
	if second := imp(); !second.Duplicate || second.Record.RunID != first.Record.RunID {
		t.Fatalf("expected a duplicate after another run landed in the file, got %s then %s", first.Record.RunID, second.Record.RunID)
	}

	k := f.write("k.jsonl", sixTasks("swe26", "k", "M", 4, 60, `,"kiln_run":"idK"`))
	run := f.kiln(kilnRecord{id: "idK", name: "k", model: "M", results: []string{k}})
	before := f.mustImport(azimuth.ImportOptions{InputPath: run})
	f.write("k.jsonl", sixTasks("swe26", "k", "M", 1, 60, `,"kiln_run":"idK"`))
	after := f.mustImport(azimuth.ImportOptions{InputPath: run})
	if before.Artifact.SHA256 == after.Artifact.SHA256 {
		t.Fatalf("expected a new hash when the result rows change")
	}
}

func TestCanonicalJSONCanNameAnySuite(t *testing.T) {
	f := newExamFiles(t)
	for _, suite := range []string{"swe26", "sregym", "ifeval"} {
		p := f.write("canon-"+suite+".json", fmt.Sprintf(`{"suite":%q,"task":"six bugs","subject":{"model":"M"},"metrics":[{"key":"solve_rate","label":"Solve rate","value":50,"unit":"%%","direction":"higher"}]}`, suite))
		if rec := f.mustImport(azimuth.ImportOptions{InputPath: p}); rec.Artifact.Format != "canonical" || rec.Suite != suite {
			t.Fatalf("expected canonical %s, got %s %s", suite, rec.Artifact.Format, rec.Suite)
		}
	}
}
