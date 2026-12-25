package driver

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// TestLiveSystem reads the real process and assertion lists. It runs only with
// VIBETIME_LIVE=1. On macOS and Linux it also starts a stand-in "agent" that holds a power
// assertion (caffeinate, or systemd-inhibit) and checks that it is detected while it runs.
func TestLiveSystem(t *testing.T) {
	if os.Getenv("VIBETIME_LIVE") != "1" {
		t.Skip("set VIBETIME_LIVE=1 to read this machine")
	}
	s, err := System()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d processes, %d assertions; driving now: %v", len(s.Processes), len(s.Assertions), Detect(s, Known))
	for _, a := range s.Assertions {
		t.Logf("assertion: %s: %s", a.Owner, a.Name)
	}
	var cmd *exec.Cmd
	stand := Agent{ID: "stand-in"}
	switch runtime.GOOS {
	case "darwin":
		cmd, stand.AssertionOwners = exec.Command("caffeinate", "-d", "-t", "20"), []string{"caffeinate"}
	case "linux":
		if exec.Command("systemd-inhibit", "--list", "--no-pager").Run() != nil {
			t.Skip("systemd-inhibit can't reach logind here")
		}
		cmd, stand.AssertionNames = exec.Command("systemd-inhibit", "--what=idle", "--why=computer use test", "sleep", "20"), []string{"computer use test"}
	case "windows":
		t.Log("Windows goes by process name only: add the agent's executable to agents.json")
		return
	default:
		t.Skip("no live check for", runtime.GOOS)
	}
	if err := cmd.Start(); err != nil {
		t.Skip("can't start the stand-in agent:", err)
	}
	defer cmd.Process.Kill()
	time.Sleep(2 * time.Second)
	s, err = System()
	if err != nil {
		t.Fatal(err)
	}
	if ids := Detect(s, append(append([]Agent(nil), Known...), stand)); len(ids) == 0 || ids[len(ids)-1] != "stand-in" {
		t.Fatalf("stand-in agent not detected: %v %+v", ids, s.Assertions)
	}
	t.Log("stand-in agent detected")
}
