package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"time"

	"fls-go/internal/schema"
)

//go:embed migrations/*.sql
var scripts embed.FS

var ErrSchema = errors.New("database schema is incompatible or migration history has changed")

type migration struct {
	version  int
	sql      string
	checksum string
}

func migrations() []migration {
	names := []string{"001_settings.sql", "002_business.sql", "003_auth.sql", "004_auth_totp.sql", "005_auth_notification.sql", "006_operation_receipts.sql", "007_jobs.sql", "008_operation_confirmations.sql", "009_auth_accounts.sql", "010_video_favorites.sql", "011_onboarding.sql", "012_run_submissions.sql", "013_run_timeout.sql", "014_run_delay.sql", "015_run_retry.sql", "016_run_schedules.sql", "017_collection_membership.sql", "018_file_updates.sql", "019_file_update_bindings.sql", "020_legacy_run_owners.sql", "021_legacy_run_logs.sql", "022_notification_policy.sql", "023_run_notifications.sql", "024_system_notifications.sql", "025_onboarding_notification.sql", "026_telegram_bot.sql", "027_qq_bot.sql", "028_onebot_v11.sql", "029_bot_notification_targets.sql", "030_onboarding_bots.sql", "031_script_creates.sql", "032_script_directories.sql", "033_script_changes.sql", "034_script_imports.sql", "035_script_repo_pulls.sql", "036_log_retention.sql", "037_environment_revisions.sql", "038_bot_llm.sql", "039_notification_proxy.sql", "040_notification_proxy_bindings.sql", "041_webhooks.sql", "042_api_tokens.sql", "043_webdav_backups.sql", "044_history_cleanup.sql", "045_subscriptions.sql", "046_environment_groups.sql", "047_subscription_dependence.sql"}
	names = append(names, "048_environment_identity.sql", "049_webdav_schedule.sql", "050_receipt_retention.sql", "051_environment_accounts.sql", "052_subscription_manifest_installs.sql")
	if schema.Current().Max != len(names) {
		panic("schema compatibility differs from embedded migrations")
	}
	steps := make([]migration, 0, len(names))
	for index, name := range names {
		data, err := scripts.ReadFile("migrations/" + name)
		if err != nil {
			panic(err)
		}
		steps = append(steps, migration{index + 1, string(data), fmt.Sprintf("%x", sha256.Sum256(data))})
	}
	return steps
}

func migrate(ctx context.Context, db *sql.DB, steps []migration) error {
	return migrateWithCheckpoint(ctx, db, steps, nil)
}

func migrateWithCheckpoint(ctx context.Context, db *sql.DB, steps []migration, checkpoint func(*sql.Conn, int) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	applied, err := migrationVersion(ctx, tx, steps)
	if err != nil {
		return err
	}
	if applied == len(steps) {
		return tx.Commit()
	}
	// Back up this same read transaction before writing to the source database.
	if applied > 0 && checkpoint != nil {
		if err := checkpoint(conn, applied); err != nil {
			return fmt.Errorf("prepare migration checkpoint: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
version INTEGER PRIMARY KEY CHECK(version > 0), checksum TEXT NOT NULL,
applied_at TEXT NOT NULL) STRICT`); err != nil {
		return err
	}
	for index, step := range steps {
		if index < applied {
			continue
		}
		if _, err := tx.ExecContext(ctx, step.sql); err != nil {
			return fmt.Errorf("migration %d: %w", step.version, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version, checksum, applied_at) VALUES (?, ?, ?)", step.version, step.checksum, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(steps))); err != nil {
		return err
	}
	return tx.Commit()
}

type migrationReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func migrationVersion(ctx context.Context, reader migrationReader, steps []migration) (int, error) {
	for index, step := range steps {
		if step.version != index+1 {
			return 0, ErrSchema
		}
	}
	var version, tables, ledger int
	if err := reader.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, err
	}
	if err := reader.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
		return 0, err
	}
	if err := reader.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='schema_migrations'").Scan(&ledger); err != nil {
		return 0, err
	}
	if version < 0 || version > len(steps) || ledger == 0 && (version != 0 || tables != 0) {
		return 0, ErrSchema
	}
	if ledger == 0 {
		return 0, nil
	}
	rows, err := reader.QueryContext(ctx, "SELECT version, checksum FROM schema_migrations ORDER BY version")
	if err != nil {
		return 0, err
	}
	applied := 0
	for rows.Next() {
		var number int
		var checksum string
		if err := rows.Scan(&number, &checksum); err != nil {
			rows.Close()
			return 0, err
		}
		if applied >= len(steps) || number != applied+1 || number != steps[applied].version || checksum != steps[applied].checksum {
			rows.Close()
			return 0, ErrSchema
		}
		applied++
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return 0, err
	}
	if applied != version {
		return 0, ErrSchema
	}
	return applied, nil
}
