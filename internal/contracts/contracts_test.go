package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveDirAndOpenWithTempContracts(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, ".contracts", "_sources")
	profDir := filepath.Join(tmp, ".contracts", "profiles")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir _sources: %v", err)
	}
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatalf("mkdir profiles: %v", err)
	}

	jsonSpec := []byte(`{"openapi":"3.0.3","info":{"title":"test"}}`)
	if err := os.WriteFile(filepath.Join(srcDir, "test.json"), jsonSpec, 0o644); err != nil {
		t.Fatalf("write test.json: %v", err)
	}
	sum := sha256.Sum256(jsonSpec)
	sumHex := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(srcDir, "SHA256SUMS"), []byte(sumHex+"  test.json\n"), 0o644); err != nil {
		t.Fatalf("write SHA256SUMS: %v", err)
	}

	profBytes := []byte("name: demo\noperations: [a, b]\n")
	if err := os.WriteFile(filepath.Join(profDir, "demo.yaml"), profBytes, 0o644); err != nil {
		t.Fatalf("write demo.yaml: %v", err)
	}

	nested := filepath.Join(tmp, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	t.Setenv("EV_PNC_CONTRACTS_DIR", "")
	store, err := Open(nested)
	if err != nil {
		t.Fatalf("Open(nested): %v", err)
	}
	if store.Dir != filepath.Join(tmp, ".contracts") {
		t.Fatalf("got Dir=%q, want %q", store.Dir, filepath.Join(tmp, ".contracts"))
	}

	doc, err := store.Source("test.json")
	if err != nil || doc["openapi"] != "3.0.3" {
		t.Fatalf("Source failed: doc=%v err=%v", doc, err)
	}
	// Second load exercises cache hit.
	docCached, err := store.Source("test.json")
	if err != nil || docCached["openapi"] != "3.0.3" {
		t.Fatalf("Source cached failed: doc=%v err=%v", docCached, err)
	}

	prof, err := store.Profile("demo.yaml")
	if err != nil || prof["name"] != "demo" {
		t.Fatalf("Profile failed: prof=%v err=%v", prof, err)
	}

	gotSum, err := store.SourceSHA256("test.json")
	if err != nil || gotSum != sumHex {
		t.Fatalf("SourceSHA256 = %q, %v; want %q", gotSum, err, sumHex)
	}
	if _, err := store.SourceSHA256("missing.json"); err == nil {
		t.Fatalf("expected error for missing SHA256SUMS entry")
	}

	profSum := sha256.Sum256(profBytes)
	gotProfSum, err := store.ProfileSHA256("demo.yaml")
	if err != nil || gotProfSum != hex.EncodeToString(profSum[:]) {
		t.Fatalf("ProfileSHA256 = %q, %v", gotProfSum, err)
	}
	if _, err := store.ProfileSHA256("missing.yaml"); err == nil {
		t.Fatalf("expected error for missing profile")
	}
}

func TestResolveDirEnvAndErrors(t *testing.T) {
	tmp := t.TempDir()
	envDir := filepath.Join(tmp, "custom")
	if err := os.MkdirAll(filepath.Join(envDir, "_sources"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Setenv("EV_PNC_CONTRACTS_DIR", envDir)
	got, err := ResolveDir("")
	if err != nil || got != envDir {
		t.Fatalf("ResolveDir(env) = %q, %v; want %q", got, err, envDir)
	}

	t.Setenv("EV_PNC_CONTRACTS_DIR", filepath.Join(tmp, "bad"))
	if _, err := Open(""); err == nil {
		t.Fatalf("expected error for invalid EV_PNC_CONTRACTS_DIR")
	}

	t.Setenv("EV_PNC_CONTRACTS_DIR", "")
	empty := t.TempDir()
	if _, err := ResolveDir(empty); err == nil {
		t.Fatalf("expected error when no .contracts exists")
	}

	store := &Store{Dir: envDir, cache: map[string]map[string]any{}}
	if _, err := store.Source("missing.json"); err == nil {
		t.Fatalf("expected error reading missing source")
	}
	if err := os.WriteFile(filepath.Join(envDir, "_sources", "bad.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("write bad.json: %v", err)
	}
	if _, err := store.Source("bad.json"); err == nil {
		t.Fatalf("expected parse error for bad.json")
	}
	if err := os.MkdirAll(filepath.Join(envDir, "profiles"), 0o755); err != nil {
		t.Fatalf("mkdir profiles: %v", err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "profiles", "bad.yaml"), []byte(":\n\t- ["), 0o644); err != nil {
		t.Fatalf("write bad.yaml: %v", err)
	}
	if _, err := store.Profile("bad.yaml"); err == nil {
		t.Fatalf("expected parse error for bad.yaml")
	}
}
