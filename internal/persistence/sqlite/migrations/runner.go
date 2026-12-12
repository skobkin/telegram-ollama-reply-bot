package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// REBASE(#231): this branch took v18 for the runtime settings and v19 for the
// describe-images-before-deciding switch. The historyd branch's
// add_stale_message_age migration becomes v20 (file, step, target and its
// tests), and its global column joins every site that lists
// describe_images_before_deciding (store_helpers.go, store_operations.go).
// Remove this note after the rebase.
const targetSchemaVersion = 20

// migrationStep is one schema version. Exactly one of apply and applyEnv is
// set; applyEnv also receives the environment snapshot, for steps that move
// retired environment settings into the database.
type migrationStep struct {
	version  int
	name     string
	apply    func(context.Context, *sql.Tx, *slog.Logger) error
	applyEnv func(context.Context, *sql.Tx, *slog.Logger, Env) error
}

var schemaMigrations = []migrationStep{
	{version: 1, name: "bootstrap_admin_config", apply: migrateV1BootstrapAdminConfig},
	{version: 2, name: "add_chat_language_and_gender", apply: migrateV2AddChatLanguageAndGender},
	{version: 3, name: "add_reminders", apply: migrateV3AddReminders},
	{version: 4, name: "make_tools_mandatory_for_chat", apply: migrateV4MakeToolsMandatoryForChat},
	{version: 5, name: "rename_chat_alias_to_character_name", apply: migrateV5RenameChatAliasToCharacterName},
	{version: 6, name: "add_access_policy", apply: migrateV6AddAccessPolicy},
	{version: 7, name: "add_auto_summary_enabled", apply: migrateV7AddAutoSummaryEnabled},
	{version: 8, name: "add_preview_settings", apply: migrateV8AddPreviewSettings},
	{version: 9, name: "add_bot_username_to_chat_prompt", apply: migrateV9AddBotUsernameToChatPrompt},
	{version: 10, name: "refresh_chat_prompt_image_section", apply: migrateV10RefreshChatPromptImageSection},
	{version: 11, name: "remove_tone_and_teasing_prompt_params", apply: migrateV11RemoveToneAndTeasingPromptParams},
	{version: 12, name: "add_model_and_interactivity_settings", apply: migrateV12AddModelAndInteractivitySettings},
	{version: 13, name: "add_statistics_snapshots", apply: migrateV13AddStatisticsSnapshots},
	{version: 14, name: "add_sticker_catalog", apply: migrateV14AddStickerCatalog},
	{version: 15, name: "add_web_search_setting", apply: migrateV15AddWebSearchSetting},
	{version: 16, name: "add_image_generation_settings", apply: migrateV16AddImageGenerationSettings},
	{version: 17, name: "add_url_fetch_policy", apply: migrateV17AddURLFetchPolicy},
	{version: 18, name: "move_runtime_settings_to_database", applyEnv: migrateV18MoveRuntimeSettingsToDatabase},
	{version: 19, name: "add_describe_images_before_deciding", apply: migrateV19AddDescribeImagesBeforeDeciding},
	{version: 20, name: "add_stale_message_age", apply: migrateV20AddStaleMessageAge},
}

func Apply(ctx context.Context, db *sql.DB, log *slog.Logger, opts ...Option) error {
	if log == nil {
		log = slog.Default()
	}
	var settings options
	for _, opt := range opts {
		opt(&settings)
	}
	if settings.env == nil {
		settings.env = Env{}
	}

	version, err := readSchemaVersion(ctx, db)
	if err != nil {
		return err
	}
	log.Debug("loaded sqlite schema version", "current_version", version, "target_version", targetSchemaVersion)

	if version >= targetSchemaVersion {
		log.Debug("sqlite schema already up to date", "current_version", version)

		return nil
	}

	for _, migration := range schemaMigrations {
		if version >= migration.version {
			continue
		}
		migrationLog := log.With("version", migration.version, "name", migration.name)
		migrationLog.Info("applying sqlite migration")
		if err := applyMigrationWithEnv(ctx, db, migration, migrationLog, settings.env); err != nil {
			return fmt.Errorf("apply migration %s (%d): %w", migration.name, migration.version, err)
		}
		migrationLog.Info("sqlite migration applied")
		version = migration.version
	}

	return nil
}

func applyMigrationWithEnv(ctx context.Context, db *sql.DB, migration migrationStep, log *slog.Logger, env Env) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if log != nil {
		log.Debug("started sqlite migration transaction")
	}
	if migration.applyEnv != nil {
		err = migration.applyEnv(ctx, tx, log, env)
	} else {
		err = migration.apply(ctx, tx, log)
	}
	if err != nil {
		return err
	}
	if err := setSchemaVersionTx(ctx, tx, migration.version); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration tx: %w", err)
	}
	if log != nil {
		log.Debug("committed sqlite migration transaction")
	}

	return nil
}

func readSchemaVersion(ctx context.Context, db *sql.DB) (int, error) {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}

	return version, nil
}

func setSchemaVersionTx(ctx context.Context, tx *sql.Tx, version int) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d;`, version)); err != nil {
		return fmt.Errorf("set schema version %d: %w", version, err)
	}

	return nil
}

func applyStatements(ctx context.Context, tx *sql.Tx, migrationName string, statements []string, log *slog.Logger) error {
	for i, stmt := range statements {
		if log != nil {
			log.Debug("executing sqlite migration statement", "migration", migrationName, "statement_index", i+1, "statement_count", len(statements))
		}
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply %s statement: %w", migrationName, err)
		}
	}

	return nil
}
