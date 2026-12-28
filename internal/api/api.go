// Package api is the local HTTP endpoint that harness plugins and editor plugins talk to.
// It binds to loopback only.
package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/IzieStratt/vibetime/internal/attend"
	"github.com/IzieStratt/vibetime/internal/codexlog"
	"github.com/IzieStratt/vibetime/internal/control"
	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/hooks"
	"github.com/IzieStratt/vibetime/internal/store"
)

const maxBody = 1 << 20

type Server struct {
	Store   *store.Store
	Now     func() time.Time
	MaxSkew time.Duration // 0 = DefaultMaxSkew
	// Control holds the user's exclusions, pause and forwarding settings (nil = none).
	Control *control.Store
	// Codex, when set, reads Codex's own logs, which also carry what its notify hook sends.
	Codex *codexlog.Reader
}

// settings returns the current controls; with no control store, nothing is excluded or paused.
func (s *Server) settings() control.Settings {
	if s.Control == nil {
		return control.Settings{}
	}
	cfg, err := s.Control.Load()
	if err != nil {
		// An unreadable control file must not silently disable the user's pause or exclusions:
		// keep dropping the most sensitive class (everything) until it is fixed.
		return control.Settings{PausedUntil: s.now().Add(time.Hour)}
	}
	return cfg
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/events", s.events)
	// WakaTime-compatible endpoints so existing editor plugins work unchanged.
	mux.HandleFunc("POST /api/v1/users/current/heartbeats", s.waka)
	mux.HandleFunc("POST /api/v1/users/current/heartbeats.bulk", s.waka)
	// Several editor plugins probe these on startup to check connectivity; without them the
	// plugin shows a connection error even though heartbeats are being accepted.
	mux.HandleFunc("GET /api/v1/users/current", s.wakaUser)
	mux.HandleFunc("GET /api/v1/users/current/statusbar/today", s.wakaToday)
	mux.HandleFunc("GET /v1/summary", s.summary)
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	return guard(mux)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	var evs []event.Event
	if err := json.Unmarshal(raw, &evs); err != nil {
		msg := err.Error()
		// The endpoint takes a JSON array of events; a bare object is the common mistake,
		// so say so instead of surfacing the raw Go unmarshal error.
		if t := bytes.TrimLeft(raw, " \t\r\n"); len(t) > 0 && t[0] == '{' {
			msg = "expected a JSON array of events, e.g. [{...}]; got a single object"
		}
		writeJSON(w, 400, map[string]string{"error": msg})
		return
	}
	// Each event is checked on its own: one malformed or forbidden event is skipped and reported
	// by index, and the rest of the batch is still recorded.
	type rejection struct {
		Index int    `json:"index"`
		Error string `json:"error"`
	}
	rejected := []rejection{}
	valid := evs[:0:0]
	for i, e := range evs {
		if err := e.Validate(); err != nil {
			rejected = append(rejected, rejection{i, err.Error()})
			continue
		}
		if e.Kind.Internal() {
			rejected = append(rejected, rejection{i, "presence events are recorded by the agent only"})
			continue
		}
		valid = append(valid, e)
	}
	// The notify hook repeats prompts already read from Codex's log: read the log up to now,
	// then drop the repeats.
	if s.Codex != nil {
		s.Codex.Poll()
		kept := valid[:0]
		for _, e := range valid {
			if e.Harness != "codex" || e.Kind != event.Prompt || !s.Codex.SawPrompt(e.PromptText) {
				kept = append(kept, e)
			}
		}
		valid = kept
	}
	res, err := s.record(valid)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if res.paused {
		writeJSON(w, 202, map[string]any{"accepted": 0, "stale": 0, "paused": true, "rejected": rejected, "head": s.Store.Head()})
		return
	}
	writeJSON(w, 202, map[string]any{"accepted": res.accepted, "stale": res.stale, "excluded": res.excluded, "rejected": rejected, "head": s.Store.Head()})
}

type recorded struct {
	accepted, stale, excluded int
	paused                    bool
}

// Record stores events read on this machine, under the same pause, exclusion and freshness
// rules as events that arrive over HTTP.
func (s *Server) Record(evs []event.Event) error {
	_, err := s.record(evs)
	return err
}

func (s *Server) record(valid []event.Event) (recorded, error) {
	var res recorded
	cfg := s.settings()
	if cfg.Paused(s.now()) {
		res.paused = true
		return res, nil
	}
	for _, e := range valid {
		// Note the folder before the exclusion check: presence is gated by the most recent folder
		// the user was in, and that includes an excluded one, so presence there is withheld.
		if s.Control != nil {
			s.Control.NoteCwd(e.Cwd)
		}
		if cfg.Excludes(e.Cwd) {
			// Remember the project too: plugins that send cwd only on some events must not leak
			// the rest of a session in an excluded folder.
			if s.Control != nil {
				s.Control.NoteExcludedProject(e.Project, e.Cwd)
			}
			res.excluded++
			continue
		}
		if e.Cwd == "" && s.Control != nil && s.Control.ProjectExcluded(cfg, e.Project) {
			res.excluded++
			continue
		}
		// Plugins that post directly can't score relevance themselves: do it here from the
		// working directory they sent, then drop it so it never reaches the chain.
		if e.Kind == event.Prompt && e.RelevancePM == nil && e.Cwd != "" && e.PromptText != "" {
			e.RelevancePM = hooks.RelevanceFor(e.Cwd, e.PromptText)
		}
		e.Cwd = ""
		if !s.fresh(e) {
			res.stale++
			continue
		}
		if _, err := s.Store.Append(e); err != nil {
			return res, err
		}
		res.accepted++
	}
	return res, nil
}

