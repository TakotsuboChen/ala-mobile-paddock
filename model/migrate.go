package model

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EmbeddedFS can hold migrations injected from root main or subpackages. Wait:
// In Go, embed paths cannot start with "..", so migrations.go at repo root embeds migrations/
// and registers the fs.FS into model.MigrationsFS before InitDB is called.
var MigrationsFS fs.FS

// SetMigrationsFS sets the embedded SQL migrations filesystem.
func SetMigrationsFS(files fs.FS) {
	MigrationsFS = files
}

var _ embed.FS

type migrationFile struct {
	version int
	name    string
	sql     string
}

// RunMigrations applies embedded *.sql migrations safely on both fresh and pre-existing sqlx DBs.
func RunMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	if MigrationsFS == nil {
		return fmt.Errorf("migrations filesystem not initialized")
	}

	entries, err := fs.ReadDir(MigrationsFS, ".")
	if err != nil {
		return err
	}

	var migrations []migrationFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		prefix, _, ok := strings.Cut(e.Name(), "_")
		if !ok {
			continue
		}
		ver, err := strconv.Atoi(prefix)
		if err != nil {
			return fmt.Errorf("invalid migration prefix %q: %w", e.Name(), err)
		}
		raw, err := fs.ReadFile(MigrationsFS, e.Name())
		if err != nil {
			return err
		}
		migrations = append(migrations, migrationFile{
			version: ver,
			name:    e.Name(),
			sql:     string(raw),
		})
	}
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].version < migrations[j].version
	})

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	// Serialize schema migrations across concurrent restarts/tests.
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(884202601)`); err != nil {
		return err
	}
	defer func() { _, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(884202601)`) }()

	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS paddock_go_migrations (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)
	`); err != nil {
		return err
	}

	// Detect whether legacy sqlx DB is already initialized up through 0013.
	var legacyMax int
	var sqlxReg *string
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public._sqlx_migrations')::text`).Scan(&sqlxReg); err == nil && sqlxReg != nil {
		_ = conn.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM _sqlx_migrations WHERE success = TRUE`).Scan(&legacyMax)
	}
	if legacyMax == 0 {
		// Fallback heuristic: check if final 0013 column exists on users.
		var hasTGUsername bool
		_ = conn.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'telegram_username'
			)
		`).Scan(&hasTGUsername)
		if hasTGUsername {
			legacyMax = 13
		}
	}

	if legacyMax > 0 {
		for _, m := range migrations {
			if m.version <= legacyMax {
				if _, err := conn.Exec(ctx, `
					INSERT INTO paddock_go_migrations (version, name) VALUES ($1, $2)
					ON CONFLICT (version) DO NOTHING
				`, m.version, m.name); err != nil {
					return err
				}
			}
		}
	}

	for _, m := range migrations {
		var already bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM paddock_go_migrations WHERE version = $1)`, m.version).Scan(&already); err != nil {
			return err
		}
		if already {
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, m.sql); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("apply migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO paddock_go_migrations (version, name) VALUES ($1, $2)`, m.version, m.name); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		common.SysInfo("db", "applied migration %s", m.name)
	}

	return nil
}
