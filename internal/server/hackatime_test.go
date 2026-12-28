package server

import (
	"encoding/json"
	"testing"
	"time"
)

func TestHackatimeShapedStats(t *testing.T) {
	e := newEnv(t)
	e.user("ada")
	var id int64
	if err := e.s.DB.QueryRow(`SELECT id FROM users WHERE handle = 'ada'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	add := func(project string, at time.Time, sec int) {
		if _, err := e.s.DB.Exec(`INSERT INTO minutes(user_id, device, project, minute, seconds, prompts, ai_lines, human_edits, hands_on, steering, watching) VALUES(?,?,?,?,?,0,0,0,0,0,0)`, id, dev, project, at.Unix(), sec); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	add("game", day, 60)
	add("game", day.Add(time.Minute), 60)
	add("site", day.Add(time.Minute), 60) // same minute: the two share its 60s
	add("old", day.Add(-time.Minute), 60)
	add("late", day.Add(24*time.Hour), 60) // end_date is exclusive

	get := func(q string) (int, hackatimeData) {
		code, b := e.call("GET", "/api/v1/users/ada/stats"+q, "", nil)
		var out struct {
			Handle string        `json:"handle"`
			Data   hackatimeData `json:"data"`
		}
		json.Unmarshal(b, &out)
		if code == 200 && out.Handle != "ada" {
			t.Fatalf("native fields lost: %s", b)
		}
		return code, out.Data
	}
	code, d := get("?start_date=2026-11-17&end_date=2026-11-18&features=projects")
	if code != 200 || d.TotalSeconds != 120 || d.DailyAverage != 120 || d.Projects == nil {
		t.Fatalf("%d %+v", code, d)
	}
	p := *d.Projects
	if len(p) != 2 || p[0].Name != "game" || p[0].TotalSeconds != 90 || p[1].TotalSeconds != 30 || p[0].Percent != 75 {
		t.Fatalf("%+v", p)
	}
	if code, d = get(""); code != 200 || d.TotalSeconds != 240 || d.Projects != nil {
		t.Fatalf("all time: %d %+v", code, d)
	}
	if code, _ = get("?start_date=yesterday"); code != 400 {
		t.Fatalf("bad date: %d", code)
	}
}
