package azimuth_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	azimuthroot "github.com/mattmartinez/azimuth"
	"github.com/mattmartinez/azimuth/internal/azimuth"
)

func ptr[T any](v T) *T { return &v }

// exam imports one receipt with the given solved count per seed.
func (f *examFiles) exam(id string, opts azimuth.ImportOptions, secs int, solved ...int) azimuth.RunRecord {
	f.t.Helper()
	rows := ""
	for i, n := range solved {
		rows += sixTasks("swe26", fmt.Sprintf("%s-s%d", id, i+1), id, n, secs+i, "")
	}
	opts.InputPath, opts.RunID = f.write(id+".jsonl", rows), id
	return f.mustImport(opts)
}

// compile builds the tree from one family whose steps and branches come from the caller.
func (f *examFiles) compile(steps string) *azimuth.TreePayload {
	f.t.Helper()
	files := map[string]string{
		"tuneables.yaml": "version: 1\nrig:\n  workstation: {name: workstation, gpu: \"RTX 5070 Ti\", vram_gib: 16}\nsources: {}\n",
		"lineage.yaml":   "version: 1\nfamilies:\n  - id: m\n    name: M\n    short_name: M\n    host_role: workstation\n    tier: active\n    desc: d\n    summary: s\n    base_config: {base: M}\n" + steps,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(f.cfg, name), []byte(body), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	rc, res, err := azimuth.RunCollector(azimuth.CompileOptions{
		ConfigDir: f.cfg, RepoRoot: f.dir, StatePath: filepath.Join(f.dir, "state.json"), Seed: true, SkipNetwork: true, Strict: true,
	})
	if err != nil || rc != 0 {
		f.t.Fatalf("compile failed: rc=%d err=%v", rc, err)
	}
	return res.Tree
}

func delta(t *testing.T, deltas []azimuth.RunMetricDelta, key string) azimuth.RunMetricDelta {
	t.Helper()
	for _, d := range deltas {
		if d.Key == key {
			return d
		}
	}
	t.Fatalf("no %s in %+v", key, deltas)
	return azimuth.RunMetricDelta{}
}

const twoSteps = `    steps:
      - {id: s1, title: First, state: sup, date: "2026-12-20", why: w, runs: [before]}
      - {id: s2, title: Second, parent: s1, state: live, date: "2026-12-21", why: w, set: {base: M2}, runs: [after]}
`

var fullSetup = azimuth.ImportOptions{Thinking: "high", TimeLimit: 1200, Context: ptr(196608)}

func TestUnrecordedSettingsProveNothing(t *testing.T) {
	noLimit := fullSetup
	noLimit.TimeLimit = 0
	noContext := fullSetup
	noContext.Context = nil
	for name, tc := range map[string]struct {
		before, after azimuth.ImportOptions
		caveats       []string
	}{
		"everything recorded": {fullSetup, fullSetup, nil},
		"one side":            {noLimit, fullSetup, []string{"No change counts as real yet: time limit not recorded for before."}},
		"both sides":          {noContext, noContext, []string{"No change counts as real yet: context not recorded for either run."}},
		"nothing recorded":    {azimuth.ImportOptions{}, fullSetup, []string{"No change counts as real yet: context not recorded for before, thinking level not recorded for before, time limit not recorded for before."}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newExamFiles(t)
			f.exam("before", tc.before, 900, 1, 1, 2)
			f.exam("after", tc.after, 300, 6, 6, 5)
			got := f.compile(twoSteps).Families[0].Steps[1].RunResults[0]
			if !got.Comparable || !reflect.DeepEqual(got.Caveats, tc.caveats) {
				t.Fatalf("expected a comparison with caveats %q, got comparable=%v %v %q", tc.caveats, got.Comparable, got.MismatchReasons, got.Caveats)
			}
			real := tc.caveats == nil
			for _, key := range []string{"solve_rate", "run_time_min"} {
				if d := delta(t, got.Deltas, key); d.WithinNoise == real || d.Improved != real {
					t.Fatalf("%s from %v to %v: expected real=%v, got within_noise=%v improved=%v", key, d.Before, d.After, real, d.WithinNoise, d.Improved)
				}
			}
		})
	}
}

