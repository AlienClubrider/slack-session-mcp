// Package slacktools holds Switchboard's Slack tools (conversations, messages,
// users, reactions, pins, files, bookmarks, reminders) for one workspace.
package slacktools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/AlienClubrider/slack-session-mcp/internal/mcp"
	"github.com/AlienClubrider/slack-session-mcp/internal/session"
	"github.com/slack-go/slack"
)

// Credentials is the user's Slack browser session: the xoxc- token and the
// d cookie that goes with it.
type Credentials struct {
	Token  string
	Cookie string
	UC     string // optional second session cookie (named uc); sent with d
}

// CredentialSource finds the session. It is called on the first tool call,
// after Reset, and again once if Slack rejects the session.
type CredentialSource func(ctx context.Context) (Credentials, error)

// slackIntegration keeps Switchboard's name so the copied handlers compile
// unchanged. It holds one workspace's client, built lazily.
type slackIntegration struct {
	source CredentialSource
	apiURL string // empty means Slack's real API; tests point it at a fake

	upkeep Upkeep

	mu     sync.Mutex
	creds  Credentials
	client *slack.Client
}

// Upkeep keeps the session working; every hook is optional.
type Upkeep struct {
	// KeepFresh runs before each call (e.g. to refresh an idle session).
	KeepFresh func(ctx context.Context)
	// Refresh is asked for a new session after Slack rejects token; true
	// means there is a different session to retry with.
	Refresh func(ctx context.Context, rejectedToken string) bool
	// CookieRotated is told when a Slack response sets a new d cookie.
	CookieRotated func(sent, rotated string)
	// Worked is told after a call Slack accepted.
	Worked func()
}

// KeepWith sets the hooks that keep the session working.
func (sv *Service) KeepWith(u Upkeep) { sv.s.upkeep = u }

// Service runs the Slack tools for an MCP server.
type Service struct{ s *slackIntegration }

// New returns a Service that reads credentials from source when first needed.
// apiURL overrides Slack's API base (used by tests); pass "" for the real one.
func New(source CredentialSource, apiURL string) *Service {
	return &Service{s: &slackIntegration{source: source, apiURL: apiURL}}
}

// Tools lists every tool.
func (sv *Service) Tools() []mcp.ToolDefinition { return tools }

// Reset drops the cached client so the next call reads the session again
// (after the user saves a new one).
func (sv *Service) Reset() {
	sv.s.mu.Lock()
	defer sv.s.mu.Unlock()
	sv.s.client = nil
}

// Execute runs one tool. If Slack says the session is no longer valid, it
// reads the session again once and retries if it changed.
func (sv *Service) Execute(ctx context.Context, name mcp.ToolName, args map[string]any) (*mcp.ToolResult, error) {
	fn, ok := dispatch[name]
	if !ok {
		return &mcp.ToolResult{Data: fmt.Sprintf("unknown tool: %s", name), IsError: true}, nil
	}
	up := sv.s.upkeep
	if up.KeepFresh != nil {
		up.KeepFresh(ctx)
	}
	res, err := fn(ctx, sv.s, args)
	if rejected(res, err) {
		retry := sv.s.reload(ctx)
		if !retry && up.Refresh != nil && up.Refresh(ctx, sv.s.token()) {
			retry = sv.s.reload(ctx)
		}
		if retry {
			res, err = fn(ctx, sv.s, args)
		}
	}
	if err == nil && res != nil && !res.IsError && up.Worked != nil {
		up.Worked()
	}
	return res, err
}

func rejected(res *mcp.ToolResult, err error) bool {
	return err == nil && res != nil && res.IsError && isAuthError(res.Data)
}

func (s *slackIntegration) token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.creds.Token
}

func isAuthError(msg string) bool { return session.IsAuthError(msg) }

func (s *slackIntegration) getClientForArgs(_ map[string]any) (*slack.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		return s.client, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	creds, err := s.source(ctx)
	if err != nil {
		return nil, err
	}
	s.setCredsLocked(creds)
	return s.client, nil
}

// reload reads the session again after an auth error. It returns true only
// when it got a different session to retry with.
func (s *slackIntegration) reload(ctx context.Context) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	creds, err := s.source(ctx)
	if err != nil || (creds.Token == s.creds.Token && creds.Cookie == s.creds.Cookie && creds.UC == s.creds.UC) {
		return false
	}
	s.setCredsLocked(creds)
	return true
}

