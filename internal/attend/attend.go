// Package attend computes attended (human-in-the-loop) time per project.
//
// Rules: human events across all projects are merged into one timeline, so the same
// minute is never counted twice. The gap after a human event is credited to that
// event's project when it is no longer than Timeout, or WatchCap after a prompt
// (the user watching the agent work). Agent-only events (tool calls, AI edits, stop)
// neither earn nor extend time. An Idle event ends the current gap immediately.
//
// While a computer-use agent drives the computer (AgentDriving events), editor activity, edits
// and prompts are the agent's, not the human's: they earn nothing here and are counted by
// AgentTime instead.
//
// While fake input is seen (FakeInput events from a strong source: a jiggler app or gadget,
// software-only mouse moves, input on a fixed beat), the presence watcher's Active events
// prove nothing, so they are ignored. Editor activity, edits and prompts still count.
package attend

import (
	"sort"
	"time"

	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/fakeinput"
)

type Config struct {
	Timeout  time.Duration
	WatchCap time.Duration
	// LowEffortCap replaces WatchCap after consecutive low-effort prompts ("continue"
	// repeats): the first one keeps the full allowance, repeats earn only this much.
	LowEffortCap time.Duration
	// ThinkCap is how far back before a substantive prompt (one that clearly refers to the
	// project's own code) composing time is credited. It needs OS-presence evidence for at
	// least half of those minutes and never overlaps time already credited.
	ThinkCap time.Duration
	// LoopCap replaces WatchCap for the prompt that sits between a failing and a passing run
	// of the same test command (a real fail→pass loop, closed within LoopWindow).
	LoopCap time.Duration
	// RawCap bounds how much beyond the credited window is reported as unverified.
	RawCap time.Duration
}

// Default borrows Tally's substance caps: try-again prompts earn a minute, substantive prompts
// earn composing time, and a closed fail→pass loop earns up to 20 minutes of watching.
var Default = Config{Timeout: 2 * time.Minute, WatchCap: 5 * time.Minute, LowEffortCap: time.Minute,
	ThinkCap: 5 * time.Minute, LoopCap: 20 * time.Minute, RawCap: time.Hour}

// LoopWindow is how long a failing test run stays open for a later pass to close the loop.
const LoopWindow = time.Hour

// Compute returns attended duration per project.
func Compute(events []event.Event, cfg Config) map[string]time.Duration {
	out := map[string]time.Duration{}
	spans(events, cfg, func(p string, from, to time.Time) { out[p] += to.Sub(from) })
	return out
}

// Minutes returns attended time per project per UTC minute (keyed by minute start, unix seconds).
func Minutes(events []event.Event, cfg Config) map[string]map[int64]time.Duration {
	out := map[string]map[int64]time.Duration{}
	spans(events, cfg, func(p string, from, to time.Time) {
		if out[p] == nil {
			out[p] = map[int64]time.Duration{}
		}
		for from.Before(to) {
			m := from.Truncate(time.Minute)
			end := m.Add(time.Minute)
			if end.After(to) {
				end = to
			}
			out[p][m.Unix()] += end.Sub(from)
			from = end
		}
	})
	return out
}

// spans calls emit for every credited interval.
func spans(events []event.Event, cfg Config, emit func(project string, from, to time.Time)) {
	modeSpans(events, cfg, func(p string, from, to time.Time, _ Mode) { emit(p, from, to) }, nil)
}

// Unverified returns, per project, attention that looked real but exceeded a cap: the part of
// a prompt's watch window beyond its limit while the agent was still working and you stayed.
// It is reported next to attended time and never counts toward it.
func Unverified(events []event.Event, cfg Config) map[string]time.Duration {
	out := map[string]time.Duration{}
	modeSpans(events, cfg, func(string, time.Time, time.Time, Mode) {}, func(p string, from, to time.Time) { out[p] += to.Sub(from) })
	return out
}

// UnverifiedBetween is Unverified clipped to [from, to]: only the part of each capped-out
// interval inside that range counts, so excess from a prompt before from is not reported.
func UnverifiedBetween(events []event.Event, cfg Config, from, to time.Time) map[string]time.Duration {
	out := map[string]time.Duration{}
	modeSpans(events, cfg, func(string, time.Time, time.Time, Mode) {}, func(p string, a, b time.Time) {
		if a.Before(from) {
			a = from
		}
		if b.After(to) {
			b = to
		}
		if b.After(a) {
			out[p] += b.Sub(a)
		}
	})
	return out
}

