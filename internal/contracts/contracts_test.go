package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveDirAndOpenWithEnvAndLocalCheckout(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "repo")
	contractsDir := filepath.Join(root, ".contracts")
	sourcesDir := filepath.Join(contractsDir, "_sources")
	profilesDir := filepath.Join(contractsDir, "profiles")
	nested := filepath.Join(root, "internal", "pkg")
	for _, dir := range []string{sourcesDir, profilesDir, nested} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	jsonSpec := []byte(`{"openapi":"3.1.0","info":{"title":"sample"}}`)
	yamlProfile := []byte("name: hubject\nversion: 1\n")
	if err := os.WriteFile(filepath.Join(sourcesDir, "spec.json"), jsonSpec, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, "hub.yaml"), yamlProfile, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourcesDir, "bad.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, "bad.yaml"), []byte(":\n\t["), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(jsonSpec)
	expectedDigest := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(sourcesDir, "SHA256SUMS"), []byte(expectedDigest+"  spec.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("EV_PNC_CONTRACTS_DIR", "")
	resolved, err := ResolveDir(nested)
	if err != nil {
		t.Fatalf("ResolveDir(nested) failed: %v", err)
	}
	if resolved != contractsDir {
		t.Fatalf("resolved = %q, want %q", resolved, contractsDir)
	}

	t.Setenv("EV_PNC_CONTRACTS_DIR", contractsDir)
	store, err := Open(tmp)
	if err != nil {
		t.Fatalf("Open via env failed: %v", err)
	}

	src, err := store.Source("spec.json")
	if err != nil || src["openapi"] != "3.1.0" {
		t.Fatalf("Source failed: %v %#v", err, src)
	}
	// Hit cache branch
	cached, err := store.Source("spec.json")
	if err != nil || cached["openapi"] != "3.1.0" {
		t.Fatalf("cached Source failed: %v", err)
	}

	prof, err := store.Profile("hub.yaml")
	if err != nil || prof["name"] != "hubject" {
		t.Fatalf("Profile failed: %v %#v", err, prof)
	}

	gotSum, err := store.SourceSHA256("spec.json")
	if err != nil || gotSum != expectedDigest {
		t.Fatalf("SourceSHA256 = %q, err=%v, want %q", gotSum, err, expectedDigest)
	}
	if _, err := store.SourceSHA256("missing.json"); err == nil {
		t.Fatal("expected error for missing SHA256SUMS entry")
	}

	profSum := sha256.Sum256(yamlProfile)
	gotProfSum, err := store.ProfileSHA256("hub.yaml")
	if err != nil || gotProfSum != hex.EncodeToString(profSum[:]) {
		t.Fatalf("ProfileSHA256 = %q, err=%v", gotProfSum, err)
	}
	if _, err := store.ProfileSHA256("missing.yaml"); err == nil {
		t.Fatal("expected error for missing profile file")
	}

	if _, err := store.Source("bad.json"); err == nil {
		t.Fatal("expected error for malformed json")
	}
	if _, err := store.Profile("bad.yaml"); err == nil {
		t.Fatal("expected error for malformed yaml")
	}
	if _, err := store.Source("does-not-exist.json"); err == nil {
		t.Fatal("expected error for missing file")
	}

	t.Setenv("EV_PNC_CONTRACTS_DIR", filepath.Join(tmp, "invalid"))
	if _, err := Open(tmp); err == nil {
		t.Fatal("expected error for invalid EV_PNC_CONTRACTS_DIR")
	}

	t.Setenv("EV_PNC_CONTRACTS_DIR", "")
	if _, err := ResolveDir(filepath.Join(tmp, "empty")); err == nil {
		t.Fatal("expected error when no .contracts exists")
	}
}
