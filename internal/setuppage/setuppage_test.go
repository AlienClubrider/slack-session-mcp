package setuppage

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlienClubrider/slack-session-mcp/internal/session"
)

type recorder struct {
	mu     sync.Mutex
	saved  []session.Session
	resets int
	opened []string
}

func newPages(r *recorder, timeout time.Duration) *Pages {
	return &Pages{
		Check: func(_ context.Context, s session.Session) (session.Identity, error) {
			if s.Token != "xoxc-good" {
				return session.Identity{}, session.ErrExpired
			}
			return session.Identity{Team: "Acme", TeamID: "T1", User: "bryson", UserID: "U1"}, nil
		},
		Save: func(s session.Session) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.saved = append(r.saved, s)
			return nil
		},
		Saved:   func() { r.mu.Lock(); defer r.mu.Unlock(); r.resets++ },
		Open:    func(u string) error { r.mu.Lock(); defer r.mu.Unlock(); r.opened = append(r.opened, u); return nil },
		Timeout: timeout,
	}
}

func post(t *testing.T, url, body string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestPageSaveFlow(t *testing.T) {
	rec := &recorder{}
	p := newPages(rec, time.Minute)
	res, err := p.Start()
	if err != nil || !res.Opened || !strings.HasPrefix(res.URL, "http://127.0.0.1:") {
		t.Fatalf("%+v %v", res, err)
	}
	again, _ := p.Start()
	if again.URL != res.URL || len(rec.opened) != 2 {
		t.Fatalf("second start should reuse the page: %v", again.URL)
	}

	resp, err := http.Get(res.URL)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(page), "Connect Slack") || !strings.Contains(string(page), "localConfig_v2") {
		t.Fatalf("page %d", resp.StatusCode)
	}

	base := res.URL[:strings.LastIndex(res.URL, "/")]
	if r, _ := http.Get(base + "/wrongkey"); r.StatusCode != 404 {
		t.Fatalf("wrong key: %d", r.StatusCode)
	}
	req, _ := http.NewRequest("GET", res.URL, nil)
	req.Host = "evil.example:80"
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 404 {
		t.Fatalf("wrong host: %d", r.StatusCode)
	}
	req, _ = http.NewRequest("POST", res.URL+"/save", strings.NewReader(`{"token":"xoxc-good","cookie":"xoxd-good"}`))
	req.Header.Set("Origin", "http://evil.example")
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 404 {
		t.Fatalf("cross-origin post: %d", r.StatusCode)
	}

	code, out := post(t, res.URL+"/save", `{"token":"xoxb-nope","cookie":"xoxd-1"}`)
	if code != 400 || !strings.Contains(out["error"].(string), "xoxc-") {
		t.Fatalf("bad prefix: %d %v", code, out)
	}
	code, out = post(t, res.URL+"/save", `{"token":"xoxc-stale","cookie":"xoxd-stale"}`)
	if code != 400 || strings.Contains(out["error"].(string), "stale") {
		t.Fatalf("rejected: %d %v", code, out)
	}
	if len(rec.saved) != 0 {
		t.Fatal("saved a rejected session")
	}

	code, out = post(t, res.URL+"/save", `{"token":" xoxc-good ","cookie":"d=xoxd-good;"}`)
	if code != 200 || out["ok"] != true || out["team"] != "Acme" {
		t.Fatalf("save: %d %v", code, out)
	}
	if len(rec.saved) != 1 || rec.saved[0].Token != "xoxc-good" || rec.saved[0].Cookie != "xoxd-good" || rec.saved[0].Team != "Acme" || rec.resets != 1 {
		t.Fatalf("saved %+v resets %d", rec.saved, rec.resets)
	}
	for _, v := range out {
		if s, ok := v.(string); ok && strings.Contains(s, "xox") {
			t.Fatalf("secret in answer: %v", out)
		}
	}

	// The page stops itself after a save.
	waitClosed(t, res.URL)
	if next, _ := p.Start(); next.URL == res.URL {
		t.Fatal("a new page should have a new address")
	}
}

func TestPageClosesAfterTimeout(t *testing.T) {
	p := newPages(&recorder{}, 200*time.Millisecond)
	res, err := p.Start()
	if err != nil {
		t.Fatal(err)
	}
	waitClosed(t, res.URL)
}

func waitClosed(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := http.Get(url); err != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("page still open")
}
