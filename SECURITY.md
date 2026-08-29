# Security

## Credential boundary

`quotatop` delegates authentication to the official provider CLIs:

- It starts `codex app-server --stdio` and requests a quota snapshot.
- It starts the unmodified Claude Code binary in a PTY and sends the built-in
  `/usage` command. Claude Code performs its own authenticated usage request.
- `quotatop auth login` and `quotatop auth logout` connect the terminal directly
  to the corresponding official CLI command. `quotatop` does not inspect that
  stream.

It does **not** read or copy Codex/Claude credential files, query the macOS
Keychain, accept secrets on flags, or implement provider OAuth flows. Do not add
support for parsing access tokens from local credential stores; use a documented
CLI or provider API boundary instead.

The `auth status` and `doctor` commands invoke `codex login status` and
`claude auth status --json`, then retain only provider availability, a boolean
login state, and a normalized authentication-method label. They do not print
account email addresses, organization/workspace identifiers, or raw command
output.

Claude login is always delegated as `claude auth login --claudeai`. This keeps
the subscription OAuth flow inside the unmodified Claude Code binary, as
required by Anthropic's credential-use policy. Codex login is delegated as
`codex login`, leaving its managed ChatGPT login flow and credential lifecycle
inside Codex CLI.

## Local data

Claude Code's `/usage` PTY output may contain account identity and terminal
state. The output is capped at 1 MiB, parsed in memory, and discarded. Only the
following values enter the provider-neutral snapshot:

- 5-hour, 7-day, and model-scoped weekly used percentages
- reset timestamps
- observation timestamp

No quota snapshot or raw PTY output is written to disk. The dedicated probe
directory is mode `0700` and contains a random session identifier with mode
`0600`. Symlinked or group-readable probe directories are rejected. The probe
removes only Claude transcript files whose filename exactly matches its own
random session identifier; unrelated session files are never removed.

The Claude child process starts in that dedicated directory with safe mode,
tools disabled, strict empty MCP configuration, and automatic updates disabled.
Known folder-trust prompts are accepted only for this private probe directory.
API-key and cloud-provider environment overrides are removed from the child so
the quota probe cannot accidentally charge a Console, Bedrock, Vertex, Foundry,
or Claude Platform on AWS account instead of checking subscription usage.

## Network behavior

`quotatop` contains no HTTP client and sends no telemetry. The Codex CLI child
process may contact OpenAI to refresh its own account quota and credentials.
The Claude Code child process may contact Anthropic when its built-in `/usage`
panel loads. `quotatop` never sees the request credential.

## Reports

Please report a suspected vulnerability privately to the repository owner and
avoid including credentials, raw PTY captures, or auth files in the report.