func (s *slackIntegration) setCredsLocked(c Credentials) {
	s.creds = c
	transport := &cookieTransport{cookie: c.Cookie, uc: c.UC, inner: http.DefaultTransport, rotated: s.upkeep.CookieRotated}
	opts := []slack.Option{slack.OptionHTTPClient(&http.Client{Transport: transport, Timeout: 60 * time.Second})}
	if s.apiURL != "" {
		opts = append(opts, slack.OptionAPIURL(s.apiURL))
	}
	s.client = slack.New(c.Token, opts...)
}

// cookieTransport adds the d session cookie to every Slack API request, and
// switches to (and reports) a new one when Slack rotates it.
type cookieTransport struct {
	mu      sync.Mutex
	cookie  string
	uc      string // optional second session cookie, sent with d
	inner   http.RoundTripper
	rotated func(sent, rotated string)
}

func (t *cookieTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	cookie := t.cookie
	t.mu.Unlock()
	if cookie != "" {
		req = req.Clone(req.Context())
		dCookie := session.CookieHeader(cookie, t.uc)
		if existing := req.Header.Get("Cookie"); existing != "" {
			req.Header.Set("Cookie", existing+"; "+dCookie)
		} else {
			req.Header.Set("Cookie", dCookie)
		}
	}
	resp, err := t.inner.RoundTrip(req)
	if err != nil || cookie == "" {
		return resp, err
	}
	if fresh := session.RotatedCookie(resp); fresh != "" && fresh != cookie {
		t.mu.Lock()
		if t.cookie == cookie {
			t.cookie = fresh
		}
		t.mu.Unlock()
		if t.rotated != nil {
			t.rotated(cookie, fresh)
		}
	}
	return resp, nil
}

type handlerFunc func(ctx context.Context, s *slackIntegration, args map[string]any) (*mcp.ToolResult, error)

var dispatch = map[mcp.ToolName]handlerFunc{
	"slack_list_conversations":       listConversations,
	"slack_get_conversation_info":    getConversationInfo,
	"slack_conversations_history":    conversationsHistory,
	"slack_get_thread":               getThread,
	"slack_create_conversation":      createConversation,
	"slack_archive_conversation":     archiveConversation,
	"slack_invite_to_conversation":   inviteToConversation,
	"slack_kick_from_conversation":   kickFromConversation,
	"slack_set_conversation_topic":   setConversationTopic,
	"slack_set_conversation_purpose": setConversationPurpose,
	"slack_join_conversation":        joinConversation,
	"slack_leave_conversation":       leaveConversation,
	"slack_rename_conversation":      renameConversation,
	"slack_send_message":             sendMessage,
	"slack_update_message":           updateMessage,
	"slack_delete_message":           deleteMessage,
	"slack_search_messages":          searchMessages,
	"slack_add_reaction":             addReaction,
	"slack_remove_reaction":          removeReaction,
	"slack_get_reactions":            getReactions,
	"slack_add_pin":                  addPin,
	"slack_remove_pin":               removePin,
	"slack_list_pins":                listPins,
	"slack_schedule_message":         scheduleMessage,
	"slack_list_users":               listUsers,
	"slack_get_user_info":            getUserInfo,
	"slack_lookup_user_by_email":     lookupUserByEmail,
	"slack_get_user_presence":        getUserPresence,
	"slack_list_user_groups":         listUserGroups,
	"slack_get_user_group":           getUserGroup,
	"slack_auth_test":                authTest,
	"slack_team_info":                teamInfo,
	"slack_upload_file":              uploadFile,
	"slack_list_files":               listFiles,
	"slack_delete_file":              deleteFile,
	"slack_list_emoji":               listEmoji,
	"slack_set_status":               setStatus,
	"slack_list_bookmarks":           listBookmarks,
	"slack_add_bookmark":             addBookmark,
	"slack_remove_bookmark":          removeBookmark,
	"slack_add_reminder":             addReminder,
	"slack_list_reminders":           listReminders,
	"slack_delete_reminder":          deleteReminder,
}

// errResult turns a Slack error into a tool error, with the wait time when
// Slack rate-limits.
func errResult(err error) (*mcp.ToolResult, error) {
	var rle *slack.RateLimitedError
	if errors.As(err, &rle) {
		return mcp.ErrResult(fmt.Errorf("rate limited by Slack; retry after %s: %w", rle.RetryAfter, err))
	}
	return mcp.ErrResult(err)
}
