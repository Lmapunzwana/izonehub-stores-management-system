// Package migrations embeds all SQL migrations (legacy Flyway baseline V1–V26, then Go-owned V27+).
package migrations

import "embed"

//go:embed V*.sql
var FS embed.FS
