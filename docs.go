// Package mbongo holds the Markdown docs, so the server shows the same files GitHub shows.
package mbongo

import "embed"

//go:embed README.md docs/*.md
var Docs embed.FS
