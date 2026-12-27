package azimuth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ExportOptions configures `azimuth export`.
type ExportOptions struct {
	ConfigDir string
	RepoRoot  string
	FamilyID  string
	Format    string // "markdown" | "md" | "recipe" | "json"
	BaseURL   string // optional hosted dashboard URL for clickable #family/node permalinks in Markdown
}

// ExportSiteOptions configures `azimuth export --format site`.
type ExportSiteOptions struct {
	ConfigDir string
	RepoRoot  string
	OutDir    string
	WebFS     fs.FS
}

// ExportSiteResult reports the generated static dashboard directory and files.
type ExportSiteResult struct {
	OutDir       string   `json:"out_dir"`
	FilesWritten []string `json:"files_written"`
	Families     int      `json:"families"`
}

// ExportProof captures measured evidence attached to an exported recipe's selected step.
type ExportProof struct {
	StepID   string              `json:"step_id"`
	Title    string              `json:"title"`
	State    string              `json:"state"`
	Date     string              `json:"date,omitempty"`
	WallS    *float64            `json:"wall_s,omitempty"`
	PassRate *string             `json:"pass_rate,omitempty"`
	AvgTokS  *float64            `json:"avg_tok_s,omitempty"`
	Metrics  [][]string          `json:"metrics,omitempty"`
	Runs     []CompiledRunResult `json:"runs,omitempty"`
}

// ExportRejected captures a pruned dead end kept as taste memory.
type ExportRejected struct {
	ID    string `json:"id"`
	Key   string `json:"key"`
	Title string `json:"title"`
	Why   string `json:"why,omitempty"`
}

// ExportRecipe is an Azimuth JSON recipe summarizing a family's selected configuration, evidence, and dead ends.
type ExportRecipe struct {
	SchemaVersion int               `json:"schema_version"`
	Format        string            `json:"format"`
	Model         string            `json:"model"`
	Name          string            `json:"name"`
	HostRole      string            `json:"host_role"`
	State         string            `json:"state"`
	Weights       string            `json:"weights,omitempty"`
	Engine        string            `json:"engine,omitempty"`
	DriftCount    int               `json:"drift_count,omitempty"`
	Hardware      map[string]any    `json:"hardware,omitempty"`
	Set           map[string]string `json:"set"`
	Proof         *ExportProof      `json:"proof,omitempty"`
	Rejected      []ExportRejected  `json:"rejected,omitempty"`
}

// ExportFamily compiles lineage.yaml offline and formats one model family as a Markdown Rig Card or Azimuth recipe JSON.
func ExportFamily(opts ExportOptions) (string, error) {
	resolvedRepo, resolvedCfg, err := resolvePaths(opts.RepoRoot, opts.ConfigDir)
	if err != nil {
		return "", err
	}
	rawTune, err := loadYAMLMap(filepath.Join(resolvedCfg, "tuneables.yaml"))
	if err != nil {
		return "", fmt.Errorf("loading tuneables.yaml: %w", err)
	}
	tuneables, ok := rawTune.(map[string]any)
	if !ok {
		return "", fmt.Errorf("tuneables.yaml must be a YAML mapping")
	}
	rawLineage, err := loadYAMLMap(filepath.Join(resolvedCfg, "lineage.yaml"))
	if err != nil {
		return "", fmt.Errorf("loading lineage.yaml: %w", err)
	}
	lineage, ok := rawLineage.(map[string]any)
	if !ok {
		return "", fmt.Errorf("lineage.yaml must be a YAML mapping")
	}
	tree, err := BuildTreeJSON(resolvedRepo, resolvedCfg, tuneables, lineage, nil)
	if err != nil {
		return "", err
	}

	fam, err := selectFamilyForExport(tree.Families, opts.FamilyID)
	if err != nil {
		return "", err
	}

	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" || format == "markdown" || format == "md" {
		return renderMarkdownRigCard(tree, fam, opts.BaseURL), nil
	}
	if format == "recipe" || format == "json" {
		recipe := buildExportRecipe(tree, fam)
		data, merr := json.MarshalIndent(recipe, "", "  ")
		if merr != nil {
			return "", merr
		}
		return string(data) + "\n", nil
	}
	return "", fmt.Errorf("unsupported export format %q (supported: markdown, recipe, site)", opts.Format)
}