// loopPrompts marks prompts (by index in the time-sorted tl) that close a fail→pass loop: the
// latest prompt of a project before a passing test run, when an earlier run of the same
// command failed within LoopWindow and before that prompt.
func loopPrompts(tl, tests []event.Event) map[int]bool {
	out := map[int]bool{}
	for i, pass := range tests {
		if pass.Pass == nil || !*pass.Pass || pass.CmdHash == "" {
			continue
		}
		// the loop must not have been closed already by an earlier pass of the same command
		var fail time.Time
		for j := i - 1; j >= 0; j-- {
			t := tests[j]
			if pass.Time.Sub(t.Time) > LoopWindow {
				break // tests are time-sorted: every earlier run is outside the window too
			}
			if t.Project != pass.Project || t.CmdHash != pass.CmdHash {
				continue
			}
			if t.Pass != nil && *t.Pass {
				break
			}
			fail = t.Time
		}
		if fail.IsZero() {
			continue
		}
		// latest prompt strictly before the pass and strictly after the fail
		for k := sort.Search(len(tl), func(k int) bool { return !tl[k].Time.Before(pass.Time) }) - 1; k >= 0 && tl[k].Time.After(fail); k-- {
			c := tl[k]
			if c.Kind == event.Prompt && c.Project == pass.Project {
				out[k] = true
				break
			}
		}
	}
	return out
}

