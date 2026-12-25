// Package report renders a local, offline summary of attended time for `vibetime status`.
// It reads only the events given to it; nothing leaves the machine.
package report

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/IzieStratt/vibetime/internal/attend"
	"github.com/IzieStratt/vibetime/internal/driver"
	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/fakeinput"
)

// spark renders one day's seconds as a block glyph relative to max.
var blocks = []rune(" ▁▂▃▄▅▆▇█")

func spark(seconds []int64) string {
	var max int64
	for _, s := range seconds {
		if s > max {
			max = s
		}
	}
	var b strings.Builder
	for _, s := range seconds {
		i := 0
		if max > 0 {
			i = int(s * int64(len(blocks)-1) / max)
		}
		b.WriteRune(blocks[i])
	}
	return b.String()
}

func dur(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := d/time.Hour, (d%time.Hour)/time.Minute
	if h > 0 {
		return fmt.Sprintf("%dh %dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

// Render returns a terminal summary for the last `days` days ending at now, in loc.
func Render(events []event.Event, now time.Time, days int, loc *time.Location) string {
	if days < 1 {
		days = 7
	}
	now = now.In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	start := today.AddDate(0, 0, -(days - 1))

	perMin := attend.MinutesByMode(events, attend.Default)
	type pstat struct {
		name  string
		total time.Duration
		today time.Duration
		modes attend.MinuteModes
	}
	projects := map[string]*pstat{}
	daily := make([]int64, days) // total seconds per day, oldest first
	var total, todayTotal time.Duration
	var modeTotal attend.MinuteModes

	for name, mins := range perMin {
		ps := &pstat{name: name}
		for unixMin, mm := range mins {
			t := time.Unix(unixMin, 0).In(loc)
			if t.Before(start) {
				continue
			}
			sum := mm[0] + mm[1] + mm[2]
			ps.total += sum
			total += sum
			for i := range ps.modes {
				ps.modes[i] += mm[i]
				modeTotal[i] += mm[i]
			}
			d := daysBetween(start, t, loc)
			if d >= 0 && d < days {
				daily[d] += int64(sum / time.Second)
			}
			if t.Year() == today.Year() && t.YearDay() == today.YearDay() {
				ps.today += sum
				todayTotal += sum
			}
		}
		if ps.total > 0 {
			projects[name] = ps
		}
	}

	var list []*pstat
	for _, p := range projects {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].total != list[j].total {
			return list[i].total > list[j].total
		}
		return list[i].name < list[j].name
	})

	var b strings.Builder
	fmt.Fprintf(&b, "vibetime — last %d days\n\n", days)
	fmt.Fprintf(&b, "  Today    %s\n", dur(todayTotal))
	fmt.Fprintf(&b, "  Total    %s   %s\n\n", dur(total), spark(daily))
	if mt := modeTotal[0] + modeTotal[1] + modeTotal[2]; mt > 0 {
		hands, steer := pct(modeTotal[0], mt), pct(modeTotal[1], mt)
		fmt.Fprintf(&b, "  How you worked: %d%% hands-on · %d%% steering · %d%% watching\n\n",
			hands, steer, 100-hands-steer)
	}
	// Attention that was real but capped (e.g. a long agent run after a prompt). Shown for
	// transparency; it never counts toward attended time.
	cut := start.Add(-attend.Default.RawCap)
	var recent []event.Event
	for _, e := range events {
		if !e.Time.Before(cut) {
			recent = append(recent, e)
		}
	}
	// Only the part inside the report's own range counts: a prompt just before it may run on.
	if u := attend.Total(attend.UnverifiedBetween(recent, attend.Default, start, now)); u >= time.Minute {
		fmt.Fprintf(&b, "  Unverified (over the caps, not counted): %s\n\n", dur(u))
	}
	// Time a computer-use agent drove the computer (Skydive and the like). Its typing and
	// clicking are excluded from attended time above; this shows where that time went.
	var window []event.Event
	for _, e := range events {
		if !e.Time.Before(start) {
			window = append(window, e)
		}
	}
	line := func(label string, at map[string]time.Duration, name func(string) string) {
		if attend.Total(at) < time.Minute {
			return
		}
		ids := make([]string, 0, len(at))
		for id := range at {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		parts := make([]string, 0, len(ids))
		for _, id := range ids {
			parts = append(parts, fmt.Sprintf("%s %s", name(id), dur(at[id])))
		}
		fmt.Fprintf(&b, "  %s: %s\n\n", label, strings.Join(parts, " · "))
	}
	line("Agent driving your computer (not counted)", attend.AgentTime(window), driver.DisplayName)
	// Jigglers and mouse-moving scripts: presence during these minutes proved nothing.
	line("Fake input seen (presence not counted)", attend.FakeTime(window), fakeinput.DisplayName)
	if len(list) == 0 {
		b.WriteString("  No tracked time yet. Start your AI tool with a vibetime plugin installed.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "  %-24s %8s %8s\n", "Project", "today", "total")
	for _, p := range list {
		fmt.Fprintf(&b, "  %-24s %8s %8s\n", truncate(p.name, 24), dur(p.today), dur(p.total))
	}
	return b.String()
}

func pct(part, whole time.Duration) int {
	if whole == 0 {
		return 0
	}
	return int((part*100 + whole/2) / whole)
}

// daysBetween counts calendar days from start's date to t's date, both read in loc. The dates
// are compared in UTC, where every day is 24h, so a DST change in loc can't shift the count.
func daysBetween(start, t time.Time, loc *time.Location) int {
	start, t = start.In(loc), t.In(loc)
	s := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return int(d.Sub(s) / (24 * time.Hour))
}

// truncate shortens s to at most n characters (runes, not bytes), ending in "…".
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
