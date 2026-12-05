package azimuth

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var engineBinaries = []string{
	"ninfer-serve",
	"llama-server",
	"tensorfold-native",
	"tensorfold",
	"vllm",
	"ollama",
	"mlx_lm.server",
	"mlx-serve",
	"omlx",
	"sushi",
	"lms",
	"exllamav2",
	"tabby",
}

type GPUInfo struct {
	Vendor     string `json:"vendor"`
	Index      int    `json:"index"`
	Name       string `json:"name"`
	VRAMGiB    *int   `json:"vram_gib"`
	ComputeCap string `json:"compute_cap"`
	CUDAArch   string `json:"cuda_arch,omitempty"`
}

type AppleSiliconInfo struct {
	Vendor           string `json:"vendor"`
	Chip             string `json:"chip"`
	UnifiedMemoryGiB *int   `json:"unified_memory_gib"`
}

type EnvironmentInfo struct {
	Hostname        string            `json:"hostname"`
	OS              string            `json:"os"`
	Arch            string            `json:"arch"`
	RAMGiB          *int              `json:"ram_gib"`
	GPUs            []GPUInfo         `json:"gpus"`
	PrimaryGPU      *GPUInfo          `json:"primary_gpu"`
	AppleSilicon    *AppleSiliconInfo `json:"apple_silicon"`
	DetectedEngines []string          `json:"detected_engines"`
}

func runText(name string, args ...string) string {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func detectHostname() string {
	if runtime.GOOS == "darwin" {
		if local := runText("scutil", "--get", "LocalHostName"); local != "" {
			return local
		}
	}
	if h, err := os.Hostname(); err == nil && h != "" {
		return strings.Split(h, ".")[0]
	}
	return "workstation"
}

func detectRAMGiB() *int {
	if runtime.GOOS == "darwin" {
		if out := runText("sysctl", "-n", "hw.memsize"); out != "" {
			if bytesVal, err := strconv.ParseInt(out, 10, 64); err == nil && bytesVal > 0 {
				g := int(math.Max(1, math.Round(float64(bytesVal)/float64(1<<30))))
				return &g
			}
		}
	}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "MemTotal:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if kib, err := strconv.ParseInt(fields[1], 10, 64); err == nil && kib > 0 {
						g := int(math.Max(1, math.Round(float64(kib)/float64(1<<20))))
						return &g
					}
				}
			}
		}
	}
	return nil
}

func detectNvidiaGPUs() []GPUInfo {
	out := runText("nvidia-smi", "--query-gpu=index,name,memory.total,compute_cap", "--format=csv,noheader,nounits")
	if out == "" {
		return []GPUInfo{}
	}
	gpus := []GPUInfo{}
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 4 {
			continue
		}
		idxStr := strings.TrimSpace(parts[0])
		name := strings.TrimSpace(parts[1])
		memStr := strings.TrimSpace(parts[2])
		cc := strings.TrimSpace(parts[3])
		idx, err := strconv.Atoi(idxStr)
		if err != nil {
			idx = len(gpus)
		}
		var vram *int
		if mib, err := strconv.ParseFloat(memStr, 64); err == nil {
			g := int(math.Max(1, math.Round(mib/1024.0)))
			vram = &g
		}
		cudaArch := ""
		if len(cc) > 0 && cc[0] >= '0' && cc[0] <= '9' {
			cudaArch = "sm" + strings.ReplaceAll(cc, ".", "")
		}
		gpus = append(gpus, GPUInfo{
			Vendor:     "nvidia",
			Index:      idx,
			Name:       name,
			VRAMGiB:    vram,
			ComputeCap: cc,
			CUDAArch:   cudaArch,
		})
	}
	return gpus
}

func detectAppleSilicon() *AppleSiliconInfo {
	if runtime.GOOS != "darwin" {
		return nil
	}
	chip := runText("sysctl", "-n", "machdep.cpu.brand_string")
	if chip == "" {
		chip = "Apple Silicon"
	}
	return &AppleSiliconInfo{
		Vendor:           "apple",
		Chip:             chip,
		UnifiedMemoryGiB: detectRAMGiB(),
	}
}

