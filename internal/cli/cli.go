// Package cli implements the vibetime command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IzieStratt/vibetime/internal/api"
	"github.com/IzieStratt/vibetime/internal/client"
	"github.com/IzieStratt/vibetime/internal/codexlog"
	"github.com/IzieStratt/vibetime/internal/control"
	"github.com/IzieStratt/vibetime/internal/driver"
	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/fakeinput"
	"github.com/IzieStratt/vibetime/internal/hooks"
	"github.com/IzieStratt/vibetime/internal/presence"
	"github.com/IzieStratt/vibetime/internal/report"
	"github.com/IzieStratt/vibetime/internal/service"
	"github.com/IzieStratt/vibetime/internal/store"
	"github.com/IzieStratt/vibetime/internal/syncer"
)

// Stdout receives hook replies for harnesses that read one (swapped in tests).
var Stdout io.Writer = os.Stdout

const DefaultAddr = "127.0.0.1:47391"

// Version is the release version, set by cmd/vibetime (from goreleaser's -X ldflag).
var Version = "dev"

// MaxRetentionDays caps "vibetime retention": larger values overflow the cutoff date
// arithmetic and would remove all prompt text instead of keeping it longer.
const MaxRetentionDays = 36500

const usage = `vibetime - count attended (human-in-the-loop) AI coding time

usage: vibetime <command> [flags]

commands:
  serve              run the local agent (loopback HTTP + presence watcher); default
  hook <harness>     forward a harness hook payload (claude-code, codex, gemini-cli, ...)
  init               first run: sign in, start at login, set up your AI tools
  setup [tool...]    add vibetime to the AI tools on this computer (-dry-run, -yes, -remove)
  doctor             check that tracking works and say how to fix what doesn't
  status [-days N]   show today/total attended time, split hands-on/steering/watching
  login              -server URL (-handle NAME | -token TOKEN)
  submit             -project NAME -repo REPO -from RFC3339 [-to RFC3339] [-include-prompts]
  import-hackatime   -key KEY [-since YYYY-MM-DD]
  import-logs        add past time from Claude Code and Codex logs (-dry-run, -since, -yes)
  exclude <folder>   never record activity inside this folder (-list, -remove <folder>)
  pause [DURATION]   stop recording for 30m, 1h, 2h or tomorrow (default 30m); resume ends it early
  resume             end a pause
  retention [DAYS]   keep prompt text for DAYS days (default 14; 0 keeps it forever; max 36500)
  forward            -url URL [-key KEY] | -off   also send WakaTime heartbeats to another endpoint
  service            install | uninstall  (start vibetime at login)
  version            print the version

run "vibetime <command> -h" for a command's flags.
`

func dataDir() string {
	if d := os.Getenv("VIBETIME_HOME"); d != "" {
		return d
	}
	d, _ := os.UserConfigDir()
	return filepath.Join(d, "vibetime")
}

func agentURL() string {
	if u := os.Getenv("VIBETIME_URL"); u != "" {
		return u
	}
	return "http://" + DefaultAddr
}

// Run executes the CLI and returns an exit code.
func Run(args []string, stdin io.Reader, stderr io.Writer) int {
	return RunContext(context.Background(), args, stdin, stderr)
}

// RunContext is Run with cancellation: cancelling ctx shuts `serve` down gracefully.
func RunContext(ctx context.Context, args []string, stdin io.Reader, stderr io.Writer) int {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	switch args[0] {
	case "serve":
		return serve(ctx, args[1:], stderr)
	case "hook":
		return hook(args[1:], stdin, stderr)
	case "status":
		return status(args[1:], stderr)
	case "login":
		return login(args[1:], stderr)
	case "submit":
		return submit(args[1:], stderr)
	case "import-hackatime":
		return importHackatime(args[1:], stderr)
	case "import-logs":
		return importLogs(args[1:], stdin, stderr)
	case "service":
		return svc(args[1:], stderr)
	case "init":
		return initCmd(args[1:], stdin, stderr)
	case "setup":
		return setupCmd(args[1:], stdin, stderr)
	case "doctor":
		return doctor(args[1:], stderr)
	case "exclude":
		return exclude(args[1:], stderr)
	case "pause":
		return pause(args[1:], stderr)
	case "resume":
		return resume(args[1:], stderr)
	case "retention":
		return retention(args[1:], stderr)
	case "forward":
		return forward(args[1:], stderr)
	case "version":
		fmt.Fprintln(Stdout, "vibetime "+Version)
		return 0
	case "help", "-h", "-help", "--help":
		fmt.Fprint(Stdout, usage)
		return 0
	}
	fmt.Fprint(stderr, usage)
	return 2
}

