package azimuth

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	intExtractRe   = regexp.MustCompile(`-?\d+`)
	floatExtractRe = regexp.MustCompile(`-?\d+(?:\.\d+)?`)
	wallExtractRe  = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*s\b`)
	echoLineRe     = regexp.MustCompile(`echo "([^"]*)"`)
	ninferBinRe    = regexp.MustCompile(`ninfer-serve-([0-9]{4}-[0-9]{2}-[0-9]{2}\.\d+)(?:-([a-zA-Z0-9]+))?`)
)

// WorkbenchAgg stores aggregated benchmark metrics for one model ID from results.jsonl.
type WorkbenchAgg struct {
	ScenariosPassed string
	TotalWallS      float64
	AvgTokS         *float64
	AvgCachePct     *float64
	FalsePositives  int
	TotalTurns      int
}

// LoadWorkbenchAggregates reads JSONL benchmark runs and aggregates them per model.
func LoadWorkbenchAggregates(resultsPath string) map[string]WorkbenchAgg {
	data, err := os.ReadFile(resultsPath)
	if err != nil {
		return map[string]WorkbenchAgg{}
	}
	byModel := map[string]map[string]map[string]any{}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		model := asString(rec["model"])
		scen := asString(rec["scenario"])
		if model == "" || scen == "" {
			continue
		}
		if byModel[model] == nil {
			byModel[model] = map[string]map[string]any{}
		}
		byModel[model][scen] = rec
	}

	out := map[string]WorkbenchAgg{}
	for model, scens := range byModel {
		var names []string
		for k := range scens {
			names = append(names, k)
		}
		sort.Strings(names)

		totalWall := 0.0
		var tokRates, cacheRates []float64
		passed, fps, turns := 0, 0, 0
		for _, sname := range names {
			rec := scens[sname]
			wall := asFloatDefault(rec["wall_s"], asFloatDefault(rec["wall_seconds"], 0))
			totalWall += wall
			if tps, ok := asFloat(rec["tok_per_s"]); ok && tps > 0 {
				tokRates = append(tokRates, tps)
			} else if tps, ok := asFloat(rec["decode_tok_s"]); ok && tps > 0 {
				tokRates = append(tokRates, tps)
			}
			if cr, ok := asFloat(rec["cache_hit_pct"]); ok {
				cacheRates = append(cacheRates, cr)
			}
			turns += asIntDefault(rec["turns"], 0)
			ok := false
			if strings.HasPrefix(sname, "R") {
				found, hasFound := asInt(rec["bugs_found"])
				expected, hasExp := asInt(rec["bugs_total"])
				ok = hasFound && hasExp && found == expected
				fps += asIntDefault(rec["false_positives"], 0)
			} else {
				ok = asBool(rec["plan_pass"])
			}
			if ok {
				passed++
			}
		}
		agg := WorkbenchAgg{
			ScenariosPassed: fmt.Sprintf("%d/%d", passed, len(names)),
			TotalWallS:      round1(totalWall),
			FalsePositives:  fps,
			TotalTurns:      turns,
		}
		if len(tokRates) > 0 {
			sum := 0.0
			for _, v := range tokRates {
				sum += v
			}
			agg.AvgTokS = floatPtr(round1(sum / float64(len(tokRates))))
		}
		if len(cacheRates) > 0 {
			sum := 0.0
			for _, v := range cacheRates {
				sum += v
			}
			agg.AvgCachePct = floatPtr(round1(sum / float64(len(cacheRates))))
		}
		out[model] = agg
	}
	return out
}

var llamaSwapMacroRe = regexp.MustCompile(`\$\{([A-Za-z0-9_.-]+)\}`)

// ParseRouterConfig parses an INI-style router preset (ninfer-serve, llama-server --models-preset,
// systemd drop-ins wrapping echo "...") or a llama-swap config.yaml (models.<id>.cmd + macros).
func ParseRouterConfig(routerConf string) (map[string]map[string]string, map[string]string) {
	data, err := os.ReadFile(routerConf)
	if err != nil {
		return map[string]map[string]string{}, map[string]string{}
	}
	text := string(data)
	meta := map[string]string{}
	if m := ninferBinRe.FindStringSubmatch(text); len(m) >= 2 {
		meta["build_tag"] = m[1]
		if len(m) >= 3 && m[2] != "" {
			meta["gpu_target"] = strings.ToUpper(m[2])
		}
	}

	// Check for llama-swap YAML config (top-level `models:` mapping with `cmd:` entries).
	ext := strings.ToLower(filepath.Ext(routerConf))
	if ext == ".yaml" || ext == ".yml" || (!strings.Contains(text, "[") && strings.Contains(text, "models:")) {
		if parsed, ok := parseLlamaSwapYAML(data); ok {
			return parsed, meta
		}
	}

	var lines []string
	if matches := echoLineRe.FindAllStringSubmatch(text, -1); len(matches) > 0 {
		for _, m := range matches {
			lines = append(lines, m[1])
		}
	} else {
		lines = strings.Split(text, "\n")
	}

	defaults := map[string]string{}
	rawSections := map[string]map[string]string{}
	curName := ""
	hasSection := false
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			curName = strings.TrimSpace(line[1 : len(line)-1])
			hasSection = true
			if curName != "*" && rawSections[curName] == nil {
				rawSections[curName] = map[string]string{}
			}
		} else if strings.Contains(line, "=") && hasSection {
			parts := strings.SplitN(line, "=", 2)
			k := strings.TrimSpace(parts[0])
			v := strings.TrimSpace(parts[1])
			if curName == "*" {
				defaults[k] = v
			} else {
				rawSections[curName][k] = v
			}
		}
	}

	merged := map[string]map[string]string{}
	for mid, overrides := range rawSections {
		eff := map[string]string{}
		for k, v := range defaults {
			eff[k] = v
		}
		for k, v := range overrides {
			eff[k] = v
		}
		merged[mid] = eff
	}
	return merged, meta
}

func extractMacroMap(raw any) map[string]string {
	out := map[string]string{}
	m, ok := raw.(map[string]any)
	if !ok {
		return out
	}
	for k, v := range m {
		if v == nil {
			continue
		}
		out[k] = strings.TrimSpace(fmt.Sprintf("%v", v))
	}
	return out
}

func expandLlamaSwapMacros(input string, macros map[string]string) string {
	cur := input
	for pass := 0; pass < 4; pass++ {
		changed := false
		next := llamaSwapMacroRe.ReplaceAllStringFunc(cur, func(match string) string {
			sub := llamaSwapMacroRe.FindStringSubmatch(match)
			if len(sub) != 2 {
				return match
			}
			key := sub[1]
			// Never expand ${env.*} from Azimuth's host environment.
			if strings.HasPrefix(key, "env.") {
				return match
			}
			if val, ok := macros[key]; ok {
				changed = true
				return val
			}
			return match
		})
		cur = next
		if !changed {
			break
		}
	}
	return cur
}

