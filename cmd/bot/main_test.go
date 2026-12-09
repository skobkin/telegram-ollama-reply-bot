package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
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

func testCommands(r *recorder, botErr error) map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		"bot":      r.command("bot", botErr),
		"historyd": r.command("historyd", nil),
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
	commands := map[string]func(context.Context) error{
		"bot": func(context.Context) error { return nil },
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
