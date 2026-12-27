package azimuth

import (
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// prFeed answers GitHub's pull request list with these titles, numbered from 1.
func prFeed(titles *[]string) func(string, *http.Request) reply {
	return func(string, *http.Request) reply {
		list := []obj{}
		for i, title := range *titles {
			list = append(list, obj{"number": i + 1, "state": "open", "title": title, "updated_at": "2026-12-10T01:00:00Z"})
		}
		return reply{body: list}
	}
}

func prSource(filters obj) obj {
	src := obj{"id": "prs", "repo": "acme/engine", "quiet_after_days": 99999}
	for k, v := range filters {
		src[k] = v
	}
	return obj{"sources": obj{"github_prs": []any{src}}}
}

// wantInbox checks the titles in the inbox and that the count matches them.
func wantInbox(t *testing.T, st *StateStore, titles ...string) {
	t.Helper()
	got := []string{}
	for _, it := range BuildIntakeJSON(st).Items {
		_, title, isPR := strings.Cut(it.Title, "]: ") // "acme/engine #1 [open]: title"
		if !isPR {
			title = it.Title
		}
		got = append(got, title)
	}
	sort.Strings(got)
	sort.Strings(titles)
	if strings.Join(got, "|") != strings.Join(titles, "|") || pendingCount(st) != len(titles) {
		t.Fatalf("expected %q in the inbox, got %q with a count of %d", titles, got, pendingCount(st))
	}
}

func TestWiderFilterDoesNotRefillTheInbox(t *testing.T) {
	titles := []string{"Qwen speedup", "Muse speedup"}
	useFakeWeb(t, prFeed(&titles))
	st := NewStateStore()
	poll(st, prSource(obj{"include": []any{"(?i)qwen"}}), liveWatch{})
	wantInbox(t, st)

	// Both were in the feed on the first poll, so neither is news.
	poll(st, prSource(obj{"include": []any{"(?i)qwen|muse"}}), liveWatch{})
	wantInbox(t, st)

	titles = append(titles, "Muse fix", "Docs")
	res := poll(st, prSource(obj{"include": []any{"(?i)qwen|muse"}}), liveWatch{})
	wantInbox(t, st, "Muse fix")
	if res.NewItemsThisRun != 1 || res.Sources[0].Items30d != 3 {
		t.Fatalf("expected hidden items to stay out of the counts, got new=%d last 30 days=%d", res.NewItemsThisRun, res.Sources[0].Items30d)
	}
}

func TestRemovedExcludeBringsItemsBack(t *testing.T) {
	titles := []string{"Qwen speedup"}
	useFakeWeb(t, prFeed(&titles))
	st := NewStateStore()
	all, noMuse := prSource(nil), prSource(obj{"exclude": []any{"(?i)muse"}})
	poll(st, all, liveWatch{})
	titles = append(titles, "Muse speedup", "Qwen fix")
	poll(st, all, liveWatch{})
	wantInbox(t, st, "Muse speedup", "Qwen fix")

	// A filter edit works on the next pass, even without the network.
	offline := func(tuneables obj) {
		pollSourcesInternal(st, tuneables, false, true, true, "test", nil, liveWatch{})
	}
	offline(noMuse)
	wantInbox(t, st, "Qwen fix")

	// Clearing the inbox clears only what you could see.
	path := filepath.Join(t.TempDir(), "state.json")
	if err := SaveState(path, st); err != nil {
		t.Fatal(err)
	}
	for _, opts := range []AckOptions{{StatePath: path, Through: "2999-01-01T00:00:00Z"}, {StatePath: path, All: true}} {
		if _, err := AckIntake(opts); err != nil {
			t.Fatal(err)
		}
	}
	st, err := LoadStateStrict(path)
	if err != nil {
		t.Fatal(err)
	}
	wantInbox(t, st)
	poll(st, all, liveWatch{})
	wantInbox(t, st, "Muse speedup")
}

func TestHiddenItemMovesToASourceThatShowsIt(t *testing.T) {
	titles := []string{}
	useFakeWeb(t, prFeed(&titles))
	two := obj{"sources": obj{"github_prs": []any{
		obj{"id": "a", "repo": "acme/engine", "exclude": []any{"(?i)muse"}},
		obj{"id": "b", "repo": "acme/engine"},
	}}}
	st := NewStateStore()
	poll(st, two, liveWatch{})
	titles = append(titles, "Muse speedup", "Qwen speedup")
	poll(st, two, liveWatch{})
	wantInbox(t, st, "Muse speedup", "Qwen speedup")
	if got := st.Items["gh_pr:acme/engine:#1"].SourceID; got != "b" {
		t.Fatalf("expected source b to own the item that a hides, got %s", got)
	}
}

func TestModelFilters(t *testing.T) {
	hub := &hfFake{}
	hub.commit("model.basalt", "2026-12-01T00:00:00.000Z", "first release")
	web := useFakeWeb(t, hub.serve("acme/pack"))
	org := func(filters obj) obj {
		src := obj{"id": "org", "author": "acme"}
		for k, v := range filters {
			src[k] = v
		}
		return obj{"sources": obj{"hf_orgs": []any{src}}}
	}
	hide := org(obj{"exclude": []any{"(?i)pack"}})
	st := NewStateStore()
	st.Sources["org"] = sourceRow("org", "hf_orgs", "acme", "2026-11-01T00:00:00Z", "")

	// A hidden model costs no extra requests. It is described when a filter edit lets it through.
	poll(st, hide, liveWatch{})
	wantInbox(t, st)
	if n := web.count("blobs=true") + web.count("/tree/"); n != 0 {
		t.Fatalf("a hidden model was read %d times", n)
	}
	pollSourcesInternal(st, org(nil), false, true, true, "test", nil, liveWatch{}) // the server compiles a filter edit offline
	wantInbox(t, st, "acme/pack")
	for range 2 {
		poll(st, org(nil), liveWatch{})
		if it := st.Items["hf_model:acme/pack"]; !strings.Contains(it.Reason, "15.0 GiB") || web.count("blobs=true") != 1 {
			t.Fatalf("expected the size line from one request, got %d requests and %+v", web.count("blobs=true"), it)
		}
	}

	// A pattern never hides the repo behind a live model.
	live := liveWatch{repos: map[string]liveModel{"acme/pack": {}}}
	pollSourcesInternal(st, hide, false, true, true, "test", nil, live)
	if st.Items["hf_model:acme/pack"].Filtered {
		t.Fatalf("the pattern hid a repo that you run")
	}
}
