// Package codexlog follows the session logs Codex writes itself (rollout-*.jsonl), so Codex is
// tracked with no setup, and prompts, commands and edits are seen as they happen instead of only
// when a turn ends. Only new lines are read: history is never imported.
package codexlog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/IzieStratt/vibetime/internal/client"
	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/hooks"
)

const (
	rescanEvery = 30 * time.Second // full walk, to find resumed sessions in old date folders
	activeFor   = 10 * time.Minute // files written this recently are read on every poll
	maxLine     = 8 << 20
	keepPrompts = 500
)

// DefaultDir is where Codex keeps its sessions.
func DefaultDir() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return filepath.Join(d, "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex", "sessions")
}

type session struct {
	offset  int64
	known   bool // session_meta has been read
	skip    bool // not a person's session
	cwd     string
	project string
	repo    string
	active  time.Time // when the file last grew
}

// Reader tails the rollout files under Dir. Poll is safe to call from several goroutines.
type Reader struct {
	Dir  string
	Now  func() time.Time
	Emit func([]event.Event) // called with the lock held, in file order

	mu      sync.Mutex
	files   map[string]*session
	scanned time.Time
	started bool
	prompts map[[32]byte]bool
	promptQ [][32]byte
}

// SawPrompt reports whether this exact prompt was already taken from a log, so the same
// prompt arriving again through Codex's notify hook isn't counted twice.
func (r *Reader) SawPrompt(text string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.prompts[sha256.Sum256([]byte(text))]
}

// Run polls until ctx is done.
func (r *Reader) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		r.Poll()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll reads whatever has been added since the last call.
func (r *Reader) Poll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.files == nil {
		r.files, r.prompts = map[string]*session{}, map[[32]byte]bool{}
	}
	now := r.Now()
	full := !r.started || now.Sub(r.scanned) >= rescanEvery
	if full {
		r.scan(now)
	} else {
		// New sessions start in today's folder: find them without walking everything.
		for _, day := range []time.Time{now, now.AddDate(0, 0, -1), now.UTC()} {
			paths, _ := filepath.Glob(filepath.Join(r.Dir, day.Format("2006"), day.Format("01"), day.Format("02"), "rollout-*.jsonl"))
			for _, p := range paths {
				if r.files[p] == nil {
					r.files[p] = &session{active: now}
				}
			}
		}
	}
	for path, s := range r.files {
		// Between full passes, don't stat years of old sessions every two seconds.
		if full || now.Sub(s.active) < activeFor {
			r.read(path, s, now)
		}
	}
}

// scan walks Dir. On the first pass existing files are marked as already read.
func (r *Reader) scan(now time.Time) {
	filepath.WalkDir(r.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), "rollout-") || !strings.HasSuffix(path, ".jsonl") || r.files[path] != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		s := &session{}
		if !r.started {
			s.offset = info.Size()
		} else if now.Sub(info.ModTime()) > activeFor {
			return nil
		} else {
			s.active = now
		}
		r.files[path] = s
		return nil
	})
	r.started, r.scanned = true, now
}

