package azimuth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

var (
	hfRepoRe      = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	hfURLRe       = regexp.MustCompile(`^https?://huggingface\.co/([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)(?:/|$|\?)`)
	quantSchemeRe = regexp.MustCompile(`(?i)\b(UD-[A-Z0-9_]+|IQ\d_[A-Z0-9]+|Q\d_[A-Z0-9_]+|PQ\d_\d|PTQ\d_\d|NVFP4|MXFP8|FP8|BF16|FP16|EXL3|AWQ|GPTQ)\b`)

	htmlBlockRe = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<table[\s\S]*?</table>`),
		regexp.MustCompile(`(?is)<script[\s\S]*?</script>`),
		regexp.MustCompile(`(?is)<style[\s\S]*?</style>`),
		regexp.MustCompile(`(?is)<sub[\s\S]*?</sub>`),
		regexp.MustCompile(`(?is)<h[1-6][\s\S]*?</h[1-6]>`),
	}
	htmlTagRe       = regexp.MustCompile(`<[^>]+>`)
	blankLineRe     = regexp.MustCompile(`\n\s*\n`)
	mdLinkRe        = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	mdEmphasisRe    = regexp.MustCompile("[*_`]+")
	multiSpaceRe    = regexp.MustCompile(`\s+`)
	signalTagLookup = map[string]bool{
		"abliterated":      true,
		"uncensored":       true,
		"derisked":         true,
		"dwm":              true,
		"baked-weights":    true,
		"lora":             true,
		"adapter":          true,
		"ternary":          true,
		"2-bit":            true,
		"4-bit":            true,
		"mtp":              true,
		"dspark":           true,
		"loop-transformer": true,
		"exl3":             true,
		"mlx":              true,
		"gguf":             true,
		"ninfer":           true,
	}
)

// FetchedItem is a normalized release/tag/PR/model event returned by a source fetcher.
type FetchedItem struct {
	ItemID      string
	Kind        string
	Title       string
	URL         string
	PublishedAt *string
	Summary     string
	State       string // pull requests only
}

// SourceFetchFunc allows unit tests to inject mock fetchers without network calls.
type SourceFetchFunc func(cfg map[string]any, etag *string, userAgent string) (int, []FetchedItem, *string, error)

// FetchHooks overrides default network fetchers when non-nil (used in tests).
type FetchHooks struct {
	GitHubTags     SourceFetchFunc
	GitHubReleases SourceFetchFunc
	GitHubPRs      SourceFetchFunc
	HFOrg          SourceFetchFunc
	HFModelMeta    func(repoID string, etag *string, userAgent string) (int, map[string]any, *string, error)
	HFModelReadme  func(repoID string, userAgent string) string
}

func isValidRepoSlug(repo string) bool {
	if !hfRepoRe.MatchString(repo) {
		return false
	}
	for _, seg := range strings.Split(repo, "/") {
		if seg == "." || seg == ".." || strings.Contains(seg, "..") {
			return false
		}
	}
	return true
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}

func isHiddenOrUnsafeRune(r rune) bool {
	// Unicode Tags block (ASCII smuggling)
	if r >= 0xE0000 && r <= 0xE007F {
		return true
	}
	// Bidi overrides, isolates, embeddings, and marks
	if r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069) {
		return true
	}
	// Zero-width, soft-hyphen, BOM, and invisible format characters
	if r == 0x00AD || (r >= 0x200B && r <= 0x200D) ||
		(r >= 0x2060 && r <= 0x2064) || r == 0xFEFF ||
		unicode.Is(unicode.Cf, r) {
		return true
	}
	return false
}

// SanitizeUntrustedText removes hidden Unicode (tag-char ASCII smuggling, bidi overrides, zero-width chars)
// and control characters from third-party text, collapsing whitespace to a single clean line.
func SanitizeUntrustedText(s string, maxRunes int) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if isHiddenOrUnsafeRune(r) {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || (r >= 0x7F && r <= 0x9F) {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(multiSpaceRe.ReplaceAllString(b.String(), " "))
	if maxRunes > 0 {
		clean = strings.TrimSpace(truncateRunes(clean, maxRunes))
	}
	return clean
}

// SanitizeUntrustedBody strips HTML blocks/tags, markdown links/fences, and hidden Unicode from release/PR bodies.
func SanitizeUntrustedBody(s string, maxRunes int) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	text := s
	for _, re := range htmlBlockRe {
		text = re.ReplaceAllString(text, " ")
	}
	text = htmlTagRe.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)
	text = strings.ReplaceAll(text, "```", " ")
	text = mdLinkRe.ReplaceAllString(text, "$1")
	return SanitizeUntrustedText(text, maxRunes)
}

func isSafeItemIDRune(r rune) bool {
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		r == '.' || r == '_' || r == ':' || r == '/' || r == '#' || r == '@' || r == '-'
}

