package azimuth_test

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattmartinez/azimuth/internal/azimuth"
)

func TestKilnSwe26MultiSeedImportWilsonAndComparability(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "rig")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a shared swe26 results JSONL containing 3 seeds of Arm A (13/18: 5, 4, 4)
	// and 4 seeds of Arm D (17/24: 4, 4, 4, 5) on the exact same 6 tasks.
	resultsPath := filepath.Join(tmp, "swe26_results.jsonl")
	jsonl := "" +
		// Arm A seed 1: 5/6 (all except cse), 34 min total
		`{"suite":"swe26","run":"armA-r1","model":"muse-armA","task":"swe26_sympy_cse","passed":false,"secs":600,"out_tokens":20000}` + "\n" +
		`{"suite":"swe26","run":"armA-r1","model":"muse-armA","task":"swe26_sympy_polycyclic","passed":true,"secs":360,"out_tokens":15000}` + "\n" +
		`{"suite":"swe26","run":"armA-r1","model":"muse-armA","task":"swe26_sympy_heurisch","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armA-r1","model":"muse-armA","task":"swe26_nx_arborescence","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armA-r1","model":"muse-armA","task":"swe26_mypy_narrow_lkv","passed":true,"secs":240,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armA-r1","model":"muse-armA","task":"swe26_django_annot_transform","passed":true,"secs":240,"out_tokens":11000}` + "\n" +
		// Arm A seed 2: 4/6, 38 min total
		`{"suite":"swe26","run":"armA-r2","model":"muse-armA","task":"swe26_sympy_cse","passed":false,"secs":600,"out_tokens":22000}` + "\n" +
		`{"suite":"swe26","run":"armA-r2","model":"muse-armA","task":"swe26_sympy_polycyclic","passed":false,"secs":600,"out_tokens":20000}` + "\n" +
		`{"suite":"swe26","run":"armA-r2","model":"muse-armA","task":"swe26_sympy_heurisch","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armA-r2","model":"muse-armA","task":"swe26_nx_arborescence","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armA-r2","model":"muse-armA","task":"swe26_mypy_narrow_lkv","passed":true,"secs":240,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armA-r2","model":"muse-armA","task":"swe26_django_annot_transform","passed":true,"secs":240,"out_tokens":11000}` + "\n" +
		// Arm A seed 3: 4/6, 40 min total
		`{"suite":"swe26","run":"armA-r3","model":"muse-armA","task":"swe26_sympy_cse","passed":false,"secs":600,"out_tokens":23000}` + "\n" +
		`{"suite":"swe26","run":"armA-r3","model":"muse-armA","task":"swe26_sympy_polycyclic","passed":true,"secs":420,"out_tokens":16000}` + "\n" +
		`{"suite":"swe26","run":"armA-r3","model":"muse-armA","task":"swe26_sympy_heurisch","passed":true,"secs":360,"out_tokens":14000}` + "\n" +
		`{"suite":"swe26","run":"armA-r3","model":"muse-armA","task":"swe26_nx_arborescence","passed":false,"secs":540,"out_tokens":19000}` + "\n" +
		`{"suite":"swe26","run":"armA-r3","model":"muse-armA","task":"swe26_mypy_narrow_lkv","passed":true,"secs":240,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armA-r3","model":"muse-armA","task":"swe26_django_annot_transform","passed":true,"secs":240,"out_tokens":11000}` + "\n" +
		// Arm D seeds 1..4: 4, 4, 4, 5 (17/24), ~35 min avg
		`{"suite":"swe26","run":"armD-r1","model":"muse-armD","task":"swe26_sympy_cse","passed":false,"secs":540,"out_tokens":20000}` + "\n" +
		`{"suite":"swe26","run":"armD-r1","model":"muse-armD","task":"swe26_sympy_polycyclic","passed":false,"secs":540,"out_tokens":18000}` + "\n" +
		`{"suite":"swe26","run":"armD-r1","model":"muse-armD","task":"swe26_sympy_heurisch","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armD-r1","model":"muse-armD","task":"swe26_nx_arborescence","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armD-r1","model":"muse-armD","task":"swe26_mypy_narrow_lkv","passed":true,"secs":210,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armD-r1","model":"muse-armD","task":"swe26_django_annot_transform","passed":true,"secs":210,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armD-r2","model":"muse-armD","task":"swe26_sympy_cse","passed":false,"secs":540,"out_tokens":20000}` + "\n" +
		`{"suite":"swe26","run":"armD-r2","model":"muse-armD","task":"swe26_sympy_polycyclic","passed":false,"secs":540,"out_tokens":18000}` + "\n" +
		`{"suite":"swe26","run":"armD-r2","model":"muse-armD","task":"swe26_sympy_heurisch","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armD-r2","model":"muse-armD","task":"swe26_nx_arborescence","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armD-r2","model":"muse-armD","task":"swe26_mypy_narrow_lkv","passed":true,"secs":210,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armD-r2","model":"muse-armD","task":"swe26_django_annot_transform","passed":true,"secs":210,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armD-r3","model":"muse-armD","task":"swe26_sympy_cse","passed":false,"secs":540,"out_tokens":20000}` + "\n" +
		`{"suite":"swe26","run":"armD-r3","model":"muse-armD","task":"swe26_sympy_polycyclic","passed":true,"secs":420,"out_tokens":15000}` + "\n" +
		`{"suite":"swe26","run":"armD-r3","model":"muse-armD","task":"swe26_sympy_heurisch","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armD-r3","model":"muse-armD","task":"swe26_nx_arborescence","passed":false,"secs":480,"out_tokens":18000}` + "\n" +
		`{"suite":"swe26","run":"armD-r3","model":"muse-armD","task":"swe26_mypy_narrow_lkv","passed":true,"secs":210,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armD-r3","model":"muse-armD","task":"swe26_django_annot_transform","passed":true,"secs":210,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armD-r4","model":"muse-armD","task":"swe26_sympy_cse","passed":false,"secs":540,"out_tokens":20000}` + "\n" +
		`{"suite":"swe26","run":"armD-r4","model":"muse-armD","task":"swe26_sympy_polycyclic","passed":true,"secs":360,"out_tokens":15000}` + "\n" +
		`{"suite":"swe26","run":"armD-r4","model":"muse-armD","task":"swe26_sympy_heurisch","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armD-r4","model":"muse-armD","task":"swe26_nx_arborescence","passed":true,"secs":300,"out_tokens":12000}` + "\n" +
		`{"suite":"swe26","run":"armD-r4","model":"muse-armD","task":"swe26_mypy_narrow_lkv","passed":true,"secs":210,"out_tokens":10000}` + "\n" +
		`{"suite":"swe26","run":"armD-r4","model":"muse-armD","task":"swe26_django_annot_transform","passed":true,"secs":210,"out_tokens":10000}` + "\n"
	if err := os.WriteFile(resultsPath, []byte(jsonl), 0o644); err != nil {
		t.Fatal(err)
	}

	writeKilnRun := func(name, model, build string) string {
		p := filepath.Join(tmp, name+".run.json")
		body := `{
  "v": 1,
  "id": "20261226-` + name + `",
  "kind": "exam",
  "name": "` + name + `",
  "model": "` + model + `",
  "exam": "swe26",
  "status": "done",
  "started": "2026-12-26T15:00:00Z",
  "ended": "2026-12-26T15:35:00Z",
  "results": ["` + resultsPath + `"],
  "settings": {"thinking": "high", "context": 196608, "time_limit_s": 1200},
  "engine": {"name": "basalt", "version": "0.11.0", "build": "` + build + `"}
}`
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	armAPaths := []string{
		writeKilnRun("armA-r1", "muse-armA", "75550c55eb"),
		writeKilnRun("armA-r2", "muse-armA", "75550c55eb"),
		writeKilnRun("armA-r3", "muse-armA", "75550c55eb"),
	}
	armDPaths := []string{
		writeKilnRun("armD-r1", "muse-armD", "75550c55eb"),
		writeKilnRun("armD-r2", "muse-armD", "75550c55eb"),
		writeKilnRun("armD-r3", "muse-armD", "75550c55eb"),
		writeKilnRun("armD-r4", "muse-armD", "75550c55eb"),
	}

	resA, err := azimuth.ImportArtifact(azimuth.ImportOptions{
		InputPaths: armAPaths,
		ConfigDir:  cfgDir,
		Rig:        "RTX 5070 Ti",
	})
	if err != nil {
		t.Fatalf("ImportArtifact Arm A kiln runs failed: %v", err)
	}
	resD, err := azimuth.ImportArtifact(azimuth.ImportOptions{
		InputPaths: armDPaths,
		ConfigDir:  cfgDir,
		Rig:        "RTX 5070 Ti",
	})
	if err != nil {
		t.Fatalf("ImportArtifact Arm D kiln runs failed: %v", err)
	}

	// Verify Arm A pooled stats: 13/18 (72.2%), Wilson 95% CI ~49.1..87.5%, 3 seeds [5, 4, 4], engine build recorded.
	mA := resA.Record.Metrics[0]
	if mA.Passed == nil || *mA.Passed != 13 || mA.Total == nil || *mA.Total != 18 {
		t.Fatalf("expected 13/18 for Arm A, got %+v", mA)
	}
	if mA.CILow == nil || mA.CIHigh == nil || math.Abs(*mA.CILow-49.1) > 0.2 || math.Abs(*mA.CIHigh-87.5) > 0.2 {
		t.Fatalf("expected Wilson 95%% CI ~49.1..87.5%%, got %v..%v", mA.CILow, mA.CIHigh)
	}
	if len(mA.Seeds) != 3 || mA.SeedOf == nil || *mA.SeedOf != 6 {
		t.Fatalf("expected 3 seeds of 6, got seeds=%v of=%v", mA.Seeds, mA.SeedOf)
	}
	if resA.Record.Subject.Engine != "basalt 0.11.0 (75550c55eb)" {
		t.Fatalf("expected KILN engine build preserved, got %q", resA.Record.Subject.Engine)
	}
	if len(resA.Record.PerTask) != 6 {
		t.Fatalf("expected 6 per-task outcomes, got %d", len(resA.Record.PerTask))
	}

	// Verify Arm A (18 samples) vs Arm D (24 samples) ARE comparable because task_set matches,
	// AND both solve_rate (72.2% vs 70.8%) and run_time_min (37.3m vs 34.8m) are flagged within_noise!
	if resA.Record.ComparisonKey != resD.Record.ComparisonKey {
		t.Fatalf("expected matching comparison keys for same task_set across 3 vs 4 seeds, got %s vs %s", resA.Record.ComparisonKey, resD.Record.ComparisonKey)
	}
	comp, reasons, deltas := azimuth.CompareRuns(&resA.Record, &resD.Record)
	if !comp {
		t.Fatalf("expected Arm A (18) vs Arm D (24) to be comparable, got reasons=%v", reasons)
	}
	byKey := map[string]azimuth.RunMetricDelta{}
	for _, d := range deltas {
		byKey[d.Key] = d
	}
	if sr, ok := byKey["solve_rate"]; !ok || !sr.WithinNoise || sr.Improved {
		t.Fatalf("expected solve_rate 13/18 vs 17/24 to be within_noise, got %+v", sr)
	}
	if rt, ok := byKey["run_time_min"]; !ok || !rt.WithinNoise || rt.Improved {
		t.Fatalf("expected noisy run_time_min delta (37.3m vs 34.8m) to be within_noise, got %+v", rt)
	}

	// Also test direct swe26 JSONL import with glob selector.
	resGlob, err := azimuth.ImportArtifact(azimuth.ImportOptions{
		InputPath: resultsPath,
		ConfigDir: cfgDir,
		RunName:   "armD-*",
		Rig:       "RTX 5070 Ti",
	})
	if err != nil {
		t.Fatalf("swe26 glob import failed: %v", err)
	}
	if resGlob.Record.Metrics[0].Passed == nil || *resGlob.Record.Metrics[0].Passed != 17 || *resGlob.Record.Metrics[0].Total != 24 {
		t.Fatalf("expected 17/24 from swe26 glob import, got %+v", resGlob.Record.Metrics[0])
	}
}