// isHelp reports whether args ask for help (-h, -help, --help), for commands that take
// positional arguments instead of flags.
func isHelp(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "-h", "-help", "--h", "--help":
		return true
	}
	return false
}

// printHelp writes a command's usage line to stdout for -h; it always succeeds.
func printHelp(line string) int {
	fmt.Fprintln(Stdout, line)
	return 0
}

// parseFlags parses a subcommand's flags. -h/--help prints the usage line and flags to stdout
// and exits 0 without running the command; any other parse error prints them to stderr and
// exits 2. ok is false whenever the command must return code instead of running.
func parseFlags(fs *flag.FlagSet, args []string, stderr io.Writer, line string) (code int, ok bool) {
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	err := fs.Parse(args)
	if err == nil {
		return 0, true
	}
	w, code := stderr, 2
	if errors.Is(err, flag.ErrHelp) {
		w, code = Stdout, 0
	}
	fmt.Fprintln(w, line)
	fs.SetOutput(w)
	fs.PrintDefaults()
	fs.SetOutput(stderr)
	return code, false
}

func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func serve(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", DefaultAddr, "loopback listen address")
	db := fs.String("db", filepath.Join(dataDir(), "events.db"), "SQLite path")
	if code, ok := parseFlags(fs, args, stderr, "usage: vibetime serve [-addr 127.0.0.1:PORT] [-db PATH]"); !ok {
		return code
	}
	if !IsLoopback(*addr) {
		fmt.Fprintf(stderr, "refusing non-loopback address %q\n", *addr)
		return 2
	}
	if err := os.MkdirAll(filepath.Dir(*db), 0o700); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	s, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer s.Close()
	ctl := &control.Store{Dir: dataDir()}
	// Computer-use agents (Skydive and the like) drive the computer with synthetic input, which
	// presence can't tell from a person. While one drives, presence records no Active events.
	agents, err := driver.LoadAgents(dataDir())
	if err != nil {
		fmt.Fprintln(stderr, "agents.json:", err)
	}
	dw := &driver.Watcher{Snapshot: driver.System, Agents: agents, Interval: 15 * time.Second, Now: time.Now,
		Emit: func(e event.Event) {
			if presenceAllowed(ctl, time.Now()) {
				s.Append(e)
			}
		}}
	// Jigglers and mouse-moving scripts reset the idle counter too. While one is seen, attend
	// ignores presence. Presence samples every 3s so a beat as short as 5s can be found.
	sources, err := fakeinput.LoadSources(dataDir())
	if err != nil {
		fmt.Fprintln(stderr, "fake-input.json:", err)
	}
	fw := &fakeinput.Watcher{Snapshot: fakeinput.System, Sources: sources, Interval: 15 * time.Second, Now: time.Now,
		Processes: func() ([]string, error) { s, err := driver.System(); return s.Processes, err },
		Excuse:    dw.Driving,
		Emit: func(e event.Event) {
			if presenceAllowed(ctl, time.Now()) {
				s.Append(e)
			}
		}}
	// Presence carries no project, so it is gated (see presenceAllowed) before it is stored.
	w := &presence.Watcher{Idle: presence.System, Threshold: 2 * time.Minute, Interval: 3 * time.Second, Now: time.Now,
		Suppress: dw.Driving, OnSample: fw.Observe,
		Emit: func(e event.Event) {
			if presenceAllowed(ctl, time.Now()) {
				s.Append(e)
			}
		}}
	ctx, cancel := context.WithCancel(ctx)
	// On return: stop the background loops and give them a moment to finish their current
	// write before the deferred s.Close runs (defers run last-in, first-out).
	var wg sync.WaitGroup
	defer func() {
		cancel()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			fmt.Fprintln(stderr, "shutdown: background work still running; closing anyway")
		}
	}()
	bg := func(f func()) {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}
	bg(func() { dw.Run(ctx) })
	bg(func() { fw.Run(ctx) })
	bg(func() { w.Run(ctx) })
	bg(func() { scrubLoop(ctx, s, ctl, stderr) })
	if cfg, err := syncer.LoadConfig(dataDir()); err == nil && cfg.Server != "" {
		sy := &syncer.Syncer{Store: s, Cfg: cfg, Now: time.Now}
		bg(func() { sy.Run(time.Minute, ctx.Done(), func(err error) { fmt.Fprintln(stderr, "sync:", err) }) })
		fmt.Fprintf(stderr, "syncing to %s as device %s\n", cfg.Server, cfg.Device)
	}
	local := &api.Server{Store: s, Now: time.Now, Control: ctl}
	// Codex writes its own session logs: following them needs no setup.
	if dir := codexlog.DefaultDir(); dir != "" && os.Getenv("VIBETIME_CODEX_LOGS") != "off" {
		local.Codex = &codexlog.Reader{Dir: dir, Now: time.Now, Emit: func(evs []event.Event) {
			if err := local.Record(evs); err != nil {
				fmt.Fprintln(stderr, "codex log:", err)
			}
		}}
		bg(func() { local.Codex.Run(ctx, 2*time.Second) })
	}
	srv := &http.Server{Addr: *addr, Handler: local.Handler(), ReadHeaderTimeout: 5 * time.Second}
	fmt.Fprintf(stderr, "vibetime listening on %s (db %s)\n", *addr, *db)
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		fmt.Fprintln(stderr, err)
		return 1
	case <-ctx.Done():
		fmt.Fprintln(stderr, "vibetime shutting down")
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		if err := srv.Shutdown(sc); err != nil {
			fmt.Fprintln(stderr, "shutdown:", err)
		}
		return 0
	}
}

