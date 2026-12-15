package fakeinput

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/presence"
)

// Opt-in checks against the real system: VIBETIME_LIVE=1 go test -run Live ./internal/fakeinput
// TestLiveBeat moves the pointer by one pixel and back every 6 seconds for about 50 seconds,
// like a jiggler: keep hands off the mouse and keyboard while it runs.

func TestLiveDevices(t *testing.T) {
	if os.Getenv("VIBETIME_LIVE") == "" {
		t.Skip("set VIBETIME_LIVE=1")
	}
	s, err := System()
	if err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	t.Logf("%d pointing devices", len(s.Devices))
	for _, d := range s.Devices {
		t.Logf("  %04x:%04x %q virtual=%v", d.Vendor, d.Product, d.Name, d.Virtual)
	}
	t.Logf("detected: %v", Detect(s, Known, runtime.GOOS))
}

const jxaJiggler = `ObjC.import('CoreGraphics');
for (var i = 0; i < 9; i++) {
  var loc = $.CGEventGetLocation($.CGEventCreate(null));
  $.CGEventPost(0, $.CGEventCreateMouseEvent(null, 5, {x: loc.x + 1, y: loc.y}, 0));
  $.CGEventPost(0, $.CGEventCreateMouseEvent(null, 5, loc, 0));
  delay(6);
}`

func TestLiveBeat(t *testing.T) {
	if os.Getenv("VIBETIME_LIVE") == "" {
		t.Skip("set VIBETIME_LIVE=1")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("the stand-in jiggler is written for macOS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", jxaJiggler)
	if err := cmd.Start(); err != nil {
		t.Skip("osascript:", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var p Periodic
	var on bool
	var since time.Time
	start := time.Now()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for !on {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("stand-in jiggler failed: %v", err)
			}
			t.Fatalf("no beat found; gaps seen: %v (was the mouse or keyboard touched?)", p.gaps)
		case now := <-tick.C:
			d, err := presence.System()
			if err != nil {
				t.Fatal(err)
			}
			on, since = p.Observe(now, d)
		}
	}
	t.Logf("beat found after %v, dating from %v before the start; gaps %v",
		time.Since(start).Round(time.Second), start.Sub(since).Round(time.Second), p.gaps)
	cancel()
	<-done
}
