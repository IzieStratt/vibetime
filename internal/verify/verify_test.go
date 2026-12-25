package verify

import (
	"fmt"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/chain"
	"github.com/IzieStratt/vibetime/internal/event"
)

var t0 = time.Date(2026, 11, 18, 15, 0, 0, 0, time.UTC)

func links(t *testing.T, evs ...event.Event) []chain.Link {
	t.Helper()
	head := chain.Genesis
	var out []chain.Link
	for _, e := range evs {
		h, err := chain.Next(head, e)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, chain.Link{Event: e, Hash: h})
		head = h
	}
	return out
}

// agent events: anchored by commitments but never human activity, so presence doesn't matter
func tool(at time.Time, project string) event.Event {
	return event.Event{Time: at, Kind: event.ToolCall, Project: project}
}

func flag(r Result, code string) (Flag, bool) {
	for _, f := range r.Flags {
		if f.Code == code {
			return f, true
		}
	}
	return Flag{}, false
}

func TestWithin(t *testing.T) {
	a := t0
	for _, c := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"at anchor", a, true},
		{"slack before", a.Add(-AnchorSlack), true},
		{"just past slack", a.Add(-AnchorSlack - time.Nanosecond), false},
		{"minute after (clock skew)", a.Add(time.Minute), true},
		{"just past a minute after", a.Add(time.Minute + time.Nanosecond), false},
		{"long before", a.Add(-time.Hour), false},
	} {
		if got := within(c.at, a); got != c.want {
			t.Errorf("%s: within = %v", c.name, got)
		}
	}
}

func TestAnchoring(t *testing.T) {
	for _, c := range []struct {
		name               string
		eventAt            time.Duration // event time relative to t0
		commitAt           time.Duration // commitment of the link's head, relative to t0; <0 = none
		anchored, unanchor int
		flag               string // expected flag ("" = none of backfilled/unanchored)
		weight             int
	}{
		{"fresh", -30 * time.Second, 0, 1, 0, "", 0},
		{"at slack", -AnchorSlack, 0, 1, 0, "", 0},
		{"backfilled", -AnchorSlack - time.Second, 0, 0, 1, "backfilled", 50},
		{"future dated", 2 * time.Minute, 0, 0, 1, "backfilled", 50},
		{"never committed", 0, -1, 0, 1, "unanchored", 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			ls := links(t, tool(t0.Add(c.eventAt), "p"))
			var cs []Commitment
			if c.commitAt >= 0 {
				cs = append(cs, Commitment{Head: ls[0].Hash, ReceivedAt: t0.Add(c.commitAt)})
			}
			r := Verify(Request{Project: "p", From: t0.Add(-time.Hour), To: t0.Add(time.Hour), Prev: chain.Genesis, Links: ls, Commitments: cs})
			if !r.Valid || r.Anchored != c.anchored || r.Unanchored != c.unanchor {
				t.Fatalf("%+v", r)
			}
			for _, code := range []string{"backfilled", "unanchored"} {
				f, ok := flag(r, code)
				if ok != (code == c.flag) || (ok && f.Weight != c.weight) {
					t.Errorf("flag %s: %v %+v", code, ok, f)
				}
			}
		})
	}
}

