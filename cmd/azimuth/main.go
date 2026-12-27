package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	azimuthroot "github.com/mattmartinez/azimuth"
	"github.com/mattmartinez/azimuth/internal/azimuth"
)

var version = "dev"

func resolvedVersion() string {
	if version != "" && version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return version
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	azimuth.BuildVersion = resolvedVersion()
	if len(args) == 0 {
		printUsage()
		return 0
	}
	switch args[0] {
	case "serve":
		return cmdServe(args[1:])
	case "compile":
		return cmdCompile(args[1:])
	case "import":
		return cmdImport(args[1:])
	case "export":
		return cmdExport(args[1:])
	case "ack":
		return cmdAck(args[1:])
	case "init":
		return cmdInit(args[1:])
	case "healthcheck":
		return cmdHealthcheck(args[1:])
	case "version", "--version", "-v":
		fmt.Printf("azimuth %s (%s/%s)\n", resolvedVersion(), runtime.GOOS, runtime.GOARCH)
		return 0
	case "help", "-h", "--help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "azimuth: unknown command %q\n\n", args[0])
		printUsage()
		return 2
	}
}

func printUsage() {
	fmt.Print(`Azimuth: local-LLM model lineage, config tree, and experiment tracker

Usage:
  azimuth init [--write my-rig] [flags]         Detect GPU/RAM/engines and scaffold configs (supports --from-llama-swap & --from-ledger)
  azimuth serve [config-dir] [flags]            Compile, watch, refresh hourly, and serve the web UI
  azimuth ack [config-dir] [flags]              Inspect or acknowledge pending upstream inbox items
  azimuth import <file>... [flags]              Import a llama-bench, KLD, Inspect AI, ledger, KILN, swe26, SREGym, or canonical run
  azimuth export [config-dir] [family] [flags]  Export Markdown Rig Card, recipe JSON, or self-contained static site (--format site)
  azimuth compile [flags]                       Compile YAML configs into static /api/*.json files
  azimuth healthcheck [--url <url>]             Probe /api/health.json (for Docker / k8s readiness)
  azimuth version                               Show binary version

Examples:
  azimuth init --write my-rig
  azimuth init --write my-rig --from-llama-swap /etc/llama-swap/config.yaml --from-ledger ledger.jsonl
  azimuth serve my-rig --open
  azimuth ack my-rig --through 2026-04-12T12:00:00Z
  azimuth import bench.json --config-dir my-rig
  azimuth import results.jsonl --config-dir my-rig --run 'muse-s*' --thinking high --time-limit 1200 --ctx 196608
  azimuth export my-rig --format markdown --base-url https://you.github.io/rig/
  azimuth export my-rig --format site --out ./dist
  azimuth serve examples --skip-network
`)
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func resolveStatePath(flagState, dbAlias, configDir, repoRoot string) string {
	if s := strings.TrimSpace(flagState); s != "" {
		return s
	}
	if s := strings.TrimSpace(dbAlias); s != "" {
		return s
	}
	if s := strings.TrimSpace(os.Getenv("AZIMUTH_STATE")); s != "" {
		return s
	}
	base := strings.TrimSpace(configDir)
	if base == "" {
		base = strings.TrimSpace(repoRoot)
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, ".state", "azimuth-state.json")
}

func cmdInit(args []string) int {
	fsFlags := flag.NewFlagSet("init", flag.ContinueOnError)
	writeDir := fsFlags.String("write", "", "Scaffold tuneables.yaml, lineage.yaml, and AZIMUTH.md into this directory")
	force := fsFlags.Bool("force", false, "Overwrite existing files when used with --write")
	fromSwap := fsFlags.String("from-llama-swap", "", "Generate families and live drift wiring from an existing llama-swap config.yaml")
	fromLedger := fsFlags.String("from-ledger", "", "Import an inference-optimisation-skill ledger.jsonl hill-climb into kept steps and rejected branches")
	familyID := fsFlags.String("family", "", "Target family id/name when using --from-ledger")
	if err := fsFlags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	if *writeDir == "" && (*fromSwap != "" || *fromLedger != "") {
		fmt.Fprintln(os.Stderr, "azimuth init: --write <dir> is required when using --from-llama-swap or --from-ledger (e.g. azimuth init --write my-rig --from-llama-swap config.yaml)")
		return 2
	}

	env := azimuth.DetectEnvironment()
	if *writeDir != "" {
		res, err := azimuth.WriteProjectFromOptions(azimuth.InitOptions{
			OutDir:        *writeDir,
			Env:           env,
			Force:         *force,
			FromLlamaSwap: *fromSwap,
			FromLedger:    *fromLedger,
			FamilyID:      *familyID,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "azimuth init: %v\n", err)
			return 1
		}
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(out))
		return 0
	}
	out, _ := json.MarshalIndent(env, "", "  ")
	fmt.Println(string(out))
	return 0
}

