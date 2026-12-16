package session

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRenewReadsTokenAndRotatedCookie(t *testing.T) {
	var path, sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, sent = r.URL.Path, r.Header.Get("Cookie")
		http.SetCookie(w, &http.Cookie{Name: "d", Value: "xoxd-new"})
		_, _ = w.Write([]byte(`x = {"token": "xoxc-fresh-1"}`))
	}))
	defer srv.Close()
	tok, cookie, err := (&Renewer{AppURL: srv.URL}).Renew(context.Background(), "xoxd-old", "", "https://acme.slack.com/")
	if err != nil || tok != "xoxc-fresh-1" || cookie != "xoxd-new" {
		t.Fatalf("got %q %q %v", tok, cookie, err)
	}
	if path != "/ssb/redirect" || sent != "d=xoxd-old" {
		t.Fatalf("asked %s with %s", path, sent)
	}
}

func TestRenewKeepsCookieAndFallsBackToAPIToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "d", Value: "not-a-session"})
		_, _ = w.Write([]byte(`{"api_token":"xoxc-fresh-2"}`))
	}))
	defer srv.Close()
	tok, cookie, err := (&Renewer{AppURL: srv.URL}).Renew(context.Background(), "xoxd-old", "", "")
	if err != nil || tok != "xoxc-fresh-2" || cookie != "xoxd-old" {
		t.Fatalf("got %q %q %v", tok, cookie, err)
	}
}

func TestRenewFollowsRedirectWithRotatedCookie(t *testing.T) {
	var final string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ssb/redirect" {
			http.SetCookie(w, &http.Cookie{Name: "d", Value: "xoxd-hop"})
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		final = r.Header.Get("Cookie")
		_, _ = w.Write([]byte(`"token":"xoxc-fresh-3"`))
	}))
	defer srv.Close()
	tok, cookie, err := (&Renewer{AppURL: srv.URL}).Renew(context.Background(), "xoxd-old", "", "")
	if err != nil || tok != "xoxc-fresh-3" || cookie != "xoxd-hop" || final != "d=xoxd-hop" {
		t.Fatalf("got %q %q %v (sent %q)", tok, cookie, err, final)
	}
}

func TestRenewWithoutTokenFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>sign in</html>`))
	}))
	defer srv.Close()
	if _, _, err := (&Renewer{AppURL: srv.URL}).Renew(context.Background(), "xoxd-old", "", ""); !errors.Is(err, ErrNoFreshToken) {
		t.Fatalf("got %v", err)
	}
}

type fakeUpstream struct {
	renews  atomic.Int32
	renewTo string
	teamID  string
	fail    bool
}

func (f *fakeUpstream) renew(_ context.Context, cookie, _, _ string) (string, string, error) {
	f.renews.Add(1)
	time.Sleep(10 * time.Millisecond)
	if f.fail {
		return "", "", ErrNoFreshToken
	}
	return f.renewTo, cookie + "-r", nil
}

func (f *fakeUpstream) check(_ context.Context, s Session) (Identity, error) {
	if s.Token != f.renewTo {
		return Identity{}, ErrExpired
	}
	return Identity{Team: "Acme", TeamID: f.teamID, User: "b", UserID: "U1"}, nil
}

func newKeeper(t *testing.T, f *fakeUpstream, saved Session) (*Keeper, *Store) {
	st := &Store{Dir: filepath.Join(t.TempDir(), "cfg")}
	if err := st.Save(saved); err != nil {
		t.Fatal(err)
	}
	return &Keeper{Source: &Source{Store: st, Getenv: func(string) string { return "" }}, Renew: f.renew, Check: f.check}, st
}

func TestRefreshSavesOnceForConcurrentCalls(t *testing.T) {
	f := &fakeUpstream{renewTo: "xoxc-new", teamID: "T1"}
	k, st := newKeeper(t, f, Session{Token: "xoxc-old", Cookie: "xoxd-c", TeamID: "T1"})
	var after atomic.Int32
	k.After = func() { after.Add(1) }
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !k.Refresh(context.Background(), "xoxc-old") {
				t.Error("refresh said no")
			}
		}()
	}
	wg.Wait()
	got, _ := st.Load()
	if f.renews.Load() != 1 || after.Load() != 1 || got.Token != "xoxc-new" || got.Cookie != "xoxd-c-r" {
		t.Fatalf("renews %d after %d saved %+v", f.renews.Load(), after.Load(), got)
	}
}

func TestRefreshRejectsOtherWorkspaceAndFailures(t *testing.T) {
	f := &fakeUpstream{renewTo: "xoxc-new", teamID: "T2"}
	k, st := newKeeper(t, f, Session{Token: "xoxc-old", Cookie: "xoxd-c", TeamID: "T1"})
	if k.Refresh(context.Background(), "xoxc-old") {
		t.Fatal("took a token for another workspace")
	}
	f.teamID, f.fail = "T1", true
	if k.Refresh(context.Background(), "xoxc-old") {
		t.Fatal("refresh should fail")
	}
	if got, _ := st.Load(); got.Token != "xoxc-old" {
		t.Fatalf("session changed: %+v", got)
	}
}

func TestEnvironmentSessionIsNotRefreshed(t *testing.T) {
	f := &fakeUpstream{renewTo: "xoxc-new"}
	k, _ := newKeeper(t, f, Session{Token: "xoxc-old", Cookie: "xoxd-c"})
	k.Source.Getenv = func(k string) string {
		return map[string]string{"SLACK_TOKEN": "xoxc-env", "SLACK_COOKIE": "xoxd-env"}[k]
	}
	if k.Refresh(context.Background(), "xoxc-env") || f.renews.Load() != 0 {
		t.Fatal("refreshed an environment session")
	}
}

func TestCookieRotatedSavedOnlyForCurrentCookie(t *testing.T) {
	k, st := newKeeper(t, &fakeUpstream{}, Session{Token: "xoxc-t", Cookie: "xoxd-1"})
	k.CookieRotated("xoxd-0", "xoxd-9") // stale request: ignored
	k.CookieRotated("xoxd-1", "xoxd-2")
	if got, _ := st.Load(); got.Cookie != "xoxd-2" || got.Token != "xoxc-t" {
		t.Fatalf("saved %+v", got)
	}
}

func TestKeepFreshOnlyAfterIdleDay(t *testing.T) {
	f := &fakeUpstream{renewTo: "xoxc-new", teamID: "T1"}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	k, st := newKeeper(t, f, Session{Token: "xoxc-old", Cookie: "xoxd-c", TeamID: "T1", Saved: now.Format(time.RFC3339)})
	k.Now = func() time.Time { return now }

	now = now.Add(23 * time.Hour)
	k.KeepFresh(context.Background())
	if f.renews.Load() != 0 {
		t.Fatal("refreshed a session saved under a day ago")
	}
	k.Worked()
	now = now.Add(23 * time.Hour) // 46h after save, 23h after last success
	k.KeepFresh(context.Background())
	if f.renews.Load() != 0 {
		t.Fatal("refreshed a session used under a day ago")
	}
	now = now.Add(2 * time.Hour)
	k.KeepFresh(context.Background())
	if got, _ := st.Load(); f.renews.Load() != 1 || got.Token != "xoxc-new" {
		t.Fatalf("idle session not refreshed: %d %+v", f.renews.Load(), got)
	}
	k.KeepFresh(context.Background())
	if f.renews.Load() != 1 {
		t.Fatal("refreshed again right away")
	}
}
