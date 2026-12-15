# slack-session-mcp

A small MCP server (stdio, one Go binary) for Slack. It signs in with your own Slack session: a token and `d` cookie you give it, or read from your browser on macOS. 43 tools: read, search, post and edit messages, channels and DMs, threads, reactions, pins, users and groups, files, bookmarks, reminders and status.

The tools come from [Switchboard](https://github.com/daltoniam/switchboard)'s Slack integration (see NOTICE).

## Install

```sh
go install github.com/AlienClubrider/slack-session-mcp@latest   # Go 1.25+
```

Or download a binary from [Releases](https://github.com/AlienClubrider/slack-session-mcp/releases) (darwin-arm64, darwin-amd64, linux-amd64), `chmod +x` it, and on macOS run `xattr -d com.apple.quarantine slack-session-mcp-*` (the binaries are not signed).

## Add it to your MCP client

Claude Code:

```sh
claude mcp add slack -- slack-session-mcp
# or with credentials:
claude mcp add slack -e SLACK_TOKEN=xoxc-... -e SLACK_COOKIE=xoxd-... -- slack-session-mcp
```

or in `.mcp.json`:

```json
{
  "mcpServers": {
    "slack": {
      "command": "slack-session-mcp",
      "env": { "SLACK_TOKEN": "xoxc-...", "SLACK_COOKIE": "xoxd-..." }
    }
  }
}
```

Codex (`~/.codex/config.toml`):

```toml
[mcp_servers.slack]
command = "slack-session-mcp"
env = { SLACK_TOKEN = "xoxc-...", SLACK_COOKIE = "xoxd-..." }
```

Leave `env` out to read the session from your browser. Use the full path to the binary if your client can't find it.

## Credentials

Checked in this order, on the first tool call:

1. `SLACK_TOKEN` (`xoxc-`, `xoxp-` or `xoxb-`) and `SLACK_COOKIE` (the `d` cookie, `xoxd-...`; only needed for `xoxc-`). An `xoxc-` token without a cookie takes the cookie from the browser.
2. On macOS, a browser signed in to app.slack.com, tried in order: Chrome, Brave, Island, Firefox, Slack desktop app.

| Variable | Use |
|---|---|
| `SLACK_TEAM` | Pick a workspace by ID, name or URL part (default: first by name) |
| `SLACK_BROWSER` | Only these browsers: `chrome`, `brave`, `island`, `firefox`, `slack` (comma list) |
| `SLACK_BROWSER_PROFILE_DIR` | A profile folder, or a browser's data folder |
| `SLACK_KEYCHAIN_SERVICE` | Keychain item for Chromium cookie decryption |

Chromium browsers keep cookies encrypted, so the first read asks macOS for the browser's "Safe Storage" Keychain item; click **Allow** (or **Always Allow**). Firefox needs no Keychain access.

**Island:** its folder and Keychain names are a best guess (`~/Library/Application Support/Island`, `Island Safe Storage`), not checked on a real install. If it isn't found, look it up and set it:

```sh
ls ~/Library/Application\ Support | grep -i island
security find-generic-password -s "Island Safe Storage" >/dev/null && echo found
```

```json
"env": {
  "SLACK_BROWSER": "island",
  "SLACK_BROWSER_PROFILE_DIR": "~/Library/Application Support/Island/Default",
  "SLACK_KEYCHAIN_SERVICE": "Island Safe Storage"
}
```

Credentials stay in memory. Nothing is written to disk or logged. Browser databases are read into memory, never copied. If Slack rejects a session read from the browser, the server reads the browser again once and retries.

## Get the token and cookie by hand

1. Open your workspace at https://app.slack.com in the browser.
2. Token: open DevTools → Console and run
   `JSON.parse(localStorage.localConfig_v2).teams` and copy the `token` (`xoxc-...`) for your workspace.
3. Cookie: DevTools → Application (Firefox: Storage) → Cookies → `https://app.slack.com` → copy the value of `d` (`xoxd-...`).

Both last until you sign out of Slack in that browser.

## Build and test

```sh
go test ./...
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" .
```

Tests use fake browser data and a fake Slack API; `internal/creds/testdata/make_fixtures.py` rebuilds the browser fixtures.

## License

Elastic License 2.0, the same as Switchboard. See LICENSE and NOTICE.
