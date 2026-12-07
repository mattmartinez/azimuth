package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mattmartinez/azimuth/internal/azimuth"
)

func TestResolveStatePathAndAckCLI(t *testing.T) {
	t.Setenv("AZIMUTH_STATE", "")
	if got := resolveStatePath("", "", "my-rig", ""); got != filepath.Join("my-rig", ".state", "azimuth-state.json") {
		t.Fatalf("unexpected default state path: %q", got)
	}
	if got := resolveStatePath("", "", "", ""); got != "" {
		t.Fatalf("expected empty state path when nothing set, got %q", got)
	}

	t.Setenv("AZIMUTH_STATE", "/state/env-state.json")
	if got := resolveStatePath("", "", "my-rig", ""); got != "/state/env-state.json" {
		t.Fatalf("expected AZIMUTH_STATE precedence over configDir, got %q", got)
	}
	if got := resolveStatePath("/explicit.json", "", "my-rig", ""); got != "/explicit.json" {
		t.Fatalf("expected --state precedence over AZIMUTH_STATE, got %q", got)
	}

	// cmdAck requires explicit target when AZIMUTH_STATE is unset (no fallback to examples/).
	t.Setenv("AZIMUTH_STATE", "")
	if rc := cmdAck([]string{}); rc != 2 {
		t.Fatalf("expected exit 2 when no target or AZIMUTH_STATE given, got %d", rc)
	}

	// cmdAck works with AZIMUTH_STATE and no positional arg (Docker / k8s flow).
	tmp := t.TempDir()
	stPath := filepath.Join(tmp, "azimuth-state.json")
	st := azimuth.NewStateStore()
	st.Sources["s1"] = &azimuth.StoredSource{SourceID: "s1", State: "ok"}
	st.Items["i1"] = &azimuth.StoredItem{
		ItemID: "i1", SourceID: "s1", Kind: "release", Title: "r1",
		FirstSeen: "2026-12-01T10:00:00Z", Triaged: false,
	}
	if err := azimuth.SaveState(stPath, st); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AZIMUTH_STATE", stPath)
	if rc := cmdAck([]string{"--through", "2026-12-01T10:00:00Z"}); rc != 0 {
		t.Fatalf("expected cmdAck with AZIMUTH_STATE to succeed, got %d", rc)
	}
	reloaded, err := azimuth.LoadStateStrict(stPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Items["i1"].Triaged {
		t.Fatalf("expected i1 to be triaged after cmdAck")
	}

	// Verify missing state returns exit 1.
	t.Setenv("AZIMUTH_STATE", filepath.Join(tmp, "nope.json"))
	if rc := cmdAck([]string{"--all"}); rc != 1 {
		t.Fatalf("expected exit 1 on missing state file, got %d", rc)
	}
	_ = os.Remove(stPath)
}

func TestExportCLIPositionalConfigDir(t *testing.T) {
	tmp := t.TempDir()
	outFile := filepath.Join(tmp, "card.md")
	exDir := filepath.Join("..", "..", "examples")

	if rc := cmdExport([]string{exDir, "qwen4-moe", "--format", "markdown", "--out", outFile}); rc != 0 {
		t.Fatalf("expected positional config-dir + family-id export to succeed, got %d", rc)
	}
	data, err := os.ReadFile(outFile)
	if err != nil || len(data) == 0 {
		t.Fatalf("expected written markdown card, err=%v len=%d", err, len(data))
	}

	// Also works with --config-dir and positional family-id.
	outJSON := filepath.Join(tmp, "recipe.json")
	if rc := cmdExport([]string{"qwen4-moe", "--config-dir", exDir, "--format", "recipe", "--out", outJSON}); rc != 0 {
		t.Fatalf("expected --config-dir + positional family-id export to succeed, got %d", rc)
	}
}
