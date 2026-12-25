package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/event"
)

// Concurrent hook processes used to share one spool.tmp opened with O_TRUNC and no lock, so
// parallel spools overwrote each other and events were lost.
func TestConcurrentSendsWithAgentDownKeepEveryEvent(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "spool.jsonl")
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := New("http://127.0.0.1:1", spool).Send([]event.Event{ev(fmt.Sprint("p", i))}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, _ := New("", spool).readSpool()
	seen := map[string]int{}
	for _, e := range got {
		seen[e.Project]++
	}
	if len(got) != 20 || len(seen) != 20 {
		t.Fatalf("spooled %d events (%d distinct), want 20", len(got), len(seen))
	}
	if m, _ := filepath.Glob(spool + ".*.tmp"); len(m) != 0 {
		t.Fatalf("temp files left behind: %v", m)
	}
}

// When the agent comes back while several hooks flush at once, each spooled event must be
// delivered exactly once.
func TestConcurrentFlushDeliversEachEventOnce(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]int{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var evs []event.Event
		json.NewDecoder(r.Body).Decode(&evs)
		mu.Lock()
		for _, e := range evs {
			seen[e.Project]++
		}
		mu.Unlock()
		w.WriteHeader(202)
	}))
	defer ts.Close()
	spool := filepath.Join(t.TempDir(), "spool.jsonl")
	down := New("http://127.0.0.1:1", spool)
	for i := range 5 {
		down.Send([]event.Event{ev(fmt.Sprint("old", i))})
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			New(ts.URL, spool).Send([]event.Event{ev(fmt.Sprint("new", i))})
		}()
	}
	wg.Wait()
	if len(seen) != 25 {
		t.Fatalf("delivered %d distinct events, want 25", len(seen))
	}
	for p, n := range seen {
		if n != 1 {
			t.Fatalf("%s delivered %d times", p, n)
		}
	}
}

// The agent refuses events older than its max skew, so re-sending them is pointless.
func TestStaleSpooledEventsAreDropped(t *testing.T) {
	var got atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var evs []event.Event
		json.NewDecoder(r.Body).Decode(&evs)
		got.Add(int32(len(evs)))
		w.WriteHeader(202)
	}))
	defer ts.Close()
	spool := filepath.Join(t.TempDir(), "s")
	old := ev("old")
	old.Time = time.Now().Add(-MaxSpoolAge - time.Minute)
	New("http://127.0.0.1:1", spool).Send([]event.Event{old, ev("fresh")})
	if err := New(ts.URL, spool).Send(nil); err != nil {
		t.Fatal(err)
	}
	if got.Load() != 1 {
		t.Fatalf("delivered %d, want only the fresh one", got.Load())
	}
}

func TestSpoolIsCapped(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "s")
	var b strings.Builder
	line, _ := json.Marshal(ev("x"))
	for range MaxSpoolLines + 50 {
		b.Write(line)
		b.WriteByte('\n')
	}
	os.WriteFile(spool, []byte(b.String()), 0o600)
	c := New("http://127.0.0.1:1", spool)
	if err := c.Send([]event.Event{ev("newest")}); err != nil {
		t.Fatal(err)
	}
	got, _ := c.readSpool()
	if len(got) != MaxSpoolLines || got[len(got)-1].Project != "newest" {
		t.Fatalf("spool holds %d lines (last %q), want %d ending with the newest", len(got), got[len(got)-1].Project, MaxSpoolLines)
	}
	// A legacy spool far over the byte cap is read from its tail only.
	big := strings.Repeat("x", 1000) + "\n"
	os.WriteFile(spool, []byte(strings.Repeat(big, MaxSpoolBytes/1000+10)+string(line)+"\n"), 0o600)
	if got, dirty := c.readSpool(); len(got) != 1 || !dirty {
		t.Fatalf("got %d dirty=%v", len(got), dirty)
	}
}
