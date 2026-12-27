package azimuth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// CompileOptions configures a single or looped collector pass.
type CompileOptions struct {
	RepoRoot    string
	ConfigDir   string
	StatePath   string
	OutDir      string
	Seed        bool
	AutoSeed    bool
	SkipNetwork bool
	Strict      bool
	UserAgent   string
	Hooks       *FetchHooks
	OnCompiled  func(res *CompileResult)
}

// CompileResult holds the four compiled JSON documents from a pass.
type CompileResult struct {
	Tree            *TreePayload
	Status          StatusPayload
	Intake          IntakePayload
	Health          HealthPayload
	ValidationError *string
}

func resolvePaths(repoRoot, configDir string) (string, string, error) {
	if configDir != "" {
		absCfg, err := filepath.Abs(configDir)
		if err != nil {
			return "", "", err
		}
		if repoRoot != "" {
			absRepo, err := filepath.Abs(repoRoot)
			if err != nil {
				return "", "", err
			}
			return absRepo, absCfg, nil
		}
		return absCfg, absCfg, nil
	}
	if repoRoot == "" {
		return "", "", fmt.Errorf("either --repo-root or --config-dir must be provided")
	}
	absRepo, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", "", err
	}
	return absRepo, absRepo, nil
}

// loadYAMLMap reads a YAML file into a normalized map[string]any using gopkg.in/yaml.v3.
func loadYAMLMap(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	return normalizeYAMLValue(raw), nil
}

func normalizeYAMLValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeYAMLValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[asString(k)] = normalizeYAMLValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeYAMLValue(item)
		}
		return out
	case time.Time:
		if x.Hour() == 0 && x.Minute() == 0 && x.Second() == 0 && x.Nanosecond() == 0 {
			return x.Format("2006-01-02")
		}
		return x.UTC().Format(time.RFC3339)
	default:
		return v
	}
}

func publishDegraded(opts CompileOptions, errMsg string, status *StatusPayload, intake *IntakePayload) (int, *CompileResult, error) {
	now := isoNow()
	st := StatusPayload{
		SchemaVersion:    SchemaVersion,
		GeneratedAt:      now,
		CollectorLastRun: now,
		Overall:          "degraded",
		ValidationError:  strPtr(errMsg),
		Sources:          []SourceStatus{},
	}
	if status != nil {
		st = *status
		st.Overall = "degraded"
		st.ValidationError = strPtr(errMsg)
	}
	in := IntakePayload{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   now,
		Items:         []IntakeItem{},
	}
	if intake != nil {
		in = *intake
	}

	var liveNodes, queuedIdeas, driftCount *int
	if opts.OutDir != "" {
		if prevData, rerr := os.ReadFile(filepath.Join(opts.OutDir, "tree.json")); rerr == nil {
			var prev TreePayload
			if json.Unmarshal(prevData, &prev) == nil {
				liveNodes = intPtr(prev.Counts.Live)
				queuedIdeas = intPtr(prev.Counts.Queued)
				driftCount = intPtr(prev.Counts.ConfigDrifts)
			}
		}
	}

	health := HealthPayload{
		SchemaVersion:      SchemaVersion,
		OK:                 false,
		Overall:            "degraded",
		ValidationError:    strPtr(errMsg),
		CollectorLastRun:   st.CollectorLastRun,
		PendingIntakeCount: st.PendingIntakeCount,
		LiveFamilies:       liveNodes,
		QueuedIdeas:        queuedIdeas,
		ConfigDrifts:       driftCount,
	}

	if opts.OutDir != "" {
		_ = AtomicWriteJSON(filepath.Join(opts.OutDir, "intake.json"), in)
		_ = AtomicWriteJSON(filepath.Join(opts.OutDir, "health.json"), health)
		_ = AtomicWriteJSON(filepath.Join(opts.OutDir, "status.json"), st)
	}

	fmt.Fprintf(os.Stderr, "azimuth-collector: overall=degraded families=preserved error=%s\n", errMsg)

	res := &CompileResult{
		Tree:            nil,
		Status:          st,
		Intake:          in,
		Health:          health,
		ValidationError: strPtr(errMsg),
	}
	if opts.OnCompiled != nil {
		opts.OnCompiled(res)
	}
	if opts.Strict {
		return 2, res, fmt.Errorf("%s", errMsg)
	}
	return 1, res, fmt.Errorf("%s", errMsg)
}