func cmdCompile(args []string) int {
	fsFlags := flag.NewFlagSet("compile", flag.ContinueOnError)
	repoRoot := fsFlags.String("repo-root", "", "Repository root containing config and optional bench/router files")
	configDir := fsFlags.String("config-dir", "", "Directory containing tuneables.yaml and lineage.yaml")
	statePath := fsFlags.String("state", "", "Path to JSON state cache file")
	dbAlias := fsFlags.String("db", "", "Alias for --state")
	outDir := fsFlags.String("out-dir", "", "Directory for tree.json, status.json, intake.json, health.json")
	seed := fsFlags.Bool("seed", false, "Mark initially fetched items as already triaged")
	autoSeed := fsFlags.Bool("auto-seed", false, "Seed automatically only when the state file does not exist yet")
	skipNet := fsFlags.Bool("skip-network", false, "Skip external API polling and only recompile JSON outputs")
	strict := fsFlags.Bool("strict", false, "Exit non-zero if lineage.yaml validation fails")
	intervalSec := fsFlags.Int("interval", 0, "If > 0, keep running: refresh upstream every N seconds and auto-recompile on config edits")
	userAgent := fsFlags.String("user-agent", azimuth.DefaultUserAgent, "HTTP User-Agent string")
	if err := fsFlags.Parse(args); err != nil {
		return 2
	}

	stPath := resolveStatePath(*statePath, *dbAlias, *configDir, *repoRoot)
	if *outDir == "" {
		fmt.Fprintln(os.Stderr, "azimuth compile: --out-dir is required")
		return 2
	}

	opts := azimuth.CompileOptions{
		RepoRoot:    *repoRoot,
		ConfigDir:   *configDir,
		StatePath:   stPath,
		OutDir:      *outDir,
		Seed:        *seed,
		AutoSeed:    *autoSeed,
		SkipNetwork: *skipNet || envBool("AZIMUTH_SKIP_NETWORK"),
		Strict:      *strict,
		UserAgent:   *userAgent,
	}

	if *intervalSec > 0 {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		rc, err := azimuth.RunCollectorLoop(ctx, opts, time.Duration(*intervalSec)*time.Second, 2*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "azimuth compile: %v\n", err)
			return 1
		}
		return rc
	}

	rc, _, err := azimuth.RunCollector(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "azimuth compile: %v\n", err)
		return 1
	}
	return rc
}

