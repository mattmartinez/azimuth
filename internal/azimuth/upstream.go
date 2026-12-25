package azimuth

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// This file holds the parts of the upstream watch that take more than one request:
// paging, weight changes, build sizes, and commits since the pinned engine build.

const (
	liveModelsID     = "live_models"
	maxPages         = 10
	maxEngineCommits = 1000
	maxMentions      = 40
)

var (
	linkNextRe  = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)
	commitSHARe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	shardRe     = regexp.MustCompile(`(?i)-\d{3,}-of-\d{3,}`)
)

func logCollector(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "azimuth-collector: "+format+"\n", args...)
}

// getPages reads a JSON list and follows Link: rel="next" while page returns true.
// The ETag belongs to the first page. On 304, page is not called.
func getPages[T any](rawURL string, etag *string, headers map[string]string, userAgent string, page func([]T) bool) (int, *string, error) {
	var newETag *string
	for n := 1; ; n++ {
		var rows []T
		status, header, err := httpGet(rawURL, etag, headers, userAgent, &rows)
		if err != nil || status == http.StatusNotModified {
			return status, etag, err
		}
		if n == 1 {
			newETag = firstNonEmptyPtr(header.Get("ETag"))
		}
		next := nextPageURL(header, rawURL)
		if !page(rows) || next == "" {
			return status, newETag, nil
		}
		if n == maxPages {
			logCollector("stopped after %d pages of %s; older entries were not read", maxPages, rawURL)
			return status, newETag, nil
		}
		rawURL, etag = next, nil
	}
}

// nextPageURL only follows links on the same host, so a GitHub token never leaves api.github.com.
func nextPageURL(header http.Header, current string) string {
	m := linkNextRe.FindStringSubmatch(header.Get("Link"))
	if m == nil {
		return ""
	}
	cur, err := url.Parse(current)
	if err != nil {
		return ""
	}
	next, err := cur.Parse(m[1])
	if err != nil || next.Scheme != cur.Scheme || next.Host != cur.Host {
		return ""
	}
	return next.String()
}

func hfModelAPI(repo string) string {
	return "https://huggingface.co/api/models/" + escapeHFRepoPath(repo)
}

// after reports whether timestamp a is later than b. An unreadable or empty b counts as the past.
func after(a, b string) bool {
	ta, err := parseISOTime(a)
	if err != nil {
		return false
	}
	tb, err := parseISOTime(b)
	return err != nil || ta.After(tb)
}

// liveModel is a model family whose live step comes from a Hugging Face repo.
type liveModel struct {
	name  string
	since string
}

// liveWatch holds the repos behind live steps, and the ones Hugging Face would not return.
type liveWatch struct {
	repos map[string]liveModel
	errs  map[string]error
}

// liveRepos maps every repo behind a live step, including its base models, to the model that runs it.
func liveRepos(tree *TreePayload) map[string]liveModel {
	repos := map[string]liveModel{}
	if tree == nil {
		return repos
	}
	for _, fam := range tree.Families {
		for _, step := range fam.Steps {
			if step.State != "live" || step.HFRepo == nil {
				continue
			}
			since := ""
			if step.Date != nil {
				if day, err := parseISOTime(*step.Date); err == nil {
					// A step has a date but no time. 36 hours later that day is over in every time zone.
					since = day.Add(36 * time.Hour).Format(time.RFC3339)
				}
			}
			ids := []string{*step.HFRepo}
			for _, node := range step.HFLineage {
				if node.RepoID != *step.HFRepo {
					ids = append(ids, node.RepoID)
				}
			}
			for _, id := range ids {
				m, shared := repos[id]
				if !shared {
					m.name = fam.ShortName
				} else if !strings.Contains(m.name, fam.ShortName) {
					m.name += " and " + fam.ShortName
				}
				if after(since, m.since) {
					m.since = since
				}
				repos[id] = m
			}
		}
	}
	return repos
}

// fetch turns the model records from this poll's lineage walk into items. It makes no requests.
func (w liveWatch) fetch(st *StateStore) SourceFetchFunc {
	return func(map[string]any, *string, string) (int, []FetchedItem, *string, error) {
		repos := make([]string, 0, len(w.repos))
		for repo := range w.repos {
			repos = append(repos, repo)
		}
		sort.Strings(repos)
		var items []FetchedItem
		var failed []string
		for _, repo := range repos {
			if err := w.errs[repo]; err != nil {
				failed = append(failed, fmt.Sprintf("%s: %v", repo, err))
				continue
			}
			rec := st.HFModels[repo]
			if rec == nil || rec.LastModified == "" {
				continue
			}
			items = append(items, FetchedItem{
				ItemID:      "hf_model:" + repo,
				Kind:        "hf_model",
				Title:       repo,
				URL:         "https://huggingface.co/" + repo,
				PublishedAt: strPtr(rec.LastModified),
				Summary:     rec.Summary,
			})
		}
		if len(failed) > 0 {
			return 0, items, nil, fmt.Errorf("%s", strings.Join(failed, "; "))
		}
		return http.StatusOK, items, nil, nil
	}
}

