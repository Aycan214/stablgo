package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/lsp"
	"github.com/Aycan214/stablgo/internal/mcp"
)

// runServer speaks to an editor (lsp) or a coding agent (mcp) over standard
// input and output.
func runServer(ctx context.Context, name string, args []string) int {
	fs := flag.NewFlagSet("stablgo "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	lang := fs.String("lang", "", "Language of the messages: en (default) or tr")
	fs.Bool("stdio", true, "Use standard input and output; there is no other way, but editors like to say it")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if name == "lsp" {
				fmt.Print("A language server: findings while you type, locks next to each statement, fixes.\nYour editor starts it. See the README for how to set it up.\n\nFlags:\n")
			} else {
				fmt.Print("An MCP server: coding agents check the migrations they write. It reads the\nproject's SQL files; it never writes one, connects to a database or runs SQL.\n\n  claude mcp add stablgo -- stablgo mcp\n\nFlags:\n")
			}
			fs.SetOutput(os.Stdout)
			fs.PrintDefaults()
			return exitOK
		}
		return fail("%v (see stablgo %s -h)", err, name)
	}
	if fs.NArg() > 0 {
		return fail("stablgo %s takes no arguments, got: %s", name, fs.Arg(0))
	}
	if cfg, err := loadConfig(""); err == nil && cfg != nil && *lang == "" {
		*lang = cfg.values["lang"]
	}
	if *lang != "" {
		if err := i18n.SetLang(*lang); err != nil {
			return fail("--lang: %v", err)
		}
	}
	if isTerminal(os.Stdin) {
		fmt.Fprintf(os.Stderr, "stablgo %s waits for a program to talk to it. See stablgo %s -h; Ctrl+C stops it.\n", name, name)
	}
	debug.SetGCPercent(100)
	run := lsp.Run
	if name == "mcp" {
		run = mcp.Run
	}
	// Reading can't be interrupted, so Ctrl+C has to end the process.
	done := make(chan error, 1)
	go func() { done <- run(ctx, os.Stdin, os.Stdout, &workingProject{}) }()
	select {
	case err := <-done:
		if err != nil {
			return fail("%v", err)
		}
		return exitOK
	case <-ctx.Done():
		return exitInterrupted
	}
}
