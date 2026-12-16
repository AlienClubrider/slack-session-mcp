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
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlienClubrider/slack-session-mcp/internal/connection"
)

const (
	testToken  = "xoxc-e2e-secret-token"
	testCookie = "xoxd-e2e-secret-cookie"
)

// fakeSlack answers auth.test and conversations.list, and can be told to
// reject every session (to act out an expired one).
type fakeSlack struct {
	reject atomic.Bool
	mu     sync.Mutex
	seen   []string // "method token cookie"
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	f.seen = append(f.seen, strings.TrimPrefix(r.URL.Path, "/")+" "+r.Form.Get("token")+" "+r.Header.Get("Cookie"))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	ok := r.Form.Get("token") == testToken && r.Header.Get("Cookie") == "d="+testCookie
	if f.reject.Load() || !ok {
		_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_auth"}`)
		return
	}
	switch strings.TrimPrefix(r.URL.Path, "/") {
	case "auth.test":
		_, _ = io.WriteString(w, `{"ok":true,"url":"https://acme.slack.com/","team":"Acme","user":"bryson","team_id":"T1","user_id":"U1"}`)
	case "conversations.list":
		_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"C1","name":"general","is_channel":true}],"response_metadata":{"next_cursor":""}}`)
	default:
		_, _ = io.WriteString(w, `{"ok":false,"error":"unknown_method"}`)
	}
}

type client struct {
	t      *testing.T
	stdin  io.Writer
	lines  chan string
	stderr *strings.Builder
	id     int
	out    strings.Builder // every line the server wrote
}

func (c *client) call(method string, params any) map[string]any {
	c.t.Helper()
	c.id++
	req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	_, _ = fmt.Fprintln(c.stdin, string(req))
	select {
	case l, ok := <-c.lines:
		if !ok {
			c.t.Fatalf("server exited; stderr: %s", c.stderr.String())
		}
		c.out.WriteString(l + "\n")
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			c.t.Fatalf("bad JSON %q", l)
		}
		return m
	case <-time.After(15 * time.Second):
		c.t.Fatal("timeout")
	}
	return nil
}

// tool calls a tool and returns its text and isError.
func (c *client) tool(name string) (string, bool) {
	c.t.Helper()
	res := c.call("tools/call", map[string]any{"name": name, "arguments": map[string]any{}})["result"].(map[string]any)
	return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"].(bool)
}

func start(t *testing.T, env []string) *client {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "slack-session-mcp")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	cmd.Env = env
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	c := &client{t: t, stdin: stdin, lines: make(chan string, 10), stderr: &strings.Builder{}}
	cmd.Stderr = c.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
		close(c.lines)
	}()
	return c
}

// TestConnectFlow drives the real binary over stdio: not connected, setup
// page, save, connected, Slack tools work, then the session expires.
func TestConnectFlow(t *testing.T) {
	fake := &fakeSlack{}
	api := httptest.NewServer(fake)
	defer api.Close()
	home := t.TempDir()
	// An empty PATH means no browser opener is found, like a headless box.
	c := start(t, []string{"HOME=" + home, "PATH=" + t.TempDir(), "SLACK_API_URL=" + api.URL + "/", "SLACK_APP_URL=" + api.URL})

	init := c.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "0"}})["result"].(map[string]any)
	if init["serverInfo"].(map[string]any)["name"] != "slack-session-mcp" || init["instructions"] != connection.Instructions {
		t.Fatalf("initialize: %v", init)
	}
	tools := c.call("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 45 {
		t.Fatalf("want 45 tools, got %d", len(tools))
	}
	if tools[0].(map[string]any)["name"] != "slack_session_status" || tools[1].(map[string]any)["name"] != "slack_session_setup" {
		t.Fatalf("session tools should come first: %v %v", tools[0], tools[1])
	}

	text, _ := c.tool("slack_session_status")
	if !strings.Contains(text, `"enabled":false`) {
		t.Fatalf("status before setup: %s", text)
	}
	text, isErr := c.tool("slack_list_conversations")
	if !isErr || text != connection.NotConnected {
		t.Fatalf("tool before setup: %q", text)
	}
	if len(fake.seen) != 0 {
		t.Fatalf("called Slack without a session: %v", fake.seen)
	}

	text, _ = c.tool("slack_session_setup")
	pageURL := regexp.MustCompile(`http://127\.0\.0\.1:\d+/[0-9a-f]{48}`).FindString(text)
	if pageURL == "" || !strings.Contains(text, "Ask the user to open this page") {
		t.Fatalf("setup: %s", text)
	}
	body := fmt.Sprintf(`{"token":%q,"cookie":%q}`, testToken, testCookie)
	resp, err := http.Post(pageURL+"/save", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(saved), `"team":"Acme"`) {
		t.Fatalf("save: %d %s", resp.StatusCode, saved)
	}

	path := filepath.Join(home, ".config", "slack-session-mcp", "session.json")
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("session file: %v %v", fi, err)
	}
	if di, _ := os.Stat(filepath.Dir(path)); di.Mode().Perm() != 0o700 {
		t.Fatalf("session dir: %v", di.Mode().Perm())
	}

	text, _ = c.tool("slack_session_status")
	if !strings.Contains(text, `"enabled":true`) || !strings.Contains(text, `"workspace":"Acme"`) || !strings.Contains(text, `"user":"bryson"`) {
		t.Fatalf("status after setup: %s", text)
	}
	text, isErr = c.tool("slack_list_conversations")
	if isErr || !strings.Contains(text, "general") {
		t.Fatalf("list after setup: %s", text)
	}

	fake.reject.Store(true)
	text, _ = c.tool("slack_session_status")
	if !strings.Contains(text, `"enabled":false`) || !strings.Contains(text, "expired, run setup again") {
		t.Fatalf("status when expired: %s", text)
	}
	text, isErr = c.tool("slack_list_conversations")
	if !isErr || text != connection.Expired {
		t.Fatalf("tool when expired: %q", text)
	}

	all := c.out.String() + c.stderr.String()
	if strings.Contains(all, "e2e-secret") {
		t.Fatal("a secret reached tool output or logs")
	}
}