// SanitizeItemID ensures third-party item IDs never contain shell metacharacters, whitespace, or hidden Unicode.
func SanitizeItemID(raw string) string {
	clean := SanitizeUntrustedText(raw, 0)
	if clean == "" {
		return ""
	}
	allSafe := len(clean) <= 160
	if allSafe {
		for _, r := range clean {
			if !isSafeItemIDRune(r) {
				allSafe = false
				break
			}
		}
	}
	if allSafe {
		return clean
	}
	var b strings.Builder
	prevUnderscore := false
	for _, r := range clean {
		if isSafeItemIDRune(r) {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
		if b.Len() >= 120 {
			break
		}
	}
	sum := sha256.Sum256([]byte(raw))
	prefix := strings.Trim(b.String(), "_")
	if prefix == "" {
		prefix = "item"
	}
	return prefix + "-" + hex.EncodeToString(sum[:4])
}

// SanitizeUpstreamURL restricts fetched external item links to https:// on github.com or huggingface.co.
func SanitizeUpstreamURL(raw string) string {
	clean := SanitizeUntrustedText(raw, 512)
	if clean == "" {
		return ""
	}
	u, err := url.Parse(clean)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "github.com" && host != "huggingface.co" {
		return ""
	}
	return u.String()
}

var httpClient = &http.Client{Timeout: HTTPTimeout}

const maxReplyBytes = 16 << 20

// httpGet decodes a JSON reply into out. It returns 304 and leaves out alone when the ETag still matches.
func httpGet(rawURL string, etag *string, extraHeaders map[string]string, userAgent string, out any) (int, http.Header, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, err
	}
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if etag != nil && *etag != "" {
		req.Header.Set("If-None-Match", *etag)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return resp.StatusCode, resp.Header, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	if err != nil {
		return resp.StatusCode, resp.Header, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := SanitizeUntrustedText(string(body), 240)
		if snippet == "" {
			snippet = resp.Status
		}
		return resp.StatusCode, resp.Header, fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
	}
	if len(body) > maxReplyBytes {
		return resp.StatusCode, resp.Header, fmt.Errorf("reply is larger than %d MiB. Set a lower limit for this source", maxReplyBytes>>20)
	}
	return resp.StatusCode, resp.Header, json.Unmarshal(body, out)
}

func httpGetJSON(rawURL string, etag *string, extraHeaders map[string]string, userAgent string) (int, any, *string, error) {
	var parsed any
	status, header, err := httpGet(rawURL, etag, extraHeaders, userAgent, &parsed)
	if err != nil || status == http.StatusNotModified {
		return status, nil, etag, err
	}
	return status, parsed, firstNonEmptyPtr(header.Get("ETag")), nil
}

func httpGetText(rawURL, userAgent string, maxBytes int64) string {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return ""
	}
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return ""
	}
	return string(body)
}

func githubHeaders() map[string]string {
	h := map[string]string{"Accept": "application/vnd.github+json"}
	if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		h["Authorization"] = "Bearer " + tok
	}
	return h
}

func fetchGitHubTags(cfg map[string]any, etag *string, userAgent string) (int, []FetchedItem, *string, error) {
	repo := strings.TrimSpace(asString(cfg["repo"]))
	if !isValidRepoSlug(repo) {
		return 0, nil, etag, fmt.Errorf("invalid GitHub repo %q", repo)
	}
	limit := asIntDefault(cfg["limit"], 15)
	u := fmt.Sprintf("https://api.github.com/repos/%s/tags?per_page=%d", escapeHFRepoPath(repo), limit)
	status, raw, newETag, err := httpGetJSON(u, etag, githubHeaders(), userAgent)
	if err != nil || status == 304 {
		return status, nil, newETag, err
	}
	arr, ok := raw.([]any)
	if !ok {
		return status, nil, newETag, nil
	}
	var out []FetchedItem
	for _, entry := range arr {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name := asString(m["name"])
		if name == "" {
			continue
		}
		sha := ""
		if cm, ok := m["commit"].(map[string]any); ok {
			sha = asString(cm["sha"])
			if len(sha) > 8 {
				sha = sha[:8]
			}
		}
		out = append(out, FetchedItem{
			ItemID:  fmt.Sprintf("gh_tag:%s:%s", repo, name),
			Kind:    "github_tag",
			Title:   fmt.Sprintf("%s tag %s", repo, name),
			URL:     fmt.Sprintf("https://github.com/%s/releases/tag/%s", repo, name),
			Summary: "commit=" + sha,
		})
	}
	return status, out, newETag, nil
}

func fetchGitHubReleases(cfg map[string]any, etag *string, userAgent string) (int, []FetchedItem, *string, error) {
	repo := strings.TrimSpace(asString(cfg["repo"]))
	if !isValidRepoSlug(repo) {
		return 0, nil, etag, fmt.Errorf("invalid GitHub repo %q", repo)
	}
	limit := asIntDefault(cfg["limit"], 10)
	u := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=%d", escapeHFRepoPath(repo), limit)
	status, raw, newETag, err := httpGetJSON(u, etag, githubHeaders(), userAgent)
	if err != nil || status == 304 {
		return status, nil, newETag, err
	}
	arr, ok := raw.([]any)
	if !ok {
		return status, nil, newETag, nil
	}
	var out []FetchedItem
	for _, entry := range arr {
		r, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		tag := asString(r["tag_name"])
		if tag == "" {
			tag = asString(r["id"])
		}
		title := fmt.Sprintf("%s %s", repo, tag)
		if name := asString(r["name"]); name != "" && name != tag {
			title += " - " + name
		}
		link := asString(r["html_url"])
		if link == "" {
			link = fmt.Sprintf("https://github.com/%s/releases/tag/%s", repo, tag)
		}
		pub := firstNonEmptyPtr(asString(r["published_at"]), asString(r["created_at"]))
		body := SanitizeUntrustedBody(asString(r["body"]), 280)
		out = append(out, FetchedItem{
			ItemID:      fmt.Sprintf("gh_rel:%s:%s", repo, tag),
			Kind:        "github_release",
			Title:       title,
			URL:         link,
			PublishedAt: pub,
			Summary:     body,
		})
	}
	return status, out, newETag, nil
}

