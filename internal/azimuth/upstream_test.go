package azimuth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type reply struct {
	status int // 200 when zero
	body   any
	etag   string
	next   string // URL for Link: rel="next"
}

// fakeWeb stands in for GitHub and Hugging Face. It records each URL it is asked for.
type fakeWeb struct {
	asked  []string
	answer func(url string, r *http.Request) reply
}

func (f *fakeWeb) RoundTrip(r *http.Request) (*http.Response, error) {
	url := r.URL.String()
	f.asked = append(f.asked, url)
	a := f.answer(url, r)
	if a.status == 0 {
		a.status = 200
	}
	if a.etag != "" && a.etag == r.Header.Get("If-None-Match") {
		a.status, a.body = 304, nil
	}
	body, _ := json.Marshal(a.body)
	header := http.Header{}
	if a.etag != "" {
		header.Set("ETag", a.etag)
	}
	if a.next != "" {
		header.Set("Link", fmt.Sprintf("<%s>; rel=\"next\"", a.next))
	}
	return &http.Response{StatusCode: a.status, Status: http.StatusText(a.status), Header: header, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

func (f *fakeWeb) count(part string) int {
	n := 0
	for _, u := range f.asked {
		if strings.Contains(u, part) {
			n++
		}
	}
	return n
}

func useFakeWeb(t *testing.T, answer func(url string, r *http.Request) reply) *fakeWeb {
	t.Helper()
	f := &fakeWeb{answer: answer}
	real := httpClient
	httpClient = &http.Client{Transport: f}
	t.Cleanup(func() { httpClient = real })
	return f
}

type obj = map[string]any

func poll(st *StateStore, tuneables obj, live liveWatch) StatusPayload {
	return pollSourcesInternal(st, tuneables, false, true, false, "test", nil, live)
}

func sourceRow(id, kind, target, lastItem, etag string) *StoredSource {
	return &StoredSource{SourceID: id, Kind: kind, Target: target, LastOK: strPtr(lastItem), LastItemSeen: strPtr(lastItem), ETag: strPtr(etag), State: "ok"}
}

func TestPullRequestsAreReadBackToTheLastUpdate(t *testing.T) {
	pr := func(n int) obj {
		return obj{"number": n, "state": "open", "title": "change", "updated_at": fmt.Sprintf("2026-12-10T%02d:00:00Z", n)}
	}
	const list = "https://api.github.com/repos/acme/engine/pulls?"
	down := true
	web := useFakeWeb(t, func(url string, r *http.Request) reply {
		switch {
		case strings.Contains(url, "page=3"):
			t.Errorf("page 3 is older than the last update seen, but was requested")
			return reply{status: 500}
		case strings.Contains(url, "&page=2"):
			if r.Header.Get("If-None-Match") != "" {
				t.Errorf("only the first page may send an ETag")
			}
			if down {
				return reply{status: 502}
			}
			return reply{body: []obj{pr(4), pr(3)}, next: list + "page=3"}
		default:
			return reply{body: []obj{pr(6), pr(5)}, etag: `"new"`, next: list + "per_page=2&page=2"}
		}
	})
	tuneables := obj{"sources": obj{"github_prs": []any{obj{"id": "prs", "repo": "acme/engine", "limit": 2, "quiet_after_days": 99999}}}}
	st := NewStateStore()
	st.Sources["prs"] = sourceRow("prs", "github_prs", "acme/engine", "2026-12-10T03:30:00Z", `"old"`)

	// A failure on page 2 must not move the marker past what was read.
	poll(st, tuneables, liveWatch{})
	if row := st.Sources["prs"]; row.State != "degraded" || *row.LastItemSeen != "2026-12-10T03:30:00Z" || *row.ETag != `"old"` {
		t.Fatalf("a failed page moved the marker: %+v", row)
	}
	down = false
	poll(st, tuneables, liveWatch{})
	if row := st.Sources["prs"]; row.State != "ok" || *row.LastItemSeen != "2026-12-10T06:00:00Z" || *row.ETag != `"new"` {
		t.Fatalf("a complete read should move the marker: %+v", row)
	}
	for _, n := range []int{3, 4, 5, 6} {
		if it := st.Items[fmt.Sprintf("gh_pr:acme/engine:#%d", n)]; it == nil || it.Triaged {
			t.Fatalf("PR %d is missing or cleared: %+v", n, it)
		}
	}
	before := len(web.asked)
	poll(st, tuneables, liveWatch{})
	if got := len(web.asked) - before; got != 1 {
		t.Fatalf("an unchanged list should take 1 request, took %d", got)
	}
}

func TestPullRequestKeepsOneRow(t *testing.T) {
	state, merged := "open", ""
	useFakeWeb(t, func(string, *http.Request) reply {
		return reply{body: []obj{
			{"number": 1, "state": state, "title": "qwen4 fix", "updated_at": "2026-12-10T01:00:00Z", "merged_at": merged},
			{"number": 2, "state": state, "title": "qwen4 docs", "updated_at": "2026-12-10T01:00:00Z", "merged_at": merged},
		}}
	})
	tuneables := obj{"priority_keywords": []any{"qwen4"}, "sources": obj{"github_prs": []any{obj{"id": "prs", "repo": "acme/engine"}}}}
	st := NewStateStore()
	st.Sources["prs"] = sourceRow("prs", "github_prs", "acme/engine", "2026-12-09T00:00:00Z", "")
	poll(st, tuneables, liveWatch{})
	cleared, open := st.Items["gh_pr:acme/engine:#1"], st.Items["gh_pr:acme/engine:#2"]
	cleared.Triaged = true

	state, merged = "closed", "2026-12-10T02:00:00Z"
	poll(st, tuneables, liveWatch{})
	if len(st.Items) != 2 {
		t.Fatalf("a merge added a row: %d items", len(st.Items))
	}
	if open.Triaged || open.State != "merged" || !strings.Contains(open.Title, "[merged]") || *open.PublishedAt != merged {
		t.Fatalf("the pending row did not follow the merge: %+v", open)
	}
	if !cleared.Triaged || cleared.State != "merged" {
		t.Fatalf("a cleared PR must stay cleared when it merges: %+v", cleared)
	}
}

func TestStateFromOlderReleaseIsUpgradedOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	old := obj{
		"version": 1,
		"sources": obj{"org": obj{"kind": "hf_orgs", "etag": "x"}, "prs": obj{"kind": "github_prs", "etag": "y"}},
		"items": obj{
			"gh_pr:a/b:#1:open":   obj{"item_id": "gh_pr:a/b:#1:open", "first_seen": "2026-12-01T00:00:00Z", "triaged": true, "title": "open"},
			"gh_pr:a/b:#1:merged": obj{"item_id": "gh_pr:a/b:#1:merged", "first_seen": "2026-12-02T00:00:00Z", "title": "merged"},
			"gh_pr:a/b:#2:closed": obj{"item_id": "gh_pr:a/b:#2:closed", "first_seen": "2026-12-02T00:00:00Z", "triaged": true},
			"gh_tag:a/b:v1":       obj{"item_id": "gh_tag:a/b:v1", "first_seen": "2026-12-02T00:00:00Z"},
		},
	}
	if err := AtomicWriteJSON(path, old); err != nil {
		t.Fatal(err)
	}
	st, existed, err := LoadState(path)
	if err != nil || !existed || len(st.Items) != 3 {
		t.Fatalf("existed=%v err=%v items=%d", existed, err, len(st.Items))
	}
	one := st.Items["gh_pr:a/b:#1"]
	if one == nil || one.ItemID != "gh_pr:a/b:#1" || one.Triaged || one.State != "merged" || one.Title != "merged" {
		t.Fatalf("the newest row should win and stay pending: %+v", one)
	}
	if two := st.Items["gh_pr:a/b:#2"]; two == nil || !two.Triaged {
		t.Fatalf("a cleared PR should stay cleared: %+v", two)
	}
	if st.Sources["org"].ETag != nil || st.Sources["prs"].ETag == nil {
		t.Fatalf("only model lists need a fresh read")
	}
	st.Sources["org"].ETag = strPtr("z")
	if err := SaveState(path, st); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := LoadState(path); again.Sources["org"].ETag == nil {
		t.Fatalf("the upgrade ran twice")
	}
}

func TestCorruptStateIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{half a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, existed, err := LoadState(path)
	if err != nil || existed || len(st.Items) != 0 {
		t.Fatalf("expected a new store: existed=%v err=%v", existed, err)
	}
	if kept, err := os.ReadFile(path + ".corrupt"); err != nil || string(kept) != "{half a file" {
		t.Fatalf("the old file was not kept: %q %v", kept, err)
	}
}

// hfFake serves one Hugging Face repo that tests can change between polls.
type hfFake struct {
	modified string
	files    []obj // tree entries
	treeDown bool
}

func (h *hfFake) commit(path, date, title string) {
	h.modified = date
	h.files = append(h.files, obj{"path": path, "size": 15 << 30, "lastCommit": obj{"date": date, "title": title}})
}

func (h *hfFake) serve(repo string) func(string, *http.Request) reply {
	return func(url string, _ *http.Request) reply {
		switch {
		case strings.Contains(url, "/tree/main"):
			if h.treeDown {
				return reply{status: 503}
			}
			return reply{body: h.files}
		case strings.Contains(url, "blobs=true"):
			var files []obj
			for _, f := range h.files {
				files = append(files, obj{"rfilename": f["path"], "size": f["size"]})
			}
			return reply{body: obj{"siblings": files}}
		case strings.Contains(url, "/api/models?"):
			return reply{body: []obj{{"id": repo, "lastModified": h.modified}}, etag: h.modified}
		case strings.HasSuffix(url, "README.md"):
			return reply{status: 404}
		default:
			return reply{body: obj{"id": repo, "lastModified": h.modified}, etag: h.modified}
		}
	}
}

func TestModelComesBackWhenItsWeightsChange(t *testing.T) {
	hub := &hfFake{}
	hub.commit("model.basalt", "2026-12-01T00:00:00.000Z", "first release")
	useFakeWeb(t, hub.serve("acme/pack"))
	tuneables := obj{
		"rig":     obj{"workstation": obj{"vram_gib": 16, "ram_gib": 62}},
		"sources": obj{"hf_orgs": []any{obj{"id": "org", "author": "acme"}}},
	}
	st := NewStateStore()
	poll(st, tuneables, liveWatch{})
	it := st.Items["hf_model:acme/pack"]
	if it == nil || !it.Triaged {
		t.Fatalf("the first poll is a baseline: %+v", it)
	}

	hub.commit("README.md", "2026-12-02T00:00:00.000Z", "fix a typo")
	poll(st, tuneables, liveWatch{})
	if !it.Triaged {
		t.Fatalf("a model card edit is not news: %+v", it)
	}

	hub.commit("model-v2.basalt", "2026-12-03T00:00:00.000Z", "Release v2.0")
	hub.treeDown = true
	poll(st, tuneables, liveWatch{})
	if !it.Triaged || st.Sources["org"].ETag != nil {
		t.Fatalf("a failed check should retry later, not decide: %+v etag=%v", it, st.Sources["org"].ETag)
	}
	hub.treeDown = false
	it.FirstSeen = "2026-12-01T00:00:00Z"
	poll(st, tuneables, liveWatch{})
	want := "New weights 2026-12-03: Release v2.0. Basalt, 2 builds, 15.0 GiB each. Under 16 GiB VRAM."
	if it.Triaged || it.Reason != want || it.FirstSeen < "2026-12-24" {
		t.Fatalf("new weights should bring the model back.\n got %q\nwant %q\n%+v", it.Reason, want, it)
	}

	it.Triaged = true
	poll(st, tuneables, liveWatch{})
	if !it.Triaged {
		t.Fatalf("the same weights came back twice")
	}
	hub.commit("chat_template.jinja", "2026-12-04T00:00:00.000Z", "fix tool calls")
	poll(st, tuneables, liveWatch{})
	if it.Triaged || !strings.HasPrefix(it.Reason, "New chat template 2026-12-04: fix tool calls") {
		t.Fatalf("a chat template change is news: %+v", it)
	}
}

func writeRig(t *testing.T, liveDate string) CompileOptions {
	t.Helper()
	dir := t.TempDir()
	lineage := `version: 1
families:
  - id: demo
    name: Demo
    short_name: Demo
    host_role: workstation
    desc: d
    summary: s
    base_config: {base: Pack 1}
    steps:
      - {id: s1, title: First, state: live, date: "` + liveDate + `", hf_repo: acme/pack, set: {base: Pack 1}, why: w}
`
	for name, body := range map[string]string{"lineage.yaml": lineage, "tuneables.yaml": "version: 1\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	statePath := filepath.Join(dir, "state.json")
	if err := SaveState(statePath, NewStateStore()); err != nil {
		t.Fatal(err)
	}
	return CompileOptions{ConfigDir: dir, StatePath: statePath, AutoSeed: true, UserAgent: "test"}
}

func runOnce(t *testing.T, opts CompileOptions) *CompileResult {
	t.Helper()
	rc, res, err := RunCollector(opts)
	if rc != 0 || err != nil || res.ValidationError != nil {
		t.Fatalf("rc=%d err=%v validation=%v", rc, err, deref(res.ValidationError))
	}
	return res
}

func TestRepoBehindALiveModelNeedsNoSource(t *testing.T) {
	hub := &hfFake{}
	hub.commit("pack.basalt", "2026-12-09T00:00:00.000Z", "what the user runs")
	useFakeWeb(t, hub.serve("acme/pack"))
	opts := writeRig(t, "2026-12-10")
	opts.SkipNetwork = true
	if res := runOnce(t, opts); len(res.Status.Sources) != 0 {
		t.Fatalf("an offline snapshot should not list sources it never reads: %+v", res.Status.Sources)
	}
	opts.SkipNetwork = false
	if res := runOnce(t, opts); res.Intake.Count != 0 {
		t.Fatalf("weights from before the model went live are not news: %+v", res.Intake.Items)
	}

	// The same first look must report weights that are newer than the live step. The baseline of a
	// source that lists the repo must not hide them.
	hub.commit("pack-v2.basalt", "2026-12-20T00:00:00.000Z", "v2")
	for _, sources := range []string{"", "sources: {hf_orgs: [{id: org, author: acme}]}\n"} {
		opts := writeRig(t, "2026-12-10")
		if err := os.WriteFile(filepath.Join(opts.ConfigDir, "tuneables.yaml"), []byte("version: 1\n"+sources), 0o644); err != nil {
			t.Fatal(err)
		}
		res := runOnce(t, opts)
		if res.Intake.Count != 1 || res.Intake.Items[0].LiveModel != "Demo" || res.Intake.Items[0].Reason != "New weights 2026-12-20: v2" {
			t.Fatalf("expected the live model's new weights with %q: %+v", sources, res.Intake.Items)
		}
		if res = runOnce(t, opts); res.Status.NewItemsThisRun != 0 {
			t.Fatalf("the same weights were reported twice with %q", sources)
		}
	}
}

func TestFixOnTheDayAModelGoesLiveIsNotMissed(t *testing.T) {
	now := time.Now().UTC()
	hub := &hfFake{}
	hub.commit("pack.basalt", now.Add(-time.Hour).Format(time.RFC3339), "release")
	useFakeWeb(t, hub.serve("acme/pack"))
	opts := writeRig(t, now.Format("2006-01-02"))
	if res := runOnce(t, opts); res.Intake.Count != 0 {
		t.Fatalf("the weights you just installed are not news: %+v", res.Intake.Items)
	}
	hub.commit("pack.basalt", now.Add(time.Minute).Format(time.RFC3339), "fix a broken tensor")
	if res := runOnce(t, opts); res.Intake.Count != 1 || !strings.Contains(res.Intake.Items[0].Reason, "fix a broken tensor") {
		t.Fatalf("a same-day fix was missed: %+v", res.Intake.Items)
	}
}

func TestMissingLiveRepoIsAWarning(t *testing.T) {
	useFakeWeb(t, func(string, *http.Request) reply {
		return reply{status: 401, body: obj{"error": "Repository not found"}}
	})
	res := runOnce(t, writeRig(t, "2026-12-10"))
	if len(res.Status.Sources) != 1 || res.Status.Overall != "warning" {
		t.Fatalf("expected one source in warning: %+v", res.Status)
	}
	if s := res.Status.Sources[0]; s.ID != liveModelsID || s.State != "degraded" || !strings.Contains(*s.LastError, "acme/pack: HTTP 401") {
		t.Fatalf("the source should name the repo: %+v", s)
	}
}

func TestNewBuildsOfABaseModel(t *testing.T) {
	size := map[string]float64{"a/fits": 14, "a/big": 30, "a/old": 1, "acme/pack": 14}
	listed := []obj{}
	add := func(id, file, modified string) {
		listed = append([]obj{{"id": id, "lastModified": modified, "siblings": []obj{{"rfilename": file}}}}, listed...)
	}
	add("a/old", "old.basalt", "2026-12-01T00:00:00.000Z")
	web := useFakeWeb(t, func(url string, _ *http.Request) reply {
		if strings.Contains(url, "/api/models?") {
			return reply{body: listed}
		}
		if strings.Contains(url, "/tree/main") {
			return reply{body: []obj{}}
		}
		repo := strings.TrimSuffix(strings.TrimPrefix(url, "https://huggingface.co/api/models/"), "?blobs=true")
		return reply{body: obj{"siblings": []obj{{"rfilename": "x.basalt", "size": size[repo] * (1 << 30)}}}}
	})
	tuneables := obj{
		"rig":     obj{"workstation": obj{"vram_gib": 16, "ram_gib": 62}},
		"sources": obj{"hf_derivatives": []any{obj{"id": "packs", "base": "meta/Muse-30B", "formats": []any{"basalt"}, "max_gib": 16}}},
	}
	live := liveWatch{repos: map[string]liveModel{"acme/pack": {name: "Demo"}}}
	st := NewStateStore()
	st.HFModels["acme/pack"] = &StoredHFModel{RepoID: "acme/pack"}
	poll(st, tuneables, live)
	if web.count("filter=base_model%3Aquantized%3Ameta%2FMuse-30B") != 1 || web.count("blobs") != 0 {
		t.Fatalf("the first poll should list the base model's builds and nothing else: %v", web.asked)
	}

	add("a/fits", "fits.basalt", "2026-12-02T00:00:00.000Z")
	add("a/big", "big.basalt", "2026-12-02T00:00:00.000Z")
	add("a/gguf", "other.gguf", "2026-12-03T00:00:00.000Z")
	add("acme/pack", "pack.basalt", "2026-12-02T00:00:00.000Z")
	poll(st, tuneables, live)
	if it := st.Items["hf_model:a/fits"]; it == nil || it.Triaged || it.Reason != "New build of Muse-30B. Basalt, 14.0 GiB. Under 16 GiB VRAM." {
		t.Fatalf("expected the build that fits: %+v", it)
	}
	if it := st.Items["hf_model:a/big"]; it == nil || !it.Triaged {
		t.Fatalf("a build over max_gib should be cleared: %+v", it)
	}
	if st.Items["hf_model:a/gguf"] != nil || !st.Items["hf_model:a/old"].Triaged || !st.Items["hf_model:acme/pack"].Triaged {
		t.Fatalf("other formats, the backlog, and the pack you run are not news")
	}
	if got := *st.Sources["packs"].LastItemSeen; got != "2026-12-03T00:00:00.000Z" {
		t.Fatalf("a filtered row should still mark how far the list was read, got %s", got)
	}
}

func TestDescribeBuilds(t *testing.T) {
	gib := func(name string, size float64) repoFile { return repoFile{Name: name, Size: int64(size * (1 << 30))} }
	rig := rigMemory{fast: 16, fastName: "VRAM", ram: 62}
	for _, tc := range []struct {
		name    string
		files   []repoFile
		formats []string
		want    string
	}{
		{"one file", []repoFile{gib("a.basalt", 14)}, nil, "Basalt, 14.0 GiB. Under 16 GiB VRAM."},
		{"shards are one build", []repoFile{gib("m-00001-of-00002.gguf", 10), gib("m-00002-of-00002.gguf", 10)}, nil, "GGUF, 20.0 GiB. Needs VRAM and RAM."},
		{"some fit", []repoFile{gib("q3.gguf", 12), gib("q8.gguf", 30), gib("mmproj.gguf", 1)}, nil, "GGUF, 2 builds, 12.0 GiB to 30.0 GiB. 1 under 16 GiB VRAM."},
		{"draft head is not a build", []repoFile{gib("model.safetensors", 40), gib("mtp/head.safetensors", 0.7)}, nil, "safetensors, 40.0 GiB. Needs VRAM and RAM."},
		{"small model in a big collection", []repoFile{gib("a.basalt", 18), gib("b.basalt", 269)}, nil, "Basalt, 2 builds, 18.0 GiB to 269.0 GiB. Needs VRAM and RAM."},
		{"too big", []repoFile{gib("a.gguf", 200)}, nil, "GGUF, 200.0 GiB. Too big for this rig."},
		{"adapter", []repoFile{gib("adapter.safetensors", 0.25)}, nil, "safetensors, 256 MiB."},
		{"wanted format", []repoFile{gib("a.basalt", 30), gib("a.gguf", 12)}, []string{"gguf"}, "GGUF, 12.0 GiB. Under 16 GiB VRAM."},
		{"no weights", []repoFile{gib("README.md", 0)}, nil, ""},
	} {
		if got, _ := describeBuilds(tc.files, tc.formats, rig); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
	if got, _ := describeBuilds([]repoFile{gib("a.gguf", 14)}, nil, rigMemory{}); got != "GGUF, 14.0 GiB." {
		t.Errorf("without a rig there is no fit to report, got %q", got)
	}
}

func TestSinceBuild(t *testing.T) {
	sha := func(n int) string { return fmt.Sprintf("%07d%033d", n, 0) }
	log := []int{5, 4, 3, 2, 1, 0} // newest first
	titles := map[int]string{0: "older", 1: "the build", 2: "qwen4exp: faster cache", 3: "docs: list Qwen4 results", 4: "dflash2: fix"}
	web := useFakeWeb(t, func(string, *http.Request) reply {
		var page []obj
		for _, n := range log {
			page = append(page, obj{"sha": sha(n), "commit": obj{"message": titles[n] + "\n\nbody", "committer": obj{"date": isoNow()}}})
		}
		return reply{body: page, etag: fmt.Sprintf(`"%v"`, log)}
	})
	tuneables := func(commit string) obj {
		return obj{
			"priority_keywords": []any{"qwen4", "dflash2"},
			"rig":               obj{"workstation": obj{"pinned": obj{"engine": "engine", "engine_commit": commit}}},
			"sources":           obj{"github_prs": []any{obj{"id": "prs", "repo": "acme/Engine"}}},
		}
	}
	builds := pinnedBuilds(tuneables(sha(1)[:10]))
	if len(builds) != 1 || builds[0].repo != "acme/Engine" {
		t.Fatalf("the repo should come from the watched source with the engine's name: %+v", builds)
	}
	st := NewStateStore()
	read := func(commit string) EngineSince {
		t.Helper()
		b := pinnedBuilds(tuneables(commit))[0]
		var etag *string
		if row := st.Sources["e"]; row != nil {
			etag = row.ETag
		}
		_, _, newETag, err := fetchSinceBuild(st, b)(nil, etag, "test")
		if err != nil {
			t.Fatal(err)
		}
		st.Sources["e"] = &StoredSource{ETag: newETag}
		tree := &TreePayload{Families: []CompiledFamily{{
			ID: "mx", ShortName: "Qwen4", HostRole: "workstation", Steps: []CompiledStep{{State: "live"}},
			HFLineage: []HFLineageNode{{RepoID: "Qwen/Qwen4-35B-A3B"}},
		}}}
		return buildEngineSince(st, tuneables(commit), tree)[0]
	}

	got := read(sha(1)[:10])
	if got.Count != 4 || !got.Complete || got.URL != "https://github.com/acme/Engine/compare/"+sha(1)[:10]+"...HEAD" {
		t.Fatalf("expected the 4 commits after the build: %+v", got)
	}
	if m := got.Mentions[0]; m.Term != "qwen4" || m.Count != 2 || m.Commits[0].Title != titles[2] {
		t.Fatalf("work on the model's code should come before passing mentions: %+v", m)
	}
	if m := got.Mentions[1]; m.Family != "" || m.Count != 1 || m.Commits[0].Title != titles[4] {
		t.Fatalf("other keywords should list only what no live model claimed: %+v", m)
	}

	log = []int{6, 5, 4, 3, 2, 1, 0}
	if got = read(sha(1)[:10]); got.Count != 5 || !got.Complete {
		t.Fatalf("a new commit should join the known ones: %+v", got)
	}
	log = []int{8, 6, 5, 7, 4, 3, 2} // merge 8 brings in the older commit 7, and the build is now on page two
	if got = read(sha(1)[:10]); got.Count != 7 || !got.Complete {
		t.Fatalf("older commits from a merge should count: %+v", got)
	}
	// A rebuild at a commit already in the list needs no new download.
	if got = read(sha(4)[:10]); got.Count != 4 || !got.Complete || len(web.asked) != 4 {
		t.Fatalf("a rebuild should shorten the list: %+v", got)
	}
	// A build that is not on the default branch leaves an open-ended list.
	if got = read("abcdef1234"); got.Count != len(log) || got.Complete {
		t.Fatalf("an unknown build cannot give a complete list: %+v", got)
	}

	cfg := tuneables(sha(1)[:10])
	delete(cfg, "sources")
	cfg["rig"].(obj)["workstation"].(obj)["pinned"].(obj)["repo"] = "acme/Engine"
	log = []int{5, 4, 3, 2, 1, 0}
	if s := poll(NewStateStore(), cfg, liveWatch{}).Sources; len(s) != 1 || s[0].State != "ok" || s[0].Items30d != 4 {
		t.Fatalf("source health should count the commits: %+v", s)
	}
}

func TestAckDuringAPollIsKept(t *testing.T) {
	opts := writeRig(t, "2026-12-10")
	body := "version: 1\nsources:\n  github_tags:\n    - {id: tags, repo: acme/engine}\n"
	if err := os.WriteFile(filepath.Join(opts.ConfigDir, "tuneables.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	st := NewStateStore()
	st.Sources["tags"] = sourceRow("tags", "github_tags", "acme/engine", "2026-12-09T00:00:00Z", "")
	st.Items["old"] = &StoredItem{ItemID: "old", SourceID: "tags", FirstSeen: "2026-12-09T00:00:00Z"}
	if err := SaveState(opts.StatePath, st); err != nil {
		t.Fatal(err)
	}
	useFakeWeb(t, func(url string, _ *http.Request) reply {
		if !strings.Contains(url, "/tags") {
			return reply{status: 404}
		}
		done := make(chan error, 1)
		go func() {
			_, err := AckIntake(AckOptions{StatePath: opts.StatePath, All: true})
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("ack failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("ack had to wait for the poll")
		}
		return reply{body: []obj{{"name": "v2"}}}
	})
	res := runOnce(t, opts)
	if res.Intake.Count != 1 || res.Intake.Items[0].ID != "gh_tag:acme/engine:v2" || res.Status.PendingIntakeCount != 1 {
		t.Fatalf("expected only the tag found by this poll: %+v", res.Intake.Items)
	}
}

func TestHTTPLimits(t *testing.T) {
	useFakeWeb(t, func(string, *http.Request) reply { return reply{body: strings.Repeat("x", maxReplyBytes)} })
	var out any
	if _, _, err := httpGet("https://api.github.com/x", nil, nil, "test", &out); err == nil || !strings.Contains(err.Error(), "larger than 16 MiB") {
		t.Fatalf("a reply that is cut off should say so, got %v", err)
	}
	link := http.Header{"Link": {`<https://evil.example/next>; rel="next"`}}
	if got := nextPageURL(link, "https://api.github.com/repos/a/b/pulls"); got != "" {
		t.Fatalf("a next page on another host must not be followed, got %q", got)
	}
}

func TestFullIntakeKeepsWhatMatters(t *testing.T) {
	st := NewStateStore()
	st.Sources["s"] = &StoredSource{SourceID: "s"}
	for i := range 250 {
		for _, kind := range []string{"github_pr", "github_release"} {
			id := fmt.Sprintf("%s-%03d", kind, i)
			st.Items[id] = &StoredItem{ItemID: id, SourceID: "s", Kind: kind, FirstSeen: fmt.Sprintf("2026-12-10T00:%02d:%02dZ", i/60, i%60)}
		}
	}
	// These are the oldest ones.
	st.Items["github_pr-000"].PriorityHits = []string{"qwen4"}
	st.Items["github_release-000"].liveModel = "Demo"
	got := BuildIntakeJSON(st)
	if got.Count != 200 || got.PriorityCount != 1 {
		t.Fatalf("the keyword match was cut: count=%d priority=%d", got.Count, got.PriorityCount)
	}
	if last := got.Items[len(got.Items)-1]; last.LiveModel != "Demo" && got.Items[len(got.Items)-2].LiveModel != "Demo" {
		t.Fatalf("the update behind a live model was cut: %+v", last)
	}
}
