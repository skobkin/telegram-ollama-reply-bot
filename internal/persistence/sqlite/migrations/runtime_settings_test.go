package migrations

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

// v18Columns are the global columns v18 adds, in a stable order for reads.
var v18Columns = []string{
	"tool_loop_max_iterations", "sticker_proactive_cooldown_ms", "processing_timeout_ms",
	"history_window", "history_summary_threshold", "decision_history_limit", "decision_timeout_ms",
	"decision_input_budget_bytes", "auto_summary_min_text_length", "auto_summary_url_cooldown_ms",
	"auto_summary_max_links", "image_recognition_enabled", "image_recognizer", "image_generation_cooldown_ms",
	"image_generation_timeout_ms", "image_generation_max_concurrent", "search_providers", "content_extractors",
	"fetch_timeout_ms", "fetch_max_body_bytes", "fetch_max_redirects", "fetch_user_agent", "log_level",
}

func v18Defaults() map[string]string {
	return map[string]string{
		"tool_loop_max_iterations":        "6",
		"sticker_proactive_cooldown_ms":   "30000",
		"processing_timeout_ms":           "30000",
		"history_window":                  "15",
		"history_summary_threshold":       "5",
		"decision_history_limit":          "10",
		"decision_timeout_ms":             "60000",
		"decision_input_budget_bytes":     "98304",
		"auto_summary_min_text_length":    "2000",
		"auto_summary_url_cooldown_ms":    "43200000",
		"auto_summary_max_links":          "3",
		"image_recognition_enabled":       "1",
		"image_recognizer":                "openai_compat",
		"image_generation_cooldown_ms":    "60000",
		"image_generation_timeout_ms":     "60000",
		"image_generation_max_concurrent": "2",
		"search_providers":                "",
		"content_extractors":              "readability,trafilatura,domdistiller",
		"fetch_timeout_ms":                "10000",
		"fetch_max_body_bytes":            "2097152",
		"fetch_max_redirects":             "5",
		"fetch_user_agent":                "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0",
		"log_level":                       "info",
	}
}