// fetchGitHubPRs reads pull requests, latest update first, back to the newest update already seen.
func fetchGitHubPRs(cfg map[string]any, etag *string, userAgent, since string) (int, []FetchedItem, *string, error) {
	repo := strings.TrimSpace(asString(cfg["repo"]))
	if !isValidRepoSlug(repo) {
		return 0, nil, etag, fmt.Errorf("invalid GitHub repo %q", repo)
	}
	state := asString(cfg["state"])
	if state == "" {
		state = "all"
	}
	type pullRequest struct {
		Number    int    `json:"number"`
		State     string `json:"state"`
		Title     string `json:"title"`
		Body      string `json:"body"`
		HTMLURL   string `json:"html_url"`
		CreatedAt string `json:"created_at"`
		UpdatedAt string `json:"updated_at"`
		MergedAt  string `json:"merged_at"`
	}
	u := fmt.Sprintf("https://api.github.com/repos/%s/pulls?state=%s&sort=updated&direction=desc&per_page=%d",
		escapeHFRepoPath(repo), url.QueryEscape(state), asIntDefault(cfg["limit"], 15))
	var out []FetchedItem
	status, newETag, err := getPages(u, etag, githubHeaders(), userAgent, func(prs []pullRequest) bool {
		for _, pr := range prs {
			if pr.State == "" {
				pr.State = "open"
			}
			if pr.MergedAt != "" {
				pr.State = "merged"
			}
			if pr.HTMLURL == "" {
				pr.HTMLURL = fmt.Sprintf("https://github.com/%s/pull/%d", repo, pr.Number)
			}
			out = append(out, FetchedItem{
				ItemID:      fmt.Sprintf("gh_pr:%s:#%d", repo, pr.Number),
				Kind:        "github_pr",
				Title:       fmt.Sprintf("%s #%d [%s]: %s", repo, pr.Number, pr.State, pr.Title),
				URL:         pr.HTMLURL,
				PublishedAt: firstNonEmptyPtr(pr.MergedAt, pr.UpdatedAt, pr.CreatedAt),
				Summary:     SanitizeUntrustedBody(pr.Body, 280),
				State:       pr.State,
			})
		}
		return since != "" && len(prs) > 0 && prs[len(prs)-1].UpdatedAt >= since
	})
	return status, out, newETag, err
}

func fetchHFOrg(cfg map[string]any, etag *string, userAgent, since string) (int, []FetchedItem, *string, error) {
	return fetchHFModels(url.Values{"author": {asString(cfg["author"])}}, cfg, etag, userAgent, since, nil)
}

// fetchHFModels lists models, latest change first, back to the newest change already seen.
// Models that keep turns down come back without an ID, so they only mark how far the list was read.
func fetchHFModels(query url.Values, cfg map[string]any, etag *string, userAgent, since string, keep func(map[string]any) bool) (int, []FetchedItem, *string, error) {
	query.Set("sort", "lastModified")
	query.Set("direction", "-1")
	query.Set("limit", fmt.Sprintf("%d", asIntDefault(cfg["limit"], 15)))
	var out []FetchedItem
	status, newETag, err := getPages("https://huggingface.co/api/models?"+query.Encode(), etag, nil, userAgent, func(models []map[string]any) bool {
		oldest := ""
		for _, m := range models {
			mid := asString(m["id"])
			if mid == "" {
				mid = asString(m["modelId"])
			}
			if mid == "" {
				continue
			}
			modified := firstNonEmptyPtr(asString(m["lastModified"]), asString(m["createdAt"]))
			if modified != nil {
				oldest = *modified
			}
			if keep != nil && !keep(m) {
				out = append(out, FetchedItem{PublishedAt: modified})
				continue
			}
			tags := toStringSlice(m["tags"])
			if len(tags) > 12 {
				tags = tags[:12]
			}
			dl := asIntDefault(m["downloads"], 0)
			likes := asIntDefault(m["likes"], 0)
			out = append(out, FetchedItem{
				ItemID:      "hf_model:" + mid,
				Kind:        "hf_model",
				Title:       mid,
				URL:         "https://huggingface.co/" + mid,
				PublishedAt: modified,
				Summary:     fmt.Sprintf("downloads=%d likes=%d tags=[%s]", dl, likes, strings.Join(tags, ", ")),
			})
		}
		return since != "" && oldest != "" && !after(since, oldest)
	})
	return status, out, newETag, err
}

// ExtractReadmeSummary pulls the first clean descriptive paragraph from a Hugging Face README.md.
func ExtractReadmeSummary(readme string) string {
	text := strings.TrimSpace(readme)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, "---") {
		parts := strings.SplitN(text, "---", 3)
		if len(parts) == 3 {
			text = parts[2]
		}
	}
	for _, re := range htmlBlockRe {
		text = re.ReplaceAllString(text, "\n\n")
	}
	text = htmlTagRe.ReplaceAllString(text, " ")
	text = strings.ReplaceAll(html.UnescapeString(text), "\u00a0", " ")

	blocks := blankLineRe.Split(text, -1)
	for _, blk := range blocks {
		var kept []string
		for _, rawLine := range strings.Split(blk, "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "#") ||
				strings.HasPrefix(line, "```") ||
				strings.HasPrefix(line, "|") ||
				strings.HasPrefix(line, "![") ||
				strings.HasPrefix(line, "[![") ||
				strings.HasPrefix(line, "---") ||
				strings.HasPrefix(line, "***") ||
				strings.HasPrefix(line, ">") {
				continue
			}
			kept = append(kept, line)
		}
		if len(kept) == 0 {
			continue
		}
		clean := strings.Join(kept, " ")
		clean = mdLinkRe.ReplaceAllString(clean, "$1")
		clean = mdEmphasisRe.ReplaceAllString(clean, "")
		clean = strings.TrimSpace(multiSpaceRe.ReplaceAllString(clean, " "))
		if len(clean) < 40 {
			continue
		}
		if strings.Count(clean, " | ") >= 2 || (strings.Count(clean, " · ") >= 3 && len(clean) < 160) {
			continue
		}
		letters, uppers := 0, 0
		for _, r := range clean {
			if unicode.IsLetter(r) {
				letters++
				if unicode.IsUpper(r) {
					uppers++
				}
			}
		}
		if letters > 0 && float64(uppers)/float64(letters) > 0.78 {
			continue
		}
		clean = SanitizeUntrustedText(clean, 320)
		if len(clean) < 40 {
			continue
		}
		return clean
	}
	return ""
}

