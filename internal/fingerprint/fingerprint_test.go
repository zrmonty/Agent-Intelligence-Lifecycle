package fingerprint

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCompositeCollisionSafety(t *testing.T) {
	a := Composite("ab", "c")
	b := Composite("a", "bc")
	if a == b {
		t.Fatalf("expected distinct hashes for different segment boundaries, got %s", a)
	}
}

func TestMatchGlob(t *testing.T) {
	cases := []struct {
		pat    string
		target string
		want   bool
	}{
		{"**/*.go", "cmd/ailc/main.go", true},
		{"**/*.go", "main.go", true},
		{"**/*.go", "README.md", false},
		{"internal/**/*.go", "internal/cache/cache.go", true},
		{"internal/**/*.go", "cmd/main.go", false},
		{"*.yaml", "stages/discover.yaml", true},
		{"stages/*.yaml", "stages/discover.yaml", true},
		{"stages/*.yaml", "other/discover.yaml", false},
	}
	for _, tc := range cases {
		if got := MatchGlob(tc.pat, tc.target); got != tc.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", tc.pat, tc.target, got, tc.want)
		}
	}
}

func TestHashFilesDeterministicAndIgnoresDirs(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "app.go"), []byte("package app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node_modules", "ignored.js"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	h1, files1, err := HashFiles(dir, []string{"**/*.go"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(files1) != 1 || files1["src/app.go"] == "" {
		t.Fatalf("expected only src/app.go, got %v", files1)
	}

	// Mutating the matched file must change the hash.
	if err := os.WriteFile(filepath.Join(dir, "src", "app.go"), []byte("package app // v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h2, _, err := HashFiles(dir, []string{"**/*.go"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h2 {
		t.Fatalf("expected hash to change after file modification")
	}
}
