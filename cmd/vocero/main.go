// Command vocero is the server, the command line and the MCP bridge in one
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

	"github.com/medpar/vocero/internal/api"
	_ "github.com/medpar/vocero/internal/social/all"
)

// version is set when building a release.
var version = "dev"

const usage = `Vocero publishes to your social media accounts.

Server
  vocero serve                      Start the server
  vocero demo                       Try it with sample data and simulated networks
  vocero backup FILE                Copy the database while it runs (- prints it)
  vocero openapi                    Print the description of the API
  vocero password EMAIL             Set a new password for someone locked out

Use it from a terminal or an agent
  vocero login [URL] [KEY]          Save the address and an API key
  vocero accounts                   Where you can post
  vocero post "TEXT" --to x         Write a post. Add --at to schedule it
  vocero posts                      What is scheduled and what went out
  vocero upload FILE...             Add files to the library
  vocero inbox                      Comments and messages
  vocero reply ID "TEXT"            Answer one
  vocero stats                      How things are going
  vocero do NAME key=value...       Run any operation. vocero ops lists them
  vocero ops [WORDS]                Find an operation
  vocero mcp                        MCP server on standard input and output
  vocero skill                      Install the skill for Claude Code and Codex

Add --json to get the raw answer, and --help after a command for its options.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		if !errors.Is(err, errShown) {
			fmt.Fprintln(os.Stderr, "vocero: "+err.Error())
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
		fmt.Println("vocero " + version)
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
	return fmt.Errorf("there is no command %q. Run vocero help to see them all", name)
}