// ExtractHFQuantInfo extracts weight formats, quant schemes, file counts, and signal tags from HF API JSON.
func ExtractHFQuantInfo(meta map[string]any) HFQuantInfo {
	formats := []string{}
	schemes := []string{}
	sampleFiles := []string{}
	weightFiles := 0

	addUnique := func(dst *[]string, val string) {
		for _, cur := range *dst {
			if cur == val {
				return
			}
		}
		*dst = append(*dst, val)
	}

	repoID := asString(meta["id"])
	if repoID == "" {
		repoID = asString(meta["modelId"])
	}

	if siblings, ok := meta["siblings"].([]any); ok {
		for _, entry := range siblings {
			s, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			fn := asString(s["rfilename"])
			if format := weightFormat(fn); format != "" {
				addUnique(&formats, format)
				weightFiles++
				if format != "safetensors" && len(sampleFiles) < 6 {
					sampleFiles = append(sampleFiles, fn)
				}
			}
			for _, m := range quantSchemeRe.FindAllString(fn, -1) {
				if len(m) <= 6 {
					m = strings.ToUpper(m)
				}
				addUnique(&schemes, m)
			}
		}
	}

	var allTags []string
	if rawTags, ok := meta["tags"].([]any); ok {
		for _, t := range rawTags {
			allTags = append(allTags, asString(t))
		}
	}
	if card, ok := meta["cardData"].(map[string]any); ok {
		if cardTags, ok := card["tags"].([]any); ok {
			for _, t := range cardTags {
				allTags = append(allTags, asString(t))
			}
		}
	}

	tagBlob := repoID + " " + strings.Join(allTags, " ")
	for _, m := range quantSchemeRe.FindAllString(tagBlob, -1) {
		if len(m) <= 6 {
			m = strings.ToUpper(m)
		}
		addUnique(&schemes, m)
	}

	lowTags := map[string]bool{}
	for _, t := range allTags {
		lowTags[strings.ToLower(t)] = true
	}
	lowRepo := strings.ToLower(repoID)
	if lowTags["exl3"] || strings.Contains(lowRepo, "exl3") {
		addUnique(&formats, "EXL3")
	}
	if lowTags["mlx"] || strings.Contains(lowRepo, "mlx") {
		addUnique(&formats, "MLX")
	}
	if lowTags["gguf"] {
		addUnique(&formats, "GGUF")
	}
	if lowTags["ninfer"] {
		addUnique(&formats, "NInfer")
	}

	keyTags := []string{}
	for t := range lowTags {
		if signalTagLookup[t] {
			keyTags = append(keyTags, t)
		}
	}
	sort.Strings(keyTags)

	if len(formats) > 6 {
		formats = formats[:6]
	}
	if len(schemes) > 10 {
		schemes = schemes[:10]
	}
	return HFQuantInfo{
		Formats:     formats,
		Schemes:     schemes,
		WeightFiles: weightFiles,
		SampleFiles: sampleFiles,
		KeyTags:     keyTags,
	}
}

func parseHFBaseModels(meta map[string]any) ([]string, *string) {
	parents := []string{}
	addParent := func(p string) {
		p = strings.TrimSpace(p)
		if !isValidRepoSlug(p) {
			return
		}
		for _, cur := range parents {
			if cur == p {
				return
			}
		}
		parents = append(parents, p)
	}

	var relation *string
	if card, ok := meta["cardData"].(map[string]any); ok {
		switch bm := card["base_model"].(type) {
		case string:
			addParent(bm)
		case []any:
			for _, item := range bm {
				if s, ok := item.(string); ok {
					addParent(s)
				}
			}
		}
		if rel, ok := card["base_model_relation"].(string); ok {
			rel = strings.ToLower(strings.TrimSpace(rel))
			if rel != "" {
				relation = strPtr(rel)
			}
		}
	}

	if rawTags, ok := meta["tags"].([]any); ok {
		for _, entry := range rawTags {
			t := asString(entry)
			if !strings.HasPrefix(t, "base_model:") {
				continue
			}
			parts := strings.Split(t, ":")
			if len(parts) == 3 {
				relTag := strings.ToLower(strings.TrimSpace(parts[1]))
				addParent(parts[2])
				if relation == nil && relTag != "" {
					relation = strPtr(relTag)
				}
			} else if len(parts) == 2 {
				addParent(parts[1])
			}
		}
	}
	return parents, relation
}