// weightFormat names the weight format of a file, or returns "" for any other file.
func weightFormat(file string) string {
	switch strings.ToLower(path.Ext(file)) {
	case ".basalt":
		return "Basalt"
	case ".ninfer":
		return "NInfer"
	case ".gguf":
		return "GGUF"
	case ".safetensors":
		return "safetensors"
	}
	return ""
}

// newModelFiles returns why a repo is news: the newest commit after since that changed its weights
// or, if there is none, its chat template. Model card edits do not count, so they return "".
func newModelFiles(repo, since, userAgent string) (string, error) {
	type file struct {
		Path       string `json:"path"`
		LastCommit struct {
			Title string `json:"title"`
			Date  string `json:"date"`
		} `json:"lastCommit"`
	}
	var weights, template file
	_, _, err := getPages(hfModelAPI(repo)+"/tree/main?recursive=true&expand=true", nil, nil, userAgent, func(files []file) bool {
		for _, f := range files {
			newest := &template
			if weightFormat(f.Path) != "" {
				newest = &weights
			} else if !strings.HasSuffix(strings.ToLower(f.Path), ".jinja") {
				continue
			}
			if after(f.LastCommit.Date, since) && after(f.LastCommit.Date, newest.LastCommit.Date) {
				*newest = f
			}
		}
		return true
	})
	if err != nil {
		return "", err
	}
	what, f := "weights", weights
	if f.Path == "" {
		what, f = "chat template", template
	}
	if f.Path == "" {
		return "", nil
	}
	return fmt.Sprintf("New %s %s: %s", what, f.LastCommit.Date[:10], SanitizeUntrustedText(f.LastCommit.Title, 160)), nil
}

// rigMemory is the memory a model file has to fit in.
type rigMemory struct {
	fast     float64 // VRAM, or unified memory on a laptop
	fastName string
	ram      float64
}

func rigMemoryOf(tuneables map[string]any) rigMemory {
	rig, _ := tuneables["rig"].(map[string]any)
	gib := func(host, key string) float64 {
		h, _ := rig[host].(map[string]any)
		return asFloatDefault(h[key], 0)
	}
	if vram := gib("workstation", "vram_gib"); vram > 0 {
		return rigMemory{fast: vram, fastName: "VRAM", ram: gib("workstation", "ram_gib")}
	}
	return rigMemory{fast: gib("laptop", "unified_memory_gib"), fastName: "unified memory"}
}

type repoFile struct {
	Name string `json:"rfilename"`
	Size int64  `json:"size"`
}

func fetchRepoFiles(repo, userAgent string) ([]repoFile, error) {
	var meta struct {
		Siblings []repoFile `json:"siblings"`
	}
	_, _, err := httpGet(hfModelAPI(repo)+"?blobs=true", nil, nil, userAgent, &meta)
	return meta.Siblings, err
}

// describeBuilds says how large the builds in a repo are and whether they fit this rig. It covers the
// most specific weight format in the repo that formats allows. It also returns the smallest size in GiB.
func describeBuilds(files []repoFile, formats []string, rig rigMemory) (text string, smallest float64) {
	builds := map[string]map[string]float64{}
	for _, f := range files {
		format, name := weightFormat(f.Name), strings.ToLower(f.Name)
		if format == "" || strings.Contains(name, "mmproj") || strings.Contains(name, "imatrix") {
			continue
		}
		build := shardRe.ReplaceAllString(name, "")
		if format == "safetensors" {
			build = path.Dir(name) // one checkpoint per folder, often in many files
		}
		if builds[format] == nil {
			builds[format] = map[string]float64{}
		}
		builds[format][build] += float64(f.Size) / (1 << 30)
	}
	allowed := func(format string) bool {
		return slices.ContainsFunc(formats, func(f string) bool { return strings.EqualFold(f, format) })
	}
	pick := ""
	for _, format := range []string{"Basalt", "NInfer", "GGUF", "safetensors"} {
		if builds[format] != nil && (pick == "" || (allowed(format) && !allowed(pick))) {
			pick = format
		}
	}
	if pick == "" {
		return "", 0
	}
	sizes := slices.Sorted(maps.Values(builds[pick]))
	largest := sizes[len(sizes)-1]
	// Draft heads, adapters, and overlays ship next to a model. They are not builds of it.
	for len(sizes) > 1 && sizes[0] < 4 && sizes[0] < largest/10 {
		sizes = sizes[1:]
	}
	n, fit := len(sizes), 0
	for _, size := range sizes {
		if size <= rig.fast {
			fit++
		}
	}
	smallest = sizes[0]
	size := formatGiB(smallest)
	if n > 1 && size == formatGiB(largest) {
		size = fmt.Sprintf("%d builds, %s each", n, size)
	} else if n > 1 {
		size = fmt.Sprintf("%d builds, %s to %s", n, size, formatGiB(largest))
	}
	text = fmt.Sprintf("%s, %s.", pick, size)
	switch {
	case rig.fast <= 0 || largest < 1:
	case smallest > rig.fast+rig.ram:
		text += " Too big for this rig."
	case fit == n:
		text += fmt.Sprintf(" Under %g GiB %s.", rig.fast, rig.fastName)
	case fit > 0:
		text += fmt.Sprintf(" %d under %g GiB %s.", fit, rig.fast, rig.fastName)
	default:
		text += " Needs VRAM and RAM."
	}
	return text, smallest
}

