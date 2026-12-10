package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// v18 moves the operational settings that administrators tune out of the
// environment and into global_settings (#139). Each new column is seeded once
// from the retired environment variable when it is set, or from the default
// that variable had. From this version on the bot no longer reads those
// variables.
//
// Every number below is frozen history: it is the environment default of
// config.applyDefaults as of 0.34 (or a new setting's chosen default) and must
// not follow later changes to the runtime defaults in adminconfig. Durations
// are stored in milliseconds, lists comma-separated.
//
// Values are never logged, only variable names: an operator may have pasted a
// secret into the wrong variable.

const (
	// 6 rounds: llm.tool_loop_max_iterations; <= 0 also meant 6 (tooluse).
	v18DefaultToolRounds = 6
	// 30 s: the former hard-coded proactive sticker cooldown (tooluse).
	v18DefaultStickerCooldownMS = 30_000
	// 30 s: bot.processing_timeout. 0 meant "no deadline" and becomes the
	// 15-minute maximum.
	v18DefaultProcessingTimeoutMS = 30_000
	// 15 messages: bot.uncompressed_history_limit.
	v18DefaultHistoryWindow = 15
	// 5 messages: bot.history_summary_threshold.
	v18DefaultSummaryThreshold = 5
	// 10 messages: new setting. Decisions used to see the whole reply window.
	v18DefaultDecisionHistory = 10
	// 60 s: systemone.timeout.
	v18DefaultDecisionTimeoutMS = 60_000
	// 96 KiB: systemone.input_budget_bytes.
	v18DefaultDecisionBudget = 96 << 10
	// 2000 characters: bot.auto_summary.min_text_length.
	v18DefaultMinTextLength = 2000
	// 12 h: bot.auto_summary.url_cooldown.
	v18DefaultURLCooldownMS = 12 * 60 * 60 * 1000
	// 3 links: bot.auto_summary.max_links_per_message.
	v18DefaultMaxLinks = 3
	// On: llm.image_recognition_enabled.
	v18DefaultImageRecognition = 1
	// openai_compat: llm.image_recognition.recognizer.
	v18DefaultRecognizer = "openai_compat"
	// 60 s: image_generation.chat_cooldown (0 disables it).
	v18DefaultGenerationCooldownMS = 60_000
	// 60 s: image_generation.timeout.
	v18DefaultGenerationTimeoutMS = 60_000
	// 2: image_generation.max_concurrent.
	v18DefaultGenerationConcurrency = 2
	// No providers: search.backend defaulted to "none".
	v18DefaultSearchProviders = ""
	// content.extract.backends.
	v18DefaultExtractors = "readability,trafilatura,domdistiller"
	// 10 s: content.fetch.timeout.
	v18DefaultFetchTimeoutMS = 10_000
	// 2 MiB: content.fetch.max_body_bytes.
	v18DefaultFetchMaxBody = 2 << 20
	// 5: content.fetch.max_redirects.
	v18DefaultFetchRedirects = 5
	// config.DefaultContentUserAgent.
	v18DefaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
	// info: log.level.
	v18DefaultLogLevel = "info"
)

// v18Setting is one new global column: its DDL default, the retired variables
// it is seeded from (the first set one wins), and how to read them.
type v18Setting struct {
	column string
	ddl    string
	env    []string
	seed   func(raw string) (value any, problem string)
}

// Problems reported for a retired value. The value itself is never logged.
const (
	v18Invalid = "invalid value, using the default"
	v18Clamped = "value out of range, using the nearest allowed value"
	v18Mapped  = "value replaced by its new equivalent"
)

func v18Int(def, low, high int64) func(string) (any, string) {
	return func(raw string) (any, string) {
		value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || value < 0 {
			return def, v18Invalid
		}

		return v18Clamp(value, low, high)
	}
}

func v18DurationMS(def, low, high int64) func(string) (any, string) {
	return func(raw string) (any, string) {
		value, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil || value < 0 {
			return def, v18Invalid
		}

		return v18Clamp(value.Milliseconds(), low, high)
	}
}

func v18Clamp(value, low, high int64) (any, string) {
	switch {
	case value < low:
		return low, v18Clamped
	case value > high:
		return high, v18Clamped
	default:
		return value, ""
	}
}

func v18Enum(def string, allowed ...string) func(string) (any, string) {
	return func(raw string) (any, string) {
		value := strings.ToLower(strings.TrimSpace(raw))
		for _, candidate := range allowed {
			if value == candidate {
				return value, ""
			}
		}

		return def, v18Invalid
	}
}