// A link is anchored by the earliest commitment of any head at or after its position.
func TestAnchorIsEarliestLaterCommitment(t *testing.T) {
	ls := links(t,
		tool(t0.Add(-30*time.Second), "p"), // 0
		tool(t0.Add(-20*time.Second), "p"), // 1
		tool(t0.Add(-10*time.Second), "p"), // 2
		tool(t0.Add(9*time.Minute), "p"),   // 3
		tool(t0.Add(10*time.Minute), "p"),  // 4
		tool(t0.Add(10*time.Minute), "q"),  // 5: another project shapes the timeline only
	)
	req := func(cs ...Commitment) Result {
		return Verify(Request{Project: "p", From: t0.Add(-time.Hour), To: t0.Add(time.Hour), Prev: chain.Genesis, Links: ls, Commitments: cs})
	}
	// heads committed in order: everything anchored
	r := req(Commitment{ls[2].Hash, t0}, Commitment{ls[5].Hash, t0.Add(10 * time.Minute)})
	if r.Anchored != 5 || r.Unanchored != 0 {
		t.Fatalf("in order: %+v", r)
	}
	// a later head committed first anchors every earlier link at that time: links 3 and 4
	// claim times 9-10 minutes after the server saw them
	r = req(Commitment{ls[5].Hash, t0}, Commitment{ls[2].Hash, t0.Add(10 * time.Minute)})
	if r.Anchored != 3 || r.Unanchored != 2 {
		t.Fatalf("future dated: %+v", r)
	}
	if f, ok := flag(r, "backfilled"); !ok || f.Detail != fmt.Sprintf("2 events claim times more than %v before the server saw them", AnchorSlack) {
		t.Fatalf("%+v", r.Flags)
	}
	// only a prefix committed: the tail was never committed
	r = req(Commitment{ls[2].Hash, t0})
	if r.Anchored != 3 || r.Unanchored != 2 {
		t.Fatalf("tail: %+v", r)
	}
	if _, ok := flag(r, "unanchored"); !ok {
		t.Fatal(r.Flags)
	}
	// commitment order in the request doesn't matter
	a := req(Commitment{ls[5].Hash, t0.Add(10 * time.Minute)}, Commitment{ls[2].Hash, t0})
	if a.Anchored != 5 {
		t.Fatalf("unsorted: %+v", a)
	}
}

// Commitments received in [From, To+AnchorSlack] must all be part of the bundle (or precede it).
func TestChainGapWindowEdges(t *testing.T) {
	ls := links(t, tool(t0.Add(10*time.Second), "p"), tool(t0.Add(20*time.Second), "p"))
	from, to := t0, t0.Add(time.Hour)
	foreign := func(i int) string { return fmt.Sprintf("%064x", i) }
	for _, c := range []struct {
		name string
		cs   []Commitment
		gap  int
	}{
		{"none", nil, 0},
		{"bundle heads", []Commitment{{ls[0].Hash, from}, {ls[1].Hash, to}}, 0},
		{"prev and genesis", []Commitment{{"prevhead", from.Add(time.Minute)}, {chain.Genesis, from}}, 0},
		{"at From", []Commitment{{foreign(1), from}}, 1},
		{"just before From", []Commitment{{foreign(1), from.Add(-time.Nanosecond)}}, 0},
		{"at To+slack", []Commitment{{foreign(1), to.Add(AnchorSlack)}}, 1},
		{"just after To+slack", []Commitment{{foreign(1), to.Add(AnchorSlack + time.Nanosecond)}}, 0},
		{"each row counts", []Commitment{{foreign(1), from.Add(time.Minute)}, {foreign(1), from.Add(2 * time.Minute)}, {foreign(2), to}}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			prev := chain.Genesis
			bundle := ls
			if c.name == "prev and genesis" {
				// a bundle that starts mid-chain: its Prev was committed before it
				prev = "prevhead"
				bundle = nil
				h, _ := chain.Next(prev, tool(t0.Add(10*time.Second), "p"))
				bundle = append(bundle, chain.Link{Event: tool(t0.Add(10*time.Second), "p"), Hash: h})
			}
			r := Verify(Request{Project: "p", From: from, To: to, Prev: prev, Links: bundle, Commitments: c.cs})
			f, ok := flag(r, "chain_gap")
			if ok != (c.gap > 0) || (ok && (f.Weight != 40 || f.Detail != fmt.Sprintf("%d commitments in the window are not in the bundle", c.gap))) {
				t.Fatalf("%v %+v", ok, f)
			}
		})
	}
}