func TestSREGymImportUsesMitigationOnly(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "rig")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(tmp, "sregym.jsonl")
	// Row 1: diagnosis true, mitigation false -> FAIL
	// Row 2: diagnosis true, mitigation null (incomplete) -> skipped from denominator
	// Row 3: diagnosis false, mitigation true -> PASS
	body := "" +
		`{"suite":"sregym","ts":"2026-12-20T04:00:00Z","model":"muse-30b","run":"s1","agent":"stratus","profile":"svelte","problem":"p1","diagnosis_passed":true,"mitigation_passed":false,"ttm_s":880.0,"secs":1200.0,"out_tokens":10000}` + "\n" +
		`{"suite":"sregym","ts":"2026-12-20T05:00:00Z","model":"muse-30b","run":"s1","agent":"stratus","profile":"svelte","problem":"p2","diagnosis_passed":true,"mitigation_passed":null,"ttm_s":null,"secs":1500.0,"out_tokens":12000}` + "\n" +
		`{"suite":"sregym","ts":"2026-12-20T06:00:00Z","model":"muse-30b","run":"s1","agent":"stratus","profile":"svelte","problem":"p3","diagnosis_passed":false,"mitigation_passed":true,"ttm_s":660.0,"secs":900.0,"out_tokens":9000}` + "\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := azimuth.ImportArtifact(azimuth.ImportOptions{
		InputPath: p,
		ConfigDir: cfgDir,
		Rig:       "RTX 5070 Ti",
	})
	if err != nil {
		t.Fatalf("SREGym import failed: %v", err)
	}
	m := res.Record.Metrics[0]
	if m.Key != "mitigation_rate" || m.Passed == nil || *m.Passed != 1 || m.Total == nil || *m.Total != 2 {
		t.Fatalf("expected mitigation_rate 1/2 (ignoring self-graded diagnosis and null mitigation), got %+v", m)
	}
	if res.Record.Conditions.Extra["profile"] != "svelte" {
		t.Fatalf("expected profile=svelte recorded in conditions.extra, got %+v", res.Record.Conditions.Extra)
	}
}

