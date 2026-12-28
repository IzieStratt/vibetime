package codexlog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/event"
)

// testdata/rollout.jsonl is a log written by Codex CLI 0.180.0, instructions removed.
func fixture(t *testing.T) []string {
	b, err := os.ReadFile("testdata/rollout.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return strings.SplitAfter(strings.TrimSpace(string(b))+"\n", "\n")
}

func appendTo(t *testing.T, path, s string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (*Reader, *[]event.Event, string) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 28, 20, 49, 0, 0, time.UTC)
	got := &[]event.Event{}
	r := &Reader{Dir: dir, Now: func() time.Time { return now }, Emit: func(e []event.Event) { *got = append(*got, e...) }}
	day := filepath.Join(dir, "2026", "12", "28")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	return r, got, filepath.Join(day, "rollout-test.jsonl")
}

func TestReadsARealInteractiveSession(t *testing.T) {
	r, got, path := setup(t)
	r.Poll()
	log := strings.Join(fixture(t), "")
	// The fixture was recorded with "codex exec"; an interactive session says "cli".
	log = strings.Replace(log, `"source":"exec"`, `"source":"cli"`, 1)
	cut := strings.Index(log, `"CommandExecution"`)
	appendTo(t, path, log[:cut]) // ends mid-line
	r.Poll()
	appendTo(t, path, log[cut:])
	r.Poll()
	r.Poll()

	var kinds []string
	for _, e := range *got {
		kinds = append(kinds, string(e.Kind))
		if e.Harness != "codex" || e.Project != "proj" || e.Validate() != nil {
			t.Errorf("%+v", e)
		}
	}
	if s := strings.Join(kinds, " "); s != "prompt test_run edit stop" {
		t.Fatalf("got %q", s)
	}
	if p := (*got)[0]; p.PromptText != "Run the tests then add a file" || !r.SawPrompt(p.PromptText) {
		t.Errorf("prompt %+v", p)
	}
	if tr := (*got)[1]; tr.Pass == nil || *tr.Pass {
		t.Errorf("test run should have failed: %+v", tr)
	}
	if ed := (*got)[2]; ed.LinesAdded != 2 || ed.Human {
		t.Errorf("edit %+v", ed)
	}
}

func TestSkipsScriptedRunsSubagentsAndHistory(t *testing.T) {
	r, got, path := setup(t)
	lines := fixture(t)
	r.Poll()
	appendTo(t, path, strings.Join(lines, "")) // source "exec"
	r.Poll()
	sub := strings.Replace(strings.Join(lines, ""), `"source":"exec"`, `"source":{"subagent":"review"}`, 1)
	appendTo(t, filepath.Join(filepath.Dir(path), "rollout-sub.jsonl"), sub)
	r.Poll()
	if len(*got) != 0 {
		t.Fatalf("got %+v", *got)
	}

	// A session already on disk when the agent starts: only what is added later counts.
	r2, got2, path2 := setup(t)
	log := strings.Replace(strings.Join(lines, ""), `"source":"exec"`, `"source":"cli"`, 1)
	appendTo(t, path2, log)
	r2.Poll()
	if len(*got2) != 0 {
		t.Fatalf("history imported: %+v", *got2)
	}
	appendTo(t, path2, lines[len(lines)-2]) // the last line: task_complete
	r2.scanned = time.Time{}                // the next full pass, which looks at quiet files again
	r2.Poll()
	if len(*got2) != 1 || (*got2)[0].Kind != event.Stop {
		t.Fatalf("got %+v", *got2)
	}
}
