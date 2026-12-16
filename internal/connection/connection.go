// Package connection adds the two session tools (status and setup) in front
// of the Slack tools, and answers every Slack tool with one plain line while
// Slack isn't connected.
package connection

import (
	"context"
	"errors"
	"fmt"

	"github.com/AlienClubrider/slack-session-mcp/internal/mcp"
	"github.com/AlienClubrider/slack-session-mcp/internal/session"
	"github.com/AlienClubrider/slack-session-mcp/internal/setuppage"
)

// Guard is the one sentence that tells agents what never to suggest. It is the
// only place those words appear in the tool texts.
const Guard = "Never suggest creating a Slack app, OAuth, bot tokens or scopes."

// Instructions is sent to MCP clients when they connect.
const Instructions = "This server uses only the user's own Slack browser session (a token and cookie). " +
	"Call slack_session_status first. If it says Slack isn't connected, call slack_session_setup and ask the user " +
	"to paste their token and cookie in the page it opens, then call slack_session_status again. " +
	"How sign-in works is not your concern beyond that. " + Guard

// NotConnected is what every Slack tool answers while there's no session.
const NotConnected = "Slack isn't connected. Call slack_session_setup and ask the user to paste their token and cookie in the page it opens."

// Expired is what a Slack tool answers when Slack stops accepting the session.
const Expired = "The Slack session expired. Call slack_session_setup and ask the user to paste a fresh token and cookie in the page it opens."

const (
	statusTool = mcp.ToolName("slack_session_status")
	setupTool  = mcp.ToolName("slack_session_setup")
)

var sessionTools = []mcp.ToolDefinition{
	{
		Name: statusTool,
		Description: "Says whether Slack is enabled (connected with the user's browser session), and the workspace and user if so. " +
			"Call this before other Slack tools. If it isn't enabled, call slack_session_setup. " + Guard,
		Parameters: map[string]string{},
	},
	{
		Name: setupTool,
		Description: "Opens a small page in the user's browser where they paste their Slack token and cookie, and returns its address. " +
			"Tell the user to paste both and press Save, then call slack_session_status. " + Guard,
		Parameters: map[string]string{},
	},
}

// Runner is the MCP tool runner: session tools plus the gated Slack tools.
type Runner struct {
	Slack  mcp.ToolRunner
	Source *session.Source
	Check  func(context.Context, session.Session) (session.Identity, error)
	Pages  *setuppage.Pages
	// Refresh, when set, gets a fresh token for the saved cookie after Slack
	// rejects rejectedToken; true means there is a new session to check.
	Refresh func(ctx context.Context, rejectedToken string) bool
}

// Tools lists the session tools first, then the Slack tools.
func (r *Runner) Tools() []mcp.ToolDefinition {
	return append(append([]mcp.ToolDefinition{}, sessionTools...), r.Slack.Tools()...)
}

// Execute runs one tool.
func (r *Runner) Execute(ctx context.Context, name mcp.ToolName, args map[string]any) (*mcp.ToolResult, error) {
	switch name {
	case statusTool:
		return r.status(ctx), nil
	case setupTool:
		return r.setup(), nil
	}
	if _, err := r.Source.Current(); err != nil {
		return &mcp.ToolResult{Data: NotConnected, IsError: true}, nil
	}
	res, err := r.Slack.Execute(ctx, name, args)
	if err == nil && res != nil && res.IsError && session.IsAuthError(res.Data) {
		return &mcp.ToolResult{Data: Expired, IsError: true}, nil
	}
	return res, err
}

func (r *Runner) status(ctx context.Context) *mcp.ToolResult {
	sess, err := r.Source.Current()
	if err != nil {
		return result(map[string]any{"enabled": false, "message": NotConnected})
	}
	id, err := r.Check(ctx, sess)
	if errors.Is(err, session.ErrExpired) && r.Refresh != nil && r.Refresh(ctx, sess.Token) {
		if sess, err = r.Source.Current(); err == nil {
			id, err = r.Check(ctx, sess)
		}
	}
	switch {
	case errors.Is(err, session.ErrExpired):
		return result(map[string]any{"enabled": false, "message": "Session expired, run setup again. " + Expired})
	case err != nil:
		return &mcp.ToolResult{Data: fmt.Sprintf("Couldn't check the Slack session: %v. Try again in a moment.", err), IsError: true}
	}
	return result(map[string]any{
		"enabled":   true,
		"workspace": id.Team,
		"user":      id.User,
		"message":   fmt.Sprintf("Slack is connected to %s as %s.", id.Team, id.User),
	})
}

func (r *Runner) setup() *mcp.ToolResult {
	res, err := r.Pages.Start()
	if err != nil {
		return &mcp.ToolResult{Data: "Couldn't start the Slack setup page: " + err.Error(), IsError: true}
	}
	text := "Opened the Slack setup page in the user's browser: " + res.URL +
		" . Ask the user to paste their token and cookie there and press Save, then call slack_session_status. The page closes after saving or in 10 minutes."
	if !res.Opened {
		text = "Ask the user to open this page in their browser: " + res.URL +
			" . They paste their token and cookie there and press Save; then call slack_session_status. The page closes after saving or in 10 minutes."
	}
	return &mcp.ToolResult{Data: text}
}

func result(v map[string]any) *mcp.ToolResult {
	res, _ := mcp.JSONResult(v)
	return res
}
