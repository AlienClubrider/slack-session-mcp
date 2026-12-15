package slacktools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/AlienClubrider/slack-session-mcp/internal/mcp"
)

// fakeSlack is a stand-in for slack.com/api. It answers a few Web API
// methods and records what each request carried.
type fakeSlack struct {
	mu       sync.Mutex
	calls    []call
	badToken string // requests with this token get invalid_auth
}

type call struct {
	Method, Auth, Cookie string // Auth is the token sent
	Form                 map[string]string
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := map[string]string{}
	for k, v := range r.Form {
		form[k] = v[0]
	}
	method := strings.TrimPrefix(r.URL.Path, "/")
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" {
		token = form["token"] // slack-go sends the token as a form field
	}
	f.mu.Lock()
	f.calls = append(f.calls, call{Method: method, Auth: token, Cookie: r.Header.Get("Cookie"), Form: form})
	bad := f.badToken != "" && token == f.badToken
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if bad {
		_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_auth"}`))
		return
	}
	switch method {
	case "auth.test":
		_, _ = w.Write([]byte(`{"ok":true,"url":"https://acme.slack.com/","team":"Acme","user":"bryson","team_id":"T1","user_id":"U1"}`))
	case "conversations.list":
		_, _ = w.Write([]byte(`{"ok":true,"channels":[{"id":"C1","name":"general","is_channel":true,"num_members":3,"topic":{"value":"hi"}},{"id":"D1","is_im":true}],"response_metadata":{"next_cursor":""}}`))
	case "conversations.history":
		_, _ = w.Write([]byte(`{"ok":true,"messages":[{"type":"message","user":"U1","text":"hello","ts":"1.000"}],"has_more":false}`))
	case "conversations.replies":
		_, _ = w.Write([]byte(`{"ok":true,"messages":[{"user":"U1","text":"parent","ts":"1.000"},{"user":"U2","text":"reply","ts":"2.000"}],"has_more":false}`))
	case "chat.postMessage":
		_, _ = w.Write([]byte(`{"ok":true,"channel":"C1","ts":"3.000"}`))
	case "search.messages":
		_, _ = w.Write([]byte(`{"ok":true,"messages":{"total":1,"matches":[{"channel":{"id":"C1","name":"general"},"user":"U1","username":"bryson","text":"found it","ts":"1.000","permalink":"https://acme.slack.com/archives/C1/p1"}],"paging":{"count":20,"total":1,"page":1,"pages":1}}}`))
	case "reactions.add":
		_, _ = w.Write([]byte(`{"ok":true}`))
	case "users.list":
		_, _ = w.Write([]byte(`{"ok":true,"members":[{"id":"U1","name":"bryson","real_name":"Bryson","profile":{"email":"b@example.com"}}],"response_metadata":{"next_cursor":""}}`))
	default:
		_, _ = w.Write([]byte(`{"ok":false,"error":"unknown_method"}`))
	}
}

func (f *fakeSlack) last() call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func newTest(t *testing.T, src CredentialSource) (*Service, *fakeSlack) {
	t.Helper()
	fake := &fakeSlack{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return New(src, srv.URL+"/"), fake
}

func fixed(c Credentials) CredentialSource {
	return func(context.Context) (Credentials, error) { return c, nil }
}

func run(t *testing.T, s *Service, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := s.Execute(context.Background(), mcp.ToolName(name), args)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("%s: tool error: %s", name, res.Data)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Data), &out); err != nil {
		t.Fatalf("%s: %v in %s", name, err, res.Data)
	}
	return out
}

func TestEveryToolHasAHandler(t *testing.T) {
	if len(tools) != len(dispatch) {
		t.Fatalf("%d tools, %d handlers", len(tools), len(dispatch))
	}
	for _, td := range tools {
		if dispatch[td.Name] == nil {
			t.Errorf("no handler for %s", td.Name)
		}
		if _, ok := td.Parameters["team_id"]; ok {
			t.Errorf("%s still has team_id", td.Name)
		}
	}
}

func TestBrowserSessionSendsCookieAndToken(t *testing.T) {
	s, fake := newTest(t, fixed(Credentials{Token: "xoxc-1", Cookie: "xoxd-1", Source: "chrome"}))
	out := run(t, s, "slack_list_conversations", map[string]any{})
	if out["count"].(float64) != 2 {
		t.Fatalf("got %v", out)
	}
	c := fake.last()
	if c.Auth != "xoxc-1" || c.Cookie != "d=xoxd-1" {
		t.Fatalf("auth %q cookie %q", c.Auth, c.Cookie)
	}
	if c.Form["types"] != "public_channel,private_channel" {
		t.Fatalf("types %q", c.Form["types"])
	}
}

