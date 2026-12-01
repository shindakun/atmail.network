// Package db owns the atmaild SQLite database: applying the schema, and the
// stores that atmaild and the atmail library read and write.
//
// The schema itself lives in migrations/ at the repository root, because it is
// the most useful thing to read when working out what the data is. This package
// applies it.
//
// Rules, which keep this boring:
//
//   - Append-only. An applied file is never edited, because another machine has
//     already run the old contents. A mistake is corrected by a new file.
//   - Forward only. No down-migrations: recovery from a bad migration is to fix
//     forward or rebuild.
//   - One transaction per file, so the schema is never half-migrated.
//   - Startup refuses a database newer than the binary knows about.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shindakun/atmail.network/migrations"
)

// files is the embedded schema, read from the migrations package so the .sql
// files stay at the root where they are easy to find.
var files = migrations.FS

// Migration is one numbered schema file.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

// Load returns the embedded migrations sorted by version.
func Load() ([]Migration, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, fmt.Errorf("reading migrations: %w", err)
	}

	var out []Migration
	seen := map[int]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		version, name, err := parseName(e.Name())
		if err != nil {
			return nil, err
		}
		// Two files claiming one version would apply in an arbitrary order.
		if prev, dup := seen[version]; dup {
			return nil, fmt.Errorf("migrations: version %d used by both %s and %s",
				version, prev, e.Name())
		}
		seen[version] = e.Name()

		body, err := fs.ReadFile(files, e.Name())
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", e.Name(), err)
		}
		out = append(out, Migration{Version: version, Name: name, SQL: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// parseName splits "0002_add_roots.sql" into 2 and "add_roots".
//
// Either separator is accepted, so "0002-add-roots.sql" parses the same way:
// the numeric prefix is what orders the file, and the separator is cosmetic.
// Projects in this tree use both spellings and neither is wrong.
func parseName(filename string) (int, string, error) {
	stem := strings.TrimSuffix(filename, ".sql")

	// Cut at the first separator of either kind, whichever comes first.
	i := strings.IndexAny(stem, "_-")
	if i < 0 {
		return 0, "", fmt.Errorf("migrations: %s is not NNNN_name.sql or NNNN-name.sql", filename)
	}
	num, rest := stem[:i], stem[i+1:]

	version, err := strconv.Atoi(num)
	if err != nil {
		return 0, "", fmt.Errorf("migrations: %s has no numeric prefix: %w", filename, err)
	}
	if version <= 0 {
		return 0, "", fmt.Errorf("migrations: %s version must be positive", filename)
	}
	if rest == "" {
		return 0, "", fmt.Errorf("migrations: %s has no name after the version", filename)
	}
	return version, rest, nil
}

// Apply brings db up to date, applying every migration not yet recorded.
//
// Each file runs in its own transaction together with its migrations row, so a
// failure leaves the schema exactly as it was before that file: a version
// either applied or it did not.
func Apply(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS migrations (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			applied_at INTEGER NOT NULL
		)`); err != nil {
		return fmt.Errorf("creating migrations table: %w", err)
	}

	all, err := Load()
	if err != nil {
		return err
	}

	applied, err := appliedVersions(ctx, db)
	if err != nil {
		return err
	}

	// An older binary against a newer database would write rows the schema no
	// longer matches. Refuse rather than corrupt.
	if len(all) > 0 {
		latest := all[len(all)-1].Version
		for v := range applied {
			if v > latest {
				return fmt.Errorf(
					"database is at migration %d but this binary only knows %d: upgrade atmaild",
					v, latest)
			}
		}
	}

	for _, m := range all {
		if applied[m.Version] {
			continue
		}
		if err := applyOne(ctx, db, m); err != nil {
			return err
		}
	}
	return nil
}

func appliedVersions(ctx context.Context, db *sql.DB) (map[int]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT version FROM migrations`)
	if err != nil {
		return nil, fmt.Errorf("reading applied migrations: %w", err)
	}
	defer func() { _ = rows.Close() }() // read-only; rows.Err below is the real check

	out := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scanning applied migrations: %w", err)
		}
		out[v] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading applied migrations: %w", err)
	}
	return out, nil
}

func applyOne(ctx context.Context, db *sql.DB, m Migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migration %04d_%s: begin: %w", m.Version, m.Name, err)
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed

	if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
		return fmt.Errorf("migration %04d_%s: %w", m.Version, m.Name, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO migrations (version, name, applied_at) VALUES (?, ?, ?)`,
		m.Version, m.Name, time.Now().Unix()); err != nil {
		return fmt.Errorf("migration %04d_%s: recording: %w", m.Version, m.Name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration %04d_%s: commit: %w", m.Version, m.Name, err)
	}
	return nil
}