// ExportSite compiles a self-contained static dashboard (embedded web UI + compiled /api/*.json + .nojekyll)
// so any `go install` user can host their own rig on GitHub Pages, Cloudflare Pages, Netlify, or S3.
func ExportSite(opts ExportSiteOptions) (*ExportSiteResult, error) {
	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		return nil, fmt.Errorf("--out <dir> is required for --format site")
	}
	if opts.WebFS == nil {
		return nil, fmt.Errorf("embedded web assets are unavailable")
	}
	resolvedRepo, resolvedCfg, err := resolvePaths(opts.RepoRoot, opts.ConfigDir)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Join(outDir, "api"), 0o755); err != nil {
		return nil, err
	}

	tmpDir, err := os.MkdirTemp("", "azimuth-site-state-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	statePath := filepath.Join(tmpDir, "state.json")
	for _, cand := range []string{
		filepath.Join(resolvedCfg, ".state", "azimuth-state.json"),
		filepath.Join(resolvedCfg, "demo-state.json"),
	} {
		if existingState, rerr := os.ReadFile(cand); rerr == nil && len(existingState) > 0 {
			_ = os.WriteFile(statePath, existingState, 0o600)
			break
		}
	}

	rc, compiled, err := RunCollector(CompileOptions{
		RepoRoot:    resolvedRepo,
		ConfigDir:   resolvedCfg,
		StatePath:   statePath,
		OutDir:      filepath.Join(outDir, "api"),
		SkipNetwork: true,
		Strict:      true,
	})
	if err != nil {
		return nil, err
	}
	if rc != 0 {
		return nil, fmt.Errorf("strict compile failed with exit code %d", rc)
	}

	written := []string{
		filepath.Join(outDir, "api", "tree.json"),
		filepath.Join(outDir, "api", "status.json"),
		filepath.Join(outDir, "api", "intake.json"),
		filepath.Join(outDir, "api", "health.json"),
	}
	for _, file := range written {
		if err := redactHomePaths(file); err != nil {
			return nil, fmt.Errorf("removing home paths from %s: %w", file, err)
		}
	}

	subWeb, err := fs.Sub(opts.WebFS, "web")
	if err != nil {
		return nil, fmt.Errorf("reading embedded web assets: %w", err)
	}
	err = fs.WalkDir(subWeb, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		dst := filepath.Join(outDir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, rerr := fs.ReadFile(subWeb, rel)
		if rerr != nil {
			return rerr
		}
		if werr := os.WriteFile(dst, data, 0o644); werr != nil {
			return werr
		}
		written = append(written, dst)
		return nil
	})
	if err != nil {
		return nil, err
	}

	nojekyll := filepath.Join(outDir, ".nojekyll")
	if err := os.WriteFile(nojekyll, []byte{}, 0o644); err != nil {
		return nil, err
	}
	written = append(written, nojekyll)
	sort.Strings(written)

	famCount := 0
	if compiled != nil && compiled.Tree != nil {
		famCount = len(compiled.Tree.Families)
	}
	return &ExportSiteResult{
		OutDir:       outDir,
		FilesWritten: written,
		Families:     famCount,
	}, nil
}

var (
	unixHomeRe    = regexp.MustCompile(`(^|[^\w/.~-])/(?:home|Users)/[^/\s"'` + "`" + `]+`)
	windowsHomeRe = regexp.MustCompile(`(?i)\b[a-z]:\\Users\\[^\\\s"'` + "`" + `]+`)
)

// redactHomePaths replaces home folders with ~ in every string of a JSON file. A receipt records the
// command that made it, and a published page must not show the user name in that command.
func redactHomePaths(file string) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep every number exactly as it was
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return err
	}
	var clean func(v any) any
	clean = func(v any) any {
		switch x := v.(type) {
		case string:
			return windowsHomeRe.ReplaceAllString(unixHomeRe.ReplaceAllString(x, "${1}~"), "~")
		case []any:
			for i := range x {
				x[i] = clean(x[i])
			}
		case map[string]any:
			for k := range x {
				x[k] = clean(x[k])
			}
		}
		return v
	}
	return AtomicWriteJSON(file, clean(doc))
}

