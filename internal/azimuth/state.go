package azimuth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// StateStore persists source health, ETags, seen intake items, and cached HF model metadata
// in a single atomically-written JSON file (zero CGO, zero SQLite driver bloat).
type StateStore struct {
	Version  int                       `json:"version"`
	Sources  map[string]*StoredSource  `json:"sources"`
	Items    map[string]*StoredItem    `json:"items"`
	HFModels map[string]*StoredHFModel `json:"hf_models"`
}

type StoredSource struct {
	SourceID            string  `json:"source_id"`
	Kind                string  `json:"kind"`
	Target              string  `json:"target"`
	ETag                *string `json:"etag,omitempty"`
	LastTry             *string `json:"last_try,omitempty"`
	LastOK              *string `json:"last_ok,omitempty"`
	LastItemSeen        *string `json:"last_item_seen,omitempty"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	LastError           *string `json:"last_error,omitempty"`
	State               string  `json:"state"`
}

type StoredItem struct {
	ItemID       string   `json:"item_id"`
	SourceID     string   `json:"source_id"`
	Kind         string   `json:"kind"`
	Title        string   `json:"title"`
	URL          string   `json:"url"`
	PublishedAt  *string  `json:"published_at,omitempty"`
	Summary      string   `json:"summary"`
	PriorityHits []string `json:"priority_hits"`
	FirstSeen    string   `json:"first_seen"`
	Triaged      bool     `json:"triaged"`
}

type StoredHFModel struct {
	RepoID      string      `json:"repo_id"`
	ETag        *string     `json:"etag,omitempty"`
	FetchedAt   string      `json:"fetched_at"`
	BaseModels  []string    `json:"base_models"`
	Relation    *string     `json:"relation,omitempty"`
	License     *string     `json:"license,omitempty"`
	PipelineTag *string     `json:"pipeline_tag,omitempty"`
	Tags        []string    `json:"tags"`
	Quant       HFQuantInfo `json:"quant"`
	Summary     string      `json:"summary"`
}

func NewStateStore() *StateStore {
	return &StateStore{
		Version:  SchemaVersion,
		Sources:  map[string]*StoredSource{},
		Items:    map[string]*StoredItem{},
		HFModels: map[string]*StoredHFModel{},
	}
}

// LoadState reads a StateStore from disk, returning an empty store if the file does not exist.
func LoadState(path string) (*StateStore, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return NewStateStore(), false, nil
		}
		return nil, false, err
	}
	st := NewStateStore()
	if len(data) == 0 {
		return st, true, nil
	}
	if err := json.Unmarshal(data, st); err != nil {
		// If an older SQLite .db file sits at the path from a previous install, start cleanly.
		return NewStateStore(), false, nil
	}
	if st.Sources == nil {
		st.Sources = map[string]*StoredSource{}
	}
	if st.Items == nil {
		st.Items = map[string]*StoredItem{}
	}
	if st.HFModels == nil {
		st.HFModels = map[string]*StoredHFModel{}
	}
	return st, true, nil
}

// SaveState atomically persists the StateStore to disk.
func SaveState(path string, st *StateStore) error {
	return AtomicWriteJSON(path, st)
}

func marshalCompact(v any) ([]byte, error) {
	return json.Marshal(v)
}

// AtomicWriteJSON writes indented JSON via a temporary sibling file and atomic rename.
func AtomicWriteJSON(path string, payload any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func isoNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

func strPtr(s string) *string {
	return &s
}

func intPtr(v int) *int {
	return &v
}

func floatPtr(v float64) *float64 {
	return &v
}

// BuildIntakeJSON returns up to 200 untriaged items sorted newest first.
func BuildIntakeJSON(st *StateStore) IntakePayload {
	var untriaged []*StoredItem
	for _, it := range st.Items {
		if !it.Triaged {
			untriaged = append(untriaged, it)
		}
	}
	sort.Slice(untriaged, func(i, j int) bool {
		if untriaged[i].FirstSeen != untriaged[j].FirstSeen {
			return untriaged[i].FirstSeen > untriaged[j].FirstSeen
		}
		pi, pj := "", ""
		if untriaged[i].PublishedAt != nil {
			pi = *untriaged[i].PublishedAt
		}
		if untriaged[j].PublishedAt != nil {
			pj = *untriaged[j].PublishedAt
		}
		if pi != pj {
			return pi > pj
		}
		return untriaged[i].ItemID < untriaged[j].ItemID
	})
	if len(untriaged) > 200 {
		untriaged = untriaged[:200]
	}
	items := make([]IntakeItem, 0, len(untriaged))
	prioCount := 0
	for _, it := range untriaged {
		hits := it.PriorityHits
		if hits == nil {
			hits = []string{}
		}
		prio := len(hits) > 0
		if prio {
			prioCount++
		}
		items = append(items, IntakeItem{
			ID:           it.ItemID,
			SourceID:     it.SourceID,
			Kind:         it.Kind,
			Title:        it.Title,
			URL:          it.URL,
			PublishedAt:  it.PublishedAt,
			FirstSeen:    it.FirstSeen,
			Priority:     prio,
			PriorityHits: hits,
			Summary:      it.Summary,
		})
	}
	return IntakePayload{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   isoNow(),
		Count:         len(items),
		PriorityCount: prioCount,
		Items:         items,
	}
}