func escapeHFRepoPath(repoID string) string {
	parts := strings.Split(repoID, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func fetchHFModelRecord(st *StateStore, repoID string, skipNetwork bool, userAgent string, hooks *FetchHooks) (*StoredHFModel, error) {
	cached := st.HFModels[repoID]
	if skipNetwork {
		return cached, nil
	}

	var etag *string
	if cached != nil && cached.LastModified != "" { // records from older releases lack it, so read them again
		etag = cached.ETag
	}

	var (
		status  int
		meta    map[string]any
		newETag *string
		err     error
	)
	if hooks != nil && hooks.HFModelMeta != nil {
		status, meta, newETag, err = hooks.HFModelMeta(repoID, etag, userAgent)
	} else {
		apiURL := "https://huggingface.co/api/models/" + escapeHFRepoPath(repoID)
		var raw any
		status, raw, newETag, err = httpGetJSON(apiURL, etag, nil, userAgent)
		if err == nil && status != 304 {
			if m, ok := raw.(map[string]any); ok {
				meta = m
			}
		}
	}
	if err != nil || status == 304 || meta == nil {
		return cached, err
	}

	parents, relation := parseHFBaseModels(meta)
	var licPtr *string
	if card, ok := meta["cardData"].(map[string]any); ok {
		switch lic := card["license"].(type) {
		case string:
			if strings.TrimSpace(lic) != "" {
				licPtr = strPtr(strings.TrimSpace(lic))
			}
		case []any:
			var parts []string
			for _, x := range lic {
				if s := strings.TrimSpace(asString(x)); s != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				licPtr = strPtr(strings.Join(parts, ", "))
			}
		}
	}
	var pipePtr *string
	if p := asString(meta["pipeline_tag"]); p != "" {
		pipePtr = strPtr(p)
	} else if card, ok := meta["cardData"].(map[string]any); ok {
		if p := asString(card["pipeline_tag"]); p != "" {
			pipePtr = strPtr(p)
		}
	}

	quant := ExtractHFQuantInfo(meta)
	var readme string
	if hooks != nil && hooks.HFModelReadme != nil {
		readme = hooks.HFModelReadme(repoID, userAgent)
	} else {
		readmeURL := "https://huggingface.co/" + escapeHFRepoPath(repoID) + "/raw/main/README.md"
		readme = httpGetText(readmeURL, userAgent, 12288)
	}
	summary := ExtractReadmeSummary(readme)
	if summary == "" && cached != nil && cached.Summary != "" {
		summary = cached.Summary
	}

	rec := &StoredHFModel{
		RepoID:       repoID,
		ETag:         newETag,
		FetchedAt:    isoNow(),
		LastModified: asString(meta["lastModified"]),
		BaseModels:   parents,
		Relation:     relation,
		License:      licPtr,
		PipelineTag:  pipePtr,
		Tags:         quant.KeyTags,
		Quant:        quant,
		Summary:      summary,
	}
	st.HFModels[repoID] = rec
	return rec, nil
}

// ResolveHFLineageMap walks base_model recursively on Hugging Face for all hf_repo entries in lineage.yaml.
func ResolveHFLineageMap(st *StateStore, lineage map[string]any, skipNetwork bool, userAgent string, maxDepth int, hooks *FetchHooks) map[string][]HFLineageNode {
	chains, _ := resolveHFLineage(st, lineage, skipNetwork, userAgent, maxDepth, hooks)
	return chains
}

// resolveHFLineage also returns the repos Hugging Face did not return, with the reason.
func resolveHFLineage(st *StateStore, lineage map[string]any, skipNetwork bool, userAgent string, maxDepth int, hooks *FetchHooks) (map[string][]HFLineageNode, map[string]error) {
	failed := map[string]error{}
	if maxDepth <= 0 {
		maxDepth = 4
	}
	seedSet := map[string]bool{}
	addSeed := func(raw any) {
		if s := strings.TrimSpace(asString(raw)); s != "" && isValidRepoSlug(s) {
			seedSet[s] = true
		}
	}
	if fams, ok := lineage["families"].([]any); ok {
		for _, fraw := range fams {
			fam, ok := fraw.(map[string]any)
			if !ok {
				continue
			}
			addSeed(fam["hf_repo"])
			if steps, ok := fam["steps"].([]any); ok {
				for _, sraw := range steps {
					if step, ok := sraw.(map[string]any); ok {
						addSeed(step["hf_repo"])
					}
				}
			}
			if branches, ok := fam["branches"].([]any); ok {
				for _, braw := range branches {
					br, ok := braw.(map[string]any)
					if !ok {
						continue
					}
					if br["hf_repo"] != nil {
						addSeed(br["hf_repo"])
					} else if evs, ok := br["evidence"].([]any); ok {
						for _, eraw := range evs {
							if ev, ok := eraw.(map[string]any); ok {
								if m := hfURLRe.FindStringSubmatch(strings.TrimSpace(asString(ev["url"]))); len(m) == 2 {
									seedSet[m[1]] = true
								}
							}
						}
					}
				}
			}
		}
	}

	var seeds []string
	for r := range seedSet {
		seeds = append(seeds, r)
	}
	sort.Strings(seeds)

	type qItem struct {
		rid   string
		depth int
	}
	queue := make([]qItem, 0, len(seeds))
	for _, r := range seeds {
		queue = append(queue, qItem{rid: r, depth: 0})
	}
	records := map[string]*StoredHFModel{}
	seen := map[string]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur.rid] || cur.depth > maxDepth {
			continue
		}
		seen[cur.rid] = true
		rec, err := fetchHFModelRecord(st, cur.rid, skipNetwork, userAgent, hooks)
		if err != nil {
			failed[cur.rid] = err
			logCollector("could not read %s from Hugging Face: %v", cur.rid, err)
		}
		if rec == nil {
			continue
		}
		records[cur.rid] = rec
		if cur.depth < maxDepth {
			for _, parent := range rec.BaseModels {
				if !seen[parent] {
					queue = append(queue, qItem{rid: parent, depth: cur.depth + 1})
				}
			}
		}
	}

	chains := map[string][]HFLineageNode{}
	for _, rid := range seeds {
		if _, ok := records[rid]; !ok {
			continue
		}
		var chain []HFLineageNode
		visited := map[string]bool{}
		cur := rid
		depth := 0
		for cur != "" && !visited[cur] && depth <= maxDepth {
			visited[cur] = true
			rec, ok := records[cur]
			if !ok {
				chain = append(chain, HFLineageNode{
					RepoID:   cur,
					URL:      "https://huggingface.co/" + cur,
					Relation: "root",
					Tags:     []string{},
					Quant:    HFQuantInfo{Formats: []string{}, Schemes: []string{}, SampleFiles: []string{}, KeyTags: []string{}},
					Summary:  "",
				})
				break
			}
			rel := "root"
			if rec.Relation != nil && *rec.Relation != "" {
				rel = *rec.Relation
			} else if len(rec.BaseModels) > 0 {
				rel = "derived"
			}
			tags := rec.Tags
			if tags == nil {
				tags = []string{}
			}
			q := rec.Quant
			if q.Formats == nil {
				q.Formats = []string{}
			}
			if q.Schemes == nil {
				q.Schemes = []string{}
			}
			if q.SampleFiles == nil {
				q.SampleFiles = []string{}
			}
			if q.KeyTags == nil {
				q.KeyTags = []string{}
			}
			chain = append(chain, HFLineageNode{
				RepoID:   rec.RepoID,
				URL:      "https://huggingface.co/" + rec.RepoID,
				Relation: rel,
				License:  rec.License,
				Tags:     tags,
				Quant:    q,
				Summary:  rec.Summary,
			})
			if len(rec.BaseModels) > 0 {
				cur = rec.BaseModels[0]
			} else {
				cur = ""
			}
			depth++
		}
		for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
			chain[i], chain[j] = chain[j], chain[i]
		}
		if len(chain) > 0 {
			chain[0].Relation = "root"
		}
		chains[rid] = chain
	}
	return chains, failed
}

