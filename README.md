# quotatop

`quotatop` is a small Go terminal dashboard that shows Codex and Claude Code
subscription quota in one continuously refreshed view.

```text
┏━ quotatop ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ ● LIVE ━┓
┃ Codex + Claude subscription quota                            14:22:08┃
┗━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┛

┌─ CODEX · PLUS ─────────────────────────────────────────────── READY ─┐
│ WINDOW     USAGE                                   USED  STATE       │
│ 5h         █████████████░░░░░░░░░░░░░░░░░░░░░░░░   34.0%  OK         │
│            LEFT 66.0%  ·  ↻ RESET IN 1h 12m                          │
│ ···································································· │
│ 7d         ████████████████████████████░░░░░░░░░   76.0%  WATCH      │
│            LEFT 24.0%  ·  ↻ RESET IN 6d 4h                           │
└─ observed <1m ago · Codex app-server ────────────────────────────────┘

┌─ CLAUDE ───────────────────────────────────────────────────── READY ─┐
│ WINDOW     USAGE                                   USED  STATE       │
│ 5h         █████████░░░░░░░░░░░░░░░░░░░░░░░░░░░░   23.5%  OK         │
│            LEFT 76.5%  ·  ↻ RESET IN 3h 9m                           │
│ ···································································· │
│ 7d         ███████████████████████████████████░░   94.0%  LIMIT      │
│            LEFT 6.0%  ·  ↻ RESET IN 4d 2h                            │
└─ observed <1m ago · Claude Code /usage PTY ──────────────────────────┘

╰ Ctrl-C quit                                              refresh 15s ╯
```

## How it obtains quota safely

- **Codex:** asks the installed Codex CLI app-server for
  `account/rateLimits/read`. Codex CLI remains responsible for login and token
  refresh. OpenAI documents the CLI's
  [login boundary and credential storage](https://developers.openai.com/codex/auth).
- **Claude:** starts the unmodified Claude Code CLI in an isolated pseudo
  terminal, sends its built-in
  [`/usage` command](https://code.claude.com/docs/en/errors#usage-limits), and
  parses only the displayed quota percentages and reset times. Claude Code
  remains responsible for its login, credentials, and network request.
- `quotatop` never opens `~/.codex/auth.json`, Claude credential files, or the
  macOS Keychain. It never accepts an API key or OAuth token.

The Codex app-server is currently experimental, so a future Codex CLI release
may require a small protocol update. Claude's `/usage` panel is rendered TUI
output, so a future Claude Code release may require a parser update.

## Install

Requirements:

- Go 1.26 or later
- macOS or Linux (the Claude probe requires a Unix PTY)
- Codex CLI in `PATH` (sign in with `quotatop auth login codex` if needed)
- Claude Code in `PATH` (sign in with `quotatop auth login claude` if needed)

Install the latest release directly from GitHub; cloning this repository is not
required:

```sh
go install github.com/hiramekun/quotatop/cmd/quotatop@latest
quotatop doctor
```

`go install` writes the executable to `GOBIN`, or to `$(go env GOPATH)/bin`
when `GOBIN` is unset. If the shell cannot find `quotatop`, add that directory
to `PATH`, for example:

```sh
export PATH="$(go env GOPATH)/bin:$PATH"
```

To install a reproducible version instead of the latest release, specify its
tag explicitly:

```sh
go install github.com/hiramekun/quotatop/cmd/quotatop@v0.3.0
```

### Publishing a version

The repository owner must publish the module before the commands above become
available:

1. Create the public repository `github.com/hiramekun/quotatop` and push this
   module to its default branch.
2. Confirm that `go.mod` declares `module github.com/hiramekun/quotatop` and
   that tests pass.
3. Create and push an immutable semantic-version tag such as `v0.3.0`.
4. Verify the public module from outside the checkout:

   ```sh
   go install github.com/hiramekun/quotatop/cmd/quotatop@v0.3.0
   quotatop version
   ```

The `@latest` query selects the highest published release version. Do not move
or reuse a version tag after publishing it.

## Authentication

`quotatop` can start the official provider login and logout commands, but it
does not implement either OAuth flow itself:

```sh
# Show redacted status from both official CLIs
quotatop auth status
quotatop auth status --json

# Delegate subscription login to the official CLI
quotatop auth login codex
quotatop auth login claude

# Explicitly delegate credential removal
quotatop auth logout codex
quotatop auth logout claude
```

Codex login runs `codex login`. Claude login runs
`claude auth login --claudeai`, which deliberately selects Claude subscription
authentication instead of Console API billing. The child CLI owns the browser
flow, prompts, token storage, refresh, and logout. Its standard input and output
remain connected directly to your terminal; `quotatop` does not parse or log
them.

Status output is reduced to provider, availability, signed-in state, and a
known authentication-method label. Account email, organization/workspace IDs,
tokens, and raw CLI output are discarded. `auth status` exits with status `0`
only when both providers are available and signed in, making it suitable for
shell checks.

## Claude Code PTY probe

No `settings.json` change is required. On each live probe, `quotatop` starts
Claude Code with tools, customizations, and MCP servers disabled, sends
`/usage`, waits for the quota panel, and exits. The panel is held in bounded
memory only; account identity and raw terminal output are discarded.

The dashboard redraws at the selected interval, while successful Claude probes
are limited to once every five minutes to avoid repeatedly polling the usage
service. Failed probes retry after one minute. Reset countdowns and snapshot age
continue to update on every dashboard redraw.

The probe keeps only a random probe session identifier under the OS user cache
directory (on macOS, `~/Library/Caches/quotatop/claude-probe`) using directory
mode `0700` and file mode `0600`. Any Claude transcript created with that exact
probe-owned session identifier is removed after the probe.

## Usage

```sh
# Interactive dashboard; refresh every 15 seconds
quotatop

# Choose a refresh interval
quotatop --interval 30s

# Plain one-shot output
quotatop --once --no-color

# Machine-readable one-shot output
quotatop --json

# Check CLI availability, login state, and the live Claude /usage probe
quotatop doctor
```

Press `Ctrl-C` to leave the dashboard.

## Limitations

- Claude subscription quota is available only when the official CLI's `/usage`
  panel shows numeric limits. API-key, Bedrock, Vertex, and Foundry users should
  use their provider billing/usage APIs instead.
- Claude PTY parsing depends on the labels rendered by Claude Code. `quotatop`
  reports an explicit error instead of guessing when the panel cannot be parsed.
- Anthropic's current documentation says third-party products need prior
  approval to offer Claude.ai rate-limit displays. Confirm the applicable terms
  before distributing `quotatop`; this implementation intentionally delegates
  authentication and usage retrieval to the unmodified Claude Code binary. See
  [Anthropic's authentication guidance](https://code.claude.com/docs/en/agent-sdk/quickstart#setup).
- Codex API-key billing usage is distinct from ChatGPT subscription quota and is
  not shown by this first version.

See [SECURITY.md](SECURITY.md) for the credential and local-data threat model.