// RunCollector executes one deterministic poll + validate + compile pass and atomically writes JSON outputs.
// Returns exitCode (0 on success, 2 on strict validation failure) and the compiled payloads.
func RunCollector(opts CompileOptions) (int, *CompileResult, error) {
	resolvedRepo, resolvedCfg, err := resolvePaths(opts.RepoRoot, opts.ConfigDir)
	if err != nil {
		return 1, nil, err
	}
	if opts.UserAgent == "" {
		opts.UserAgent = DefaultUserAgent
	}

	tuneablesRaw, err := loadYAMLMap(filepath.Join(resolvedCfg, "tuneables.yaml"))
	if err != nil {
		return publishDegraded(opts, fmt.Sprintf("tuneables.yaml error: %v", err), nil, nil)
	}
	tuneables, ok := tuneablesRaw.(map[string]any)
	if !ok && tuneablesRaw != nil {
		return publishDegraded(opts, "tuneables.yaml root must be a YAML mapping", nil, nil)
	}
	if tuneables == nil {
		tuneables = map[string]any{}
	}
	if err := ValidateTuneables(tuneables); err != nil {
		return publishDegraded(opts, err.Error(), nil, nil)
	}

	unlock, lockErr := LockState(opts.StatePath)
	if lockErr != nil {
		return publishDegraded(opts, fmt.Sprintf("locking state %s: %v", opts.StatePath, lockErr), nil, nil)
	}
	st, existed, err := LoadState(opts.StatePath)
	if err != nil {
		unlock()
		return publishDegraded(opts, fmt.Sprintf("loading state %s: %v", opts.StatePath, err), nil, nil)
	}
	pending := pendingItems(st)
	if !opts.SkipNetwork {
		// Upstream can take minutes to answer. Let `azimuth ack` write while this pass waits.
		unlock()
	}
	effectiveSeed := opts.Seed || (opts.AutoSeed && !existed)

	started := time.Now()
	var (
		tree   *TreePayload
		valErr *string
		live   liveWatch
	)
	lineageRaw, lerr := loadYAMLMap(filepath.Join(resolvedCfg, "lineage.yaml"))
	if lerr != nil {
		valErr = strPtr(fmt.Sprintf("YAMLError: %v", lerr))
	} else if _, _, verr := ValidateLineage(lineageRaw); verr != nil {
		valErr = strPtr(verr.Error())
	} else {
		lineageMap := lineageRaw.(map[string]any)
		hfMap, hfErrs := resolveHFLineage(st, lineageMap, opts.SkipNetwork, opts.UserAgent, 4, opts.Hooks)
		compiled, berr := BuildTreeJSON(resolvedRepo, resolvedCfg, tuneables, lineageMap, hfMap)
		if berr != nil {
			valErr = strPtr(berr.Error())
		} else {
			tree = compiled
			live = liveWatch{repos: liveRepos(tree), errs: hfErrs}
		}
	}

	status := pollSourcesInternal(st, tuneables, effectiveSeed, opts.AutoSeed, opts.SkipNetwork, opts.UserAgent, opts.Hooks, live)
	if !opts.SkipNetwork {
		logCollector("read upstream in %.1fs", time.Since(started).Seconds())
		if unlock, lockErr = LockState(opts.StatePath); lockErr != nil {
			return publishDegraded(opts, fmt.Sprintf("locking state %s: %v", opts.StatePath, lockErr), &status, nil)
		}
		keepAcks(st, pending, opts.StatePath)
		status.PendingIntakeCount = pendingCount(st)
	}
	defer unlock()
	if valErr != nil {
		status.ValidationError = valErr
		status.Overall = "degraded"
	}
	for repo, m := range live.repos {
		if it := st.Items["hf_model:"+repo]; it != nil {
			it.liveModel = m.name
		}
	}
	intake := BuildIntakeJSON(st)
	intake.SinceBuild = buildEngineSince(st, tuneables, tree)

	if err := SaveState(opts.StatePath, st); err != nil {
		return publishDegraded(opts, fmt.Sprintf("saving state: %v", err), &status, &intake)
	}

	var liveNodes, queuedIdeas, driftCount *int
	treePath := ""
	if opts.OutDir != "" {
		treePath = filepath.Join(opts.OutDir, "tree.json")
	}

	if tree != nil {
		if treePath != "" {
			if err := AtomicWriteJSON(treePath, tree); err != nil {
				return 1, nil, err
			}
		}
		liveNodes = intPtr(tree.Counts.Live)
		queuedIdeas = intPtr(tree.Counts.Queued)
		driftCount = intPtr(tree.Counts.ConfigDrifts)
	} else if treePath != "" {
		if prevData, rerr := os.ReadFile(treePath); rerr == nil {
			var prev TreePayload
			if json.Unmarshal(prevData, &prev) == nil {
				liveNodes = intPtr(prev.Counts.Live)
				queuedIdeas = intPtr(prev.Counts.Queued)
				driftCount = intPtr(prev.Counts.ConfigDrifts)
			}
		}
	}

	health := HealthPayload{
		SchemaVersion:      SchemaVersion,
		OK:                 status.Overall != "degraded" && valErr == nil,
		Overall:            status.Overall,
		ValidationError:    valErr,
		CollectorLastRun:   status.CollectorLastRun,
		PendingIntakeCount: status.PendingIntakeCount,
		LiveFamilies:       liveNodes,
		QueuedIdeas:        queuedIdeas,
		ConfigDrifts:       driftCount,
	}

	if opts.OutDir != "" {
		if err := AtomicWriteJSON(filepath.Join(opts.OutDir, "intake.json"), intake); err != nil {
			return 1, nil, err
		}
		if err := AtomicWriteJSON(filepath.Join(opts.OutDir, "health.json"), health); err != nil {
			return 1, nil, err
		}
		// Last, because an open page polls only this file and reads the others when it changes.
		if err := AtomicWriteJSON(filepath.Join(opts.OutDir, "status.json"), status); err != nil {
			return 1, nil, err
		}
	}

	famSummary := "preserved"
	if tree != nil {
		famSummary = fmt.Sprintf("%d", len(tree.Families))
	}
	driftSummary := "n/a"
	if driftCount != nil {
		driftSummary = fmt.Sprintf("%d", *driftCount)
	}
	errSuffix := ""
	if valErr != nil {
		errSuffix = " validation_error=" + *valErr
	}
	fmt.Printf("azimuth-collector: overall=%s sources=%d new=%d pending_intake=%d families=%s drifts=%s%s\n",
		status.Overall, len(status.Sources), status.NewItemsThisRun, status.PendingIntakeCount,
		famSummary, driftSummary, errSuffix)

	res := &CompileResult{
		Tree:            tree,
		Status:          status,
		Intake:          intake,
		Health:          health,
		ValidationError: valErr,
	}
	if opts.OnCompiled != nil {
		opts.OnCompiled(res)
	}
	if opts.Strict && valErr != nil {
		return 2, res, nil
	}
	return 0, res, nil
}

