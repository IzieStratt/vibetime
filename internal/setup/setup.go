// Package setup adds vibetime's hooks and plugins to the AI tools found on this computer,
// and removes them again. It only ever changes its own entries: other hooks and settings
// stay, and a file it can't parse is left alone.
package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"

	"github.com/IzieStratt/vibetime/plugins"
)

type format int

const (
	jsonHooks format = iota // merge hook entries into a shared JSON settings file
	ownFile                 // a file that belongs to vibetime alone
	codexTOML               // one top-level "notify" key in a shared TOML file
)

// Env is where to look and which command the hooks should run.
type Env struct {
	Home    string
	Getenv  func(string) string
	Command string // path or name of the vibetime binary
	GOOS    string
}

// Tool is one AI tool vibetime can set itself up in.
type Tool struct {
	Name string // harness name, as passed to "vibetime hook"
	Dir  string // the tool counts as installed when this directory exists
	File string // the file setup writes
	src  string // path inside plugins.Files
	kind format
}

// Tools lists every supported tool with its paths for this computer.
func Tools(env Env) []Tool {
	dir := func(override string, def ...string) string {
		if override != "" {
			if v := env.Getenv(override); v != "" {
				return v
			}
		}
		return filepath.Join(append([]string{env.Home}, def...)...)
	}
	xdg := env.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(env.Home, ".config")
	}
	tool := func(name, d, rel, src string, k format) Tool {
		return Tool{Name: name, Dir: d, File: filepath.Join(d, filepath.FromSlash(rel)), src: src, kind: k}
	}
	return []Tool{
		tool("claude-code", dir("CLAUDE_CONFIG_DIR", ".claude"), "settings.json", "claude-code/hooks/hooks.json", jsonHooks),
		tool("codex", dir("CODEX_HOME", ".codex"), "config.toml", "codex/config.toml", codexTOML),
		tool("gemini-cli", dir("", ".gemini"), "settings.json", "gemini-cli/settings.json", jsonHooks),
		tool("cursor", dir("", ".cursor"), "hooks.json", "cursor/hooks.json", jsonHooks),
		tool("copilot", dir("COPILOT_HOME", ".copilot"), "hooks/vibetime.json", "copilot/hooks.json", ownFile),
		tool("augment", dir("", ".augment"), "settings.json", "augment/settings.json", jsonHooks),
		tool("opencode", filepath.Join(xdg, "opencode"), "plugins/vibetime.ts", "opencode/vibetime.ts", ownFile),
		tool("amp", filepath.Join(xdg, "amp"), "plugins/vibetime.ts", "amp/vibetime.ts", ownFile),
		tool("pi", dir("", ".pi", "agent"), "extensions/vibetime.ts", "pi/vibetime.ts", ownFile),
	}
}

// Installed reports whether the tool's directory exists.
func (t Tool) Installed() bool {
	fi, err := os.Stat(t.Dir)
	return err == nil && fi.IsDir()
}

// State is what a tool's file says about vibetime right now.
func (t Tool) State(env Env) (string, error) {
	c, err := t.Plan(env, false)
	switch {
	case err != nil:
		return "", err
	case !c.Changed:
		return "set up", nil
	}
	r, err := t.Plan(env, true)
	if err == nil && r.Changed {
		return "out of date", nil
	}
	return "not set up", nil
}

// Change is the edit Plan worked out; Apply makes it.
type Change struct {
	File    string
	Changed bool
	Delete  bool
	data    []byte
	old     []byte
}

// Plan works out the change that sets the tool up, or with remove, takes vibetime out again.
func (t Tool) Plan(env Env, remove bool) (Change, error) {
	c := Change{File: t.File}
	old, err := os.ReadFile(t.File)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return c, err
	}
	c.old = old
	switch t.kind {
	case ownFile:
		if remove {
			// Only delete a file that is ours.
			c.Changed = exists && bytes.Contains(old, []byte("vibetime"))
			c.Delete = c.Changed
			return c, nil
		}
		c.data, err = t.content(env)
		c.Changed = err == nil && !bytes.Equal(old, c.data)
		return c, err
	case codexTOML:
		c.data, c.Changed, err = codex(old, env, remove)
		return c, err
	}
	return t.mergeJSON(env, remove, c, exists)
}

