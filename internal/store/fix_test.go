package store

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// `retention 999999` used to put the cutoff before 1678, where UnixNano wraps around to a huge
// positive number, so every prompt was scrubbed.
func TestScrubIgnoresOverflowingCutoff(t *testing.T) {
	s, _ := open(t)
	defer s.Close()
	s.Append(promptAt(0, secret))
	for _, cut := range []time.Time{
		time.Now().AddDate(0, 0, -999999),
		time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		if n, err := s.Scrub(cut); err != nil || n != 0 {
			t.Fatalf("Scrub(%v) = %d, %v; want a no-op", cut, n, err)
		}
	}
	evs, _ := s.Range(time.Unix(0, 0), farFuture)
	if len(evs) != 1 || evs[0].PromptText != secret {
		t.Fatal("prompt text was scrubbed by an out-of-range cutoff")
	}
}

func TestScrubSkipsTamperedRowButScrubsTheRest(t *testing.T) {
	s, _ := open(t)
	defer s.Close()
	for i := range 3 {
		s.Append(promptAt(i, secret))
	}
	s.DB().Exec(`UPDATE events SET body = replace(body, '"p"', '"q"') WHERE id = 2`)
	n, err := s.Scrub(farFuture)
	if err == nil || n != 2 {
		t.Fatalf("Scrub = %d, %v; want 2 scrubbed and an error for the tampered row", n, err)
	}
}

// Several processes (agent, CLI, hooks) can open a fresh data dir at the same moment; all must
// succeed and agree on one prompt key.
func TestConcurrentFreshOpensShareOneKey(t *testing.T) {
	for round := range 5 {
		p := filepath.Join(t.TempDir(), "d", "s.db")
		const n = 8
		stores := make([]*Store, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				stores[i], errs[i] = Open(p)
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d opener %d: %v", round, i, err)
			}
		}
		blob, _ := stores[0].seal("h", "x")
		for i, s := range stores {
			if pt, err := s.open("h", blob); err != nil || pt != "x" {
				t.Fatalf("round %d: opener %d has a different key", round, i)
			}
			s.Close()
		}
		if m, _ := filepath.Glob(filepath.Join(filepath.Dir(p), KeyFile+".*.tmp")); len(m) != 0 {
			t.Fatalf("temp key files left: %v", m)
		}
	}
}

func TestEmptyKeyFileIsReplacedOnlyWithoutEncryptedData(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.db")
	kp := filepath.Join(dir, KeyFile)
	old := time.Now().Add(-time.Hour)
	os.WriteFile(kp, nil, 0o600)
	os.Chtimes(kp, old, old)
	s, err := Open(p)
	if err != nil {
		t.Fatalf("empty key with no data should be regenerated: %v", err)
	}
	if b, _ := os.ReadFile(kp); len(b) != 32 {
		t.Fatalf("key is %d bytes", len(b))
	}
	s.Append(promptAt(0, secret))
	s.Close()
	os.WriteFile(kp, nil, 0o600)
	os.Chtimes(kp, old, old)
	if s, err := Open(p); err == nil {
		s.Close()
		t.Fatal("an empty key must not be replaced while encrypted prompts exist")
	}
}
