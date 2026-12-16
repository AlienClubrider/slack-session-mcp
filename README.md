# slack-session-mcp

A small MCP server (stdio, one Go binary) for Slack. It signs in with your own Slack browser session: the token (`xoxc-…`) and the `d` cookie (`xoxd-…`) from Slack in your browser. 45 tools: read, search, post and edit messages, channels and DMs, threads, reactions, pins, users and groups, files, bookmarks, reminders, status, plus two for the session itself.

The Slack tools come from [Switchboard](https://github.com/daltoniam/switchboard)'s Slack integration (see NOTICE).

## Install

Download a binary from [Releases](https://github.com/AlienClubrider/slack-session-mcp/releases) (darwin-arm64, darwin-amd64, linux-amd64), `chmod +x` it, and on macOS run `xattr -d com.apple.quarantine slack-session-mcp-*` (the binaries are not signed). Or with Go 1.25+:

```sh
go install github.com/AlienClubrider/slack-session-mcp@latest
```

## Add it to your MCP client

Claude Code:

```sh
claude mcp add slack -- /path/to/slack-session-mcp
```

or in `.mcp.json`:

```json
{
  "mcpServers": {
    "slack": { "command": "/path/to/slack-session-mcp" }
  }
}
```

Codex (`~/.codex/config.toml`):

```toml
[mcp_servers.slack]
command = "/path/to/slack-session-mcp"
```

No environment variables are needed.

## Connect Slack

Ask your agent to connect Slack. It calls `slack_session_setup`, which opens a small page in your browser. Paste what it asks for and press Save:

1. Open your workspace at https://app.slack.com and open DevTools (`⌥⌘I` or `F12`).
2. Token: in the Console, run
   `Object.values(JSON.parse(localStorage.localConfig_v2).teams).map(t => t.name + ": " + t.token).join("\n")`
   and copy the `xoxc-…` value for your workspace.
3. Cookie: Application (Firefox: Storage) → Cookies → `https://app.slack.com` → copy the value of `d` (`xoxd-…`).

Each box has a show/hide button so you can check what you pasted.

### If Slack answers `dbsc_cookie_invalid`

Chrome and Edge now lock a Slack session cookie to the device it was made on (Device Bound Session Credentials, default for sessions made after 16 November 2026), so a copied `d` cookie is refused. Sign in to Slack in Firefox or Safari (or the Slack desktop app), then copy both the token and the `d` cookie from that same browser or app.

- Firefox: DevTools → Storage → Cookies → `https://app.slack.com` → `d`; Console → `JSON.parse(localStorage.localConfig_v2).teams` → the `token` for your workspace.
- Slack desktop app (Mac): quit Slack, run `SLACK_DEVELOPER_MENU=true /Applications/Slack.app/Contents/MacOS/Slack` in Terminal, press `⌥⌘I`, and do the same two steps (Application tab for the cookie).

The setup page says the same when Slack refuses the pair for this reason.

The page checks the pair with Slack, saves it and says "Connected to *your workspace*, you can close this". It listens on 127.0.0.1 only, behind a one-time key in its address, and closes after saving or after 10 minutes.

`slack_session_status` tells the agent whether Slack is connected, and to which workspace and user. Until it is, every other tool answers with one line telling the agent to call `slack_session_setup`. The session refreshes itself: when Slack stops taking the token, or it has sat unused for a day, the server gets a fresh token with your saved cookie (and saves any cookie Slack rotates), so you don't paste again. Only when Slack ends the session (for example after you sign out in that browser) does status say it expired, and you paste a fresh pair the same way.

## Where the session is kept

`~/.config/slack-session-mcp/session.json`, file mode 0600 in a 0700 folder, on every platform (not the macOS Keychain). It is never logged or shown in tool output. Delete the file to disconnect.

`SLACK_TOKEN` and `SLACK_COOKIE`, when both are set, are used instead of the saved session.

## Build and test

```sh
go test ./...
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" .
```

Tests use a fake Slack API.

## License

Elastic License 2.0, the same as Switchboard. See LICENSE and NOTICE.