func selectFamilyForExport(families []CompiledFamily, want string) (*CompiledFamily, error) {
	if len(families) == 0 {
		return nil, fmt.Errorf("lineage.yaml contains no model families")
	}
	q := strings.TrimSpace(want)
	if q == "" {
		var actives []*CompiledFamily
		for i := range families {
			if families[i].Tier == "active" {
				actives = append(actives, &families[i])
			}
		}
		if len(actives) == 1 {
			return actives[0], nil
		}
		if len(families) == 1 {
			return &families[0], nil
		}
		ids := make([]string, 0, len(families))
		for _, f := range families {
			ids = append(ids, f.ID)
		}
		return nil, fmt.Errorf("family id is required when multiple families exist (available: %s)", strings.Join(ids, ", "))
	}

	for i := range families {
		if families[i].ID == q {
			return &families[i], nil
		}
	}
	for i := range families {
		if strings.EqualFold(families[i].ID, q) || strings.EqualFold(families[i].ShortName, q) || strings.EqualFold(families[i].Name, q) {
			return &families[i], nil
		}
	}
	ids := make([]string, 0, len(families))
	for _, f := range families {
		ids = append(ids, f.ID)
	}
	return nil, fmt.Errorf("family %q not found (available: %s)", q, strings.Join(ids, ", "))
}

// selectedStepOfFamily resolves the single step represented by both Markdown and JSON exports.
// It prefers the newest `live` step so staged `testing` steps never overwrite live exports.
func selectedStepOfFamily(fam *CompiledFamily) *CompiledStep {
	for i := len(fam.Steps) - 1; i >= 0; i-- {
		if fam.Steps[i].State == "live" {
			return &fam.Steps[i]
		}
	}
	if len(fam.Steps) > 0 {
		return &fam.Steps[len(fam.Steps)-1]
	}
	return nil
}

func selectedConfigValues(fam *CompiledFamily, selected *CompiledStep) map[string]string {
	if selected != nil && len(selected.EffectiveConfig) > 0 {
		return selected.EffectiveConfig
	}
	return fam.Values
}

func familyDriftCount(fam *CompiledFamily) int {
	return len(fam.ConfigDrift)
}

func hardwareSummaryForRole(rig map[string]any, role string) (string, map[string]any) {
	if rig == nil {
		return "", nil
	}
	raw, ok := rig[role].(map[string]any)
	if !ok || len(raw) == 0 {
		return "", nil
	}
	clean := map[string]any{}
	var parts []string
	if gpu := strings.TrimSpace(asString(raw["gpu"])); gpu != "" {
		parts = append(parts, gpu)
		clean["gpu"] = gpu
	}
	if chip := strings.TrimSpace(asString(raw["chip"])); chip != "" {
		parts = append(parts, chip)
		clean["chip"] = chip
	}
	if vram, ok := asFloat(raw["vram_gib"]); ok && vram > 0 {
		parts = append(parts, fmt.Sprintf("%g GB VRAM", vram))
		clean["vram_gib"] = vram
	}
	if umem, ok := asFloat(raw["unified_memory_gib"]); ok && umem > 0 {
		parts = append(parts, fmt.Sprintf("%g GB unified", umem))
		clean["unified_memory_gib"] = umem
	}
	if ram, ok := asFloat(raw["ram_gib"]); ok && ram > 0 {
		parts = append(parts, fmt.Sprintf("%g GB RAM", ram))
		clean["ram_gib"] = ram
	}
	if arch := strings.TrimSpace(asString(raw["cuda_arch"])); arch != "" {
		clean["cuda_arch"] = arch
	}
	return strings.Join(parts, " · "), clean
}