func v18Settings() []v18Setting {
	minute := int64(60_000)

	return []v18Setting{
		{
			column: "tool_loop_max_iterations", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultToolRounds),
			env: []string{"LLM__TOOL_LOOP_MAX_ITERATIONS"},
			seed: func(raw string) (any, string) {
				value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
				switch {
				case err != nil || value < 0:
					return int64(v18DefaultToolRounds), v18Invalid
				case value == 0:
					// Zero meant "use the default" in the tool runtime.
					return int64(v18DefaultToolRounds), v18Mapped
				default:
					return v18Clamp(value, 1, 20)
				}
			},
		},
		{
			column: "sticker_proactive_cooldown_ms", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultStickerCooldownMS),
			// There was no variable: the cooldown was a constant.
		},
		{
			column: "processing_timeout_ms", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultProcessingTimeoutMS),
			env: []string{"BOT__PROCESSING_TIMEOUT"},
			seed: func(raw string) (any, string) {
				value, err := time.ParseDuration(strings.TrimSpace(raw))
				switch {
				case err != nil || value < 0:
					return int64(v18DefaultProcessingTimeoutMS), v18Invalid
				case value == 0:
					// "No deadline" is no longer allowed: the longest deadline.
					return 15 * minute, v18Mapped
				default:
					return v18Clamp(value.Milliseconds(), 10_000, 15*minute)
				}
			},
		},
		{
			column: "history_window", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultHistoryWindow),
			// The LLM__ names are the documented aliases and won over BOT__.
			env:  []string{"LLM__UNCOMPRESSED_HISTORY_LIMIT", "BOT__UNCOMPRESSED_HISTORY_LIMIT"},
			seed: v18Int(v18DefaultHistoryWindow, 0, 200),
		},
		{
			column: "history_summary_threshold", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultSummaryThreshold),
			env:  []string{"LLM__HISTORY_SUMMARY_THRESHOLD", "BOT__HISTORY_SUMMARY_THRESHOLD"},
			seed: v18Int(v18DefaultSummaryThreshold, 1, 100),
		},
		{
			column: "decision_history_limit", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultDecisionHistory),
		},
		{
			column: "decision_timeout_ms", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultDecisionTimeoutMS),
			env:  []string{"SYSTEMONE__TIMEOUT"},
			seed: v18DurationMS(v18DefaultDecisionTimeoutMS, 5_000, 5*minute),
		},
		{
			column: "decision_input_budget_bytes", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultDecisionBudget),
			env:  []string{"SYSTEMONE__INPUT_BUDGET_BYTES"},
			seed: v18Int(v18DefaultDecisionBudget, 8<<10, 1<<20),
		},
		{
			column: "auto_summary_min_text_length", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultMinTextLength),
			env:  []string{"BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH"},
			seed: v18Int(v18DefaultMinTextLength, 100, 100_000),
		},
		{
			column: "auto_summary_url_cooldown_ms", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultURLCooldownMS),
			env:  []string{"BOT__AUTO_SUMMARY__URL_COOLDOWN"},
			seed: v18DurationMS(v18DefaultURLCooldownMS, minute, 720*60*minute),
		},
		{
			column: "auto_summary_max_links", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultMaxLinks),
			env:  []string{"BOT__AUTO_SUMMARY__MAX_LINKS_PER_MESSAGE"},
			seed: v18Int(v18DefaultMaxLinks, 1, 10),
		},
		{
			column: "image_recognition_enabled", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultImageRecognition),
			env: []string{"LLM__IMAGE_RECOGNITION_ENABLED"},
			seed: func(raw string) (any, string) {
				value, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(raw)))
				if err != nil {
					return int64(v18DefaultImageRecognition), v18Invalid
				}
				if value {
					return int64(1), ""
				}

				return int64(0), ""
			},
		},
		{
			column: "image_recognizer", ddl: fmt.Sprintf("TEXT NOT NULL DEFAULT '%s'", v18DefaultRecognizer),
			env:  []string{"LLM__IMAGE_RECOGNITION__RECOGNIZER"},
			seed: v18Enum(v18DefaultRecognizer, "openai_compat", "minimax_vlm"),
		},
		{
			column: "image_generation_cooldown_ms", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultGenerationCooldownMS),
			env:  []string{"IMAGE_GENERATION__CHAT_COOLDOWN"},
			seed: v18DurationMS(v18DefaultGenerationCooldownMS, 0, 24*60*minute),
		},
		{
			column: "image_generation_timeout_ms", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultGenerationTimeoutMS),
			env:  []string{"IMAGE_GENERATION__TIMEOUT"},
			seed: v18DurationMS(v18DefaultGenerationTimeoutMS, 10_000, 5*minute),
		},
		{
			column: "image_generation_max_concurrent", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultGenerationConcurrency),
			env:  []string{"IMAGE_GENERATION__MAX_CONCURRENT"},
			seed: v18Int(v18DefaultGenerationConcurrency, 1, 16),
		},
		{
			// Seeded separately from SEARCH__BACKEND and SEARCH__CHAIN.
			column: "search_providers", ddl: fmt.Sprintf("TEXT NOT NULL DEFAULT '%s'", v18DefaultSearchProviders),
		},
		{
			column: "content_extractors", ddl: fmt.Sprintf("TEXT NOT NULL DEFAULT '%s'", v18DefaultExtractors),
			env: []string{"CONTENT__EXTRACT__BACKENDS"},
			seed: func(raw string) (any, string) {
				list, unknown := v18List(raw, "readability", "trafilatura", "domdistiller")
				if unknown || list == "" {
					return v18DefaultExtractors, v18Invalid
				}

				return list, ""
			},
		},
		{
			column: "fetch_timeout_ms", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultFetchTimeoutMS),
			env:  []string{"CONTENT__FETCH__TIMEOUT"},
			seed: v18DurationMS(v18DefaultFetchTimeoutMS, 1_000, 2*minute),
		},
		{
			column: "fetch_max_body_bytes", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultFetchMaxBody),
			env:  []string{"CONTENT__FETCH__MAX_BODY_BYTES"},
			seed: v18Int(v18DefaultFetchMaxBody, 64<<10, 32<<20),
		},
		{
			column: "fetch_max_redirects", ddl: fmt.Sprintf("INTEGER NOT NULL DEFAULT %d", v18DefaultFetchRedirects),
			env:  []string{"CONTENT__FETCH__MAX_REDIRECTS"},
			seed: v18Int(v18DefaultFetchRedirects, 1, 20),
		},
		{
			column: "fetch_user_agent", ddl: fmt.Sprintf("TEXT NOT NULL DEFAULT '%s'", v18DefaultUserAgent),
			env: []string{"CONTENT__FETCH__USER_AGENT"},
			seed: func(raw string) (any, string) {
				value := strings.TrimSpace(raw)
				if value == "" || len(value) > 512 || !v18PrintableASCII(value) {
					return v18DefaultUserAgent, v18Invalid
				}

				return value, ""
			},
		},
		{
			column: "log_level", ddl: fmt.Sprintf("TEXT NOT NULL DEFAULT '%s'", v18DefaultLogLevel),
			env: []string{"LOG__LEVEL"},
			seed: func(raw string) (any, string) {
				value := strings.ToLower(strings.TrimSpace(raw))
				if value == "warning" {
					value = "warn"
				}

				return v18Enum(v18DefaultLogLevel, "debug", "info", "warn", "error")(value)
			},
		},
	}
}