type wakaHB struct {
	Time     float64 `json:"time"`
	Project  string  `json:"project"`
	Language string  `json:"language"`
	IsWrite  bool    `json:"is_write"`
	Lines    int     `json:"lines"`
	Category string  `json:"category"`
	Entity   string  `json:"entity"`
	AILines  int     `json:"ai_line_changes"`
}

func (s *Server) waka(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	var raw json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	cfg := s.settings()
	if cfg.Paused(s.now()) {
		// Paused: answer like a normal success so editors don't show errors, but store and
		// forward nothing.
		writeJSON(w, 202, map[string]any{"responses": []any{}, "paused": true})
		return
	}
	var hbs []wakaHB
	var kept []json.RawMessage // heartbeats that survive exclusions, in the sender's own bytes
	isArray := len(raw) > 0 && raw[0] == '['
	var items []json.RawMessage
	if isArray {
		if err := json.Unmarshal(raw, &items); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	} else {
		items = []json.RawMessage{raw}
	}
	for _, it := range items {
		var h wakaHB
		if err := json.Unmarshal(it, &h); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		// Excluded folders are dropped before anything is stored or forwarded. A heartbeat with
		// no entity is dropped when its project was last seen inside an excluded folder.
		if h.Entity != "" && cfg.Excludes(h.Entity) {
			if s.Control != nil {
				s.Control.NoteExcludedProject(h.Project, h.Entity)
			}
			continue
		}
		if h.Entity == "" && s.Control != nil && s.Control.ProjectExcluded(cfg, h.Project) {
			continue
		}
		hbs = append(hbs, h)
		kept = append(kept, it)
	}
	if cfg.ForwardURL != "" && len(kept) > 0 {
		// Forwarding is best effort and never on the local response path.
		fwd := append([]byte(nil), body...)
		if isArray && len(kept) != len(items) {
			fwd, _ = json.Marshal(kept)
		}
		go forwardHeartbeats(cfg.ForwardURL, cfg.ForwardKey, fwd)
	}
	resp := make([]any, 0, len(hbs))
	for _, h := range hbs {
		sec := int64(h.Time)
		e := event.Event{
			Time:     time.Unix(sec, int64((h.Time-float64(sec))*1e9)),
			Kind:     event.Heartbeat,
			Project:  h.Project,
			Language: h.Language,
			Harness:  "editor",
		}
		// wakatime-cli also reports AI tools' own activity (category "ai coding", parsed from their
		// transcripts). That is the agent working, not the human: record it as an AI edit,
		// which earns no attended time.
		if strings.EqualFold(h.Category, "ai coding") {
			e.Kind, e.Harness, e.LinesAdded = event.Edit, "wakatime-ai", max(h.AILines, 0)
		}
		if !s.fresh(e) {
			resp = append(resp, []any{map[string]string{"error": "stale timestamp"}, 400})
			continue
		}
		if _, err := s.Store.Append(e); err != nil {
			resp = append(resp, []any{map[string]string{"error": err.Error()}, 400})
			continue
		}
		resp = append(resp, []any{map[string]any{"data": h}, 201})
	}
	writeJSON(w, 202, map[string]any{"responses": resp})
}

// forwardTimeout bounds each forwarded heartbeat so a slow or dead endpoint can't pile up
// goroutines.
const forwardTimeout = 2 * time.Second

// forwardHeartbeats POSTs a copy of a WakaTime heartbeat body to the user's previous endpoint.
// Failures are ignored: forwarding is a convenience and must never affect local recording.
func forwardHeartbeats(target, key string, body []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), forwardTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(key)))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
}

// wakaUser answers the WakaTime /users/current probe. The agent has no WakaTime account;
// it returns a static identity so plugins treat the connection as healthy.
func (s *Server) wakaUser(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{"data": map[string]any{"id": "vibetime", "username": "vibetime", "display_name": "vibetime"}})
}

// wakaToday answers the status-bar probe with today's attended time in WakaTime's shape.
func (s *Server) wakaToday(w http.ResponseWriter, _ *http.Request) {
	now := s.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	evs, err := s.Store.Range(start, now.Add(time.Second))
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	total := attend.Total(attend.Compute(evs, attend.Default))
	secs := int64(total / time.Second)
	writeJSON(w, 200, map[string]any{"data": map[string]any{
		"grand_total": map[string]any{
			"total_seconds": secs,
			"text":          fmt.Sprintf("%dh %dm", secs/3600, (secs%3600)/60),
		},
	}})
}

// summary returns aggregate attended seconds per project for the last N hours (default 24).
// This is the only shape of data synced to the server: no prompt text, no files.
func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	hours := 24
	if v := r.URL.Query().Get("hours"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 24*366 {
			writeJSON(w, 400, map[string]string{"error": "bad hours"})
			return
		}
		hours = n
	}
	now := s.Now()
	evs, err := s.Store.Range(now.Add(-time.Duration(hours)*time.Hour), now.Add(time.Second))
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	per := attend.Compute(evs, attend.Default)
	out := map[string]int64{}
	for p, d := range per {
		out[p] = int64(d / time.Second)
	}
	writeJSON(w, 200, map[string]any{"projects": out, "total_seconds": int64(attend.Total(per) / time.Second), "head": s.Store.Head()})
}