func buildExportRecipe(tree *TreePayload, fam *CompiledFamily) ExportRecipe {
	selected := selectedStepOfFamily(fam)
	naSet := map[string]bool{}
	for _, k := range fam.NA {
		naSet[k] = true
	}

	vals := selectedConfigValues(fam, selected)
	setMap := map[string]string{}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if naSet[k] {
			continue
		}
		v := strings.TrimSpace(vals[k])
		if v == "" || v == "-" || strings.EqualFold(v, "none") {
			continue
		}
		setMap[k] = v
	}

	weights := ""
	if fam.HFRepo != nil && strings.TrimSpace(*fam.HFRepo) != "" {
		weights = strings.TrimSpace(*fam.HFRepo)
	} else if b := strings.TrimSpace(vals["base"]); b != "" && b != "-" {
		weights = b
	}

	state := fam.Tier
	if selected != nil && strings.TrimSpace(selected.State) != "" {
		state = selected.State
	}

	_, hw := hardwareSummaryForRole(tree.Rig, fam.HostRole)
	recipe := ExportRecipe{
		SchemaVersion: 1,
		Format:        "azimuth-recipe",
		Model:         fam.ID,
		Name:          fam.Name,
		HostRole:      fam.HostRole,
		State:         state,
		Weights:       weights,
		Engine:        strings.TrimSpace(vals["build"]),
		DriftCount:    familyDriftCount(fam),
		Hardware:      hw,
		Set:           setMap,
	}

	benchByStep := map[string]BenchmarkEntry{}
	for _, be := range fam.Benchmarks {
		if be.Kind == "step" {
			benchByStep[be.ID] = be
		}
	}

	if selected != nil {
		dateStr := ""
		if selected.Date != nil {
			dateStr = *selected.Date
		}
		var passRate *string
		var avgTokS *float64
		if be, ok := benchByStep[selected.ID]; ok {
			passRate = be.PassRate
			avgTokS = be.AvgTokS
		}
		hasEvidence := selected.WallS != nil || passRate != nil || avgTokS != nil || len(selected.Metrics) > 0 || len(selected.RunResults) > 0
		if hasEvidence {
			recipe.Proof = &ExportProof{
				StepID:   selected.ID,
				Title:    selected.Title,
				State:    selected.State,
				Date:     dateStr,
				WallS:    selected.WallS,
				PassRate: passRate,
				AvgTokS:  avgTokS,
				Metrics:  selected.Metrics,
				Runs:     selected.RunResults,
			}
		}
	}

	for _, br := range fam.Branches {
		if br.State != "pruned" {
			continue
		}
		recipe.Rejected = append(recipe.Rejected, ExportRejected{
			ID:    br.ID,
			Key:   br.Key,
			Title: br.Title,
			Why:   truncateRunes(strings.TrimSpace(br.Why), 200),
		})
	}
	return recipe
}

func mdCell(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	if s == "" {
		return "-"
	}
	return s
}

func formatMetricVal(v float64, unit string) string {
	valStr := fmt.Sprintf("%g", v)
	if unit == "%" {
		return valStr + "%"
	}
	if unit == "" {
		return valStr
	}
	return valStr + " " + unit
}

func formatCompiledRunBrief(r CompiledRunResult) string {
	src := strings.TrimSpace(r.SuiteLabel)
	if src == "" {
		src = strings.TrimSpace(r.Suite)
	}
	if src == "" {
		src = "run"
	}

	if len(r.Deltas) > 0 {
		var parts []string
		for idx, d := range r.Deltas {
			if idx >= 2 {
				break
			}
			piece := fmt.Sprintf("%s %s", d.Label, formatMetricVal(d.After, d.Unit))
			if d.DeltaPct != nil {
				pct := *d.DeltaPct
				sign := "+"
				if pct < 0 {
					sign = ""
				}
				piece += fmt.Sprintf(" (%s%.1f%%", sign, pct)
				if d.WithinNoise {
					piece += ", can't tell apart yet"
				}
				piece += ")"
			} else if d.WithinNoise {
				piece += " (can't tell apart yet)"
			}
			parts = append(parts, piece)
		}
		return fmt.Sprintf("[%s] %s", src, strings.Join(parts, ", "))
	}

	if len(r.Metrics) > 0 {
		var parts []string
		for idx, m := range r.Metrics {
			if idx >= 2 {
				break
			}
			parts = append(parts, fmt.Sprintf("%s %s", m.Label, formatMetricVal(m.Value, m.Unit)))
		}
		piece := fmt.Sprintf("[%s] %s", src, strings.Join(parts, ", "))
		if r.BaselineRunID != nil && strings.TrimSpace(*r.BaselineRunID) != "" && !r.Comparable && len(r.MismatchReasons) > 0 {
			piece += fmt.Sprintf(" (not comparable: %s)", r.MismatchReasons[0])
		}
		return piece
	}
	if r.Status != "" {
		return fmt.Sprintf("[%s] %s", src, r.Status)
	}
	return fmt.Sprintf("[%s]", src)
}

