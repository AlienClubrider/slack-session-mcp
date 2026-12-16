// Command slack-session-mcp is a small MCP server (stdio) for Slack that signs
// in with the user's own Slack browser session (token and cookie).
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/AlienClubrider/slack-session-mcp/internal/connection"
	"github.com/AlienClubrider/slack-session-mcp/internal/mcp"
	"github.com/AlienClubrider/slack-session-mcp/internal/session"
	"github.com/AlienClubrider/slack-session-mcp/internal/setuppage"
	"github.com/AlienClubrider/slack-session-mcp/internal/slacktools"
)

var version = "dev" // set at build time with -ldflags "-X main.version=..."

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-v", "--version", "version":
			fmt.Println(version)
			return
		case "-h", "--help", "help":
			fmt.Println("slack-session-mcp: an MCP server for Slack over stdio. Add it to your MCP client config; see the README.")
			return
		}
	}

	logger := log.New(os.Stderr, "", log.LstdFlags)
	store, err := session.DefaultStore()
	if err != nil {
		logger.Fatalf("slack-session-mcp: no home folder: %v", err)
	}
	source := &session.Source{Store: store, Getenv: os.Getenv}
	apiURL := os.Getenv("SLACK_API_URL") // tests point this at a fake Slack
	checker := &session.Checker{APIURL: apiURL}

	slack := slacktools.New(func(context.Context) (slacktools.Credentials, error) {
		s, err := source.Current()
		if err != nil {
			return slacktools.Credentials{}, err
		}
		return slacktools.Credentials{Token: s.Token, Cookie: s.Cookie, UC: s.UC}, nil
	}, apiURL)

	keeper := &session.Keeper{
		Source: source,
		Renew:  (&session.Renewer{AppURL: os.Getenv("SLACK_APP_URL")}).Renew, // tests point this at a fake Slack
		Check:  checker.Check,
		After:  slack.Reset,
	}
	slack.KeepWith(slacktools.Upkeep{
		KeepFresh:     keeper.KeepFresh,
		Refresh:       keeper.Refresh,
		CookieRotated: keeper.CookieRotated,
		Worked:        keeper.Worked,
	})

	runner := &connection.Runner{
		Slack:   slack,
		Source:  source,
		Check:   checker.Check,
		Refresh: keeper.Refresh,
		Pages: &setuppage.Pages{
			Check: checker.Check,
			Save:  store.Save,
			Saved: slack.Reset,
			Open:  setuppage.OpenInBrowser,
		},
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &mcp.Server{Name: "slack-session-mcp", Version: version, Instructions: connection.Instructions, Runner: runner}
	if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil {
		logger.Printf("slack-session-mcp: %v", err)
		os.Exit(1)
	}
}
