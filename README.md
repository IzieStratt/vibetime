# vibetime

Passive, privacy-friendly time tracking for building with AI. vibetime counts **attended time**: prompting, reviewing, editing by hand, and watching the agent work for a few minutes. Time the agent spends running with nobody at the keyboard doesn't count.

## Install (agent)

macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/IzieStratt/vibetime/main/scripts/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/IzieStratt/vibetime/main/scripts/install.ps1 | iex
```

Both check the release checksum and run `vibetime init`, with no admin rights.

Or with Homebrew (no `brew tap` or `brew trust` needed), then finish with one command:

```sh
brew install --cask IzieStratt/tap/vibetime
vibetime init
```

Or download the archive for your OS from Releases (Windows 32/64-bit and ARM, macOS, Linux deb/rpm/tar), or on Nix:

```sh
nix run github:IzieStratt/vibetime           # run once without installing
nix profile install github:IzieStratt/vibetime   # install the agent + server
```

`vibetime init` opens the sign-in page, takes the token you paste, starts the agent at login and sets up your AI tools. Use `-server URL` for another server, or `-local` to skip signing in. The steps also work on their own:

```sh
vibetime login -server https://YOUR-SERVER -token vt_...   # token from YOUR-SERVER/auth/login
vibetime service install                                   # starts at login, no admin needed
```

**Past AI time:** `vibetime import-logs` reads the logs Claude Code and Codex already keep, shows hours per project, and asks before uploading daily totals as unverified history (`-dry-run` only shows them). Days vibetime already recorded and excluded folders are left out. Claude Code deletes logs after 30 days unless `cleanupPeriodDays` is raised.

**Codex needs no setup.** The agent follows the session logs Codex writes (`~/.codex/sessions`, or `CODEX_HOME`), so prompts, commands, test runs and edits are seen as they happen. It reads only new lines, never history, skips `codex exec` scripts and subagents, and follows your pause and exclusions. Set `VIBETIME_CODEX_LOGS=off` to turn it off.

To connect AI tools yourself: `vibetime setup` finds Claude Code, Codex CLI, Gemini CLI, Cursor, Copilot, Augment, OpenCode, Amp and pi, shows the files it will change, and asks first (Enter means yes at a terminal; a script has to type `y` or pass `-yes`). Output is colored in a terminal; set `NO_COLOR` to turn that off. It only touches its own entries, keeps a `.vibetime.bak` copy of any shared file (keys may be re-sorted in JSON files), and leaves a file it can't parse alone.

```sh
vibetime setup            # or: vibetime setup claude-code cursor
vibetime setup -dry-run   # only show what would change
vibetime setup -remove    # take vibetime out again
vibetime doctor           # is the agent running, is each tool set up, when did it last report
```

To do it by hand instead, the paths below are relative to the `plugins/` folder, which is in this repository and in the `.tar.gz`/`.zip` release archives. The deb/rpm packages and the Nix package install only the binaries, so get `plugins/` from a checkout or a release archive:

| Harness | How |
|---|---|
| Claude Code | `claude --plugin-dir plugins/claude-code` (point it at a checkout or the extracted release archive; there is no marketplace listing yet) |
| OpenCode ≥ 2 | copy `plugins/opencode/vibetime.ts` to `~/.config/opencode/plugins/` |
| Amp | copy `plugins/amp/vibetime.ts` to `~/.config/amp/plugins/` (or `<project>/.amp/plugins/`), then `plugins: reload` — all Amp hooks (session, prompt, tool, edit, stop) |
| pi | copy `plugins/pi/vibetime.ts` to `~/.pi/agent/extensions/` — prompt-level (prompt, edit, stop) |
| Codex CLI | add the `notify` line from `plugins/codex/config.toml` to `~/.codex/config.toml`. It must be a top-level key, above the first `[table]` header, or Codex reads it as part of that table and never calls vibetime |
| Gemini CLI | merge `plugins/gemini-cli/settings.json` into `~/.gemini/settings.json` |
| Cursor | copy `plugins/cursor/hooks.json` to `~/.cursor/hooks.json` — prompt-level (prompt, edit, stop, model) |
| GitHub Copilot (agent/CLI) | copy `plugins/copilot/hooks.json` to `<repo>/.github/hooks/` — prompt-level |
| Augment | merge `plugins/augment/settings.json` into `~/.augment/settings.json` — prompt-level |
| Continue (CLI) | add `plugins/continue/hooks.json` to your Continue hooks — prompt-level |
| Any editor (VS Code, Antigravity, Cursor, Windsurf, Zed, Vim/Neovim, JetBrains, Emacs, ...) | Install the editor's WakaTime plugin and set `api_url = http://127.0.0.1:47391/api/v1` in `~/.wakatime.cfg` (any `api_key`). Editor time counts as hands-on. WakaTime's own "ai coding" heartbeats are recorded as agent activity and earn no time |
| Planned, needs a verified hook schema: Cline, Roo Code, Kilo Code, Qwen Code, Antigravity (native hooks) | Not supported yet. vibetime only adds a harness after checking its real hook payload. Until then use the editor WakaTime route above or the generic endpoint |
| Anything else | POST a JSON **array** of events to `http://127.0.0.1:47391/v1/events`, e.g. `[{"time":"...","kind":"prompt","project":"p"}]` (schema: `internal/event`) |