func TestSourceIncludeExcludeRegexFilters(t *testing.T) {
	// Invalid regex must fail ValidateTuneables loudly.
	bad := map[string]any{
		"sources": map[string]any{
			"hf_orgs": []any{
				map[string]any{"id": "bad_src", "author": "acme", "exclude": []any{"[unclosed"}},
			},
		},
	}
	if err := azimuth.ValidateTuneables(bad); err == nil {
		t.Fatalf("expected ValidateTuneables to reject invalid regex")
	}

	// Valid include/exclude must drop image repos while keeping text models.
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "rig")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tuneYAML := `version: 1
rig:
  workstation:
    name: workstation
    gpu: "RTX 5070 Ti"
    vram_gib: 16
sources:
  github_prs:
    - id: pr_filtered
      repo: acme/engine
      include:
        - "(?i)qwen|muse|dflash"
      exclude:
        - "(?i)docs|image"
      quiet_after_days: 30
`
	linYAML := `version: 1
families:
  - id: m1
    name: "Model One"
    short_name: "M1"
    host_role: workstation
    tier: active
    desc: "Test"
    summary: "Test"
    base_config: { base: "M1" }
    steps:
      - id: s1
        title: "Live"
        state: live
        date: "2026-12-20"
        why: "Live."
`
	_ = os.WriteFile(filepath.Join(cfgDir, "tuneables.yaml"), []byte(tuneYAML), 0o644)
	_ = os.WriteFile(filepath.Join(cfgDir, "lineage.yaml"), []byte(linYAML), 0o644)

	hooks := &azimuth.FetchHooks{
		GitHubPRs: func(cfg map[string]any, etag *string, ua string) (int, []azimuth.FetchedItem, *string, error) {
			ts := "2026-12-26T12:00:00Z"
			return 200, []azimuth.FetchedItem{
				{ItemID: "gh_pr:acme/engine#1", Kind: "github_pr", Title: "Add image diffusion pipeline for Qwen", URL: "https://github.com/acme/engine/pull/1", PublishedAt: &ts, State: "open"},
				{ItemID: "gh_pr:acme/engine#2", Kind: "github_pr", Title: "Fix typo in unrelated module", URL: "https://github.com/acme/engine/pull/2", PublishedAt: &ts, State: "open"},
				{ItemID: "gh_pr:acme/engine#3", Kind: "github_pr", Title: "Speed up Muse DFlash 2 decode", URL: "https://github.com/acme/engine/pull/3", PublishedAt: &ts, State: "merged"},
			}, nil, nil
		},
	}

	rc, res, err := azimuth.RunCollector(azimuth.CompileOptions{
		ConfigDir: cfgDir,
		RepoRoot:  tmp,
		StatePath: filepath.Join(tmp, "state.json"),
		Strict:    true,
		Hooks:     hooks,
	})
	if err != nil || rc != 0 {
		t.Fatalf("RunCollector failed: rc=%d err=%v", rc, err)
	}
	if len(res.Intake.Items) != 1 || res.Intake.Items[0].Title != "Speed up Muse DFlash 2 decode" {
		t.Fatalf("expected only included non-excluded PR, got %+v", res.Intake.Items)
	}
}
