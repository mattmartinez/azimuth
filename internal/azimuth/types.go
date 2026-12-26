package azimuth

import (
	"encoding/json"
	"fmt"
	"time"
)

const (
	SchemaVersion    = 1
	DefaultUserAgent = "azimuth/0.5 (+https://github.com/mattmartinez/azimuth)"
	HTTPTimeout      = 15 * time.Second
)

// GroupSpec represents [groupTitle, [[knobKey, knobLabel], ...]] in tree.json.
type GroupSpec struct {
	Title string
	Knobs [][2]string
}

// MarshalJSON serializes GroupSpec as the exact 2-element array expected by web/app.js:
// ["Group title", [["key", "Label"], ...]]
func (g GroupSpec) MarshalJSON() ([]byte, error) {
	raw := []any{g.Title, g.Knobs}
	return marshalCompact(raw)
}

// UnmarshalJSON parses the 2-element JSON array ["Group title", [["key", "Label"], ...]] back into GroupSpec.
func (g *GroupSpec) UnmarshalJSON(data []byte) error {
	var pair [2]json.RawMessage
	if err := json.Unmarshal(data, &pair); err != nil {
		return err
	}
	if err := json.Unmarshal(pair[0], &g.Title); err != nil {
		return err
	}
	return json.Unmarshal(pair[1], &g.Knobs)
}

func DefaultGroups() []GroupSpec {
	return []GroupSpec{
		{
			Title: "Model & weights",
			Knobs: [][2]string{
				{"base", "Base model"},
				{"quant", "Quant"},
				{"format", "Format"},
			},
		},
		{
			Title: "Engine",
			Knobs: [][2]string{
				{"build", "Build"},
				{"gpu", "GPU target"},
			},
		},
		{
			Title: "Adapters & loops",
			Knobs: [][2]string{
				{"lora", "LoRA"},
				{"vector", "Control vector"},
				{"adapter", "Loop adapter"},
				{"passes", "Loop passes"},
				{"omega", "LoopCD omega"},
			},
		},
		{
			Title: "Context & modalities",
			Knobs: [][2]string{
				{"context", "Max context"},
				{"kv", "KV dtype"},
				{"hostkv", "Host KV"},
				{"vision", "Vision"},
				{"gdn", "GDN state"},
			},
		},
		{
			Title: "Cache & offload",
			Knobs: [][2]string{
				{"residency", "Expert residency"},
				{"cache", "Expert cache"},
				{"adaptive", "Adaptive cache"},
				{"ngram", "N-gram table"},
			},
		},
		{
			Title: "Drafting",
			Knobs: [][2]string{
				{"draft", "Method"},
				{"tokens", "Draft tokens"},
			},
		},
		{
			Title: "Sampling",
			Knobs: [][2]string{
				{"temp", "Temperature"},
				{"topk", "Top-k"},
				{"topp", "Top-p"},
				{"minp", "Min-p"},
				{"reason", "Reasoning loop"},
			},
		},
	}
}

var (
	validStepStates   = map[string]bool{"live": true, "sup": true, "testing": true, "planned": true}
	validBranchStates = map[string]bool{"queued": true, "pruned": true, "testing": true, "settled": true}
	validHostRoles    = map[string]bool{"workstation": true, "laptop": true}
	validTiers        = map[string]bool{"active": true, "standby": true}
)

// ValidationError is returned when lineage.yaml fails structural or referential validation.
type ValidationError struct {
	Msg string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("ValidationError: %s", e.Msg)
}

