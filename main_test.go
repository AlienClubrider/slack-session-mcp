package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestStdio builds the real binary and talks MCP to it over stdin/stdout,
// with Slack's API replaced by a local fake.
func TestStdio(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "slack-session-mcp")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatal(err)
	}

	var gotCookie, gotToken string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotCookie, gotToken = r.Header.Get("Cookie"), r.Form.Get("token")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"url":"https://acme.slack.com/","team":"Acme","user":"bryson","team_id":"T1","user_id":"U1"}`)
	}))
	defer fake.Close()

	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(),
		"SLACK_TOKEN=xoxc-stdio-test", "SLACK_COOKIE=xoxd-stdio-test", "SLACK_API_URL="+fake.URL+"/")
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	lines := make(chan string, 10)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	send := func(s string) { _, _ = fmt.Fprintln(stdin, s) }
	recv := func() map[string]any {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("server exited; stderr: %s", stderr.String())
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatalf("bad JSON %q", l)
			}
			return m
		case <-time.After(10 * time.Second):
			t.Fatal("timeout")
		}
		return nil
	}

	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`)
	init := recv()["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" || init["serverInfo"].(map[string]any)["name"] != "slack-session-mcp" {
		t.Fatalf("initialize: %v", init)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := recv()["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 43 {
		t.Fatalf("want 43 tools, got %d", len(tools))
	}
	names := map[string]bool{}
	for _, raw := range tools {
		tl := raw.(map[string]any)
		names[tl["name"].(string)] = true
		if tl["inputSchema"].(map[string]any)["type"] != "object" {
			t.Fatalf("bad schema for %v", tl["name"])
		}
	}
	for _, want := range []string{"slack_send_message", "slack_search_messages", "slack_conversations_history", "slack_get_thread", "slack_add_reaction", "slack_list_users"} {
		if !names[want] {
			t.Errorf("missing %s", want)
		}
	}

	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"slack_auth_test","arguments":{}}}`)
	res := recv()["result"].(map[string]any)
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if res["isError"] != false || !strings.Contains(text, `"team":"Acme"`) {
		t.Fatalf("call: %v", res)
	}
	if gotCookie != "d=xoxd-stdio-test" || gotToken != "xoxc-stdio-test" {
		t.Fatalf("fake Slack saw cookie %q token %q", gotCookie, gotToken)
	}

	send(`{"jsonrpc":"2.0","id":4,"method":"nope"}`)
	if e := recv()["error"].(map[string]any); e["code"].(float64) != -32601 {
		t.Fatalf("unknown method: %v", e)
	}
	send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"slack_token_status"}}`)
	if recv()["error"] == nil {
		t.Fatal("removed tool should be unknown")
	}

	if strings.Contains(stderr.String(), "xoxc-stdio-test") || strings.Contains(stderr.String(), "xoxd-stdio-test") {
		t.Fatal("secret written to stderr")
	}
}
