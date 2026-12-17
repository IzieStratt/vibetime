package fakeinput

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/event"
)

var t0 = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

// feed samples every step seconds for dur; inputAt says when input happened.
func feed(p *Periodic, from time.Time, dur, step time.Duration, inputs []time.Time) (on bool, since time.Time) {
	j := -1
	for now := from; !now.After(from.Add(dur)); now = now.Add(step) {
		for j+1 < len(inputs) && !inputs[j+1].After(now) {
			j++
		}
		if j < 0 {
			continue
		}
		on, since = p.Observe(now, now.Sub(inputs[j]))
	}
	return
}

func every(from time.Time, gap time.Duration, n int, jitter func(i int) time.Duration) []time.Time {
	var out []time.Time
	for i := 0; i < n; i++ {
		t := from.Add(time.Duration(i) * gap)
		if jitter != nil {
			t = t.Add(jitter(i))
		}
		out = append(out, t)
	}
	return out
}

func TestPeriodicFindsJiggler(t *testing.T) {
	var p Periodic
	in := every(t0, 30*time.Second, 10, func(i int) time.Duration { return time.Duration(i%3) * 40 * time.Millisecond })
	on, since := feed(&p, t0, 5*time.Minute, 3*time.Second, in)
	if !on {
		t.Fatal("a 30s beat was not found")
	}
	if since.Sub(t0) > time.Second || t0.Sub(since) > time.Second {
		t.Errorf("since = %v, want the first input %v", since, t0)
	}
}

func TestPeriodicNeedsEnoughBeats(t *testing.T) {
	var p Periodic
	if on, _ := feed(&p, t0, 3*time.Minute, 3*time.Second, every(t0, 30*time.Second, 6, nil)); on {
		t.Error("5 gaps counted as a beat; want 6")
	}
}

func TestPeriodicIgnoresPerson(t *testing.T) {
	var p Periodic
	// someone glancing at the screen and nudging the mouse now and then
	gaps := []int{12, 47, 31, 9, 88, 23, 64, 15, 40, 33, 71, 18}
	in := []time.Time{t0}
	for _, g := range gaps {
		in = append(in, in[len(in)-1].Add(time.Duration(g)*time.Second))
	}
	if on, _ := feed(&p, t0, 10*time.Minute, 3*time.Second, in); on {
		t.Error("irregular input was taken for a beat")
	}
}

func TestPeriodicBrokenByTyping(t *testing.T) {
	var p Periodic
	in := every(t0, 20*time.Second, 9, nil) // beat found by 10:02:00
	last := in[len(in)-1]
	for i := 1; i <= 20; i++ { // then someone types for 20s
		in = append(in, last.Add(time.Duration(i)*time.Second))
	}
	if on, _ := feed(&p, t0, 3*time.Minute+30*time.Second, time.Second, in); on {
		t.Error("the beat outlived someone typing")
	}
}

