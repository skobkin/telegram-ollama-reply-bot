package migrations

import (
	"context"
	"database/sql"
	"log/slog"
	"testing"

	_ "modernc.org/sqlite"
)

func TestEnvFromEnvironNormalizesNames(t *testing.T) {
	env := EnvFromEnviron([]string{
		"llm__tool_loop_max_iterations=8",
		"BOT__PROCESSING_TIMEOUT=45s",
		"BOT__PROCESSING_TIMEOUT=  ",
		"SEARCH__BACKEND=",
		"PATH=/usr/bin",
		"NOEQUALS",
		"CONTENT__FETCH__USER_AGENT=Agent=1",
	})

	cases := map[string]string{
		"LLM__TOOL_LOOP_MAX_ITERATIONS": "8",
		"llm__tool_loop_max_iterations": "8",
		"BOT__PROCESSING_TIMEOUT":       "45s",
		"CONTENT__FETCH__USER_AGENT":    "Agent=1",
		"PATH":                          "/usr/bin",
	}
	for name, want := range cases {
		got, ok := env.Lookup(name)
		if !ok || got != want {
			t.Fatalf("%s: want %q, got %q (ok=%v)", name, want, got, ok)
		}
	}
	for _, name := range []string{"SEARCH__BACKEND", "NOEQUALS", "MISSING"} {
		if value, ok := env.Lookup(name); ok {
			t.Fatalf("%s: expected unset, got %q", name, value)
		}
	}
}

func TestApplyMigrationPassesEnvToEnvSteps(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:env-step?mode=memory&cache=shared")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var seen string
	step := migrationStep{
		version: 1,
		name:    "env_probe",
		applyEnv: func(_ context.Context, _ *sql.Tx, _ *slog.Logger, env Env) error {
			seen, _ = env.Lookup("LOG__LEVEL")

			return nil
		},
	}
	if err := applyMigrationWithEnv(ctx, db, step, nil, Env{"LOG__LEVEL": "debug"}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if seen != "debug" {
		t.Fatalf("env step saw %q", seen)
	}
}

func TestApplyAcceptsAnEnvironmentOption(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:env-option?mode=memory&cache=shared")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := Apply(ctx, db, nil, WithEnv(Env{"LOG__LEVEL": "debug"})); err != nil {
		t.Fatalf("apply: %v", err)
	}
}