// v18List splits a comma-separated list, keeping the first occurrence of each
// allowed entry. unknown reports an entry outside allowed.
func v18List(raw string, allowed ...string) (list string, unknown bool) {
	var entries []string
	for _, part := range strings.Split(raw, ",") {
		entry := strings.ToLower(strings.TrimSpace(part))
		if entry == "" {
			continue
		}
		known := false
		for _, candidate := range allowed {
			known = known || entry == candidate
		}
		if !known {
			unknown = true

			continue
		}
		duplicate := false
		for _, existing := range entries {
			duplicate = duplicate || existing == entry
		}
		if !duplicate {
			entries = append(entries, entry)
		}
	}

	return strings.Join(entries, ","), unknown
}

func v18PrintableASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] > 0x7e {
			return false
		}
	}

	return true
}

// v18SearchProviders maps SEARCH__BACKEND (and SEARCH__CHAIN for "chain")
// onto the ordered provider list. "none", unset and unknown values mean no
// providers.
func v18SearchProviders(env Env) (providers string, used []string, problems map[string]string) {
	problems = map[string]string{}
	backend, ok := env.Lookup("SEARCH__BACKEND")
	if !ok {
		return v18DefaultSearchProviders, nil, problems
	}
	used = append(used, "SEARCH__BACKEND")

	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "none":
		return "", used, problems
	case "tavily":
		return "tavily", used, problems
	case "kagi":
		return "kagi", used, problems
	case "chain":
		chain, _ := env.Lookup("SEARCH__CHAIN")
		if chain == "" {
			// Only migrated names get a WARN, so report the empty chain on
			// the backend that asked for it.
			problems["SEARCH__BACKEND"] = "chain without SEARCH__CHAIN; web search is off"

			return "", used, problems
		}
		used = append(used, "SEARCH__CHAIN")
		list, unknown := v18List(chain, "tavily", "kagi")
		if unknown || list == "" {
			problems["SEARCH__CHAIN"] = "unknown or no providers listed; known providers are kept"
		}

		return list, used, problems
	default:
		problems["SEARCH__BACKEND"] = v18Invalid

		return "", used, problems
	}
}