// modeSpans is spans with the kind of attention each interval represents. emitU, if set,
// receives capped-out intervals per project.
func modeSpans(events []event.Event, cfg Config, emitM func(project string, from, to time.Time, m Mode), emitU func(project string, from, to time.Time)) {
	var credited time.Time // end of the latest interval emitted: nothing is ever credited twice
	// part emits [from, to) minus anything already credited.
	part := func(p string, from, to time.Time, m Mode) {
		if from.Before(credited) {
			from = credited
		}
		if !to.After(from) {
			return
		}
		credited = to
		emitM(p, from, to, m)
	}
	// prompt spans: the first Timeout is steering (reading output, deciding), the rest is
	// watching the agent; spans started by editor activity or hand edits are hands-on.
	emit := func(p string, from, to time.Time, k event.Kind) {
		if k != event.Prompt {
			part(p, from, to, HandsOn)
			return
		}
		split := from.Add(cfg.Timeout)
		if !split.Before(to) {
			part(p, from, to, Steering)
			return
		}
		part(p, from, split, Steering)
		part(p, split, to, Watching)
	}
	var tl, stops, actives, tests []event.Event
	driven := drivenFunc(events)
	faked := Faked(events)
	for _, e := range events {
		switch {
		case e.IsHumanActivity() && driven(e.Time):
			// typed or clicked by a computer-use agent: agent activity, not attention
		case e.Kind == event.Active && faked(e.Time):
			// input from a jiggler or a script: not proof that anyone was there
		case e.IsHumanActivity() || e.Kind == event.Idle:
			tl = append(tl, e)
		case e.Kind == event.Stop:
			stops = append(stops, e)
		case e.Kind == event.Active:
			actives = append(actives, e) // OS input: proof the human stayed at the keyboard
		case e.Kind == event.TestRun:
			tests = append(tests, e)
		}
	}
	byTime := func(s []event.Event) { sort.SliceStable(s, func(i, j int) bool { return s[i].Time.Before(s[j].Time) }) }
	byTime(tl)
	byTime(stops)
	byTime(actives)
	byTime(tests)
	loops := loopPrompts(tl, tests)

	// firstStopAfter: the first time the agent said it finished, for project, in (after, before].
	firstStopAfter := func(after, before time.Time, project string) time.Time {
		j := sort.Search(len(stops), func(k int) bool { return stops[k].Time.After(after) })
		for ; j < len(stops) && !stops[j].Time.After(before); j++ {
			if stops[j].Project == project {
				return stops[j].Time
			}
		}
		return time.Time{}
	}
	activeCount := func(after, before time.Time) int {
		j := sort.Search(len(actives), func(k int) bool { return actives[k].Time.After(after) })
		n := 0
		for ; j < len(actives) && !actives[j].Time.After(before); j++ {
			n++
		}
		return n
	}
	// hasActive: any OS presence in [from, before].
	hasActive := func(from, before time.Time) bool {
		j := sort.Search(len(actives), func(k int) bool { return !actives[k].Time.Before(from) })
		return j < len(actives) && !actives[j].Time.After(before)
	}
	// lastActive: the latest OS presence in (after, before], or zero.
	lastActive := func(after, before time.Time) time.Time {
		j := sort.Search(len(actives), func(k int) bool { return actives[k].Time.After(before) }) - 1
		if j >= 0 && actives[j].Time.After(after) {
			return actives[j].Time
		}
		return time.Time{}
	}

	lowTimes := map[string][]time.Time{} // recent low-effort prompts, per project
	for i := 0; i < len(tl); i++ {
		cur := tl[i]
		if cur.Kind == event.Idle {
			continue
		}
		// next: the first human event strictly after this one (events at the same instant
		// don't end the gap, or duplicates would let each other run to the full window).
		var next time.Time
		for j := i + 1; j < len(tl); j++ {
			if tl[j].Time.After(cur.Time) {
				next = tl[j].Time
				break
			}
		}
		if cur.Kind != event.Prompt {
			// hands-on (editor activity, hand edits): credit the gap to the next human event,
			// bounded by Timeout.
			if !next.IsZero() {
				if gap := next.Sub(cur.Time); gap > 0 && gap <= cfg.Timeout {
					emit(cur.Project, cur.Time, next, cur.Kind)
				}
			}
			continue
		}
		// Prompt watch credit: it ends when the agent says it finished (Stop), when you
		// re-engage (next human event), or at the cap — whichever is first. It counts only if
		// there is evidence you actually stayed: a following human event within the window, the
		// agent finishing while you waited, or recorded OS presence. Firing prompts at an idle or
		// unattended agent earns nothing.
		limit := cfg.WatchCap
		if loops[i] && cfg.LoopCap > limit {
			limit = cfg.LoopCap
		}
		// Think credit: composing a substantive prompt. Starts after everything already
		// credited and after the previous human event, and needs presence for half its minutes.
		if cur.Substantive() && cfg.ThinkCap > 0 {
			from := cur.Time.Add(-cfg.ThinkCap)
			if credited.After(from) {
				from = credited
			}
			if i > 0 && tl[i-1].Time.After(from) {
				from = tl[i-1].Time
			}
			if mins := int(cur.Time.Sub(from) / time.Minute); mins >= 1 && activeCount(from, cur.Time)*2 >= mins {
				emit(cur.Project, from, cur.Time, event.Heartbeat) // hands-on: nobody was prompting yet
			}
		}
		if cur.LowEffort() {
			lt := lowTimes[cur.Project]
			for len(lt) > 0 && cur.Time.Sub(lt[0]) > LowEffortWindow {
				lt = lt[1:]
			}
			if len(lt) > 0 && cfg.LowEffortCap > 0 {
				limit = cfg.LowEffortCap
			}
			lowTimes[cur.Project] = append(lt, cur.Time)
		}
		window := cur.Time.Add(limit)
		within := func(t time.Time) bool { return !t.IsZero() && t.After(cur.Time) && !t.After(window) }
		stop := firstStopAfter(cur.Time, window, cur.Project)
		// Presence in the prompt's own minute proves nothing: the Enter that sent it is input
		// too. Only presence from a minute later on shows that you stayed.
		stayed := cur.Time.Add(time.Minute)
		if !(within(next) || within(stop) || hasActive(stayed, window)) {
			continue // prompted and left
		}
		end := window
		if within(next) && next.Before(end) {
			end = next
		}
		if within(stop) && stop.Before(end) {
			end = stop
		}
		if end.After(cur.Time) {
			emit(cur.Project, cur.Time, end, cur.Kind)
		}
		// Excess: the agent was still working and you stayed, but the cap ended the credit.
		// It runs only as far as the last presence (plus its minute) before the next event,
		// the agent's Stop or RawCap: past that nobody is shown to have stayed.
		if emitU != nil && !within(next) && !within(stop) {
			raw := cur.Time.Add(cfg.RawCap)
			if !next.IsZero() && next.Before(raw) {
				raw = next
			}
			if s := firstStopAfter(window, raw, cur.Project); !s.IsZero() && s.Before(raw) {
				raw = s
			}
			if a := lastActive(window, raw); !a.IsZero() {
				if a = a.Add(time.Minute); a.Before(raw) {
					raw = a
				}
				if raw.After(end) {
					emitU(cur.Project, end, raw)
				}
			}
		}
	}
}

