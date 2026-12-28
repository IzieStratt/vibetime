package cli

import (
	"io"
	"os"

	"github.com/mattn/go-isatty"
)

// ANSI styles. Each is a no-op unless output goes to a terminal that wants color.
const (
	bold   = "1"
	dim    = "2"
	red    = "1;31"
	green  = "32"
	yellow = "33"
	cyan   = "36"
)

// isTerminal reports whether v is a terminal (swapped in tests).
var isTerminal = func(v any) bool {
	f, ok := v.(*os.File)
	return ok && (isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd()))
}

// colorOn follows https://no-color.org: any non-empty NO_COLOR turns color off.
func colorOn(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && isTerminal(f) && enableANSI(f)
}

// paint styles s for Stdout.
func paint(style, s string) string { return paintFor(Stdout, style, s) }

func paintFor(w io.Writer, style, s string) string {
	if !colorOn(w) {
		return s
	}
	return "\x1b[" + style + "m" + s + "\x1b[0m"
}
