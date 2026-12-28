package server

import (
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Hackatime's public stats shape, so a program that reads hours from Hackatime can read them
// from vibetime by changing its base URL. These are synced minutes, not reviewed hours: use
// the submissions API for hours that count towards a reward.

type hackatimeProject struct {
	Name         string  `json:"name"`
	TotalSeconds int64   `json:"total_seconds"`
	Text         string  `json:"text"`
	Hours        int64   `json:"hours"`
	Minutes      int64   `json:"minutes"`
	Percent      float64 `json:"percent"`
	Digital      string  `json:"digital"`
}

type hackatimeData struct {
	Username                  string              `json:"username"`
	UserID                    string              `json:"user_id"`
	Status                    string              `json:"status"`
	Start                     string              `json:"start"`
	End                       string              `json:"end"`
	TotalSeconds              int64               `json:"total_seconds"`
	DailyAverage              int64               `json:"daily_average"`
	HumanReadableTotal        string              `json:"human_readable_total"`
	HumanReadableDailyAverage string              `json:"human_readable_daily_average"`
	Projects                  *[]hackatimeProject `json:"projects,omitempty"`
}

// statsTime accepts a date or an RFC3339 time. A bare date means its midnight UTC.
func statsTime(s string, def time.Time) (time.Time, error) {
	if s == "" {
		return def, nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return t, fmt.Errorf("bad date %q: use YYYY-MM-DD or RFC3339", s)
	}
	return t.UTC(), nil
}

func longDuration(s int64) string { return fmt.Sprintf("%dh %dm %ds", s/3600, s/60%60, s%60) }

// hackatimeStats reads start_date (inclusive), end_date (exclusive) and features=projects.
func (s *Server) hackatimeStats(u user, q url.Values) (hackatimeData, error, error) {
	var d hackatimeData
	now := s.Now().UTC()
	start, err := statsTime(q.Get("start_date"), time.Unix(0, 0).UTC())
	if err != nil {
		return d, err, nil
	}
	end, err := statsTime(q.Get("end_date"), now)
	if err != nil {
		return d, err, nil
	}
	a, err := s.attended(u, start.Unix(), end.Unix())
	if err != nil {
		return d, nil, err
	}
	perProject, total, first := a.projects, a.total, a.first
	// Average over the days asked for, or since the first tracked minute when open-ended.
	from := start
	if q.Get("start_date") == "" && first > 0 {
		from = time.Unix(first, 0).UTC()
	}
	until := end
	if until.After(now) {
		until = now
	}
	days := max(int64(math.Ceil(until.Sub(from).Hours()/24)), 1)
	d = hackatimeData{
		Username: u.Handle, UserID: strconv.FormatInt(u.ID, 10), Status: "ok",
		Start: start.Format(time.RFC3339), End: end.Format(time.RFC3339),
		TotalSeconds: total, DailyAverage: total / days,
		HumanReadableTotal: longDuration(total), HumanReadableDailyAverage: longDuration(total / days),
	}
	if slices.Contains(strings.Split(q.Get("features"), ","), "projects") {
		list := []hackatimeProject{}
		for name, sec := range perProject {
			list = append(list, hackatimeProject{
				Name: name, TotalSeconds: sec, Text: fmt.Sprintf("%dh %dm", sec/3600, sec/60%60),
				Hours: sec / 3600, Minutes: sec / 60 % 60,
				Percent: round2(float64(sec) * 100 / float64(max(total, 1))),
				Digital: fmt.Sprintf("%02d:%02d:%02d", sec/3600, sec/60%60, sec%60),
			})
		}
		slices.SortFunc(list, func(a, b hackatimeProject) int {
			if a.TotalSeconds != b.TotalSeconds {
				return int(b.TotalSeconds - a.TotalSeconds)
			}
			if a.Name < b.Name {
				return -1
			}
			return 1
		})
		d.Projects = &list
	}
	return d, nil, nil
}
