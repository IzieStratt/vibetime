package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestConfirm(t *testing.T) {
	oldTTY, oldOut := isTerminal, Stdout
	defer func() { isTerminal, Stdout = oldTTY, oldOut }()
	Stdout = &bytes.Buffer{}
	for _, c := range []struct {
		tty  bool
		in   string
		want bool
	}{
		{true, "\n", true}, {true, "y\n", true}, {true, "n\n", false}, {true, "nope\n", false}, {true, "", false},
		{false, "\n", false}, {false, "", false}, {false, "y\n", true}, {false, "yes", true},
	} {
		isTerminal = func(any) bool { return c.tty }
		if got := confirm("Go?", strings.NewReader(c.in)); got != c.want {
			t.Errorf("tty=%v in=%q: %v", c.tty, c.in, got)
		}
	}
}

func TestNoColor(t *testing.T) {
	old := isTerminal
	defer func() { isTerminal = old }()
	isTerminal = func(any) bool { return true }
	t.Setenv("NO_COLOR", "1")
	if got := paintFor(os.Stdout, red, "x"); got != "x" {
		t.Fatalf("%q", got)
	}
	if got := paintFor(&bytes.Buffer{}, red, "x"); got != "x" {
		t.Fatalf("%q", got)
	}
}