// TestEnvironmentOverride: SLACK_TOKEN and SLACK_COOKIE work with no saved session.
func TestEnvironmentOverride(t *testing.T) {
	api := httptest.NewServer(&fakeSlack{})
	defer api.Close()
	c := start(t, []string{"HOME=" + t.TempDir(), "SLACK_API_URL=" + api.URL + "/", "SLACK_TOKEN=" + testToken, "SLACK_COOKIE=" + testCookie})
	c.call("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if text, _ := c.tool("slack_session_status"); !strings.Contains(text, `"enabled":true`) {
		t.Fatalf("status: %s", text)
	}
	if text, isErr := c.tool("slack_auth_test"); isErr || !strings.Contains(text, "Acme") {
		t.Fatalf("auth_test: %s", text)
	}
	if strings.Contains(c.out.String()+c.stderr.String(), "e2e-secret") {
		t.Fatal("secret leaked")
	}
}

// TestNoSignInAlternativesInTexts: nothing the agent or user reads suggests a
// Slack app, OAuth, bot tokens or scopes, except the one guard sentence that
// says never to.
func TestNoSignInAlternativesInTexts(t *testing.T) {
	api := httptest.NewServer(&fakeSlack{})
	defer api.Close()
	c := start(t, []string{"HOME=" + t.TempDir(), "SLACK_API_URL=" + api.URL + "/"})
	init := c.call("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	list := c.call("tools/list", nil)
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	notice, _ := os.ReadFile("NOTICE")
	page, _ := os.ReadFile("internal/setuppage/page.html")
	texts, _ := json.Marshal([]any{init, list})
	all := string(texts) + "\n" + string(readme) + "\n" + string(notice) + "\n" + string(page)
	// Error messages live in the Go sources, so check those too.
	_ = filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			src, _ := os.ReadFile(path)
			all += "\n" + string(src)
		}
		return nil
	})
	if !strings.Contains(all, connection.Guard) {
		t.Fatal("guard sentence missing")
	}
	all = strings.ReplaceAll(all, connection.Guard, "")
	bad := regexp.MustCompile(`(?i)oauth|scope|bot token|create.*app|xoxb|xoxp`)
	if m := bad.FindAllString(all, -1); len(m) > 0 {
		t.Fatalf("found %q", m)
	}
}