func TestDifferentSettingsDoNotCompare(t *testing.T) {
	short := fullSetup
	short.TimeLimit = 600
	f := newExamFiles(t)
	f.exam("before", short, 300, 1)
	f.exam("after", fullSetup, 300, 6)
	got := f.compile(twoSteps).Families[0].Steps[1].RunResults[0]
	if want := []string{"time limit 600 vs 1200"}; got.Comparable || len(got.Deltas) != 0 || !reflect.DeepEqual(got.MismatchReasons, want) {
		t.Fatalf("expected %v, got comparable=%v %v", want, got.Comparable, got.MismatchReasons)
	}

	// The same rule holds for any suite that records an agent, a profile, or a time limit.
	canon := func(agent string) *azimuth.RunRecord {
		p := f.write(agent+".json", fmt.Sprintf(`{"suite":"my-tools","task":"calls","subject":{"model":"M"},"conditions":{"extra":{"agent":%q}},"metrics":[{"key":"accuracy","label":"Accuracy","value":50,"unit":"%%","direction":"higher"}]}`, agent))
		rec := f.mustImport(azimuth.ImportOptions{InputPath: p})
		return &rec
	}
	if ok, reasons, _ := azimuth.CompareRuns(canon("omp"), canon("other")); ok || !reflect.DeepEqual(reasons, []string{"agent omp vs other"}) {
		t.Fatalf("expected the agents to block the comparison, got comparable=%v %v", ok, reasons)
	}
}

// A solve rate has six tasks behind it even in one run. A run time has one number.
func TestOneRunEachProvesNoChangeInTime(t *testing.T) {
	f := newExamFiles(t)
	f.exam("before", fullSetup, 900, 0)
	f.exam("after", fullSetup, 300, 6)
	got := f.compile(twoSteps).Families[0].Steps[1].RunResults[0]
	if want := []string{"One run on each side can't show a real change in run time or output tokens."}; !reflect.DeepEqual(got.Caveats, want) {
		t.Fatalf("expected %q, got %q", want, got.Caveats)
	}
	if d := delta(t, got.Deltas, "run_time_min"); !d.WithinNoise || d.Improved || *d.BeforeCount != 1 || *d.AfterCount != 1 {
		t.Fatalf("90 against 30 minutes from one run each proves nothing, got %+v", d)
	}
	if d := delta(t, got.Deltas, "solve_rate"); d.WithinNoise || !d.Improved {
		t.Fatalf("0/6 against 6/6 is a real change, got %+v", d)
	}
}

// A model that fixes only the quick incidents must not look fast.
func TestFixTimesCompareTheSameIncidents(t *testing.T) {
	f := newExamFiles(t)
	run := func(id string, fixSecs ...int) *azimuth.RunRecord {
		rows := ""
		for i, s := range fixSecs {
			rows += fmt.Sprintf(`{"suite":"sregym","model":%q,"run":%q,"agent":"omp","profile":"svelte","problem":"p%d","mitigation_passed":%v,"ttm_s":%d,"secs":900,"out_tokens":1000}`+"\n", id, id, i, s > 0, max(s, 1))
		}
		opts := fullSetup
		opts.InputPath, opts.RunID = f.write(id+".jsonl", rows), id
		rec := f.mustImport(opts)
		return &rec
	}
	before := run("before", 200, 300, 400, 500, 1900, 2000)
	for name, tc := range map[string]struct {
		after         *azimuth.RunRecord
		noise         bool
		was, now      float64
		incidentCount int
	}{
		"only the quick ones": {run("quick", 210, 290, 400, 500, 0, 0), true, 350, 350, 4},
		"twice as fast":       {run("fast", 100, 150, 200, 250, 0, 0), false, 350, 175, 4},
		"one in common":       {run("one", 100, 0, 0, 0, 0, 0), true, 883.3, 100, 1},
	} {
		ok, reasons, deltas := azimuth.CompareRuns(before, tc.after)
		if !ok {
			t.Fatalf("%s: expected a comparison, got %v", name, reasons)
		}
		d := delta(t, deltas, "mean_ttm_fixed_s")
		if d.WithinNoise != tc.noise || d.Improved == tc.noise || d.Before != tc.was || d.After != tc.now || *d.AfterCount != tc.incidentCount {
			t.Fatalf("%s: got %+v", name, d)
		}
	}
}

