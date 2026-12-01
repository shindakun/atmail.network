// Command atmaild runs Atmail for many accounts and serves a browser client.
//
// One binary, several subcommands; see docs/0001-go-server-design.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// version is stamped at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "atmaild:", err)
		os.Exit(1)
	}
}

func run() error {
	flag.Usage = usage
	flag.Parse()

	// Ctrl-C cancels the whole tree, so long-running work is interruptible.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	args := flag.Args()
	if len(args) == 0 {
		usage()
		return fmt.Errorf("no command given")
	}

	switch cmd := args[0]; cmd {
	case "version":
		fmt.Println("atmaild", version)
		return nil
	case "serve":
		return serve(ctx, args[1:])
	case "lexicons":
		return lexiconsCmd(ctx, args[1:])
	case "keygen":
		return keygen(args[1:])
	default:
		usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `atmaild: Atmail server for AT Protocol Spaces

Usage:
  atmaild <command> [flags]

Commands:
  keygen   Create the session key and OAuth client key files (atmaild keygen -h)
  lexicons Publish or check the Atmail Lexicons (atmaild lexicons)
  serve    Serve the API and UI, and poll mailboxes (atmaild serve -h)
  version  Print the version and exit
`)
}
