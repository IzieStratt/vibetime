package control

import (
	"path/filepath"
	"testing"
)

func withGOOS(t *testing.T, os string) {
	old := goos
	goos = os
	t.Cleanup(func() { goos = old })
}

// macOS and Windows filesystems are case-insensitive by default, so an exclusion typed with
// different case must still match.
func TestExcludesFoldsCaseOnDarwinAndWindows(t *testing.T) {
	root := t.TempDir()
	secret := filepath.Join(root, "Secret")
	cfg := Settings{Excluded: []string{clean(secret)}}
	upper := filepath.Join(root, "SECRET", "sub")
	for _, c := range []struct {
		os   string
		want bool
	}{{"darwin", true}, {"windows", true}, {"linux", false}} {
		withGOOS(t, c.os)
		if got := cfg.Excludes(upper); got != c.want {
			t.Errorf("%s: Excludes(%q) = %v, want %v", c.os, upper, got, c.want)
		}
		if !cfg.Excludes(filepath.Join(secret, "a")) {
			t.Errorf("%s: exact-case child not excluded", c.os)
		}
		if cfg.Excludes(filepath.Join(root, "SecretOther")) {
			t.Errorf("%s: sibling with the same prefix excluded", c.os)
		}
	}
	withGOOS(t, "darwin")
	s := &Store{Dir: t.TempDir()}
	s.Exclude(secret)
	s.Exclude(filepath.Join(root, "SECRET"))
	if c, _ := s.Load(); len(c.Excluded) != 1 {
		t.Fatalf("case variants stored twice: %v", c.Excluded)
	}
	if ok, _ := s.Include(filepath.Join(root, "secret")); !ok {
		t.Fatal("include with other case removed nothing")
	}
}

func TestRetentionIsCapped(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if err := s.SetRetention(999999); err == nil {
		t.Fatal("retention 999999 accepted")
	}
	if err := s.SetRetention(MaxRetentionDays); err != nil {
		t.Fatal(err)
	}
	huge := 999999
	if got := (Settings{PromptRetentionDays: &huge}).Retention(); got != MaxRetentionDays {
		t.Fatalf("hand-edited retention read as %d", got)
	}
}

func TestExcludedProjectsFollowTheExclusion(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Dir: dir}
	secret := filepath.Join(dir, "secret")
	s.Exclude(secret)
	cfg, _ := s.Load()
	s.NoteExcludedProject("proj", filepath.Join(secret, "proj"))
	if !s.ProjectExcluded(cfg, "proj") || s.ProjectExcluded(cfg, "other") || s.ProjectExcluded(cfg, "") {
		t.Fatal("excluded project not remembered")
	}
	s.Include(secret)
	cfg, _ = s.Load()
	if s.ProjectExcluded(cfg, "proj") {
		t.Fatal("project still excluded after the folder was included again")
	}
}