Coming from Hackatime? `vibetime import-hackatime -key YOUR_HACKATIME_KEY` brings your history in, labeled unverified.

Submit a project for a YSWS program:

```sh
vibetime submit -project cs2 -repo github.com/you/cs2 -from 2026-11-01T00:00:00Z
```

`-project`, `-repo` and `-from` are required; `-to` defaults to now and must be after `-from`.

Prompts stay on your machine: only their hashes and lengths are uploaded, unless you pass `-include-prompts`. `-include-prompts` warns you about any prompt in the window whose text was already removed by retention (those go up as hashes only).

Prompt text is kept locally for 14 days by default, encrypted at rest with AES-GCM (the key is `prompt.key`, mode 0600, next to `events.db`). After that it is removed. The chain keeps every hash and length, so the history still verifies. Change it with:

```sh
vibetime retention            # show the current setting
vibetime retention 30         # keep prompt text for 30 days
vibetime retention 0          # keep it forever
```

The most you can set is 36500 days (about 100 years); use 0 to keep it forever.

Removal runs when the agent starts and then hourly. Removed text can't be recovered. The encryption protects a copy of `events.db` on its own, but not someone who can read your whole data directory, since the key sits beside it.

See your own time, offline, anytime:

```sh
vibetime status            # today, last 7 days, attention split, per project
vibetime status -days 30   # -days must be at least 1
```

Control what gets recorded:

```sh
vibetime exclude ~/work/private-client   # never record anything inside this folder
vibetime exclude -list
vibetime exclude -remove ~/work/private-client
vibetime pause 1h                        # stop recording: 30m, 1h, 2h or "tomorrow"
vibetime resume                          # end a pause early
```

Excluded folders and pauses are checked by the running agent on every event, so no restart is needed. Paused events are dropped (not queued), and presence is not recorded while paused. Presence events have no folder of their own, so the agent withholds presence while the most recent folder is excluded, and for a minute after an exclude or pause change.

Forward WakaTime heartbeats to another endpoint, such as your previous Hackatime API, as well as recording them locally:

```sh
vibetime forward -url https://hackatime.example/api/v1/users/current/heartbeats -key YOUR_KEY
vibetime forward -off
```

Off by default. The copy is sent in the background with a 2-second timeout, so it never slows or breaks the local response. Your key is stored in plaintext in `control.json` in the data directory (mode 0600).

## How hours are made trustworthy

The agent appends every event to a local hash chain and sends the chain head to the server every minute. A submission only counts events covered by heads the server received *at the time*, so history can't be backfilled or made up later. Submissions are also checked server-side and a human reviews anything suspicious. The checks themselves are not published, so they can't be tuned against; a server without them approves nothing automatically.

