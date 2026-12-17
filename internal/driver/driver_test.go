package driver

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/event"
)

const pmsetOut = `Assertion status system-wide:
   BackgroundTask                 0
   PreventUserIdleDisplaySleep    1
Listed by owning process:
   pid 412(coreaudiod): [0x0000a1b20001] 00:12:01 PreventUserIdleSystemSleep named: "com.apple.audio.context"
   pid 712(SkyComputerUseService): [0x0000a1b20002] 00:00:05 PreventUserIdleDisplaySleep named: "Computer Use display sleep prevention"
   pid 950(caffeinate): [0x0000a1b20003] 00:00:01 PreventUserIdleDisplaySleep named: "caffeinate command-line tool"
Kernel Assertions: 0x4=USB
`

func TestParsePmset(t *testing.T) {
	got := parsePmset(pmsetOut)
	want := []Assertion{
		{"coreaudiod", "com.apple.audio.context"},
		{"SkyComputerUseService", "Computer Use display sleep prevention"},
		{"caffeinate", "caffeinate command-line tool"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%#v", got)
	}
}

func TestParseInhibit(t *testing.T) {
	out := "GNOME Shell  1000  izie  2100  gnome-shell  sleep  GNOME needs to lock the screen  delay\n" +
		"agentd  1000  izie  3300  agentd  idle  Computer use session  block\n"
	got := parseInhibit(out)
	if len(got) != 2 || got[1].Owner != "agentd" || got[1].Name != "agentd Computer use session" {
		t.Fatalf("%#v", got)
	}
}

func TestDetect(t *testing.T) {
	quiet := Snapshot{Processes: []string{"/System/Library/CoreServices/Finder.app/Contents/MacOS/Finder"},
		Assertions: []Assertion{{"coreaudiod", "com.apple.audio.context"}}}
	if ids := Detect(quiet, Known); len(ids) != 0 {
		t.Fatal("quiet system detected as driving:", ids)
	}
	codex := Snapshot{Assertions: parsePmset(pmsetOut)}
	if ids := Detect(codex, Known); !reflect.DeepEqual(ids, []string{"codex-computer-use", "computer-use"}) {
		t.Fatal(ids)
	}
	sky := Snapshot{Assertions: []Assertion{{"Skydive", "Skydive session"}}}
	if ids := Detect(sky, Known); !reflect.DeepEqual(ids, []string{"skydive"}) {
		t.Fatal(ids)
	}
	// The Skydive app being open is not driving: only its assertion counts.
	if ids := Detect(Snapshot{Processes: []string{"/Applications/Skydive.app/Contents/MacOS/Skydive"}}, Known); len(ids) != 0 {
		t.Fatal(ids)
	}
	// Process rules match the executable's base name on any OS, with or without .exe.
	custom := []Agent{{ID: "uitars", Processes: []string{"UI-TARS"}}}
	if ids := Detect(Snapshot{Processes: []string{`C:\Program Files\UI-TARS\UI-TARS.exe`}}, custom); len(ids) != 1 {
		t.Fatal("windows path")
	}
	if ids := Detect(Snapshot{Processes: []string{"ui-tars"}}, custom); len(ids) != 1 {
		t.Fatal("linux comm")
	}
}

func TestLoadAgents(t *testing.T) {
	dir := t.TempDir()
	if a, err := LoadAgents(dir); err != nil || len(a) != len(Known) {
		t.Fatal(a, err)
	}
	os.WriteFile(filepath.Join(dir, "agents.json"), []byte(`[{"id":"skydive","name":"Sky","processes":["Skydive"]},{"id":"mine","assertion_owners":["caffeinate"]},{"name":"no id"}]`), 0o600)
	a, err := LoadAgents(dir)
	if err != nil || len(a) != len(Known)+1 {
		t.Fatal(a, err)
	}
	for _, x := range a {
		if x.ID == "skydive" && x.Name != "Sky" {
			t.Fatal("not replaced")
		}
	}
	if ids := Detect(Snapshot{Assertions: parsePmset(pmsetOut)}, a); ids[len(ids)-1] != "mine" {
		t.Fatal(ids)
	}
	os.WriteFile(filepath.Join(dir, "agents.json"), []byte(`{broken`), 0o600)
	if a, err := LoadAgents(dir); err == nil || len(a) != len(Known) {
		t.Fatal("broken file should fall back to the built-in list with an error")
	}
	if DisplayName("skydive") != "Skydive" || DisplayName("mine") != "mine" {
		t.Fatal("names")
	}
}

func TestWatcher(t *testing.T) {
	now := time.Unix(60_000, 0)
	driving := true
	var got []event.Event
	w := &Watcher{
		Snapshot: func() (Snapshot, error) {
			if driving {
				return Snapshot{Assertions: []Assertion{{"Skydive", "x"}}}, nil
			}
			return Snapshot{}, nil
		},
		Agents: Known, Now: func() time.Time { return now }, Emit: func(e event.Event) { got = append(got, e) },
	}
	if w.Driving() {
		t.Fatal("driving before any poll")
	}
	w.Tick()
	now = now.Add(15 * time.Second)
	w.Tick() // same minute: no second event
	if len(got) != 1 || got[0].Kind != event.AgentDriving || got[0].Harness != "skydive" || !w.Driving() {
		t.Fatalf("%+v", got)
	}
	if err := got[0].Validate(); err != nil || !got[0].Kind.Internal() {
		t.Fatal("agent_driving must validate without a project and be internal", err)
	}
	now = now.Add(time.Minute)
	w.Tick()
	if len(got) != 2 {
		t.Fatal("one event per minute")
	}
	driving = false
	now = now.Add(30 * time.Second)
	w.Tick()
	if !w.Driving() {
		t.Fatal("hangover: input just after the session is still the agent's")
	}
	now = now.Add(Hangover)
	if w.Driving() {
		t.Fatal("still driving after the hangover")
	}
}