func TestStepsAndBranchesCompareWithTheLiveStep(t *testing.T) {
	f := newExamFiles(t)
	f.exam("old", fullSetup, 900, 1, 1, 2)
	f.exam("mid", fullSetup, 600, 3, 3, 3)
	f.exam("live", fullSetup, 300, 6, 6, 5)
	f.exam("try", fullSetup, 300, 1, 0, 1)
	other := fullSetup
	other.Context = ptr(131072)
	f.exam("ctx", other, 300, 6, 6, 5)
	const tree = `    steps:
      - {id: s1, title: First, state: sup, date: "2026-12-20", why: w, runs: [old]}
      - {id: s2, title: Second, parent: s1, state: sup, date: "2026-12-21", why: w, set: {base: M2}, runs: [mid]}
      - {id: s3, title: Third, parent: s2, state: %s, date: "2026-12-22", why: w, set: {base: M3}, runs: [live]}
    branches:
      - {id: b1, parent: s1, key: base, title: Try, state: pruned, date: "2026-12-23", old: M, new: X, why: w, runs: [try, ctx]}
`
	fam := f.compile(fmt.Sprintf(tree, "live")).Families[0]
	step, branch := fam.Steps[0].RunResults[0], fam.Branches[0].RunResults
	if step.BaselineRunID != nil || step.VsLive == nil || *step.VsLive.BaselineRunID != "live" {
		t.Fatalf("the first step has no parent, but it still compares with the live step: %+v", step)
	}
	if d := delta(t, step.VsLive.Deltas, "solve_rate"); *d.BeforePassed != 17 || d.WithinNoise || d.Improved {
		t.Fatalf("expected the live step as the baseline, got %+v", d)
	}
	if got := branch[0]; *got.BaselineRunID != "old" || *got.VsLive.BaselineRunID != "live" {
		t.Fatalf("expected parent run old and live run live, got %+v", got)
	}
	if got := branch[1].VsLive; got.Comparable || !reflect.DeepEqual(got.MismatchReasons, []string{"ctx 196608 vs 131072"}) {
		t.Fatalf("expected the reason the runs don't compare, got %+v", got)
	}
	if fam.Steps[2].RunResults[0].VsLive != nil {
		t.Fatalf("the live step has nothing to compare with itself")
	}

	for _, st := range f.compile(fmt.Sprintf(tree, "testing")).Families[0].Steps {
		if st.RunResults[0].VsLive != nil {
			t.Fatalf("step %s compares with a live step that does not exist", st.ID)
		}
	}
}

func TestExportsSayWhenAChangeIsNotReal(t *testing.T) {
	f := newExamFiles(t)
	f.exam("before", fullSetup, 600, 4)
	f.exam("after", fullSetup, 600, 5)
	f.compile(twoSteps)
	md, err := azimuth.ExportFamily(azimuth.ExportOptions{ConfigDir: f.cfg, FamilyID: "m", Format: "markdown"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md, "can't tell apart yet") || strings.Contains(md, "within noise") {
		t.Fatalf("expected the plain wording in the export, got:\n%s", md)
	}
}

// A receipt keeps the command that made it. A page that anyone can open must not show the user name in it.
func TestExportedSiteHidesHomeFolders(t *testing.T) {
	f := newExamFiles(t)
	for id, command := range map[string]string{
		"before": `azimuth import /home/alice/bench/results.jsonl --run "/home/alice/x y"`,
		"after":  `azimuth import C:\Users\alice\results.jsonl --config=/Users/alice/rig --log https://example.test/home/alice/log`,
	} {
		p := f.write(id+".jsonl", sixTasks("swe26", id, "M", 5, 60, ""))
		f.mustImport(azimuth.ImportOptions{InputPath: p, RunID: id, Command: command})
	}
	f.compile(twoSteps)
	out := filepath.Join(f.dir, "site")
	if _, err := azimuth.ExportSite(azimuth.ExportSiteOptions{ConfigDir: f.cfg, RepoRoot: f.dir, OutDir: out, WebFS: azimuthroot.WebFS}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(out, "api", "tree.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`~/bench/results.jsonl --run \"~/x y\"`, `~\\results.jsonl --config=~/rig`, `https://example.test/home/alice/log`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("expected %s in the exported tree", want)
		}
	}
	if strings.Contains(string(raw), "/home/alice/bench") || strings.Contains(string(raw), `Users\\alice`) || strings.Contains(string(raw), "/Users/alice") {
		t.Errorf("a home folder is still in the exported tree")
	}
}