func (r *Reader) read(path string, s *session, now time.Time) {
	info, err := os.Stat(path)
	if err != nil {
		delete(r.files, path)
		return
	}
	if info.Size() <= s.offset {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	if !s.known {
		// The first line says who the session belongs to, even when we start at the end.
		first, _, ok := nextLine(bufio.NewReader(f))
		if !ok {
			return
		}
		r.line(s, first)
		if !s.known {
			return
		}
	}
	if _, err := f.Seek(s.offset, io.SeekStart); err != nil {
		return
	}
	s.active = now
	br := bufio.NewReaderSize(f, 64<<10)
	var out []event.Event
	for {
		line, n, ok := nextLine(br)
		if !ok {
			break // a half-written line is read next time
		}
		s.offset += n
		for _, e := range r.line(s, line) {
			// A resumed session can bring old lines with it. They are not activity now.
			if now.Sub(e.Time) <= client.MaxSpoolAge {
				out = append(out, e)
			}
		}
	}
	if len(out) > 0 {
		r.Emit(out)
	}
}

// nextLine returns the next complete line and the bytes it took. A line past maxLine is
// consumed but returned empty.
func nextLine(br *bufio.Reader) (line []byte, n int64, ok bool) {
	for {
		part, err := br.ReadSlice('\n')
		n += int64(len(part))
		if len(line) <= maxLine {
			line = append(line, part...)
		}
		switch err {
		case nil:
			if len(line) > maxLine {
				line = nil
			}
			return bytes.TrimSpace(line), n, true
		case bufio.ErrBufferFull:
		default:
			return nil, 0, false
		}
	}
}

type entry struct {
	Time    time.Time `json:"timestamp"`
	Type    string    `json:"type"`
	Payload struct {
		Type         string          `json:"type"`
		Cwd          string          `json:"cwd"`
		Source       json.RawMessage `json:"source"`
		ThreadSource string          `json:"thread_source"`
		Item         struct {
			Type    string `json:"type"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Command  []string `json:"command"`
			Status   string   `json:"status"`
			ExitCode *int     `json:"exit_code"`
			Changes  map[string]struct {
				Content     string `json:"content"`
				UnifiedDiff string `json:"unified_diff"`
				Type        string `json:"type"`
			} `json:"changes"`
		} `json:"item"`
	} `json:"payload"`
}

func (r *Reader) line(s *session, raw []byte) []event.Event {
	var e entry
	if json.Unmarshal(raw, &e) != nil {
		return nil
	}
	p := e.Payload
	if e.Type == "session_meta" {
		if s.known {
			return nil // a forked session copies its parent's header after its own
		}
		s.known = true
		// "codex exec" runs from scripts, and subagents are the agent talking to itself:
		// neither is a person typing. (Codex's notify hook still reports exec, as before.)
		var src string
		notAString := len(p.Source) > 0 && json.Unmarshal(p.Source, &src) != nil
		s.skip = notAString || src == "exec" || (p.ThreadSource != "" && p.ThreadSource != "user")
		s.setCwd(p.Cwd)
		return nil
	}
	if s.skip {
		return nil
	}
	if e.Type == "turn_context" {
		s.setCwd(p.Cwd)
		return nil
	}
	if e.Type != "event_msg" || s.project == "" {
		return nil
	}
	base := event.Event{Time: e.Time, Project: s.project, Repo: s.repo, Harness: "codex", Cwd: s.cwd}
	switch p.Type {
	case "task_complete", "turn_aborted":
		base.Kind = event.Stop
		return []event.Event{base}
	case "item_completed":
	default:
		return nil
	}
	it := p.Item
	switch it.Type {
	case "UserMessage":
		var parts []string
		for _, c := range it.Content {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
		text := strings.Join(parts, "\n")
		if text == "" {
			return nil
		}
		r.remember(text)
		base.Kind, base.PromptText = event.Prompt, text
	case "CommandExecution":
		base.Kind = event.ToolCall
		cmd := strings.Join(it.Command, " ")
		if n := len(it.Command); n == 3 && strings.HasSuffix(it.Command[1], "c") {
			cmd = it.Command[2] // ["bash", "-lc", "go test ./..."]
		}
		pass := it.Status == "completed" && (it.ExitCode == nil || *it.ExitCode == 0)
		if t := hooks.TestRun(base, cmd, pass); t != nil {
			return t
		}
	case "FileChange":
		if it.Status != "completed" {
			return nil
		}
		base.Kind = event.Edit
		for _, c := range it.Changes {
			switch {
			case c.UnifiedDiff != "":
				for _, l := range strings.Split(c.UnifiedDiff, "\n") {
					if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
						base.LinesAdded++
					} else if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") {
						base.LinesRemoved++
					}
				}
			case c.Type == "delete":
				base.LinesRemoved += strings.Count(c.Content, "\n")
			default:
				base.LinesAdded += strings.Count(c.Content, "\n")
			}
		}
	default:
		return nil
	}
	return []event.Event{base}
}

func (s *session) setCwd(cwd string) {
	if cwd == "" || cwd == s.cwd {
		return
	}
	s.cwd, s.project, s.repo = cwd, hooks.ProjectFor(cwd), hooks.RepoFor(cwd)
}

func (r *Reader) remember(text string) {
	h := sha256.Sum256([]byte(text))
	if r.prompts[h] {
		return
	}
	r.prompts[h] = true
	if r.promptQ = append(r.promptQ, h); len(r.promptQ) > keepPrompts {
		delete(r.prompts, r.promptQ[0])
		r.promptQ = r.promptQ[1:]
	}
}