// changeHold is how long presence is withheld after an exclude or pause change.
const changeHold = time.Minute

// presenceAllowed reports whether a presence event may be stored now. Presence carries no folder,
// so it is withheld while paused, while the latest event's folder is excluded, and for a minute
// after an exclude or pause change (the latest folder may be stale then). An unreadable control
// file also withholds it: presence is evidence, so when in doubt it is not recorded.
func presenceAllowed(ctl *control.Store, now time.Time) bool {
	cfg, err := ctl.Load()
	if err != nil {
		return false
	}
	return !cfg.Paused(now) && !cfg.Excludes(ctl.LastCwd()) && !cfg.ChangedWithin(now, changeHold)
}

// scrubLoop removes prompt text older than the configured retention at start and then hourly.
// The chain keeps every hash and length, so verification is unaffected.
func scrubLoop(ctx context.Context, s *store.Store, ctl *control.Store, stderr io.Writer) {
	run := func() {
		cfg, err := ctl.Load()
		if err != nil {
			fmt.Fprintln(stderr, "retention:", err)
			return
		}
		days := cfg.Retention()
		if days == 0 {
			return
		}
		n, err := s.Scrub(time.Now().AddDate(0, 0, -days))
		if err != nil {
			fmt.Fprintln(stderr, "retention:", err)
		}
		if n > 0 {
			fmt.Fprintf(stderr, "retention: removed prompt text from %d events older than %d days\n", n, days)
		}
	}
	run()
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// hook reads a harness payload (stdin, or the last argument for Codex notify) and forwards
// it. It always returns 0 so it can never break the harness.
func hook(args []string, stdin io.Reader, stderr io.Writer) int {
	if isHelp(args) {
		return printHelp("usage: vibetime hook <harness> [payload]  (payload is read from stdin when omitted)")
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "vibetime hook: harness name required")
		return 0
	}
	var raw []byte
	if len(args) > 1 {
		raw = []byte(args[len(args)-1])
	} else {
		raw, _ = io.ReadAll(io.LimitReader(stdin, 4<<20))
	}
	if r := hooks.Reply(args[0], raw); r != "" {
		fmt.Fprintln(Stdout, r) // answer first: the harness may wait for it
	}
	evs, err := hooks.Parse(args[0], raw, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "vibetime hook:", err)
		return 0
	}
	os.MkdirAll(dataDir(), 0o700)
	if err := client.New(agentURL(), filepath.Join(dataDir(), "spool.jsonl")).Send(evs); err != nil {
		fmt.Fprintln(stderr, "vibetime hook:", err)
	}
	return 0
}