func cmdServe(args []string) int {
	fsFlags := flag.NewFlagSet("serve", flag.ContinueOnError)
	configFlag := fsFlags.String("config-dir", "", "Directory containing tuneables.yaml and lineage.yaml")
	repoRoot := fsFlags.String("repo-root", "", "Repository root for relative benchmark/router paths (defaults to config-dir)")
	statePath := fsFlags.String("state", "", "Path to JSON state cache file (defaults to <config-dir>/.state/azimuth-state.json)")
	outDir := fsFlags.String("out-dir", "", "Optional directory to also mirror compiled /api/*.json files on disk")
	bindAddr := fsFlags.String("bind", "127.0.0.1", "Address to bind HTTP server")
	port := fsFlags.Int("port", 8045, "Port to serve Azimuth dashboard")
	intervalSec := fsFlags.Int("interval", 3600, "Upstream refresh interval in seconds (0 disables periodic refresh)")
	skipNet := fsFlags.Bool("skip-network", false, "Skip external GitHub/HF API polling")
	strict := fsFlags.Bool("strict", true, "Fail startup if lineage.yaml validation fails")
	openBrowser := fsFlags.Bool("open", false, "Open the dashboard URL in your default browser once ready")
	userAgent := fsFlags.String("user-agent", azimuth.DefaultUserAgent, "HTTP User-Agent string")

	// Support `azimuth serve my-rig --port 8045` (positional config dir before or after flags)
	var positional string
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") && positional == "" && (i == 0 || !needsValue(args[i-1])) {
			positional = args[i]
			continue
		}
		filtered = append(filtered, args[i])
	}
	if err := fsFlags.Parse(filtered); err != nil {
		return 2
	}
	if positional == "" && fsFlags.NArg() > 0 {
		positional = fsFlags.Arg(0)
	}

	cfgDir := *configFlag
	if cfgDir == "" {
		cfgDir = positional
	}
	if cfgDir == "" {
		if _, err := os.Stat(filepath.Join("my-rig", "lineage.yaml")); err == nil {
			cfgDir = "my-rig"
		} else {
			cfgDir = "examples"
		}
	}

	stPath := resolveStatePath(*statePath, "", cfgDir, *repoRoot)

	apiStore := azimuth.NewAPIStore()
	opts := azimuth.CompileOptions{
		RepoRoot:    *repoRoot,
		ConfigDir:   cfgDir,
		StatePath:   stPath,
		OutDir:      *outDir,
		AutoSeed:    true,
		SkipNetwork: *skipNet || envBool("AZIMUTH_SKIP_NETWORK"),
		Strict:      *strict,
		UserAgent:   *userAgent,
		OnCompiled:  apiStore.Update,
	}

	// Initial compile & strict validation before binding the HTTP listener
	rc, _, err := azimuth.RunCollector(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "azimuth serve: %v\n", err)
		return 1
	}
	if rc != 0 {
		return rc
	}

	webRoot, err := fs.Sub(azimuthroot.WebFS, "web")
	if err != nil {
		fmt.Fprintf(os.Stderr, "azimuth serve: embedded web assets missing: %v\n", err)
		return 1
	}

	addr := fmt.Sprintf("%s:%d", *bindAddr, *port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "azimuth serve: failed to listen on %s: %v\n", addr, err)
		return 1
	}

	srv := &http.Server{
		Handler:           azimuth.NewHandler(webRoot, apiStore),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// Background config watcher (2s) + hourly upstream refresh loop
	go func() {
		watchDir, err := filepath.Abs(cfgDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "azimuth serve: config watcher disabled: %v\n", err)
			return
		}
		watchRepo := opts.RepoRoot
		if watchRepo == "" {
			watchRepo = watchDir
		} else if absRepo, rerr := filepath.Abs(watchRepo); rerr == nil {
			watchRepo = absRepo
		}
		lastFP := azimuth.WatchFingerprint(watchRepo, watchDir)
		lastStateFP := azimuth.StateFingerprint(stPath)
		var nextPoll time.Time
		if *intervalSec > 0 {
			nextPoll = time.Now().Add(time.Duration(*intervalSec) * time.Second)
		}
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()

		bgOpts := opts
		bgOpts.Seed = false
		bgOpts.Strict = false

		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				fp := azimuth.WatchFingerprint(watchRepo, watchDir)
				stateFP := azimuth.StateFingerprint(stPath)
				if *intervalSec > 0 && !now.Before(nextPoll) {
					lastFP = fp
					if _, _, rerr := azimuth.RunCollector(bgOpts); rerr != nil {
						fmt.Fprintf(os.Stderr, "azimuth serve: scheduled refresh failed: %v\n", rerr)
					}
					lastStateFP = azimuth.StateFingerprint(stPath)
					nextPoll = time.Now().Add(time.Duration(*intervalSec) * time.Second)
				} else if fp != lastFP || stateFP != lastStateFP {
					lastFP = fp
					offline := bgOpts
					offline.SkipNetwork = true
					if _, _, rerr := azimuth.RunCollector(offline); rerr != nil {
						fmt.Fprintf(os.Stderr, "azimuth serve: reload failed: %v\n", rerr)
					}
					lastStateFP = azimuth.StateFingerprint(stPath)
				}
			}
		}
	}()

	displayHost := *bindAddr
	if displayHost == "0.0.0.0" || displayHost == "" {
		displayHost = "127.0.0.1"
	}
	urlStr := fmt.Sprintf("http://%s:%d", displayHost, *port)
	fmt.Printf("azimuth: serving %s at %s (Ctrl+C to stop)\n", cfgDir, urlStr)

	if *openBrowser {
		openURL(urlStr)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return 0
	case err := <-errCh:
		if err != nil {
			fmt.Fprintf(os.Stderr, "azimuth serve: %v\n", err)
			return 1
		}
		return 0
	}
}