func detectEngines() []string {
	found := []string{}
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			found = append(found, name)
		}
	}

	for _, name := range engineBinaries {
		if _, err := exec.LookPath(name); err == nil {
			add(name)
		}
	}

	home, _ := os.UserHomeDir()
	extraDirs := []string{"/usr/local/bin", "/opt/homebrew/bin"}
	if home != "" {
		extraDirs = append(extraDirs, filepath.Join(home, ".local", "bin"))
	}
	for _, dir := range extraDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			ename := e.Name()
			for _, bin := range engineBinaries {
				if ename == bin || strings.HasPrefix(ename, bin+"-") {
					add(bin)
				}
			}
		}
	}

	if psOut := runText("ps", "-Ao", "comm="); psOut != "" {
		for _, line := range strings.Split(psOut, "\n") {
			proc := filepath.Base(strings.TrimSpace(line))
			if proc == "" {
				continue
			}
			for _, bin := range engineBinaries {
				if proc == bin || strings.HasPrefix(proc, bin+"-") {
					add(bin)
				}
			}
		}
	}
	return found
}

// DetectEnvironment inspects local GPU, Apple Silicon, RAM, hostname, and local LLM engines (read-only).
func DetectEnvironment() EnvironmentInfo {
	gpus := detectNvidiaGPUs()
	apple := detectAppleSilicon()
	ram := detectRAMGiB()
	engines := detectEngines()
	host := detectHostname()

	var primary *GPUInfo
	bestVRAM := -1
	for i := range gpus {
		v := 0
		if gpus[i].VRAMGiB != nil {
			v = *gpus[i].VRAMGiB
		}
		if v > bestVRAM {
			bestVRAM = v
			gCopy := gpus[i]
			primary = &gCopy
		}
	}

	osLabel := runtime.GOOS
	switch runtime.GOOS {
	case "darwin":
		osLabel = "Darwin"
	case "linux":
		osLabel = "Linux"
	}
	archLabel := runtime.GOARCH
	switch runtime.GOARCH {
	case "amd64":
		archLabel = "x86_64"
	}

	return EnvironmentInfo{
		Hostname:        host,
		OS:              osLabel,
		Arch:            archLabel,
		RAMGiB:          ram,
		GPUs:            gpus,
		PrimaryGPU:      primary,
		AppleSilicon:    apple,
		DetectedEngines: engines,
	}
}