// pendingItems records what `azimuth ack` could clear while a poll waits for upstream.
func pendingItems(st *StateStore) map[string]string {
	pending := map[string]string{}
	for id, it := range st.Items {
		if !it.Triaged {
			pending[id] = it.FirstSeen
		}
	}
	return pending
}

// keepAcks applies what was cleared on disk during the poll. An item that came back in the same poll
// has a new FirstSeen and stays pending.
func keepAcks(st *StateStore, pending map[string]string, statePath string) {
	onDisk, err := LoadStateStrict(statePath)
	if err != nil {
		if !os.IsNotExist(err) {
			logCollector("could not re-read %s after the poll: %v", statePath, err)
		}
		return
	}
	for id, firstSeen := range pending {
		saved, it := onDisk.Items[id], st.Items[id]
		if saved != nil && saved.Triaged && it != nil && it.FirstSeen == firstSeen {
			it.Triaged = true
		}
	}
}

// ConfigFingerprint returns a cheap mtime+size snapshot for watched YAML, provenance, runs/*.json, and extra files.
func ConfigFingerprint(configDir string, extraPaths ...string) string {
	var parts []byte
	for _, name := range []string{"lineage.yaml", "tuneables.yaml", "snapshot.json"} {
		st, err := os.Stat(filepath.Join(configDir, name))
		if err != nil {
			parts = fmt.Appendf(parts, "%s:0:-1;", name)
			continue
		}
		parts = fmt.Appendf(parts, "%s:%d:%d;", name, st.ModTime().UnixNano(), st.Size())
	}
	runsDir := filepath.Join(configDir, "runs")
	if entries, err := os.ReadDir(runsDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
				continue
			}
			if info, ierr := e.Info(); ierr == nil {
				parts = fmt.Appendf(parts, "runs/%s:%d:%d;", e.Name(), info.ModTime().UnixNano(), info.Size())
			}
		}
	}
	for _, p := range extraPaths {
		if p == "" {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			parts = fmt.Appendf(parts, "extra:%s:0:-1;", p)
			continue
		}
		parts = fmt.Appendf(parts, "extra:%s:%d:%d;", p, st.ModTime().UnixNano(), st.Size())
	}
	return string(parts)
}