func login(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	srv := fs.String("server", "", "server URL")
	handle := fs.String("handle", "", "new account handle (open-signup servers)")
	token := fs.String("token", "", "existing API token (from the website)")
	const line = "usage: vibetime login -server URL (-handle NAME | -token TOKEN)"
	if code, ok := parseFlags(fs, args, stderr, line); !ok {
		return code
	}
	if *srv == "" || (*handle == "") == (*token == "") || fs.NArg() != 0 {
		fmt.Fprintln(stderr, line)
		return 2
	}
	var cfg syncer.Config
	var err error
	var who string
	if *token != "" {
		// Verify the token against the server before saving, so a bad token fails here
		// rather than silently storing and only erroring later at sync (401)/submit.
		if who, err = syncer.Verify(*srv, *token, nil); err == nil {
			err = syncer.SaveConfig(dataDir(), syncer.Config{Server: *srv, Token: *token})
		}
		if err == nil {
			cfg, err = syncer.LoadConfig(dataDir())
		}
	} else {
		cfg, err = syncer.Login(dataDir(), *srv, *handle, nil)
		who = *handle
	}
	if err != nil {
		fmt.Fprintln(stderr, "login:", err)
		return 1
	}
	as := ""
	if who != "" {
		as = " as " + who
	}
	fmt.Fprintf(stderr, "logged in to %s%s (device %s); restart `vibetime serve` to start syncing\n", cfg.Server, as, cfg.Device)
	return 0
}

func submit(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "", "project name")
	repo := fs.String("repo", "", "repository, e.g. github.com/you/project")
	from := fs.String("from", "", "start (RFC3339)")
	to := fs.String("to", "", "end (RFC3339, default now)")
	prompts := fs.Bool("include-prompts", false, "upload this project's prompt text (otherwise only hashes and lengths)")
	db := fs.String("db", filepath.Join(dataDir(), "events.db"), "SQLite path")
	const line = "usage: vibetime submit -project NAME -repo REPO -from RFC3339 [-to RFC3339] [-include-prompts]"
	if code, ok := parseFlags(fs, args, stderr, line); !ok {
		return code
	}
	if *project == "" || *repo == "" || *from == "" || fs.NArg() != 0 {
		var missing []string
		for _, f := range []struct{ name, v string }{{"-project", *project}, {"-repo", *repo}, {"-from", *from}} {
			if f.v == "" {
				missing = append(missing, f.name)
			}
		}
		if len(missing) > 0 {
			fmt.Fprintf(stderr, "submit: missing %s\n", strings.Join(missing, ", "))
		}
		fmt.Fprintln(stderr, line)
		return 2
	}
	f, err1 := time.Parse(time.RFC3339, *from)
	t := time.Now()
	var err2 error
	if *to != "" {
		t, err2 = time.Parse(time.RFC3339, *to)
	}
	if err1 != nil || err2 != nil {
		fmt.Fprintln(stderr, "submit: times must be RFC3339, e.g. 2026-11-18T15:00:00Z")
		return 2
	}
	if !f.Before(t) {
		fmt.Fprintf(stderr, "submit: -from (%s) must be before -to (%s)\n", f.Format(time.RFC3339), t.Format(time.RFC3339))
		return 2
	}
	cfg, err := syncer.LoadConfig(dataDir())
	if err != nil {
		fmt.Fprintln(stderr, "submit: not logged in (run vibetime login)")
		return 1
	}
	s, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer s.Close()
	if *prompts {
		evs, err := s.Range(f, t)
		if err != nil {
			fmt.Fprintln(stderr, "submit:", err)
			return 1
		}
		if lost := lostPrompts(evs, *project); lost > 0 {
			fmt.Fprintf(stderr, "submit: warning: %d prompts in this window have no stored text (removed by retention, or never kept); those are uploaded as hashes and lengths only\n", lost)
		}
	}
	sub, err := (&syncer.Syncer{Store: s, Cfg: cfg, Now: time.Now}).Submit(*project, hooks.NormalizeRepo(*repo), f, t, *prompts)
	if err != nil {
		fmt.Fprintln(stderr, "submit:", err)
		return 1
	}
	fmt.Fprintf(stderr, "submission %d: %s, %.1fh verified, risk %d\n", sub.ID, sub.Status, float64(sub.VerifiedSeconds)/3600, sub.Risk)
	for _, fl := range sub.Result.Flags {
		fmt.Fprintf(stderr, "  [%s] %s\n", fl.Code, fl.Detail)
	}
	return 0
}