func validationErr(format string, args ...any) error {
	return &ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// EvidenceLink represents a verified link attached to a step or branch.
type EvidenceLink struct {
	URL  string `json:"url"`
	Note string `json:"note"`
}

// HFQuantInfo stores extracted Hugging Face weight formats, quant schemes, and tags.
type HFQuantInfo struct {
	Formats     []string `json:"formats"`
	Schemes     []string `json:"schemes"`
	WeightFiles int      `json:"weight_files"`
	SampleFiles []string `json:"sample_files"`
	KeyTags     []string `json:"key_tags"`
}

// HFLineageNode represents one hop in a root->leaf Hugging Face provenance chain.
type HFLineageNode struct {
	RepoID   string      `json:"repo_id"`
	URL      string      `json:"url"`
	Relation string      `json:"relation"`
	License  *string     `json:"license"`
	Tags     []string    `json:"tags"`
	Quant    HFQuantInfo `json:"quant"`
	Summary  string      `json:"summary"`
}

// BenchmarkEntry is one row in tree.json's benchmarks leaderboard.
type BenchmarkEntry struct {
	FamilyID       string   `json:"family_id"`
	FamilyName     string   `json:"family_name"`
	ID             string   `json:"id"`
	Kind           string   `json:"kind"`
	Title          string   `json:"title"`
	State          string   `json:"state"`
	WallS          float64  `json:"wall_s"`
	AvgTokS        *float64 `json:"avg_tok_s"`
	PassRate       *string  `json:"pass_rate"`
	FalsePositives *int     `json:"false_positives"`
}

// CompiledStep is a resolved chronological revision in tree.json.
type CompiledStep struct {
	ID              string              `json:"id"`
	Title           string              `json:"title"`
	State           string              `json:"state"`
	Date            *string             `json:"date"`
	HFRepo          *string             `json:"hf_repo"`
	HFLineage       []HFLineageNode     `json:"hf_lineage"`
	Subsystems      []string            `json:"subsystems"`
	Changes         map[string][]string `json:"changes"`
	EffectiveConfig map[string]string   `json:"effective_config"`
	Metrics         [][]string          `json:"metrics"`
	RunIDs          []string            `json:"run_ids"`
	RunResults      []CompiledRunResult `json:"run_results"`
	WallS           *float64            `json:"wall_s"`
	KeptReason      *string             `json:"kept_reason,omitempty"`
	Why             string              `json:"why"`
	Evidence        []EvidenceLink      `json:"evidence"`
	ThreadURL       *string             `json:"thread_url"`
	WorkbenchID     *string             `json:"workbench_id"`
}

// CompiledBranch is an off-spine candidate, benchmarked test, settled reference, or pruned dead end in tree.json.
type CompiledBranch struct {
	ID          string              `json:"id"`
	Key         string              `json:"key"`
	Subsystems  []string            `json:"subsystems"`
	Title       string              `json:"title"`
	State       string              `json:"state"`
	IdeaStage   *string             `json:"idea_stage"`
	Stage       *string             `json:"stage"`
	Block       *string             `json:"block"`
	Parent      *string             `json:"parent"`
	Date        *string             `json:"date"`
	HFRepo      *string             `json:"hf_repo"`
	HFLineage   []HFLineageNode     `json:"hf_lineage"`
	Old         string              `json:"old"`
	New         string              `json:"new"`
	Metrics     [][]string          `json:"metrics"`
	RunIDs      []string            `json:"run_ids"`
	RunResults  []CompiledRunResult `json:"run_results"`
	WallS       *float64            `json:"wall_s"`
	Why         string              `json:"why"`
	Evidence    []EvidenceLink      `json:"evidence"`
	ThreadURL   *string             `json:"thread_url"`
	WorkbenchID *string             `json:"workbench_id"`
}

// CompiledFamily is one model family in tree.json.
type CompiledFamily struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	ShortName    string            `json:"short_name"`
	HostRole     string            `json:"host_role"`
	Tier         string            `json:"tier"`
	Desc         string            `json:"desc"`
	Summary      string            `json:"summary"`
	ModelID      *string           `json:"model_id"`
	HFRepo       *string           `json:"hf_repo"`
	HFLineage    []HFLineageNode   `json:"hf_lineage"`
	Values       map[string]string `json:"values"`
	NA           []string          `json:"na"`
	OverviewKeys []string          `json:"overview_keys"`
	Hero         string            `json:"hero"`
	Unit         string            `json:"unit"`
	Delta        string            `json:"delta"`
	Stats        [][]string        `json:"stats"`
	Recent       [][]string        `json:"recent"`
	Benchmarks   []BenchmarkEntry  `json:"benchmarks"`
	ConfigDrift  []string          `json:"config_drift"`
	Steps        []CompiledStep    `json:"steps"`
	Branches     []CompiledBranch  `json:"branches"`
}

// TreeCounts aggregates top-level dashboard counts in tree.json.
type TreeCounts struct {
	Families     int `json:"families"`
	Active       int `json:"active"`
	Live         int `json:"live"`
	Queued       int `json:"queued"`
	Pruned       int `json:"pruned"`
	Settled      int `json:"settled,omitempty"`
	ConfigDrifts int `json:"config_drifts"`
}