func TestDetect(t *testing.T) {
	cases := []struct {
		name string
		s    Snapshot
		goos string
		want string
	}{
		{"mac jiggler app", Snapshot{Processes: []string{"/Applications/Jiggler.app/Contents/MacOS/Jiggler"}}, "darwin", JigglerApp},
		{"windows move mouse", Snapshot{Processes: []string{"Move Mouse.exe"}}, "windows", JigglerApp},
		{"windows caffeine", Snapshot{Processes: []string{"caffeine64.exe"}}, "windows", JigglerApp},
		{"mac caffeine only keeps awake", Snapshot{Processes: []string{"Caffeine"}}, "darwin", ""},
		{"gadget", Snapshot{Devices: []Device{{Vendor: 0x1a2c, Name: "USB Mouse Jiggler"}}}, "linux", JigglerDevice},
		{"arduino mouse", Snapshot{Devices: []Device{{Vendor: 0x2341, Product: 0x8036, Name: "Arduino Leonardo"}}}, "darwin", ProgrammableMouse},
		{"uinput mouse", Snapshot{Devices: []Device{{Name: "py-evdev-uinput", Virtual: true}}}, "linux", VirtualPointer},
		{"injected only", Snapshot{HaveMoves: true, Injected: 4}, "windows", InjectedInput},
		{"injected and by hand", Snapshot{HaveMoves: true, Injected: 4, Physical: 300}, "windows", ""},
		{"ordinary mouse", Snapshot{Processes: []string{"Code"}, Devices: []Device{{Vendor: 0x046d, Product: 0xc077, Name: "USB Optical Mouse"}}}, "darwin", ""},
	}
	for _, c := range cases {
		got := strings.Join(Detect(c.s, Known, c.goos), ",")
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestStrong(t *testing.T) {
	if !Strong(JigglerApp) || !Strong(PeriodicInput) || !Strong("my-own") {
		t.Error("jiggler, beat and unknown sources must void presence")
	}
	if Strong(ProgrammableMouse) || Strong(VirtualPointer) {
		t.Error("hobby boards and virtual devices have honest uses: report only")
	}
}

func TestLoadSources(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "fake-input.json"), []byte(`[{"id":"office-gadget","name":"Office jiggler","products":["acme mover"]}]`), 0o600)
	src, err := LoadSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := Detect(Snapshot{Devices: []Device{{Name: "ACME Mover 2"}}}, src, "darwin")
	if strings.Join(got, ",") != "office-gadget" {
		t.Errorf("got %v", got)
	}
}

func TestWatcherBackdatesBeat(t *testing.T) {
	var got []event.Event
	w := &Watcher{Snapshot: func() (Snapshot, error) { return Snapshot{}, nil }, Sources: Known,
		Now: func() time.Time { return t0 }, Emit: func(e event.Event) { got = append(got, e) }}
	in := every(t0, 30*time.Second, 9, nil)
	j := 0
	for now := t0; !now.After(t0.Add(4*time.Minute + 30*time.Second)); now = now.Add(3 * time.Second) {
		for j+1 < len(in) && !in[j+1].After(now) {
			j++
		}
		w.Observe(now, now.Sub(in[j]))
	}
	// beat found at 10:03:00 (6th gap); minutes 10:00 through 10:04 recorded, once each
	if len(got) != 5 {
		t.Fatalf("got %d events, want 5: %v", len(got), got)
	}
	for i, e := range got {
		if e.Kind != event.FakeInput || e.Harness != PeriodicInput || !e.Time.Truncate(time.Minute).Equal(t0.Add(time.Duration(i)*time.Minute)) {
			t.Errorf("event %d = %+v", i, e)
		}
	}
	// a driving agent excuses the beat
	got = nil
	w2 := &Watcher{Snapshot: w.Snapshot, Sources: Known, Now: w.Now, Emit: w.Emit, Excuse: func() bool { return true }}
	j = 0
	for now := t0; !now.After(t0.Add(4 * time.Minute)); now = now.Add(3 * time.Second) {
		for j+1 < len(in) && !in[j+1].After(now) {
			j++
		}
		w2.Observe(now, now.Sub(in[j]))
	}
	if len(got) != 0 {
		t.Errorf("excused beat recorded %d events", len(got))
	}
}

func TestWatcherTick(t *testing.T) {
	var got []event.Event
	now := t0
	w := &Watcher{Snapshot: func() (Snapshot, error) {
		return Snapshot{Devices: []Device{{Name: "Mouse Jiggler MJ-3"}}}, nil
	}, Processes: func() ([]string, error) { return []string{"Jiggler"}, nil }, Sources: Known,
		Now: func() time.Time { return now }, Emit: func(e event.Event) { got = append(got, e) }}
	w.Tick()
	now = now.Add(15 * time.Second)
	w.Tick() // same minute: nothing new
	if len(got) != 2 || got[0].Harness != JigglerApp || got[1].Harness != JigglerDevice {
		t.Fatalf("got %+v", got)
	}
	if err := got[0].Validate(); err != nil {
		t.Errorf("FakeInput needs no project: %v", err)
	}
}
