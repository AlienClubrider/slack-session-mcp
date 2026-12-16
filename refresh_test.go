package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/AlienClubrider/slack-session-mcp/internal/connection"
)

// renewingSlack accepts one token at a time. Its web app page hands out that
// token for any cookie it still knows, rotating the cookie as it does, and the
// API rotates the cookie once more on conversations.list.
type renewingSlack struct {
	mu        sync.Mutex
	token     string
	cookies   map[string]bool
	pageCalls int
	signedOut bool
}

func (f *renewingSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = r.ParseForm()
	cookie := strings.TrimPrefix(r.Header.Get("Cookie"), "d=")
	known := f.cookies[cookie] && !f.signedOut
	if r.URL.Path == "/ssb/redirect" {
		f.pageCalls++
		if !known {
			_, _ = io.WriteString(w, "<html>please sign in</html>")
			return
		}
		f.cookies["xoxd-e2e-secret-cookie-2"] = true
		http.SetCookie(w, &http.Cookie{Name: "d", Value: "xoxd-e2e-secret-cookie-2"})
		_, _ = io.WriteString(w, `<script>boot_data = {"api_token":"`+f.token+`","team_id":"T1"}</script>`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if !known || r.Form.Get("token") != f.token {
		_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_auth"}`)
		return
	}
	switch strings.TrimPrefix(r.URL.Path, "/") {
	case "auth.test":
		_, _ = io.WriteString(w, `{"ok":true,"url":"https://acme.slack.com/","team":"Acme","user":"bryson","team_id":"T1","user_id":"U1"}`)
	case "conversations.list":
		f.cookies["xoxd-e2e-secret-cookie-3"] = true
		http.SetCookie(w, &http.Cookie{Name: "d", Value: "xoxd-e2e-secret-cookie-3"})
		_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"C1","name":"general","is_channel":true}],"response_metadata":{"next_cursor":""}}`)
	default:
		_, _ = io.WriteString(w, `{"ok":false,"error":"unknown_method"}`)
	}
}

func readSession(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestRefreshFlow: Slack stops taking the saved token; the server gets a new
// one with the cookie, saves it and the rotated cookies, and the call works.
// When the cookie is signed out too, the agent is told to run setup again.
func TestRefreshFlow(t *testing.T) {
	fake := &renewingSlack{token: "xoxc-e2e-secret-token-new", cookies: map[string]bool{testCookie: true}}
	api := httptest.NewServer(fake)
	defer api.Close()
	home := t.TempDir()
	path := filepath.Join(home, ".config", "slack-session-mcp", "session.json")
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	old := `{"token":"` + testToken + `","cookie":"` + testCookie + `","team":"Acme","team_id":"T1","saved_at":"2099-01-01T00:00:00Z"}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	c := start(t, []string{"HOME=" + home, "PATH=" + t.TempDir(), "SLACK_API_URL=" + api.URL + "/", "SLACK_APP_URL=" + api.URL})
	c.call("initialize", map[string]any{"protocolVersion": "2025-06-18"})

	text, isErr := c.tool("slack_list_conversations")
	if isErr || !strings.Contains(text, "general") {
		t.Fatalf("list with an expired token: %s", text)
	}
	got := readSession(t, path)
	if got["token"] != "xoxc-e2e-secret-token-new" {
		t.Fatal("fresh token not saved")
	}
	// The page rotated the cookie to -2, then conversations.list to -3.
	if got["cookie"] != "xoxd-e2e-secret-cookie-3" {
		t.Fatalf("rotated cookie not saved (ends %q)", got["cookie"][len(got["cookie"])-2:])
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("session file mode %v", fi.Mode().Perm())
	}
	if text, _ := c.tool("slack_session_status"); !strings.Contains(text, `"enabled":true`) {
		t.Fatalf("status after refresh: %s", text)
	}
	if fake.pageCalls != 1 {
		t.Fatalf("want one refresh, got %d", fake.pageCalls)
	}

	// Slack drops the token and signs the cookie out: refresh can't help.
	fake.mu.Lock()
	fake.token, fake.signedOut = "xoxc-other", true
	fake.mu.Unlock()
	text, isErr = c.tool("slack_list_conversations")
	if !isErr || text != connection.Expired {
		t.Fatalf("tool when refresh fails: %q", text)
	}
	text, _ = c.tool("slack_session_status")
	if !strings.Contains(text, `"enabled":false`) || !strings.Contains(text, "expired, run setup again") {
		t.Fatalf("status when refresh fails: %s", text)
	}
	if strings.Contains(c.out.String()+c.stderr.String(), "e2e-secret") {
		t.Fatal("a secret reached tool output or logs")
	}
}