func cmdImport(args []string) int {
	fsFlags := flag.NewFlagSet("import", flag.ContinueOnError)
	configDir := fsFlags.String("config-dir", "", "Config directory containing lineage.yaml (writes into <config-dir>/runs/)")
	format := fsFlags.String("format", "auto", "Input format: auto | llama-bench | kld | inspect | inference-ledger | kiln-run | swe26 | sregym | canonical")
	runName := fsFlags.String("run", "", "Select runs by name, comma list, or glob (ledgers, KILN runs, swe26, and sregym JSONL)")
	runID := fsFlags.String("id", "", "Optional explicit run_id override for the written receipt")
	rig := fsFlags.String("rig", "", "Optional hardware/rig label (e.g. 'RTX 5070 Ti' or 'Apple M5 Pro')")
	model := fsFlags.String("model", "", "Select rows by model (swe26 and sregym JSONL), or name the model (every other format)")
	label := fsFlags.String("label", "", "Model name for the receipt. Needed to pool seeds that use different model names")
	engine := fsFlags.String("engine", "", "Engine name for the receipt. Needed to pool seeds from different engine builds")
	thinking := fsFlags.String("thinking", "", "Thinking level, when the results don't record it (e.g. high)")
	timeLimit := fsFlags.Int("time-limit", 0, "Time limit per task in seconds, when the results don't record it")
	dataset := fsFlags.String("dataset", "", "Optional dataset/corpus name (useful for KLD logs)")
	reference := fsFlags.String("reference", "", "Optional reference model for KL divergence")
	ctxLen := fsFlags.Int("ctx", 0, "Context length, when the results don't record it")
	command := fsFlags.String("command", "", "Optional command line recorded in the receipt")
	force := fsFlags.Bool("force", false, "Overwrite an existing run record with the same ID")

	// Support `azimuth import <file> --config-dir my-rig` in either order, rejecting unexpected extra args.
	var positionals []string
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") && (i == 0 || !needsImportValue(args[i-1])) {
			positionals = append(positionals, args[i])
			continue
		}
		filtered = append(filtered, args[i])
	}
	if err := fsFlags.Parse(filtered); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	positionals = append(positionals, fsFlags.Args()...)
	if len(positionals) == 0 {
		fmt.Fprintln(os.Stderr, "azimuth import: input file path is required (e.g. azimuth import results.json --config-dir my-rig)")
		return 2
	}

	cfg := *configDir
	if cfg == "" {
		if _, err := os.Stat(filepath.Join("my-rig", "lineage.yaml")); err == nil {
			cfg = "my-rig"
		} else {
			fmt.Fprintln(os.Stderr, "azimuth import: --config-dir is required when ./my-rig/lineage.yaml does not exist")
			return 2
		}
	}

	var ctxPtr *int
	if *ctxLen > 0 {
		v := *ctxLen
		ctxPtr = &v
	}

	res, err := azimuth.ImportArtifact(azimuth.ImportOptions{
		InputPath:  positionals[0],
		InputPaths: positionals,
		ConfigDir:  cfg,
		Format:     *format,
		RunName:    *runName,
		RunID:      *runID,
		Rig:        *rig,
		Model:      *model,
		Label:      strings.TrimSpace(*label),
		Engine:     strings.TrimSpace(*engine),
		Thinking:   strings.TrimSpace(*thinking),
		TimeLimit:  *timeLimit,
		Dataset:    *dataset,
		Reference:  *reference,
		Context:    ctxPtr,
		Command:    *command,
		Force:      *force,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "azimuth import: %v\n", err)
		return 1
	}

	summary := map[string]any{
		"run_id":         res.Record.RunID,
		"suite":          res.Record.Suite,
		"task":           res.Record.Task,
		"status":         res.Record.Status,
		"comparison_key": res.Record.ComparisonKey,
		"metrics_count":  len(res.Record.Metrics),
		"output_path":    res.OutputPath,
		"duplicate":      res.Duplicate,
		"updated":        res.Updated,
		"attach_hint":    fmt.Sprintf("runs: [%s]", res.Record.RunID),
	}
	if len(res.AvailableRuns) > 1 {
		summary["available_runs"] = res.AvailableRuns
	}
	if len(res.Notes) > 0 {
		summary["notes"] = res.Notes
	}
	out, _ := json.MarshalIndent(summary, "", "  ")
	fmt.Println(string(out))
	return 0
}

