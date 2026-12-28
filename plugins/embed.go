// Package plugins embeds the harness plugin files so "vibetime setup" can install them
// without a checkout (deb, rpm, Nix and the install script ship only the binary).
package plugins

import "embed"

//go:embed claude-code/hooks/hooks.json codex/config.toml gemini-cli/settings.json cursor/hooks.json copilot/hooks.json augment/settings.json opencode/vibetime.ts amp/vibetime.ts pi/vibetime.ts
var Files embed.FS