func TestUserTokenSendsNoCookie(t *testing.T) {
	s, fake := newTest(t, fixed(Credentials{Token: "xoxp-1", Cookie: "xoxd-ignored", Source: "env"}))
	run(t, s, "slack_auth_test", nil)
	if c := fake.last(); c.Cookie != "" || c.Auth != "xoxp-1" {
		t.Fatalf("auth %q cookie %q", c.Auth, c.Cookie)
	}
}

func TestReadPostSearchReactUsers(t *testing.T) {
	s, fake := newTest(t, fixed(Credentials{Token: "xoxc-1", Cookie: "xoxd-1", Source: "env"}))

	hist := run(t, s, "slack_conversations_history", map[string]any{"channel_id": "C1", "limit": 5})
	if hist["count"].(float64) != 1 || fake.last().Form["limit"] != "5" {
		t.Fatalf("history %v form %v", hist, fake.last().Form)
	}
	thread := run(t, s, "slack_get_thread", map[string]any{"channel_id": "C1", "thread_ts": "1.000"})
	if thread["count"].(float64) != 2 {
		t.Fatalf("thread %v", thread)
	}
	sent := run(t, s, "slack_send_message", map[string]any{"channel_id": "C1", "text": "hi there", "thread_ts": "1.000"})
	if sent["ts"] != "3.000" || fake.last().Form["text"] != "hi there" || fake.last().Form["thread_ts"] != "1.000" {
		t.Fatalf("sent %v form %v", sent, fake.last().Form)
	}
	found := run(t, s, "slack_search_messages", map[string]any{"query": "found"})
	if found["total"].(float64) != 1 || fake.last().Form["query"] != "found" {
		t.Fatalf("search %v", found)
	}
	run(t, s, "slack_add_reaction", map[string]any{"channel_id": "C1", "timestamp": "1.000", "ts": "1.000", "emoji": "thumbsup"})
	if fake.last().Method != "reactions.add" || fake.last().Form["name"] != "thumbsup" {
		t.Fatalf("reaction %+v", fake.last())
	}
	users := run(t, s, "slack_list_users", map[string]any{})
	if users["count"] == nil && users["users"] == nil {
		t.Fatalf("users %v", users)
	}
}

func TestMissingRequiredArgIsToolError(t *testing.T) {
	s, _ := newTest(t, fixed(Credentials{Token: "xoxp-1", Source: "env"}))
	res, err := s.Execute(context.Background(), "slack_conversations_history", map[string]any{"channel_id": []any{1}})
	if err != nil || !res.IsError {
		t.Fatalf("want tool error, got %+v %v", res, err)
	}
}

func TestBrowserSessionReloadedOnInvalidAuth(t *testing.T) {
	reads := 0
	src := func(context.Context) (Credentials, error) {
		reads++
		if reads == 1 {
			return Credentials{Token: "xoxc-stale", Cookie: "xoxd-stale", Source: "chrome"}, nil
		}
		return Credentials{Token: "xoxc-fresh", Cookie: "xoxd-fresh", Source: "chrome"}, nil
	}
	s, fake := newTest(t, src)
	fake.badToken = "xoxc-stale"
	out := run(t, s, "slack_auth_test", nil)
	if out["team"] != "Acme" || reads != 2 || fake.last().Cookie != "d=xoxd-fresh" {
		t.Fatalf("out %v reads %d last %+v", out, reads, fake.last())
	}
}

func TestEnvCredentialsNotReloaded(t *testing.T) {
	reads := 0
	src := func(context.Context) (Credentials, error) {
		reads++
		return Credentials{Token: "xoxc-stale", Cookie: "xoxd-stale", Source: "env"}, nil
	}
	s, fake := newTest(t, src)
	fake.badToken = "xoxc-stale"
	res, _ := s.Execute(context.Background(), "slack_auth_test", nil)
	if !res.IsError || !strings.Contains(res.Data, "invalid_auth") || reads != 1 {
		t.Fatalf("res %+v reads %d", res, reads)
	}
}

func TestCredentialErrorIsToolError(t *testing.T) {
	s, _ := newTest(t, func(context.Context) (Credentials, error) { return Credentials{}, errors.New("no Slack sign-in found") })
	res, _ := s.Execute(context.Background(), "slack_auth_test", nil)
	if !res.IsError || !strings.Contains(res.Data, "no Slack sign-in") {
		t.Fatalf("got %+v", res)
	}
}
