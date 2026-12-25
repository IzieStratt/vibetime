package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/control"
)

// captureStdout swaps Stdout for the duration of the test.
func captureStdout(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := Stdout
	Stdout = &out
	t.Cleanup(func() { Stdout = old })
	return &out
}

func TestVersionAndHelpGoToStdout(t *testing.T) {
	out := captureStdout(t)
	old := Version
	Version = "1.2.3"
	defer func() { Version = old }()
	var errb bytes.Buffer
	if code := Run([]string{"version"}, nil, &errb); code != 0 || strings.TrimSpace(out.String()) != "vibetime 1.2.3" {
		t.Fatalf("version: %d stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	for _, h := range []string{"help", "-h", "--help"} {
		out.Reset()
		errb.Reset()
		if code := Run([]string{h}, nil, &errb); code != 0 || !strings.Contains(out.String(), "usage: vibetime") || errb.Len() != 0 {
			t.Fatalf("%s: %d stdout=%q stderr=%q", h, code, out.String(), errb.String())
		}
	}
	out.Reset()
	if code := Run([]string{"wat"}, nil, &errb); code != 2 || out.Len() != 0 {
		t.Fatalf("unknown command: %d stdout=%q", code, out.String())
	}
}

// -h/--help prints usage to stdout, exits 0 and never performs the command.
func TestSubcommandHelpDoesNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("VIBETIME_HOME", home)
	out := captureStdout(t)
	ctl := &control.Store{Dir: home}
	until := time.Now().Add(time.Hour)
	if err := ctl.Pause(until); err != nil {
		t.Fatal(err)
	}
	oldI, oldU := svcInstall, svcUninstall
	svcInstall = func() error { t.Error("service -h installed the service"); return nil }
	svcUninstall = func() error { t.Error("service -h uninstalled the service"); return nil }
	defer func() { svcInstall, svcUninstall = oldI, oldU }()

	cmds := []string{"serve", "hook", "status", "login", "submit", "import-hackatime", "exclude", "pause", "resume", "retention", "forward", "service"}
	for _, c := range cmds {
		for _, h := range []string{"-h", "--help"} {
			out.Reset()
			var errb bytes.Buffer
			done := make(chan int, 1)
			go func() { done <- RunContext(t.Context(), []string{c, h}, strings.NewReader(""), &errb) }()
			select {
			case code := <-done:
				if code != 0 {
					t.Errorf("%s %s: exit %d (stderr %q)", c, h, code, errb.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s %s did not return (it ran the command)", c, h)
			}
			if !strings.Contains(out.String(), "usage: vibetime "+c) {
				t.Errorf("%s %s: stdout %q lacks usage", c, h, out.String())
			}
		}
	}
	cfg, err := ctl.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Paused(time.Now()) || !cfg.PausedUntil.Equal(until.UTC()) && !cfg.PausedUntil.Equal(until) {
		t.Errorf("resume -h / pause -h changed the pause: %v (want %v)", cfg.PausedUntil, until)
	}
	if cfg.Retention() != 14 {
		t.Errorf("retention -h changed retention to %d", cfg.Retention())
	}
	if _, err := os.Stat(filepath.Join(home, "events.db")); err == nil {
		t.Error("serve -h or status -h opened the database")
	}
}

func TestPauseErrorHasOnePrefix(t *testing.T) {
	t.Setenv("VIBETIME_HOME", t.TempDir())
	var errb bytes.Buffer
	if code := Run([]string{"pause", "soon"}, nil, &errb); code != 2 {
		t.Fatalf("exit %d", code)
	}
	if strings.Count(errb.String(), "pause:") != 1 {
		t.Errorf("want exactly one pause: prefix, got %q", errb.String())
	}
}

func TestStatusRejectsNonPositiveDays(t *testing.T) {
	t.Setenv("VIBETIME_HOME", t.TempDir())
	captureStdout(t)
	for _, d := range []string{"0", "-3"} {
		var errb bytes.Buffer
		if code := Run([]string{"status", "-days", d}, nil, &errb); code != 2 || !strings.Contains(errb.String(), "at least 1") {
			t.Errorf("status -days %s: exit %d %q", d, code, errb.String())
		}
	}
	var errb bytes.Buffer
	if code := Run([]string{"status", "-days", "1"}, nil, &errb); code != 0 {
		t.Errorf("status -days 1: exit %d %q", code, errb.String())
	}
}

func TestSubmitValidation(t *testing.T) {
	t.Setenv("VIBETIME_HOME", t.TempDir())
	cases := map[string][]string{
		"missing -repo":  {"-project", "p", "-from", "2026-11-01T00:00:00Z"},
		"from == to":     {"-project", "p", "-repo", "github.com/a/b", "-from", "2026-11-01T00:00:00Z", "-to", "2026-11-01T00:00:00Z"},
		"from after to":  {"-project", "p", "-repo", "github.com/a/b", "-from", "2026-11-02T00:00:00Z", "-to", "2026-11-01T00:00:00Z"},
		"from in future": {"-project", "p", "-repo", "github.com/a/b", "-from", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
	}
	for name, args := range cases {
		var errb bytes.Buffer
		if code := Run(append([]string{"submit"}, args...), nil, &errb); code != 2 {
			t.Errorf("%s: exit %d, want 2 (%q)", name, code, errb.String())
		}
	}
	var errb bytes.Buffer
	Run([]string{"submit", "-project", "p", "-from", "2026-11-01T00:00:00Z"}, nil, &errb)
	if !strings.Contains(errb.String(), "missing -repo") {
		t.Errorf("missing -repo not named: %q", errb.String())
	}
	// Valid arguments get past validation (and stop at the login check).
	errb.Reset()
	if code := Run([]string{"submit", "-project", "p", "-repo", "github.com/a/b", "-from", "2026-11-01T00:00:00Z"}, nil, &errb); code != 1 || !strings.Contains(errb.String(), "not logged in") {
		t.Errorf("valid submit: exit %d %q", code, errb.String())
	}
}

func TestRetentionLimitsAndExitCodes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("VIBETIME_HOME", home)
	captureStdout(t)
	var errb bytes.Buffer
	if code := retention([]string{"36501"}, &errb); code != 2 || !strings.Contains(errb.String(), "36500") {
		t.Fatalf("36501: exit %d %q", code, errb.String())
	}
	if code := retention([]string{"99999999999"}, &errb); code != 2 {
		t.Fatalf("huge: exit %d", code)
	}
	if code := retention([]string{"36500"}, &errb); code != 0 {
		t.Fatalf("36500: exit %d %q", code, errb.String())
	}
	// An unwritable data directory is an I/O failure, not a usage error.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIBETIME_HOME", filepath.Join(file, "sub"))
	if err := (&control.Store{Dir: filepath.Join(file, "sub")}).SetRetention(30); err == nil {
		t.Skip("control store accepted a path under a file on this platform")
	}
	if code := retention([]string{"30"}, &errb); code != 1 {
		t.Fatalf("I/O failure: exit %d, want 1", code)
	}
}

func TestParseFlagsHelpVsError(t *testing.T) {
	out := captureStdout(t)
	var errb bytes.Buffer
	if code := Run([]string{"forward", "-bogus"}, nil, &errb); code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "usage: vibetime forward") {
		t.Fatalf("bad flag: %d stdout=%q stderr=%q", code, out.String(), errb.String())
	}
}
