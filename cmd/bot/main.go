package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"telegram-ollama-reply-bot/internal/app"
	"telegram-ollama-reply-bot/internal/historyd"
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

	return dispatch(ctx, os.Args[1:], commands(os.Stdout, os.Stderr), os.Stderr)
}

// commands returns the registered subcommands. Each one scrubs its own
// secrets from the error it returns, which dispatch prints to stderr.
func commands(stdout, stderr io.Writer) map[string]command {
	return map[string]command{
		"bot":      noArgs("bot", app.Run),
		"health":   healthCommand(stdout, stderr),
		"historyd": noArgs("historyd", historyd.Run),
	}
}

// command is one subcommand: it receives the arguments after its name.
type command func(ctx context.Context, args []string) error

// usageFailure is returned by a command that was invoked wrongly: the
// dispatcher prints it with the usage and exits with code 2.
type usageFailure string

func (e usageFailure) Error() string { return string(e) }

// errReported is returned by a command that has already told the operator
// what is wrong: the dispatcher exits with code 1 and prints nothing more.
var errReported = errors.New("failure already reported")

// commandUsageArgs lists, per command, the argument forms shown in the usage,
// one line each; commands without an entry take none.
var commandUsageArgs = map[string][]string{"health": {healthTargetBot, healthTargetHistoryd}}

// checkHistorydHealth is the daemon's health check; tests replace it, as the
// real one hardens the process.
var checkHistorydHealth = historyd.CheckHealth

// The targets of the health command.
const (
	healthTargetBot      = "bot"
	healthTargetHistoryd = "historyd"
)

// noArgs adapts a command that takes no arguments, rejecting any.
func noArgs(name string, run func(context.Context) error) command {
	return func(ctx context.Context, args []string) error {
		if len(args) > 0 {
			return usageFailure(fmt.Sprintf("%s takes no arguments, got %q", name, args))
		}

		return run(ctx)
	}
}

// healthCommand is `app health bot` and `app health historyd`: it prints the
// target's state to stdout and exits 0 only when it is healthy (see
// app.CheckHealth and historyd.CheckHealth). An unhealthy answer is a result,
// not a startup failure, so it never gets that wording.
func healthCommand(stdout, stderr io.Writer) command {
	return func(ctx context.Context, args []string) error {
		var err error
		switch {
		case len(args) == 1 && args[0] == healthTargetBot:
			err = app.CheckHealth(ctx, args[0], stdout)
		case len(args) == 1 && args[0] == healthTargetHistoryd:
			err = checkHistorydHealth(ctx, stdout)
		default:
			return usageFailure(fmt.Sprintf("health takes exactly one argument, bot or historyd, got %q", args))
		}

		switch {
		case err == nil:
			return nil
		case errors.Is(err, app.ErrUnhealthy), errors.Is(err, historyd.ErrUnhealthy):
			// The state is on stdout already.
			return errReported
		default:
			_, _ = fmt.Fprintf(stderr, "health check failed: %v\n", err)

			return errReported
		}
	}
}

// dispatch runs the subcommand named by args[0] and returns the process exit
// code: 0 on success, 1 when the command fails, 2 on a usage error. A help
// request prints the usage to stdout and exits 0.
func dispatch(ctx context.Context, args []string, commands map[string]command, stderr io.Writer) int {
	return dispatchTo(ctx, args, commands, os.Stdout, stderr)
}

func dispatchTo(ctx context.Context, args []string, commands map[string]command, stdout, stderr io.Writer) int {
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

	run, ok := commands[name]
	if !ok {
		usageError(stderr, commands, fmt.Sprintf("unknown subcommand %q", name))

		return exitUsage
	}

	if err := run(ctx, args[1:]); err != nil {
		var usage usageFailure
		switch {
		case errors.Is(err, errReported):
			return exitFailed
		case errors.As(err, &usage):
			usageError(stderr, commands, usage.Error())

			return exitUsage
		}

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

func usageError(w io.Writer, commands map[string]command, msg string) {
	_, _ = fmt.Fprintf(w, "%s: %s\n", programName, msg)
	writeUsage(w, commands)
}

func writeUsage(w io.Writer, commands map[string]command) {
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	slices.Sort(names)
	lines := make([]string, 0, len(names))
	for _, name := range names {
		forms := commandUsageArgs[name]
		if len(forms) == 0 {
			lines = append(lines, name)

			continue
		}
		for _, form := range forms {
			lines = append(lines, name+" "+form)
		}
	}

	_, _ = fmt.Fprintf(w, "usage: %s <command>\n\ncommands:\n  %s\n", programName, strings.Join(lines, "\n  "))
}
