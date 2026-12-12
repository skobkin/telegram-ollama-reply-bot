package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/historyd"
)

type recorder struct {
	calls []string
}

func (r *recorder) command(name string, err error) func(context.Context) error {
	return func(context.Context) error {
		r.calls = append(r.calls, name)

		return err
	}
}

// argsCommand records its arguments next to its name.
func (r *recorder) argsCommand(name string, err error) command {
	return func(_ context.Context, args []string) error {
		r.calls = append(r.calls, name+" "+strings.Join(args, ","))

		return err
	}
}

func testCommands(r *recorder, botErr error) map[string]command {
	return map[string]command{
		"bot":      noArgs("bot", r.command("bot", botErr)),
		"historyd": noArgs("historyd", r.command("historyd", nil)),
	}
}

func TestDispatchNoArgsPrintsUsageAndExitsTwo(t *testing.T) {
	r := &recorder{}
	var stderr bytes.Buffer

	code := dispatch(context.Background(), nil, testCommands(r, nil), &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	out := stderr.String()
	for _, name := range []string{"bot", "historyd"} {
		if !strings.Contains(out, name) {
			t.Errorf("usage %q does not name %q", out, name)
		}
	}
	if strings.Index(out, "bot") > strings.Index(out, "historyd") {
		t.Errorf("commands are not listed sorted: %q", out)
	}
	if len(r.calls) != 0 {
		t.Errorf("commands ran: %v", r.calls)
	}
}

func TestDispatchUsageListsOnlyRegisteredCommands(t *testing.T) {
	var stderr bytes.Buffer
	commands := map[string]command{
		"bot": noArgs("bot", func(context.Context) error { return nil }),
	}

	if code := dispatch(context.Background(), nil, commands, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if strings.Contains(stderr.String(), "historyd") {
		t.Errorf("usage names an unregistered command: %q", stderr.String())
	}
}

func TestDispatchUnknownSubcommand(t *testing.T) {
	r := &recorder{}
	var stderr bytes.Buffer

	code := dispatch(context.Background(), []string{"frobnicate"}, testCommands(r, nil), &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	out := stderr.String()
	if !strings.Contains(out, "frobnicate") {
		t.Errorf("stderr %q does not echo the unknown name", out)
	}
	if !strings.Contains(out, "historyd") {
		t.Errorf("stderr %q does not list the commands", out)
	}
	if len(r.calls) != 0 {
		t.Errorf("commands ran: %v", r.calls)
	}
}

func TestDispatchRunsOnlySelectedCommand(t *testing.T) {
	r := &recorder{}
	var stderr bytes.Buffer

	code := dispatch(context.Background(), []string{"bot"}, testCommands(r, nil), &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if len(r.calls) != 1 || r.calls[0] != "bot" {
		t.Errorf("calls = %v, want [bot]", r.calls)
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %q", stderr.String())
	}
}

func TestDispatchRunsHistorydOnly(t *testing.T) {
	r := &recorder{}
	var stderr bytes.Buffer

	if code := dispatch(context.Background(), []string{"historyd"}, testCommands(r, nil), &stderr); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if len(r.calls) != 1 || r.calls[0] != "historyd" {
		t.Errorf("calls = %v, want [historyd]", r.calls)
	}
}

func TestDispatchCommandErrorExitsOne(t *testing.T) {
	r := &recorder{}
	var stderr bytes.Buffer

	code := dispatch(context.Background(), []string{"bot"}, testCommands(r, errors.New("boom")), &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if got, want := stderr.String(), "startup failed: boom\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestDispatchExtraArgsExitTwo(t *testing.T) {
	r := &recorder{}
	var stderr bytes.Buffer

	code := dispatch(context.Background(), []string{"bot", "extra"}, testCommands(r, nil), &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "extra") {
		t.Errorf("stderr %q does not mention the extra argument", stderr.String())
	}
	if len(r.calls) != 0 {
		t.Errorf("commands ran: %v", r.calls)
	}
}

func TestDispatchHelpPrintsUsageToStdoutAndExitsZero(t *testing.T) {
	for _, flag := range []string{"-h", "-help", "--help", "help"} {
		t.Run(flag, func(t *testing.T) {
			r := &recorder{}
			var stderr bytes.Buffer
			var stdout bytes.Buffer

			code := dispatchTo(context.Background(), []string{flag}, testCommands(r, nil), &stdout, &stderr)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0", code)
			}
			if !strings.Contains(stdout.String(), "historyd") || !strings.Contains(stdout.String(), "bot") {
				t.Errorf("stdout %q does not list the commands", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("unexpected stderr: %q", stderr.String())
			}
			if len(r.calls) != 0 {
				t.Errorf("commands ran: %v", r.calls)
			}
		})
	}
}

func TestDispatchPassesArgumentsToCommandsThatTakeThem(t *testing.T) {
	r := &recorder{}
	var stderr bytes.Buffer
	commands := map[string]command{"health": r.argsCommand("health", nil)}

	code := dispatch(context.Background(), []string{"health", "bot"}, commands, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if len(r.calls) != 1 || r.calls[0] != "health bot" {
		t.Errorf("calls = %v, want [health bot]", r.calls)
	}
}

func TestDispatchUsageErrorFromCommandExitsTwo(t *testing.T) {
	var stderr bytes.Buffer
	commands := map[string]command{
		"health": func(context.Context, []string) error { return usageFailure("health needs one argument") },
	}

	code := dispatch(context.Background(), []string{"health"}, commands, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if out := stderr.String(); !strings.Contains(out, "health needs one argument") || !strings.Contains(out, "usage:") {
		t.Errorf("stderr %q lacks the message or the usage", out)
	}
	if strings.Contains(stderr.String(), "startup failed") {
		t.Errorf("stderr %q reports a startup failure", stderr.String())
	}
}

func TestDispatchReportedErrorExitsOneWithoutStartupFailed(t *testing.T) {
	var stderr bytes.Buffer
	commands := map[string]command{
		"health": func(context.Context, []string) error { return errReported },
	}

	code := dispatch(context.Background(), []string{"health", "bot"}, commands, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %q", stderr.String())
	}
}

func TestHealthCommandArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"foo"}, {"bot", "extra"}, {"historyd", "extra"}} {
		var stdout, stderr bytes.Buffer
		err := healthCommand(&stdout, &stderr)(context.Background(), args)

		var usage usageFailure
		if !errors.As(err, &usage) {
			t.Errorf("args %q: err = %v, want a usage failure", args, err)
		}
		if stdout.Len() != 0 {
			t.Errorf("args %q: unexpected stdout %q", args, stdout.String())
		}
	}
}

func TestHealthCommandThroughDispatcher(t *testing.T) {
	// No listener configured: the state is printed, exit code 1, and the
	// startup-failure wording stays out of it.
	t.Setenv("HTTP__LISTEN_ADDR", "")
	var stdout, stderr bytes.Buffer
	commands := map[string]command{"health": healthCommand(&stdout, &stderr)}

	code := dispatchTo(context.Background(), []string{"health", "bot"}, commands, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout.String() != "no listener configured\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	if strings.Contains(stderr.String(), "startup failed") {
		t.Errorf("stderr %q reports a startup failure", stderr.String())
	}

	for _, args := range [][]string{{"health"}, {"health", "foo"}, {"health", "bot", "extra"}} {
		stderr.Reset()
		if code := dispatch(context.Background(), args, commands, &stderr); code != 2 {
			t.Errorf("%q: exit code = %d, want 2", args, code)
		}
	}
}

func TestHealthCommandBadConfigurationIsReportedNotStartupFailure(t *testing.T) {
	t.Setenv("HTTP__LISTEN_ADDR", "8080")
	var stdout, stderr bytes.Buffer
	commands := map[string]command{"health": healthCommand(&stdout, &stderr)}

	code := dispatchTo(context.Background(), []string{"health", "bot"}, commands, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "HTTP__LISTEN_ADDR") || strings.Contains(stderr.String(), "startup failed") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestUsageShowsTheArgumentOfHealth(t *testing.T) {
	var stderr bytes.Buffer
	commands := map[string]command{
		"bot":    noArgs("bot", func(context.Context) error { return nil }),
		"health": healthCommand(&bytes.Buffer{}, &bytes.Buffer{}),
	}

	dispatch(context.Background(), nil, commands, &stderr)

	out := stderr.String()
	if !strings.Contains(out, "\n  health bot\n  health historyd\n") || !strings.Contains(out, "\n  bot\n") {
		t.Errorf("usage %q does not show both health targets and plain `bot`", out)
	}
}

func TestCommandsRegistersBotHealthAndHistoryd(t *testing.T) {
	registered := commands(&bytes.Buffer{}, &bytes.Buffer{})
	got := make([]string, 0, len(registered))
	for name, command := range registered {
		if command == nil {
			t.Errorf("command %q is nil", name)
		}
		got = append(got, name)
	}
	slices.Sort(got)
	if want := []string{"bot", "health", "historyd"}; !slices.Equal(got, want) {
		t.Errorf("commands = %v, want %v", got, want)
	}

	var stdout bytes.Buffer
	if code := dispatchTo(context.Background(), []string{"help"}, registered, &stdout, &bytes.Buffer{}); code != 0 {
		t.Fatalf("help exit code = %d, want 0", code)
	}
	if want := "usage: app <command>\n\ncommands:\n  bot\n  health bot\n  health historyd\n  historyd\n"; stdout.String() != want {
		t.Errorf("usage = %q, want %q", stdout.String(), want)
	}
}

func TestHealthCommandHistorydTarget(t *testing.T) {
	orig := checkHistorydHealth
	t.Cleanup(func() { checkHistorydHealth = orig })

	tests := []struct {
		name       string
		result     error
		wantCode   int
		wantStderr string
	}{
		{"healthy", nil, 0, ""},
		{"unhealthy", fmt.Errorf("%w: unreachable", historyd.ErrUnhealthy), 1, ""},
		{"failed", errors.New("load config: config: HISTORYD__AUTH_TOKEN is required"), 1, "health check failed: load config: config: HISTORYD__AUTH_TOKEN is required\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			checkHistorydHealth = func(_ context.Context, stdout io.Writer) error {
				calls++
				_, _ = fmt.Fprintln(stdout, "state")

				return tc.result
			}
			var stdout, stderr bytes.Buffer
			commands := map[string]command{"health": healthCommand(&stdout, &stderr)}

			code := dispatchTo(context.Background(), []string{"health", "historyd"}, commands, &stdout, &stderr)

			if calls != 1 {
				t.Fatalf("daemon check called %d times, want 1", calls)
			}
			if code != tc.wantCode {
				t.Errorf("exit code = %d, want %d", code, tc.wantCode)
			}
			if stdout.String() != "state\n" {
				t.Errorf("stdout = %q", stdout.String())
			}
			if stderr.String() != tc.wantStderr {
				t.Errorf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}