func formatStepEvidence(st CompiledStep, bench *BenchmarkEntry) string {
	if len(st.RunResults) > 0 {
		var parts []string
		for i, r := range st.RunResults {
			if i >= 2 {
				break
			}
			parts = append(parts, formatCompiledRunBrief(r))
		}
		return strings.Join(parts, "; ")
	}
	if st.WallS != nil {
		out := fmt.Sprintf("[bench] %.1f s", *st.WallS)
		if bench != nil && bench.AvgTokS != nil {
			out += fmt.Sprintf(" (%.1f tok/s)", *bench.AvgTokS)
		}
		if bench != nil && bench.PassRate != nil && strings.TrimSpace(*bench.PassRate) != "" {
			out += fmt.Sprintf(", %s pass", strings.TrimSpace(*bench.PassRate))
		}
		return out
	}
	if len(st.Metrics) > 0 && len(st.Metrics[0]) >= 3 && strings.TrimSpace(st.Metrics[0][2]) != "" {
		lbl := strings.TrimSpace(st.Metrics[0][0])
		val := strings.TrimSpace(st.Metrics[0][2])
		if lbl != "" {
			return fmt.Sprintf("[note] %s: %s", lbl, val)
		}
		return fmt.Sprintf("[note] %s", val)
	}
	return "unmeasured"
}

func nodePermalink(baseURL, familyID, nodeID string) string {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		return ""
	}
	if hash := strings.IndexByte(base, '#'); hash >= 0 {
		base = base[:hash]
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return ""
	}
	if nodeID == "" {
		return fmt.Sprintf("%s#%s", base, url.PathEscape(familyID))
	}
	return fmt.Sprintf("%s#%s/%s", base, url.PathEscape(familyID), url.PathEscape(nodeID))
}

