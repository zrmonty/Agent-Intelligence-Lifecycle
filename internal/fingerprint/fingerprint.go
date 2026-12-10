package fingerprint

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultIgnoreDirs are skipped during workspace file hashing.
var DefaultIgnoreDirs = map[string]bool{
	".git":         true,
	".ailc":        true,
	"node_modules": true,
	"vendor":       true,
	".venv":        true,
	"dist":         true,
	"build":        true,
	"target":       true,
}

// GitState captures the current git repository metadata for cache keying and invalidation.
type GitState struct {
	IsRepo    bool   `json:"is_repo"`
	Branch    string `json:"branch"`
	HEAD      string `json:"head"`
	Dirty     bool   `json:"dirty"`
	DirtyHash string `json:"dirty_hash"`
}

// Key returns a deterministic string summarizing the git state.
func (g GitState) Key() string {
	if !g.IsRepo {
		return "nogit"
	}
	if g.Dirty {
		return fmt.Sprintf("%s:dirty:%s", g.HEAD, g.DirtyHash)
	}
	return g.HEAD
}

// InspectGit inspects git metadata at root. If root is not a git repo, IsRepo is false.
func InspectGit(root string) GitState {
	var state GitState
	head, err := runGit(root, "rev-parse", "HEAD")
	if err != nil {
		// Could be an empty git repo with no commits yet.
		if _, checkErr := runGit(root, "rev-parse", "--is-inside-work-tree"); checkErr == nil {
			state.IsRepo = true
			state.HEAD = "unborn"
		} else {
			return state
		}
	} else {
		state.IsRepo = true
		state.HEAD = strings.TrimSpace(head)
	}

	if branch, err := runGit(root, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		state.Branch = strings.TrimSpace(branch)
	}

	status, err := runGit(root, "status", "--porcelain")
	if err == nil && strings.TrimSpace(status) != "" {
		state.Dirty = true
		diff, _ := runGit(root, "diff", "HEAD")
		state.DirtyHash = HashString(status + "\n" + diff)[:16]
	}

	return state
}

// GitAuthor returns the local git user.name (falling back to $USER or "unknown").
func GitAuthor(repoRoot string) string {
	if out, err := runGit(repoRoot, "config", "user.name"); err == nil && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out)
	}
	if u := strings.TrimSpace(os.Getenv("USER")); u != "" {
		return u
	}
	return "unknown"
}

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

// HashBytes returns the lowercase SHA-256 hex digest of data.
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HashString returns the lowercase SHA-256 hex digest of s.
func HashString(s string) string {
	return HashBytes([]byte(s))
}

// Composite hashes multiple ordered strings with length-prefixing to prevent boundary collisions.
func Composite(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s|", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// HashFiles computes a deterministic composite hash and per-file hashes for files under root
// matching any of the provided glob patterns. If patterns is empty, all non-ignored files are hashed.
func HashFiles(root string, patterns []string, extraIgnore []string) (string, map[string]string, error) {
	ignore := make(map[string]bool, len(DefaultIgnoreDirs)+len(extraIgnore))
	for k, v := range DefaultIgnoreDirs {
		ignore[k] = v
	}
	for _, d := range extraIgnore {
		ignore[d] = true
	}

	fileHashes := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		if d.IsDir() {
			if ignore[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		if len(patterns) > 0 && !matchAny(rel, patterns) {
			return nil
		}

		h, err := hashFile(path)
		if err != nil {
			return err
		}
		fileHashes[rel] = h
		return nil
	})
	if err != nil {
		return "", nil, err
	}

	keys := make([]string, 0, len(fileHashes))
	for k := range fileHashes {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\n", k, fileHashes[k])
	}
	return hex.EncodeToString(h.Sum(nil)), fileHashes, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func matchAny(relPath string, patterns []string) bool {
	for _, pat := range patterns {
		if MatchGlob(pat, relPath) {
			return true
		}
	}
	return false
}

// MatchGlob supports standard filepath.Match globs as well as "**" recursive directory matching.
func MatchGlob(pattern, target string) bool {
	pattern = filepath.ToSlash(strings.TrimSpace(pattern))
	target = filepath.ToSlash(target)
	if pattern == "" || pattern == "*" || pattern == "**" || pattern == "**/*" {
		return true
	}
	if !strings.Contains(pattern, "**") {
		ok, err := filepath.Match(pattern, target)
		if err == nil && ok {
			return true
		}
		// Also allow matching just the basename if pattern has no slash.
		if !strings.Contains(pattern, "/") {
			ok, _ := filepath.Match(pattern, filepath.Base(target))
			return ok
		}
		return false
	}

	patSegs := strings.Split(pattern, "/")
	tgtSegs := strings.Split(target, "/")
	return matchSegments(patSegs, tgtSegs)
}

func matchSegments(pat, tgt []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			// Match zero or more directory segments.
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(tgt); i++ {
				if matchSegments(pat[1:], tgt[i:]) {
					return true
				}
			}
			return false
		}
		if len(tgt) == 0 {
			return false
		}
		ok, err := filepath.Match(pat[0], tgt[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		tgt = tgt[1:]
	}
	return len(tgt) == 0
}
