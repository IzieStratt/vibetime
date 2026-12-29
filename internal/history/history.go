// Package history reads the session logs Claude Code and Codex already keep, so time from
// before vibetime was installed can be imported. Prompt text is only used in memory (its
// length affects how much watching counts) and never leaves this computer.
package history

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/IzieStratt/vibetime/internal/codexlog"
	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/hooks"
)

const maxLine = 8 << 20

// ClaudeDir is where Claude Code keeps its transcripts.
func ClaudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "projects")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "projects")
}

type claudeLine struct {
	Type             string    `json:"type"`
	UUID             string    `json:"uuid"`
	Time             time.Time `json:"timestamp"`
	Cwd              string    `json:"cwd"`
	Entrypoint       string    `json:"entrypoint"`
	IsSidechain      bool      `json:"isSidechain"`
	IsMeta           bool      `json:"isMeta"`
	IsCompactSummary bool      `json:"isCompactSummary"`
	ToolUseResult    any       `json:"toolUseResult"`
	Origin           *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Message struct {
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stop_reason"`
	} `json:"message"`
}

// text is what a person typed, or "" for tool results and the harness's own messages.
func (l claudeLine) text() string {
	if l.IsMeta || l.IsCompactSummary || l.ToolUseResult != nil || (l.Origin != nil && l.Origin.Kind != "human") {
		return ""
	}
	var s string
	if json.Unmarshal(l.Message.Content, &s) != nil {
		var blocks []struct{ Type, Text string }
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			return ""
		}
		var parts []string
		for _, b := range blocks {
			if b.Type == "tool_result" {
				return ""
			}
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
		s = strings.Join(parts, "\n")
	}
	s = strings.TrimSpace(s)
	// "<command-name>", "<task-notification>" and the like are written by Claude Code.
	if strings.HasPrefix(s, "<") || strings.HasPrefix(s, "[Request interrupted") {
		return ""
	}
	return s
}

// Claude returns the prompts and finished turns in the transcripts under dir. Scripted
// sessions (claude -p, the SDK) and subagents are skipped: nobody was typing.
func Claude(dir string) []event.Event {
	var out []event.Event
	seen := map[string]bool{} // resumed sessions copy earlier lines
	projects := map[string]string{}
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "subagents" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		eachLine(path, func(raw []byte) {
			var l claudeLine
			if json.Unmarshal(raw, &l) != nil || l.Time.IsZero() || l.Cwd == "" || l.IsSidechain ||
				strings.HasPrefix(l.Entrypoint, "sdk") || seen[l.UUID] {
				return
			}
			seen[l.UUID] = l.UUID != ""
			if projects[l.Cwd] == "" {
				projects[l.Cwd] = hooks.ProjectFor(l.Cwd)
			}
			e := event.Event{Time: l.Time, Project: projects[l.Cwd], Harness: "claude-code", Cwd: l.Cwd}
			switch {
			case l.Type == "user":
				if e.PromptText = l.text(); e.PromptText == "" {
					return
				}
				e.Kind = event.Prompt
			case l.Type == "assistant" && l.Message.StopReason == "end_turn":
				e.Kind = event.Stop
			default:
				return
			}
			out = append(out, e)
		})
		return nil
	})
	return out
}

// Codex returns the prompts and finished turns in the rollout logs under dir.
func Codex(dir string) []event.Event {
	var out []event.Event
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), "rollout-") || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		var p codexlog.Parser
		eachLine(path, func(raw []byte) { out = append(out, p.Line(raw)...) })
		return nil
	})
	return out
}

// eachLine calls f for every line of the file, skipping absurdly long ones.
func eachLine(path string, f func([]byte)) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	br := bufio.NewReaderSize(file, 64<<10)
	var line []byte
	for {
		part, err := br.ReadSlice('\n')
		if len(line) <= maxLine {
			line = append(line, part...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if len(line) > 0 && len(line) <= maxLine {
			f(line)
		}
		line = line[:0]
		if err != nil {
			return
		}
	}
}
