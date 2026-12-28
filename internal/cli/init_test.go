package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IzieStratt/vibetime/internal/syncer"
)

func TestInitSignsInStartsAndSetsUp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("VIBETIME_HOME", filepath.Join(home, "data"))
	for _, v := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "COPILOT_HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(v, "")
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"handle":"ada"}`)) }))
	defer ts.Close()

	started, opened := 0, ""
	oldInstall, oldOpen, oldOut := installService, openBrowser, Stdout
	defer func() { installService, openBrowser, Stdout = oldInstall, oldOpen, oldOut }()
	installService = func() error { started++; return nil }
	openBrowser = func(u string) { opened = u }
	var out, errs bytes.Buffer
	Stdout = &out

	// One piped stdin answers both prompts: the pasted command, then "y" for setup.
	in := strings.NewReader("vibetime login -server x -token vt_abc123\ny\n")
	if code := Run([]string{"init", "-server", ts.URL + "/"}, in, &errs); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out.String(), errs.String())
	}
	cfg, err := syncer.LoadConfig(filepath.Join(home, "data"))
	if err != nil || cfg.Server != ts.URL || cfg.Token != "vt_abc123" {
		t.Fatalf("config %+v %v", cfg, err)
	}
	if started != 1 || opened != ts.URL+"/auth/login" {
		t.Fatalf("started %d opened %q", started, opened)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json")); !strings.Contains(string(b), "hook claude-code") {
		t.Fatalf("not set up: %s", b)
	}
}
