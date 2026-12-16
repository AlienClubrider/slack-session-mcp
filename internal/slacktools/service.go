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
}

// CredentialSource finds the session. It is called on the first tool call,
// after Reset, and again once if Slack rejects the session.
type CredentialSource func(ctx context.Context) (Credentials, error)

// slackIntegration keeps Switchboard's name so the copied handlers compile
// unchanged. It holds one workspace's client, built lazily.
type slackIntegration struct {
	source CredentialSource
	apiURL string // empty means Slack's real API; tests point it at a fake

	mu     sync.Mutex
	creds  Credentials
	client *slack.Client
}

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
	res, err := fn(ctx, sv.s, args)
	if err == nil && res != nil && res.IsError && isAuthError(res.Data) && sv.s.reload(ctx) {
		res, err = fn(ctx, sv.s, args)
	}
	return res, err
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
	if err != nil || (creds.Token == s.creds.Token && creds.Cookie == s.creds.Cookie) {
		return false
	}
	s.setCredsLocked(creds)
	return true
}

func (s *slackIntegration) setCredsLocked(c Credentials) {
	s.creds = c
	transport := &cookieTransport{cookie: c.Cookie, inner: http.DefaultTransport}
	opts := []slack.Option{slack.OptionHTTPClient(&http.Client{Transport: transport, Timeout: 60 * time.Second})}
	if s.apiURL != "" {
		opts = append(opts, slack.OptionAPIURL(s.apiURL))
	}
	s.client = slack.New(c.Token, opts...)
}

// cookieTransport adds the d session cookie to every Slack API request.
type cookieTransport struct {
	cookie string
	inner  http.RoundTripper
}

func (t *cookieTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.cookie != "" {
		req = req.Clone(req.Context())
		dCookie := "d=" + t.cookie
		if existing := req.Header.Get("Cookie"); existing != "" {
			req.Header.Set("Cookie", existing+"; "+dCookie)
		} else {
			req.Header.Set("Cookie", dCookie)
		}
	}
	return t.inner.RoundTrip(req)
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
