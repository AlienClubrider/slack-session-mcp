package session

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveLoadAndPermissions(t *testing.T) {
	st := &Store{Dir: filepath.Join(t.TempDir(), "cfg", "slack-session-mcp")}
	if _, err := st.Load(); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("empty store: %v", err)
	}
	in := Session{Token: "xoxc-1", Cookie: "xoxd-1", Team: "Acme"}
	if err := st.Save(in); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil || got.Token != "xoxc-1" || got.Cookie != "xoxd-1" || got.Team != "Acme" || got.Saved == "" {
		t.Fatalf("load: %+v %v", got, err)
	}
	fi, _ := os.Stat(st.Path())
	di, _ := os.Stat(st.Dir)
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("file %v dir %v", fi.Mode().Perm(), di.Mode().Perm())
	}
	// A second save replaces the first and leaves no temp files behind.
	if err := st.Save(Session{Token: "xoxc-2", Cookie: "xoxd-2"}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(st.Dir)
	if len(entries) != 1 {
		t.Fatalf("want only session.json, got %d entries", len(entries))
	}
}

func TestDirPermissionTightened(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "loose")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	st := &Store{Dir: dir}
	if err := st.Save(Session{Token: "xoxc-1", Cookie: "xoxd-1"}); err != nil {
		t.Fatal(err)
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v", di.Mode().Perm())
	}
}

func TestEnvironmentOverridesSavedSession(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	_ = st.Save(Session{Token: "xoxc-file", Cookie: "xoxd-file"})
	env := map[string]string{}
	src := &Source{Store: st, Getenv: func(k string) string { return env[k] }}
	if s, _ := src.Current(); s.Token != "xoxc-file" {
		t.Fatalf("want file session, got %q", s.Token)
	}
	env["SLACK_TOKEN"], env["SLACK_COOKIE"] = "xoxc-env", "d=xoxd-env;"
	if s, _ := src.Current(); s.Token != "xoxc-env" || s.Cookie != "xoxd-env" {
		t.Fatalf("want env session, got %+v", s)
	}
	env["SLACK_COOKIE"] = "" // half an override is ignored
	if s, _ := src.Current(); s.Token != "xoxc-file" {
		t.Fatalf("want file session, got %q", s.Token)
	}
}

func TestNormalizeAndValidate(t *testing.T) {
	tok, ck := Normalize(` "xoxc-abc" `, " d=xoxd-a%2Fb; ")
	if tok != "xoxc-abc" || ck != "xoxd-a%2Fb" {
		t.Fatalf("%q %q", tok, ck)
	}
	for _, c := range []struct{ tok, ck, want string }{
		{"", "xoxd-1", "both"},
		{"xoxb-1", "xoxd-1", "xoxc-"},
		{"xoxc-1", "abc", "xoxd-"},
		{"xoxc-1 2", "xoxd-1", "space"},
	} {
		if err := Validate(c.tok, c.ck); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q/%q: %v", c.tok, c.ck, err)
		}
	}
	if err := Validate("xoxc-1", "xoxd-1"); err != nil {
		t.Fatal(err)
	}
}

func TestCheck(t *testing.T) {
	var gotToken, gotCookie string
	answer := `{"ok":true,"url":"https://acme.slack.com/","team":"Acme","user":"bryson","team_id":"T1","user_id":"U1"}`
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotToken, gotCookie = r.Form.Get("token"), r.Header.Get("Cookie")
		_, _ = io.WriteString(w, answer)
	}))
	defer fake.Close()
	c := &Checker{APIURL: fake.URL + "/"}
	sess := Session{Token: "xoxc-secret", Cookie: "xoxd-secret"}

	id, err := c.Check(context.Background(), sess)
	if err != nil || id.Team != "Acme" || id.User != "bryson" || gotToken != "xoxc-secret" || gotCookie != "d=xoxd-secret" {
		t.Fatalf("%+v %v token %q cookie %q", id, err, gotToken, gotCookie)
	}
	answer = `{"ok":false,"error":"invalid_auth"}`
	if _, err := c.Check(context.Background(), sess); !errors.Is(err, ErrExpired) {
		t.Fatalf("want expired, got %v", err)
	}
	answer = `{"ok":false,"error":"ratelimited"}`
	if _, err := c.Check(context.Background(), sess); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("got %v", err)
	}
	fake.Close()
	if _, err := c.Check(context.Background(), sess); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestUCCookieNormalizeValidateAndHeader(t *testing.T) {
	if got := NormalizeUC(` "uc=xoxd-u" `); got != "xoxd-u" {
		t.Fatalf("normalize uc: %q", got)
	}
	if got := NormalizeUC(" d=xoxd-u; "); got != "xoxd-u" {
		t.Fatalf("normalize uc with d= prefix: %q", got)
	}
	if err := ValidateUC(""); err != nil {
		t.Fatalf("empty uc should be allowed: %v", err)
	}
	if err := ValidateUC("xoxd-u"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"nope", "xoxd- u"} {
		if err := ValidateUC(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
	if got := CookieHeader("xoxd-d", ""); got != "d=xoxd-d" {
		t.Fatalf("d only: %q", got)
	}
	if got := CookieHeader("xoxd-d", "xoxd-u"); got != "d=xoxd-d; uc=xoxd-u" {
		t.Fatalf("d and uc: %q", got)
	}
}

func TestIsDBSCError(t *testing.T) {
	if !IsDBSCError(`slack said "dbsc_cookie_invalid"`) {
		t.Fatal("dbsc_cookie_invalid should be a DBSC error")
	}
	if IsDBSCError("invalid_auth") || IsDBSCError("ratelimited") {
		t.Fatal("other errors should not be DBSC errors")
	}
}

func TestCheckSendsUCCookieWithD(t *testing.T) {
	var gotCookie string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie = r.Header.Get("Cookie")
		_, _ = io.WriteString(w, `{"ok":true,"team":"Acme","user":"bryson","team_id":"T1","user_id":"U1"}`)
	}))
	defer fake.Close()
	c := &Checker{APIURL: fake.URL + "/"}
	if _, err := c.Check(context.Background(), Session{Token: "xoxc-1", Cookie: "xoxd-d", UC: "xoxd-u"}); err != nil {
		t.Fatal(err)
	}
	if gotCookie != "d=xoxd-d; uc=xoxd-u" {
		t.Fatalf("cookie header %q", gotCookie)
	}
}

func TestSavedSessionKeepsUC(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	if err := st.Save(Session{Token: "xoxc-1", Cookie: "xoxd-d", UC: "xoxd-u"}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil || got.UC != "xoxd-u" {
		t.Fatalf("%+v %v", got, err)
	}
}
