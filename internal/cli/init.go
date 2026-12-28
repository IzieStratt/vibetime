package cli

import (
	"flag"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"runtime"
	"strings"

	"github.com/IzieStratt/vibetime/internal/service"
	"github.com/IzieStratt/vibetime/internal/syncer"
)

// DefaultServer is the hosted vibetime server "init" signs in to.
const DefaultServer = "https://vs.izie.top/vibetime/app"

// installService and openBrowser are swapped in tests.
var (
	installService = service.Install
	openBrowser    = func(url string) {
		name, args := "xdg-open", []string{url}
		switch runtime.GOOS {
		case "darwin":
			name = "open"
		case "windows":
			name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
		}
		c := exec.Command(name, args...)
		if c.Start() == nil {
			go c.Wait()
		}
	}
)

// The sign-in page shows a whole "vibetime login" line, so accept that or the bare token.
var tokenRe = regexp.MustCompile(`vt_[0-9a-f]+`)

// readLine reads up to a newline without buffering past it, so a later prompt still gets
// its own line when stdin is a pipe.
func readLine(r io.Reader) string {
	s, _ := readEntered(r)
	return s
}

// readEntered is readLine that also reports whether Enter was pressed, as opposed to the input
// just ending.
func readEntered(r io.Reader) (string, bool) {
	var line []byte
	entered := false
	b := make([]byte, 1)
	for len(line) < 4096 {
		n, err := r.Read(b)
		if n == 1 {
			if b[0] == '\n' {
				entered = true
				break
			}
			line = append(line, b[0])
		}
		if err != nil {
			break
		}
	}
	return strings.TrimSpace(string(line)), entered
}

// confirm asks a yes/no question. At a terminal, Enter means yes. Anywhere else only a typed
// "y" or "yes" does, so a script or a closed input never edits configs by default.
func confirm(question string, stdin io.Reader) bool {
	tty := isTerminal(stdin)
	choices := "[y/N]"
	if tty {
		choices = "[Y/n]"
	}
	fmt.Fprintf(Stdout, "%s %s ", paint(bold, question), choices)
	a, entered := readEntered(stdin)
	switch strings.ToLower(a) {
	case "y", "yes":
		return true
	case "":
		return tty && entered
	}
	return false
}

// initCmd is the one command to run after installing: sign in, start at login, set up the
// AI tools, then check. Every step is safe to repeat.
func initCmd(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", DefaultServer, "server to sign in to")
	local := fs.Bool("local", false, "don't sign in; keep hours on this computer")
	yes := fs.Bool("yes", false, "set up AI tools without asking")
	if code, ok := parseFlags(fs, args, stderr, "usage: vibetime init [-server URL | -local] [-yes]"); !ok {
		return code
	}
	code := 0

	// Sign in first: the service reads the login when it starts.
	cfg, err := syncer.LoadConfig(dataDir())
	switch {
	case err == nil && cfg.Server != "":
		fmt.Fprintf(Stdout, "%s Already signed in to %s\n", paint(green, "✓"), cfg.Server)
	case *local:
	default:
		url := strings.TrimRight(*server, "/")
		page := url + "/auth/login"
		fmt.Fprintf(Stdout, "%s %s\nThen paste the token or the whole command it shows (Enter to skip): ", paint(bold, "Sign in to sync your hours:"), paint(cyan, page))
		openBrowser(page)
		token := tokenRe.FindString(readLine(stdin))
		if token == "" {
			fmt.Fprintln(Stdout, "\n"+paint(yellow, "- Skipped.")+" Hours stay on this computer until you run `vibetime init` again.")
			break
		}
		who, err := syncer.Verify(url, token, nil)
		if err == nil {
			err = syncer.SaveConfig(dataDir(), syncer.Config{Server: url, Token: token})
		}
		if err != nil {
			fmt.Fprintln(stderr, paintFor(stderr, red, "✗ sign in:"), err)
			code = 1
		} else {
			fmt.Fprintf(Stdout, "%s Signed in as %s\n", paint(green, "✓"), paint(bold, who))
		}
	}

	if err := installService(); err != nil {
		fmt.Fprintf(stderr, "%s %v\nrun `vibetime serve` yourself\n", paintFor(stderr, red, "✗ couldn't start at login:"), err)
		code = 1
	} else {
		fmt.Fprintln(Stdout, paint(green, "✓")+" vibetime is running and will start when you log in")
	}

	fmt.Fprintln(Stdout, "\n"+paint(bold, "AI tools"))

	var setupArgs []string
	if *yes {
		setupArgs = []string{"-yes"}
	}
	if c := setupCmd(setupArgs, stdin, stderr); c != 0 {
		code = c
	}
	if code == 0 {
		fmt.Fprintln(Stdout, "\n"+paint(green, "✓ All set.")+" Restart your AI tools, then `vibetime status` shows your time.")
	} else {
		fmt.Fprintln(stderr, paintFor(stderr, yellow, "! Some steps didn't finish:")+" `vibetime doctor` shows what's left.")
	}
	return code
}
