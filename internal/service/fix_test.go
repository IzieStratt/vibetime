package service

import (
	"encoding/xml"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
)

// The schtasks defaults stop the agent when a laptop goes on battery and kill it after 72 hours.
func TestWindowsTaskXML(t *testing.T) {
	saved := windowsUser
	defer func() { windowsUser = saved }()
	windowsUser = func() string { return `CORP\kid` }
	p, err := For("windows", `C:\Program Files\vibe & co\vibetime.exe`, `C:\Users\kid`)
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		Triggers struct {
			LogonTrigger struct{ UserId string }
		}
		Principals struct {
			Principal struct{ RunLevel string }
		}
		Settings struct {
			DisallowStartIfOnBatteries string
			StopIfGoingOnBatteries     string
			ExecutionTimeLimit         string
			RestartOnFailure           struct{ Interval, Count string }
		}
		Actions struct {
			Exec struct{ Command, Arguments string }
		}
	}
	// encoding/xml can't switch to UTF-16 itself; the declaration is the only non-UTF-8 part.
	body := strings.Replace(p.Content, `encoding="UTF-16"`, `encoding="UTF-8"`, 1)
	if err := xml.Unmarshal([]byte(body), &task); err != nil {
		t.Fatalf("task XML does not parse: %v", err)
	}
	st := task.Settings
	if st.DisallowStartIfOnBatteries != "false" || st.StopIfGoingOnBatteries != "false" || st.ExecutionTimeLimit != "PT0S" ||
		st.RestartOnFailure.Interval == "" || st.RestartOnFailure.Count == "" {
		t.Fatalf("settings %+v", st)
	}
	if task.Actions.Exec.Command != `C:\Program Files\vibe & co\vibetime.exe` || task.Actions.Exec.Arguments != "serve" {
		t.Fatalf("action %+v", task.Actions.Exec)
	}
	if task.Triggers.LogonTrigger.UserId != `CORP\kid` || task.Principals.Principal.RunLevel != "LeastPrivilege" {
		t.Fatalf("trigger/principal %+v %+v", task.Triggers, task.Principals)
	}
	if !p.UTF16 || p.File == "" || !strings.Contains(strings.Join(p.Commands[0], " "), "/XML "+p.File) {
		t.Fatalf("plan %+v", p.Commands)
	}
	windowsUser = func() string { return "" }
	if p, _ := For("windows", `C:\v.exe`, `C:\Users\kid`); strings.Contains(p.Content, "UserId") {
		t.Fatal("empty user must omit UserId")
	}
}

func TestUTF16FileWritten(t *testing.T) {
	saved := Runner
	defer func() { Runner = saved }()
	Runner = func([]string) error { return nil }
	p, _ := For("windows", `C:\v.exe`, t.TempDir())
	if err := apply(p); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p.File)
	if err != nil || len(b) < 4 || b[0] != 0xFF || b[1] != 0xFE {
		t.Fatalf("no UTF-16LE BOM: %v", err)
	}
	u := make([]uint16, (len(b)-2)/2)
	for i := range u {
		u[i] = uint16(b[2+2*i]) | uint16(b[3+2*i])<<8
	}
	if string(utf16.Decode(u)) != p.Content {
		t.Fatal("UTF-16 content does not round-trip")
	}
}

// Homebrew and nix install versioned files behind stable symlinks; the service must point at
// the symlink or it breaks on the next upgrade.
func TestChooseExe(t *testing.T) {
	links := map[string]string{
		"/opt/homebrew/bin/vibetime":               "/opt/homebrew/Caskroom/vibetime/1.2.0/vibetime",
		"/home/kid/.nix-profile/bin/vibetime":      "/nix/store/abc-vibetime-1.2/bin/vibetime",
		"/nix/store/abc-vibetime-1.2/bin/vibetime": "/nix/store/abc-vibetime-1.2/bin/vibetime",
		"/home/kid/Downloads/vt":                   "/home/kid/src/vibetime/vibetime",
		"/usr/local/bin/other":                     "/elsewhere/other",
	}
	resolve := func(p string) (string, error) {
		if r, ok := links[p]; ok {
			return r, nil
		}
		return "", errors.New("missing")
	}
	for _, c := range []struct {
		name  string
		cands []string
		want  string
	}{
		{"homebrew symlink", []string{"/opt/homebrew/bin/vibetime"}, "/opt/homebrew/bin/vibetime"},
		{"linux nix: exe resolved, PATH entry stable", []string{"/nix/store/abc-vibetime-1.2/bin/vibetime", "/home/kid/.nix-profile/bin/vibetime"}, "/home/kid/.nix-profile/bin/vibetime"},
		{"ad-hoc symlink resolves", []string{"/home/kid/Downloads/vt"}, "/home/kid/src/vibetime/vibetime"},
		{"PATH entry pointing elsewhere ignored", []string{"/nix/store/abc-vibetime-1.2/bin/vibetime", "/usr/local/bin/other"}, "/nix/store/abc-vibetime-1.2/bin/vibetime"},
		{"unresolvable falls back to itself", []string{"/x/vibetime"}, "/x/vibetime"},
	} {
		if got := chooseExe(c.cands, resolve, "/home/kid"); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