func TestChainBroken(t *testing.T) {
	ls := links(t, tool(t0, "p"), tool(t0.Add(time.Second), "p"))
	ls[1].Event.Project = "tampered"
	r := Verify(Request{Project: "p", From: t0, To: t0.Add(time.Hour), Prev: chain.Genesis, Links: ls})
	if f, ok := flag(r, "chain_broken"); r.Valid || !ok || f.Weight != 100 || r.VerifiedSeconds != 0 {
		t.Fatalf("%+v", r)
	}
	if r := Verify(Request{Project: "p", From: t0, To: t0.Add(time.Hour), Prev: "wrong", Links: links(t, tool(t0, "p"))}); r.Valid {
		t.Fatal("wrong prev accepted")
	}
}

// Verified minutes are only those in [From truncated to the minute, To).
func TestWindowEdges(t *testing.T) {
	var evs []event.Event
	for at := t0.Add(-10 * time.Minute); at.Before(t0.Add(20 * time.Minute)); at = at.Add(30 * time.Second) {
		evs = append(evs, event.Event{Time: at, Kind: event.Active},
			event.Event{Time: at.Add(time.Second), Kind: event.Heartbeat, Project: "p"})
	}
	ls := links(t, evs...)
	// commit every head as it is made, so every link is anchored
	var cs []Commitment
	for _, l := range ls {
		cs = append(cs, Commitment{l.Hash, l.Event.Time.Add(5 * time.Second)})
	}
	run := func(from, to time.Time) Result {
		return Verify(Request{Project: "p", From: from, To: to, Prev: chain.Genesis, Links: ls, Commitments: cs})
	}
	wide := run(t0.Add(-time.Hour), t0.Add(time.Hour))
	if wide.Anchored == 0 || wide.Unanchored != 0 || wide.VerifiedSeconds == 0 {
		t.Fatalf("%+v", wide)
	}
	for _, w := range [][2]time.Time{
		{t0.Add(30 * time.Second), t0.Add(10 * time.Minute)}, // From mid-minute: its minute counts
		{t0, t0.Add(10*time.Minute + time.Nanosecond)},       // To just past a minute start: that minute counts
		{t0, t0.Add(time.Minute)},
	} {
		r := run(w[0], w[1])
		var sum int64
		for m, sec := range r.Minutes {
			at := time.Unix(m, 0)
			if at.Before(w[0].Truncate(time.Minute)) || !at.Before(w[1]) {
				t.Errorf("window %v: minute %v outside", w, at)
			}
			if sec != wide.Minutes[m] {
				t.Errorf("window %v: minute %v has %d, want %d", w, at, sec, wide.Minutes[m])
			}
			sum += sec
		}
		if sum != r.VerifiedSeconds || r.VerifiedSeconds == 0 || r.VerifiedSeconds >= wide.VerifiedSeconds {
			t.Errorf("window %v: verified %d (sum %d, wide %d)", w, r.VerifiedSeconds, sum, wide.VerifiedSeconds)
		}
		if _, ok := r.Minutes[w[0].Truncate(time.Minute).Unix()]; !ok {
			t.Errorf("window %v: first minute missing", w)
		}
		if r.ClaimedSeconds < r.VerifiedSeconds {
			t.Errorf("claimed %d < verified %d", r.ClaimedSeconds, r.VerifiedSeconds)
		}
	}
	// To on a minute boundary excludes that minute
	if _, ok := run(t0, t0.Add(10*time.Minute)).Minutes[t0.Add(10*time.Minute).Unix()]; ok {
		t.Error("minute at To counted")
	}
}

// Human activity without OS presence nearby is not counted.
func TestPresenceRequired(t *testing.T) {
	ls := links(t, event.Event{Time: t0, Kind: event.Prompt, Project: "p", PromptText: "make the smoke fade slower"},
		event.Event{Time: t0.Add(time.Minute), Kind: event.Heartbeat, Project: "p"})
	cs := []Commitment{{ls[1].Hash, t0.Add(70 * time.Second)}}
	r := Verify(Request{Project: "p", From: t0.Add(-time.Hour), To: t0.Add(time.Hour), Prev: chain.Genesis, Links: ls, Commitments: cs})
	if f, ok := flag(r, "activity_without_presence"); !ok || f.Weight != 30 || r.VerifiedSeconds != 0 || r.Anchored != 2 {
		t.Fatalf("%+v", r)
	}
}