## Substance caps (ideas from Tally)

Borrowed from [Tally](https://github.com/sectersion/tally), whose "count decisions, not activity" model is a good fit for the steering bucket:

- **Try-again prompts earn little.** A prompt under 20 characters, or one that shares under 15% of its vocabulary with the project's own files, is low effort: repeats within 10 minutes earn at most a minute of watching.
- **Substantive prompts earn think time.** A prompt that clearly refers to the project's code (50% or more relevance) credits up to 5 minutes of composing before it, but only if OS presence covers at least half of those minutes, and never over time already credited.
- **Fail→pass loops earn longer watching.** Test commands run by the agent are recorded as a hash and a pass/fail. The prompt between a failing and a passing run of the same command (within an hour) gets a 20 minute watch cap instead of 5, still bounded by the next event or the agent finishing.
- **Excess is reported, not lost.** Attention beyond a cap, while the agent was still working and you stayed, shows as `Unverified (over the caps, not counted)` in `vibetime status`. It never counts toward hours.
- **README badge.** `https://img.shields.io/endpoint?url=<server>/api/v1/users/<handle>/badge.json` shows your attended hours for the last 30 days (public profiles only).


Relevance is computed locally at hook time and only the number is recorded (`relevance_pm` on the prompt event), never the text. Because it is self-reported, the server treats it as a hint, not proof.

## Computer-use agents

Agents that drive your computer, like OpenAI's Skydive and Codex Computer Use, move the mouse and type with synthetic input. The OS idle counter can't tell that apart from you, and an agent typing in your editor makes its plugin send heartbeats. So while one of these agents is driving, vibetime counts that time as the agent's:

- The agent records an `agent_driving` event each minute it sees one driving, naming which agent. Like presence, plugins can't post it.
- Presence records no keyboard activity during that time (and for a minute after).
- Heartbeats, edits and prompts within 90 seconds of an `agent_driving` event earn no attended time.
- `vibetime status` shows the time as `Agent driving your computer (not counted)`, per agent.

vibetime spots a session from the process list and the system's power assertions (`pmset -g assertions` on macOS, `systemd-inhibit --list` on Linux). Windows has no such list without admin rights, so there it goes by process name only. It never reads your input or screen. Built in: Codex Computer Use, Skydive, and any agent whose power assertion names "computer use". Add others in `agents.json` next to your config, for example:

```json
[{"id": "my-agent", "name": "My agent", "processes": ["my-agent-runner"], "assertion_owners": ["MyAgentHelper"], "assertion_names": ["my agent session"]}]
```

Use `processes` only for a process that exists just while the agent drives, not an app that stays open.

## Mouse jigglers and mouse-moving scripts

A jiggler (an app, a script, or a gadget plugged into a USB port) keeps the idle counter from ever reaching idle. vibetime looks for one in four ways:

- **Apps:** a running program whose name says it jiggles or moves the mouse (Jiggler, Mouse Jiggle, Move Mouse, and Caffeine on Windows, which presses a key every minute).
- **Gadgets:** a connected pointing device whose name says it is a jiggler. Hobby boards that can be programmed as a mouse (Arduino, Raspberry Pi Pico, Teensy, Adafruit, Espressif, SparkFun) and pointing devices made by software (Linux uinput, macOS virtual HID) are reported too, but don't change your time, since they have everyday uses.
- **A fixed beat:** input that lands on the same beat, to within a second, at least six times in a row with nothing in between. A person's input is never that even, and it catches scripts and gadgets no list knows. Presence samples the idle counter every 3 seconds for this, so beats down to about 5 seconds are found.
- **Software-only moves (Windows):** the mouse moved and Windows marked every move as injected by software, with none from a real device. vibetime counts the two kinds of move; it never records where the pointer went.

While one of these is seen, the agent records a `fake_input` event each minute, naming the source (a fixed beat is dated back to where it started). Presence during those minutes proves nothing, so watching and composing credit that relies on it is dropped, and the server won't let presence back heartbeats then. Typing, edits and prompts still count on their own, so you lose nothing by working with a jiggler plugged in, but it no longer stretches your time. `vibetime status` shows these minutes as `Fake input seen (presence not counted)`. Input while a computer-use agent drives is the agent's, not fake.

Add your own sources in `fake-input.json` next to your config, for example:

```json
[{"id": "office-gadget", "name": "Office jiggler", "products": ["acme mover"], "processes": ["acme-jiggle"]}]
```

## Server

**Hack Club login:** turn on developer mode in your Hack Club Auth account, then create an app at <https://auth.hackclub.com/developer/apps>:
- redirect URI `https://<your server>/auth/callback`
- scopes `openid email slack_id verification_status` (all allowed for community apps; no `profile`, so nobody's name is shared)

Its client ID and secret go in the env vars below. Email, Slack ID and YSWS eligibility are stored privately. They never appear on profiles, only in submissions for reviewers and programs.


```sh
OAUTH_CLIENT_ID=... OAUTH_CLIENT_SECRET=... GITHUB_TOKEN=... \
vibetime-server -addr :8080 -db vibetime.db -public-url https://vibetime.example -webhook https://ysws.example/hook
vibetime-server -db vibetime.db -add-reviewer fraudsquad   # prints a reviewer token
```

- `-public-url` must be `https://` (plain `http://` only for localhost) whenever login is on; the server refuses to start otherwise.
- Behind a reverse proxy, add `-trust-proxy` so rate limits and the live-stream cap (5 per address) see each viewer's own address. Without it, loopback and private addresses aren't capped.
- `-webhook-secret` (or `WEBHOOK_SECRET`) signs each webhook with `X-Vibetime-Signature: t=<unix>,v1=<hex>`, an HMAC-SHA256 of `<t>.<body>`. Without a secret, webhooks go unsigned as before.
- Stop it with Ctrl-C or SIGTERM: it finishes running requests and closes live streams before closing the database.

| Path | What |
|---|---|
| `/u/<handle>` | public profile, live over SSE |
| `/review` | reviewer console: queue by risk, timeline, flags, approve / partial / reject |
| `/auth/login` | Hack Club (OIDC) login, which issues an agent token |
| `/api/v1/users/<handle>/stats` | public profiles only. Adds Hackatime's shape under `data` (`start_date`, `end_date` exclusive, `features=projects`), so a program that reads Hackatime stats by handle can change its base URL. These are synced minutes, not reviewed hours. Lookup by Slack ID isn't offered, to keep it private |
| `/api/v1/submissions` | submissions API for programs, with a webhook when status changes. Each submission has `unified.airtable` with the Unified YSWS DB field names (`Code URL`, `Email`, `slack_id`, `Optional - Override Hours Spent`, `Optional - Override Hours Spent Justification`) |

**Cost:** a single SQLite-backed binary. The load test (`VIBETIME_LOAD=1 go test -run LoadBudget ./internal/server`) sustains ~7,000 syncs/s on a laptop, against the ~2.5/s that Hackatime's 109,759 h/month needs on average. Storage is about 1.6 GB per month at that volume. A ~$10/month VPS fits well under the $500 cap.

## Development

```sh
go test -race ./...                                  # unit + integration
node --test plugins/opencode/vibetime.test.ts        # OpenCode plugin
go build -o bin/ ./cmd/... && (cd e2e && npm ci) && node --test e2e/console.test.mjs   # browser E2E
```

CI runs `go vet` and `go test -race` on Linux, Windows, macOS arm64 and macOS Intel, plus a real login-service install on Windows and macOS. The plugin tests, browser E2E, load test, WakaTime-editor E2E, real-harness E2E (Gemini CLI, Codex, pi) and idle detection on a real X display run on Linux; the control-command E2E runs on Linux and macOS. A goreleaser snapshot build checks the release config on every push.

License: AGPL-3.0-only