// content is the plugin file with its hook commands pointing at env.Command.
func (t Tool) content(env Env) ([]byte, error) {
	b, err := plugins.Files.ReadFile(t.src)
	if err != nil || !strings.HasSuffix(t.src, ".json") {
		return b, err
	}
	quoted, err := json.Marshal(shellWord(env.Command, env.GOOS) + " hook ")
	if err != nil {
		return nil, err
	}
	return bytes.ReplaceAll(b, []byte(`"vibetime hook `), quoted[:len(quoted)-1]), nil
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellWord quotes a command path for the shell that runs hooks. On Windows the tools disagree
// about which shell that is, so the caller passes the bare name "vibetime" there.
func shellWord(s, goos string) string {
	if goos == "windows" || plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var ourCommand = regexp.MustCompile(`vibetime(\.exe)?['"]?\s+hook\s+[a-z-]+\s*$`)

// strip removes vibetime's hook commands from one event's list, keeping everything else,
// including other commands that share a matcher group with ours.
func strip(list []any) []any {
	out := []any{}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		if cmd, _ := m["command"].(string); ourCommand.MatchString(cmd) {
			continue
		}
		if inner, ok := m["hooks"].([]any); ok {
			kept := strip(inner)
			if len(kept) == 0 && len(inner) > 0 {
				continue
			}
			m["hooks"] = kept
		}
		out = append(out, m)
	}
	return out
}

func decodeJSON(b []byte) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	m := map[string]any{}
	if err := d.Decode(&m); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("extra data after the JSON object")
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func (t Tool) mergeJSON(env Env, remove bool, c Change, exists bool) (Change, error) {
	src, err := t.content(env)
	if err != nil {
		return c, err
	}
	ours, err := decodeJSON(src)
	if err != nil {
		return c, err
	}
	cur := map[string]any{}
	if len(bytes.TrimSpace(c.old)) > 0 {
		if cur, err = decodeJSON(c.old); err != nil {
			return c, fmt.Errorf("%s isn't plain JSON, so it was left alone: %w", t.File, err)
		}
	}
	before, _ := decodeJSON(mustJSON(cur))
	hooks, ok := cur["hooks"].(map[string]any)
	if !ok {
		if _, present := cur["hooks"]; present {
			return c, fmt.Errorf("%s: \"hooks\" isn't an object, so it was left alone", t.File)
		}
		hooks = map[string]any{}
	}
	ourHooks, _ := ours["hooks"].(map[string]any)
	for event, add := range ourHooks {
		list, isList := hooks[event].([]any)
		if _, present := hooks[event]; present && !isList {
			return c, fmt.Errorf("%s: hooks.%s isn't a list, so it was left alone", t.File, event)
		}
		kept := strip(list)
		if !remove {
			kept = append(kept, add.([]any)...)
		}
		if len(kept) > 0 {
			hooks[event] = kept
		} else if len(list) > 0 {
			delete(hooks, event)
		}
	}
	if len(hooks) > 0 {
		cur["hooks"] = hooks
	} else if _, present := before["hooks"]; present {
		delete(cur, "hooks")
	}
	if !remove {
		if v, ok := ours["version"]; ok && cur["version"] == nil {
			cur["version"] = v
		}
	}
	c.data = mustJSON(cur)
	after, _ := decodeJSON(c.data)
	c.Changed = !reflect.DeepEqual(before, after) && (exists || !remove)
	return c, nil
}

func mustJSON(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	e.Encode(v) // only values that came out of a JSON decoder
	return b.Bytes()
}

var (
	notifyKey = regexp.MustCompile(`^\s*notify\s*=`)
	ourNotify = regexp.MustCompile(`^\s*notify\s*=\s*\[.*vibetime(\.exe)?"\s*,\s*"hook"\s*,\s*"codex"\s*\]\s*$`)
)

// codex edits the top-level notify key. Codex allows only one, so someone else's is never
// replaced. The key has to sit above the first [table], so it goes at the top of the file.
func codex(old []byte, env Env, remove bool) ([]byte, bool, error) {
	quoted, err := json.Marshal(env.Command) // a JSON string is a valid TOML basic string
	if err != nil {
		return nil, false, err
	}
	want := `notify = [` + string(quoted) + `, "hook", "codex"]`
	lines := strings.Split(string(old), "\n")
	at := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "[") {
			break
		}
		if notifyKey.MatchString(l) {
			at = i
			break
		}
	}
	switch {
	case at >= 0 && !ourNotify.MatchString(strings.TrimRight(lines[at], "\r")):
		if remove {
			return old, false, nil
		}
		return nil, false, errors.New(`Codex already has a "notify" command and allows only one, so it was left alone. Call "vibetime hook codex" from that command to track Codex`)
	case remove && at < 0:
		return old, false, nil
	case remove:
		lines = append(lines[:at], lines[at+1:]...)
	case at < 0:
		lines = append([]string{want}, lines...)
		if len(old) == 0 {
			lines = []string{want, ""}
		}
	case strings.TrimRight(lines[at], "\r") == want:
		return old, false, nil
	default:
		lines[at] = want
	}
	return []byte(strings.Join(lines, "\n")), true, nil
}

// Apply writes the change. A shared file is copied to <file>.vibetime.bak first, and a
// symlinked settings file (dotfiles) is written through, not replaced.
func (t Tool) Apply(c Change) error {
	if !c.Changed {
		return nil
	}
	if c.Delete {
		return os.Remove(c.File)
	}
	path := c.File
	if r, err := filepath.EvalSymlinks(path); err == nil {
		path = r
	}
	mode := fs.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if t.kind != ownFile && len(c.old) > 0 {
		if err := os.WriteFile(c.File+".vibetime.bak", c.old, mode); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vibetime-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(c.data)
	// Windows has no permission bits to keep and rejects Chmod on some Go versions.
	if runtime.GOOS != "windows" && err == nil {
		err = tmp.Chmod(mode)
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
