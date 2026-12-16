package session

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// The cookie refresh below is adapted from Switchboard's
// integrations/slack/refresh.go (see NOTICE).

var (
	tokenPattern    = regexp.MustCompile(`"token"\s*:\s*"(xoxc-[a-zA-Z0-9-]+)"`)
	apiTokenPattern = regexp.MustCompile(`"api_token"\s*:\s*"(xoxc-[a-zA-Z0-9-]+)"`)
)

// ErrNoFreshToken means Slack's web page didn't hand out a new token for the
// cookie, which happens when the cookie itself is no longer signed in.
var ErrNoFreshToken = errors.New("slack did not give a fresh token for the saved cookie")

// Renewer gets a fresh token for a d cookie the way the Slack desktop app
// does: it loads the workspace's /ssb/redirect page with the cookie and reads
// the token from it. Slack may rotate the cookie in that answer; the new one
// is returned.
type Renewer struct {
	AppURL string // overrides the page's site (tests); empty means the workspace's
	Client *http.Client
}

// Renew returns a fresh token and the cookie to keep (rotated or the same).
// uc is the optional second session cookie, sent with d when set.
// workspaceURL is the session's https://<name>.slack.com/ address; without
// it Slack picks the workspace the cookie was last used in, so callers must
// check which workspace the token is for. Errors never include the secrets.
func (r *Renewer) Renew(ctx context.Context, cookie, uc, workspaceURL string) (token, newCookie string, err error) {
	if cookie == "" {
		return "", "", ErrNoFreshToken
	}
	base := "https://app.slack.com"
	if u, err := url.Parse(workspaceURL); err == nil && u.Scheme == "https" && strings.HasSuffix(u.Host, ".slack.com") {
		base = "https://" + u.Host
	}
	if r.AppURL != "" {
		base = strings.TrimSuffix(r.AppURL, "/")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/ssb/redirect", nil)
	if err != nil {
		return "", "", errors.New("bad Slack web address")
	}
	req.Header.Set("Cookie", CookieHeader(cookie, uc))
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36")

	latest := cookie
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	c := *client
	c.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return http.ErrUseLastResponse
		}
		// Keep the newest cookie across redirects; Slack can rotate it on any hop.
		if rotated := RotatedCookie(next.Response); rotated != "" {
			latest = rotated
		}
		next.Header.Set("Cookie", CookieHeader(latest, uc))
		return nil
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", "", errors.New("could not reach Slack")
	}
	defer resp.Body.Close()
	if rotated := RotatedCookie(resp); rotated != "" {
		latest = rotated
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", "", errors.New("could not read Slack's page")
	}
	for _, p := range []*regexp.Regexp{tokenPattern, apiTokenPattern} {
		if m := p.FindSubmatch(body); len(m) > 1 {
			return string(m[1]), latest, nil
		}
	}
	return "", "", ErrNoFreshToken
}

// RotatedCookie returns the new d cookie a Slack response sets, or "".
func RotatedCookie(resp *http.Response) string {
	if resp == nil {
		return ""
	}
	var latest string
	for _, c := range resp.Cookies() {
		if c.Name == "d" && strings.HasPrefix(c.Value, "xoxd-") {
			latest = c.Value
		}
	}
	return latest
}