// lostPrompts counts the project's prompts that were recorded with text but have none now
// (scrubbed by retention). Such prompts can only be uploaded as hashes.
func lostPrompts(evs []event.Event, project string) int {
	n := 0
	for _, e := range evs {
		if e.Kind == event.Prompt && e.Project == project && e.PromptText == "" && e.PromptLen > 0 {
			n++
		}
	}
	return n
}

// svcInstall/svcUninstall are swapped in tests so they never touch the real machine.
var svcInstall, svcUninstall = service.Install, service.Uninstall

func svc(args []string, stderr io.Writer) int {
	const line = "usage: vibetime service install|uninstall"
	if isHelp(args) {
		return printHelp(line)
	}
	var err error
	switch {
	case len(args) == 1 && args[0] == "install":
		err = svcInstall()
	case len(args) == 1 && args[0] == "uninstall":
		err = svcUninstall()
	default:
		fmt.Fprintln(stderr, line)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "service:", err)
		return 1
	}
	if args[0] == "install" {
		fmt.Fprintln(stderr, "installed: vibetime now starts at login")
	} else {
		fmt.Fprintln(stderr, "uninstalled")
	}
	return 0
}

func importHackatime(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("import-hackatime", flag.ContinueOnError)
	fs.SetOutput(stderr)
	key := fs.String("key", os.Getenv("HACKATIME_API_KEY"), "Hackatime API key (or HACKATIME_API_KEY)")
	since := fs.String("since", "2024-01-01", "first day to import (YYYY-MM-DD)")
	base := fs.String("hackatime-url", syncer.HackatimeURL, "Hackatime API base")
	const line = "usage: vibetime import-hackatime -key KEY [-since 2024-01-01]"
	if code, ok := parseFlags(fs, args, stderr, line); !ok {
		return code
	}
	if *key == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, line)
		return 2
	}
	from, err := time.Parse("2006-01-02", *since)
	if err != nil {
		fmt.Fprintln(stderr, "import-hackatime: -since must be YYYY-MM-DD")
		return 2
	}
	cfg, err := syncer.LoadConfig(dataDir())
	if err != nil {
		fmt.Fprintln(stderr, "import-hackatime: not logged in (run vibetime login)")
		return 1
	}
	n, err := (&syncer.Syncer{Cfg: cfg, Now: time.Now}).ImportHackatime(*base, *key, from, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "import-hackatime:", err)
		return 1
	}
	fmt.Fprintf(stderr, "imported %d project-days from Hackatime (shown as unverified; they never count toward submissions)\n", n)
	return 0
}

func status(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	days := fs.Int("days", 7, "number of days to summarize (at least 1)")
	db := fs.String("db", filepath.Join(dataDir(), "events.db"), "SQLite path")
	const line = "usage: vibetime status [-days N]"
	if code, ok := parseFlags(fs, args, stderr, line); !ok {
		return code
	}
	if *days < 1 {
		fmt.Fprintf(stderr, "status: -days must be at least 1, got %d\n", *days)
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, line)
		return 2
	}
	s, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer s.Close()
	now := time.Now()
	evs, err := s.Range(now.AddDate(0, 0, -*days), now.Add(time.Minute))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	cfg, cfgErr := (&control.Store{Dir: dataDir()}).Load()
	printState(cfgErr == nil && cfg.Paused(now))
	fmt.Fprint(Stdout, colorReport(report.Render(evs, now, *days, time.Local)))
	if cfgErr == nil {
		if cfg.Paused(now) {
			fmt.Fprintln(Stdout, paint(yellow, fmt.Sprintf("recording paused until %s (vibetime resume to end early)", cfg.PausedUntil.Local().Format("Mon 15:04"))))
		}
		if len(cfg.Excluded) > 0 {
			fmt.Fprintf(Stdout, "excluded folders: %d (vibetime exclude -list)\n", len(cfg.Excluded))
		}
	}
	return 0
}

