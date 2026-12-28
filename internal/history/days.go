package history

import (
	"sort"
	"time"

	"github.com/IzieStratt/vibetime/internal/attend"
	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/server"
)

// Days totals attended time per local day and project, with the same rules as live tracking.
// Days in skip (already recorded live) and before since are left out.
func Days(events []event.Event, loc *time.Location, since time.Time, skip map[string]bool) []server.ImportDay {
	type key struct{ date, project string }
	sum := map[key]time.Duration{}
	for project, minutes := range attend.Minutes(events, attend.Default) {
		for unix, d := range minutes {
			t := time.Unix(unix, 0).In(loc)
			date := t.Format(time.DateOnly)
			if t.Before(since) || skip[date] {
				continue
			}
			sum[key{date, project}] += d
		}
	}
	var out []server.ImportDay
	for k, d := range sum {
		if d >= time.Second {
			out = append(out, server.ImportDay{Date: k.date, Project: k.project, Seconds: int64(d / time.Second)})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].Project < out[j].Project
	})
	return out
}