// WatchFingerprint returns a fingerprint covering configDir plus any router_config / workbench_results configured in tuneables.yaml.
func WatchFingerprint(repoRoot, configDir string) string {
	resolvedRepo, resolvedCfg, err := resolvePaths(repoRoot, configDir)
	if err != nil {
		return ConfigFingerprint(configDir)
	}
	extras := ResolveWatchedExtraPaths(resolvedRepo, resolvedCfg)
	return ConfigFingerprint(resolvedCfg, extras...)
}

// AckOptions configures `azimuth ack`.
type AckOptions struct {
	StatePath string
	ConfigDir string
	RepoRoot  string
	OutDir    string
	All       bool
	Through   string
	IDs       []string
}

// AckResult is the JSON summary printed by `azimuth ack`.
type AckResult struct {
	Acked           int    `json:"acked"`
	Pending         int    `json:"pending"`
	PriorityPending int    `json:"priority_pending"`
	StatePath       string `json:"state_path"`
}

// AckIntake inspects or acknowledges pending upstream intake items under an exclusive state lock.
func AckIntake(opts AckOptions) (AckResult, error) {
	if strings.TrimSpace(opts.StatePath) == "" {
		return AckResult{}, fmt.Errorf("state path is required")
	}
	mutating := opts.All || opts.Through != "" || len(opts.IDs) > 0

	var throughTime time.Time
	if opts.Through != "" {
		parsed, err := parseISOTime(opts.Through)
		if err != nil {
			return AckResult{}, fmt.Errorf("invalid --through timestamp %q: %w", opts.Through, err)
		}
		throughTime = parsed
	}

	if _, err := os.Stat(opts.StatePath); err != nil {
		return AckResult{}, fmt.Errorf("reading state %s: %w", opts.StatePath, err)
	}

	unlock, err := LockState(opts.StatePath)
	if err != nil {
		return AckResult{}, fmt.Errorf("locking state %s: %w", opts.StatePath, err)
	}

	st, err := LoadStateStrict(opts.StatePath)
	if err != nil {
		unlock()
		return AckResult{}, err
	}

	acked := 0
	if mutating {
		if len(opts.IDs) > 0 {
			for _, id := range opts.IDs {
				if _, ok := st.Items[id]; !ok {
					unlock()
					return AckResult{}, fmt.Errorf("unknown intake item id %q", id)
				}
			}
			for _, id := range opts.IDs {
				it := st.Items[id]
				if !it.Triaged {
					it.Triaged = true
					acked++
				}
			}
		}
		if opts.Through != "" {
			for _, it := range st.Items {
				if !st.waiting(it) {
					continue
				}
				ts, perr := parseISOTime(it.FirstSeen)
				if perr == nil && !ts.After(throughTime) {
					it.Triaged = true
					acked++
				}
			}
		}
		if opts.All {
			for _, it := range st.Items {
				if !st.waiting(it) {
					continue
				}
				it.Triaged = true
				acked++
			}
		}
		if acked > 0 {
			if err := SaveState(opts.StatePath, st); err != nil {
				unlock()
				return AckResult{}, fmt.Errorf("saving state %s: %w", opts.StatePath, err)
			}
		}
	}

	pending, prioPending := 0, 0
	for _, it := range st.Items {
		if !st.waiting(it) {
			continue
		}
		pending++
		if len(it.PriorityHits) > 0 {
			prioPending++
		}
	}
	unlock()

	// For static/k8s deployments with --out-dir, run one offline recompile so /api/*.json updates right away.
	if acked > 0 && opts.OutDir != "" && opts.ConfigDir != "" {
		_, _, cerr := RunCollector(CompileOptions{
			RepoRoot:    opts.RepoRoot,
			ConfigDir:   opts.ConfigDir,
			StatePath:   opts.StatePath,
			OutDir:      opts.OutDir,
			SkipNetwork: true,
		})
		if cerr != nil {
			return AckResult{}, fmt.Errorf("recompiling static outputs: %w", cerr)
		}
	}

	return AckResult{
		Acked:           acked,
		Pending:         pending,
		PriorityPending: prioPending,
		StatePath:       opts.StatePath,
	}, nil
}

