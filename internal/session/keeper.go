package session

import (
	"context"
	"sync"
	"time"
)

// KeepAlive is how long the session may go without a successful Slack call
// before the next tool call refreshes it first. A day keeps the saved cookie
// no more than a day behind Slack's rotations, while costing at most one
// extra page load a day; Slack's browser tokens themselves last far longer.
const KeepAlive = 24 * time.Hour

// Keeper keeps the saved session working: it swaps in a fresh token when
// Slack stops accepting the old one, saves any cookie Slack rotates, and
// refreshes a session that has sat unused for KeepAlive. One refresh runs at
// a time. Sessions from SLACK_TOKEN/SLACK_COOKIE are left alone, since there
// is nowhere to save a new pair.
type Keeper struct {
	Source *Source
	Renew  func(ctx context.Context, cookie, uc, workspaceURL string) (token, newCookie string, err error)
	Check  func(context.Context, Session) (Identity, error)
	Now    func() time.Time // empty means time.Now
	After  func()           // called after a new pair is saved, e.g. to drop a cached client

	mu     sync.Mutex
	lastOK time.Time
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

// saved returns the saved session, or false when the environment pair is in
// use or nothing is saved.
func (k *Keeper) saved() (Session, bool) {
	if k.Source.Getenv != nil {
		t, c := Normalize(k.Source.Getenv("SLACK_TOKEN"), k.Source.Getenv("SLACK_COOKIE"))
		if t != "" && c != "" {
			return Session{}, false
		}
	}
	sess, err := k.Source.Store.Load()
	return sess, err == nil
}

// Refresh gets a fresh token for the saved cookie after Slack rejected
// rejectedToken, checks it is the same workspace, and saves it. It returns
// true when there is a different session to retry with (also when another
// call refreshed it meanwhile).
func (k *Keeper) Refresh(ctx context.Context, rejectedToken string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	sess, ok := k.saved()
	if !ok {
		return false
	}
	if sess.Token != rejectedToken {
		return true
	}
	return k.refreshLocked(ctx, sess)
}

func (k *Keeper) refreshLocked(ctx context.Context, sess Session) bool {
	token, cookie, err := k.Renew(ctx, sess.Cookie, sess.UC, sess.URL)
	if err != nil {
		return false
	}
	fresh := sess
	fresh.Token, fresh.Cookie, fresh.Saved = token, cookie, k.now().UTC().Format(time.RFC3339)
	id, err := k.Check(ctx, fresh)
	if err != nil || (sess.TeamID != "" && id.TeamID != sess.TeamID) {
		return false
	}
	fresh.Team, fresh.TeamID, fresh.User, fresh.UserID, fresh.URL = id.Team, id.TeamID, id.User, id.UserID, id.URL
	if err := k.Source.Store.Save(fresh); err != nil {
		return false
	}
	k.lastOK = k.now()
	if k.After != nil {
		k.After()
	}
	return true
}

// CookieRotated saves the d cookie Slack set in a response, if the saved
// session still uses the cookie that request was sent with.
func (k *Keeper) CookieRotated(sent, rotated string) {
	if rotated == "" || rotated == sent {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	sess, ok := k.saved()
	if !ok || sess.Cookie != sent {
		return
	}
	sess.Cookie, sess.Saved = rotated, ""
	_ = k.Source.Store.Save(sess)
}

// Worked records a successful Slack call.
func (k *Keeper) Worked() {
	k.mu.Lock()
	k.lastOK = k.now()
	k.mu.Unlock()
}

// KeepFresh refreshes the saved session first if it has gone KeepAlive
// without a successful call (counting from when it was last saved, for a
// fresh process). It is best effort: if it fails, the call goes ahead and
// the usual refresh on rejection still applies.
func (k *Keeper) KeepFresh(ctx context.Context) {
	k.mu.Lock()
	defer k.mu.Unlock()
	sess, ok := k.saved()
	if !ok {
		return
	}
	last := k.lastOK
	if saved, err := time.Parse(time.RFC3339, sess.Saved); err == nil && saved.After(last) {
		last = saved
	}
	if k.now().Sub(last) < KeepAlive {
		return
	}
	if !k.refreshLocked(ctx, sess) {
		k.lastOK = k.now() // don't retry on every call; wait another KeepAlive
	}
}
