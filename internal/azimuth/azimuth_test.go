package azimuth_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	azimuthroot "github.com/mattmartinez/azimuth"
	"github.com/mattmartinez/azimuth/internal/azimuth"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func TestParentInheritanceAndDiffs(t *testing.T) {
	lineage := map[string]any{
		"version": 1,
		"families": []any{
			map[string]any{
				"id":          "test-fam",
				"name":        "Test Model",
				"desc":        "Synthetic test family",
				"base_config": map[string]any{"quant": "Q4_K_M", "context": "65,536", "temp": "0.6"},
				"steps": []any{
					map[string]any{"id": "s1", "title": "Baseline", "state": "sup"},
					map[string]any{
						"id": "s2", "title": "Raise context", "state": "live",
						"set": map[string]any{"context": "131,072", "temp": "0.8"},
					},
				},
				"branches": []any{
					map[string]any{
						"id": "b1", "key": "quant", "title": "Try IQ4_NL",
						"state": "pruned", "parent": "s2", "new": "IQ4_NL",
					},
				},
			},
		},
	}

	tmp := t.TempDir()
	tree, err := azimuth.BuildTreeJSON(tmp, tmp, map[string]any{}, lineage, nil)
	if err != nil {
		t.Fatalf("BuildTreeJSON failed: %v", err)
	}
	fam := tree.Families[0]
	if fam.Steps[0].EffectiveConfig["context"] != "65,536" {
		t.Fatalf("unexpected s1 context: %v", fam.Steps[0].EffectiveConfig)
	}
	if fam.Steps[1].EffectiveConfig["context"] != "131,072" {
		t.Fatalf("unexpected s2 context: %v", fam.Steps[1].EffectiveConfig)
	}
	if diff := fam.Steps[1].Changes["context"]; len(diff) != 2 || diff[0] != "65,536" || diff[1] != "131,072" {
		t.Fatalf("unexpected s2 context diff: %v", diff)
	}
	if fam.Branches[0].Old != "Q4_K_M" || fam.Branches[0].New != "IQ4_NL" {
		t.Fatalf("unexpected branch old/new: %s -> %s", fam.Branches[0].Old, fam.Branches[0].New)
	}
}

func TestValidationRejectsUnknownKnobAndBadParent(t *testing.T) {
	badKnob := map[string]any{
		"version": 1,
		"families": []any{
			map[string]any{
				"id": "x", "name": "X", "desc": "D",
				"steps": []any{
					map[string]any{"id": "s1", "title": "T", "state": "live", "set": map[string]any{"bogus_knob": "1"}},
				},
			},
		},
	}
	if _, _, err := azimuth.ValidateLineage(badKnob); err == nil || !strings.Contains(err.Error(), "unknown knob") {
		t.Fatalf("expected unknown knob error, got %v", err)
	}

	badParent := map[string]any{
		"version": 1,
		"families": []any{
			map[string]any{
				"id": "x", "name": "X", "desc": "D",
				"steps": []any{map[string]any{"id": "s1", "title": "T", "state": "live"}},
				"branches": []any{
					map[string]any{"id": "b1", "key": "quant", "title": "B", "state": "queued", "parent": "missing"},
				},
			},
		},
	}
	if _, _, err := azimuth.ValidateLineage(badParent); err == nil || !strings.Contains(err.Error(), "unknown parent step") {
		t.Fatalf("expected unknown parent error, got %v", err)
	}
}

