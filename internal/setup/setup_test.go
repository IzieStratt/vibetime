package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testEnv(t *testing.T) Env {
	home := t.TempDir()
	return Env{Home: home, Getenv: func(string) string { return "" }, Command: "/opt/my apps/vibetime", GOOS: "linux"}
}

func tool(t *testing.T, env Env, name string) Tool {
	for _, x := range Tools(env) {
		if x.Name == name {
			return x
		}
	}
	t.Fatalf("no tool %s", name)
	return Tool{}
}

func write(t *testing.T, path, s string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func apply(t *testing.T, x Tool, env Env, remove bool) string {
	c, err := x.Plan(env, remove)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Apply(c); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(x.File)
	return string(b)
}

func TestEveryToolInstallsOnceAndRemoves(t *testing.T) {
	env := testEnv(t)
	for _, x := range Tools(env) {
		if got := apply(t, x, env, false); !strings.Contains(got, "vibetime") {
			t.Errorf("%s: %q", x.Name, got)
		}
		if st, err := x.State(env); err != nil || st != "set up" {
			t.Errorf("%s state %q %v", x.Name, st, err)
		}
		if got := apply(t, x, env, true); strings.Contains(got, "hook "+x.Name) {
			t.Errorf("%s left behind: %s", x.Name, got)
		}
		if st, err := x.State(env); err != nil || st != "not set up" {
			t.Errorf("%s state after remove %q %v", x.Name, st, err)
		}
	}
}

func TestMergeKeepsOtherSettings(t *testing.T) {
	env := testEnv(t)
	x := tool(t, env, "claude-code")
	orig := `{"big":12345678901234567890,"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"},{"type":"command","command":"vibetime hook claude-code"}]}]}}`
	write(t, x.File, orig)
	if st, _ := x.State(env); st != "out of date" {
		t.Fatalf("state %q", st)
	}
	got := apply(t, x, env, false)
	for _, want := range []string{"12345678901234567890", "say done", `'/opt/my apps/vibetime' hook claude-code`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, `"vibetime hook`) {
		t.Errorf("old entry kept, events would double: %s", got)
	}
	if bak, _ := os.ReadFile(x.File + ".vibetime.bak"); string(bak) != orig {
		t.Errorf("backup %q", bak)
	}
	got = apply(t, x, env, true)
	if !strings.Contains(got, "say done") || strings.Contains(got, "vibetime") {
		t.Errorf("after remove: %s", got)
	}
}

func TestUnreadableAndForeignFilesAreLeftAlone(t *testing.T) {
	env := testEnv(t)
	for name, content := range map[string]string{
		"gemini-cli": "// comment\n{}",
		"cursor":     `{"hooks":[]}`,
		"augment":    `{"hooks":{"Stop":"x"}}`,
		"codex":      "notify = [\"notify-send\"]\n",
	} {
		x := tool(t, env, name)
		write(t, x.File, content)
		if _, err := x.Plan(env, false); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	x := tool(t, env, "amp")
	write(t, x.File, "someone else's plugin")
	if c, _ := x.Plan(env, true); c.Changed {
		t.Error("would delete a file that isn't ours")
	}
}

func TestCodexNotifyStaysAboveTables(t *testing.T) {
	env := testEnv(t)
	x := tool(t, env, "codex")
	write(t, x.File, "[profiles.a]\nnotify = [\"other\"]\n")
	got := apply(t, x, env, false)
	if !strings.HasPrefix(got, `notify = ["/opt/my apps/vibetime", "hook", "codex"]`+"\n[profiles.a]") {
		t.Fatalf("%q", got)
	}
	if got = apply(t, x, env, true); got != "[profiles.a]\nnotify = [\"other\"]\n" {
		t.Fatalf("after remove %q", got)
	}
}
