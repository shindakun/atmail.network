// Package migrations embeds the atmaild schema files that live beside it.
//
// The schema sits at the repository root because it is the most useful thing
// to read when working out what atmaild stores. internal/db applies it.
// An embed directive cannot reach outside its own package directory, so this
// file is what lets internal/db read the .sql files.
package migrations

import "embed"

// FS holds the numbered schema files.
//
//go:embed *.sql
var FS embed.FS