// printState says up front whether anything is being recorded and where it goes.
func printState(paused bool) {
	c := &http.Client{Timeout: time.Second}
	res, err := c.Get(agentURL() + "/v1/health")
	running := err == nil && res.StatusCode == 200
	if err == nil {
		res.Body.Close()
	}
	switch {
	case !running:
		fmt.Fprint(Stdout, paint(red, "● not running")+": run `vibetime service install`")
	case paused:
		fmt.Fprint(Stdout, paint(yellow, "● paused"))
	default:
		fmt.Fprint(Stdout, paint(green, "● recording"))
	}
	if cfg, err := syncer.LoadConfig(dataDir()); err == nil && cfg.Server != "" {
		fmt.Fprintf(Stdout, " · syncing to %s\n\n", cfg.Server)
	} else {
		fmt.Fprint(Stdout, " · not signed in, hours stay on this computer\n\n")
	}
}

// colorReport highlights the plain report line by line, so its text is the same either way.
func colorReport(r string) string {
	if !colorOn(Stdout) {
		return r
	}
	lines := strings.Split(r, "\n")
	for i, l := range lines {
		switch {
		case i == 0:
			lines[i] = paint(bold, l)
		case strings.HasPrefix(l, "  Today "):
			lines[i] = "  Today    " + paint("1;32", strings.TrimPrefix(l, "  Today    "))
		case strings.HasPrefix(l, "  Total "):
			if at := strings.LastIndex(l, "   "); at > len("  Total    ") {
				lines[i] = "  Total    " + paint(bold, l[len("  Total    "):at]) + "   " + paint(cyan, l[at+3:])
			}
		case strings.HasPrefix(l, "  Project "):
			lines[i] = paint(dim, l)
		case strings.HasPrefix(l, "  How you worked:"):
			lines[i] = paint(cyan, l)
		case strings.HasPrefix(l, "  Unverified"), strings.HasPrefix(l, "  Agent driving"), strings.HasPrefix(l, "  Fake input"), strings.HasPrefix(l, "  No tracked time"):
			lines[i] = paint(yellow, l)
		}
	}
	return strings.Join(lines, "\n")
}

func exclude(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("exclude", flag.ContinueOnError)
	fs.SetOutput(stderr)
	list := fs.Bool("list", false, "list excluded folders")
	remove := fs.String("remove", "", "stop excluding this folder")
	ctl := &control.Store{Dir: dataDir()}
	if code, ok := parseFlags(fs, args, stderr, "usage: vibetime exclude <folder> | -list | -remove <folder>"); !ok {
		return code
	}
	if *list {
		cfg, err := ctl.Load()
		if err != nil {
			fmt.Fprintln(stderr, "exclude:", err)
			return 1
		}
		for _, f := range cfg.Excluded {
			fmt.Fprintln(Stdout, f)
		}
		return 0
	}
	if *remove != "" {
		removed, err := ctl.Include(*remove)
		if err != nil {
			fmt.Fprintln(stderr, "exclude:", err)
			return 1
		}
		if !removed {
			fmt.Fprintln(stderr, "exclude: that folder was not excluded")
			return 1
		}
		fmt.Fprintln(stderr, "no longer excluded")
		return 0
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: vibetime exclude <folder> | -list | -remove <folder>")
		return 2
	}
	p, err := ctl.Exclude(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "exclude:", err)
		return 1
	}
	fmt.Fprintf(stderr, "excluded %s: nothing inside it is recorded from now on\n", p)
	return 0
}