func needsImportValue(flagArg string) bool {
	if !strings.HasPrefix(flagArg, "-") || strings.Contains(flagArg, "=") {
		return false
	}
	switch strings.TrimLeft(flagArg, "-") {
	case "config-dir", "format", "run", "id", "rig", "model", "label", "engine", "thinking", "time-limit", "dataset", "reference", "ctx", "command":
		return true
	default:
		return false
	}
}

func cmdExport(args []string) int {
	fsFlags := flag.NewFlagSet("export", flag.ContinueOnError)
	configDir := fsFlags.String("config-dir", "", "Config directory containing tuneables.yaml and lineage.yaml")
	repoRoot := fsFlags.String("repo-root", "", "Optional repository root for relative router/workbench paths")
	familyFlag := fsFlags.String("family", "", "Model family id to export (optional if only one active family exists)")
	format := fsFlags.String("format", "markdown", "Export format: markdown | recipe | site")
	baseURL := fsFlags.String("base-url", "", "Optional hosted dashboard URL for clickable #family/node permalinks in Markdown")
	outPath := fsFlags.String("out", "", "Output file path (markdown/recipe) or output directory (required for --format site)")

	var positionals []string
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") && (i == 0 || !needsExportValue(args[i-1])) {
			positionals = append(positionals, args[i])
			continue
		}
		filtered = append(filtered, args[i])
	}
	if err := fsFlags.Parse(filtered); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	positionals = append(positionals, fsFlags.Args()...)

	cfg := *configDir
	familyID := *familyFlag

	if cfg != "" {
		if len(positionals) > 1 {
			fmt.Fprintf(os.Stderr, "azimuth export: expected at most 1 family id when --config-dir is set, got %d (%s)\n", len(positionals), strings.Join(positionals, ", "))
			return 2
		}
		if len(positionals) == 1 && familyID == "" {
			familyID = positionals[0]
		}
	} else {
		if len(positionals) > 2 {
			fmt.Fprintf(os.Stderr, "azimuth export: expected [config-dir] [family-id], got %d arguments (%s)\n", len(positionals), strings.Join(positionals, ", "))
			return 2
		}
		if len(positionals) >= 1 {
			if st, err := os.Stat(positionals[0]); err == nil && st.IsDir() {
				cfg = positionals[0]
				if len(positionals) == 2 && familyID == "" {
					familyID = positionals[1]
				}
			} else if len(positionals) == 1 && familyID == "" {
				familyID = positionals[0]
			} else {
				fmt.Fprintf(os.Stderr, "azimuth export: %q is not a directory (usage: azimuth export <config-dir> [family-id])\n", positionals[0])
				return 2
			}
		}
	}

	if cfg == "" {
		if _, err := os.Stat(filepath.Join("my-rig", "lineage.yaml")); err == nil {
			cfg = "my-rig"
		} else {
			fmt.Fprintln(os.Stderr, "azimuth export: config directory is required when ./my-rig/lineage.yaml does not exist (e.g. azimuth export my-rig [family-id])")
			return 2
		}
	}

	if strings.EqualFold(strings.TrimSpace(*format), "site") {
		res, err := azimuth.ExportSite(azimuth.ExportSiteOptions{
			ConfigDir: cfg,
			RepoRoot:  *repoRoot,
			OutDir:    *outPath,
			WebFS:     azimuthroot.WebFS,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "azimuth export: %v\n", err)
			return 1
		}
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(out))
		return 0
	}

	rendered, err := azimuth.ExportFamily(azimuth.ExportOptions{
		ConfigDir: cfg,
		RepoRoot:  *repoRoot,
		FamilyID:  familyID,
		Format:    *format,
		BaseURL:   *baseURL,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "azimuth export: %v\n", err)
		return 1
	}

	if *outPath != "" {
		if err := os.WriteFile(*outPath, []byte(rendered), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "azimuth export: writing %s: %v\n", *outPath, err)
			return 1
		}
		return 0
	}
	fmt.Print(rendered)
	return 0
}

