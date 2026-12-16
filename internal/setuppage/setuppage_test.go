package setuppage

import (
	"context"
	"encoding/json"
	"errors"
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

// A fake Slack that refuses a copied, device-bound cookie must turn into a
// message that says exactly what to paste instead.
func TestDBSCErrorExplainsWhatToPasteInstead(t *testing.T) {
	rec := &recorder{}
	p := newPages(rec, time.Minute)
	p.Check = func(context.Context, session.Session) (session.Identity, error) {
		return session.Identity{}, errors.New(`slack said "dbsc_cookie_invalid"`)
	}
	res, err := p.Start()
	if err != nil {
		t.Fatal(err)
	}
	code, out := post(t, res.URL+"/save", `{"token":"xoxc-good","cookie":"xoxd-bound"}`)
	msg, _ := out["error"].(string)
	if code != 502 {
		t.Fatalf("code %d %v", code, out)
	}
	for _, want := range []string{"locks Slack's cookie to this device", "Firefox", "Safari", "desktop app", "both the token and the d cookie"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message should mention %q: %q", want, msg)
		}
	}
	if strings.Contains(msg, "xoxd-bound") {
		t.Fatalf("message leaked the cookie: %q", msg)
	}
	if len(rec.saved) != 0 {
		t.Fatal("saved a session Slack refused")
	}
}

func TestPageSavesAndSendsUCCookie(t *testing.T) {
	rec := &recorder{}
	p := newPages(rec, time.Minute)
	var checked session.Session
	p.Check = func(_ context.Context, s session.Session) (session.Identity, error) {
		checked = s
		return session.Identity{Team: "Acme", TeamID: "T1", User: "bryson", UserID: "U1"}, nil
	}
	res, err := p.Start()
	if err != nil {
		t.Fatal(err)
	}
	code, out := post(t, res.URL+"/save", `{"token":"xoxc-good","cookie":"d=xoxd-d;","uc":"uc=xoxd-u;"}`)
	if code != 200 || out["ok"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	if checked.Cookie != "xoxd-d" || checked.UC != "xoxd-u" {
		t.Fatalf("checked with %+v", checked)
	}
	if len(rec.saved) != 1 || rec.saved[0].UC != "xoxd-u" {
		t.Fatalf("saved %+v", rec.saved)
	}
}

func TestPageRejectsAUCCookieThatIsNotOne(t *testing.T) {
	p := newPages(&recorder{}, time.Minute)
	res, err := p.Start()
	if err != nil {
		t.Fatal(err)
	}
	code, out := post(t, res.URL+"/save", `{"token":"xoxc-good","cookie":"xoxd-d","uc":"notacookie"}`)
	if code != 400 || !strings.Contains(out["error"].(string), "uc cookie should start with xoxd-") {
		t.Fatalf("%d %v", code, out)
	}
}

// Every secret box has a show/hide button with a label and a 44px tap target.
func TestPageHasAccessibleRevealButtons(t *testing.T) {
	p := newPages(&recorder{}, time.Minute)
	res, err := p.Start()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(res.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(body)
	for _, want := range []string{
		`data-for="token" aria-pressed="false" aria-label="Show token"`,
		`data-for="cookie" aria-pressed="false" aria-label="Show cookie"`,
		`width: 44px; height: 44px`,
		"dbsc_cookie_invalid",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page should contain %q", want)
		}
	}
	// Hidden by default: no field starts as plain text.
	if strings.Contains(page, `type="text"`) {
		t.Error("fields should start hidden")
	}
	if n := strings.Count(page, `class="reveal"`); n != 2 {
		t.Errorf("want 2 reveal buttons, got %d", n)
	}
	// Bold words in the help box read inline, not on their own lines.
	if strings.Contains(page, ".note b { display: block") {
		t.Error("bold text in the help box must stay inline")
	}
	for _, want := range []string{"SLACK_DEVELOPER_MENU=true /Applications/Slack.app/Contents/MacOS/Slack", "Storage → Cookies"} {
		if !strings.Contains(page, want) {
			t.Errorf("help box should contain %q", want)
		}
	}
	if strings.Contains(page, "uc cookie") {
		t.Error("page should no longer ask for the uc cookie")
	}
}