func containsStr(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

// BuildStarterConfigs constructs starter tuneables.yaml, lineage.yaml, and AZIMUTH.md for a detected rig.
func BuildStarterConfigs(env EnvironmentInfo) (map[string]any, map[string]any, string) {
	today := time.Now().UTC().Format("2006-01-02")
	isMac := env.AppleSilicon != nil && env.PrimaryGPU == nil
	hostRole := "workstation"
	if isMac {
		hostRole = "laptop"
	}

	hostname := env.Hostname
	if hostname == "" {
		if isMac {
			hostname = "mac"
		} else {
			hostname = "workstation"
		}
	}
	ramGiB := 32
	if env.RAMGiB != nil && *env.RAMGiB > 0 {
		ramGiB = *env.RAMGiB
	}

	var rigBlock map[string]any
	gpuKnob := "CPU"
	switch {
	case env.PrimaryGPU != nil:
		vram := 16
		if env.PrimaryGPU.VRAMGiB != nil && *env.PrimaryGPU.VRAMGiB > 0 {
			vram = *env.PrimaryGPU.VRAMGiB
		}
		arch := env.PrimaryGPU.CUDAArch
		if arch == "" {
			arch = "cuda"
		}
		rigBlock = map[string]any{
			"workstation": map[string]any{
				"name":      hostname,
				"gpu":       env.PrimaryGPU.Name,
				"vram_gib":  vram,
				"cuda_arch": arch,
				"ram_gib":   ramGiB,
			},
		}
		gpuKnob = strings.ToUpper(arch)
	case env.AppleSilicon != nil:
		mem := 24
		if env.AppleSilicon.UnifiedMemoryGiB != nil && *env.AppleSilicon.UnifiedMemoryGiB > 0 {
			mem = *env.AppleSilicon.UnifiedMemoryGiB
		}
		rigBlock = map[string]any{
			"laptop": map[string]any{
				"name":               hostname,
				"chip":               env.AppleSilicon.Chip,
				"unified_memory_gib": mem,
			},
		}
		gpuKnob = env.AppleSilicon.Chip
	default:
		rigBlock = map[string]any{
			"workstation": map[string]any{
				"name":     hostname,
				"gpu":      "CPU / local accelerator",
				"vram_gib": 0,
				"ram_gib":  ramGiB,
			},
		}
	}

	engineName := "llama.cpp"
	if isMac {
		engineName = "mlx-serve"
	}
	if len(env.DetectedEngines) > 0 {
		engineName = env.DetectedEngines[0]
	}

	sources := map[string]any{
		"hf_orgs": []any{
			map[string]any{
				"id":               "hf_qwen",
				"author":           "Qwen",
				"why":              "Upstream Qwen base checkpoints",
				"quiet_after_days": 30,
				"limit":            10,
			},
		},
	}
	var ghReleases, ghTags []any
	if !isMac || containsStr(env.DetectedEngines, "llama-server") {
		ghReleases = append(ghReleases, map[string]any{
			"id":               "gh_llamacpp_releases",
			"repo":             "ggml-org/llama.cpp",
			"why":              "Upstream llama.cpp releases and quant/kernel updates",
			"quiet_after_days": 7,
			"limit":            5,
		})
	}
	if containsStr(env.DetectedEngines, "ninfer-serve") {
		ghTags = append(ghTags, map[string]any{
			"id":               "gh_ninfer_tags",
			"repo":             "iamwavecut/ninfer-all",
			"why":              "ninfer-all point tags",
			"quiet_after_days": 7,
			"limit":            15,
		})
	}
	if containsStr(env.DetectedEngines, "mlx_lm.server") || containsStr(env.DetectedEngines, "mlx-serve") || isMac {
		ghTags = append(ghTags, map[string]any{
			"id":               "gh_mlxlm_tags",
			"repo":             "ml-explore/mlx-lm",
			"why":              "Apple Silicon MLX inference runtime tags",
			"quiet_after_days": 30,
			"limit":            10,
		})
	}
	if containsStr(env.DetectedEngines, "vllm") {
		ghReleases = append(ghReleases, map[string]any{
			"id":               "gh_vllm_releases",
			"repo":             "vllm-project/vllm",
			"why":              "vLLM releases",
			"quiet_after_days": 14,
			"limit":            5,
		})
	}
	if len(ghReleases) > 0 {
		sources["github_releases"] = ghReleases
	}
	if len(ghTags) > 0 {
		sources["github_tags"] = ghTags
	}

	fmtKW := "gguf"
	if isMac {
		fmtKW = "mlx"
	}
	tuneables := map[string]any{
		"version":           1,
		"rig":               rigBlock,
		"priority_keywords": []any{"qwen", fmtKW, "speculative", "mtp", "min_p"},
		"sources":           sources,
	}

	var baseConfig map[string]any
	var naKnobs []any
	if isMac {
		baseConfig = map[string]any{
			"base":    "Replace with model name",
			"quant":   "4-bit MLX",
			"format":  "MLX / Metal",
			"build":   engineName,
			"gpu":     gpuKnob,
			"lora":    "none",
			"vector":  "none",
			"adapter": "none",
			"passes":  "1",
			"omega":   "off",
			"context": "65,536",
			"kv":      "fp8",
			"hostkv":  "0 MiB",
			"vision":  "off",
			"draft":   "none",
			"tokens":  "0",
			"temp":    "0.8",
			"topk":    "20",
			"topp":    "0.95",
			"minp":    "0.05",
			"reason":  "conclude",
		}
		naKnobs = []any{"residency", "cache", "adaptive", "ngram", "gdn"}
	} else {
		baseConfig = map[string]any{
			"base":      "Replace with model name",
			"quant":     "Q4_K_M",
			"format":    "GGUF",
			"build":     engineName,
			"gpu":       gpuKnob,
			"lora":      "none",
			"vector":    "none",
			"adapter":   "none",
			"passes":    "1",
			"omega":     "off",
			"context":   "65,536",
			"kv":        "q8_0",
			"hostkv":    "0 MiB",
			"vision":    "off",
			"residency": "vram",
			"cache":     "auto",
			"adaptive":  "off",
			"ngram":     "none",
			"draft":     "none",
			"tokens":    "0",
			"temp":      "0.8",
			"topk":      "20",
			"topp":      "0.95",
			"minp":      "0.05",
			"reason":    "conclude",
		}
	}

	family := map[string]any{
		"id":            "primary",
		"name":          "Primary Local Model",
		"short_name":    "Primary",
		"host_role":     hostRole,
		"tier":          "active",
		"desc":          "Replace with your active daily-driver model",
		"summary":       fmt.Sprintf("%s · %s", engineName, gpuKnob),
		"overview_keys": []any{"base", "quant", "build", "context", "temp"},
		"hero":          "—",
		"unit":          "s",
		"delta":         "Initial baseline captured by azimuth init",
		"base_config":   baseConfig,
		"steps": []any{
			map[string]any{
				"id":    "s1",
				"title": "Initial baseline",
				"state": "live",
				"date":  today,
				"why":   "Starter baseline generated by azimuth init. Replace base_config and add hf_repo: 'owner/repo' to enable automatic Hugging Face lineage.",
			},
		},
		"branches": []any{},
	}
	if len(naKnobs) > 0 {
		family["na"] = naKnobs
	}

	lineage := map[string]any{
		"version": 1,
		"scorecard": map[string]any{
			"started_on":        today,
			"pitches_made":      0,
			"pitches_accepted":  0,
			"shipped_live":      0,
			"pruned_after_test": 0,
		},
		"families": []any{family},
	}

	engList := "none detected"
	if len(env.DetectedEngines) > 0 {
		engList = strings.Join(env.DetectedEngines, ", ")
	}
	ramLabel := "unknown"
	if env.RAMGiB != nil {
		ramLabel = fmt.Sprintf("%d", *env.RAMGiB)
	}
	brief := fmt.Sprintf(`# Azimuth Research Brief

Everything is a hypothesis. Never assume an upstream release is faster or better on this machine until it is measured.

## Hardware Envelope
- Host: `+"`%s`"+` (%s / %s)
- Detected engines: `+"`%s`"+`
- System RAM: `+"`%s GiB`"+`

## Ground Rules
1. Only pitch upgrades that fit inside the hardware envelope declared in `+"`tuneables.yaml`"+`.
2. Record every kept change as a minimal `+"`set:`"+` delta in `+"`lineage.yaml`"+` — never invent benchmark numbers.
3. Keep rejected experiments (`+"`state: pruned`"+`) as receipts so dead ends are never re-tested blindly.
`, hostname, env.OS, env.Arch, engList, ramLabel)

	return tuneables, lineage, brief
}

// WriteStarterDir scaffolds tuneables.yaml, lineage.yaml, and AZIMUTH.md into outDir.
func WriteStarterDir(outDir string, env EnvironmentInfo, force bool) ([]string, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	tuneables, lineage, brief := BuildStarterConfigs(env)
	tBytes, err := yaml.Marshal(tuneables)
	if err != nil {
		return nil, err
	}
	lBytes, err := yaml.Marshal(lineage)
	if err != nil {
		return nil, err
	}

	files := []struct {
		path    string
		content []byte
	}{
		{filepath.Join(outDir, "tuneables.yaml"), tBytes},
		{filepath.Join(outDir, "lineage.yaml"), lBytes},
		{filepath.Join(outDir, "AZIMUTH.md"), []byte(brief)},
	}

	if !force {
		var existing []string
		for _, f := range files {
			if _, err := os.Stat(f.path); err == nil {
				existing = append(existing, f.path)
			}
		}
		if len(existing) > 0 {
			return nil, fmt.Errorf("refusing to overwrite existing files without --force: %s", strings.Join(existing, ", "))
		}
	}

	written := make([]string, 0, len(files))
	for _, f := range files {
		if err := os.WriteFile(f.path, f.content, 0o644); err != nil {
			return nil, err
		}
		written = append(written, f.path)
	}
	return written, nil
}