func formatGiB(size float64) string {
	if size < 1 {
		return fmt.Sprintf("%.0f MiB", size*1024)
	}
	return fmt.Sprintf("%.1f GiB", size)
}

// fetchHFDerivatives lists quantizations of a base model that match the wanted formats.
func fetchHFDerivatives(cfg map[string]any, etag *string, userAgent, since string) (int, []FetchedItem, *string, error) {
	base := strings.TrimSpace(asString(cfg["base"]))
	if !isValidRepoSlug(base) {
		return 0, nil, etag, fmt.Errorf("invalid Hugging Face base model %q", base)
	}
	formats := toStringSlice(cfg["formats"])
	query := url.Values{"filter": {"base_model:quantized:" + base}, "full": {"true"}}
	return fetchHFModels(query, cfg, etag, userAgent, since, func(meta map[string]any) bool {
		if len(formats) == 0 {
			return true
		}
		info := ExtractHFQuantInfo(meta)
		return slices.ContainsFunc(append(info.Formats, info.Schemes...), func(have string) bool {
			return slices.ContainsFunc(formats, func(want string) bool { return strings.EqualFold(have, want) })
		})
	})
}

// engineBuild is the engine commit a rig host runs, from rig.<host>.pinned in tuneables.yaml.
type engineBuild struct{ host, engine, repo, commit string }

func pinnedBuilds(tuneables map[string]any) []engineBuild {
	rig, _ := tuneables["rig"].(map[string]any)
	var out []engineBuild
	for host, raw := range rig {
		h, _ := raw.(map[string]any)
		pin, _ := h["pinned"].(map[string]any)
		engine := strings.TrimSpace(asString(pin["engine"]))
		if engine == "" {
			continue
		}
		commit := asString(pin["commit"])
		if commit == "" {
			commit = asString(pin[engine+"_commit"])
		}
		repo := strings.TrimSpace(asString(pin["repo"]))
		if repo == "" {
			repo = watchedRepoNamed(tuneables, engine)
		}
		b := engineBuild{host: host, engine: engine, repo: repo, commit: strings.ToLower(strings.TrimSpace(commit))}
		if isValidRepoSlug(b.repo) && commitSHARe.MatchString(b.commit) {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].host < out[j].host })
	return out
}

// watchedRepoNamed finds the watched GitHub repo that shares the engine's name.
func watchedRepoNamed(tuneables map[string]any, engine string) string {
	sources, _ := tuneables["sources"].(map[string]any)
	for _, kind := range []string{"github_releases", "github_tags", "github_prs"} {
		list, _ := sources[kind].([]any)
		for _, raw := range list {
			src, _ := raw.(map[string]any)
			if repo := strings.TrimSpace(asString(src["repo"])); strings.EqualFold(path.Base(repo), engine) {
				return repo
			}
		}
	}
	return ""
}

