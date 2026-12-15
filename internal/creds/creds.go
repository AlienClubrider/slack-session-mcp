// Package creds finds Slack credentials: from environment variables first,
// then (on macOS) from a signed-in browser. Credentials are kept in memory
// only; nothing here writes them to disk or logs them.
package creds

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Credentials is one Slack sign-in.
type Credentials struct {
	Token  string // xoxc-, xoxp- or xoxb-
	Cookie string // the d cookie (xoxd-...), needed for xoxc- tokens
	Source string // "env" or the browser name
	Team   string // workspace name or ID when known (not secret)
}

// Workspace is one Slack workspace found in a browser's local storage.
type Workspace struct {
	ID    string
	Name  string
	URL   string
	Token string
}

// Resolver finds credentials. Every outside effect is a field so tests can
// replace it.
type Resolver struct {
	Getenv   func(string) string
	Home     string
	GOOS     string
	Keychain func(service string) (string, error) // macOS Safe Storage password
	Logf     func(format string, args ...any)     // diagnostics, never secrets
}

// NewResolver returns a Resolver for the real machine.
func NewResolver() *Resolver {
	home, _ := os.UserHomeDir()
	return &Resolver{
		Getenv:   os.Getenv,
		Home:     home,
		GOOS:     runtime.GOOS,
		Keychain: cachedKeychain(macKeychain),
		Logf:     func(string, ...any) {},
	}
}

// Resolve returns credentials in this order:
//  1. SLACK_TOKEN (+ SLACK_COOKIE) from the environment;
//  2. a signed-in browser on macOS (SLACK_BROWSER picks one, SLACK_TEAM picks
//     the workspace).
//
// An xoxc- token from the environment without SLACK_COOKIE takes the cookie
// from the browser.
func (r *Resolver) Resolve(ctx context.Context) (Credentials, error) {
	if token := strings.TrimSpace(r.Getenv("SLACK_TOKEN")); token != "" {
		c := Credentials{Token: token, Cookie: normalizeCookie(r.Getenv("SLACK_COOKIE")), Source: "env", Team: r.Getenv("SLACK_TEAM")}
		if !validTokenPrefix(token) {
			return Credentials{}, errors.New("SLACK_TOKEN must start with xoxc-, xoxp- or xoxb-")
		}
		if strings.HasPrefix(token, "xoxc-") && c.Cookie == "" {
			fromBrowser, err := r.fromBrowsers(ctx)
			if err != nil || fromBrowser.Cookie == "" {
				return Credentials{}, fmt.Errorf("SLACK_TOKEN is an xoxc- browser token, so SLACK_COOKIE (the d cookie) is also needed; reading it from a browser failed: %v", err)
			}
			c.Cookie = fromBrowser.Cookie
			r.Logf("slack-session-mcp: token from SLACK_TOKEN, d cookie from %s", fromBrowser.Source)
		}
		return c, nil
	}
	if r.Getenv("SLACK_COOKIE") != "" {
		return Credentials{}, errors.New("SLACK_COOKIE is set but SLACK_TOKEN is not; set both, or neither to read them from the browser")
	}
	return r.fromBrowsers(ctx)
}

func validTokenPrefix(t string) bool {
	return strings.HasPrefix(t, "xoxc-") || strings.HasPrefix(t, "xoxp-") || strings.HasPrefix(t, "xoxb-")
}

// normalizeCookie accepts the bare value or a pasted "d=xoxd-...;" form.
func normalizeCookie(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "d=")
	return strings.TrimSuffix(v, ";")
}

// fromBrowsers tries each browser in turn and returns the first one that has
// both a token and a cookie for the chosen workspace.
func (r *Resolver) fromBrowsers(ctx context.Context) (Credentials, error) {
	if r.GOOS != "darwin" {
		return Credentials{}, errors.New("no SLACK_TOKEN set, and reading Slack from a browser only works on macOS; set SLACK_TOKEN and SLACK_COOKIE")
	}
	browsers, err := r.selectedBrowsers()
	if err != nil {
		return Credentials{}, err
	}
	team := strings.TrimSpace(r.Getenv("SLACK_TEAM"))
	var problems []string
	for _, b := range browsers {
		if ctx.Err() != nil {
			return Credentials{}, ctx.Err()
		}
		c, err := r.fromBrowser(b, team)
		if err == nil {
			r.Logf("slack-session-mcp: using Slack workspace %q from %s", c.Team, c.Source)
			return c, nil
		}
		problems = append(problems, b.name+": "+err.Error())
	}
	return Credentials{}, fmt.Errorf("no Slack sign-in found in a browser. Sign in at https://app.slack.com, or set SLACK_TOKEN and SLACK_COOKIE. Details: %s", strings.Join(problems, "; "))
}

func (r *Resolver) fromBrowser(b browser, team string) (Credentials, error) {
	profiles := r.profiles(b)
	if len(profiles) == 0 {
		return Credentials{}, errors.New("not installed or no profile found")
	}
	var lastErr error
	for _, p := range profiles {
		wss, err := b.workspaces(r, p)
		if err != nil {
			lastErr = err
			continue
		}
		ws, err := pickWorkspace(wss, team)
		if err != nil {
			lastErr = err
			continue
		}
		cookie, err := b.cookie(r, p)
		if err != nil {
			lastErr = fmt.Errorf("found workspace %q but no d cookie: %w", ws.Name, err)
			continue
		}
		return Credentials{Token: ws.Token, Cookie: cookie, Source: b.name, Team: ws.Name}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no Slack data")
	}
	return Credentials{}, lastErr
}

// pickWorkspace chooses the workspace SLACK_TEAM names (ID, name or URL), or
// the first by name when SLACK_TEAM is empty.
func pickWorkspace(wss []Workspace, team string) (Workspace, error) {
	var usable []Workspace
	for _, w := range wss {
		if strings.HasPrefix(w.Token, "xoxc-") {
			usable = append(usable, w)
		}
	}
	if len(usable) == 0 {
		return Workspace{}, errors.New("no signed-in Slack workspace (no xoxc- token)")
	}
	sort.Slice(usable, func(i, j int) bool { return strings.ToLower(usable[i].Name) < strings.ToLower(usable[j].Name) })
	if team == "" {
		return usable[0], nil
	}
	t := strings.ToLower(team)
	for _, w := range usable {
		if strings.EqualFold(w.ID, team) || strings.ToLower(w.Name) == t || (w.URL != "" && strings.Contains(strings.ToLower(w.URL), t)) {
			return w, nil
		}
	}
	names := make([]string, 0, len(usable))
	for _, w := range usable {
		names = append(names, fmt.Sprintf("%s (%s)", w.Name, w.ID))
	}
	return Workspace{}, fmt.Errorf("SLACK_TEAM %q not found; signed-in workspaces: %s", team, strings.Join(names, ", "))
}

// appSupport is macOS's per-user application data folder.
func (r *Resolver) appSupport(rel ...string) string {
	return filepath.Join(append([]string{r.Home, "Library", "Application Support"}, rel...)...)
}
