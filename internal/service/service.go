// Package service registers `vibetime serve` to start at login, per user, with no admin
// rights: launchd on macOS, systemd --user on Linux, Task Scheduler on Windows.
package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"
)

const Label = "com.vibetime.agent"

// Plan is what install does on one OS: write File (if any) then run Commands.
type Plan struct {
	File     string
	Content  string
	Commands [][]string
	Remove   [][]string // uninstall commands (run before deleting File)
	// UTF16 writes Content as UTF-16LE with a BOM, the encoding schtasks /XML expects.
	UTF16 bool
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// For returns the install plan for goos. exe is the absolute vibetime binary path.
func For(goos, exe, home string) (Plan, error) {
	switch goos {
	case "darwin":
		f := filepath.Join(home, "Library", "LaunchAgents", Label+".plist")
		log := filepath.Join(home, "Library", "Logs", "vibetime.log")
		return Plan{
			File: f,
			Content: `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>` + Label + `</string>
  <key>ProgramArguments</key><array><string>` + xmlEscape(exe) + `</string><string>serve</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Background</string>
  <key>StandardErrorPath</key><string>` + xmlEscape(log) + `</string>
</dict></plist>
`,
			Commands: [][]string{{"launchctl", "unload", f}, {"launchctl", "load", "-w", f}},
			Remove:   [][]string{{"launchctl", "unload", "-w", f}},
		}, nil
	case "linux":
		f := filepath.Join(home, ".config", "systemd", "user", "vibetime.service")
		return Plan{
			File: f,
			Content: `[Unit]
Description=vibetime AI time tracker

[Service]
ExecStart="` + exe + `" serve
Restart=on-failure
Nice=10

[Install]
WantedBy=default.target
`,
			Commands: [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", "vibetime.service"}, {"systemctl", "--user", "restart", "vibetime.service"}},
			Remove:   [][]string{{"systemctl", "--user", "disable", "--now", "vibetime.service"}},
		}, nil
	case "windows":
		// A per-user logon task defined in XML: the schtasks flags can't turn off the defaults
		// that stop a task on battery and kill it after 72 hours. LeastPrivilege = no admin;
		// /F overwrites.
		f := filepath.Join(home, "AppData", "Local", "vibetime", "vibetime-task.xml")
		return Plan{
			File:    f,
			Content: windowsTaskXML(exe, windowsUser()),
			UTF16:   true,
			Commands: [][]string{
				{"schtasks", "/Create", "/F", "/TN", "vibetime", "/XML", f},
				{"schtasks", "/Run", "/TN", "vibetime"},
			},
			Remove: [][]string{{"schtasks", "/End", "/TN", "vibetime"}, {"schtasks", "/Delete", "/F", "/TN", "vibetime"}},
		}, nil
	}
	return Plan{}, fmt.Errorf("unsupported OS %q", goos)
}

// windowsUser returns DOMAIN\user for the logon trigger ("" = any user, which needs admin).
var windowsUser = func() string {
	u := os.Getenv("USERNAME")
	if u == "" {
		return ""
	}
	if d := os.Getenv("USERDOMAIN"); d != "" {
		return d + `\` + u
	}
	return u
}

// windowsTaskXML is the Task Scheduler definition: start at the user's logon, run without a
// time limit, keep running on battery, and restart (every minute, up to 999 times) if it fails.
func windowsTaskXML(exe, user string) string {
	userID := ""
	if user != "" {
		userID = "\n      <UserId>" + xmlEscape(user) + "</UserId>"
	}
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>vibetime AI time tracker</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>` + userID + `
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>` + xmlEscape(exe) + `</Command>
      <Arguments>serve</Arguments>
    </Exec>
  </Actions>
</Task>
`
}

// encodeUTF16 returns s as UTF-16LE with a byte order mark.
func encodeUTF16(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2, 2+2*len(u))
	b[0], b[1] = 0xFF, 0xFE
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return b
}

// Runner executes a command; replaced in tests.
var Runner = func(args []string) error {
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func current() (Plan, error) {
	exe, home, err := Executable()
	if err != nil {
		return Plan{}, err
	}
	return For(runtime.GOOS, exe, home)
}

// Executable returns the path to register for this binary (stable across package manager
// upgrades) and the user's home directory.
func Executable() (exe, home string, err error) {
	exe, err = os.Executable()
	if err != nil {
		return "", "", err
	}
	home, err = os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	cands := []string{exe}
	// On Linux os.Executable is already resolved (/proc/self/exe); the PATH entry the user ran
	// (e.g. ~/.nix-profile/bin/vibetime) is the stable name.
	if len(os.Args) > 0 && !strings.ContainsAny(os.Args[0], `/\`) {
		if p, err := exec.LookPath(os.Args[0]); err == nil {
			if a, err := filepath.Abs(p); err == nil {
				cands = append(cands, a)
			}
		}
	}
	return chooseExe(cands, filepath.EvalSymlinks, home), home, nil
}

// chooseExe picks the binary path to register. Package managers install versioned files
// (Homebrew's Cellar/Caskroom, the nix store) behind a stable symlink; registering the resolved
// file breaks the service on the next upgrade, so a stable symlink that resolves to the same file
// wins. Otherwise the resolved path is used, so an ad-hoc symlink that later moves doesn't matter.
func chooseExe(cands []string, resolve func(string) (string, error), home string) string {
	if len(cands) == 0 {
		return ""
	}
	resolved, err := resolve(cands[0])
	if err != nil {
		resolved = cands[0]
	}
	for _, c := range cands {
		if c == resolved || versionedPath(c) {
			continue
		}
		if r, err := resolve(c); err != nil || r != resolved {
			continue
		}
		if stableBinDir(filepath.Dir(c), home) || versionedPath(resolved) {
			return c
		}
	}
	return resolved
}

// versionedPath reports whether p is inside a package manager's per-version tree.
func versionedPath(p string) bool {
	p = filepath.ToSlash(p)
	for _, seg := range []string{"/nix/store/", "/Cellar/", "/Caskroom/", "/.linuxbrew/Cellar/"} {
		if strings.Contains(p, seg) {
			return true
		}
	}
	return false
}

// stableBinDir reports whether dir is a package manager's or the system's bin directory whose
// entries keep their name across upgrades.
func stableBinDir(dir, home string) bool {
	dir = filepath.ToSlash(filepath.Clean(dir))
	h := filepath.ToSlash(home)
	for _, d := range []string{
		"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/home/linuxbrew/.linuxbrew/bin",
		"/run/current-system/sw/bin", "/nix/var/nix/profiles/default/bin",
		h + "/.nix-profile/bin", h + "/.local/state/nix/profile/bin", h + "/.local/bin", h + "/go/bin",
	} {
		if dir == d {
			return true
		}
	}
	return strings.HasPrefix(dir, "/etc/profiles/per-user/") && strings.HasSuffix(dir, "/bin")
}

func Install() error {
	p, err := current()
	if err != nil {
		return err
	}
	return apply(p)
}

func apply(p Plan) error {
	if p.File != "" {
		if err := os.MkdirAll(filepath.Dir(p.File), 0o755); err != nil {
			return err
		}
		b := []byte(p.Content)
		if p.UTF16 {
			b = encodeUTF16(p.Content)
		}
		if err := os.WriteFile(p.File, b, 0o644); err != nil {
			return err
		}
	}
	for i, c := range p.Commands {
		// launchctl unload of a not-yet-loaded job fails harmlessly
		if err := Runner(c); err != nil && !(i == 0 && len(p.Commands) > 1 && c[0] == "launchctl") {
			return err
		}
	}
	return nil
}

func Uninstall() error {
	p, err := current()
	if err != nil {
		return err
	}
	return remove(p)
}

func remove(p Plan) error {
	var first error
	for _, c := range p.Remove {
		if err := Runner(c); err != nil && first == nil {
			first = err
		}
	}
	if p.File != "" {
		if err := os.Remove(p.File); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return first
}