// fetchSinceBuild updates the stored commits that landed after a pinned build. It reads the default
// branch from the top until it reaches the build or a commit it already has.
func fetchSinceBuild(st *StateStore, b engineBuild) SourceFetchFunc {
	return func(_ map[string]any, etag *string, userAgent string) (int, []FetchedItem, *string, error) {
		type commit struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message   string `json:"message"`
				Committer struct {
					Date string `json:"date"`
				} `json:"committer"`
			} `json:"commit"`
		}
		var known []StoredCommit
		complete, reusable := false, false
		if prev := st.Engines[b.host]; prev != nil && prev.Repo == b.repo {
			known, complete, reusable = prev.Commits, prev.Complete, prev.Build == b.commit
			for i, c := range prev.Commits {
				if strings.HasPrefix(c.SHA, b.commit) {
					known, complete, reusable = prev.Commits[:i], true, true
					break
				}
			}
		}
		if !reusable {
			known, complete, etag = nil, false, nil
		}

		old := map[string]bool{}
		for _, c := range known {
			old[c.SHA] = true
		}
		var commits []StoredCommit
		reached, added := false, 0
		u := fmt.Sprintf("https://api.github.com/repos/%s/commits?per_page=100", escapeHFRepoPath(b.repo))
		status, newETag, err := getPages(u, etag, githubHeaders(), userAgent, func(page []commit) bool {
			for _, c := range page {
				if strings.HasPrefix(c.SHA, b.commit) {
					known, complete, reached = nil, true, true
					return false
				}
				if old[c.SHA] {
					reached = true
					delete(old, c.SHA)
				} else {
					added++
				}
				title, _, _ := strings.Cut(c.Commit.Message, "\n")
				commits = append(commits, StoredCommit{SHA: c.SHA, Title: SanitizeUntrustedText(title, 200), Date: c.Commit.Committer.Date})
			}
			// Finish the page either way: a merge also adds commits that are older than the newest one known.
			return !reached
		})
		if err != nil {
			return status, nil, etag, err
		}
		if status != http.StatusNotModified && !reached {
			known, complete = nil, false
		}
		for _, c := range known {
			if old[c.SHA] {
				commits = append(commits, c)
			}
		}
		if len(commits) > maxEngineCommits {
			commits, complete = commits[:maxEngineCommits], false
		}
		if added > 0 {
			logCollector("%s: %d new commits, %d since build %s (complete=%t)", b.repo, added, len(commits), b.commit, complete)
		}
		st.Engines[b.host] = &StoredEngine{Repo: b.repo, Build: b.commit, CheckedAt: isoNow(), Complete: complete, Commits: commits}
		return status, nil, newETag, nil
	}
}

// modelTerm is the word that names a model family in commit titles, such as qwen4 for Qwen/Qwen4-35B-A3B.
func modelTerm(fam CompiledFamily) string {
	name := fam.Name
	if len(fam.HFLineage) > 0 {
		name = path.Base(fam.HFLineage[0].RepoID)
	}
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) == 0 || len(words[0]) < 3 {
		return ""
	}
	return words[0]
}

// buildEngineSince groups the commits after each pinned build by the live models they name.
func buildEngineSince(st *StateStore, tuneables map[string]any, tree *TreePayload) []EngineSince {
	out := []EngineSince{}
	if tree == nil {
		return out
	}
	for _, b := range pinnedBuilds(tuneables) {
		stored := st.Engines[b.host]
		if stored == nil || stored.Repo != b.repo || stored.Build != b.commit {
			continue
		}
		since := EngineSince{
			Host: b.host, Engine: b.engine, Repo: b.repo, Build: b.commit,
			URL:       fmt.Sprintf("https://github.com/%s/compare/%s...HEAD", b.repo, b.commit),
			CheckedAt: stored.CheckedAt, Count: len(stored.Commits), Complete: stored.Complete,
			Mentions: []EngineMentions{},
		}
		named := map[string]bool{}
		mention := func(m EngineMentions, match func(StoredCommit) bool) {
			var hits []StoredCommit
			for _, c := range stored.Commits {
				if match(c) {
					hits = append(hits, c)
				}
			}
			// Work on the model's own code comes before passing mentions: "qwen4exp: ..." before "docs: Qwen4 ...".
			inScope := func(c StoredCommit) bool {
				scope, _, ok := strings.Cut(strings.ToLower(c.Title), ":")
				return ok && m.Term != "" && strings.Contains(scope, m.Term)
			}
			sort.SliceStable(hits, func(i, j int) bool { return inScope(hits[i]) && !inScope(hits[j]) })
			m.Count, m.Commits = len(hits), []EngineCommit{}
			for i, c := range hits {
				named[c.SHA] = true
				if i < maxMentions {
					m.Commits = append(m.Commits, EngineCommit{
						SHA: c.SHA, Title: c.Title, Date: c.Date,
						URL: fmt.Sprintf("https://github.com/%s/commit/%s", b.repo, c.SHA),
					})
				}
			}
			since.Mentions = append(since.Mentions, m)
		}
		for _, fam := range tree.Families {
			live := false
			for _, step := range fam.Steps {
				live = live || step.State == "live"
			}
			term := modelTerm(fam)
			// An engine named after a model, such as llama.cpp, would match every commit.
			if !live || fam.HostRole != b.host || term == "" || strings.Contains(strings.ToLower(b.repo), term) {
				continue
			}
			mention(EngineMentions{Family: fam.ID, Name: fam.ShortName, Term: term}, func(c StoredCommit) bool {
				return strings.Contains(strings.ToLower(c.Title), term)
			})
		}
		keywords := toStringSlice(tuneables["priority_keywords"])
		mention(EngineMentions{Name: "Your other keywords"}, func(c StoredCommit) bool {
			return !named[c.SHA] && len(matchKeywords(c.Title, keywords)) > 0
		})
		out = append(out, since)
	}
	return out
}
