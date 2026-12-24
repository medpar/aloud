// Command aloud is the server, the command line and the MCP bridge in one
// binary.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	_ "time/tzdata" // the container image has no timezone files

	"github.com/medpar/aloud/internal/api"
	_ "github.com/medpar/aloud/internal/social/all"
)

// version is set when building a release.
var version = "dev"

const usage = `Aloud publishes to your social media accounts.

Server
  aloud serve                      Start the server
  aloud demo                       Try it with sample data and simulated networks
  aloud backup FILE                Copy the database while it runs (- prints it)
  aloud openapi                    Print the description of the API
  aloud password EMAIL             Set a new password for someone locked out

Use it from a terminal or an agent
  aloud login [URL] [KEY]          Save the address and an API key
  aloud accounts                   Where you can post
  aloud post "TEXT" --to x         Write a post. Add --at to schedule it
  aloud posts                      What is scheduled and what went out
  aloud upload FILE...             Add files to the library
  aloud inbox                      Comments and messages
  aloud reply ID "TEXT"            Answer one
  aloud stats                      How things are going
  aloud do NAME key=value...       Run any operation. aloud ops lists them
  aloud ops [WORDS]                Find an operation
  aloud mcp                        MCP server on standard input and output
  aloud skill                      Install the skill for Claude Code and Codex

Add --json to get the raw answer, and --help after a command for its options.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		if !errors.Is(err, errShown) {
			fmt.Fprintln(os.Stderr, "aloud: "+err.Error())
		}
		os.Exit(1)
	}
}

// errShown means the message is already on screen.
var errShown = errors.New("")

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	name, rest := args[0], args[1:]
	switch name {
	case "serve":
		return serve(ctx)
	case "demo":
		return tryDemo(ctx)
	case "health":
		return health(ctx)
	case "backup":
		return backup(ctx, rest)
	case "password":
		return password(ctx, rest)
	case "openapi":
		b, err := api.Describe("http://localhost:4180", version)
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	case "version", "--version", "-v":
		fmt.Println("aloud " + version)
		return nil
	case "help", "--help", "-h":
		fmt.Print(usage)
		return nil
	}
	for _, c := range commands {
		if c.name == name {
			return c.start(ctx, rest)
		}
	}
	return fmt.Errorf("there is no command %q. Run aloud help to see them all", name)
}
