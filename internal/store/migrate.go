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
	names := []string{"001_settings.sql", "002_business.sql"}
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
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version, tables, ledger int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='schema_migrations'").Scan(&ledger); err != nil {
		return err
	}
	if version < 0 || version > schema.Current().Max || ledger == 0 && (version != 0 || tables != 0) {
		return ErrSchema
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
version INTEGER PRIMARY KEY CHECK(version > 0), checksum TEXT NOT NULL,
applied_at TEXT NOT NULL) STRICT`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT version, checksum FROM schema_migrations ORDER BY version")
	if err != nil {
		return err
	}
	applied := 0
	for rows.Next() {
		var number int
		var checksum string
		if err := rows.Scan(&number, &checksum); err != nil {
			rows.Close()
			return err
		}
		if applied >= len(steps) || number != applied+1 || number != steps[applied].version || checksum != steps[applied].checksum {
			rows.Close()
			return ErrSchema
		}
		applied++
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	if applied != version {
		return ErrSchema
	}
	for index, step := range steps {
		if step.version != index+1 {
			return ErrSchema
		}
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