// TreePayload is the top-level /api/tree.json document.
type TreePayload struct {
	SchemaVersion int                  `json:"schema_version"`
	Version       string               `json:"version,omitempty"`
	GeneratedAt   string               `json:"generated_at"`
	Snapshot      map[string]any       `json:"snapshot"`
	Footnote      string               `json:"footnote"`
	Rig           map[string]any       `json:"rig"`
	RouterModels  []string             `json:"router_models"`
	Counts        TreeCounts           `json:"counts"`
	Scorecard     map[string]any       `json:"scorecard"`
	Groups        []GroupSpec          `json:"groups"`
	Suites        []SuiteMeta          `json:"suites"`
	Runs          map[string]RunRecord `json:"runs"`
	Benchmarks    []BenchmarkEntry     `json:"benchmarks"`
	Families      []CompiledFamily     `json:"families"`
}

// SourceStatus represents one watched upstream source in status.json.
type SourceStatus struct {
	ID                  string  `json:"id"`
	Kind                string  `json:"kind"`
	Target              string  `json:"target"`
	State               string  `json:"state"`
	LastTry             *string `json:"last_try"`
	LastOK              *string `json:"last_ok"`
	LastItemSeen        *string `json:"last_item_seen"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	LastError           *string `json:"last_error"`
	Items30d            int     `json:"items_30d"`
}

// StatusPayload is the top-level /api/status.json document.
type StatusPayload struct {
	SchemaVersion      int            `json:"schema_version"`
	GeneratedAt        string         `json:"generated_at"`
	CollectorLastRun   string         `json:"collector_last_run"`
	Overall            string         `json:"overall"`
	ValidationError    *string        `json:"validation_error"`
	NewItemsThisRun    int            `json:"new_items_this_run"`
	PendingIntakeCount int            `json:"pending_intake_count"`
	SeedMode           bool           `json:"seed_mode"`
	Sources            []SourceStatus `json:"sources"`
}

// IntakeItem is one un-triaged upstream release item in intake.json.
type IntakeItem struct {
	ID           string   `json:"id"`
	SourceID     string   `json:"source_id"`
	Kind         string   `json:"kind"`
	Title        string   `json:"title"`
	URL          string   `json:"url"`
	PublishedAt  *string  `json:"published_at"`
	FirstSeen    string   `json:"first_seen"`
	Priority     bool     `json:"priority"`
	PriorityHits []string `json:"priority_hits"`
	State        string   `json:"state,omitempty"`      // pull requests: open, closed, or merged
	Reason       string   `json:"reason,omitempty"`     // why the item is here: new weights, or pack size and fit
	LiveModel    string   `json:"live_model,omitempty"` // the live model this repo is behind
	Summary      string   `json:"summary"`
}

// EngineSince lists what landed upstream after the engine build a rig host runs.
type EngineSince struct {
	Host      string           `json:"host"`
	Engine    string           `json:"engine"`
	Repo      string           `json:"repo"`
	Build     string           `json:"build"`
	URL       string           `json:"url"`
	CheckedAt string           `json:"checked_at"`
	Count     int              `json:"count"`
	Complete  bool             `json:"complete"` // false when the list does not reach back to the build
	Mentions  []EngineMentions `json:"mentions"`
}

// EngineMentions groups the commits that name one live model. Family is empty for other keyword matches.
type EngineMentions struct {
	Family  string         `json:"family"`
	Name    string         `json:"name"`
	Term    string         `json:"term"`
	Count   int            `json:"count"`
	Commits []EngineCommit `json:"commits"`
}

// EngineCommit is one upstream commit. The title is untrusted text.
type EngineCommit struct {
	SHA   string `json:"sha"`
	Title string `json:"title"`
	URL   string `json:"url"`
	Date  string `json:"date"`
}

// IntakePayload is the top-level /api/intake.json document.
type IntakePayload struct {
	SchemaVersion       int           `json:"schema_version"`
	GeneratedAt         string        `json:"generated_at"`
	UntrustedDataNotice string        `json:"untrusted_data_notice"`
	Count               int           `json:"count"`
	PriorityCount       int           `json:"priority_count"`
	Items               []IntakeItem  `json:"items"`
	SinceBuild          []EngineSince `json:"since_build"`
}

// HealthPayload is the top-level /api/health.json probe document.
type HealthPayload struct {
	SchemaVersion      int     `json:"schema_version"`
	OK                 bool    `json:"ok"`
	Overall            string  `json:"overall"`
	ValidationError    *string `json:"validation_error"`
	CollectorLastRun   string  `json:"collector_last_run"`
	PendingIntakeCount int     `json:"pending_intake_count"`
	LiveFamilies       *int    `json:"live_families"`
	QueuedIdeas        *int    `json:"queued_ideas"`
	ConfigDrifts       *int    `json:"config_drifts"`
}
