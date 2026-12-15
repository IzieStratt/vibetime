package driver

import (
	"regexp"
	"strings"
)

// pidLine matches a `pmset -g assertions` line naming its holder:
//
//	pid 712(SkyComputerUseService): [0x0001] 00:00:05 PreventUserIdleDisplaySleep named: "Computer Use display sleep prevention"
var pidLine = regexp.MustCompile(`pid \d+\(([^)]*)\):.*?named:\s*"([^"]*)"`)

// parsePmset reads the per-process assertions from `pmset -g assertions`.
func parsePmset(out string) []Assertion {
	var as []Assertion
	for _, l := range strings.Split(out, "\n") {
		if m := pidLine.FindStringSubmatch(l); m != nil {
			as = append(as, Assertion{Owner: m[1], Name: m[2]})
		}
	}
	return as
}

// parseInhibit reads `systemd-inhibit --list --no-legend --no-pager` output. Columns are
// separated by runs of two or more spaces: WHO UID USER PID COMM WHAT WHY MODE.
func parseInhibit(out string) []Assertion {
	sep := regexp.MustCompile(`\s{2,}`)
	var as []Assertion
	for _, l := range strings.Split(out, "\n") {
		f := sep.Split(strings.TrimSpace(l), -1)
		if len(f) < 8 {
			continue
		}
		as = append(as, Assertion{Owner: f[4], Name: f[0] + " " + f[6]})
	}
	return as
}

// parsePs reads `ps -axo comm=` output (one executable path per line).
func parsePs(out string) []string {
	var ps []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			ps = append(ps, l)
		}
	}
	return ps
}