func renderMarkdownRigCard(tree *TreePayload, fam *CompiledFamily, baseURL string) string {
	var b strings.Builder
	selected := selectedStepOfFamily(fam)

	hwLine, _ := hardwareSummaryForRole(tree.Rig, fam.HostRole)
	heading := fam.Name
	if famLink := nodePermalink(baseURL, fam.ID, ""); famLink != "" {
		heading = fmt.Sprintf("[%s](%s)", fam.Name, famLink)
	}
	if hwLine != "" {
		fmt.Fprintf(&b, "## %s (%s)\n\n", heading, hwLine)
	} else {
		fmt.Fprintf(&b, "## %s\n\n", heading)
	}

	summary := strings.TrimSpace(fam.Summary)
	if selected != nil && selected.State == "live" {
		if summary != "" {
			fmt.Fprintf(&b, "**Live:** %s\n\n", summary)
		} else {
			fmt.Fprintf(&b, "**Live:** %s\n\n", selected.Title)
		}
	} else if selected != nil {
		label := fmt.Sprintf("Latest (%s)", selected.State)
		if summary != "" {
			fmt.Fprintf(&b, "**%s:** %s\n\n", label, summary)
		} else {
			fmt.Fprintf(&b, "**%s:** %s\n\n", label, selected.Title)
		}
	} else if summary != "" {
		fmt.Fprintf(&b, "**Status (%s):** %s\n\n", fam.Tier, summary)
	}

	if dc := familyDriftCount(fam); dc > 0 {
		fmt.Fprintf(&b, "> Warning: live router config drift detected (%d mismatch(es)).\n\n", dc)
	}

	naSet := map[string]bool{}
	for _, k := range fam.NA {
		naSet[k] = true
	}
	vals := selectedConfigValues(fam, selected)
	specOrder := [][2]string{
		{"base", "Base"},
		{"quant", "Quant"},
		{"format", "Format"},
		{"build", "Engine"},
		{"context", "Context"},
		{"kv", "KV Cache"},
		{"cache", "GPU Cache"},
		{"draft", "Draft"},
		{"tokens", "Draft Tokens"},
	}

	var specRows [][2]string
	if fam.HFRepo != nil && strings.TrimSpace(*fam.HFRepo) != "" {
		specRows = append(specRows, [2]string{"HF Repo", fmt.Sprintf("[%s](https://huggingface.co/%s)", *fam.HFRepo, *fam.HFRepo)})
	}
	for _, pair := range specOrder {
		k, label := pair[0], pair[1]
		if naSet[k] {
			continue
		}
		v := strings.TrimSpace(vals[k])
		if v == "" || v == "-" || strings.EqualFold(v, "none") {
			continue
		}
		specRows = append(specRows, [2]string{label, v})
	}
	if t := strings.TrimSpace(vals["temp"]); t != "" && t != "-" {
		samp := "temp=" + t
		if mp := strings.TrimSpace(vals["minp"]); mp != "" && mp != "-" {
			samp += ", min_p=" + mp
		}
		if tk := strings.TrimSpace(vals["topk"]); tk != "" && tk != "-" {
			samp += ", top_k=" + tk
		}
		if tp := strings.TrimSpace(vals["topp"]); tp != "" && tp != "-" {
			samp += ", top_p=" + tp
		}
		specRows = append(specRows, [2]string{"Sampling", samp})
	}

	if len(specRows) > 0 {
		b.WriteString("| Setting | Value |\n|---|---|\n")
		for _, r := range specRows {
			fmt.Fprintf(&b, "| %s | %s |\n", mdCell(r[0]), mdCell(r[1]))
		}
		b.WriteString("\n")
	}

	benchByStep := map[string]BenchmarkEntry{}
	for _, be := range fam.Benchmarks {
		if be.Kind == "step" {
			benchByStep[be.ID] = be
		}
	}

	if len(fam.Steps) > 0 {
		b.WriteString("### Evolution\n\n")
		b.WriteString("| Step | State | Changes | Evidence |\n|---|---|---|---|\n")
		for i, st := range fam.Steps {
			changeParts := []string{}
			ckeys := make([]string, 0, len(st.Changes))
			for k := range st.Changes {
				ckeys = append(ckeys, k)
			}
			sort.Strings(ckeys)
			for _, k := range ckeys {
				pair := st.Changes[k]
				changeParts = append(changeParts, fmt.Sprintf("`%s`: %s -> %s", k, pair[0], pair[1]))
			}
			chg := "baseline"
			if len(changeParts) > 0 {
				chg = strings.Join(changeParts, "; ")
			}

			var benchPtr *BenchmarkEntry
			if be, ok := benchByStep[st.ID]; ok {
				beCopy := be
				benchPtr = &beCopy
			}
			result := formatStepEvidence(st, benchPtr)

			tag := strings.ToUpper(st.State)
			if st.State == "sup" {
				tag = "KEPT"
			}
			stepLabel := fmt.Sprintf("%02d. %s", i+1, mdCell(st.Title))
			if link := nodePermalink(baseURL, fam.ID, st.ID); link != "" {
				stepLabel = fmt.Sprintf("[%s](%s)", stepLabel, link)
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", stepLabel, mdCell(tag), mdCell(chg), mdCell(result))
		}
		b.WriteString("\n")
	}

	var rejected []CompiledBranch
	for _, br := range fam.Branches {
		if br.State == "pruned" {
			rejected = append(rejected, br)
		}
	}
	if len(rejected) > 0 {
		b.WriteString("### Rejected Dead Ends\n\n")
		for _, br := range rejected {
			why := truncateRunes(strings.TrimSpace(br.Why), 200)
			title := strings.TrimSpace(br.Title)
			if link := nodePermalink(baseURL, fam.ID, br.ID); link != "" {
				title = fmt.Sprintf("[%s](%s)", title, link)
			}
			if why == "" {
				fmt.Fprintf(&b, "- **%s**\n", title)
			} else {
				fmt.Fprintf(&b, "- **%s:** %s\n", title, why)
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("_Tracked with [Azimuth](https://github.com/mattmartinez/azimuth)_\n")
	return b.String()
}
