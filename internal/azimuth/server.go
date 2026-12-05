package azimuth

import (
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

const (
	webCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'"
	apiCSP = "default-src 'none'; frame-ancestors 'none'"
)

// APIStore holds the latest compiled JSON bytes in memory for concurrent HTTP serving.
// If a later edit fails validation, the last good tree and its counts are preserved while status/health report degraded.
type APIStore struct {
	mu         sync.RWMutex
	tree       []byte
	lastCounts *TreeCounts
	status     []byte
	intake     []byte
	health     []byte
}

func NewAPIStore() *APIStore {
	return &APIStore{}
}

// Update stores newly compiled payloads atomically, preserving the last good tree and counts if res.Tree is nil.
func (s *APIStore) Update(res *CompileResult) {
	if res == nil {
		return
	}
	var treeB []byte
	var newCounts *TreeCounts
	if res.Tree != nil {
		treeB, _ = json.MarshalIndent(res.Tree, "", "  ")
		treeB = append(treeB, '\n')
		c := res.Tree.Counts
		newCounts = &c
	}
	statusB, _ := json.MarshalIndent(res.Status, "", "  ")
	statusB = append(statusB, '\n')
	intakeB, _ := json.MarshalIndent(res.Intake, "", "  ")
	intakeB = append(intakeB, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(treeB) > 0 {
		s.tree = treeB
		s.lastCounts = newCounts
	}
	health := res.Health
	if health.LiveFamilies == nil && s.lastCounts != nil {
		health.LiveFamilies = intPtr(s.lastCounts.Live)
		health.QueuedIdeas = intPtr(s.lastCounts.Queued)
		health.ConfigDrifts = intPtr(s.lastCounts.ConfigDrifts)
	}
	healthB, _ := json.MarshalIndent(health, "", "  ")
	healthB = append(healthB, '\n')

	s.status = statusB
	s.intake = intakeB
	s.health = healthB
}

func (s *APIStore) get(name string) ([]byte, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	switch name {
	case "tree.json":
		return s.tree, len(s.tree) > 0
	case "status.json":
		return s.status, len(s.status) > 0
	case "intake.json":
		return s.intake, len(s.intake) > 0
	case "health.json":
		return s.health, len(s.health) > 0
	default:
		return nil, false
	}
}

// NewHandler builds a hardened HTTP handler serving the embedded static UI and live /api/*.json endpoints.
func NewHandler(webRoot fs.FS, api *APIStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		cleanPath := path.Clean("/" + r.URL.Path)

		if cleanPath == "/api" || strings.HasPrefix(cleanPath, "/api/") {
			name := strings.TrimPrefix(cleanPath, "/api/")
			if cleanPath == "/api" {
				name = ""
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache, must-revalidate")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", apiCSP)

			data, ok := api.get(name)
			if !ok {
				notFound := []byte(`{"error":"not found"}` + "\n")
				w.Header().Set("Content-Length", strconv.Itoa(len(notFound)))
				w.WriteHeader(http.StatusNotFound)
				if r.Method == http.MethodGet {
					_, _ = w.Write(notFound)
				}
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
			return
		}

		// Hardened static UI headers (strict Content-Security-Policy, no inline script/style)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", webCSP)

		rel := strings.TrimPrefix(cleanPath, "/")
		if rel == "" {
			rel = "index.html"
		}
		data, err := fs.ReadFile(webRoot, rel)
		if err != nil {
			// SPA fallback to index.html for clean routes, 404 for missing static assets
			if !strings.Contains(path.Base(rel), ".") {
				data, err = fs.ReadFile(webRoot, "index.html")
				rel = "index.html"
			}
			if err != nil {
				http.NotFound(w, r)
				return
			}
		}

		if ctype := mime.TypeByExtension(path.Ext(rel)); ctype != "" {
			w.Header().Set("Content-Type", ctype)
		}
		if rel == "index.html" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	})
}
