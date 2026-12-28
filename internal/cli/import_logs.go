package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/IzieStratt/vibetime/internal/codexlog"
	"github.com/IzieStratt/vibetime/internal/control"
	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/history"
	"github.com/IzieStratt/vibetime/internal/store"
	"github.com/IzieStratt/vibetime/internal/syncer"
)

// importLogs back-fills time from the logs AI tools already kept. It shows what it found and
// uploads only daily totals per project, which the server marks as unverified.
func importLogs(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet("import-logs", flag.ContinueOnError)
	since := fs.String("since", "", "first day to import (YYYY-MM-DD; default: everything)")
	dry := fs.Bool("dry-run", false, "only show what would be uploaded")
	yes := fs.Bool("yes", false, "don't ask before uploading")
	const line = "usage: vibetime import-logs [-since YYYY-MM-DD] [-dry-run] [-yes]"
	if code, ok := parseFlags(fs, args, stderr, line); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, line)
		return 2
	}
	var from time.Time
	if *since != "" {
		var err error
		if from, err = time.ParseInLocation(time.DateOnly, *since, time.Local); err != nil {
			fmt.Fprintln(stderr, "import-logs: -since must be YYYY-MM-DD")
			return 2
		}
	}
	ctl, err := (&control.Store{Dir: dataDir()}).Load()
	if err != nil {
		fmt.Fprintln(stderr, "import-logs:", err) // without it, excluded folders can't be honored
		return 1
	}
	recorded, err := recordedDays(filepath.Join(dataDir(), "events.db"))
	if err != nil {
		fmt.Fprintln(stderr, "import-logs:", err)
		return 1
	}

	claude, codex := history.Claude(history.ClaudeDir()), history.Codex(codexlog.DefaultDir())
	events := slices.DeleteFunc(append(claude, codex...), func(e event.Event) bool { return ctl.Excludes(e.Cwd) })
	days := history.Days(events, time.Local, from, recorded)
	prompts := map[string]int{}
	for _, e := range events {
		if e.Kind == event.Prompt {
			prompts[e.Harness]++
		}
	}
	fmt.Fprintf(Stdout, "Found %d Claude Code and %d Codex prompts in your logs.\n", prompts["claude-code"], prompts["codex"])
	if prompts["claude-code"] > 0 {
		fmt.Fprintln(Stdout, paint(dim, "Claude Code deletes logs after 30 days unless cleanupPeriodDays is raised in its settings."))
	}
	if len(days) == 0 {
		fmt.Fprintln(Stdout, "Nothing to import. Days vibetime already recorded are skipped.")
		return 0
	}

	perProject := map[string]int64{}
	var total int64
	dates := map[string]bool{}
	for _, d := range days {
		perProject[d.Project] += d.Seconds
		total += d.Seconds
		dates[d.Date] = true
	}
	names := make([]string, 0, len(perProject))
	for n := range perProject {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if perProject[names[i]] != perProject[names[j]] {
			return perProject[names[i]] > perProject[names[j]]
		}
		return names[i] < names[j]
	})
	hm := func(s int64) string { return fmt.Sprintf("%dh %dm", s/3600, s%3600/60) }
	fmt.Fprintln(Stdout)
	for _, n := range names {
		fmt.Fprintf(Stdout, "  %-24s %9s\n", n, hm(perProject[n]))
	}
	fmt.Fprintf(Stdout, "\n%s over %d days, %s to %s. Days vibetime already recorded are skipped.\n",
		paint(bold, hm(total)), len(dates), days[0].Date, days[len(days)-1].Date)
	fmt.Fprintln(Stdout, "It shows on your profile as unverified, project names included. Prompt text stays here.")
	if *dry {
		return 0
	}
	cfg, err := syncer.LoadConfig(dataDir())
	if err != nil || cfg.Server == "" {
		fmt.Fprintln(stderr, "import-logs: not logged in (run vibetime init)")
		return 1
	}
	if !*yes && !confirm("Upload?", stdin) {
		fmt.Fprintln(Stdout, "\n"+paint(yellow, "Nothing uploaded."))
		return 1
	}
	n, err := (&syncer.Syncer{Cfg: cfg, Now: time.Now}).ImportDays("ai-logs", days)
	if err != nil {
		fmt.Fprintln(stderr, "import-logs:", err)
		return 1
	}
	fmt.Fprintf(Stdout, "%s Imported %d project-days.\n", paint(green, "✓"), n)
	return 0
}

// recordedDays lists the local days that already have a live prompt, so no day counts twice.
func recordedDays(db string) (map[string]bool, error) {
	out := map[string]bool{}
	if _, err := os.Stat(db); err != nil {
		return out, nil
	}
	s, err := store.Open(db)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	evs, err := s.Range(time.Unix(0, 0), time.Now().AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	for _, e := range evs {
		if e.Kind == event.Prompt {
			out[e.Time.In(time.Local).Format(time.DateOnly)] = true
		}
	}
	return out, nil
}