// legacyV17Database builds a file-backed database with exactly the pre-v18
// schema; seed runs before v18 against that schema.
func legacyV17Database(t *testing.T, seed string, args ...any) *sql.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	for _, migration := range schemaMigrations[:17] {
		if err := applyMigration(ctx, db, migration); err != nil {
			t.Fatalf("apply migration %s: %v", migration.name, err)
		}
	}
	if seed != "" {
		if _, err := db.ExecContext(ctx, seed, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO chat_settings(chat_id, updated_at, updated_by) VALUES(-100123, CURRENT_TIMESTAMP, 42)`); err != nil {
		t.Fatalf("seed chat settings: %v", err)
	}

	return db
}

func migrateV18(t *testing.T, db *sql.DB, env Env) string {
	t.Helper()

	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if err := Apply(context.Background(), db, log, WithEnv(env)); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	return logs.String()
}

func readV18Columns(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()

	values := make([]sql.NullString, len(v18Columns))
	targets := make([]any, len(values))
	for i := range values {
		targets[i] = &values[i]
	}
	query := `SELECT ` + strings.Join(v18Columns, ", ") + ` FROM global_settings WHERE id = 1`
	if err := db.QueryRowContext(context.Background(), query).Scan(targets...); err != nil {
		t.Fatalf("read v18 columns: %v", err)
	}
	result := make(map[string]string, len(values))
	for i, column := range v18Columns {
		result[column] = values[i].String
	}

	return result
}

func readModels(t *testing.T, db *sql.DB) (chat, summarize, image string) {
	t.Helper()

	err := db.QueryRowContext(context.Background(),
		`SELECT chat_model, summarize_model, image_recognition_model FROM global_settings WHERE id = 1`,
	).Scan(&chat, &summarize, &image)
	if err != nil {
		t.Fatalf("read models: %v", err)
	}

	return chat, summarize, image
}

func TestV18SeedsDefaultsWithoutEnvironment(t *testing.T) {
	db := legacyV17Database(t, "")
	migrateV18(t, db, Env{})

	got := readV18Columns(t, db)
	for column, want := range v18Defaults() {
		if got[column] != want {
			t.Fatalf("%s = %q, want %q", column, got[column], want)
		}
	}

	var chatOverride sql.NullInt64
	if err := db.QueryRowContext(context.Background(), `SELECT image_recognition_enabled FROM chat_settings WHERE chat_id = -100123`).Scan(&chatOverride); err != nil {
		t.Fatalf("read chat override: %v", err)
	}
	if chatOverride.Valid {
		t.Fatalf("existing chats must inherit image recognition, got %v", chatOverride.Int64)
	}

	var version int
	if err := db.QueryRowContext(context.Background(), `PRAGMA user_version`).Scan(&version); err != nil || version != targetSchemaVersion {
		t.Fatalf("schema version %d (%v), want %d", version, err, targetSchemaVersion)
	}
}

func TestV18SeedsFromRetiredEnvironment(t *testing.T) {
	db := legacyV17Database(t, "")
	logs := migrateV18(t, db, EnvFromEnviron([]string{
		"LLM__TOOL_LOOP_MAX_ITERATIONS=8",
		"BOT__PROCESSING_TIMEOUT=45s",
		"BOT__UNCOMPRESSED_HISTORY_LIMIT=20",
		"BOT__HISTORY_SUMMARY_THRESHOLD=3",
		"SYSTEMONE__TIMEOUT=2m",
		"SYSTEMONE__INPUT_BUDGET_BYTES=65536",
		"BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH=1500",
		"BOT__AUTO_SUMMARY__URL_COOLDOWN=30m",
		"BOT__AUTO_SUMMARY__MAX_LINKS_PER_MESSAGE=2",
		"LLM__IMAGE_RECOGNITION_ENABLED=false",
		"LLM__IMAGE_RECOGNITION__RECOGNIZER=minimax_vlm",
		"IMAGE_GENERATION__CHAT_COOLDOWN=0s",
		"IMAGE_GENERATION__TIMEOUT=90s",
		"IMAGE_GENERATION__MAX_CONCURRENT=4",
		"SEARCH__BACKEND=chain",
		"SEARCH__CHAIN= kagi , tavily ",
		"CONTENT__EXTRACT__BACKENDS=trafilatura,readability",
		"CONTENT__FETCH__TIMEOUT=20s",
		"CONTENT__FETCH__MAX_BODY_BYTES=1048576",
		"CONTENT__FETCH__MAX_REDIRECTS=3",
		"CONTENT__FETCH__USER_AGENT=TestAgent/1.0 (+https://example.org)",
		"LOG__LEVEL=WARNING",
	}))

	want := map[string]string{
		"tool_loop_max_iterations":        "8",
		"processing_timeout_ms":           "45000",
		"history_window":                  "20",
		"history_summary_threshold":       "3",
		"decision_timeout_ms":             "120000",
		"decision_input_budget_bytes":     "65536",
		"auto_summary_min_text_length":    "1500",
		"auto_summary_url_cooldown_ms":    "1800000",
		"auto_summary_max_links":          "2",
		"image_recognition_enabled":       "0",
		"image_recognizer":                "minimax_vlm",
		"image_generation_cooldown_ms":    "0",
		"image_generation_timeout_ms":     "90000",
		"image_generation_max_concurrent": "4",
		"search_providers":                "kagi,tavily",
		"content_extractors":              "trafilatura,readability",
		"fetch_timeout_ms":                "20000",
		"fetch_max_body_bytes":            "1048576",
		"fetch_max_redirects":             "3",
		"fetch_user_agent":                "TestAgent/1.0 (+https://example.org)",
		"log_level":                       "warn",
		// Not in the environment: defaults.
		"sticker_proactive_cooldown_ms": "30000",
		"decision_history_limit":        "10",
	}
	got := readV18Columns(t, db)
	for column, value := range want {
		if got[column] != value {
			t.Fatalf("%s = %q, want %q", column, got[column], value)
		}
	}
	for _, name := range []string{"LLM__TOOL_LOOP_MAX_ITERATIONS", "SEARCH__CHAIN", "LOG__LEVEL"} {
		if !strings.Contains(logs, name) {
			t.Fatalf("migration log should name %s, got:\n%s", name, logs)
		}
	}
	if strings.Contains(logs, "TestAgent") {
		t.Fatalf("migration log must not contain values, got:\n%s", logs)
	}
}

func TestV18HistoryAliasesWin(t *testing.T) {
	db := legacyV17Database(t, "")
	migrateV18(t, db, EnvFromEnviron([]string{
		"BOT__UNCOMPRESSED_HISTORY_LIMIT=20",
		"LLM__UNCOMPRESSED_HISTORY_LIMIT=25",
		"BOT__HISTORY_SUMMARY_THRESHOLD=3",
		"LLM__HISTORY_SUMMARY_THRESHOLD=4",
	}))

	got := readV18Columns(t, db)
	if got["history_window"] != "25" || got["history_summary_threshold"] != "4" {
		t.Fatalf("aliases must win: window %q threshold %q", got["history_window"], got["history_summary_threshold"])
	}
}

func TestV18RepairsBadValues(t *testing.T) {
	cases := []struct {
		env    string
		column string
		want   string
	}{
		{"BOT__PROCESSING_TIMEOUT=soon", "processing_timeout_ms", "30000"},
		{"BOT__PROCESSING_TIMEOUT=0", "processing_timeout_ms", "900000"},
		{"BOT__PROCESSING_TIMEOUT=0s", "processing_timeout_ms", "900000"},
		{"BOT__PROCESSING_TIMEOUT=-5s", "processing_timeout_ms", "30000"},
		{"BOT__PROCESSING_TIMEOUT=2s", "processing_timeout_ms", "10000"},
		{"BOT__PROCESSING_TIMEOUT=1h", "processing_timeout_ms", "900000"},
		{"LLM__TOOL_LOOP_MAX_ITERATIONS=0", "tool_loop_max_iterations", "6"},
		{"LLM__TOOL_LOOP_MAX_ITERATIONS=-3", "tool_loop_max_iterations", "6"},
		{"LLM__TOOL_LOOP_MAX_ITERATIONS=50", "tool_loop_max_iterations", "20"},
		{"LLM__TOOL_LOOP_MAX_ITERATIONS=many", "tool_loop_max_iterations", "6"},
		{"BOT__UNCOMPRESSED_HISTORY_LIMIT=0", "history_window", "0"},
		{"BOT__UNCOMPRESSED_HISTORY_LIMIT=-1", "history_window", "15"},
		{"IMAGE_GENERATION__CHAT_COOLDOWN=-1s", "image_generation_cooldown_ms", "60000"},
		{"IMAGE_GENERATION__MAX_CONCURRENT=0", "image_generation_max_concurrent", "1"},
		{"SYSTEMONE__INPUT_BUDGET_BYTES=1024", "decision_input_budget_bytes", "8192"},
		{"CONTENT__FETCH__MAX_BODY_BYTES=2MiB", "fetch_max_body_bytes", "2097152"},
		{"LLM__IMAGE_RECOGNITION_ENABLED=maybe", "image_recognition_enabled", "1"},
		{"LLM__IMAGE_RECOGNITION__RECOGNIZER=gpt", "image_recognizer", "openai_compat"},
		{"LLM__IMAGE_RECOGNITION__RECOGNIZER=MiniMax_VLM", "image_recognizer", "minimax_vlm"},
		{"CONTENT__EXTRACT__BACKENDS=readability,magic", "content_extractors", "readability,trafilatura,domdistiller"},
		{"CONTENT__EXTRACT__BACKENDS=domdistiller,domdistiller", "content_extractors", "domdistiller"},
		{"CONTENT__FETCH__USER_AGENT=bad\x01agent", "fetch_user_agent", v18Defaults()["fetch_user_agent"]},
		{"LOG__LEVEL=verbose", "log_level", "info"},
		{"LOG__LEVEL=Debug", "log_level", "debug"},
	}
	for _, c := range cases {
		t.Run(c.env, func(t *testing.T) {
			db := legacyV17Database(t, "")
			logs := migrateV18(t, db, EnvFromEnviron([]string{c.env}))
			if got := readV18Columns(t, db)[c.column]; got != c.want {
				t.Fatalf("%s = %q, want %q", c.column, got, c.want)
			}
			name, value, _ := strings.Cut(c.env, "=")
			if !strings.Contains(logs, name) {
				t.Fatalf("log should name %s:\n%s", name, logs)
			}
			if len(value) > 3 && strings.Contains(logs, value) {
				t.Fatalf("log must not contain the value %q:\n%s", value, logs)
			}
		})
	}
}

func TestV18MapsSearchBackends(t *testing.T) {
	// warn names the variable a WARN must mention, "" when none is expected.
	cases := []struct {
		env  []string
		want string
		warn string
	}{
		{[]string{"SEARCH__BACKEND=none"}, "", ""},
		{[]string{"SEARCH__BACKEND=tavily"}, "tavily", ""},
		{[]string{"SEARCH__BACKEND=Kagi"}, "kagi", ""},
		{[]string{"SEARCH__BACKEND=chain", "SEARCH__CHAIN=tavily,kagi"}, "tavily,kagi", ""},
		{[]string{"SEARCH__BACKEND=chain", "SEARCH__CHAIN=bing,kagi,kagi"}, "kagi", "SEARCH__CHAIN"},
		{[]string{"SEARCH__BACKEND=chain"}, "", "SEARCH__BACKEND"},
		{[]string{"SEARCH__BACKEND=chain", "SEARCH__CHAIN=bing"}, "", "SEARCH__CHAIN"},
		{[]string{"SEARCH__BACKEND=google"}, "", "SEARCH__BACKEND"},
		{[]string{"SEARCH__CHAIN=kagi"}, "", ""},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.env, "|"), func(t *testing.T) {
			db := legacyV17Database(t, "")
			logs := migrateV18(t, db, EnvFromEnviron(c.env))
			if got := readV18Columns(t, db)["search_providers"]; got != c.want {
				t.Fatalf("search_providers = %q, want %q", got, c.want)
			}
			warned := strings.Contains(logs, "level=WARN")
			if c.warn == "" && warned {
				t.Fatalf("unexpected warning:\n%s", logs)
			}
			if c.warn != "" && (!warned || !strings.Contains(logs, "variable="+c.warn)) {
				t.Fatalf("want a warning naming %s, got:\n%s", c.warn, logs)
			}
		})
	}
}

func TestV18KeepsEffectiveModels(t *testing.T) {
	cases := []struct {
		name          string
		seed          string
		args          []any
		env           []string
		chat, sum, im string
	}{
		{name: "no models anywhere", env: nil},
		{
			name: "chat route only",
			env:  []string{"LLM__FEATURES__CHAT__MODEL=A"},
			chat: "A",
		},
		{
			name: "feature routes differ",
			env:  []string{"LLM__FEATURES__CHAT__MODEL=A", "LLM__FEATURES__SUMMARIZE__MODEL=B", "LLM__FEATURES__IMAGE_RECOGNITION__MODEL=C"},
			chat: "A", sum: "B", im: "C",
		},
		{
			name: "feature route equal to chat",
			env:  []string{"LLM__FEATURES__CHAT__MODEL=A", "LLM__FEATURES__SUMMARIZE__MODEL=A"},
			chat: "A",
		},
		{
			name: "stored chat model keeps summarize on the old chat route",
			seed: `UPDATE global_settings SET chat_model = ? WHERE id = 1`, args: []any{"X"},
			env:  []string{"LLM__FEATURES__CHAT__MODEL=A"},
			chat: "X", sum: "A", im: "A",
		},
		{
			name: "stored chat model equal to the route",
			seed: `UPDATE global_settings SET chat_model = ? WHERE id = 1`, args: []any{"A"},
			env:  []string{"LLM__FEATURES__CHAT__MODEL=A"},
			chat: "A",
		},
		{
			name: "stored feature models are kept",
			seed: `UPDATE global_settings SET summarize_model = ?, image_recognition_model = ? WHERE id = 1`, args: []any{"S", "I"},
			env:  []string{"LLM__FEATURES__CHAT__MODEL=A", "LLM__FEATURES__SUMMARIZE__MODEL=B"},
			chat: "A", sum: "S", im: "I",
		},
		{
			name: "stored chat model without routes",
			seed: `UPDATE global_settings SET chat_model = ? WHERE id = 1`, args: []any{"X"},
			chat: "X",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := legacyV17Database(t, c.seed, c.args...)
			migrateV18(t, db, EnvFromEnviron(c.env))
			chat, sum, im := readModels(t, db)
			if chat != c.chat || sum != c.sum || im != c.im {
				t.Fatalf("models = (%q, %q, %q), want (%q, %q, %q)", chat, sum, im, c.chat, c.sum, c.im)
			}
		})
	}
}

func TestV18IsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := legacyV17Database(t, "")
	migrateV18(t, db, Env{})

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := migrateV18MoveRuntimeSettingsToDatabase(ctx, tx, nil, Env{}); err != nil {
		t.Fatalf("re-applying v18 must succeed, got: %v", err)
	}
}