// RunCollectorLoop executes an initial pass, then refreshes upstream every interval and auto-recompiles on config or state edits.
func RunCollectorLoop(ctx context.Context, opts CompileOptions, interval time.Duration, watchInterval time.Duration) (int, error) {
	resolvedRepo, resolvedCfg, err := resolvePaths(opts.RepoRoot, opts.ConfigDir)
	if err != nil {
		return 1, err
	}
	if watchInterval <= 0 {
		watchInterval = 2 * time.Second
	}
	if interval <= 0 {
		interval = time.Hour
	}

	rc, _, err := RunCollector(opts)
	if err != nil || rc != 0 {
		return rc, err
	}

	lastFP := WatchFingerprint(resolvedRepo, resolvedCfg)
	lastStateFP := StateFingerprint(opts.StatePath)
	nextPoll := time.Now().Add(interval)
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()

	loopOpts := opts
	loopOpts.Seed = false
	loopOpts.Strict = false

	for {
		select {
		case <-ctx.Done():
			return 0, nil
		case now := <-ticker.C:
			fp := WatchFingerprint(resolvedRepo, resolvedCfg)
			stateFP := StateFingerprint(opts.StatePath)
			if !now.Before(nextPoll) {
				lastFP = fp
				if _, _, rerr := RunCollector(loopOpts); rerr != nil {
					fmt.Fprintf(os.Stderr, "azimuth-collector: scheduled refresh failed: %v\n", rerr)
				}
				lastStateFP = StateFingerprint(opts.StatePath)
				nextPoll = time.Now().Add(interval)
			} else if fp != lastFP || stateFP != lastStateFP {
				lastFP = fp
				offline := loopOpts
				offline.SkipNetwork = true
				if _, _, rerr := RunCollector(offline); rerr != nil {
					fmt.Fprintf(os.Stderr, "azimuth-collector: config reload failed: %v\n", rerr)
				}
				lastStateFP = StateFingerprint(opts.StatePath)
			}
		}
	}
}