func retention(args []string, stderr io.Writer) int {
	const line = "usage: vibetime retention [DAYS]  (0 keeps prompt text forever; at most 36500)"
	if isHelp(args) {
		return printHelp(line)
	}
	ctl := &control.Store{Dir: dataDir()}
	if len(args) == 0 {
		cfg, err := ctl.Load()
		if err != nil {
			fmt.Fprintln(stderr, "retention:", err)
			return 1
		}
		if cfg.Retention() == 0 {
			fmt.Fprintln(Stdout, "prompt text is kept forever")
		} else {
			fmt.Fprintf(Stdout, "prompt text is kept for %d days, then removed from the local database (hashes stay)\n", cfg.Retention())
		}
		return 0
	}
	days, err := strconv.Atoi(args[0])
	if len(args) != 1 || err != nil || days < 0 {
		fmt.Fprintln(stderr, line)
		return 2
	}
	if days > MaxRetentionDays {
		fmt.Fprintf(stderr, "retention: %d days is too many; use at most %d, or 0 to keep prompt text forever\n", days, MaxRetentionDays)
		return 2
	}
	// The value is validated above, so a failure here is reading or writing control.json.
	if err := ctl.SetRetention(days); err != nil {
		fmt.Fprintln(stderr, "retention:", err)
		return 1
	}
	fmt.Fprintln(stderr, "saved; the running agent applies it within the hour. Removed text cannot be restored")
	return 0
}

func pause(args []string, stderr io.Writer) int {
	const line = "usage: vibetime pause [30m|1h|2h|tomorrow]"
	if isHelp(args) {
		return printHelp(line)
	}
	arg := "30m"
	if len(args) == 1 {
		arg = args[0]
	} else if len(args) > 1 {
		fmt.Fprintln(stderr, line)
		return 2
	}
	until, err := control.ParsePause(arg, time.Now())
	if err != nil {
		// control's message may already start with "pause:"; print the prefix exactly once.
		fmt.Fprintln(stderr, "pause: "+strings.TrimPrefix(err.Error(), "pause: "))
		return 2
	}
	if err := (&control.Store{Dir: dataDir()}).Pause(until); err != nil {
		fmt.Fprintln(stderr, "pause:", err)
		return 1
	}
	fmt.Fprintf(stderr, "paused until %s; vibetime resume ends it early\n", until.Local().Format("Mon 15:04"))
	return 0
}

func resume(args []string, stderr io.Writer) int {
	const line = "usage: vibetime resume  (ends a pause early)"
	if isHelp(args) {
		return printHelp(line)
	}
	if len(args) != 0 {
		fmt.Fprintln(stderr, line)
		return 2
	}
	if err := (&control.Store{Dir: dataDir()}).Resume(); err != nil {
		fmt.Fprintln(stderr, "resume:", err)
		return 1
	}
	fmt.Fprintln(stderr, "resumed")
	return 0
}

func forward(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("forward", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "", "endpoint to receive a copy of each WakaTime heartbeat (e.g. your Hackatime API)")
	key := fs.String("key", "", "API key sent as HTTP Basic auth (WakaTime style)")
	off := fs.Bool("off", false, "stop forwarding")
	if code, ok := parseFlags(fs, args, stderr, "usage: vibetime forward -url URL [-key KEY] | -off"); !ok {
		return code
	}
	ctl := &control.Store{Dir: dataDir()}
	var err error
	switch {
	case *off:
		err = ctl.SetForward("", "")
	case *url != "":
		err = ctl.SetForward(*url, *key)
	default:
		cfg, lerr := ctl.Load()
		if lerr != nil {
			fmt.Fprintln(stderr, "forward:", lerr)
			return 1
		}
		if cfg.ForwardURL == "" {
			fmt.Fprintln(stderr, "forwarding is off; usage: vibetime forward -url URL [-key KEY] | -off")
		} else {
			fmt.Fprintf(stderr, "forwarding heartbeats to %s\n", cfg.ForwardURL)
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "forward:", err)
		return 2
	}
	fmt.Fprintln(stderr, "forward settings saved (the running agent picks them up on the next heartbeat)")
	return 0
}
