package db

import (
	"context"
	"strings"
	"testing"
)

func TestLoadIsOrderedAndNamed(t *testing.T) {
	got, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("no migrations embedded")
	}
	for i, m := range got {
		if m.Version <= 0 {
			t.Errorf("%d: version %d must be positive", i, m.Version)
		}
		if m.Name == "" {
			t.Errorf("%d: empty name", i)
		}
		if strings.TrimSpace(m.SQL) == "" {
			t.Errorf("%04d_%s: empty body", m.Version, m.Name)
		}
		if i > 0 && got[i-1].Version >= m.Version {
			t.Errorf("out of order: %d then %d", got[i-1].Version, m.Version)
		}
	}
}

func TestParseName(t *testing.T) {
	ok := map[string]struct {
		v int
		n string
	}{
		// Underscore spelling.
		"0001_init.sql":          {1, "init"},
		"0002_add_roots.sql":     {2, "add_roots"},
		"0010_artwork_cache.sql": {10, "artwork_cache"},

		// Dash spelling. Both are accepted: the numeric prefix orders the
		// file and the separator is cosmetic.
		"0001-init.sql":      {1, "init"},
		"0002-db-setup.sql":  {2, "db-setup"},
		"0011-bank-data.sql": {11, "bank-data"},

		// A three-digit prefix still parses; four is the convention, not a
		// requirement the loader enforces.
		"001_create_sessions.sql": {1, "create_sessions"},
	}
	for file, want := range ok {
		v, n, err := parseName(file)
		if err != nil {
			t.Errorf("parseName(%s): %v", file, err)
			continue
		}
		if v != want.v || n != want.n {
			t.Errorf("parseName(%s) = %d/%q, want %d/%q", file, v, n, want.v, want.n)
		}
	}

	bad := []string{
		"init.sql",      // no numeric prefix: undefined apply order
		"abc_init.sql",  // prefix is not a number
		"abc-init.sql",  // same, dash spelling
		"0000_init.sql", // version must be positive
		"0000-init.sql", // same, dash spelling
		"_init.sql",     // empty version
		"-init.sql",     // same, dash spelling
		"0001_.sql",     // no name after the version
		"0001-.sql",     // same, dash spelling
	}
	for _, file := range bad {
		if _, _, err := parseName(file); err == nil {
			t.Errorf("parseName(%s) = nil error, want rejection", file)
		}
	}
}

// parseName cuts at the FIRST separator, so a version is never mis-read when
// the name itself contains the other separator character.
func TestParseNameCutsAtFirstSeparator(t *testing.T) {
	cases := map[string]struct {
		v int
		n string
	}{
		"0003_add-bank-data.sql": {3, "add-bank-data"},
		"0004-add_bank_data.sql": {4, "add_bank_data"},
	}
	for file, want := range cases {
		v, n, err := parseName(file)
		if err != nil {
			t.Errorf("parseName(%s): %v", file, err)
			continue
		}
		if v != want.v || n != want.n {
			t.Errorf("parseName(%s) = %d/%q, want %d/%q", file, v, n, want.v, want.n)
		}
	}
}

func TestApplyIsIdempotent(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	if err := Apply(ctx, db); err != nil {
		t.Fatalf("first Apply: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM migrations`).Scan(&n); err != nil {
		t.Fatalf("counting migrations: %v", err)
	}
	all, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if n != len(all) {
		t.Fatalf("applied %d migrations, want %d", n, len(all))
	}

	// Running again must be a no-op, not an error and not a re-application.
	if err := Apply(ctx, db); err != nil {
		t.Fatalf("second Apply: %v", err)
	}
	var n2 int
	if err := db.QueryRow(`SELECT COUNT(*) FROM migrations`).Scan(&n2); err != nil {
		t.Fatalf("counting migrations: %v", err)
	}
	if n2 != n {
		t.Errorf("second Apply changed count from %d to %d", n, n2)
	}
}

func TestApplyRefusesNewerDatabase(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	if err := Apply(ctx, db); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// Simulate a database written by a newer binary.
	if _, err := db.Exec(
		`INSERT INTO migrations (version, name, applied_at) VALUES (9999, 'future', 0)`,
	); err != nil {
		t.Fatalf("inserting future migration: %v", err)
	}

	err := Apply(ctx, db)
	if err == nil {
		t.Fatal("Apply accepted a database newer than the binary")
	}
	if !strings.Contains(err.Error(), "upgrade") {
		t.Errorf("error %q should tell the user to upgrade", err)
	}
}

func TestSchemaCreatesMigrationsTable(t *testing.T) {
	db := openTestDB(t)
	if err := Apply(context.Background(), db); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// Extend this list as the schema grows.
	for _, table := range []string{"migrations", "accounts", "senders", "send_requests", "mailbox_progress", "repo_mirrors"} {
		var name string
		err := db.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table,
		).Scan(&name)
		if err != nil {
			t.Errorf("table %s missing after migration: %v", table, err)
		}
	}
}