// DrivenWindow is how close to an AgentDriving event a human-looking event must be to count as
// the agent's. The agent records one AgentDriving per minute while it sees the agent, so this
// covers the gap between two of them and the agent's last input before its session ends.
const DrivenWindow = 90 * time.Second

// drivenFunc returns a test for whether a computer-use agent was driving at t.
func drivenFunc(events []event.Event) func(time.Time) bool {
	return near(events, func(e event.Event) bool { return e.Kind == event.AgentDriving })
}

// Faked reports whether a time is within DrivenWindow of a FakeInput event from a strong source
// (see fakeinput.Strong): presence then proves nothing.
func Faked(events []event.Event) func(time.Time) bool {
	return near(events, func(e event.Event) bool { return e.Kind == event.FakeInput && fakeinput.Strong(e.Harness) })
}

func near(events []event.Event, pick func(event.Event) bool) func(time.Time) bool {
	var ds []time.Time
	for _, e := range events {
		if pick(e) {
			ds = append(ds, e.Time)
		}
	}
	if len(ds) == 0 {
		return func(time.Time) bool { return false }
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].Before(ds[j]) })
	return func(t time.Time) bool {
		i := sort.Search(len(ds), func(i int) bool { return !ds[i].Before(t.Add(-DrivenWindow)) })
		return i < len(ds) && !ds[i].After(t.Add(DrivenWindow))
	}
}

// AgentTime returns how long each computer-use agent drove the computer, keyed by agent ID
// (the events' Harness). Each minute with an AgentDriving event counts once. This time is the
// agent's: it never counts toward attended time.
func AgentTime(events []event.Event) map[string]time.Duration {
	return minutesBy(events, event.AgentDriving)
}

// FakeTime returns, per source (the events' Harness), how many minutes had fake input. Weak
// sources are included: the report shows them, though they don't void presence.
func FakeTime(events []event.Event) map[string]time.Duration {
	return minutesBy(events, event.FakeInput)
}

func minutesBy(events []event.Event, kind event.Kind) map[string]time.Duration {
	seen := map[string]map[int64]bool{}
	out := map[string]time.Duration{}
	for _, e := range events {
		if e.Kind != kind {
			continue
		}
		id := e.Harness
		if id == "" {
			id = "unknown"
		}
		if seen[id] == nil {
			seen[id] = map[int64]bool{}
		}
		if m := e.Time.Truncate(time.Minute).Unix(); !seen[id][m] {
			seen[id][m] = true
			out[id] += time.Minute
		}
	}
	return out
}

// LowEffortWindow is how far back repeated short prompts are remembered.
const LowEffortWindow = 10 * time.Minute

// Total sums all projects.
func Total(m map[string]time.Duration) time.Duration {
	var t time.Duration
	for _, d := range m {
		t += d
	}
	return t
}

// Mode is what kind of attention an attended interval was.
type Mode int

const (
	HandsOn  Mode = iota // typing, editing by hand, working in the editor
	Steering             // prompting and reading/reviewing the result
	Watching             // watching the agent work after a prompt
)

// MinuteModes is attended time in one minute, split by mode.
type MinuteModes [3]time.Duration

// MinutesByMode returns per-project, per-minute attended time split by mode.
// The sum of the three modes equals Minutes for the same minute.
func MinutesByMode(events []event.Event, cfg Config) map[string]map[int64]*MinuteModes {
	out := map[string]map[int64]*MinuteModes{}
	modeSpans(events, cfg, func(p string, from, to time.Time, m Mode) {
		if out[p] == nil {
			out[p] = map[int64]*MinuteModes{}
		}
		for from.Before(to) {
			k := from.Truncate(time.Minute)
			end := k.Add(time.Minute)
			if end.After(to) {
				end = to
			}
			if out[p][k.Unix()] == nil {
				out[p][k.Unix()] = &MinuteModes{}
			}
			out[p][k.Unix()][m] += end.Sub(from)
			from = end
		}
	}, nil)
	return out
}
