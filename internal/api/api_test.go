package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/hooks"
	"github.com/IzieStratt/vibetime/internal/store"
)

var now = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

func srv(t *testing.T) *httptest.Server {
	s, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ts := httptest.NewServer((&Server{Store: s, Now: func() time.Time { return now }, MaxSkew: time.Hour}).Handler())
	t.Cleanup(ts.Close)
	return ts
}

func post(t *testing.T, url, body string) *http.Response {
	r, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func summary(t *testing.T, base string) map[string]any {
	r, err := http.Get(base + "/v1/summary")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var m map[string]any
	json.NewDecoder(r.Body).Decode(&m)
	return m
}

func TestEventsToSummary(t *testing.T) {
	ts := srv(t)
	var evs []string
	for i := 0; i <= 10; i++ {
		evs = append(evs, fmt.Sprintf(`{"time":%q,"kind":"prompt","project":"cs2","harness":"claude-code","prompt_text":"SECRET PROMPT"}`,
			now.Add(time.Duration(i-30)*time.Minute).Format(time.RFC3339)))
	}
	if r := post(t, ts.URL+"/v1/events", "["+strings.Join(evs, ",")+"]"); r.StatusCode != 202 {
		t.Fatalf("status %d", r.StatusCode)
	}
	m := summary(t, ts.URL)
	if m["total_seconds"].(float64) != 600 {
		t.Fatalf("got %v", m)
	}
	// privacy: aggregate output must not contain prompt content
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "SECRET") {
		t.Fatal("prompt text leaked into summary")
	}
}

func TestEventsRejectsBad(t *testing.T) {
	ts := srv(t)
	if r := post(t, ts.URL+"/v1/events", `not json`); r.StatusCode != 400 {
		t.Errorf("unparsable body: status %d", r.StatusCode)
	}
	// Invalid events in a parsable batch are skipped one by one and reported by index.
	for _, body := range []string{`[{"kind":"prompt"}]`, `[{"time":"2026-01-01T00:00:00Z","kind":"nope","project":"p"}]`} {
		r := post(t, ts.URL+"/v1/events", body)
		var m struct {
			Accepted int
			Rejected []struct {
				Index int
				Error string
			}
		}
		json.NewDecoder(r.Body).Decode(&m)
		r.Body.Close()
		if r.StatusCode != 202 || m.Accepted != 0 || len(m.Rejected) != 1 || m.Rejected[0].Index != 0 || m.Rejected[0].Error == "" {
			t.Errorf("%s: status %d %+v", body, r.StatusCode, m)
		}
	}
}

func TestEventsSingleObjectHint(t *testing.T) {
	ts := srv(t)
	r := post(t, ts.URL+"/v1/events", `{"time":"2026-11-18T12:00:00Z","kind":"prompt","project":"p"}`)
	if r.StatusCode != 400 {
		t.Fatalf("status %d", r.StatusCode)
	}
	defer r.Body.Close()
	var m map[string]string
	json.NewDecoder(r.Body).Decode(&m)
	if !strings.Contains(m["error"], "array") {
		t.Fatalf("expected an array hint, got %q", m["error"])
	}
}

func TestWakaTimeProbes(t *testing.T) {
	ts := srv(t)
	for _, p := range []string{"/api/v1/users/current", "/api/v1/users/current/statusbar/today"} {
		r, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("%s: status %d", p, r.StatusCode)
		}
	}
}

func TestWakaTimeCompat(t *testing.T) {
	ts := srv(t)
	base := float64(now.Add(-10 * time.Minute).Unix())
	single := fmt.Sprintf(`{"time":%f,"project":"site","language":"Go","entity":"/x.go","type":"file"}`, base)
	if r := post(t, ts.URL+"/api/v1/users/current/heartbeats", single); r.StatusCode != 202 {
		t.Fatalf("single %d", r.StatusCode)
	}
	bulk := fmt.Sprintf(`[{"time":%f,"project":"site"},{"time":%f,"project":"site"}]`, base+60, base+120)
	if r := post(t, ts.URL+"/api/v1/users/current/heartbeats.bulk", bulk); r.StatusCode != 202 {
		t.Fatalf("bulk %d", r.StatusCode)
	}
	m := summary(t, ts.URL)
	if m["projects"].(map[string]any)["site"].(float64) != 120 {
		t.Fatalf("got %v", m)
	}
}

