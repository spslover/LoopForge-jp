// Package migrations embeds the manual SQL scripts and their manifest so
// loopforge-migrate always applies the scripts that shipped with it.
package migrations

import "embed"

//go:embed manifest.json *.sql
var Files embed.FS
