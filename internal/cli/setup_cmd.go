package cli

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/IzieStratt/vibetime/internal/control"
	"github.com/IzieStratt/vibetime/internal/service"
	"github.com/IzieStratt/vibetime/internal/setup"
	"github.com/IzieStratt/vibetime/internal/store"
	"github.com/IzieStratt/vibetime/internal/syncer"
)

func setupEnv() (setup.Env, error) {
	exe, home, err := service.Executable()
	if err != nil {
		return setup.Env{}, err
	}
	// Windows tools run hooks under cmd, PowerShell or Git Bash, which quote paths differently.
	// The bare name works in all three when vibetime is on PATH (the installer puts it there).
	if runtime.GOOS == "windows" {
		exe = "vibetime"
	}
	return setup.Env{Home: home, Getenv: os.Getenv, Command: exe, GOOS: runtime.GOOS}, nil
}

func setupCmd(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	yes := fs.Bool("yes", false, "don't ask before writing")
	dry := fs.Bool("dry-run", false, "only show what would change")
	remove := fs.Bool("remove", false, "take vibetime's hooks and plugins out again")
	const line = "usage: vibetime setup [-dry-run] [-yes] [-remove] [tool...]"
	if code, ok := parseFlags(fs, args, stderr, line); !ok {
		return code
	}
	env, err := setupEnv()
	if err != nil {
		fmt.Fprintln(stderr, "setup:", err)
		return 1
	}
	tools := setup.Tools(env)
	var names []string
	for _, t := range tools {
		names = append(names, t.Name)
	}
	// Named tools are set up even when their directory doesn't exist yet.
	wanted := fs.Args()
	for _, w := range wanted {
		if !slices.Contains(names, w) {
			// The flag package stops at the first name, so say so for a trailing flag.
			fmt.Fprintf(stderr, "setup: unknown tool %q (flags go before tool names; tools: %s)\n", w, strings.Join(names, ", "))
			return 2
		}
	}
	type job struct {
		tool   setup.Tool
		change setup.Change
	}
	var jobs []job
	found, code := 0, 0
	for _, t := range tools {
		if len(wanted) > 0 && !slices.Contains(wanted, t.Name) || len(wanted) == 0 && !t.Installed() {
			continue
		}
		found++
		c, err := t.Plan(env, *remove)
		switch {
		case err != nil:
			fmt.Fprintf(stderr, "  %-11s %s %v\n", t.Name, paintFor(stderr, red, "skipped:"), err)
			code = 1
		case !c.Changed:
			fmt.Fprintf(Stdout, "  %-11s %s\n", t.Name, paint(dim, "nothing to change"))
		default:
			verb := "write"
			if c.Delete {
				verb = "delete"
			}
			fmt.Fprintf(Stdout, "  %-11s %s %s\n", t.Name, paint(yellow, verb), paint(dim, c.File))
			jobs = append(jobs, job{t, c})
		}
	}
	if found == 0 {
		fmt.Fprintf(Stdout, "No supported AI tool found. Name one to set it up anyway: %s\n", strings.Join(names, ", "))
		fmt.Fprintln(Stdout, "Editors work through the WakaTime plugin: see the README.")
		return code
	}
	if len(jobs) == 0 || *dry {
		return code
	}
	if !*yes {
		if !confirm("Only vibetime's own entries change. Go ahead?", stdin) {
			fmt.Fprintln(Stdout, "\n"+paint(yellow, "Nothing changed."))
			return 1
		}
	}
	for _, j := range jobs {
		if err := j.tool.Apply(j.change); err != nil {
			fmt.Fprintf(stderr, "  %-11s %s %v\n", j.tool.Name, paintFor(stderr, red, "failed:"), err)
			code = 1
		} else {
			done := "set up"
			if *remove {
				done = "removed"
			}
			fmt.Fprintf(Stdout, "  %-11s %s\n", j.tool.Name, paint(green, "✓ "+done))
		}
	}
	if !*remove && code == 0 {
		fmt.Fprintln(Stdout, paint(green, "Done.")+" Restart your AI tools, then check with: vibetime doctor")
	}
	return code
}

// doctor checks each link between a tool and your hours, and names the fix for a broken one.
func doctor(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", filepath.Join(dataDir(), "events.db"), "SQLite path")
	if code, ok := parseFlags(fs, args, stderr, "usage: vibetime doctor [-db PATH]"); !ok {
		return code
	}
	problems := 0
	report := func(ok bool, format string, a ...any) {
		mark := paint(green, "ok  ")
		if !ok {
			mark = paint(red, "FIX ")
			problems++
		}
		fmt.Fprintf(Stdout, "%s%s\n", mark, fmt.Sprintf(format, a...))
	}
	c := &http.Client{Timeout: 2 * time.Second}
	res, err := c.Get(agentURL() + "/v1/health")
	if err == nil {
		res.Body.Close()
	}
	if err == nil && res.StatusCode == 200 {
		report(true, "agent is running at %s", agentURL())
	} else {
		report(false, "agent isn't answering at %s: run `vibetime service install`", agentURL())
	}
	ctl, err := (&control.Store{Dir: dataDir()}).Load()
	switch {
	case err != nil:
		report(false, "can't read the settings file: %v", err)
	case ctl.Paused(time.Now()):
		report(false, "recording is paused: run `vibetime resume`")
	}
	// Local tracking works without a server, so this is a note rather than a problem.
	if cfg, err := syncer.LoadConfig(dataDir()); err == nil && cfg.Server != "" {
		report(true, "syncing to %s", cfg.Server)
	} else {
		fmt.Fprintln(Stdout, "--  not logged in: hours stay on this computer and can't be submitted (`vibetime login`)")
	}

	last := map[string]time.Time{}
	if _, err := os.Stat(*db); err == nil {
		s, err := store.Open(*db)
		if err != nil {
			report(false, "can't open %s: %v", *db, err)
		} else {
			defer s.Close()
			evs, err := s.Range(time.Now().AddDate(0, 0, -7), time.Now().Add(time.Minute))
			if err != nil {
				report(false, "can't read %s: %v", *db, err)
			}
			for _, e := range evs {
				if e.Time.After(last[e.Harness]) {
					last[e.Harness] = e.Time
				}
			}
		}
	}
	env, err := setupEnv()
	if err != nil {
		fmt.Fprintln(stderr, "doctor:", err)
		return 1
	}
	found := 0
	for _, t := range setup.Tools(env) {
		if !t.Installed() {
			continue
		}
		found++
		state, err := t.State(env)
		seen := "no events in the last 7 days"
		if at, ok := last[t.Name]; ok {
			seen = "last event " + at.Local().Format("Jan 2 15:04")
		}
		switch {
		case err != nil:
			report(false, "%s: %v", t.Name, err)
		case state == "set up":
			report(true, "%s is set up (%s)", t.Name, seen)
		case last[t.Name].IsZero():
			report(false, "%s is %s: run `vibetime setup %s`", t.Name, state, t.Name)
		default:
			// Events arrive another way (a plugin dir, a project-level config).
			report(true, "%s is tracked through your own config (%s)", t.Name, seen)
		}
	}
	if found == 0 {
		fmt.Fprintln(Stdout, "--  no supported AI tool found; editors work through the WakaTime plugin")
	}
	if problems > 0 {
		return 1
	}
	return 0
}
