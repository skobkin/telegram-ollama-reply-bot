package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"telegram-ollama-reply-bot/internal/app"
)

const (
	exitOK      = 0
	exitFailed  = 1
	exitUsage   = 2
	programName = "app"
)

func main() {
	// os.Exit lives here, above any deferred calls: run() keeps its own
	// defers (signal teardown) on the normal return path.
	os.Exit(run())
}

// run builds the root context and hands it to the selected subcommand,
// returning the process exit code.
func run() int {
	// The container runs the process as PID 1 (exec-form ENTRYPOINT), so
	// `docker stop` delivers SIGTERM to this process. Without a handler
	// the Go runtime's default disposition kills it immediately and the
	// deferred cleanup inside the command (MCP session teardown, persistent
	// store close, Sentry flush) never executes. Listen for SIGTERM and
	// SIGINT and cancel the root context instead; the command threads it
	// through long polling and the scheduler, so cancellation unwinds
	// it and every deferred close runs. Cleanup is bounded, so no
	// second-signal hard exit is needed.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	return dispatch(ctx, os.Args[1:], map[string]func(context.Context) error{
		"bot": app.Run,
	}, os.Stderr)
}

// dispatch runs the subcommand named by args[0] and returns the process exit
// code: 0 on success, 1 when the command fails, 2 on a usage error. A help
// request prints the usage to stdout and exits 0.
func dispatch(ctx context.Context, args []string, commands map[string]func(context.Context) error, stderr io.Writer) int {
	return dispatchTo(ctx, args, commands, os.Stdout, stderr)
}

func dispatchTo(ctx context.Context, args []string, commands map[string]func(context.Context) error, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usageError(stderr, commands, "a subcommand is required")

		return exitUsage
	}

	name := args[0]
	switch name {
	case "-h", "-help", "--help", "help":
		writeUsage(stdout, commands)

		return exitOK
	}

	command, ok := commands[name]
	if !ok {
		usageError(stderr, commands, fmt.Sprintf("unknown subcommand %q", name))

		return exitUsage
	}

	if len(args) > 1 {
		usageError(stderr, commands, fmt.Sprintf("%s takes no arguments, got %q", name, args[1:]))

		return exitUsage
	}

	if err := command(ctx); err != nil {
		// Commands validate config before logging exists, so an early
		// failure would otherwise exit silently: no log output, no stderr,
		// nothing for an operator to act on. The error text comes from
		// config validation and wiring, which name the failing setting —
		// keep that diagnostic visible at bootstrap.
		_, _ = fmt.Fprintf(stderr, "startup failed: %v\n", err)

		return exitFailed
	}

	return exitOK
}

func usageError(w io.Writer, commands map[string]func(context.Context) error, msg string) {
	_, _ = fmt.Fprintf(w, "%s: %s\n", programName, msg)
	writeUsage(w, commands)
}

func writeUsage(w io.Writer, commands map[string]func(context.Context) error) {
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	slices.Sort(names)

	_, _ = fmt.Fprintf(w, "usage: %s <command>\n\ncommands:\n  %s\n", programName, strings.Join(names, "\n  "))
}