func matchKeywords(text string, keywords []string) []string {
	low := strings.ToLower(text)
	hits := []string{}
	for _, kw := range keywords {
		if kw != "" && strings.Contains(low, strings.ToLower(kw)) {
			hits = append(hits, kw)
		}
	}
	return hits
}

// PollSources polls all allowlisted upstream sources with ETag caching and 3-strike / quiet-source tracking.
func PollSources(st *StateStore, tuneables map[string]any, seed, skipNetwork bool, userAgent string, hooks *FetchHooks) StatusPayload {
	return pollSourcesInternal(st, tuneables, seed, false, skipNetwork, userAgent, hooks, liveWatch{})
}

func pollSourcesInternal(st *StateStore, tuneables map[string]any, seed, autoSeedNewSources, skipNetwork bool, userAgent string, hooks *FetchHooks, live liveWatch) StatusPayload {
	now := isoNow()
	nowTime := time.Now().UTC()
	keywords := toStringSlice(tuneables["priority_keywords"])
	rig := rigMemoryOf(tuneables)

	type sourceJob struct {
		id      string
		kind    string
		target  string
		cfg     map[string]any
		fn      SourceFetchFunc
		builtin bool // comes from the lineage or the rig, not from sources
	}
	// Lists sorted by update time are read back to the newest update already seen.
	paged := func(fn func(map[string]any, *string, string, string) (int, []FetchedItem, *string, error)) SourceFetchFunc {
		return func(cfg map[string]any, etag *string, userAgent string) (int, []FetchedItem, *string, error) {
			since := ""
			if row := st.Sources[asString(cfg["id"])]; row != nil && row.LastItemSeen != nil {
				since = *row.LastItemSeen
			}
			return fn(cfg, etag, userAgent, since)
		}
	}
	ghTagsFn := fetchGitHubTags
	ghRelFn := fetchGitHubReleases
	ghPRFn := paged(fetchGitHubPRs)
	hfOrgFn := paged(fetchHFOrg)
	if hooks != nil {
		if hooks.GitHubTags != nil {
			ghTagsFn = hooks.GitHubTags
		}
		if hooks.GitHubReleases != nil {
			ghRelFn = hooks.GitHubReleases
		}
		if hooks.GitHubPRs != nil {
			ghPRFn = hooks.GitHubPRs
		}
		if hooks.HFOrg != nil {
			hfOrgFn = hooks.HFOrg
		}
	}

	var jobs []sourceJob
	if srcCfg, ok := tuneables["sources"].(map[string]any); ok {
		appendJobs := func(listKey, targetKey string, fn SourceFetchFunc) {
			arr, ok := srcCfg[listKey].([]any)
			if !ok {
				return
			}
			for _, raw := range arr {
				m, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				id := asString(m["id"])
				target := asString(m[targetKey])
				if id != "" && target != "" {
					jobs = append(jobs, sourceJob{id: id, kind: listKey, target: target, cfg: m, fn: fn})
				}
			}
		}
		appendJobs("github_tags", "repo", ghTagsFn)
		appendJobs("github_releases", "repo", ghRelFn)
		appendJobs("github_prs", "repo", ghPRFn)
		// Before hf_orgs, so a repo that both list is described as a new build of its base model.
		appendJobs("hf_derivatives", "base", paged(fetchHFDerivatives))
		appendJobs("hf_orgs", "author", hfOrgFn)
	}
	if len(live.repos) > 0 {
		jobs = append(jobs, sourceJob{
			id: liveModelsID, kind: "hf_models", target: "Repos behind your live models", fn: live.fetch(st), builtin: true,
		})
	}
	for _, b := range pinnedBuilds(tuneables) {
		jobs = append(jobs, sourceJob{
			id: "engine_" + b.host, kind: "github_commits", target: b.repo, fn: fetchSinceBuild(st, b), builtin: true,
		})
	}

	activeIDs := map[string]bool{}
	for _, j := range jobs {
		activeIDs[j.id] = true
	}
	for sid := range st.Sources {
		if !activeIDs[sid] {
			delete(st.Sources, sid)
		}
	}

	newTotal := 0
	for _, job := range jobs {
		row := st.Sources[job.id]
		if row != nil && row.Target != job.target {
			row = nil // the source now watches something else, so start over
			delete(st.Sources, job.id)
		}
		var includeRes, excludeRes []*regexp.Regexp
		if !job.builtin && job.cfg != nil {
			includeRes, _ = parseRegexList(job.cfg["include"], "include", job.id)
			excludeRes, _ = parseRegexList(job.cfg["exclude"], "exclude", job.id)
		}
		// Hidden items stay in the state. Editing a filter shows or hides them on the next pass, even offline.
		hides := func(it *StoredItem) bool {
			if len(includeRes) == 0 && len(excludeRes) == 0 {
				return false
			}
			if repo, ok := strings.CutPrefix(it.ItemID, "hf_model:"); ok {
				if _, isLiveRepo := live.repos[repo]; isLiveRepo {
					return false
				}
			}
			return !matchesSourceFilters(includeRes, excludeRes, it.Title+" "+it.ItemID+" "+it.Summary)
		}
		shown, hidden := 0, 0
		for _, it := range st.Items {
			if it.SourceID != job.id {
				continue
			}
			if was := it.Filtered; was != hides(it) {
				it.Filtered = !was
				if was {
					shown++
				} else {
					hidden++
				}
			}
		}
		if shown+hidden > 0 {
			logCollector("%s: include and exclude patterns now show %d more stored items and hide %d", job.id, shown, hidden)
		}
		var etag, prevLastOK, prevLastItem *string
		prevFails := 0
		if row != nil {
			etag = row.ETag
			prevLastOK = row.LastOK
			prevLastItem = row.LastItemSeen
			prevFails = row.ConsecutiveFailures
		}

		if skipNetwork {
			if row == nil && !job.builtin {
				st.Sources[job.id] = &StoredSource{
					SourceID: job.id,
					Kind:     job.kind,
					Target:   job.target,
					State:    "skipped",
				}
			}
			continue
		}

		_, fetched, newETag, err := job.fn(job.cfg, etag, userAgent)

		// What a live model comes from is never backlog, so its first poll is not a baseline.
		baseline := seed || (autoSeedNewSources && prevLastOK == nil && !job.builtin)
		latestItemTS := prevLastItem
		recheck := false
		for _, item := range fetched {
			pub := now
			if item.PublishedAt != nil && *item.PublishedAt != "" {
				pub = *item.PublishedAt
			}
			if latestItemTS == nil || pub > *latestItemTS {
				latestItemTS = strPtr(pub)
			}
			itemID := SanitizeItemID(item.ItemID)
			if itemID == "" {
				continue
			}
			repo, isModel := strings.CutPrefix(itemID, "hf_model:")

			it := st.Items[itemID]
			isNew := it == nil
			if isNew {
				it = &StoredItem{ItemID: itemID, SourceID: job.id, FirstSeen: now, Triaged: baseline}
				st.Items[itemID] = it
			} else if st.Sources[it.SourceID] == nil || (it.Filtered && it.SourceID != job.id && !hides(it)) {
				it.SourceID = job.id // the source that found it is gone, or hides it
			}
			if it.SourceID == job.id {
				it.Kind = SanitizeUntrustedText(item.Kind, 40)
				it.Title = SanitizeUntrustedText(item.Title, 200)
				it.URL = SanitizeUpstreamURL(item.URL)
				it.Summary = SanitizeUntrustedBody(item.Summary, 280)
				it.PriorityHits = matchKeywords(it.Title+" "+it.Summary, keywords)
				it.State = item.State
				it.Filtered = hides(it)
			}
			if !isModel {
				it.PublishedAt = item.PublishedAt
				if isNew && !it.Filtered {
					newTotal++
				}
				continue
			}
			if it.Filtered {
				if isNew {
					it.PublishedAt, it.Unread = item.PublishedAt, !baseline
				}
				continue
			}

			liveSince := ""
			m, isLive := live.repos[repo]
			if isLive && after(now, m.since) {
				liveSince = m.since
			}
			if isNew && isLive {
				// You already run this one, so only a change after it went live is news.
				it.Triaged = true
				if liveSince != "" {
					it.FirstSeen = liveSince
				}
			} else if isNew {
				newTotal++
				it.PublishedAt = item.PublishedAt
				if !baseline {
					it.Reason, it.Triaged = describeNewModel(job.cfg, repo, rig, userAgent)
				}
				continue
			}
			if !after(pub, deref(it.PublishedAt)) {
				continue
			}
			if baseline && !seed && (isLive || it.SourceID != job.id) {
				continue // a new source must not hide news about a model you run or one another source watches
			}
			if !baseline {
				// Older releases never updated PublishedAt, so also skip changes from before the model went live.
				seen := it.FirstSeen
				if it.PublishedAt != nil {
					seen = *it.PublishedAt
				}
				if after(liveSince, seen) {
					seen = liveSince
				}
				change, cerr := newModelFiles(repo, seen, userAgent)
				if cerr != nil {
					logCollector("%s: could not check %s for new weights, will retry: %v", job.id, repo, cerr)
					recheck = true
					continue
				}
				if change != "" {
					it.Reason, it.Triaged, it.FirstSeen = change, false, now
					if !isLive {
						size, _ := describeNewModel(nil, repo, rig, userAgent)
						it.Reason = strings.TrimSpace(strings.TrimRight(change, ".") + ". " + size)
					}
					newTotal++
					logCollector("%s: %s is in the inbox again: %s", job.id, repo, it.Reason)
				}
			}
			it.PublishedAt = item.PublishedAt
		}
		if recheck {
			newETag, latestItemTS = nil, prevLastItem // read the same rows again next time
		}

		if err != nil {
			errStr := truncateRunes(err.Error(), 300)
			fails := prevFails + 1
			state := "degraded"
			if job.builtin {
				// A repo you no longer control can vanish. That is a warning, not an outage.
			} else if strings.Contains(errStr, "HTTP 401") || strings.Contains(errStr, "HTTP 402") {
				state = "needs_auth"
			} else if strings.Contains(errStr, "HTTP 403") && !strings.Contains(strings.ToLower(errStr), "rate limit") {
				state = "needs_auth"
			} else if fails >= 3 {
				state = "broken"
			}
			st.Sources[job.id] = &StoredSource{
				SourceID:            job.id,
				Kind:                job.kind,
				Target:              job.target,
				ETag:                etag,
				LastTry:             strPtr(now),
				LastOK:              prevLastOK,
				LastItemSeen:        prevLastItem,
				ConsecutiveFailures: fails,
				LastError:           strPtr(errStr),
				State:               state,
			}
			continue
		}

		// Models that a pattern hid until now still need their size line.
		for _, it := range st.Items {
			if it.Unread && it.SourceID == job.id && !it.Filtered {
				it.Unread = false
				if !it.Triaged {
					it.Reason, it.Triaged = describeNewModel(job.cfg, strings.TrimPrefix(it.ItemID, "hf_model:"), rig, userAgent)
				}
			}
		}

		state := "ok"
		quietDays := asIntDefault(job.cfg["quiet_after_days"], 30)
		if latestItemTS != nil && *latestItemTS != "" && !job.builtin {
			if ts, parseErr := parseISOTime(*latestItemTS); parseErr == nil {
				if int(nowTime.Sub(ts).Hours()/24) > quietDays {
					state = "quiet"
				}
			}
		}

		st.Sources[job.id] = &StoredSource{
			SourceID:            job.id,
			Kind:                job.kind,
			Target:              job.target,
			ETag:                newETag,
			LastTry:             strPtr(now),
			LastOK:              strPtr(now),
			LastItemSeen:        latestItemTS,
			ConsecutiveFailures: 0,
			LastError:           nil,
			State:               state,
		}
	}

	cutoff := nowTime.Add(-30 * 24 * time.Hour).Format("2006-01-02T15:04:05Z")
	var sids []string
	for sid := range st.Sources {
		sids = append(sids, sid)
	}
	sort.Strings(sids)

	sourcesOut := make([]SourceStatus, 0, len(sids))
	overall := "ok"
	for _, sid := range sids {
		r := st.Sources[sid]
		cnt30 := 0
		for _, it := range st.Items {
			if it.SourceID == sid && !it.Filtered && it.FirstSeen >= cutoff {
				cnt30++
			}
		}
		if r.Kind == "github_commits" {
			// Commits are kept with the engine build, not as inbox items.
			if e := st.Engines[strings.TrimPrefix(sid, "engine_")]; e != nil {
				for _, c := range e.Commits {
					if c.Date >= cutoff {
						cnt30++
					}
				}
			}
		}
		if r.State == "broken" || r.State == "needs_auth" {
			overall = "degraded"
		} else if (r.State == "degraded" || r.State == "quiet") && overall == "ok" {
			overall = "warning"
		}
		sourcesOut = append(sourcesOut, SourceStatus{
			ID:                  r.SourceID,
			Kind:                r.Kind,
			Target:              r.Target,
			State:               r.State,
			LastTry:             r.LastTry,
			LastOK:              r.LastOK,
			LastItemSeen:        r.LastItemSeen,
			ConsecutiveFailures: r.ConsecutiveFailures,
			LastError:           r.LastError,
			Items30d:            cnt30,
		})
	}

	return StatusPayload{
		SchemaVersion:      SchemaVersion,
		GeneratedAt:        now,
		CollectorLastRun:   now,
		Overall:            overall,
		ValidationError:    nil,
		NewItemsThisRun:    newTotal,
		PendingIntakeCount: pendingCount(st),
		SeedMode:           seed,
		Sources:            sourcesOut,
	}
}