func splitShellArgs(cmd string) []string {
	// Strip comment lines (# ...) and backslash line continuations, matching llama-swap cmd parsing.
	var cleaned []string
	for _, rawLine := range strings.Split(cmd, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		cleaned = append(cleaned, strings.TrimSuffix(trimmed, `\`))
	}
	joined := strings.Join(cleaned, " ")

	var args []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	for _, r := range joined {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			hasToken = true
			continue
		}
		if r == '\\' && !inSingle {
			escaped = true
			continue
		}
		if r == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if r == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if !inSingle && !inDouble && (r == ' ' || r == '\t' || r == '\r' || r == '\n') {
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteRune(r)
		hasToken = true
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args
}

func parseCommandFlags(args []string) map[string]string {
	out := map[string]string{}
	isNegNum := func(s string) bool {
		return len(s) >= 2 && s[0] == '-' && s[1] >= '0' && s[1] <= '9'
	}
	takeVal := func(i int, eqVal string, hasEq bool) (string, int, bool) {
		if hasEq {
			return eqVal, i, true
		}
		if i+1 < len(args) && (!strings.HasPrefix(args[i+1], "-") || isNegNum(args[i+1])) {
			return args[i+1], i + 1, true
		}
		return "", i, false
	}

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !strings.HasPrefix(tok, "-") || tok == "-" || tok == "--" {
			continue
		}
		flagName := tok
		eqVal := ""
		hasEq := false
		if idx := strings.IndexByte(tok, '='); idx > 0 {
			flagName = tok[:idx]
			eqVal = tok[idx+1:]
			hasEq = true
		}

		switch flagName {
		case "-c", "--ctx-size", "--max-context", "--max-model-len":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["ctx-size"] = v
				i = ni
			}
		case "-ctk", "--cache-type-k":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["cache-type-k"] = v
				i = ni
			}
		case "-ctv", "--cache-type-v":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["cache-type-v"] = v
				i = ni
			}
		case "--kv-dtype", "--kv-cache-dtype":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["kv-dtype"] = v
				i = ni
			}
		case "--host-kv-mib":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["host-kv-mib"] = v
				i = ni
			}
		case "--no-mmproj":
			if hasEq {
				out["no-mmproj"] = eqVal
			} else {
				out["no-mmproj"] = "true"
			}
		case "--mmproj":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["mmproj"] = v
				i = ni
			}
		case "--vision":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["vision"] = v
				i = ni
			} else {
				out["vision"] = "true"
			}
		case "--expert-residency":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["expert-residency"] = v
				i = ni
			}
		case "--expert-cache-mib":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["expert-cache-mib"] = v
				i = ni
			}
		case "--expert-cache-adaptive":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["expert-cache-adaptive"] = v
				i = ni
			} else {
				out["expert-cache-adaptive"] = "true"
			}
		case "--draft-max", "--spec-draft-n-max", "--draft-tokens", "--num-speculative-tokens":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["draft-max"] = v
				i = ni
			}
		case "--temp", "--temperature":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["temp"] = v
				i = ni
			}
		case "--top-k":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["top-k"] = v
				i = ni
			}
		case "--top-p":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["top-p"] = v
				i = ni
			}
		case "--min-p":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["min-p"] = v
				i = ni
			}
		case "--reasoning", "--reasoning-loop":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["reasoning"] = v
				i = ni
			}
		case "--reasoning-budget":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				if strings.TrimSpace(v) == "0" {
					out["reasoning"] = "off"
				} else {
					out["reasoning"] = "on"
				}
				i = ni
			}
		case "-m", "--model":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["model"] = v
				i = ni
			}
		case "-hf", "--hf-repo":
			if v, ni, ok := takeVal(i, eqVal, hasEq); ok {
				out["hf-repo"] = v
				i = ni
			}
		}
	}
	return out
}

// LlamaSwapModelEntry holds a single primary model entry parsed from llama-swap config.yaml.
type LlamaSwapModelEntry struct {
	ID      string
	Aliases []string
	Binary  string
	Command string
	Flags   map[string]string
}

// ParseLlamaSwapModels parses primary model entries (without duplicating aliases as separate models)
// from a llama-swap config.yaml file in deterministic sorted order.
func ParseLlamaSwapModels(path string) ([]LlamaSwapModelEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parsing llama-swap YAML: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("llama-swap YAML is empty")
	}
	rawModels, ok := doc["models"].(map[string]any)
	if !ok || len(rawModels) == 0 {
		return nil, fmt.Errorf("llama-swap YAML has no 'models:' mapping")
	}
	globalMacros := extractMacroMap(doc["macros"])

	modelIDs := make([]string, 0, len(rawModels))
	for id := range rawModels {
		modelIDs = append(modelIDs, id)
	}
	sort.Strings(modelIDs)

	entries := make([]LlamaSwapModelEntry, 0, len(modelIDs))
	for _, mid := range modelIDs {
		entry, ok := rawModels[mid].(map[string]any)
		if !ok {
			continue
		}
		cmd := asString(entry["cmd"])
		if strings.TrimSpace(cmd) == "" {
			continue
		}
		effMacros := map[string]string{}
		for k, v := range globalMacros {
			effMacros[k] = v
		}
		for k, v := range extractMacroMap(entry["macros"]) {
			effMacros[k] = v
		}
		expanded := expandLlamaSwapMacros(cmd, effMacros)
		tokens := splitShellArgs(expanded)
		binary := ""
		for _, tok := range tokens {
			if strings.HasPrefix(tok, "-") || strings.Contains(tok, "=") {
				continue
			}
			binary = filepath.Base(tok)
			break
		}
		var aliases []string
		if rawAliases, ok := entry["aliases"].([]any); ok {
			for _, a := range rawAliases {
				if s := strings.TrimSpace(asString(a)); s != "" {
					aliases = append(aliases, s)
				}
			}
		}
		entries = append(entries, LlamaSwapModelEntry{
			ID:      mid,
			Aliases: aliases,
			Binary:  binary,
			Command: expanded,
			Flags:   parseCommandFlags(tokens),
		})
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("llama-swap YAML contains no model entries with a 'cmd:' field")
	}
	return entries, nil
}

func parseLlamaSwapYAML(data []byte) (map[string]map[string]string, bool) {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil || doc == nil {
		return nil, false
	}
	rawModels, ok := doc["models"].(map[string]any)
	if !ok || len(rawModels) == 0 {
		return nil, false
	}
	globalMacros := extractMacroMap(doc["macros"])

	modelIDs := make([]string, 0, len(rawModels))
	for id := range rawModels {
		modelIDs = append(modelIDs, id)
	}
	sort.Strings(modelIDs)

	merged := map[string]map[string]string{}
	aliasesPending := map[string]map[string]string{}
	for _, mid := range modelIDs {
		entry, ok := rawModels[mid].(map[string]any)
		if !ok {
			continue
		}
		cmd := asString(entry["cmd"])
		if strings.TrimSpace(cmd) == "" {
			continue
		}
		effMacros := map[string]string{}
		for k, v := range globalMacros {
			effMacros[k] = v
		}
		for k, v := range extractMacroMap(entry["macros"]) {
			effMacros[k] = v
		}
		expanded := expandLlamaSwapMacros(cmd, effMacros)
		flags := parseCommandFlags(splitShellArgs(expanded))
		merged[mid] = flags

		if rawAliases, ok := entry["aliases"].([]any); ok {
			for _, a := range rawAliases {
				alias := strings.TrimSpace(asString(a))
				if alias != "" {
					aliasesPending[alias] = flags
				}
			}
		}
	}
	for alias, flags := range aliasesPending {
		if _, exists := merged[alias]; !exists {
			copyMap := map[string]string{}
			for k, v := range flags {
				copyMap[k] = v
			}
			merged[alias] = copyMap
		}
	}
	return merged, len(merged) > 0
}

func parseIntFromText(val string) (int, bool) {
	cleaned := strings.ReplaceAll(val, ",", "")
	m := intExtractRe.FindString(cleaned)
	if m == "" {
		return 0, false
	}
	n, err := strconv.Atoi(m)
	return n, err == nil
}

func parseFloatFromText(val string) (float64, bool) {
	cleaned := strings.ReplaceAll(val, ",", "")
	m := floatExtractRe.FindString(cleaned)
	if m == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(m, 64)
	return f, err == nil
}

func normBool(val string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "on", "true", "yes", "1", "enabled":
		return true, true
	case "off", "false", "no", "0", "disabled", "none":
		return false, true
	default:
		return false, false
	}
}

func firstPresent(m map[string]string, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok && strings.TrimSpace(v) != "" {
			return v, true
		}
	}
	return "", false
}

func resolveRigPath(repoRoot, rawPath string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(repoRoot, p)
}

// ResolveWatchedExtraPaths returns any router_config and workbench_results paths configured in tuneables.yaml.
func ResolveWatchedExtraPaths(repoRoot, configDir string) []string {
	raw, err := os.ReadFile(filepath.Join(configDir, "tuneables.yaml"))
	if err != nil {
		return nil
	}
	var tuneables map[string]any
	if err := yaml.Unmarshal(raw, &tuneables); err != nil {
		return nil
	}
	rig, _ := tuneables["rig"].(map[string]any)
	if rig == nil {
		return nil
	}
	seen := map[string]bool{}
	var paths []string
	for _, role := range []string{"workstation", "laptop"} {
		m, _ := rig[role].(map[string]any)
		if m == nil {
			continue
		}
		for _, field := range []string{"router_config", "workbench_results"} {
			if p := resolveRigPath(repoRoot, asString(m[field])); p != "" && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	sort.Strings(paths)
	return paths
}

// DetectRouterDrift compares a live family's declared knob values against its live router preset.
func DetectRouterDrift(modelID string, values map[string]string, naKeys map[string]bool, routerByID map[string]map[string]string) []string {
	drifts := []string{}
	if modelID == "" || len(routerByID) == 0 {
		return drifts
	}
	rset, ok := routerByID[modelID]
	if !ok {
		return []string{fmt.Sprintf("model_id '%s' not found in router config", modelID)}
	}

	if !naKeys["context"] {
		if rv, rok := firstPresent(rset, "max-context", "ctx-size"); rok {
			if lv, lok := values["context"]; lok {
				vi, vok := parseIntFromText(lv)
				ri, rik := parseIntFromText(rv)
				if vok && rik && vi != ri {
					drifts = append(drifts, fmt.Sprintf("context lineage=%s vs router=%s", lv, rv))
				}
			}
		}
	}
	if !naKeys["kv"] {
		rv, rok := firstPresent(rset, "kv-dtype")
		if !rok {
			ck, hasK := firstPresent(rset, "cache-type-k")
			cv, hasV := firstPresent(rset, "cache-type-v")
			if hasK && hasV {
				if strings.EqualFold(strings.TrimSpace(ck), strings.TrimSpace(cv)) {
					rv, rok = ck, true
				} else {
					rv, rok = strings.TrimSpace(ck)+"/"+strings.TrimSpace(cv), true
				}
			} else if hasK {
				rv, rok = ck, true
			} else if hasV {
				rv, rok = cv, true
			}
		}
		if rok {
			if lv, lok := values["kv"]; lok && !strings.EqualFold(strings.TrimSpace(lv), strings.TrimSpace(rv)) {
				drifts = append(drifts, fmt.Sprintf("kv lineage=%s vs router=%s", lv, rv))
			}
		}
	}
	if !naKeys["hostkv"] {
		if rv, rok := rset["host-kv-mib"]; rok {
			if lv, lok := values["hostkv"]; lok {
				vi, vok := parseIntFromText(lv)
				ri, rik := parseIntFromText(rv)
				if vok && rik && vi != ri {
					drifts = append(drifts, fmt.Sprintf("hostkv lineage=%s vs router=%s MiB", lv, rv))
				}
			}
		}
	}
	if !naKeys["vision"] {
		if lv, lok := values["vision"]; lok {
			rv, hasVis := firstPresent(rset, "vision")
			if !hasVis {
				if mm, hasMM := firstPresent(rset, "mmproj"); hasMM && !strings.EqualFold(strings.TrimSpace(mm), "none") {
					rv, hasVis = "true", true
				} else if noMM, hasNoMM := firstPresent(rset, "no-mmproj"); hasNoMM {
					if b, bok := normBool(noMM); bok && b {
						rv, hasVis = "false", true
					}
				} else {
					_, isNinfer := rset["max-context"]
					if !isNinfer {
						_, isNinfer = rset["expert-residency"]
					}
					if !isNinfer {
						_, isNinfer = rset["kv-dtype"]
					}
					if isNinfer {
						rv, hasVis = "false", true
					}
				}
			}
			if hasVis {
				vb, vok := normBool(lv)
				rb, rok := normBool(rv)
				if vok && rok && vb != rb {
					label := "off"
					if rb {
						label = "on"
					}
					drifts = append(drifts, fmt.Sprintf("vision lineage=%s vs router=%s", lv, label))
				}
			}
		}
	}
	if !naKeys["residency"] {
		if rv, rok := rset["expert-residency"]; rok {
			if lv, lok := values["residency"]; lok && !strings.EqualFold(strings.TrimSpace(lv), strings.TrimSpace(rv)) {
				drifts = append(drifts, fmt.Sprintf("residency lineage=%s vs router=%s", lv, rv))
			}
		}
	}
	if !naKeys["cache"] {
		if rv, rok := rset["expert-cache-mib"]; rok {
			if lv, lok := values["cache"]; lok {
				rc := strings.ToLower(strings.TrimSpace(rv))
				vc := strings.ToLower(strings.TrimSpace(lv))
				if rc == "auto" {
					if !strings.HasPrefix(vc, "auto") {
						drifts = append(drifts, fmt.Sprintf("cache lineage=%s vs router=auto", lv))
					}
				} else {
					vi, vok := parseIntFromText(vc)
					ri, rik := parseIntFromText(rc)
					if vok && rik && vi != ri {
						drifts = append(drifts, fmt.Sprintf("cache lineage=%s vs router=%s MiB", lv, rv))
					}
				}
			}
		}
	}
	if !naKeys["adaptive"] {
		if _, hasRes := rset["expert-residency"]; hasRes {
			if lv, lok := values["adaptive"]; lok {
				rv := rset["expert-cache-adaptive"]
				if rv == "" {
					rv = "false"
				}
				vb, vok := normBool(lv)
				rb, rok := normBool(rv)
				if vok && rok && vb != rb {
					label := "off"
					if rb {
						label = "on"
					}
					drifts = append(drifts, fmt.Sprintf("adaptive lineage=%s vs router=%s", lv, label))
				}
			}
		}
	}
	if !naKeys["tokens"] {
		if rv, rok := firstPresent(rset, "draft-tokens", "spec-draft-n-max", "draft-max"); rok {
			if lv, lok := values["tokens"]; lok {
				vi, vok := parseIntFromText(lv)
				ri, rik := parseIntFromText(rv)
				if vok && rik && vi != ri {
					drifts = append(drifts, fmt.Sprintf("draft tokens lineage=%s vs router=%s", lv, rv))
				}
			}
		}
	}
	for _, spec := range []struct {
		knob string
		keys []string
	}{
		{knob: "temp", keys: []string{"temperature", "temp"}},
		{knob: "topp", keys: []string{"top-p"}},
		{knob: "minp", keys: []string{"min-p"}},
	} {
		if !naKeys[spec.knob] {
			if rv, rok := firstPresent(rset, spec.keys...); rok {
				if lv, lok := values[spec.knob]; lok {
					vf, vok := parseFloatFromText(lv)
					rf, rik := parseFloatFromText(rv)
					if vok && rik && math.Abs(vf-rf) > 1e-6 {
						drifts = append(drifts, fmt.Sprintf("%s lineage=%s vs router=%s", spec.knob, lv, rv))
					}
				}
			}
		}
	}
	if !naKeys["topk"] {
		if rv, rok := rset["top-k"]; rok {
			if lv, lok := values["topk"]; lok {
				vi, vok := parseIntFromText(lv)
				ri, rik := parseIntFromText(rv)
				if vok && rik && vi != ri {
					drifts = append(drifts, fmt.Sprintf("topk lineage=%s vs router=%s", lv, rv))
				}
			}
		}
	}
	if !naKeys["reason"] {
		if rv, rok := firstPresent(rset, "reasoning-loop", "reasoning"); rok {
			if lv, lok := values["reason"]; lok && !strings.EqualFold(strings.TrimSpace(lv), strings.TrimSpace(rv)) {
				drifts = append(drifts, fmt.Sprintf("reason lineage=%s vs router=%s", lv, rv))
			}
		}
	}
	return drifts
}

func resolveGroups(lineage map[string]any) ([]GroupSpec, map[string]bool, error) {
	var groups []GroupSpec
	rawGroups, hasGroups := lineage["groups"]
	if !hasGroups || rawGroups == nil {
		groups = DefaultGroups()
	} else {
		arr, ok := rawGroups.([]any)
		if !ok || len(arr) == 0 {
			return nil, nil, validationErr("groups must be a non-empty list")
		}
		for idx, graw := range arr {
			gpair, ok := graw.([]any)
			if !ok || len(gpair) != 2 {
				return nil, nil, validationErr("groups[%d] must be [title, [[key, label], ...]]", idx)
			}
			gtitle, ok := gpair[0].(string)
			if !ok || strings.TrimSpace(gtitle) == "" {
				return nil, nil, validationErr("groups[%d] title must be a non-empty string", idx)
			}
			rawKnobs, ok := gpair[1].([]any)
			if !ok || len(rawKnobs) == 0 {
				return nil, nil, validationErr("groups[%d] knobs must be a non-empty list", idx)
			}
			var knobs [][2]string
			for kidx, kraw := range rawKnobs {
				kpair, ok := kraw.([]any)
				if !ok || len(kpair) != 2 {
					return nil, nil, validationErr("groups[%d][1][%d] must be [key, label]", idx, kidx)
				}
				k, kok := kpair[0].(string)
				lbl, lok := kpair[1].(string)
				if !kok || strings.TrimSpace(k) == "" || !lok || strings.TrimSpace(lbl) == "" {
					return nil, nil, validationErr("groups[%d][1][%d] key/label must be non-empty strings", idx, kidx)
				}
				knobs = append(knobs, [2]string{strings.TrimSpace(k), strings.TrimSpace(lbl)})
			}
			groups = append(groups, GroupSpec{Title: strings.TrimSpace(gtitle), Knobs: knobs})
		}
	}

	validKeys := map[string]bool{}
	for _, g := range groups {
		for _, pair := range g.Knobs {
			if validKeys[pair[0]] {
				return nil, nil, validationErr("Duplicate knob key '%s' in groups", pair[0])
			}
			validKeys[pair[0]] = true
		}
	}
	return groups, validKeys, nil
}

// ValidateLineage validates lineage.yaml structure and referential integrity before publishing.
func ValidateLineage(lineage any) ([]GroupSpec, map[string]bool, error) {
	root, ok := lineage.(map[string]any)
	if !ok || root == nil {
		return nil, nil, validationErr("lineage.yaml root must be a YAML mapping")
	}
	verRaw := root["version"]
	if verRaw == nil {
		verRaw = root["schema_version"]
	}
	ver, vok := asInt(verRaw)
	if !vok || ver != SchemaVersion {
		return nil, nil, validationErr("Unsupported lineage version: expected %d, got %v", SchemaVersion, verRaw)
	}

	groups, validKeys, err := resolveGroups(root)
	if err != nil {
		return nil, nil, err
	}

	fams, ok := root["families"].([]any)
	if !ok || len(fams) == 0 {
		return nil, nil, validationErr("lineage.yaml must define a non-empty 'families' list")
	}

	seenFamIDs := map[string]bool{}
	for fidx, fraw := range fams {
		fam, ok := fraw.(map[string]any)
		if !ok {
			return nil, nil, validationErr("families[%d] must be a mapping", fidx)
		}
		fid, ok := fam["id"].(string)
		if !ok || strings.TrimSpace(fid) == "" {
			return nil, nil, validationErr("families[%d] missing non-empty string 'id'", fidx)
		}
		if seenFamIDs[fid] {
			return nil, nil, validationErr("Duplicate family id '%s'", fid)
		}
		seenFamIDs[fid] = true

		for _, req := range []string{"name", "desc"} {
			v, ok := fam[req].(string)
			if !ok || strings.TrimSpace(v) == "" {
				return nil, nil, validationErr("Family '%s' missing non-empty string '%s'", fid, req)
			}
		}

		hostRole := "workstation"
		if hr, exists := fam["host_role"]; exists && hr != nil {
			hostRole = asString(hr)
		}
		if !validHostRoles[hostRole] {
			return nil, nil, validationErr("Family '%s' invalid host_role '%s' (expected workstation|laptop)", fid, hostRole)
		}

		if t, exists := fam["tier"]; exists && t != nil {
			if !validTiers[asString(t)] {
				return nil, nil, validationErr("Family '%s' invalid tier '%v' (expected active|standby)", fid, t)
			}
		}

		if hf, exists := fam["hf_repo"]; exists && hf != nil {
			s, ok := hf.(string)
			if !ok || !isValidRepoSlug(strings.TrimSpace(s)) {
				return nil, nil, validationErr("Family '%s' invalid hf_repo '%v' (expected owner/repo)", fid, hf)
			}
		}

		if rawNA, exists := fam["na"]; exists && rawNA != nil {
			naList, ok := rawNA.([]any)
			if !ok {
				return nil, nil, validationErr("Family '%s' field 'na' must be a list", fid)
			}
			for _, k := range naList {
				if !validKeys[asString(k)] {
					return nil, nil, validationErr("Family '%s' na references unknown knob '%v'", fid, k)
				}
			}
		}

		if rawOV, exists := fam["overview_keys"]; exists && rawOV != nil {
			ovList, ok := rawOV.([]any)
			if !ok {
				return nil, nil, validationErr("Family '%s' field 'overview_keys' must be a list", fid)
			}
			for _, k := range ovList {
				if !validKeys[asString(k)] {
					return nil, nil, validationErr("Family '%s' overview_keys references unknown knob '%v'", fid, k)
				}
			}
		}

		if rawBase, exists := fam["base_config"]; exists && rawBase != nil {
			baseCfg, ok := rawBase.(map[string]any)
			if !ok {
				return nil, nil, validationErr("Family '%s' field 'base_config' must be a mapping", fid)
			}
			for k := range baseCfg {
				if !validKeys[k] {
					return nil, nil, validationErr("Family '%s' base_config references unknown knob '%s'", fid, k)
				}
			}
		}

		steps, ok := fam["steps"].([]any)
		if !ok || len(steps) == 0 {
			return nil, nil, validationErr("Family '%s' must have a non-empty 'steps' list", fid)
		}

		seenStepIDs := map[string]bool{}
		for sidx, sraw := range steps {
			step, ok := sraw.(map[string]any)
			if !ok {
				return nil, nil, validationErr("Family '%s' steps[%d] must be a mapping", fid, sidx)
			}
			sid, ok := step["id"].(string)
			if !ok || strings.TrimSpace(sid) == "" {
				return nil, nil, validationErr("Family '%s' steps[%d] missing string 'id'", fid, sidx)
			}
			if seenStepIDs[sid] {
				return nil, nil, validationErr("Family '%s' duplicate step id '%s'", fid, sid)
			}
			seenStepIDs[sid] = true

			if title, ok := step["title"].(string); !ok || strings.TrimSpace(title) == "" {
				return nil, nil, validationErr("Family '%s' step '%s' missing string 'title'", fid, sid)
			}

			st := "sup"
			if rawSt, exists := step["state"]; exists && rawSt != nil {
				st = asString(rawSt)
			}
			if !validStepStates[st] {
				return nil, nil, validationErr("Family '%s' step '%s' invalid state '%s'", fid, sid, st)
			}

			if hf, exists := step["hf_repo"]; exists && hf != nil {
				s, ok := hf.(string)
				if !ok || !isValidRepoSlug(strings.TrimSpace(s)) {
					return nil, nil, validationErr("Family '%s' step '%s' invalid hf_repo '%v'", fid, sid, hf)
				}
			}

			if rawSet, exists := step["set"]; exists && rawSet != nil {
				setMap, ok := rawSet.(map[string]any)
				if !ok {
					return nil, nil, validationErr("Family '%s' step '%s' field 'set' must be a mapping", fid, sid)
				}
				for k := range setMap {
					if !validKeys[k] {
						return nil, nil, validationErr("Family '%s' step '%s' sets unknown knob '%s'", fid, sid, k)
					}
				}
			}

			if rawCh, exists := step["changes"]; exists && rawCh != nil {
				chMap, ok := rawCh.(map[string]any)
				if !ok {
					return nil, nil, validationErr("Family '%s' step '%s' field 'changes' must be a mapping", fid, sid)
				}
				for k, diff := range chMap {
					if !validKeys[k] {
						return nil, nil, validationErr("Family '%s' step '%s' changes unknown knob '%s'", fid, sid, k)
					}
					pair, ok := diff.([]any)
					if !ok || len(pair) != 2 {
						return nil, nil, validationErr("Family '%s' step '%s' change '%s' must be [before, after]", fid, sid, k)
					}
				}
			}

			if rawMet, exists := step["metrics"]; exists && rawMet != nil {
				metList, ok := rawMet.([]any)
				if !ok {
					return nil, nil, validationErr("Family '%s' step '%s' field 'metrics' must be a list", fid, sid)
				}
				for midx, rraw := range metList {
					row, ok := rraw.([]any)
					if !ok || len(row) != 3 {
						return nil, nil, validationErr("Family '%s' step '%s' metrics[%d] must be [name, before, after]", fid, sid, midx)
					}
				}
			}

			if rawRuns, exists := step["runs"]; exists && rawRuns != nil {
				rList, ok := rawRuns.([]any)
				if !ok {
					return nil, nil, validationErr("Family '%s' step '%s' field 'runs' must be a list of run IDs", fid, sid)
				}
				for _, rid := range rList {
					if s, ok := rid.(string); !ok || strings.TrimSpace(s) == "" {
						return nil, nil, validationErr("Family '%s' step '%s' runs entries must be non-empty strings", fid, sid)
					}
				}
			}
		}

		if rawBranches, exists := fam["branches"]; exists && rawBranches != nil {
			branches, ok := rawBranches.([]any)
			if !ok {
				return nil, nil, validationErr("Family '%s' field 'branches' must be a list", fid)
			}
			seenBranchIDs := map[string]bool{}
			for bidx, braw := range branches {
				br, ok := braw.(map[string]any)
				if !ok {
					return nil, nil, validationErr("Family '%s' branches[%d] must be a mapping", fid, bidx)
				}
				bid, ok := br["id"].(string)
				if !ok || strings.TrimSpace(bid) == "" {
					return nil, nil, validationErr("Family '%s' branches[%d] missing string 'id'", fid, bidx)
				}
				if seenBranchIDs[bid] {
					return nil, nil, validationErr("Family '%s' duplicate branch id '%s'", fid, bid)
				}
				seenBranchIDs[bid] = true

				bkey := asString(br["key"])
				if !validKeys[bkey] {
					return nil, nil, validationErr("Family '%s' branch '%s' references unknown knob '%s'", fid, bid, bkey)
				}
				if title, ok := br["title"].(string); !ok || strings.TrimSpace(title) == "" {
					return nil, nil, validationErr("Family '%s' branch '%s' missing string 'title'", fid, bid)
				}
				bst := asString(br["state"])
				if !validBranchStates[bst] {
					return nil, nil, validationErr("Family '%s' branch '%s' invalid state '%s'", fid, bid, bst)
				}
				if hf, exists := br["hf_repo"]; exists && hf != nil {
					s, ok := hf.(string)
					if !ok || !isValidRepoSlug(strings.TrimSpace(s)) {
						return nil, nil, validationErr("Family '%s' branch '%s' invalid hf_repo '%v'", fid, bid, hf)
					}
				}
				if parent, exists := br["parent"]; exists && parent != nil {
					if !seenStepIDs[asString(parent)] {
						return nil, nil, validationErr("Family '%s' branch '%s' references unknown parent step '%v'", fid, bid, parent)
					}
				}
				if rawMet, exists := br["metrics"]; exists && rawMet != nil {
					metList, ok := rawMet.([]any)
					if !ok {
						return nil, nil, validationErr("Family '%s' branch '%s' field 'metrics' must be a list", fid, bid)
					}
					for midx, rraw := range metList {
						row, ok := rraw.([]any)
						if !ok || len(row) != 3 {
							return nil, nil, validationErr("Family '%s' branch '%s' metrics[%d] must be [name, before, after]", fid, bid, midx)
						}
					}
				}

				if rawRuns, exists := br["runs"]; exists && rawRuns != nil {
					rList, ok := rawRuns.([]any)
					if !ok {
						return nil, nil, validationErr("Family '%s' branch '%s' field 'runs' must be a list of run IDs", fid, bid)
					}
					for _, rid := range rList {
						if s, ok := rid.(string); !ok || strings.TrimSpace(s) == "" {
							return nil, nil, validationErr("Family '%s' branch '%s' runs entries must be non-empty strings", fid, bid)
						}
					}
				}
			}
		}
	}

	return groups, validKeys, nil
}

func loadSnapshotProvenance(configDir, repoRoot string) map[string]any {
	for _, cand := range []string{filepath.Join(configDir, "snapshot.json"), filepath.Join(repoRoot, "snapshot.json")} {
		data, err := os.ReadFile(cand)
		if err != nil {
			continue
		}
		var parsed map[string]any
		if err := json.Unmarshal(data, &parsed); err == nil && parsed != nil {
			out := map[string]any{
				"commit": parsed["commit"],
				"date":   parsed["date"],
				"dirty":  asBool(parsed["dirty"]),
			}
			if asBool(parsed["demo"]) {
				out["demo"] = true
			}
			return out
		}
	}

	if _, err := os.Stat(filepath.Join(repoRoot, ".git")); err == nil {
		sha := runGitShort(repoRoot, "rev-parse", "--short", "HEAD")
		cdate := runGitShort(repoRoot, "show", "-s", "--format=%cs", "HEAD")
		dirtyOut := runGitShort(repoRoot, "status", "--porcelain")
		if sha != "" || cdate != "" {
			var commitVal, dateVal any
			if sha != "" {
				commitVal = sha
			}
			if cdate != "" {
				dateVal = cdate
			}
			return map[string]any{
				"commit": commitVal,
				"date":   dateVal,
				"dirty":  dirtyOut != "",
			}
		}
	}
	return map[string]any{}
}

func runGitShort(dir string, args ...string) string {
	fullArgs := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", fullArgs...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func hasMetric(metrics [][]string, needle string) bool {
	low := strings.ToLower(needle)
	for _, row := range metrics {
		if len(row) > 0 && strings.Contains(strings.ToLower(row[0]), low) {
			return true
		}
	}
	return false
}

func formatWall(wallS float64) string {
	return fmt.Sprintf("%.1f s", wallS)
}

func extractWallS(metrics [][]string, wb *WorkbenchAgg) *float64 {
	if wb != nil {
		return floatPtr(wb.TotalWallS)
	}
	for _, row := range metrics {
		if len(row) >= 3 && strings.Contains(strings.ToLower(row[0]), "benchmark") {
			if m := wallExtractRe.FindStringSubmatch(row[2]); len(m) == 2 {
				if v, err := strconv.ParseFloat(m[1], 64); err == nil {
					return floatPtr(round1(v))
				}
			}
		}
	}
	return nil
}

func inferSubsystems(keys []string, groups []GroupSpec) []string {
	keySet := map[string]bool{}
	for _, k := range keys {
		keySet[k] = true
	}
	out := []string{}
	for _, g := range groups {
		for _, pair := range g.Knobs {
			if keySet[pair[0]] {
				out = append(out, g.Title)
				break
			}
		}
	}
	return out
}

// pickBaselineRun returns the most recent run with the same comparison key, or else the most recent run
// of the same suite, so the page can say why the two don't compare.
func pickBaselineRun(candidates []RunRecord, rec *RunRecord) *RunRecord {
	var sameSuite *RunRecord
	for i := len(candidates) - 1; i >= 0; i-- {
		c := &candidates[i]
		if c.RunID == rec.RunID {
			continue
		}
		if c.ComparisonKey == rec.ComparisonKey {
			return c
		}
		if sameSuite == nil && strings.EqualFold(c.Suite, rec.Suite) {
			sameSuite = c
		}
	}
	return sameSuite
}

func resolveNodeRuns(
	runIDs []string,
	explicitBaseline *string,
	candidateBaselines []RunRecord,
	runsMap map[string]RunRecord,
) []CompiledRunResult {
	out := make([]CompiledRunResult, 0, len(runIDs))
	for _, rid := range runIDs {
		rec, ok := runsMap[rid]
		if !ok {
			continue
		}
		var baseRec *RunRecord
		if explicitBaseline != nil && *explicitBaseline != "" {
			if b, bok := runsMap[*explicitBaseline]; bok {
				baseRec = &b
			}
		} else {
			baseRec = pickBaselineRun(candidateBaselines, &rec)
		}

		res := CompiledRunResult{
			RunID:         rec.RunID,
			Suite:         rec.Suite,
			SuiteLabel:    rec.SuiteLabel,
			SuiteVersion:  rec.SuiteVersion,
			Task:          rec.Task,
			Source:        rec.Source,
			Status:        rec.Status,
			ComparisonKey: rec.ComparisonKey,
			RunComparison: RunComparison{MismatchReasons: []string{}, Deltas: []RunMetricDelta{}},
			Metrics:       rec.Metrics,
			PerTask:       rec.PerTask,
		}
		if baseRec != nil {
			res.RunComparison = compareWith(baseRec, &rec)
		}
		out = append(out, res)
	}
	return out
}

// compareWithLive adds a second comparison, against the live step's runs, for the "vs live" view.
func compareWithLive(results []CompiledRunResult, liveRuns []RunRecord, runsMap map[string]RunRecord) {
	for i := range results {
		rec, ok := runsMap[results[i].RunID]
		if !ok {
			continue
		}
		if base := pickBaselineRun(liveRuns, &rec); base != nil {
			cmp := compareWith(base, &rec)
			cmp.BaselinePerTask = nil // the page already has the live run's receipt
			results[i].VsLive = &cmp
		}
	}
}

func compileFamily(
	fam map[string]any,
	wbAgg map[string]WorkbenchAgg,
	routerByID map[string]map[string]string,
	groups []GroupSpec,
	defaultTier string,
	hfMap map[string][]HFLineageNode,
	runsMap map[string]RunRecord,
) CompiledFamily {
	naList := toStringSlice(fam["na"])
	naSet := map[string]bool{}
	for _, k := range naList {
		naSet[k] = true
	}

	current := map[string]string{}
	if baseCfg, ok := fam["base_config"].(map[string]any); ok {
		for k, v := range baseCfg {
			current[k] = asString(v)
		}
	}

	var curHFRepo *string
	if s := strings.TrimSpace(asString(fam["hf_repo"])); s != "" {
		curHFRepo = strPtr(s)
	}

	rawSteps, _ := fam["steps"].([]any)
	compiledSteps := make([]CompiledStep, 0, len(rawSteps))
	var prevWB *WorkbenchAgg
	stepWBByID := map[string]WorkbenchAgg{}
	stepRunsByID := map[string][]RunRecord{}
	var priorStepRuns []RunRecord
	familyBenchmarks := []BenchmarkEntry{}

	famID := asString(fam["id"])
	famName := asString(fam["name"])

	for idx, sraw := range rawSteps {
		step := sraw.(map[string]any)
		sid := asString(step["id"])
		stitle := asString(step["title"])
		sstate := "sup"
		if rawSt := asString(step["state"]); rawSt != "" {
			sstate = rawSt
		}
		if s := strings.TrimSpace(asString(step["hf_repo"])); s != "" {
			curHFRepo = strPtr(s)
		}
		stepHFLineage := []HFLineageNode{}
		if curHFRepo != nil {
			if chain, ok := hfMap[*curHFRepo]; ok {
				stepHFLineage = chain
			}
		}

		changes := map[string][]string{}
		if chMap, ok := step["changes"].(map[string]any); ok {
			for k, rawPair := range chMap {
				pair := rawPair.([]any)
				oldV, newV := asString(pair[0]), asString(pair[1])
				changes[k] = []string{oldV, newV}
				current[k] = newV
			}
		}
		if setMap, ok := step["set"].(map[string]any); ok {
			for k, rawNew := range setMap {
				newV := asString(rawNew)
				oldV, existed := current[k]
				if !existed {
					oldV = "-"
				}
				if idx > 0 && oldV != newV {
					changes[k] = []string{oldV, newV}
				} else if idx == 0 && existed && oldV != newV {
					changes[k] = []string{oldV, newV}
				}
				current[k] = newV
			}
		}

		metrics := toStringMatrix(step["metrics"])
		var wbIDPtr *string
		var wbPtr *WorkbenchAgg
		if wbID := asString(step["workbench_id"]); wbID != "" {
			wbIDPtr = strPtr(wbID)
			if wb, ok := wbAgg[wbID]; ok {
				wbCopy := wb
				wbPtr = &wbCopy
				stepWBByID[sid] = wbCopy
				prevWall, prevPass, prevTPS := "-", "-", "-"
				if prevWB != nil {
					prevWall = formatWall(prevWB.TotalWallS)
					prevPass = prevWB.ScenariosPassed
					if prevWB.AvgTokS != nil {
						prevTPS = fmt.Sprintf("%g tok/s", *prevWB.AvgTokS)
					}
				}
				if !hasMetric(metrics, "benchmark") {
					metrics = append([][]string{{"Benchmark time", prevWall, formatWall(wbCopy.TotalWallS)}}, metrics...)
				}
				if !hasMetric(metrics, "pass rate") {
					metrics = append(metrics, []string{"Pass rate", prevPass, fmt.Sprintf("%s (%d FPs)", wbCopy.ScenariosPassed, wbCopy.FalsePositives)})
				}
				if wbCopy.AvgTokS != nil && !hasMetric(metrics, "decode") {
					metrics = append(metrics, []string{"Avg decode", prevTPS, fmt.Sprintf("%g tok/s", *wbCopy.AvgTokS)})
				}
				prevWB = &wbCopy
			}
		}

		evidence := extractEvidence(step["evidence"])
		var chKeys []string
		for k := range changes {
			chKeys = append(chKeys, k)
		}
		subsystems := inferSubsystems(chKeys, groups)
		if len(subsystems) == 0 {
			subsystems = []string{"Model & weights"}
		}

		wallS := extractWallS(metrics, wbPtr)
		if wallS != nil {
			entry := BenchmarkEntry{
				FamilyID:   famID,
				FamilyName: famName,
				ID:         sid,
				Kind:       "step",
				Title:      stitle,
				State:      sstate,
				WallS:      *wallS,
			}
			if wbPtr != nil {
				entry.AvgTokS = wbPtr.AvgTokS
				entry.PassRate = strPtr(wbPtr.ScenariosPassed)
				entry.FalsePositives = intPtr(wbPtr.FalsePositives)
			}
			familyBenchmarks = append(familyBenchmarks, entry)
		}

		effCopy := map[string]string{}
		for k, v := range current {
			effCopy[k] = v
		}

		var stepHFRepoCopy *string
		if curHFRepo != nil {
			stepHFRepoCopy = strPtr(*curHFRepo)
		}

		stepRunIDs := toStringSlice(step["runs"])
		stepRunResults := resolveNodeRuns(stepRunIDs, optionalStringPtr(step["baseline_run_id"]), priorStepRuns, runsMap)
		for _, rid := range stepRunIDs {
			if rec, ok := runsMap[rid]; ok {
				stepRunsByID[sid] = append(stepRunsByID[sid], rec)
				priorStepRuns = append(priorStepRuns, rec)
			}
		}

		compiledSteps = append(compiledSteps, CompiledStep{
			ID:              sid,
			Title:           stitle,
			State:           sstate,
			Date:            optionalStringPtr(step["date"]),
			HFRepo:          stepHFRepoCopy,
			HFLineage:       stepHFLineage,
			Subsystems:      subsystems,
			Changes:         changes,
			EffectiveConfig: effCopy,
			Metrics:         metrics,
			RunIDs:          stepRunIDs,
			RunResults:      stepRunResults,
			WallS:           wallS,
			KeptReason:      optionalStringPtr(step["kept_reason"]),
			Why:             asString(step["why"]),
			Evidence:        evidence,
			ThreadURL:       optionalStringPtr(step["thread_url"]),
			WorkbenchID:     wbIDPtr,
		})
	}

	liveStep := compiledSteps[len(compiledSteps)-1]
	for i := len(compiledSteps) - 1; i >= 0; i-- {
		if compiledSteps[i].State == "live" {
			liveStep = compiledSteps[i]
			break
		}
	}
	var liveWB *WorkbenchAgg
	if wb, ok := stepWBByID[liveStep.ID]; ok {
		wbCopy := wb
		liveWB = &wbCopy
	}

	rawBranches, _ := fam["branches"].([]any)
	compiledBranches := make([]CompiledBranch, 0, len(rawBranches))
	for _, braw := range rawBranches {
		br := braw.(map[string]any)
		bid := asString(br["id"])
		bkey := asString(br["key"])
		btitle := asString(br["title"])
		bstate := asString(br["state"])
		parentPtr := optionalStringPtr(br["parent"])

		metrics := toStringMatrix(br["metrics"])
		var wbIDPtr *string
		var wbPtr *WorkbenchAgg
		if wbID := asString(br["workbench_id"]); wbID != "" {
			wbIDPtr = strPtr(wbID)
			if wb, ok := wbAgg[wbID]; ok {
				wbCopy := wb
				wbPtr = &wbCopy
				refWB := liveWB
				if parentPtr != nil {
					if pwb, ok := stepWBByID[*parentPtr]; ok {
						pCopy := pwb
						refWB = &pCopy
					}
				}
				refWall, refPass, refTPS := "-", "-", "-"
				if refWB != nil {
					refWall = formatWall(refWB.TotalWallS)
					refPass = refWB.ScenariosPassed
					if refWB.AvgTokS != nil {
						refTPS = fmt.Sprintf("%g tok/s", *refWB.AvgTokS)
					}
				}
				if !hasMetric(metrics, "benchmark") {
					metrics = append([][]string{{"Benchmark time", refWall, formatWall(wbCopy.TotalWallS)}}, metrics...)
				}
				if !hasMetric(metrics, "pass rate") {
					metrics = append(metrics, []string{"Pass rate", refPass, fmt.Sprintf("%s (%d FPs)", wbCopy.ScenariosPassed, wbCopy.FalsePositives)})
				}
				if wbCopy.AvgTokS != nil && !hasMetric(metrics, "decode") {
					metrics = append(metrics, []string{"Avg decode", refTPS, fmt.Sprintf("%g tok/s", *wbCopy.AvgTokS)})
				}
			}
		}

		oldVal := ""
		if br["old"] != nil {
			oldVal = asString(br["old"])
		} else {
			foundParent := false
			if parentPtr != nil {
				for _, s := range compiledSteps {
					if s.ID == *parentPtr {
						if v, ok := s.EffectiveConfig[bkey]; ok {
							oldVal = v
						} else {
							oldVal = "-"
						}
						foundParent = true
						break
					}
				}
			}
			if !foundParent {
				if v, ok := current[bkey]; ok {
					oldVal = v
				} else {
					oldVal = "-"
				}
			}
		}
		newVal := "-"
		if br["new"] != nil {
			newVal = asString(br["new"])
		}

		evidence := extractEvidence(br["evidence"])
		var brHFRepo *string
		if s := strings.TrimSpace(asString(br["hf_repo"])); s != "" {
			brHFRepo = strPtr(s)
		} else {
			for _, ev := range evidence {
				if m := hfURLRe.FindStringSubmatch(strings.TrimSpace(ev.URL)); len(m) == 2 {
					brHFRepo = strPtr(m[1])
					break
				}
			}
		}
		brHFLineage := []HFLineageNode{}
		if brHFRepo != nil {
			if chain, ok := hfMap[*brHFRepo]; ok {
				brHFLineage = chain
			}
		}

		bSubsystems := inferSubsystems([]string{bkey}, groups)
		bWallS := extractWallS(metrics, wbPtr)
		if bWallS != nil {
			entry := BenchmarkEntry{
				FamilyID:   famID,
				FamilyName: famName,
				ID:         bid,
				Kind:       "branch",
				Title:      btitle,
				State:      bstate,
				WallS:      *bWallS,
			}
			if wbPtr != nil {
				entry.AvgTokS = wbPtr.AvgTokS
				entry.PassRate = strPtr(wbPtr.ScenariosPassed)
				entry.FalsePositives = intPtr(wbPtr.FalsePositives)
			}
			familyBenchmarks = append(familyBenchmarks, entry)
		}

		brRunIDs := toStringSlice(br["runs"])
		var brBaselinePool []RunRecord
		if parentPtr != nil {
			brBaselinePool = append(brBaselinePool, stepRunsByID[*parentPtr]...)
		}
		if len(brBaselinePool) == 0 {
			brBaselinePool = append(brBaselinePool, stepRunsByID[liveStep.ID]...)
		}
		if len(brBaselinePool) == 0 {
			brBaselinePool = priorStepRuns
		}
		brRunResults := resolveNodeRuns(brRunIDs, optionalStringPtr(br["baseline_run_id"]), brBaselinePool, runsMap)

		compiledBranches = append(compiledBranches, CompiledBranch{
			ID:          bid,
			Key:         bkey,
			Subsystems:  bSubsystems,
			Title:       btitle,
			State:       bstate,
			IdeaStage:   optionalStringPtr(br["idea_stage"]),
			Stage:       optionalStringPtr(br["stage"]),
			Block:       optionalStringPtr(br["block"]),
			Parent:      parentPtr,
			Date:        optionalStringPtr(br["date"]),
			HFRepo:      brHFRepo,
			HFLineage:   brHFLineage,
			Old:         oldVal,
			New:         newVal,
			Metrics:     metrics,
			RunIDs:      brRunIDs,
			RunResults:  brRunResults,
			WallS:       bWallS,
			Why:         asString(br["why"]),
			Evidence:    evidence,
			ThreadURL:   optionalStringPtr(br["thread_url"]),
			WorkbenchID: wbIDPtr,
		})
	}

	if liveStep.State == "live" {
		liveRuns := stepRunsByID[liveStep.ID]
		for i := range compiledSteps {
			if compiledSteps[i].ID != liveStep.ID {
				compareWithLive(compiledSteps[i].RunResults, liveRuns, runsMap)
			}
		}
		for i := range compiledBranches {
			compareWithLive(compiledBranches[i].RunResults, liveRuns, runsMap)
		}
	}

	hero := ""
	if fam["hero"] != nil {
		hero = asString(fam["hero"])
	}
	unit := "s"
	if fam["unit"] != nil {
		unit = asString(fam["unit"])
	}
	delta := ""
	hasDelta := fam["delta"] != nil
	if hasDelta {
		delta = asString(fam["delta"])
	}

	if (hero == "" || hero == "auto") && liveWB != nil {
		hero = fmt.Sprintf("%.1f", liveWB.TotalWallS)
		unit = "s"
		if !hasDelta {
			var priorWBs []WorkbenchAgg
			for _, s := range compiledSteps {
				if s.ID != liveStep.ID {
					if wb, ok := stepWBByID[s.ID]; ok {
						priorWBs = append(priorWBs, wb)
					}
				}
			}
			if len(priorWBs) > 0 {
				pWall := priorWBs[len(priorWBs)-1].TotalWallS
				if pWall > 0 {
					pct := ((liveWB.TotalWallS - pWall) / pWall) * 100.0
					delta = fmt.Sprintf("%+.1f%% vs parent · %.1f s → %.1f s", pct, pWall, liveWB.TotalWallS)
				}
			}
			if delta == "" {
				delta = fmt.Sprintf("Workbench %s pass · %d FPs", liveWB.ScenariosPassed, liveWB.FalsePositives)
			}
		}
	}
	if hero == "" {
		hero = "-"
	}
	if hero == "-" || hero == "\u2014" {
		hero = "-"
		unit = ""
	}

	stats := toPairs(fam["stats"])
	if liveWB != nil {
		statKeys := map[string]bool{}
		for _, r := range stats {
			statKeys[strings.ToLower(r[0])] = true
		}
		if !statKeys["pass rate"] {
			stats = append(stats, []string{"Pass rate", fmt.Sprintf("%s (%d FPs)", liveWB.ScenariosPassed, liveWB.FalsePositives)})
		}
		if !statKeys["throughput"] && liveWB.AvgTokS != nil {
			stats = append(stats, []string{"Throughput", fmt.Sprintf("%g tok/s avg", *liveWB.AvgTokS)})
		}
		if !statKeys["cache hit rate"] && liveWB.AvgCachePct != nil {
			stats = append(stats, []string{"Cache hit rate", fmt.Sprintf("%g%%", *liveWB.AvgCachePct)})
		}
	}

	recent := toPairs(fam["recent"])
	modelIDPtr := optionalStringPtr(fam["model_id"])
	modelIDStr := ""
	if modelIDPtr != nil {
		modelIDStr = *modelIDPtr
	}
	drifts := DetectRouterDrift(modelIDStr, current, naSet, routerByID)

	tier := defaultTier
	if t := asString(fam["tier"]); t != "" {
		tier = t
	}

	var famHFRepo *string
	if s := strings.TrimSpace(asString(fam["hf_repo"])); s != "" {
		famHFRepo = strPtr(s)
	} else {
		famHFRepo = liveStep.HFRepo
	}
	famHFLineage := []HFLineageNode{}
	if famHFRepo != nil {
		if chain, ok := hfMap[*famHFRepo]; ok {
			famHFLineage = chain
		}
	}

	if len(famHFLineage) >= 2 {
		if baseVal := current["base"]; baseVal != "" {
			rootParts := strings.Split(famHFLineage[0].RepoID, "/")
			leafParts := strings.Split(famHFLineage[len(famHFLineage)-1].RepoID, "/")
			rootSlug := strings.ToLower(rootParts[len(rootParts)-1])
			leafSlug := strings.ToLower(leafParts[len(leafParts)-1])
			baseNorm := strings.ToLower(baseVal)
			leafRel := famHFLineage[len(famHFLineage)-1].Relation
			if strings.Contains(baseNorm, rootSlug) && !strings.Contains(baseNorm, leafSlug) &&
				leafRel != "quantized" && leafRel != "adapter" {
				drifts = append(drifts, fmt.Sprintf(
					"HF lineage mismatch: live hf_repo is %s (derived from %s), but base='%s'",
					famHFLineage[len(famHFLineage)-1].RepoID, famHFLineage[0].RepoID, baseVal,
				))
			}
		}
	}

	shortName := asString(fam["short_name"])
	if shortName == "" {
		shortName = famName
	}
	hostRole := asString(fam["host_role"])
	if hostRole == "" {
		hostRole = "workstation"
	}
	desc := asString(fam["desc"])
	summary := asString(fam["summary"])
	if summary == "" {
		summary = desc
	}
	ovKeys := toStringSlice(fam["overview_keys"])
	if len(ovKeys) == 0 {
		ovKeys = []string{"base", "quant", "build", "context", "draft"}
	}

	return CompiledFamily{
		ID:           famID,
		Name:         famName,
		ShortName:    shortName,
		HostRole:     hostRole,
		Tier:         tier,
		Desc:         desc,
		Summary:      summary,
		ModelID:      modelIDPtr,
		HFRepo:       famHFRepo,
		HFLineage:    famHFLineage,
		Values:       current,
		NA:           naList,
		OverviewKeys: ovKeys,
		Hero:         hero,
		Unit:         unit,
		Delta:        delta,
		Stats:        stats,
		Recent:       recent,
		Benchmarks:   familyBenchmarks,
		ConfigDrift:  drifts,
		Steps:        compiledSteps,
		Branches:     compiledBranches,
	}
}

// BuildTreeJSON compiles tuneables.yaml + lineage.yaml into the /api/tree.json payload.
func BuildTreeJSON(
	repoRoot, configDir string,
	tuneables, lineage map[string]any,
	hfMap map[string][]HFLineageNode,
) (*TreePayload, error) {
	groups, _, err := ValidateLineage(lineage)
	if err != nil {
		return nil, err
	}

	rig, _ := tuneables["rig"].(map[string]any)
	if rig == nil {
		rig = map[string]any{}
	}
	ws, _ := rig["workstation"].(map[string]any)
	lap, _ := rig["laptop"].(map[string]any)
	wbRel := asString(ws["workbench_results"])
	if wbRel == "" {
		wbRel = asString(lap["workbench_results"])
	}
	routerRel := asString(ws["router_config"])
	if routerRel == "" {
		routerRel = asString(lap["router_config"])
	}

	wbAgg := map[string]WorkbenchAgg{}
	if wbPath := resolveRigPath(repoRoot, wbRel); wbPath != "" {
		wbAgg = LoadWorkbenchAggregates(wbPath)
	}
	routerByID := map[string]map[string]string{}
	routerErr := ""
	if routerPath := resolveRigPath(repoRoot, routerRel); routerPath != "" {
		if _, statErr := os.Stat(routerPath); statErr != nil {
			routerErr = fmt.Sprintf("router_config '%s' not readable (%v)", routerRel, statErr)
		} else {
			routerByID, _ = ParseRouterConfig(routerPath)
			if len(routerByID) == 0 {
				routerErr = fmt.Sprintf("router_config '%s' has no [model] sections", routerRel)
			}
		}
	}
	snapshot := loadSnapshotProvenance(configDir, repoRoot)

	if hfMap == nil {
		hfMap = map[string][]HFLineageNode{}
	}

	runsMap, err := LoadRunsDir(filepath.Join(configDir, "runs"))
	if err != nil {
		return nil, validationErr("loading runs/: %v", err)
	}
	// Verify every run_id and baseline_run_id referenced in lineage.yaml exists in runs/
	rawFams := lineage["families"].([]any)
	for _, fraw := range rawFams {
		f := fraw.(map[string]any)
		fid := asString(f["id"])
		for _, sraw := range f["steps"].([]any) {
			s := sraw.(map[string]any)
			sid := asString(s["id"])
			for _, rid := range toStringSlice(s["runs"]) {
				if _, ok := runsMap[rid]; !ok {
					return nil, validationErr("Family '%s' step '%s' references unknown run_id '%s'", fid, sid, rid)
				}
			}
			if b := asString(s["baseline_run_id"]); b != "" {
				if _, ok := runsMap[b]; !ok {
					return nil, validationErr("Family '%s' step '%s' references unknown baseline_run_id '%s'", fid, sid, b)
				}
			}
		}
		if rawBranches, ok := f["branches"].([]any); ok {
			for _, braw := range rawBranches {
				br := braw.(map[string]any)
				bid := asString(br["id"])
				for _, rid := range toStringSlice(br["runs"]) {
					if _, ok := runsMap[rid]; !ok {
						return nil, validationErr("Family '%s' branch '%s' references unknown run_id '%s'", fid, bid, rid)
					}
				}
				if b := asString(br["baseline_run_id"]); b != "" {
					if _, ok := runsMap[b]; !ok {
						return nil, validationErr("Family '%s' branch '%s' references unknown baseline_run_id '%s'", fid, bid, b)
					}
				}
			}
		}
	}

	families := make([]CompiledFamily, 0, len(rawFams))
	wsSeen := 0
	for _, fraw := range rawFams {
		f := fraw.(map[string]any)
		role := asString(f["host_role"])
		if role == "" {
			role = "workstation"
		}
		defaultTier := "active"
		if role != "laptop" {
			if wsSeen >= 2 {
				defaultTier = "standby"
			}
			wsSeen++
		}
		cf := compileFamily(f, wbAgg, routerByID, groups, defaultTier, hfMap, runsMap)
		if routerErr != "" && cf.ModelID != nil && *cf.ModelID != "" {
			cf.ConfigDrift = append([]string{routerErr}, cf.ConfigDrift...)
		}
		families = append(families, cf)
	}

	allBenchmarks := []BenchmarkEntry{}
	for _, f := range families {
		allBenchmarks = append(allBenchmarks, f.Benchmarks...)
	}
	sort.SliceStable(allBenchmarks, func(i, j int) bool {
		return allBenchmarks[i].WallS < allBenchmarks[j].WallS
	})

	routerModels := make([]string, 0, len(routerByID))
	for k := range routerByID {
		routerModels = append(routerModels, k)
	}
	sort.Strings(routerModels)

	liveCount, activeCount, queuedCount, prunedCount, settledCount, driftCount := 0, 0, 0, 0, 0, 0
	for _, f := range families {
		for _, s := range f.Steps {
			if s.State == "live" {
				liveCount++
				break
			}
		}
		if f.Tier == "active" {
			activeCount++
		}
		for _, b := range f.Branches {
			switch b.State {
			case "queued":
				queuedCount++
			case "pruned":
				prunedCount++
			case "settled":
				settledCount++
			}
		}
		driftCount += len(f.ConfigDrift)
	}

	scorecard, _ := lineage["scorecard"].(map[string]any)
	if scorecard == nil {
		scorecard = map[string]any{}
	}

	return &TreePayload{
		SchemaVersion: SchemaVersion,
		Version:       buildVersionTag(),
		GeneratedAt:   isoNow(),
		Snapshot:      snapshot,
		Footnote:      asString(lineage["footnote"]),
		Rig:           rig,
		RouterModels:  routerModels,
		Counts: TreeCounts{
			Families:     len(families),
			Active:       activeCount,
			Live:         liveCount,
			Queued:       queuedCount,
			Pruned:       prunedCount,
			Settled:      settledCount,
			ConfigDrifts: driftCount,
		},
		Scorecard:  scorecard,
		Groups:     groups,
		Suites:     DefaultSuites(),
		Runs:       runsMap,
		Benchmarks: allBenchmarks,
		Families:   families,
	}, nil
}

// BuildVersion is injected by cmd/azimuth from ldflags or Go module build info.
var BuildVersion = "dev"

func buildVersionTag() string {
	v := strings.TrimSpace(BuildVersion)
	if v == "" || v == "dev" || v == "(devel)" {
		return ""
	}
	return v
}

// --- small typed conversion helpers ---

func round1(v float64) float64 {
	return math.RoundToEven(v*10) / 10
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func optionalStringPtr(v any) *string {
	if v == nil {
		return nil
	}
	s := asString(v)
	if s == "" {
		return nil
	}
	return strPtr(s)
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	default:
		return 0, false
	}
}

func asIntDefault(v any, def int) int {
	if n, ok := asInt(v); ok {
		return n
	}
	return def
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func asFloatDefault(v any, def float64) float64 {
	if f, ok := asFloat(v); ok {
		return f
	}
	return def
}

func asBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int:
		return x != 0
	case float64:
		return x != 0
	case string:
		b, _ := normBool(x)
		return b
	default:
		return false
	}
}

func toStringSlice(v any) []string {
	out := []string{}
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, item := range arr {
		out = append(out, asString(item))
	}
	return out
}

func toStringMatrix(v any) [][]string {
	out := [][]string{}
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, rraw := range arr {
		row, ok := rraw.([]any)
		if !ok {
			continue
		}
		cells := make([]string, 0, len(row))
		for _, c := range row {
			cells = append(cells, asString(c))
		}
		out = append(out, cells)
	}
	return out
}

func toPairs(v any) [][]string {
	out := [][]string{}
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, rraw := range arr {
		row, ok := rraw.([]any)
		if !ok || len(row) != 2 {
			continue
		}
		out = append(out, []string{asString(row[0]), asString(row[1])})
	}
	return out
}

func extractEvidence(v any) []EvidenceLink {
	out := []EvidenceLink{}
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, raw := range arr {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		u := asString(m["url"])
		if u == "" {
			continue
		}
		out = append(out, EvidenceLink{URL: u, Note: asString(m["note"])})
	}
	return out
}
