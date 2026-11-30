// Package lexicons embeds the Atmail Lexicon documents.
//
// The embed lives beside the JSON files because go:embed cannot reach a
// parent directory.
package lexicons

import "embed"

// FS holds every network.atmail Lexicon document.
//
//go:embed network/atmail/*.json network/atmail/adapter/*.json
var FS embed.FS