// describeNewModel returns the size line for a new repo. A new build of a watched base model goes
// straight to cleared when even its smallest file is over the source's max_gib or this rig's memory.
func describeNewModel(cfg map[string]any, repo string, rig rigMemory, userAgent string) (reason string, cleared bool) {
	files, err := fetchRepoFiles(repo, userAgent)
	if err != nil {
		logCollector("could not read file sizes for %s: %v", repo, err)
		return "", false
	}
	text, smallest := describeBuilds(files, toStringSlice(cfg["formats"]), rig)
	base := asString(cfg["base"])
	if base == "" {
		return text, false
	}
	limit := asFloatDefault(cfg["max_gib"], rig.fast+rig.ram)
	if limit > 0 && smallest > limit {
		logCollector("%s: left out %s: %s Limit is %g GiB", asString(cfg["id"]), repo, text, limit)
		cleared = true
	}
	return strings.TrimSpace("New build of " + path.Base(base) + ". " + text), cleared
}

func pendingCount(st *StateStore) int {
	pending := 0
	for _, it := range st.Items {
		if st.waiting(it) {
			pending++
		}
	}
	return pending
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func parseISOTime(raw string) (time.Time, error) {
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp %q", raw)
}

func firstNonEmptyPtr(vals ...string) *string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strPtr(v)
		}
	}
	return nil
}

