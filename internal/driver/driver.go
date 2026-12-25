// Package driver notices when a computer-use agent (OpenAI Skydive, Codex Computer Use and
// others like them) is driving the computer with synthetic mouse and keyboard input.
//
// Synthetic input resets the OS idle counter that presence reads, and an agent typing into an
// editor makes its plugin send heartbeats. Without this package that time would look like a
// human at the keyboard. While an agent drives, the agent records AgentDriving events, the
// presence watcher records no Active events, and attend counts the time as agent time.
//
// It only reads the process list and the system's list of power assertions (Linux: sleep
// inhibitors). It never reads input, window contents or the screen.
package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/IzieStratt/vibetime/internal/event"
)

// Agent describes how to recognize one computer-use agent while it drives.
type Agent struct {
	ID   string `json:"id"`   // recorded as the event's harness, e.g. "skydive"
	Name string `json:"name"` // shown in reports
	// AssertionOwners: a power assertion (or sleep inhibitor) held by one of these processes
	// means a session is running. Matched case-insensitively against the process name.
	AssertionOwners []string `json:"assertion_owners,omitempty"`
	// AssertionNames: a power assertion whose name or reason contains one of these means a
	// session is running, whoever holds it.
	AssertionNames []string `json:"assertion_names,omitempty"`
	// Processes: one of these processes running means a session is running. Only for agents
	// whose process exists just while they drive (not a menu-bar app that is always open).
	Processes []string `json:"processes,omitempty"`
}

// Known is the built-in list. Users add more in agents.json (see LoadAgents).
var Known = []Agent{
	{ID: "codex-computer-use", Name: "Codex Computer Use",
		AssertionOwners: []string{"SkyComputerUseService"},
		AssertionNames:  []string{"Computer Use display sleep prevention"}},
	// Skydive's app and helper stay open between sessions, so only an assertion they hold counts.
	// Not yet checked against a live session: adjust once one has been measured.
	{ID: "skydive", Name: "Skydive",
		AssertionOwners: []string{"Skydive", "SkydiveHelper"}},
	// Any other agent that names what it is doing when it keeps the display awake.
	{ID: "computer-use", Name: "Computer use (other agent)",
		AssertionNames: []string{"computer use", "computer-use", "computeruse"}},
}

// DisplayName returns the built-in name for an agent ID, or the ID itself.
func DisplayName(id string) string {
	for _, a := range Known {
		if a.ID == id {
			return a.Name
		}
	}
	return id
}

// Assertion is one entry of the system's power assertion or sleep inhibitor list.
type Assertion struct {
	Owner string // process name
	Name  string // assertion name or inhibitor reason
}

// Snapshot is what one poll saw.
type Snapshot struct {
	Processes  []string
	Assertions []Assertion
}

// SnapshotFunc reads the system (see driver_<os>.go).
type SnapshotFunc func() (Snapshot, error)

// System is the platform implementation.
var System SnapshotFunc = systemSnapshot

func procName(p string) string {
	p = filepath.Base(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"))
	return strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(p, ".exe"), ".EXE"))
}

// Detect returns the IDs of the agents that s shows driving, in agents' order, at most once each.
func Detect(s Snapshot, agents []Agent) []string {
	procs := map[string]bool{}
	for _, p := range s.Processes {
		procs[procName(p)] = true
	}
	var out []string
	for _, a := range agents {
		if matches(a, s, procs) {
			out = append(out, a.ID)
		}
	}
	return out
}

func matches(a Agent, s Snapshot, procs map[string]bool) bool {
	for _, p := range a.Processes {
		if procs[procName(p)] {
			return true
		}
	}
	for _, as := range s.Assertions {
		owner, name := procName(as.Owner), strings.ToLower(as.Name)
		for _, o := range a.AssertionOwners {
			if owner != "" && owner == procName(o) {
				return true
			}
		}
		for _, n := range a.AssertionNames {
			if n != "" && strings.Contains(name, strings.ToLower(n)) {
				return true
			}
		}
	}
	return false
}

// LoadAgents returns Known plus the agents listed in dir/agents.json, if that file exists.
// An entry with the ID of a known agent replaces it. A broken file is reported and ignored.
func LoadAgents(dir string) ([]Agent, error) {
	agents := append([]Agent(nil), Known...)
	b, err := os.ReadFile(filepath.Join(dir, "agents.json"))
	if os.IsNotExist(err) {
		return agents, nil
	}
	if err != nil {
		return agents, err
	}
	var extra []Agent
	if err := json.Unmarshal(b, &extra); err != nil {
		return agents, err
	}
	for _, e := range extra {
		if e.ID == "" {
			continue
		}
		replaced := false
		for i := range agents {
			if agents[i].ID == e.ID {
				agents[i], replaced = e, true
			}
		}
		if !replaced {
			agents = append(agents, e)
		}
	}
	return agents, nil
}

// Hangover is how long after the last sighting input is still treated as the agent's: an
// agent's last keystrokes land just before its session ends.
const Hangover = time.Minute

// Watcher polls the system and records one AgentDriving event per agent per minute while it
// drives.
type Watcher struct {
	Snapshot SnapshotFunc
	Agents   []Agent
	Interval time.Duration
	Now      func() time.Time
	Emit     func(event.Event)

	mu       sync.Mutex
	lastSeen time.Time
	lastMin  map[string]time.Time
}

// Tick polls once; exported for tests.
func (w *Watcher) Tick() {
	s, err := w.Snapshot()
	if err != nil {
		return
	}
	ids := Detect(s, w.Agents)
	if len(ids) == 0 {
		return
	}
	now := w.Now()
	w.mu.Lock()
	w.lastSeen = now
	if w.lastMin == nil {
		w.lastMin = map[string]time.Time{}
	}
	var emit []event.Event
	for _, id := range ids {
		if m := now.Truncate(time.Minute); !m.Equal(w.lastMin[id]) {
			w.lastMin[id] = m
			emit = append(emit, event.Event{Time: now, Kind: event.AgentDriving, Harness: id})
		}
	}
	w.mu.Unlock()
	for _, e := range emit {
		w.Emit(e)
	}
}

// Driving reports whether an agent was seen driving within Hangover of now. The presence
// watcher asks this before it records real input.
func (w *Watcher) Driving() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.lastSeen.IsZero() && w.Now().Sub(w.lastSeen) <= Hangover
}

func (w *Watcher) Run(ctx context.Context) {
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