func TestSummaryBadHours(t *testing.T) {
	ts := srv(t)
	for _, q := range []string{"x", "0", "-1", "999999"} {
		r, _ := http.Get(ts.URL + "/v1/summary?hours=" + q)
		if r.StatusCode != 400 {
			t.Errorf("hours=%s: %d", q, r.StatusCode)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	ts := srv(t)
	big := "[" + strings.Repeat(" ", 2<<20) + "]"
	if r := post(t, ts.URL+"/v1/events", big); r.StatusCode != 400 {
		t.Fatalf("status %d", r.StatusCode)
	}
}

func FuzzEvents(f *testing.F) {
	f.Add(`[{"time":"2026-01-01T00:00:00Z","kind":"prompt","project":"p"}]`)
	f.Add(`{"time":1.5}`)
	f.Fuzz(func(t *testing.T, body string) {
		s, err := store.Open(filepath.Join(t.TempDir(), "f.db"))
		if err != nil {
			t.Skip()
		}
		defer s.Close()
		h := (&Server{Store: s, Now: time.Now}).Handler()
		for _, p := range []string{"/v1/events", "/api/v1/users/current/heartbeats"} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("POST", p, strings.NewReader(body)))
			if rec.Code >= 500 {
				t.Fatalf("%s 5xx on %q", p, body)
			}
		}
	})
}

// wakatime-cli >= 2.2x sends "ai coding" heartbeats parsed from AI transcripts; they are
// agent activity and must not earn attended time.
func TestWakaTimeAICodingIsNotHuman(t *testing.T) {
	ts := srv(t)
	base := float64(now.Add(-10 * time.Minute).Unix())
	var hbs []string
	for i := 0; i < 5; i++ {
		hbs = append(hbs, fmt.Sprintf(`{"time":%f,"project":"site","category":"ai coding","ai_line_changes":12}`, base+float64(i*30)))
	}
	post(t, ts.URL+"/api/v1/users/current/heartbeats.bulk", "["+strings.Join(hbs, ",")+"]")
	if m := summary(t, ts.URL); m["total_seconds"].(float64) != 0 {
		t.Fatalf("AI heartbeats earned time: %v", m)
	}
	// a human coding heartbeat right after still counts normally
	post(t, ts.URL+"/api/v1/users/current/heartbeats.bulk", fmt.Sprintf(`[{"time":%f,"project":"site","category":"coding"},{"time":%f,"project":"site"}]`, base+200, base+260))
	if m := summary(t, ts.URL); m["total_seconds"].(float64) != 60 {
		t.Fatalf("%v", m)
	}
}

func TestCwdScoresRelevanceAndIsNeverStored(t *testing.T) {
	old := hooks.RelevanceFor
	defer func() { hooks.RelevanceFor = old }()
	var gotCwd string
	hooks.RelevanceFor = func(cwd, prompt string) *int { gotCwd = cwd; r := 720; return &r }

	s, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewServer((&Server{Store: s, Now: func() time.Time { return now }, MaxSkew: time.Hour}).Handler())
	defer ts.Close()

	body := fmt.Sprintf(`[{"time":%q,"kind":"prompt","project":"p","prompt_text":"fix the flush retry in syncer","cwd":"/work/p"}]`, now.Format(time.RFC3339))
	if r := post(t, ts.URL+"/v1/events", body); r.StatusCode != 202 {
		t.Fatal(r.Status)
	}
	evs, err := s.Range(now.Add(-time.Minute), now.Add(time.Minute))
	if err != nil || len(evs) != 1 {
		t.Fatalf("%v %v", evs, err)
	}
	if gotCwd != "/work/p" || evs[0].RelevancePM == nil || *evs[0].RelevancePM != 720 {
		t.Fatalf("relevance not scored: cwd=%q %+v", gotCwd, evs[0])
	}
	if evs[0].Cwd != "" {
		t.Fatal("cwd leaked into the store")
	}
	// a client-supplied score is kept as sent, and the cwd is still dropped
	body = fmt.Sprintf(`[{"time":%q,"kind":"prompt","project":"p","prompt_text":"another long prompt here ok","relevance_pm":300,"cwd":"/work/p"}]`, now.Add(time.Second).Format(time.RFC3339))
	post(t, ts.URL+"/v1/events", body)
	evs, _ = s.Range(now.Add(-time.Minute), now.Add(time.Minute))
	if len(evs) != 2 || *evs[1].RelevancePM != 300 || evs[1].Cwd != "" {
		t.Fatalf("%+v", evs)
	}
}
