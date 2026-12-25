// Package fakeinput notices input that keeps the computer looking used while nobody is there:
// mouse-jiggler apps and scripts, plug-in jiggler gadgets, and input that arrives on a fixed
// beat.
//
// The OS idle counter that presence reads can't tell a jiggler from a hand on the mouse. So
// while fake input is seen, the agent records FakeInput events and attend stops treating the
// presence watcher's Active events as proof that someone was there. Editor activity, edits and
// prompts still count on their own: someone who types with a jiggler plugged in still earns
// that time, but a jiggler no longer stretches it.
//
// It reads the process list, the list of connected pointing devices (vendor, product and name)
// and the times of the last input that presence already samples. On Windows it also counts
// mouse moves that Windows marks as injected by software (never where the pointer went).
// It never reads keys, window contents or the screen.
package fakeinput

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/IzieStratt/vibetime/internal/event"
)

// Built-in source IDs, recorded as the FakeInput event's harness.
const (
	JigglerApp        = "jiggler-app"        // a mouse-jiggler program is running
	JigglerDevice     = "jiggler-device"     // a pointing device that names itself a jiggler
	ProgrammableMouse = "programmable-mouse" // a hobby board (Arduino, Pico, ...) acting as a mouse
	VirtualPointer    = "virtual-pointer"    // a pointing device made by software (uinput and the like)
	InjectedInput     = "injected-input"     // Windows: only software-injected mouse moves, none by hand
	PeriodicInput     = "periodic-input"     // input on a fixed beat, nothing in between
)

// Source describes one kind of fake input.
type Source struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Weak sources are reported but don't void presence: they have common honest uses.
	Weak bool `json:"weak,omitempty"`
	// OS limits the source to these GOOS values (empty: all).
	OS []string `json:"os,omitempty"`
	// Processes: a running process whose name contains one of these (case-insensitive).
	Processes []string `json:"processes,omitempty"`
	// Products: a pointing device whose product name contains one of these.
	Products []string `json:"products,omitempty"`
	// Vendors: a pointing device with one of these USB vendor IDs.
	Vendors []uint16 `json:"vendors,omitempty"`
	// Virtual: any pointing device made by software.
	Virtual bool `json:"virtual,omitempty"`
}

// Known is the built-in list. Users add more in fake-input.json (see LoadSources).
var Known = []Source{
	{ID: JigglerApp, Name: "Mouse jiggler app",
		Processes: []string{"jiggl", "mousemove", "mouse mover", "mouse-mover", "move mouse", "movemouse"}},
	// Caffeine for Windows presses a key every minute. The Mac and Linux apps of that name
	// only keep the display awake, which resets nothing.
	{ID: JigglerApp, Name: "Mouse jiggler app", OS: []string{"windows"}, Processes: []string{"caffeine"}},
	{ID: JigglerDevice, Name: "Mouse jiggler device",
		Products: []string{"jiggl", "mouse mover", "mousemover", "mouse-mover", "wiggler"}},
	// Hobby boards that are easy to program as a mouse. Developers plug these in for honest
	// reasons, so they only show up in the report.
	{ID: ProgrammableMouse, Name: "Programmable board acting as a mouse", Weak: true,
		Vendors: []uint16{0x2341, 0x2a03 /* Arduino */, 0x239a /* Adafruit */, 0x2e8a, /* Raspberry Pi */
			0x16c0 /* Teensy, Digispark */, 0x303a /* Espressif */, 0x1b4f /* SparkFun */}},
	// Remappers, remote-control tools and game launchers make these too.
	{ID: VirtualPointer, Name: "Software-made pointing device", Weak: true, Virtual: true},
	{ID: InjectedInput, Name: "Mouse moved only by software"},
	{ID: PeriodicInput, Name: "Input on a fixed beat"},
}

// DisplayName returns the built-in name for a source ID, or the ID itself.
func DisplayName(id string) string {
	for _, s := range Known {
		if s.ID == id {
			return s.Name
		}
	}
	return id
}

// Strong reports whether a FakeInput event with this source voids presence. Unknown IDs (from
// a user's fake-input.json) are strong unless that file marks them weak; attend only sees the
// built-in list, so it treats them as strong.
func Strong(id string) bool {
	for _, s := range Known {
		if s.ID == id {
			return !s.Weak
		}
	}
	return true
}

// Device is one connected pointing device.
type Device struct {
	Vendor  uint16
	Product uint16
	Name    string
	Virtual bool
}

// Snapshot is what one poll saw.
type Snapshot struct {
	Processes []string
	Devices   []Device
	// Windows only: mouse moves since the last poll that software injected, and that came
	// from a real device. HaveMoves is false where this isn't measured.
	Injected, Physical int64
	HaveMoves          bool
}

