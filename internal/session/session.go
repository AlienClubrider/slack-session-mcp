// Package session holds the user's Slack browser session (the xoxc- token and
// the d cookie): where it is saved, how it is read back, and how it is checked
// with Slack. Nothing here logs or returns the secrets in messages.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Session is one Slack sign-in taken from the user's browser.
type Session struct {
	Token  string `json:"token"`
	Cookie string `json:"cookie"`
	Team   string `json:"team,omitempty"`
	TeamID string `json:"team_id,omitempty"`
	User   string `json:"user,omitempty"`
	UserID string `json:"user_id,omitempty"`
	URL    string `json:"url,omitempty"` // the workspace's https://<name>.slack.com/ address
	Saved  string `json:"saved_at,omitempty"`
}

// ErrNotConnected means no session is saved and none is set in the environment.
var ErrNotConnected = errors.New("slack is not connected")

// ErrExpired means Slack no longer accepts the session.
var ErrExpired = errors.New("the Slack session expired")

// Normalize trims what a user pastes: spaces, quotes, and a "d=" prefix or
// trailing ";" on the cookie.
func Normalize(token, cookie string) (string, string) {
	clean := func(s string) string { return strings.Trim(strings.TrimSpace(s), `"'`) }
	token, cookie = clean(token), clean(cookie)
	cookie = strings.TrimSuffix(strings.TrimPrefix(cookie, "d="), ";")
	return token, cookie
}

// Validate says, in words a user can act on, what is wrong with a pasted pair.
func Validate(token, cookie string) error {
	switch {
	case token == "" || cookie == "":
		return errors.New("paste both the token and the cookie")
	case !strings.HasPrefix(token, "xoxc-"):
		return errors.New("the token should start with xoxc-")
	case !strings.HasPrefix(cookie, "xoxd-"):
		return errors.New("the cookie should start with xoxd- (the value of the cookie named d)")
	case strings.ContainsAny(token+cookie, " \t\r\n"):
		return errors.New("the token or cookie has a space or line break in it; copy it again")
	}
	return nil
}

// Store saves the session as JSON in one file, readable only by the user.
type Store struct{ Dir string }

// DefaultStore is ~/.config/slack-session-mcp.
func DefaultStore() (*Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &Store{Dir: filepath.Join(home, ".config", "slack-session-mcp")}, nil
}

// Path is the session file.
func (s *Store) Path() string { return filepath.Join(s.Dir, "session.json") }

// Load reads the saved session, or returns ErrNotConnected.
func (s *Store) Load() (Session, error) {
	data, err := os.ReadFile(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return Session{}, ErrNotConnected
	}
	if err != nil {
		return Session{}, err
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil || sess.Token == "" || sess.Cookie == "" {
		return Session{}, ErrNotConnected
	}
	return sess, nil
}

// Save writes the session (dir 0700, file 0600), replacing any old one.
func (s *Store) Save(sess Session) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return err
	}
	if sess.Saved == "" {
		sess.Saved = time.Now().UTC().Format(time.RFC3339)
	}
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".session-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.Path())
}

// Source finds the session to use: SLACK_TOKEN and SLACK_COOKIE from the
// environment when both are set, otherwise the saved one.
type Source struct {
	Store  *Store
	Getenv func(string) string
}

// Current returns the session to use, or ErrNotConnected.
func (src *Source) Current() (Session, error) {
	if src.Getenv != nil {
		token, cookie := Normalize(src.Getenv("SLACK_TOKEN"), src.Getenv("SLACK_COOKIE"))
		if token != "" && cookie != "" {
			return Session{Token: token, Cookie: cookie}, nil
		}
	}
	return src.Store.Load()
}

// Identity is who a session signs in as. None of it is secret.
type Identity struct {
	Team   string `json:"team"`
	TeamID string `json:"team_id"`
	User   string `json:"user"`
	UserID string `json:"user_id"`
	URL    string `json:"url"`
}

// Checker asks Slack's auth.test who a session belongs to.
type Checker struct {
	APIURL string // Slack's API base ending in "/"; empty means https://slack.com/api/
	Client *http.Client
}

// Check returns the identity, ErrExpired when Slack rejects the session, or
// another error when Slack can't be reached. Errors never include the secrets.
func (c *Checker) Check(ctx context.Context, sess Session) (Identity, error) {
	base := c.APIURL
	if base == "" {
		base = "https://slack.com/api/"
	}
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"auth.test",
		strings.NewReader(url.Values{"token": {sess.Token}}.Encode()))
	if err != nil {
		return Identity{}, errors.New("bad Slack API address")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", "d="+sess.Cookie)
	resp, err := client.Do(req)
	if err != nil {
		return Identity{}, errors.New("could not reach Slack")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Identity
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return Identity{}, fmt.Errorf("unexpected answer from Slack (HTTP %d)", resp.StatusCode)
	}
	if !out.OK {
		if IsAuthError(out.Error) {
			return Identity{}, ErrExpired
		}
		return Identity{}, fmt.Errorf("slack said %q", out.Error)
	}
	return out.Identity, nil
}

// IsAuthError reports whether a Slack error text means the session is no
// longer accepted.
func IsAuthError(msg string) bool {
	for _, code := range []string{"invalid_auth", "not_authed", "token_expired", "token_revoked", "account_inactive"} {
		if strings.Contains(msg, code) {
			return true
		}
	}
	return false
}