// v18Models fills empty global model columns from the retired model routes
// so every feature keeps its effective model. The summarize and image
// recognition routes fell back to the environment chat route; from now on
// they fall back to the stored global chat model, so they are written only
// when the model they used differs from that fallback.
func v18Models(ctx context.Context, tx *sql.Tx, env Env) ([]string, error) {
	var chat, summarize, image string
	if err := tx.QueryRowContext(ctx,
		`SELECT chat_model, summarize_model, image_recognition_model FROM global_settings WHERE id = 1`,
	).Scan(&chat, &summarize, &image); err != nil {
		return nil, fmt.Errorf("read global models: %w", err)
	}

	var used []string
	lookup := func(name string) string {
		value, ok := env.Lookup(name)
		if !ok {
			return ""
		}
		used = append(used, name)

		return strings.TrimSpace(value)
	}
	envChat := lookup("LLM__FEATURES__CHAT__MODEL")
	envSummarize := lookup("LLM__FEATURES__SUMMARIZE__MODEL")
	envImage := lookup("LLM__FEATURES__IMAGE_RECOGNITION__MODEL")

	chatAfter := chat
	if chatAfter == "" {
		chatAfter = envChat
	}
	featureModel := func(stored, route string) string {
		if stored != "" {
			return stored
		}
		today := route
		if today == "" {
			today = envChat
		}
		if today == chatAfter {
			return ""
		}

		return today
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE global_settings SET chat_model = ?, summarize_model = ?, image_recognition_model = ? WHERE id = 1`,
		chatAfter, featureModel(summarize, envSummarize), featureModel(image, envImage),
	); err != nil {
		return nil, fmt.Errorf("seed global models: %w", err)
	}

	return used, nil
}

func migrateV18MoveRuntimeSettingsToDatabase(ctx context.Context, tx *sql.Tx, log *slog.Logger, env Env) error {
	settings := v18Settings()
	for _, setting := range settings {
		if err := v18AddColumn(ctx, tx, log, "global_settings", setting.column, setting.ddl, globalSettingsColumnExists); err != nil {
			return err
		}
	}
	// The chat override of image recognition: NULL inherits the global value.
	if err := v18AddColumn(ctx, tx, log, "chat_settings", "image_recognition_enabled", "INTEGER NULL", chatSettingsColumnExists); err != nil {
		return err
	}

	var (
		assignments []string
		args        []any
		migrated    []string
		problems    = map[string]string{}
	)
	for _, setting := range settings {
		for _, name := range setting.env {
			raw, ok := env.Lookup(name)
			if !ok {
				continue
			}
			value, problem := setting.seed(raw)
			assignments = append(assignments, setting.column+" = ?")
			args = append(args, value)
			migrated = append(migrated, name)
			if problem != "" {
				problems[name] = problem
			}

			break
		}
	}

	providers, used, searchProblems := v18SearchProviders(env)
	if len(used) > 0 {
		assignments = append(assignments, "search_providers = ?")
		args = append(args, providers)
		migrated = append(migrated, used...)
	}
	for name, problem := range searchProblems {
		problems[name] = problem
	}

	if len(assignments) > 0 {
		// Column names come from the fixed table above, never from input;
		// the values are bound parameters.
		query := `UPDATE global_settings SET ` + strings.Join(assignments, ", ") + ` WHERE id = 1` //nolint:gosec // column names come from the fixed v18Settings table
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("seed runtime settings: %w", err)
		}
	}

	models, err := v18Models(ctx, tx, env)
	if err != nil {
		return err
	}
	migrated = append(migrated, models...)

	if log != nil {
		if len(migrated) > 0 {
			log.Info("moved retired environment settings into the database; they are managed in the admin menu now",
				"variables", migrated)
		}
		for _, name := range migrated {
			if problem, ok := problems[name]; ok {
				log.Warn("retired environment setting was adjusted while moving it into the database",
					"variable", name, "problem", problem)
			}
		}
	}

	return nil
}

func v18AddColumn(
	ctx context.Context,
	tx *sql.Tx,
	log *slog.Logger,
	table, column, ddl string,
	exists func(context.Context, *sql.Tx, string) (bool, error),
) error {
	found, err := exists(ctx, tx, column)
	if err != nil {
		return fmt.Errorf("check %s.%s: %w", table, column, err)
	}
	if found {
		if log != nil {
			log.Debug("sqlite migration column already exists", "table", table, "column", column)
		}

		return nil
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, ddl)); err != nil {
		return fmt.Errorf("add %s.%s: %w", table, column, err)
	}

	return nil
}