// SnapshotFunc reads the system (see fakeinput_<os>.go). Processes come from elsewhere.
type SnapshotFunc func() (Snapshot, error)

// System is the platform implementation.
var System SnapshotFunc = systemSnapshot

func lower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func forOS(s Source, goos string) bool {
	if len(s.OS) == 0 {
		return true
	}
	for _, o := range s.OS {
		if o == goos {
			return true
		}
	}
	return false
}

// Detect returns the source IDs that s shows, at most once each, in sources' order.
func Detect(s Snapshot, sources []Source, goos string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, src := range sources {
		if src.ID == "" || seen[src.ID] || !forOS(src, goos) {
			continue
		}
		if matches(src, s) {
			add(src.ID)
		}
	}
	return out
}

func containsAny(s string, subs []string) bool {
	s = lower(s)
	for _, sub := range subs {
		if sub = lower(sub); sub != "" && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func matches(src Source, s Snapshot) bool {
	for _, p := range s.Processes {
		if containsAny(filepath.Base(strings.ReplaceAll(p, `\`, "/")), src.Processes) {
			return true
		}
	}
	for _, d := range s.Devices {
		if containsAny(d.Name, src.Products) || (src.Virtual && d.Virtual) {
			return true
		}
		for _, v := range src.Vendors {
			if d.Vendor == v && !d.Virtual {
				return true
			}
		}
	}
	if src.ID == InjectedInput && s.HaveMoves && s.Injected > 0 && s.Physical == 0 {
		return true
	}
	return false
}

// LoadSources returns Known plus the sources listed in dir/fake-input.json, if it exists.
// A broken file is reported and ignored.
func LoadSources(dir string) ([]Source, error) {
	sources := append([]Source(nil), Known...)
	b, err := os.ReadFile(filepath.Join(dir, "fake-input.json"))
	if os.IsNotExist(err) {
		return sources, nil
	}
	if err != nil {
		return sources, err
	}
	var extra []Source
	if err := json.Unmarshal(b, &extra); err != nil {
		return sources, err
	}
	for _, e := range extra {
		if e.ID != "" {
			sources = append(sources, e)
		}
	}
	return sources, nil
}

// Watcher polls the system, watches the beat of presence samples, and records one FakeInput
// event per source per minute while fake input is seen.
type Watcher struct {
	Snapshot  SnapshotFunc
	Processes func() ([]string, error)
	Sources   []Source
	Interval  time.Duration
	Now       func() time.Time
	Emit      func(event.Event)
	// Excuse, if set and true, means a computer-use agent is driving (package driver): its
	// injected and steady input is agent time, recorded there, not fake input.
	Excuse func() bool

	mu       sync.Mutex
	periodic Periodic
	lastMin  map[string]time.Time
}

func (w *Watcher) excused() bool { return w.Excuse != nil && w.Excuse() }

// emitLocked returns the events for id from..to, one per minute not yet recorded.
func (w *Watcher) emitLocked(id string, from, to time.Time) []event.Event {
	if w.lastMin == nil {
		w.lastMin = map[string]time.Time{}
	}
	var out []event.Event
	for m := from.Truncate(time.Minute); !m.After(to); m = m.Add(time.Minute) {
		if !m.After(w.lastMin[id]) {
			continue
		}
		t := m
		if t.Before(from) {
			t = from
		}
		if m.Equal(to.Truncate(time.Minute)) {
			t = to
		}
		w.lastMin[id] = m
		out = append(out, event.Event{Time: t, Kind: event.FakeInput, Harness: id})
	}
	return out
}

// Tick polls once; exported for tests.
func (w *Watcher) Tick() {
	s, err := w.Snapshot()
	if err != nil {
		s = Snapshot{}
	}
	if w.Processes != nil {
		if ps, err := w.Processes(); err == nil {
			s.Processes = ps
		}
	}
	ids := Detect(s, w.Sources, runtime.GOOS)
	excused := w.excused()
	now := w.Now()
	w.mu.Lock()
	var emit []event.Event
	for _, id := range ids {
		if id == InjectedInput && excused {
			continue
		}
		emit = append(emit, w.emitLocked(id, now, now)...)
	}
	w.mu.Unlock()
	for _, e := range emit {
		w.Emit(e)
	}
}

// Observe takes one presence sample (time since the last input). Once the inputs fall on a
// fixed beat, it records PeriodicInput from the start of that beat.
func (w *Watcher) Observe(now time.Time, idle time.Duration) {
	w.mu.Lock()
	on, since := w.periodic.Observe(now, idle)
	var emit []event.Event
	if on && !w.excused() {
		emit = w.emitLocked(PeriodicInput, since, now)
	}
	w.mu.Unlock()
	for _, e := range emit {
		w.Emit(e)
	}
}

// Run ticks right away, then every Interval, until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	startHook()
	w.Tick()
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Tick()
		}
	}
}