func TestPreservesLastGoodTreeOnValidationError(t *testing.T) {
	tmp := t.TempDir()
	cfg := filepath.Join(tmp, "cfg")
	out := filepath.Join(tmp, "out")
	state := filepath.Join(tmp, "state.json")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(cfg, "tuneables.yaml"), []byte("version: 1\nsources: {}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cfg, "lineage.yaml"), []byte(`version: 1
families:
  - id: ok
    name: Good
    desc: Good family
    steps:
      - id: s1
        title: Live
        state: live
`), 0o644)

	store := azimuth.NewAPIStore()
	rc, _, err := azimuth.RunCollector(azimuth.CompileOptions{
		RepoRoot: cfg, ConfigDir: cfg, StatePath: state, OutDir: out,
		Seed: true, SkipNetwork: true, Strict: true, OnCompiled: store.Update,
	})
	if err != nil || rc != 0 {
		t.Fatalf("expected initial success, got rc=%d err=%v", rc, err)
	}

	// Break lineage.yaml
	_ = os.WriteFile(filepath.Join(cfg, "lineage.yaml"), []byte("version: 1\nfamilies: []\n"), 0o644)
	rc2, _, err := azimuth.RunCollector(azimuth.CompileOptions{
		RepoRoot: cfg, ConfigDir: cfg, StatePath: state, OutDir: out,
		SkipNetwork: true, Strict: true, OnCompiled: store.Update,
	})
	if err != nil || rc2 != 2 {
		t.Fatalf("expected strict rc=2, got rc=%d err=%v", rc2, err)
	}

	// Last-good tree.json preserved on disk
	var tree azimuth.TreePayload
	data, err := os.ReadFile(filepath.Join(out, "tree.json"))
	if err != nil || json.Unmarshal(data, &tree) != nil {
		t.Fatalf("failed reading preserved tree.json: %v", err)
	}
	if len(tree.Families) != 1 || tree.Families[0].ID != "ok" {
		t.Fatalf("tree.json was not preserved: %+v", tree.Families)
	}

	var health azimuth.HealthPayload
	hdata, _ := os.ReadFile(filepath.Join(out, "health.json"))
	_ = json.Unmarshal(hdata, &health)
	if health.OK || health.Overall != "degraded" || health.ValidationError == nil {
		t.Fatalf("expected degraded health with validation_error, got %+v", health)
	}

	// Break tuneables.yaml mid-run in serve mode (no OutDir) and verify APIStore publishes degraded health
	// while preserving the last good tree and counts.
	_ = os.WriteFile(filepath.Join(cfg, "tuneables.yaml"), []byte("version: [unclosed\n"), 0o644)
	rc3, _, err3 := azimuth.RunCollector(azimuth.CompileOptions{
		RepoRoot: cfg, ConfigDir: cfg, StatePath: state,
		SkipNetwork: true, Strict: false, OnCompiled: store.Update,
	})
	if err3 == nil || rc3 == 0 {
		t.Fatalf("expected error on broken tuneables.yaml, got rc=%d err=%v", rc3, err3)
	}
	webRoot, _ := fs.Sub(azimuthroot.WebFS, "web")
	h := azimuth.NewHandler(webRoot, store)
	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/api/health.json", nil))
	var memHealth azimuth.HealthPayload
	_ = json.Unmarshal(recHealth.Body.Bytes(), &memHealth)
	if memHealth.OK || memHealth.Overall != "degraded" || memHealth.ValidationError == nil || memHealth.LiveFamilies == nil || *memHealth.LiveFamilies != 1 {
		t.Fatalf("expected degraded in-memory health with preserved live_families=1, got %+v", memHealth)
	}
}

func TestWorkbenchHydrationAndRouterDrift(t *testing.T) {
	tmp := t.TempDir()
	wbPath := filepath.Join(tmp, "results.jsonl")
	_ = os.WriteFile(wbPath, []byte(strings.Join([]string{
		`{"model":"m-parent","scenario":"R1","wall_s":100.0,"tok_per_s":50.0,"bugs_found":5,"bugs_total":5,"false_positives":0}`,
		`{"model":"m-parent","scenario":"E1","wall_s":100.0,"tok_per_s":50.0,"plan_pass":true}`,
		`{"model":"m-live","scenario":"R1","wall_s":50.0,"tok_per_s":100.0,"cache_hit_pct":90.0,"bugs_found":5,"bugs_total":5,"false_positives":0}`,
		`{"model":"m-live","scenario":"E1","wall_s":50.0,"tok_per_s":100.0,"cache_hit_pct":90.0,"plan_pass":true}`,
		`{"model":"m-pruned","scenario":"R1","wall_s":125.0,"tok_per_s":40.0,"bugs_found":5,"bugs_total":5,"false_positives":1}`,
		`{"model":"m-pruned","scenario":"E1","wall_s":125.0,"tok_per_s":40.0,"plan_pass":true}`,
	}, "\n")+"\n"), 0o644)

	routerPath := filepath.Join(tmp, "profile-router.conf")
	_ = os.WriteFile(routerPath, []byte(`
[*]
temperature = 0.8
top-p = 0.95
min-p = 0.10
reasoning-loop = conclude

[demo-model]
max-context = 262144
kv-dtype = rk8v4
host-kv-mib = 6144
vision = false
expert-residency = host
expert-cache-mib = auto
expert-cache-adaptive = true
`), 0o644)

	tuneables := map[string]any{
		"rig": map[string]any{
			"workstation": map[string]any{
				"workbench_results": "results.jsonl",
				"router_config":     "profile-router.conf",
			},
		},
	}
	lineage := map[string]any{
		"version": 1,
		"families": []any{
			map[string]any{
				"id": "demo", "name": "Demo", "desc": "Demo family", "model_id": "demo-model",
				"base_config": map[string]any{
					"context": "262,144", "kv": "rk8v4", "hostkv": "6,144 MiB", "vision": "off",
					"residency": "host", "cache": "auto (9,655 MiB)", "adaptive": "on",
					"temp": "0.8", "topp": "0.95", "minp": "0.10", "reason": "conclude",
				},
				"steps": []any{
					map[string]any{"id": "s1", "title": "Parent", "state": "sup", "workbench_id": "m-parent"},
					map[string]any{"id": "s2", "title": "Live", "state": "live", "workbench_id": "m-live"},
				},
				"branches": []any{
					map[string]any{
						"id": "b1", "key": "quant", "title": "Heavy quant",
						"state": "pruned", "parent": "s2", "new": "BF16", "workbench_id": "m-pruned",
					},
				},
			},
		},
	}

	tree, err := azimuth.BuildTreeJSON(tmp, tmp, tuneables, lineage, nil)
	if err != nil {
		t.Fatal(err)
	}
	fam := tree.Families[0]
	if len(fam.ConfigDrift) != 0 {
		t.Fatalf("expected 0 drifts, got %v", fam.ConfigDrift)
	}
	if fam.Hero != "100.0" || !strings.Contains(fam.Delta, "-50.0% vs parent") {
		t.Fatalf("unexpected hero/delta: %q / %q", fam.Hero, fam.Delta)
	}
	if len(fam.Branches[0].Metrics) == 0 || fam.Branches[0].Metrics[0][2] != "250.0 s" {
		t.Fatalf("unexpected branch metrics: %v", fam.Branches[0].Metrics)
	}

	// Introduce drift
	lineage["families"].([]any)[0].(map[string]any)["base_config"].(map[string]any)["temp"] = "0.6"
	treeDrift, err := azimuth.BuildTreeJSON(tmp, tmp, tuneables, lineage, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(treeDrift.Families[0].ConfigDrift) == 0 || !strings.Contains(treeDrift.Families[0].ConfigDrift[0], "temp") {
		t.Fatalf("expected temp drift, got %v", treeDrift.Families[0].ConfigDrift)
	}
}

func TestSourceHealthStateMachineAndQuietDetection(t *testing.T) {
	st := azimuth.NewStateStore()
	tuneables := map[string]any{
		"priority_keywords": []any{"qwen4", "dflash2"},
		"sources": map[string]any{
			"github_tags": []any{
				map[string]any{"id": "src_ok", "repo": "org/ok", "quiet_after_days": 30},
				map[string]any{"id": "src_fail", "repo": "org/fail", "quiet_after_days": 30},
				map[string]any{"id": "src_auth", "repo": "org/auth", "quiet_after_days": 30},
				map[string]any{"id": "src_quiet", "repo": "org/stale", "quiet_after_days": 7},
			},
		},
	}

	hooks := &azimuth.FetchHooks{
		GitHubTags: func(cfg map[string]any, etag *string, _ string) (int, []azimuth.FetchedItem, *string, error) {
			id := cfg["id"].(string)
			switch id {
			case "src_ok":
				v1 := `"v1"`
				if etag != nil && *etag == v1 {
					return 304, nil, etag, nil
				}
				return 200, []azimuth.FetchedItem{{
					ItemID: "gh_tag:org/ok:v1", Kind: "github_tag",
					Title: "qwen4 DFlash2 v1", URL: "https://github.com/org/ok/releases/tag/v1",
					Summary: "adds dflash2",
				}}, &v1, nil
			case "src_auth":
				return 401, nil, etag, fmt.Errorf("HTTP 401: Bad credentials")
			case "src_quiet":
				oldTS := "2020-01-01T00:00:00Z"
				q1 := `"q1"`
				return 200, []azimuth.FetchedItem{{
					ItemID: "gh_tag:org/stale:v0.1", Kind: "github_tag",
					Title: "stale v0.1", URL: "https://github.com/org/stale/releases/tag/v0.1",
					PublishedAt: &oldTS, Summary: "old",
				}}, &q1, nil
			default:
				return 502, nil, etag, fmt.Errorf("HTTP 502: Bad Gateway")
			}
		},
	}

	st1 := azimuth.PollSources(st, tuneables, false, false, azimuth.DefaultUserAgent, hooks)
	byID := map[string]azimuth.SourceStatus{}
	for _, s := range st1.Sources {
		byID[s.ID] = s
	}
	if byID["src_ok"].State != "ok" || byID["src_fail"].State != "degraded" || byID["src_auth"].State != "needs_auth" || byID["src_quiet"].State != "quiet" {
		t.Fatalf("unexpected run1 states: %+v", byID)
	}

	azimuth.PollSources(st, tuneables, false, false, azimuth.DefaultUserAgent, hooks)
	st3 := azimuth.PollSources(st, tuneables, false, false, azimuth.DefaultUserAgent, hooks)
	byID3 := map[string]azimuth.SourceStatus{}
	for _, s := range st3.Sources {
		byID3[s.ID] = s
	}
	if byID3["src_fail"].State != "broken" || byID3["src_fail"].ConsecutiveFailures != 3 {
		t.Fatalf("expected 3-strike broken, got %+v", byID3["src_fail"])
	}
	if byID3["src_auth"].State != "needs_auth" || byID3["src_auth"].ConsecutiveFailures != 1 {
		t.Fatalf("expected needs_auth paused at 1 failure, got %+v", byID3["src_auth"])
	}

	intake := azimuth.BuildIntakeJSON(st)
	if intake.PriorityCount != 1 {
		t.Fatalf("expected 1 priority item, got %d", intake.PriorityCount)
	}
}

func TestHFLineageWalkAndDrift(t *testing.T) {
	st := azimuth.NewStateStore()
	fakeMeta := map[string]map[string]any{
		"org/Quant-GGUF": {
			"id": "org/Quant-GGUF",
			"cardData": map[string]any{
				"base_model":          "org/FineTune-35B",
				"base_model_relation": "quantized",
				"license":             "apache-2.0",
			},
			"tags":     []any{"gguf", "exl3"},
			"siblings": []any{map[string]any{"rfilename": "model-Q4_K_M.gguf"}},
		},
		"org/FineTune-35B": {
			"id": "org/FineTune-35B",
			"cardData": map[string]any{
				"base_model":          "Qwen/Qwen4-35B-A3B",
				"base_model_relation": "finetune",
				"license":             "apache-2.0",
			},
			"tags":     []any{"abliterated"},
			"siblings": []any{map[string]any{"rfilename": "model.safetensors"}},
		},
		"Qwen/Qwen4-35B-A3B": {
			"id":       "Qwen/Qwen4-35B-A3B",
			"cardData": map[string]any{"license": "apache-2.0"},
			"tags":     []any{"safetensors"},
			"siblings": []any{map[string]any{"rfilename": "model.safetensors"}},
		},
	}

	hooks := &azimuth.FetchHooks{
		HFModelMeta: func(repoID string, _ *string, _ string) (int, map[string]any, *string, error) {
			if m, ok := fakeMeta[repoID]; ok {
				e := `"e1"`
				return 200, m, &e, nil
			}
			return 404, nil, nil, fmt.Errorf("HTTP 404")
		},
		HFModelReadme: func(repoID, _ string) string {
			return "---\nlicense: apache-2.0\n---\n\n# " + repoID + "\n\nThis model checkpoint provides high-precision weights for local inference testing.\n"
		},
	}

	lineage := map[string]any{
		"version": 1,
		"families": []any{
			map[string]any{
				"id": "ft", "name": "FineTune", "desc": "Derived model",
				"hf_repo":     "org/FineTune-35B",
				"base_config": map[string]any{"base": "Qwen4-35B-A3B"},
				"steps":       []any{map[string]any{"id": "s1", "title": "Base", "state": "live", "hf_repo": "org/Quant-GGUF"}},
			},
		},
	}

	chains := azimuth.ResolveHFLineageMap(st, lineage, false, azimuth.DefaultUserAgent, 4, hooks)
	qChain := chains["org/Quant-GGUF"]
	if len(qChain) != 3 || qChain[0].RepoID != "Qwen/Qwen4-35B-A3B" || qChain[2].RepoID != "org/Quant-GGUF" {
		t.Fatalf("unexpected 3-hop chain: %+v", qChain)
	}
	if len(qChain[2].Quant.Formats) == 0 || qChain[2].Summary == "" {
		t.Fatalf("expected quant formats and README summary, got %+v", qChain[2])
	}

	// Verify stale `base` drift triggers on finetune (non-quantized) mismatch
	tmp := t.TempDir()
	tree, err := azimuth.BuildTreeJSON(tmp, tmp, map[string]any{}, lineage, chains)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Families[0].ConfigDrift) != 1 || !strings.Contains(tree.Families[0].ConfigDrift[0], "HF lineage mismatch") {
		t.Fatalf("expected HF lineage mismatch drift, got %v", tree.Families[0].ConfigDrift)
	}
}

func TestExamplesCompileStrictly(t *testing.T) {
	root := repoRoot(t)
	exDir := filepath.Join(root, "examples")
	tmp := t.TempDir()
	rc, res, err := azimuth.RunCollector(azimuth.CompileOptions{
		RepoRoot: exDir, ConfigDir: exDir,
		StatePath: filepath.Join(tmp, "state.json"),
		OutDir:    filepath.Join(tmp, "api"),
		Seed:      true, SkipNetwork: true, Strict: true,
	})
	if err != nil || rc != 0 || res == nil || res.Tree == nil {
		t.Fatalf("examples compile failed: rc=%d err=%v", rc, err)
	}
	if len(res.Tree.Families) < 3 {
		t.Fatalf("expected >=3 example families, got %d", len(res.Tree.Families))
	}
}

func TestBootstrapScaffoldsCompileStrictly(t *testing.T) {
	v32, r64, m48 := 32, 64, 48
	envs := []azimuth.EnvironmentInfo{
		{
			Hostname: "rig-5090", OS: "Linux", Arch: "x86_64", RAMGiB: &r64,
			PrimaryGPU:      &azimuth.GPUInfo{Vendor: "nvidia", Index: 0, Name: "NVIDIA GeForce RTX 5090", VRAMGiB: &v32, ComputeCap: "12.0", CUDAArch: "sm120"},
			DetectedEngines: []string{"llama-server", "ninfer-serve"},
		},
		{
			Hostname: "dev-mac", OS: "Darwin", Arch: "arm64", RAMGiB: &m48,
			AppleSilicon:    &azimuth.AppleSiliconInfo{Vendor: "apple", Chip: "Apple M4 Max", UnifiedMemoryGiB: &m48},
			DetectedEngines: []string{"tensorfold-native"},
		},
	}

	for _, env := range envs {
		tmp := t.TempDir()
		cfg := filepath.Join(tmp, "my-rig")
		written, err := azimuth.WriteStarterDir(cfg, env, false)
		if err != nil || len(written) != 3 {
			t.Fatalf("WriteStarterDir failed: %v", err)
		}
		// Must refuse overwrite without force
		if _, err := azimuth.WriteStarterDir(cfg, env, false); err == nil {
			t.Fatalf("expected error overwriting without --force")
		}
		rc, res, err := azimuth.RunCollector(azimuth.CompileOptions{
			RepoRoot: cfg, ConfigDir: cfg,
			StatePath: filepath.Join(tmp, "state.json"),
			OutDir:    filepath.Join(tmp, "api"),
			Seed:      true, SkipNetwork: true, Strict: true,
		})
		if err != nil || rc != 0 || res.Tree.Counts.Live != 1 || res.Tree.Counts.ConfigDrifts != 0 {
			t.Fatalf("scaffold failed compile for %s: rc=%d err=%v", env.Hostname, rc, err)
		}
	}
}

func TestHTTPServerSecurityHeadersAndEmbeddedUI(t *testing.T) {
	root := repoRoot(t)
	exDir := filepath.Join(root, "examples")
	tmp := t.TempDir()
	store := azimuth.NewAPIStore()
	rc, _, err := azimuth.RunCollector(azimuth.CompileOptions{
		RepoRoot: exDir, ConfigDir: exDir,
		StatePath: filepath.Join(tmp, "state.json"),
		Seed:      true, SkipNetwork: true, Strict: true,
		OnCompiled: store.Update,
	})
	if err != nil || rc != 0 {
		t.Fatalf("compile failed: rc=%d err=%v", rc, err)
	}

	webRoot, err := fs.Sub(azimuthroot.WebFS, "web")
	if err != nil {
		t.Fatal(err)
	}
	handler := azimuth.NewHandler(webRoot, store)

	// GET /
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / returned %d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("unexpected web CSP: %q", csp)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers on /: %+v", rec.Header())
	}

	// GET /api/tree.json
	recAPI := httptest.NewRecorder()
	handler.ServeHTTP(recAPI, httptest.NewRequest(http.MethodGet, "/api/tree.json", nil))
	if recAPI.Code != http.StatusOK {
		t.Fatalf("GET /api/tree.json returned %d", recAPI.Code)
	}
	if !strings.Contains(recAPI.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("missing strict API CSP: %q", recAPI.Header().Get("Content-Security-Policy"))
	}
	var tree azimuth.TreePayload
	if err := json.Unmarshal(recAPI.Body.Bytes(), &tree); err != nil || len(tree.Families) == 0 {
		t.Fatalf("invalid /api/tree.json response: %v", err)
	}

	// POST rejected with Allow header
	recPost := httptest.NewRecorder()
	handler.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/api/tree.json", nil))
	if recPost.Code != http.StatusMethodNotAllowed || recPost.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("expected 405 + Allow: GET, HEAD on POST, got %d / %q", recPost.Code, recPost.Header().Get("Allow"))
	}

	// /api and /api/ return 404 JSON (not index.html)
	for _, p := range []string{"/api", "/api/"} {
		rec404 := httptest.NewRecorder()
		handler.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, p, nil))
		if rec404.Code != http.StatusNotFound {
			t.Fatalf("expected 404 on %s, got %d", p, rec404.Code)
		}
	}

	// Embedded apple-touch-icon.png returns 200
	recIcon := httptest.NewRecorder()
	handler.ServeHTTP(recIcon, httptest.NewRequest(http.MethodGet, "/apple-touch-icon.png", nil))
	if recIcon.Code != http.StatusOK {
		t.Fatalf("expected 200 on /apple-touch-icon.png, got %d", recIcon.Code)
	}
}

func TestWebSecurityHardeningAndSkillFrontmatter(t *testing.T) {
	root := repoRoot(t)
	htmlBytes, err := os.ReadFile(filepath.Join(root, "web/index.html"))
	if err != nil {
		t.Fatal(err)
	}
	jsBytes, err := os.ReadFile(filepath.Join(root, "web/app.js"))
	if err != nil {
		t.Fatal(err)
	}
	htmlStr, jsStr := string(htmlBytes), string(jsBytes)

	inlineHandlerRe := regexp.MustCompile(`(?i)\bon(?:click|error|load|change|input)\s*=`)
	inlineStyleRe := regexp.MustCompile(`(?i)\bstyle\s*=`)
	for _, s := range []string{htmlStr, jsStr} {
		if inlineHandlerRe.MatchString(s) || inlineStyleRe.MatchString(s) {
			t.Fatalf("found forbidden inline handler or style attribute in web UI")
		}
	}
	if strings.Contains(strings.ToLower(htmlStr), "<style") {
		t.Fatalf("found inline <style> tag in index.html")
	}
	if !strings.Contains(jsStr, "ALLOWED_SCHEMES = new Set(['https:', 't3-thread:'])") || strings.Contains(jsStr, "SAMPLE_TREE") {
		t.Fatalf("web/app.js missing strict URL allowlist or contains SAMPLE_TREE")
	}

	skillBytes, err := os.ReadFile(filepath.Join(root, "skills/azimuth/SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skill := string(skillBytes)
	if !strings.HasPrefix(skill, "---\n") || !strings.Contains(skill, "name: azimuth") || !strings.Contains(skill, "plain English") {
		t.Fatalf("skills/azimuth/SKILL.md missing expected frontmatter or plain-English handoff")
	}
}