func needsExportValue(flagArg string) bool {
	if !strings.HasPrefix(flagArg, "-") || strings.Contains(flagArg, "=") {
		return false
	}
	switch strings.TrimLeft(flagArg, "-") {
	case "config-dir", "repo-root", "family", "format", "base-url", "out":
		return true
	default:
		return false
	}
}

func cmdHealthcheck(args []string) int {
	fsFlags := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	target := fsFlags.String("url", "http://127.0.0.1:8045/api/health.json", "Health endpoint URL to probe")
	if err := fsFlags.Parse(args); err != nil {
		return 2
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(*target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "azimuth healthcheck: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "azimuth healthcheck: HTTP %d\n", resp.StatusCode)
		return 1
	}
	var payload azimuth.HealthPayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		fmt.Fprintf(os.Stderr, "azimuth healthcheck: invalid JSON: %v\n", err)
		return 1
	}
	if payload.SchemaVersion != azimuth.SchemaVersion || payload.CollectorLastRun == "" {
		fmt.Fprintln(os.Stderr, "azimuth healthcheck: unexpected payload (not a health response)")
		return 1
	}
	if payload.ValidationError != nil {
		fmt.Fprintf(os.Stderr, "azimuth healthcheck: degraded: %s\n", *payload.ValidationError)
		return 1
	}
	return 0
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	v = strings.TrimSpace(v)
	if v != "" {
		*s = append(*s, v)
	}
	return nil
}

func cmdAck(args []string) int {
	fsFlags := flag.NewFlagSet("ack", flag.ContinueOnError)
	configFlag := fsFlags.String("config-dir", "", "Config directory containing .state/azimuth-state.json")
	repoRoot := fsFlags.String("repo-root", "", "Optional repository root when recompiling --out-dir")
	statePath := fsFlags.String("state", "", "Path to JSON state cache file (or set AZIMUTH_STATE)")
	dbAlias := fsFlags.String("db", "", "Alias for --state")
	outDir := fsFlags.String("out-dir", "", "Optional static output directory to recompile after acknowledging")
	all := fsFlags.Bool("all", false, "Acknowledge all pending upstream intake items")
	through := fsFlags.String("through", "", "Acknowledge pending items with first_seen <= RFC3339 timestamp")
	var ids stringSliceFlag
	fsFlags.Var(&ids, "id", "Acknowledge a specific intake item_id (repeatable)")

	var positionals []string
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") && (i == 0 || !needsValue(args[i-1])) {
			positionals = append(positionals, args[i])
			continue
		}
		filtered = append(filtered, args[i])
	}
	if err := fsFlags.Parse(filtered); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	positionals = append(positionals, fsFlags.Args()...)
	if len(positionals) > 1 {
		fmt.Fprintf(os.Stderr, "azimuth ack: expected at most 1 config directory, got %d (%s)\n", len(positionals), strings.Join(positionals, ", "))
		return 2
	}

	cfgDir := *configFlag
	if cfgDir == "" && len(positionals) == 1 {
		cfgDir = positionals[0]
	}

	stPath := resolveStatePath(*statePath, *dbAlias, cfgDir, *repoRoot)
	if stPath == "" {
		fmt.Fprintln(os.Stderr, "azimuth ack: config dir, --state, or AZIMUTH_STATE is required (e.g. azimuth ack my-rig --through <iso>)")
		return 2
	}

	res, err := azimuth.AckIntake(azimuth.AckOptions{
		StatePath: stPath,
		ConfigDir: cfgDir,
		RepoRoot:  *repoRoot,
		OutDir:    *outDir,
		All:       *all,
		Through:   *through,
		IDs:       ids,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "azimuth ack: %v\n", err)
		return 1
	}

	out, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(out))
	return 0
}

func needsValue(flagArg string) bool {
	if !strings.HasPrefix(flagArg, "-") || strings.Contains(flagArg, "=") {
		return false
	}
	name := strings.TrimLeft(flagArg, "-")
	switch name {
	case "config-dir", "repo-root", "state", "db", "out-dir", "bind", "port", "interval", "user-agent", "through", "id":
		return true
	default:
		return false
	}
}

func openURL(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "linux":
		cmd = exec.Command("xdg-open", u)
	default:
		return
	}
	_ = cmd.Start()
}
