package history

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Lines shaped like the ones Claude Code 2.1 writes.
const claudeLog = `{"type":"queue-operation","timestamp":"2026-12-01T12:00:00Z"}
{"type":"user","uuid":"a","timestamp":"2026-12-01T12:00:00Z","cwd":"/x/proj","entrypoint":"cli","message":{"role":"user","content":"add a parser for the config file"}}
{"type":"user","uuid":"m","timestamp":"2026-12-01T12:00:01Z","cwd":"/x/proj","entrypoint":"cli","isMeta":true,"message":{"content":"<local-command-caveat>x"}}
{"type":"user","uuid":"c","timestamp":"2026-12-01T12:00:02Z","cwd":"/x/proj","entrypoint":"cli","message":{"content":"<command-name>/clear</command-name>"}}
{"type":"user","uuid":"t","timestamp":"2026-12-01T12:00:05Z","cwd":"/x/proj","entrypoint":"cli","toolUseResult":{},"message":{"content":[{"type":"tool_result"}]}}
{"type":"assistant","uuid":"b","timestamp":"2026-12-01T12:03:00Z","cwd":"/x/proj","entrypoint":"cli","message":{"stop_reason":"end_turn","content":[]}}
`

func TestClaude(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "p", "s.jsonl"), claudeLog)
	write(t, filepath.Join(dir, "p", "resumed.jsonl"), claudeLog) // copied lines count once
	write(t, filepath.Join(dir, "p", "s", "subagents", "a.jsonl"), claudeLog)
	write(t, filepath.Join(dir, "p", "scripted.jsonl"), `{"type":"user","uuid":"z","timestamp":"2026-12-01T13:00:00Z","cwd":"/x/proj","entrypoint":"sdk-cli","message":{"content":"from a script"}}`)
	evs := Claude(dir)
	if len(evs) != 2 {
		t.Fatalf("%d %+v", len(evs), evs)
	}
	days := Days(evs, time.UTC, time.Time{}, nil)
	if len(days) != 1 || days[0].Seconds != 180 || days[0].Project != "proj" || days[0].Date != "2026-12-01" {
		t.Fatalf("%+v", days)
	}
	if got := Days(evs, time.UTC, time.Time{}, map[string]bool{"2026-12-01": true}); len(got) != 0 {
		t.Fatalf("recorded days must be skipped: %+v", got)
	}
}

func TestCodex(t *testing.T) {
	dir := t.TempDir()
	meta := `{"timestamp":"2026-12-01T12:00:00Z","type":"session_meta","payload":{"cwd":"/x/proj","source":"cli"}}` + "\n"
	write(t, filepath.Join(dir, "2026", "rollout-a.jsonl"), meta+
		`{"timestamp":"2026-12-01T12:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"fix it"}}
{"timestamp":"2026-12-01T12:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"text":"fix it"}]}}}
{"timestamp":"2026-12-01T12:02:01Z","type":"event_msg","payload":{"type":"task_complete"}}
`)
	write(t, filepath.Join(dir, "2026", "rollout-exec.jsonl"), `{"timestamp":"2026-12-01T13:00:00Z","type":"session_meta","payload":{"cwd":"/x/proj","source":"exec"}}
{"timestamp":"2026-12-01T13:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"scripted"}}
`)
	if evs := Codex(dir); len(evs) != 2 {
		t.Fatalf("%d %+v", len(evs), evs)
	}
}
