// Command slack-session-mcp is a small MCP server (stdio) for Slack that signs
// in with your Slack session from the environment or your browser.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/AlienClubrider/slack-session-mcp/internal/creds"
	"github.com/AlienClubrider/slack-session-mcp/internal/mcp"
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
	resolver := creds.NewResolver()
	resolver.Logf = logger.Printf

	source := func(ctx context.Context) (slacktools.Credentials, error) {
		c, err := resolver.Resolve(ctx)
		if err != nil {
			return slacktools.Credentials{}, err
		}
		return slacktools.Credentials{Token: c.Token, Cookie: c.Cookie, Source: c.Source}, nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &mcp.Server{Name: "slack-session-mcp", Version: version, Runner: slacktools.New(source, os.Getenv("SLACK_API_URL"))}
	if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil {
		logger.Printf("slack-session-mcp: %v", err)
		os.Exit(1)
	}
}