func parseRegexList(raw any, fieldName, sourceID string) ([]*regexp.Regexp, error) {
	if raw == nil {
		return nil, nil
	}
	var patterns []string
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) != "" {
			patterns = []string{v}
		}
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, validationErr("tuneables.yaml source '%s' field '%s' must contain strings", sourceID, fieldName)
			}
			if strings.TrimSpace(s) != "" {
				patterns = append(patterns, s)
			}
		}
	default:
		return nil, validationErr("tuneables.yaml source '%s' field '%s' must be a string or list of strings", sourceID, fieldName)
	}
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pat := range patterns {
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, validationErr("tuneables.yaml source '%s' invalid %s regex %q: %v", sourceID, fieldName, pat, err)
		}
		out = append(out, re)
	}
	return out, nil
}

func matchesSourceFilters(includeRes, excludeRes []*regexp.Regexp, text string) bool {
	if len(includeRes) > 0 {
		matched := false
		for _, re := range includeRes {
			if re.MatchString(text) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for _, re := range excludeRes {
		if re.MatchString(text) {
			return false
		}
	}
	return true
}

// ValidateTuneables checks source filter regexes in tuneables.yaml before polling.
func ValidateTuneables(tuneables map[string]any) error {
	sources, _ := tuneables["sources"].(map[string]any)
	if sources == nil {
		return nil
	}
	for _, listKey := range []string{"github_tags", "github_releases", "github_prs", "hf_orgs", "hf_derivatives"} {
		arr, _ := sources[listKey].([]any)
		for idx, raw := range arr {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			id := asString(m["id"])
			if id == "" {
				id = fmt.Sprintf("%s[%d]", listKey, idx)
			}
			if _, err := parseRegexList(m["include"], "include", id); err != nil {
				return err
			}
			if _, err := parseRegexList(m["exclude"], "exclude", id); err != nil {
				return err
			}
		}
	}
	return nil
}
